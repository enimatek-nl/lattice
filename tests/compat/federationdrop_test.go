package compat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/cli"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// The operator's half of the federation queue: a sentence at a terminal that says what is
// owed to whom, and a drop that only happens when told to, with the numbers it removed
// printed afterwards. The dry run is the default because the two destinations measured on a
// live server differed by a few letters and a wrong drop is a hole in a live peer's history.

func TestFederationDropReportsThenDropsWithAReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lattice.db")
	db, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	now := time.Now().UnixMilli()
	day := 24 * int64(time.Hour/time.Millisecond)
	if _, err := db.OutboxRepo.Append(
		&persist.OutboxItem{Destination: "gone.example.org", Kind: "pdu", EdgeID: "pdu:gone.example.org:$a",
			RoomID: "!r:gone.example.org", EventID: "$a:gone.example.org", Payload: `{}`, CreatedTS: now - 6*day},
		&persist.OutboxItem{Destination: "gone.example.org", Kind: "edu", EdgeID: "edu:gone.example.org:1",
			Payload: `{"edu_type":"m.presence","content":{}}`, CreatedTS: now - 5*day},
		&persist.OutboxItem{Destination: "gone2.example.org", Kind: "pdu", EdgeID: "pdu:gone2.example.org:$b",
			RoomID: "!r:gone2.example.org", EventID: "$b:gone2.example.org", Payload: `{}`, CreatedTS: now - 2*day},
	); err != nil {
		t.Fatalf("queueing: %v", err)
	}
	if err := db.OutboxRepo.Pack(&persist.OutboundTxn{
		Destination: "gone.example.org", TxnID: "l-1-gone", Payload: `{"pdus":[]}`, Items: "1,2",
		Tries: 968, NextTry: now + 60_000, LastErr: "dial tcp: gone.example.org: no route to host",
	}); err != nil {
		t.Fatalf("recording the outstanding transaction: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing before the command runs: %v", err)
	}

	run := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		if err := cli.RunWithEnv(cli.FederationDrop, append(args, "-db", path), strings.NewReader(""), &out, os.LookupEnv); err != nil {
			t.Fatalf("lattice %s %v: %v\n%s", cli.FederationDrop, args, err, out.String())
		}
		return out.String()
	}

	// Nothing named: every destination, oldest first, with the reason nothing left.
	listing := run()
	for _, want := range []string{"gone.example.org", "gone2.example.org", "968 attempt(s)", "no route to host"} {
		if !strings.Contains(listing, want) {
			t.Errorf("the listing does not say %q:\n%s", want, listing)
		}
	}
	if !strings.Contains(listing, "older than") {
		t.Errorf("the listing does not mention the horizon the housekeeping prunes by:\n%s", listing)
	}

	// One destination named, without -yes: it reports and changes nothing.
	preview := run("gone.example.org")
	if !strings.Contains(preview, "2 item(s)") || !strings.Contains(preview, "Nothing was dropped") {
		t.Errorf("the report of one destination reads:\n%s", preview)
	}
	if got := queuedFor(t, path, "gone.example.org"); got != 2 {
		t.Errorf("the report dropped %d item(s) without being told to", 2-got)
	}

	// With -yes: the receipt names the counts, the age and the retired retry.
	receipt := run("gone.example.org", "-yes")
	for _, want := range []string{"dropped 2 item(s) for gone.example.org", "1 event(s), 1 ephemeral message(s)",
		"l-1-gone", "968 attempt(s)"} {
		if !strings.Contains(receipt, want) {
			t.Errorf("the receipt does not say %q:\n%s", want, receipt)
		}
	}
	if got := queuedFor(t, path, "gone.example.org"); got != 0 {
		t.Errorf("%d item(s) survived a drop that reported 2 gone", got)
	}
	if got := queuedFor(t, path, "gone2.example.org"); got != 1 {
		t.Errorf("the neighbouring destination keeps %d item(s), want its one item", got)
	}
	if _, err := outstandingFor(t, path, "gone.example.org"); err == nil {
		t.Errorf("the retry survived the queue it belonged to, so its stored payload goes out again")
	}

	// An age cut that catches nothing says so, and shows what there is instead: the item is
	// two days old, so a three-day cut leaves it alone.
	quiet := run("gone2.example.org", "-older-than", "72h", "-yes")
	if !strings.Contains(quiet, "nothing queued for gone2.example.org") {
		t.Errorf("a cut that caught nothing reads:\n%s", quiet)
	}
	if got := queuedFor(t, path, "gone2.example.org"); got != 1 {
		t.Errorf("the two-day-old item went on a cut of three days: %d left", got)
	}

	// A name that owes nothing is answered with the list, not with silence.
	unknown := run("never.example.org", "-yes")
	if !strings.Contains(unknown, "nothing queued for never.example.org") || !strings.Contains(unknown, "gone2.example.org") {
		t.Errorf("an unknown destination gets:\n%s", unknown)
	}
}

func queuedFor(t *testing.T, path, destination string) int {
	t.Helper()
	db, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.OutboxRepo.States(destination, 10)
	if err != nil {
		t.Fatalf("reading the queue of %s: %v", destination, err)
	}
	if len(rows) == 0 {
		return 0
	}
	return rows[0].Items
}

func outstandingFor(t *testing.T, path, destination string) (*persist.OutboundTxn, error) {
	t.Helper()
	db, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	return db.OutboxRepo.Outstanding(destination)
}
