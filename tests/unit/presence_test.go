package unit

import (
	"testing"

	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
)

// TestPresenceAnswerFollowsActivity pins what a room shows next to a name.
//
// Presence used to be only what a client had last PUT, and a client that never touches an
// availability button never sends one - so after a takeover, everybody in every room looked
// offline, the person reading the list included. The answer is now derived from the last request
// this server saw, on Synapse's own three clocks (60 s, 5 min, 30 s granularity), and a state the
// account chose by hand can lower that answer but never raise it.
func TestPresenceAnswerFollowsActivity(t *testing.T) {
	const now = int64(1_780_000_000_000)
	cases := []struct {
		name        string
		record      *persist.Presence
		wantState   string
		wantActive  bool
		wantAgoSet  bool
		wantAgo     int64
		wantStatusM string
	}{
		{
			name:       "an account nobody has ever seen is offline",
			record:     nil,
			wantState:  "offline",
			wantActive: false,
		},
		{
			name:       "a request just now is online",
			record:     &persist.Presence{LastActiveMS: now - 1_000},
			wantState:  "online",
			wantActive: true,
			wantAgoSet: true,
			wantAgo:    0, // rounded down to the 30 s granularity
		},
		{
			name:       "a minute ago is no longer online but still not idle",
			record:     &persist.Presence{LastActiveMS: now - 61_000},
			wantState:  "unavailable",
			wantActive: false,
			wantAgoSet: true,
			wantAgo:    60_000, // 61 s, floored to the granularity
		},
		{
			name:       "six minutes ago is offline",
			record:     &persist.Presence{LastActiveMS: now - 6*60_000},
			wantState:  "offline",
			wantActive: false,
			wantAgoSet: true,
			wantAgo:    6 * 60_000,
		},
		{
			name: "a state the account chose is honoured while it is the lower one",
			record: &persist.Presence{
				LastActiveMS: now - 1_000, Declared: "unavailable", SentTS: now - 500, StatusMsg: "in a meeting",
			},
			wantState:   "unavailable",
			wantActive:  true, // typing while marked unavailable is still activity
			wantAgoSet:  true,
			wantAgo:     0,
			wantStatusM: "in a meeting",
		},
		{
			name: "a stated online does not outlive the account",
			record: &persist.Presence{
				LastActiveMS: now - 10*60_000, Declared: "online", SentTS: now - 10*60_000,
			},
			wantState:  "offline",
			wantActive: false,
			wantAgoSet: true,
			wantAgo:    10 * 60_000,
		},
		{
			name: "an explicit offline is believed even the second after a request",
			record: &persist.Presence{
				LastActiveMS: now - 500, Declared: "offline", SentTS: now,
			},
			wantState:  "offline",
			wantActive: true,
			wantAgoSet: true,
			wantAgo:    0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			answer := service.PresenceAnswer(tc.record, now)
			if got := answer["presence"]; got != tc.wantState {
				t.Errorf("presence = %v, want %q", got, tc.wantState)
			}
			if got := answer["currently_active"]; got != tc.wantActive {
				t.Errorf("currently_active = %v, want %v", got, tc.wantActive)
			}
			ago, set := answer["last_active_ago"]
			if set != tc.wantAgoSet {
				t.Fatalf("last_active_ago present = %v, want %v (%v)", set, tc.wantAgoSet, answer)
			}
			if set && ago != tc.wantAgo {
				t.Errorf("last_active_ago = %v, want %d (the age is reported in units of the 30 s write granularity)", ago, tc.wantAgo)
			}
			msg, set := answer["status_msg"]
			if tc.wantStatusM == "" && set {
				t.Errorf("status_msg appeared without one being set: %v", answer)
			}
			if tc.wantStatusM != "" && (!set || msg != tc.wantStatusM) {
				t.Errorf("status_msg = %v, want %q", msg, tc.wantStatusM)
			}
		})
	}
}
