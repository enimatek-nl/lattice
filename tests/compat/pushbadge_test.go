package compat

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

// The drawer on the phone is a promise the homeserver made when it knocked at
// the gateway, and a read somewhere else is the release of that promise: the
// old server lowered the badge on every pusher the moment it saw the receipt,
// and the banner left the drawer without the app being opened. A homeserver
// that only counts for itself leaves every banner of a read conversation on
// every other device until the person opens the app room by room.

// TestPushBadgeAfterReceipt is that promise, measured at the gateway: after the
// recipient marks the message read, a body with no event arrives whose only
// news is that the unread count dropped to zero - and a second receipt that
// changed nothing does not knock twice.
func TestPushBadgeAfterReceipt(t *testing.T) {
	server, alice, bob, gateway := pushDeliveryTest(t)
	roomID := twoPersonRoom(t, server, alice, bob)
	eventID := server.Send(alice, roomID, "msg-1", "dinner at eight")
	if _, ok := gateway.awaitEvent(t, 5*time.Second, eventID); !ok {
		t.Fatalf("the gateway never saw the notification for the message")
	}

	postReceipt := func(who *Session, target string) {
		server.MustDo(http.MethodPost,
			"/_matrix/client/v3/rooms/"+roomID+"/receipt/m.read/"+url.PathEscape(target),
			who.Token, map[string]any{}, http.StatusOK)
	}

	// The badge body is not about an event: no event_id, an empty id, a null
	// type. Anything else that arrives is a notification, not a correction.
	badgeCalls := func() int {
		n := 0
		for _, call := range gateway.snapshot() {
			body, _ := call.body["notification"].(map[string]any)
			if _, hasEvent := body["event_id"]; hasEvent {
				continue
			}
			if id, isString := body["id"].(string); isString && id == "" {
				n++
			}
		}
		return n
	}

	postReceipt(bob, eventID)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && badgeCalls() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if badgeCalls() == 0 {
		t.Fatalf("after the read receipt no badge update reached the gateway")
	}
	// The count is the news, and the zero has to be printed: an omitted count
	// is "no badge", which an app may read as anything.
	var counts map[string]any
	for _, call := range gateway.snapshot() {
		body, _ := call.body["notification"].(map[string]any)
		if _, hasEvent := body["event_id"]; !hasEvent {
			counts, _ = body["counts"].(map[string]any)
		}
	}
	if counts == nil {
		t.Fatalf("the badge update carried no counts at all")
	}
	if unread, _ := counts["unread"].(float64); unread != 0 {
		t.Errorf("unread is %v, want 0 now that the recipient read the room", counts["unread"])
	}

	// Reading again moves nothing, and Synapse does not knock for nothing
	// either: the remembered badge swallows the duplicate.
	before := gateway.count()
	postReceipt(bob, eventID)
	time.Sleep(300 * time.Millisecond)
	if got := gateway.count(); got != before {
		t.Errorf("the duplicate receipt knocked %d more time(s) at the gateway", got-before)
	}
}

// TestPushBadgeAfterNewMessageIsReadTwice guards the remembering itself: read
// everything (badge zero sent), a new message arrives (the phone shows it),
// read it on the web. The recomputed badge is zero again - the same number the
// drawer last saw - and skipping it because the number "did not change" would
// leave the new banner standing forever.
func TestPushBadgeAfterNewMessageIsReadTwice(t *testing.T) {
	server, alice, bob, gateway := pushDeliveryTest(t)
	roomID := twoPersonRoom(t, server, alice, bob)
	first := server.Send(alice, roomID, "msg-1", "one")
	if _, ok := gateway.awaitEvent(t, 5*time.Second, first); !ok {
		t.Fatalf("no notification for the first message")
	}
	server.MustDo(http.MethodPost,
		"/_matrix/client/v3/rooms/"+roomID+"/receipt/m.read/"+url.PathEscape(first),
		bob.Token, map[string]any{}, http.StatusOK)
	if _, ok := gateway.awaitWhere(t, 5*time.Second, func(body map[string]any) bool {
		n, _ := body["notification"].(map[string]any)
		if _, hasEvent := n["event_id"]; hasEvent {
			return false
		}
		id, _ := n["id"].(string)
		return id == ""
	}); !ok {
		t.Fatalf("no badge update after the first read")
	}

	second := server.Send(alice, roomID, "msg-2", "two")
	if _, ok := gateway.awaitEvent(t, 5*time.Second, second); !ok {
		t.Fatalf("no notification for the second message")
	}
	server.MustDo(http.MethodPost,
		"/_matrix/client/v3/rooms/"+roomID+"/receipt/m.read/"+url.PathEscape(second),
		bob.Token, map[string]any{}, http.StatusOK)
	// The second zero must travel even though it equals the remembered zero:
	// wait for the message push first (done above), then for a badge body that
	// arrived after it.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if n := badgeCountAfter(t, gateway, second); n != nil {
			if unread, _ := (*n)["unread"].(float64); unread == 0 {
				return
			}
			t.Fatalf("the badge after the second read says unread %v", (*n)["unread"])
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("after reading the second message no second badge update reached the gateway")
}

// badgeCountAfter finds the counts of a badge body sent after the knock about
// the given event - the only way to tell the second zero from the first.
func badgeCountAfter(t *testing.T, gateway *pushGateway, eventID string) *map[string]any {
	t.Helper()
	seenEvent := false
	for _, call := range gateway.snapshot() {
		n, _ := call.body["notification"].(map[string]any)
		if id, _ := n["event_id"].(string); id == eventID {
			seenEvent = true
			continue
		}
		if seenEvent {
			if id, isString := n["id"].(string); isString && id == "" {
				counts, _ := n["counts"].(map[string]any)
				return &counts
			}
		}
	}
	return nil
}
