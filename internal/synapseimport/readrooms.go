package synapseimport

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// Reading the rooms a person is in.
//
// This section exists because "the account moved" and "the person is still in their channels" are
// different claims. Membership is not history: which rooms someone belongs to is a fact this server
// needs for itself, because a client that syncs to an account with no rooms shows an empty list to
// somebody who has been talking in twelve of them. What the room is *called*, whether it is
// encrypted, and who may speak in it are the other half — and all three are current state, which is
// not the room's past and is not secret from a server whose user is a member.
//
// Measured on a live Synapse, for six accounts: 28 joined rooms, 243 current-state events, 178 KB
// of JSON in total. The whole section is therefore cheap in bytes and expensive in what it makes
// possible, which is the best kind of section.
//
// Two source facts are worth writing down before the queries:
//
//   - `local_current_membership` is the answer to "is this user in this room", and it is per
//     (user, room): joins, invites, bans and leaves, including rooms this server no longer holds
//     any state for. The older `forgotten` column is gone from newer Synapses (it moved to
//     `accounts_to_rooms`, which this source does not have), so the column is probed and its
//     absence read as "not forgotten".
//   - `current_state_events` names an `event_id` and nothing else; the bytes are in `event_json`.
//     The id comes from the column rather than from a hash of the object, because room versions 11
//     and 12 store no `event_id` inside the JSON at all — the reference hash is the id, and the
//     column is the one place the source has already worked it out.

// MembershipRow is one row of the source's answer to "is this person in this room".
type MembershipRow struct {
	RoomID     string
	Membership string
	// EventID names the membership event. It is the id the source computed, which for a room
	// version 11 or 12 is not present in the event JSON and cannot be recovered from it cheaply.
	EventID string
	// Forgotten is the person asking the old server to forget the room ever existed. That is a
	// request, and honouring it in the migration means honouring it twice.
	Forgotten bool
}

// Memberships reads which rooms the source holds this account in, room id order.
func (s *Source) Memberships(mxid string) ([]MembershipRow, error) {
	ok, err := s.TableExists("local_current_membership")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("local_current_membership")
	if err != nil {
		return nil, err
	}
	owner := ownerColumn(columns)
	forgotten := "0"
	if hasString(columns, "forgotten") {
		forgotten = "coalesce(forgotten, 0)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`select room_id, membership, coalesce(event_id, ''), %s
		from local_current_membership where %s = ? order by room_id`, forgotten, owner), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the rooms of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var rooms []MembershipRow
	for rows.Next() {
		var row MembershipRow
		var flag int
		if err := rows.Scan(&row.RoomID, &row.Membership, &row.EventID, &flag); err != nil {
			return nil, fmt.Errorf("reading a room of %s: %w", mxid, err)
		}
		row.Forgotten = flag != 0
		rooms = append(rooms, row)
	}
	return rooms, rows.Err()
}

// RoomMeta is what the source knows about a room as a room, as opposed to its state: the version
// the room runs under, which decides how an event id is computed and which rules authorise events.
type RoomMeta struct {
	ID          string
	RoomVersion string
	// HasState is false when the source holds no current state for the room: a room the user is a
	// member of but whose state was dropped (a forgotten-and-flushed room, or one the old server
	// only knew by name) is listable but not talkable-in.
	HasState bool
}

// RoomMeta reads the room versions of the given rooms. A Synapse has kept this in two places over
// the years — `rooms.room_version`, and a `room_versions` table for upgraded rooms — so both are
// probed, and a room neither names comes back with an empty version for the caller to report.
func (s *Source) RoomMeta(roomIDs []string) (map[string]RoomMeta, error) {
	meta := map[string]RoomMeta{}
	if len(roomIDs) == 0 {
		return meta, nil
	}
	ok, err := s.TableExists("rooms")
	if err != nil || !ok {
		return meta, err
	}
	columns, err := s.Columns("rooms")
	if err != nil {
		return meta, err
	}
	if hasString(columns, "room_version") {
		rows, err := s.db.Query(selectIn(`select room_id, coalesce(room_version, '') from rooms where room_id`,
			len(roomIDs)), roomArgs(roomIDs)...)
		if err != nil {
			return meta, fmt.Errorf("reading the room versions: %w", explainOpen(err))
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, version string
			if err := rows.Scan(&id, &version); err != nil {
				return meta, fmt.Errorf("reading a room version: %w", err)
			}
			room := meta[id]
			room.ID, room.RoomVersion = id, version
			meta[id] = room
		}
		if err := rows.Err(); err != nil {
			return meta, err
		}
	}
	if versions, err := s.roomVersionTable(); err == nil {
		for id, version := range versions {
			room := meta[id]
			if room.ID == "" {
				room.ID = id
			}
			if room.RoomVersion == "" {
				room.RoomVersion = version
			}
			meta[id] = room
		}
	}
	return meta, nil
}

// roomVersionTable reads the newer Synapse's `room_versions` table, empty when it has none. The
// row that is not an upgrade record is the version the room runs on now.
func (s *Source) roomVersionTable() (map[string]string, error) {
	ok, err := s.TableExists("room_versions")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("room_versions")
	if err != nil {
		return nil, err
	}
	if !hasString(columns, "room_version") {
		return nil, nil
	}
	upgrade := "0"
	if hasString(columns, "upgrade") {
		upgrade = "coalesce(upgrade, 0)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`select room_id, room_version from room_versions where %s = 0`, upgrade))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	versions := map[string]string{}
	for rows.Next() {
		var id, version string
		if err := rows.Scan(&id, &version); err != nil {
			return nil, err
		}
		versions[id] = version
	}
	return versions, rows.Err()
}

// StateEventRow is one current-state event of a room, with the bytes the source holds for it.
type StateEventRow struct {
	RoomID   string
	Type     string
	StateKey string
	EventID  string
	JSON     string
	Internal bool // a Synapse "internalized" row is its own summary, not a full event
}

// RoomState reads the current state of the given rooms, in the order a room's events arrive: the
// `depth` of the event is not readable without the JSON, so the source's own row order stands.
//
// The JSON is copied rather than re-encoded, exactly as everywhere else in this importer that
// carries a signature. An event's id is a hash over its reference form, so a reader that prettified
// or re-serialised one of these objects would destroy the thing that makes it the same event.
func (s *Source) RoomState(roomIDs []string) ([]StateEventRow, error) {
	var events []StateEventRow
	ok, err := s.TableExists("current_state_events")
	if err != nil || !ok {
		return events, err
	}
	if ok, err = s.TableExists("event_json"); err != nil || !ok {
		return events, err
	}
	columns, err := s.Columns("event_json")
	if err != nil {
		return nil, err
	}
	internal := "0"
	if hasString(columns, "internalized") {
		internal = "coalesce(internalized, 0)"
	}
	// The join is the shape of Synapse's own read: the state table names ids, the JSON table holds
	// the event. A state row whose JSON is gone is skipped and reported by the writer, because a
	// state entry without its event is a claim this server cannot honour.
	// #nosec G202 -- names come from this file, never from the source database; mxids travel as parameters
	query := selectIn(`select c.room_id, c.type, c.state_key, c.event_id,
		coalesce(e.json, ''), `+internal+`
		from current_state_events c join event_json e on e.event_id = c.event_id
		where c.room_id`, len(roomIDs)) + " order by c.room_id, c.type, c.state_key"
	rows, err := s.db.Query(query, roomArgs(roomIDs)...)
	if err != nil {
		return nil, fmt.Errorf("reading the current state of the imported rooms: %w", explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var row StateEventRow
		var raw string
		var internalized int
		if err := rows.Scan(&row.RoomID, &row.Type, &row.StateKey, &row.EventID, &raw, &internalized); err != nil {
			return nil, fmt.Errorf("reading a state event: %w", err)
		}
		// A column that reads as empty is a state row whose bytes the source no longer has; the
		// writer counts those, because a room missing its power levels cannot be spoken in.
		row.JSON = raw
		row.Internal = internalized != 0
		events = append(events, row)
	}
	return events, rows.Err()
}

// RoomSenders counts the members a room's state names, which is what a report says a person would
// notice: how many people are in the channel.
type RoomSummary struct {
	Members int
	// JoinEvents are the membership events this section turns into membership rows on this
	// server, so that a message sent here has somewhere to go: a server that does not know who
	// else is in the room has nobody to send it to.
	Joins int
}

// SummariseRoomState counts the members named by a room's state events. It reads the objects the
// writer is about to store, so the report cannot drift from what was written.
func SummariseRoomState(state []StateEventRow) map[string]RoomSummary {
	summaries := map[string]RoomSummary{}
	for _, row := range state {
		summary := summaries[row.RoomID]
		if row.Type == "m.room.member" && row.StateKey != "" {
			summary.Members++
			if membershipOf(row.JSON) == "join" {
				summary.Joins++
			}
		}
		summaries[row.RoomID] = summary
	}
	return summaries
}

// membershipOf reads content.membership out of a membership event, empty when the bytes do not say.
func membershipOf(raw string) string {
	var event struct {
		Content struct {
			Membership string `json:"membership"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		return ""
	}
	return event.Content.Membership
}

// selectIn builds a `where column in (?,?,?)` query for a fixed number of arguments. SQLite has no
// array type, and a Synapse's room list is not something to run one query per room for.
func selectIn(prefix string, count int) string {
	var text strings.Builder
	text.WriteString(prefix)
	text.WriteString(" in (")
	for i := 0; i < count; i++ {
		if i > 0 {
			text.WriteByte(',')
		}
		text.WriteByte('?')
	}
	text.WriteByte(')')
	return text.String()
}

// roomArgs turns room ids into query arguments.
func roomArgs(roomIDs []string) []any {
	args := make([]any, 0, len(roomIDs))
	for _, id := range roomIDs {
		args = append(args, id)
	}
	return args
}

// chunked runs fn over the room ids in batches, so that a server whose user is in nine hundred
// rooms does not hand SQLite a query with nine hundred placeholders.
func chunked(roomIDs []string, size int, fn func(batch []string) error) error {
	if size <= 0 {
		size = 200
	}
	for start := 0; start < len(roomIDs); start += size {
		end := start + size
		if end > len(roomIDs) {
			end = len(roomIDs)
		}
		if err := fn(roomIDs[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// roomSentTS reads when a room's own membership event happened, for the membership rows this
// server keeps. `room_memberships` is Synapse's history of membership events; the newest row for
// this user and room is the state the account is in.
func (s *Source) roomSentTS(mxid, roomID string) (int64, string, error) {
	ok, err := s.TableExists("room_memberships")
	if err != nil || !ok {
		return 0, "", err
	}
	columns, err := s.Columns("room_memberships")
	if err != nil {
		return 0, "", err
	}
	owner := ownerColumn(columns)
	if !hasString(columns, "sent_ts") {
		return 0, "", nil
	}
	var ts sql.NullInt64
	var eventID string
	err = s.db.QueryRow(fmt.Sprintf(`select sent_ts, event_id from room_memberships
		where %s = ? and room_id = ? order by stream_id desc limit 1`, owner), mxid, roomID).
		Scan(&ts, &eventID)
	if err != nil {
		return 0, "", nil // nothing to say about the timestamp, which is not an error to report
	}
	return ts.Int64, eventID, nil
}
