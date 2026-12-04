package persist

import (
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PushRule is one rule of a user's push rule set. Kind is one of override,
// content, room, sender or underride.
type PushRule struct {
	UserID     string `json:"user_id" gorm:"uniqueIndex:uq_pushrule_scope;size:255"`
	Kind       string `json:"kind" gorm:"uniqueIndex:uq_pushrule_scope;size:32"`
	RuleID     string `json:"rule_id" gorm:"uniqueIndex:uq_pushrule_scope;size:255"`
	Enabled    bool   `json:"enabled"`
	Default    bool   `json:"default"`
	Actions    string `json:"actions" gorm:"type:text"`
	Conditions string `json:"conditions,omitempty" gorm:"type:text"`
	// Positions keeps the ordering of rules within a kind.
	Positions int64 `json:"-"`

	gorm.Model
}

// PushRuleRepo is the contract for push rule storage access.
type PushRuleRepo interface {
	Set(rule *PushRule) error
	Get(userID, kind, ruleID string) (*PushRule, error)
	List(userID, kind string) ([]*PushRule, error)
	Delete(userID, kind, ruleID string) error
	SetEnabled(userID, kind, ruleID string, enabled bool) error
	SetActions(userID, kind, ruleID, actions string) error
	// Order rewrites the positions of the rules of one kind so that they follow
	// the supplied rule id order. Ids that are not listed keep their relative
	// order at the end of the kind.
	Order(userID, kind string, ruleIDs []string) error
	Count(userID string) (int64, error)
}

// PushRuleRepoImpl is the GORM backed PushRuleRepo.
type PushRuleRepoImpl struct {
	db *gorm.DB
}

// Set implements [PushRuleRepo].
func (r *PushRuleRepoImpl) Set(rule *PushRule) error {
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "kind"}, {Name: "rule_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"enabled", "actions", "conditions", "default", "updated_at",
		}),
	}).Create(rule).Error
}

// Get implements [PushRuleRepo].
func (r *PushRuleRepoImpl) Get(userID, kind, ruleID string) (*PushRule, error) {
	var rule PushRule
	err := r.db.Where("user_id = ? AND kind = ? AND rule_id = ?", userID, kind, ruleID).
		First(&rule).Error
	return &rule, err
}

// List implements [PushRuleRepo].
func (r *PushRuleRepoImpl) List(userID, kind string) ([]*PushRule, error) {
	var rules []*PushRule
	q := r.db.Where("user_id = ?", userID)
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	err := q.Order("positions asc, id asc").Find(&rules).Error
	return rules, err
}

// Delete implements [PushRuleRepo]. The row is dropped for real: a soft delete
// would keep occupying the unique (user, kind, rule) index, which stops the
// same rule id from being created again.
func (r *PushRuleRepoImpl) Delete(userID, kind, ruleID string) error {
	return r.db.Unscoped().Where("user_id = ? AND kind = ? AND rule_id = ?", userID, kind, ruleID).
		Unscoped().Delete(&PushRule{}).
		Error
}

// SetEnabled implements [PushRuleRepo].
func (r *PushRuleRepoImpl) SetEnabled(userID, kind, ruleID string, enabled bool) error {
	return r.db.Model(&PushRule{}).
		Where("user_id = ? AND kind = ? AND rule_id = ?", userID, kind, ruleID).
		Update("enabled", enabled).Error
}

// SetActions implements [PushRuleRepo].
func (r *PushRuleRepoImpl) SetActions(userID, kind, ruleID, actions string) error {
	return r.db.Model(&PushRule{}).
		Where("user_id = ? AND kind = ? AND rule_id = ?", userID, kind, ruleID).
		Update("actions", actions).Error
}

// Order implements [PushRuleRepo]. Positions are rewritten from zero, which
// keeps the ordering dense after repeated before/after moves.
func (r *PushRuleRepoImpl) Order(userID, kind string, ruleIDs []string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		for position, ruleID := range ruleIDs {
			err := tx.Model(&PushRule{}).
				Where("user_id = ? AND kind = ? AND rule_id = ?", userID, kind, ruleID).
				Update("positions", position).Error
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Count implements [PushRuleRepo].
func (r *PushRuleRepoImpl) Count(userID string) (int64, error) {
	var n int64
	err := r.db.Model(&PushRule{}).Where("user_id = ?", userID).Count(&n).Error
	return n, err
}

// NewPushRuleRepo returns the PushRuleRepo implementation for db.
func NewPushRuleRepo(db *gorm.DB) PushRuleRepo {
	return &PushRuleRepoImpl{db: db}
}

// Pusher is a push notification endpoint registered by a client.
//
// The scope of a pusher is its owner, its app id and its pushkey. A second account that registers
// the same endpoint then keeps its own pusher instead of rewriting the first one's row, which is
// what "a user can only modify their own pushers" means in storage - see RepairPusherScope for why
// an index over (pushkey, kind, app id) alone did not give it.
type Pusher struct {
	PushKey string `json:"pushkey" gorm:"uniqueIndex:uq_pusher_scope;size:255"`
	Kind    string `json:"kind" gorm:"uniqueIndex:uq_pusher_scope;size:32"`
	AppID   string `json:"app_id" gorm:"uniqueIndex:uq_pusher_scope;size:255"`
	UserID  string `json:"user_id" gorm:"index;uniqueIndex:uq_pusher_scope;size:255"`
	AppName string `json:"app_display_name" gorm:"size:255"`
	// DeviceName is the pusher's device_display_name: the name of the device that will be
	// notified. It is a Required field of the Pusher object the spec, and it is what a gateway
	// and a client's own settings screen show, so it travels with the row rather than being read
	// back off the device each time - a device that is renamed should not rewrite a notification
	// endpoint that was registered under the old name.
	DeviceName string `json:"device_display_name" gorm:"size:255"`
	// ProfileTag groups the pushers of one session, which is how a client that signed in twice
	// tells its own endpoints apart. Optional in the spec, so it is often empty.
	ProfileTag string `json:"profile_tag" gorm:"size:255"`
	DeviceID   string `json:"device_id" gorm:"size:64"`
	Lang       string `json:"lang" gorm:"size:32"`
	Data       string `json:"data" gorm:"type:text"`
	Active     bool   `json:"active"`

	gorm.Model
}

// PusherRepo is the contract for pusher storage access.
type PusherRepo interface {
	Set(pusher *Pusher) error
	List(userID string) ([]*Pusher, error)
	Delete(userID, pushKey, appID string) error
	DeleteExceptDevice(userID, deviceID string) error
	Get(pushKey, appID string) (*Pusher, error)
}

// PusherRepoImpl is the GORM backed PusherRepo.
type PusherRepoImpl struct {
	db *gorm.DB
}

// Set implements [PusherRepo].
//
// Re-registering an endpoint is how a client updates it, so the update carries every field a request
// can name - the two names included. Leaving device_name out of this list is how a pusher kept the
// device name of whoever first claimed a pushkey and app id, however often it was registered again.
func (r *PusherRepoImpl) Set(pusher *Pusher) error {
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "push_key"}, {Name: "kind"}, {Name: "app_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"app_name", "device_name", "profile_tag", "device_id", "lang", "data", "active", "updated_at",
		}),
	}).Create(pusher).Error
}

// RepairPusherScope restores the unique index of the pushers table when it was built without an
// owner.
//
// AutoMigrate adds a missing index and never rewrites one that exists, so a database whose pushers
// were first scoped by (pushkey, kind, app id) keeps that scope after the model asks for a fourth
// column. With the old index in place, registering an endpoint another account already claimed was
// an update of that account's row - which moved the pusher to the newcomer, because the update list
// named user_id. The rows themselves need nothing: the old scope was narrower than the new one, so
// no two rows can have shared an owner and a pushkey, and recreating the index is what
// AutoMigrate would have done to a fresh database.
func RepairPusherScope(gdb *gorm.DB) error {
	var definition string
	if err := gdb.Raw(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`,
		"uq_pusher_scope").Scan(&definition).Error; err != nil {
		return err
	}
	if definition == "" || strings.Contains(definition, "user_id") {
		return nil
	}
	if err := gdb.Exec(`DROP INDEX IF EXISTS "uq_pusher_scope"`).Error; err != nil {
		return err
	}
	return gdb.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS "uq_pusher_scope" ON "pushers" ` +
		`("user_id", "push_key", "kind", "app_id")`).Error
}

// List implements [PusherRepo].
func (r *PusherRepoImpl) List(userID string) ([]*Pusher, error) {
	var pushers []*Pusher
	err := r.db.Where("user_id = ?", userID).Order("id asc").Find(&pushers).Error
	return pushers, err
}

// Delete implements [PusherRepo]. Only the owner of a pusher can remove it, and
// the row is dropped for real so the same pushkey and app id can be registered
// again afterwards.
func (r *PusherRepoImpl) Delete(userID, pushKey, appID string) error {
	return r.db.Unscoped().Where("user_id = ? AND push_key = ? AND app_id = ?", userID, pushKey, appID).
		Unscoped().Delete(&Pusher{}).
		Error
}

// DeleteExceptDevice drops every pusher of a user except those registered by one
// device. A pusher is a promise to notify a particular session's device, so when
// the sessions of the other devices end — a password change, a sign-out of
// everything — the promise ends with them.
func (r *PusherRepoImpl) DeleteExceptDevice(userID, deviceID string) error {
	return r.db.Unscoped().Where("user_id = ? AND (device_id IS NULL OR device_id <> ?)", userID, deviceID).
		Unscoped().Delete(&Pusher{}).
		Error
}

// Get implements [PusherRepo].
func (r *PusherRepoImpl) Get(pushKey, appID string) (*Pusher, error) {
	var pusher Pusher
	err := r.db.Where("push_key = ? AND app_id = ?", pushKey, appID).First(&pusher).Error
	return &pusher, err
}

// NewPusherRepo returns the PusherRepo implementation for db.
func NewPusherRepo(db *gorm.DB) PusherRepo {
	return &PusherRepoImpl{db: db}
}

// Notification is a counted notification for a user, produced when an event
// triggers a push rule.
type Notification struct {
	UserID  string `json:"user_id" gorm:"index;size:255"`
	RoomID  string `json:"room_id" gorm:"size:255"`
	EventID string `json:"event_id" gorm:"index;size:255"`
	TS      int64  `json:"ts"`
	// StreamPos positions the notification in the event stream so unread
	// counts can be computed against a sync token.
	StreamPos  uint64 `json:"stream_pos" gorm:"index"`
	CountTweak string `json:"count_tweak" gorm:"size:32"`
	// Highlighted records that the matched rule asked for the highlight tweak,
	// which lets sync report highlight counts without re-evaluating rules.
	Highlighted bool `json:"highlighted"`
	// Actions keeps the action list of the rule that fired, so
	// GET /notifications can hand the client exactly what the rule decided.
	Actions  string `json:"actions" gorm:"type:text"`
	Notified bool   `json:"notified"`

	gorm.Model
}

// NotificationRepo is the contract for notification storage access.
type NotificationRepo interface {
	Create(notification *Notification) error
	// List returns one page of notifications oldest first, plus the row id a
	// caller hands back as the next page's token.
	List(query NotificationQuery) ([]*Notification, int64, error)
	// ListAfter lists the notifications of a user in one room that sit after a position in
	// the event stream, oldest first - the unread ones, once the position is where the user
	// read up to. They are listed rather than counted because the counts a sync reports are
	// split per thread (MSC3771) and only the events themselves say which thread they belong
	// to; a pair of COUNT queries cannot answer that.
	ListAfter(userID, roomID string, streamPos uint64) ([]*Notification, error)
}

// NotificationQuery narrows [NotificationRepo.List]. Only takes the single value
// the specification defines for /notifications: "highlight" keeps the
// notifications whose rule set the highlight tweak.
type NotificationQuery struct {
	UserID string
	// From is a row id from a previous page, exclusive.
	From  int64
	Limit int
	Only  string
}

// NotificationOnlyHighlight is the one /notifications filter the specification
// defines.
const NotificationOnlyHighlight = "highlight"

// NotificationRepoImpl is the GORM backed NotificationRepo.
type NotificationRepoImpl struct {
	db *gorm.DB
}

// Create implements [NotificationRepo].
func (r *NotificationRepoImpl) Create(notification *Notification) error {
	return r.db.Create(notification).Error
}

// List implements [NotificationRepo]. The returned int64 is the token for the
// next page, or 0 when the page was empty.
func (r *NotificationRepoImpl) List(query NotificationQuery) ([]*Notification, int64, error) {
	var rows []*Notification
	q := r.db.Model(&Notification{}).Where("user_id = ?", query.UserID)
	if query.From > 0 {
		q = q.Where("id > ?", query.From)
	}
	if query.Only == NotificationOnlyHighlight {
		q = q.Where("highlighted = ?", true)
	}
	if query.Limit > 0 {
		q = q.Limit(query.Limit)
	}
	err := q.Order("id asc").Find(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	next := int64(0)
	if len(rows) > 0 {
		next = int64(rows[len(rows)-1].ID)
	}
	return rows, next, nil
}

// ListAfter implements [NotificationRepo].
func (r *NotificationRepoImpl) ListAfter(userID, roomID string, streamPos uint64) ([]*Notification, error) {
	var rows []*Notification
	err := r.db.Where("user_id = ? AND room_id = ? AND stream_pos > ?", userID, roomID, streamPos).
		Order("stream_pos asc").Find(&rows).Error
	return rows, err
}

// NewNotificationRepo returns the NotificationRepo implementation for db.
func NewNotificationRepo(db *gorm.DB) NotificationRepo {
	return &NotificationRepoImpl{db: db}
}
