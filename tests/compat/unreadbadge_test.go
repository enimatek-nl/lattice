package compat

import (
	"encoding/json"
	"net/http"
	"testing"
)

// A count of zero has to be said out loud.
//
// A room the reader finished is a room whose badge has to disappear, and the only sentence that
// makes it disappear is "notification_count: 0". A client reads an absent field as "nothing was
// said about this" and keeps the number it is showing, so a response that drops the zeros - which
// is what a Go struct with omitempty does to a zero integer - leaves a channel shouting long after
// its messages were read.
//
// The specification makes both fields of unread_notifications required, and matrix-js-sdk makes
// the consequence concrete: in a room whose messages are encrypted it accepts a total count from
// the server only when that count is exactly zero (`!encrypted ||
// unread_notifications.notification_count === 0`), because it computes the number itself
// otherwise. The two tests below therefore differ in one thing only - whether the room carries
// m.room.encryption - and both ask for the field by name on the wire rather than through a
// struct, because a struct cannot tell a zero it was told about from a zero it invented.

func TestARoomThatHasBeenReadSaysItsCountsAreZero(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)

	mentioned := mentionOf(t, server, alice, bob, roomID, "over here")
	start := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0", bob.Token,
		nil, http.StatusOK).String("next_batch")

	before := unreadSection(t, server, bob, roomID, "?since="+start+"&timeout=0")
	if before["notification_count"] != float64(1) || before["highlight_count"] != float64(1) {
		t.Fatalf("the mention did not reach bob as one unread highlight: %v", before)
	}

	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/read_markers", bob.Token,
		map[string]any{"fully_read": mentioned, "read_receipt": mentioned}, http.StatusOK)

	after := unreadSection(t, server, bob, roomID, "?since="+start+"&timeout=0")
	for _, field := range []string{"notification_count", "highlight_count"} {
		value, ok := after[field]
		if !ok {
			t.Errorf("after reading, %s is missing from the response, and a client that is not "+
				"told the count fell to zero keeps showing the old one: %v", field, after)
			continue
		}
		if value != float64(0) {
			t.Errorf("after reading, %s = %v, want an explicit zero", field, value)
		}
	}
}

func TestAnEncryptedRoomClearsItsBadgeWithAnExplicitZero(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	// The state event is what makes a client call this room encrypted, and that word decides
	// which counts it trusts: for a room like this it takes the server's total only when the
	// server says zero.
	server.MustDo(http.MethodPut, "/_matrix/client/v3/rooms/"+roomID+"/state/m.room.encryption",
		alice.Token, map[string]any{"algorithm": "m.megolm.v1.aes-sha2"}, http.StatusOK)
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)

	mentioned := mentionOf(t, server, alice, bob, roomID, "encrypted hello")
	start := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0", bob.Token,
		nil, http.StatusOK).String("next_batch")
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/read_markers", bob.Token,
		map[string]any{"fully_read": mentioned, "read_receipt": mentioned}, http.StatusOK)

	after := unreadSection(t, server, bob, roomID, "?since="+start+"&timeout=0")
	total, ok := after["notification_count"]
	if !ok || total != float64(0) {
		t.Errorf("an encrypted room that was read has to answer notification_count: 0, got %v: the "+
			"client only clears its own number when it reads a zero", after)
	}
}

// mentionOf writes a message that names bob, so the notification it produces is a highlight and
// not merely a message, and returns its event id.
func mentionOf(t *testing.T, server *Server, alice, reader *Session, roomID, body string) string {
	t.Helper()
	resp := server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/send/m.room.message/badge-1", alice.Token,
		map[string]any{
			"msgtype": "m.text",
			"body":    body + " " + reader.UserID,
			"m.mentions": map[string]any{
				"user_ids": []string{reader.UserID},
			},
		}, http.StatusOK)
	id, _ := resp.Body["event_id"].(string)
	if id == "" {
		t.Fatalf("the mention produced no event id: %s", resp.Raw)
	}
	return id
}

// unreadSection reads the unread_notifications object of one room off the wire as a map, so a
// field that was dropped on the way out stays visibly dropped.
func unreadSection(t *testing.T, server *Server, who *Session, roomID, query string) map[string]any {
	t.Helper()
	_, resp := server.Sync(who, query)
	var document struct {
		Rooms struct {
			Join map[string]map[string]any `json:"join"`
		} `json:"rooms"`
	}
	if err := json.Unmarshal(resp.Raw, &document); err != nil {
		t.Fatalf("the sync is not json: %v", err)
	}
	room, ok := document.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room is not in the sync: %s", resp.Raw)
	}
	section, ok := room["unread_notifications"].(map[string]any)
	if !ok {
		t.Fatalf("the room carries no unread_notifications object: %s", resp.Raw)
	}
	return section
}
