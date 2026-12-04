package compat

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// threadUnreadFilter is the sync filter that asks for the unread counts per conversation.
const threadUnreadFilter = `{"room":{"timeline":{"unread_thread_notifications":true}}}`

// threadUnread reads one room out of a sync response and reports whether the per-thread block was
// on the wire at all.
//
// The second answer is a fact about the wire, not about the struct: a map tagged omitempty decodes
// an absent block and an empty one into the same nil, and the difference is the promise the filter
// buys. A server that always answers the block costs every client a bigger payload, and a client
// that reads two numbers out of the room's own counts has to be able to tell "no threads" from
// "this server does not split".
func threadUnread(t *testing.T, raw []byte, roomID string) (matrix.JoinedRoom, bool) {
	t.Helper()
	var body struct {
		Rooms struct {
			Join map[string]matrix.JoinedRoom `json:"join"`
		} `json:"rooms"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decoding the sync response: %v", err)
	}
	room, ok := body.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room is missing from the join section: %s", raw)
	}
	return room, strings.Contains(string(raw), `"unread_thread_notifications"`)
}

// TestThreadUnreadCounts walks the timeline MSC3771 draws and checks the counts after every receipt
// in the order the suite posts them.
//
// Alice builds, as the module's own diagram has it:
//
//	A <-- B <-- C <-- E   [B, C and E are in the thread of A]
//	^
//	+--- D                [main timeline]
//	|
//	+-- F                 [m.reference to A, so main timeline]
//	      +-- G           [an annotation on F]
//
// C and D mention Bob, so two of the six notifications that wait for him are highlights. From there
// each receipt closes one conversation and only that one, and the room's own total is the sum of its
// conversations - which is the part a server gets wrong by counting the room as one line: an
// "up to" marker for a thread is not a promise about the room, and marking the room read is not one
// either, it is both at once.
func TestThreadUnreadCounts(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+url.PathEscape(roomID),
		bob.Token, nil, http.StatusOK)

	mention := func(text string) map[string]any {
		return map[string]any{
			"msgtype":    "m.text",
			"body":       text,
			"m.mentions": map[string]any{"user_ids": []string{bob.UserID}},
		}
	}
	thread := func(content map[string]any, root string) map[string]any {
		content["m.relates_to"] = map[string]any{"rel_type": "m.thread", "event_id": root}
		return content
	}

	a := server.Send(alice, roomID, "tu-a", "An opening message")
	b := server.SendContent(alice, roomID, "tu-b", "m.room.message",
		thread(map[string]any{"msgtype": "m.text", "body": "Start thread!"}, a))
	server.SendContent(alice, roomID, "tu-c", "m.room.message",
		thread(mention("A reply that names you"), a))
	d := server.SendContent(alice, roomID, "tu-d", "m.room.message", mention("A message in the room"))
	e := server.SendContent(alice, roomID, "tu-e", "m.room.message",
		thread(map[string]any{"msgtype": "m.text", "body": "End thread"}, a))
	f := server.SendContent(alice, roomID, "tu-f", "m.room.message", map[string]any{
		"msgtype":      "m.text",
		"body":         "A message that references the opening",
		"m.relates_to": map[string]any{"rel_type": "m.reference", "event_id": a},
	})
	// A reaction notifies nobody, and the room's counts have to stay indifferent to it.
	server.SendContent(alice, roomID, "tu-g", "m.room.reaction", map[string]any{
		"m.relates_to": map[string]any{"rel_type": "m.annotation", "event_id": f, "key": "👍"},
	})

	// check walks one state of the world through both shapes of sync, the way the suite does: the
	// counts a client that knows nothing of threads reads, then the split a client that asked for it
	// reads. The reaction is never in any of them.
	check := func(what string, sum, main, threadA [2]int64) {
		t.Helper()
		room, present := threadUnread(t, server.MustDo(http.MethodGet,
			"/_matrix/client/v3/sync?timeout=0", bob.Token, nil, http.StatusOK).Raw, roomID)
		got := room.UnreadNotifications
		if got.NotificationCount != sum[0] || got.HighlightCount != sum[1] {
			t.Errorf("%s: unthreaded counts are %d/%d, want %d/%d",
				what, got.NotificationCount, got.HighlightCount, sum[0], sum[1])
		}
		if present {
			t.Errorf("%s: the per-thread block is on the wire although the filter did not ask: %v",
				what, got)
		}

		room, present = threadUnread(t, server.MustDo(http.MethodGet,
			"/_matrix/client/v3/sync?timeout=0&filter="+url.QueryEscape(threadUnreadFilter),
			bob.Token, nil, http.StatusOK).Raw, roomID)
		if threadA != [2]int64{} && !present {
			t.Fatalf("%s: the filter asked for per-thread counts and the block is absent", what)
		}
		got = room.UnreadNotifications
		if got.NotificationCount != main[0] || got.HighlightCount != main[1] {
			t.Errorf("%s: with the filter on, the room's own counts are %d/%d and want the main"+
				" timeline's %d/%d", what, got.NotificationCount, got.HighlightCount, main[0], main[1])
		}
		inThread, ok := room.UnreadThreadUnread[a]
		if threadA == [2]int64{} {
			// The whole object may vanish when no thread has counts - "If no threads have
			// notification counts, this whole object can be omitted" - so only the key is weighed.
			if ok {
				t.Errorf("%s: thread %s reports %d/%d, want it omitted now that it is read",
					what, a, inThread.NotificationCount, inThread.HighlightCount)
			}
			return
		}
		if !ok {
			t.Fatalf("%s: thread %s is missing from the per-thread counts: %v", what, a, room.UnreadThreadUnread)
		}
		if inThread.NotificationCount != threadA[0] || inThread.HighlightCount != threadA[1] {
			t.Errorf("%s: thread %s reports %d/%d, want %d/%d", what, a,
				inThread.NotificationCount, inThread.HighlightCount, threadA[0], threadA[1])
		}
	}

	// Nothing read yet: six notifications, two of them highlights; three of each half in the main
	// timeline and three in the thread.
	check("before any receipt", [2]int64{6, 2}, [2]int64{3, 1}, [2]int64{3, 1})

	// A threaded receipt for the main timeline closes A and nothing else.
	server.MustDo(http.MethodPost, receiptPath(roomID, "m.read", a), bob.Token,
		map[string]any{"thread_id": "main"}, http.StatusOK)
	check("after a threaded receipt for the main timeline", [2]int64{5, 2}, [2]int64{2, 1}, [2]int64{3, 1})

	// A threaded receipt inside the thread closes B and leaves the room's own count of the main
	// timeline alone.
	server.MustDo(http.MethodPost, receiptPath(roomID, "m.read", b), bob.Token,
		map[string]any{"thread_id": a}, http.StatusOK)
	check("after a threaded receipt inside the thread", [2]int64{4, 2}, [2]int64{2, 1}, [2]int64{2, 1})

	// An unthreaded receipt speaks for every conversation up to the event it points at: it closes
	// the main timeline through D *and* the thread through D, so the thread loses C as well.
	server.MustDo(http.MethodPost, receiptPath(roomID, "m.read", d), bob.Token,
		map[string]any{}, http.StatusOK)
	check("after an unthreaded receipt", [2]int64{2, 0}, [2]int64{1, 0}, [2]int64{1, 0})

	// Close the thread and it leaves the block rather than sitting in it at zero: "If a thread does
	// not have any notifications it can be omitted from this object".
	server.MustDo(http.MethodPost, receiptPath(roomID, "m.read", e), bob.Token,
		map[string]any{"thread_id": a}, http.StatusOK)
	check("after the thread was closed", [2]int64{1, 0}, [2]int64{1, 0}, [2]int64{})
}

// TestUnreadCountsSurviveASyncThatRanPastThem pins what an unread count is measured against.
//
// A notification is unread until something marks it read - a receipt or the read marker - and a sync
// that happened to run past it is not that something. Counting from the sync's own cursor makes a
// message the user never opened drop out of the count as soon as any of their devices reads the
// room, which is how this server behaved until 2026-12-04: the second device was credited with
// reading what the first one left on screen.
func TestUnreadCountsSurviveASyncThatRanPastThem(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+url.PathEscape(roomID),
		bob.Token, nil, http.StatusOK)

	server.Send(alice, roomID, "uc-1", "Waiting in the room")
	server.SendContent(alice, roomID, "uc-2", "m.room.message", map[string]any{
		"msgtype":    "m.text",
		"body":       "Naming you",
		"m.mentions": map[string]any{"user_ids": []string{bob.UserID}},
	})

	counts, _ := server.Sync(bob, "?timeout=0")
	room, _ := threadUnread(t, server.MustDo(http.MethodGet,
		"/_matrix/client/v3/sync?since="+counts.NextBatch+"&timeout=0", bob.Token, nil,
		http.StatusOK).Raw, roomID)
	later := room.UnreadNotifications
	if later.NotificationCount != 2 || later.HighlightCount != 1 {
		t.Errorf("a sync that ran past two unread notifications reports %d/%d: the cursor was read as"+
			" a promise to read them", later.NotificationCount, later.HighlightCount)
	}

	// And the marker does close them, which is the difference between the two.
	last := server.Send(alice, roomID, "uc-3", "The last one")
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+url.PathEscape(roomID)+"/read_markers",
		bob.Token, map[string]any{"m.fully_read": last}, http.StatusOK)
	room, _ = threadUnread(t, server.MustDo(http.MethodGet,
		"/_matrix/client/v3/sync?timeout=0", bob.Token, nil, http.StatusOK).Raw, roomID)
	after := room.UnreadNotifications
	if after.NotificationCount != 0 || after.HighlightCount != 0 {
		t.Errorf("a fully read marker at the newest event leaves %d/%d unread",
			after.NotificationCount, after.HighlightCount)
	}
}
