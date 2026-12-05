package federation

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/service"
)

// A room that lives elsewhere teaches a joining server its *state*, not its *past*: the
// /send_join answer carries the members, the rules and the name, and the messages before
// the join are simply not on the new server. That is fine until somebody opens the room and
// scrolls up, which is the first thing a person does in a room they have just been added to.
// What they meet today is their own join event and silence below it - and the silence is a
// choice this server makes by never asking, because `GET /backfill` is the endpoint that
// answers "what happened before this event" and this server has never once asked it of a
// peer.
//
// Asking is the whole feature, so these tests are about the asking and about the three ways
// it can be wrong: asking when there is nothing to ask (a room whose beginning this server
// holds), believing what comes back without judging it, and letting a room's past move its
// present.

// TestALateJoinerReadsTheHistoryItMissed is the reported gap: bob joins a room that lives on
// another server, asks for its history, and gets it.
func TestALateJoinerReadsTheHistoryItMissed(t *testing.T) {
	cluster := newCluster(t)
	hs1, hs2 := cluster.one(), cluster.two()
	stop := hs2.svc.StartFederationOutbox(context.Background(), 20*time.Millisecond)
	defer stop()

	alice := hs1.register("alice", "rubberduck")
	roomID := hs1.createRoom(alice, map[string]any{"preset": "public_chat", "name": "a room with a past"})
	for _, body := range []string{"before bob", "still before bob", "and once more"} {
		hs1.send(alice, roomID, body)
	}

	bob := hs2.register("bob", "teatime")
	if got := joinVia(hs2, bob, roomID, serverOne); got.Status != http.StatusOK {
		t.Fatalf("bob joining %s via %s: status %d (body %s), want 200", roomID, serverOne, got.Status, got.Raw)
	}
	awaitMembership(t, hs1, roomID, bob.UserID, matrix.MembershipJoin)

	// What bob's own server holds before asking anybody, so the assertion below cannot be
	// satisfied by a join that handed over more than a join does.
	held, err := hs2.db.EventRepo.Timeline(roomID, 0, 200)
	if err != nil {
		t.Fatalf("reading what %s holds of %s: %v", hs2.name, roomID, err)
	}
	for _, row := range held {
		if row.Type == matrix.TypeMessage {
			t.Fatalf("%s already holds a message of %s before asking anyone (%s): this test is about the asking",
				hs2.name, roomID, row.EventID)
		}
	}

	asks := service.BackfillAsks()
	page := hs2.mustDo(http.StatusOK, http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=50", bob.Token, nil)
	chunk, _ := page.Body["chunk"].([]any)

	got := map[string]bool{}
	for _, entry := range chunk {
		event, _ := entry.(map[string]any)
		if event["type"] != matrix.TypeMessage {
			continue
		}
		content, _ := event["content"].(map[string]any)
		body, _ := content["body"].(string)
		got[body] = true
	}
	for _, want := range []string{"before bob", "still before bob", "and once more"} {
		if !got[want] {
			t.Errorf("bob cannot read %q of %s, which happened before he joined: the page carried %d event(s) and these bodies %v",
				want, roomID, len(chunk), got)
		}
	}
	if service.BackfillAsks() == asks {
		t.Error("the history arrived without asking a peer for it, which is not a road to a room's past")
	}

	// The room's present stays on top. A backfilled past has to sort *below* what this server
	// made for itself, or a client reading the room finds its newest message somewhere in the
	// middle of last month.
	var bodies []string
	for _, entry := range chunk {
		event, _ := entry.(map[string]any)
		content, _ := event["content"].(map[string]any)
		body, _ := content["body"].(string)
		if event["type"] == matrix.TypeMessage {
			bodies = append(bodies, body)
		}
	}
	if len(bodies) > 1 && bodies[0] != "and once more" {
		t.Errorf("walking back from the newest thing bob holds started at %q, want the newest first: %v", bodies[0], bodies)
	}

	// Paging on walks, it does not repeat. A page small enough to leave room behind hands back a
	// cursor, and events written into the room's graph after the fact must not make the next page
	// re-show what this one already carried - which is the failure mode a backfill invites, since
	// it writes rows *below* positions a client already holds.
	small := hs2.mustDo(http.StatusOK, http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=2", bob.Token, nil)
	first, _ := small.Body["chunk"].([]any)
	if len(first) != 2 {
		t.Fatalf("a two-event page carried %d: %s", len(first), small.Raw)
	}
	end, _ := small.Body["end"].(string)
	if end == "" {
		t.Fatalf("a page that left history unread handed back no cursor to page on with: %s", small.Raw)
	}
	seen := map[string]bool{}
	for _, entry := range first {
		event, _ := entry.(map[string]any)
		if id, _ := event["event_id"].(string); id != "" {
			seen[id] = true
		}
	}
	next := hs2.mustDo(http.StatusOK, http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=50&from="+end, bob.Token, nil)
	for _, entry := range next.Body["chunk"].([]any) {
		event, _ := entry.(map[string]any)
		id, _ := event["event_id"].(string)
		if seen[id] {
			t.Errorf("the second page repeated %s, which the first page already handed over", id)
		}
	}
}

// TestARoomWhoseBeginningThisServerHoldsAsksNobody is the cheap half of not being a nuisance.
// A page that comes back short is a page that has run out of room *locally*, and a server
// that holds a room's m.room.create is holding its beginning: nobody has older events, and
// every peer asked anyway is a peer asked for nothing.
func TestARoomWhoseBeginningThisServerHoldsAsksNobody(t *testing.T) {
	cluster := newCluster(t)
	hs1, hs2 := cluster.one(), cluster.two()
	stop := hs1.svc.StartFederationOutbox(context.Background(), 20*time.Millisecond)
	defer stop()

	alice := hs1.register("alice", "rubberduck")
	roomID := hs1.createRoom(alice, map[string]any{"preset": "public_chat", "name": "a young room"})
	hs1.send(alice, roomID, "the first word")

	bob := hs2.register("bob", "teatime")
	hs1.mustDo(http.StatusOK, http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/invite", alice.Token,
		map[string]any{"user_id": bob.UserID})
	if got := joinVia(hs2, bob, roomID, serverOne); got.Status != http.StatusOK {
		t.Fatalf("bob joining %s: status %d (body %s)", roomID, got.Status, got.Raw)
	}
	awaitMembership(t, hs1, roomID, bob.UserID, matrix.MembershipJoin)

	asks := service.BackfillAsks()
	// One backward page, big enough to run the walk out. A short page is not the case: a walk
	// that stopped because it filled the page has not run out of room locally, and asking a peer
	// there would be a different question than the one this test is about.
	got := hs1.mustDo(http.StatusOK, http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=50", alice.Token, nil)
	chunk, _ := got.Body["chunk"].([]any)
	seenCreate := false
	for _, entry := range chunk {
		event, _ := entry.(map[string]any)
		if event["type"] == matrix.TypeCreate {
			seenCreate = true
		}
	}
	if !seenCreate {
		t.Fatalf("the server that made %s does not read its own m.room.create back: %s", roomID, got.Raw)
	}
	if _, more := got.Body["end"]; more {
		t.Errorf("a room read whole still handed back a cursor to page on with: %s", got.Raw)
	}
	if moved := service.BackfillAsks() - asks; moved != 0 {
		t.Errorf("a server holding a room's beginning asked a peer for older events %d time(s)", moved)
	}
}

// TestABackfilledPastLeavesTheRoomsPresentAlone is the one that has to be true before any of
// the rest is safe. A hundred events handed over by a peer are history, not a new state of
// the room: they may fill a timeline, and they may not move what the room is now.
func TestABackfilledPastLeavesTheRoomsPresentAlone(t *testing.T) {
	cluster := newCluster(t)
	hs1, hs2 := cluster.one(), cluster.two()
	stop := hs2.svc.StartFederationOutbox(context.Background(), 20*time.Millisecond)
	defer stop()

	alice := hs1.register("alice", "rubberduck")
	roomID := hs1.createRoom(alice, map[string]any{"preset": "public_chat", "name": "a room with a past"})
	for i := 0; i < 4; i++ {
		hs1.send(alice, roomID, "old word")
	}
	bob := hs2.register("bob", "teatime")
	if got := joinVia(hs2, bob, roomID, serverOne); got.Status != http.StatusOK {
		t.Fatalf("bob joining %s: status %d (body %s)", roomID, got.Status, got.Raw)
	}
	awaitMembership(t, hs1, roomID, bob.UserID, matrix.MembershipJoin)

	// Bob says something of his own, so his server has a present to lose.
	newest := hs2.send(bob, roomID, "bob's own word")

	hs2.mustDo(http.StatusOK, http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=50", bob.Token, nil)

	leaves, err := hs2.db.EventRepo.ForwardExtremities(roomID, 10)
	if err != nil {
		t.Fatalf("reading the leaves of %s on %s: %v", roomID, hs2.name, err)
	}
	if len(leaves) == 0 {
		t.Fatalf("%s holds no leaf for %s after a backfill", hs2.name, roomID)
	}
	oldestLeaf := ""
	for _, leaf := range leaves {
		row, err := hs2.db.EventRepo.Get(leaf)
		if err != nil {
			continue
		}
		if oldestLeaf == "" || row.Depth < mustDepth(t, hs2, oldestLeaf) {
			oldestLeaf = leaf
		}
	}
	if oldestLeaf != newest {
		t.Errorf("the room's leaves on %s are %v, and the shallowest of them is not %s: a peer's history moved where this server's room ends",
			hs2.name, leaves, newest)
	}
	row, err := hs2.db.MembershipRepo.Get(roomID, bob.UserID)
	if err != nil || row.Membership != matrix.MembershipJoin {
		t.Errorf("after a backfill %s thinks %s is %v, want join", hs2.name, bob.UserID, row)
	}
	// And the state the backfill carried - the room's name as it was, its rules as they were -
	// stays below what this server already holds.
	name, err := hs2.db.StateRepo.Content(roomID, matrix.TypeName, "")
	if err != nil {
		t.Fatalf("reading the room name on %s: %v", hs2.name, err)
	}
	if string(name) == "" {
		t.Errorf("%s lost the room's name to a backfill", hs2.name)
	}
}

func mustDepth(t *testing.T, s *server, eventID string) int64 {
	t.Helper()
	row, err := s.db.EventRepo.Get(eventID)
	if err != nil {
		t.Fatalf("reading %s: %v", eventID, err)
	}
	return row.Depth
}

// TestALargeRoomArrivesInOneQuestion asks a late joiner for the whole of a room of a hundred and
// fifty messages and expects the room, not the first hundred of it.
//
// A peer answers a hundred events at a time, so the first hundred landing must not be read as the
// end of the question: what the client asked for decides whether the walk continues, and the next
// question starts where the last answer left off. One round here leaves fifty messages on the peer
// and a client told to come back.
func TestALargeRoomArrivesInOneQuestion(t *testing.T) {
	cluster := newCluster(t)
	hs1, hs2 := cluster.one(), cluster.two()
	stop := hs2.svc.StartFederationOutbox(context.Background(), 20*time.Millisecond)
	defer stop()

	alice := hs1.register("alice", "rubberduck")
	roomID := hs1.createRoom(alice, map[string]any{"preset": "public_chat", "name": "a long room"})
	const messages = 150
	for i := range messages {
		hs1.send(alice, roomID, fmt.Sprintf("history %03d", i))
	}

	bob := hs2.register("bob", "teatime")
	if got := joinVia(hs2, bob, roomID, serverOne); got.Status != http.StatusOK {
		t.Fatalf("bob joining %s via %s: status %d (body %s), want 200", roomID, serverOne, got.Status, got.Raw)
	}
	awaitMembership(t, hs1, roomID, bob.UserID, matrix.MembershipJoin)

	asks := service.BackfillAsks()
	page := hs2.mustDo(http.StatusOK, http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=300", bob.Token, nil)
	chunk, _ := page.Body["chunk"].([]any)
	got := map[string]bool{}
	for _, entry := range chunk {
		event, _ := entry.(map[string]any)
		if event["type"] != matrix.TypeMessage {
			continue
		}
		content, _ := event["content"].(map[string]any)
		body, _ := content["body"].(string)
		got[body] = true
	}
	missing, firstMissing := 0, ""
	for i := range messages {
		body := fmt.Sprintf("history %03d", i)
		if !got[body] {
			missing++
			if firstMissing == "" {
				firstMissing = body
			}
		}
	}
	if missing > 0 {
		t.Errorf("%d of %d messages of %s did not arrive for a page that asked for the room, the first missing being %q: %d event(s) came back",
			missing, messages, roomID, firstMissing, len(chunk))
	}
	if service.BackfillAsks() == asks {
		t.Error("a room of 150 messages arrived on a server that never asked anybody for it")
	}
}
