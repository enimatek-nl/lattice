package federation

// An invitation has two outcomes, and only one of them used to reach the person who sent it.
//
// The room's own decision is the membership event: it stands whether or not the neighbour is
// reachable, because a room decides its membership and a server that is down cannot undo that.
// What the peer answered is a separate fact, and until now it went to the log and nowhere else -
// which is how "I invited them and nothing happened" became a question about a room that had in
// fact been answered, in words, by the other server.
//
// The same argument covers the queue: it is the only place that knows why a room stopped talking
// to a server, and reading it meant reading a log full of lines that scrolled past.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/service"
)

// TestAnInvitationSaysWhatThePeerMadeOfIt asks one question three ways: took it, refused it, was
// not there.
func TestAnInvitationSaysWhatThePeerMadeOfIt(t *testing.T) {
	cases := []struct {
		// name is the situation as an operator would describe it.
		name string
		// prepare puts the peer into that situation.
		prepare func(c *cluster)
		want    string
		// wantsInError is what the peer's own words have to be in the answer.
		wantsInError string
	}{
		{
			name:    "delivered",
			want:    "delivered",
			prepare: func(c *cluster) {},
		},
		{
			name: "refused",
			prepare: func(c *cluster) {
				c.holders[serverTwo].set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN","error":"that user does not accept invites"}`))
				}))
			},
			want:         "refused",
			wantsInError: "does not accept invites",
		},
		{
			name:    "unreachable",
			prepare: func(c *cluster) { c.blackout(serverTwo) },
			want:    "unreachable",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			c := newCluster(t)
			one, two := c.one(), c.two()
			alice := one.register("alice", "wonderland")
			bob := two.register("bob", "rubberduck")
			// A room the peer is not part of yet: that is the case with exactly one road,
			// the invite endpoint, and the case whose answer nobody was told.
			roomID := one.createRoom(alice, map[string]any{"preset": "private_chat"})
			flush(t, one)
			testCase.prepare(c)

			report, err := one.svc.InviteRoom(c.t.Context(), roomID, alice.UserID, bob.UserID, "", nil)
			if err != nil {
				// The invitation is the room's decision, and a neighbour that is refusing
				// or absent does not take it back.
				t.Errorf("inviting %s was refused by this server: %v", bob.UserID, err)
			}
			if report == nil {
				t.Fatal("the invitation reported nothing at all")
			}
			if got := one.svc.MembershipOf(c.t.Context(), roomID, bob.UserID); got != matrix.MembershipInvite {
				t.Errorf("the invitation did not stand: %s is %q in %s", bob.UserID, got, roomID)
			}
			if len(report.Servers) != 1 {
				t.Fatalf("the report names %d server(s), want the one server that was asked: %+v",
					len(report.Servers), report.Servers)
			}
			delivery := report.Servers[0]
			if delivery.Server != serverTwo {
				t.Errorf("the report answers for %s, want %s", delivery.Server, serverTwo)
			}
			if delivery.Outcome != testCase.want {
				t.Errorf("the peer %s according to the report, want %s (%s)", delivery.Outcome,
					testCase.want, delivery.Error)
			}
			if testCase.wantsInError != "" && !strings.Contains(delivery.Error, testCase.wantsInError) {
				t.Errorf("the report did not carry the peer's own words %q: %q",
					testCase.wantsInError, delivery.Error)
			}
		})
	}
}

// TestTheInviteEndpointCarriesThePeersAnswer puts the same answer where a support request can
// quote it: the response of the call that made the invitation.
func TestTheInviteEndpointCarriesThePeersAnswer(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := one.createRoom(alice, map[string]any{"preset": "private_chat"})
	flush(t, one)
	c.holders[serverTwo].set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errcode":"M_BAD_JSON","error":"Invalid event JSON"}`))
	}))
	t.Cleanup(func() { c.restore(serverTwo) })

	got := one.mustDo(http.StatusOK, http.MethodPost,
		"/_matrix/client/v3/rooms/"+roomID+"/invite", alice.Token,
		matrix.Object{"user_id": bob.UserID})
	result, ok := got.Body["net.lattice.federation.invite_result"].(map[string]any)
	if !ok {
		t.Fatalf("the answer carried no report of what the peer did: %s", got.Raw)
	}
	servers, _ := result["servers"].([]any)
	if len(servers) != 1 {
		t.Fatalf("the report names %d servers, want 1: %v", len(servers), result["servers"])
	}
	delivery, _ := servers[0].(map[string]any)
	if delivery["outcome"] != "refused" || delivery["server"] != serverTwo {
		t.Errorf("the report says %v of %s, want a refusal by %s", delivery["outcome"], serverTwo, serverTwo)
	}
	if message, _ := delivery["error"].(string); !strings.Contains(message, "Invalid event JSON") {
		t.Errorf("the report did not quote the peer: %q", message)
	}
}

// TestTheQueueSaysWhyNothingIsLeaving reads the queue the way an operator has to: what is waiting
// for the server that is not there, and what it last said.
func TestTheQueueSaysWhyNothingIsLeaving(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	// The first account of a server is its administrator, which is who this endpoint is for.
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := shareRoomByJoin(t, one, two, alice, bob)
	flush(t, one)

	c.blackout(serverTwo)
	one.send(alice, roomID, "held by a peer that is not answering")
	flush(t, one)

	got := one.mustDo(http.StatusOK, http.MethodGet, "/_lattice/federation/queue", alice.Token, nil)
	destinations, _ := got.Body["destinations"].([]any)
	if len(destinations) == 0 {
		t.Fatalf("the queue reported nothing while work for %s was waiting: %s", serverTwo, got.Raw)
	}
	var row map[string]any
	for _, entry := range destinations {
		candidate, _ := entry.(map[string]any)
		if candidate["server"] == serverTwo {
			row = candidate
		}
	}
	if row == nil {
		t.Fatalf("the queue named no work for %s: %v", serverTwo, destinations)
	}
	if txnID, _ := row["txn_id"].(string); txnID == "" {
		t.Errorf("the queue reports no transaction in flight for %s: %v", serverTwo, row)
	}
	// The peer's own words, not a count: this is the field an operator reads to learn why
	// nothing is leaving. The destination is the row's key, so it does not have to repeat.
	if lastErr, _ := row["last_err"].(string); !strings.Contains(lastErr, "unavailable") {
		t.Errorf("the queue did not say what the peer last said: %q", lastErr)
	}
	if tries, _ := row["tries"].(float64); tries < 1 {
		t.Errorf("the queue reports %v attempts for a transaction that was just refused", row["tries"])
	}

	// And narrowing the question to one server still answers it.
	narrow := one.mustDo(http.StatusOK, http.MethodGet,
		"/_lattice/federation/queue?server="+serverTwo, alice.Token, nil)
	if rows, _ := narrow.Body["destinations"].([]any); len(rows) != 1 {
		t.Errorf("asking for %s alone returned %d destinations: %s", serverTwo, len(rows), narrow.Raw)
	}

	// Reading a server's queue is an administrator's question.
	if resp := one.do(http.MethodGet, "/_lattice/federation/queue", "", nil); resp.Status != http.StatusUnauthorized {
		t.Errorf("an anonymous read of the queue: %d, want 401 (%s)", resp.Status, resp.Raw)
	}
	carol := one.register("carol", "humptiedumpty")
	if resp := one.do(http.MethodGet, "/_lattice/federation/queue", carol.Token, nil); resp.Status != http.StatusForbidden {
		t.Errorf("a non-administrator read of the queue: %d, want 403 (%s)", resp.Status, resp.Raw)
	}
}

// TestARefusedInviteIsNotSentAsAnErrorOnTheRoom checks the line the two facts are drawn on: the
// report travels, the status code does not change.
func TestARefusedInviteIsNotSentAsAnErrorOnTheRoom(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := one.createRoom(alice, map[string]any{"preset": "private_chat"})
	flush(t, one)
	c.blackout(serverTwo)

	var report *service.InviteReport
	err := func() (problem error) {
		report, problem = one.svc.InviteRoom(c.t.Context(), roomID, alice.UserID, bob.UserID, "", nil)
		return problem
	}()
	if err != nil {
		t.Fatalf("an unreachable peer turned into an error for the inviter: %v", err)
	}
	if report.Local {
		t.Error("the report calls a remote user a local one")
	}
	if report.Relay {
		t.Error("the report calls an invite-endpoint push a relay")
	}
	if len(report.Refused()) != 0 {
		t.Errorf("an unreachable server was reported as a refusal: %+v", report.Refused())
	}
}
