package service

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// HistoryParams captures the query parameters of /messages.
type HistoryParams struct {
	RoomID    string
	UserID    string
	From      string
	Dir       string
	Limit     int
	Filter    string
	NotBefore string
	// To bounds the page at the other end. A client that asks for a window between two tokens is
	// asking for a piece of the room's history, and answering with everything from `from` forward
	// hands it the rest of the room as well.
	To string
	// DeviceID is the device asking. It decides nothing about what may be read; it decides which
	// of the events carry the reader's own `unsigned.transaction_id`.
	DeviceID string
}

// HistoryResult is a page of room history.
type HistoryResult struct {
	Start string `json:"start"`
	// End is where to page on from. It is *absent* when there is nothing further to read - the
	// walk reached the beginning of the room, or the far bound the client named - because
	// "this property is omitted from the response" is the only way the specification lets a
	// server say the walk is over. An `end` that is always present, including the empty page
	// that repeats `from`, leaves a conforming client - Complement's TestMessagesOverFederation
	// among them - asking for the same page for as long as the process lives.
	End   string         `json:"end,omitempty"`
	Chunk []matrix.Event `json:"chunk"`
	State []matrix.Event `json:"state,omitempty"`
}

// History returns a page of room events around a pagination token.
//
// A token names an event, and the two directions read that name differently: "b" starts *at* the
// event the token names and walks older, "f" starts past it and walks newer. The reading matters
// most for the token a client actually has, a `/sync` position, which sits on the newest event the
// client holds: a backward page that treated it as already read would begin one event too old and
// never show the event the question was about.
//
// Each direction then hands back the cursor its own rule needs, which is what keeps a walk from
// repeating or losing an event: a backward page names the event just beyond its oldest (walking on
// from it lands on it), a forward page names its own newest (walking on from it starts after).
func (s *Service) History(ctx context.Context, params HistoryParams) (*HistoryResult, error) {
	if err := s.RequireReadable(ctx, params.RoomID, params.UserID); err != nil {
		return nil, err
	}
	dir, err := parseDirection(params.Dir, "b")
	if err != nil {
		return nil, err
	}
	limit := params.Limit
	if limit <= 0 || limit > 1000 {
		limit = 10
	}
	// A carried token reads as no token at all, which is what the walk already means by that: no
	// bound, so a backward page starts at the newest event and a forward one at the oldest.
	from, err := s.PositionOf(params.From, 0)
	if err != nil {
		return nil, err
	}
	to, err := s.PositionOf(params.To, 0)
	if err != nil {
		return nil, err
	}
	notBefore, err := s.PositionOf(params.NotBefore, 0)
	if err != nil {
		return nil, err
	}
	// The walk asks for one event more than the page can carry. That extra row is never shown;
	// it is how the answer knows whether anything lies beyond the page, which is the difference
	// between a token to page on with and a page that has run out of room.
	events, err := s.db.EventRepo.History(params.RoomID, from, dir, limit+1, notBefore, dir == "b")
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	hasMore := len(events) > limit
	// `beyond` is the event the walk touched to learn the page was full, and did not show. It is the
	// event on the far side of the page, which makes it exactly the cursor a backward walk hands out:
	// walking on from it lands on it, so the next page begins where this one stopped, neither earlier
	// (a repeated event) nor later (a skipped one). A forward page cannot hand it out - walking
	// forward from a token means past it - so that direction names its own last event instead.
	var beyond *persist.Event
	if hasMore {
		beyond = events[limit]
		events = events[:limit]
	}
	// A backward page that ran out is a question about two different facts, and this server can
	// only tell them apart by looking: either it holds the room's beginning, or it joined a room
	// that lives elsewhere and its beginning is on a peer. The second is the case a client feels
	// - their own join event above a silence they cannot scroll past - and the only answer is to
	// ask. Anything older that lands is read again here, so the page the client gets is the
	// longest one this server can now make; a fill that returned nothing leaves the page exactly
	// as it was, because a room no peer can supply history for is still a room worth reading.
	if !hasMore && dir == "b" && s.fillHistoryFromPeers(ctx, params.RoomID, limit+1) > 0 {
		events, err = s.db.EventRepo.History(params.RoomID, from, dir, limit+1, notBefore, true)
		if err != nil {
			return nil, matrix.ErrInternal(err)
		}
		hasMore = len(events) > limit
		if hasMore {
			beyond = events[limit]
			events = events[:limit]
		}
	}
	// MSC2675: which events of the window the user may see depends on when they were in the
	// room. The page's cursors stay those of the window that was walked, filtered or not, so
	// a client paging on never lands on a position it was never told about.
	gate, err := s.historyGateFor(ctx, params.RoomID, params.UserID)
	if err != nil {
		return nil, err
	}
	// The page ends where the client said it does. `from` and `to` name a window; answering with
	// everything from `from` forward hands over the rest of the room as well, and a client that
	// asked for a piece of history to render one stretch of it is given the room instead.
	if to > 0 {
		// The near bound is exclusive and the far one inclusive, which is how the two ends of a
		// walk differ: the token a page starts from has already been read, the token it stops at
		// has not. A client paging with `from=<previous end>&to=<somewhere>` would otherwise lose
		// the event sitting at `to` and see a hole in the room.
		bounded := make([]*persist.Event, 0, len(events))
		for _, event := range events {
			if dir == "f" {
				if event.StreamPos <= to {
					bounded = append(bounded, event)
				}
				continue
			}
			if event.StreamPos >= to {
				bounded = append(bounded, event)
			}
		}
		events = bounded
		// A bounded walk is over once it has touched its bound, however much room lies beyond it:
		// the client named the far end of the window, and an `end` past that bound would only be a
		// way to walk on past what it asked for. Which end of the page touches the bound depends
		// on which way the page was walked - "b" ends at its oldest, "f" at its newest.
		if len(events) == 0 {
			hasMore = false
		} else if dir == "b" {
			hasMore = hasMore && events[len(events)-1].StreamPos > to
		} else {
			hasMore = hasMore && events[0].StreamPos < to
		}
	}
	readable, _ := gate.keepReadable(events)
	// A former member of a room whose history opened at the join reads it as of their leave:
	// the pagination cursors stay the room's own, so paging on still walks the room, but what
	// arrives is what they were told while they were in it.
	if bound, ok := s.HistoryBound(ctx, params.RoomID, params.UserID); ok {
		until := make([]*persist.Event, 0, len(readable))
		for _, event := range readable {
			// Up to and including the bound: the event that ended the membership is part of
			// what the reader may see - it is their own membership - and it is the newest thing
			// in the history they are entitled to, so a capped page ends there rather than
			// reaching an event older still.
			if event.StreamPos <= bound {
				until = append(until, event)
			}
		}
		readable = until
	}
	result := &HistoryResult{Chunk: toWire(readable)}
	if err := s.transactionsFor(params.UserID, params.DeviceID, result.Chunk); err != nil {
		return nil, err
	}
	// MSC4115: a page of history also says what the reader was in the room at the moment each of
	// these events happened, which is the only way a client can tell a message older than its own
	// join from one it simply has not read yet.
	track, err := s.trackMembership(params.RoomID, params.UserID)
	if err != nil {
		return nil, err
	}
	track.mark(readable, result.Chunk)
	if err := s.annotateThreads(params.RoomID, params.UserID, result.Chunk); err != nil {
		return nil, err
	}
	if len(events) == 0 {
		result.Start = s.Token(from)
		// Nothing for this page. If the walk found something beyond it anyway - a run of events
		// the reader may not see, a filter that matched none of them - there is another page to
		// try; if it found nothing, the room is finished and says so by not answering.
		if hasMore {
			result.End = s.Token(from)
		}
		return result, nil
	}
	if dir == "b" {
		result.Start = s.Token(events[0].StreamPos)
		if hasMore {
			result.End = s.Token(beyond.StreamPos)
		}
	} else {
		result.Start = s.Token(events[0].StreamPos)
		if hasMore {
			result.End = s.Token(events[len(events)-1].StreamPos)
		}
	}

	// A filter that asks for lazy loaded members gets a state block of one thing: the membership
	// events of the people whose events this page carries, as the room had them when those events
	// were written. That is the whole point of the request - a client paging through a room it is
	// not looking at does not want the room's member list, and the member list is most of what a
	// state block is made of.
	if wantsLazyMembers(params.Filter) {
		state, err := s.lazyMemberState(params.RoomID, events)
		if err != nil {
			return nil, err
		}
		result.State = state
		return result, nil
	}

	// Backward pagination starts in the past, so the state at the start of the
	// window has to be supplied as well.
	if dir == "b" {
		// The state of a page is the room's current state. Only the newest version of a
		// state key is kept, so the state as it stood at the start of the page cannot be
		// rebuilt; what is sent is the room as it is now, which is what a client paging
		// backwards uses to name the room it is looking at.
		// The state of a page is the state the room held when the page began, rebuilt from the
		// versions the room wrote of each key. Today's state would name the room the client is
		// paging through as it is now, which is a different room than the one in front of them.
		state, err := s.stateAsOf(ctx, params.RoomID, events[0].StreamPos, nil, nil, nil, params.UserID)
		if err != nil {
			return nil, err
		}
		result.State = state
	}
	return result, nil
}

// parseDirection validates a pagination direction. The specification defaults
// dir to "b" for /messages, /relations and /threads, so that is the fallback
// here too; timestamp_to_event asks for "f" and passes its own default.
func parseDirection(dir, fallback string) (string, error) {
	if dir == "" {
		return fallback, nil
	}
	if dir != "b" && dir != "f" {
		return "", matrix.ErrInvalidParam("dir must be \"f\" or \"b\", got %q", dir)
	}
	return dir, nil
}

// Event implements GET /_matrix/client/v3/event/{eventId}: an event named by its id alone, with no
// room in the question. The room is then whatever the event says it is, and the reader still has to
// be able to read that room, so this is [Service.RoomEvent] with the room looked up first. An id we
// do not hold answers the same 404 as one the reader may not see, for the reason RoomEvent gives.
func (s *Service) Event(ctx context.Context, eventID, userID, deviceID string) (*matrix.Event, error) {
	event, err := s.db.EventRepo.Get(eventID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no event %s", eventID)
		}
		return nil, matrix.ErrInternal(err)
	}
	return s.RoomEvent(ctx, event.RoomID, eventID, userID, deviceID)
}

// RoomEvent returns a single event of a room, and answers GET /rooms/{roomID}/event/{eventID}.
//
// Every refusal here is a 404 rather than a 403. The specification says the event is not
// found when the user may not read it, and Complement checks exactly that: an answer that
// distinguishes "there is no such event" from "there is one and you may not see it" tells a
// caller what the room holds, which is the very thing history visibility exists to hide.
// The reads that name a *room* - /messages, /context, /state - keep the 403 that says the
// room itself is closed.
func (s *Service) RoomEvent(ctx context.Context, roomID, eventID, userID, deviceID string) (*matrix.Event, error) {
	if err := s.RequireReadable(ctx, roomID, userID); err != nil {
		return nil, matrix.ErrNotFound("no event %s in room %s", eventID, roomID)
	}
	event, err := s.db.EventRepo.GetInRoom(roomID, eventID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no event %s in room %s", eventID, roomID)
		}
		return nil, matrix.ErrInternal(err)
	}
	if event.SoftFailed {
		// An event this server's state does not support is not this room's history as
		// far as clients are concerned, whichever way they ask for it by id.
		return nil, matrix.ErrNotFound("no event %s in room %s", eventID, roomID)
	}
	gate, err := s.historyGateFor(ctx, roomID, userID)
	if err != nil {
		return nil, err
	}
	if !gate.allows(event) {
		// The event is in the room and the user may read the room; what says no is the room's
		// own decision about when its history opened. The answer is the same 404 an event that
		// does not exist earns, for the reason above.
		return nil, matrix.ErrNotFound("no event %s in room %s", eventID, roomID)
	}
	wire := event.Matrix()
	// MSC2675 lists GET /rooms/{roomId}/event/{eventId} among the endpoints that
	// bundle a thread's summary, so a client opening one event sees the same
	// unsigned.m.thread block it gets from /messages or /sync.
	annotated := []matrix.Event{wire}
	if err := s.transactionsFor(userID, deviceID, annotated); err != nil {
		return nil, err
	}
	track, err := s.trackMembership(roomID, userID)
	if err != nil {
		return nil, err
	}
	track.mark([]*persist.Event{event}, annotated)
	if err := s.annotateThreads(roomID, userID, annotated); err != nil {
		return nil, err
	}
	return &annotated[0], nil
}

// EventContextResult is the payload of /context/{eventId}.
type EventContextResult struct {
	Event        matrix.Event   `json:"event"`
	EventsBefore []matrix.Event `json:"events_before"`
	EventsAfter  []matrix.Event `json:"events_after"`
	State        []matrix.Event `json:"state"`
	Start        string         `json:"start"`
	End          string         `json:"end"`
}

// EventContext returns the neighbourhood of an event.
func (s *Service) EventContext(ctx context.Context, roomID, eventID, userID string, limit int) (*EventContextResult, error) {
	if err := s.RequireReadable(ctx, roomID, userID); err != nil {
		return nil, err
	}
	center, err := s.db.EventRepo.GetInRoom(roomID, eventID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no event %s in room %s", eventID, roomID)
		}
		return nil, matrix.ErrInternal(err)
	}
	gate, err := s.historyGateFor(ctx, roomID, userID)
	if err != nil {
		return nil, err
	}
	if !gate.allows(center) {
		return nil, matrix.ErrForbidden("this room hides events from before your membership")
	}
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	// The neighbourhood asks for one event more than it shows in the older direction, for the same
	// reason /messages does: the event just past the block is the cursor to hand out, and naming
	// anything else either repeats an event or loses one.
	beforeRows, err := s.db.EventRepo.History(roomID, center.StreamPos, "b", limit+1, 0, false)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	var beforeBeyond *persist.Event
	if len(beforeRows) > limit {
		beforeBeyond, beforeRows = beforeRows[limit], beforeRows[:limit]
	}
	after, err := s.db.EventRepo.History(roomID, center.StreamPos, "f", limit, 0, false)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	// The state around the centre event is the state that room was carrying when that event was
	// written - not the room's current state. A name, a topic or a membership that moved since
	// then would otherwise be shown as the context of an event that never saw it, and in a forked
	// history "moved since then" is exactly where today's state and that event's state part.
	state, err := s.stateAsOf(ctx, roomID, center.StreamPos, nil, nil, nil, userID)
	if err != nil {
		return nil, err
	}
	before := beforeRows
	// The neighbour blocks are history and follow the room's decision about when it opened.
	before, _ = gate.keepReadable(before)
	after, _ = gate.keepReadable(after)
	result := &EventContextResult{
		Event:        center.Matrix(),
		EventsBefore: toWire(before),
		EventsAfter:  toWire(after),
		State:        state,
	}
	// The centre event goes through the same helper the neighbour blocks use, so
	// /context carries unsigned.m.thread for the event it is about as well.
	centre := []matrix.Event{result.Event}
	if err := s.annotateThreads(roomID, userID, centre); err != nil {
		return nil, err
	}
	// The whole answer is history, so the whole answer says what the reader was in the room when
	// each of these events was written - the event asked about and the neighbours around it.
	track, err := s.trackMembership(roomID, userID)
	if err != nil {
		return nil, err
	}
	track.mark([]*persist.Event{center}, centre)
	result.Event = centre[0]
	track.mark(before, result.EventsBefore)
	track.mark(after, result.EventsAfter)
	if err := s.annotateThreads(roomID, userID, result.EventsBefore); err != nil {
		return nil, err
	}
	if err := s.annotateThreads(roomID, userID, result.EventsAfter); err != nil {
		return nil, err
	}
	if beforeBeyond != nil {
		result.Start = s.Token(beforeBeyond.StreamPos)
	} else if len(before) > 0 {
		result.Start = s.Token(before[len(before)-1].StreamPos)
	} else {
		result.Start = s.Token(center.StreamPos)
	}
	if len(after) > 0 {
		// Forward from a token means past it, so the cursor is the newest event the block carries -
		// naming the one after it instead walked straight past that event.
		result.End = s.Token(after[len(after)-1].StreamPos)
	} else {
		result.End = s.Token(center.StreamPos)
	}
	return result, nil
}

// EventByTimestamp finds the event closest to a timestamp in the requested
// direction, which is what timestamp_to_event uses to start a history window.
func (s *Service) EventByTimestamp(ctx context.Context, roomID, userID string, ts int64, dir string) (*matrix.Event, error) {
	if err := s.RequireReadable(ctx, roomID, userID); err != nil {
		return nil, err
	}
	dir, err := parseDirection(dir, "f")
	if err != nil {
		return nil, err
	}
	// Any moment counts, the epoch itself included: "the timestamp to search from, as
	// given in milliseconds since the Unix epoch" sets no lower bound, and 0 sits
	// before everything in the room, which is exactly what a client asks for when it
	// wants the first event. What is not a number is refused one layer up, where the
	// query string is read.
	events, err := s.db.EventRepo.HistoryByTimestamp(roomID, ts, dir, 1)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	if len(events) == 0 {
		if dir == "b" {
			return nil, matrix.ErrNotFound("no event found at or before %d", ts)
		}
		return nil, matrix.ErrNotFound("no event found at or after %d", ts)
	}
	wire := events[0].Matrix()
	return &wire, nil
}

// Relations lists the events that relate to an event, paginated the way
// /messages is: "b" (the default) walks newest first from the `from` token, "f"
// walks oldest first from it, and `to` bounds the far end of the window.
func (s *Service) Relations(ctx context.Context, roomID, eventID, relType, eventType, userID string, limit int, from, to, dir string) ([]matrix.Event, string, error) {
	if err := s.RequireReadable(ctx, roomID, userID); err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 1000 {
		limit = 10
	}
	direction, err := parseDirection(dir, "b")
	if err != nil {
		return nil, "", err
	}
	fromPos, err := s.PositionOf(from, 0)
	if err != nil {
		return nil, "", err
	}
	toPos, err := s.PositionOf(to, 0)
	if err != nil {
		return nil, "", err
	}
	events, err := s.db.EventRepo.Relations(persist.RelationQuery{
		RoomID:    roomID,
		EventID:   eventID,
		RelType:   relType,
		EventType: eventType,
		Limit:     limit,
		From:      fromPos,
		To:        toPos,
		Forward:   direction == "f",
	})
	if err != nil {
		return nil, "", matrix.ErrInternal(err)
	}
	next := ""
	if len(events) == limit {
		// The cursor names a position in the room, and is taken before the visibility filter
		// so that paging continues where the walk stopped rather than where the showing did.
		next = s.Token(events[len(events)-1].StreamPos)
	}
	gate, err := s.historyGateFor(ctx, roomID, userID)
	if err != nil {
		return nil, "", err
	}
	events, _ = gate.keepReadable(events)
	return toWire(events), next, nil
}

// ThreadParams captures the query parameters of GET /v1/rooms/{roomId}/threads.
type ThreadParams struct {
	RoomID string
	UserID string
	// Include is "all" (every thread) or "mine" (threads the user started or
	// took part in).
	Include string
	// Relationship is "all" (every thread) or "latest" (only the most recently
	// active thread).
	Relationship string
	// From is a pagination token pointing at the last activity of the previous
	// page when walking backwards, or of the next one when walking forwards.
	From string
	// To bounds the far end of the window; it is the counterpart of From.
	To    string
	Dir   string
	Limit int
}

// Thread is one entry of the /threads chunk: the root event of a thread with
// the size of the thread and its most recent reply attached.
type Thread struct {
	Root        matrix.Event `json:"-"`
	LatestEvent matrix.Event `json:"latest_event"`
	// Count counts the replies of the thread.
	Count int64 `json:"count"`
	// NumEvents counts every event of the thread, the root included.
	NumEvents int64 `json:"num_events"`
	// LastPos is the stream position of the most recent event of the thread.
	LastPos uint64 `json:"-"`
}

// MarshalJSON inlines the fields of the root event, which is the shape clients
// read from /threads.
func (t Thread) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(t.Root)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, err
	}
	fields["count"] = t.Count
	fields["num_events"] = t.NumEvents
	fields["latest_event"] = t.LatestEvent
	return json.Marshal(fields)
}

// Threads lists the threads of a room, by default the most recently active
// first. The counting happens in the database (EventRepo.ThreadStats) and the
// roots and latest replies are then loaded in two batched reads, so the cost
// grows with the number of threads rather than with the number of replies.
func (s *Service) Threads(ctx context.Context, params ThreadParams) ([]Thread, string, error) {
	if err := s.RequireReadable(ctx, params.RoomID, params.UserID); err != nil {
		return nil, "", err
	}
	include := params.Include
	if include == "" {
		include = "all"
	}
	if include != "all" && include != "mine" {
		return nil, "", matrix.ErrInvalidParam("include must be \"all\" or \"mine\", got %q", params.Include)
	}
	relationship := params.Relationship
	if relationship == "" {
		relationship = "all"
	}
	if relationship != "all" && relationship != "latest" {
		return nil, "", matrix.ErrInvalidParam("relationship must be \"all\" or \"latest\", got %q", params.Relationship)
	}
	limit := params.Limit
	if limit <= 0 || limit > 1000 {
		limit = 10
	}
	dir, err := parseDirection(params.Dir, "b")
	if err != nil {
		return nil, "", err
	}
	from, err := s.PositionOf(params.From, 0)
	if err != nil {
		return nil, "", err
	}
	to, err := s.PositionOf(params.To, 0)
	if err != nil {
		return nil, "", err
	}
	stats, err := s.db.EventRepo.ThreadStats(params.RoomID, params.UserID)
	if err != nil {
		return nil, "", matrix.ErrInternal(err)
	}

	// Every thread needs its root (who started it, is it still there) and its
	// most recent reply (what the listing shows), so both sets are loaded in one
	// query each.
	rootIDs := make([]string, 0, len(stats))
	positions := make([]uint64, 0, len(stats))
	for _, stat := range stats {
		lastPos := stat.LatestPos
		rootIDs = append(rootIDs, stat.RootID)
		positions = append(positions, lastPos)
	}
	roots, err := s.db.EventRepo.GetByIDs(rootIDs)
	if err != nil {
		return nil, "", matrix.ErrInternal(err)
	}
	latestByPos, err := s.db.EventRepo.ByPositions(params.RoomID, positions)
	if err != nil {
		return nil, "", matrix.ErrInternal(err)
	}

	// An empty listing answers with an empty chunk, never null: a client reads
	// chunk as an array.
	threads := make([]Thread, 0, len(stats))
	for _, stat := range stats {
		root, ok := roots[stat.RootID]
		if !ok || root.RoomID != params.RoomID {
			// A thread whose root is missing (or lives in another room) is not
			// listed.
			continue
		}
		if include == "mine" && root.Sender != params.UserID && stat.Mine == 0 {
			continue
		}
		lastPos := stat.LatestPos
		if root.StreamPos > lastPos {
			lastPos = root.StreamPos
		}
		// Threads are paginated by their most recent activity, so the window the
		// tokens describe is measured in that position: walking backwards reads
		// below `from` down to `to`, walking forwards reads above `from` up to
		// `to`.
		if !positionInWindow(lastPos, from, to, dir == "f") {
			continue
		}
		latest := root
		if reply, ok := latestByPos[stat.LatestPos]; ok {
			latest = reply
		}
		threads = append(threads, Thread{
			Root:        root.Matrix(),
			LatestEvent: latest.Matrix(),
			Count:       stat.Replies,
			NumEvents:   stat.Replies + 1,
			LastPos:     lastPos,
		})
	}
	if dir == "f" {
		slices.SortFunc(threads, func(a, b Thread) int { return cmp.Compare(a.LastPos, b.LastPos) })
	} else {
		slices.SortFunc(threads, func(a, b Thread) int { return cmp.Compare(b.LastPos, a.LastPos) })
	}
	if relationship == "latest" && len(threads) > 1 {
		// "latest" asks for the single most recently active thread of the window,
		// whichever direction the listing walks in.
		newest := threads[0]
		for _, thread := range threads[1:] {
			if thread.LastPos > newest.LastPos {
				newest = thread
			}
		}
		threads = []Thread{newest}
	}
	nextBatch := ""
	if len(threads) > limit {
		threads = threads[:limit]
		nextBatch = s.Token(threads[limit-1].LastPos)
	}
	return threads, nextBatch, nil
}

// positionInWindow reports whether a stream position lies inside the pagination
// window described by the from and to tokens for the requested direction. Both
// bounds are exclusive, which is how /messages treats its tokens.
func positionInWindow(pos, from, to uint64, forward bool) bool {
	if forward {
		return (from == 0 || pos > from) && (to == 0 || pos < to)
	}
	return (from == 0 || pos < from) && (to == 0 || pos > to)
}

// ReportQuery narrows the administrator's view of stored abuse reports. Empty
// strings match anything.
type ReportQuery struct {
	Kind     string
	RoomID   string
	EventID  string
	UserID   string
	Reporter string
	Limit    int
	Offset   int
}

// ReportRecord is a stored abuse report as shown to administrators.
type ReportRecord struct {
	ID           uint          `json:"id"`
	Kind         string        `json:"kind"`
	RoomID       string        `json:"room_id,omitempty"`
	EventID      string        `json:"event_id,omitempty"`
	UserID       string        `json:"user_id,omitempty"`
	Reporter     string        `json:"reporter"`
	Reason       string        `json:"reason,omitempty"`
	Score        int64         `json:"score,omitempty"`
	CreatedTS    int64         `json:"origin_server_ts"`
	EventContent matrix.Object `json:"event_content,omitempty"`
}

// reportFilter turns a service level query into a storage filter.
func reportFilter(query ReportQuery, limit, offset int) persist.ReportFilter {
	return persist.ReportFilter{
		Kind:     query.Kind,
		RoomID:   query.RoomID,
		EventID:  query.EventID,
		UserID:   query.UserID,
		Reporter: query.Reporter,
		Limit:    limit,
		Offset:   offset,
	}
}

// validReportKind reports whether kind names one of the three report kinds.
func validReportKind(kind string) bool {
	switch kind {
	case persist.ReportKindEvent, persist.ReportKindRoom, persist.ReportKindUser:
		return true
	}
	return false
}

// Reports returns the stored abuse reports, newest first, together with the
// number of reports that match regardless of the limit.
func (s *Service) Reports(ctx context.Context, query ReportQuery) ([]ReportRecord, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, matrix.ErrInternal(err)
	}
	if query.Kind != "" && !validReportKind(query.Kind) {
		return nil, 0, matrix.ErrInvalidParam("unknown report kind %q", query.Kind)
	}
	limit := query.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	filter := reportFilter(query, limit, query.Offset)
	reports, err := s.db.ReportRepo.List(filter)
	if err != nil {
		return nil, 0, matrix.ErrInternal(err)
	}
	total, err := s.db.ReportRepo.Count(reportFilter(query, 0, 0))
	if err != nil {
		return nil, 0, matrix.ErrInternal(err)
	}
	records := make([]ReportRecord, 0, len(reports))
	for _, report := range reports {
		records = append(records, reportRecord(report))
	}
	return records, total, nil
}

// reportRecord converts a stored report into its administrator-facing form.
func reportRecord(report *persist.Report) ReportRecord {
	record := ReportRecord{
		ID:        report.ID,
		Kind:      report.Kind,
		RoomID:    report.RoomID,
		EventID:   report.EventID,
		UserID:    report.UserID,
		Reporter:  report.Reporter,
		Reason:    report.Reason,
		Score:     report.Score,
		CreatedTS: report.CreatedTS,
	}
	if report.EventContent != "" {
		content := matrix.Object{}
		if err := json.Unmarshal([]byte(report.EventContent), &content); err == nil {
			record.EventContent = content
		}
	}
	return record
}

// ReportEvent records an abuse report about an event. The request is validated
// so that clients get honest errors instead of a silent success, and the report
// is stored for whoever has to act on it.
func (s *Service) ReportEvent(ctx context.Context, roomID, eventID, userID, reason string, score *int) error {
	if err := s.RequireJoined(ctx, roomID, userID); err != nil {
		return err
	}
	event, err := s.db.EventRepo.GetInRoom(roomID, eventID)
	if err != nil {
		if persist.IsNotFound(err) {
			return matrix.ErrNotFound("no event %s in room %s", eventID, roomID)
		}
		return matrix.ErrInternal(err)
	}
	if score != nil && *score > 0 {
		return matrix.ErrInvalidParam("score must be a negative number, got %d", *score)
	}
	report := &persist.Report{
		Kind:     persist.ReportKindEvent,
		RoomID:   roomID,
		EventID:  eventID,
		Reporter: userID,
		Reason:   reason,
		// The content is copied because the reported event may be redacted
		// before anyone reads the report.
		EventContent: event.Content,
		CreatedTS:    s.NowMS(),
	}
	if score != nil {
		report.Score = int64(*score)
	}
	if err := s.db.ReportRepo.Add(report); err != nil {
		return matrix.ErrInternal(err)
	}
	log.Printf("abuse report room=%s event=%s by=%s score=%v reason=%q", roomID, eventID, userID, score, reason)
	return nil
}

// ReportRoom records a report about a room as a whole.
func (s *Service) ReportRoom(ctx context.Context, roomID, userID, reason string) error {
	room, err := s.MustRoom(ctx, roomID)
	if err != nil {
		return err
	}
	if err := s.RequireReadable(ctx, room.ID, userID); err != nil {
		return err
	}
	report := &persist.Report{
		Kind:      persist.ReportKindRoom,
		RoomID:    room.ID,
		Reporter:  userID,
		Reason:    reason,
		CreatedTS: s.NowMS(),
	}
	if err := s.db.ReportRepo.Add(report); err != nil {
		return matrix.ErrInternal(err)
	}
	log.Printf("room report room=%s by=%s reason=%q", room.ID, userID, reason)
	return nil
}

// ReportUser records a report about a user of this homeserver.
func (s *Service) ReportUser(ctx context.Context, targetID, reporterID, reason string) error {
	if !s.UserExists(ctx, targetID) {
		return matrix.ErrNotFound("no user %s", targetID)
	}
	if targetID == reporterID {
		return matrix.ErrInvalidParam("reporting your own account is not useful")
	}
	report := &persist.Report{
		Kind:      persist.ReportKindUser,
		UserID:    targetID,
		Reporter:  reporterID,
		Reason:    reason,
		CreatedTS: s.NowMS(),
	}
	if err := s.db.ReportRepo.Add(report); err != nil {
		return matrix.ErrInternal(err)
	}
	log.Printf("user report user=%s by=%s reason=%q", targetID, reporterID, reason)
	return nil
}

// historyGate answers the half of MSC2675 that a room-level permission check cannot: not
// whether a user may read a room, but which of its events they may read. A room whose history
// visibility is `joined` shows a member the events that were sent while they were a member, and
// `invited` opens the history from the invite onwards. Without this half, a member who joined
// last week can ask for the room's first event by id and be answered, in a room that decided
// they should not see it.
//
// The gate reads the room's membership events for this user once and answers from them. A room
// that named `shared`, named nothing, or named a visibility this server does not know needs
// none of that - the room is open to everyone the room-level check admitted, which is what
// every read on this server has always done - so the common case costs no query at all.
type historyGate struct {
	visibility string
	userID     string
	// track is where this user's membership of the room changed and what it became there.
	// It is only read when the room opened its history on a membership; a room that is open
	// to everyone costs no query for it.
	track *membershipTrack
}

// membershipTrack is one user's membership history of one room: where it changed, in the order the
// room applied the changes, and what it became there. The room's own `m.room.member` events are the
// only record of it, and two features ask the same question of them - whether a room that opens its
// history at the join may show an event, and (MSC4115) what the reader's membership was when an
// event they are now being shown was written.
type membershipTrack struct {
	positions   []uint64
	memberships []string
}

// trackMembership reads that record. An empty reader - a server-internal read, a session that has
// been logged out - is answered with a track that knows nothing rather than an error, because both
// features that ask have a sensible answer for "nobody is reading".
func (s *Service) trackMembership(roomID, userID string) (*membershipTrack, error) {
	if userID == "" {
		return nil, nil
	}
	rows, err := s.db.EventRepo.StateHistory(roomID, matrix.TypeMember, userID)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	track := &membershipTrack{}
	for _, row := range rows {
		var content matrix.MemberContent
		if err := matrix.DecodeContent(matrix.RawMessage(row.Content), &content); err != nil || content.Membership == "" {
			continue
		}
		track.positions = append(track.positions, row.StreamPos)
		track.memberships = append(track.memberships, content.Membership)
	}
	return track, nil
}

// at is the membership at a position: the last change at or before it, and nothing when the room
// says the user was not in it yet. A track that is not there never was.
func (t *membershipTrack) at(pos uint64) string {
	if t == nil {
		return ""
	}
	membership := ""
	for i, at := range t.positions {
		if at > pos {
			break
		}
		membership = t.memberships[i]
	}
	return membership
}

// mark writes the answer of MSC4115 into the `unsigned` block of every event of a page: the
// reader's membership at the moment that event was written. `rows` and `wire` are the same events
// twice, once as the database rows that carry the stream position and once as the object a client
// is being answered with.
//
// Before the first membership event of theirs a room did not know this user, and the specification
// calls not being a member `leave` - which is also the only answer a client can act on, because a
// room whose history opens at the join never shows the events that would have said otherwise.
func (t *membershipTrack) mark(rows []*persist.Event, wire []matrix.Event) {
	if t == nil || len(rows) != len(wire) {
		return
	}
	for i, row := range rows {
		membership := t.at(row.StreamPos)
		if membership == "" {
			membership = matrix.MembershipLeave
		}
		if wire[i].Unsigned == nil {
			wire[i].Unsigned = matrix.Object{}
		}
		wire[i].Unsigned["membership"] = membership
	}
}

// historyGateFor builds the gate for one room and one user. Callers have already decided that
// the user may read the room at all; the gate only answers the "when" half.
func (s *Service) historyGateFor(ctx context.Context, roomID, userID string) (*historyGate, error) {
	gate := &historyGate{visibility: s.HistoryVisibility(ctx, roomID), userID: userID}
	if gate.visibility != matrix.HistoryJoined && gate.visibility != matrix.HistoryInvited {
		return gate, nil
	}
	track, err := s.trackMembership(roomID, userID)
	if err != nil {
		return nil, err
	}
	gate.track = track
	return gate, nil
}

// allows reports whether this user may read this event.
func (g *historyGate) allows(event *persist.Event) bool {
	switch g.visibility {
	case matrix.HistoryJoined, matrix.HistoryInvited:
	default:
		return true
	}
	// A user's own membership events are theirs whatever the room decided. A client that
	// cannot see the event which opened or closed their membership cannot tell the user why
	// a room appeared or went away.
	if event.Type == matrix.TypeMember && event.StateKey == g.userID {
		return true
	}
	switch g.track.at(event.StreamPos) {
	case matrix.MembershipJoin:
		return true
	case matrix.MembershipInvite:
		// An invite is the point at which `invited` opened the room to this user; for
		// `joined` it is not enough, because the room chose the join as that point.
		return g.visibility == matrix.HistoryInvited
	}
	return false
}

// keepReadable drops from a batch the events this user may not read, and says how many it
// dropped: a caller that trimmed a page wants to know that it did.
func (g *historyGate) keepReadable(events []*persist.Event) ([]*persist.Event, int) {
	if g.visibility != matrix.HistoryJoined && g.visibility != matrix.HistoryInvited {
		return events, 0
	}
	kept := make([]*persist.Event, 0, len(events))
	for _, event := range events {
		if g.allows(event) {
			kept = append(kept, event)
		}
	}
	return kept, len(events) - len(kept)
}

// historyGates holds one gate per room for a read that crosses rooms - a search, a sync - so
// that a hundred rooms cost a hundred cheap questions rather than one per event.
type historyGates struct {
	service *Service
	ctx     context.Context
	userID  string
	gates   map[string]*historyGate
}

func (s *Service) historyGates(ctx context.Context, userID string) *historyGates {
	return &historyGates{service: s, ctx: ctx, userID: userID, gates: map[string]*historyGate{}}
}

// allows answers for the room the event belongs to, building that room's gate the first time
// an event of it arrives.
func (h *historyGates) allows(event *persist.Event) (bool, error) {
	gate, ok := h.gates[event.RoomID]
	if !ok {
		var err error
		gate, err = h.service.historyGateFor(h.ctx, event.RoomID, h.userID)
		if err != nil {
			return false, err
		}
		h.gates[event.RoomID] = gate
	}
	return gate.allows(event), nil
}

// lazyMemberState builds the state block of a lazy loaded page: for each sender in the chunk,
// the membership event the room held for them at the point their own newest event in the chunk
// was written. A sender the room never described is simply absent.
func (s *Service) lazyMemberState(roomID string, events []*persist.Event) ([]matrix.Event, error) {
	newest := map[string]uint64{}
	for _, event := range events {
		if event.Sender == "" {
			continue
		}
		if event.StreamPos > newest[event.Sender] {
			newest[event.Sender] = event.StreamPos
		}
	}
	type entry struct {
		sender string
		event  matrix.Event
	}
	entries := make([]entry, 0, len(newest))
	for sender, pos := range newest {
		member, err := s.stateEventUntil(roomID, matrix.TypeMember, sender, pos)
		if err != nil {
			if persist.IsNotFound(err) {
				// The room never said what this user was: a peer's event whose membership the
				// room never carried is not a membership event this server can invent.
				continue
			}
			return nil, err
		}
		entries = append(entries, entry{sender: sender, event: member.Matrix()})
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.sender, b.sender) })
	out := make([]matrix.Event, 0, len(entries))
	for _, item := range entries {
		out = append(out, item.event)
	}
	return out, nil
}

// lazySection is one filter section that may ask for lazy loading, in either spelling.
type lazySection struct {
	LazyLoadMembers *bool      `json:"lazy_load_members"`
	LazyLoadOptions lazyOption `json:"lazy_load_options"`
}

// wantsLazyMembers reads a lazy-loading request out of the `filter` a /messages request carries.
// Clients write it three ways: flat on the filter itself, inside the `room_event_filter` wrapper a
// stored filter document uses, and in the MSC4222 `lazy_load_options` block. A server that reads
// one spelling answers the other two with the room's whole member list.
func wantsLazyMembers(raw string) bool {
	if raw == "" {
		return false
	}
	var doc struct {
		lazySection
		RoomEventFilter struct {
			lazySection
		} `json:"room_event_filter"`
		Room struct {
			State    lazySection `json:"state"`
			Timeline lazySection `json:"timeline"`
		} `json:"room"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return false
	}
	for _, section := range []lazySection{
		doc.lazySection,
		doc.RoomEventFilter.lazySection,
		doc.Room.State,
		doc.Room.Timeline,
	} {
		if (section.LazyLoadMembers != nil && *section.LazyLoadMembers) || section.LazyLoadOptions.LazyLoadMembers {
			return true
		}
	}
	return false
}
