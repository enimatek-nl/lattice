// Package synapseimport reads the accounts of a Synapse homeserver out of its own
// database, so that the people on that server do not have to start over on this one.
//
// The plan for what it is for - and for what it deliberately does not do - is
// docs/IMPORT-PLAN.md. This package is the reading half of it.
//
// Two rules shape everything here, and both come from how Synapse is deployed rather
// than from anything local to Lattice.
//
// The first is that the source is somebody else's running server. Every handle this
// package opens is read-only, and a write through one is an error rather than
// something to avoid by convention: an operator migrating a homeserver must be able to
// be wrong about the database they pointed at without it costing them the original.
//
// The second is that Synapse's schema is not this package's schema. It moves between
// versions - e2e_device_keys became e2e_device_keys_json, a device_max_stream_id table
// never existed at all and the generator is a row in stream_positions, and current
// pushers carry a device_id column their predecessors lacked - and a Synapse that has
// been upgraded through a dozen releases can hold leftovers from any of them. So the
// questions asked below are asked of the source's own catalog: which tables exist,
// which columns they have, what is missing. A missing optional table costs a section of
// the import and a line in the report; it never costs the run.
package synapseimport

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	sqlitedriver "github.com/ncruces/go-sqlite3/driver"
)

// Source is an open, read-only Synapse database.
type Source struct {
	db   *sql.DB
	path string

	// schemaVersion is what schema_version says, or 0 when the table is not there -
	// which it is not in a database that predates the table, and in a file that is not
	// a Synapse database at all.
	schemaVersion  int
	schemaUpgraded bool
	// domains are the Matrix domains the source's own accounts carry, taken from the user
	// ids themselves: Synapse keeps server_name in homeserver.yaml rather than in its
	// database, so a user id is the only place it appears. A Synapse can serve more than one
	// domain - a federation of homeservers under one deployment does, and so does a server
	// that swallowed another one - and then the honest answer is not "no domain" but "these,
	// and one of them is the one this run is about".
	domains []string
	// domain is the single domain, empty when the source has more than one: the answer for
	// callers that only know how to talk about one server.
	domain string
}

// OpenSQLite opens a Synapse database for reading.
//
// The handle is opened with mode=ro, so a write fails in SQLite rather than in this
// package's good intentions. The file is also checked to look like a Synapse database
// before anything is counted in it, because the two files an operator is most likely to
// point at by mistake are the wrong copy of something else and Lattice's own database -
// and a migration that silently reads zero accounts out of either is worse than one that
// refuses.
func OpenSQLite(path string) (*Source, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", path, err)
	}
	db, err := sqlitedriver.Open(readOnlyURI(absolute))
	if err != nil {
		return nil, fmt.Errorf("opening %s read-only: %w", absolute, err)
	}
	// One connection, deliberately: the probe below asks questions whose answers have
	// to come from the same snapshot, and a pool could hand a later question to a
	// connection opened after the file behind it changed.
	db.SetMaxOpenConns(1)
	source := &Source{db: db, path: absolute}
	if err := source.probe(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return source, nil
}

// readOnlyURI turns a path into a SQLite URI with mode=ro. The path is escaped the way a
// URI needs, so that a directory or file name carrying a query marker or a fragment
// marker still names the file the operator typed.
func readOnlyURI(path string) string {
	escaped := strings.ReplaceAll(path, "%", "%25")
	escaped = strings.ReplaceAll(escaped, "?", "%3f")
	escaped = strings.ReplaceAll(escaped, "#", "%23")
	return "file:" + escaped + "?mode=ro"
}

// Close releases the handle.
func (s *Source) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path is the file this source was opened from.
func (s *Source) Path() string { return s.path }

// SchemaVersion is the Synapse schema version the source reports, and whether it says it
// finished upgrading. A version of 0 means the source has no schema_version table.
func (s *Source) SchemaVersion() (version int, upgraded bool) {
	return s.schemaVersion, s.schemaUpgraded
}

// Domain is the Matrix domain of the source's local accounts, empty when they do not
// agree on one.
func (s *Source) Domain() string { return s.domain }

// Domains lists every domain the source's accounts are on, the busiest first. An operator
// taking one of them over is doing something legitimate - the other domains stay on the
// Synapse that also serves them - so the importer needs the list, not just the single answer.
func (s *Source) Domains() []string { return append([]string(nil), s.domains...) }

// probe asks the source what it is. The errors it returns name what an operator can do
// about, which for the common cases means naming the file they meant instead.
func (s *Source) probe() error {
	// The cheapest query that fails on a file that is not a SQLite database at all.
	var marker int
	if err := s.db.QueryRow(`select count(*) from sqlite_master`).Scan(&marker); err != nil {
		return fmt.Errorf("%s is not a readable SQLite database: %w", s.path, explainOpen(err))
	}
	// Lattice's own users table splits the id into localpart and domain, so a localpart
	// column means this is a Lattice database. It would answer every count with zero and
	// every account with nothing, which reads as an empty Synapse rather than as a mistake
	// - and the two files an operator is likeliest to point at by mistake are each other's.
	if ok, err := s.TableExists("users"); err == nil && ok {
		columns, err := s.Columns("users")
		if err == nil && hasString(columns, "localpart") {
			return fmt.Errorf("%s looks like a Lattice database, not a Synapse one: its users table has a localpart column. Pass the Synapse database (a copy of homeserver.db)", s.path)
		}
	}
	// The table the account itself lives in. Without it there is nothing to import and
	// no reading of this file that is anything but a mistake.
	if ok, err := s.TableExists("users"); err != nil {
		return fmt.Errorf("%s: %w", s.path, explainOpen(err))
	} else if !ok {
		return fmt.Errorf("%s has no users table, so it is not a Synapse homeserver database", s.path)
	}

	_ = s.db.QueryRow(`select version, upgraded from schema_version order by version desc limit 1`).
		Scan(&s.schemaVersion, &s.schemaUpgraded) // absent or unreadable is version 0, reported not fatal

	// The domains, from the user ids. There is normally one; there is sometimes more, and
	// then every one of them is still this server's own.
	domains, err := s.columnValues(`select substr(name, instr(name, ':') + 1) as domain, count(*) as n
	                                      from users where substr(name, 1, 1) = '@'
	                                     group by domain order by n desc, domain`)
	if err == nil {
		s.domains = domains
		if len(domains) == 1 {
			s.domain = domains[0]
		}
	}
	return nil
}

// explainOpen turns a driver error about an unreadable file into something actionable,
// because the usual cause is a copy taken with cp from a database that was being written.
func explainOpen(err error) error {
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "corrupt") || strings.Contains(text, "file is not a database") ||
		strings.Contains(text, "file to write already exists") {
		return fmt.Errorf("%w: a Synapse database copied with cp can split a write-ahead-log checkpoint; take a consistent copy instead, e.g. python3 -c 'import sqlite3 as s; a=s.connect(\"file:homeserver.db?mode=ro\",uri=True); b=s.connect(\"copy.db\"); a.backup(b)'", err)
	}
	return err
}

// TableExists reports whether the source has a table of that name.
func (s *Source) TableExists(name string) (bool, error) {
	var count int
	err := s.db.QueryRow(`select count(*) from sqlite_master where type in ('table','view') and name = ?`, name).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("asking %s for its tables: %w", s.path, explainOpen(err))
	}
	return count > 0, nil
}

// Columns lists the columns of a table, in the order the source declares them. A table
// the source does not have yields an empty list and no error, so that callers ask for a
// column and act on whether it came back rather than on a version number.
func (s *Source) Columns(table string) ([]string, error) {
	rows, err := s.db.Query(`select name from pragma_table_info(?)`, table)
	if err != nil {
		return nil, fmt.Errorf("asking %s about the columns of %s: %w", s.path, table, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return nil, err
		}
		columns = append(columns, column)
	}
	return columns, rows.Err()
}

// Count counts the rows of a table that exists, and reports 0 with no error for one that
// does not: a section the source has no table for is an empty section, not a failed run.
func (s *Source) Count(table string) (int64, error) {
	ok, err := s.TableExists(table)
	if err != nil || !ok {
		return 0, err
	}
	// The table name comes from this package's own list, never from the source or from a
	// caller, so interpolating it is safe where a placeholder cannot be used.
	var count int64
	if err := s.db.QueryRow(`select count(*) from "` + table + `"`).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting %s in %s: %w", table, s.path, explainOpen(err))
	}
	return count, nil
}

// CountWhere counts the rows of a table matching a predicate written by this package,
// again with names from its own list. A missing table counts as nothing matching.
func (s *Source) CountWhere(table, predicate string, args ...any) (int64, error) {
	ok, err := s.TableExists(table)
	if err != nil || !ok {
		return 0, err
	}
	var count int64
	if err := s.db.QueryRow(`select count(*) from "`+table+`" where `+predicate, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting %s in %s: %w", table, s.path, explainOpen(err))
	}
	return count, nil
}

// countByUser counts the rows of a table that belong to one account, under whichever
// column the source uses for it. Synapse has used both names: the crypto and account-data
// tables take user_id while pushers and the push tables take user_name, and a source that
// words it differently is not a reason to report nothing to the operator.
func (s *Source) countByUser(table, mxid string) (int64, error) {
	clause, args, err := s.UserPredicate(table, mxid)
	if err != nil || clause == "" {
		return 0, err
	}
	return s.CountWhere(table, clause, args...)
}

// UserPredicate builds the WHERE clause that names one account in a table, under whichever
// of Synapse's spellings that table actually carries. It answers an empty clause when the
// table holds no user column at all, which is a caller's "there is nothing here", not an error.
//
// The order is deliberate, and a silent data loss is the reason for it. `profiles` on schema 95
// keys `user_id` by the **localpart** and keeps the MXID in `full_user_id`:
//
//	user_id='operator'  full_user_id='@operator:matrix.example.org'  displayname='<the operator>'
//
// Reading it by MXID alone matched nothing and reported nothing - which is how every imported
// account arrived nameless, a bot in a federated room read the mention as an empty string, and
// the report the importer printed agreed with the bug because it counted the same way. So:
//
//   - a table with `full_user_id` is read by that, with `user_id = <mxid>` beside it for the
//     rows an upgraded installation left behind;
//   - only a table that has no full column at all is read by the localpart too, because a
//     localpart identifies an account within one domain and a single Synapse can serve several.
func (s *Source) UserPredicate(table, mxid string) (string, []any, error) {
	columns, err := s.Columns(table)
	if err != nil || len(columns) == 0 {
		return "", nil, err
	}
	localpart := mxid
	if at := strings.Index(localpart, ":"); at > 0 {
		localpart = strings.TrimPrefix(localpart[:at], "@")
	}
	if hasString(columns, "full_user_id") {
		if hasString(columns, "user_id") {
			// The full spelling, the MXID in the old column, and the localpart an upgraded
			// installation never rewrote. Reading profiles with the first two matched nothing on
			// the schema measured here, which is how accounts arrived without a name.
			return `("full_user_id" = ? or "user_id" = ? or "user_id" = ?)`, []any{mxid, mxid, localpart}, nil
		}
		return `("full_user_id" = ? or "full_user_id" = ?)`, []any{mxid, localpart}, nil
	}
	for _, column := range []string{"user_id", "user_name"} {
		if hasString(columns, column) {
			return `("` + column + `" = ? or "` + column + `" = ?)`, []any{mxid, localpart}, nil
		}
	}
	return "", nil, nil
}

// LocalpartOf returns the local part of a Matrix user ID, the way a table keyed by localpart
// would hold it.
func LocalpartOf(mxid string) string {
	if at := strings.Index(mxid, ":"); at > 0 {
		return strings.TrimPrefix(mxid[:at], "@")
	}
	return strings.TrimPrefix(mxid, "@")
}

// MaxInt64 returns the highest value of a numeric column, and whether the table and the
// column are there at all. Used for stream positions, where "the source has none" and
// "the source's is 0" mean different things to an importer that must start above it.
func (s *Source) MaxInt64(table, column string) (int64, bool, error) {
	columns, err := s.Columns(table)
	if err != nil {
		return 0, false, err
	}
	if !hasString(columns, column) {
		return 0, false, nil
	}
	var value sql.NullInt64
	if err := s.db.QueryRow(`select max("` + column + `") from "` + table + `"`).Scan(&value); err != nil {
		return 0, false, fmt.Errorf("asking %s for max(%s.%s): %w", s.path, table, column, explainOpen(err))
	}
	if !value.Valid {
		return 0, true, nil
	}
	return value.Int64, true, nil
}

// positionColumns are the names Synapse has used for the value of a stream generator.
// Current ones say stream_id; older schemas and the docs say id. Asking which of them the
// source has is cheaper than a version-number table that is wrong the week it is written.
var positionColumns = []string{"stream_id", "id", "pos", "value"}

// GeneratorPosition returns the position a Synapse stream generator has reached. Synapse
// persists those in stream_positions rather than in a table per stream, which is why this
// asks for a row by name. found is false when neither the table nor the row is there,
// which is how a source older than the generator reads.
func (s *Source) GeneratorPosition(stream string) (int64, bool, error) {
	columns, err := s.Columns("stream_positions")
	if err != nil || !hasString(columns, "instance_name") {
		return 0, false, err
	}
	position := ""
	for _, candidate := range positionColumns {
		if hasString(columns, candidate) {
			position = candidate
			break
		}
	}
	if position == "" {
		return 0, false, nil
	}
	var value sql.NullInt64
	err = s.db.QueryRow(`select "`+position+`" from stream_positions
	                      where stream_name = ? and instance_name = 'master'`, stream).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("asking %s for the %s generator position: %w", s.path, stream, explainOpen(err))
	}
	return value.Int64, true, nil
}

// LocalAccounts lists the accounts of the source, as MXIDs. Guest accounts are included
// and reported as such by the inventory rather than quietly dropped: an operator deciding
// what to migrate should see that they are there.
func (s *Source) LocalAccounts() ([]Account, error) {
	columns, err := s.Columns("users")
	if err != nil {
		return nil, err
	}
	// The columns are named one by one because not every Synapse has every one: user_type
	// arrived with appservices and shadow_banning was added, removed and argued over.
	selected := []string{"name", "password_hash"}
	for _, optional := range []string{"admin", "deactivated", "is_guest", "creation_ts", "user_type", "appservice_id"} {
		if hasString(columns, optional) {
			selected = append(selected, optional)
		} else {
			selected = append(selected, "null as "+optional)
		}
	}
	rows, err := s.db.Query(`select ` + strings.Join(selected, ", ") + ` from users order by name`) // #nosec G202 -- the names are this package's own column constants, checked against the source catalog
	if err != nil {
		return nil, fmt.Errorf("reading the accounts of %s: %w", s.path, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()

	var accounts []Account
	for rows.Next() {
		var (
			id, hash                  string
			admin, deactivated, guest sql.NullInt64
			creationTS                sql.NullInt64
			userType, appserviceID    sql.NullString
		)
		if err := rows.Scan(&id, &hash, &admin, &deactivated, &guest, &creationTS, &userType, &appserviceID); err != nil {
			return nil, err
		}
		_, after, found := strings.Cut(id, ":")
		if !found || !hasString(s.domains, after) {
			// A user id whose domain the source's own accounts do not share is not this
			// server's account. Synapse does not put them in users, but a database restored
			// over another one can, and importing one would create an account this server
			// cannot be authoritative for.
			continue
		}
		localpart := strings.TrimPrefix(id, "@")
		localpart, _, _ = strings.Cut(localpart, ":")
		accounts = append(accounts, Account{
			MXID:         id,
			Localpart:    localpart,
			Admin:        admin.Int64 != 0,
			Deactivated:  deactivated.Int64 != 0,
			Guest:        guest.Int64 != 0,
			CreatedMS:    creationTS.Int64,
			UserType:     userType.String,
			AppserviceID: appserviceID.String,
			PasswordKind: PasswordKind(hash),
		})
	}
	return accounts, rows.Err()
}

// Account is one account as the source describes it, before anything of it is imported.
type Account struct {
	MXID      string `json:"mxid"`
	Localpart string `json:"localpart"`
	Admin     bool   `json:"admin,omitempty"`
	// Deactivated matters to the import decision: an account Synapse already closed is
	// usually one the operator does not want carried over, and carrying it means the
	// password and keys come too.
	Deactivated  bool   `json:"deactivated,omitempty"`
	Guest        bool   `json:"guest,omitempty"`
	CreatedMS    int64  `json:"created_ms,omitempty"`
	UserType     string `json:"user_type,omitempty"`
	AppserviceID string `json:"appservice_id,omitempty"`
	// PasswordKind describes the stored hash without ever carrying it: "bcrypt cost 12",
	// "empty", "unrecognised ($argon2)". The importer needs the cost because re-hashing a
	// migrated password at Lattice's own default would lower it.
	PasswordKind string `json:"password_kind"`
}

// PasswordKind names the algorithm and work factor of a stored hash, and nothing else:
// the cost matters because a rewrite of a migrated password has to keep it, and the
// algorithm matters because Lattice verifies bcrypt and nothing else. A bcrypt hash is the common answer; anything else is reported as what it looks
// like rather than assumed to be bcrypt.
func PasswordKind(hash string) string {
	switch {
	case hash == "":
		return "none stored"
	case strings.HasPrefix(hash, "$2a$"), strings.HasPrefix(hash, "$2b$"), strings.HasPrefix(hash, "$2y$"):
		fields := strings.Split(hash, "$")
		if len(fields) >= 4 {
			return "bcrypt cost " + fields[2]
		}
		return "bcrypt"
	case strings.HasPrefix(hash, "$argon2"):
		return "argon2 (Lattice cannot verify this yet)"
	case strings.HasPrefix(hash, "!"):
		return "legacy pbkdf2 (Lattice cannot verify this yet)"
	default:
		if len(hash) > 12 {
			hash = hash[:12]
		}
		return "unrecognised (" + hash + "…)"
	}
}

// columnValues runs a two-column query and returns the first column's values, for the
// few places a list of names is what is wanted.
func (s *Source) columnValues(query string) ([]string, error) {
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var values []string
	for rows.Next() {
		var value string
		var ignored int64
		if err := rows.Scan(&value, &ignored); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

// hasString reports whether a list holds a value.
func hasString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
