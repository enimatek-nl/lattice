package service

import (
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// TestAnEmptyCitedIDIsNotAParent is the plain test behind the finding the fuzz target made: a peer
// that cites `""` as an auth event or a parent.
//
// Every caller of the id readers treats what comes back as events that exist - the auth chain walks
// them, the graph cites them, the room's forward extremities are advanced to them. So an empty entry
// is not a miss like an unknown id is: it is a hole the walk reports as "a parent we have never seen",
// which no backfill can fill because there is no id to ask a peer about. The judgement refuses the
// event and the readers drop the entry; this test pins both halves, and the fuzz corpus beside it
// keeps the shape from coming back through another field.
func TestAnEmptyCitedIDIsNotAParent(t *testing.T) {
	pdu := matrix.Object{
		"auth_events": []any{"$real", "", []any{"", map[string]any{"origin": "peer.example.org"}}},
		"prev_events": []any{[]any{"$parent", map[string]any{"origin": "peer.example.org"}}, ""},
		"prev_state":  []any{"$state"},
	}

	if got := idsOfPDUList(pdu, "auth_events"); len(got) != 1 || got[0] != "$real" {
		t.Errorf("auth_events handed over %v, want only the id that is one", got)
	}
	if got := idsOfPDUList(pdu, "prev_events"); len(got) != 1 || got[0] != "$parent" {
		t.Errorf("prev_events handed over %v, want only the pair that names an event", got)
	}
	if got := idsOfPDUList(pdu, "prev_state"); len(got) != 1 || got[0] != "$state" {
		t.Errorf("prev_state handed over %v, want the one id it holds", got)
	}

	want := map[string]bool{"auth_events": true, "prev_events": true}
	got := emptyCitedIDs(pdu)
	if len(got) != len(want) {
		t.Fatalf("emptyCitedIDs named %v, want auth_events and prev_events once each", got)
	}
	for _, field := range got {
		if !want[field] {
			t.Errorf("emptyCitedIDs named %q, which holds no empty entry", field)
		}
	}

	// A document that cites nothing empty is not named, and a field that is not a list at all is not
	// a refusal either - the shape check that reads those has its own words for it.
	if named := emptyCitedIDs(matrix.Object{"auth_events": "geen lijst", "prev_events": []any{"$a"}}); len(named) != 0 {
		t.Errorf("a non-list field was named as citing an empty id: %v", named)
	}
}
