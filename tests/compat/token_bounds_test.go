package compat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/service"
)

// A pagination token names an event, and the two directions of /messages read that name
// differently: a backward walk starts *at* the event the token names, a forward walk starts after it.
// That is one sentence, and it is the whole subject of this file.
//
// It matters because the token a client most often has is a `/sync` `next_batch`, which sits on the
// newest event the client already holds. A backward walk that treats that token as already read hands
// back a window that begins one event too old: the client asks "what happened around here" and the
// room answers "anything but here". Complement's `TestLeftRoomFixture` is the case in the wild — a
// departed member asks for the last three things of the room they left, from the token they synced at
// the moment they left, and one of the three is their own leave.
//
// The other half is what the server mints for itself. A cursor is only worth anything if the next page
// neither repeats the last one nor skips past an event, so each direction hands back the token its own
// rule needs: backward names the event just beyond the page (walking on from it lands on it), forward
// names the last event of the page (walking on from it starts after). The two are not the same shape,
// and one test per shape is what keeps them from drifting apart again.
func TestBackwardPageStartsAtTheEventItsTokenNames(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.Send(alice, roomID, "txn-1", "one")
	server.Send(alice, roomID, "txn-2", "two")
	third := server.Send(alice, roomID, "txn-3", "three")

	// The token sits on "three": it is the newest event the sync delivered.
	at := server.MustSync(alice, "?timeout=0").NextBatch

	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=3&from="+at, alice.Token, nil, http.StatusOK)
	ids := chunkIDs(string(page.Raw))
	if len(ids) == 0 {
		t.Fatalf("a backward page from a sync token returned nothing: %s", page.Raw)
	}
	if ids[0] != third {
		t.Errorf("a backward walk from the token that names %s started at %s: %s", third, ids[0], page.Raw)
	}

	// Forward is the other reading of the same token: the client has that event, so the page after it
	// starts beyond it — and here there is nothing beyond it, which is what keeps Complement's
	// departed member from being handed the room they left.
	after := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=f&limit=10&from="+at, alice.Token, nil, http.StatusOK)
	if ids := chunkIDs(string(after.Raw)); len(ids) != 0 {
		t.Errorf("a forward walk from the newest event returned %d events: %s", len(ids), after.Raw)
	}
}

// TestForwardPagesLeaveNoHole walks a room forward a page at a time.
//
// A cursor minted as "the position after the last event I sent" is a cut, not an event, and the two
// are the same number only when no event sits there. Two messages in the same room written back to
// back do sit there — and then the cut names a real event that the next page walks past. A reader of
// a room would see the room skip a message every other page, with every token in the walk looking
// perfectly continuous.
func TestForwardPagesLeaveNoHole(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})

	const sent = 6
	var want []string
	for i := 1; i <= sent; i++ {
		want = append(want, server.Send(alice, roomID, fmt.Sprintf("hole-%d", i), fmt.Sprintf("message %d", i)))
	}

	var walked []string
	from := ""
	for page := 0; page < sent+2; page++ {
		path := "/_matrix/client/v3/rooms/" + roomID + "/messages?dir=f&limit=2"
		if from != "" {
			path += "&from=" + from
		}
		resp := server.MustDo(http.MethodGet, path, alice.Token, nil, http.StatusOK)
		walked = append(walked, chunkIDs(string(resp.Raw))...)
		end, more := resp.Body["end"].(string)
		if !more || end == "" {
			break
		}
		from = end
	}

	// Only the messages of this room are compared, and only their order: the walk starts at the
	// room's beginning, where the create and membership events live too.
	var got []string
	for _, id := range walked {
		for _, w := range want {
			if id == w {
				got = append(got, id)
			}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("a forward walk of %d messages covered %d of them (%v): %s", len(want), len(got), diffIDs(want, got), lastOf(walked))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("page-by-page forward walk is out of order at %d: got %s, want %s", i, got[i], want[i])
		}
	}
}

// TestDepartedMemberReadsTheWindowTheyLeftIn is the shape Complement's `TestLeftRoomFixture` checks:
// a room whose history visibility is `joined`, a member who leaves, and a backward page from the token
// they synced at the moment of leaving.
//
// Three things have to be true at once, which is why it is one test rather than three. The leave
// itself is part of what the reader is entitled to — it is their own membership, and it is the newest
// event of the history they were told. The two messages before it are the rest of the page. And
// nothing sent after the leave reaches them, however the page is walked: `joined` opened the room to
// them while they were in it, not afterwards.
func TestDepartedMemberReadsTheWindowTheyLeftIn(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "builder")
	charlie := server.Register("carol", "charlie")

	roomID := server.CreateRoom(alice, map[string]any{
		"preset": "public_chat",
		"initial_state": []map[string]any{
			{"type": "m.room.history_visibility", "state_key": "", "content": map[string]any{"history_visibility": "joined"}},
		},
	})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, charlie.Token, nil, http.StatusOK)

	putState := func(session *Session, typ, body string) {
		server.MustDo(http.MethodPut, "/_matrix/client/v3/rooms/"+roomID+"/state/"+typ, session.Token,
			map[string]any{"body": body}, http.StatusOK)
	}
	putState(alice, "madeup.test.state", "S1 before A left")
	server.Send(alice, roomID, "m1", "M1 before A left")
	server.Send(alice, roomID, "m2", "M2 before A left")

	// Bob leaves, and takes the token of the moment he was out of the room.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/leave", bob.Token, nil, http.StatusOK)
	at := server.MustSync(bob, "?timeout=0").NextBatch

	// Everything that happens afterwards is, for Bob, not in this room.
	putState(alice, "madeup.test.state", "S2 after A left")
	server.Send(alice, roomID, "m3", "M3 after A left")

	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=3&from="+at, bob.Token, nil, http.StatusOK)
	chunk, _ := page.Body["chunk"].([]any)
	var bodies, types []string
	sawOwnLeave := false
	for _, raw := range chunk {
		event, _ := raw.(map[string]any)
		typ, _ := event["type"].(string)
		types = append(types, typ)
		content, _ := event["content"].(map[string]any)
		if typ == "m.room.member" && event["state_key"] == bob.UserID {
			if membership, _ := content["membership"].(string); membership == "leave" {
				sawOwnLeave = true
			}
		}
		if body, _ := content["body"].(string); body != "" {
			bodies = append(bodies, body)
		}
	}
	if len(chunk) != 3 {
		t.Fatalf("the departed member's page of three carried %d events (%v): %s", len(chunk), types, page.Raw)
	}
	if !sawOwnLeave {
		t.Errorf("the page did not carry Bob's own leave, the newest event he is entitled to: %s", page.Raw)
	}
	for _, want := range []string{"M1 before A left", "M2 before A left"} {
		found := false
		for _, body := range bodies {
			if body == want {
				found = true
			}
		}
		if !found {
			t.Errorf("the page is missing %q, sent while Bob was in the room: %s", want, page.Raw)
		}
	}
	for _, body := range bodies {
		if body == "M3 after A left" {
			t.Errorf("the page carried %q, sent after Bob left a room whose history is `joined`: %s", body, page.Raw)
		}
	}

	// Forward from the same token, the whole way: nothing. The events after Bob's leave exist in the
	// room and are not his to read.
	forward := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=f&limit=100&from="+at, bob.Token, nil, http.StatusOK)
	if ids := chunkIDs(string(forward.Raw)); len(ids) != 0 {
		t.Errorf("a departed member read %d events sent after they left: %s", len(ids), forward.Raw)
	}
}

// TestContextHoldsTheNextEvent hands over the same rule to /messages. /context names the two ends of
// the neighbourhood it returned, and a client that continues from `end` expects the room to go on
// where the context stopped — not one event later.
func TestContextHoldsTheNextEvent(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})

	var ids []string
	for i := 1; i <= 5; i++ {
		ids = append(ids, server.Send(alice, roomID, fmt.Sprintf("ctx-%d", i), fmt.Sprintf("context message %d", i)))
	}
	center := ids[2]

	context := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/context/"+center+"?limit=1", alice.Token, nil, http.StatusOK)
	after, _ := context.Body["events_after"].([]any)
	if len(after) == 0 {
		t.Fatalf("/context returned no events after %s: %s", center, context.Raw)
	}
	last, _ := after[len(after)-1].(map[string]any)
	lastID, _ := last["event_id"].(string)
	end, _ := context.Body["end"].(string)
	if end == "" {
		t.Fatalf("/context named no end: %s", context.Raw)
	}

	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=f&limit=2&from="+end, alice.Token, nil, http.StatusOK)
	walked := chunkIDs(string(page.Raw))
	if len(walked) == 0 {
		t.Fatalf("continuing forward from /context's end returned nothing: %s", page.Raw)
	}
	for _, id := range walked {
		if id == lastID {
			t.Fatalf("continuing from /context's end repeated the event the context already carried: %s", page.Raw)
		}
	}
	if walked[0] != ids[4] {
		t.Errorf("continuing forward from /context's end started at %s, want %s (the event after %s): %s",
			walked[0], ids[4], lastID, page.Raw)
	}
}

// diffIDs lists what the first walk covered and the second did not.
func diffIDs(want, got []string) []string {
	seen := map[string]bool{}
	for _, id := range got {
		seen[id] = true
	}
	var missing []string
	for _, id := range want {
		if !seen[id] {
			missing = append(missing, id)
		}
	}
	return missing
}

// lastOf names the last event a walk returned, so a failure says where the walk ended.
func lastOf(ids []string) string {
	if len(ids) == 0 {
		return "the walk returned nothing at all"
	}
	return "the walk ended at " + ids[len(ids)-1]
}

// TestACarriedTokenFromAnotherServerSyncsFromTheStart is the migration's first request.
//
// A person who does not log in again keeps their client, and their client keeps the position it synced
// at on the old homeserver. Synapse writes that as `s1054_110_0_…`, which has nothing to do with how
// Lattice numbers its stream - so the very first request after a takeover names a position this server
// cannot read.
//
// What used to be answered here was `M_UNKNOWN_POS`, the specification's answer, on the reasoning that
// a client acts on it by dropping the token and syncing from the start. That reasoning was checked
// against the client in the field on 2026-12-06, the day matrix.enimatek.nl moved here, and it does not
// hold: matrix-js-sdk's src/sync.ts contains no handling of M_UNKNOWN_POS at all. It counts the failure,
// starts keep-alives, and after three puts the client in SyncState.Error - retrying the same token
// forever. Element Web showed exactly that while Element X, whose sliding-sync path does restart,
// worked. A migrated account must not look broken the moment it wakes up, so the answer here is the one
// the client would have made itself one round trip later: a first sync.
//
// internal/service/carriedpos.go holds the rule, counts it as ledger row L8, and names what has to
// happen before it can go. -carried-pos reject brings the strict answer back, and this file pins both.
func TestACarriedTokenFromAnotherServerSyncsFromTheStart(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	before := service.CarriedPositionUses()

	// Measured on the Synapse this repository imports from, in shape if not in value.
	const foreign = "s1054_110_0_15975852751_723_110_0_1"
	page := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?since="+foreign, alice.Token, nil,
		http.StatusOK)
	if strings.Contains(string(page.Raw), "M_UNKNOWN_POS") {
		t.Errorf("a carried sync token was refused instead of answered: %s", page.Raw)
	}
	var body struct {
		NextBatch string `json:"next_batch"`
	}
	if err := json.Unmarshal(page.Raw, &body); err != nil {
		t.Fatalf("the answer to a carried token is not a sync response: %v (%s)", err, page.Raw)
	}
	if body.NextBatch == "" || body.NextBatch == foreign {
		t.Errorf("the sync after a carried token returned %q", body.NextBatch)
	}
	// The position it issued is one this server owns, so the very next request is a normal one.
	server.MustSync(alice, "?since="+body.NextBatch+"&timeout=0")
	if got := service.CarriedPositionUses(); got <= before {
		t.Errorf("a carried position was answered without counting it: %d before, %d after", before, got)
	}

	// The strict reading is a mode, not a loss: with -carried-pos reject the same request answers the
	// specification's error again. A deployment that has patched its clients turns it on and this test
	// is the reason it still can.
	strict := NewServerWith(t, api.Config{}, service.WithCarriedPositions("reject"))
	carol := strict.Register("carol", "wonderland")
	refused := strict.MustDo(http.MethodGet, "/_matrix/client/v3/sync?since="+foreign, carol.Token, nil,
		http.StatusBadRequest)
	if !strings.Contains(string(refused.Raw), "M_UNKNOWN_POS") {
		t.Errorf("with -carried-pos reject a foreign token answered %s, want M_UNKNOWN_POS", refused.Raw)
	}
	if strings.Contains(string(refused.Raw), "M_INVALID_PARAM") {
		t.Errorf("a sync token from another server was called a request error: %s", refused.Raw)
	}
}

// TestAMessagesWindowFromACarriedTokenStartsAtTheNewest is the same carried token on the other endpoint
// where a client keeps a position: `/messages`.
//
// The fallback cannot be "position 0" here. A backward page from the beginning of the stream is an
// empty page, which reads as a room with nothing in it - the opposite of what a client that lost its
// cursor is asking. So a backward walk starts at the newest event, which is where a client that has
// never paged the room starts, and the answer is the last few things that happened.
func TestAMessagesWindowFromACarriedTokenStartsAtTheNewest(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.Send(alice, roomID, "txn-1", "one")
	latest := server.Send(alice, roomID, "txn-2", "two")

	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=10&from=s22_9_0_2_1", alice.Token, nil,
		http.StatusOK)
	ids := chunkIDs(string(page.Raw))
	if len(ids) == 0 {
		t.Fatalf("a backward page from a carried token came back empty: %s", page.Raw)
	}
	if ids[0] != latest {
		t.Errorf("a carried token started the walk at %s instead of the newest event %s: %s",
			ids[0], latest, page.Raw)
	}

	strict := NewServerWith(t, api.Config{}, service.WithCarriedPositions("reject"))
	dave := strict.Register("dave", "wonderland")
	daveRoom := strict.CreateRoom(dave, map[string]any{"preset": "public_chat"})
	refused := strict.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+daveRoom+"/messages?dir=b&limit=10&from=s22_9_0_2_1", dave.Token, nil,
		http.StatusBadRequest)
	if !strings.Contains(string(refused.Raw), "M_UNKNOWN_POS") {
		t.Errorf("with -carried-pos reject a foreign /messages token answered %s, want M_UNKNOWN_POS",
			refused.Raw)
	}
}
