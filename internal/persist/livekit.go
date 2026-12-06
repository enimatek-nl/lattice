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

// LiveKitSeat records that this server signed a LiveKit join token for one participant of one
// LiveKit room: the one fact that says whether a seat on the SFU is ours to judge.
//
// It exists because the reconcile pass has to answer "who may still sit in this room" from the
// room's Matrix state, and a seat can be named by a claim this server cannot read at all. LiveKit
// itself is not a Matrix room, and nothing stops another service handing out a token for the same
// SFU room - the standalone LiveKit JWT service next to a Synapse does exactly that, and an
// operator's deployment can hold both kinds of participant at once, as one measured on 2026-12-06
// did: an identity that no claim in the room could derive, kicked on the next pass, and a call that
// went black a minute after it started.
//
// That is not a seat this server granted, and a token this server did not sign is not its to revoke.
// The row is therefore the line between "their claim ended, and I may take the seat" and "I never
// seated them, and the server that did is the one that has to take them out".
type LiveKitSeat struct {
	// RoomName is the LiveKit room, and Identity the participant identity that token carried.
	// Unique together: issuing a second token into one room for the same identity is a renewal,
	// not a second seat.
	RoomName string `json:"room_name" gorm:"index:idx_livekit_seat,priority:1;size:255"`
	Identity string `json:"identity" gorm:"index:idx_livekit_seat,priority:2;size:255"`
	// UserID is who the token was signed for - a local user, or the peer's user the request was
	// relayed for. Kept because "who sits here" is the question an operator asks first.
	UserID string `json:"user_id" gorm:"size:255"`
	// IssuedTS never moves; SeenTS is the last renewal, which is what bounds the table to the
	// calls in progress.
	IssuedTS int64 `json:"issued_ts"`
	SeenTS   int64 `json:"seen_ts" gorm:"index"`

	gorm.Model
}

// LiveKitSeatRepo is the list of seats this server granted on the SFU.
type LiveKitSeatRepo interface {
	// Touch records a token issued into a room for an identity, renewing the row when the same
	// participant is handed a fresh token. Idempotent by design: two clients, two reconnects and
	// one refresh must not fail a call.
	Touch(seat *LiveKitSeat) error
	// Identities lists the identities this server signed into one LiveKit room.
	Identities(roomName string) ([]string, error)
	// ForgetSeat drops the seats nobody renewed since the given time, and reports how many went.
	ForgetSeat(sinceMS int64) (int64, error)
	// ForgetRoom drops every seat of one LiveKit room, when the room itself is forgotten.
	ForgetRoom(roomName string) (int64, error)
}

// LiveKitSeatRepoImpl is the GORM backed [LiveKitSeatRepo].
type LiveKitSeatRepoImpl struct{ db *gorm.DB }

// NewLiveKitSeatRepo returns the seat ledger for a database.
func NewLiveKitSeatRepo(gdb *gorm.DB) LiveKitSeatRepo { return &LiveKitSeatRepoImpl{db: gdb} }

// Touch implements [LiveKitSeatRepo].
func (r *LiveKitSeatRepoImpl) Touch(seat *LiveKitSeat) error {
	var existing LiveKitSeat
	err := r.db.Where("room_name = ? AND identity = ?", seat.RoomName, seat.Identity).First(&existing).Error
	if err == nil {
		return r.db.Model(&LiveKitSeat{}).Where("id = ?", existing.ID).Updates(map[string]any{
			"seen_ts": seat.SeenTS,
			"user_id": seat.UserID,
		}).Error
	}
	if !IsNotFound(err) {
		return err
	}
	return r.db.Create(seat).Error
}

// Identities implements [LiveKitSeatRepo].
func (r *LiveKitSeatRepoImpl) Identities(roomName string) ([]string, error) {
	var seats []LiveKitSeat
	if err := r.db.Where("room_name = ?", roomName).Find(&seats).Error; err != nil {
		return nil, err
	}
	identities := make([]string, 0, len(seats))
	for _, seat := range seats {
		identities = append(identities, seat.Identity)
	}
	return identities, nil
}

// ForgetSeat implements [LiveKitSeatRepo].
func (r *LiveKitSeatRepoImpl) ForgetSeat(sinceMS int64) (int64, error) {
	result := r.db.Where("seen_ts < ?", sinceMS).Delete(&LiveKitSeat{})
	return result.RowsAffected, result.Error
}

// ForgetRoom implements [LiveKitSeatRepo].
func (r *LiveKitSeatRepoImpl) ForgetRoom(roomName string) (int64, error) {
	result := r.db.Where("room_name = ?", roomName).Delete(&LiveKitSeat{})
	return result.RowsAffected, result.Error
}
