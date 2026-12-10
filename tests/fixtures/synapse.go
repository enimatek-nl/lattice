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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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
	// ForeignKeySigners are user ids of *other* homeservers that appear in the cross-signing
	// table. A source keeps those: it needed them to verify a signature, and what it cached is
	// not its own to hand to anybody. The importer has to leave them where they are.
	ForeignKeySigners []string
	// StreamPositionColumn is the name the source gives the position value in
	// stream_positions. Synapse has used stream_id and id; the fixture can say either, so
	// the importer is tested against both spellings rather than against the one that is in
	// fashion today. Empty means stream_id.
	StreamPositionColumn string
	// Media is the content the old server holds: the rows of local_media_repository and the files
	// under media_store, which Build writes in Synapse's own layout beside the database. Either
	// half can be left out on purpose - a row whose file is gone and a file no row names are both
	// things a real store contains, and an operator has to be told about each.
	Media []SynapseMedia
}

// SynapseMedia is one piece of content in the old server's store.
type SynapseMedia struct {
	MediaID string
	// Body is the file's bytes. An empty Body writes no file, which is how an avatar whose upload
	// outlived its content reads.
	Body string
	// ContentType is what the row claims; empty means the row says nothing and the importer has
	// to name the file from its own shape.
	ContentType string
	FileName    string
	// AgeDays is how long ago the upload happened, which is what -media recent decides on.
	AgeDays int
	// Quarantined writes the row a moderation action left behind. Such content never travels.
	Quarantined bool
	// NoRow leaves the table entry out: a file on disk that nothing describes.
	NoRow bool
	// URLCache marks the row as a preview the old server fetched for a link rather than something
	// one of its people uploaded; such content is not carried and says so under its own reason.
	URLCache bool
	// RefRoom, when set, adds an m.room.avatar to the room named whose URL points at this media,
	// which is what makes -media avatars pick it.
	RefRoom string
}

// SynapseUser is one account, described by the rows around it.
// ProfileSpellingKeyedByMXID is the older profiles spelling: user_id holds the MXID and there
// is no full_user_id value. Set SynapseUser.ProfileSpelling to it.
const ProfileSpellingKeyedByMXID = "keyed-by-mxid"

type SynapseUser struct {
	Localpart    string
	PasswordHash string
	Admin        bool
	Deactivated  bool
	Guest        bool
	CreatedMS    int64
	UserType     string
	DisplayName  string
	AvatarURL    string
	// Keys, when set, is the account's devices and key material: real ed25519 objects that
	// verify, the history a source keeps around a rotation, and the signatures it stores in
	// their own table. Devices and DeviceKeys are then read from the ring; the one-time and
	// fallback counts still say how many rows to write and land on the ring's devices.
	Keys *KeyRing
	// DomainOverride puts this account on another domain than the fixture's, which is what a
	// Synapse serving more than one looks like from the inside. An account of a domain this
	// server does not serve cannot be imported at all.
	DomainOverride string
	// TamperDeviceKey changes one byte of a device key object without touching the signature
	// over it, which is how a mangled import looks: an object that parses, and that no client
	// will accept.
	TamperDeviceKey bool
	// ProfileSpelling chooses how `profiles` names this account, because Synapse has disagreed
	// with itself about that. Empty is the shape a current server holds.
	ProfileSpelling string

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
	// BackupDeleted marks the lowest backup version as one the user threw away. A source leaves
	// the row and its sessions behind, which is exactly the pile an importer has to recognise.
	BackupDeleted bool
	// BackupAuthDataStale signs the backup's auth_data with the account's *first* master key,
	// which is what a backup made before a rotation and never re-signed looks like: complete, and
	// refused by every client that checks the signature.
	BackupAuthDataStale bool
	Pushers             int
	PushRules           int
	// PushGateway is the URL the fixture's pushers were registered against. A test that wants to
	// watch a notification arrive builds its source with the sink's address in it, which is the
	// only honest way to show that an imported pusher still reaches the endpoint the app chose.
	PushGateway string
	Filters     int
	Tokens      int
	// HiddenDevices counts Synapse's dehydrated sessions: rows in `devices` with hidden=1, which
	// the devices section leaves out and a live access token can still be attached to.
	HiddenDevices int
	Threepids     []string
	// Rooms are the channels this account belongs to, with just enough current state for the room
	// to be recognisable and speakable: create, join rules, power levels, history visibility, and
	// the membership events of who is in it. No timeline: a Synapse's history is not an attribute of
	// a user, and an importer that wrote some of it would be inventing what a room shows.
	Rooms []SynapseRoom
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
				// #nosec G202 -- names come from this file, never from the source database; mxids travel as parameters
				if _, err := db.Exec(`insert into stream_positions (stream_name, instance_name, "`+positionColumn+`") values (?, 'master', ?)`, name, position); err != nil {
					return err
				}
			}
		}
	}
	// Cross-signing positions climb across the whole database, the way one generator feeds
	// them: an account added later has the higher number, and that is what makes "the row with
	// the highest position" a meaningful question.
	position := int64(1)
	for _, user := range s.Accounts {
		if user.Keys != nil {
			user.Keys.AssignStreams(position)
			position += int64(len(user.Keys.CrossSigningKeys()))
		}
	}
	for _, user := range s.Accounts {
		if err := buildUser(db, skip, domain, user); err != nil {
			return err
		}
		if s.DeviceListStream > 0 && !skip["device_lists_stream"] {
			if _, err := db.Exec(`insert into device_lists_stream (stream_id, user_id, device_id) values (?, ?, ?)`,
				s.DeviceListStream, userMXID(domain, user), "DEV00"); err != nil {
				return err
			}
		}
	}
	// What the source cached about other servers' users: rows of the same shape, with ids that
	// are not this server's to serve.
	if !skip["e2e_cross_signing_keys"] {
		for _, foreign := range s.ForeignKeySigners {
			if _, err := db.Exec(`insert into e2e_cross_signing_keys (user_id, keytype, keydata, stream_id)
				values (?, 'master', ?, ?)`, foreign,
				fmt.Sprintf(`{"user_id":%q,"usage":["master"],"keys":{},"signatures":{}}`, foreign), position); err != nil {
				return err
			}
			position++
		}
	}
	return buildMedia(db, absolute, skip, domain, s.Media)
}

// urlCache renders the url_cache column: an integer for a preview, NULL for an upload.
func urlCache(item SynapseMedia) any {
	if item.URLCache {
		return int64(1)
	}
	return nil
}

// MediaStorePath is the directory Build writes a fixture's content into, so that a test names one
// path and gets both halves of a content store: the rows and the files.
func MediaStorePath(dbPath string) string {
	absolute, err := filepath.Abs(dbPath)
	if err != nil {
		return filepath.Join(filepath.Dir(dbPath), "media_store")
	}
	return filepath.Join(filepath.Dir(absolute), "media_store")
}

// buildMedia writes the content store: one row per piece in local_media_repository and the bytes
// under media_store/local_content, in the layout a Synapse uses - the id split into
// id[0:2]/id[2:4]/id[4:] - because an importer that reads a tidier tree than the one it will meet
// has proven nothing.
func buildMedia(db *sql.DB, dbPath string, skip map[string]bool, domain string, media []SynapseMedia) error {
	if len(media) == 0 {
		return nil
	}
	store := filepath.Join(MediaStorePath(dbPath), "local_content")
	for index, item := range media {
		if item.MediaID == "" {
			return fmt.Errorf("fixture media %d has no media id", index)
		}
		if !item.NoRow {
			quarantine := any(nil)
			if item.Quarantined {
				quarantine = "@moderator:" + domain
			}
			created := time.Now().Add(-time.Duration(item.AgeDays) * 24 * time.Hour).UnixMilli()
			if err := execIf(db, skip, "local_media_repository", `insert into local_media_repository (media_id, media_type, media_length,
				created_ts, upload_name, user_id, quarantined_by, url_cache, safe_from_quarantine)
				values (?, ?, ?, ?, ?, ?, ?, ?, 0)`,
				item.MediaID, item.ContentType, int64(len(item.Body)), created, item.FileName,
				fmt.Sprintf("@owner:%s", domain), quarantine, urlCache(item)); err != nil {
				return err
			}
		}
		if item.Body == "" {
			continue // the row outlived its bytes, which is a case of its own
		}
		id := item.MediaID
		parts := []string{id}
		switch {
		case len(id) > 4:
			parts = []string{id[:2], id[2:4], id[4:]}
		case len(id) > 2:
			parts = []string{id[:2], id[2:]}
		}
		directory := filepath.Join(append([]string{store}, parts[:len(parts)-1]...)...)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, parts[len(parts)-1]), []byte(item.Body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// userMXID is the account's id, on the fixture's domain unless the test put it somewhere else.
func userMXID(domain string, user SynapseUser) string {
	if user.DomainOverride != "" {
		return fmt.Sprintf("@%s:%s", user.Localpart, user.DomainOverride)
	}
	return fmt.Sprintf("@%s:%s", user.Localpart, domain)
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
	mxid := userMXID(domain, user)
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
	switch user.ProfileSpelling {
	case ProfileSpellingKeyedByMXID:
		// The older installation: no full_user_id, and the MXID in user_id.
		if err := insert("profiles",
			`insert into profiles (user_id, displayname, avatar_url) values (?, ?, ?)`,
			mxid, user.DisplayName, user.AvatarURL); err != nil {
			return err
		}
	default:
		// The shape measured on a live schema-95 source: localpart in user_id, MXID in
		// full_user_id. Writing the MXID into user_id here would let an importer that only
		// reads user_id pass every test while finding nothing on a real server.
		if err := insert("profiles",
			`insert into profiles (user_id, displayname, avatar_url, full_user_id) values (?, ?, ?, ?)`,
			user.Localpart, user.DisplayName, user.AvatarURL, mxid); err != nil {
			return err
		}
	}

	// The account's devices, from the key ring when the test gave it real key material and from
	// the plain counts otherwise. Both end up as the same rows, so what is written does not
	// depend on which kind of fixture asked for it.
	identities := []DeviceRow{}
	if user.Keys != nil {
		identities = user.Keys.Devices()
	} else {
		for index := 0; index < user.Devices; index++ {
			identities = append(identities, DeviceRow{
				DeviceID: deviceID(index), DisplayName: fmt.Sprintf("device %d", index),
				LastSeenMS: int64(1700000000000) + int64(index),
			})
		}
	}
	for _, row := range identities {
		hidden := 0
		if row.Hidden {
			hidden = 1
		}
		if err := insert("devices", `insert into devices (user_id, device_id, display_name, last_seen, ip, user_agent, hidden)
			values (?, ?, ?, ?, ?, ?, ?)`, mxid, row.DeviceID, row.DisplayName, row.LastSeenMS,
			"203.0.113.7", "FixtureClient/1.0", hidden); err != nil {
			return err
		}
	}
	// Dehydrated sessions, beside the real ones: Synapse keeps these with hidden=1, the devices
	// section leaves them out, and an access token can still be live on one.
	for index := 0; index < user.HiddenDevices; index++ {
		if err := insert("devices", `insert into devices (user_id, device_id, display_name, last_seen,
			ip, user_agent, hidden) values (?, ?, ?, ?, ?, ?, 1)`, mxid, hiddenDeviceID(index),
			"Backup of a phone", int64(1700000009000)+int64(index), "203.0.113.9",
			"FixtureClient/1.0"); err != nil {
			return err
		}
	}

	objects := []DeviceKeyRow{}
	if user.Keys != nil {
		objects = user.Keys.DeviceKeys()
	} else {
		for index := 0; index < user.DeviceKeys; index++ {
			id := deviceID(index)
			objects = append(objects, DeviceKeyRow{DeviceID: id, AddedMS: int64(1700000001000) + int64(index),
				JSON: fmt.Sprintf(`{"user_id":%q,"device_id":%q,`+
					`"keys":{"curve25519:%s":"AwXhGPI+8sj1Xb9n8Jz1oTbF5Ux3lPzUv0aQe0c9Y1k","ed25519:%s":"nJ4eN+2cE1lPz0lU1lP0kQ3lPz0lU1lP0kQ3lP0"},`+
					`"signatures":{}}`, mxid, id, id, id)})
		}
	}
	if user.TamperDeviceKey && len(objects) > 0 {
		// One byte of the key material changed after the signature was made over it. The
		// object still parses, which is what makes this worth a fixture: the failure a client
		// hits is not a parse error, it is a key nobody can vouch for.
		objects[0].JSON = tamper(objects[0].JSON)
	}
	for _, key := range objects {
		if err := insert("e2e_device_keys_json",
			`insert into e2e_device_keys_json (user_id, device_id, ts_added_ms, key_json) values (?, ?, ?, ?)`,
			mxid, key.DeviceID, key.AddedMS, key.JSON); err != nil {
			return err
		}
	}

	// The one-time pool and the fallback keys. With a key ring these are objects the device
	// actually signed, because that is what the real table holds and what a client can verify.
	oneTime, fallbacks := []placeholderKey{}, []placeholderKey{}
	if user.Keys != nil {
		for _, row := range user.Keys.OneTimeRows(user.OneTimeKeys) {
			oneTime = append(oneTime, placeholderKey{device: row.DeviceID, keyID: row.KeyID,
				algorithm: row.Algorithm, json: row.JSON, ts: row.StoredMS})
		}
		for _, row := range user.Keys.FallbackRows(user.FallbackKeys, user.FallbackUsed) {
			fallbacks = append(fallbacks, placeholderKey{device: row.DeviceID, keyID: row.KeyID,
				algorithm: row.Algorithm, json: row.JSON, ts: row.StoredMS, used: row.Used})
		}
	} else {
		for index := 0; index < user.OneTimeKeys; index++ {
			oneTime = append(oneTime, placeholderKey{device: onDevice(user, index), keyID: fmt.Sprintf("signed_curve25519:AAAAAg%02d", index),
				algorithm: "signed_curve25519", json: `{"key":"+XT8lPz0lU1lP0kQ3lP0kQ3lPz0lU1lP0kQ3lP0","signatures":{}}`,
				ts: int64(1700000002000) + int64(index)})
		}
		for index := 0; index < user.FallbackKeys; index++ {
			fallbacks = append(fallbacks, placeholderKey{device: onDevice(user, index), keyID: fmt.Sprintf("AAAAAA%02d", index),
				algorithm: "signed_curve25519", json: `{"key":"fallback","signatures":{}}`,
				ts: int64(1700000002000) + int64(index), used: index < user.FallbackUsed})
		}
	}
	for _, row := range oneTime {
		if err := insert("e2e_one_time_keys_json",
			`insert into e2e_one_time_keys_json (user_id, device_id, key_id, algorithm, key_json, uploaded_ts)
			 values (?, ?, ?, ?, ?, ?)`, mxid, row.device, row.keyID, row.algorithm, row.json, row.ts); err != nil {
			return err
		}
	}
	for _, row := range fallbacks {
		used := 0
		if row.used {
			used = 1
		}
		if err := insert("e2e_fallback_keys_json",
			`insert into e2e_fallback_keys_json (user_id, device_id, algorithm, key_id, key_json, used)
			 values (?, ?, ?, ?, ?, ?)`, mxid, row.device, row.algorithm, row.keyID, row.json, used); err != nil {
			return err
		}
	}
	if user.Keys != nil {
		// Every rotation as its own row, and the signatures in their own table: the two shapes
		// an importer has to read correctly, and cannot unless the fixture holds them.
		for _, row := range user.Keys.CrossSigningKeys() {
			if err := insert("e2e_cross_signing_keys",
				`insert into e2e_cross_signing_keys (user_id, keytype, keydata, stream_id) values (?, ?, ?, ?)`,
				mxid, row.Usage, row.JSON, row.Stream); err != nil {
				return err
			}
		}
		for _, row := range user.Keys.Signatures() {
			if err := insert("e2e_cross_signing_signatures",
				`insert into e2e_cross_signing_signatures (user_id, key_id, target_user_id, target_device_id, signature)
				 values (?, ?, ?, ?, ?)`, row.SignerUserID, row.SignerKeyID, row.TargetUserID,
				row.TargetDeviceID, row.Signature); err != nil {
				return err
			}
		}
	} else {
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
				 values (?, ?, ?, ?, ?)`, mxid, fmt.Sprintf("ed25519:%s", deviceID(index)), mxid, "",
				"aSignature"+fmt.Sprint(index)); err != nil {
				return err
			}
		}
	}
	stream := int64(1)
	for _, dataType := range user.AccountData {
		if err := insert("account_data",
			`insert into account_data (user_id, account_data_type, stream_id, content) values (?, ?, ?, ?)`,
			mxid, dataType, stream, accountDataContent(dataType)); err != nil {
			return err
		}
		stream++
	}
	for _, dataType := range user.RoomAccount {
		if err := insert("room_account_data",
			`insert into room_account_data (user_id, room_id, account_data_type, stream_id, content)
			 values (?, ?, ?, ?, ?)`, mxid, fmt.Sprintf("!room-%s:example.org", user.Localpart), dataType,
			stream, accountDataContent(dataType)); err != nil {
			return err
		}
		stream++
	}
	room := "!backed:example.org"
	// A backup's auth_data carries the master key's signature over it, and a client checks that
	// signature before it restores anything. A fixture with `"signatures":{}` could not test the
	// one thing that ties this section to the keys section.
	authData := `{"algorithm":"m.megolm_backup.v1.aes-sha2","public_key":"AAAA","signatures":{}}`
	if user.Keys != nil {
		authData = user.Keys.BackupAuthData()
		if user.BackupAuthDataStale {
			authData = user.Keys.StaleBackupAuthData()
		}
	}
	for index := 0; index < user.BackupVersions; index++ {
		version := int64(index + 1)
		deleted := 0
		if user.BackupDeleted && index == 0 {
			deleted = 1
		}
		if err := insert("e2e_room_keys_versions",
			`insert into e2e_room_keys_versions (user_id, version, algorithm, auth_data, deleted)
			 values (?, ?, ?, ?, ?)`, mxid, version, "m.megolm_backup.v1.aes-sha2", authData, deleted); err != nil {
			return err
		}
	}
	if user.BackupVersions > 0 {
		// Sessions spread over the versions, because a source holds several and a deleted one
		// keeps its sessions: an importer that reads only the newest backup would silently drop
		// the rest, and one that reads everything would resurrect a discarded one.
		for index := 0; index < user.BackupSessions; index++ {
			version := int64(index%user.BackupVersions) + 1
			roomID := fmt.Sprintf("%s%d", room, index%2)
			if err := insert("e2e_room_keys",
				`insert into e2e_room_keys (user_id, room_id, session_id, version, first_message_index,
				 forwarded_count, is_verified, session_data) values (?, ?, ?, ?, ?, 0, 0, ?)`,
				mxid, roomID, fmt.Sprintf("session%04d", index), version, index,
				fmt.Sprintf(`{"ciphertext":"encrypted-%04d"}`, index)); err != nil {
				return err
			}
		}
	}
	gateway := user.PushGateway
	if gateway == "" {
		gateway = "https://push.example/_matrix/push/v1/notify"
	}
	// Pushers in the shapes a real source holds: one ordinary endpoint, one the person switched
	// off, one whose device is gone, one that names an access token instead of a device, and one
	// whose token is nowhere to be found. Each deserves a different answer, and five identical rows
	// would let the importer give one of them to all five.
	for index := 0; index < user.Pushers; index++ {
		enabled, device, token := 1, deviceID(index%4), int64(0)
		app, name, lang := "im.vector.app.android", "Element X", "en"
		switch index % 5 {
		case 1:
			enabled = 0
		case 2:
			device = "GONEDEV9"
		case 3:
			device, token = "", int64(300+index/5)
		case 4:
			device, token = "", int64(999999)
			app, name, lang = "net.oele.smaltino", "smaltino", "nl"
		}
		if err := insert("pushers",
			`insert into pushers (id, user_name, access_token, profile_tag, kind, app_id, app_display_name,
				device_display_name, pushkey, ts, lang, data, enabled, device_id)
			 values (?, ?, ?, '', 'http', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			int64(100+index), mxid, token, app, name, fmt.Sprintf("phone %d", index),
			fmt.Sprintf("pushkey%02d", index), int64(1700000004000)+int64(index), lang,
			fmt.Sprintf(`{"url":%q,"format":"event_id_only"}`, gateway), enabled, device); err != nil {
			return err
		}
	}
	for index := 0; index < 2; index++ {
		if err := insert("deleted_pushers",
			`insert into deleted_pushers (stream_id, user_id, app_id, pushkey, ts)
			 values (?, ?, ?, ?, ?)`, int64(90+index), mxid, "im.vector.app.android",
			fmt.Sprintf("gonekey%02d", index), int64(1700000004500)+int64(index)); err != nil {
			return err
		}
	}
	for index := 0; index < user.PushRules; index++ {
		rule := pushRuleFixture(index)
		if err := insert("push_rules",
			`insert into push_rules (id, user_name, rule_id, priority_class, priority, conditions, actions)
			 values (?, ?, ?, ?, ?, ?, ?)`, int64(200+index), mxid, rule.Path, rule.Class,
			rule.Priority, rule.Conditions, rule.Actions); err != nil {
			return err
		}
		// The switch is its own row, keyed by the same path, and it is only written when somebody
		// touched the rule: absence is what "enabled" means, and a fixture that always writes one
		// cannot show what an importer makes of a rule nobody ever touched.
		if rule.HasSwitch {
			if err := insert("push_rules_enable",
				`insert into push_rules_enable (id, user_name, rule_id, enabled) values (?, ?, ?, ?)`,
				int64(200+index), mxid, rule.Path, rule.Enabled); err != nil {
				return err
			}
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
	// Tokens in the shapes a real source holds, plus the ones a real source hides: an expired row,
	// a puppeted row, a token on a dehydrated device, and a token whose device is nowhere in the
	// database. Each deserves a different decision, and five identical rows would let the importer
	// make one of them for all five.
	for index := 0; index < user.Tokens; index++ {
		tokenID := int64(300 + index)
		device, expiry, puppet, refresh := deviceID(index%4), int64(0), "", int64(0)
		switch index % 5 {
		case 1:
			expiry = int64(1700000001000) // long past
		case 2:
			puppet = "@victim:elsewhere.example"
		case 3:
			device = hiddenDeviceID(0)
		case 4:
			device = "NEWDIV9"
			expiry = time.Now().Add(10 * 365 * 24 * time.Hour).UnixMilli()
			refresh = tokenID
			if err := insert("refresh_tokens",
				`insert into refresh_tokens (id, user_id, device_id, token, next_token_id, expiry_ts,
					ultimate_session_expiry_ts) values (?, ?, ?, ?, 0, ?, ?)`,
				tokenID, mxid, device, fmt.Sprintf("rEfrEsHTOkEn%02d", index),
				time.Now().Add(time.Hour).UnixMilli(), time.Now().Add(24*time.Hour).UnixMilli()); err != nil {
				return err
			}
		}
		if err := insert("access_tokens",
			`insert into access_tokens (id, user_id, device_id, token, valid_until_ms, puppets_user_id,
				refresh_token_id, used) values (?, ?, ?, ?, ?, ?, ?, 1)`,
			tokenID, mxid, device, fmt.Sprintf("sYnAPsEtOkEn%02d", index), expiry, puppet,
			refresh); err != nil {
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
	if err := writeRooms(db, skip, domain, mxid, user); err != nil {
		return err
	}
	return nil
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
	// `profiles` is the table that changed shape when Synapse moved from localpart keys to MXIDs:
	// a current installation keeps the localpart in user_id and the MXID in full_user_id, an
	// upgraded one may have left full_user_id empty for rows it never rewrote. The importer has
	// to read all three, so the fixture writes all three (see SynapseUser.ProfileSpelling).
	{"profiles", `create table profiles (user_id text primary key, displayname text, avatar_url text,
		full_user_id text)`},
	{"devices", `create table devices (
		user_id text, device_id text, display_name text, last_seen bigint, ip text, user_agent text,
		hidden boolean default false, primary key (user_id, device_id))`},
	{"refresh_tokens", `create table refresh_tokens (
		id bigint primary key, user_id text, device_id text, token text, next_token_id bigint,
		expiry_ts bigint, ultimate_session_expiry_ts bigint)`},
	{"e2e_device_keys_json", `create table e2e_device_keys_json (
		user_id text, device_id text, ts_added_ms bigint, key_json text, primary key (user_id, device_id))`},
	{"e2e_one_time_keys_json", `create table e2e_one_time_keys_json (
		user_id text, device_id text, key_id text, algorithm text, key_json text, uploaded_ts bigint,
		primary key (user_id, device_id, key_id))`},
	{"e2e_fallback_keys_json", `create table e2e_fallback_keys_json (
		user_id text, device_id text, algorithm text, key_id text, key_json text, used boolean default false,
		primary key (user_id, device_id, algorithm, key_id))`},
	// The position belongs in the key, because a source keeps every rotation as its own row:
	// measured on a real Synapse, 100 rows for 23 users and 48 of them superseded. A fixture
	// keyed on (user_id, keytype) could not hold that, and the importer's "which of these is
	// the key the account has?" would go untested.
	{"e2e_cross_signing_keys", `create table e2e_cross_signing_keys (
		user_id text, keytype text, keydata text, stream_id bigint, primary key (user_id, keytype, stream_id))`},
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
	// The push tables as Synapse 1.165 has them, read off the installation to export from: the
	// account column is user_name, a rule's identity is a path of scope/kind/id, and the rule
	// table holds neither a default marker nor an enabled flag - the switch lives beside it.
	{"pushers", `create table pushers (
		id bigint, user_name text, access_token bigint, profile_tag text, kind text, app_id text,
		app_display_name text, device_display_name text, pushkey text, ts bigint, lang text, data text,
		last_stream_ordering bigint, last_success bigint, failing_since bigint, enabled boolean,
		device_id text, instance_name text)`},
	{"deleted_pushers", `create table deleted_pushers (
		stream_id bigint, user_id text, app_id text, pushkey text, ts bigint, instance_name text)`},
	{"push_rules", `create table push_rules (
		id bigint, user_name text, rule_id text, priority_class smallint, priority bigint,
		conditions text, actions text, primary key (id))`},
	{"push_rules_enable", `create table push_rules_enable (
		id bigint, user_name text, rule_id text, enabled smallint,
		primary key (id, user_name, rule_id))`},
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
	// The rooms tables. `local_current_membership` is Synapse's per-(user, room) answer to "are
	// they in it", including rooms whose state it no longer keeps; `current_state_events` names the
	// event of each state key and the bytes live in `event_json`, which is why an importer reads a
	// join and not a table.
	{"rooms", `create table rooms (room_id text primary key, is_public boolean, has_auth_chain_index boolean,
		has_event_stream boolean, created_at bigint, room_version text)`},
	{"current_state_events", `create table current_state_events (room_id text, type text, state_key text,
		event_id text, membership text)`},
	{"event_json", `create table event_json (event_id text primary key, room_id text, internalized boolean,
		type text, json text)`},
	{"local_current_membership", `create table local_current_membership (user_id text, room_id text,
		membership text, event_id text)`},
	{"room_memberships", `create table room_memberships (event_id text primary key, user_id text,
		sender text, room_id text, membership text, local_membership text, stream_id bigint,
		sent_ts bigint)`,
	},
	// The timeline. `events` is the ordered list of everything a server has seen and `event_json`
	// the bytes: the two tables a conversation lives in, where the state tables above only say what
	// a room looks like now. A fixture without this table cannot show what a windowed history
	// import does, nor what it leaves alone.
	{"events", `create table events (event_id text primary key, type text, room_id text,
		sender text, origin_server_ts bigint, state_key text, topological_ordering bigint,
		stream_ordering bigint, depth bigint, outlier boolean, contains_url boolean,
		instance_name text, rejection_reason text, unsigned text, edited boolean,
		processed boolean, unrecognized_keys text)`,
	},
	// The database half of the content store: what was uploaded, of what type, and whether it was
	// quarantined. The bytes are files, which Build writes into a media_store directory beside the
	// database so that a test can name one path and get both halves.
	{"local_media_repository", `create table local_media_repository (media_id text primary key,
		media_type text, media_length bigint, created_ts bigint, upload_name text, user_id text,
		quarantined_by text, url_cache bigint, safe_from_quarantine boolean)`,
	},
}

// deviceID names a fixture device the way the counts do: DEV00, DEV01, ...
func deviceID(index int) string { return fmt.Sprintf("DEV%02d", index) }

// hiddenDeviceID names a dehydrated session: a device row Synapse keeps and nobody types on.
func hiddenDeviceID(index int) string { return fmt.Sprintf("DEHYDR%02d", index) }

// tamper changes the curve25519 half of a device key object, leaving the signature over it
// alone.
func tamper(object string) string {
	decoded := mustDecode(object)
	keys, _ := decoded["keys"].(map[string]any)
	for id, value := range keys {
		if !strings.HasPrefix(id, "curve25519:") {
			continue
		}
		if encoded, ok := value.(string); ok && len(encoded) > 4 {
			keys[id] = "AA" + encoded[2:]
		}
		break
	}
	changed, err := marshalUnescaped(decoded)
	if err != nil {
		panic(fmt.Sprintf("fixtures: re-encoding a tampered key object: %v", err))
	}
	return changed
}

// placeholderKey is one row of a source's one-time or fallback key table.
type placeholderKey struct {
	device    string
	keyID     string
	algorithm string
	json      string
	ts        int64
	used      bool
}

// onDevice spreads the plain fixture's key rows over the account's devices.
func onDevice(user SynapseUser, index int) string {
	if user.Devices > 0 {
		return deviceID(index % user.Devices)
	}
	return deviceID(0)
}

// accountDataContent is what a source stores for one account data type. The types that hold an
// encrypted secret get the shape a real one has, because the import has to carry those bytes
// unchanged - a fixture of `{}` for all of them would prove nothing about a ciphertext that came
// back re-encoded.
func accountDataContent(dataType string) string {
	switch {
	case strings.HasPrefix(dataType, "m.secret_storage.key."):
		return `{"algorithm":"m.secret_storage.v1.aes-sha2","iv":"000102030405060708090a0b0c0d0e0f",` +
			`"ciphertext":"Aqk1uJPmWnw2ZD3Uv9xw6g","name":"Fixture recovery key"}`
	case dataType == "m.megolm_backup.v1", strings.HasPrefix(dataType, "m.cross_signing."):
		return fmt.Sprintf(`{"encrypted":{%q:{"init_vector":"AAAAAAAAAAAAAAAAAAAAAA",`+
			`"ciphertext":"E2lU4dLmGXqN3w9n0V3xmg","mac":"9f8e7d6c5b4a39281706f5e4d3c2b1a0"}}}`, dataType)
	case dataType == "m.ignored_user_list":
		return `{"ignored_users":{"@spammer:elsewhere.example":{}}}`
	case dataType == "m.direct":
		return `{"@friend:elsewhere.example":["!room:elsewhere.example"]}`
	default:
		return fmt.Sprintf(`{"fixture":%q}`, dataType)
	}
}

// AccountDataContent is the exported question behind accountDataContent, for a test that wants to
// compare the bytes an import carried over.
func AccountDataContent(dataType string) string { return accountDataContent(dataType) }

// PushRuleFixture is one rule as a source stores it.
type PushRuleFixture struct {
	Path       string
	Class      int64
	Priority   int64
	Actions    string
	Conditions string
	// HasSwitch says whether the push_rules_enable row is written at all. Absence means enabled, so
	// a fixture that always writes one cannot ask what an importer does with a rule nobody touched.
	HasSwitch bool
	Enabled   int
}

// pushRuleFixture cycles through the shapes a real Synapse 1.165 was found to hold: room mutes, a
// content rule the person turned off, one of this server's own default rules carrying nothing but
// a switch, a rule with neither a match nor an action, and a rule of a kind nobody evaluates. The
// last two are the ones an importer must not write, and the one before them is the one it must not
// rewrite.
func pushRuleFixture(index int) PushRuleFixture {
	switch index % 6 {
	case 1:
		return PushRuleFixture{
			Path: fmt.Sprintf("global/content/@annoying%d:elsewhere.example", index), Class: 40,
			Priority:   int64(index),
			Actions:    `["dont_notify"]`,
			Conditions: fmt.Sprintf(`[{"kind":"event_match","key":"sender","pattern":"@annoying%d:elsewhere.example"}]`, index),
			HasSwitch:  true, Enabled: 0,
		}
	case 2:
		// A row about a rule this server also seeds, carrying `[]` in both JSON columns: that is
		// what a real Synapse leaves behind when somebody only touched the switch. Copying those
		// two columns as a definition replaces a rule with conditions and actions by one with
		// neither, and a rule without conditions matches every event.
		return PushRuleFixture{Path: "global/override/.m.rule.reaction", Class: -1,
			Priority: int64(index), Actions: "[]", Conditions: "[]", HasSwitch: true, Enabled: 0}
	case 3:
		// The other spelling of nothing: empty columns on a rule nobody evaluates a default of.
		// As an override rule with no conditions it would match every event, so writing it can
		// silence every rule standing behind it.
		return PushRuleFixture{Path: fmt.Sprintf("global/override/.m.rule.empty%d", index),
			Class: -1, Priority: int64(index)}
	case 4:
		return PushRuleFixture{Path: fmt.Sprintf("global/nonsense/rule%d", index), Class: 5,
			Priority: int64(index), Actions: `["notify"]`, Conditions: `[]`, HasSwitch: true, Enabled: 1}
	case 5:
		// The no-op: a rule this server also defines, switched the way it already is, whose JSON
		// columns hold `[]`. Real rows of this shape exist, and the right answer to them is "nothing".
		return PushRuleFixture{Path: "global/underride/.m.rule.encrypted", Class: -1,
			Priority: int64(index), Actions: "[]", Conditions: "[]", HasSwitch: true, Enabled: 1}
	default:
		room := fmt.Sprintf("!muted%d:example.org", index)
		return PushRuleFixture{
			Path: "global/room/" + room, Class: 3, Priority: int64(index),
			Actions:    `["dont_notify"]`,
			Conditions: fmt.Sprintf(`[{"kind":"event_match","key":"room_id","pattern":%q}]`, room),
		}
	}
}

// SynapseRoom is a channel one account belongs to. A fixture room carries the state that makes a
// room a room to a client and to this server: who made it, who may join, who may speak, what the
// history rule is, and who is in it. Deliberately absent: a timeline. A Synapse's message history
// is not an attribute of a user, and the import plan says so; a fixture that invented some would
// test the importer against a shape no source has.
type SynapseRoom struct {
	ID      string
	Version string // default "10", so event ids are the readable kind
	Name    string
	// Members are the *other* users in the room, joined. A room with nobody else in it cannot show
	// the thing that matters: that a server which does not know the peers has nobody to send to.
	Members []string
	// Membership is how this account stands: join (the default), invite, or leave.
	Membership string
	// Encrypted adds m.room.encryption, the flag a client reads before it will send a plain event.
	Encrypted bool
	// NoState leaves the room with a membership row and no state at all - the room a source lists
	// but cannot speak for, which the section has to report rather than silently skip.
	NoState bool
	// Forgotten is the person having asked the old server to forget the room, which a migration
	// should honour rather than undo.
	Forgotten bool
	// Avatar names a media id this room's m.room.avatar points at, which is what a content import
	// looks for when it is told to carry the pictures a person would notice.
	Avatar string
	// Messages writes that many m.room.message events into the room's timeline, dated within the
	// last hour: the conversation a windowed import is meant to carry.
	Messages int
	// OldMessages writes that many messages dated two years back, so that a window has something
	// to exclude and the test can tell a filter from a copy.
	OldMessages int
}

// writeRooms writes one account's rooms: the room row, the current state as both an event and a
// state entry, and the memberships. The event ids come out of the fixture rather than out of a
// signature, which is honest for a fixture and enough for an importer: the ids it reads are the
// ones the source's own column names, because a room version 11 or 12 carries no id inside the
// object at all.
func writeRooms(db *sql.DB, skip map[string]bool, domain, mxid string, user SynapseRoomOwner) error {
	rooms := user.rooms()
	if len(rooms) == 0 || skip["local_current_membership"] {
		return nil
	}
	ownMembership := func(room SynapseRoom) string {
		if room.Membership == "" {
			return "join"
		}
		return room.Membership
	}
	for index, room := range rooms {
		roomID := room.ID
		if roomID == "" {
			roomID = fmt.Sprintf("!fixture%02d%s:%s", index, mxid[1:4], domain)
		}
		version := room.Version
		if version == "" {
			version = "10"
		}
		members := append([]string{mxid}, room.Members...)
		if err := execIf(db, skip, "rooms", `insert into rooms (room_id, is_public, has_auth_chain_index,
			has_event_stream, created_at, room_version) values (?, ?, 1, 1, ?, ?)`,
			roomID, ownMembership(room) == "join", int64(1600000000000)+int64(index), version); err != nil {
			return err
		}
		if room.NoState {
			// The room the source lists and cannot describe: membership only.
			if err := writeMembershipRows(db, skip, roomID, mxid, ownMembership(room),
				fmt.Sprintf("$mem%02dnone", index), int64(1700000100000)+int64(index)); err != nil {
				return err
			}
			if room.Forgotten {
				// Newer Synapses keep "forgotten" elsewhere; the importer probes, and this fixture
				// says it through the same absence the real table would.
				continue
			}
			continue
		}
		creator := mxid
		if len(room.Members) > 0 {
			creator = room.Members[0] // somebody else made the room; this account is a guest in it
		}
		state := []struct {
			typ      string
			key      string
			content  map[string]any
			sender   string
			memberOf string
		}{
			{"m.room.create", "", map[string]any{"creator": creator, "room_version": version}, creator, ""},
			{"m.room.join_rules", "", map[string]any{"join_rule": "public"}, creator, ""},
			{"m.room.power_levels", "", map[string]any{
				"users": powerMap(members, creator), "users_default": 0, "events_default": 0,
				"state_default": 50, "ban": 50, "kick": 50, "redact": 50, "invite": 0}, creator, ""},
			{"m.room.history_visibility", "", map[string]any{"history_visibility": "shared"}, creator, ""},
		}
		if room.Name != "" {
			state = append(state, struct {
				typ      string
				key      string
				content  map[string]any
				sender   string
				memberOf string
			}{"m.room.name", "", map[string]any{"name": room.Name}, creator, ""})
		}
		if room.Encrypted {
			state = append(state, struct {
				typ      string
				key      string
				content  map[string]any
				sender   string
				memberOf string
			}{"m.room.encryption", "", map[string]any{
				"algorithm": "m.megolm.v1.aes-sha2", "rotation_period_ms": 604800000, "rotation_msgs_before_abort": 100},
				creator, ""})
		}
		if room.Avatar != "" {
			// The URL is what a content import reads: an avatar whose bytes live on the old server
			// under a name the room's state already carries.
			state = append(state, struct {
				typ      string
				key      string
				content  map[string]any
				sender   string
				memberOf string
			}{"m.room.avatar", "", map[string]any{
				"url": fmt.Sprintf("mxc://%s/%s", domain, room.Avatar), "info": map[string]any{
					"w": 96, "h": 96, "mimetype": "image/png", "size": 68}}, creator, ""})
		}
		createID := fmt.Sprintf("$create%02d", index)
		depth := int64(1)
		for position, entry := range state {
			eventID := fmt.Sprintf("$state%02d%02d", index, position)
			ts := int64(1700000200000) + int64(position)
			if err := writeStateEvent(db, skip, roomID, version, eventID, entry.typ, entry.key,
				entry.sender, entry.content, ts, depth, createID, position == 0); err != nil {
				return err
			}
			depth++
		}
		for memberIndex, member := range members {
			membership := "join"
			if member == mxid {
				membership = ownMembership(room)
			}
			eventID := fmt.Sprintf("$member%02d%02d", index, memberIndex)
			ts := int64(1700000300000) + int64(memberIndex)
			if err := writeStateEvent(db, skip, roomID, version, eventID, "m.room.member", member,
				member, map[string]any{"membership": membership}, ts, depth, createID, false); err != nil {
				return err
			}
			depth++
			if member == mxid {
				if err := writeMembershipRows(db, skip, roomID, mxid, membership, eventID, ts); err != nil {
					return err
				}
			}
		}
		// The conversation. A state event describes what a room is; these are the things people
		// said in it, which is the half a takeover leaves behind unless it is carried on purpose.
		now := time.Now().UnixMilli()
		for message := 0; message < room.Messages; message++ {
			stream := int64(900000 + message)
			if err := writeTimelineEvent(db, skip, roomID, version,
				fmt.Sprintf("$msg%02d%02d", index, message), "m.room.message", nil, mxid,
				map[string]any{"msgtype": "m.text", "body": fmt.Sprintf("carried message %d", message)},
				now-int64(60000-message*100), int64(20+message), stream, int64(20+message), false); err != nil {
				return err
			}
		}
		for message := 0; message < room.OldMessages; message++ {
			stream := int64(800000 + message)
			if err := writeTimelineEvent(db, skip, roomID, version,
				fmt.Sprintf("$old%02d%02d", index, message), "m.room.message", nil, mxid,
				map[string]any{"msgtype": "m.text", "body": fmt.Sprintf("two years ago %d", message)},
				now-int64(730*24*60*60*1000)-int64(message), int64(10+message), stream, int64(10+message), false); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeTimelineEvent writes one event the way Synapse keeps a timeline event: the bytes in
// event_json and the row that puts it in the room's order in `events`. A message has a NULL
// state_key, which is how a reader tells it from m.room.name - whose key is the empty string.
func writeTimelineEvent(db *sql.DB, skip map[string]bool, roomID, version, eventID, typ string,
	stateKey *string, sender string, content map[string]any, ts, topo, stream, depth int64, outlier bool) error {
	object := map[string]any{
		"type": typ, "sender": sender, "room_id": roomID,
		"content": content, "origin_server_ts": ts, "depth": depth,
		"prev_events": []string{}, "auth_events": []string{},
		"signatures": map[string]any{}, "hashes": map[string]any{"sha256": "AAAA"},
		"unsigned": map[string]any{"age_ts": ts},
	}
	if stateKey != nil {
		object["state_key"] = *stateKey
	}
	if number, err := strconv.Atoi(version); err == nil && number <= 10 {
		object["event_id"] = eventID
	}
	encoded, err := marshalUnescaped(object)
	if err != nil {
		return fmt.Errorf("encoding the fixture timeline event %s: %w", eventID, err)
	}
	if err := execIf(db, skip, "event_json",
		`insert into event_json (event_id, room_id, internalized, type, json) values (?, ?, 0, ?, ?)`,
		eventID, roomID, typ, string(encoded)); err != nil {
		return err
	}
	outlierFlag := 0
	if outlier {
		outlierFlag = 1
	}
	return execIf(db, skip, "events",
		`insert into events (event_id, type, room_id, sender, origin_server_ts, state_key,
			topological_ordering, stream_ordering, depth, outlier, processed)
			values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`,
		eventID, typ, roomID, sender, ts, stateKey, topo, stream, depth, outlierFlag)
}

// SynapseRoomOwner is the part of a fixture account the room writer needs, so the writer does not
// have to know how the rest of an account is shaped.
type SynapseRoomOwner interface{ rooms() []SynapseRoom }

func (u SynapseUser) rooms() []SynapseRoom { return u.Rooms }

// powerMap gives the room's creator the level that lets them run it and everybody else the default,
// which is what a room's power levels look like when nobody has touched them.
func powerMap(members []string, creator string) map[string]any {
	users := map[string]any{}
	for _, member := range members {
		if member == creator {
			users[member] = 100
			continue
		}
		users[member] = 0
	}
	return users
}

// execIf runs an insert when the fixture kept the table.
func execIf(db *sql.DB, skip map[string]bool, table, query string, args ...any) error {
	if skip[table] {
		return nil
	}
	if _, err := db.Exec(query, args...); err != nil {
		return fmt.Errorf("inserting into %s: %w", table, err)
	}
	return nil
}

// writeStateEvent writes one current-state event: the bytes in event_json, the pointer in
// current_state_events. A room version 10 and below carries its own id inside the object; 11 and up
// do not, and the fixture reproduces that because an importer that assumed the field would work on
// this fixture and fail on a real room.
func writeStateEvent(db *sql.DB, skip map[string]bool, roomID, version, eventID, typ, stateKey,
	sender string, content map[string]any, ts, depth int64, createID string, isCreate bool) error {
	object := map[string]any{
		"type": typ, "state_key": stateKey, "sender": sender, "room_id": roomID,
		"content": content, "origin_server_ts": ts, "depth": depth,
		"prev_events": []string{}, "auth_events": []string{},
		"signatures": map[string]any{}, "hashes": map[string]any{"sha256": "AAAA"},
		"unsigned": map[string]any{"age_ts": ts},
	}
	if !isCreate {
		object["prev_events"] = []string{createID}
		object["auth_events"] = []string{createID}
	}
	if number, err := strconv.Atoi(version); err == nil && number <= 10 {
		object["event_id"] = eventID
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return fmt.Errorf("encoding the fixture event %s: %w", eventID, err)
	}
	if err := execIf(db, skip, "event_json",
		`insert into event_json (event_id, room_id, internalized, type, json) values (?, ?, 0, ?, ?)`,
		eventID, roomID, typ, string(encoded)); err != nil {
		return err
	}
	membership := ""
	if typ == "m.room.member" {
		membership, _ = content["membership"].(string)
	}
	if err := execIf(db, skip, "current_state_events",
		`insert into current_state_events (room_id, type, state_key, event_id, membership) values (?, ?, ?, ?, ?)`,
		roomID, typ, stateKey, eventID, membership); err != nil {
		return err
	}
	// A real Synapse keeps its state events in the timeline table as well, which is why a history
	// window finds them and reports them as already held rather than writing them twice.
	return execIf(db, skip, "events",
		`insert into events (event_id, type, room_id, sender, origin_server_ts, state_key,
			topological_ordering, stream_ordering, depth, outlier, processed)
			values (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 1)`,
		eventID, typ, roomID, sender, ts, stateKey, depth, 500000+depth, depth)
}

// writeMembershipRows writes the two rows that say this account is in this room: the source's own
// current answer, and the membership event that got them there.
func writeMembershipRows(db *sql.DB, skip map[string]bool, roomID, mxid, membership, eventID string, ts int64) error {
	if err := execIf(db, skip, "local_current_membership",
		`insert into local_current_membership (user_id, room_id, membership, event_id) values (?, ?, ?, ?)`,
		mxid, roomID, membership, eventID); err != nil {
		return err
	}
	return execIf(db, skip, "room_memberships",
		`insert into room_memberships (event_id, user_id, sender, room_id, membership, local_membership,
			stream_id, sent_ts) values (?, ?, ?, ?, ?, ?, ?, ?)`,
		eventID, mxid, mxid, roomID, membership, membership, ts, ts)
}
