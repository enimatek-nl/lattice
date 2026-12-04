package synapseimport

import (
	"database/sql"
	"errors"
	"fmt"
)

// Reading the last two data sections: the sync filters a client saved, and the access tokens that
// are somebody's live sessions.
//
// The filters are quiet data with one loud property: their id is what the client stored and sends
// back on every `/sync`. Renaming one is not a cosmetic change, it is losing the filter.
//
// The tokens are the opposite of everything else in this command. Every other section moves
// something that belongs to a person; a token is a key, and importing it puts a key that already
// works on this server in whoever holds the string. That is the point - an Element that has to log
// in again is a migration that failed for that person - but it is also the reason the section is
// off unless it is asked for, and the reason a run says out loud how many keys it just made live.

// FilterRow is one saved filter of a source.
type FilterRow struct {
	// FilterID is the id the client knows. It is kept exactly, including "0": Synapse starts
	// counting at zero, and a client that stored filter "0" asks for filter "0".
	FilterID string
	// Body is the filter JSON as the client wrote it.
	Body string
}

// Filters reads the saved filters of one account, lowest id first.
//
// `user_filters` is the one table that does not agree with the rest of a Synapse about where an
// account is named: measured on the installation this was written against, `user_id` holds the
// localpart and `full_user_id` the MXID, and older rows carry only one of them. The question is
// therefore asked both ways, and a source that has neither column simply has no filters.
func (s *Source) Filters(mxid, localpart string) ([]FilterRow, error) {
	ok, err := s.TableExists("user_filters")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("user_filters")
	if err != nil {
		return nil, err
	}
	question := `select cast(filter_id as text), filter_json from user_filters
		where full_user_id = ? or user_id = ? or user_id = ? order by filter_id asc`
	switch {
	case hasString(columns, "full_user_id"):
	case hasString(columns, "user_id"):
		question = `select cast(filter_id as text), filter_json from user_filters
			where user_id = ? or user_id = ? order by filter_id asc`
	default:
		return nil, nil
	}
	rows, err := s.db.Query(question, mxid, mxid, localpart)
	if err != nil {
		return nil, fmt.Errorf("reading the filters of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var filters []FilterRow
	for rows.Next() {
		var filter FilterRow
		if err := rows.Scan(&filter.FilterID, &filter.Body); err != nil {
			return nil, fmt.Errorf("reading the filters of %s: %w", mxid, err)
		}
		filters = append(filters, filter)
	}
	return filters, rows.Err()
}

// TokenRow is one access token of a source: a session that works for whoever presents it.
type TokenRow struct {
	Token    string
	DeviceID string
	// ValidUntilMS is the source's expiry, in the same reading this server uses: 0 means the token
	// does not expire. Measured on a real source, none of the 27 tokens had one.
	ValidUntilMS int64
	// PuppetedFor names the user this token acted as. Synapse keeps those rows beside the real
	// ones, and they are not a session a person holds: they are a permission an administrator
	// granted. They are reported and left behind.
	PuppetedFor string
	// Refresh is the refresh token of the same session, when the source has one.
	Refresh *RefreshTokenRow
	// refreshRowID is the source's row id of the refresh token beside this one, kept private
	// because it means nothing outside the read that resolves it.
	refreshRowID int64
}

// RefreshTokenRow is the refresh half of a session.
type RefreshTokenRow struct {
	Token string
	// ExpiryMS and UltimateExpiryMS are the sliding and hard limits of the session. Lattice keeps
	// one expiry, so the sooner of the two is the one that is honoured: a session that outlives its
	// own hard limit would be a session the person ended and did not know it.
	ExpiryMS         int64
	UltimateExpiryMS int64
}

// Tokens reads the access tokens of one account, oldest first, with their refresh halves.
func (s *Source) Tokens(mxid string) ([]TokenRow, error) {
	ok, err := s.TableExists("access_tokens")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("access_tokens")
	if err != nil {
		return nil, err
	}
	owner := ownerColumn(columns)
	device := "''"
	if hasString(columns, "device_id") {
		device = "coalesce(device_id, '')"
	}
	expiry := "0"
	if hasString(columns, "valid_until_ms") {
		expiry = "coalesce(valid_until_ms, 0)"
	}
	puppet := "''"
	if hasString(columns, "puppets_user_id") {
		puppet = "coalesce(puppets_user_id, '')"
	}
	refreshID := "0"
	if hasString(columns, "refresh_token_id") {
		refreshID = "coalesce(refresh_token_id, 0)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`select id, %s, coalesce(token, ''), %s, %s, %s
		from access_tokens where %s = ? order by id asc`, device, expiry, puppet, refreshID, owner), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the access tokens of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var tokens []TokenRow
	for rows.Next() {
		var token TokenRow
		var puppeted sql.NullString
		if err := rows.Scan(&token.refreshRowID, &token.DeviceID, &token.Token, &token.ValidUntilMS,
			&puppeted, &token.refreshRowID); err != nil {
			return nil, fmt.Errorf("reading the access tokens of %s: %w", mxid, err)
		}
		token.PuppetedFor = puppeted.String
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the access tokens of %s: %w", mxid, err)
	}
	return s.attachRefreshTokens(tokens)
}

// attachRefreshTokens fills in the refresh half of the sessions that have one.
//
// A source can hold refresh tokens whose access token is gone, and access tokens whose refresh row
// is: both are read as they are, with the missing half reported by the writing side rather than
// invented here.
func (s *Source) attachRefreshTokens(tokens []TokenRow) ([]TokenRow, error) {
	wanted := 0
	for _, token := range tokens {
		if token.refreshRowID != 0 {
			wanted++
		}
	}
	if wanted == 0 {
		return tokens, nil
	}
	ok, err := s.TableExists("refresh_tokens")
	if err != nil || !ok {
		return tokens, err
	}
	columns, err := s.Columns("refresh_tokens")
	if err != nil {
		return nil, err
	}
	expiry, ultimate := "0", "0"
	if hasString(columns, "expiry_ts") {
		expiry = "coalesce(expiry_ts, 0)"
	}
	if hasString(columns, "ultimate_session_expiry_ts") {
		ultimate = "coalesce(ultimate_session_expiry_ts, 0)"
	}
	// One lookup per session that names a refresh row: a source with 27 tokens and no refresh rows
	// never gets here, and a source with them has few enough for this to stay cheap.
	byID := map[int64]RefreshTokenRow{}
	for _, token := range tokens {
		if token.refreshRowID == 0 {
			continue
		}
		if _, known := byID[token.refreshRowID]; known {
			continue
		}
		var row RefreshTokenRow
		err := s.db.QueryRow(fmt.Sprintf(`select coalesce(token, ''), %s, %s
			from refresh_tokens where id = ?`, expiry, ultimate), token.refreshRowID).
			Scan(&row.Token, &row.ExpiryMS, &row.UltimateExpiryMS)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				byID[token.refreshRowID] = RefreshTokenRow{}
				continue
			}
			return nil, fmt.Errorf("reading the refresh token of a session: %w", err)
		}
		byID[token.refreshRowID] = row
	}
	for i := range tokens {
		refresh, known := byID[tokens[i].refreshRowID]
		if tokens[i].refreshRowID == 0 || !known || refresh.Token == "" {
			continue // no refresh row, or a row that names no token nobody can present
		}
		held := refresh
		tokens[i].Refresh = &held
	}
	return tokens, nil
}
