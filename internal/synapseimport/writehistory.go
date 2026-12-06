package synapseimport

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// HistoryTally is what a timeline window did.
type HistoryTally struct {
	// Written counts the events this run put into a timeline.
	Written int
	// AlreadyHere counts the events both servers hold - every state event of the window is one of
	// those, because the rooms section carried the room's state.
	AlreadyHere int
	// Rooms counts the rooms whose timeline this run touched.
	Rooms int
	// Redacted counts the events this run marked as redacted on the strength of a redaction that
	// travelled with them.
	Redacted int
	// RedactionsWithoutTarget counts the redactions that arrived without the event they destroy:
	// the target predates the window, so its bytes stayed with the old server and stay readable
	// here. Said rather than left invisible, because the difference between "redacted" and "the
	// server that hid it is gone" is a person's decision about how wide to open the window.
	RedactionsWithoutTarget int
	Errors                  []string
	Skipped                 []string
}

func (h *HistoryTally) describe() string {
	line := fmt.Sprintf("timeline: %d event(s) written into %d room(s)", h.Written, h.Rooms)
	if h.AlreadyHere > 0 {
		line += fmt.Sprintf(", %d already here", h.AlreadyHere)
	}
	if h.Redacted > 0 {
		line += fmt.Sprintf(", %d redacted", h.Redacted)
	}
	if h.RedactionsWithoutTarget > 0 {
		line += fmt.Sprintf(", %d redaction(s) whose event stayed behind", h.RedactionsWithoutTarget)
	}
	return line
}

// ApplyHistory carries the window's events into this server's timelines.
//
// The events are stored as ordinary events, not as outliers: a timeline read filters
// not_in_timeline out of every query, so an event stored the way state is stored could never be
// shown. That is also why this section and the rooms section differ on that flag while both copy
// the bytes unchanged.
//
// Nothing here notifies anybody, queues an EDU or sends an event: the rows are written straight
// through the repository, which is the difference between filling a hole in a database and
// shouting a room's past at every peer in it.
func (t *Target) ApplyHistory(roomIDs []string, since time.Duration) (*HistoryTally, error) {
	tally := &HistoryTally{}
	if len(roomIDs) == 0 || since <= 0 {
		return tally, nil
	}
	if t.Source == nil {
		return tally, fmt.Errorf("the timeline section needs the source to be handed to the target")
	}
	events, err := t.Source.TimelineEvents(roomIDs, since)
	if err != nil {
		return nil, err
	}
	touched := map[string]bool{}
	// A redaction is applied after every event of the window is written, because a redaction can
	// precede nothing: the event it destroys may sit later in the same window, and applying it as
	// the walk goes would lose it.
	var redactions []HistoryRow
	for _, row := range events {
		if strings.TrimSpace(row.JSON) == "" {
			tally.Skipped = append(tally.Skipped, row.EventID+": the source holds no JSON for it")
			continue
		}
		var object map[string]any
		if err := json.Unmarshal([]byte(row.JSON), &object); err != nil {
			tally.Errors = append(tally.Errors, row.EventID+": its JSON does not read: "+err.Error())
			continue
		}
		event := &persist.Event{
			EventID:        row.EventID,
			RoomID:         row.RoomID,
			StreamPos:      uint64(t.nextPos()),
			Type:           row.Type,
			StateKey:       row.StateKey,
			IsState:        row.HasStateKey,
			Sender:         stringField(object, "sender"),
			OriginServerTS: row.OriginServerTS,
			Depth:          row.Depth,
			// The old server's place in the graph, kept rather than recomputed: the repairs this
			// server runs at startup (RepairTopoPositions) recompute what they cannot trust, and an
			// imported event whose predecessors are all here needs no help.
			TopoPos:    row.Topological,
			Content:    string(mustJSON(object["content"])),
			JSON:       row.JSON,
			PrevEvents: idArray(object, "prev_events"),
			AuthEvents: idArray(object, "auth_events"),
		}
		if event.Type == "" {
			event.Type = stringField(object, "type")
		}
		event.RelatesTo, event.RelType = importedRelation(object)
		if err := t.DB.EventRepo.Create(event); err != nil {
			if persist.IsDuplicate(err) {
				tally.AlreadyHere++
				continue
			}
			tally.Errors = append(tally.Errors, row.EventID+": "+err.Error())
			continue
		}
		tally.Written++
		touched[row.RoomID] = true
		if row.Type == matrix.TypeRedaction {
			redactions = append(redactions, row)
		}
	}
	for _, row := range redactions {
		applied, err := t.applyRedaction(row)
		if err != nil {
			tally.Errors = append(tally.Errors, row.EventID+": "+err.Error())
			continue
		}
		switch {
		case applied:
			tally.Redacted++
		default:
			tally.RedactionsWithoutTarget++
		}
	}
	// The graph bookkeeping the same problem showed up in for backfill: a leaf is retired only by
	// the write that cites it, and a window written oldest first leaves the room's own join event
	// beside the carried events as a leaf nothing cites. Without the repair the next message sent
	// here forks the room.
	rooms := make([]string, 0, len(touched))
	for roomID := range touched {
		rooms = append(rooms, roomID)
	}
	sort.Strings(rooms)
	tally.Rooms = len(rooms)
	for _, roomID := range rooms {
		if _, _, err := t.DB.EventRepo.RepairRoomGraphLeaves(roomID, persist.MaxForwardExtremities); err != nil {
			tally.Errors = append(tally.Errors, roomID+": repairing its graph ends: "+err.Error())
		}
	}
	return tally, nil
}

// applyRedaction marks the event a redaction destroys. It is the same bookkeeping the live path
// does, reached here because an imported timeline that ignored redactions would show a person the
// message their server was asked to hide - the one failure mode of a migration nobody forgives.
func (t *Target) applyRedaction(row HistoryRow) (bool, error) {
	var object map[string]any
	if err := json.Unmarshal([]byte(row.JSON), &object); err != nil {
		return false, err
	}
	target, reason := redactionTarget(object)
	if target == "" {
		return false, nil
	}
	applied, err := t.DB.EventRepo.MarkRedacted(target, reason, row.JSON)
	if err != nil {
		return false, err
	}
	if applied {
		// A redaction destroys an event's stickiness, which is what MSC4354 states.
		if err := t.DB.EventRepo.ClearSticky(target); err != nil {
			return true, err
		}
	}
	return applied, nil
}

// redactionTarget pulls the event a redaction names and its reason out of the event object. The
// field is a top level member of the event in room versions up to 10 and inside content from
// version 11 on, so both are read.
func redactionTarget(object map[string]any) (target, reason string) {
	if redacts, ok := object["redacts"].(string); ok && redacts != "" {
		target = redacts
	}
	content, _ := object["content"].(map[string]any)
	if content != nil {
		if redacts, ok := content["redacts"].(string); ok && redacts != "" {
			target = redacts
		}
		reason, _ = content["reason"].(string)
	}
	return target, reason
}

// importedRelation denormalises an event's relation the way this server stores it: the relation
// type wins, and a plain reply is recorded as an m.in_reply_to relation to the event quoted. It is
// the same rule the live write path applies, repeated here because the importer writes rows
// directly and an event without these two columns is invisible to /threads and /relations.
func importedRelation(object map[string]any) (relatesTo, relType string) {
	rel, ok := object["m.relates_to"].(map[string]any)
	if !ok {
		// A reply's relation lives inside content, not beside it.
		content, _ := object["content"].(map[string]any)
		if content == nil {
			return "", ""
		}
		rel, ok = content["m.relates_to"].(map[string]any)
		if !ok {
			return "", ""
		}
	}
	if kind, _ := rel["rel_type"].(string); kind != "" {
		eventID, _ := rel["event_id"].(string)
		return eventID, kind
	}
	if reply, ok := rel["m.in_reply_to"].(map[string]any); ok {
		eventID, _ := reply["event_id"].(string)
		return eventID, "m.in_reply_to"
	}
	return "", ""
}

// mustJSON renders one member of an object as the JSON this server keeps in its content column.
func mustJSON(value any) []byte {
	if value == nil {
		return []byte("{}")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return []byte("{}")
	}
	return raw
}
