package synapseimport

import (
	"fmt"
	"time"
)

// HistoryRow is one event of the old server's timeline, with the columns this server needs to
// place it and the bytes it needs to keep.
type HistoryRow struct {
	EventID        string
	RoomID         string
	Type           string
	StateKey       string
	HasStateKey    bool
	JSON           string
	Topological    int64
	Depth          int64
	Stream         int64
	OriginServerTS int64
}

// TimelineEvents reads the events of the given rooms that are newer than the window, oldest first.
//
// The JSON comes from event_json and is copied unchanged, as everywhere else in this importer: an
// event id is a hash over those bytes, so a reader that re-serialised one would destroy the thing
// that makes it the same event on both servers.
//
// Synapse's "outlier" events are left out. An outlier is an event it learned about as somebody
// else's claim and never verified against the graph; putting one into a timeline here would show a
// conversation with a message in it that its own server refused to stand behind.
func (s *Source) TimelineEvents(roomIDs []string, since time.Duration) ([]HistoryRow, error) {
	var events []HistoryRow
	if len(roomIDs) == 0 {
		return events, nil
	}
	for _, table := range []string{"events", "event_json"} {
		if ok, err := s.TableExists(table); err != nil {
			return nil, err
		} else if !ok {
			return events, nil
		}
	}
	columns, err := s.Columns("events")
	if err != nil {
		return nil, err
	}
	if !hasString(columns, "origin_server_ts") || !hasString(columns, "stream_ordering") {
		return nil, fmt.Errorf("the source's events table has no %s and %s columns, so its timeline cannot be ordered",
			"origin_server_ts", "stream_ordering")
	}
	// The state_key presence flag is what separates a state event from a message: the column is
	// NULL for a message and the empty string for m.room.name, so a coalesce alone cannot tell
	// the two apart and the difference decides whether the event belongs in a timeline.
	stateExpr := "0"
	stateCol := "''"
	if hasString(columns, "state_key") {
		stateExpr = "case when e.state_key is null then 0 else 1 end"
		stateCol = "coalesce(e.state_key, '')"
	}
	fields := []string{"e.event_id", "e.room_id", "coalesce(e.type, '')", stateCol,
		stateExpr, "coalesce(e.origin_server_ts, 0)", "coalesce(e.stream_ordering, 0)"}
	if hasString(columns, "topological_ordering") {
		fields = append(fields, "coalesce(e.topological_ordering, 0)")
	} else {
		fields = append(fields, "0")
	}
	if hasString(columns, "depth") {
		fields = append(fields, "coalesce(e.depth, 0)")
	} else {
		fields = append(fields, "0")
	}
	cutoff := time.Now().Add(-since).UnixMilli()
	query := selectIn(`select `+joinFields(fields)+`, coalesce(ej.json, '')
		from events e join event_json ej on ej.event_id = e.event_id
		where e.room_id`, len(roomIDs))
	if hasString(columns, "outlier") {
		query += " and coalesce(e.outlier, 0) = 0"
	}
	query += " and e.origin_server_ts >= ? order by e.stream_ordering"
	rows, err := s.db.Query(query, append(roomArgs(roomIDs), cutoff)...)
	if err != nil {
		return nil, fmt.Errorf("reading the timeline of the imported rooms: %w", explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var row HistoryRow
		var stateKey string
		var hasState int
		if err := rows.Scan(&row.EventID, &row.RoomID, &row.Type, &stateKey, &hasState,
			&row.OriginServerTS, &row.Stream, &row.Topological, &row.Depth, &row.JSON); err != nil {
			return nil, fmt.Errorf("reading a timeline event: %w", err)
		}
		row.StateKey = stateKey
		row.HasStateKey = hasState == 1
		events = append(events, row)
	}
	return events, rows.Err()
}

// joinFields renders the projection of the timeline query.
func joinFields(fields []string) string {
	out := ""
	for i, field := range fields {
		if i > 0 {
			out += ", "
		}
		out += field
	}
	return out
}

// HistoryScopePreview answers what a window would carry before anything is written: how many rooms,
// how many events, how many bytes of JSON. It is a preview rather than the run's own scope because a
// dry run has no membership rows here to read the rooms out of, so the rooms come from the source -
// the same list the rooms section is about to turn into memberships.
//
// A window is the one part of an import an operator cannot size from a report afterwards: 90 days of
// a busy room is a different number of bytes per server, and the answer decides the window.
func (s *Source) HistoryScopePreview(mxids []string, since time.Duration) (rooms int, events int, bytes int64, err error) {
	if len(mxids) == 0 {
		return 0, 0, 0, nil
	}
	for _, table := range []string{"events", "event_json", "local_current_membership"} {
		if ok, err := s.TableExists(table); err != nil {
			return 0, 0, 0, err
		} else if !ok {
			return 0, 0, 0, nil
		}
	}
	columns, err := s.Columns("events")
	if err != nil {
		return 0, 0, 0, err
	}
	if !hasString(columns, "origin_server_ts") {
		return 0, 0, 0, nil
	}
	// #nosec G202 -- names come from this file, never from the source database; mxids travel as parameters
	roomQuery := selectIn(`select distinct room_id from local_current_membership
		where user_id`, len(mxids)) + ` and membership = 'join'`
	roomRows, err := s.db.Query(roomQuery, roomArgs(mxids)...)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("listing the rooms of the accounts for a history preview: %w", explainOpen(err))
	}
	var roomIDs []string
	for roomRows.Next() {
		var roomID string
		if err := roomRows.Scan(&roomID); err != nil {
			_ = roomRows.Close()
			return 0, 0, 0, fmt.Errorf("reading a room of the accounts: %w", err)
		}
		roomIDs = append(roomIDs, roomID)
	}
	if err := roomRows.Err(); err != nil {
		_ = roomRows.Close()
		return 0, 0, 0, err
	}
	_ = roomRows.Close()
	if len(roomIDs) == 0 {
		return 0, 0, 0, nil
	}
	outlier := ""
	if hasString(columns, "outlier") {
		outlier = " and coalesce(e.outlier, 0) = 0"
	}
	query := selectIn(`select count(*), coalesce(sum(length(coalesce(ej.json, ''))), 0)
		from events e join event_json ej on ej.event_id = e.event_id
		where e.room_id`, len(roomIDs)) +
		" and e.origin_server_ts >= ?" + outlier
	cutoff := time.Now().Add(-since).UnixMilli()
	var count, size int64
	if err := s.db.QueryRow(query, append(roomArgs(roomIDs), cutoff)...).Scan(&count, &size); err != nil {
		return len(roomIDs), 0, 0, fmt.Errorf("counting the events inside the window: %w", explainOpen(err))
	}
	return len(roomIDs), int(count), size, nil
}
