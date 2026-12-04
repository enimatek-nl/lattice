// Package fixtures builds the databases the tests read.
//
// Synapse is the interesting one: the importer has to work against whatever a Synapse
// happens to hold, and a real one cannot be shipped in a repository. So the fixture here
// is a Synapse-shaped SQLite file the tests write themselves, with knobs for the two
// things that make the importer's reading non-trivial - an account whose rows are not the
// easy case, and a source that is missing tables a newer Synapse would have. A fixture
// that only contains what its author expected is a test of that expectation.
package fixtures

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"

	sqlitedriver "github.com/ncruces/go-sqlite3/driver"
)

// Synapse describes a source database to build.
type Synapse struct {
	// Domain is the Matrix domain the accounts carry, which is where Synapse's
	// server_name shows up inside the database: user ids.
	Domain string
	// SchemaVersion is what schema_version reports. 0 leaves the table out, which is how
	// a database older than the table - or a file that is not a Synapse database - reads.
	SchemaVersion int
	// OmitTables skips the tables named, to exercise the probe rather than assume it.
	OmitTables []string
	Accounts   []SynapseUser
	// DeviceListStream and AccountDataStream are the generator positions the source
	// publishes; the importer has to start above them.
	DeviceListStream  int64
	AccountDataStream int64
	// StreamPositionColumn is the name the source gives the position value in
	// stream_positions. Synapse has used stream_id and id; the fixture can say either, so
	// the importer is tested against both spellings rather than against the one that is in
	// fashion today. Empty means stream_id.
	StreamPositionColumn string
}

// SynapseUser is one account, described by the rows around it.
type SynapseUser struct {
	Localpart      string
	PasswordHash   string
	Admin          bool
	Deactivated    bool
	Guest          bool
	CreatedMS      int64
	UserType       string
	DisplayName    string
	AvatarURL      string
	Devices        int
	DeviceKeys     int
	OneTimeKeys    int
	FallbackKeys   int
	FallbackUsed   int
	CrossSigning   int
	SignaturesIn   int // signatures this account's keys received from others
	BackupVersions int
	BackupSessions int
	AccountData    []string
	RoomAccount    []string
	Pushers        int
	PushRules      int
	Filters        int
	Tokens         int
	Threepids      []string
}

// Build writes the database at path.
func (s Synapse) Build(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	db, err := sqlitedriver.Open(absolute)
	if err != nil {
		return fmt.Errorf("creating the fixture at %s: %w", absolute, err)
	}
	defer func() { _ = db.Close() }()

	domain := s.Domain
	if domain == "" {
		domain = "synapse.example.org"
	}
	if skipUsers(s) {
		return fmt.Errorf("a fixture without a users table has no accounts to hold; omit some other table")
	}
	skip := map[string]bool{}
	for _, table := range s.OmitTables {
		skip[table] = true
	}
	positionColumn := s.StreamPositionColumn
	if positionColumn == "" {
		positionColumn = "stream_id"
	}
	for _, statement := range synapseSchema {
		name := statement.table
		if skip[name] {
			continue
		}
		sql := strings.ReplaceAll(statement.sql, "%COLUMN%", positionColumn)
		if _, err := db.Exec(sql); err != nil {
			return fmt.Errorf("creating %s: %w", name, err)
		}
	}
	if s.SchemaVersion > 0 && !skip["schema_version"] {
		if _, err := db.Exec(`insert into schema_version (version, upgraded) values (?, 1)`, s.SchemaVersion); err != nil {
			return err
		}
	}
	if !skip["stream_positions"] {
		for name, position := range map[string]int64{
			"device_lists_stream": s.DeviceListStream,
			"account_data":        s.AccountDataStream,
		} {
			if position > 0 {
				if _, err := db.Exec(`insert into stream_positions (stream_name, instance_name, "`+positionColumn+`") values (?, 'master', ?)`, name, position); err != nil {
					return err
				}
			}
		}
	}
	for _, user := range s.Accounts {
		if err := buildUser(db, skip, domain, user); err != nil {
			return err
		}
		if s.DeviceListStream > 0 && !skip["device_lists_stream"] {
			if _, err := db.Exec(`insert into device_lists_stream (stream_id, user_id, device_id) values (?, ?, ?)`,
				s.DeviceListStream, fmt.Sprintf("@%s:%s", user.Localpart, domain), "DEV00"); err != nil {
				return err
			}
		}
	}
	return nil
}

// EmptySQLite writes a database that is a database and nothing more, for the tests that
// ask what the importer does with a file it cannot read an account out of.
func EmptySQLite(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	db, err := sqlitedriver.Open(absolute)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`create table something_else (id integer primary key, note text)`)
	return err
}

// skipUsers is the one omission that makes the fixture incoherent.
func skipUsers(s Synapse) bool {
	for _, table := range s.OmitTables {
		if table == "users" {
			return true
		}
	}
	return false
}

// buildUser writes one account and the rows around it. Every insert is guarded on its
// table existing, because a fixture that omits room_account_data has to stay buildable -
// that is how the probe gets tested rather than assumed.
func buildUser(db *sql.DB, skip map[string]bool, domain string, user SynapseUser) error {
	mxid := fmt.Sprintf("@%s:%s", user.Localpart, domain)
	insert := func(table, query string, args ...any) error {
		if skip[table] {
			return nil
		}
		if _, err := db.Exec(query, args...); err != nil {
			return fmt.Errorf("inserting into %s for %s: %w", table, mxid, err)
		}
		return nil
	}

	admin, deactivated, guest := 0, 0, 0
	if user.Admin {
		admin = 1
	}
	if user.Deactivated {
		deactivated = 1
	}
	if user.Guest {
		guest = 1
	}
	var userType any
	if user.UserType != "" {
		userType = user.UserType
	}
	if err := insert("users", `insert into users (name, password_hash, creation_ts, admin, deactivated, is_guest, user_type)
		values (?, ?, ?, ?, ?, ?, ?)`, mxid, user.PasswordHash, user.CreatedMS, admin, deactivated, guest, userType); err != nil {
		return err
	}
	if err := insert("profiles", `insert into profiles (user_id, displayname, avatar_url) values (?, ?, ?)`,
		mxid, user.DisplayName, user.AvatarURL); err != nil {
		return err
	}

	device := func(index int) string { return fmt.Sprintf("DEV%02d", index) }
	for index := 0; index < user.Devices; index++ {
		if err := insert("devices", `insert into devices (user_id, device_id, display_name, last_seen, ip, user_agent)
			values (?, ?, ?, ?, ?, ?)`, mxid, device(index), fmt.Sprintf("device %d", index),
			int64(1700000000000)+int64(index), "203.0.113.7", "FixtureClient/1.0"); err != nil {
			return err
		}
	}
	for index := 0; index < user.DeviceKeys; index++ {
		id := device(index)
		key := fmt.Sprintf(`{"user_id":%q,"device_id":%q,`+
			`"keys":{"curve25519:%s":"AwXhGPI+8sj1Xb9n8Jz1oTbF5Ux3lPzUv0aQe0c9Y1k","ed25519:%s":"nJ4eN+2cE1lPz0lU1lP0kQ3lPz0lU1lP0kQ3lP0"},`+
			`"signatures":{}}`, mxid, id, id, id)
		if err := insert("e2e_device_keys_json",
			`insert into e2e_device_keys_json (user_id, device_id, ts_added_ms, key_json) values (?, ?, ?, ?)`,
			mxid, id, int64(1700000001000)+int64(index), key); err != nil {
			return err
		}
	}
	for index := 0; index < user.OneTimeKeys; index++ {
		id := device(index % maxInt(user.Devices, 1))
		keyID := fmt.Sprintf("signed_curve25519:AAAAAg%02d", index)
		if err := insert("e2e_one_time_keys_json",
			`insert into e2e_one_time_keys_json (user_id, device_id, key_id, algorithm, key_json, uploaded_ts)
			 values (?, ?, ?, ?, ?, ?)`, mxid, id, keyID, "signed_curve25519",
			`{"key":"+XT8lPz0lU1lP0kQ3lP0kQ3lPz0lU1lP0kQ3lP0","signatures":{}}`, int64(1700000002000)+int64(index)); err != nil {
			return err
		}
	}
	for index := 0; index < user.FallbackKeys; index++ {
		used := 0
		if index < user.FallbackUsed {
			used = 1
		}
		if err := insert("e2e_fallback_keys_json",
			`insert into e2e_fallback_keys_json (user_id, device_id, algorithm, key_id, key_json, used)
			 values (?, ?, ?, ?, ?, ?)`, mxid, device(index), "signed_curve25519",
			fmt.Sprintf("AAAAAA%02d", index), `{"key":"fallback","signatures":{}}`, used); err != nil {
			return err
		}
	}
	keytypes := []string{"master", "self_signing", "user_signing"}
	for index := 0; index < user.CrossSigning; index++ {
		keytype := keytypes[index%len(keytypes)]
		if err := insert("e2e_cross_signing_keys",
			`insert into e2e_cross_signing_keys (user_id, keytype, keydata, stream_id) values (?, ?, ?, ?)`,
			mxid, keytype, fmt.Sprintf(`{"user_id":%q,"usage":["%s"],"keys":{},"signatures":{}}`, mxid, keytype),
			int64(1700000003000)+int64(index)); err != nil {
			return err
		}
	}
	for index := 0; index < user.SignaturesIn; index++ {
		if err := insert("e2e_cross_signing_signatures",
			`insert into e2e_cross_signing_signatures (user_id, key_id, target_user_id, target_device_id, signature)
			 values (?, ?, ?, ?, ?)`, mxid, fmt.Sprintf("ed25519:%s", device(index)), mxid, "",
			"aSignature"+fmt.Sprint(index)); err != nil {
			return err
		}
	}
	stream := int64(1)
	for _, dataType := range user.AccountData {
		if err := insert("account_data",
			`insert into account_data (user_id, account_data_type, stream_id, content) values (?, ?, ?, ?)`,
			mxid, dataType, stream, "{}"); err != nil {
			return err
		}
		stream++
	}
	for _, dataType := range user.RoomAccount {
		if err := insert("room_account_data",
			`insert into room_account_data (user_id, room_id, account_data_type, stream_id, content)
			 values (?, ?, ?, ?, ?)`, mxid, fmt.Sprintf("!room-%s:example.org", user.Localpart), dataType, stream, "{}"); err != nil {
			return err
		}
		stream++
	}
	room := "!backed:example.org"
	for index := 0; index < user.BackupVersions; index++ {
		version := int64(index + 1)
		if err := insert("e2e_room_keys_versions",
			`insert into e2e_room_keys_versions (user_id, version, algorithm, auth_data, deleted)
			 values (?, ?, ?, ?, 0)`, mxid, version, "m.megolm_backup.v1.aes-sha2",
			`{"public_key":"AAAA","signatures":{}}`); err != nil {
			return err
		}
	}
	if user.BackupVersions > 0 {
		for index := 0; index < user.BackupSessions; index++ {
			if err := insert("e2e_room_keys",
				`insert into e2e_room_keys (user_id, room_id, session_id, version, first_message_index,
				 forwarded_count, is_verified, session_data) values (?, ?, ?, 1, ?, 0, 0, ?)`,
				mxid, room, fmt.Sprintf("session%04d", index), index, `{"ciphertext":"encrypted"}`); err != nil {
				return err
			}
		}
	}
	for index := 0; index < user.Pushers; index++ {
		if err := insert("pushers",
			`insert into pushers (id, user_name, access_token, profile_tag, kind, app_id, app_display_name,
				device_display_name, pushkey, ts, lang, data, device_id)
			 values (?, ?, ?, '', 'http', 'im.vector.app.android', 'Element', 'phone', ?, ?, 'en', ?, ?)`,
			int64(100+index), mxid, int64(1+index), fmt.Sprintf("pushkey%02d", index),
			int64(1700000004000)+int64(index), `{"url":"https://push.example/_matrix/push/v1/notify"}`,
			device(index)); err != nil {
			return err
		}
	}
	for index := 0; index < user.PushRules; index++ {
		enabled := 1
		if err := insert("push_rules",
			`insert into push_rules (id, user_name, rule_id, priority_class, priority, conditions, actions,
				"default", enabled) values (?, ?, ?, 5, ?, '[]', '["notify"]', 0, ?)`,
			int64(200+index), mxid, fmt.Sprintf("custom.rule%d", index), int64(index), enabled); err != nil {
			return err
		}
		if err := insert("push_rules_enable",
			`insert into push_rules_enable (id, user_name, kind, enabled) values (?, ?, 'override', ?)`,
			int64(200+index), mxid, enabled); err != nil {
			return err
		}
	}
	for index := 0; index < user.Filters; index++ {
		userColumn, fullColumn := mxid, mxid
		if index%4 == 3 {
			// The old spelling: a localpart where the MXID would go, and no full_user_id.
			userColumn, fullColumn = user.Localpart, ""
		}
		if err := insert("user_filters",
			`insert into user_filters (user_id, filter_id, filter_json, full_user_id) values (?, ?, ?, ?)`,
			userColumn, fmt.Sprintf("%d", index), `{"room":{"timeline":{"limit":5}}}`, fullColumn); err != nil {
			return err
		}
	}
	for index := 0; index < user.Tokens; index++ {
		if err := insert("access_tokens",
			`insert into access_tokens (id, user_id, device_id, token, valid_until_ms, used)
			 values (?, ?, ?, ?, ?, 1)`, int64(300+index), mxid, device(index),
			fmt.Sprintf("sYnAPsEtOkEn%02d", index), int64(0)); err != nil {
			return err
		}
	}
	for index, address := range user.Threepids {
		if err := insert("user_threepids",
			`insert into user_threepids (user_id, medium, address, validated_at, added_at)
			 values (?, 'email', ?, ?, ?)`, mxid, address, int64(1700000005000), int64(1700000005000+index)); err != nil {
			return err
		}
	}
	return nil
}

// maxInt keeps a fixture honest when a count references another count that was left unset.
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// statement is one CREATE TABLE with the name it creates, so the fixture can skip tables
// by name without parsing the SQL twice.
type statement struct {
	table string
	sql   string
}

// synapseSchema is the part of Synapse's schema the importer reads, from the names in its
// own expected list. Only the columns the importer asks for are declared, plus the ones a
// real Synapse would have next to them: a fixture narrower than the real thing proves
// less than it looks like it does.
var synapseSchema = []statement{
	{"users", `create table users (
		name text primary key, password_hash text, creation_ts bigint, admin smallint default 0,
		deactivated smallint default 0, is_guest smallint default 0, user_type text, appservice_id text,
		consent_version text, shadow_banned boolean)`},
	{"schema_version", `create table schema_version (version bigint, upgraded boolean)`},
	{"stream_positions", `create table stream_positions (stream_name text, instance_name text, %COLUMN% bigint)`},
	{"profiles", `create table profiles (user_id text primary key, displayname text, avatar_url text)`},
	{"devices", `create table devices (
		user_id text, device_id text, display_name text, last_seen bigint, ip text, user_agent text,
		hidden boolean default false, primary key (user_id, device_id))`},
	{"e2e_device_keys_json", `create table e2e_device_keys_json (
		user_id text, device_id text, ts_added_ms bigint, key_json text, primary key (user_id, device_id))`},
	{"e2e_one_time_keys_json", `create table e2e_one_time_keys_json (
		user_id text, device_id text, key_id text, algorithm text, key_json text, uploaded_ts bigint,
		primary key (user_id, device_id, key_id))`},
	{"e2e_fallback_keys_json", `create table e2e_fallback_keys_json (
		user_id text, device_id text, algorithm text, key_id text, key_json text, used boolean default false,
		primary key (user_id, device_id, algorithm, key_id))`},
	{"e2e_cross_signing_keys", `create table e2e_cross_signing_keys (
		user_id text, keytype text, keydata text, stream_id bigint, primary key (user_id, keytype))`},
	{"e2e_cross_signing_signatures", `create table e2e_cross_signing_signatures (
		user_id text, key_id text, target_user_id text, target_device_id text, signature text,
		primary key (user_id, key_id, target_user_id, target_device_id))`},
	{"account_data", `create table account_data (
		user_id text, account_data_type text, stream_id bigint, content text,
		primary key (user_id, account_data_type))`},
	{"room_account_data", `create table room_account_data (
		user_id text, room_id text, account_data_type text, stream_id bigint, content text,
		primary key (user_id, room_id, account_data_type))`},
	{"e2e_room_keys_versions", `create table e2e_room_keys_versions (
		user_id text, version bigint, algorithm text, auth_data text, deleted smallint default 0,
		primary key (user_id, version))`},
	{"e2e_room_keys", `create table e2e_room_keys (
		user_id text, room_id text, session_id text, version bigint, first_message_index integer,
		forwarded_count integer, is_verified boolean, session_data text,
		primary key (user_id, room_id, session_id, version))`},
	{"pushers", `create table pushers (
		id bigint, user_name text, access_token bigint, profile_tag text, kind text, app_id text,
		app_display_name text, device_display_name text, pushkey text, ts bigint, lang text, data text,
		last_stream_ordering bigint, last_success bigint, failing_since bigint, device_id text)`},
	{"deleted_pushers", `create table deleted_pushers (user_name text, pushkey text, app_id text, ts bigint)`},
	{"push_rules", `create table push_rules (
		id bigint, user_name text, rule_id text, priority_class smallint, priority bigint,
		conditions text, actions text, "default" smallint, enabled smallint default 1,
		user_is_pending_delete smallint, account_disabled smallint, primary key (id))`},
	{"push_rules_enable", `create table push_rules_enable (
		id bigint, user_name text, kind text, enabled smallint, primary key (id, user_name, kind))`},
	// Synapse's user_filters carries both the old localpart column and the newer
	// full_user_id, and its real rows disagree about which one names the account. The
	// fixture reproduces that: every fourth filter is written the way an upgraded
	// installation left it, with only the localpart filled in.
	{"user_filters", `create table user_filters (
		user_id text, filter_id text, filter_json text, full_user_id text,
		primary key (user_id, filter_id))`},
	{"access_tokens", `create table access_tokens (
		id bigint primary key, user_id text, device_id text, token text, valid_until_ms bigint,
		puppets_user_id text, last_validated bigint, refresh_token_id bigint, used boolean)`},
	{"user_threepids", `create table user_threepids (
		user_id text, medium text, address text, validated_at bigint, added_at bigint)`},
	{"erased_users", `create table erased_users (user_id text primary key)`},
	{"device_lists_stream", `create table device_lists_stream (stream_id bigint, user_id text, device_id text)`},
	{"receipts_linearized", `create table receipts_linearized (
		stream_id bigint, room_id text, receipt_type text, user_id text, event_id text, thread_id text,
		data text, ts bigint)`},
	{"ignored_users", `create table ignored_users (ignorer_user_id text, ignored_user_id text)`},
	{"user_ips", `create table user_ips (user_id text, access_token text, device_id text, ip text,
		user_agent text, last_seen bigint)`},
	{"dehydrated_devices", `create table dehydrated_devices (user_id text, device_id text, device_data text)`},
}
