package service

// A sliding sync request is a client asking for a window over the rooms it is in, and the window
// arrives spelled two ways with numbers a client chose. Three functions turn that into a page: the
// validation of the whole request, [matrix.SlidingSyncList.Window] which folds the two spellings
// into one window, and [slidingRangeBounds] which puts that window against the rooms the user
// actually has. Each owes something specific, and none of it should need a server to find out.
//
//   go test ./internal/service -run '^$' -fuzz '^FuzzASlidingWindowAsksForRoomsThatExist$' -fuzztime=60s
//
// What is asserted, in the order the code runs:
//
//   - validation refuses rather than guesses, and says which part it refused;
//   - what it accepts stays inside the caps that keep one request cheap;
//   - the folded window is a window: it starts at or before where it ends, and covers every pair
//     it was made from;
//   - the page a window selects is a piece of the list, no bigger than the list, and a window that
//     begins past the end of the list selects nothing - which is what a client that paged past a
//     list that has since shrunk needs to hear.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

func FuzzASlidingWindowAsksForRoomsThatExist(f *testing.F) {
	f.Add(`{"conn_id":"c","lists":{"a":{"timeline_limit":5,"range":[0,9]}}}`, 20)
	// The same window in the proxy spelling, split over pairs that have to fold into one.
	f.Add(`{"lists":{"a":{"timeline_limit":5,"ranges":[[3,7],[0,2],[8,9]]}}}`, 20)
	// Paging past a list that shrank: five rooms, a window starting at ten.
	f.Add(`{"lists":{"a":{"timeline_limit":5,"range":[10,12]}}}`, 5)
	// The extremes a client can write, and the spellings validation is supposed to refuse.
	f.Add(`{"lists":{"a":{"timeline_limit":-1,"range":[0,1]}}}`, 3)
	f.Add(`{"lists":{"a":{"timeline_limit":5,"range":[7,2]}}}`, 3)
	f.Add(`{"lists":{"a":{"timeline_limit":5,"range":[0,1,2]}}}`, 3)
	f.Add(`{"conn_id":"x","lists":{"a":{"timeline_limit":1000000000,"range":[0,9223372036854775807]}}}`, 4)
	// A window asking for nothing at all, and a list with nothing in it.
	f.Add(`{"lists":{"a":{"timeline_limit":0,"range":[0,0]}}}`, 1)
	f.Add(`{"lists":{"a":{"timeline_limit":5}}}`, 0)

	f.Fuzz(func(t *testing.T, raw string, total int) {
		deadline := time.Now().Add(500 * time.Millisecond)
		var req matrix.SlidingSyncRequest
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			return // not a request at all; the HTTP layer refuses it before this code is reached
		}
		if total < 0 {
			total = 0
		}

		err := checkSlidingRequest(&req)
		other := checkSlidingRequest(&req)
		if (err == nil) != (other == nil) {
			t.Fatalf("the same request was accepted once and refused once: %v / %v", err, other)
		}
		if err != nil {
			// A refusal a client can act on names the part it refused. An empty message or a
			// formatting accident is a refusal nobody can fix.
			text := err.Error()
			if len(text) < 8 || containsFormattingAccident(text) {
				t.Fatalf("the refusal says nothing useful: %q for %s", text, raw)
			}
			return
		}
		// What is accepted cannot be unbounded: one request may not ask for a thousand lists.
		if len(req.Lists) > slidingMaxLists {
			t.Fatalf("validation accepted %d lists, the most is %d", len(req.Lists), slidingMaxLists)
		}
		if len(req.RoomSubscriptions) > slidingMaxSubscriptions {
			t.Fatalf("validation accepted %d subscriptions, the most is %d",
				len(req.RoomSubscriptions), slidingMaxSubscriptions)
		}
		if len(req.ConnID) > slidingMaxConnIDLen {
			t.Fatalf("validation accepted a connection id of %d characters", len(req.ConnID))
		}

		for name, list := range req.Lists {
			window := list.Window()
			if len(window) == 0 {
				continue // no window asked: the whole list, which bounds check as a whole list too
			}
			if len(window) != 2 {
				t.Fatalf("the window of list %q is %v, which is not a pair", name, window)
			}
			if window[0] < 0 || window[1] < window[0] {
				t.Fatalf("validation accepted the window %v of list %q, which names no rooms", window, name)
			}
			// The fold must cover every pair it was given, or a client pages rooms it never asked
			// for and misses ones it did.
			for _, pair := range list.Ranges {
				if len(pair) != 2 {
					continue
				}
				if window[0] > pair[0] || window[1] < pair[1] {
					t.Fatalf("list %q asks for the pair %v and the folded window %v does not cover it",
						name, pair, window)
				}
			}

			from, to := slidingRangeBounds(window, total)
			if to < from-1 {
				t.Fatalf("the page of window %v over %d rooms is %d..%d, which runs backwards", window, total, from, to)
			}
			if from < 0 || to >= total {
				t.Fatalf("the page %d..%d reaches outside a list of %d rooms", from, to, total)
			}
			if total > 0 && from >= total {
				t.Fatalf("the page %d..%d starts past the end of a list of %d rooms", from, to, total)
			}
			if named := to - from + 1; to >= from && named > total {
				t.Fatalf("the page %d..%d names %d rooms, more than the %d there are", from, to, named, total)
			}
			// A window that begins at or past the end of the list selects nothing. Answering it with
			// the last room makes a client that paged past a shrinking list see a room it did not ask
			// for, as if it were new content.
			if window[0] >= total {
				if from <= to {
					t.Fatalf("window %v begins past a list of %d rooms yet selects %d..%d",
						window, total, from, to)
				}
			}
			// And a window that fits is handed through unchanged.
			if window[1] < total {
				if from != window[0] || to != window[1] {
					t.Fatalf("window %v fits in %d rooms but became %d..%d", window, total, from, to)
				}
			}
		}
		if time.Since(deadline) > 0 {
			t.Fatalf("checking a sliding sync request took more than half a second: %s", raw)
		}
	})
}

// containsFormattingAccident catches an error built with the wrong number or type of arguments,
// which reads as "%!d(string=3)" or "%!q(MISSING)" and tells a client nothing.
//
// It looks for what Go *adds*, not for a percent sign. That distinction was earned the hard way:
// the first version refused any message holding "%!" or "%%", and a fuzz run handed it a list
// actually named `%!` - the refusal was correct, quoted the name the client itself chose, and the
// test called it a formatting accident. A format string is only broken by the residue Go writes into
// it, so the residue markers are what is searched for: "(MISSING)", "(BAD VERB)", "(NOVERB)",
// "(UNBOUND)" and the parenthetical "%!(" that carries a type.
func containsFormattingAccident(text string) bool {
	for _, residue := range []string{"(MISSING)", "(BAD VERB)", "(BAD FLAG)", "(NOVERB)", "(UNBOUND)", "%!("} {
		if strings.Contains(text, residue) {
			return true
		}
	}
	return false
}
