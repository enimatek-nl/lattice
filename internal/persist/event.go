package persist

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Event is a persisted Matrix event. Most of it is reconstructed from the columns
// below, so history can be queried without decoding JSON blobs; the signed form of
// the event lives in the JSON column, because it is the only copy its own signature
// covers.
type Event struct {
	EventID string `json:"event_id" gorm:"uniqueIndex;size:255"`
	RoomID  string `json:"room_id" gorm:"index:idx_event_room_stream,priority:1;index:idx_event_room_rel,priority:1;index:idx_event_room_topo,priority:1;index:idx_event_sticky,priority:1;size:255"`
	// StreamPos is a globally monotonic position used for sync tokens and
	// pagination.
	StreamPos uint64 `json:"stream_pos" gorm:"uniqueIndex;index:idx_event_room_stream,priority:2"`
	Type      string `json:"type" gorm:"index:idx_event_room_stream,priority:3;size:128"`
	StateKey  string `json:"state_key,omitempty" gorm:"size:255"`
	// IsState records that the event is a state event. It cannot be derived from
	// StateKey, because the state key of m.room.name, m.room.topic, m.room.create
	// and friends is the empty string: without this flag a client cannot tell a
	// state event from a message, ignores the room name change, and cannot find
	// the room version any more.
	IsState        bool   `json:"is_state"`
	Sender         string `json:"sender" gorm:"size:255"`
	OriginServerTS int64  `json:"origin_server_ts"`
	Content        string `json:"content" gorm:"type:text"`
	Depth          int64  `json:"depth"`
	// TopoPos is this event's place in the room's graph as *this server* counts it: one past the
	// highest position it holds among the event's predecessors, or, when it holds none of them,
	// the depth the sender claimed. Neither of the two obvious keys will do on its own. The depth
	// a sender writes is the sender's own claim, and a broken or willing peer can put any number
	// in it. Arrival order is only graph order while events happen to arrive in graph order, and
	// a peer handing a room's past over backwards does the opposite - which is what a join into a
	// room that lives elsewhere does. So the position is computed here, kept in the row, and is
	// what every timeline read sorts by, with StreamPos as the tie-break.
	// A default of 0 is not cosmetics: GORM leaves a zero field out of the INSERT, so a column
	// without one arrives NULL on a row written between the migration and the repair pass that
	// counts it - and NULL is not 0 to a query, which silently skips that repair for every event
	// in the room. Rows an older build wrote do hold NULL, and the reads below coalesce those.
	TopoPos         int64  `json:"-" gorm:"index:idx_event_room_topo,priority:2;default:0"`
	Redacted        bool   `json:"redacted"`
	RedactionReason string `json:"-" gorm:"size:255"`
	// RedactionEvent holds the serialised m.room.redaction event that redacted
	// this event, which clients receive as unsigned.redacted_because.
	RedactionEvent string `json:"-" gorm:"type:text"`
	// RelatesTo and RelType denormalise the m.relates_to relation of an event
	// content so relation queries do not have to decode JSON. The room-scoped
	// index is what /threads and the per-room /relations listings read: both ask
	// for one room and one relation type, and the thread aggregation groups by the
	// root on top of it.
	RelatesTo string `json:"-" gorm:"index:idx_event_relates,priority:1;index:idx_event_room_rel,priority:3;size:255"`
	RelType   string `json:"-" gorm:"index:idx_event_relates,priority:2;index:idx_event_room_rel,priority:2;size:64"`

	// JSON is the event in the form the room version defines: the object that was
	// hashed, signed and identified. It is kept because it cannot be rebuilt. A
	// signature is made over the exact bytes of that object, so re-serialising an
	// event from the columns above - which drop prev_events, hashes and the order of
	// keys - produces an event its own signature does not cover. Federation sends this
	// copy, and a client is served from it too.
	JSON string `json:"-" gorm:"type:text"`
	// PrevEvents and AuthEvents are the JSON arrays that place this event in the
	// room's graph. They are stored rather than recomputed because they are part of
	// what the event *is*: in room version 3 and later the event id is the hash of the
	// event including its prev_events and auth_events, so deriving them again later -
	// from a graph that has moved on - would describe a different event.
	//
	// PrevEvents carries a second index column, with room_id first, so that a room's graph can
	// be walked from a covering index: recomputing which events are leaves reads every
	// (room_id, prev_events) pair, and without that index the read is of every event's signed
	// form - which is the largest column in the table.
	PrevEvents string `json:"-" gorm:"type:text;index:idx_event_room_prev,priority:2"`
	AuthEvents string `json:"-" gorm:"type:text"`
	// SoftFailed marks an event that did not pass its auth checks against its auth
	// chain but is kept anyway: a later event may still cite it, and what decides the
	// room state is the resolution over the state at the event. RejectedReason marks
	// an event that must never be used, with the reason kept for the operator who asks.
	SoftFailed bool `json:"soft_failed"`
	// NotInTimeline marks an event this server holds because the room's state names it,
	// not because the event happened here: the state that arrives with a join into a room
	// that lives elsewhere. Timeline reads skip them - a client reading the room's history
	// must not see another server's year-old rename arrive as the newest thing in the room
	// - while state reads, federation replies and the auth-chain work still see them. The
	// flag is written the wrong way round on purpose: a "is in the timeline" flag would
	// default to false for every event stored before it existed.
	NotInTimeline  bool   `json:"not_in_timeline"`
	RejectedReason string `json:"-" gorm:"size:255"`
	// StickyExpiresTS is the moment, in milliseconds, at which an MSC4354 sticky event stops
	// being sticky; 0 means the event is not sticky.
	//
	// It is a column rather than a computed value because "is this event still sticky" is
	// answered by a query - per room for a sync, per member for a call's webhook - and because
	// the set of live sticky events has to be reconstructable after a restart, a database
	// restore, and a sync resuming from an old token. A list of Go timers is none of those
	// things. The value stored here is already clamped to MSC4354's hour and already anchored at
	// `min(received_ts, origin_server_ts)`, so a forged future origin timestamp cannot extend an
	// event's life, and a redaction clears it: stickiness is not a field redaction protects.
	StickyExpiresTS int64 `json:"-" gorm:"index:idx_event_sticky,priority:2;default:0"`

	gorm.Model
}

// MaxForwardExtremities is how many graph leaves one room may hold, and it is the specification's
// own ceiling: prev_events carries at most 20 ids, so a room recorded with more leaves than that
// cannot be built on without silently citing fewer than it holds. [RepairRoomGraphLeaves] keeps
// the deepest this many, which is also what a send cites.
const MaxForwardExtremities = 20

// ForwardExtremity records that an event is a leaf of a room's graph: no other
// event cites it in prev_events. New events attach to the leaves, so this is the set
// that decides where the next event goes, and the set that has to converge between
// servers for a room to stay one room.
//
// It is kept as rows rather than derived on the fly because deriving it means asking
// which of a room's events are not named by any other event - a full scan of the room
// on every send. Depth and OriginServerTS ride along so the leaves can be ordered the
// way the specification asks, deepest first, and TopoPos rides along because a claimed
// depth is the sending server's own number: an event kept as an outlier can name the
// largest depth in the room while sitting in a branch from 2021, and a leaf chosen on
// that claim attaches a new message to a decade-old fork.
type ForwardExtremity struct {
	RoomID         string `json:"room_id" gorm:"uniqueIndex:uq_extremity_event,priority:1;index:idx_extremity_room,priority:1;size:255"`
	EventID        string `json:"event_id" gorm:"uniqueIndex:uq_extremity_event,priority:2;size:255"`
	Depth          int64  `json:"depth" gorm:"index:idx_extremity_room,priority:2"`
	OriginServerTS int64  `json:"origin_server_ts" gorm:"index:idx_extremity_room,priority:3"`
	// TopoPos is the graph position of the event this row names, copied when the row is
	// written. It leads the order in which leaves are read, and [RepairGraphLeaves] refreshes
	// it along with the set itself.
	TopoPos int64 `json:"-"`

	gorm.Model
}

// PrevEventIDs names the graph edges of a stored event: the events this one says it was
// built on. An id there that this server does not hold is a hole in the room's history that
// the room itself pointed at.
func (e *Event) PrevEventIDs() []string { return decodeStringList(e.PrevEvents) }

// decodeStringList decodes a JSON array of strings, returning nothing for a column
// that was never filled.
func decodeStringList(raw string) []string {
	if raw == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

// Matrix converts the stored event into its wire representation. Age is
// derived from the current time.
func (e *Event) Matrix() matrix.Event {
	content := matrix.RawMessage(e.Content)
	if len(content) == 0 {
		content = matrix.RawMessage("{}")
	}
	ev := matrix.Event{
		RoomID:         e.RoomID,
		Type:           e.Type,
		Sender:         e.Sender,
		OriginServerTS: e.OriginServerTS,
		ID:             e.EventID,
		Content:        content,
		Depth:          e.Depth,
		PrevEvents:     decodeStringList(e.PrevEvents),
		AuthEvents:     decodeStringList(e.AuthEvents),
	}
	// The stored PDU carries what the columns cannot: the origin server name, the
	// content hashes and the server signature. A client that checks an event for
	// itself - a key-sharing dialog, a bridge, an audit tool - needs those fields,
	// and they only exist in the form that was signed.
	if e.JSON != "" {
		if pdu := matrix.MustParseObject([]byte(e.JSON)); len(pdu) > 0 {
			if origin, ok := pdu["origin"].(string); ok {
				ev.Origin = origin
			}
			if hashes, ok := pdu["hashes"].(matrix.Object); ok {
				ev.Hashes = hashes
			}
			if signatures, ok := pdu["signatures"].(matrix.Object); ok {
				ev.Signatures = signatures
			}
			// What a server annotated an event with is kept: the content a state event
			// replaced, and the sender of the event it replaced.
			if unsigned, ok := pdu["unsigned"].(matrix.Object); ok && len(unsigned) > 0 {
				ev.Unsigned = unsigned
			}
			// MSC4354's `sticky` is a top-level member of the event, and it comes from the signed
			// form rather than a column: the duration is part of what was hashed, so the copy that
			// a peer signed is the only answer that cannot disagree with the event's own id. A
			// redaction destroys it - it is not a protected field - so a redacted row never
			// reports one, whatever its stored copy still holds.
			if !e.Redacted {
				if sticky, ok := pdu["sticky"].(matrix.Object); ok {
					if duration, ok := stickyNumber(sticky["duration_ms"]); ok && duration > 0 {
						ev.Sticky = &matrix.Sticky{DurationMS: duration}
					}
				}
			}
		}
		// A redacted event is served from its columns, never from the stored copy:
		// the stored copy still contains the content the redaction destroyed, and a
		// redaction that leaves the original readable has not redacted anything.
		if !e.Redacted {
			ev.Stored = matrix.RawMessage(e.JSON)
		}
	}
	// A state event carries state_key even when the key is the empty string.
	// Rows written before the IsState column existed are recognised by their
	// non-empty key, which is all that can be recovered about them.
	if e.IsState || e.StateKey != "" {
		key := e.StateKey
		ev.StateKey = &key
	}
	if e.Type == matrix.TypeRedaction {
		// The redaction target is a top level field of the event, even though
		// Lattice keeps it in the serialised content.
		var content matrix.RedactionContent
		if err := matrix.DecodeContent(matrix.RawMessage(e.Content), &content); err == nil {
			ev.Redacts = content.Redacts
		}
	}
	age := time.Now().UnixMilli() - e.OriginServerTS
	if age < 0 {
		age = 0
	}
	// Age is derived, so it is written last and alone would overwrite what the stored copy
	// carries: the content a state event replaced, and who made that one. Those belong to
	// the event as its server signed it, and a client told about a membership change without
	// being told what changed cannot show the difference.
	if ev.Unsigned == nil {
		ev.Unsigned = matrix.Object{}
	}
	ev.Unsigned["age"] = age
	if e.Redacted {
		evidence := matrix.Object{}
		if e.RedactionReason != "" {
			evidence["reason"] = e.RedactionReason
		}
		if e.RedactionEvent != "" {
			evidence = matrix.MustParseObject([]byte(e.RedactionEvent))
		}
		ev.Unsigned["redacted_because"] = evidence
		if e.Type != matrix.TypeMember && e.Type != matrix.TypeCreate {
			ev.Content = matrix.RawMessage("{}")
		}
	}
	return ev
}

// EventRepo is the contract for event storage access.
type EventRepo interface {
	Create(event *Event) error
	Get(eventID string) (*Event, error)
	GetInRoom(roomID, eventID string) (*Event, error)
	// GetByIDs loads many events in one query, keyed by event id. A caller that
	// asks for an id the database does not have simply finds no entry for it.
	GetByIDs(ids []string) (map[string]*Event, error)
	// ByPositions loads the events of one room that sit at the given stream
	// positions, keyed by position: one query for the newest reply of every thread
	// in a listing.
	ByPositions(roomID string, positions []uint64) (map[uint64]*Event, error)
	ListByIDs(ids []string) ([]*Event, error)
	// History returns events of a room ordered by their place in the graph,
	// descending when dir is "b" (backwards) and ascending when dir is "f". from
	// is the exclusive stream position of the event to start at; the walk itself
	// goes through the graph, so an event that arrived late but sits early in the
	// room is walked early.
	// History walks a room's graph from a stream position, oldest-side or newest-side first.
	// includeFrom decides what the position the token names is: when it is set, that event is the
	// first row of a backward page (a /messages, whose token is the newest thing the client holds);
	// when it is not, the page starts on the far side of it (a neighbour block, asked *around* an
	// event it already has). A forward page starts past the token either way.
	History(roomID string, from uint64, dir string, limit int, notBefore uint64, includeFrom bool) ([]*Event, error)
	// TopoPositionsOf lists the graph positions held for these events, skipping
	// the ones this server does not hold. A caller counting where a new event
	// belongs asks its predecessors that question.
	TopoPositionsOf(eventIDs []string) ([]int64, error)
	// TopoPositionOf returns the graph position of one event, and whether it is held.
	TopoPositionOf(eventID string) (int64, bool)
	// HighestTopoPosition is the largest graph position a room holds, or 0 when it
	// holds no counted event yet.
	HighestTopoPosition(roomID string) (int64, error)
	// SetTopoPosition records a counted graph position.
	SetTopoPosition(eventID string, topo int64) error
	// RoomsOfCountedEvents lists the rooms holding events whose graph position was
	// never counted, so a repair pass can walk them one room at a time.
	RoomsNeedingTopoPositions(limit int) ([]string, error)
	// RoomEventsForTopoRepair lists one room's events with their predecessors, in
	// the order a walk over the graph settles: by claimed depth, then by arrival.
	// A repair pass counts positions over that order and writes them back.
	RoomEventsForTopoRepair(roomID string, limit int) ([]*Event, error)
	// TimelineUntil reads a room's events in a window of the stream, oldest first, capped at
	// the newest end: what a reader that stopped at `since` should be shown, up to and
	// including `until`. A leave section needs exactly that bound - a former member is shown
	// what happened while they were there.
	TimelineUntil(roomID string, since, until uint64, limit int) ([]*Event, error)
	// StateHistory lists every version of one state key of a room in the order the room
	// applied them, oldest first. MSC2675 asks what a user's membership was at the moment
	// an event happened, and the room's own membership events are the only record of it.
	StateHistory(roomID, eventType, stateKey string) ([]*Event, error)
	// Timeline returns the events of a room with a stream position greater than
	// since, oldest first.
	Timeline(roomID string, since uint64, limit int) ([]*Event, error)
	// Sticky lists the unexpired sticky events of a room that arrived after a stream
	// position, oldest first: the `sticky.events` section of a sync.
	Sticky(roomID string, nowMS int64, after uint64, limit int) ([]*Event, error)
	// StickyOfMember returns the newest unexpired `m.rtc.member` event with which `sender`
	// joined `slotID` under `memberID`, or nil when none of their memberships is still live.
	StickyOfMember(roomID, slotID, sender, memberID string, nowMS int64) (*Event, error)
	// StickyOfSender lists a sender's still-live sticky events in one room, newest first:
	// the identities to take away from an SFU when that person leaves.
	StickyOfSender(roomID, sender string, nowMS int64) ([]*Event, error)
	// StickyFromServer lists a room's still-live sticky events sent from one homeserver,
	// newest first: what an existing server owes a server that has just joined the room.
	StickyFromServer(roomID, serverName string, nowMS int64) ([]*Event, error)
	// ClearSticky drops an event's stickiness, which is what a redaction does to it.
	ClearSticky(eventID string) error
	// TimelineCount counts the events a timeline read would cover.
	TimelineCount(roomID string, since uint64) (int, error)
	// TimelineFor returns timeline events for a set of rooms.
	TimelineFor(roomIDs []string, since uint64, limit int) ([]*Event, error)
	// LatestStreamPos returns the highest stream position in use.
	LatestStreamPos() (uint64, error)
	// LatestRoomStreamPos returns the highest stream position of a room.
	LatestRoomStreamPos(roomID string) (uint64, error)
	// LatestPosForRooms returns, per room, the stream position of the newest event this
	// server holds for it - including state that arrived without a copy in the timeline,
	// because the room moved on this server all the same. A room with no events is absent
	// from the answer. Sliding sync orders a user's rooms by this and asks for the whole
	// list in one query: the order of the room list is the endpoint's subject, so it cannot
	// be settled by walking the rooms one at a time.
	LatestPosForRooms(roomIDs []string) (map[string]uint64, error)
	// LatestBumpPos returns, per room, the stream position of the newest event that counts
	// as real activity for a room list: a message, an encrypted message, a sticker, a call
	// or a poll, not a rename or a membership change. The set is the one MSC4186 names for
	// bump_stamp.
	LatestBumpPos(roomIDs []string) (map[string]uint64, error)
	// Count returns the number of persisted events.
	Count() (int64, error)
	// MarkRedacted remembers the redaction evidence for an event and reports
	// whether an unredacted event with that id existed.
	MarkRedacted(eventID, reason, redactionEvent string) (bool, error)
	// PromoteToTimeline moves an event that was kept as an outlier into a room's
	// timeline at a new stream position, and reports whether it did so.
	PromoteToTimeline(eventID string, streamPos uint64) (bool, error)
	// RecentEventIDs returns the ids of the most recent events of a room,
	// used to build prev_events.
	RecentEventIDs(roomID string, limit int, excludeType string) ([]string, error)
	// ForwardExtremities lists the leaves of a room's graph, deepest first, which is
	// what a new event attaches to.
	ForwardExtremities(roomID string, limit int) ([]string, error)
	// AdvanceForwardExtremities replaces the leaves a new event cited with the new
	// event, so the graph has one leaf again rather than one per fork.
	AdvanceForwardExtremities(roomID string, consumed []string, added *ForwardExtremity) error
	// RepairGraphLeaves rebuilds the recorded leaves of every room from the graph: a row
	// whose event another held event cites is a leaf that was walked past, and an event that
	// nothing cites and that is in no row is a leaf nobody will build on. Every room is capped
	// at [MaxForwardExtremities]. It returns the rows dropped and written, and it is idempotent.
	RepairGraphLeaves() (dropped int64, written int64, err error)
	// RepairRoomGraphLeaves rebuilds one room's leaves the same way and keeps at most `keep`
	// of them, deepest first; a `keep` of zero or less leaves the set uncapped. It is what a
	// room needs the moment a join writes it, when the boot-time pass is long over.
	RepairRoomGraphLeaves(roomID string, keep int) (dropped int64, written int64, err error)
	// HistoryByTimestamp finds events around an origin_server_ts; "b" searches
	// backwards in time, "f" forwards.
	HistoryByTimestamp(roomID string, ts int64, dir string, limit int) ([]*Event, error)
	// Relations lists the unredacted events that relate to a target event.
	Relations(query RelationQuery) ([]*Event, error)
	// LatestActivity returns the stream position of the most recent event each
	// sender wrote in a room; room summaries use it to pick the members a client
	// is most likely to care about.
	LatestActivity(roomID string) (map[string]uint64, error)
	// ThreadsFor lists the m.thread relations of a room whose root is one of
	// the given event ids, oldest first.
	ThreadsFor(roomID string, rootIDs []string) ([]*Event, error)
	// ThreadStats aggregates the unredacted m.thread replies of a room per root,
	// which is what the threads listing needs: counting them in SQL instead of
	// loading every reply of every thread.
	ThreadStats(roomID, userID string) ([]ThreadStat, error)
	// CountBefore counts events of a room before a stream position.
	CountBefore(roomID string, pos uint64) (int64, error)
	// Search lists unredacted events whose content mentions every term, newest
	// first. Server-side search is deliberately a plain substring match: no
	// tokenizer, no stemming, ASCII case folding only.
	Search(filter SearchQuery) ([]*Event, error)
}

// SearchQuery narrows [EventRepo.Search]. An empty slice means "no filter on
// this field"; an empty RoomIDs list matches nothing, because the caller decides
// which rooms the requester may read.
type SearchQuery struct {
	RoomIDs    []string
	NotRooms   []string
	Types      []string
	NotTypes   []string
	Senders    []string
	NotSenders []string
	// Terms are AND-ed: every term has to appear in the serialised content.
	Terms []string
	// Keys restrict matching to fields of the event in the dotted form of the
	// search endpoint ("content.body", "type"). An empty list matches the whole
	// content; a key naming nothing this server stores does not narrow it down.
	Keys   []string
	Limit  int
	Offset int
}

// EventRepoImpl is the GORM backed EventRepo.
type EventRepoImpl struct {
	db *gorm.DB
}

// Create implements [EventRepo].
func (r *EventRepoImpl) Create(event *Event) error {
	return r.db.Create(event).Error
}

// Get implements [EventRepo].
func (r *EventRepoImpl) Get(eventID string) (*Event, error) {
	var event Event
	err := r.db.Where("event_id = ?", eventID).First(&event).Error
	return &event, err
}

// GetInRoom implements [EventRepo].
func (r *EventRepoImpl) GetInRoom(roomID, eventID string) (*Event, error) {
	var event Event
	err := r.db.Where("room_id = ? AND event_id = ?", roomID, eventID).
		First(&event).Error
	return &event, err
}

// GetByIDs implements [EventRepo]. One SELECT covers every id, which is the
// point: the sync and history paths hydrate state blocks and notification lists
// from id columns, and doing that one row at a time is an N+1 on the hot path.
func (r *EventRepoImpl) GetByIDs(ids []string) (map[string]*Event, error) {
	events, err := r.ListByIDs(ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*Event, len(events))
	for _, event := range events {
		out[event.EventID] = event
	}
	return out, nil
}

// ListByIDs implements [EventRepo].
func (r *EventRepoImpl) ListByIDs(ids []string) ([]*Event, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var events []*Event
	err := r.db.Where("event_id IN ?", ids).Order("stream_pos asc").Find(&events).Error
	return events, err
}

// hiddenFromTimeline keeps two kinds of event out of what clients read as a room's
// history: events that failed their auth checks against the room's current state - the
// specification is precise about that, they are stored and later events may cite them,
// but they are not sent to clients and not applied to the state - and events that only
// arrived as another server's state. Federation and state reads, which do have to see
// both, do not call this.
func hiddenFromTimeline(q *gorm.DB) *gorm.DB {
	return q.Where("soft_failed = ? AND not_in_timeline = ?", false, false)
}

// History implements [EventRepo].
//
// The walk goes through the graph. A token still names an event by its stream position, because
// that is what a client was handed, and that event's graph position is what the page is cut at.
// A token that names no event of this room - a sync token, or the `end` of a room this server
// knows nothing newer about - has no graph position to speak of, and then the arrival bound is
// all there is and does the right thing: the newest events of the room, newest first.
//
// includeFrom moves that cut by one event, and only in the direction that can ask for it. A
// backward page whose token names the newest event the reader holds has to start *at* it - a
// client paging from a `/sync` position is asking what happened around here, and dropping the
// event at the token answers "anything but here". A forward walk ignores the flag: forward from a
// token means past it. `notBefore`, the far bound, is inclusive either way: it names the event a
// window was asked to stop at, and a window that loses its far edge leaves a hole in the room.
func (r *EventRepoImpl) History(roomID string, from uint64, dir string, limit int, notBefore uint64, includeFrom bool) ([]*Event, error) {
	var events []*Event
	q := hiddenFromTimeline(r.db.Where("room_id = ?", roomID))
	if from > 0 {
		// Which way the page runs chooses the comparison; includeFrom chooses whether the event the
		// token names falls on this side of the cut or the other. A forward walk is never inclusive:
		// a reader with a token holds that event already, and asking forward means what is next.
		comparison := " < "
		if dir == "f" {
			comparison = " > "
		} else if includeFrom {
			comparison = " <= "
		}
		if anchor, ok := r.topoOfStreamPos(roomID, from); ok {
			q = q.Where("topo_pos"+comparison+"?", anchor)
		} else if dir == "f" {
			q = q.Where("stream_pos > ?", from)
		} else if includeFrom {
			q = q.Where("stream_pos <= ?", from)
		} else {
			q = q.Where("stream_pos < ?", from)
		}
	}
	if notBefore > 0 {
		if anchor, ok := r.topoOfStreamPos(roomID, notBefore); ok {
			q = q.Where("topo_pos >= ?", anchor)
		} else {
			q = q.Where("stream_pos >= ?", notBefore)
		}
	}
	order := "topo_pos desc, stream_pos desc"
	if dir == "f" {
		order = "topo_pos asc, stream_pos asc"
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.Order(order).Find(&events).Error
	return events, err
}

// topoOfStreamPos answers where the event a token names sits in the graph. It is held only
// for a stream position this room wrote, which is the difference between a token of this
// room's walk and a token taken from the account's sync.
func (r *EventRepoImpl) topoOfStreamPos(roomID string, streamPos uint64) (int64, bool) {
	var event Event
	err := r.db.Select("topo_pos").Where("room_id = ? AND stream_pos = ?", roomID, streamPos).First(&event).Error
	if err != nil || event.TopoPos == 0 {
		return 0, false
	}
	return event.TopoPos, true
}

// TopoPositionsOf implements [EventRepo].
func (r *EventRepoImpl) TopoPositionsOf(eventIDs []string) ([]int64, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	var positions []int64
	err := r.db.Model(&Event{}).Where("event_id IN ? AND topo_pos > 0", eventIDs).Pluck("topo_pos", &positions).Error
	return positions, err
}

// TopoPositionOf implements [EventRepo].
func (r *EventRepoImpl) TopoPositionOf(eventID string) (int64, bool) {
	var event Event
	err := r.db.Select("topo_pos").Where("event_id = ?", eventID).First(&event).Error
	if err != nil || event.TopoPos == 0 {
		return 0, false
	}
	return event.TopoPos, true
}

// HighestTopoPosition implements [EventRepo].
func (r *EventRepoImpl) HighestTopoPosition(roomID string) (int64, error) {
	var highest int64
	err := r.db.Model(&Event{}).Where("room_id = ?", roomID).
		Select("COALESCE(MAX(topo_pos), 0)").Scan(&highest).Error
	return highest, err
}

// SetTopoPosition implements [EventRepo].
func (r *EventRepoImpl) SetTopoPosition(eventID string, topo int64) error {
	return r.db.Model(&Event{}).Where("event_id = ?", eventID).
		Update("topo_pos", topo).Error
}

// RoomsNeedingTopoPositions implements [EventRepo].
func (r *EventRepoImpl) RoomsNeedingTopoPositions(limit int) ([]string, error) {
	var rooms []string
	q := r.db.Model(&Event{}).Where("coalesce(topo_pos, 0) = 0").Distinct().Order("room_id asc").Pluck("room_id", &rooms)
	if err := q.Error; err != nil {
		return nil, err
	}
	if limit > 0 && len(rooms) > limit {
		rooms = rooms[:limit]
	}
	return rooms, nil
}

// RoomEventsForTopoRepair implements [EventRepo].
func (r *EventRepoImpl) RoomEventsForTopoRepair(roomID string, limit int) ([]*Event, error) {
	var events []*Event
	q := r.db.Select("event_id", "prev_events", "depth", "origin_server_ts", "stream_pos",
		"coalesce(topo_pos, 0) AS topo_pos").
		Where("room_id = ?", roomID).
		Order("depth asc, origin_server_ts asc, stream_pos asc")
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.Find(&events).Error
	return events, err
}

// TimelineUntil implements [EventRepo].
func (r *EventRepoImpl) TimelineUntil(roomID string, since, until uint64, limit int) ([]*Event, error) {
	if until <= since {
		return nil, nil
	}
	var events []*Event
	q := hiddenFromTimeline(r.db.Where("room_id = ? AND stream_pos > ? AND stream_pos <= ?", roomID, since, until))
	// Which events are in the window is a question about arrival - that is what a reader has not
	// been shown yet. Which of them to keep when they do not fit, and in what order to hand them
	// over, are questions about the graph.
	if limit > 0 {
		q = q.Order("topo_pos desc, stream_pos desc").Limit(limit)
	} else {
		q = q.Order("topo_pos asc, stream_pos asc")
	}
	err := q.Find(&events).Error
	if err != nil {
		return nil, err
	}
	for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
		events[left], events[right] = events[right], events[left]
	}
	return events, nil
}

// StateHistory implements [EventRepo].
func (r *EventRepoImpl) StateHistory(roomID, eventType, stateKey string) ([]*Event, error) {
	var events []*Event
	// Not hiddenFromTimeline: a state event that never showed in a timeline window still
	// happened, and a membership that arrived as state is exactly what the caller is
	// reconstructing. Only an event this server's state does not support is left out.
	err := r.db.Where("room_id = ? AND type = ? AND state_key = ? AND soft_failed = ?",
		roomID, eventType, stateKey, false).Order("stream_pos asc").Find(&events).Error
	return events, err
}

// Timeline implements [EventRepo].
func (r *EventRepoImpl) Timeline(roomID string, since uint64, limit int) ([]*Event, error) {
	return r.TimelineFor([]string{roomID}, since, limit)
}

// TimelineCount counts the events a timeline read of a room would cover. It is how a sync decides
// whether to say "limited": the answer is about how much there is, not about how much a probe
// happened to bring back.
func (r *EventRepoImpl) TimelineCount(roomID string, since uint64) (int, error) {
	var count int64
	err := hiddenFromTimeline(r.db.Model(&Event{})).
		Where("room_id = ? AND stream_pos > ?", roomID, since).
		Count(&count).Error
	return int(count), err
}

// TimelineFor implements [EventRepo].
// TimelineFor reads the events of rooms that came after a position, newest window first.
//
// A limit on a timeline means "the end of it", which is what makes a first /sync usable: a client
// that has never seen the room is shown what happened last and given a token to walk backwards.
// Cutting the other end off hands that client the room's first ten events, calls the rest
// "limited", and points prev_batch at the beginning - so the room looks like it stopped moving
// years ago.
func (r *EventRepoImpl) TimelineFor(roomIDs []string, since uint64, limit int) ([]*Event, error) {
	if len(roomIDs) == 0 {
		return nil, nil
	}
	var events []*Event
	q := hiddenFromTimeline(r.db.Where("room_id IN ? AND stream_pos > ?", roomIDs, since))
	// The window is the end of the room's graph, not the end of the arrival log. A peer that hands
	// events over backwards would otherwise fill a client's window with the room's past and leave
	// the room's newest message outside every window the client is given - which is how a room
	// that joined successfully came to look as though nothing was ever sent in it.
	if limit > 0 {
		q = q.Order("topo_pos desc, stream_pos desc").Limit(limit)
	} else {
		q = q.Order("topo_pos asc, stream_pos asc")
	}
	err := q.Find(&events).Error
	if err != nil {
		return nil, err
	}
	for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
		events[left], events[right] = events[right], events[left]
	}
	return events, nil
}

// LatestStreamPos implements [EventRepo].
func (r *EventRepoImpl) LatestStreamPos() (uint64, error) {
	var pos *uint64
	err := r.db.Model(&Event{}).Select("max(stream_pos)").Scan(&pos).Error
	if err != nil {
		return 0, err
	}
	if pos == nil {
		return 0, nil
	}
	return *pos, nil
}

// LatestPosForRooms implements [EventRepo].
func (r *EventRepoImpl) LatestPosForRooms(roomIDs []string) (map[string]uint64, error) {
	out := map[string]uint64{}
	if len(roomIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		RoomID string
		Pos    uint64
	}
	if err := r.db.Model(&Event{}).
		Where("room_id IN ?", roomIDs).
		Select("room_id, max(stream_pos) as pos").
		Group("room_id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, entry := range rows {
		out[entry.RoomID] = entry.Pos
	}
	return out, nil
}

// LatestBumpPos implements [EventRepo].
func (r *EventRepoImpl) LatestBumpPos(roomIDs []string) (map[string]uint64, error) {
	out := map[string]uint64{}
	if len(roomIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		RoomID string
		Pos    uint64
	}
	if err := hiddenFromTimeline(r.db.Model(&Event{})).
		Where("room_id IN ? AND type IN ?", roomIDs, bumpEventTypes).
		Select("room_id, max(stream_pos) as pos").
		Group("room_id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, entry := range rows {
		out[entry.RoomID] = entry.Pos
	}
	return out, nil
}

// bumpEventTypes are the event types that count as a room's last real activity, which is
// what MSC4186 lists for bump_stamp: what somebody did in the room, not what happened to
// its paperwork.
var bumpEventTypes = []string{
	"m.room.create", "m.room.message", "m.room.encrypted", "m.sticker",
	"m.call.invite", "m.poll.start", "m.beacon_info",
}

// LatestRoomStreamPos implements [EventRepo].
func (r *EventRepoImpl) LatestRoomStreamPos(roomID string) (uint64, error) {
	var pos *uint64
	err := r.db.Model(&Event{}).Where("room_id = ?", roomID).
		Select("max(stream_pos)").Scan(&pos).Error
	if err != nil {
		return 0, err
	}
	if pos == nil {
		return 0, nil
	}
	return *pos, nil
}

// Count implements [EventRepo].
func (r *EventRepoImpl) Count() (int64, error) {
	var n int64
	err := r.db.Model(&Event{}).Count(&n).Error
	return n, err
}

// MarkRedacted implements [EventRepo]. It reports whether an unredacted event
// was found, which lets callers answer with M_NOT_FOUND for a target that is
// already gone instead of silently redacting nothing.
func (r *EventRepoImpl) MarkRedacted(eventID, reason, redactionEvent string) (bool, error) {
	result := r.db.Model(&Event{}).Where("event_id = ? AND redacted = ?", eventID, false).
		Updates(map[string]any{
			"redacted":         true,
			"redaction_reason": reason,
			"redaction_event":  redactionEvent,
			// MSC4354: `sticky` is not a field redaction protects, so a redacted sticky event
			// is an ordinary event. Clearing the expiry here rather than at every reader is what
			// keeps "redacted" and "sticky" from disagreeing - a redacted event that still
			// answered the sticky query would keep being delivered to every joined client,
			// eagerly, forever.
			"sticky_expires_ts": 0,
		})
	return result.RowsAffected > 0, result.Error
}

// PromoteToTimeline implements [EventRepo]. An event is an outlier because this server
// learned it as somebody else's history - the state handed over by a join, a state event
// named in another server's description of the room. When the same event arrives as part
// of what happened here, it belongs in the timeline: an event a client is never shown is a
// room's own history with a hole in it. The position moves because this server is only now
// seeing the event happen.
func (r *EventRepoImpl) PromoteToTimeline(eventID string, streamPos uint64) (bool, error) {
	result := r.db.Model(&Event{}).Where("event_id = ? AND not_in_timeline = ?", eventID, true).
		Updates(map[string]any{
			"not_in_timeline": false,
			"stream_pos":      streamPos,
		})
	return result.RowsAffected > 0, result.Error
}

// RecentEventIDs implements [EventRepo].
func (r *EventRepoImpl) RecentEventIDs(roomID string, limit int, excludeType string) ([]string, error) {
	var ids []string
	q := r.db.Model(&Event{}).Where("room_id = ?", roomID)
	if excludeType != "" {
		q = q.Where("type <> ?", excludeType)
	}
	err := q.Order("stream_pos desc").Limit(limit).Pluck("event_id", &ids).Error
	return ids, err
}

// ForwardExtremities implements [EventRepo].
func (r *EventRepoImpl) ForwardExtremities(roomID string, limit int) ([]string, error) {
	var ids []string
	q := r.db.Model(&ForwardExtremity{}).Where("room_id = ?", roomID)
	// This server's own count of where a leaf sits leads, because `depth` is what the sender
	// wrote: a row naming a stale depth makes a new event attach to a fork nobody is on, and a
	// message sent now then lands in the middle of 2021 for every other server in the room.
	q = q.Order("topo_pos desc, depth desc, origin_server_ts desc, event_id desc")
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.Pluck("event_id", &ids).Error
	return ids, err
}

// AdvanceForwardExtremities implements [EventRepo].
func (r *EventRepoImpl) AdvanceForwardExtremities(roomID string, consumed []string, added *ForwardExtremity) error {
	if len(consumed) > 0 {
		if err := r.db.Where("room_id = ? AND event_id IN ?", roomID, consumed).
			Unscoped().Delete(&ForwardExtremity{}).Error; err != nil {
			return err
		}
	}
	if added == nil {
		return nil
	}
	added.RoomID = roomID
	return r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(added).Error
}

// RepairGraphLeaves implements [EventRepo].
//
// Two wrongs are in this table when it has been written by the paths that missed a step, and the
// graph is the only thing that can tell them apart. A row whose event is cited by another event
// this server holds names a leaf that was walked past, and it stays wrong forever: every send
// reads the table and never the graph. An event that nothing cites and that has no row is a leaf
// no new event will ever attach to, which is a branch that stops growing here.
//
// An event kept as an outlier is not a leaf either, whatever its row says. It was stored as
// somebody's description of their past - the state a join handed over, an event named as
// authority - and building on it would attach what happens here to a piece of history the room
// itself does not show its clients.
//
// An event that records no predecessors at all is not a leaf either, and that one is a decision
// rather than an observation. Such a row comes from before prev_events were stored, so the graph
// says nothing about it: taken literally, every one of them is a leaf, and a room upgraded from
// that build would gain a fork per event in it. The rule the upgrade has always used stands - the
// room's newest event is where the next one attaches - and [seedForwardExtremities] still writes
// it for the rooms this walk leaves untouched.
//
// The walk needs SQLite's JSON1: a prev_events array is expanded with json_each, and a
// malformed array is answered by json_valid first because json_each is an error, not an empty
// set, on anything that is not an array.
func (r *EventRepoImpl) RepairGraphLeaves() (int64, int64, error) {
	// Rooms are rebuilt one at a time because the cap is a per-room rule, and a room's graph is
	// bounded by what this server was handed for it rather than by anything global.
	var roomIDs []string
	if err := r.db.Model(&Event{}).Distinct().Where("deleted_at is null").Pluck("room_id", &roomIDs).Error; err != nil {
		return 0, 0, err
	}
	var dropped, written int64
	for _, roomID := range roomIDs {
		d, w, err := r.RepairRoomGraphLeaves(roomID, MaxForwardExtremities)
		if err != nil {
			return dropped, written, err
		}
		dropped += d
		written += w
	}
	// Rows an older build soft-deleted are gone outright: no read in this file sees them, and
	// the one thing they still take part in is the unique index over room and event.
	if err := r.db.Where("deleted_at IS NOT NULL").Unscoped().Delete(&ForwardExtremity{}).Error; err != nil {
		return dropped, written, err
	}
	return dropped, written, nil
}

// RepairRoomGraphLeaves implements [EventRepo].
//
// The cap is not a courtesy to the database, it is the difference between a room that works and
// one that does not. A new event cites the leaves this table names, and an event can name at most
// [MaxForwardExtremities] predecessors, so a room recorded with more leaves than that cannot be
// built on honestly: this server was already citing fewer than it holds, and every peer then has
// to place what it sends inside a fork. Measured in a room joined the day this was found: 123
// rows for 172 events, because a state snapshot arrives as events whose predecessors this server
// does not hold, and every one of those is, read literally, a leaf.
//
// So the deepest `keep` are kept and the rest are dropped. Which of them are deepest is decided
// in the same order [ForwardExtremities] reads in, so what survives is exactly what a send would
// have cited anyway.
func (r *EventRepoImpl) RepairRoomGraphLeaves(roomID string, keep int) (int64, int64, error) {
	// Two kinds of row are wrong in the way a table drifts: one naming an event another held
	// event cites - a leaf that was walked past and never retired - and one naming an event this
	// server will not build on for a reason the event itself says: kept as an outlier (somebody's
	// history rather than what happened here), rejected, or gone.
	result := r.db.Exec(`
		delete from forward_extremities
		where room_id = ? and deleted_at is null and (
			not exists (
				select 1 from events e
				where e.room_id = forward_extremities.room_id
				  and e.event_id = forward_extremities.event_id
				  and e.deleted_at is null
				  and e.not_in_timeline = 0 and e.rejected_reason = ''
			)
			or exists (
				select 1 from events c, json_each(coalesce(nullif(c.prev_events, ''), '[]')) j
				where json_valid(c.prev_events)
				  and c.room_id = forward_extremities.room_id
				  and c.deleted_at is null
				  and c.event_id <> forward_extremities.event_id
				  and j.value = forward_extremities.event_id
			)
		)`, roomID)
	if result.Error != nil {
		return 0, 0, result.Error
	}
	dropped := result.RowsAffected

	// How many rows may still be written is asked before the candidates are read, because a
	// capped room has to choose the deepest of a crowd rather than take the crowd. An event
	// citing only predecessors this server does not hold has no counted position of its own to
	// fall back on, so the query ranks it by the highest position in the room it belongs to -
	// which is where a leaf that arrived unattached really sits.
	var held int64
	if err := r.db.Model(&ForwardExtremity{}).Where("room_id = ? AND deleted_at IS NULL", roomID).
		Count(&held).Error; err != nil {
		return dropped, 0, err
	}
	slots := int64(-1)
	if keep > 0 {
		slots = int64(keep) - held
		if slots < 0 {
			slots = 0
		}
	}
	if slots == 0 {
		// The room already holds deeper leaves than anything written here could be.
		return dropped, 0, r.trimRoomLeaves(roomID, keep)
	}
	type leaf struct {
		EventID        string
		Depth          int64
		OriginServerTS int64
		RankPos        int64
	}
	var missing []leaf
	query := r.db.Raw(`
		select e.event_id, e.depth, e.origin_server_ts,
		       (case when coalesce(e.topo_pos, 0) > 0 then e.topo_pos
		             else (select coalesce(max(x.topo_pos), 0) from events x
		                   where x.room_id = e.room_id and x.deleted_at is null) end) as rank_pos
		from events e
		where e.room_id = ? and e.deleted_at is null and e.not_in_timeline = 0 and e.rejected_reason = ''
		  and coalesce(e.prev_events, '') <> ''
		  and not exists (
		      select 1 from events c, json_each(coalesce(nullif(c.prev_events, ''), '[]')) j
		      where json_valid(c.prev_events)
		        and c.room_id = e.room_id and c.deleted_at is null
		        and c.event_id <> e.event_id and j.value = e.event_id
		  )
		  and not exists (
		      select 1 from forward_extremities f
		      where f.deleted_at is null and f.room_id = e.room_id and f.event_id = e.event_id
		  )
		order by rank_pos desc, e.origin_server_ts desc, e.depth desc, e.event_id desc`, roomID)
	if slots > 0 {
		query = query.Limit(int(slots))
	}
	if err := query.Scan(&missing).Error; err != nil {
		return dropped, 0, err
	}
	written := int64(0)
	for _, row := range missing {
		record := &ForwardExtremity{
			RoomID:         roomID,
			EventID:        row.EventID,
			Depth:          row.Depth,
			OriginServerTS: row.OriginServerTS,
			TopoPos:        row.RankPos,
		}
		if err := r.db.Clauses(clause.OnConflict{DoNothing: true}).Create(record).Error; err != nil {
			return dropped, written, err
		}
		written++
	}
	// The positions of the rows that stay are refreshed: they were copied from events that may
	// have been counted after the row was written, and a leaf read at a position it no longer
	// holds is a leaf sorted in the wrong place.
	if err := r.db.Exec(`
		update forward_extremities set topo_pos = (
		    select e.topo_pos from events e
		    where e.room_id = forward_extremities.room_id and e.event_id = forward_extremities.event_id
		      and e.deleted_at is null
		) where deleted_at is null and room_id = ?`, roomID).Error; err != nil {
		return dropped, written, err
	}
	return dropped, written, r.trimRoomLeaves(roomID, keep)
}

// trimRoomLeaves keeps the deepest `keep` leaves of one room and drops the rest. An uncapped ask
// is a no-op, which is what a caller with no cap means.
func (r *EventRepoImpl) trimRoomLeaves(roomID string, keep int) error {
	if keep <= 0 {
		return nil
	}
	return r.db.Exec(`
		delete from forward_extremities
		where room_id = ? and deleted_at is null
		  and event_id not in (
		      select event_id from forward_extremities
		      where room_id = ? and deleted_at is null
		      order by topo_pos desc, depth desc, origin_server_ts desc, event_id desc
		      limit ?
		  )`, roomID, roomID, keep).Error
}

// HistoryByTimestamp implements [EventRepo].
func (r *EventRepoImpl) HistoryByTimestamp(roomID string, ts int64, dir string, limit int) ([]*Event, error) {
	var events []*Event
	q := hiddenFromTimeline(r.db.Where("room_id = ?", roomID))
	order := "origin_server_ts desc"
	switch dir {
	case "f":
		q = q.Where("origin_server_ts >= ?", ts)
		order = "origin_server_ts asc"
	default:
		q = q.Where("origin_server_ts <= ?", ts)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.Order(order).Find(&events).Error
	return events, err
}

// RelationQuery narrows [EventRepo.Relations].
type RelationQuery struct {
	RoomID  string
	EventID string
	// RelType and EventType narrow the listing; an empty string matches all.
	RelType   string
	EventType string
	Limit     int
	// From and To are stream positions. Which one bounds the start depends on
	// the direction: forward reads above From and below To, backwards reads
	// below From and above To.
	From uint64
	To   uint64
	// Forward reads oldest first; the zero value walks newest first.
	Forward bool
}

// Relations implements [EventRepo].
//
// Redacted relations are never listed. MSC2675 (merged; the "Redactions" part
// of "Event relationships" in the v1.19 client-server spec) says redacted
// relations "should not be taken into consideration in bundled aggregations, nor
// should they be returned from /relations". The target of the relation is not
// covered by that rule: the same MSC states that requesting /relations on a
// redacted event still returns its relations, in line with /context and
// /messages.
func (r *EventRepoImpl) Relations(query RelationQuery) ([]*Event, error) {
	var events []*Event
	q := hiddenFromTimeline(r.db.Where("room_id = ? AND relates_to = ? AND redacted = ?",
		query.RoomID, query.EventID, false))
	if query.RelType != "" {
		q = q.Where("rel_type = ?", query.RelType)
	}
	if query.EventType != "" {
		q = q.Where("type = ?", query.EventType)
	}
	if query.Forward {
		if query.From > 0 {
			q = q.Where("stream_pos > ?", query.From)
		}
		if query.To > 0 {
			q = q.Where("stream_pos < ?", query.To)
		}
	} else {
		if query.From > 0 {
			q = q.Where("stream_pos < ?", query.From)
		}
		if query.To > 0 {
			q = q.Where("stream_pos > ?", query.To)
		}
	}
	if query.Limit > 0 {
		q = q.Limit(query.Limit)
	}
	order := "stream_pos desc"
	if query.Forward {
		order = "stream_pos asc"
	}
	err := q.Order(order).Find(&events).Error
	return events, err
}

// ByPositions implements [EventRepo]. Stream positions are unique; the room
// filter keeps a position from another room out of the answer.
func (r *EventRepoImpl) ByPositions(roomID string, positions []uint64) (map[uint64]*Event, error) {
	out := map[uint64]*Event{}
	if len(positions) == 0 {
		return out, nil
	}
	var events []*Event
	if err := hiddenFromTimeline(r.db.Where("room_id = ? AND stream_pos IN ?", roomID, positions)).
		Find(&events).Error; err != nil {
		return nil, err
	}
	for _, event := range events {
		out[event.StreamPos] = event
	}
	return out, nil
}

// LatestActivity implements [EventRepo]. It scans the events of one room, which
// is why callers only ask when a room has more members than they need.
func (r *EventRepoImpl) LatestActivity(roomID string) (map[string]uint64, error) {
	var rows []struct {
		Sender string
		Pos    uint64
	}
	err := r.db.Model(&Event{}).Where("room_id = ?", roomID).
		Select("sender, max(stream_pos) as pos").Group("sender").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]uint64, len(rows))
	for _, row := range rows {
		out[row.Sender] = row.Pos
	}
	return out, nil
}

// ThreadStat is one aggregated thread: the root it hangs under and how big it
// has grown.
type ThreadStat struct {
	RootID    string
	Replies   int64
	LatestPos uint64
	// Mine counts the replies the requester sent, the input of
	// current_user_participated.
	Mine int64
}

// ThreadStats implements [EventRepo]. Redacted replies stay out of the numbers,
// which is MSC2675's rule for bundled aggregations.
func (r *EventRepoImpl) ThreadStats(roomID, userID string) ([]ThreadStat, error) {
	var stats []ThreadStat
	err := r.db.Model(&Event{}).
		Where("room_id = ? AND rel_type = ? AND relates_to <> ? AND redacted = ?",
			roomID, "m.thread", "", false).
		Select("relates_to AS root_id, COUNT(*) AS replies, MAX(stream_pos) AS latest_pos, "+
			"SUM(CASE WHEN sender = ? THEN 1 ELSE 0 END) AS mine", userID).
		Group("relates_to").Scan(&stats).Error
	return stats, err
}

// ThreadsFor implements [EventRepo], with the same redaction rule as the thread
// aggregation.
func (r *EventRepoImpl) ThreadsFor(roomID string, rootIDs []string) ([]*Event, error) {
	if len(rootIDs) == 0 {
		return nil, nil
	}
	var events []*Event
	err := r.db.Where("room_id = ? AND rel_type = ? AND relates_to IN ? AND redacted = ?",
		roomID, "m.thread", rootIDs, false).
		Order("stream_pos asc").Find(&events).Error
	return events, err
}

// CountBefore implements [EventRepo].
func (r *EventRepoImpl) CountBefore(roomID string, pos uint64) (int64, error) {
	var n int64
	err := r.db.Model(&Event{}).Where("room_id = ? AND stream_pos < ?", roomID, pos).
		Count(&n).Error
	return n, err
}

// Search implements [EventRepo].
func (r *EventRepoImpl) Search(query SearchQuery) ([]*Event, error) {
	q := r.searchScope(query)
	if q == nil {
		return nil, nil
	}
	if query.Limit > 0 {
		q = q.Limit(query.Limit)
	}
	var events []*Event
	err := q.Order("stream_pos desc").Find(&events).Error
	return events, err
}

// searchScope builds the rows a search looks at: readable, unredacted events in
// the searched rooms, narrowed by the filter and every term.
func (r *EventRepoImpl) searchScope(query SearchQuery) *gorm.DB {
	if len(query.RoomIDs) == 0 {
		return nil
	}
	q := hiddenFromTimeline(r.db.Model(&Event{}).Where("room_id IN ? AND redacted = ?", query.RoomIDs, false))
	if len(query.NotRooms) > 0 {
		q = q.Where("room_id NOT IN ?", query.NotRooms)
	}
	if len(query.Types) > 0 {
		q = q.Where("type IN ?", query.Types)
	}
	if len(query.NotTypes) > 0 {
		q = q.Where("type NOT IN ?", query.NotTypes)
	}
	if len(query.Senders) > 0 {
		q = q.Where("sender IN ?", query.Senders)
	}
	if len(query.NotSenders) > 0 {
		q = q.Where("sender NOT IN ?", query.NotSenders)
	}
	for _, term := range query.Terms {
		if term == "" {
			continue
		}
		clause, args := searchTermClause(term, query.Keys)
		q = q.Where(clause, args...)
	}
	return q
}

// searchTermClause restricts one term to the searched fields. A "content.<field>"
// key is read with SQLite's json_extract, an event field such as "type" is a
// column. When no key names something this server stores, the whole content is
// searched rather than nothing.
func searchTermClause(term string, keys []string) (string, []any) {
	like := "%" + escapeLike(term) + "%"
	whole := func() (string, []any) { return "content LIKE ? ESCAPE '\\'", []any{like} }
	if len(keys) == 0 {
		return whole()
	}
	parts := make([]string, 0, len(keys))
	args := make([]any, 0, len(keys))
	for _, key := range keys {
		switch {
		case key == "type" || key == "sender" || key == "room_id":
			parts = append(parts, key+" LIKE ? ESCAPE '\\'")
			args = append(args, like)
		case key == "content":
			parts = append(parts, "content LIKE ? ESCAPE '\\'")
			args = append(args, like)
		case strings.HasPrefix(key, "content."):
			field := strings.TrimPrefix(key, "content.")
			if !searchFieldValid(field) {
				continue
			}
			// A row whose content is not valid JSON cannot match a content field.
			parts = append(parts, "CASE WHEN json_valid(content) THEN COALESCE(json_extract(content, ?), '') LIKE ? ESCAPE '\\' ELSE 0 END")
			args = append(args, "$."+field, like)
		}
	}
	if len(parts) == 0 {
		return whole()
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// searchFieldValid reports whether a dotted field path can be used as a JSON
// path. SQLite rejects a malformed path, and the field arrives from a client.
func searchFieldValid(field string) bool {
	if field == "" {
		return false
	}
	for _, part := range strings.Split(field, ".") {
		if part == "" {
			return false
		}
		for _, r := range part {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			default:
				return false
			}
		}
	}
	return true
}

// escapeLike neutralises the wildcards of LIKE so a search term is matched
// literally.
func escapeLike(term string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(term)
}

// NewEventRepo returns the EventRepo implementation for db.
func NewEventRepo(db *gorm.DB) EventRepo {
	return &EventRepoImpl{db: db}
}

// stickyNumber reads a JSON number that arrived as a float64 or an int64, which is what a decoded
// event object holds for a duration.
func stickyNumber(value any) (int64, bool) {
	switch number := value.(type) {
	case float64:
		return int64(number), true
	case int64:
		return number, true
	case int:
		return int64(number), true
	default:
		return 0, false
	}
}
