package compat

import (
	"net/http"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// A timeline window holds the events a reader is allowed to see, and nothing else.
//
// matrix-js-sdk reads `limited: true` as "there is a hole in this timeline" and looks for one event
// among the delivered ones that it already holds - peeking, paginating, or a local echo of its own
// send. Finding none it calls `resetLiveTimeline` and `resetNotifTimelineSet`: the room's live
// timeline is thrown away and rebuilt from `/context`, which a person reads as the channel reloading
// itself, green "new messages" line and all. So `limited` is a sentence to be measured, not sprinkled.
//
// Two things used to make it untrue here, both invisible in the room where a person reported the
// reload: events a reader may never see consumed window space, and the count of what lay beyond the
// window was taken over all events of the room rather than over the ones they may read. Synapse
// applies its filters where it selects, so it never claims a hole that its own filtering dug.

// TestAnIgnoredSenderIsNotAGapInTheTimeline is the smallest lie: everything the window carried came
// from a sender this reader ignores, so the timeline arrives empty and calls itself incomplete.
func TestAnIgnoredSenderIsNotAGapInTheTimeline(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)

	// MSC3023: what Bob ignores is not sent to him at all.
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/user/"+bob.UserID+"/account_data/"+matrix.TypeIgnoredUserList, bob.Token,
		map[string]any{"ignored_users": map[string]any{alice.UserID: map[string]any{}}}, http.StatusOK)

	since := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0", bob.Token,
		nil, http.StatusOK).String("next_batch")
	for _, body := range []string{"eerste van alice", "tweede van alice", "derde van alice"} {
		server.Send(alice, roomID, "ignored-"+body, body)
	}

	synced, resp := server.Sync(bob, "?since="+since+"&limit=5&timeout=0")
	room, ok := synced.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room is missing from the sync: %s", resp.Raw)
	}
	for _, event := range room.Timeline.Events {
		if event.Sender == alice.UserID {
			t.Errorf("an ignored sender reached the timeline: %s", event.ID)
		}
	}
	if room.Timeline.Limited {
		t.Errorf("the sync claims a hole the reader can never page towards: nothing was withheld by the "+
			"window, only by his own ignore list: %s", resp.Raw)
	}
}

// TestIgnoredEventsDoNotEatTheTimelineWindow is the same rule where it costs the reader messages:
// five events from an ignored sender must not crowd out the two events of his own that he asked for.
func TestIgnoredEventsDoNotEatTheTimelineWindow(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/user/"+bob.UserID+"/account_data/"+matrix.TypeIgnoredUserList, bob.Token,
		map[string]any{"ignored_users": map[string]any{alice.UserID: map[string]any{}}}, http.StatusOK)

	since := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0", bob.Token,
		nil, http.StatusOK).String("next_batch")
	for _, body := range []string{"a1", "a2", "a3", "a4", "a5"} {
		server.Send(alice, roomID, "noise-"+body, body)
	}
	mine := []string{}
	for _, body := range []string{"mijn eerste", "mijn tweede"} {
		mine = append(mine, server.Send(bob, roomID, "own-"+body, body))
	}

	synced, resp := server.Sync(bob, "?since="+since+"&limit=2&timeout=0")
	room, ok := synced.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room is missing from the sync: %s", resp.Raw)
	}
	if len(room.Timeline.Events) != 2 {
		t.Fatalf("a window of two visible events carried %d: a filter must fill the window from what "+
			"the reader may read: %s", len(room.Timeline.Events), resp.Raw)
	}
	for i, event := range room.Timeline.Events {
		if event.ID != mine[i] {
			t.Errorf("window position %d holds %s from %s, want the reader's own %s", i, event.ID,
				event.Sender, mine[i])
		}
	}
	if room.Timeline.Limited {
		t.Errorf("two events were asked for, two visible events existed, and the sync still calls it a "+
			"hole: %s", resp.Raw)
	}
}

// TestATimelineThatReallyRanOutSaysSo keeps the honest half: a room that wrote more than the window
// holds must say so, or a client stops looking for what it missed.
func TestATimelineThatReallyRanOutSaysSo(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)

	since := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0", bob.Token,
		nil, http.StatusOK).String("next_batch")
	for _, body := range []string{"een", "twee", "drie", "vier", "vijf"} {
		server.Send(alice, roomID, "visible-"+body, body)
	}

	synced, resp := server.Sync(bob, "?since="+since+"&limit=2&timeout=0")
	room, ok := synced.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room is missing from the sync: %s", resp.Raw)
	}
	if len(room.Timeline.Events) != 2 {
		t.Fatalf("the window is not the newest two events but %d", len(room.Timeline.Events))
	}
	if !room.Timeline.Limited {
		t.Errorf("five events lay after the reader's position, two were sent, and the sync calls the "+
			"window complete: %s", resp.Raw)
	}
	if room.Timeline.PrevBatch == "" {
		t.Error("a truncated window must carry a token to walk back from")
	}
}
