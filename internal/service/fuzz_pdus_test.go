package service

import (
	"encoding/json"
	"testing"

	"github.com/enimatek-nl/lattice/internal/eventcrypto"
	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
)

// FuzzPDUFieldReadersRefuseWhatTheyCannotRead points every reader that turns a peer's document into a
// Go value at the rule each one owes: a field it cannot read is *refused*, never quietly answered as
// an empty string, a zero or an empty object that the caller then treats as a fact.
//
// These helpers sit under the whole of incoming federation - the room a PDU belongs to, its depth
// and timestamp, the ids of its parents and its auth chain - so a silent default here does not crash
// anything. It writes an event into the wrong room, or accepts a graph with a hole in it, and the
// room finds out weeks later. That is the class of bug a hand-written test misses by being written
// from the shapes a well-behaved peer sends.
func FuzzPDUFieldReadersRefuseWhatTheyCannotRead(t *testing.F) {
	seeds := []string{
		`{}`,
		`{"room_id":"!room:test.server","event_id":"$id","depth":3,"origin_server_ts":1700000000000}`,
		`{"auth_events":["$a","$b"],"prev_events":[["$a",{"origin":"test.server"}]]}`,
		`{"auth_events":[""],"prev_events":","depth":"3","origin_server_ts":true}`,
		`{"content":"not an object","signatures":[],"hashes":{"sha256":[]}}`,
		`{"event_id":"$Rq2lEqZmBFoWPAVeJILdxCTKcDGJJNPtHlqmNHkCJyo","room_version":"11"}`,
		`{"room_id":"","event_id":"","depth":-9223372036854775809,"type":null}`,
	}
	for _, seed := range seeds {
		t.Add([]byte(seed), "11", "")
		t.Add([]byte(seed), "1", "!inbox:test.server")
	}

	t.Fuzz(func(t *testing.T, document []byte, version, inRoom string) {
		pdu, ok := fuzzObject(document)
		if !ok {
			return
		}

		// The room a PDU names. It may answer the room from the document, the room it arrived in, or -
		// for the versions that carry the room inside the event id - the room read out of that id. What
		// it may not do is invent one: a room for a version that has no way to derive it means an event
		// stored in a room nobody joined.
		if got := roomOfPDU(pdu, version, inRoom); got != "" {
			switch {
			case federation.EventField(pdu, "room_id") == got:
			case inRoom != "" && got == inRoom:
			case eventcrypto.UsesHashedRoomIDs(version):
			default:
				t.Fatalf("roomOfPDU named room %q for version %q without being told it: %s",
					got, version, fuzzClip(document))
			}
		}

		// Id lists: the shape a peer chooses, and the empty id it must never be handed credit for. An
		// empty entry is not an event; a reader that returns one puts a hole into an auth chain that
		// every later check then fails to explain.
		for _, field := range []string{"auth_events", "prev_events", "prev_state"} {
			for _, id := range idsOfPDUList(pdu, field) {
				if id == "" {
					t.Fatalf("%s handed an empty event id to the caller: %s", field, fuzzClip(document))
				}
			}
		}

		// Objects that are not objects come back empty, and empty is not nil: a caller reading
		// `content` must get something it can range over, not a value that behaves like both.
		for _, field := range []string{"content", "unsigned", "signatures", "hashes", "origin"} {
			if objectOf(pdu, field) == nil {
				t.Fatalf("objectOf(%q) returned nil, which a caller cannot tell from an absent field: %s",
					field, fuzzClip(document))
			}
		}

		// Numbers: a timestamp or a depth given as a bool, a string or an object is not a number, and
		// the reader that says "there was one" hands the room a zero that reads as 1970.
		for _, field := range []string{"depth", "origin_server_ts", "age_ts", "membership", "prev_state"} {
			value, ok := numberFieldOK(pdu, field)
			if !ok {
				continue
			}
			if numberField(pdu, field) != value {
				t.Fatalf("the two readers of %q disagree: %d against %d in %s", field,
					numberField(pdu, field), value, fuzzClip(document))
			}
			if value, present := pdu[field]; present {
				switch value.(type) {
				case bool, string, []any, matrix.Object, nil:
					t.Fatalf("numberFieldOK said %q was a number, and it is a %T in %s", field, value,
						fuzzClip(document))
				}
			}
		}

		// A PDU whose canonical form cannot be made is refused by the caller that asked for it, and
		// what does come out must be the same bytes every time it is asked: signedForm feeds both the
		// row we store and the transaction a peer receives next.
		if form, err := signedForm(pdu); err == nil {
			again, err := signedForm(pdu)
			if err != nil || again != form {
				t.Fatalf("signedForm is not repeatable: %q then %q (err %v)",
					fuzzClip([]byte(form)), fuzzClip([]byte(again)), err)
			}
		}
	})
}

// FuzzStoredIDsAndFilterBodiesNeverPanic covers the two readers that take text rather than a decoded
// document: the id arrays stored beside an event, and the grammar of a filter a client saved.
func FuzzStoredIDsAndFilterBodiesNeverPanic(t *testing.F) {
	for _, seed := range []string{
		`[]`, `["","$a"]`, `{"a":1}`, `"text"`, `null`, `[1,2]`,
		`{"room":{"timeline":{"limit":1,"types":["m.room.message"],"not_types":[]},"state":{"lazy_load_members":true}}}`,
		`{"room":{"timeline":{"limit":"twaalf"}}}`,
		`{"presence":{"not_types":"geen lijst"},"account_data":{"types":null}}`,
		`{"org.matrix.msc3874.rel_filters":{"m.reference":[{"key":"type","urls":["https://example.org"]}]}}`,
		`{"room":{"rooms":["!r:test.server"],"_unknown":{"deep":[[[[1]]]]}}}`,
	} {
		t.Add(seed)
	}

	t.Fuzz(func(t *testing.T, body string) {
		// The reader owes two things: not to panic, and to say *nothing* rather than half a list when
		// the column holds something that is not an array of strings - a caller that got `["", 1]` back
		// as ids would go looking for events that cannot exist. What a legitimate array holds
		// (including a string with spaces in it) is not this reader's business.
		if ids := storedIDsOf(body); ids != nil {
			var probe []string
			if err := json.Unmarshal([]byte(body), &probe); err != nil {
				t.Fatalf("storedIDsOf returned %v for a body that is not a list of strings: %s", ids,
					fuzzClip([]byte(body)))
			}
		}
		// An accepted filter must be readable JSON: the check exists so that a saved filter can be
		// applied later without a decoder surprises, and accepting prose would undo that.
		if err := validateFilter(body); err == nil && !json.Valid([]byte(body)) {
			t.Fatalf("validateFilter accepted a body that is not JSON: %s", fuzzClip([]byte(body)))
		}
	})
}

// fuzzObject decodes a document the way the federation paths do, and says whether it is an object at
// all: an array or a bare string is not a PDU and no reader here is asked about it.
func fuzzObject(raw []byte) (matrix.Object, bool) {
	var pdu matrix.Object
	if err := json.Unmarshal(raw, &pdu); err != nil {
		return nil, false
	}
	return pdu, true
}

func fuzzClip(raw []byte) string {
	const room = 240
	if len(raw) > room {
		return string(raw[:room]) + "…"
	}
	return string(raw)
}
