package persist

import (
	"gorm.io/gorm"
)

// LiveKitRoom records a LiveKit room this server created on the SFU for one MatrixRTC slot.
//
// The SFU has no idea what a Matrix room is: it holds a name we derived by hashing one. When
// a webhook arrives naming that LiveKit room, or when the reconcile loop has to decide who
// may still be connected, the answer is in this row - which Matrix room and which slot that
// name came from. Without it a participant's presence on the SFU cannot be checked against
// anything, and the whole enforcement story degenerates into trusting the SFU's word.
//
// It is also the work list for reconciliation: `SeenTS` is the last time a token was issued
// into this room, so "rooms that might still hold somebody" is a query rather than a walk
// over every call this server has ever made.
type LiveKitRoom struct {
	// Name is the LiveKit room name, the pseudonymised hash of (room id, slot id). It is
	// unique because two slots mapping to one LiveKit room is the failure MSC4195 forbids.
	Name string `json:"name" gorm:"uniqueIndex;size:255"`
	// RoomID and SlotID are what the name stands for.
	RoomID string `json:"room_id" gorm:"index;size:255"`
	SlotID string `json:"slot_id" gorm:"size:255"`
	// CreatedTS and SeenTS are milliseconds. SeenTS moves on every token issued into the
	// room, which is what makes a room that nobody has asked about in an hour a candidate for
	// cleanup rather than a permanent row.
	CreatedTS int64 `json:"created_ts"`
	SeenTS    int64 `json:"seen_ts" gorm:"index"`

	gorm.Model
}

// LiveKitRoomRepo is the ledger of SFU rooms this server made.
type LiveKitRoomRepo interface {
	// Touch records that a token was just issued into a room, creating the row the first
	// time. It is idempotent by design: two users starting one call both find no row, and
	// whichever writes second must not fail the run.
	Touch(room *LiveKitRoom) error
	// Get returns the row naming a LiveKit room, or a not-found error.
	Get(name string) (*LiveKitRoom, error)
	// Active lists the rooms somebody has asked about since the given time, oldest first,
	// capped: the reconcile loop's work list.
	Active(sinceMS int64, limit int) ([]*LiveKitRoom, error)
	// Drop forgets one LiveKit room by name, and reports whether there was a row.
	Drop(name string) (bool, error)
	// Forget removes the rooms nobody has asked about since the given time, and reports how
	// many went. An SFU room is closed by the SFU once it empties; the row's only purpose
	// after that is to keep a stale name from being matched against a future room, so the
	// pass that deletes it is what keeps this table the size of the calls in progress.
	Forget(sinceMS int64) (int64, error)
}

// LiveKitRoomRepoImpl is the GORM backed [LiveKitRoomRepo].
type LiveKitRoomRepoImpl struct{ db *gorm.DB }

// Touch implements [LiveKitRoomRepo].
func (r *LiveKitRoomRepoImpl) Touch(room *LiveKitRoom) error {
	var existing LiveKitRoom
	err := r.db.Where("name = ?", room.Name).First(&existing).Error
	if err == nil {
		return r.db.Model(&LiveKitRoom{}).Where("id = ?", existing.ID).
			Update("seen_ts", room.SeenTS).Error
	}
	if !IsNotFound(err) {
		return err
	}
	return r.db.Create(&LiveKitRoom{
		Name:      room.Name,
		RoomID:    room.RoomID,
		SlotID:    room.SlotID,
		CreatedTS: room.CreatedTS,
		SeenTS:    room.SeenTS,
	}).Error
}

// Get implements [LiveKitRoomRepo].
func (r *LiveKitRoomRepoImpl) Get(name string) (*LiveKitRoom, error) {
	var room LiveKitRoom
	if err := r.db.Where("name = ?", name).First(&room).Error; err != nil {
		return nil, err
	}
	return &room, nil
}

// Active implements [LiveKitRoomRepo].
func (r *LiveKitRoomRepoImpl) Active(sinceMS int64, limit int) ([]*LiveKitRoom, error) {
	query := r.db.Where("seen_ts >= ?", sinceMS).Order("seen_ts asc")
	if limit > 0 {
		query = query.Limit(limit)
	}
	var rooms []*LiveKitRoom
	err := query.Find(&rooms).Error
	return rooms, err
}

// Forget implements [LiveKitRoomRepo].
func (r *LiveKitRoomRepoImpl) Forget(sinceMS int64) (int64, error) {
	result := r.db.Where("seen_ts < ?", sinceMS).Delete(&LiveKitRoom{})
	return result.RowsAffected, result.Error
}

// Drop forgets one LiveKit room by name and reports whether there was a row. It is for a row
// that names a slot this server no longer honours: the SFU closes the room itself once it
// empties, and keeping the row would only keep a stale name being matched against live
// participants.
func (r *LiveKitRoomRepoImpl) Drop(name string) (bool, error) {
	result := r.db.Where("name = ?", name).Delete(&LiveKitRoom{})
	return result.RowsAffected > 0, result.Error
}

// NewLiveKitRoomRepo returns the [LiveKitRoomRepo] implementation for db.
func NewLiveKitRoomRepo(db *gorm.DB) LiveKitRoomRepo { return &LiveKitRoomRepoImpl{db: db} }
