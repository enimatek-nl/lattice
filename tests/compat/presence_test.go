package compat

import (
	"net/http"
	"testing"
)

// TestPresenceFollowsActivity checks the same thing the operator saw from the outside: a person
// reading a room list should not be listed as offline in it.
//
// Presence was stored and never written from activity, so the only way to be anything but offline
// was to send a `PUT /presence/.../status`, which a client does when a human picks an availability
// from a menu and otherwise never. Synapse derives it from requests instead, so Lattice now does
// too; the clocks are pinned in tests/unit/presence_test.go and this test is about the wiring -
// that an ordinary authenticated call is what makes someone present.
func TestPresenceFollowsActivity(t *testing.T) {
	server := NewServer(t)
	wendy := server.Register("wendy", "harbour-light")

	ask := func(localpart string) map[string]any {
		t.Helper()
		resp := server.MustDo(http.MethodGet, "/_matrix/client/v3/presence/@"+localpart+":"+server.serverName+"/status", "", nil, http.StatusOK)
		return resp.Body
	}

	// Nothing has been seen from this account yet, so there is no age to report. An answer of
	// "offline, last active 0 ms ago" would be a server inventing that somebody just left.
	first := ask("wendy")
	if first["presence"] != "offline" {
		t.Fatalf("before any request, presence = %v, want offline (%v)", first["presence"], first)
	}
	if _, found := first["last_active_ago"]; found {
		t.Errorf("an account nobody has seen reports an age: %v", first)
	}

	// One ordinary authenticated call. This is what a client does constantly.
	server.MustDo(http.MethodGet, "/_matrix/client/v3/account/whoami", wendy.Token, nil, http.StatusOK)
	seen := ask("wendy")
	if seen["presence"] != "online" {
		t.Errorf("after a request, presence = %v, want online (%v)", seen["presence"], seen)
	}
	if seen["currently_active"] != true {
		t.Errorf("currently_active = %v, want true (%v)", seen["currently_active"], seen)
	}

	// A state the person chose by hand is honoured, and it survives further activity: choosing
	// "unavailable" and then typing does not put the dot back to green.
	server.MustDo(http.MethodPut, "/_matrix/client/v3/presence/"+wendy.UserID+"/status",
		wendy.Token, map[string]any{"presence": "unavailable", "status_msg": "heads down"}, http.StatusOK)
	server.MustDo(http.MethodGet, "/_matrix/client/v3/account/whoami", wendy.Token, nil, http.StatusOK)
	chosen := ask("wendy")
	if chosen["presence"] != "unavailable" {
		t.Errorf("after choosing unavailable and then typing, presence = %v, want unavailable (%v)", chosen["presence"], chosen)
	}
	if chosen["status_msg"] != "heads down" {
		t.Errorf("status_msg = %v, want the one that was set (%v)", chosen["status_msg"], chosen)
	}

	// Somebody who exists and has asked for nothing: offline rather than an error, and without
	// an age. (An account that does not exist at all is a different answer, and pinned
	// elsewhere: M_NOT_FOUND, because nobody is being described there.)
	server.Register("george", "quiet-as-the-room")
	quiet := ask("george")
	if quiet["presence"] != "offline" {
		t.Errorf("an account that has never made a request: presence = %v, want offline (%v)", quiet["presence"], quiet)
	}
}
