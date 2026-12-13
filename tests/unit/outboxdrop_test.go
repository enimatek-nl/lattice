package unit

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/persist"
)

// A queue that can only grow is a queue an operator stops reading. The measured case is a
// peer that stopped answering six days ago and is owed 1 541 items after 968 attempts,
// standing next to a server that was decommissioned and can therefore never receive the
// four items waiting for it. Neither will ever leave on its own, and the server has no way
// to be told: the only door is a hand-written DELETE on a table whose destinations differ
// by a couple of letters.
//
// So dropping needs three things: one destination named rather than the whole queue, the
// transaction in flight retired with the items it carried (it keeps its own copy of the
// payload, so leaving it would put the dropped bytes back on the wire), and a receipt that
// says what went and how old it was.

func TestDroppingOneDestinationTakesItsQueueAndItsRetryWithIt(t *testing.T) {
	db, err := persist.NewDatabase(filepath.Join(t.TempDir(), "lattice.db"))
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UnixMilli()
	day := 24 * int64(time.Hour/time.Millisecond)
	for _, item := range []*persist.OutboxItem{
		{Destination: "dead.example", Kind: "edu", EdgeID: "edu:dead.example:1",
			Payload: `{"edu_type":"m.presence","content":{}}`, CreatedTS: now - 6*day},
		{Destination: "dead.example", Kind: "edu", EdgeID: "edu:dead.example:2",
			Payload: `{"edu_type":"m.device_list_update","content":{}}`, CreatedTS: now - 5*day},
		{Destination: "dead.example", Kind: "pdu", RoomID: "!r:dead.example", EventID: "$e1:dead.example",
			EdgeID: "pdu:dead.example:$e1", Payload: `{"type":"m.room.message"}`, CreatedTS: now - 3*day},
		// Younger than the cut: this one is still within the window where a peer that comes
		// back tomorrow receives what it missed, and dropping it is not what a horizon asks for.
		{Destination: "dead.example", Kind: "pdu", RoomID: "!r:dead.example", EventID: "$e2:dead.example",
			EdgeID: "pdu:dead.example:$e2", Payload: `{"type":"m.room.message"}`, CreatedTS: now - day/2},
		// Another destination, which this decision does not concern.
		{Destination: "awake.example", Kind: "pdu", RoomID: "!r:awake.example", EventID: "$e3:awake.example",
			EdgeID: "pdu:awake.example:$e3", Payload: `{"type":"m.room.message"}`, CreatedTS: now - 4*day},
	} {
		if _, err := db.OutboxRepo.Append(item); err != nil {
			t.Fatalf("queueing %s: %v", item.EdgeID, err)
		}
	}
	// The transaction in flight for the dead peer: nine hundred-odd attempts and a
	// payload of its own, which is exactly what must not go out again.
	if err := db.OutboxRepo.Pack(&persist.OutboundTxn{
		Destination: "dead.example",
		TxnID:       "l-1-dead",
		Payload:     `{"origin":"lattice.example","origin_server_ts":1,"pdus":[],"edus":[]}`,
		Items:       "1,2",
		PDUs:        0,
		EDUs:        2,
		Tries:       968,
		NextTry:     now + 60_000,
		LastErr:     "dial tcp: dead.example: no route to host",
	}); err != nil {
		t.Fatalf("opening the outstanding transaction: %v", err)
	}

	// Half a day: the three old items go, the young one stays, and the retry stays with it
	// because the destination still has work.
	drop, err := db.OutboxRepo.DropDestination("dead.example", now-day/2)
	if err != nil {
		t.Fatalf("dropping dead.example: %v", err)
	}
	if drop.Destination != "dead.example" {
		t.Errorf("the receipt is for %q, which is not the destination named", drop.Destination)
	}
	if drop.Removed != 3 || drop.PDUs != 1 || drop.EDUs != 2 {
		t.Errorf("the receipt says %d item(s) (%d pdu, %d edu) went, want 3 (1 pdu, 2 edu)",
			drop.Removed, drop.PDUs, drop.EDUs)
	}
	if drop.Kept != 1 {
		t.Errorf("the receipt says %d item(s) stayed behind, want the one younger than the cut", drop.Kept)
	}
	if drop.OldestTS >= drop.NewestTS || drop.NewestTS > now-day/2 {
		t.Errorf("the receipt brackets %d..%d, which does not hold the three items that went", drop.OldestTS, drop.NewestTS)
	}
	if drop.TxnID != "" {
		t.Errorf("the receipt retired transaction %q while the destination still has items queued", drop.TxnID)
	}
	if _, err := db.OutboxRepo.Outstanding("dead.example"); err != nil {
		t.Errorf("the retry was dropped along with the old items: %v", err)
	}
	if got := countFor(t, db, "awake.example"); got != 1 {
		t.Errorf("dropping dead.example left awake.example with %d item(s), want its one item", got)
	}

	// Everything: the last item goes with it, and the retry has nothing left to retry.
	drop, err = db.OutboxRepo.DropDestination("dead.example", 0)
	if err != nil {
		t.Fatalf("dropping the rest of dead.example: %v", err)
	}
	if drop.Removed != 1 || drop.Kept != 0 {
		t.Errorf("dropping the remainder removed %d and kept %d, want 1 and 0", drop.Removed, drop.Kept)
	}
	if drop.TxnID != "l-1-dead" || drop.Tries != 968 {
		t.Errorf("the receipt of a full drop names transaction %q after %d attempts, want l-1-dead after 968",
			drop.TxnID, drop.Tries)
	}
	if drop.Err == "" {
		t.Errorf("the receipt does not carry the error the peer last gave, so the decision loses its reason")
	}
	if got := countFor(t, db, "dead.example"); got != 0 {
		t.Errorf("dead.example still holds %d item(s) after a full drop", got)
	}
	if _, err := db.OutboxRepo.Outstanding("dead.example"); err == nil {
		t.Errorf("dead.example still has a transaction in flight, whose stored payload would go out again")
	}
	due, err := db.OutboxRepo.DueDestinations(now, 10)
	if err != nil {
		t.Fatalf("asking what is due: %v", err)
	}
	for _, name := range due {
		if name == "dead.example" {
			t.Errorf("a destination with nothing queued is still due")
		}
	}

	// A name with nothing queued is not an error and is not silence either: the receipt
	// says zero, which is what an operator needs to hear before typing the next name.
	drop, err = db.OutboxRepo.DropDestination("never.example", 0)
	if err != nil {
		t.Fatalf("dropping a destination with nothing queued: %v", err)
	}
	if drop.Removed != 0 || drop.Kept != 0 || drop.TxnID != "" {
		t.Errorf("an empty destination reports %d removed, %d kept, transaction %q, want 0, 0 and none",
			drop.Removed, drop.Kept, drop.TxnID)
	}
}

// TestPruningOldQueueTrafficAlsoStopsTheRetriesForIt is the housekeeping half: an age cut
// across every destination, and the outstanding transactions of destinations that the cut
// emptied. A prune that only deletes rows leaves a server sending, every few minutes
// forever, a payload whose items it no longer has.
func TestPruningOldQueueTrafficAlsoStopsTheRetriesForIt(t *testing.T) {
	db, err := persist.NewDatabase(filepath.Join(t.TempDir(), "lattice.db"))
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UnixMilli()
	day := 24 * int64(time.Hour/time.Millisecond)
	if _, err := db.OutboxRepo.Append(
		&persist.OutboxItem{Destination: "old.example", Kind: "pdu", EdgeID: "pdu:old.example:$o",
			RoomID: "!r:old.example", EventID: "$o:old.example", Payload: `{}`, CreatedTS: now - 2*day},
		&persist.OutboxItem{Destination: "fresh.example", Kind: "pdu", EdgeID: "pdu:fresh.example:$f",
			RoomID: "!r:fresh.example", EventID: "$f:fresh.example", Payload: `{}`, CreatedTS: now - day/6},
	); err != nil {
		t.Fatalf("queueing: %v", err)
	}
	for _, txn := range []*persist.OutboundTxn{
		{Destination: "old.example", TxnID: "l-old", Payload: `{"pdus":[]}`, Items: "1", Tries: 3, NextTry: now + 60_000},
		{Destination: "fresh.example", TxnID: "l-fresh", Payload: `{"pdus":[]}`, Items: "2", Tries: 1, NextTry: now + 60_000},
	} {
		if err := db.OutboxRepo.Pack(txn); err != nil {
			t.Fatalf("recording the outstanding transaction for %s: %v", txn.Destination, err)
		}
	}

	removed, err := db.OutboxRepo.Prune(now - day)
	if err != nil {
		t.Fatalf("pruning: %v", err)
	}
	if removed != 1 {
		t.Errorf("the age cut removed %d item(s), want the one older than a day", removed)
	}
	retired, err := db.OutboxRepo.RetireEmptyTransactions()
	if err != nil {
		t.Fatalf("retiring emptied transactions: %v", err)
	}
	if retired != 1 {
		t.Errorf("the age cut left %d transaction(s) retrying an empty queue, want 1 retired", retired)
	}
	if _, err := db.OutboxRepo.Outstanding("old.example"); err == nil {
		t.Errorf("old.example retries a queue the prune emptied")
	}
	if _, err := db.OutboxRepo.Outstanding("fresh.example"); err != nil {
		t.Errorf("fresh.example lost its retry while its item is still queued: %v", err)
	}
	if got := countFor(t, db, "fresh.example"); got != 1 {
		t.Errorf("the fresh item was taken by the age cut too (%d left)", got)
	}
}

func countFor(t *testing.T, db *persist.Database, destination string) int {
	t.Helper()
	rows, err := db.OutboxRepo.States(destination, 10)
	if err != nil {
		t.Fatalf("reading the queue of %s: %v", destination, err)
	}
	if len(rows) == 0 {
		return 0
	}
	if len(rows) != 1 || rows[0].Destination != destination {
		t.Fatalf("asking for %s returned %v", destination, rows)
	}
	return rows[0].Items
}

// TestTheQueueTellsEventsAndEphemeralApartApart is the reading an operator acts on: "318 items,
// 1 ephemeral" is a different decision than "318 items, 318 events". The per-destination report
// is one SQL statement with aliases, and the fields of the row it scans are Go abbreviations -
// which is exactly where a column name stops matching. A split that reads 0/0 is a queue that
// looks like nothing matters while events are waiting.
func TestTheQueueTellsEventsAndEphemeralApart(t *testing.T) {
	db, err := persist.NewDatabase(filepath.Join(t.TempDir(), "lattice.db"))
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UnixMilli()
	items := []*persist.OutboxItem{
		{Destination: "peer.example", Kind: persist.OutboxKindPDU, EdgeID: "pdu:peer.example:$1",
			RoomID: "!r:peer.example", EventID: "$1:peer.example", Payload: `{}`, CreatedTS: now - 3},
		{Destination: "peer.example", Kind: persist.OutboxKindPDU, EdgeID: "pdu:peer.example:$2",
			RoomID: "!r:peer.example", EventID: "$2:peer.example", Payload: `{}`, CreatedTS: now - 2},
		{Destination: "peer.example", Kind: persist.OutboxKindEDU, EdgeID: "edu:peer.example:1",
			Payload: `{"edu_type":"m.presence"}`, CreatedTS: now - 1},
		{Destination: "peer.example", Kind: persist.OutboxKindEDU, EdgeID: "edu:peer.example:2",
			Payload: `{"edu_type":"m.receipt"}`, CreatedTS: now - 1},
		{Destination: "peer.example", Kind: persist.OutboxKindEDU, EdgeID: "edu:peer.example:3",
			Payload: `{"edu_type":"m.typing"}`, CreatedTS: now - 1},
	}
	if added, err := db.OutboxRepo.Append(items...); err != nil {
		t.Fatalf("queueing: %v", err)
	} else if added != len(items) {
		t.Fatalf("queued %d of %d items", added, len(items))
	}

	rows, err := db.OutboxRepo.States("", 10)
	if err != nil {
		t.Fatalf("reading the queue: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the report has %d destination(s), want one", len(rows))
	}
	row := rows[0]
	if row.Items != 5 {
		t.Errorf("the report counts %d item(s), want 5", row.Items)
	}
	if row.PDUs != 2 || row.EDUs != 3 {
		t.Errorf("the report splits it as %d event(s) / %d ephemeral, want 2 / 3 - an operator reads "+
			"that split as what is at stake if the queue is dropped", row.PDUs, row.EDUs)
	}
	if row.OldestTS != now-3 {
		t.Errorf("the report calls %d the oldest item, want %d", row.OldestTS, now-3)
	}
}

// TestATransactionInFlightDoesNotPoseAsTheOldestItem holds the difference between "this
// destination is owed something old" and "the attempt we are repeating is old". The merge that
// answers for a destination folds the queued rows and the transaction in flight into one row;
// taking the smallest timestamp of the two makes the report say the queue holds something from
// six days ago when the oldest row in it is from yesterday. That is the number an operator reads
// as "the horizon should have taken this already".
func TestATransactionInFlightDoesNotPoseAsTheOldestItem(t *testing.T) {
	db, err := persist.NewDatabase(filepath.Join(t.TempDir(), "lattice.db"))
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UnixMilli()
	day := 24 * int64(time.Hour/time.Millisecond)
	if _, err := db.OutboxRepo.Append(&persist.OutboxItem{
		Destination: "retry.example", Kind: persist.OutboxKindEDU, EdgeID: "edu:retry.example:now",
		Payload: `{"edu_type":"m.presence"}`, CreatedTS: now - int64(time.Hour/time.Millisecond),
	}); err != nil {
		t.Fatalf("queueing: %v", err)
	}
	if err := db.OutboxRepo.Pack(&persist.OutboundTxn{
		Destination: "retry.example", TxnID: "l-old", Payload: `{"edus":[]}`, Items: "",
		PDUs: 0, EDUs: 2, Tries: 861, NextTry: now + 60_000, LastErr: "context deadline exceeded",
		Created: now - 6*day,
	}); err != nil {
		t.Fatalf("recording the transaction in flight: %v", err)
	}

	rows, err := db.OutboxRepo.States("", 10)
	if err != nil {
		t.Fatalf("reading the queue: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the report has %d destination(s), want one", len(rows))
	}
	row := rows[0]
	if row.Items != 1 {
		t.Errorf("the report counts %d queued item(s), want 1", row.Items)
	}
	// The split describes the waiting rows; the attempt's own copy is told on its own line, so
	// that a destination is never reported as "1 item, 0 events / 2 ephemeral".
	if row.PDUs != 0 || row.EDUs != 1 {
		t.Errorf("the report splits the waiting rows as %d event(s) / %d ephemeral, want 0 / 1",
			row.PDUs, row.EDUs)
	}
	if row.TxnPDUs != 0 || row.TxnEDUs != 2 {
		t.Errorf("the attempt in flight carries %d event(s) / %d ephemeral, want 0 / 2",
			row.TxnPDUs, row.TxnEDUs)
	}
	if row.OldestTS != now-int64(time.Hour/time.Millisecond) {
		t.Errorf("the report calls the oldest queued item %d, which is the age of the transaction in flight, "+
			"not of anything in the queue (want %d)", row.OldestTS, now-int64(time.Hour/time.Millisecond))
	}
	if row.TxnCreated != now-6*day {
		t.Errorf("the report loses the age of the attempt itself (%d), which is what explains 861 tries", row.TxnCreated)
	}

	// And the listing is what its header says: oldest queued work first. The age of a repeated
	// attempt is a separate number (TxnCreated) and deliberately not the sort key - sorting by
	// it would put a destination with nothing queued but an old retry ahead of one whose events
	// have genuinely waited.
	if _, err := db.OutboxRepo.Append(&persist.OutboxItem{
		Destination: "zzz.example", Kind: persist.OutboxKindPDU, EdgeID: "pdu:zzz.example:$older",
		RoomID: "!r:zzz.example", EventID: "$older:zzz.example", Payload: `{}`, CreatedTS: now - 12*int64(time.Hour/time.Millisecond),
	}); err != nil {
		t.Fatalf("queueing older work: %v", err)
	}
	rows, err = db.OutboxRepo.States("", 10)
	if err != nil {
		t.Fatalf("reading the queue again: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("the listing has %d destination(s), want two", len(rows))
	}
	if rows[0].Destination != "zzz.example" {
		t.Errorf("an 'oldest first' listing starts with %s (%d), want zzz.example with work from 12 hours ago",
			rows[0].Destination, rows[0].OldestTS)
	}
	if rows[1].TxnCreated == 0 {
		t.Errorf("%s lost the age of its repeated attempt, which is what explains its attempt count", rows[1].Destination)
	}
}

// TestTheQueueKeepsWhatWaitsApartFromWhatIsAlreadyOnTheWire pins what each number describes.
//
// A destination is often in both readings at once: work inside a transaction that is being
// repeated, and newer work behind it. The report merges them into one row, and one version of
// that merge added the transaction's events and ephemeral messages to the split without adding
// them to the item count - measured on the live server as "1 item(s), 0 event(s) / 2 ephemeral",
// two numbers an operator cannot reconcile and cannot act on either. The rule now: the item
// count and its split are the rows that still wait, because those are the rows a horizon
// releases and a drop throws away, and what the attempt carries is told about the attempt.
func TestTheQueueKeepsWhatWaitsApartFromWhatIsAlreadyOnTheWire(t *testing.T) {
	db, err := persist.NewDatabase(filepath.Join(t.TempDir(), "lattice.db"))
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UnixMilli()
	if _, err := db.OutboxRepo.Append(
		&persist.OutboxItem{Destination: "silent.example", Kind: persist.OutboxKindPDU,
			EdgeID: "pdu:silent.example:$1", RoomID: "!r:silent.example", EventID: "$1:silent.example",
			Payload: `{}`, CreatedTS: now - 5},
		&persist.OutboxItem{Destination: "silent.example", Kind: persist.OutboxKindEDU,
			EdgeID: "edu:silent.example:1", Payload: `{"edu_type":"m.presence"}`, CreatedTS: now - 4},
	); err != nil {
		t.Fatalf("queueing: %v", err)
	}
	if err := db.OutboxRepo.Pack(&persist.OutboundTxn{
		Destination: "silent.example",
		TxnID:       "l-1-silent",
		Payload:     `{"origin":"lattice.example","origin_server_ts":1,"pdus":[],"edus":[{},{}]}`,
		Items:       "7,8",
		PDUs:        1,
		EDUs:        2,
		Created:     now - 90,
		Tries:       3,
	}); err != nil {
		t.Fatalf("packing the transaction: %v", err)
	}

	rows, err := db.OutboxRepo.States("", 10)
	if err != nil {
		t.Fatalf("reading the queue: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the report has %d destination(s), want one", len(rows))
	}
	row := rows[0]
	if row.Items != row.PDUs+row.EDUs {
		t.Errorf("the report says %d item(s) but splits it as %d event(s) / %d ephemeral: an operator "+
			"cannot tell which of the two numbers to believe", row.Items, row.PDUs, row.EDUs)
	}
	if row.Items == 0 {
		t.Fatal("the report sees no waiting rows at all")
	}
	// What waits is one pile and what the attempt carries is another: the packed rows leave the
	// queue, so the two never hold the same bytes - and each pile gets its own numbers rather
	// than one total an operator has to take apart again.
	if row.Items != 2 || row.PDUs != 1 || row.EDUs != 1 {
		t.Errorf("the report is %d item(s) = %d event(s) / %d ephemeral, want 2 = 1 / 1: those three "+
			"are meant to describe the waiting rows and nothing else", row.Items, row.PDUs, row.EDUs)
	}
	if row.TxnPDUs != 1 || row.TxnEDUs != 2 {
		t.Errorf("the attempt in flight reports %d event(s) / %d ephemeral, want 1 / 2: its payload is "+
			"a copy of what is owed and belongs on the line that describes the attempt",
			row.TxnPDUs, row.TxnEDUs)
	}
	if row.TxnID != "l-1-silent" || row.TxnCreated != now-90 {
		t.Errorf("the attempt in flight is reported as %q since %d, want l-1-silent since %d",
			row.TxnID, row.TxnCreated, now-90)
	}
}
