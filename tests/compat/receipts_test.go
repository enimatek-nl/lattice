package compat

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// receiptListing reads the room -> event -> receipt type -> user tree of
// GET /v1/rooms/{roomId}/receipts.
func receiptListing(t *testing.T, body map[string]any, roomID string) map[string]any {
	t.Helper()
	entry, ok := body[roomID].(map[string]any)
	if !ok {
		t.Fatalf("no entry for %s in %v", roomID, body)
	}
	return entry
}

// receiptUser digs the "data" object of one receipt out of a listing.
func receiptUser(t *testing.T, listing map[string]any, eventID, receiptType, userID string) map[string]any {
	t.Helper()
	event, ok := listing[eventID].(map[string]any)
	if !ok {
		return nil
	}
	byType, ok := event[receiptType].(map[string]any)
	if !ok {
		return nil
	}
	entry, ok := byType[userID].(map[string]any)
	if !ok {
		return nil
	}
	data, _ := entry["data"].(map[string]any)
	return data
}

// TestReceiptListing covers GET /v1/rooms/{roomId}/receipts, which hands a
// client the whole receipt state of a room in one call.
func TestReceiptListing(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	carol := server.Register("carol", "kettle")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat", "name": "Ledger"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+url.PathEscape(roomID), bob.Token, nil, http.StatusOK)

	first := server.Send(alice, roomID, "r1", "first message")
	second := server.Send(bob, roomID, "r2", "second message")

	// Alice reads up to the message of Bob, Bob privately reads the one of Alice.
	server.MustDo(http.MethodPost, receiptPath(roomID, "m.read", second), alice.Token,
		map[string]any{"ts": 1700000000000}, http.StatusOK)
	server.MustDo(http.MethodPost, receiptPath(roomID, "m.read.private", first), bob.Token,
		map[string]any{}, http.StatusOK)

	path := "/_matrix/client/v1/rooms/" + url.PathEscape(roomID) + "/receipts"
	resp := server.MustDo(http.MethodGet, path, alice.Token, nil, http.StatusOK)
	listing := receiptListing(t, resp.Body, roomID)
	data := receiptUser(t, listing, second, "m.read", alice.UserID)
	if data == nil {
		t.Fatalf("the read receipt of alice is missing: %s", resp.Raw)
	}
	if ts, _ := data["ts"].(float64); int64(ts) != 1700000000000 {
		t.Errorf("ts = %v, want the timestamp the client sent", data["ts"])
	}
	// A private receipt is only visible to the user that posted it.
	if receiptUser(t, listing, first, "m.read.private", bob.UserID) != nil {
		t.Errorf("a private receipt of bob leaked to alice: %s", resp.Raw)
	}

	resp = server.MustDo(http.MethodGet, path, bob.Token, nil, http.StatusOK)
	listing = receiptListing(t, resp.Body, roomID)
	if data := receiptUser(t, listing, first, "m.read.private", bob.UserID); data == nil {
		t.Fatalf("bob cannot see his own private receipt: %s", resp.Raw)
	}
	if ts, _ := data["ts"].(float64); int64(ts) == 0 {
		t.Errorf("a receipt without a ts should still report one: %v", data)
	}
	if receiptUser(t, listing, second, "m.read", alice.UserID) == nil {
		t.Errorf("bob should still see the public receipt of alice: %s", resp.Raw)
	}

	// A fully read marker is not a receipt and must not show up in the listing.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+url.PathEscape(roomID)+"/read_markers",
		alice.Token, map[string]any{"m.fully_read": second, "m.read": second}, http.StatusOK)
	resp = server.MustDo(http.MethodGet, path, alice.Token, nil, http.StatusOK)
	listing = receiptListing(t, resp.Body, roomID)
	if _, ok := listing[matrixFullyReadType]; ok {
		t.Errorf("the fully read marker appeared as a receipt: %v", listing)
	}
	for eventID := range listing {
		event, _ := listing[eventID].(map[string]any)
		if _, ok := event[matrixFullyReadType]; ok {
			t.Errorf("a fully read marker leaked into the receipts of %s: %v", eventID, event)
		}
	}
	if _, ok := listing[second]; !ok {
		t.Errorf("the read receipt vanished from the listing")
	}

	// The room may also be addressed by alias.
	alias := "#ledger:test.server"
	server.MustDo(http.MethodPut, "/_matrix/client/v3/directory/room/"+url.PathEscape(alias),
		alice.Token, map[string]any{"room_id": roomID}, http.StatusOK)
	if resp := server.MustDo(http.MethodGet,
		"/_matrix/client/v1/rooms/"+url.PathEscape(alias)+"/receipts", bob.Token, nil,
		http.StatusOK); receiptListing(t, resp.Body, roomID) == nil {
		t.Errorf("reading receipts by alias: %s", resp.Raw)
	}

	// Permissions.
	if resp := server.Do(http.MethodGet, path, carol.Token, nil); resp.Status != http.StatusForbidden {
		t.Errorf("an outsider reading receipts: got %d %s, want 403", resp.Status, resp.Raw)
	}
	if resp := server.Do(http.MethodGet,
		"/_matrix/client/v1/rooms/"+url.PathEscape("!nobody:test.server")+"/receipts",
		alice.Token, nil); resp.Status != http.StatusNotFound {
		t.Errorf("receipts of an unknown room: got %d %s, want 404", resp.Status, resp.Raw)
	}
	if resp := server.Do(http.MethodGet, path, "", nil); resp.Status != http.StatusUnauthorized {
		t.Errorf("unauthenticated receipt listing: got %d, want 401", resp.Status)
	}
}

// matrixFullyReadType is the receipt type a read marker would use.
const matrixFullyReadType = "m.fully_read"

// receiptStatements reports what the ephemeral events of a joined room say about one
// (event, user) pair: one entry per m.receipt event that carries a receipt of that user for that
// event, holding the thread the statement speaks for. The empty string is the unthreaded receipt,
// which speaks for the room as a whole.
//
// It reads every ephemeral event rather than the first because the question is whether the server
// said a thing at all, and a server that splits its receipts per thread - which is what the
// specification asks for - says them in more than one event.
func receiptStatements(t *testing.T, room *matrix.JoinedRoom, eventID, userID string) []string {
	t.Helper()
	if room == nil || room.Ephemeral == nil {
		return nil
	}
	var statements []string
	for _, event := range room.Ephemeral.Events {
		if event.Type != "m.receipt" {
			continue
		}
		content := matrix.MustParseObject([]byte(event.Content))
		perEvent, _ := content[eventID].(map[string]any)
		byType, _ := perEvent[matrixReadType].(map[string]any)
		entry, _ := byType[userID].(map[string]any)
		if entry == nil {
			continue
		}
		thread, _ := entry["thread_id"].(string)
		statements = append(statements, thread)
	}
	return statements
}

// matrixReadType is the receipt type every case here posts.
const matrixReadType = "m.read"

// sendThreaded posts a message inside the thread of an event and returns its event id.
func (s *Server) sendThreaded(session *Session, roomID, txnID, text, root string) string {
	s.t.Helper()
	return s.SendContent(session, roomID, txnID, "m.room.message", map[string]any{
		"msgtype": "m.text",
		"body":    text,
		"m.relates_to": map[string]any{
			"rel_type": "m.thread",
			"event_id": root,
		},
	})
}

// TestThreadedAndUnthreadedReceiptsCoexist weighs the two statements a user can make about one
// event: "I have read up to here in this room" and "I have read up to here in this thread".
//
// They are separate statements, and the storage has to keep them apart, because the content of an
// m.receipt addresses a receipt as event then type then user: there is one slot, so a server that
// stores one receipt per (user, event) answers the second statement by erasing the first. The
// suite names that exact failure - "Non-compliant servers will typically send the last one only" -
// and this server had it until 2026-12-04, with a threaded receipt overwriting the unthreaded row.
func TestThreadedAndUnthreadedReceiptsCoexist(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+url.PathEscape(roomID),
		bob.Token, nil, http.StatusOK)

	root := server.Send(alice, roomID, "th-root", "the thread opens here")
	reply := server.sendThreaded(alice, roomID, "th-reply", "inside the thread", root)
	// A sync of our own to set the cursor: what follows must be a delta, not a state dump.
	server.MustSync(alice, "?timeout=0")

	server.MustDo(http.MethodPost, receiptPath(roomID, matrixReadType, reply),
		alice.Token, map[string]any{}, http.StatusOK)
	server.MustDo(http.MethodPost, receiptPath(roomID, matrixReadType, reply),
		alice.Token, map[string]any{"thread_id": root}, http.StatusOK)

	synced, resp := server.SyncSince(alice, 0)
	statements := receiptStatements(t, synced.Rooms.Join[roomID], reply, alice.UserID)
	if !slices.Contains(statements, "") {
		t.Errorf("the unthreaded receipt of %s for %s is gone, which is what a receipt stored per"+
			" (user, event) does to a threaded one: %v, %s", alice.UserID, reply, statements, resp.Raw)
	}
	if !slices.Contains(statements, root) {
		t.Errorf("the threaded receipt of %s for %s is missing, want it under thread %s: %s",
			alice.UserID, reply, root, resp.Raw)
	}

	// A receipt still never moves backwards, and the rule is now per scope: moving the thread's
	// marker does not rewind the room's, and moving the room's does not rewind the thread's.
	later := server.sendThreaded(alice, roomID, "th-later", "still in the thread", root)
	server.MustDo(http.MethodPost, receiptPath(roomID, matrixReadType, later),
		alice.Token, map[string]any{"thread_id": root}, http.StatusOK)
	synced, resp = server.SyncSince(alice, 0)
	if got := receiptStatements(t, synced.Rooms.Join[roomID], later, alice.UserID); !slices.Contains(got, root) {
		t.Errorf("the thread's receipt did not move to %s: %v, %s", later, got, resp.Raw)
	}
	if got := receiptStatements(t, synced.Rooms.Join[roomID], reply, alice.UserID); !slices.Contains(got, "") {
		t.Errorf("moving a thread's receipt erased the unthreaded one again: %v, %s", got, resp.Raw)
	}

	// And a receipt posted for an event the thread has already read past does not rewind it. Worth
	// naming because the rule is easy to write against the wrong clock: a receipt row's stream
	// position is when the receipt was posted, so comparing that against an event position asks "was
	// this receipt posted before that message arrived" - yes for every receipt a client posts after
	// the fact, which is all of them, and marking an old message read then does nothing. The
	// comparison belongs between the two events. This server compared the two clocks until
	// 2026-12-04, when the per-thread unread counts walked into it: a client marking each thread
	// read after the fact was told nothing had moved.
	server.MustDo(http.MethodPost, receiptPath(roomID, matrixReadType, reply),
		alice.Token, map[string]any{"thread_id": root}, http.StatusOK)
	synced, resp = server.SyncSince(alice, 0)
	if got := receiptStatements(t, synced.Rooms.Join[roomID], later, alice.UserID); !slices.Contains(got, root) {
		t.Errorf("a receipt for the older event %s rewound the thread to it: %v, %s", reply, got, resp.Raw)
	}

	// The listing addresses a receipt the way a receipt event does - event, type, user - so it
	// cannot say both either, and this server does not invent a fourth level to put them in. What
	// it has to do is keep the claim that speaks for the room, which is the precedence MSC4102 draws
	// for this shape, and show the thread on a receipt that has only a thread.
	listing := receiptListing(t, server.MustDo(http.MethodGet,
		"/_matrix/client/v1/rooms/"+url.PathEscape(roomID)+"/receipts", alice.Token, nil,
		http.StatusOK).Body, roomID)
	threadOf := func(eventID string) (string, bool) {
		entry, _ := listing[eventID].(map[string]any)
		byType, _ := entry[matrixReadType].(map[string]any)
		receipt, _ := byType[alice.UserID].(map[string]any)
		data, _ := receipt["data"].(map[string]any)
		if len(data) == 0 {
			return "", false
		}
		thread, _ := data["thread_id"].(string)
		return thread, true
	}
	if got, ok := threadOf(reply); !ok || got != "" {
		t.Errorf("the listing of %s holds the receipt of thread %q, want the claim that speaks for"+
			" the room", reply, got)
	}
	if got, ok := threadOf(later); !ok || got != root {
		t.Errorf("the listing of %s holds %q, want the receipt of thread %s", later, got, root)
	}
}

// TestReceiptThreadScopeIsChecked weighs the guard rails on the thread a receipt is filed under.
// A receipt is an "up to" marker, so one filed under a thread its event is not part of silently
// closes a conversation nobody read - and the specification answers that with M_INVALID_PARAM
// rather than with silence.
func TestReceiptThreadScopeIsChecked(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	root := server.Send(alice, roomID, "scope-root", "a thread root")
	reply := server.sendThreaded(alice, roomID, "scope-reply", "in the thread", root)
	other := server.Send(alice, roomID, "scope-other", "an unrelated message in the room")

	cases := []struct {
		name        string
		receiptType string
		eventID     string
		body        map[string]any
		want        int
	}{
		{"the thread root may close its own thread", matrixReadType, root, map[string]any{"thread_id": root}, http.StatusOK},
		{"an event in the thread may close it", matrixReadType, reply, map[string]any{"thread_id": root}, http.StatusOK},
		{"main is the main timeline", matrixReadType, other, map[string]any{"thread_id": "main"}, http.StatusOK},
		{"an event in a thread is not the main timeline", matrixReadType, reply, map[string]any{"thread_id": "main"}, http.StatusBadRequest},
		{"a message is not the thread of another message", matrixReadType, root, map[string]any{"thread_id": other}, http.StatusBadRequest},
		{"an empty thread is not a thread", matrixReadType, reply, map[string]any{"thread_id": ""}, http.StatusBadRequest},
		{"a number is not a thread", matrixReadType, reply, map[string]any{"thread_id": 42}, http.StatusBadRequest},
		{"a null is not a thread", matrixReadType, reply, map[string]any{"thread_id": nil}, http.StatusBadRequest},
		{"a read marker has no thread", "m.fully_read", reply, map[string]any{"thread_id": root}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		resp := server.Do(http.MethodPost, receiptPath(roomID, tc.receiptType, tc.eventID),
			alice.Token, tc.body)
		if resp.Status != tc.want {
			t.Errorf("%s: got %d %s, want %d", tc.name, resp.Status, resp.Raw, tc.want)
			continue
		}
		if tc.want == http.StatusBadRequest && !strings.Contains(string(resp.Raw), "M_INVALID_PARAM") {
			t.Errorf("%s: the answer should name M_INVALID_PARAM: %s", tc.name, resp.Raw)
		}
	}

	// "main" is a threaded receipt, not an unthreaded one: it arrives with its thread on it, and
	// it leaves the room's own receipt where it was.
	server.MustSync(alice, "?timeout=0")
	server.MustDo(http.MethodPost, receiptPath(roomID, matrixReadType, other),
		alice.Token, map[string]any{"thread_id": "main"}, http.StatusOK)
	synced, resp := server.SyncSince(alice, 0)
	if got := receiptStatements(t, synced.Rooms.Join[roomID], other, alice.UserID); !slices.Contains(got, "main") {
		t.Errorf("a receipt for the main timeline should arrive with thread_id main, got %v: %s", got, resp.Raw)
	}
	if got := receiptStatements(t, synced.Rooms.Join[roomID], other, alice.UserID); slices.Contains(got, "") {
		t.Errorf("marking the main timeline read also claimed to have read the room: %s", resp.Raw)
	}
}
