package federation

// Presence over federation. Availability was told locally and nowhere else, which reads in a room
// that spans two servers as one thing: everybody from the other server is offline, forever, whatever
// they are doing. The four tests below are the four parts of the rule that fixes it - told on a
// change, told to a server that arrives later, refused when the speaker does not own the account, and
// ended when the speaker goes quiet.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// presenceFromSync returns what one sync says about an account.
func presenceFromSync(t *testing.T, sync matrix.SyncResponse, userID string) (matrix.Object, bool) {
	t.Helper()
	if sync.Presence == nil {
		return nil, false
	}
	for _, event := range sync.Presence.Events {
		if event.Type != matrix.TypePresence {
			continue
		}
		var content matrix.Object
		if err := json.Unmarshal(event.Content, &content); err != nil {
			t.Fatalf("decoding the presence event: %v (%s)", err, event.Content)
		}
		if event.Sender == userID || content["user_id"] == userID {
			return content, true
		}
	}
	return nil, false
}

// seePresence syncs until something is said about an account, and hands back what was said and the
// token to continue from.
func seePresence(t *testing.T, s *server, sess *session, userID, want, since string) (matrix.Object, string) {
	t.Helper()
	for attempt := 0; attempt < 6; attempt++ {
		sync := syncOnce(t, s, sess, since)
		if content, ok := presenceFromSync(t, sync, userID); ok {
			if got, _ := content["presence"].(string); want != "" && got != want {
				t.Fatalf("presence of %s on %s = %v, want %q", userID, s.name, content["presence"], want)
			}
			return content, sync.NextBatch
		}
		since = sync.NextBatch
	}
	t.Fatalf("%s was never told anything about %s on %s", sess.UserID, userID, s.name)
	return nil, ""
}

// TestTheAvailabilityOfAnAccountTravelsToTheServersThatShareItsRoom is the outbound half: a person on
// another server is only ever as present as the word their own server sent.
func TestTheAvailabilityOfAnAccountTravelsToTheServersThatShareItsRoom(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubduck")
	roomID := shareRoomByJoin(t, one, two, alice, bob)

	// Bob's baseline: whatever has already been said about alice is not news.
	bobSince := syncOnce(t, two, bob, "").NextBatch

	// She says she is away, with a message. A statement is the news, even when the measured answer
	// would have stayed where it was, and the message only travels if it is sent.
	one.mustDo(http.StatusOK, http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status",
		alice.Token, matrix.Object{"presence": "unavailable", "status_msg": "in de tuin"})
	flush(t, one)
	content, bobSince := seePresence(t, two, bob, alice.UserID, "unavailable", bobSince)
	if content["status_msg"] != "in de tuin" {
		t.Errorf("the status message did not cross the border: %v", content)
	}

	// And she is back, by working: one message, no statement. This is the half that has to be derived
	// on the server that sees the activity and then repeated outward.
	one.send(alice, roomID, "back again")
	flush(t, one)
	seePresence(t, two, bob, alice.UserID, "online", bobSince)

	// The assertion is what the peer's own client is told, not the bytes we queued: bob reading
	// alice's state is the contract, and reading it at the far end fails for a message never queued,
	// never delivered, or delivered and dropped.
}

// TestAServerThatJoinsLaterIsToldWhoIsAlreadyThere covers the gap that a change-only rule leaves
// behind: a person who was online before the new server arrived has nothing left to announce, and
// would sit grey there until they happened to do something.
func TestAServerThatJoinsLaterIsToldWhoIsAlreadyThere(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubduck")

	// A room of one, and alice is in it and about her business.
	roomID := one.createRoom(alice, map[string]any{"name": "laat erbij", "preset": "private_chat", "invite": []string{bob.UserID}})
	one.send(alice, roomID, "ik ben hier")
	one.mustDo(http.StatusOK, http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status",
		alice.Token, matrix.Object{"presence": "online", "status_msg": "al hier"})

	// Only now does bob's server enter the room. Nothing about alice changes from here on.
	two.join(bob, roomID)
	flush(t, one)

	content, _ := seePresence(t, two, bob, alice.UserID, "online", "")
	if content["status_msg"] != "al hier" {
		t.Errorf("the arriving server was told the state and not what goes with it: %v", content)
	}
}

// TestPresenceAboutAnAccountTheSpeakerDoesNotOwnIsRefused: this message is a server speaking about
// accounts, and the only thing that keeps it from being a forgery is that the receiver checks whose
// accounts they are.
func TestPresenceAboutAnAccountTheSpeakerDoesNotOwnIsRefused(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")

	push := matrix.Array{
		// Somebody else's account, claimed by a server that has no say over it.
		matrix.Object{"user_id": "@carol:three.example", "presence": "online"},
		// Alice's own account, claimed by a peer: alice's server decides when alice is here.
		matrix.Object{"user_id": alice.UserID, "presence": "online", "status_msg": "niet door jou"},
		// A state that is not one of the three.
		matrix.Object{"user_id": "@dave:" + two.name, "presence": "at the pub"},
		// And the one that is entitled to be stored.
		matrix.Object{"user_id": "@dave:" + two.name, "presence": "online", "status_msg": "mijn eigen"},
	}
	if _, failure := sendTransaction(t, two, one.name, "presence-forgery",
		transactionBody(two.name, matrix.Array{}, matrix.Array{
			matrix.Object{"edu_type": "m.presence", "content": matrix.Object{"push": push}},
		})); failure != nil {
		t.Fatalf("the transaction was refused: %v", failure)
	}

	for _, userID := range []string{"@carol:three.example", alice.UserID} {
		if _, err := one.db.PresenceRepo.Get(userID); err == nil {
			t.Errorf("%s believes it knows the presence of %s, which it was not entitled to hear", one.name, userID)
		}
	}
	record, err := one.db.PresenceRepo.Get("@dave:" + two.name)
	if err != nil {
		t.Fatalf("%s did not store what %s was entitled to say: %v", one.name, two.name, err)
	}
	if record.Announced != "online" || record.StatusMsg != "mijn eigen" {
		t.Errorf("stored as %q / %q, want online / mijn eigen", record.Announced, record.StatusMsg)
	}
	// It is stored as *their* sentence and shown to the people who share a room. Nothing about
	// somebody else's account leaves this server again under this server's name.
	flush(t, one)
	var queued int64
	if err := one.db.GORM().Model(&persist.OutboxItem{}).
		Where("payload LIKE ?", "%\"@dave:"+two.name+"%").Count(&queued).Error; err != nil {
		t.Fatalf("reading the queue: %v", err)
	}
	if queued != 0 {
		t.Errorf("%s repeated %s's presence about @dave to %s: it did not witness it", one.name, two.name, two.name)
	}
}

// TestSilenceFromAPeerEndsWhatTheySaid is the other end of the ping. A peer that still has somebody
// online repeats it every twenty-five minutes (Synapse: FEDERATION_PING_INTERVAL) and forgets it
// after thirty (FEDERATION_TIMEOUT); an answer that stops being repeated is therefore an answer that
// expired, and a room should not keep a grey-green dot of a person whose server stopped speaking.
func TestSilenceFromAPeerEndsWhatTheySaid(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubduck")
	shareRoomByJoin(t, one, two, alice, bob)

	// The peer says alice is online, and bob sees it.
	if _, failure := sendTransaction(t, one, two.name, "presence-hier",
		transactionBody(one.name, matrix.Array{}, matrix.Array{
			matrix.Object{"edu_type": "m.presence", "content": matrix.Object{"push": matrix.Array{
				matrix.Object{"user_id": alice.UserID, "presence": "online", "last_active_ago": int64(1000)},
			}}},
		})); failure != nil {
		t.Fatalf("the transaction was refused: %v", failure)
	}
	bobSince := ""
	for attempt := 0; attempt < 4; attempt++ {
		sync := syncOnce(t, two, bob, bobSince)
		if _, ok := presenceFromSync(t, sync, alice.UserID); ok {
			bobSince = sync.NextBatch
			break
		}
		bobSince = sync.NextBatch
		if attempt == 3 {
			t.Fatalf("bob never saw alice, who %s said was online", one.name)
		}
	}

	// Half an hour passes with nothing said about her. The clock of the test moves the row, because
	// the only clock that matters here is when this server last heard.
	if err := two.db.GORM().Model(&persist.Presence{}).
		Where("user_id = ?", alice.UserID).
		Update("changed_ms", time.Now().Add(-31*time.Minute).UnixMilli()).Error; err != nil {
		t.Fatalf("ageing the row: %v", err)
	}
	if expired := two.svc.ExpirePresence(context.Background()); expired < 1 {
		t.Errorf("%s ended %d answers that went quiet, want at least 1", two.name, expired)
	}
	seePresence(t, two, bob, alice.UserID, "offline", bobSince)
}

// TestAnAccountWithNoForeignRoomsIsNotToldAgain is the other half of the repeat.
//
// A repeat that finds no peer has to stop being due all the same: an account whose rooms are
// all of this server has nobody to tell, and asking again on every two-second sweep is a line
// in the log about a repeat that never happened, forever. Measured on the live server after
// v0.2.70: twenty-two of those lines in forty-five seconds. Noting the row is the honest
// answer - the promise "the servers that share its rooms were told" is empty, not unmet - and
// it moves the next look to half an hour, where an account that did change is.
func TestAnAccountWithNoForeignRoomsIsNotToldAgain(t *testing.T) {
	c := newCluster(t)
	one := c.one()
	alice := one.register("alice", "wonderland")
	// A room of this server alone: no other server has anyone in it.
	one.createRoom(alice, map[string]any{"preset": "private_chat"})

	one.mustDo(http.StatusOK, http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status",
		alice.Token, matrix.Object{"presence": "online"})
	flush(t, one)
	if err := one.db.GORM().Model(&persist.Presence{}).
		Where("user_id = ?", alice.UserID).Update("federated_ms", int64(1)).Error; err != nil {
		t.Fatalf("ageing the federation note: %v", err)
	}

	one.svc.ExpirePresence(context.Background())

	record, err := one.db.PresenceRepo.Get(alice.UserID)
	if err != nil {
		t.Fatalf("reading the row back: %v", err)
	}
	if record.FederatedMS <= 1 {
		t.Errorf("%s leaves an account with no foreign rooms due forever: federated_ms is still %d, "+
			"so the next sweep asks the same question again", one.name, record.FederatedMS)
	}
	var queued int64
	if err := one.db.GORM().Model(&persist.OutboxItem{}).
		Where("kind = ? AND payload LIKE ?", "edu", "%m.presence%").Count(&queued).Error; err != nil {
		t.Fatalf("counting the queued EDUs: %v", err)
	}
	if queued > 0 {
		t.Errorf("%s queued %d presence EDU(s) for an account that shares no room with another "+
			"server", one.name, queued)
	}
}

// TestAnAccountThatStaysOnlineIsRepeated is the 25-minute half of the rule. A server that heard
// somebody is online forgets it after thirty minutes of silence, so an account that does not change
// has to be said again — otherwise the person typing away for an hour greys out on every other
// server in the room, once per half hour, forever.
func TestAnAccountThatStaysOnlineIsRepeated(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubduck")
	shareRoomByJoin(t, one, two, alice, bob)

	// She is announced, and the peer is told.
	one.mustDo(http.StatusOK, http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status",
		alice.Token, matrix.Object{"presence": "online"})
	flush(t, one)
	if _, err := one.db.PresenceRepo.Get(alice.UserID); err != nil {
		t.Fatalf("no row for %s: %v", alice.UserID, err)
	}
	if record, err := one.db.PresenceRepo.Get(alice.UserID); err != nil || record.FederatedMS == 0 {
		t.Fatalf("%s was not noted as told to the peers (federated_ms=%d, err %v)", one.name, record.FederatedMS, err)
	}

	// What the peer holds, and when it heard it: the repeat has to move *that*, not merely a queue.
	foreign, err := two.db.PresenceRepo.Get(alice.UserID)
	if err != nil {
		t.Fatalf("%s holds nothing about %s after being told: %v", two.name, alice.UserID, err)
	}
	heardFirst := foreign.ChangedMS

	// Nothing changes; only the interval passes. The sweep is what owes the repeat.
	if err := one.db.GORM().Model(&persist.Presence{}).
		Where("user_id = ?", alice.UserID).Update("federated_ms", int64(1)).Error; err != nil {
		t.Fatalf("ageing the federation note: %v", err)
	}
	one.svc.ExpirePresence(context.Background())
	flush(t, one)

	record, err := one.db.PresenceRepo.Get(alice.UserID)
	if err != nil {
		t.Fatalf("reading the row back: %v", err)
	}
	if record.FederatedMS <= 1 {
		t.Errorf("%s repeated nothing: federated_ms is still %d", one.name, record.FederatedMS)
	}
	foreign, err = two.db.PresenceRepo.Get(alice.UserID)
	if err != nil {
		t.Fatalf("reading %s's copy back: %v", two.name, err)
	}
	if foreign.ChangedMS <= heardFirst {
		payload := queuedPayload(t, one, two.name)
		t.Errorf("%s still heard %s's presence from %d and not again: queued now %q",
			two.name, alice.UserID, heardFirst, payload)
	}
	if foreign.Announced != "online" {
		t.Errorf("the repeat arrived as %q, want online", foreign.Announced)
	}
}

// TestAnAccountMarkedAwayIsRepeatedToo is the half the first version left out, and it was found by
// reading the live server instead of the tests: the operator's own account sat "unavailable" and was
// never repeated, so every peer that had been told about it flipped it to offline half an hour later.
// That is worse than a stale dot - it says something their own server never said. Synapse repeats
// every state but offline, for exactly this reason.
func TestAnAccountMarkedAwayIsRepeatedToo(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubduck")
	shareRoomByJoin(t, one, two, alice, bob)

	one.mustDo(http.StatusOK, http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status",
		alice.Token, matrix.Object{"presence": "unavailable", "status_msg": "even niet"})
	flush(t, one)
	foreign, err := two.db.PresenceRepo.Get(alice.UserID)
	if err != nil {
		t.Fatalf("%s was never told: %v", two.name, err)
	}
	heardFirst := foreign.ChangedMS

	if err := one.db.GORM().Model(&persist.Presence{}).
		Where("user_id = ?", alice.UserID).Update("federated_ms", int64(1)).Error; err != nil {
		t.Fatalf("ageing the federation note: %v", err)
	}
	one.svc.ExpirePresence(context.Background())
	flush(t, one)

	foreign, err = two.db.PresenceRepo.Get(alice.UserID)
	if err != nil {
		t.Fatalf("reading the copy back: %v", err)
	}
	if foreign.ChangedMS <= heardFirst {
		t.Errorf("%s let %s go quiet while it was still saying %q, so %s will call them offline",
			one.name, alice.UserID, foreign.Announced, two.name)
	}
	if foreign.Announced != "unavailable" {
		t.Errorf("the repeat arrived as %q, want unavailable", foreign.Announced)
	}
}

// TestAnAccountFromBeforeTheColumnIsRepeatedToo covers the row that predates the column: a column
// added by a migration is NULL on the rows that were already there, and `NULL <= anything` is NULL,
// not true. Without the explicit NULL branch an account whose row is older than the release is never
// repeated and goes grey at its peers after half an hour - the same failure this function exists to
// prevent, wearing a migration as a disguise.
func TestAnAccountFromBeforeTheColumnIsRepeatedToo(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubduck")
	shareRoomByJoin(t, one, two, alice, bob)

	one.mustDo(http.StatusOK, http.MethodPut, "/_matrix/client/v3/presence/"+alice.UserID+"/status",
		alice.Token, matrix.Object{"presence": "online"})
	flush(t, one)

	// Terug naar de staat van een rij die de kolom nog nooit zag.
	if err := one.db.GORM().Model(&persist.Presence{}).
		Where("user_id = ?", alice.UserID).Update("federated_ms", nil).Error; err != nil {
		t.Fatalf("nulling the column: %v", err)
	}
	one.svc.ExpirePresence(context.Background())
	record, err := one.db.PresenceRepo.Get(alice.UserID)
	if err != nil {
		t.Fatalf("reading the row back: %v", err)
	}
	if record.FederatedMS == 0 {
		t.Errorf("%s passed over an account whose row predates the column: it will be called offline at %s",
			one.name, two.name)
	}
}
