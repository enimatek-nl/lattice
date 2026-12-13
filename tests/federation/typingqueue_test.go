package federation

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/persist"
)

// queuedTypingStatements returns the typing payloads still waiting for a destination.
func queuedTypingStatements(t *testing.T, node *server, destination string) []string {
	t.Helper()
	var rows []persist.OutboxItem
	if err := node.db.GORM().
		Where("destination = ? AND kind = ? AND payload LIKE ?", destination, "edu", "%m.typing%").
		Find(&rows).Error; err != nil {
		t.Fatalf("reading the queued typing statements: %v", err)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Payload)
	}
	return out
}

// typingStateOf reads what a server currently holds about one person typing in one room.
func typingStateOf(t *testing.T, node *server, roomID, userID string) (typing bool, found bool) {
	t.Helper()
	rows, err := node.db.TypingRepo.List(roomID)
	if err != nil {
		t.Fatalf("reading the typing states of %s: %v", roomID, err)
	}
	for _, row := range rows {
		if row.UserID == userID {
			return row.Typing, true
		}
	}
	return false, false
}

// TestAStuckPeerIsToldTheLastWordAboutTyping is about what a queue holds while a peer is away.
//
// A typing indicator is a statement about *now*, not an event that happened: a peer that cannot be
// reached does not need to hear five times that somebody started typing, and it certainly does not
// need the twenty-fifth renewal that comes after that person stopped. Measured on the live server
// on 2026-12-13: 158 `m.typing` items for one room for a peer that had been silent for a day, the
// oldest 23 hours old - delivered in one burst the day it returns, each one saying somebody is
// typing right now. That is how a healthy server hands out phantom typing indicators.
//
// So the newest statement about a person in a room replaces the one still waiting: the queue holds
// the last word, not every word.
func TestAStuckPeerIsToldTheLastWordAboutTyping(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := shareRoomByJoin(t, one, two, alice, bob)

	// Nothing is delivered in between: this harness flushes by hand, so everything that follows
	// queues - a peer that is not answering.
	announce := func(typing bool) {
		one.mustDo(http.StatusOK, http.MethodPut,
			"/_matrix/client/v3/rooms/"+roomID+"/typing/"+alice.UserID,
			alice.Token, map[string]any{"typing": typing, "timeout": 20000})
	}
	announce(true)
	announce(true)
	announce(true)
	waiting := queuedTypingStatements(t, one, two.name)
	if len(waiting) != 1 {
		t.Errorf("three renewals queued %d typing statement(s) for %s, want one: a peer that comes "+
			"back after a day would be shown a typist who stopped a day ago", len(waiting), two.name)
	}

	// And what waits says the last thing this server knew, not the first.
	announce(false)
	waiting = queuedTypingStatements(t, one, two.name)
	if len(waiting) != 1 {
		t.Errorf("saying somebody stopped left %d typing statement(s), want one", len(waiting))
	}
	if len(waiting) == 1 && !strings.Contains(waiting[0], `"typing":false`) {
		t.Errorf("what waits for %s is %s: the stop has to replace the start, not queue behind it",
			two.name, waiting[0])
	}

	// Delivered, the peer holds exactly what was last said.
	flush(t, one)
	typing, found := typingStateOf(t, two, roomID, alice.UserID)
	if !found {
		t.Fatalf("%s holds nothing about %s typing after the delivery", two.name, alice.UserID)
	}
	if typing {
		t.Errorf("%s still shows %s typing after being told twice that they started and once that they "+
			"stopped", two.name, alice.UserID)
	}
}

// TestATypingStatementOlderThanItsOwnMeaningIsNotDelivered is the other half.
//
// Replacement keeps one row per person; it does not make an old row true. The longest lifetime a
// client may ask for is thirty seconds, so a statement that has waited a minute describes a moment
// that is gone, and delivering it does not inform a peer - it puts a name under "is typing" for
// another thirty seconds. Those rows go on the way out, and the log says how many.
func TestATypingStatementOlderThanItsOwnMeaningIsNotDelivered(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := shareRoomByJoin(t, one, two, alice, bob)

	one.mustDo(http.StatusOK, http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/typing/"+alice.UserID,
		alice.Token, map[string]any{"typing": true, "timeout": 20000})
	if got := queuedTypingStatements(t, one, two.name); len(got) != 1 {
		t.Fatalf("the typing statement was not queued for %s (%d rows)", two.name, len(got))
	}

	// Time passes: the statement is older than any lifetime a client can ask for.
	stale := time.Now().Add(-3 * time.Minute).UnixMilli()
	if err := one.db.GORM().Model(&persist.OutboxItem{}).
		Where("destination = ? AND kind = ? AND payload LIKE ?", two.name, "edu", "%m.typing%").
		Update("created_ts", stale).Error; err != nil {
		t.Fatalf("ageing the queued statement: %v", err)
	}

	flush(t, one)
	if got := queuedTypingStatements(t, one, two.name); len(got) != 0 {
		t.Errorf("%d typing statement(s) survived the flush for %s: a statement about a moment that has "+
			"passed is not news, it is a phantom indicator handed to the peer", len(got), two.name)
	}
	if _, found := typingStateOf(t, two, roomID, alice.UserID); found {
		t.Errorf("%s was told %s is typing from a statement written three minutes earlier",
			two.name, alice.UserID)
	}

	// A statement written afterwards still travels: this is an age limit, not a mute.
	one.mustDo(http.StatusOK, http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/typing/"+alice.UserID,
		alice.Token, map[string]any{"typing": true, "timeout": 20000})
	flush(t, one)
	typing, found := typingStateOf(t, two, roomID, alice.UserID)
	if !found || !typing {
		t.Errorf("%s holds typing=%v (found %v) after a fresh statement: the age limit dropped the old "+
			"one, not this one", two.name, typing, found)
	}
}
