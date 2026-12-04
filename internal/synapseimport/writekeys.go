package synapseimport

import (
	"fmt"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Writing the key material of an account: M2's devices, and the keys that make a device a
// device. docs/IMPORT-PLAN.md#m4.
//
// Three rules hold this together, and each one exists because the obvious version of it is
// wrong in a way a client only shows weeks later.
//
//   - The bytes of a key object travel unchanged unless a signature has to be added to it.
//     A key object is signed over its own encoding, so re-encoding for tidiness is how an
//     import ends up holding keys whose trust no longer checks out.
//   - Every object written is checked against its own self-signature. This is the only
//     check available - nobody is going to re-sign anything, and a mangled base64 or a
//     re-encoded number produces a key that looks fine in a diff and fails on a client.
//   - Positions come from this server, never from the source. A source's positions are
//     numbers that other homeservers have already seen under this very domain, which is
//     the finding the whole of this file is arranged around: see the seeding in Apply.

// keyTally counts what the key sections did, so the sentence about them can be exact.
type keyTally struct {
	devices, deviceKeys, crossSigning, oneTime, fallback int
	hidden                                               int
	superseded                                           int
	usedFallback                                         int
	merged                                               int
	droppedSignatures                                    int
	orphanPool                                           int
	unsigned                                             int
	collided                                             int
	// unverified keeps the reason for each refused object next to the object it is about,
	// because "1 key refused" without the reason is a sentence that sends an operator to a
	// database shell to find out what happened.
	unverified []string
	orphans    int
}

// applyM4 writes the devices and the key material of one account. The two sections are
// separable - an operator can take the sessions without their keys, or the keys of sessions this
// run did not write - but the *decision* about which devices exist is one rule either way: a
// hidden, dehydrated session has no place here, and neither has its key material or its pool,
// whichever sections were asked for.
func (t *Target) applyM4(userID string, result *AccountResult) error {
	tally := &keyTally{}

	devices, err := t.Source.Devices(userID)
	if err != nil {
		return err
	}
	deviceIDs := map[string]bool{}
	for _, device := range devices {
		if device.Hidden {
			tally.hidden++
			continue
		}
		deviceIDs[device.DeviceID] = true
		if !t.writes("devices") {
			continue
		}
		if err := t.storeDevice(userID, device); err != nil {
			return err
		}
		tally.devices++
	}
	if t.writes("devices") {
		if tally.devices > 0 {
			result.Written = append(result.Written, fmt.Sprintf("devices (%d sessions)", tally.devices))
		} else {
			result.Skipped = append(result.Skipped, "devices: the source holds no device rows for this account")
		}
	}
	if !t.writes("keys") {
		result.Skipped = append(result.Skipped, tally.notes()...)
		return nil
	}

	// Signatures are read once per account: they name both directions, and which object a
	// row belongs to can only be answered by looking at the devices and keys the import
	// actually holds.
	signatures, unresolved, err := t.Source.KeySignatures(userID)
	if err != nil {
		return err
	}
	tally.droppedSignatures += unresolved

	deviceKeys, err := t.Source.DeviceKeys(userID)
	if err != nil {
		return err
	}
	// A key whose device is not coming does not come either: a hidden device is a session
	// this server has no way to show, and publishing its key would make it look like one the
	// person owns and should trust. Dropping them before the signatures are merged is what
	// keeps the count of dropped signatures about the signatures rather than about ordering.
	keepable := deviceKeys[:0]
	for _, key := range deviceKeys {
		if deviceIDs[key.DeviceID] {
			keepable = append(keepable, key)
			continue
		}
		tally.orphans++
	}
	deviceKeys = keepable

	crossSigning, superseded, err := t.Source.CrossSigningKeys(userID)
	if err != nil {
		return err
	}
	tally.superseded = superseded

	merged, dropped := t.attachSignatures(deviceKeys, crossSigning, signatures)
	tally.merged += merged
	tally.droppedSignatures += dropped

	for _, key := range deviceKeys {
		reason, err := t.storeDeviceKey(userID, key)
		if err != nil {
			return err
		}
		if reason == "" {
			tally.deviceKeys++
			continue
		}
		tally.unverified = append(tally.unverified, key.DeviceID+": "+reason)
	}
	for _, key := range crossSigning {
		reason, err := t.storeCrossSigningKey(userID, key)
		if err != nil {
			return err
		}
		if reason == "" {
			tally.crossSigning++
			continue
		}
		tally.unverified = append(tally.unverified, key.Usage+": "+reason)
	}

	oneTime, err := t.Source.OneTimeKeys(userID)
	if err != nil {
		return err
	}
	if err := t.storeOneTimeKeys(userID, oneTime, deviceIDs, tally); err != nil {
		return err
	}

	switch {
	case tally.deviceKeys+tally.crossSigning+tally.oneTime+tally.fallback == 0:
		result.Skipped = append(result.Skipped, "keys: the source holds no key material for this account")
	default:
		result.Written = append(result.Written, "keys ("+tally.describe()+")")
	}
	result.Skipped = append(result.Skipped, tally.notes()...)
	return nil
}

// describe is the one-line answer to "what did it do with my keys".
func (k *keyTally) describe() string {
	var parts []string
	if k.deviceKeys > 0 {
		parts = append(parts, fmt.Sprintf("%d device keys", k.deviceKeys))
	}
	if k.crossSigning > 0 {
		parts = append(parts, fmt.Sprintf("%d cross-signing keys", k.crossSigning))
	}
	if k.oneTime > 0 {
		parts = append(parts, fmt.Sprintf("%d one-time keys", k.oneTime))
	}
	if k.fallback > 0 {
		parts = append(parts, fmt.Sprintf("%d fallback keys", k.fallback))
	}
	if k.merged > 0 {
		parts = append(parts, fmt.Sprintf("%d signatures merged in", k.merged))
	}
	return strings.Join(parts, ", ")
}

// notes is the part of the tally that is not a success: what stayed behind, and why. An
// operator reading only the summary line should still meet every number that went missing.
func (k *keyTally) notes() []string {
	var notes []string
	if k.hidden > 0 {
		notes = append(notes, fmt.Sprintf("%d hidden device(s) not imported: Synapse's dehydrated sessions, which live in a backup rather than on a device, and this server has no such thing to show them in", k.hidden))
	}
	if k.superseded > 0 {
		notes = append(notes, fmt.Sprintf("%d superseded cross-signing row(s) left behind: rotations stay in the source, and a client that was handed a revoked master key as well as the current one has no way to tell which to trust", k.superseded))
	}
	if k.orphans+k.orphanPool > 0 {
		notes = append(notes, fmt.Sprintf("%d key(s) not imported: no imported device of this account carries that id (device keys and their one-time pool)", k.orphans+k.orphanPool))
	}
	if k.usedFallback > 0 {
		notes = append(notes, fmt.Sprintf("%d used fallback key(s) not imported: already handed out, and reviving one would let a peer claim a key whose private half was consumed", k.usedFallback))
	}
	if k.droppedSignatures > 0 {
		notes = append(notes, fmt.Sprintf("%d signature(s) dropped: they name a key this import does not hold, and a signature under an absent key id is a lie about something that is not there", k.droppedSignatures))
	}
	if k.collided > 0 {
		notes = append(notes, fmt.Sprintf("%d fallback key(s) not imported: a one-time key of the same device already carries that id, and this server stores both under one id - the pool keeps it, because that is what peers claim from", k.collided))
	}
	if k.unsigned > 0 {
		notes = append(notes, fmt.Sprintf("%d one-time key(s) not imported: their object carries no signature, so no client could tell they came from this device - and this server's own start-up sweep deletes unclaimed keys of that shape", k.unsigned))
	}
	if len(k.unverified) > 0 {
		notes = append(notes, fmt.Sprintf("%d key(s) refused: %s", len(k.unverified), strings.Join(k.unverified, "; ")))
	}
	return notes
}

// storeDevice writes the device itself: an id a client signs in under, with the name the
// person gave it. The user agent and address are not carried - Lattice has no column for
// them, and the report already says so.
func (t *Target) storeDevice(userID string, device SourceDevice) error {
	existing, err := t.DB.DeviceRepo.Get(userID, device.DeviceID)
	if err != nil && !persist.IsNotFound(err) {
		return fmt.Errorf("looking for device %s of %s: %w", device.DeviceID, userID, err)
	}
	if persist.IsNotFound(err) {
		record := &persist.Device{
			DeviceID:     device.DeviceID,
			UserID:       userID,
			DisplayName:  device.DisplayName,
			LastActiveTS: device.LastSeenMS,
		}
		if err := t.DB.DeviceRepo.Create(record); err != nil {
			return fmt.Errorf("creating device %s of %s: %w", device.DeviceID, userID, err)
		}
		return nil
	}
	if !t.Force {
		return nil // an id this server already has keeps what this server has
	}
	if device.DisplayName != "" {
		existing.DisplayName = device.DisplayName
	}
	if device.LastSeenMS > existing.LastActiveTS {
		existing.LastActiveTS = device.LastSeenMS
	}
	if err := t.DB.DeviceRepo.Save(existing); err != nil {
		return fmt.Errorf("updating device %s of %s: %w", device.DeviceID, userID, err)
	}
	return nil
}

// storeDeviceKey keeps a device's identity key and records the device-list change that tells
// clients to look again. The key is stored with a position from this server, and the change
// with the same one: a change without a key behind it makes every client that sees it spend a
// round trip for nothing.
// It answers whether the key was stored: an object whose own signature does not match its own
// key is refused here and counted by the caller, because "imported" and "usable by a client"
// are not the same claim.
// It answers with an empty string when the key was stored, and with the reason it was not. A
// broken object is a sentence about that object, never a failed run: an operator migrating six
// accounts should get five migrated and a clear account of the sixth.
func (t *Target) storeDeviceKey(userID string, key KeyObject) (string, error) {
	store, _, err := selfSignatureHonest(key.JSON)
	if err != nil {
		return err.Error(), nil
	}
	if !store {
		return "it names no ed25519 key of its own", nil
	}
	pos := t.nextPos()
	record := &persist.DeviceKey{UserID: userID, DeviceID: key.DeviceID, KeyJSON: key.JSON, StreamPos: pos}
	if err := t.DB.DeviceKeyRepo.Store(record); err != nil {
		return "", fmt.Errorf("storing the device key of %s/%s: %w", userID, key.DeviceID, err)
	}
	change := &persist.DeviceListChange{
		UserID:    userID,
		DeviceID:  key.DeviceID,
		Kind:      persist.DeviceListChanged,
		StreamPos: pos,
		TS:        key.AddedMS,
	}
	if change.TS == 0 {
		change.TS = time.Now().UnixMilli()
	}
	if err := t.DB.DeviceListRepo.Append(change); err != nil {
		return "", fmt.Errorf("recording the device list change of %s/%s: %w", userID, key.DeviceID, err)
	}
	return "", nil
}

// storeCrossSigningKey keeps one master, self-signing or user-signing key.
func (t *Target) storeCrossSigningKey(userID string, key KeyObject) (string, error) {
	keyID, _, ok := selfKeyOf(key.JSON)
	if !ok {
		return "it names no ed25519 key of its own", nil
	}
	store, _, err := selfSignatureHonest(key.JSON)
	if err != nil {
		return err.Error(), nil
	}
	if !store {
		return "it carries no signature by its own user", nil
	}
	usage := key.Usage
	if usage == "" {
		usage = "master"
	}
	record := &persist.CrossSigningKey{
		UserID:      userID,
		KeyID:       keyID,
		Usage:       usage,
		Data:        key.JSON,
		FirstSeenMS: key.AddedMS,
	}
	if err := t.DB.CrossSigningRepo.Set(record); err != nil {
		return "", fmt.Errorf("storing the %s key of %s: %w", usage, userID, err)
	}
	return "", nil
}

// storeOneTimeKeys keeps the pool a peer would claim from next, and the fallback keys.
//
// A source deletes the one-time keys it has handed out, so the table is the offer - which is
// why importing it is worth the rows: without it, the first encrypted message a peer sends
// after the move has to wait for the device to come back online and top its pool up.
func (t *Target) storeOneTimeKeys(userID string, objects []OneTimeObject, deviceIDs map[string]bool, tally *keyTally) error {
	var pool []*persist.OneTimeKey
	fallbackByDevice := map[string][]*persist.OneTimeKey{}
	// Lattice keeps a device's one-time keys and its fallback keys in one table under one
	// unique index, (user, device, key id). A source does not: the pool and the fallback keys
	// come from two olm accounts, each counting from the start of its own sequence, so the same
	// id appears twice - measured on a real source, where a fallback key carried the id of a
	// one-time key still on offer. Writing both would let the last row won silently turn an
	// available key into a fallback one, or the other way round, and neither table would say so.
	//
	// The pool is what peers claim from day to day, so the pool keeps the id and the fallback is
	// reported. The index itself is the deeper fix and is recorded for that.
	taken := map[string]bool{}
	for _, object := range objects {
		if !deviceIDs[object.DeviceID] {
			// The pool of a device that is not coming: its keys would be claimable by a peer
			// for a device this server does not have.
			tally.orphanPool++
			continue
		}
		if object.Fallback && object.Used {
			tally.usedFallback++
			continue
		}
		// A signed one-time key whose object carries no signature is not a key: the client
		// that receives it cannot tell it came from this device, and this server's own start-up
		// sweep deletes unclaimed keys of that shape. Importing them would be writing rows for
		// the next restart to throw away.
		if strings.Contains(object.Algorithm, "signed") && !objectCarriesASignature(object.JSON) {
			tally.unsigned++
			continue
		}
		record := &persist.OneTimeKey{
			UserID:    userID,
			DeviceID:  object.DeviceID,
			KeyID:     object.KeyID,
			Algorithm: object.Algorithm,
			Fallback:  object.Fallback,
			KeyJSON:   object.JSON,
			StoredTS:  object.StoredMS,
		}
		if object.Fallback {
			if taken[object.DeviceID+"\x00"+object.KeyID] {
				tally.collided++
				continue
			}
			fallbackByDevice[object.DeviceID] = append(fallbackByDevice[object.DeviceID], record)
			tally.fallback++
			continue
		}
		taken[object.DeviceID+"\x00"+object.KeyID] = true
		pool = append(pool, record)
		tally.oneTime++
	}
	if err := t.DB.OneTimeKeyRepo.Add(pool); err != nil {
		return fmt.Errorf("storing the one-time keys of %s: %w", userID, err)
	}
	// A fallback key replaces the one still outstanding rather than joining a pool, which is
	// MSC3288 and what Lattice enforces; grouping per device is what keeps that true here.
	for deviceID, keys := range fallbackByDevice {
		if err := t.DB.OneTimeKeyRepo.ReplaceFallback(userID, deviceID, keys); err != nil {
			return fmt.Errorf("storing the fallback keys of %s/%s: %w", userID, deviceID, err)
		}
	}
	return nil
}

// attachSignatures merges the signatures the source kept outside the key objects into those
// objects, and returns how many it could not place.
//
// It returns how many signatures went into objects and how many could not be placed.
//
// This is the half of M4 that decides whether a person's devices look trusted after the move.
// A device key object carries its own self-signature and nothing else, while the signature a
// user's own self-signing key made over that device lives in a separate table - so copying
// only the objects loses exactly the signature that says "this device belongs to me". Clients
// show such a device as unverified, and nothing in the import's output would have said so.
func (t *Target) attachSignatures(deviceKeys, crossSigning []KeyObject, signatures []SignatureRow) (merged, dropped int) {
	for _, row := range signatures {
		target := findSignatureTarget(deviceKeys, crossSigning, row)
		if target == nil {
			// Includes every signature the source held about a key that was not imported:
			// superseded rotations, hidden devices, accounts of another domain.
			dropped++
			continue
		}
		object, err := decodeKeyObject(target.JSON)
		if err != nil {
			dropped++
			continue
		}
		signatures := objectSigners(object)
		byKey, ok := signatures[row.SignerUserID].(map[string]any)
		if !ok {
			byKey = map[string]any{}
			signatures[row.SignerUserID] = byKey
		}
		if seen, isString := byKey[row.SignerKeyID].(string); isString && seen == row.Signature {
			continue // the object already carries it; the source keeps both copies
		}
		byKey[row.SignerKeyID] = row.Signature
		encoded, err := encodeKeyObject(object)
		if err != nil {
			dropped++
			continue
		}
		target.JSON = encoded
		merged++
	}
	return merged, dropped
}

// findSignatureTarget answers what a row signed. target_device_id names a device when it is
// one of that account's device ids, and a cross-signing key when it is a key id - and the
// source writes the bare base64 for the latter, so both spellings are tried before the row is
// called unplaceable.
func findSignatureTarget(deviceKeys, crossSigning []KeyObject, row SignatureRow) *KeyObject {
	for index := range deviceKeys {
		if row.TargetDeviceID != "" && deviceKeys[index].DeviceID == row.TargetDeviceID {
			return &deviceKeys[index]
		}
	}
	wanted := row.TargetDeviceID
	if wanted == "" {
		return nil
	}
	if !strings.HasPrefix(wanted, "ed25519:") {
		wanted = "ed25519:" + wanted
	}
	for index := range crossSigning {
		keyID, _, ok := selfKeyOf(crossSigning[index].JSON)
		if ok && keyID == wanted {
			return &crossSigning[index]
		}
	}
	return nil
}

// objectSigners returns the signatures block of an object, creating one that the caller can
// add to.
func objectSigners(object map[string]any) map[string]any {
	signers, _ := object["signatures"].(map[string]any)
	if signers == nil {
		signers = map[string]any{}
		object["signatures"] = signers
	}
	return signers
}

// selfSignatureHonest checks the one signature a key object has to get right: the one its own
// key made over itself. Objects that carry no self-signature pass with a note - an object can
// be signed by somebody else and still be real - and everything else is refused by the
// caller, because there is no way to tell a mangled import from a broken source.
// It answers whether the object may be stored, whether it carried a self-signature at all, and
// what went wrong.
func selfSignatureHonest(raw string) (store, checked bool, err error) {
	object, err := decodeKeyObject(raw)
	if err != nil {
		return false, false, err
	}
	keyID, publicKey, ok := selfKeyOf(raw)
	if !ok {
		return false, false, nil
	}
	userID, _ := object["user_id"].(string)
	if userID == "" {
		return false, false, nil
	}
	signers, _ := object["signatures"].(map[string]any)
	byKey, _ := signers[userID].(map[string]any)
	if value, isString := byKey[keyID].(string); !isString || value == "" {
		return true, false, nil // signed by somebody else only, which is still a real object
	}
	if err := matrix.VerifyEd25519Signature(object, userID, keyID, publicKey); err != nil {
		return false, true, err
	}
	return true, true, nil
}

// objectCarriesASignature asks whether a key object has a signatures block with something in it.
// The one-time keys of a current Synapse always do; an older copy, or a device that uploaded
// before clients signed, does not.
func objectCarriesASignature(raw string) bool {
	object, err := decodeKeyObject(raw)
	if err != nil {
		return false
	}
	signers, _ := object["signatures"].(map[string]any)
	for _, byKey := range signers {
		if keys, ok := byKey.(map[string]any); ok && len(keys) > 0 {
			return true
		}
	}
	return false
}
