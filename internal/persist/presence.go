package persist

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Presence is the last known presence state of a user.
type Presence struct {
	UserID          string `json:"user_id" gorm:"uniqueIndex;size:255"`
	Presence        string `json:"presence" gorm:"size:16"`
	StatusMsg       string `json:"status_msg" gorm:"size:255"`
	LastActiveAgo   int64  `json:"last_active_ago"`
	CurrentlyActive bool   `json:"currently_active"`
	SentTS          int64  `json:"-"`
	// LastActiveMS is when this server last saw the account make an authenticated request. It
	// is what presence is built from: Synapse derives the same thing from request activity, and
	// a server that only reports what a client PUT says shows everybody offline, because a
	// client that never touches the availability button never sends one.
	LastActiveMS int64 `json:"last_active_ms"`

	gorm.Model
}

// PresenceRepo is the contract for presence storage access.
type PresenceRepo interface {
	Set(presence *Presence) error
	Get(userID string) (*Presence, error)
	// Touch records that the account was seen at nowMS, leaving the state the account itself
	// chose alone. Called at most once per granularity interval per account, so an idle server
	// writes nothing and a busy one writes seconds' worth rather than requests' worth.
	Touch(userID string, nowMS int64) error
}

// PresenceRepoImpl is the GORM backed PresenceRepo.
type PresenceRepoImpl struct {
	db *gorm.DB
}

// Set implements [PresenceRepo]. A record for the user is replaced outright, so
// presence updates never accumulate.
func (r *PresenceRepoImpl) Set(presence *Presence) error {
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"presence", "status_msg", "last_active_ago", "currently_active", "sent_ts", "updated_at",
		}),
	}).Create(presence).Error
}

// Get implements [PresenceRepo].
func (r *PresenceRepoImpl) Get(userID string) (*Presence, error) {
	var presence Presence
	err := r.db.Where("user_id = ?", userID).First(&presence).Error
	return &presence, err
}

// NewPresenceRepo returns the PresenceRepo implementation for db.
func NewPresenceRepo(db *gorm.DB) PresenceRepo {
	return &PresenceRepoImpl{db: db}
}

// Touch implements [PresenceRepo]. An upsert on the user's own row: the activity is the only
// field it writes, so an availability a person set by hand survives every request they make.
func (r *PresenceRepoImpl) Touch(userID string, nowMS int64) error {
	return r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"last_active_ms"}),
	}).Create(&Presence{UserID: userID, LastActiveMS: nowMS}).Error
}
