package compat

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
)

// The housekeeping loop already forgets to-device messages after a day, one-time keys after
// thirty, media reservations when their own advertised window closes. The federation outbox
// was the one growing table with a prune method written for it and no call site, which is how
// a server ends up at 1 541 items for a peer that stopped answering six days ago - retried 968
// times, next attempt in five minutes, forever.

func TestMaintenanceLetsQueueTrafficThatWillNotArriveGo(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lattice.db")
	server := NewServerWithDatabase(t, dbPath, api.Config{})
	if got := server.svc.OutboxHorizon(); got != service.OutboxAge {
		t.Fatalf("a plain server keeps queued traffic for %s, want the promised %s", got, service.OutboxAge)
	}

	now := time.Now().UnixMilli()
	day := 24 * int64(time.Hour/time.Millisecond)
	if _, err := server.db.OutboxRepo.Append(
		&persist.OutboxItem{Destination: "gone.example", Kind: "pdu", EdgeID: "pdu:gone.example:$old",
			RoomID: "!r:gone.example", EventID: "$old:gone.example", Payload: `{}`, CreatedTS: now - 2*day},
		&persist.OutboxItem{Destination: "gone.example", Kind: "edu", EdgeID: "edu:gone.example:1",
			Payload: `{"edu_type":"m.presence","content":{}}`, CreatedTS: now - 3*day},
		&persist.OutboxItem{Destination: "slow.example", Kind: "pdu", EdgeID: "pdu:slow.example:$new",
			RoomID: "!r:slow.example", EventID: "$new:slow.example", Payload: `{}`, CreatedTS: now - 2*int64(time.Hour/time.Millisecond)},
	); err != nil {
		t.Fatalf("queueing: %v", err)
	}
	for _, txn := range []*persist.OutboundTxn{
		{Destination: "gone.example", TxnID: "l-gone", Payload: `{"pdus":[]}`, Items: "1,2",
			Tries: 968, NextTry: now + 60_000, LastErr: "dial tcp: no route to host"},
		{Destination: "slow.example", TxnID: "l-slow", Payload: `{"pdus":[]}`, Items: "3",
			Tries: 4, NextTry: now + 60_000, LastErr: "tls handshake timeout"},
	} {
		if err := server.db.OutboxRepo.Pack(txn); err != nil {
			t.Fatalf("recording the outstanding transaction for %s: %v", txn.Destination, err)
		}
	}

	report, err := server.svc.RunMaintenance(context.Background())
	if err != nil {
		t.Fatalf("running the housekeeping: %v", err)
	}
	if report.OutboxPruned != 2 {
		t.Errorf("the housekeeping let %d queued item(s) go, want the two older than %s", report.OutboxPruned, service.OutboxAge)
	}
	if got := queueCount(t, server, "gone.example"); got != 0 {
		t.Errorf("gone.example still waits with %d item(s)", got)
	}
	if got := queueCount(t, server, "slow.example"); got != 1 {
		t.Errorf("slow.example keeps %d item(s), want the one still inside the horizon", got)
	}
	if _, err := server.db.OutboxRepo.Outstanding("gone.example"); err == nil {
		t.Errorf("gone.example keeps a transaction in flight: its stored payload goes out again, " +
			"which puts back on the wire exactly what the horizon decided to drop")
	}
	if _, err := server.db.OutboxRepo.Outstanding("slow.example"); err != nil {
		t.Errorf("slow.example lost the transaction that was still carrying its work: %v", err)
	}
}

// The horizon is a decision, so it is a flag: 0 means keep everything until it is delivered.
func TestAFederationOutboxAgeOfZeroKeepsEveryItem(t *testing.T) {
	server := NewServerWithDatabase(t, filepath.Join(t.TempDir(), "lattice.db"), api.Config{},
		service.WithFederationOutboxAge(0))
	if got := server.svc.OutboxHorizon(); got != 0 {
		t.Fatalf("the option did not reach the service: horizon %s", got)
	}
	if _, err := server.db.OutboxRepo.Append(&persist.OutboxItem{
		Destination: "gone.example", Kind: "pdu", EdgeID: "pdu:gone.example:$ancient",
		RoomID: "!r:gone.example", EventID: "$ancient:gone.example", Payload: `{}`,
		CreatedTS: time.Now().UnixMilli() - 400*24*int64(time.Hour/time.Millisecond),
	}); err != nil {
		t.Fatalf("queueing: %v", err)
	}
	report, err := server.svc.RunMaintenance(context.Background())
	if err != nil {
		t.Fatalf("running the housekeeping: %v", err)
	}
	if report.OutboxPruned != 0 || queueCount(t, server, "gone.example") != 1 {
		t.Errorf("a horizon of zero let %d item(s) go; that setting means deliver or keep, never drop",
			report.OutboxPruned)
	}
}

func queueCount(t *testing.T, server *Server, destination string) int {
	t.Helper()
	rows, err := server.db.OutboxRepo.States(destination, 10)
	if err != nil {
		t.Fatalf("reading the queue of %s: %v", destination, err)
	}
	if len(rows) == 0 {
		return 0
	}
	return rows[0].Items
}
