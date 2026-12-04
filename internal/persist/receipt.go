package persist

import (
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Receipt is a read receipt of one user, keyed so a newer receipt replaces the older one within
// the scope it speaks for.
//
// The scope has four parts. ThreadID is the newest of them and the one that changed what a
// receipt means: "Each user_id, receipt_type, and categorisation (unthreaded, or thread_id)
// tuple must be associated with only a single event_id". An empty ThreadID is the unthreaded
// receipt, which speaks for the room as a whole; "main" is the threaded receipt for the main
// timeline; anything else is the event id of a thread root. The three are different statements
// about the same room and have to be able to sit side by side - a client that marks a thread as
// read has not said a word about the room.
type Receipt struct {
	RoomID      string `json:"room_id" gorm:"uniqueIndex:uq_receipt_scope;size:255"`
	UserID      string `json:"user_id" gorm:"uniqueIndex:uq_receipt_scope;size:255"`
	ReceiptType string `json:"receipt_type" gorm:"uniqueIndex:uq_receipt_scope;size:32"`
	ThreadID    string `json:"thread_id" gorm:"uniqueIndex:uq_receipt_scope;size:255"`
	EventID     string `json:"event_id" gorm:"index;size:255"`
	StreamPos   uint64 `json:"stream_pos" gorm:"index"`
	SentTS      int64  `json:"ts"`
	Data        string `json:"-" gorm:"type:text"`

	gorm.Model
}

// ReceiptRepo is the contract for read receipt storage access.
type ReceiptRepo interface {
	Set(receipt *Receipt) error
	ListForRoom(roomID string, since uint64) ([]*Receipt, error)
	// ForRoom lists every stored receipt of a room, regardless of when it
	// changed, which is what the receipt listing endpoint reports.
	ForRoom(roomID string) ([]*Receipt, error)
	ListForUser(userID string, since uint64) ([]*Receipt, error)
	// ListForRooms lists the receipts of several rooms that changed after a position,
	// which is what a sync delivers: a client is told about everybody who read
	// something in a room it is in, not only about itself.
	ListForRooms(roomIDs []string, since uint64) ([]*Receipt, error)
	// LatestForUser is the receipt a user last posted for a room, a type and a
	// thread; an empty threadID asks for the unthreaded one, which is the receipt that
	// speaks for the room as a whole.
	LatestForUser(userID, roomID, receiptType, threadID string) (*Receipt, error)
	// ForUserRoom lists every receipt one user holds in one room, across types and threads:
	// the receipts of a reader, which is what tells a server how far they read in each
	// conversation of the room.
	ForUserRoom(userID, roomID string) ([]*Receipt, error)
}

// ReceiptRepoImpl is the GORM backed ReceiptRepo.
type ReceiptRepoImpl struct {
	db *gorm.DB
}

// Set implements [ReceiptRepo]. A user keeps one receipt per room, type and thread, so a newer
// receipt replaces the stored one of the same scope and leaves the receipts of the other scopes
// where they are.
func (r *ReceiptRepoImpl) Set(receipt *Receipt) error {
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "room_id"}, {Name: "user_id"}, {Name: "receipt_type"}, {Name: "thread_id"},
		},
		DoUpdates: clause.AssignmentColumns([]string{
			"event_id", "stream_pos", "sent_ts", "data", "updated_at",
		}),
	}).Create(receipt).Error
}

// ListForRoom implements [ReceiptRepo].
func (r *ReceiptRepoImpl) ListForRoom(roomID string, since uint64) ([]*Receipt, error) {
	var rows []*Receipt
	err := r.db.Where("room_id = ? AND stream_pos > ?", roomID, since).
		Order("stream_pos asc").Find(&rows).Error
	return rows, err
}

// ForRoom implements [ReceiptRepo].
func (r *ReceiptRepoImpl) ForRoom(roomID string) ([]*Receipt, error) {
	var rows []*Receipt
	err := r.db.Where("room_id = ?", roomID).Order("stream_pos asc").Find(&rows).Error
	return rows, err
}

// ListForUser implements [ReceiptRepo].
func (r *ReceiptRepoImpl) ListForUser(userID string, since uint64) ([]*Receipt, error) {
	var rows []*Receipt
	err := r.db.Where("user_id = ? AND stream_pos > ?", userID, since).
		Order("stream_pos asc").Find(&rows).Error
	return rows, err
}

// ListForRooms implements [ReceiptRepo].
func (r *ReceiptRepoImpl) ListForRooms(roomIDs []string, since uint64) ([]*Receipt, error) {
	if len(roomIDs) == 0 {
		return nil, nil
	}
	var rows []*Receipt
	err := r.db.Where("room_id IN ? AND stream_pos > ?", roomIDs, since).
		Order("stream_pos asc").Find(&rows).Error
	return rows, err
}

// ForUserRoom implements [ReceiptRepo].
func (r *ReceiptRepoImpl) ForUserRoom(userID, roomID string) ([]*Receipt, error) {
	var rows []*Receipt
	err := r.db.Where("room_id = ? AND user_id = ?", roomID, userID).
		Order("stream_pos asc").Find(&rows).Error
	return rows, err
}

// LatestForUser implements [ReceiptRepo].
func (r *ReceiptRepoImpl) LatestForUser(userID, roomID, receiptType, threadID string) (*Receipt, error) {
	var row Receipt
	err := r.db.Where("room_id = ? AND user_id = ? AND receipt_type = ? AND thread_id = ?",
		roomID, userID, receiptType, threadID).First(&row).Error
	return &row, err
}

// RepairReceiptScope restores the unique index of the receipts table when it was built without a
// thread, and gives a receipt that has no thread column at all one.
//
// AutoMigrate adds a missing index and never rewrites one that exists, so a database whose
// receipts were first scoped by (room, user, type) keeps that scope after the model asks for a
// fourth column - and with the old index in place a threaded receipt would overwrite the
// unthreaded receipt of the same user, which is the failure the fourth column exists to prevent.
// The rows themselves need nothing but a value: the old scope was narrower, so no two rows can
// have shared a room, a user, a type and a thread, and recreating the index is what AutoMigrate
// would have done to a fresh database. It follows the same reasoning as [RepairPusherScope].
func RepairReceiptScope(gdb *gorm.DB) error {
	var definition string
	if err := gdb.Raw(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`,
		"uq_receipt_scope").Scan(&definition).Error; err != nil {
		return err
	}
	// A receipt written before the column existed has no thread, which is not the same thing to
	// SQLite as a receipt whose thread is the empty string: NULL is distinct from every other NULL,
	// so a unique index over it would let one user hold any number of unthreaded receipts - and
	// the query for "the unthreaded receipt" would find none of them, because nothing equals the
	// empty string. They mean the receipt that speaks for the room, so they are told so.
	if err := gdb.Exec(`UPDATE receipts SET thread_id = '' WHERE thread_id IS NULL`).Error; err != nil {
		return err
	}
	if definition == "" || strings.Contains(definition, "thread_id") {
		return nil
	}
	if err := gdb.Exec(`DROP INDEX IF EXISTS "uq_receipt_scope"`).Error; err != nil {
		return err
	}
	return gdb.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS "uq_receipt_scope" ON "receipts" ` +
		`("room_id", "user_id", "receipt_type", "thread_id")`).Error
}

// NewReceiptRepo returns the ReceiptRepo implementation for db.
func NewReceiptRepo(db *gorm.DB) ReceiptRepo {
	return &ReceiptRepoImpl{db: db}
}

// ReadMarker records the fully read marker and the read receipt of a user in a
// room, as set by /read_markers.
type ReadMarker struct {
	UserID             string `json:"user_id" gorm:"uniqueIndex:uq_readmarker_scope;size:255"`
	RoomID             string `json:"room_id" gorm:"uniqueIndex:uq_readmarker_scope;size:255"`
	FullyReadEventID   string `json:"fully_read" gorm:"size:255"`
	ReadReceiptEventID string `json:"read_receipt" gorm:"size:255"`

	gorm.Model
}

// ReadMarkerRepo is the contract for read marker storage access.
type ReadMarkerRepo interface {
	Set(marker *ReadMarker) error
	Get(userID, roomID string) (*ReadMarker, error)
}

// ReadMarkerRepoImpl is the GORM backed ReadMarkerRepo.
type ReadMarkerRepoImpl struct {
	db *gorm.DB
}

// Set implements [ReadMarkerRepo]. The (user, room) pair identifies the marker,
// so writing it twice updates the row instead of adding one.
func (r *ReadMarkerRepoImpl) Set(marker *ReadMarker) error {
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "room_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"fully_read_event_id", "read_receipt_event_id", "updated_at",
		}),
	}).Create(marker).Error
}

// Get implements [ReadMarkerRepo].
func (r *ReadMarkerRepoImpl) Get(userID, roomID string) (*ReadMarker, error) {
	var marker ReadMarker
	err := r.db.Where("user_id = ? AND room_id = ?", userID, roomID).First(&marker).Error
	return &marker, err
}

// NewReadMarkerRepo returns the ReadMarkerRepo implementation for db.
func NewReadMarkerRepo(db *gorm.DB) ReadMarkerRepo {
	return &ReadMarkerRepoImpl{db: db}
}
