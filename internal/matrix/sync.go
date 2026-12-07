package matrix

// SyncResponse is the body of GET /_matrix/client/v3/sync.
type SyncResponse struct {
	NextBatch          string              `json:"next_batch"`
	Rooms              Rooms               `json:"rooms"`
	Presence           *Ephemeral          `json:"presence,omitempty"`
	AccountData        *Ephemeral          `json:"account_data,omitempty"`
	ToDevice           *Ephemeral          `json:"to_device,omitempty"`
	DeviceLists        *DeviceLists        `json:"device_lists,omitempty"`
	DeviceOneTimeCount *DeviceOneTimeCount `json:"device_one_time_keys_count,omitempty"`
	// PushRules carries the whole rule set on the first sync only: the rules decide
	// whether the events in this very response are notifications, so handing them out
	// later through /pushrules makes the first ones wrong. Later syncs leave it out
	// and changes arrive as m.push_rules account data.
	PushRules *Object `json:"pushrules,omitempty"`
	// No omitempty: the list is empty more often than it is full, and MSC2732 asks for the
	// field always. An absent field and a null both read as "no information" to a strict
	// client, which is the opposite of what an empty list means here.
	UnusedFallbackKeys []string `json:"device_unused_fallback_key_types"`
	Since              string   `json:"since,omitempty"`
	DeletedRooms       []string `json:"rooms_offline,omitempty"`
}

// Rooms groups the three room sections of a sync response.
type Rooms struct {
	Join   map[string]*JoinedRoom  `json:"join,omitempty"`
	Invite map[string]*InvitedRoom `json:"invite,omitempty"`
	Leave  map[string]*LeftRoom    `json:"leave,omitempty"`
	Knock  map[string]*KnockedRoom `json:"knock,omitempty"`
}

// Ephemeral wraps a list of ephemeral events.
type Ephemeral struct {
	Events []Event `json:"events"`
}

// State is a set of state events, optionally with a prev_batch token.
type State struct {
	Events    []Event `json:"events"`
	PrevBatch string  `json:"prev_batch,omitempty"`
}

// Timeline is a window of recent events.
type Timeline struct {
	Events    []Event `json:"events"`
	Limited   bool    `json:"limited"`
	PrevBatch string  `json:"prev_batch,omitempty"`
}

// UnreadNotifications carries highlight and notification counts.
//
// Both numbers are written even when they are zero, which is the whole point of this type. A
// client treats an absent field as "nothing was said" and keeps what it has, so a room the reader
// has finished would keep its badge forever; the specification makes both fields required for that
// reason. matrix-js-sdk spells the dependency out: in an encrypted room it only accepts a total
// count when it is exactly 0 (`unread_notifications.notification_count === 0`), so a response
// without the field cannot clear the badge of a room whose messages it encrypts - which is what a
// migrated account notices as a channel that never stops shouting.
//
// The per-conversation object of MSC3771 keeps its omission rule: that proposal says a thread with
// nothing waiting may be left out, and the same client clears every thread the object does not
// name.
type UnreadNotifications struct {
	NotificationCount int64 `json:"notification_count"`
	HighlightCount    int64 `json:"highlight_count"`
}

// JoinedRoom is the /sync "join" section of a single room.
type JoinedRoom struct {
	Timeline            Timeline            `json:"timeline"`
	State               State               `json:"state"`
	InviteCount         int64               `json:"invite_count,omitempty"`
	UnreadNotifications UnreadNotifications `json:"unread_notifications"`
	// Summary is the room's own block, nested because that is where the specification
	// puts it: `JoinedRoom` carries a `summary` of type `RoomSummary`, and a client looks
	// for the block. Spreading its three fields over the room itself is the shape this
	// server had, and every value in it was computed and sent — a reader that looks for
	// `summary` found a room with no summary, which is how one case reported a missing
	// summary for a server that was answering the question.
	Summary RoomSummary `json:"summary"`
	// MSC3771's per-thread counts, keyed by thread root id. A map on purpose: it is absent
	// unless the filter asks for it, and `omitempty` on the struct this used to be would have
	// emitted `{}` in every room of every sync - a struct is never empty to encoding/json. The
	// main timeline is not a key here; with the flag on it is what `unread_notifications` reports.
	UnreadThreadUnread map[string]UnreadNotifications `json:"unread_thread_notifications,omitempty"`
	// Sticky is MSC4354's `sticky.events` block: the room's unexpired sticky events that the
	// timeline of this response does not already carry. It is absent rather than empty because an
	// empty block in every room of every sync would be a third of a kilobyte per room paid for
	// nothing, and because the presence of the key is what tells a client to go looking.
	//
	// The events in it are the same objects the timeline would have shown, each with
	// `unsigned.sticky_duration_remaining_ms` saying when the server will stop considering it
	// sticky - that number, not the event's own duration, is authoritative for a client.
	Sticky       *Ephemeral `json:"sticky,omitempty"`
	AccountData  *Ephemeral `json:"account_data,omitempty"`
	Ephemeral    *Ephemeral `json:"ephemeral,omitempty"`
	OrgMatrixE2E *Ephemeral `json:"org.matrix.msc3814.e2ee,omitempty"`
	PrevBatch    string     `json:"prev_batch,omitempty"`
	Unread       *int64     `json:"unread_notifications_count,omitempty"`
}

// RoomSummary is the `summary` block of a joined room: the names a client can use for a
// room that has no name of its own, and the two counts that say how many people it holds.
//
// The specification lets a server leave a field out when it has not changed since the last
// sync, and requires it otherwise. Lattice answers all three every time: they are read off
// the same member table the room is built from, and a client that has to remember which
// fields it was told last time in order to notice an omission is a client writing a cache
// this server did not need it to build.
//
// `m.heroes` never names the requesting user, and the counts are the specification's: joined
// includes the reader, invited counts the invitations the room is holding.
type RoomSummary struct {
	Heroes             []string `json:"m.heroes,omitempty"`
	JoinedMemberCount  *int64   `json:"m.joined_member_count,omitempty"`
	InvitedMemberCount *int64   `json:"m.invited_member_count,omitempty"`
}

// InvitedRoom is the /sync "invite" section of a single room.
type InvitedRoom struct {
	InviteState StrippedState `json:"invite_state"`
}

// KnockedRoom is the /sync "knock" section of a single room.
type KnockedRoom struct {
	KnockState StrippedState `json:"knock_state"`
}

// StrippedState is a room's state shown to somebody who has not joined it - the invite and
// knock sections of a sync, and the same block a federation invite carries.
//
// The two forms differ, and MSC4311 says so: between servers the block is a list of
// complete events, because a server that has never met the room has to be able to check the
// events it is being handed and, in a room version whose id is the hash of its create event,
// has to be able to hash them. A client is asked for neither, so it is shown this:
// four fields that say what the state is, and nothing of where it came from.
type StrippedState struct {
	Events []StrippedStateEvent `json:"events"`
}

// StrippedStateEvent is one piece of that state.
//
// `state_key` is required by the spec's StrippedStateEvent and is written even when it is
// the empty string, which is what it is for m.room.create, m.room.name and m.room.join_rules.
// An omitempty here drops the field for exactly those three, and a strict parser (ruma's)
// throws the event away: the invitation arrives with no name and the room looks unnamed.
// Absent is a different answer from empty, and this one is never absent.
type StrippedStateEvent struct {
	Type     string     `json:"type"`
	StateKey string     `json:"state_key"`
	Sender   string     `json:"sender"`
	Content  RawMessage `json:"content"`
}

// LeftRoom is the /sync "leave" section of a single room.
type LeftRoom struct {
	Timeline    Timeline   `json:"timeline"`
	State       State      `json:"state"`
	AccountData *Ephemeral `json:"account_data,omitempty"`
}

// DeviceLists reports members whose device lists changed. Both lists are always
// present when the section is included, which is what clients expect.
type DeviceLists struct {
	Changed []string `json:"changed"`
	Left    []string `json:"left"`
}

// DeviceOneTimeCount reports how many one-time keys the syncing device still
// has available, keyed by algorithm. Clients watch these counts to decide when
// to upload another batch of keys.
type DeviceOneTimeCount map[string]int64
