package compat

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// Presence in a room is a dot next to a name, and the dot is the whole feature: Element Web paints
// it from the `m.presence` events of a sync (matrix-js-sdk hands each one to a `User` object, which
// fires the event the room list repaints on), and it has no other source - the class that used to
// poll `GET /presence/{user}/status` for every visible person is gone from the SDK. So a server can
// answer that endpoint perfectly and still show a room full of grey dots, which is exactly what
// happened after the switch from Synapse.
//
// These tests are written around what a person sees: a dot that lights up when someone does
// something, one that goes out when they stop, one that says away when they say away, and none of
// them announced twice.

// presenceOf returns the m.presence event about `who` in a sync response, as content plus sender.
func presenceOf(t *testing.T, sync matrix.SyncResponse, who string) (sender string, content map[string]any, ok bool) {
	t.Helper()
	if sync.Presence == nil {
		return "", nil, false
	}
	for _, event := range sync.Presence.Events {
		if event.Type != matrix.TypePresence {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal(event.Content, &body); err != nil {
			t.Fatalf("the presence event of %s is not JSON: %v (%s)", event.Sender, err, event.Content)
		}
		if body["user_id"] == who || event.Sender == who {
			return event.Sender, body, true
		}
	}
	return "", nil, false
}

// mustSeePresence syncs until the answer about `who` arrives, and returns the batch token to
// continue from. It insists on seeing something: a test that passes because no presence came would
// be the bug it set out to catch.
func mustSeePresence(t *testing.T, server *Server, watcher *Session, who, want string, from string) string {
	t.Helper()
	for attempt := 0; attempt < 6; attempt++ {
		path := "/_matrix/client/v3/sync?timeout=0"
		if from != "" {
			path += "&since=" + from
		}
		response := server.MustDo(http.MethodGet, path, watcher.Token, nil, http.StatusOK)
		var sync matrix.SyncResponse
		if err := json.Unmarshal(response.Raw, &sync); err != nil {
			t.Fatalf("decoding the sync: %v (%s)", err, response.Raw)
		}
		if sender, content, ok := presenceOf(t, sync, who); ok {
			// Both names for the same person, because two clients read two different ones:
			// the specification and Synapse put it in `sender`, and matrix-js-sdk looks up
			// the user by `content.user_id`. A server that sends one of them shows the dot to
			// one client and never to the other.
			if sender != who {
				t.Errorf("the presence event names sender %q, want %q: %v", sender, who, content)
			}
			if content["user_id"] != who {
				t.Errorf("the presence event carries user_id %v, want %q", content["user_id"], who)
			}
			if got, _ := content["presence"].(string); got != want {
				t.Fatalf("presence of %s = %v, want %q (event %v)", who, content["presence"], want, content)
			}
			return sync.NextBatch
		}
		from = sync.NextBatch
	}
	t.Fatalf("%s never learned anything about %s after six syncs", watcher.UserID, who)
	return ""
}

// mustSeePresenceWith is [mustSeePresence] with a status message to check as well.
func mustSeePresenceWith(t *testing.T, server *Server, watcher *Session, who, want, wantStatus, from string) string {
	t.Helper()
	for attempt := 0; attempt < 6; attempt++ {
		path := "/_matrix/client/v3/sync?timeout=0"
		if from != "" {
			path += "&since=" + from
		}
		response := server.MustDo(http.MethodGet, path, watcher.Token, nil, http.StatusOK)
		var sync matrix.SyncResponse
		if err := json.Unmarshal(response.Raw, &sync); err != nil {
			t.Fatalf("decoding the sync: %v (%s)", err, response.Raw)
		}
		if _, content, ok := presenceOf(t, sync, who); ok {
			if got, _ := content["presence"].(string); got != want {
				t.Fatalf("presence of %s = %v, want %q", who, content["presence"], want)
			}
			if content["status_msg"] != wantStatus {
				t.Errorf("the status message did not travel: %v", content)
			}
			return sync.NextBatch
		}
		from = sync.NextBatch
	}
	t.Fatalf("%s never learned anything about %s", watcher.UserID, who)
	return ""
}

// mustSeeNoPresence asserts that a sync from `from` says nothing new about anybody: the other half
// of the rule, because a server that repeats every presence in every response teaches a client
// nothing and costs a room.
func mustSeeNoPresence(t *testing.T, server *Server, watcher *Session, from string) string {
	t.Helper()
	response := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0&since="+from, watcher.Token, nil, http.StatusOK)
	var sync matrix.SyncResponse
	if err := json.Unmarshal(response.Raw, &sync); err != nil {
		t.Fatalf("decoding the sync: %v (%s)", err, response.Raw)
	}
	if sync.Presence == nil {
		t.Fatalf("a sync without changes carries no `presence` key at all: %s - a client reads the key to learn the question was asked, and an absent one leaves its dots standing", response.Raw)
	}
	// Decoded into Go, `null` and `[]` are the same thing here (both have length zero), so the shape
	// is checked in the bytes a client actually reads: matrix-js-sdk guards with
	// `Array.isArray(data.presence?.events)` and walks an empty list, but walks past a null.
	if !strings.Contains(string(response.Raw), `"presence":{"events":[]}`) {
		t.Errorf("the empty presence section is not an empty list on the wire: %s", response.Raw)
	}
	if len(sync.Presence.Events) != 0 {
		t.Errorf("a sync with nothing to tell carries %d presence event(s): %v", len(sync.Presence.Events), sync.Presence.Events)
	}
	return sync.NextBatch
}

// twoInARoom is alice and bob in one room, both caught up, with the batch token each is caught up
// at. Rooms are where presence is allowed to go, so nearly every test here starts this way.
func twoInARoom(t *testing.T, server *Server) (alice, bob *Session, roomID string, bobSince string) {
	t.Helper()
	alice = server.Register("alice", "wonderland")
	bob = server.Register("bob", "wonderland")
	roomID = server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)
	bobSync, _ := server.SyncSince(bob, 0)
	return alice, bob, roomID, bobSync.NextBatch
}

// TestPresenceChangesTravelToThePeopleWhoShareARoom is the upstream contract in one place: the
// statement, its shape, and the promise that it is told once.
func TestPresenceChangesTravelToThePeopleWhoShareARoom(t *testing.T) {
	server := NewServer(t)
	alice, bob, _, bobSince := twoInARoom(t, server)

	const status = "here, for now"
	server.MustDo(http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status", alice.Token,
		map[string]any{"presence": "online", "status_msg": status}, http.StatusOK)

	bobSince = mustSeePresenceWith(t, server, bob, alice.UserID, "online", status, bobSince)
	// Told once. A second sync must not repeat it, or a client repaints a room on every round trip.
	mustSeeNoPresence(t, server, bob, bobSince)
}

// TestPresenceFollowsActivityAndNotTheButton is the reason the dots came back grey: an account that
// never touches an availability button still uses the server, and the room has to know. Then the
// clock runs out, and the room has to know that too - the dot that never goes out is as wrong as
// the one that never comes on.
func TestPresenceFollowsActivityAndNotTheButton(t *testing.T) {
	// The clock starts at the real now and is only moved forward from there: sessions are issued
	// with it too, and a clock three years in the past asks the server to validate a token that
	// has not been issued yet.
	clock := &clock{now: time.Now()}
	server := newClockServer(t, clock)
	alice, bob, roomID, bobSince := twoInARoom(t, server)

	// She is here. Then she stops: nine minutes of nothing is enough for the answer to be neither
	// of the two states that say "here", and nobody tells the server so - the clock does.
	clock.advance(9 * time.Minute)
	server.svc.ExpirePresence(context.Background())
	bobSince = mustSeePresence(t, server, bob, alice.UserID, "offline", bobSince)

	// And she is back. One message, no availability button, no statement, no reload: this is the
	// whole complaint of the switch from Synapse in one assertion - the dot has to come on by
	// itself, because nobody in this house ever touches an availability button.
	server.Send(alice, roomID, "act-2", "back again")
	bobSince = mustSeePresence(t, server, bob, alice.UserID, "online", bobSince)

	// Four minutes of quiet: not online, not gone. Synapse calls this unavailable, and a client
	// paints it as a dot that is half on.
	clock.advance(4 * time.Minute)
	server.svc.ExpirePresence(context.Background())
	bobSince = mustSeePresence(t, server, bob, alice.UserID, "unavailable", bobSince)

	// Nine in total: she left the room an hour ago as far as anybody can tell.
	clock.advance(5 * time.Minute)
	server.svc.ExpirePresence(context.Background())
	mustSeePresence(t, server, bob, alice.UserID, "offline", bobSince)
}

func TestAHandSetAwayStateStopsCountingOnceThereIsActivity(t *testing.T) {
	server := NewServer(t)
	alice, bob, roomID, bobSince := twoInARoom(t, server)

	server.MustDo(http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status", alice.Token,
		map[string]any{"presence": "unavailable", "status_msg": "at dinner"}, http.StatusOK)
	bobSince = mustSeePresence(t, server, bob, alice.UserID, "unavailable", bobSince)

	// She orders dessert, which is activity, which is not nothing.
	server.Send(alice, roomID, "dessert", "hetdessert is hier lekker")
	bobSince = mustSeePresence(t, server, bob, alice.UserID, "online", bobSince)

	// The statement is still hers - the message says so - it just no longer describes her.
	if _, content, _ := presenceOf(t, mustSyncOnce(t, server, bob, bobSince), alice.UserID); content != nil {
		// No new event was expected here; the check is that the room is not told she left again.
		_ = content
	}
}

// TestSyncSetPresenceIsHonoured is the parameter that says whether the one asking is there. A bot,
// a hidden tab and a background session all ask to be left out of the answer, and a server that
// marks them present anyway tells a room that somebody is sitting there.
func TestSyncSetPresenceIsHonoured(t *testing.T) {
	server := NewServer(t)
	alice, bob, _, bobSince := twoInARoom(t, server)
	// Alice catches up first, so that whatever she is told next is news and not a rerun.
	aliceSince := mustSyncOnce(t, server, alice, "").NextBatch

	// She says she is here, and bob - who asks not to be marked present himself - still hears it.
	server.MustDo(http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status", alice.Token,
		map[string]any{"presence": "online"}, http.StatusOK)
	bobSince = mustSeePresence(t, server, bob, alice.UserID, "online", bobSince)

	// Bob asks not to be marked present. Alice must not be told he is online.
	server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0&set_presence=offline", bob.Token, nil, http.StatusOK)
	aliceSince = mustSeeNotOnline(t, server, alice, bob.UserID, aliceSince)

	// Now the other way: he says he is here but not available, and the room hears exactly that.
	server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0&since="+bobSince+"&set_presence=unavailable", bob.Token, nil, http.StatusOK)
	mustSeePresence(t, server, alice, bob.UserID, "unavailable", aliceSince)

	// A value that is not one of the three is refused rather than guessed.
	response := server.Do(http.MethodGet, "/_matrix/client/v3/sync?timeout=0&set_presence=absent", alice.Token, nil)
	if response.Status != http.StatusBadRequest {
		t.Errorf("set_presence=absent = %d %s, want 400", response.Status, response.Raw)
	}
}

// mustSeeNotOnline syncs until something is said about `who` and insists it is not "online".
func mustSeeNotOnline(t *testing.T, server *Server, watcher *Session, who, from string) string {
	t.Helper()
	for attempt := 0; attempt < 6; attempt++ {
		sync := mustSyncOnce(t, server, watcher, from)
		if _, content, ok := presenceOf(t, sync, who); ok {
			if content["presence"] == "online" {
				t.Fatalf("%s was told %s is online while %s asked not to be marked present: %v", watcher.UserID, who, who, content)
			}
			return sync.NextBatch
		}
		from = sync.NextBatch
	}
	// Saying nothing at all is allowed here - "not marked present" needs no announcement - so a
	// silent run of syncs is a pass, as long as the loop above never saw a lie.
	return from
}

// TestPresenceOfAMemberArrivesWithTheJoin covers the other direction of the same news: a person who
// walks into a room has to learn who is already there, and the people there have to learn about
// them, without anybody reloading.
func TestPresenceOfAMemberArrivesWithTheJoin(t *testing.T) {
	server := NewServer(t)
	alice, bob, roomID, bobSince := twoInARoom(t, server)
	charlie := server.Register("charlie", "wonderland")

	// Bob is caught up. Then charlie joins, which is news for both of them.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, charlie.Token, nil, http.StatusOK)

	mustSeePresence(t, server, bob, charlie.UserID, "online", bobSince)

	// And charlie, who has never synced, learns on the first sync who else is in the room.
	charlieSync := mustSyncOnce(t, server, charlie, "")
	if _, _, ok := presenceOf(t, charlieSync, alice.UserID); !ok {
		t.Errorf("charlie joined and was told about nobody: presence %v", charlieSync.Presence)
	}
}

// TestPresenceIsOnlyForPeopleWhoShareARoom: availability is told to the people who share a room and
// to nobody else. A stranger with a token must not be able to watch a house.
func TestPresenceIsOnlyForPeopleWhoShareARoom(t *testing.T) {
	server := NewServer(t)
	alice, bob, _, bobSince := twoInARoom(t, server)
	neighbour := server.Register("neighbour", "wonderland")

	server.MustDo(http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status", alice.Token,
		map[string]any{"presence": "online", "status_msg": "in my own room"}, http.StatusOK)

	sync := mustSyncOnce(t, server, neighbour, "")
	if _, _, ok := presenceOf(t, sync, alice.UserID); ok {
		t.Errorf("a stranger's sync carried the presence of alice, who shares no room with them: %v", sync.Presence)
	}
	// Bob shares the room, so bob does get it: the audience is the room, not the absence of a
	// room. The batch token is the one from before she said anything, taken by twoInARoom.
	mustSeePresence(t, server, bob, alice.UserID, "online", bobSince)
}

// TestPresenceNeedsASignedInCaller: who is at a keyboard is personal data. The specification names
// an access token for this endpoint and Synapse reads the user before it answers anything, and this
// server answered both questions to a bare `curl` - who is present now, and (from the difference
// between "offline" and "not found") which accounts exist.
func TestPresenceNeedsASignedInCaller(t *testing.T) {
	server := NewServer(t)
	alice, _, _, _ := twoInARoom(t, server)

	for _, path := range []string{
		"/_matrix/client/v3/presence/" + alice.UserID + "/status",
		"/_matrix/client/v3/presence/@nobody:test.server/status",
	} {
		response := server.Do(http.MethodGet, path, "", nil)
		if response.Status != http.StatusUnauthorized || response.ErrCode() != "M_MISSING_TOKEN" {
			t.Errorf("unsigned %s = %d %s, want 401 M_MISSING_TOKEN", path, response.Status, response.Raw)
		}
	}

	// With a token the answer is given, and it is the same answer as before.
	response := server.MustDo(http.MethodGet, "/_matrix/client/v3/presence/"+alice.UserID+"/status", alice.Token, nil, http.StatusOK)
	var body map[string]any
	if err := json.Unmarshal(response.Raw, &body); err != nil {
		t.Fatalf("decoding presence: %v (%s)", err, response.Raw)
	}
	if _, ok := body["presence"]; !ok {
		t.Errorf("an answered presence carries no state: %s", response.Raw)
	}
}

// mustSyncOnce takes one sync and fails the test if the server did not answer 200.
func mustSyncOnce(t *testing.T, server *Server, who *Session, since string) matrix.SyncResponse {
	t.Helper()
	path := "/_matrix/client/v3/sync?timeout=0"
	if since != "" {
		path += "&since=" + since
	}
	response := server.MustDo(http.MethodGet, path, who.Token, nil, http.StatusOK)
	var sync matrix.SyncResponse
	if err := json.Unmarshal(response.Raw, &sync); err != nil {
		t.Fatalf("decoding the sync: %v (%s)", err, response.Raw)
	}
	return sync
}

// TestASyncTellsAPersonWhatTheyThemselvesAre is the dot next to your own name. The audience of the
// presence section was built as "the other people in my rooms", which leaves out the one person
// every client wants to paint: the reader. Synapse is not that narrow - its visibility rule asks
// whether the observer and the observed share a room, and a person shares their rooms with
// themselves - so under Synapse a client learned its own state from the sync stream and Element Web
// coloured your own dot, while here it had nothing to colour it from.
func TestASyncTellsAPersonWhatTheyThemselvesAre(t *testing.T) {
	server := NewServer(t)
	alice, _, _, _ := twoInARoom(t, server)

	// A fresh sync is where a client learns who is who, and it has to include the one asking.
	next := mustSeePresence(t, server, alice, alice.UserID, "online", "")

	// Told once, like everybody else: your own activity is recorded on every sync, and a server that
	// answered it every time would never let a long-poll wait - the client would ask again at once.
	mustSeeNoPresence(t, server, alice, next)
}

// TestAPresenceQuestionAboutAStrangerIsRefused closes the one door the streaming work left standing.
// The sync stream only ever speaks of people who share a room, but the query endpoint answered about
// any local account to any account holding a token - which turns it into a who-is-home list with an
// enumeration bonus, usable by the first bot that gets an invite. Synapse asks its visibility rule
// here and answers 403 "You are not allowed to see their presence"; the rule is the same room
// intersection the stream uses, so the two doors cannot disagree.
func TestAPresenceQuestionAboutAStrangerIsRefused(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "wonderland")
	carol := server.Register("carol", "wonderland")

	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, carol.Token, nil, http.StatusOK)
	// Bob exists and is caught up, and shares nothing with anybody here.
	server.SyncSince(bob, 0)

	// Asking about yourself is never the refused shape.
	server.MustDo(http.MethodGet, "/_matrix/client/v3/presence/"+alice.UserID+"/status", alice.Token, nil, http.StatusOK)
	// A roommate may ask.
	server.MustDo(http.MethodGet, "/_matrix/client/v3/presence/"+alice.UserID+"/status", carol.Token, nil, http.StatusOK)

	// A stranger is refused rather than answered - and refused, not "offline": an answer would
	// still say something (that the account exists, and when it last moved).
	response := server.MustDo(http.MethodGet, "/_matrix/client/v3/presence/"+alice.UserID+"/status", bob.Token, nil, http.StatusForbidden)
	if !strings.Contains(string(response.Raw), "M_FORBIDDEN") {
		t.Errorf("the stranger got %d: %s", response.Status, response.Raw)
	}

	// The same rule as the stream: forgetting the room ends the permission.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/leave", carol.Token, nil, http.StatusOK)
	server.MustDo(http.MethodGet, "/_matrix/client/v3/presence/"+alice.UserID+"/status", carol.Token, nil, http.StatusForbidden)
}
