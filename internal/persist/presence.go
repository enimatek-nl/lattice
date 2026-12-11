package persist

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Presence is what this server knows about one account being there.
//
// Two things are kept apart on purpose, because conflating them is what made everybody look
// offline:
//
//   - [Presence.Declared] is what the account itself said, through `PUT /presence/{user}/status`
//     or through `set_presence` on a sync. It is a statement with a timestamp ([Presence.SentTS])
//     and it can only ever lower the answer, never raise it.
//   - [Presence.LastActiveMS] is what this server measured: the last authenticated request it saw
//     from the account. Synapse derives presence the same way, because a client that never touches
//     an availability button never sends a statement, and a server that reports only statements
//     shows a room full of offline people.
//
// The answer a client gets is derived from both at the moment of reading (see
// service.presenceAt), so nothing here needs rewriting when time passes. What does need a record
// is the one thing time cannot be derived from: that the answer *changed*, and when. That is what
// [Presence.ChangedPos] and [Presence.ChangedMS] are for - a sync reports an account to the people
// who share a room with it exactly when the answer at their position differs from the answer now,
// and it reports it once.
type Presence struct {
	UserID string `json:"user_id" gorm:"uniqueIndex;size:255"`
	// Declared is the state the account itself last asked for: "online", "unavailable",
	// "offline", or empty when it never said anything. The column keeps the name the endpoint
	// uses, so the rows of a server that predates this field keep their statement - only its
	// meaning gets sharper: it is a claim with a timestamp, not the answer.
	Declared  string `json:"presence" gorm:"column:presence;size:16"`
	StatusMsg string `json:"status_msg" gorm:"size:255"`
	// LastActiveAgo is kept for the shape of the stored row; the answer never reads it, because
	// an age is a difference and a difference has to be taken at the moment of reading.
	LastActiveAgo   int64 `json:"last_active_ago"`
	CurrentlyActive bool  `json:"currently_active"`
	// SentTS is when the account made its statement, so the statement can be seen to be older
	// than the activity that followed it.
	SentTS int64 `json:"-"`
	// LastActiveMS is when this server last saw the account make an authenticated request.
	LastActiveMS int64 `json:"last_active_ms"`
	// StreamPos is the position the answer was last handed to a sync at, and ChangedMS the moment
	// that happened. Together they are the record of "what people were told", which is what turns
	// a state into the transitions a sync has to carry. A row written before this existed carries
	// 0, which reads as "nobody was ever told anything" - true, and the reason it gets told once.
	//
	// The column is called `stream_pos` on purpose: that is the name by which [Database.LatestStreamPos]
	// knows the tables that hold a position, and a presence announcement that is not in that list is
	// a change no sync token ever covers - every client would be told the same presence forever.
	StreamPos int64 `json:"stream_pos" gorm:"index"`
	ChangedMS int64 `json:"changed_ms"`
	// Announced is the state people were last told about this account, and the reason a change can
	// be recognised as one. It cannot be recomputed from the rest: an account that was active at
	// the very moment it was announced reads as "gone, nine minutes ago" from both sides of that
	// moment, so a lapse would look like no transition at all and the dot would never go out.
	// Empty means nobody was ever told anything.
	Announced string `json:"announced"`
	// FederatedMS is when another server was last told about this account. Presence is ephemeral
	// and a peer forgets what it was heard after half an hour of silence, so an account that stays
	// online has to be repeated; this is the only record of when it last was.
	FederatedMS int64 `json:"federated_ms"`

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
	// Announce records what was told about this account at pos, at nowMS: the state, and the
	// message that went with it. It is the only place presence changes are remembered, which is
	// what lets the next sync tell news from a rerun.
	Announce(userID, state, statusMsg string, pos, nowMS int64) error
	// ApplyRemote stores the sentence another server said about one of its own accounts, and says
	// whether that moved the answer. A foreign row is not derived from anything here: it is their
	// server's word, kept until a newer word or silence replaces it.
	ApplyRemote(userID, state, statusMsg string, lastActiveMS, pos, nowMS int64) (moved bool, err error)
	// MarkFederated notes that the other servers were told about these accounts at nowMS.
	MarkFederated(userIDs []string, nowMS int64) error
	// FederationsDue lists accounts whose answer is not "away is nowhere" - online or unavailable -
	// and whose last word to peers is from before beforeMS, oldest first and at most limit of them:
	// the accounts a peer is about to forget.
	FederationsDue(beforeMS int64, limit int) ([]*Presence, error)
	// ForUsers lists the rows of the given accounts. An account nobody has seen has no row,
	// which is the same answer as "offline" and cheaper than a row per account.
	ForUsers(userIDs []string) ([]*Presence, error)
	// Candidates lists rows the expiry sweep should look at, oldest announcement first and at
	// most limit of them, so one pass cannot be made unbounded by a server that grew.
	Candidates(limit int) ([]*Presence, error)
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

// NewPresenceRepo returns a PresenceRepo on tx, for a caller that is already inside a
// transaction - the join that makes somebody known to a room announces them in that same
// transaction, so a reader cannot see the membership without the announcement.
func NewPresenceRepo(tx *gorm.DB) PresenceRepo {
	return &PresenceRepoImpl{db: tx}
}

// Touch implements [PresenceRepo]. An upsert on the user's own row: the activity is the only
// field it writes, so an availability a person set by hand survives every request they make.
func (r *PresenceRepoImpl) Touch(userID string, nowMS int64) error {
	return r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"last_active_ms"}),
	}).Create(&Presence{UserID: userID, LastActiveMS: nowMS}).Error
}

// Announce implements [PresenceRepo]. It records the sentence this server told the room, so that
// "has anything changed since" is a comparison against what was said and not an inference from
// timestamps - see [Presence.Announced]. It leaves the account's own statement, its activity time
// and its message alone: those belong to the account, this belongs to the audience.
func (r *PresenceRepoImpl) Announce(userID, state, statusMsg string, pos, nowMS int64) error {
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"stream_pos": pos,
			"changed_ms": nowMS,
			"announced":  state,
		}),
	}).Create(&Presence{UserID: userID, StatusMsg: statusMsg, StreamPos: pos, ChangedMS: nowMS,
		Announced: state}).Error
}

// ForUsers implements [PresenceRepo]. The list is expected to be the people a sync has to
// consider, which is a room's members rather than the whole server: an empty list asks nothing
// and returns nothing, because "everybody" is never what a caller meant.
func (r *PresenceRepoImpl) ForUsers(userIDs []string) ([]*Presence, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	var rows []*Presence
	if err := r.db.Where("user_id IN ?", userIDs).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// Candidates implements [PresenceRepo].
func (r *PresenceRepoImpl) Candidates(limit int) ([]*Presence, error) {
	if limit <= 0 {
		limit = 500
	}
	var rows []*Presence
	err := r.db.Order("changed_ms asc").Limit(limit).Find(&rows).Error
	return rows, err
}

// ApplyRemote implements [PresenceRepo].
func (r *PresenceRepoImpl) ApplyRemote(userID, state, statusMsg string, lastActiveMS, pos, nowMS int64) (bool, error) {
	previous, err := r.Get(userID)
	// A row that does not exist yet has never been told to anybody, so any sentence about it is a
	// move. "Moved" is asked of what was announced and not of the timestamps: the peer's clock is
	// theirs, and the only thing this server's clients care about is whether the word changed.
	moved := IsNotFound(err) || previous.Announced != state
	record := &Presence{
		UserID: userID, Declared: state, StatusMsg: statusMsg,
		LastActiveMS: lastActiveMS, Announced: state, SentTS: nowMS,
		StreamPos: pos, ChangedMS: nowMS, CurrentlyActive: state == "online",
	}
	err = r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"presence":         state,
			"status_msg":       statusMsg,
			"last_active_ms":   lastActiveMS,
			"announced":        state,
			"sent_ts":          nowMS,
			"stream_pos":       pos,
			"changed_ms":       nowMS,
			"currently_active": state == "online",
		}),
	}).Create(record).Error
	return moved, err
}

// MarkFederated implements [PresenceRepo].
func (r *PresenceRepoImpl) MarkFederated(userIDs []string, nowMS int64) error {
	if len(userIDs) == 0 {
		return nil
	}
	return r.db.Model(&Presence{}).Where("user_id IN ?", userIDs).Update("federated_ms", nowMS).Error
}

// FederationsDue implements [PresenceRepo].
//
// Both "here" and "away" are repeated and only "offline" is left alone. That asymmetry is the
// difference between a peer being right twice and being wrong in a way nobody notices: a peer that
// stops hearing about an unavailable person sets them offline, and a client paints a dot that is
// simply not what their own server said about them five minutes ago.
func (r *PresenceRepoImpl) FederationsDue(beforeMS int64, limit int) ([]*Presence, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []*Presence
	// `federated_ms IS NULL` means the row is older than the column, which is the same thing as
	// "never told" and has to be selected by it. Comparison with NULL is NULL, not true - the same
	// trap the media table's storage column sprang, and the reason the one account in this house
	// that predates the release would still have gone grey at its peers.
	err := r.db.Where("(federated_ms IS NULL OR federated_ms <= ?) AND announced IN (?, ?)",
		beforeMS, "online", "unavailable").
		Order("federated_ms asc").Limit(limit).Find(&rows).Error
	return rows, err
}
