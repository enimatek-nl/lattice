package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/service"
)

// MaxEventContentBytes is the largest content block this server accepts on a
// write. The server-server API puts the whole event, content and all, at 65536
// bytes, so content that does not fit inside that budget could never be handed
// to a peer: refusing it at the client boundary is what stops a room filling
// with events that can only be read at home.
const MaxEventContentBytes = 64 * 1024

// stateOnlyTypes lists event types that must be sent through the state
// endpoints instead of /send.
var stateOnlyTypes = map[string]bool{
	matrix.TypeCreate:         true,
	matrix.TypeMember:         true,
	matrix.TypePowerLevels:    true,
	matrix.TypeJoinRules:      true,
	matrix.TypeHistoryVis:     true,
	matrix.TypeGuestAccess:    true,
	matrix.TypeCanonicalAlias: true,
	matrix.TypeName:           true,
	matrix.TypeTopic:          true,
	matrix.TypeAvatar:         true,
}

// handleSendEvent implements PUT /_matrix/client/v3/rooms/{roomId}/send/{eventType}/{txnId}.
//
//	@Summary	Send a message event
//	@Tags		events
//	@Accept		json
//	@Produce	json
//	@Param		roomId		path	string	true	"Room ID"
//	@Param		eventType	path	string	true	"Event type"
//	@Param		txnId		path	string	true	"Client transaction ID"
//	@Success	200			{object}	map[string]string
//	@Router		/_matrix/client/v3/rooms/{roomId}/send/{eventType}/{txnId} [put]
func (a *App) handleSendEvent(w http.ResponseWriter, r *http.Request) {
	eventType := r.PathValue("eventType")
	if stateOnlyTypes[eventType] {
		a.writeError(w, r, matrix.ErrUnrecognized("state events of type %s must be sent to the state endpoint", eventType))
		return
	}
	content, err := readRawBody(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// MSC4354's stickiness rides on the send endpoint as a query parameter, and is refused
	// rather than ignored when it is not a strictly positive integer: an event "sticky for zero
	// milliseconds" is an ordinary event with a claim on it, and a client that believes the
	// claim will wait for a delivery that never comes.
	// stickyErr keeps its own name, and that is not style: the function above hands back a
	// *matrix.Error, and letting it overwrite the `err` of this handler would leave a nil
	// *matrix.Error inside an `error` interface - which is not nil to the check below, and every
	// ordinary message send would be answered by unwrapping nothing.
	stickyDuration, stickyErr := stickyDurationParam(r)
	if stickyErr != nil {
		a.writeError(w, r, stickyErr)
		return
	}
	// MSC4140: a delay on the request means the event is not meant for now. The answer is a
	// handle rather than an event id, because there is no event yet - and a client that got an
	// event id here would look for a message in the timeline that has not been written.
	delay, delayErr := delayedEventDelayParam(r)
	if delayErr != nil {
		a.writeError(w, r, delayErr)
		return
	}
	if delay > 0 {
		a.scheduleInsteadOfSending(w, r, eventType, r.PathValue("txnId"), nil, content, delay, stickyDuration)
		return
	}
	event, err := a.svc.SendRoomEvent(r.Context(), r.PathValue("roomId"), auth.GetUserID(r), auth.GetDeviceID(r), eventType, content, r.PathValue("txnId"), stickyDuration)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"event_id": event.EventID})
}

// scheduleInsteadOfSending is the shared tail of the send and state endpoints when a delay was
// asked for: the event becomes a promise with a handle, and the room does not see it until its
// time comes.
func (a *App) scheduleInsteadOfSending(w http.ResponseWriter, r *http.Request, eventType, txnID string,
	stateKey *string, content matrix.RawMessage, delayMS, stickyMS int64) {
	delayID, err := a.svc.ScheduleDelayedEvent(r.Context(), auth.GetUserID(r), auth.GetDeviceID(r),
		r.PathValue("roomId"), eventType, txnID, stateKey, content, delayMS, stickyMS)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"delay_id": delayID})
}

// stickyDurationParam reads MSC4354's `sticky_duration_ms` off the query string. Absent means
// an ordinary event; present means strictly positive, which is what the MSC requires and what
// makes a 0 or a negative number an error rather than a silent no-op.
//
// Both spellings are read, and that is a measured decision rather than the usual hedging. The
// MSC's own *Unstable Prefix* section names the parameter `org.matrix.msc4354.sticky_duration_ms`
// while the proposal is unstable, and MSC4354 is not in a spec release - so a client written today
// sends the unstable name, and honouring only the stable one meant the member event of a caller was
// persisted as an ordinary event. What that costs is not cosmetic: MSC4195 has the homeserver throw
// out any SFU participant no live sticky member event speaks for, so a call on a Lattice homeserver
// ends the moment it starts. Reading a second name for the same integer cannot harm anything; not
// reading it makes calling not work.
func stickyDurationParam(r *http.Request) (int64, *matrix.Error) {
	raw := queryValue(r, "sticky_duration_ms", "")
	if raw == "" {
		raw = queryValue(r, "org.matrix.msc4354.sticky_duration_ms", "")
	}
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, matrix.ErrInvalidParam("sticky_duration_ms must be a strictly positive integer, in milliseconds")
	}
	return value, nil
}

// handleSetRoomState implements PUT /_matrix/client/v3/rooms/{roomId}/state/{eventType}/{stateKey}.
//
//	@Summary	Set a room state event
//	@Tags		events
//	@Accept		json
//	@Produce	json
//	@Success	200	{object}	map[string]string
//	@Router		/_matrix/client/v3/rooms/{roomId}/state/{eventType}/{stateKey} [put]
func (a *App) handleSetRoomState(w http.ResponseWriter, r *http.Request) {
	content, err := readRawBody(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// The same promise on the state endpoint: a call's membership is exactly the kind of state a
	// client schedules with a timer, and it arrives here rather than at the dedicated endpoint.
	delay, delayErr := delayedEventDelayParam(r)
	if delayErr != nil {
		a.writeError(w, r, delayErr)
		return
	}
	if delay > 0 {
		stateKey := r.PathValue("stateKey")
		// The state endpoint carries its transaction id on the query string, unlike /send.
		a.scheduleInsteadOfSending(w, r, r.PathValue("eventType"), queryValue(r, "txnId", ""),
			&stateKey, content, delay, 0)
		return
	}
	txnID := queryValue(r, "txnId", "")
	event, err := a.svc.SetRoomState(r.Context(), r.PathValue("roomId"), auth.GetUserID(r), auth.GetDeviceID(r),
		r.PathValue("eventType"), r.PathValue("stateKey"), content, txnID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"event_id": event.EventID})
}

// handleRoomState implements GET /_matrix/client/v3/rooms/{roomId}/state.
//
//	@Summary	Read the current room state
//	@Tags		events
//	@Produce	json
//	@Param		roomId	path	string	true	"Room ID"
//	@Success	200		{array}	matrix.Event
//	@Router		/_matrix/client/v3/rooms/{roomId}/state [get]
func (a *App) handleRoomState(w http.ResponseWriter, r *http.Request) {
	var types []string
	if filter := r.URL.Query().Get("type"); filter != "" {
		types = splitList(filter)
	}
	events, err := a.svc.RoomState(r.Context(), r.PathValue("roomId"), auth.GetUserID(r), types)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// The body is the array of events, not an object holding it. That is what the
	// endpoint has always returned, and a client that iterates the response cannot
	// be asked to know that this particular one wrapped it.
	writeJSON(w, http.StatusOK, events)
}

// handleRoomStateKey implements GET /_matrix/client/v3/rooms/{roomId}/state/{eventType}
// and GET /_matrix/client/v3/rooms/{roomId}/state/{eventType}/{stateKey}.
func (a *App) handleRoomStateKey(w http.ResponseWriter, r *http.Request) {
	stateKey := r.PathValue("stateKey")
	// ?format=event asks for the whole event instead of its content: the sender,
	// the room and the type are the point of the request, which is how a client
	// checks who joined it when. Returning the content alone answers a different
	// question.
	if r.URL.Query().Get("format") == "event" {
		event, err := a.svc.StateEventFor(r.Context(), r.PathValue("roomId"), r.PathValue("eventType"),
			stateKey, auth.GetUserID(r))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, event)
		return
	}
	raw, err := a.svc.StateContent(r.Context(), r.PathValue("roomId"), r.PathValue("eventType"), stateKey, auth.GetUserID(r))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, json.RawMessage(raw))
}

// handleGetEvent implements GET /_matrix/client/v3/rooms/{roomId}/event/{eventId}.
func (a *App) handleGetEvent(w http.ResponseWriter, r *http.Request) {
	event, err := a.svc.RoomEvent(r.Context(), r.PathValue("roomId"), r.PathValue("eventId"), auth.GetUserID(r), auth.GetDeviceID(r))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, event)
}

// handleEventByID implements GET /_matrix/client/v3/event/{eventId} and its `/v1` twin: the event an
// id names, with no room in the question. The room comes from the event, and the reader still has to
// be able to read that room, so an event behind a closed door answers 404 like one that is absent.
func (a *App) handleEventByID(w http.ResponseWriter, r *http.Request) {
	event, err := a.svc.Event(r.Context(), r.PathValue("eventId"), auth.GetUserID(r), auth.GetDeviceID(r))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, event)
}

// handleMessages implements GET /_matrix/client/v3/rooms/{roomId}/messages.
//
//	@Summary	Paginate room history
//	@Tags		events
//	@Produce	json
//	@Param		roomId	path	string	true	"Room ID"
//	@Param		from	query	string	true	"Stream token to paginate from"
//	@Success	200		{object}	service.HistoryResult
//	@Router		/_matrix/client/v3/rooms/{roomId}/messages [get]
func (a *App) handleMessages(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit", 10)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	result, err := a.svc.History(r.Context(), service.HistoryParams{
		RoomID:    r.PathValue("roomId"),
		UserID:    auth.GetUserID(r),
		DeviceID:  auth.GetDeviceID(r),
		From:      queryValue(r, "from", ""),
		Dir:       queryValue(r, "dir", "b"),
		Limit:     limit,
		Filter:    queryValue(r, "filter", ""),
		NotBefore: queryValue(r, "not_before", ""),
		To:        queryValue(r, "to", ""),
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleEventContext implements GET /_matrix/client/v3/rooms/{roomId}/context/{eventId}.
func (a *App) handleEventContext(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit", 10)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	result, err := a.svc.EventContext(r.Context(), r.PathValue("roomId"), r.PathValue("eventId"), auth.GetUserID(r), limit)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleRelations implements GET /_matrix/client/v3/rooms/{roomId}/relations/{eventId}
// and its /{relType}/{eventType} variants. The filters are taken from the path
// when present and from the query otherwise.
func (a *App) handleRelations(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit", 10)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	relType := r.PathValue("relType")
	if filter := queryValue(r, "rel_type", ""); filter != "" {
		relType = filter
	}
	eventType := r.PathValue("eventType")
	if filter := queryValue(r, "event_type", ""); filter != "" {
		eventType = filter
	}
	events, nextBatch, err := a.svc.Relations(r.Context(), r.PathValue("roomId"), r.PathValue("eventId"),
		relType, eventType, auth.GetUserID(r), limit,
		queryValue(r, "from", ""), queryValue(r, "to", ""), queryValue(r, "dir", ""))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	body := map[string]any{"chunk": events}
	if nextBatch != "" {
		body["next_batch"] = nextBatch
	}
	writeJSON(w, http.StatusOK, body)
}

// handleThreads implements GET /_matrix/client/v1/rooms/{roomId}/threads.
func (a *App) handleThreads(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit", 10)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	threads, nextBatch, err := a.svc.Threads(r.Context(), service.ThreadParams{
		RoomID:       r.PathValue("roomId"),
		UserID:       auth.GetUserID(r),
		Include:      queryValue(r, "include", "all"),
		Relationship: queryValue(r, "relationship", "all"),
		From:         queryValue(r, "from", ""),
		To:           queryValue(r, "to", ""),
		Dir:          queryValue(r, "dir", ""),
		Limit:        limit,
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	body := map[string]any{"chunk": threads}
	if nextBatch != "" {
		body["next_batch"] = nextBatch
	}
	writeJSON(w, http.StatusOK, body)
}

// handleTimestampToEvent implements GET /_matrix/client/v1/rooms/{roomId}/timestamp_to_event.
//
// "ts" is any integer: the spec names no lower bound, so the epoch (0) and the
// moments before it are answers to be searched for, not bad input. Only a value
// that is not a number is refused here.
func (a *App) handleTimestampToEvent(w http.ResponseWriter, r *http.Request) {
	ts, err := strconv.ParseInt(queryValue(r, "ts", ""), 10, 64)
	if err != nil {
		a.writeError(w, r, matrix.ErrInvalidParam("query parameter \"ts\" must be a unix timestamp in milliseconds"))
		return
	}
	dir := queryValue(r, "dir", "f")
	event, err := a.svc.EventByTimestamp(r.Context(), r.PathValue("roomId"), auth.GetUserID(r), ts, dir)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"origin_server_ts": event.OriginServerTS, "event_id": event.ID})
}

// handleRedact implements PUT /_matrix/client/v3/rooms/{roomId}/redact/{eventId}/{txnId}
// and POST /_matrix/client/v3/rooms/{roomId}/redact/{eventId}.
//
//	@Summary	Redact an event
//	@Tags		events
//	@Accept		json
//	@Produce	json
//	@Success	200	{object}	map[string]string
//	@Router		/_matrix/client/v3/rooms/{roomId}/redact/{eventId}/{txnId} [put]
func (a *App) handleRedact(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
		TxnID  string `json:"txn_id"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	txnID := r.PathValue("txnId")
	if txnID == "" {
		txnID = body.TxnID
	}
	event, err := a.svc.RedactEvent(r.Context(), r.PathValue("roomId"), auth.GetUserID(r),
		r.PathValue("eventId"), body.Reason, txnID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"event_id": event.EventID})
}

// handleReportEvent implements POST /_matrix/client/v3/rooms/{roomId}/report/{eventId}.
func (a *App) handleReportEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
		Score  *int   `json:"score"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.svc.ReportEvent(r.Context(), r.PathValue("roomId"), r.PathValue("eventId"),
		auth.GetUserID(r), body.Reason, body.Score); err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleReportRoom implements POST /_matrix/client/v3/rooms/{roomId}/report.
func (a *App) handleReportRoom(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.svc.ReportRoom(r.Context(), r.PathValue("roomId"), auth.GetUserID(r), body.Reason); err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleReportUser implements POST /_matrix/client/v3/users/{userId}/report.
func (a *App) handleReportUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.svc.ReportUser(r.Context(), r.PathValue("userId"), auth.GetUserID(r), body.Reason); err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleTyping implements PUT /_matrix/client/v3/rooms/{roomId}/typing/{userId}.
func (a *App) handleTyping(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Typing    bool  `json:"typing"`
		TimeoutMS int64 `json:"timeout"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	roomID := r.PathValue("roomId")
	userID := auth.GetUserID(r)
	if r.PathValue("userId") != userID {
		a.writeError(w, r, matrix.ErrForbidden("only the owner of a typing state may change it"))
		return
	}
	if err := a.svc.RequireJoined(r.Context(), roomID, userID); err != nil {
		a.writeError(w, r, err)
		return
	}
	timeout := time.Duration(body.TimeoutMS) * time.Millisecond
	if err := a.svc.SetTyping(r.Context(), roomID, userID, body.Typing, timeout); err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// readRawBody reads a JSON body verbatim so unknown fields survive.
func readRawBody(r *http.Request) (matrix.RawMessage, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		return nil, matrix.ErrNotJSON("could not read the request body")
	}
	if len(body) == 0 {
		return nil, matrix.ErrNotJSON("a content object is required")
	}
	if !utf8.Valid(body) {
		return nil, matrix.ErrNotJSON("request body was not valid JSON: it is not valid UTF-8")
	}
	if !json.Valid(body) {
		return nil, matrix.ErrNotJSON("request body was not valid JSON")
	}
	// An event content is an object. A body that parses as a string, a number or
	// an array is well formed JSON but the wrong shape, and storing it would keep
	// a client from telling its own bug from a server error - and from ever
	// getting the M_BAD_JSON that says which.
	var shape any
	if err := json.Unmarshal(body, &shape); err != nil {
		return nil, matrix.ErrNotJSON("request body was not valid JSON")
	}
	if _, ok := shape.(map[string]any); !ok {
		return nil, matrix.ErrBadJSON(fmt.Errorf("a JSON object is required, got %s", jsonKind(shape)))
	}
	if len(body) > MaxEventContentBytes {
		return nil, matrix.ErrTooLarge(MaxEventContentBytes)
	}
	return matrix.RawMessage(body), nil
}

// jsonKind names the JSON type of a decoded value for an error message.
func jsonKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case float64:
		return "a number"
	case string:
		return "a string"
	case []any:
		return "an array"
	}
	return "an unknown type"
}
