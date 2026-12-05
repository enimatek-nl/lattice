package compat

// MSC4140: an event a device asks to be sent later.
//
// The feature is the client's deadman switch. Element schedules the "this call has ended" event an
// hour ahead and restarts that timer while it is still connected, so a phone that stops talking
// without saying so is eventually assumed to have left. Without these routes a client cannot say
// that at all, and a homeserver that does not implement them leaves the call holding a participant
// nobody can release.
//
// The tests below ask what the client asks: is the event not sent yet, is it mine alone, does
// restarting it push its time out, and when it cannot be sent does anybody say so.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// delayedPath is the unstable prefix the clients in this field send against.
const delayedPath = "/_matrix/client/unstable/org.matrix.msc4140"

// schedule asks for an event to be sent later and hands back the handle.
func (s *Server) schedule(session *Session, roomID, eventType, txnID string, body map[string]any) Response {
	s.t.Helper()
	return s.Do(http.MethodPut,
		delayedPath+"/rooms/"+roomID+"/delayed_event/"+eventType+"/"+txnID, session.Token, body)
}

// flushDelayed is the tick that the running server keeps coming back to. A test asks for it
// directly because waiting for a timer is how a test becomes flaky rather than wrong.
func (s *Server) flushDelayed() int {
	s.t.Helper()
	sent, err := s.svc.FlushDelayedEvents(context.Background())
	if err != nil {
		s.t.Fatalf("flushing the scheduled events: %v", err)
	}
	return sent
}

// TestADelayedEventIsSentWhenItsTimeComes is the promise and its keeping.
func TestADelayedEventIsSentWhenItsTimeComes(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "private_chat"})
	server.MustSync(alice, "?timeout=0")

	// A quarter of a second: long enough to look at before it is due, short enough that the
	// test does not spend its time waiting. A minute would prove nothing, because then nothing
	// is due and a flush that sends nothing looks like a working feature.
	scheduled := server.schedule(alice, roomID, "m.room.message", "later-1", map[string]any{
		"delay_ms": 250,
		"content":  map[string]any{"msgtype": "m.text", "body": "sent later"},
	})
	if scheduled.Status != http.StatusOK {
		t.Fatalf("scheduling a delayed event: %d %s", scheduled.Status, scheduled.Raw)
	}
	delayID, _ := scheduled.Body["delay_id"].(string)
	if delayID == "" {
		t.Fatalf("no delay_id in the answer: %s", scheduled.Raw)
	}
	if _, hasEvent := scheduled.Body["event_id"]; hasEvent {
		t.Errorf("a scheduled event answered with an event_id: %s - there is no event yet", scheduled.Raw)
	}

	// Nothing has been written to the room. A client that was told "later" and sees the message
	// now has lost the one thing it asked for.
	if synced := server.MustSync(alice, "?timeout=0"); len(delayedBodies(synced)) != 0 {
		t.Errorf("a delayed event reached the timeline before its time: %s", delayedCount(synced))
	}
	time.Sleep(300 * time.Millisecond)

	// Reading it back is how a client recovers after a restart, so the answer has to name the
	// event it holds.
	info := server.MustDo(http.MethodGet, delayedPath+"/delayed_events/"+delayID, alice.Token, nil, http.StatusOK)
	if info.Body["room_id"] != roomID || info.Body["type"] != "m.room.message" {
		t.Errorf("the scheduled event was described as %v of %v, want m.room.message in %s",
			info.Body["type"], info.Body["room_id"], roomID)
	}
	if info.Body["delay_id"] != delayID {
		t.Errorf("the answer names %v, not %s", info.Body["delay_id"], delayID)
	}
	// The names an earlier revision of the proposal used, which clients still read.
	if info.Body["delay"] == nil || info.Body["running_since"] == nil {
		t.Errorf("the answer carries none of the older names clients still read: %s", info.Raw)
	}
	content, _ := info.Body["content"].(map[string]any)
	if content["body"] != "sent later" {
		t.Errorf("the scheduled content was not kept: %v", info.Body["content"])
	}

	// And its time comes.
	if sent := server.flushDelayed(); sent != 1 {
		t.Fatalf("the flush sent %d event(s), want 1", sent)
	}
	synced := server.MustSync(alice, "?timeout=0")
	if got := delayedBodies(synced); len(got) != 1 {
		t.Fatalf("the scheduled event never reached the timeline: %s", delayedCount(synced))
	} else if got[0] != "sent later" {
		t.Errorf("the room received %q, want the scheduled message", got)
	}
	// A sent event is no longer owed, so it is no longer there to read.
	if resp := server.Do(http.MethodGet, delayedPath+"/delayed_events/"+delayID, alice.Token, nil); resp.Status != http.StatusNotFound {
		t.Errorf("a sent delayed event can still be read: %d %s", resp.Status, resp.Raw)
	}
}

// TestADelayedEventCanBeCancelledRestartedAndSentNow covers the three ways a client changes its
// mind, which are the three ways a call says it is still here, gone, or hung up.
func TestADelayedEventCanBeCancelledRestartedAndSentNow(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "private_chat"})
	server.MustSync(alice, "?timeout=0")

	// Cancelled: the event is never sent.
	cancelledSchedule := server.schedule(alice, roomID, "m.room.message", "cancel-1", map[string]any{
		"delay_ms": 250,
		"content":  map[string]any{"msgtype": "m.text", "body": "never sent"},
	})
	cancelled := delayIDOf(t, cancelledSchedule)
	listed := server.MustDo(http.MethodGet, delayedPath+"/delayed_events", alice.Token, nil, http.StatusOK)
	if events, _ := listed.Body["delayed_events"].([]any); len(events) != 1 {
		t.Fatalf("the listing shows %d scheduled event(s), want 1: %s", len(events), listed.Raw)
	}
	server.MustDo(http.MethodPost, delayedPath+"/delayed_events/"+cancelled+"/cancel", alice.Token, nil, http.StatusOK)
	// Wait out the delay, so the flush is asked about an event that would have gone.
	time.Sleep(300 * time.Millisecond)
	if sent := server.flushDelayed(); sent != 0 {
		t.Errorf("a cancelled event was sent: %d", sent)
	}
	if synced := server.MustSync(alice, "?timeout=0"); len(delayedBodies(synced)) != 0 {
		t.Errorf("the cancelled event reached the room anyway: %s", delayedCount(synced))
	}

	// Restarted: the timer runs again, so the event is not due even though its first wait has
	// already passed. This is the heartbeat; a restart that does not push the time out is a
	// call that ends while it is still running.
	shortSchedule := server.schedule(alice, roomID, "m.room.message", "restart-1", map[string]any{
		"delay_ms": 50,
		"content":  map[string]any{"msgtype": "m.text", "body": "kept alive"},
	})
	short := delayIDOf(t, shortSchedule)
	time.Sleep(80 * time.Millisecond)
	server.MustDo(http.MethodPost, delayedPath+"/delayed_events/"+short+"/restart", alice.Token, nil, http.StatusOK)
	if sent := server.flushDelayed(); sent != 0 {
		t.Errorf("a restarted event was sent on the tick after its restart: %d", sent)
	}
	if resp := server.Do(http.MethodGet, delayedPath+"/delayed_events/"+short, alice.Token, nil); resp.Status != http.StatusOK {
		t.Errorf("a restarted event was thrown away rather than rescheduled: %d %s", resp.Status, resp.Raw)
	}

	// Sent now: the user decided, and waiting is over.
	immediateSchedule := server.schedule(alice, roomID, "m.room.message", "sendnow-1", map[string]any{
		"delay_ms": 3600000,
		"content":  map[string]any{"msgtype": "m.text", "body": "right now"},
	})
	immediate := delayIDOf(t, immediateSchedule)
	server.MustDo(http.MethodPost, delayedPath+"/delayed_events/"+immediate+"/send", alice.Token, nil, http.StatusOK)
	synced := server.MustSync(alice, "?timeout=0")
	if got := delayedBodies(synced); len(got) != 1 || got[0] != "right now" {
		t.Errorf("sending a scheduled event early did not deliver it: %v", got)
	}
	if resp := server.Do(http.MethodPost, delayedPath+"/delayed_events/"+immediate+"/send", alice.Token, nil); resp.Status != http.StatusNotFound {
		t.Errorf("sending the same scheduled event twice was answered %d, want 404 (%s)", resp.Status, resp.Raw)
	}
}

// TestAPlainSendWithADelaySchedulesInsteadOfSending covers the shape clients actually use for a
// call's membership: the ordinary send and state endpoints, with the delay on the query string.
func TestAPlainSendWithADelaySchedulesInsteadOfSending(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "private_chat"})
	server.MustSync(alice, "?timeout=0")

	delayed := server.Do(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/send/m.room.message/with-delay"+
			"?org.matrix.msc4140.delay=60000", alice.Token,
		matrix.Object{"msgtype": "m.text", "body": "on a timer"})
	if delayed.Status != http.StatusOK {
		t.Fatalf("a send with a delay: %d %s", delayed.Status, delayed.Raw)
	}
	if delayed.Body["delay_id"] == nil {
		t.Errorf("a delayed send answered without a delay_id: %s", delayed.Raw)
	}
	if delayed.Body["event_id"] != nil {
		t.Errorf("a delayed send answered with an event_id: %s", delayed.Raw)
	}
	if synced := server.MustSync(alice, "?timeout=0"); len(delayedBodies(synced)) != 0 {
		t.Errorf("a send with a delay wrote the event now: %s", delayedCount(synced))
	}

	// A delay that is not a wait at all is a client's mistake, not an ordinary send.
	for _, bad := range []string{"0", "-1", "soon"} {
		resp := server.Do(http.MethodPut,
			"/_matrix/client/v3/rooms/"+roomID+"/send/m.room.message/bad-"+bad+
				"?org.matrix.msc4140.delay="+bad, alice.Token,
			matrix.Object{"msgtype": "m.text", "body": "no"})
		if resp.Status != http.StatusBadRequest || errcodeOf(resp) != "M_INVALID_PARAM" {
			t.Errorf("delay=%q answered %d %s, want 400 M_INVALID_PARAM", bad, resp.Status, resp.Raw)
		}
	}

	// State is where a call's membership lives, so the same promise has to hold there.
	state := server.Do(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/m.rtc.member/_alice_device_m.call"+
			"?org.matrix.msc4140.delay=250", alice.Token,
		matrix.Object{"membership": "joined", "call_id": "c1"})
	if state.Status != http.StatusOK || state.Body["delay_id"] == nil {
		t.Fatalf("a state event with a delay: %d %s", state.Status, state.Raw)
	}
	memberKey := "_alice_device_m.call"
	if stateEventExists(t, server, alice, roomID, "m.rtc.member", memberKey) {
		t.Error("a state event with a delay was written to the room now")
	}
	time.Sleep(300 * time.Millisecond)
	if sent := server.flushDelayed(); sent != 1 {
		t.Fatalf("the scheduled state event was not delivered by the flush: %d", sent)
	}
	if !stateEventExists(t, server, alice, roomID, "m.rtc.member", memberKey) {
		t.Errorf("the scheduled state event never reached the room's state")
	}
}

// TestADelayedEventBelongsToTheDeviceThatScheduledIt keeps a handle from becoming a right: another
// device of the same person, or another person, cannot cancel what they did not schedule.
func TestADelayedEventBelongsToTheDeviceThatScheduledIt(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	other := server.Login("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	if other.DeviceID == alice.DeviceID {
		t.Fatal("logging in again reused the device id")
	}
	roomID := server.CreateRoom(alice, map[string]any{"preset": "private_chat"})

	mineSchedule := server.schedule(alice, roomID, "m.room.message", "mine-1", map[string]any{
		"delay_ms": 60000,
		"content":  map[string]any{"msgtype": "m.text", "body": "mine"},
	})
	delayID := delayIDOf(t, mineSchedule)

	// The second device sees only its own queue, which is empty.
	listed := server.MustDo(http.MethodGet, delayedPath+"/delayed_events", other.Token, nil, http.StatusOK)
	if events, _ := listed.Body["delayed_events"].([]any); len(events) != 0 {
		t.Errorf("another device of the same user was shown %d scheduled event(s): %s", len(events), listed.Raw)
	}
	for _, question := range []struct {
		method, path string
		token        string
	}{
		{http.MethodGet, delayedPath + "/delayed_events/" + delayID, other.Token},
		{http.MethodPost, delayedPath + "/delayed_events/" + delayID + "/cancel", other.Token},
		{http.MethodPost, delayedPath + "/delayed_events/" + delayID + "/restart", bob.Token},
	} {
		resp := server.Do(question.method, question.path, question.token, nil)
		if resp.Status != http.StatusNotFound {
			t.Errorf("%s %s as another owner: %d, want 404 (%s)",
				question.method, question.path, resp.Status, resp.Raw)
		}
	}
	// And the promise is still there to be kept: nobody who was not handed the handle could
	// quietly drop it.
	if resp := server.Do(http.MethodGet, delayedPath+"/delayed_events/"+delayID, alice.Token, nil); resp.Status != http.StatusOK {
		t.Errorf("the scheduled event is gone after another device tried to cancel it: %d %s", resp.Status, resp.Raw)
	}
}

// TestADelayLongerThanTheServerKeepsIsNamedAsSuch answers the client that can recover by asking
// for less, which is why it is not an M_INVALID_PARAM.
func TestADelayLongerThanTheServerKeepsIsNamedAsSuch(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "private_chat"})

	resp := server.schedule(alice, roomID, "m.room.message", "too-long", map[string]any{
		"delay_ms": 86400000 + 60000,
		"content":  map[string]any{"msgtype": "m.text", "body": "a year from now"},
	})
	if resp.Status != http.StatusBadRequest {
		t.Fatalf("a delay past the maximum: %d %s, want 400", resp.Status, resp.Raw)
	}
	if !strings.Contains(errcodeOf(resp), "MSC4140_DELAY_TOO_LARGE") {
		t.Errorf("the error code was %v, want the delay's own code: %s", resp.Body["errcode"], resp.Raw)
	}

	// A retried request is the same promise: a client that lost the answer asks again with the
	// same transaction id and must not end up with two events it cannot both cancel.
	first := delayIDOf(t, server.schedule(alice, roomID, "m.room.message", "retry-me", map[string]any{
		"delay_ms": 60000,
		"content":  map[string]any{"msgtype": "m.text", "body": "one"},
	}))
	second := delayIDOf(t, server.schedule(alice, roomID, "m.room.message", "retry-me", map[string]any{
		"delay_ms": 60000,
		"content":  map[string]any{"msgtype": "m.text", "body": "one"},
	}))
	if first == "" || first != second {
		t.Errorf("the same transaction id scheduled two promises: %q then %q", first, second)
	}
}

// TestADelayedEventThatCannotBeSentSaysWhy is the failure mode that used to be silent: the room
// changed its mind about the sender, and the client that asked in advance is never told.
func TestADelayedEventThatCannotBeSentSaysWhy(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "private_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/invite", alice.Token,
		map[string]any{"user_id": bob.UserID}, http.StatusOK)
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)
	server.MustSync(bob, "?timeout=0")

	doomed := server.schedule(bob, roomID, "m.room.message", "doomed-1", map[string]any{
		"delay_ms": 250,
		"content":  map[string]any{"msgtype": "m.text", "body": "cannot be sent"},
	})
	delayID := delayIDOf(t, doomed)

	// The room decides, after the schedule and before the send, that Bob may not speak.
	levels := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/state/m.room.power_levels", alice.Token, nil, http.StatusOK)
	changed := map[string]any{}
	for key, value := range levels.Body {
		changed[key] = value
	}
	users, _ := changed["users"].(map[string]any)
	if users == nil {
		t.Fatalf("the room's power levels name no users: %s", levels.Raw)
	}
	users[bob.UserID] = -1
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/m.room.power_levels", alice.Token, changed, http.StatusOK)

	// A refusal this server cannot fix is said once and kept, rather than tried for a day.
	time.Sleep(300 * time.Millisecond)
	for range 3 {
		server.flushDelayed()
	}
	info := server.MustDo(http.MethodGet, delayedPath+"/delayed_events/"+delayID, bob.Token, nil, http.StatusOK)
	if info.Body["status"] != "failed" {
		t.Errorf("the doomed event ended as %v, want a failure that can be read: %s", info.Body["status"], info.Raw)
	}
	if failure, _ := info.Body["failure"].(string); failure == "" {
		t.Error("the failure said nothing")
	}
}

// delayedBodies collects the text bodies of everything a sync brought into timelines.
func delayedBodies(synced matrix.SyncResponse) []string {
	var out []string
	for _, joined := range synced.Rooms.Join {
		for _, event := range joined.Timeline.Events {
			var content struct {
				Body string `json:"body"`
			}
			if err := matrix.DecodeContent(event.Content, &content); err != nil {
				continue
			}
			if content.Body != "" {
				out = append(out, content.Body)
			}
		}
	}
	return out
}

// delayedCount says how much a sync brought, in the words an assertion can quote.
func delayedCount(synced matrix.SyncResponse) string {
	return fmt.Sprintf("%d room(s) with %v", len(synced.Rooms.Join), delayedBodies(synced))
}

// errcodeOf reads the Matrix error code of a response body.
func errcodeOf(resp Response) string {
	code, _ := resp.Body["errcode"].(string)
	return code
}

// delayIDOf reads the handle out of an answer, failing the test when it is missing.
func delayIDOf(t *testing.T, resp Response) string {
	t.Helper()
	delayID, _ := resp.Body["delay_id"].(string)
	if delayID == "" {
		t.Fatalf("no delay_id in the answer: %s", resp.Raw)
	}
	return delayID
}

// stateEventExists asks the room for one piece of state by type and key. An answer of 200 means
// the room holds it; 404 means it does not, which is the question a scheduled state event asks.
func stateEventExists(t *testing.T, server *Server, session *Session, roomID, eventType, stateKey string) bool {
	t.Helper()
	path := "/_matrix/client/v3/rooms/" + roomID + "/state/" + eventType
	if stateKey != "" {
		path += "/" + stateKey
	}
	got := server.Do(http.MethodGet, path, session.Token, nil)
	switch got.Status {
	case http.StatusOK:
		return true
	case http.StatusNotFound:
		return false
	default:
		t.Fatalf("asking for %s in %s: %d %s", eventType, roomID, got.Status, got.Raw)
		return false
	}
}
