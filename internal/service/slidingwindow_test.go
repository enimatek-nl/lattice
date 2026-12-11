package service

// A sliding sync window is an index into the rooms a user has, and the list can shrink under a
// client that is paging forward - a leave, a kick, a filter that stopped matching. Clamping both ends
// of the window to the list is correct for a page that runs off the end and wrong for one that starts
// past it: `range: [10,12]` over five rooms must name no rooms, where min on both ends named the room
// at index 4 and delivered it as the new page.

import (
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

func TestASlidingWindowSelectsAPieceOfTheList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window []int
		total  int
		from   int
		to     int
	}{
		{"no window asked means the whole list", nil, 4, 0, 3},
		{"a window inside the list is handed through", []int{1, 2}, 5, 1, 2},
		{"the first room alone", []int{0, 0}, 5, 0, 0},
		{"a window running off the end is cut to the end", []int{3, 9}, 5, 3, 4},
		{"a window past the end names nothing", []int{10, 12}, 5, 0, -1},
		{"a window starting on the last room is that room", []int{4, 9}, 5, 4, 4},
		{"a window starting exactly past the last room names nothing", []int{5, 9}, 5, 0, -1},
		{"an empty list has no page, whatever was asked", []int{0, 3}, 0, 0, -1},
		{"an empty list refuses even the first index", nil, 0, 0, -1},
	} {
		from, to := slidingRangeBounds(tc.window, tc.total)
		if from != tc.from || to != tc.to {
			t.Errorf("%s: window %v over %d rooms gave %d..%d, want %d..%d",
				tc.name, tc.window, tc.total, from, to, tc.from, tc.to)
		}
		// Whatever comes back cannot reach outside the list, and an empty page is always to < from.
		if to >= from && (from < 0 || to >= tc.total) {
			t.Errorf("%s: the page %d..%d reaches outside a list of %d rooms", tc.name, from, to, tc.total)
		}
	}
}

// TestARefusalNamesTheListTheClientChose pins the shape of a sliding-sync refusal for a list whose
// name looks like a formatting verb. The refusal has to quote the name — that is the only way a
// client finds out which of its lists to fix — and quoting it must not read as a broken format
// string. Fuzzing handed this to the target on a docs-only commit (2026-12-12) and the *test* was
// the wrong part: it called any message containing "%!" an accident.
func TestARefusalNamesTheListTheClientChose(t *testing.T) {
	req := matrix.SlidingSyncRequest{Lists: map[string]matrix.SlidingSyncList{
		"%!": {},
		"%s": {},
	}}
	err := checkSlidingRequest(&req)
	if err != nil {
		t.Fatalf("a list without a range is the whole list, not a refusal: %v", err)
	}

	for _, name := range []string{"%!", "%s", "%%"} {
		req := matrix.SlidingSyncRequest{Lists: map[string]matrix.SlidingSyncList{
			name: {Range: []int{0}},
		}}
		err := checkSlidingRequest(&req)
		if err == nil {
			t.Fatalf("a range of one number was accepted for the list %q", name)
		}
		text := err.Error()
		if !strings.Contains(text, name) {
			t.Errorf("the refusal for the list %q does not name it: %q", name, text)
		}
		for _, residue := range []string{"(MISSING)", "(BAD VERB)", "(NOVERB)", "%!("} {
			if strings.Contains(text, residue) {
				t.Errorf("the refusal for %q carries Go's own residue %q: %q", name, residue, text)
			}
		}
	}
}
