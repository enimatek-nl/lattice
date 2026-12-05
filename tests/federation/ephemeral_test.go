package federation

// Two things a real Synapse taught about the ephemeral half of a transaction.
//
// A device list update describes one device - the specification says `device_id` is Required, and
// Synapse reads that key before any other - and this server queued updates with no device in them
// whenever a user's whole list was announced and that user turned out to have no devices. The peer
// answered `KeyError: 'device_id'` as a 500 for the whole transaction.
//
// And that is where the second lesson is: a refused transaction stays outstanding, one outstanding
// transaction per destination is what the specification asks a sender to keep, and so one EDU that
// a peer will never take holds up every event queued behind it. That is how a live server came to
// refuse the same three device list updates for days while rooms on the other side received
// nothing. Hence a test for the shape and a test for the queue behind it.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/service"
)

// TestDeviceListUpdateNamesTheDeviceItUpdates pins what a peer is told about a device list.
//
// The join of a room and the upload of keys are the two moments that announce one, and both are
// asked to arrive with a device in them. An announcement about a user with no devices is no
// announcement at all, so the invariant is the simple one: no update this server sends is missing
// the device it describes.
func TestDeviceListUpdateNamesTheDeviceItUpdates(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "hunter2")
	bob := two.register("bob", "hunter2")

	listened := c.watch(serverTwo)
	shareRoomByJoin(t, one, two, alice, bob)
	one.uploadDeviceKeys(alice, signedDeviceKeys(t, alice))
	flush(t, one)

	// The account with no devices at all is the case that used to go wrong, and it is not
	// exotic: `lattice add-user` makes one, and so does an imported account that had no
	// sessions. Its device list is announced the moment a peer joins a room it shares, and what
	// used to go out was an update naming no device - which a peer answers with a 500.
	carol := one.register("carol", "hunter2")
	devices, err := one.db.DeviceRepo.List(carol.UserID)
	if err != nil {
		t.Fatalf("reading the devices of %s: %v", carol.UserID, err)
	}
	for _, device := range devices {
		if err := one.db.DeviceRepo.Delete(carol.UserID, device.DeviceID); err != nil {
			t.Fatalf("removing the device %s of %s: %v", device.DeviceID, carol.UserID, err)
		}
	}
	shareRoomByJoin(t, one, two, carol, bob)
	flush(t, one)

	updates := deviceListUpdates(t, listened)
	if len(updates) == 0 {
		t.Fatal("the peer was told nothing about the device list of", alice.UserID)
	}
	for _, content := range updates {
		// Whosever list it is, it is a user of this server's: relaying another server's device
		// list would attach this server's approval to keys it cannot check.
		if user, _ := content["user_id"].(string); !strings.HasSuffix(user, ":"+serverOne) {
			t.Errorf("a device list update names %v, which is not a user of %s", user, serverOne)
		}
		device, _ := content["device_id"].(string)
		if device == "" {
			// The refusal this is about, in the words the peer gives: `KeyError: 'device_id'`,
			// a 500 for the whole transaction, and the events behind it waiting.
			t.Errorf("a device list update reached the peer naming no device: %v", content)
			continue
		}
		if _, has := content["stream_id"]; !has {
			t.Errorf("the update of %s names no stream_id: %v", device, content)
		}
	}
	withKeys := 0
	for _, content := range updates {
		if keys, ok := content["keys"].(matrix.Object); ok && len(keys) > 0 {
			withKeys++
		}
	}
	if withKeys == 0 {
		t.Error("no device list update carried the keys of a device, so a peer has no reason to ask")
	}
}

// TestARefusedEphemeralMessageDoesNotHoldUpTheRoom is about what happens after a refusal.
//
// The peer here refuses every transaction that carries an ephemeral message, the way a real one
// refuses one it cannot parse - a 500 for the whole transaction, and the same answer every time it
// is asked. Events are the part that has to arrive, so a refusal costs the ephemeral part and the
// events go on their own.
func TestARefusedEphemeralMessageDoesNotHoldUpTheRoom(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "hunter2")
	bob := two.register("bob", "hunter2")
	roomID := shareRoomByJoin(t, one, two, alice, bob)
	flush(t, one)

	refused, delivered := 0, 0
	inner := two.app.Handler()
	c.holders[serverTwo].set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading the body of %s %s: %v", r.Method, r.URL.Path, err)
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body matrix.Object
		_ = json.Unmarshal(raw, &body)
		if edus, _ := body["edus"].([]any); len(edus) > 0 {
			refused++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN","error":"Error handing EDU of type m.device_list_update"}`))
			return
		}
		if pdus, _ := body["pdus"].([]any); len(pdus) > 0 {
			delivered += len(pdus)
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { c.restore(serverTwo) })

	// Alice types. That is ephemeral, the peer refuses it, and nothing else is waiting yet - so
	// the only thing that can go wrong is the refusal being remembered as work still to do.
	one.mustDo(http.StatusOK, http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/typing/"+alice.UserID, alice.Token,
		matrix.Object{"typing": true, "timeout": 20000})
	flush(t, one)
	if refused == 0 {
		t.Fatal("the peer took an ephemeral message it was built to refuse; the test asks nothing")
	}

	// And now the part that matters: a message, for the same server, behind that refusal.
	message := one.send(alice, roomID, "does this arrive behind a refused update?")
	flush(t, one)
	if delivered == 0 {
		t.Errorf("the event queued behind a refused ephemeral message never reached %s: the "+
			"refused transaction is still holding the destination", serverTwo)
	}
	if _, err := two.db.EventRepo.Get(message); err != nil {
		t.Errorf("%s does not hold the event %s: %v", serverTwo, message, err)
	}

	// A refusal is not a queue. After the ephemeral part went, there is nothing left to retry -
	// and a peer that is merely unreachable is the other case, tested by the retry suites.
	flush(t, one)
	if refused > 1 {
		t.Errorf("the ephemeral message was refused %d times: a refusal is answered once", refused)
	}
	waiting, err := one.db.OutboxRepo.Count()
	if err != nil {
		t.Fatalf("counting the outbox: %v", err)
	}
	if waiting != 0 {
		t.Errorf("%d item(s) are still queued for a peer that answered them", waiting)
	}
}

// deviceListUpdates reads the device list updates out of what a listener saw.
func deviceListUpdates(t *testing.T, listened *wire) []matrix.Object {
	t.Helper()
	var out []matrix.Object
	for _, request := range listened.requests {
		var body matrix.Object
		if err := json.Unmarshal(request.body, &body); err != nil {
			continue
		}
		edus, _ := body["edus"].([]any)
		for _, entry := range edus {
			edu, ok := entry.(matrix.Object)
			if !ok || edu["edu_type"] != "m.device_list_update" {
				continue
			}
			content, ok := edu["content"].(matrix.Object)
			if !ok {
				t.Errorf("a device list update arrived with content that is not an object: %v", edu["content"])
				continue
			}
			out = append(out, content)
		}
	}
	return out
}

// TestABackingOffSenderDoesNotKnockAgain is the guard against a fix that looks like speed.

// While a transaction to a destination is waiting out its backoff, nothing new is sent to it -
// including work queued after the failure. That is the specification's own rule (one outstanding
// transaction per destination, retried with the same id until there is an answer) and the queue
// honours it by leaving the destination out of the pass, so the attempt rate stays at one per
// backoff rather than one per flush. A flush runs once a second: a destination with any new work
// would otherwise be knocked on every second for as long as its backoff ran, and a handful of
// servers that stopped existing would take every slot from servers that are alive.
func TestABackingOffSenderDoesNotKnockAgain(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "hunter2")
	bob := two.register("bob", "hunter2")
	roomID := shareRoomByJoin(t, one, two, alice, bob)
	flush(t, one)

	c.blackout(serverTwo)
	before := one.send(alice, roomID, "written while the peer was down")
	flush(t, one)
	c.restore(serverTwo)
	after := one.send(alice, roomID, "written after the peer came back")

	// The peer is back and something new is waiting. The pass may not use that as a reason to
	// open a second transaction while the first is still being retried.
	listened := c.watch(serverTwo)
	for range 3 {
		flush(t, one)
	}
	if knocks := sendAttempts(listened); knocks != 0 {
		t.Errorf("%d transaction(s) went to %s during its backoff: a backoff that is knocked on "+
			"every flush is not a backoff", knocks, serverTwo)
	}

	// And the promise still holds: both events arrive, the older one first.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		flush(t, one)
		gotBefore, errBefore := two.db.EventRepo.Get(before)
		gotAfter, errAfter := two.db.EventRepo.Get(after)
		if errBefore == nil && errAfter == nil {
			if gotAfter.StreamPos < gotBefore.StreamPos {
				t.Errorf("%s stored the newer event before the older one: %d then %d",
					serverTwo, gotBefore.StreamPos, gotAfter.StreamPos)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Errorf("%s never received both events: the queue kept them and stopped moving", serverTwo)
}

// sendAttempts counts the transactions a listener was asked to take.
func sendAttempts(listened *wire) int {
	attempts := 0
	for _, request := range listened.requests {
		if strings.Contains(request.path, "/_matrix/federation/v1/send/") {
			attempts++
		}
	}
	return attempts
}

// TestAQueueStrandedPastItsOwnCeilingIsDueAgain is about the backlog a repair does not undo.
//
// A retry time further out than the sender's ceiling cannot have come from the rule that sets it.
// Rows like that - left behind by a version that drew its jitter in one unit and subtracted it in
// another - sleep for hours or years, and the loop that would have corrected them is the one that
// never runs while they sleep. Saying so at startup is the only way a room recovers on its own.
func TestAQueueStrandedPastItsOwnCeilingIsDueAgain(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "hunter2")
	bob := two.register("bob", "hunter2")

	c.blackout(serverTwo)
	sendToDevice(t, one, alice, matrix.TypeRoomKey, "stranded-1", map[string]map[string]any{
		bob.UserID: {bob.DeviceID: matrix.Object{"session_id": "sess-stranded"}},
	})
	flush(t, one)
	txn, err := one.db.OutboxRepo.Outstanding(serverTwo)
	if err != nil {
		t.Fatalf("%s has no transaction in flight: %v", serverOne, err)
	}
	// The state an old version left behind: a next attempt in the year after this one.
	stranded := txn.NextTry + 365*24*3600*1000
	if err := one.db.OutboxRepo.Retry(serverTwo, txn.TxnID, stranded, "left by an older server"); err != nil {
		t.Fatalf("stranding the transaction: %v", err)
	}

	c.restore(serverTwo)
	healed, err := one.db.OutboxRepo.HealBackoffs(time.Now().UnixMilli(), service.OutboxRetryCeiling.Milliseconds())
	if err != nil {
		t.Fatalf("healing the queue: %v", err)
	}
	if healed != 1 {
		t.Fatalf("healing the queue moved %d transaction(s), want 1", healed)
	}
	flush(t, one)
	if count, err := two.db.ToDeviceRepo.Count(); err != nil || count != 1 {
		t.Errorf("%s holds %d to-device message(s) after the queue was healed, want 1 (err %v)",
			serverTwo, count, err)
	}
}
