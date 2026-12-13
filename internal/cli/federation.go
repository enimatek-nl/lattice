package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
)

// The federation queue is a promise of "later", and later has no end. A peer that stops
// answering keeps its items forever - measured at 1 541 items after 968 attempts for a
// server that had been silent six days, alongside four items for a server that had been
// decommissioned and can therefore never receive them - and the startup line reports all of
// it as one flat number, so a real jam reads as noise.
//
// Reading it is already possible (`GET /_lattice/federation/queue` says per destination:
// items, oldest, the transaction in flight, attempts, next try, last error), and the
// housekeeping now lets traffic older than -federation-outbox-age go. What was missing is
// the operator's own word about one destination, with a receipt: the two destinations in
// that measured queue differed by a few letters, and a queue nobody dares empty is a queue
// nobody reads.

func usageFederationDrop(out io.Writer) {
	sayLine(out, "lattice federation-drop [<destination>] [-older-than <duration>] [-yes]")
	sayLine(out, "")
	sayLine(out, "Report what is queued for peers, or throw away what is owed to ONE of them.")
	sayLine(out, "")
	sayLine(out, "  (no destination)  list every destination with items, oldest first")
	sayLine(out, "  <destination>     report that one destination - what would go, and why it has")
	sayLine(out, "                    not been delivered yet (attempts, next try, last error)")
	sayLine(out, "  -yes              do the drop, and print the receipt")
	sayLine(out, "  -older-than       drop only what is at least this old; default: everything")
	sayLine(out, "")
	sayLine(out, "A drop removes the queued items and, when nothing is left for that destination,")
	sayLine(out, "the transaction in flight too: it carries its own copy of the payload, so leaving")
	sayLine(out, "it would put the dropped bytes back on the wire at the next attempt.")
	sayLine(out, "")
	sayLine(out, "What goes does not come back on its own. A peer that returns later is missing that")
	sayLine(out, "stretch of history in the rooms it shares, and gets it through the room's graph -")
	sayLine(out, "a /messages walk or a re-join - rather than from this server's queue.")
	sayLine(out, "")
	sayLine(out, "Examples:")
	sayLine(out, "  lattice federation-drop")
	sayLine(out, "  lattice federation-drop peer.example.org")
	sayLine(out, "  lattice federation-drop peer.example.org -older-than 48h -yes")
}

func runFederationDrop(inv Invocation) error {
	s := &settings{}
	fs := newFlagSet(inv, FederationDrop, s)
	olderThan := fs.Duration("older-than", 0, "drop only items at least this old; 0 means everything queued")
	confirm := fs.Bool("yes", false, "actually drop; without it nothing is removed and the report says so")
	if err := parse(fs, inv); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("one destination per run, got %v", fs.Args())
	}

	db, svc, err := open(*s)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	if fs.NArg() == 0 {
		return reportFederationQueue(inv, db, "")
	}
	destination := fs.Arg(0)
	if !*confirm {
		if err := reportFederationQueue(inv, db, destination); err != nil {
			return err
		}
		sayLine(inv.out, "\nNothing was dropped: add -yes to remove what is listed above.")
		return nil
	}

	drop, err := svc.DropFederationDestination(context.Background(), destination, *olderThan)
	if err != nil {
		return err
	}
	if drop.Removed == 0 {
		say(inv.out, "nothing queued for %s", drop.Destination)
		if *olderThan > 0 {
			say(inv.out, " that is older than %s", *olderThan)
		}
		sayLine(inv.out, ".")
		return reportFederationQueue(inv, db, "")
	}
	say(inv.out, "dropped %d item(s) for %s: %d event(s), %d ephemeral message(s)\n",
		drop.Removed, drop.Destination, drop.PDUs, drop.EDUs)
	say(inv.out, "  oldest %s, newest %s\n", stamp(drop.OldestTS), stamp(drop.NewestTS))
	if drop.Kept > 0 {
		say(inv.out, "  kept %d younger item(s); that destination still owes this server work\n", drop.Kept)
	}
	if drop.TxnID != "" {
		say(inv.out, "  retired the transaction in flight (%s, %d attempt(s)): %s\n", drop.TxnID, drop.Tries, drop.Err)
	}
	return nil
}

// reportFederationQueue prints the queue, for one destination or for all of them. It is the
// same reading the admin endpoint gives, because the question - "why is nothing leaving for
// this server" - deserves the same answer from a shell and from an HTTP call.
func reportFederationQueue(inv Invocation, db *persist.Database, destination string) error {
	rows, err := db.OutboxRepo.States(destination, 200)
	if err != nil {
		return fmt.Errorf("reading the queue: %w", err)
	}
	if len(rows) == 0 {
		if destination == "" {
			sayLine(inv.out, "the federation queue is empty: everything this server owes its peers has been delivered.")
			return nil
		}
		say(inv.out, "nothing queued for %s.\n", destination)
		sayLine(inv.out, "destinations with work waiting:")
		return reportFederationQueueNames(inv, db)
	}
	older := fmt.Sprintf(" (a running server lets items older than %s go, unless -federation-outbox-age says otherwise)",
		service.OutboxAge)
	if destination == "" {
		say(inv.out, "queued for %d destination(s), oldest first%s:\n", len(rows), older)
	} else {
		say(inv.out, "%s holds %d item(s)%s\n", destination, rows[0].Items, older)
	}
	for _, row := range rows {
		say(inv.out, "  %-40s %5d item(s)  %d event(s) / %d ephemeral  oldest %s\n",
			row.Destination, row.Items, row.PDUs, row.EDUs, stamp(row.OldestTS))
		if row.TxnID == "" {
			continue
		}
		// The attempt carries a copy of what is owed, and says so on its own line: the numbers on
		// the line above are the rows that still wait, which are the rows a horizon releases and a
		// drop throws away.
		say(inv.out, "  %-40s in flight: %s since %s, carrying %d event(s) / %d ephemeral, "+
			"%d attempt(s), next try %s\n",
			"", row.TxnID, stamp(row.TxnCreated), row.TxnPDUs, row.TxnEDUs, row.Tries, when(row.NextTry))
		if row.LastErr != "" {
			say(inv.out, "  %-40s last error: %s\n", "", row.LastErr)
		}
	}
	return nil
}

func reportFederationQueueNames(inv Invocation, db *persist.Database) error {
	rows, err := db.OutboxRepo.States("", 200)
	if err != nil {
		return fmt.Errorf("reading the queue: %w", err)
	}
	if len(rows) == 0 {
		sayLine(inv.out, "  (none - the queue is empty)")
		return nil
	}
	for _, row := range rows {
		say(inv.out, "  %-40s %5d item(s)\n", row.Destination, row.Items)
	}
	return nil
}

// stamp is a timestamp an operator can compare against a chat log.
func stamp(ms int64) string {
	if ms <= 0 {
		return "no timestamp"
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05 UTC")
}

// when says how far off the next attempt is, which is the answer to "why is nothing leaving".
func when(ms int64) string {
	if ms <= 0 {
		return "now"
	}
	delta := time.Until(time.UnixMilli(ms))
	if delta <= 0 {
		return "now"
	}
	if delta < time.Minute {
		return fmt.Sprintf("in %s", delta.Round(time.Second))
	}
	if delta < 48*time.Hour {
		return fmt.Sprintf("in %s", delta.Round(time.Minute))
	}
	return stamp(ms)
}
