package api

// MSC4140: scheduling an event now so it is sent later.
//
// The routes are the unstable ones the clients in this field use, because that is what they send:
// `/_matrix/client/unstable/org.matrix.msc4140/...`. A client schedules the event, gets a `syd_`
// handle back, and keeps the promise alive by restarting that handle while it is still connected -
// which is how MatrixRTC keeps a call's membership honest when a phone stops talking without
// saying so.
//
// Two shapes ask for the same thing and both are served, because both are in use: the dedicated
// endpoint, where the delay is in the body, and the ordinary send and state endpoints with
// `org.matrix.msc4140.delay` on the query string. The answer differs the same way - a scheduled
// event answers with a `delay_id` and no `event_id`, because there is no event yet.

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/matrix"
)

// msc4140Prefix is the path every one of these routes hangs under.
const msc4140Prefix = "/_matrix/client/unstable/org.matrix.msc4140"

// registerDelayedEventRoutes mounts the delayed event API.
func (a *App) registerDelayedEventRoutes() {
	a.limited("PUT "+msc4140Prefix+"/rooms/{roomId}/delayed_event/{eventType}/{txnId}", limitWrite,
		a.handleScheduleDelayedEvent)
	a.authenticated("GET "+msc4140Prefix+"/delayed_events", a.handleListDelayedEvents)
	a.authenticated("GET "+msc4140Prefix+"/delayed_events/{delayId}", a.handleGetDelayedEvent)
	a.authenticated("POST "+msc4140Prefix+"/delayed_events/{delayId}", a.handleUpdateDelayedEvent)
	a.authenticated("POST "+msc4140Prefix+"/delayed_events/{delayId}/cancel", a.handleCancelDelayedEvent)
	a.authenticated("POST "+msc4140Prefix+"/delayed_events/{delayId}/restart", a.handleRestartDelayedEvent)
	a.authenticated("POST "+msc4140Prefix+"/delayed_events/{delayId}/send", a.handleSendDelayedEvent)
}

// delayedEventDelayParam reads MSC4140's delay off the query string. Absent means "send now",
// which is every request that was written before this feature existed; present means strictly
// positive, so a 0 or a negative number is a client's mistake answered as one rather than a
// silently immediate event.
func delayedEventDelayParam(r *http.Request) (int64, *matrix.Error) {
	raw := queryValue(r, "org.matrix.msc4140.delay", "")
	if raw == "" {
		// The stable name, for a client written against the spec revision that carries it.
		raw = queryValue(r, "delay", "")
	}
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, matrix.ErrInvalidParam("delay must be an integer greater than zero, in milliseconds")
	}
	return value, nil
}

// handleScheduleDelayedEvent implements
// PUT /_matrix/client/unstable/org.matrix.msc4140/rooms/{roomId}/delayed_event/{eventType}/{txnId}.
//
//	@Summary	Schedule an event to be sent later
//	@Tags		events
//	@Accept		json
//	@Produce	json
//	@Param		roomId		path	string	true	"Room ID"
//	@Param		eventType	path	string	true	"Event type"
//	@Param		txnId		path	string	true	"Client transaction ID"
//	@Success	200			{object}	map[string]string
//	@Router		/_matrix/client/unstable/org.matrix.msc4140/rooms/{roomId}/delayed_event/{eventType}/{txnId} [put]
func (a *App) handleScheduleDelayedEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DelayMS      int64         `json:"delay_ms"`
		Content      matrix.Object `json:"content"`
		StateKey     *string       `json:"state_key"`
		StickyMS     *int64        `json:"org.matrix.msc4354.sticky_duration_ms"`
		StableSticky *int64        `json:"sticky_duration_ms"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	sticky := int64(0)
	switch {
	case body.StickyMS != nil:
		sticky = *body.StickyMS
	case body.StableSticky != nil:
		sticky = *body.StableSticky
	}
	if sticky < 0 {
		a.writeError(w, r, matrix.ErrInvalidParam("sticky_duration_ms cannot be negative"))
		return
	}
	if body.Content == nil {
		a.writeError(w, r, matrix.ErrInvalidParam("a delayed event needs content to send"))
		return
	}
	content, err := json.Marshal(body.Content)
	if err != nil {
		a.writeError(w, r, matrix.ErrInvalidParam("the content of a delayed event could not be read: %v", err))
		return
	}
	delayID, err := a.svc.ScheduleDelayedEvent(r.Context(), auth.GetUserID(r), auth.GetDeviceID(r),
		r.PathValue("roomId"), r.PathValue("eventType"), r.PathValue("txnId"),
		body.StateKey, content, body.DelayMS, sticky)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"delay_id": delayID})
}

// handleListDelayedEvents implements
// GET /_matrix/client/unstable/org.matrix.msc4140/delayed_events.
//
//	@Summary	List this device's scheduled events
//	@Tags		events
//	@Produce	json
//	@Router		/_matrix/client/unstable/org.matrix.msc4140/delayed_events [get]
func (a *App) handleListDelayedEvents(w http.ResponseWriter, r *http.Request) {
	events, err := a.svc.ReadDelayedEvents(r.Context(), auth.GetUserID(r), auth.GetDeviceID(r))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, matrix.Object{"delayed_events": events})
}

// handleGetDelayedEvent implements
// GET /_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId}.
//
//	@Summary	Read one scheduled event
//	@Tags		events
//	@Produce	json
//	@Router		/_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId} [get]
func (a *App) handleGetDelayedEvent(w http.ResponseWriter, r *http.Request) {
	event, err := a.svc.ReadDelayedEvent(r.Context(), auth.GetUserID(r), auth.GetDeviceID(r), r.PathValue("delayId"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, event)
}

// handleUpdateDelayedEvent implements
// POST /_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId},
// where the action to take is in the body.
//
//	@Summary	Cancel, restart or send one scheduled event
//	@Tags		events
//	@Accept		json
//	@Produce	json
//	@Router		/_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId} [post]
func (a *App) handleUpdateDelayedEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	switch body.Action {
	case "cancel", "restart", "send":
	default:
		a.writeError(w, r, matrix.ErrInvalidParam(
			"action has to be one of cancel, restart, send; got %q", body.Action))
		return
	}
	a.applyDelayedEventAction(w, r, body.Action)
}

// handleCancelDelayedEvent implements
// POST /_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId}/cancel.
//
//	@Summary	Cancel one scheduled event
//	@Tags		events
//	@Produce	json
//	@Router		/_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId}/cancel [post]
func (a *App) handleCancelDelayedEvent(w http.ResponseWriter, r *http.Request) {
	a.applyDelayedEventAction(w, r, "cancel")
}

// handleRestartDelayedEvent implements
// POST /_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId}/restart.
//
//	@Summary	Restart the timer of one scheduled event
//	@Tags		events
//	@Produce	json
//	@Router		/_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId}/restart [post]
func (a *App) handleRestartDelayedEvent(w http.ResponseWriter, r *http.Request) {
	a.applyDelayedEventAction(w, r, "restart")
}

// handleSendDelayedEvent implements
// POST /_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId}/send.
//
//	@Summary	Send one scheduled event now
//	@Tags		events
//	@Produce	json
//	@Router		/_matrix/client/unstable/org.matrix.msc4140/delayed_events/{delayId}/send [post]
func (a *App) handleSendDelayedEvent(w http.ResponseWriter, r *http.Request) {
	a.applyDelayedEventAction(w, r, "send")
}

// applyDelayedEventAction is the one question every management route asks, whether the action came
// from the body or from the path.
func (a *App) applyDelayedEventAction(w http.ResponseWriter, r *http.Request, action string) {
	userID, deviceID, delayID := auth.GetUserID(r), auth.GetDeviceID(r), r.PathValue("delayId")
	var err error
	switch action {
	case "cancel":
		err = a.svc.CancelDelayedEvent(r.Context(), userID, deviceID, delayID)
	case "restart":
		err = a.svc.RestartDelayedEvent(r.Context(), userID, deviceID, delayID)
	case "send":
		_, err = a.svc.SendDelayedEventNow(r.Context(), userID, deviceID, delayID)
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// The answer is empty on purpose: the client holds the handle it asked about, and what it
	// wants to know is whether this server took the instruction.
	writeJSON(w, http.StatusOK, matrix.Object{})
}
