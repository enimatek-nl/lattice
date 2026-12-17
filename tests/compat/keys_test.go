package compat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/persist"
)

// fakeDeviceKey builds a device key object in the shape the specification gives one: keys
// named by algorithm *and* device (`curve25519:<device_id>`, `ed25519:<device_id>`), and a
// signature under the account's own name made by that Ed25519 key.
//
// The signature is a placeholder rather than a real one, and that is the honest shape of
// these tests: `/keys/upload` judges the object's shape and its identity, and does not check
// the bytes the key covers — a gap docs/TODO.md names rather than one this helper papers
// over. Everything else the server still never interprets: it stores the JSON and hands the
// same JSON back.
func fakeDeviceKey(userID, deviceID, curve string) map[string]any {
	return map[string]any{
		"user_id":    userID,
		"device_id":  deviceID,
		"algorithms": []string{"m.olm.v1.curve25519-aes-sha2", "m.megolm.v1.aes-sha2"},
		"keys": map[string]string{
			"curve25519:" + deviceID: curve,
			"ed25519:" + deviceID:    "sign-" + curve,
		},
		"signatures": map[string]any{
			userID: map[string]string{"ed25519:" + deviceID: "sig-" + curve},
		},
	}
}

// publishedKey reads what `/keys/query` says one device of one user published, and says
// whether the answer holds that device at all.
func publishedKey(t *testing.T, query Response, userID, deviceID string) (map[string]any, bool) {
	t.Helper()
	devices, _ := query.Body["device_keys"].(map[string]any)
	mine, ok := devices[userID].(map[string]any)
	if !ok {
		return nil, false
	}
	published, ok := mine[deviceID].(map[string]any)
	return published, ok
}

// oneTimeKeys builds a batch of one-time keys with the given prefix.
func oneTimeKeys(prefix string, count int) map[string]any {
	keys := map[string]any{}
	for i := range count {
		id := fmt.Sprintf("signed_curve25519:%s%04d", prefix, i)
		keys[id] = map[string]string{"signed_curve25519": id + "-secret"}
	}
	return keys
}

// keyCounts reads the one_time_key_counts object of an upload response.
func keyCounts(t *testing.T, resp Response) map[string]int64 {
	t.Helper()
	raw, ok := resp.Body["one_time_key_counts"].(map[string]any)
	if !ok {
		t.Fatalf("no one_time_key_counts in %s", resp.Raw)
	}
	counts := map[string]int64{}
	for algorithm, value := range raw {
		count, ok := value.(float64)
		if !ok {
			t.Fatalf("count for %s is not a number: %s", algorithm, resp.Raw)
		}
		counts[algorithm] = int64(count)
	}
	return counts
}

// TestKeyUploadQueryClaim walks the full end-to-end key lifecycle: a device
// publishes its identity key and prekeys, another device looks them up, claims
// each prekey exactly once, and the counts follow along.
func TestKeyUploadQueryClaim(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")

	cases := []struct {
		name    string
		body    map[string]any
		want    int
		errCode string
		counts  map[string]int64
	}{
		{
			name:   "empty upload reports zeros",
			body:   map[string]any{"device_id": alice.DeviceID},
			want:   http.StatusOK,
			counts: map[string]int64{"curve25519": 0, "signed_curve25519": 0, "fallback_curve25519": 0},
		},
		{
			name: "identity key and two prekeys",
			body: map[string]any{
				"device_id":     alice.DeviceID,
				"device_key":    fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-alice"),
				"one_time_keys": oneTimeKeys("A", 2),
			},
			want:   http.StatusOK,
			counts: map[string]int64{"signed_curve25519": 2},
		},
		{
			name: "re-uploading keeps the keys of the device",
			body: map[string]any{
				"device_id":  alice.DeviceID,
				"device_key": fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-alice"),
			},
			want:   http.StatusOK,
			counts: map[string]int64{"signed_curve25519": 2},
		},
		{
			name: "device id that is not the token's",
			body: map[string]any{"device_id": "SOMETHINGELSE"},
			want: http.StatusBadRequest, errCode: "M_INVALID_PARAM",
		},
		{
			name: "key id without an algorithm",
			body: map[string]any{"one_time_keys": map[string]any{"AAAA": map[string]string{"curve25519": "x"}}},
			want: http.StatusBadRequest, errCode: "M_INVALID_PARAM",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := server.Do(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, tc.body)
			if resp.Status != tc.want {
				t.Fatalf("got %d %s, want %d", resp.Status, resp.Raw, tc.want)
			}
			if tc.errCode != "" && resp.ErrCode() != tc.errCode {
				t.Fatalf("errcode = %q, want %q (%s)", resp.ErrCode(), tc.errCode, resp.Raw)
			}
			if tc.counts == nil {
				return
			}
			got := keyCounts(t, resp)
			for algorithm, want := range tc.counts {
				if got[algorithm] != want {
					t.Errorf("%s count = %d, want %d (%s)", algorithm, got[algorithm], want, resp.Raw)
				}
			}
		})
	}

	// A query returns the identity key exactly as it was published.
	query := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", alice.Token, map[string]any{
		"device_keys": map[string]any{alice.UserID: []string{}},
	}, http.StatusOK)
	devices, _ := query.Body["device_keys"].(map[string]any)
	aliceDevices, ok := devices[alice.UserID].(map[string]any)
	if !ok {
		t.Fatalf("no device keys for alice: %s", query.Raw)
	}
	published, ok := aliceDevices[alice.DeviceID].(map[string]any)
	if !ok {
		t.Fatalf("alice's device %s published no keys: %s", alice.DeviceID, query.Raw)
	}
	keys, _ := published["keys"].(map[string]any)
	if keys["curve25519:"+alice.DeviceID] != "curve-alice" {
		t.Errorf("published curve25519 = %v, want curve-alice", keys["curve25519:"+alice.DeviceID])
	}
	if _, ok := query.Body["failures"]; !ok {
		t.Errorf("a key query response must carry failures: %s", query.Raw)
	}

	// A query for a user with no keys returns an empty entry.
	empty := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", alice.Token, map[string]any{
		"device_keys": map[string]any{"@nobody:test.server": []string{}},
	}, http.StatusOK)
	if nested, _ := empty.Body["device_keys"].(map[string]any); len(nested) != 0 {
		t.Errorf("keys were returned for an unknown user: %s", empty.Raw)
	}

	// Each prekey is handed out once, and the counts fall with it.
	claim := func() map[string]any {
		t.Helper()
		resp := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/claim", alice.Token, map[string]any{
			"one_time_keys": map[string]any{alice.UserID: map[string]string{alice.DeviceID: "signed_curve25519"}},
		}, http.StatusOK)
		granted, _ := resp.Body["one_time_keys"].(map[string]any)
		return granted
	}
	first := claim()
	second := claim()
	third := claim()
	if len(first) == 0 || len(second) == 0 {
		t.Fatalf("two prekeys were uploaded but only %d were granted (%v, %v)", len(first)+len(second), first, second)
	}
	if len(third) != 0 {
		t.Errorf("a third claim still received a key: %v", third)
	}
	if sameKey(first, second) {
		t.Errorf("the same one-time key was handed out twice: %v and %v", first, second)
	}

	// A claim for a device that does not exist is simply unanswered.
	unknown := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/claim", alice.Token, map[string]any{
		"one_time_keys": map[string]any{alice.UserID: map[string]string{"NODEVICE": "signed_curve25519"}},
	}, http.StatusOK)
	if granted, _ := unknown.Body["one_time_keys"].(map[string]any); len(granted) != 0 {
		t.Errorf("a claim for an unknown device received keys: %s", unknown.Raw)
	}

	// A key upload requires a token.
	if resp := server.Do(http.MethodPost, "/_matrix/client/v3/keys/upload", "", map[string]any{}); resp.Status != http.StatusUnauthorized {
		t.Errorf("unauthenticated key upload: got %d, want 401 (%s)", resp.Status, resp.Raw)
	}
}

// TestKeyUploadIdentityFieldNames checks that the identity key of a device is
// stored under either name a client may send it under. The specification calls
// the field device_keys - which is what the Rust crypto stack Element uses
// sends - while older clients write device_key. A server that reads only one of
// the two answers the other's upload with 200 and stores nothing, which leaves
// the device out of /keys/query and every signature it makes unresolvable.
func TestKeyUploadIdentityFieldNames(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")

	cases := []struct {
		name  string
		body  map[string]any
		curve string
	}{
		{
			name:  "the spec name device_keys",
			body:  map[string]any{"device_keys": fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-spec")},
			curve: "curve-spec",
		},
		{
			name:  "the legacy name device_key",
			body:  map[string]any{"device_key": fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-legacy")},
			curve: "curve-legacy",
		},
		{
			name: "both names at once, the spec one decides",
			body: map[string]any{
				"device_keys": fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-both"),
				"device_key":  fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-ignored"),
			},
			curve: "curve-both",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"device_id": alice.DeviceID}
			for field, value := range tc.body {
				body[field] = value
			}
			if resp := server.Do(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, body); resp.Status != http.StatusOK {
				t.Fatalf("uploading an identity key: got %d %s, want 200", resp.Status, resp.Raw)
			}
			query := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", alice.Token, map[string]any{
				"device_keys": map[string]any{alice.UserID: []string{}},
			}, http.StatusOK)
			devices, _ := query.Body["device_keys"].(map[string]any)
			mine, _ := devices[alice.UserID].(map[string]any)
			published, ok := mine[alice.DeviceID].(map[string]any)
			if !ok {
				t.Fatalf("%s published no identity key after an upload under %s: %s",
					alice.DeviceID, tc.name, query.Raw)
			}
			keys, _ := published["keys"].(map[string]any)
			if keys["curve25519:"+alice.DeviceID] != tc.curve {
				t.Errorf("the published curve25519 key is %v, want %s (%s)",
					keys["curve25519:"+alice.DeviceID], tc.curve, query.Raw)
			}
		})
	}
}

// TestADeviceKeyUploadIsRefusedWithoutWhatTheSpecificationRequires covers the two objects
// `/keys/upload` used to take without a word: part of a device key — no `algorithms`, no
// `keys`, no `signatures`, which is exactly what Complement's upload suite sends — and an
// object naming somebody else's account or device. Both were answered 200 and stored, and
// both come back out of `/keys/query`: the first as a document a strict reader of the answer
// refuses, which costs the reader the other devices of that user as well; the second as a
// device of a person who never published it.
func TestADeviceKeyUploadIsRefusedWithoutWhatTheSpecificationRequires(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "wonderland")

	// Each case differs from the conforming object in the one thing its name says, so a
	// failure names a field rather than a whole object.
	conforming := fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-good")
	without := func(key map[string]any, field string) map[string]any {
		out := map[string]any{}
		for name, value := range key {
			if name != field {
				out[name] = value
			}
		}
		return out
	}
	with := func(key map[string]any, field string, value any) map[string]any {
		out := without(key, field)
		out[field] = value
		return out
	}

	for _, tc := range []struct {
		name    string
		key     map[string]any
		errCode string
	}{
		{
			name:    "the two names and nothing else",
			key:     map[string]any{"user_id": alice.UserID, "device_id": alice.DeviceID},
			errCode: "M_BAD_JSON",
		},
		{
			name:    "no algorithms",
			key:     without(conforming, "algorithms"),
			errCode: "M_BAD_JSON",
		},
		{
			name:    "no keys",
			key:     without(conforming, "keys"),
			errCode: "M_BAD_JSON",
		},
		{
			// The specification asks for the public part of the key the object is signed with,
			// under the name that says so: `ed25519:<device_id>`.
			name:    "keys without the Ed25519 key of this device",
			key:     with(conforming, "keys", map[string]string{"curve25519:" + alice.DeviceID: "curve-only"}),
			errCode: "M_BAD_JSON",
		},
		{
			name:    "signatures present but empty",
			key:     with(conforming, "signatures", map[string]any{}),
			errCode: "M_BAD_JSON",
		},
		{
			name: "signed under another account's name",
			key: with(conforming, "signatures", map[string]any{
				bob.UserID: map[string]string{"ed25519:" + alice.DeviceID: "sig"},
			}),
			errCode: "M_BAD_JSON",
		},
		{
			// A value naming another account is not a wrong shape, so it is not M_BAD_JSON
			// either: it is a parameter this request is not allowed to carry, which is what the
			// access token decides.
			name:    "the account of another user",
			key:     with(conforming, "user_id", bob.UserID),
			errCode: "M_INVALID_PARAM",
		},
		{
			name:    "the id of another device",
			key:     with(conforming, "device_id", "SOMEMACHINE"),
			errCode: "M_INVALID_PARAM",
		},
	} {
		resp := server.Do(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token,
			map[string]any{"device_id": alice.DeviceID, "device_keys": tc.key})
		if resp.Status != http.StatusBadRequest {
			t.Errorf("%s was accepted with %d, want 400: %s", tc.name, resp.Status, resp.Raw)
			continue
		}
		if code := resp.String("errcode"); code != tc.errCode {
			t.Errorf("%s was refused with %s, want %s: %s", tc.name, code, tc.errCode, resp.Raw)
		}
	}

	// A refused upload published nothing, and the refusal did not cost the device its next
	// attempt: what was wrong was the object, not the session.
	query := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", alice.Token, map[string]any{
		"device_keys": map[string]any{alice.UserID: []string{}},
	}, http.StatusOK)
	if published, ok := publishedKey(t, query, alice.UserID, alice.DeviceID); ok {
		t.Errorf("a refused device key was published anyway: %v", published)
	}
	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_id":   alice.DeviceID,
		"device_keys": conforming,
	}, http.StatusOK)
	query = server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", alice.Token, map[string]any{
		"device_keys": map[string]any{alice.UserID: []string{}},
	}, http.StatusOK)
	published, ok := publishedKey(t, query, alice.UserID, alice.DeviceID)
	if !ok {
		t.Fatalf("a conforming device key was not published after the refusals: %s", query.Raw)
	}
	keys, _ := published["keys"].(map[string]any)
	if keys["ed25519:"+alice.DeviceID] != "sign-curve-good" {
		t.Errorf("the published signing key is %v, want the one uploaded (%s)", keys["ed25519:"+alice.DeviceID], query.Raw)
	}

	// And an upload with no identity key in it at all — the prekey top-up a client repeats on
	// every sync — stays a plain 200: `device_keys` "may be absent if no new identity keys
	// are required". Refusing that would stop encryption working on every server.
	topUp := server.Do(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token,
		map[string]any{"device_id": alice.DeviceID, "one_time_keys": oneTimeKeys("TOPUP", 2)})
	if topUp.Status != http.StatusOK {
		t.Errorf("an upload of one-time keys only is answered %d, want 200: %s", topUp.Status, topUp.Raw)
	}
	if counts := keyCounts(t, topUp); counts["signed_curve25519"] != 2 {
		t.Errorf("the top-up reports %v, want two signed_curve25519 keys", counts)
	}
}

// TestKeyQueryAnswersAPersonWithNoDevices settles what `/keys/query` says about a user this
// server holds who has never published a key. The answer is the user present as an empty
// object: "none, as of now". Leaving them out entirely is what the specification describes
// for a user or device that is *unknown* ("the corresponding user or device is missing from
// the `device_keys` result"), and a person holding an account here is not unknown to us —
// they are only deviceless. A client deciding whether it can write to a room needs the two
// answers to mean different things.
func TestKeyQueryAnswersAPersonWithNoDevices(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "wonderland")
	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_keys": fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-alice"),
	}, http.StatusOK)

	// An account that does not exist, asked in the same breath as one that does.
	ghost := "@nobody:test.server"
	answer := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", alice.Token, map[string]any{
		"device_keys": map[string]any{
			alice.UserID: []string{},
			bob.UserID:   []string{},
			ghost:        []string{},
		},
	}, http.StatusOK)
	devices, ok := answer.Body["device_keys"].(map[string]any)
	if !ok {
		t.Fatalf("the answer carries no device_keys: %s", answer.Raw)
	}
	if _, ok := publishedKey(t, answer, alice.UserID, alice.DeviceID); !ok {
		t.Errorf("%s published a device key and the answer does not show it: %s", alice.UserID, answer.Raw)
	}
	deviceless, ok := devices[bob.UserID].(map[string]any)
	if !ok {
		t.Errorf("%s is missing from device_keys, which is the answer for a user that is unknown; "+
			"a user of this server with no devices is answered as an empty object: %s", bob.UserID, answer.Raw)
	} else if len(deviceless) != 0 {
		t.Errorf("%s has never published a key and the answer lists %d devices: %s", bob.UserID, len(deviceless), answer.Raw)
	}
	if _, present := devices[ghost]; present {
		t.Errorf("%s is not an account on this server and still appears in device_keys: %s", ghost, answer.Raw)
	}
}

// sameKey reports whether two claim responses granted the same key id.
func sameKey(a, b map[string]any) bool {
	for _, byUser := range a {
		for _, byDevice := range byUser.(map[string]any) {
			for keyA := range byDevice.(map[string]any) {
				for _, otherUser := range b {
					for _, otherDevice := range otherUser.(map[string]any) {
						if _, clash := otherDevice.(map[string]any)[keyA]; clash {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// TestKeyFallbackKeys checks that a fallback key keeps being handed out: it is
// the last resort for starting a session, not a single-use prekey.
func TestKeyFallbackKeys(t *testing.T) {
	server := NewServer(t)
	bob := server.Register("bob", "rubberduck")

	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", bob.Token, map[string]any{
		"device_id":     bob.DeviceID,
		"device_key":    fakeDeviceKey(bob.UserID, bob.DeviceID, "curve-bob"),
		"one_time_keys": oneTimeKeys("B", 1),
		"fallback_keys": map[string]any{
			"signed_curve25519:FALLBACK": map[string]string{"signed_curve25519": "fallback-secret"},
		},
	}, http.StatusOK)

	claim := func() (map[string]any, map[string]int64) {
		t.Helper()
		resp := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/claim", bob.Token, map[string]any{
			"one_time_keys": map[string]any{bob.UserID: map[string]string{bob.DeviceID: "signed_curve25519"}},
		}, http.StatusOK)
		granted, _ := resp.Body["one_time_keys"].(map[string]any)
		return granted, keyCounts(t, server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", bob.Token,
			map[string]any{"device_id": bob.DeviceID}, http.StatusOK))
	}

	if granted, _ := claim(); len(granted) == 0 {
		t.Fatal("the ordinary one-time key was not granted")
	}
	first, counts := claim()
	if len(first) == 0 {
		t.Fatal("the fallback key was not granted once the device ran out of prekeys")
	}
	second, _ := claim()
	if len(second) == 0 {
		t.Fatal("the fallback key was consumed; MSC3288 keeps it available")
	}
	if !sameKey(first, second) {
		t.Errorf("the fallback key changed between claims: %v then %v", first, second)
	}
	if counts["signed_curve25519"] != 0 {
		t.Errorf("a fallback key was counted as an ordinary prekey: %v", counts)
	}

	// A sync reports the unused fallback key so the client stops uploading one.
	synced := server.MustSync(bob, "")
	if len(synced.UnusedFallbackKeys) == 0 {
		t.Errorf("sync reported no unused fallback key types: %v", synced.UnusedFallbackKeys)
	}
}

// TestKeySyncCounts checks that every sync carries the one-time key counts, and
// that a key upload wakes other devices with a device_lists section.
func TestKeySyncCounts(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	stranger := server.Register("stranger", "nobodyknows")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat", "name": "Keyring"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)

	// A device that never uploaded keys still gets the counts, at zero.
	synced := server.MustSync(bob, "")
	if synced.DeviceOneTimeCount == nil || len(*synced.DeviceOneTimeCount) == 0 {
		t.Fatalf("sync carries no device_one_time_keys_count: %v", synced.DeviceOneTimeCount)
	}

	// Alice starts a second session and publishes keys for it.
	second := server.Login("alice", "wonderland")
	_, raw := server.Sync(bob, "")
	before := raw.String("next_batch")
	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", second.Token, map[string]any{
		"device_id":     second.DeviceID,
		"device_key":    fakeDeviceKey(alice.UserID, second.DeviceID, "curve-alice-2"),
		"one_time_keys": oneTimeKeys("C", 3),
	}, http.StatusOK)

	// Bob shares a room with alice, so his next sync names her.
	after := server.MustSync(bob, "?since="+before)
	if after.DeviceLists == nil || !contains(after.DeviceLists.Changed, alice.UserID) {
		t.Errorf("bob's sync did not report alice's device change: %+v", after.DeviceLists)
	}

	// The stranger shares no room with alice, so the change is not for them.
	foreign := server.MustSync(stranger, "?since="+before)
	if foreign.DeviceLists != nil && contains(foreign.DeviceLists.Changed, alice.UserID) {
		t.Errorf("a stranger was told about alice's devices: %+v", foreign.DeviceLists)
	}

	// The same window is what GET /keys/changes answers.
	changes := server.MustDo(http.MethodGet, "/_matrix/client/v3/keys/changes?from="+before+"&to="+after.NextBatch,
		bob.Token, nil, http.StatusOK)
	server.MustFields(changes, "changed", "left")
	changed, _ := changes.Body["changed"].([]any)
	if !containsStringOf(changed, alice.UserID) {
		t.Errorf("keys/changes did not list alice: %s", changes.Raw)
	}

	// The counts of the uploading device follow the upload.
	uploader := server.MustSync(second, "?since="+after.NextBatch)
	if uploader.DeviceOneTimeCount == nil || (*uploader.DeviceOneTimeCount)["signed_curve25519"] != 3 {
		t.Errorf("sync reported the wrong key counts for the uploader: %v", uploader.DeviceOneTimeCount)
	}

	// Both token parameters are required.
	if resp := server.Do(http.MethodGet, "/_matrix/client/v3/keys/changes?from=s1", bob.Token, nil); resp.Status != http.StatusBadRequest {
		t.Errorf("keys/changes without to: got %d, want 400 (%s)", resp.Status, resp.Raw)
	}
}

// TestKeyDeviceRemoval checks that key material goes away with its device, so
// other clients stop encrypting for a session that no longer exists.
func TestKeyDeviceRemoval(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	other := server.Register("carol", "sunflower")

	upload := func(session *Session, curve string) {
		server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", session.Token, map[string]any{
			"device_id":     session.DeviceID,
			"device_key":    fakeDeviceKey(session.UserID, session.DeviceID, curve),
			"one_time_keys": oneTimeKeys("D", 2),
		}, http.StatusOK)
	}
	upload(alice, "curve-alice")
	second := server.Login("alice", "wonderland")
	upload(second, "curve-alice-2")

	query := func() map[string]any {
		resp := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", other.Token, map[string]any{
			"device_keys": map[string]any{alice.UserID: []string{}},
		}, http.StatusOK)
		devices, _ := resp.Body["device_keys"].(map[string]any)
		own, _ := devices[alice.UserID].(map[string]any)
		return own
	}
	if len(query()) != 2 {
		t.Fatalf("expected two devices with keys, got %v", query())
	}

	// A device filter narrows the query to the named devices.
	filtered := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", other.Token, map[string]any{
		"device_keys": map[string]any{alice.UserID: []string{second.DeviceID}},
	}, http.StatusOK)
	devices, _ := filtered.Body["device_keys"].(map[string]any)
	own, _ := devices[alice.UserID].(map[string]any)
	if len(own) != 1 || own[second.DeviceID] == nil {
		t.Errorf("the device filter did not narrow the query: %s", filtered.Raw)
	}

	// Deleting a device asks for the password, and the challenge comes back when it is
	// not given: an access token alone is not proof that whoever holds it knows it.
	challenge := server.Do(http.MethodDelete, "/_matrix/client/v3/devices/"+second.DeviceID, alice.Token, nil)
	if challenge.Status != http.StatusUnauthorized {
		t.Errorf("deleting a device without authentication: got %d %s, want 401", challenge.Status, challenge.Raw)
	}
	if flows, ok := challenge.Body["flows"].([]any); !ok || len(flows) == 0 {
		t.Errorf("the challenge names no flows: %s", challenge.Raw)
	}
	if session, ok := challenge.Body["session"].(string); !ok || session == "" {
		t.Errorf("the challenge carries no session: %s", challenge.Raw)
	}
	server.MustDo(http.MethodDelete, "/_matrix/client/v3/devices/"+second.DeviceID, alice.Token, map[string]any{
		"auth": map[string]any{"type": "m.login.password", "user": "alice", "password": "wonderland"},
	}, http.StatusOK)
	remaining := query()
	if len(remaining) != 1 || remaining[alice.DeviceID] == nil {
		t.Errorf("the keys of the deleted device survived: %v", remaining)
	}

	// Deactivating the account takes the rest with it.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/account/deactivate", alice.Token, map[string]any{
		"auth": map[string]any{"type": "m.login.password", "user": "alice", "password": "wonderland"},
	}, http.StatusOK)
	if left := query(); len(left) != 0 {
		t.Errorf("a deactivated account still publishes keys: %v", left)
	}
}

// TestThirdPartyAndTurn covers the endpoints that ask for services Lattice does
// not run: an empty protocol list and an empty TURN configuration answer them
// without the 404 that makes clients show an error.
func TestThirdPartyAndTurn(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")

	protocols := server.MustDo(http.MethodGet, "/_matrix/client/v3/thirdparty/protocols", "", nil, http.StatusOK)
	if len(protocols.Body) != 0 {
		t.Errorf("the protocol list should be empty: %s", protocols.Raw)
	}

	cases := []struct {
		method string
		path   string
		token  string
		want   int
	}{
		{method: http.MethodGet, path: "/_matrix/client/v3/thirdparty/protocol/matrix", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/_matrix/client/v3/thirdparty/user", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/_matrix/client/v3/thirdparty/user/matrix", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/_matrix/client/v3/thirdparty/location", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/_matrix/client/v3/thirdparty/location/matrix", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/_matrix/client/v3/voip/turnServer", want: http.StatusUnauthorized},
		{method: http.MethodGet, path: "/_matrix/client/v3/voip/turnServer", token: alice.Token, want: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp := server.Do(tc.method, tc.path, tc.token, nil)
			if resp.Status != tc.want {
				t.Fatalf("got %d %s, want %d", resp.Status, resp.Raw, tc.want)
			}
		})
	}

	turn := server.MustDo(http.MethodGet, "/_matrix/client/v3/voip/turnServer", alice.Token, nil, http.StatusOK)
	// A homeserver without TURN answers with an EMPTY object, exactly as Synapse
	// does (synapse/rest/client/voip.py returns 200 {}): clients detect "no
	// TURN" by the document having no keys at all. Answering 200 with empty
	// values instead is what matrix-js-sdk reads as a configured-but-broken
	// TURN server, and it builds `{urls: []}` into RTCPeerConnection from it -
	// which Chrome rejects with "ICE server parsing failed: Empty uri" (measured
	// 2026-12-17 against an Element Web voice-call attempt on this server).
	if len(turn.Body) != 0 {
		t.Errorf("the TURN document must be empty like Synapse's, got: %s", turn.Raw)
	}
}

// contains reports whether needle is in the list.
func contains(list []string, needle string) bool {
	for _, item := range list {
		if item == needle {
			return true
		}
	}
	return false
}

// containsStringOf reports whether needle is in a decoded JSON array.
func containsStringOf(list []any, needle string) bool {
	for _, item := range list {
		if item == needle {
			return true
		}
	}
	return false
}

// TestKeyDeviceListEcho checks that a device is not told about the device list
// changes it caused itself. Every key upload records such a change so the user's
// other devices learn about it, but echoed back to the device that made it the
// client fetches its own keys, and a client that re-uploads keys after fetching
// them queries keys over and over.
func TestKeyDeviceListEcho(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"invite": []string{bob.UserID}})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/join", bob.Token, map[string]any{}, http.StatusOK)

	// A second device of the same user, and the other user in the room, both exist
	// before the upload and both start from a token that already covers the change
	// which made the second device appear.
	watcher := server.Login("alice", "wonderland")
	for _, session := range []*Session{alice, watcher, bob} {
		started, _ := server.Sync(session, "?timeout=0")
		session.NextBatch = started.NextBatch
	}

	uploaded := server.Do(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_id":     alice.DeviceID,
		"device_key":    fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-alice"),
		"one_time_keys": oneTimeKeys("ECHO", 1),
	})
	if uploaded.Status != http.StatusOK {
		t.Fatalf("uploading keys: %d %s", uploaded.Status, uploaded.Raw)
	}

	own, _ := server.SyncSince(alice, 0)
	if own.DeviceLists != nil && contains(own.DeviceLists.Changed, alice.UserID) {
		t.Errorf("alice was told about her own key upload: %v", own.DeviceLists.Changed)
	}
	watchSync, _ := server.SyncSince(watcher, 0)
	if watchSync.DeviceLists == nil || !contains(watchSync.DeviceLists.Changed, alice.UserID) {
		t.Errorf("alice's other device was not told about the upload: %+v", watchSync.DeviceLists)
	}
	bobSync, _ := server.SyncSince(bob, 0)
	if bobSync.DeviceLists == nil || !contains(bobSync.DeviceLists.Changed, alice.UserID) {
		t.Errorf("the other user was not told about the upload: %+v", bobSync.DeviceLists)
	}
}

// elementOneTimeKeys builds a batch the way Element and matrix-js-sdk upload it:
// the key under "key", signed by the device's ed25519 key, with the signatures
// next to it. The homeserver cannot read those signatures, so its only job is to
// hand the same object back to whoever claims the key.
func elementOneTimeKeys(userID, deviceID, prefix string, count int) map[string]any {
	keys := map[string]any{}
	for i := range count {
		id := fmt.Sprintf("signed_curve25519:%s%04d", prefix, i)
		keys[id] = map[string]any{
			"key": id + "-secret",
			"signatures": map[string]any{
				userID: map[string]string{"ed25519:" + deviceID: "sig-" + id},
			},
		}
	}
	return keys
}

// TestOneTimeKeyTopUpKeepsThePool pins what a second, smaller upload means. A
// client tops up: it counts the keys the server holds, and uploads enough to
// reach its target (100 for every known client). Replacing the pool instead of
// adding to it makes that count hover below the target forever, so the client
// uploads on every sync - Element Web does exactly that, one /keys/upload per
// sync, and the key a device offers is gone before anybody can claim it.
func TestOneTimeKeyTopUpKeepsThePool(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")

	upload := func(batch map[string]any) map[string]int64 {
		t.Helper()
		resp := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
			"device_id":     alice.DeviceID,
			"device_key":    fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-alice"),
			"one_time_keys": batch,
		}, http.StatusOK)
		return keyCounts(t, resp)
	}
	available := upload(oneTimeKeys("FULL", 100))
	if available["signed_curve25519"] != 100 {
		t.Fatalf("after 100 keys: %v", available)
	}

	// A top-up of 48 on a full device cannot raise the count, but it must not
	// lower it either: the 100 keys still on offer stay on offer.
	after := upload(oneTimeKeys("TOP", 48))
	if after["signed_curve25519"] != 100 {
		t.Errorf("a top-up shrank the pool to %d keys: %v", after["signed_curve25519"], after)
	}
	// Retrying an upload is not adding the same keys twice.
	retried := upload(oneTimeKeys("TOP", 48))
	if retried["signed_curve25519"] != 100 {
		t.Errorf("a repeated upload changed the count to %d: %v", retried["signed_curve25519"], retried)
	}

	// The count a sync reports is what the client tops up from, so it has to agree
	// with the upload response.
	synced := server.MustSync(alice, "?timeout=0")
	if synced.DeviceOneTimeCount == nil {
		t.Fatalf("a sync with a device token carries no key counts")
	}
	if got := (*synced.DeviceOneTimeCount)["signed_curve25519"]; got != 100 {
		t.Errorf("sync reports %d one-time keys, want 100: %+v", got, synced.DeviceOneTimeCount)
	}

	// And the pool the client counted is really claimable: every claim gets a
	// different key, and the count follows.
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		granted := claimKeys(t, server, alice, alice)
		if len(granted) == 0 {
			t.Fatalf("claim %d got no key, want the pool to hold 100", i)
		}
		id := keyIDOf(granted)
		if id == "" {
			t.Fatalf("claim %d returned no key id: %v", i, granted)
		}
		if seen[id] {
			t.Fatalf("key %s was handed out twice", id)
		}
		seen[id] = true
	}
	if extra := claimKeys(t, server, alice, alice); len(extra) != 0 {
		t.Errorf("a 101st claim still got a key: %v", extra)
	}
	drained := server.MustSync(alice, "?timeout=0")
	if drained.DeviceOneTimeCount == nil {
		t.Fatalf("a sync with a device token carries no key counts")
	}
	if got := (*drained.DeviceOneTimeCount)["signed_curve25519"]; got != 0 {
		t.Errorf("after the pool was drained sync reports %d keys, want 0", got)
	}
}

// TestOneTimeKeysComeBackAsUploaded pins the shape of a claimed key. The claiming
// device verifies the signature over the key object, so a server that stores or
// rewrites the object on the way in hands out a key that cannot be verified: the
// claimer cannot open an Olm session, and the room key that would follow never
// reaches the other side.
func TestOneTimeKeysComeBackAsUploaded(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")

	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_id":     alice.DeviceID,
		"device_key":    fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-alice"),
		"one_time_keys": elementOneTimeKeys(alice.UserID, alice.DeviceID, "SHAPE", 1),
	}, http.StatusOK)

	granted := claimKeys(t, server, bob, alice)
	object := keyObjectOf(t, granted)
	if object["key"] != "signed_curve25519:SHAPE0000-secret" {
		t.Errorf("the claimed key = %v, want the uploaded key: %v", object["key"], granted)
	}
	signatures, ok := object["signatures"].(map[string]any)
	if !ok || len(signatures) == 0 {
		t.Fatalf("the claimed key carries no signature, so it cannot be verified: %v", object)
	}
	deviceSig, ok := signatures[alice.UserID].(map[string]any)
	if !ok || deviceSig["ed25519:"+alice.DeviceID] == nil {
		t.Errorf("the signature is not the one the device made: %v", signatures)
	}

	// A fallback key keeps its flag and its signature too: the specification
	// describes both as properties of the key object, and MSC3288 says a client
	// tells a fallback key apart by that flag.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_id": alice.DeviceID,
		"fallback_keys": map[string]any{
			"signed_curve25519:FALLBACK": map[string]any{
				"fallback": true,
				"key":      "fallback-secret",
				"signatures": map[string]any{
					alice.UserID: map[string]string{"ed25519:" + alice.DeviceID: "sig-fallback"},
				},
			},
		},
	}, http.StatusOK)
	if synced := server.MustSync(alice, "?timeout=0"); len(synced.UnusedFallbackKeys) == 0 {
		t.Errorf("a stored fallback key is not reported as unused: %+v", synced)
	}

	fallback := claimKeys(t, server, bob, alice)
	object = keyObjectOf(t, fallback)
	if object["fallback"] != true {
		t.Errorf("the claimed fallback key lost its flag: %v", object)
	}
	if object["key"] != "fallback-secret" {
		t.Errorf("the claimed fallback key = %v, want the uploaded secret", object["key"])
	}
	if signatures, ok := object["signatures"].(map[string]any); !ok || len(signatures) == 0 {
		t.Errorf("the claimed fallback key carries no signature: %v", object)
	}
	// A fallback key is not consumed: a second claim gets the same one, which is
	// MSC3288's point.
	again := claimKeys(t, server, bob, alice)
	if keyIDOf(again) != "signed_curve25519:FALLBACK" {
		t.Errorf("the second claim got %v, want the fallback key handed out again", again)
	}
}

// TestClaimedOneTimeKeysSurviveTopUp pins that a key another device already took
// cannot be revived or reissued by the owner uploading more keys.
func TestClaimedOneTimeKeysSurviveTopUp(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")

	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_id":     alice.DeviceID,
		"device_key":    fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-alice"),
		"one_time_keys": oneTimeKeys("SURV", 3),
	}, http.StatusOK)

	taken := keyIDOf(claimKeys(t, server, bob, alice))
	if taken == "" {
		t.Fatalf("bob got no key: %v", taken)
	}
	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_id":     alice.DeviceID,
		"one_time_keys": oneTimeKeys("FRESH", 2),
	}, http.StatusOK)

	seen := map[string]bool{taken: false}
	for i := 0; i < 4; i++ {
		id := keyIDOf(claimKeys(t, server, bob, alice))
		if id == "" {
			t.Fatalf("claim %d got no key, want 2 taken plus 2 fresh ones", i)
		}
		if id == taken {
			t.Fatalf("the claimed key %s was handed out again", taken)
		}
		seen[id] = true
	}
	if len(seen) != 5 {
		t.Errorf("claims returned %v, want four different keys on top of the taken one", seen)
	}
	if extra := claimKeys(t, server, bob, alice); len(extra) != 0 {
		t.Errorf("a claim after the pool is empty still got a key: %v", extra)
	}
}

// claimKeys asks for a one-time key of target and returns the one_time_keys
// object of the response.
func claimKeys(t *testing.T, server *Server, requester, target *Session) map[string]any {
	t.Helper()
	resp := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/claim", requester.Token, map[string]any{
		"one_time_keys": map[string]any{target.UserID: map[string]string{target.DeviceID: "signed_curve25519"}},
	}, http.StatusOK)
	granted, _ := resp.Body["one_time_keys"].(map[string]any)
	return granted
}

// keyIDOf digs the single key id out of a claim response, or "".
func keyIDOf(granted map[string]any) string {
	for _, devices := range granted {
		byDevice, ok := devices.(map[string]any)
		if !ok {
			continue
		}
		for _, keys := range byDevice {
			object, ok := keys.(map[string]any)
			if !ok {
				continue
			}
			for id := range object {
				return id
			}
		}
	}
	return ""
}

// keyObjectOf returns the single key object of a claim response.
func keyObjectOf(t *testing.T, granted map[string]any) map[string]any {
	t.Helper()
	id := keyIDOf(granted)
	if id == "" {
		t.Fatalf("no key was granted: %v", granted)
	}
	for _, devices := range granted {
		byDevice, _ := devices.(map[string]any)
		for _, keys := range byDevice {
			object, _ := keys.(map[string]any)
			if entry, ok := object[id].(map[string]any); ok {
				return entry
			}
		}
	}
	t.Fatalf("key %s is not in the response: %v", id, granted)
	return nil
}

// TestUpgradeDropsUnverifiableOneTimeKeys covers the database an older Lattice
// left behind. Uploads used to be rewritten into {"signed_curve25519": "..."},
// which dropped the signature the device made over the key object, so every key
// such a server stored was useless to whoever claimed it. An upgrade has to throw
// those rows away: without that, a fixed server keeps handing out broken keys
// until the pool drains, and the user still cannot decrypt.
func TestUpgradeDropsUnverifiableOneTimeKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lattice.db")
	db, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	legacy := []*persist.OneTimeKey{
		{UserID: "@old:test.server", DeviceID: "OLD", KeyID: "signed_curve25519:LEGACY",
			Algorithm: "signed_curve25519", KeyJSON: `{"signed_curve25519":"no-signature"}`,
			StoredTS: time.Now().UnixMilli()},
		{UserID: "@old:test.server", DeviceID: "OLD", KeyID: "signed_curve25519:SIGNED",
			Algorithm: "signed_curve25519",
			KeyJSON:   `{"key":"a-key","signatures":{"@old:test.server":{"ed25519:OLD":"sig"}}}`,
			StoredTS:  time.Now().UnixMilli()},
		{UserID: "@old:test.server", DeviceID: "OLD", KeyID: "curve25519:PLAIN",
			Algorithm: "curve25519", KeyJSON: `{"curve25519":"never-signed-by-design"}`,
			StoredTS: time.Now().UnixMilli()},
		{UserID: "@old:test.server", DeviceID: "OLD", KeyID: "signed_curve25519:TAKEN",
			Algorithm: "signed_curve25519", KeyJSON: `{"signed_curve25519":"already-claimed"}`,
			StoredTS: time.Now().UnixMilli(), ClaimedTS: time.Now().UnixMilli()},
	}
	if err := db.OneTimeKeyRepo.Add(legacy); err != nil {
		t.Fatalf("storing the legacy rows: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing: %v", err)
	}

	again, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("reopening the database: %v", err)
	}
	defer func() { _ = again.Close() }()

	survivors, err := again.OneTimeKeyRepo.Available("@old:test.server", "OLD", "signed_curve25519", false, 10)
	if err != nil {
		t.Fatalf("reading what survived: %v", err)
	}
	if len(survivors) != 1 || survivors[0].KeyID != "signed_curve25519:SIGNED" {
		t.Errorf("the repaired pool is %v, want only the signed key", keyIDs(survivors))
	}

	// An algorithm whose keys are unsigned by design is nobody to clean up.
	plain, err := again.OneTimeKeyRepo.Available("@old:test.server", "OLD", "curve25519", false, 10)
	if err != nil {
		t.Fatalf("reading the unsigned-algorithm keys: %v", err)
	}
	if len(plain) != 1 {
		t.Errorf("curve25519 keys after the repair: %v, want the one that was stored", keyIDs(plain))
	}

	// A key that was already handed out stays for the retention window: the
	// sessions built with it live on the devices that took part, and deleting the
	// row would not undo anything.
	var claimed int64
	if err := again.GORM().Unscoped().Model(&persist.OneTimeKey{}).
		Where("key_id = ?", "signed_curve25519:TAKEN").Count(&claimed).Error; err != nil {
		t.Fatalf("counting the claimed row: %v", err)
	}
	if claimed != 1 {
		t.Errorf("the claimed legacy row is gone; want it kept for the retention window")
	}
}

// keyIDs names a batch of stored keys.
func keyIDs(keys []*persist.OneTimeKey) []string {
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.KeyID)
	}
	return ids
}

// TestAClaimedOneTimeKeyIsNamedTheWayTheClientUploadedIt pins the name a granted prekey travels
// under, which is the one part of a claim a client cannot guess: the name carries the algorithm, and
// `matrix-sdk-crypto` reads the algorithm *out of the name* to decide what kind of key it holds. A
// bare id there is not a cosmetic difference - the Olm session is never built and the sender answers
// the recipient's devices with `m.room_key.withheld` / `m.no_olm`, which is exactly how a house full
// of "Unable to decrypt" started on 2026-12-12.
//
// Both shapes are in this house: a client that uploads names its keys `signed_curve25519:AAAAHQ`,
// and a row imported from Synapse carries Synapse's own bare `AAAAHQ` next to an algorithm column.
// The answer to a claim is the same for both, because the peer was never part of our migration.
func TestAClaimedOneTimeKeyIsNamedTheWayTheClientUploadedIt(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")

	server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/upload", alice.Token, map[string]any{
		"device_keys": fakeDeviceKey(alice.UserID, alice.DeviceID, "curve-claimname"),
		"one_time_keys": map[string]any{
			"signed_curve25519:AAAAHQ": map[string]any{"key": "hQmK3Yq0m0kQ0k2m0kQ0k2m0kQ0k2m0kQ0k2m0kQ0k2"},
		},
	}, http.StatusOK)

	granted := func() map[string]any {
		t.Helper()
		resp := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/claim", bob.Token, map[string]any{
			"one_time_keys": map[string]any{alice.UserID: map[string]string{alice.DeviceID: "signed_curve25519"}},
		}, http.StatusOK)
		var answer map[string]any
		if err := json.Unmarshal(resp.Raw, &answer); err != nil {
			t.Fatalf("the claim answer is not the shape a peer reads: %v (%s)", err, resp.Raw)
		}
		keys, _ := answer["one_time_keys"].(map[string]any)
		if keys == nil {
			t.Fatalf("the claim answer has no one_time_keys at all: %s", resp.Raw)
		}
		return keys
	}
	assertNamed := func(where string, answer map[string]any) {
		t.Helper()
		users, _ := answer[alice.UserID].(map[string]any)
		if users == nil {
			t.Fatalf("%s: the answer names nobody: %v", where, answer)
		}
		devices, _ := users[alice.DeviceID].(map[string]any)
		if len(devices) == 0 {
			t.Fatalf("%s: the answer carries no key for %s: %v", where, alice.DeviceID, answer)
		}
		for name, value := range devices {
			object, _ := value.(map[string]any)
			if !strings.HasPrefix(name, "signed_curve25519:") {
				t.Errorf("%s: the granted prekey is named %q, want a name that carries its algorithm - "+
					"a client that cannot read the algorithm from the name never opens an Olm session and "+
					"answers with m.no_olm: %v", where, name, object)
			}
			if key, _ := object["key"].(string); key == "" {
				t.Errorf("%s: the granted prekey carries no key: %v", where, object)
			}
		}
	}
	assertNamed("a key the client uploaded itself", granted())

	// En dezelfde vraag over een rij zoals de importeur hem schreef: kaal id, algoritme in een kolom.
	if err := server.db.OneTimeKeyRepo.Add([]*persist.OneTimeKey{{
		UserID: alice.UserID, DeviceID: alice.DeviceID,
		KeyID: "AAAAAA", Algorithm: "signed_curve25519",
		KeyJSON:  `{"key":"hQmK3Yq0m0kQ0k2m0kQ0k2m0kQ0k2m0kQ0k2m0kQ0k3"}`,
		StoredTS: time.Now().UnixMilli(),
	}}); err != nil {
		t.Fatalf("writing a row in the importer's shape: %v", err)
	}
	assertNamed("a key imported from Synapse", granted())
}
