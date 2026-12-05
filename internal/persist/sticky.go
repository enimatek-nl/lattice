package persist

import (
	"encoding/json"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// Sticky events are MSC4354's, and the storage rule they come down to is one sentence:
// stickiness is a column, not a cache. The question "is this event still sticky" is asked
// while rendering a sync, while deciding whether a participant may stay on an SFU, and
// while working out what a server that just joined a room should be sent - three callers
// that know nothing about each other and must not disagree. Anything kept in memory would
// be wrong for at least two of them, and silently wrong at that: a sticky event the process
// forgot after a restart is a call that looks empty to whoever joins late.
//
// What the column holds is the end time, clamped and anchored on the way in
// ([StickyExpiry]), so no read has to repeat the arithmetic and no read can be talked into
// it by an event's own timestamp.

// MaxStickyDurationMS is MSC4354's ceiling: an hour.
const MaxStickyDurationMS int64 = 3_600_000

// StickyExpiry works out when a sticky event stops being sticky, from the two timestamps
// MSC4354 names and the duration the sender asked for.
//
// The start is the earlier of when this server received the event and what the event claims
// its own origin timestamp is, because the origin timestamp is the sender's claim: anchoring
// on it alone would let an event stamped a year ahead stay sticky for a year. The duration is
// clamped, so the same is true of the other end.
func StickyExpiry(receivedMS, originServerMS, durationMS int64) int64 {
	if durationMS <= 0 {
		return 0
	}
	if durationMS > MaxStickyDurationMS {
		durationMS = MaxStickyDurationMS
	}
	start := receivedMS
	if originServerMS > 0 && originServerMS < start {
		start = originServerMS
	}
	return start + durationMS
}

// StickyDurationOf reads the stickiness a stored event asks for out of its serialised form.
// The field is top level in the PDU, which is why this reads the whole event rather than its
// content.
func StickyDurationOf(stored string) int64 {
	if stored == "" {
		return 0
	}
	var envelope struct {
		Sticky *struct {
			DurationMS int64 `json:"duration_ms"`
		} `json:"sticky"`
	}
	if err := json.Unmarshal([]byte(stored), &envelope); err != nil || envelope.Sticky == nil {
		return 0
	}
	return envelope.Sticky.DurationMS
}

// Sticky implements [EventRepo].
//
// Soft-failed events are skipped: an event that did not pass its auth checks enjoys nothing,
// and stickiness is the strongest thing an event can enjoy. Redacted events are skipped for
// the same reason in the other direction - `sticky` is not protected from redaction, so a
// redacted event is an ordinary event, and its expiry row is cleared by the redaction itself.
//
// Events the room's state names but that are not in this server's timeline are *not* skipped.
// MSC4354's delivery promise is about a joined reader being sure to see the event, and it
// names no category of event that is exempt.
func (r *EventRepoImpl) Sticky(roomID string, nowMS int64, after uint64, limit int) ([]*Event, error) {
	query := r.db.Where("room_id = ? AND sticky_expires_ts > ? AND stream_pos > ? AND redacted = ? AND soft_failed = ?",
		roomID, nowMS, after, false, false).Order("stream_pos asc")
	if limit > 0 {
		query = query.Limit(limit)
	}
	var events []*Event
	err := query.Find(&events).Error
	return events, err
}

// StickyOfMember implements [EventRepo].
//
// The slot and member ids are matched on the decoded content rather than in SQL: they live
// inside the event's JSON, and the rows left after filtering by room, type, sender and expiry
// are the handful of call memberships one person currently holds in one room.
func (r *EventRepoImpl) StickyOfMember(roomID, slotID, sender, memberID string, nowMS int64) (*Event, error) {
	events, err := r.stickyBy(roomID, sender, nowMS, 50)
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		if rtcMemberTargets(event.Content, slotID, memberID) {
			return event, nil
		}
	}
	return nil, nil
}

// StickyOfSender implements [EventRepo].
func (r *EventRepoImpl) StickyOfSender(roomID, sender string, nowMS int64) ([]*Event, error) {
	return r.stickyBy(roomID, sender, nowMS, 0)
}

// stickyBy lists live sticky events, newest first, optionally narrowed to one sender.
func (r *EventRepoImpl) stickyBy(roomID, sender string, nowMS int64, limit int) ([]*Event, error) {
	query := r.db.Where("room_id = ? AND sticky_expires_ts > ? AND redacted = ? AND soft_failed = ?",
		roomID, nowMS, false, false)
	if sender != "" {
		query = query.Where("sender = ?", sender)
	}
	query = query.Order("stream_pos desc")
	if limit > 0 {
		query = query.Limit(limit)
	}
	var events []*Event
	err := query.Find(&events).Error
	return events, err
}

// StickyFromServer implements [EventRepo].
//
// "Sent from one homeserver" is a question about the sender's domain, which is the suffix of
// the user id after the colon. The pattern is built here rather than passed in, so the one
// wildcard in the query is a suffix match on a name the caller already holds.
func (r *EventRepoImpl) StickyFromServer(roomID, serverName string, nowMS int64) ([]*Event, error) {
	if serverName == "" {
		return nil, nil
	}
	var events []*Event
	err := r.db.Where("room_id = ? AND sticky_expires_ts > ? AND redacted = ? AND soft_failed = ? AND sender LIKE ?",
		roomID, nowMS, false, false, "%:"+serverName).
		Order("stream_pos desc").Find(&events).Error
	return events, err
}

// ClearSticky drops an event's stickiness. Redaction calls it: MSC4354 says a redacted sticky
// event is the same as a normal event, and the properties that come with stickiness - eager
// delivery to every joined client regardless of history visibility, eager push to every
// joined server - have to disappear with it.
func (r *EventRepoImpl) ClearSticky(eventID string) error {
	return r.db.Model(&Event{}).Where("event_id = ?", eventID).
		Update("sticky_expires_ts", 0).Error
}

// rtcMemberTargets reports whether an m.rtc.member content joins the given member to the
// given slot. The membership value is checked by the caller's context (a leave event is
// deliberately not a live membership, and the caller that cares says so), so this answers
// only the two identity questions.
func rtcMemberTargets(content, slotID, memberID string) bool {
	var body struct {
		SlotID string `json:"slot_id"`
		Member *struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if err := json.Unmarshal([]byte(content), &body); err != nil {
		return false
	}
	return body.SlotID == slotID && body.Member != nil && body.Member.ID == memberID
}

// RTCMemberFacts is what a caller outside this package needs from an m.rtc.member content:
// which slot it joins, under which member id, and whether it says join or leave.
type RTCMemberFacts struct {
	SlotID     string
	MemberID   string
	Membership string
}

// RTCMemberOf decodes an m.rtc.member content. An event whose content does not name a slot is
// reported as not being one: a client that sent something else gets no membership, and the
// caller treats it as absent rather than as a forgery.
func RTCMemberOf(content string) (*RTCMemberFacts, bool) {
	var body struct {
		SlotID string `json:"slot_id"`
		Member *struct {
			ID         string `json:"id"`
			Membership string `json:"membership"`
		} `json:"member"`
	}
	if err := json.Unmarshal([]byte(content), &body); err != nil || body.SlotID == "" || body.Member == nil {
		return nil, false
	}
	return &RTCMemberFacts{
		SlotID:     body.SlotID,
		MemberID:   body.Member.ID,
		Membership: body.Member.Membership,
	}, true
}

// LegacyCallMemberFacts is what this server needs from an
// `org.matrix.msc3401.call.member` state event to decide whether the person on the SFU is in the
// call.
//
// MemberID is the event's own claim about which session this is - matrix-js-sdk writes it as
// `membershipID`, already in the form "<user_id>:<device_id>", which is why the legacy SFU flow used
// it as the participant identity in the clear while MSC4195 hashes a member id. Both readings are
// kept because both are in the field: a participant is admitted when either the hash this server
// would derive or the plain string matches the identity the SFU reports.
//
// ExpiresMS is the lifetime the client claimed (`expires`, 4 hours in matrix-js-sdk). It is honoured
// because the legacy flow had no other way to say "my session is over": a browser that never sent
// its leave event must not hold a call seat for ever.
type LegacyCallMemberFacts struct {
	MemberID    string
	DeviceID    string
	Membership  string
	ExpiresMS   int64
	Application string
}

// LegacyCallMemberOf reads those facts. It reports false for an event that cannot be a call
// membership at all: no member claim, an application that is not the call one, or a device the event
// cannot speak for.
func LegacyCallMemberOf(sender, content string) (*LegacyCallMemberFacts, bool) {
	var body struct {
		Application   any    `json:"application"`
		DeviceID      string `json:"device_id"`
		Expires       int64  `json:"expires"`
		Membership    string `json:"membership"`
		MembershipID  string `json:"membershipID"`
		MembershipID2 string `json:"membership_id"`
	}
	if err := json.Unmarshal([]byte(content), &body); err != nil {
		return nil, false
	}
	// matrix-js-sdk writes the application as the string "m.call"; MSC4143's shape nests it as
	// {"type": "m.call"}, and an event that arrived through either is the same claim.
	application := ""
	switch typed := body.Application.(type) {
	case string:
		application = typed
	case map[string]any:
		application, _ = typed["type"].(string)
	}
	if application != "" && application != matrix.RTCApplicationCall {
		return nil, false
	}
	memberID := body.MembershipID
	if memberID == "" {
		memberID = body.MembershipID2
	}
	if memberID == "" && body.DeviceID != "" {
		memberID = sender + ":" + body.DeviceID
	}
	if memberID == "" {
		return nil, false
	}
	membership := body.Membership
	if membership == "" {
		// MSC3401: the event's presence in state is the join; only an explicit leave ends it.
		membership = matrix.MembershipJoin
	}
	return &LegacyCallMemberFacts{
		MemberID:    memberID,
		DeviceID:    body.DeviceID,
		Membership:  membership,
		ExpiresMS:   body.Expires,
		Application: application,
	}, true
}

// IsRTCMemberType is the one place the event type name is compared.
func IsRTCMemberType(eventType string) bool { return eventType == matrix.TypeRTCMember }
