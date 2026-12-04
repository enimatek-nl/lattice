package fixtures

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// Real key material for a fixture account.
//
// The importer's whole job with keys is to move objects it cannot re-sign, so a fixture of
// made-up base64 would test nothing: the assertions that matter are "this object still
// verifies after the import", "the object in Lattice is the object in the source", and "the
// signature that lived in another table is now in the object". All three need signatures that
// were actually made over the canonical form of what is stored - which is what this file does,
// with matrix.SignEd25519, the same code path the server's own tests sign with.
//
// It reproduces three things a real source does, measured 2026-12-04 on a Synapse 1.165,
// because each one is a way an import goes wrong quietly:
//
//   - a device key object carries its own self-signature and *not* the signature the user's
//     self-signing key made over it; that one sits in e2e_cross_signing_signatures
//   - a rotated cross-signing key stays in the table as its own row, with its own key id, so
//     "the user's master key" means "the row with the highest position"
//   - some signatures point at keys that are no longer there at all

// KeyRing is the key material of one account.
type KeyRing struct {
	// UserID is the account these keys were made for. The domain is part of what a signature
	// covers, so a key ring cannot be shared between two accounts.
	UserID string

	devices      []*deviceKey
	crossSigning []*crossSigningKey
	// straySignatures are rows whose target does not exist in this ring, which is how a real
	// source looks after a rotation: the signature outlived the key.
	straySignatures []SignatureRow
	nextStream      int64
}

type deviceKey struct {
	id      string
	public  ed25519.PublicKey
	private ed25519.PrivateKey
	name    string
	hidden  bool
	JSON    string // without the cross-signature over it
	AddedMS int64
}

type crossSigningKey struct {
	usage   string // master, self_signing, user_signing
	public  ed25519.PublicKey
	private ed25519.PrivateKey
	JSON    string
	Stream  int64
}

// NewKeyRing makes an account's cross-signing chain: a master key, a self-signing key the
// master signs, and a user-signing key the master signs.
func NewKeyRing(userID string) *KeyRing {
	ring := &KeyRing{UserID: userID, nextStream: 1}
	master := newCrossSigningKey("master")
	master.JSON = signObject(ring.UserID, map[string]any{
		"user_id": ring.UserID,
		"usage":   []any{"master"},
		"keys":    map[string]any{matrix.Ed25519KeyID(master.public): base64.RawStdEncoding.EncodeToString(master.public)},
	}, namedKey{private: master.private, keyID: matrix.Ed25519KeyID(master.public)})
	ring.crossSigning = append(ring.crossSigning, master)

	for _, usage := range []string{"self_signing", "user_signing"} {
		key := newCrossSigningKey(usage)
		object := map[string]any{
			"user_id": ring.UserID,
			"usage":   []any{usage},
			"keys":    map[string]any{matrix.Ed25519KeyID(key.public): base64.RawStdEncoding.EncodeToString(key.public)},
		}
		// The master key signs the keys below it. That signature is what a client checks to
		// decide whether to trust a device, so it belongs in the object itself, which is what
		// a Synapse does with it.
		key.JSON = signObject(ring.UserID, object,
			namedKey{private: key.private, keyID: matrix.Ed25519KeyID(key.public)},
			namedKey{private: master.private, keyID: matrix.Ed25519KeyID(master.public)})
		ring.crossSigning = append(ring.crossSigning, key)
	}
	return ring
}

func newCrossSigningKey(usage string) *crossSigningKey {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic(fmt.Sprintf("fixtures: generating a %s key: %v", usage, err))
	}
	return &crossSigningKey{usage: usage, public: public, private: private}
}

// AddDevice adds a device that published its identity key: self-signed, as a client does, and
// named by a display name so the imported device is recognisable.
func (r *KeyRing) AddDevice(id, name string) *KeyRing {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic(fmt.Sprintf("fixtures: generating a device key: %v", err))
	}
	identity := base64.RawStdEncoding.EncodeToString(public)
	object := map[string]any{
		"user_id":    r.UserID,
		"device_id":  id,
		"algorithms": []any{"m.olm.v1.curve25519-aes-sha2", "m.megolm.v1.aes-sha2"},
		"keys": map[string]any{
			"curve25519:" + id: identity,
			"ed25519:" + id:    identity,
		},
	}
	key := &deviceKey{id: id, public: public, private: private, name: name, AddedMS: 1700000001000}
	// A device signs its own identity key under ed25519:<device_id>. A cross-signing key is
	// signed under its own base64 key id. Getting that difference wrong produces an object that
	// verifies against nothing, because a verifier looks up the id the client wrote.
	key.JSON = signObject(r.UserID, object, namedKey{private: private, keyID: "ed25519:" + id})
	r.devices = append(r.devices, key)
	return r
}

// HideDevice marks a device as a Synapse does for a dehydrated session: a row in devices, a
// flag, and nothing a person would recognise as one of their own.
func (r *KeyRing) HideDevice(id string) *KeyRing {
	r.AddDevice(id, "Dehydrated device")
	r.devices[len(r.devices)-1].hidden = true
	return r
}

// Rotate replaces the cross-signing chain, keeping the old rows as the source would: the
// superseded objects stay in the table with their own ids and lower positions.
func (r *KeyRing) Rotate() *KeyRing {
	replaced := map[string]*crossSigningKey{}
	for _, key := range r.crossSigning {
		replaced[key.usage] = key
	}
	master, ok := replaced["master"]
	if !ok {
		panic("fixtures: rotating a ring without a master key")
	}
	var next []*crossSigningKey
	for _, key := range r.crossSigning {
		fresh := newCrossSigningKey(key.usage)
		object := map[string]any{
			"user_id": r.UserID,
			"usage":   []any{key.usage},
			"keys":    map[string]any{matrix.Ed25519KeyID(fresh.public): base64.RawStdEncoding.EncodeToString(fresh.public)},
		}
		if key.usage == "master" {
			// The new master signs itself; the device signature that vouches for a master key
			// comes from a device and travels in the signatures table, as it does in Synapse.
			fresh.JSON = signObject(r.UserID, object,
				namedKey{private: fresh.private, keyID: matrix.Ed25519KeyID(fresh.public)})
		} else {
			fresh.JSON = signObject(r.UserID, object,
				namedKey{private: fresh.private, keyID: matrix.Ed25519KeyID(fresh.public)},
				namedKey{private: master.private, keyID: matrix.Ed25519KeyID(master.public)})
		}
		next = append(next, fresh)
	}
	// The old chain stays in the table - that is the point of the exercise - and its signatures
	// over the current chain become the rows that name a key nobody has.
	r.straySignatures = append(r.straySignatures, SignatureRow{
		SignerUserID: r.UserID,
		SignerKeyID:  matrix.Ed25519KeyID(master.public),
		TargetUserID: r.UserID,
		TargetDeviceID: base64.RawStdEncoding.EncodeToString(
			// A signature over a key from a chain that was rotated out again later.
			replaced["self_signing"].public),
		Signature: "SG9sZGluZ1NpZ25hdHVyZU92ZXJSb3RhdGVkTWF0ZXJpYWw",
	})
	r.crossSigning = append(r.crossSigning, next...)
	return r
}

// DeviceIDs lists the device ids in the ring, including the hidden ones.
func (r *KeyRing) DeviceIDs() []string {
	var ids []string
	for _, device := range r.devices {
		ids = append(ids, device.id)
	}
	sort.Strings(ids)
	return ids
}

// VisibleDeviceIDs lists the devices a person would see as their sessions.
func (r *KeyRing) VisibleDeviceIDs() []string {
	var ids []string
	for _, device := range r.devices {
		if !device.hidden {
			ids = append(ids, device.id)
		}
	}
	sort.Strings(ids)
	return ids
}

// DeviceKeyJSON is the object as the source stored it - the thing an import has to give back
// byte for byte.
func (r *KeyRing) DeviceKeyJSON(deviceID string) string {
	for _, device := range r.devices {
		if device.id == deviceID {
			return device.JSON
		}
	}
	return ""
}

// CurrentKey returns the object of a usage that stands - the row with the highest position -
// and how many rows of that usage the source kept behind it. Tests assert against this instead
// of against a remembered string, because the point of the fixture is that the history exists.
func (r *KeyRing) CurrentKey(usage string) (object string, keyID string, superseded int) {
	current := r.currentOf(usage)
	if current == nil {
		return "", "", 0
	}
	for _, key := range r.crossSigning {
		if key.usage == usage {
			superseded++
		}
	}
	return current.JSON, matrix.Ed25519KeyID(current.public), superseded - 1
}

// SelfSigningKeyID is the id signatures over devices appear under - the current key's, not the
// one that was rotated out.
func (r *KeyRing) SelfSigningKeyID() string {
	current := r.currentOf("self_signing")
	if current == nil {
		return ""
	}
	return matrix.Ed25519KeyID(current.public)
}

// MasterKeyID is the id of the current master key, in the bare base64 form a source writes into
// target_device_id.
func (r *KeyRing) MasterKeyID() string {
	master := r.currentOf("master")
	if master == nil {
		return ""
	}
	return base64.RawStdEncoding.EncodeToString(master.public)
}

// Devices is the rows this ring writes into the source's devices table.
func (r *KeyRing) Devices() []DeviceRow {
	var rows []DeviceRow
	for index, device := range r.devices {
		rows = append(rows, DeviceRow{
			DeviceID:    device.id,
			DisplayName: device.name,
			LastSeenMS:  int64(1700000000000) + int64(index),
			Hidden:      device.hidden,
		})
	}
	return rows
}

// DeviceRow is one row of the source's devices table.
type DeviceRow struct {
	DeviceID    string
	DisplayName string
	LastSeenMS  int64
	Hidden      bool
}

// DeviceKeys is the rows this ring writes into e2e_device_keys_json.
func (r *KeyRing) DeviceKeys() []DeviceKeyRow {
	var rows []DeviceKeyRow
	for _, device := range r.devices {
		rows = append(rows, DeviceKeyRow{DeviceID: device.id, JSON: device.JSON, AddedMS: device.AddedMS})
	}
	return rows
}

// DeviceKeyRow is one device key object.
type DeviceKeyRow struct {
	DeviceID string
	JSON     string
	AddedMS  int64
}

// CrossSigningKeys is every row of the cross-signing table, superseded rows included, in the
// order a source that appends would have written them.
func (r *KeyRing) CrossSigningKeys() []CrossSigningRow {
	var rows []CrossSigningRow
	for _, key := range r.crossSigning {
		rows = append(rows, CrossSigningRow{Usage: key.usage, JSON: key.JSON, Stream: key.Stream})
	}
	return rows
}

// CrossSigningRow is one cross-signing key object.
type CrossSigningRow struct {
	Usage  string
	JSON   string
	Stream int64
}

// SignatureRow is a row of e2e_cross_signing_signatures: the key that signed, and the object it
// signed.
type SignatureRow struct {
	SignerUserID   string
	SignerKeyID    string
	TargetUserID   string
	TargetDeviceID string
	Signature      string
}

// Signatures writes the rows a real source keeps outside the objects: the self-signing key's
// signature over every visible device, one device's signature over the master key, and the rows
// that name material which is no longer there.
//
// The device signatures are the important ones. A device key object without them is a device no
// client will mark as verified, so an import that copies the objects and forgets this table
// moves the keys and leaves the trust behind.
func (r *KeyRing) Signatures() []SignatureRow {
	rows := append([]SignatureRow{}, r.straySignatures...)
	selfSigning := r.selfSigningCurrent()
	for _, device := range r.devices {
		object, err := decode(device.JSON)
		if err != nil {
			continue
		}
		rows = append(rows, SignatureRow{
			SignerUserID:   r.UserID,
			SignerKeyID:    matrix.Ed25519KeyID(selfSigning.public),
			TargetUserID:   r.UserID,
			TargetDeviceID: device.id,
			Signature:      signatureValue(selfSigning.private, object),
		})
	}
	// A device vouches for the master key, which is how a bootstrap started on that device
	// keeps working. The target is the bare base64 key, as a Synapse writes it.
	master := r.currentOf("master")
	for _, device := range r.devices {
		if device.hidden {
			continue
		}
		rows = append(rows, SignatureRow{
			SignerUserID:   r.UserID,
			SignerKeyID:    "ed25519:" + device.id,
			TargetUserID:   r.UserID,
			TargetDeviceID: base64.RawStdEncoding.EncodeToString(master.public),
			Signature:      signatureValue(device.private, mustDecode(master.JSON)),
		})
		break // one device is enough to prove the shape; a real account has one or two
	}
	return rows
}

// AssignStreams gives every cross-signing row a position, oldest first, the way a source's
// generator did. Called by Build so the fixture's positions climb the way the real table's do.
func (r *KeyRing) AssignStreams(start int64) {
	for index := range r.crossSigning {
		r.crossSigning[index].Stream = start + int64(index)
	}
}

func (r *KeyRing) selfSigningCurrent() *crossSigningKey { return r.currentOf("self_signing") }

// currentOf answers which row of a usage stands. Rows are appended in the order a source wrote
// them, so the newest is the last one that matches.
func (r *KeyRing) currentOf(usage string) *crossSigningKey {
	var current *crossSigningKey
	for _, key := range r.crossSigning {
		if key.usage == usage {
			if current == nil || key.Stream >= current.Stream {
				current = key
			}
		}
	}
	return current
}

// namedKey is a signing key together with the id its signatures appear under. The two ways
// Matrix uses them are not interchangeable: a cross-signing key is identified by its own base64
// key, a device by its device id.
type namedKey struct {
	private ed25519.PrivateKey
	keyID   string
}

// signObject fills in an object's signatures block. The bytes signed are the canonical form of
// the object without signatures, which is what matrix.CanonicalJSON and every homeserver
// recomputes - so a fixture that signed anything else would be a fixture nothing verifies.
func signObject(userID string, object map[string]any, signers ...namedKey) string {
	withSignatures := map[string]any{}
	for key, value := range object {
		withSignatures[key] = value
	}
	byUser := map[string]any{}
	for _, signer := range signers {
		value, err := matrix.SignEd25519(signer.private, object)
		if err != nil {
			panic(fmt.Sprintf("fixtures: signing a key object: %v", err))
		}
		byUser[signer.keyID] = base64.RawStdEncoding.EncodeToString(value)
	}
	withSignatures["signatures"] = map[string]any{userID: byUser}
	encoded, err := marshalUnescaped(withSignatures)
	if err != nil {
		panic(fmt.Sprintf("fixtures: encoding a key object: %v", err))
	}
	return encoded
}

// OneTimeRow is a one-time or fallback key as the source's table holds it.
type OneTimeRow struct {
	DeviceID  string
	KeyID     string
	Algorithm string
	JSON      string
	StoredMS  int64
	Used      bool
}

// OneTimeRows builds the pool a device has on offer. The objects are signed by the device, as
// they are in the real table: an object that is not signed is not a key anybody can use, and
// the importer says so rather than importing it.
func (r *KeyRing) OneTimeRows(count int) []OneTimeRow {
	return r.signedRows(count, false, 0)
}

// FallbackRows builds a device's fallback keys, the first `used` of them already handed out.
func (r *KeyRing) FallbackRows(count, used int) []OneTimeRow {
	return r.signedRows(count, true, used)
}

func (r *KeyRing) signedRows(count int, fallback bool, used int) []OneTimeRow {
	devices := r.devices
	if len(devices) == 0 {
		return nil
	}
	var rows []OneTimeRow
	for index := 0; index < count; index++ {
		device := devices[index%len(devices)]
		public, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			panic(fmt.Sprintf("fixtures: generating a one-time key: %v", err))
		}
		object := map[string]any{"key": base64.RawStdEncoding.EncodeToString(public)}
		if fallback {
			object["fallback"] = true
		}
		// Two independent olm counters, each starting at the beginning of its own sequence:
		// that is what a real source holds, and it is why a fallback key can carry the id of a
		// one-time key that is still on offer. A fixture with tidier ids would hide the case.
		row := OneTimeRow{
			DeviceID:  device.id,
			KeyID:     olmKeyID(index),
			Algorithm: "signed_curve25519",
			StoredMS:  int64(1700000002000) + int64(index),
			Used:      fallback && index < used,
		}
		row.JSON = signObject(r.UserID, object, namedKey{private: device.private, keyID: "ed25519:" + device.id})
		rows = append(rows, row)
	}
	return rows
}

// decode and mustDecode read a key object without losing the bytes inside it.
func decode(raw string) (map[string]any, error) {
	reader := json.NewDecoder(strings.NewReader(raw))
	reader.UseNumber()
	var object map[string]any
	return object, reader.Decode(&object)
}

func mustDecode(raw string) map[string]any {
	object, err := decode(raw)
	if err != nil {
		panic(fmt.Sprintf("fixtures: the fixture wrote key material that is not JSON: %v", err))
	}
	return object
}

// marshalUnescaped writes an object as a source would store it. No HTML escaping: these objects
// are signed over their own bytes, and an escaped character is a different byte.
func marshalUnescaped(object map[string]any) (string, error) {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(object); err != nil {
		return "", err
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

// CurrentKeyJSON is the object of a usage that stands, without the extras.
func (r *KeyRing) CurrentKeyJSON(usage string) string {
	current := r.currentOf(usage)
	if current == nil {
		return ""
	}
	return current.JSON
}

// signatureValue signs an object that is already built, leaving the object as it is: what a row
// in the source's separate signatures table holds.
func signatureValue(signer ed25519.PrivateKey, object map[string]any) string {
	value, err := matrix.SignEd25519(signer, object)
	if err != nil {
		panic(fmt.Sprintf("fixtures: signing over an object: %v", err))
	}
	return base64.RawStdEncoding.EncodeToString(value)
}

// olmKeyID is the shape a device writes: a base64 counter padded to eleven characters, the
// sequence starting over for a device's second olm account. Real sources read like this -
// AAAAAAAAAAw for the forty-ninth key - which is why two of a device's key kinds can end up
// sharing an id.
func olmKeyID(counter int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	if counter >= len(alphabet) {
		counter %= len(alphabet)
	}
	return "AAAAAAAAAA" + string(alphabet[counter])
}

// OlmKeyID is the same id for a test to ask about.
func OlmKeyID(counter int) string { return olmKeyID(counter) }

// BackupAuthData is the auth_data of a megolm key backup: the backup's curve25519 public key and
// the account's master key signature over it. A client checks that signature before it will
// restore anything, which is why a backup and its master key have to arrive on the same server.
func (r *KeyRing) BackupAuthData() string {
	master := r.currentOf("master")
	if master == nil {
		return `{"algorithm":"m.megolm_backup.v1.aes-sha2","public_key":"AAAA","signatures":{}}`
	}
	object := map[string]any{
		"algorithm":  "m.megolm_backup.v1.curve25519-aes-sha2",
		"public_key": base64.RawStdEncoding.EncodeToString(master.public),
	}
	return signObject(r.UserID, object, namedKey{private: master.private, keyID: matrix.Ed25519KeyID(master.public)})
}

// StaleBackupAuthData is the same object signed by the account's *first* master key: a backup made
// before a rotation and never re-signed. Clients refuse it, and an import that does not say so
// leaves the person holding a complete backup they cannot restore from.
func (r *KeyRing) StaleBackupAuthData() string {
	var first *crossSigningKey
	for _, key := range r.crossSigning {
		if key.usage == "master" {
			first = key
			break
		}
	}
	if first == nil {
		return `{"algorithm":"m.megolm_backup.v1.aes-sha2","public_key":"AAAA","signatures":{}}`
	}
	object := map[string]any{
		"algorithm":  "m.megolm_backup.v1.curve25519-aes-sha2",
		"public_key": base64.RawStdEncoding.EncodeToString(first.public),
	}
	return signObject(r.UserID, object, namedKey{private: first.private, keyID: matrix.Ed25519KeyID(first.public)})
}
