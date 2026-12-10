package service

import (
	"context"
	"time"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// SlidingSync implements POST /_matrix/client/v4/sync (MSC4186).
//
// A sliding sync is a conversation about a connection rather than about a moment in the
// stream: the client says which rooms it cares about and how much of each it wants, and the
// server answers with only what that connection has not been told. That makes the position
// token a claim about a relationship this server holds, not a number anybody can use, so the
// first job of every request is to find the connection the token was issued to and refuse any
// request whose token does not belong to the user and device making it.
//
// What a connection has been shown is never a permission. Whether the user may see a room is
// asked of the room, on every request, because a stolen or replayed position token must not be
// able to open a door.
//
// legacyEndpoint says whether the request arrived on the unstable org.matrix.simplified_msc3575
// path. The rooms are the same on both URLs; the extension sections differ, because the MSCs
// that define them keep the pre-MSC answer shape for the URL those clients still use and ask
// for the accepted shape on /v4/sync.
func (s *Service) SlidingSync(ctx context.Context, userID, deviceID string,
	req *matrix.SlidingSyncRequest, legacyEndpoint bool) (*matrix.SlidingSyncResponse, error) {
	if req == nil {
		req = &matrix.SlidingSyncRequest{}
	}
	if err := checkSlidingRequest(req); err != nil {
		return nil, err
	}
	conn, initial, err := s.openSlidingConnection(ctx, userID, deviceID, req.ConnID, req.Pos)
	if err != nil {
		return nil, err
	}

	// A timeout only makes sense once the connection exists: an initial request has
	// everything to say and answers at once, whatever the client asked for.
	var timeout time.Duration
	if req.Timeout != nil && !initial {
		timeout = time.Duration(*req.Timeout) * time.Millisecond
		if timeout < 0 {
			timeout = 0
		}
	}

	notify, cancel := s.hub.Subscribe()
	defer cancel()

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		response, changed, written, err := s.buildSlidingSync(ctx, userID, deviceID, conn, req, initial, legacyEndpoint)
		if err != nil {
			return nil, err
		}
		if initial || changed || timeout == 0 {
			if err := s.commitSliding(conn, written); err != nil {
				return nil, err
			}
			return response, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			if err := s.commitSliding(conn, written); err != nil {
				return nil, err
			}
			return response, nil
		case <-ticker.C:
			// A fallback wake-up, in case a notification was dropped.
		case <-notify:
		}
	}
}

// checkSlidingRequest rejects the shapes the endpoint will not act on. The client is told with
// M_INVALID_PARAM, which is the code MSC4186 names for a list or subscription count over the
// limit and for an unknown presence value.
func checkSlidingRequest(req *matrix.SlidingSyncRequest) error {
	if len(req.ConnID) > slidingMaxConnIDLen {
		return matrix.ErrInvalidParam("conn_id is longer than %d characters", slidingMaxConnIDLen)
	}
	if len(req.Lists) > slidingMaxLists {
		return matrix.ErrInvalidParam("a request names %d lists; %d is the most",
			len(req.Lists), slidingMaxLists)
	}
	if len(req.RoomSubscriptions) > slidingMaxSubscriptions {
		return matrix.ErrInvalidParam("a request names %d room subscriptions; %d is the most",
			len(req.RoomSubscriptions), slidingMaxSubscriptions)
	}
	switch req.SetPresence {
	case "", "online", "offline", "unavailable":
	default:
		return matrix.ErrInvalidParam("%q is not a presence this endpoint knows", req.SetPresence)
	}
	for name, list := range req.Lists {
		if len(name) > slidingMaxNameLen {
			return matrix.ErrInvalidParam("the list name %q is too long", name)
		}
		if list.TimelineLimit < 0 {
			return matrix.ErrInvalidParam("the list %q asks for a negative timeline limit", name)
		}
		if err := checkSlidingWindow(list, name); err != nil {
			return err
		}
	}
	for roomID, sub := range req.RoomSubscriptions {
		if sub.TimelineLimit < 0 {
			return matrix.ErrInvalidParam("the subscription to %s asks for a negative timeline limit", roomID)
		}
	}
	return nil
}

// checkSlidingWindow checks the window a list asks for, in whichever spelling it was written.
func checkSlidingWindow(list matrix.SlidingSyncList, name string) error {
	if err := checkSlidingRange(list.Range, name); err != nil {
		return err
	}
	for _, pair := range list.Ranges {
		if err := checkSlidingRange(pair, name); err != nil {
			return err
		}
	}
	return nil
}

// checkSlidingRange checks one window. A range is inclusive at both ends and counted from 0;
// its absence means the whole list, which is a different thing from an empty one.
func checkSlidingRange(range_ []int, name string) error {
	if len(range_) == 0 {
		return nil
	}
	if len(range_) != 2 {
		return matrix.ErrInvalidParam("the range of the list %q is not a pair of numbers", name)
	}
	if range_[0] < 0 || range_[1] < range_[0] {
		return matrix.ErrInvalidParam("the range %v of the list %q names no rooms", range_, name)
	}
	return nil
}

// slidingConn is one connection of one device: its row, and what it has been told about rooms.
type slidingConn struct {
	row   *persist.SlidingSyncConnection
	known map[string]*persist.SlidingSyncRoom
	// initial marks a request that starts the connection over, which is what makes an
	// omitted room field mean "not set" rather than "unchanged".
	initial bool
	// pendingPos is the position the response last built answered with. The connection only
	// moves there when that response is the one the client is given: answering from a later
	// point than the token handed out would make the client's next request look like a
	// replay of an old one.
	pendingPos uint64
	// ack is the position this request carried: what the client says it has processed. It
	// is written back on commit, because it is the position a following request may carry
	// again after cancelling one - see [Service.openSlidingConnection].
	ack uint64
	// stale names the rooms whose row in [slidingConn.known] was folded back by
	// [clampSlidingKnown]: it describes an answer this client has never acknowledged, so
	// whatever is sent for them now is sent as new to the connection.
	stale map[string]bool
}

// openSlidingConnection finds the connection a request speaks for, or begins a new one.
//
// A request that carries no position starts a connection: whatever was recorded under that
// connection id before is dropped, because the client has said it is starting over. A request
// that carries one must carry one this server gave to this user on this device, and it must be
// either the position the connection is at or the one the client last asked about: MSC4186
// says a client may cancel an in-flight request and send another with the same position, and
// that the server has to keep its per-connection state correct while that happens. Answering
// the second with M_UNKNOWN_POS is what drove a web app into a restart per open-room tap.
// Anything older than those two is a client that lost the thread, and the MSC lets a server
// say so.
func (s *Service) openSlidingConnection(ctx context.Context, userID, deviceID, connID, pos string) (*slidingConn, bool, error) {
	if pos == "" {
		row, err := s.db.SlidingSyncRepo.Connection(userID, deviceID, connID)
		if err != nil {
			if !persist.IsNotFound(err) {
				return nil, false, matrix.ErrInternal(err)
			}
			row = &persist.SlidingSyncConnection{UserID: userID, DeviceID: deviceID, ConnID: connID}
		} else if err := s.db.SlidingSyncRepo.ResetRooms(row.ID); err != nil {
			return nil, false, matrix.ErrInternal(err)
		}
		row.LastPos = s.committedStreamPos()
		row.AckPos = row.LastPos
		if err := s.db.SlidingSyncRepo.SaveConnection(row); err != nil {
			return nil, false, matrix.ErrInternal(err)
		}
		if err := s.pruneSlidingConnections(userID, deviceID, row.ID); err != nil {
			return nil, false, err
		}
		return &slidingConn{row: row, known: map[string]*persist.SlidingSyncRoom{}, initial: true, ack: row.LastPos}, true, nil
	}

	tokenConn, tokenPos, err := auth.ParseSlidingSyncPos(pos)
	if err != nil {
		return nil, false, matrix.ErrUnknownPos("the position %q was not issued to this connection", pos)
	}
	if connID != "" && connID != tokenConn {
		return nil, false, matrix.ErrUnknownPos(
			"the position %q belongs to the connection %q, not to %q", pos, tokenConn, connID)
	}
	row, err := s.db.SlidingSyncRepo.Connection(userID, deviceID, tokenConn)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, false, matrix.ErrUnknownPos(
				"this user and device have no connection %q", tokenConn)
		}
		return nil, false, matrix.ErrInternal(err)
	}
	if tokenPos != row.LastPos && tokenPos != row.AckPos {
		return nil, false, matrix.ErrUnknownPos(
			"the connection %q is at position %d and last heard %d, not %d; start it again",
			tokenConn, row.LastPos, row.AckPos, tokenPos)
	}
	rows, err := s.db.SlidingSyncRepo.Rooms(row.ID)
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	known := make(map[string]*persist.SlidingSyncRoom, len(rows))
	for _, entry := range rows {
		known[entry.RoomID] = entry
	}
	// What the rows remember is what this server last *answered*, which is not what the
	// client holds: the answer may have been cancelled on the way, and MSC4186 forbids
	// counting it. So the memory is folded back to the position the client carried.
	ackPos := row.AckPos
	if tokenPos > ackPos {
		ackPos = tokenPos
	}
	return &slidingConn{row: row, known: known, ack: tokenPos, stale: clampSlidingKnown(known, ackPos)}, false, nil
}

// clampSlidingKnown folds a connection's memory of each room back to the highest position
// the client has proven it holds, and names the rooms that had to be folded.
//
// A row records what the server last put in an answer, and an answer is not a delivery.
// "The server cannot assume that a client has received a response until it receives a new
// request with the pos token set to the pos it returned in the response." A long poll is
// answered the moment an event arrives; a phone that backgrounds itself closes the socket a
// breath later, never having read it; and the next request carries the old position again -
// which the connection accepts, and then answers from the position it had advanced to
// itself. The event that arrived in the cancelled answer fell between the two and was never
// sent on that connection again, with nothing in the response saying a window was cut. A
// mobile client stops syncing exactly this way every time it goes to the background, so the
// hole is not a test artefact.
//
// Folding the markers is enough because they are stream positions: anything behind the
// position the client names is data the client may have, and anything in front of it is
// data this server only believes it handed over. [persist.SlidingSyncRoom.BumpStamp] is
// deliberately left alone: it is a timestamp, and folding it would invent activity.
func clampSlidingKnown(known map[string]*persist.SlidingSyncRoom, ackPos uint64) map[string]bool {
	stale := map[string]bool{}
	for roomID, row := range known {
		folded := false
		if row.TimelinePos > ackPos {
			// The count goes with the position: it counted the events in front of it.
			row.TimelinePos = ackPos
			row.TimelineCount = 0
			folded = true
		}
		if row.StatePos > ackPos {
			row.StatePos = ackPos
			folded = true
		}
		if folded {
			stale[roomID] = true
		}
	}
	return stale
}

// pruneSlidingConnections bounds how many connections one device may leave standing, which
// protects the server from a client that opens a connection per retry and never closes one.
func (s *Service) pruneSlidingConnections(userID, deviceID string, keep uint) error {
	rows, err := s.db.SlidingSyncRepo.ConnectionsForDevice(userID, deviceID, keep)
	if err != nil {
		return matrix.ErrInternal(err)
	}
	for len(rows) >= slidingMaxConnections {
		oldest := rows[0]
		rows = rows[1:]
		if err := s.db.SlidingSyncRepo.Forget(oldest.ID); err != nil {
			return matrix.ErrInternal(err)
		}
	}
	return nil
}

// slidingRoomPlan is one room a rule matched, with the config it is reported under and what
// the connection already knows of it.
type slidingRoomPlan struct {
	entry  slidingRoomEntry
	lists  []string
	config slidingConfig
	known  *persist.SlidingSyncRoom
	// stale is set for a room whose remembered progress was folded back by
	// [clampSlidingKnown]: the client has never acknowledged what the row describes, so the
	// room is sent to it as new even though the connection has answered it before.
	stale bool
}

// buildSlidingSync assembles one response. It writes nothing: a request that is going to be
// asked again - because the client cancelled it, or because the long poll has another round -
// must not have already spent the state it is about to report.
func (s *Service) buildSlidingSync(ctx context.Context, userID, deviceID string,
	conn *slidingConn, req *matrix.SlidingSyncRequest, initial, legacyEndpoint bool,
) (*matrix.SlidingSyncResponse, bool, []*persist.SlidingSyncRoom, error) {
	// The response answers from what is stored, not from the counter: see
	// [Service.committedStreamPos] for why a position the allocator handed out is
	// not yet a position a client may be sent.
	toPos := s.committedStreamPos()
	fromPos := conn.row.LastPos
	conn.pendingPos = toPos

	entries, err := s.slidingRooms(ctx, userID, slidingKnownRooms(conn.knownToRows()))
	if err != nil {
		return nil, false, nil, err
	}
	facts, err := s.slidingGatherFacts(ctx, userID, entries, req.Lists)
	if err != nil {
		return nil, false, nil, err
	}
	direct := s.directRoomSet(ctx, userID)

	plans := map[string]*slidingRoomPlan{}
	// Each list is filtered once. The count a list reports is the size of that filtered
	// sequence whatever the range asked for, so the same answer serves both halves.
	matched := make(map[string][]slidingRoomEntry, len(req.Lists))
	for name, list := range req.Lists {
		var rooms []slidingRoomEntry
		for _, entry := range entries {
			if slidingRoomMatches(entry, list.Filters, facts) {
				rooms = append(rooms, entry)
			}
		}
		matched[name] = rooms
		config := configOf(list.TimelineLimit, list.RequiredState, userID)
		from, to := slidingRangeBounds(list.Window(), len(rooms))
		for i := from; i <= to; i++ {
			addSlidingPlan(plans, rooms[i], name, config, conn.known[rooms[i].roomID],
				conn.stale[rooms[i].roomID])
		}
	}
	for roomID, sub := range req.RoomSubscriptions {
		for _, entry := range entries {
			if entry.roomID != roomID {
				continue
			}
			addSlidingPlan(plans, entry, "",
				configOf(sub.TimelineLimit, sub.RequiredState, userID), conn.known[roomID],
				conn.stale[roomID])
			break
		}
		// A subscription to a room the user may not see, or that does not exist, is
		// ignored rather than answered: the MSC is explicit that no information about such
		// a room is returned, and an error would say more than a silence.
	}

	if len(plans) > slidingExpireRooms {
		// The delta would be larger than starting over. The MSC lets a server say so, and
		// saying it means forgetting the connection so that the client's next request,
		// which it must make without a position, begins cleanly.
		if err := s.db.SlidingSyncRepo.Forget(conn.row.ID); err != nil {
			return nil, false, nil, matrix.ErrInternal(err)
		}
		return nil, false, nil, matrix.ErrUnknownPos(
			"this connection would be sent %d rooms at once; start it again", len(plans))
	}

	listResults := make(map[string]matrix.SlidingListResult, len(req.Lists))
	for name := range req.Lists {
		listResults[name] = matrix.SlidingListResult{Count: len(matched[name])}
	}

	response := &matrix.SlidingSyncResponse{
		Pos:   auth.SlidingSyncPos(conn.row.ConnID, toPos),
		Lists: listResults,
		Rooms: map[string]matrix.SlidingRoom{},
	}
	written := make([]*persist.SlidingSyncRoom, 0, len(plans))
	for roomID, plan := range plans {
		if !slidingShouldReport(plan.entry, plan.known, plan.config) {
			continue
		}
		room, row, err := s.slidingRoomResult(ctx, userID, fromPos, toPos, *plan, direct[roomID])
		if err != nil {
			return nil, false, nil, err
		}
		row.ConnKey = conn.row.ID
		response.Rooms[roomID] = room
		written = append(written, row)
	}
	if len(response.Rooms) == 0 {
		response.Rooms = nil
	}

	extensions, moved, err := s.slidingExtensions(ctx, userID, deviceID, conn, req, plans, initial, legacyEndpoint)
	if err != nil {
		return nil, false, nil, err
	}
	if len(extensions) > 0 {
		response.Extensions = extensions
	}

	if err := s.trimSlidingRooms(conn, plans, entries); err != nil {
		return nil, false, nil, err
	}
	return response, len(response.Rooms) > 0 || moved, written, nil
}

// knownToRows returns the connection's stored room rows, which the list rules read to know
// which rooms this client has been shown.
func (c *slidingConn) knownToRows() []*persist.SlidingSyncRoom {
	out := make([]*persist.SlidingSyncRoom, 0, len(c.known))
	for _, row := range c.known {
		out = append(out, row)
	}
	return out
}

// addSlidingPlan records that a room matched a rule, widening its config if it matched
// another one too.
func addSlidingPlan(plans map[string]*slidingRoomPlan, entry slidingRoomEntry, list string,
	config slidingConfig, known *persist.SlidingSyncRoom, stale bool) {
	plan, ok := plans[entry.roomID]
	if !ok {
		belong := []string{}
		if list != "" {
			belong = append(belong, list)
		}
		plans[entry.roomID] = &slidingRoomPlan{
			entry: entry, lists: belong, config: config, known: known, stale: stale,
		}
		return
	}
	plan.stale = plan.stale || stale
	if list != "" {
		plan.lists = append(plan.lists, list)
	}
	plan.config = plan.config.merge(config)
}

// slidingRangeBounds turns a list's range into indexes that cannot run off the end of it.
func slidingRangeBounds(range_ []int, total int) (int, int) {
	if total == 0 {
		return 0, -1
	}
	if len(range_) == 0 {
		return 0, total - 1
	}
	if range_[0] >= total {
		// A window that begins at or past the end of the list names no rooms. Clamping it to the
		// last room instead - which is what min on both ends does - hands a client that paged past a
		// list that has since shrunk one room it never asked for, dressed up as the new page.
		return 0, -1
	}
	return min(range_[0], total-1), min(range_[1], total-1)
}

// trimSlidingRooms forgets what the connection was told about rooms it can no longer be shown,
// which is otherwise a slow accumulation of rows for rooms the user has forgotten.
func (s *Service) trimSlidingRooms(conn *slidingConn, plans map[string]*slidingRoomPlan,
	entries []slidingRoomEntry) error {
	if len(conn.known) == 0 {
		return nil
	}
	keep := make([]string, 0, len(entries)+len(plans))
	for _, entry := range entries {
		keep = append(keep, entry.roomID)
	}
	for roomID := range plans {
		keep = append(keep, roomID)
	}
	if err := s.db.SlidingSyncRepo.TrimRooms(conn.row.ID, keep); err != nil {
		return matrix.ErrInternal(err)
	}
	return nil
}

// commitSliding writes what the response told the client, and moves the connection to the
// position the response answered with.
func (s *Service) commitSliding(conn *slidingConn, written []*persist.SlidingSyncRoom) error {
	conn.row.LastPos = conn.pendingPos
	// The client's own claim only moves when this request is the one being answered: a
	// request that is refused never moves the line the next one is checked against.
	if conn.ack > conn.row.AckPos {
		conn.row.AckPos = conn.ack
	}
	if err := s.db.SlidingSyncRepo.SaveConnection(conn.row); err != nil {
		return matrix.ErrInternal(err)
	}
	for _, row := range written {
		if existing, ok := conn.known[row.RoomID]; ok {
			*existing = *row
			continue
		}
		conn.known[row.RoomID] = row
	}
	if err := s.db.SlidingSyncRepo.SaveRooms(written); err != nil {
		return matrix.ErrInternal(err)
	}
	return nil
}
