package persist

import (
	"crypto/rand"
	"sort"
	"time"

	"gorm.io/gorm"
)

// DelayedEvent is an event a device asked this server to send later (MSC4140).
//
// The row is the promise, and the promise has an owner: the user *and* the device that made it.
// A delayed event is how a client keeps something it started alive while it is not looking - the
// membership of a call, a message written but not meant for now - so another device of the same
// person cancelling it is a different person's decision. That is why the device is part of the row
// rather than a detail of the request.
//
// A row lives only as long as it is owed. Sending the event deletes it; so does cancelling. What
// stays is a failure, with the reason, because "my message was never sent and nothing said so" is
// the complaint this table exists to answer.
type DelayedEvent struct {
	// DelayID is the opaque handle the client holds ("syd_" followed by random bytes), unique
	// on its own: ids are not scoped per user, so the owner is checked on every question.
	DelayID string `json:"delay_id" gorm:"uniqueIndex:uq_delayed_id;size:64"`
	// UserID and DeviceID are the owner. The user is asked for in every read; the device is
	// asked for in the ones that change something.
	UserID   string `json:"user_id" gorm:"index:idx_delayed_user_send,priority:1;index:idx_delayed_txn,priority:1;size:255"`
	DeviceID string `json:"device_id" gorm:"size:255;index:idx_delayed_txn,priority:2"`
	RoomID   string `json:"room_id" gorm:"size:255;index:idx_delayed_txn,priority:3"`
	// TxnID is the client's transaction id for the request that scheduled this event. It is
	// kept so that a retry of the same request is the same promise rather than a second one -
	// the meaning a transaction id has everywhere else in this API.
	TxnID string `json:"-" gorm:"index:idx_delayed_txn,priority:4;size:255"`
	// EventType and StateKey say what will be sent. A nil StateKey is a message event; an
	// empty one is a state event with an empty key, and the two are not the same question.
	StateKey  *string `json:"state_key,omitempty" gorm:"size:255"`
	EventType string  `json:"type" gorm:"size:255"`
	// Content is the event content, kept as the bytes it arrived as so what is sent later is
	// what was asked for.
	Content string `json:"-" gorm:"type:text"`
	// DelayMS is what the client asked to wait; CreatedTS is when it asked; SendTS is when the
	// event is due. The three are kept apart because a restart moves only SendTS, and a client
	// reading its own delayed event wants to be told both the wait and the moment it started.
	DelayMS int64 `json:"delay_ms"`
	// StickyMS carries MSC4354's stickiness across the wait: a scheduled event that was asked
	// for as sticky is still sticky when it is sent, or the claim the client made is gone by
	// the time the event matters.
	StickyMS  int64 `json:"-"`
	CreatedTS int64 `json:"delayed_since_ts" gorm:"index:idx_delayed_user_send,priority:2"`
	SendTS    int64 `json:"-" gorm:"index:idx_delayed_send"`
	// Status is pending, sending or failed. A row is deleted when it is sent or cancelled, so
	// a row that is not pending is a row that could not be sent.
	Status  string `json:"status" gorm:"size:16;index"`
	Failure string `json:"failure,omitempty" gorm:"size:255"`
	// Tries counts the delivery attempts of a row that keeps failing, which is what decides
	// whether to ask again or to say so and stop.
	Tries int `json:"tries,omitempty"`

	gorm.Model
}

// The states a delayed event passes through. Pending rows are the ones still owed; sending is a
// row this server has taken for this tick, which is what keeps two ticks from sending the same
// event twice; failed is a row that could not be sent and says why.
const (
	DelayedPending = "pending"
	DelayedSending = "sending"
	DelayedFailed  = "failed"
)

// DelayedEventRepo is the contract for events this server owes in the future.
type DelayedEventRepo interface {
	// Add stores a scheduled event.
	Add(event *DelayedEvent) error
	// ByTxn returns the delayed event a device scheduled under that transaction id, or a
	// not-found error. A retried request has to become the same promise, not a second one.
	ByTxn(userID, deviceID, roomID, txnID string) (*DelayedEvent, error)
	// Get returns a delayed event of that user and device, or a not-found error that
	// [IsNotFound] reports. Somebody else's delayed event is not found rather than forbidden:
	// an id is a handle, and a handle that says "not yours" tells an attacker the guess was
	// good. The device is part of the question because the handle was given to one device: a
	// person's other sessions cannot read, cancel or send what they were not handed, which is
	// what makes a scheduled event safe to address by id alone.
	Get(delayID, userID, deviceID string) (*DelayedEvent, error)
	// List returns the delayed events of one device, due soonest first.
	List(userID, deviceID string) ([]*DelayedEvent, error)
	// Count counts the delayed events of a user, which is what bounds how far ahead one
	// device may schedule.
	Count(userID string) (int64, error)
	// Take claims the events whose time has come: they are moved to sending and returned, so
	// that a slow delivery cannot be sent twice by the next tick.
	Take(now int64, limit int) ([]*DelayedEvent, error)
	// Postpone returns a claimed event to pending with a new due time, which is what a failed
	// delivery does when the failure is that the room is not ready rather than that the event
	// is wrong.
	Postpone(id uint, sendTS int64) error
	// Finish retires a claimed event: sent deletes the row, failed keeps it with the reason.
	Finish(id uint, failure string) error
	// Restart moves a pending or sending event's due time, and reports whether it belonged to
	// that device.
	Restart(delayID, userID, deviceID string, sendTS int64) (bool, error)
	// Cancel deletes a delayed event of that device and reports whether there was one.
	Cancel(delayID, userID, deviceID string) (bool, error)
	// RequeueSending returns rows left in sending by a process that died mid-delivery back to
	// pending, and reports how many. A server asks this once, at startup, while nothing of its
	// own can be in flight.
	RequeueSending() (int64, error)
	// Prune drops failed events older than the given timestamp.
	Prune(beforeTS int64) (int64, error)
}

// DelayedEventRepoImpl is the GORM backed DelayedEventRepo.
type DelayedEventRepoImpl struct {
	db *gorm.DB
}

// Add implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Add(event *DelayedEvent) error {
	if event.Status == "" {
		event.Status = DelayedPending
	}
	return r.db.Create(event).Error
}

// ByTxn implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) ByTxn(userID, deviceID, roomID, txnID string) (*DelayedEvent, error) {
	var event DelayedEvent
	if err := r.db.Where("user_id = ? AND device_id = ? AND room_id = ? AND txn_id = ?",
		userID, deviceID, roomID, txnID).Order("id desc").First(&event).Error; err != nil {
		return nil, err
	}
	return &event, nil
}

// Get implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Get(delayID, userID, deviceID string) (*DelayedEvent, error) {
	var event DelayedEvent
	if err := r.db.Where("delay_id = ? AND user_id = ? AND device_id = ?", delayID, userID, deviceID).
		First(&event).Error; err != nil {
		return nil, err
	}
	return &event, nil
}

// List implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) List(userID, deviceID string) ([]*DelayedEvent, error) {
	var events []*DelayedEvent
	err := r.db.Where("user_id = ? AND device_id = ?", userID, deviceID).
		Order("send_ts asc, id asc").Find(&events).Error
	if err != nil {
		return nil, err
	}
	return sorted(events), nil
}

// Count implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Count(userID string) (int64, error) {
	var count int64
	err := r.db.Model(&DelayedEvent{}).Where("user_id = ?", userID).Count(&count).Error
	return count, err
}

// Take implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Take(now int64, limit int) ([]*DelayedEvent, error) {
	var events []*DelayedEvent
	query := r.db.Where("status = ? AND send_ts <= ?", DelayedPending, now).Order("send_ts asc, id asc")
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Find(&events).Error; err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, nil
	}
	ids := make([]uint, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	if err := r.db.Model(&DelayedEvent{}).Where("id IN ?", ids).
		UpdateColumn("status", DelayedSending).Error; err != nil {
		return nil, err
	}
	return sorted(events), nil
}

// Postpone implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Postpone(id uint, sendTS int64) error {
	// A postponed row has been tried, and the count of tries is what decides later whether to
	// ask again or to say so and stop.
	return r.db.Model(&DelayedEvent{}).Where("id = ?", id).Updates(map[string]any{
		"status":  DelayedPending,
		"send_ts": sendTS,
		"tries":   gorm.Expr("tries + 1"),
	}).Error
}

// Finish implements [DelayedEventRepo]. An empty failure means the event went out and the row is
// no longer needed; anything else keeps the row so the reason can be read.
func (r *DelayedEventRepoImpl) Finish(id uint, failure string) error {
	if failure == "" {
		return r.db.Unscoped().Delete(&DelayedEvent{}, id).Error
	}
	return r.db.Model(&DelayedEvent{}).Where("id = ?", id).Updates(map[string]any{
		"status":  DelayedFailed,
		"failure": truncateReason(failure),
		"tries":   gorm.Expr("tries + 1"),
	}).Error
}

// Restart implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Restart(delayID, userID, deviceID string, sendTS int64) (bool, error) {
	result := r.db.Model(&DelayedEvent{}).
		Where("delay_id = ? AND user_id = ? AND device_id = ?", delayID, userID, deviceID).
		Updates(map[string]any{"send_ts": sendTS, "status": DelayedPending})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// Cancel implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Cancel(delayID, userID, deviceID string) (bool, error) {
	result := r.db.Where("delay_id = ? AND user_id = ? AND device_id = ?", delayID, userID, deviceID).
		Unscoped().Delete(&DelayedEvent{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// RequeueSending implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) RequeueSending() (int64, error) {
	result := r.db.Model(&DelayedEvent{}).Where("status = ?", DelayedSending).
		UpdateColumn("status", DelayedPending)
	return result.RowsAffected, result.Error
}

// Prune implements [DelayedEventRepo].
func (r *DelayedEventRepoImpl) Prune(beforeTS int64) (int64, error) {
	result := r.db.Where("status = ? AND updated_at < ?", DelayedFailed, time.UnixMilli(beforeTS)).
		Unscoped().Delete(&DelayedEvent{})
	return result.RowsAffected, result.Error
}

// sorted puts a user's own queue in the order it will be worked through. The database already
// orders the rows; this keeps that order after a caller has filtered some of them out.
func sorted(events []*DelayedEvent) []*DelayedEvent {
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].SendTS != events[j].SendTS {
			return events[i].SendTS < events[j].SendTS
		}
		return events[i].ID < events[j].ID
	})
	return events
}

// truncateReason keeps a failure inside the column that holds it, without cutting off the part
// an operator reads first.
func truncateReason(reason string) string {
	if len(reason) <= 255 {
		return reason
	}
	return reason[:252] + "..."
}

// NewDelayedEventID returns the handle a client gets back: an opaque string, unique because it is
// random rather than because it is counted. The prefix is the one clients already send back to
// this server, and it is worth keeping for a log line that names nothing else.
func NewDelayedEventID() (string, error) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	buffer := make([]byte, 20)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	out := make([]byte, 0, len(buffer)+4)
	out = append(out, "syd_"...)
	for _, b := range buffer {
		out = append(out, alphabet[int(b)%len(alphabet)])
	}
	return string(out), nil
}

// NewDelayedEventRepo returns the DelayedEventRepo implementation for db.
func NewDelayedEventRepo(db *gorm.DB) DelayedEventRepo { return &DelayedEventRepoImpl{db: db} }
