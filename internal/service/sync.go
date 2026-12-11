package service

import (
	"context"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// SyncParams captures the query parameters of GET /sync.
type SyncParams struct {
	UserID    string
	DeviceID  string
	Since     uint64
	Timeout   time.Duration
	Limit     int
	FilterID  string
	FilterRaw string
	// SetPresence is `set_presence` of the sync: whether the one asking is here. It is not
	// decoration - "offline" is how a client says do not mark me present, and a server that
	// marks it anyway tells a room somebody is there when that somebody is a hidden tab.
	SetPresence string
}

// Sync performs a (long polling) sync for a device.
//
// The call returns as soon as new data exists for the user, or after the
// requested timeout. Waiting happens on the realtime hub rather than by
// polling the database: the hub wakes every waiting sync when an event is
// appended, and each waiter unsubscribes before returning so no goroutine
// outlives the request.
func (s *Service) Sync(ctx context.Context, params SyncParams) (*matrix.SyncResponse, error) {
	filter, err := s.syncFilter(ctx, params)
	if err != nil {
		return nil, err
	}
	if params.Limit <= 0 || params.Limit > 1000 {
		params.Limit = 10
	}
	// The sync itself is the account saying whether it is there, so it is what marks presence -
	// not the request that carried it. [Service.PresentOnSync] reads the parameter.
	s.PresentOnSync(ctx, params.UserID, params.SetPresence)

	notify, cancel := s.hub.Subscribe()
	defer cancel()

	deadline := time.NewTimer(params.Timeout)
	defer deadline.Stop()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		response, changed, err := s.buildSync(ctx, params, filter)
		if err != nil {
			return nil, err
		}
		// An initial sync always returns, and an incremental sync returns as
		// soon as it carries something new.
		if params.Since == 0 || changed || params.Timeout == 0 {
			return response, nil
		}
		select {
		case <-ctx.Done():
			return response, ctx.Err()
		case <-deadline.C:
			return response, nil
		case <-ticker.C:
			// Fallback wake-up in case a notification was dropped.
		case <-notify:
		}
	}
}

// buildSync assembles a sync response and reports whether it contains new data
// compared with the "since" position.
func (s *Service) buildSync(ctx context.Context, params SyncParams, filter *SyncFilter) (*matrix.SyncResponse, bool, error) {
	userID := params.UserID
	since := params.Since
	// The batch token names what is stored, never what the allocator has reached:
	// answering from the counter can name a change this response did not see, and
	// every later since token would then walk past it.
	pos := s.committedStreamPos()

	joined, err := s.db.MembershipRepo.RoomsFor(userID, matrix.MembershipJoin)
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	invited, err := s.db.MembershipRepo.RoomsFor(userID, matrix.MembershipInvite)
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	left, err := s.db.MembershipRepo.RoomsFor(userID, matrix.MembershipLeave)
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	// A knock is an outstanding question, and a question nobody answers is still open: the
	// room belongs in the sync of the user who knocked, with the state of the room they are
	// waiting to be let into. Leaving it out leaves a client that has knocked showing
	// nothing, and a user who cannot tell whether they asked.
	knocked, err := s.db.MembershipRepo.RoomsFor(userID, matrix.MembershipKnock)
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	// A banned user is told about the room as well. The leave bucket is where "you are not
	// in this room any more" is reported, and a ban is exactly that; a sync that says
	// nothing leaves a client showing a room its user was thrown out of, and the ban event
	// - the only explanation of the change - never reaches them.
	banned, err := s.db.MembershipRepo.RoomsFor(userID, matrix.MembershipBan)
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	left = append(left, banned...)

	response := &matrix.SyncResponse{
		NextBatch: s.Token(pos),
		Rooms: matrix.Rooms{
			Join:   map[string]*matrix.JoinedRoom{},
			Invite: map[string]*matrix.InvitedRoom{},
			Leave:  map[string]*matrix.LeftRoom{},
			Knock:  map[string]*matrix.KnockedRoom{},
		},
	}
	changed := false

	// MSC3023 puts hiding the people a user has ignored on the server rather than the client: a
	// client that is sent their events has to fetch them, decrypt them and be careful not to show
	// them, and in an encrypted room it cannot read them to decide at all.
	ignored := s.ignoredUsers(ctx, userID)

	// The presence section answers "who of the people I share rooms with changed since this
	// token". It is carried on every response and empty when nothing changed, and what matters is
	// that a change is tied to a position rather than to the round it happened in: a client that
	// is offline for the moment somebody leaves is told on the next round, because the row still
	// stands past the token it holds.
	presenceEvents, err := s.presenceEventsForSync(ctx, userID, since, ignored)
	if err != nil {
		return nil, false, err
	}
	// An empty list, never `null`. The specification calls `events` an array and Synapse sends
	// `[]`, and the client that decides with `Array.isArray(data.presence?.events)` reads a null as
	// "this server does not answer the question" - the same silence that left a whole house of dots
	// grey once before, in `unread_notifications`.
	if presenceEvents == nil {
		presenceEvents = []matrix.Event{}
	}
	response.Presence = &matrix.Ephemeral{Events: presenceEvents}
	changed = changed || len(presenceEvents) > 0

	for _, roomID := range joined {
		room, roomChanged, err := s.joinedRoomSync(ctx, userID, params.DeviceID, roomID, since, params.Limit, filter, ignored)
		if err != nil {
			return nil, false, err
		}
		if room == nil {
			continue
		}
		response.Rooms.Join[roomID] = room
		changed = changed || roomChanged
	}
	for _, roomID := range invited {
		// An invite from somebody on the ignore list is not handed over at all: a room that is
		// in the response unlabelled is a room the client has to explain.
		if ignored[s.invitedBy(ctx, roomID, userID)] {
			continue
		}
		room, inviteChanged, err := s.invitedRoomSync(ctx, userID, roomID, since)
		if err != nil {
			return nil, false, err
		}
		response.Rooms.Invite[roomID] = room
		changed = changed || inviteChanged
	}
	for _, roomID := range knocked {
		room, knockChanged, err := s.knockedRoomSync(ctx, userID, roomID, since)
		if err != nil {
			return nil, false, err
		}
		response.Rooms.Knock[roomID] = room
		changed = changed || knockChanged
	}
	for _, roomID := range left {
		room, roomChanged, err := s.leftRoomSync(ctx, userID, roomID, since, params.Limit, filter)
		if err != nil {
			return nil, false, err
		}
		if room == nil {
			continue
		}
		response.Rooms.Leave[roomID] = room
		changed = changed || roomChanged
	}

	accountData, err := s.accountDataEvents(userID, since)
	if err != nil {
		return nil, false, err
	}
	if len(accountData) > 0 {
		response.AccountData = &matrix.Ephemeral{Events: accountData}
		changed = true
	}

	toDevice, err := s.toDeviceEvents(userID, params.DeviceID, since)
	if err != nil {
		return nil, false, err
	}
	if len(toDevice) > 0 {
		response.ToDevice = &matrix.Ephemeral{Events: toDevice}
		changed = true
	}

	// The key counts belong to a device rather than to a user, so they are only
	// reported when the request is authenticated with one. They are part of every
	// response: a client decides whether to upload more keys from these numbers.
	if params.DeviceID != "" {
		counts, fallback, err := s.OneTimeKeyCounts(ctx, userID, params.DeviceID)
		if err != nil {
			return nil, false, err
		}
		response.DeviceOneTimeCount = &counts
		response.UnusedFallbackKeys = fallback
	}

	// Device list changes only make sense relative to an earlier position; a
	// first sync gets the whole key set from POST /keys/query instead.
	if since > 0 {
		lists, err := s.DeviceListChanges(ctx, userID, since, pos, params.DeviceID)
		if err != nil {
			return nil, false, err
		}
		if lists != nil {
			response.DeviceLists = lists
			changed = true
		}
	} else {
		// A client that has never synced gets its push rules with the first
		// response: they decide whether the events arriving in this response are
		// notifications, so a client that has to ask /pushrules first has already
		// missed the point of them.
		rules, err := s.PushRules(ctx, userID)
		if err != nil {
			return nil, false, err
		}
		response.PushRules = &rules
	}

	receipts, err := s.receiptEventsForRooms(joined, since, userID)
	if err != nil {
		return nil, false, err
	}
	for roomID, events := range receipts {
		room := response.Rooms.Join[roomID]
		if room == nil {
			room = &matrix.JoinedRoom{
				Timeline: matrix.Timeline{Events: []matrix.Event{}, PrevBatch: s.Token(since)},
				State:    matrix.State{Events: []matrix.Event{}},
			}
			response.Rooms.Join[roomID] = room
		}
		// The receipts are added to whatever the room already carries rather than
		// replacing it: a room's ephemeral events also include the typing indicator, and
		// a sync that reports one of them by dropping the other is a client with a
		// conversation that appears to have stopped.
		if room.Ephemeral == nil {
			room.Ephemeral = &matrix.Ephemeral{Events: events}
		} else {
			room.Ephemeral.Events = append(room.Ephemeral.Events, events...)
		}
		changed = true
	}

	if len(response.Rooms.Join) == 0 {
		response.Rooms.Join = nil
	}
	if len(response.Rooms.Invite) == 0 {
		response.Rooms.Invite = nil
	}
	if len(response.Rooms.Leave) == 0 {
		response.Rooms.Leave = nil
	}
	return response, changed, nil
}

// joinedRoomSync renders the join section of one room.
// syncWindowProbe is how many extra rows a timeline read takes beyond the window, so that events a
// reader may not see - an ignored sender, a filtered type, an event MSC2675 keeps from them - cannot
// eat the window and then be counted as a gap in it. It is deliberately modest: a room that wrote
// more than this between two syncs is a room whose reader is far behind anyway.
const syncWindowProbe = 50

func (s *Service) joinedRoomSync(ctx context.Context, userID, deviceID, roomID string, since uint64, limit int, filter *SyncFilter, ignored map[string]bool) (*matrix.JoinedRoom, bool, error) {
	want := filter.timelineLimit(limit)
	var events []*persist.Event
	// A window holds `limit` events *this reader is allowed to see*. Reading the room's newest rows
	// and filtering afterwards lets the events a person never sees eat their window and then calls
	// the shortfall a gap - and a gap is the one word that makes matrix-js-sdk throw its live
	// timeline away (`resetLiveTimeline`, sync.ts), which reads as a channel that reloads itself.
	// Synapse applies filters where it selects, so it never does this; the wider read below is our
	// version of the same rule, and only a page that runs out mid-window is a gap.
	visible, ranOut := 0, false
	if want > 0 {
		var err error
		events, err = s.db.EventRepo.Timeline(roomID, since, want+syncWindowProbe)
		if err != nil {
			return nil, false, matrix.ErrInternal(err)
		}
		ranOut = len(events) == want+syncWindowProbe
	}
	// The filter's timeline section names what a client reads, and MSC2675 names when the room
	// opened to them. Both say which of the room's events arrive.
	gate, err := s.historyGateFor(ctx, roomID, userID)
	if err != nil {
		return nil, false, err
	}
	kept := make([]*persist.Event, 0, len(events))
	for _, event := range events {
		if !filter.allowedInTimeline(event.Type, event.Sender) || !gate.allows(event) {
			continue
		}
		// The words of somebody on the ignore list are not sent. Their membership events are: a
		// room a user can still see has to be able to say who joined, left or was kicked, or the
		// room renders as one where things silently happened.
		if ignored[event.Sender] && event.Type != matrix.TypeMember {
			continue
		}
		kept = append(kept, event)
	}
	events = kept
	// What this reader may see, counted before the window cut them down: that is the only number
	// `limited` may be measured against.
	visible = len(kept)
	if want > 0 && visible > want {
		events = kept[visible-want:]
	}
	room := &matrix.JoinedRoom{
		Timeline: matrix.Timeline{
			Events: toWire(events),
			// prev_batch names where a client walks back from. A capped window has to point at
			// its own beginning, or the events that were left out of it - the gap the `limited`
			// flag just announced - would be unreachable by paging.
			PrevBatch: s.Token(since),
		},
		State: matrix.State{Events: []matrix.Event{}},
	}
	if room.Timeline.Events == nil {
		room.Timeline.Events = []matrix.Event{}
	}
	// MSC4354's sticky events, next: the ones this response's timeline does not already carry.
	// They are read before the state section because the specification makes them count for lazy
	// loading - a membership that only a sticky event speaks for is still a membership the client
	// needs - and because a late joiner's whole picture of a running call is in here.
	sticky, err := s.stickySection(roomID, since, events, ignored)
	if err != nil {
		return nil, false, err
	}
	if len(sticky) > 0 {
		room.Sticky = &matrix.Ephemeral{Events: sticky}
	}

	// The device that sent an event of this room gets its own transaction ids back: this is the
	// local echo a client uses to match an event it is waiting for against the one it asked for.
	if err := s.transactionsFor(userID, deviceID, room.Timeline.Events); err != nil {
		return nil, false, err
	}
	// MSC4115: each event of the timeline also says what the reader's own membership of the room
	// was when it was written, which is how a client knows it is being shown a message older than
	// the room it is in - a room that opens its history at the join cannot show otherwise.
	track, err := s.trackMembership(roomID, userID)
	if err != nil {
		return nil, false, err
	}
	track.mark(events, room.Timeline.Events)
	if err := s.annotateThreads(roomID, userID, room.Timeline.Events); err != nil {
		return nil, false, err
	}
	heroes, joinedCount, invitedCount, err := s.syncRoomSummary(roomID, userID)
	if err != nil {
		return nil, false, err
	}
	room.Summary = matrix.RoomSummary{Heroes: heroes, JoinedMemberCount: &joinedCount, InvitedMemberCount: &invitedCount}

	// Clients need the room state when they first see a room, and when they
	// joined after the sync token; later syncs only carry state deltas.
	// A filter that asks for lazy loaded members gets the membership events of the people this
	// timeline speaks for, plus the reader's own, and nothing else. The room's other state still
	// arrives: lazy loading is a promise about the member list, not about the room.
	var members map[string]bool
	if filter != nil && filter.LazyLoadState {
		members = senderKeysIn(events)
		// MSC4354: sticky events count like timeline events when deciding which memberships a
		// lazy-loading client is shown. A call whose participants' sticky member events arrive
		// without their memberships is a call rendered as people with no names.
		for _, event := range sticky {
			if members == nil {
				members = map[string]bool{}
			}
			members[event.Sender] = true
		}
		// A hero the state does not vouch for is a name the client cannot use. The rule is a
		// MUST: "When lazy-loading room members is enabled, the membership events for the
		// heroes MUST be included in the `state`, unless they are redundant" — and the room
		// whose summary lists five people none of whom appear in its state is a room that
		// cannot be named. "Unless they are redundant" is already honoured: a key the timeline
		// carries is dropped before the member list is consulted.
		for _, hero := range heroes {
			if members == nil {
				members = map[string]bool{}
			}
			members[hero] = true
		}
	}
	if since == 0 || s.membershipAfter(roomID, userID, since) {
		state, err := s.stateEvents(ctx, roomID, filter, stateKeysIn(events), members, userID)
		if err != nil {
			return nil, false, err
		}
		room.State = matrix.State{Events: state, PrevBatch: s.Token(since)}
	} else {
		state, err := s.stateDelta(roomID, since, stateKeysIn(events), members, userID)
		if err != nil {
			return nil, false, err
		}
		room.State = matrix.State{Events: state, PrevBatch: s.Token(since)}
	}

	typing, err := s.typingEvents(roomID, userID, since)
	if err != nil {
		return nil, false, err
	}
	accountData, err := s.roomAccountDataEvents(userID, roomID, since)
	if err != nil {
		return nil, false, err
	}
	if len(typing) > 0 || len(accountData) > 0 {
		if len(typing) > 0 {
			room.Ephemeral = &matrix.Ephemeral{Events: typing}
		}
		if len(accountData) > 0 {
			room.AccountData = &matrix.Ephemeral{Events: accountData}
		}
	}

	// The unread counts of the room, and - when the filter asked for them - per conversation.
	// With the flag on, `unread_notifications` narrows to the main timeline and each thread gets
	// its own entry; with it off the two are summed, which is what a client that knows nothing of
	// threads reads.
	unread, threadUnread, err := s.unreadCounts(ctx, userID, roomID, filter != nil && filter.ThreadUnreadCounts)
	if err != nil {
		return nil, false, err
	}
	room.UnreadNotifications = unread
	room.UnreadThreadUnread = threadUnread
	invites, err := s.db.MembershipRepo.Count(roomID, matrix.MembershipInvite)
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	room.InviteCount = invites

	// `limited` promises that events exist which this response does not carry: the room wrote more
	// than the window holds, or our own copy of it has a hole. Events this person may never see are
	// not such events - a sender on their ignore list, an event MSC2675 keeps from them, a type their
	// filter excludes - and promising a hole they can never page towards is expensive: matrix-js-sdk
	// answers a `limited` timeline holding nothing it knows with `resetLiveTimeline`, which is the
	// channel reloading itself. The gap half stays whatever the count says: a delivered event naming
	// a parent this server never got means something is missing between, and saying so is what lets
	// a client page for it instead of concluding the room stood still.
	limited := ranOut || visible > want
	if !limited {
		names := make([]string, 0, len(events))
		for _, event := range events {
			names = append(names, event.PrevEventIDs()...)
		}
		limited = len(s.unheld(names)) > 0
	}
	room.Timeline.Limited = limited
	if len(events) > 0 && (limited || since == 0) {
		room.Timeline.PrevBatch = s.Token(events[0].StreamPos)
	} else if len(events) > 0 {
		// Nothing was skipped: walking back from where the client stopped is the honest
		// cursor, and pointing at the first event of a window the client already holds would
		// make it page over the same ground.
		room.Timeline.PrevBatch = s.Token(since)
	} else {
		pos, err := s.db.EventRepo.LatestRoomStreamPos(roomID)
		if err != nil {
			return nil, false, matrix.ErrInternal(err)
		}
		room.Timeline.PrevBatch = s.Token(pos)
	}
	return room, len(events) > 0 || len(typing) > 0 || len(accountData) > 0, nil
}

// membershipAfter reports whether the stored membership event of a user in a
// room was written after a position.
func (s *Service) membershipAfter(roomID, userID string, since uint64) bool {
	row, err := s.db.MembershipRepo.Get(roomID, userID)
	if err != nil {
		return true
	}
	event, err := s.db.EventRepo.Get(row.EventID)
	if err != nil {
		return true
	}
	return event.StreamPos > since
}

// annotateThreads attaches the m.thread summary of a thread root to the
// timeline events that carry one, which is how clients render threads without
// extra requests.
func (s *Service) annotateThreads(roomID, userID string, events []matrix.Event) error {
	if len(events) == 0 {
		return nil
	}
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	replies, err := s.db.EventRepo.ThreadsFor(roomID, ids)
	if err != nil {
		return matrix.ErrInternal(err)
	}
	if len(replies) == 0 {
		return nil
	}
	type digest struct {
		count        int64
		latest       *persist.Event
		participated bool
	}
	byRoot := map[string]*digest{}
	for _, reply := range replies {
		entry, ok := byRoot[reply.RelatesTo]
		if !ok {
			entry = &digest{}
			byRoot[reply.RelatesTo] = entry
		}
		entry.count++
		if reply.Sender == userID {
			entry.participated = true
		}
		if entry.latest == nil || reply.StreamPos > entry.latest.StreamPos {
			entry.latest = reply
		}
	}
	for i := range events {
		entry, ok := byRoot[events[i].ID]
		if !ok || entry.latest == nil {
			continue
		}
		if events[i].Unsigned == nil {
			events[i].Unsigned = matrix.Object{}
		}
		events[i].Unsigned["m.thread"] = matrix.Object{
			"num_events":                entry.count + 1,
			"latest_event":              entry.latest.Matrix(),
			"current_user_participated": entry.participated || events[i].Sender == userID,
		}
	}
	return nil
}

// toWire converts stored events into their wire representation.
// stickySection renders MSC4354's `sticky.events` for one room.
//
// Three rules decide who lands in it, and each is a bug if inverted. A sticky event the
// timeline already carries is left out, so a client never sees one twice in a response - but
// the dedupe happens *after* the timeline filter, so an event the filter removed from the
// timeline still arrives here, which is the point: the filter says what a client reads in the
// timeline, not what it may know. Somebody on the reader's ignore list is left out, as they are
// everywhere else. And history visibility is not applied at all: the MSC is explicit that any
// joined user or server is entitled to a still-sticky event for as long as it is sticky, because
// the guarantee is about being reliably delivered, not about being allowed to read a room's past.
//
// The count is capped at MSC4354's suggested 100. Events that expire while this response is
// being built are dropped rather than sent with a zero or negative remaining time, which the
// specification forbids.
func (s *Service) stickySection(roomID string, since uint64, timeline []*persist.Event, ignored map[string]bool) ([]matrix.Event, error) {
	candidates, err := s.db.EventRepo.Sticky(roomID, s.NowMS(), since, stickySyncLimit+len(timeline)+1)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	inTimeline := make(map[string]bool, len(timeline))
	for _, event := range timeline {
		inTimeline[event.EventID] = true
	}
	now := s.NowMS()
	out := make([]matrix.Event, 0, stickySyncLimit)
	for _, event := range candidates {
		if len(out) >= stickySyncLimit {
			break
		}
		if inTimeline[event.EventID] || ignored[event.Sender] {
			continue
		}
		remaining := event.StickyExpiresTS - now
		if remaining <= 0 {
			continue
		}
		wire := event.Matrix()
		if wire.Unsigned == nil {
			wire.Unsigned = matrix.Object{}
		}
		wire.Unsigned["sticky_duration_remaining_ms"] = remaining
		out = append(out, wire)
	}
	return out, nil
}

func toWire(events []*persist.Event) []matrix.Event {
	out := make([]matrix.Event, 0, len(events))
	for _, event := range events {
		out = append(out, event.Matrix())
	}
	return out
}

// invitedBy names who sent the invite a room is currently held in for a user. An empty answer
// means the room does not say, which counts as "not somebody the reader ignores".
func (s *Service) invitedBy(ctx context.Context, roomID, userID string) string {
	row, err := s.db.MembershipRepo.Get(roomID, userID)
	if err != nil {
		return ""
	}
	event, err := s.db.EventRepo.Get(row.EventID)
	if err != nil {
		return ""
	}
	return event.Sender
}
