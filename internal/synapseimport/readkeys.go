package synapseimport

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// Reading the key material out of a Synapse.
//
// Nothing here re-signs anything, and nothing here needs to: the private halves of these
// keys never left the devices that made them. What the importer has to get right is which
// row is current and which is history, and what belongs to this server at all - the two
// ways a key import ends up worse than no import. A Synapse keeps both, because it is a
// database that remembers:
//
//   - Cross-signing keys rotate, and every rotation stays as its own row with its own key
//     id, measured on a real source 2026-12-04: 100 rows for 23 users, 48 of them
//     superseded. Writing them all would hand a client several master keys per user, of
//     which most are revoked, and Lattice stores keys by id - so nothing would overwrite
//     anything and every one of them would be served.
//   - e2e_cross_signing_keys also holds the cross-signing keys of *other servers'* users,
//     because a server caches what it needed to verify a signature: 67 of those 100 rows
//     belonged to matrix.org, peer.example.org and four more domains. They are not this
//     server's to serve; their own homeservers are the ones a client has to hear them from.
//
// So the rule below is "the row with the highest position, for accounts this server serves",
// and the rows left behind are counted and said.

// SourceDevice is one device as the source's devices table holds it.
type SourceDevice struct {
	DeviceID    string
	DisplayName string
	LastSeenMS  int64
	// Hidden is Synapse's flag for a device that exists in its database and on no hardware:
	// a dehydrated device, the session a client keeps in the key backup so that a fresh
	// install can pick up where the old one left off. Measured on a real source: 33 of 60
	// devices. Lattice has no such notion, and importing them as devices would put 33
	// sessions in front of the person that they never owned a device for - and each one
	// would look like a device to trust.
	Hidden bool
}

// Devices lists the devices of one account.
func (s *Source) Devices(mxid string) ([]SourceDevice, error) {
	ok, err := s.TableExists("devices")
	if err != nil {
		return nil, err
	} else if !ok {
		return nil, nil
	}
	columns, err := s.Columns("devices")
	if err != nil {
		return nil, err
	}
	// Older sources spell the last-activity column last_seen, newer ones last_seen_ts.
	seen := "last_seen"
	if !hasString(columns, seen) {
		seen = "last_seen_ts"
	}
	hidden := "0"
	if hasString(columns, "hidden") {
		hidden = "coalesce(hidden, 0)"
	}
	query := fmt.Sprintf(`select device_id, coalesce(display_name, ''), coalesce(%s, 0), %s
	                          from devices where user_id = ? order by device_id`, seen, hidden)
	rows, err := s.db.Query(query, mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the devices of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var devices []SourceDevice
	for rows.Next() {
		var device SourceDevice
		var isHidden int
		if err := rows.Scan(&device.DeviceID, &device.DisplayName, &device.LastSeenMS, &isHidden); err != nil {
			return nil, fmt.Errorf("reading the devices of %s: %w", mxid, err)
		}
		device.Hidden = isHidden != 0
		devices = append(devices, device)
	}
	return devices, rows.Err()
}

// KeyObject is one key in the bytes the source wrote. Keeping the bytes rather than a
// decoded shape is the point: a key object is signed over its own encoding, and an import
// that re-encoded it for no reason would be the moment the trust in it stops checking out.
type KeyObject struct {
	// DeviceID is set for a device key and empty for a cross-signing key.
	DeviceID string
	// Usage is master, self_signing or user_signing, and empty for a device key.
	Usage string
	// JSON is the object exactly as the source stored it, unless a signature had to be
	// merged into it - the only change an import is allowed to make, and reported as such.
	JSON string
	// AddedMS and StreamID are the source's own ordering, used to pick a current key and to
	// date the stored object. Never re-used as a Lattice stream position.
	AddedMS  int64
	StreamID int64
}

// deviceKeyTable is the table a source keeps device keys in. The JSON-named one has been
// the answer for years and is what current sources have; the other is tried so an older
// copy is readable rather than reported as empty.
func (s *Source) deviceKeyTable() (string, error) {
	for _, candidate := range []string{"e2e_device_keys_json", "e2e_device_keys"} {
		ok, err := s.TableExists(candidate)
		if err != nil {
			return "", err
		}
		if ok {
			columns, err := s.Columns(candidate)
			if err != nil {
				return "", err
			}
			if hasString(columns, "key_json") {
				return candidate, nil
			}
			return "", fmt.Errorf("%s stores its device keys in a column other than key_json (%s), which this importer does not know how to read",
				s.path, candidate)
		}
	}
	return "", nil
}

// DeviceKeys lists the identity keys of one account's devices.
func (s *Source) DeviceKeys(mxid string) ([]KeyObject, error) {
	table, err := s.deviceKeyTable()
	if err != nil || table == "" {
		return nil, err
	}
	columns, err := s.Columns(table)
	if err != nil {
		return nil, err
	}
	added := "0"
	for _, candidate := range []string{"ts_added_ms", "uploaded_ts"} {
		if hasString(columns, candidate) {
			added = "coalesce(" + candidate + ", 0)"
			break
		}
	}
	rows, err := s.db.Query(fmt.Sprintf(`select device_id, key_json, %s from %s where user_id = ? order by device_id`,
		added, table), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the device keys of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var keys []KeyObject
	for rows.Next() {
		var key KeyObject
		if err := rows.Scan(&key.DeviceID, &key.JSON, &key.AddedMS); err != nil {
			return nil, fmt.Errorf("reading the device keys of %s: %w", mxid, err)
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// CrossSigningKeys lists the current cross-signing keys of one account, and how many rows
// were left behind because a later row had already replaced them.
//
// "Current" is the row with the highest position per usage, which is what the source itself
// treats as the key a user has. A source without a position column is read in row order and
// gets the same answer as long as it appends, which is how those tables are written.
func (s *Source) CrossSigningKeys(mxid string) (current []KeyObject, superseded int, err error) {
	ok, err := s.TableExists("e2e_cross_signing_keys")
	if err != nil || !ok {
		return nil, 0, err
	}
	columns, err := s.Columns("e2e_cross_signing_keys")
	if err != nil {
		return nil, 0, err
	}
	jsonColumn := ""
	for _, candidate := range []string{"keydata", "key_json"} {
		if hasString(columns, candidate) {
			jsonColumn = candidate
			break
		}
	}
	if jsonColumn == "" {
		return nil, 0, fmt.Errorf("%s stores its cross-signing keys without a keydata or key_json column, which this importer does not know how to read", s.path)
	}
	position, ordered := "rowid", "rowid"
	if hasString(columns, "stream_id") {
		position, ordered = "coalesce(stream_id, 0)", "coalesce(stream_id, 0)"
	}
	rows, err := s.db.Query(fmt.Sprintf(
		`select keytype, %s, %s from e2e_cross_signing_keys where user_id = ? order by keytype, %s asc`,
		jsonColumn, position, ordered), mxid)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the cross-signing keys of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	// Ordered by usage and then by position, so the last row of a usage is the key that
	// stands and every earlier one is history. Keeping the map of what was seen makes the
	// count of history exact rather than "rows minus three".
	latest := map[string]KeyObject{}
	var order []string
	for rows.Next() {
		var key KeyObject
		if err := rows.Scan(&key.Usage, &key.JSON, &key.StreamID); err != nil {
			return nil, 0, fmt.Errorf("reading the cross-signing keys of %s: %w", mxid, err)
		}
		if _, seen := latest[key.Usage]; !seen {
			order = append(order, key.Usage)
		} else {
			superseded++
		}
		latest[key.Usage] = key
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for _, usage := range order {
		key := latest[usage]
		key.AddedMS = key.StreamID // no timestamp of its own; the position is the ordering it has
		current = append(current, key)
	}
	return current, superseded, nil
}

// SignatureRow is one signature the source keeps outside the key objects: a key that is
// signed but whose object did not (yet) carry the signature in its own JSON.
//
// The direction matters and the column names do not make it obvious: user_id and key_id
// name the key that signed, target_user_id and target_device_id the object that was signed -
// a device of that user when target_device_id is one of their device ids, and one of their
// cross-signing keys when it is a key id.
type SignatureRow struct {
	SignerUserID   string
	SignerKeyID    string
	TargetUserID   string
	TargetDeviceID string
	Signature      string
}

// KeySignatures reads the signatures that concern one account: those made over its keys, and
// those its own keys made. It also returns how many rows it could not place, because a table
// that names only a key *usage* has to have the signer's key id looked up before the
// signature can be put anywhere.
func (s *Source) KeySignatures(mxid string) (rows []SignatureRow, unresolved int, err error) {
	ok, err := s.TableExists("e2e_cross_signing_signatures")
	if err != nil || !ok {
		return nil, 0, err
	}
	columns, err := s.Columns("e2e_cross_signing_signatures")
	if err != nil {
		return nil, 0, err
	}
	signerColumn := ""
	for _, candidate := range []string{"key_id", "key_type"} {
		if hasString(columns, candidate) {
			signerColumn = candidate
			break
		}
	}
	if signerColumn == "" {
		return nil, 0, fmt.Errorf("%s keeps signatures without a key_id column, which this importer does not know how to read", s.path)
	}
	query := fmt.Sprintf(`select user_id, %s, target_user_id, coalesce(target_device_id, ''), signature
	                          from e2e_cross_signing_signatures
	                         where target_user_id = ? or user_id = ?
	                         order by user_id, target_user_id, target_device_id`, signerColumn)
	found, err := s.db.Query(query, mxid, mxid)
	if err != nil {
		return nil, 0, fmt.Errorf("reading the key signatures of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = found.Close() }()
	// A source that stores the signer's *usage* rather than its key id needs the signer's
	// current key of that usage to turn "self_signing" into the id a key object is signed
	// under. Resolved lazily, once per signer, because the common source already names the
	// key id and never comes here.
	resolved := map[string]string{}
	for found.Next() {
		var row SignatureRow
		var named sql.NullString
		if err := found.Scan(&row.SignerUserID, &named, &row.TargetUserID, &row.TargetDeviceID, &row.Signature); err != nil {
			return nil, 0, fmt.Errorf("reading the key signatures of %s: %w", mxid, err)
		}
		row.SignerKeyID = named.String
		if signerColumn == "key_type" && row.SignerKeyID != "" && !strings.HasPrefix(row.SignerKeyID, "ed25519:") {
			keyID, err := s.keyIDForUsage(row.SignerUserID, row.SignerKeyID, resolved)
			if err != nil {
				return nil, 0, err
			}
			if keyID == "" {
				unresolved++
				continue
			}
			row.SignerKeyID = keyID
		}
		rows = append(rows, row)
	}
	return rows, unresolved, found.Err()
}

// keyIDForUsage turns a usage name into the id the key is signed under, for the sources that
// stored the usage. Empty means the signer has no key of that usage - a signature that cannot
// be attributed is one that cannot be honestly placed under a key.
func (s *Source) keyIDForUsage(userID, usage string, cache map[string]string) (string, error) {
	cacheKey := userID + "\x00" + usage
	if keyID, seen := cache[cacheKey]; seen {
		return keyID, nil
	}
	keys, _, err := s.CrossSigningKeys(userID)
	if err != nil {
		return "", err
	}
	keyID := ""
	for _, key := range keys {
		if key.Usage != usage {
			continue
		}
		if id, _, ok := selfKeyOf(key.JSON); ok {
			keyID = id
			break
		}
	}
	cache[cacheKey] = keyID
	return keyID, nil
}

// OneTimeObject is one one-time or fallback key, in the bytes the client sent it in.
type OneTimeObject struct {
	DeviceID  string
	KeyID     string
	Algorithm string
	JSON      string
	StoredMS  int64
	Fallback  bool
	// Used marks a fallback key the source has already handed out. Lattice's fallback rows
	// keep their own meaning, so a used one is reported rather than revived.
	Used bool
}

// OneTimeKeys reads the pool of one-time keys and the fallback keys of one account. The pool
// is what a peer would claim next; a Synapse deletes the rows it has handed out, so what is
// in the table is what is still on offer, and importing it means a message from a peer
// decrypts on the first try after the move instead of after the device happens to reconnect.
func (s *Source) OneTimeKeys(mxid string) (objects []OneTimeObject, err error) {
	pool, err := s.oneTimeTable(mxid, "e2e_one_time_keys_json", false)
	if err != nil {
		return nil, err
	}
	objects = append(objects, pool...)
	fallbacks, err := s.oneTimeTable(mxid, "e2e_fallback_keys_json", true)
	if err != nil {
		return nil, err
	}
	return append(objects, fallbacks...), nil
}

func (s *Source) oneTimeTable(mxid, table string, fallback bool) ([]OneTimeObject, error) {
	ok, err := s.TableExists(table)
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns(table)
	if err != nil {
		return nil, err
	}
	stored := "0"
	for _, candidate := range []string{"ts_added_ms", "uploaded_ts"} {
		if hasString(columns, candidate) {
			stored = "coalesce(" + candidate + ", 0)"
			break
		}
	}
	used := "0"
	if hasString(columns, "used") {
		used = "coalesce(used, 0)"
	}
	// #nosec G201 G202 -- names come from this file, never from the source database; mxids travel as parameters
	query := fmt.Sprintf(`select device_id, key_id, coalesce(algorithm, ''), key_json, %s, %s
	                          from %s where user_id = ? order by device_id, key_id`, stored, used, table)
	rows, err := s.db.Query(query, mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the %s of %s: %w", table, mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var objects []OneTimeObject
	for rows.Next() {
		var object OneTimeObject
		var wasUsed int
		if err := rows.Scan(&object.DeviceID, &object.KeyID, &object.Algorithm, &object.JSON, &object.StoredMS, &wasUsed); err != nil {
			return nil, fmt.Errorf("reading the %s of %s: %w", table, mxid, err)
		}
		object.Fallback, object.Used = fallback, wasUsed != 0
		objects = append(objects, object)
	}
	return objects, rows.Err()
}

// ForeignKeyHolders counts the users in the cross-signing table whose ids are not of a domain
// the source's own accounts are on. Those rows are a cache of other homeservers' keys: this
// server has no right to serve them, and doing so would answer for keys it cannot vouch for.
func (s *Source) ForeignKeyHolders(domain string) (users, rows int64, err error) {
	ok, err := s.TableExists("e2e_cross_signing_keys")
	if err != nil || !ok || domain == "" {
		return 0, 0, err
	}
	err = s.db.QueryRow(`select count(distinct user_id), count(*) from e2e_cross_signing_keys
	                       where instr(user_id, ':' || ?) = 0`, domain).Scan(&users, &rows)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, fmt.Errorf("counting the cross-signing keys of other domains: %w", explainOpen(err))
	}
	return users, rows, nil
}

// selfKeyOf finds the ed25519 key an object makes itself out to be: the entry in its own keys
// block, together with the public key it names. A device key has one; a cross-signing key has
// one too, and its id is the base64 key itself, which is why the id is read out of the object
// rather than derived from a device id.
func selfKeyOf(raw string) (keyID string, publicKey []byte, ok bool) {
	object, err := decodeKeyObject(raw)
	if err != nil {
		return "", nil, false
	}
	keys, _ := object["keys"].(map[string]any)
	for id, value := range keys {
		if !strings.HasPrefix(id, "ed25519:") {
			continue
		}
		encoded, _ := value.(string)
		decoded, err := matrix.DecodeEd25519Key(encoded)
		if err != nil {
			continue
		}
		return id, decoded, true
	}
	return "", nil, false
}

// decodeKeyObject reads a key object without losing anything. Numbers are kept as they were
// written: an object that is re-encoded has to come back with the same bytes in it, and a
// timestamp flattened into a float is how a signature stops matching for a reason nobody can
// see in the diff.
func decodeKeyObject(raw string) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, fmt.Errorf("the source holds key material this is not JSON: %w", err)
	}
	return object, nil
}

// encodeKeyObject writes an object back out. The encoder does not escape HTML: the values in
// these objects are base64 and signatures, and escaping is a change to the bytes that a
// client signed.
func encodeKeyObject(object map[string]any) (string, error) {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(object); err != nil {
		return "", err
	}
	return strings.TrimRight(out.String(), "\n"), nil
}
