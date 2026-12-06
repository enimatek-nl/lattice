package api

// MatrixRTC: what this server says about its SFU, and what it signs for a call.
//
// Three endpoints and one webhook. Two of the endpoints are MSC4143's and MSC4195's discovery
// and token pair, mounted only when an SFU is configured - which is how a server with no calling
// keeps answering `M_UNRECOGNIZED` for them, the way it does for every endpoint it has not
// implemented. The third is the federation twin of the token endpoint, in
// registerFederationRoutes. The webhook is the SFU telling this server that somebody joined,
// which is the moment MSC4195 chooses for re-checking that they may.
//
// Nothing in here touches media. A token is a decision, and this is where the decision is made.

import (
	"net/http"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/service"
)

// handleRTCTransports implements GET /_matrix/client/v1/rtc/transports.
//
//	@Summary	MatrixRTC transports this server supports
//	@Tags		rtc
//	@Produce	json
//	@Success	200	{object}	map[string]any
//	@Router		/_matrix/client/v1/rtc/transports [get]
func (a *App) handleRTCTransports(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, matrix.Object{"transports": a.svc.RTCTransports()})
}

// handleRTCTransportsUnstable implements
// GET /_matrix/client/unstable/org.matrix.msc4143/rtc/transports, the path a client written before
// MSC4143 was given stable names asks - and it reads a different field there, rtc_transports.
//
// Both names are answered from one call to the same source, so the two fields can never disagree.
// An older client that finds its field empty concludes there is no transport, and says so as a
// configuration fault of the *homeserver*; that sentence is what an operator read on 2026-12-06.
func (a *App) handleRTCTransportsUnstable(w http.ResponseWriter, r *http.Request) {
	transports := a.svc.RTCTransports()
	writeJSON(w, http.StatusOK, matrix.Object{
		"transports":     transports,
		"rtc_transports": transports,
	})
}

// handleRTCLiveKitToken implements POST /_matrix/client/v1/rtc/livekit/get_token.
//
// The requester is whoever the access token belongs to, and that is the only identity this
// endpoint believes: the `member_id` in the body names which of the requester's own memberships
// to derive a LiveKit identity for, never who the token is issued to. A test that one user cannot
// get a token for another user's `member_id` is what keeps that sentence true.
//
//	@Summary	Obtain a LiveKit access token for a MatrixRTC session
//	@Tags		rtc
//	@Accept		json
//	@Produce	json
//	@Success	200	{object}	map[string]string
//	@Router		/_matrix/client/v1/rtc/livekit/get_token [post]
func (a *App) handleRTCLiveKitToken(w http.ResponseWriter, r *http.Request) {
	var body liveKitTokenBody
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	token, err := a.svc.LiveKitToken(r.Context(), auth.GetUserID(r), service.LiveKitTokenRequest{
		ServerName: body.ServerName,
		URL:        body.URL,
		RoomID:     body.RoomID,
		SlotID:     body.SlotID,
		MemberID:   body.MemberID,
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, matrix.Object{"jwt": token})
}

// liveKitTokenBody is the request body of both token endpoints. Flat, because that is what
// MSC4195 defines: a `member` object carrying a `device_id` belongs to the legacy standalone
// service's OpenID flow, and a server that accepts that shape while hashing a different one
// answers a request its client did not make.
type liveKitTokenBody struct {
	ServerName string `json:"server_name"`
	URL        string `json:"url"`
	RoomID     string `json:"room_id"`
	SlotID     string `json:"slot_id"`
	MemberID   string `json:"member_id"`
	UserID     string `json:"user_id"`
}

// handleFederationLiveKitToken implements POST /_matrix/federation/v1/rtc/livekit/get_token.
//
//	@Summary	Obtain a LiveKit token on behalf of one of a peer's users
//	@Tags		federation
//	@Accept		json
//	@Produce	json
//	@Success	200	{object}	map[string]string
//	@Router		/_matrix/federation/v1/rtc/livekit/get_token [post]
func (a *App) handleFederationLiveKitToken(w http.ResponseWriter, r *http.Request) {
	var body liveKitTokenBody
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	token, err := a.svc.LiveKitTokenForPeer(r.Context(), federation.Peer(r.Context()), service.LiveKitTokenRequest{
		URL:      body.URL,
		RoomID:   body.RoomID,
		SlotID:   body.SlotID,
		MemberID: body.MemberID,
		UserID:   body.UserID,
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, matrix.Object{"jwt": token})
}

// handleLiveKitWebhook receives the SFU's webhook POSTs.
//
// The path is not a Matrix one, and that is deliberate: this is not a Matrix endpoint, it is
// LiveKit's callback, and putting it under /_matrix would invite the question of which spec
// revision it belongs to. It is authenticated by the JWT the SFU mints from the operator's API
// key - not by a comparison of a shared secret, and not by the client-facing route's rules:
// the SFU holds no Matrix token and never will.
//
// The answer is always an empty object with 200 once the token verified. A webhook delivery is
// not a request whose outcome the SFU can act on, and refusing loudly would only make it retry.
//
//	@Summary	LiveKit webhook (participant joined, room events)
//	@Tags		rtc
//	@Accept		json
//	@Produce	json
//	@Success	200	{object}	map[string]any
//	@Router		/_lattice/livekit/webhook [post]
func (a *App) handleLiveKitWebhook(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.LiveKitWebhookAuthorized(r.Header.Get("Authorization")); err != nil {
		a.logger.Printf("livekit: refusing a webhook the SFU could not sign: %v", err)
		a.writeError(w, r, matrix.ErrUnauthorized("the webhook token does not verify"))
		return
	}
	var event service.LiveKitWebhookEvent
	if err := decodeBody(r, &event); err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.svc.HandleLiveKitWebhook(r.Context(), event); err != nil {
		// The delivery was authenticated and understood; what the handler decided to do about
		// the room is this server's business, and an SFU that saw 502s would only retry a
		// webhook whose outcome cannot change.
		a.logger.Printf("livekit: the %s webhook could not be handled: %v", event.Event, err)
	}
	writeJSON(w, http.StatusOK, matrix.Object{})
}

// registerRTCRoutes mounts the MatrixRTC endpoints. With no SFU configured none of them exists,
// which is what keeps an ordinary deployment answering M_UNRECOGNIZED for them - the same shape
// as media and federation, and for the same reason: a route that is registered but cannot answer
// is a route that lies about the server.
func (a *App) registerRTCRoutes() {
	if !a.svc.LiveKitEnabled() {
		return
	}
	// Both are rate limited like the other expensive writes: a token costs a signature and, the
	// first time a call starts, a call to the SFU.
	a.limited("GET /_matrix/client/v1/rtc/transports", limitWrite, a.handleRTCTransports)
	a.limited("POST /_matrix/client/v1/rtc/livekit/get_token", limitWrite, a.handleRTCLiveKitToken)
	// The path twins, for clients written before the stable names existed. They are *twins*: one
	// handler each, no second dialect, no second set of rules - which is what makes them cheap
	// enough to keep and small enough to delete. docs/LEGACY.md row L7 carries them.
	a.limited("GET /_matrix/client/unstable/org.matrix.msc4143/rtc/transports", limitWrite, a.handleRTCTransportsUnstable)
	a.limited("POST /_matrix/client/unstable/org.matrix.msc4195/rtc/livekit/get_token", limitWrite, a.handleRTCLiveKitToken)
	a.limited("POST /_matrix/client/unstable/io.element.msc4195/rtc/livekit/get_token", limitWrite, a.handleRTCLiveKitToken)
	a.handle("POST /_lattice/livekit/webhook", a.handleLiveKitWebhook)
}

// registerLiveKitFederationRoute mounts the peer-facing twin. It is called from
// registerFederationRoutes, so it inherits that block's condition: federation off means the
// path does not exist.
func (a *App) registerLiveKitFederationRoute() {
	if !a.svc.LiveKitEnabled() {
		return
	}
	a.federated("POST /_matrix/federation/v1/rtc/livekit/get_token", a.handleFederationLiveKitToken)
}
