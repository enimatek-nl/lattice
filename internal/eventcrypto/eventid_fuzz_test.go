package eventcrypto

// What this package owes is the identity of an event. A room version says which fields the hash
// covers, a redaction says which ones drop out, and a signature has to survive both. This is the
// trust spine of federation: an event whose id is not its own hash is an event two servers name
// differently, and a signature that still verifies after a redaction is the only difference
// between a legitimate redaction and a forgery.
//
// The inputs are JSON objects a peer could hand us, at every room version we know and at ones we
// do not, with the claims a hostile document brings: wrong types, missing fields, signatures on
// the wrong server, hashes of nothing, a redacts-list in a version that dropped them.
//
//   go test ./internal/eventcrypto -run '^$' -fuzz '^FuzzAnEventsNameIsItsOwnHash$' -fuzztime=60s
//
// Fuzzing finds a panic or a broken invariant, and the invariants here are the ones the
// specification states, so a finding is a bug in a shape we already promised to hold.

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// fuzzVersions are the versions a peer can name for a room we share. A name outside them is legal
// input too: an unknown version must fall back to the oldest rules rather than be guessed at, and
// the target supplies such names as well.

// A fresh key per input would be more honest and less useful: ed25519.GenerateKey ignores its
// reader since Go 1.20. One key per run is what a server has anyway.
var fuzzSigningKey = func() ed25519.PrivateKey {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return priv
}()

func FuzzAnEventsNameIsItsOwnHash(f *testing.F) {
	created, _ := json.Marshal(matrix.Object{"type": "m.room.create", "room_version": "11",
		"sender": "@a:example.org", "content": matrix.Object{"creator": "@a:example.org"},
		"origin": "example.org", "depth": float64(1), "auth_events": matrix.Array{},
		"prev_events": matrix.Array{}, "hashes": matrix.Object{"sha256": "AAAA"},
		"signatures": matrix.Object{}})
	message, _ := json.Marshal(matrix.Object{"type": "m.room.message", "sender": "@a:example.org",
		"room_id": "!r:example.org", "content": matrix.Object{"msgtype": "m.text", "body": "hoi"},
		"redacts": "$x:example.org", "origin": "example.org", "auth_events": matrix.Array{},
		"prev_events": matrix.Array{}})
	f.Add(created, "11")
	f.Add(message, "3")
	f.Add([]byte(`{"type":"m.room.member","content":{},"sender":"@a:example.org","state_key":"@a:example.org"}`), "6")
	f.Add([]byte(`{"type":"m.room.redaction","redacts":"","content":{}}`), "9")
	// A document whose "signatures" is a scalar, whose "auth_events" holds objects, whose "depth"
	// is a string and whose "redacts" is a number: all shapes a broken or hostile peer can send.
	f.Add([]byte(`{"type":"x","signatures":"n","auth_events":[{"a":1}],"depth":"x","redacts":5}`), "v11")
	// A redacted event in the shape version 11 wants.
	f.Add([]byte(`{"type":"m.room.message","sender":"@a:example.org","content":{},"redacts":"$y:example.org",`+
		`"prev_events":[],"auth_events":[]}`), "11")

	f.Fuzz(func(t *testing.T, raw []byte, version string) {
		deadline := time.Now().Add(500 * time.Millisecond)
		fail := func(format string, args ...any) {
			t.Fatalf("%s\nversion %s\nevent %s", fmt.Sprintf(format, args...), version, clip(string(raw), 400))
		}
		var event matrix.Object
		if err := json.Unmarshal(raw, &event); err != nil {
			// Not a JSON object is not an event: every caller refuses it before reaching here. A
			// bare `null` unmarshals into a nil map, which is an empty object to a reader, and the
			// calls below must survive that too.
			return
		}

		// The same document must be named the same way twice, and naming must not rewrite it.
		before := marshal(event)
		id1, err1 := EventID(event, version)
		id2, err2 := EventID(event, version)
		if time.Since(deadline) > 0 {
			fail("naming an event took more than half a second")
		}
		if err1 != nil {
			if err2 == nil {
				fail("naming the same event failed once and worked once: %v / %v", err1, err2)
			}
			// A version that names events by hash must refuse consistently in both places.
			if versionNumber(version) >= 3 {
				if _, hashErr := ReferenceHash(event, version); hashErr == nil {
					fail("EventID refused (%v) while ReferenceHash accepted the same document", err1)
				}
			}
			return
		}
		if err2 != nil || id1 != id2 {
			fail("naming the same event twice gave %q and %q", id1, id2)
		}
		if after := marshal(event); after != before {
			fail("naming an event rewrote it: %s became %s", before, after)
		}

		// Version 3 and up name an event by its hash, and the hash covers the *redacted* form of
		// the version. So the contract is exact, and this checks it field by field: changing a field
		// the version keeps must change the name, and changing one the version drops must not. The
		// second half is not a loophole - it is why a signature survives a redaction, and it covers
		// `redacts` before room version 12 and `origin` and `prev_state` from version 11 on.
		if versionNumber(version) >= 3 {
			redacted := Redact(event, version)
			for key, value := range event {
				text, ok := value.(string)
				if !ok {
					continue
				}
				// The reference hash leaves these two out whatever the version says - the
				// signature covers the bytes, so it cannot be among them.
				if key == "signatures" || key == "unsigned" {
					continue
				}
				_, kept := redacted[key]
				changed := matrix.Object{}
				for k, v := range event {
					changed[k] = v
				}
				changed[key] = text + "fuzz"
				otherID, err := EventID(changed, version)
				if err != nil {
					continue // the change made the event unnameable, which is its own answer
				}
				switch {
				case kept && otherID == id1:
					fail("a version %s event keeps %q, yet changing it leaves the id %s", version, key, id1)
				case !kept && otherID != id1:
					fail("a version %s event drops %q when redacting, yet changing it moves the id from %s to %s",
						version, key, id1, otherID)
				}
			}
		}

		// A signature this code makes must verify, and the redacted form must be a fixed point:
		// redacting what a redaction left must change nothing.
		signed, err := HashAndSign(event, version, fuzzSigningKey, "example.org", "ed25519:a")
		if err != nil {
			if time.Since(deadline) > 0 {
				fail("signing took more than half a second")
			}
			return
		}
		public, _ := fuzzSigningKey.Public().(ed25519.PublicKey)
		if err := EventSignature(signed, version, "example.org", "ed25519:a", public); err != nil {
			fail("a signature this code just made does not verify: %v", err)
		}
		once := RedactedForm(Redact(signed, version), version)
		if twice := RedactedForm(once, version); !equalJSON(once, twice) {
			fail("the redacted form is not a fixed point: %s then %s", clip(marshal(once), 200), clip(marshal(twice), 200))
		}
		// The claim the signing order exists for: a redacted event keeps a signature that checks.
		if redacted := Redact(signed, version); IsRedactedForm(redacted, version) {
			if err := EventSignature(redacted, version, "example.org", "ed25519:a", public); err != nil {
				fail("the redacted copy of a signed event lost its verifiability: %v", err)
			}
		}
		// A hash question must never answer "verified" about a document carrying no hash.
		if event["content_hash"] == nil {
			if err := VerifyContentHash(event, version); err == nil {
				fail("VerifyContentHash accepted an event carrying no content_hash")
			}
		}
		_, _ = ContentHashOf(event, version)
		_, _ = StoredContentHash(event)
		_ = PDUCheck(event, version)
		if time.Since(deadline) > 0 {
			fail("reading an event's hash fields took more than half a second")
		}
	})
}

// versionNumber is the number a version name means, with the fallback EventID itself uses for a
// name it does not know, so the target asks the same question the code answers.
func versionNumber(version string) int {
	if n, err := roomVersionNumber(version); err == nil {
		return n
	}
	return 1
}

func mustMarshal(value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}

func marshal(value any) string { return string(mustMarshal(value)) }

func equalJSON(a, b matrix.Object) bool { return marshal(a) == marshal(b) }

// clip shortens a document for a failure message.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
