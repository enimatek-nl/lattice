package synapseimport

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Writing M7: the filters a client saved, and the sessions a person is signed in with.
// docs/IMPORT-PLAN.md#m7.
//
// A filter's id is part of the filter. A client stores the id, not the body it sent, and sends the
// id on every `/sync` from now on, so an import that renumbers ids loses every filter it copied.
// The ids therefore travel unchanged - "0" included, because Synapse counts from zero - and this
// server's own counter is bounded by the ids clients hold rather than by the row numbers of a
// table.
//
// A session is the one thing in this command that is a credential. Importing a token hands
// somebody's already-open Element a session that works here without a password, and that is the
// feature: a migration that logs everybody out is a migration that failed quietly. It is also why
// the section is off unless asked for, why the count of live keys is said out loud, and why
// deleting the row revokes the token - nothing in the string keeps it alive.

// sessionTally counts what the last two sections did.
type sessionTally struct {
	filters    int
	existing   int
	broken     []string // filter bodies that are not JSON
	sessions   int
	puppeted   int
	expired    int
	refreshed  int
	devices    int // device rows created because a session needed one
	dehydrated int // of those, the ones Synapse kept hidden
	already    int
}

// applyFilters writes the saved filters of one account.
func (t *Target) applyFilters(userID, localpart string, result *AccountResult) error {
	filters, err := t.Source.Filters(userID, localpart)
	if err != nil {
		return err
	}
	if len(filters) == 0 {
		result.Skipped = append(result.Skipped, "filters: the source holds no saved filters for this account")
		return nil
	}
	tally := &sessionTally{}
	for _, filter := range filters {
		if !json.Valid([]byte(filter.Body)) {
			// A body that is not JSON would be handed to a client that parses it on every sync.
			tally.broken = append(tally.broken, filter.FilterID)
			continue
		}
		if _, err := t.DB.FilterRepo.Get(userID, filter.FilterID); err == nil {
			tally.existing++
			continue
		} else if !persist.IsNotFound(err) {
			return fmt.Errorf("asking this server about filter %s of %s: %w", filter.FilterID, userID, err)
		}
		if err := t.DB.FilterRepo.Create(&persist.Filter{
			UserID: userID, FilterID: filter.FilterID, Body: filter.Body,
		}); err != nil {
			return fmt.Errorf("storing filter %s of %s: %w", filter.FilterID, userID, err)
		}
		tally.filters++
	}
	written := fmt.Sprintf("filters (%d saved, their own ids)", tally.filters)
	if tally.existing > 0 {
		written = fmt.Sprintf("filters (%d saved, their own ids; %d already here)", tally.filters, tally.existing)
	}
	result.Written = append(result.Written, written)
	if tally.broken != nil {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"%d filter(s) not imported: their body is not JSON, and a client parses this body on "+
				"every sync (%s)", len(tally.broken), strings.Join(tally.broken, ", ")))
	}
	result.Skipped = append(result.Skipped, "filter ids are kept as the source issued them, so a client "+
		"that stored filter 2 gets filter 2 back; this server issues new ids above them")
	return nil
}

// applySessions writes the access tokens of one account as live sessions.
func (t *Target) applySessions(userID string, result *AccountResult) error {
	rows, err := t.Source.Tokens(userID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		result.Skipped = append(result.Skipped, "sessions: the source holds no access tokens for this account")
		return nil
	}
	tally := &sessionTally{}
	devices, err := t.DB.DeviceRepo.List(userID)
	if err != nil {
		return fmt.Errorf("reading the devices of %s: %w", userID, err)
	}
	here := map[string]bool{}
	for _, device := range devices {
		here[device.DeviceID] = true
	}
	now := time.Now().UnixMilli()

	for _, row := range rows {
		switch {
		case row.PuppetedFor != "":
			// A token that acts as somebody else is a permission an administrator granted on the
			// old server, not a session the person holds. Carrying it over would carry the
			// permission, and nobody asked this server for that.
			tally.puppeted++
			continue
		case row.ValidUntilMS > 0 && row.ValidUntilMS < now:
			tally.expired++
			continue
		}
		if _, err := t.DB.SessionRepo.GetByToken(row.Token); err == nil {
			tally.already++
			continue
		} else if !persist.IsNotFound(err) {
			return fmt.Errorf("asking this server about an imported session: %w", err)
		}
		if row.Token == "" {
			continue // a row that names no token is not a session anybody can present
		}
		if row.DeviceID != "" && !here[row.DeviceID] {
			created, hidden, err := t.ensureSessionDevice(userID, row.DeviceID)
			if err != nil {
				return err
			}
			if created {
				tally.devices++
				if hidden {
					tally.dehydrated++
				}
			}
			here[row.DeviceID] = true
		}
		session := persist.Session{
			Token: row.Token, UserID: userID, DeviceID: row.DeviceID,
			// The session starts where this server stands, the way a fresh login does. The
			// client's own token from the old server cannot travel here - sync tokens belong to
			// one homeserver - so a client that sends one gets M_UNKNOWN_POS and syncs from the
			// beginning, which is what a person migrating to a new server should expect.
			NextBatchToken: auth.StreamPos(t.currentPos()),
			ValidUntilTS:   row.ValidUntilMS,
		}
		if refresh := row.Refresh; refresh != nil {
			session.RefreshToken = refresh.Token
			session.ValidUntilTS = soonerExpiry(session.ValidUntilTS, refresh.ExpiryMS,
				refresh.UltimateExpiryMS)
		}
		if err := t.DB.SessionRepo.Create(&session); err != nil {
			return fmt.Errorf("storing an imported session of %s: %w", userID, err)
		}
		tally.sessions++
		if row.Refresh != nil {
			tally.refreshed++
		}
	}

	written := fmt.Sprintf("sessions (%d live tokens", tally.sessions)
	if tally.refreshed > 0 {
		written = fmt.Sprintf("sessions (%d live tokens, %d with a refresh token", tally.sessions, tally.refreshed)
	}
	written += ")"
	result.Written = append(result.Written, written)
	result.Skipped = append(result.Skipped, tally.notes()...)
	return nil
}

// ensureSessionDevice gives a session the device it belongs to.
//
// A token is bound to a device id, and a session for a device this server does not have would
// answer `/sync` and `/logout` in ways no client expects. The device row is small - an id, the name
// the person gave it, when it was last seen - and the source still has it, even for a dehydrated
// session that M4 leaves out of the device list: a dehydrated device with a live token is a session
// the person is actually signed in with, whatever the row is called.
// The second answer says whether the source kept this device hidden, which is how the report can
// tell a person that some of the sessions they are signed in with came from a dehydrated device.
func (t *Target) ensureSessionDevice(userID, deviceID string) (created, hidden bool, err error) {
	source, err := t.Source.Devices(userID)
	if err != nil {
		return false, false, err
	}
	device := persist.Device{UserID: userID, DeviceID: deviceID}
	for _, row := range source {
		if row.DeviceID == deviceID {
			device.DisplayName, device.LastActiveTS = row.DisplayName, row.LastSeenMS
			hidden = row.Hidden
			break
		}
	}
	if err := t.DB.DeviceRepo.Create(&device); err != nil {
		return false, false, fmt.Errorf("creating the device %s an imported session belongs to: %w", deviceID, err)
	}
	return true, hidden, nil
}

// soonerExpiry is the expiry a migrated session gets: the soonest of the access token's own expiry
// and the two limits of its refresh token, where 0 means "no limit" and so loses to any number.
//
// The hard limit is honoured rather than the sliding one because it is the one a person set on
// purpose: a session that outlives it is a session they ended without this server knowing.
func soonerExpiry(values ...int64) int64 {
	var sooner int64
	for _, value := range values {
		if value == 0 {
			continue
		}
		if sooner == 0 || value < sooner {
			sooner = value
		}
	}
	return sooner
}

// notes says what the session section left out, and what it made possible.
func (s *sessionTally) notes() []string {
	var notes []string
	if s.puppeted > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d token(s) not imported: they act as another user, which is a permission granted on the "+
				"old server rather than a session this person holds", s.puppeted))
	}
	if s.expired > 0 {
		notes = append(notes, fmt.Sprintf("%d token(s) not imported: their source expiry has passed", s.expired))
	}
	if s.devices > 0 {
		note := fmt.Sprintf("%d device row(s) created because a session belongs to them: a session "+
			"without a device answers /sync in ways no client expects", s.devices)
		if s.dehydrated > 0 {
			note += fmt.Sprintf("; %d of them Synapse kept hidden as a dehydrated device, and they "+
				"stay visible now because a live session is on them", s.dehydrated)
		}
		notes = append(notes, note)
	}
	if s.already > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d token(s) already held here, left as they are", s.already))
	}
	if s.sessions > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d ACCESS TOKEN(S) NOW WORK ON THIS SERVER for whoever holds the string, without a "+
				"password: that is what keeps a person's open client signed in, and it is also why a "+
				"copy of the source database is a set of secrets - delete it when the migration ends. "+
				"Revoking one is `/logout` or a device removal on this server", s.sessions))
	}
	return notes
}
