package unit

import (
	"path/filepath"
	"testing"

	sqlite "github.com/ncruces/go-sqlite3/gormlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/enimatek-nl/lattice/internal/persist"
)

// legacyReceipt is a receipt row as it was written before a receipt had a thread in its unique
// scope: the index named the room, the reader and the receipt type, and nothing else. The table
// name is the one the real model uses, because this is the same table with an older index over it.
type legacyReceipt struct {
	RoomID      string `gorm:"uniqueIndex:uq_receipt_scope;size:255"`
	UserID      string `gorm:"uniqueIndex:uq_receipt_scope;size:255"`
	ReceiptType string `gorm:"uniqueIndex:uq_receipt_scope;size:32"`
	EventID     string `gorm:"index;size:255"`
	StreamPos   uint64 `gorm:"index"`
	SentTS      int64  `json:"ts"`
	Data        string `gorm:"type:text"`

	gorm.Model
}

// TableName puts the legacy row on the table the current model uses.
func (legacyReceipt) TableName() string { return "receipts" }

// TestReceiptScopeOfAnOldDatabaseRepairs is about a database that already exists. AutoMigrate adds
// a missing column and its index but never rewrites an index that exists, so a receipts table
// written before the thread joined the scope keeps the narrower one - and under the narrow scope a
// threaded receipt overwrites the unthreaded receipt of the same user, which is the statement the
// fourth column exists to keep. This writes such a database and opens it as the server finds it.
func TestReceiptScopeOfAnOldDatabaseRepairs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lattice.db")
	gdb, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open the legacy database: %v", err)
	}
	if err := gdb.AutoMigrate(&legacyReceipt{}); err != nil {
		t.Fatalf("write the legacy receipts table: %v", err)
	}
	const (
		roomID   = "!room:test.server"
		userID   = "@alice:test.server"
		eventID  = "$event:test.server"
		threadID = "$thread:test.server"
	)
	seed := &legacyReceipt{RoomID: roomID, UserID: userID, ReceiptType: "m.read",
		EventID: eventID, StreamPos: 7, SentTS: 1700000000000}
	if err := gdb.Create(seed).Error; err != nil {
		t.Fatalf("seed a receipt of the old shape: %v", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatalf("handle of the legacy database: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close the legacy database: %v", err)
	}

	db, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("open the database for the current server: %v", err)
	}
	// The receipt of a thread, posted by the same user for the same event as her unthreaded
	// receipt. Under the old index this is an update of the row she already had.
	if err := db.ReceiptRepo.Set(&persist.Receipt{RoomID: roomID, UserID: userID,
		ReceiptType: "m.read", ThreadID: threadID, EventID: eventID, StreamPos: 9,
		SentTS: 1700000009000}); err != nil {
		t.Fatalf("record a threaded receipt in an old database: %v", err)
	}

	unthreaded, err := db.ReceiptRepo.LatestForUser(userID, roomID, "m.read", "")
	if err != nil {
		t.Fatalf("read the unthreaded receipt back: %v", err)
	}
	if unthreaded.SentTS != 1700000000000 {
		t.Errorf("the receipt posted before the thread joined the scope is gone: %+v", unthreaded)
	}
	threaded, err := db.ReceiptRepo.LatestForUser(userID, roomID, "m.read", threadID)
	if err != nil {
		t.Fatalf("read the threaded receipt back: %v", err)
	}
	if threaded.EventID != eventID {
		t.Errorf("the threaded receipt reads %s, want %s", threaded.EventID, eventID)
	}
	rows, err := db.ReceiptRepo.ForRoom(roomID)
	if err != nil {
		t.Fatalf("list the receipts of the room: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("the old scope is still in force: the room holds %d receipts, want the unthreaded"+
			" one and the one of the thread", len(rows))
	}
}
