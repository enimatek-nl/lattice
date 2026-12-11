package persist

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RoomMembership denormalises the current m.room.member state so membership
// queries (joined rooms, member lists, mutual rooms) stay cheap.
type RoomMembership struct {
	RoomID     string `json:"room_id" gorm:"uniqueIndex:uq_membership_room_user;size:255"`
	UserID     string `json:"user_id" gorm:"uniqueIndex:uq_membership_room_user;size:255"`
	Membership string `json:"membership" gorm:"index;size:16"`
	EventID    string `json:"event_id" gorm:"size:255"`
	SentTS     int64  `json:"sent_ts"`
	// WasJoined says that this user has been joined in the room at some point, which outlives
	// the membership that said so. It is kept because a ban is reported to the person it
	// landed on and ignored for a person it never touched: the current membership says "ban"
	// either way, and the difference is in the room's past.
	WasJoined bool `json:"was_joined"`

	gorm.Model
}

// MembershipRepo is the contract for room membership storage access.
type MembershipRepo interface {
	Set(membership *RoomMembership) error
	Get(roomID, userID string) (*RoomMembership, error)
	// RoomsFor lists the rooms of a user whose membership is one of the given
	// values (all values when the list is empty).
	RoomsFor(userID string, memberships ...string) ([]string, error)
	// RowsFor returns the same rooms as RoomsFor, with the rows rather than the ids:
	// a caller that has to ask each room how the user came to be out of it does not want
	// a query per room.
	RowsFor(userID string, memberships ...string) ([]*RoomMembership, error)
	// Members lists the members of a room whose membership is one of the given
	// values.
	Members(roomID string, memberships ...string) ([]*RoomMembership, error)
	Count(roomID string, memberships ...string) (int64, error)
	// MutualRooms lists rooms that both users have joined.
	MutualRooms(userID, otherUserID string) ([]string, error)
	// CoResidents lists the accounts that have joined a room this user has also joined, the
	// user themselves excluded. It is the audience of presence: a person's availability is told
	// to the people who share a room with them, to nobody else - which is also why a server with
	// no rooms answers presence questions about strangers with "nobody is being described here".
	CoResidents(userID string) ([]string, error)
	Forget(roomID, userID string) error
	// DirectoryPeers lists the people a user may look up in the user directory, each with one room
	// the directory is allowed to name as the way to reach them: the members of a public room are
	// findable by anybody, the members of a private room only by the people in it. A person standing
	// in several rooms appears once per room.
	DirectoryPeers(searcher string, limit int) ([]DirectoryPeer, error)
}

// MembershipRepoImpl is the GORM backed MembershipRepo.
type MembershipRepoImpl struct {
	db *gorm.DB
}

// Set implements [MembershipRepo].
func (r *MembershipRepoImpl) Set(membership *RoomMembership) error {
	if membership.Membership != "join" && !membership.WasJoined {
		// The room keeps the history this row overwrites: a user thrown out of a room they
		// were in must be told about it, and a user banned before ever entering must not.
		var previous RoomMembership
		if err := r.db.Where("room_id = ? AND user_id = ?", membership.RoomID, membership.UserID).
			First(&previous).Error; err == nil {
			membership.WasJoined = previous.WasJoined || previous.Membership == "join"
		}
	} else if membership.Membership == "join" {
		membership.WasJoined = true
	}
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "room_id"}, {Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"membership", "event_id", "sent_ts", "was_joined", "updated_at",
		}),
	}).Create(membership).Error
}

// Get implements [MembershipRepo].
func (r *MembershipRepoImpl) Get(roomID, userID string) (*RoomMembership, error) {
	var row RoomMembership
	err := r.db.Where("room_id = ? AND user_id = ?", roomID, userID).First(&row).Error
	return &row, err
}

// RoomsFor implements [MembershipRepo].
func (r *MembershipRepoImpl) RoomsFor(userID string, memberships ...string) ([]string, error) {
	var ids []string
	q := r.db.Model(&RoomMembership{}).Where("user_id = ?", userID)
	if len(memberships) > 0 {
		q = q.Where("membership IN ?", memberships)
	}
	err := q.Order("id asc").Pluck("room_id", &ids).Error
	return ids, err
}

// RowsFor implements [MembershipRepo].
func (r *MembershipRepoImpl) RowsFor(userID string, memberships ...string) ([]*RoomMembership, error) {
	var rows []*RoomMembership
	query := r.db.Where("user_id = ?", userID)
	if len(memberships) > 0 {
		query = query.Where("membership IN ?", memberships)
	}
	err := query.Find(&rows).Error
	return rows, err
}

// Members implements [MembershipRepo].
func (r *MembershipRepoImpl) Members(roomID string, memberships ...string) ([]*RoomMembership, error) {
	var rows []*RoomMembership
	q := r.db.Where("room_id = ?", roomID)
	if len(memberships) > 0 {
		q = q.Where("membership IN ?", memberships)
	}
	err := q.Order("id asc").Find(&rows).Error
	return rows, err
}

// Count implements [MembershipRepo].
func (r *MembershipRepoImpl) Count(roomID string, memberships ...string) (int64, error) {
	var n int64
	q := r.db.Model(&RoomMembership{}).Where("room_id = ?", roomID)
	if len(memberships) > 0 {
		q = q.Where("membership IN ?", memberships)
	}
	err := q.Count(&n).Error
	return n, err
}

// MutualRooms implements [MembershipRepo].
func (r *MembershipRepoImpl) MutualRooms(userID, otherUserID string) ([]string, error) {
	sub := r.db.Model(&RoomMembership{}).Select("room_id").
		Where("user_id = ? AND membership = ?", otherUserID, "join")
	var ids []string
	err := r.db.Model(&RoomMembership{}).
		Where("user_id = ? AND membership = ? AND room_id IN (?)", userID, "join", sub).
		Order("id asc").Pluck("room_id", &ids).Error
	return ids, err
}

// CoResidents implements [MembershipRepo]. One statement rather than a query per room: a sync
// asks this on every round trip, and a user in forty rooms would otherwise cost forty reads.
func (r *MembershipRepoImpl) CoResidents(userID string) ([]string, error) {
	sub := r.db.Model(&RoomMembership{}).Select("room_id").
		Where("user_id = ? AND membership = ?", userID, "join")
	var ids []string
	err := r.db.Model(&RoomMembership{}).
		Where("membership = ? AND room_id IN (?) AND user_id <> ?", "join", sub, userID).
		Distinct().Order("user_id asc").Pluck("user_id", &ids).Error
	return ids, err
}

// Forget implements [MembershipRepo]. The row is removed for real: a soft
// delete would keep holding the unique (room, user) index, so a later re-join
// would be swallowed by the conflict update and stay invisible.
func (r *MembershipRepoImpl) Forget(roomID, userID string) error {
	return r.db.Unscoped().Where("room_id = ? AND user_id = ?", roomID, userID).
		Unscoped().Delete(&RoomMembership{}).
		Error
}

// DirectoryPeer is one line of what the user directory is built from: a person, and a room of
// theirs this server is willing to name to the person asking.
type DirectoryPeer struct {
	RoomID string `gorm:"column:room_id"`
	UserID string `gorm:"column:user_id"`
}

// DirectoryPeers implements [MembershipRepo].
//
// The rows are pairs rather than distinct users because the answer has to name rooms, so a limit on
// rows is not a limit on people: someone standing in many rooms occupies many rows. The caller caps
// the rows, groups them back per person, and stops at its own limit of people.
func (r *MembershipRepoImpl) DirectoryPeers(searcher string, limit int) ([]DirectoryPeer, error) {
	public := r.db.Model(&RoomVisibility{}).Select("room_id").Where("visibility = ?", "public")
	shared := r.db.Model(&RoomMembership{}).Select("room_id").
		Where("user_id = ? AND membership = ?", searcher, "join")
	q := r.db.Model(&RoomMembership{}).Select("user_id, room_id").
		Where("membership = ?", "join").
		Where("room_id IN (?) OR room_id IN (?)", public, shared)
	if searcher != "" {
		q = q.Where("user_id <> ?", searcher)
	}
	var rows []DirectoryPeer
	err := q.Order("user_id asc, room_id asc").Limit(limit).Scan(&rows).Error
	return rows, err
}

// NewMembershipRepo returns the MembershipRepo implementation for db.
func NewMembershipRepo(db *gorm.DB) MembershipRepo {
	return &MembershipRepoImpl{db: db}
}
