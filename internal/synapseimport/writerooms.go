package synapseimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Writing the rooms a person is in, so that the account arrives with its channels around it.
//
// The claim this section is responsible for is the one an operator is asked for first and can least
// afford to be wrong about: *the person does not have to start over, and is still in their rooms*.
// Three things have to be true on this server for that to be more than a room list:
//
//   - The membership rows exist, so `/sync` answers with the rooms at all.
//   - The room's current state exists, so the room has a name, an encryption flag, and — the part
//     that decides whether the person can type — power levels this server can authorise a new event
//     against. A membership without state is a name in a list you cannot speak in.
//   - The *other* members exist too, because a message sent here has to go somewhere. A server that
//     does not know that @peer:other.example is in the room has nobody to push it to, and a room
//     where nothing arrives is worse than an empty one.
//
// What is deliberately not here: the room's history. The events written are the current state, kept
// as outliers (`NotInTimeline`) because they are where our knowledge ends, not a timeline to show
// the person. Scrolling back therefore meets an empty room until this server can ask a peer for the
// past; saying so is part of the section's report, not a footnote elsewhere.
//
// The events travel byte for byte, as everywhere else in this importer: an event's id is a hash over
// its reference form, so re-serialising one of them would make it a different event — and the ids
// are what the rest of the federation traffic names.

// roomsTally is what one account's room import counted.
type roomsTally struct {
	rooms      int // rooms this section wrote membership for
	joins      int
	invites    int
	leaves     int
	state      int // state events written
	peers      int // membership rows for other users
	forgotten  int
	stateless  int // rooms the source has no state for
	noversion  int // rooms whose version neither the source nor its state names
	skippedSrc int // state rows whose JSON the source no longer holds
	// history says this run also carries a window of the conversation, which changes what the
	// section has to say about what a room opens with.
	history bool
}

func (r *roomsTally) describe() string {
	parts := []string{}
	if r.rooms > 0 {
		parts = append(parts, fmt.Sprintf("%d rooms (%d joined, %d invited, %d left)",
			r.rooms, r.joins, r.invites, r.leaves))
	}
	if r.state > 0 {
		parts = append(parts, fmt.Sprintf("%d state events, %d other members", r.state, r.peers))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ")
}

// notes are the things this section left behind, each with the reason a person would need.
func (r *roomsTally) notes() []string {
	var notes []string
	if r.forgotten > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d forgotten room(s) stay forgotten: the person asked the old server to forget them, and a migration is not the place to undo that",
			r.forgotten))
	}
	if r.stateless > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d room(s) the source holds no state for: the room is on the list and new messages will arrive, but this server cannot authorise sending into it until the state comes over federation",
			r.stateless))
	}
	if r.noversion > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d room(s) whose version the source does not name: their state stayed in the source, because the version decides how every event in them is authorised",
			r.noversion))
	}
	if r.skippedSrc > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d state row(s) whose bytes the source no longer holds: a state entry without its event is a claim nobody can verify",
			r.skippedSrc))
	}
	if r.rooms > 0 {
		if r.history {
			notes = append(notes,
				"-history-since carries the conversation as well, as far as its window reaches: what lies before that, and anything this server never held, still stops a scroll back")
		} else {
			notes = append(notes, "no message history comes with a room: the state is what this server knows, so a room opens empty and scrolling back stops there (-history-since carries a window of it, docs/IMPORT-PLAN.md)")
		}
	}
	return notes
}

// applyRooms writes the rooms of one account.
func (t *Target) applyRooms(userID string, result *AccountResult) error {
	memberships, err := t.Source.Memberships(userID)
	if err != nil {
		return err
	}
	if memberships == nil {
		// No table means a source this section cannot serve, said once rather than as a room count
		// of zero that reads as "this person has no rooms".
		result.Skipped = append(result.Skipped,
			"rooms: the source has no local_current_membership table, so this build cannot tell which rooms the person was in")
		return nil
	}
	tally := &roomsTally{history: t.HistorySince > 0}
	wanted := make([]MembershipRow, 0, len(memberships))
	roomIDs := make([]string, 0, len(memberships))
	seen := map[string]bool{}
	for _, row := range memberships {
		if row.Forgotten {
			tally.forgotten++
			continue
		}
		switch row.Membership {
		case matrix.MembershipJoin, matrix.MembershipInvite, matrix.MembershipLeave:
			// join and invite are the two a person expects to find again. leave is carried as a
			// room they left, because Lattice keeps left rooms answerable (their window reads, and
			// `was_joined` is what says so) and Synapse keeps it for the same reason.
		default:
			// ban and knock are the source's answer to a request this server did not refuse; a
			// banned row would have the person look at a door that is shut for a reason only the
			// old server's state knows.
			continue
		}
		wanted = append(wanted, row)
		if !seen[row.RoomID] {
			seen[row.RoomID] = true
			roomIDs = append(roomIDs, row.RoomID)
		}
	}

	meta, state, err := t.readRoomState(roomIDs)
	if err != nil {
		return err
	}
	byRoom := map[string][]StateEventRow{}
	for _, row := range state {
		byRoom[row.RoomID] = append(byRoom[row.RoomID], row)
	}

	for _, row := range wanted {
		room := meta[row.RoomID]
		events := byRoom[row.RoomID]
		if room.RoomVersion == "" {
			// The version is not decoration: it decides how every event in the room is authorised
			// and how its ids are computed. Without it this server would be guessing the rules of a
			// room it is about to speak in.
			room.RoomVersion = versionFromState(events)
		}
		if room.RoomVersion == "" && len(events) > 0 {
			tally.noversion++
			events = nil
		}
		if err := t.writeRoom(userID, room, row, events, tally); err != nil {
			return err
		}
		switch row.Membership {
		case matrix.MembershipJoin:
			tally.joins++
		case matrix.MembershipInvite:
			tally.invites++
		default:
			tally.leaves++
		}
		tally.rooms++
	}
	if len(memberships) == 0 {
		result.Skipped = append(result.Skipped, "rooms: the source lists no rooms for this account")
		return nil
	}
	if note := tally.describe(); note != "" {
		result.Written = append(result.Written, "rooms ("+note+")")
	}
	result.Skipped = append(result.Skipped, tally.notes()...)
	return nil
}

// readRoomState reads the versions and the current state of the rooms, in batches: a person who is
// in nine hundred rooms should not hand SQLite a query with nine hundred placeholders.
func (t *Target) readRoomState(roomIDs []string) (map[string]RoomMeta, []StateEventRow, error) {
	meta := map[string]RoomMeta{}
	var state []StateEventRow
	if len(roomIDs) == 0 {
		return meta, state, nil
	}
	err := chunked(roomIDs, 200, func(batch []string) error {
		batchMeta, err := t.Source.RoomMeta(batch)
		if err != nil {
			return err
		}
		for id, room := range batchMeta {
			meta[id] = room
		}
		rows, err := t.Source.RoomState(batch)
		if err != nil {
			return err
		}
		state = append(state, rows...)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, row := range state {
		room := meta[row.RoomID]
		room.ID = row.RoomID
		room.HasState = true
		meta[row.RoomID] = room
	}
	return meta, state, nil
}

// writeRoom writes one room: its row, its state as events and as state, and the memberships its
// state names.
func (t *Target) writeRoom(userID string, room RoomMeta, mine MembershipRow, events []StateEventRow, tally *roomsTally) error {
	if room.ID == "" {
		return nil
	}
	// The room row first: what a room is — its version, its creator, who may join it — is written on
	// the room, and a state event that arrives before its room row leaves the room unnameable.
	if err := t.DB.RoomRepo.Create(&persist.Room{
		ID:          room.ID,
		RoomVersion: room.RoomVersion,
		Creator:     creatorOf(events),
		JoinRule:    joinRuleOf(events),
	}); err != nil && !persist.IsDuplicate(err) {
		return fmt.Errorf("keeping the room %s: %w", room.ID, err)
	} else if err != nil {
		// A room this server already holds keeps its own row unless that row names no version at
		// all, which is the one thing the source can teach it.
		if existing, getErr := t.DB.RoomRepo.Get(room.ID); getErr == nil && existing.RoomVersion == "" && room.RoomVersion != "" {
			existing.RoomVersion = room.RoomVersion
			if err := t.DB.RoomRepo.Save(existing); err != nil {
				return fmt.Errorf("naming the version of the room %s: %w", room.ID, err)
			}
		}
	}

	cited := citedPrevEvents(events)
	var leaves []*persist.Event
	for _, row := range events {
		event, err := importedStateEvent(row, uint64(t.nextPos()))
		if err != nil {
			// The source has a state row and no bytes for it. Nothing this server can do with that
			// but say so: a state entry is a claim about an event.
			tally.skippedSrc++
			continue
		}
		if err := t.DB.EventRepo.Create(event); err != nil && !persist.IsDuplicate(err) {
			return fmt.Errorf("keeping the state event %s of %s: %w", event.EventID, room.ID, err)
		}
		if err := t.DB.StateRepo.Upsert(&persist.RoomState{
			RoomID: room.ID, Type: event.Type, StateKey: event.StateKey,
			EventID: event.EventID, StreamPos: event.StreamPos, Sender: event.Sender, Content: event.Content,
		}); err != nil {
			return fmt.Errorf("keeping the state of %s: %w", room.ID, err)
		}
		tally.state++
		if event.Type == "m.room.member" && event.StateKey != "" && event.StateKey != userID {
			if err := t.storeMembership(room.ID, event.StateKey, membershipOf(event.JSON),
				event.EventID, event.OriginServerTS, false); err != nil {
				return err
			}
			tally.peers++
		}
		// A leaf is where our knowledge of this room ends and the next event we make will attach.
		if !cited[event.EventID] {
			leaves = append(leaves, event)
		}
	}
	if len(events) == 0 {
		tally.stateless++
	}
	if err := t.seedLeaves(room.ID, leaves); err != nil {
		return err
	}

	// The account's own row comes last and from `local_current_membership`, which is the source's
	// own answer: an invite whose state was never kept still has to show as an invite, and only the
	// source's membership history knows when it happened.
	sentTS := int64(0)
	if ts, _, err := t.Source.roomSentTS(userID, room.ID); err == nil && ts > 0 {
		sentTS = ts
	}
	return t.storeMembership(room.ID, userID, mine.Membership, mine.EventID, sentTS,
		mine.Membership != matrix.MembershipInvite)
}

// storeMembership writes one membership row, leaving a row that already says the same thing alone.
func (t *Target) storeMembership(roomID, userID, membership, eventID string, sentTS int64, wasJoined bool) error {
	if userID == "" || membership == "" {
		return nil
	}
	existing, err := t.DB.MembershipRepo.Get(roomID, userID)
	if err == nil && existing.Membership == membership && existing.EventID == eventID {
		return nil
	}
	row := &persist.RoomMembership{
		RoomID: roomID, UserID: userID, Membership: membership, EventID: eventID,
		SentTS: sentTS, WasJoined: wasJoined || membership == matrix.MembershipLeave,
	}
	if err := t.DB.MembershipRepo.Set(row); err != nil {
		return fmt.Errorf("keeping %s as %s of %s: %w", userID, membership, roomID, err)
	}
	return nil
}

// seedLeaves points the room's graph at the events this server knows, so that a message sent from
// here attaches to something a peer can resolve instead of to nothing at all.
//
// The imported state events are outliers, and an outlier is normally not a leaf — but a room whose
// *only* events are these has no other candidate, and a room with no leaf has no prev_events, which
// is a message no other server will accept. The newest leaves win, capped at the number a single
// event may name as its predecessors.
func (t *Target) seedLeaves(roomID string, leaves []*persist.Event) error {
	if len(leaves) == 0 {
		return nil
	}
	const maxPrevEvents = 20
	sort.Slice(leaves, func(i, j int) bool {
		if leaves[i].Depth != leaves[j].Depth {
			return leaves[i].Depth > leaves[j].Depth
		}
		if leaves[i].OriginServerTS != leaves[j].OriginServerTS {
			return leaves[i].OriginServerTS > leaves[j].OriginServerTS
		}
		return leaves[i].EventID > leaves[j].EventID
	})
	if len(leaves) > maxPrevEvents {
		leaves = leaves[:maxPrevEvents]
	}
	for _, leaf := range leaves {
		if err := t.DB.EventRepo.AdvanceForwardExtremities(roomID, nil, &persist.ForwardExtremity{
			EventID: leaf.EventID, Depth: leaf.Depth, OriginServerTS: leaf.OriginServerTS,
		}); err != nil {
			return fmt.Errorf("pointing %s at the state it knows: %w", roomID, err)
		}
	}
	return nil
}

// importedStateEvent turns one source row into an event row. The JSON is the source's bytes,
// unchanged: the event id is a hash over them.
func importedStateEvent(row StateEventRow, pos uint64) (*persist.Event, error) {
	if strings.TrimSpace(row.JSON) == "" {
		return nil, errors.New("the source holds a state row with no event in it")
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(row.JSON), &object); err != nil {
		return nil, err
	}
	content, _ := json.Marshal(object["content"])
	event := &persist.Event{
		EventID:   row.EventID,
		RoomID:    row.RoomID,
		StreamPos: pos,
		Type:      row.Type,
		StateKey:  row.StateKey,
		IsState:   true,
		// Where our knowledge ends rather than what the person should be shown: an imported room
		// opens empty on purpose, because the history stayed with the old server.
		NotInTimeline:  true,
		Sender:         stringField(object, "sender"),
		OriginServerTS: int64Field(object, "origin_server_ts"),
		Depth:          int64Field(object, "depth"),
		Content:        string(content),
		JSON:           row.JSON,
		PrevEvents:     idArray(object, "prev_events"),
		AuthEvents:     idArray(object, "auth_events"),
	}
	// The state columns of the source are authoritative over the object, which for a room version
	// 11 or 12 does not even carry its id.
	if event.Type == "" {
		event.Type = stringField(object, "type")
	}
	return event, nil
}

// citedPrevEvents collects every event the imported state names as a predecessor. An event that
// another imported event builds on is not where the room's graph ends.
func citedPrevEvents(events []StateEventRow) map[string]bool {
	cited := map[string]bool{}
	for _, row := range events {
		var object struct {
			PrevEvents []any `json:"prev_events"`
		}
		if err := json.Unmarshal([]byte(row.JSON), &object); err != nil {
			continue
		}
		for _, prev := range object.PrevEvents {
			id, _ := prev.(string)
			cited[id] = true
		}
	}
	return cited
}

// idArray renders an event's prev_events or auth_events as the JSON array of ids this server
// stores. Room versions 11 and 12 write those fields as [id, hashes] pairs, which is why the ids
// are pulled out rather than the array copied.
func idArray(object map[string]any, field string) string {
	var ids []string
	switch values := object[field].(type) {
	case []any:
		for _, value := range values {
			switch item := value.(type) {
			case string:
				ids = append(ids, item)
			case []any:
				if len(item) > 0 {
					if id, ok := item[0].(string); ok {
						ids = append(ids, id)
					}
				}
			}
		}
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// versionFromState guesses nothing but reads what a create event says: a room's `m.room.create`
// carries `room_version` for every room created after the field existed.
func versionFromState(events []StateEventRow) string {
	for _, row := range events {
		if row.Type != "m.room.create" {
			continue
		}
		var content struct {
			Creator     string `json:"creator"`
			RoomVersion string `json:"room_version"`
		}
		if err := json.Unmarshal([]byte(row.JSON), &content); err != nil {
			return ""
		}
		return content.RoomVersion
	}
	return ""
}

// creatorOf reads the creator out of the room's create event, which is where the room says it came
// from. An older create event puts it in `event_id` of itself, which is why this is a content read
// and not a guess about the id.
func creatorOf(events []StateEventRow) string {
	for _, row := range events {
		if row.Type != "m.room.create" {
			continue
		}
		var object map[string]any
		if err := json.Unmarshal([]byte(row.JSON), &object); err != nil {
			return ""
		}
		content, _ := object["content"].(map[string]any)
		creator, _ := content["creator"].(string)
		return creator
	}
	return ""
}

// joinRuleOf mirrors onto the room row what m.room.join_rules says, which is what the public room
// directory reads without decoding state.
func joinRuleOf(events []StateEventRow) string {
	for _, row := range events {
		if row.Type != "m.room.join_rules" {
			continue
		}
		var content struct {
			JoinRule string `json:"join_rule"`
		}
		if err := json.Unmarshal([]byte(row.JSON), &content); err != nil {
			return ""
		}
		return content.JoinRule
	}
	return ""
}

// stringField and int64Field read the two JSON shapes an event object carries for the fields this
// server keeps in its own columns.
func stringField(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}

func int64Field(object map[string]any, key string) int64 {
	switch value := object[key].(type) {
	case float64:
		return int64(value)
	case json.Number:
		number, err := value.Int64()
		if err != nil {
			return 0
		}
		return number
	}
	return 0
}
