package unit

import (
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/push"
)

// FuzzPushPatternMatchingFinishes puts a push rule's pattern and an event's body next to each other
// and asks only that the answer arrives.
//
// This is not matchiness but arithmetic: `.m.rule.contains_display_name` and
// `.m.rule.contains_user_name` run over the body of *every* event the server notifies about, for
// every member's rules, on the path that delivers a push. A pattern that costs the square of the
// body length is therefore not one slow request; it is a server that gets slower in proportion to how
// busy its rooms are, and the rule is usually somebody's display name, which nobody will ever look at
// again. Patterns come from stored push rules, which a client may write.
func FuzzPushPatternMatchingFinishes(t *testing.F) {
	for _, seed := range [][2]string{
		{"", ""},
		{"alice", "alice wonderland"},
		{"@room", "shout @room now"},
		{"*a*a*a*a*a*b", strings.Repeat("a", 4096)},
		{"*a*a*a*a*a*", strings.Repeat("a", 4096)},
		{"a.b.c.d.e.f.g.h.i.j.k.l.m.n.o.p.q.r.s.t.u.v.w.x.y.z", strings.Repeat("az.", 400)},
		{"*é", strings.Repeat("e", 2048)},
		{"\x00*", strings.Repeat("\x00", 1024)},
		{"*" + strings.Repeat("x", 256), strings.Repeat("x", 65536)},
	} {
		t.Add(seed[0], seed[1])
	}

	t.Fuzz(func(t *testing.T, pattern, value string) {
		started := time.Now()
		matched := push.GlobMatch(pattern, value)
		word := push.WordContains(value, pattern)
		if spent := time.Since(started); spent > fuzzMatchingBudget {
			t.Fatalf("matching a %d byte pattern against %d bytes took %s (glob %v, word %v): push rules "+
				"run over every event this server notifies about",
				len(pattern), len(value), spent, matched, word)
		}
	})
}

// fuzzMatchingBudget is generous by design: the point is not to measure microseconds, which a shared
// runner would fail on its own, but to notice the shape that costs seconds. A minute of CI CPU is not
// what this rule protects; a stuck delivery loop is.
const fuzzMatchingBudget = 250 * time.Millisecond
