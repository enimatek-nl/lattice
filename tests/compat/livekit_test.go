package compat

// The calling stack, tested: what a server announces, what it signs, what it refuses, and what
// it does to the SFU when somebody's presence in a room ends.
//
// The SFU itself is a stand-in here, and deliberately: what is under test is the decisions
// Lattice makes - who gets a key to a call, which room that key opens, when a participant gets
// thrown out - not LiveKit's behaviour. The stand-in records every call made to it, because
// "the homeserver created the room before handing out a token for it" is a property of the
// sequence, and a sequence is only visible in a log.
//
// MSC4143, MSC4195 and MSC4354 are the specifications this file works through.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
)

// liveKitTestKey and liveKitTestSecret are the pair the stand-in SFU and the server agree on.
// They are test values, and the test that decodes a token uses them to verify the signature,
// which is the only way to know the server signed with the secret rather than something else.
const (
	liveKitTestKey    = "APItestkey"
	liveKitTestSecret = "0123456789abcdef0123456789abcdef"
	liveKitTestURL    = "wss://livekit.example.org"
)

// fakeSFU stands in for a LiveKit instance and remembers what it was asked to do.
type fakeSFU struct {
	mu       sync.Mutex
	server   *httptest.Server
	created  []string
	removed  []string
	requests int
	// failCreate makes CreateRoom refuse, which is how a test says "the SFU is down".
	failCreate bool
	// apiGrants records the `video` grant of the token each call arrived with, which is the only
	// way to see what Lattice signed for itself: a live SFU refuses to create a room on a token
	// carrying `roomAdmin` alone, so a grant that quietly narrows turns into 401s in production.
	apiGrants []map[string]any
	// participants is who the SFU says is connected, for the reconcile pass.
	participants []string
	// absentIdentities are refused with the answer a live LiveKit gives for somebody who is not
	// there: HTTP 404 and {"code":"not_found"}.
	absentIdentities []string
}

func newFakeSFU(t *testing.T) *fakeSFU {
	t.Helper()
	fake := &fakeSFU{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.requests++
		fail := fake.failCreate
		fake.mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthenticated","msg":"no token"}`))
			return
		}
		if grant := liveKitGrantOf(r.Header.Get("Authorization")); grant != nil {
			fake.mu.Lock()
			fake.apiGrants = append(fake.apiGrants, grant)
			fake.mu.Unlock()
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/CreateRoom"):
			name, _ := body["name"].(string)
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal","msg":"the SFU is having a day"}`))
				return
			}
			fake.mu.Lock()
			fake.created = append(fake.created, name)
			fake.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "sid": "RM_test"})
		case strings.HasSuffix(r.URL.Path, "/RemoveParticipant"):
			identity, _ := body["identity"].(string)
			fake.mu.Lock()
			fake.removed = append(fake.removed, identity)
			absent := false
			for _, known := range fake.absentIdentities {
				if known == identity {
					absent = true
				}
			}
			fake.mu.Unlock()
			if absent {
				// Measured against a live LiveKit, which says `not_found` rather than the
				// `participant_not_found` a guess would have written.
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"not_found","msg":"participant does not exist"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case strings.HasSuffix(r.URL.Path, "/ListParticipants"):
			fake.mu.Lock()
			participants := append([]string(nil), fake.participants...)
			fake.mu.Unlock()
			entries := make([]any, 0, len(participants))
			for _, identity := range participants {
				entries = append(entries, map[string]any{"identity": identity})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"participants": entries})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","msg":"no such method"}`))
		}
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

// liveKitGrantOf reads the `video` claim out of a bearer token without checking its signature -
// the stand-in SFU is not a verifier, and what a test wants is the set of grants.
func liveKitGrantOf(authorization string) map[string]any {
	token := strings.TrimPrefix(strings.TrimSpace(authorization), "Bearer ")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims struct {
		Video map[string]any `json:"video"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil
	}
	return claims.Video
}

func (f *fakeSFU) snapshot() (created, removed []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.created...), append([]string(nil), f.removed...)
}

// liveKitServer starts a homeserver wired to the stand-in SFU. The URL announced to clients is
// the one typed here, while the server itself calls the stand-in - which is exactly the split a
// deployment behind a reverse proxy has, and it is why the announced URL is never inferred.
func liveKitServer(t *testing.T) (*Server, *fakeSFU) {
	t.Helper()
	sfu := newFakeSFU(t)
	server := NewServerWith(t, api.Config{AllowGuests: true}, service.WithLiveKit(&service.LiveKitConfig{
		URL:      liveKitTestURL,
		Key:      liveKitTestKey,
		Secret:   liveKitTestSecret,
		APIURL:   sfu.server.URL,
		TokenTTL: time.Hour,
	}))
	return server, sfu
}

// startCallRoom creates a room whose `m.call` slot the creator can join, and returns it with the
// member id the client would have generated for this join.
func startCallRoom(t *testing.T, server *Server, session *Session, memberID string) string {
	t.Helper()
	roomID := server.CreateRoom(session, map[string]any{})
	body := map[string]any{
		"slot_id": "m.call#room",
		"member":  map[string]any{"id": memberID, "membership": "join"},
	}
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/send/m.rtc.member/rtcjoin?sticky_duration_ms=600000",
		session.As(), body, http.StatusOK)
	return roomID
}

// liveKitClockServer is liveKitServer with a clock the test moves, which is what lets a test cross
// the reconcile pass's day without living through it.
func liveKitClockServer(t *testing.T, c *clock) (*Server, *fakeSFU) {
	t.Helper()
	sfu := newFakeSFU(t)
	server := NewServerWith(t, api.Config{AllowGuests: true},
		service.WithLiveKit(&service.LiveKitConfig{
			URL:      liveKitTestURL,
			Key:      liveKitTestKey,
			Secret:   liveKitTestSecret,
			APIURL:   sfu.server.URL,
			TokenTTL: time.Hour,
		}),
		service.WithClock(c.current))
	return server, sfu
}

// TestACallInARoomTheSweepAlreadyForgottenStillGetsAToken is the field failure of 2026-12-13, read
// back out of the operator's server: every POST /rtc/livekit/get_token of every call for four days
// answered 500 "duplicated key not allowed", and the client showed that as a call that never
// connects. The cause is the daily sweep and a soft delete. The reconcile pass forgets LiveKit rooms
// nobody has asked about in a day, and the ledger row is *soft*-deleted, so it disappears from every
// read while its unique name stays in the index. The LiveKit room name is a hash of (room id, slot
// id), so the next call in that Matrix room asks for exactly that name again - First finds nothing,
// Create meets the ghost, and the call is over before it started. The trap is the standing one of
// docs/TODO.md OP-6: a soft-deleted row is a unique index nobody can see.
//
// The sweep is what breaks a live room's row; the name is disposable bookkeeping (the SFU closes an
// empty room on its own, and a row earns its keep only while a token might be alive), so the answer
// is a ledger that forgets *completely* - and a Touch that heals a ghost a previous release left
// behind, because the live database holds those rows right now.
func TestACallInARoomTheSweepAlreadyForgottenStillGetsAToken(t *testing.T) {
	c := &clock{now: time.Now()}
	server, _ := liveKitClockServer(t, c)
	session := server.Register("ghostroom", "hunter22")
	roomID := startCallRoom(t, server, session, "memberGhost")

	first := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberGhost",
	}, http.StatusOK)
	if first.String("jwt") == "" {
		t.Fatal("the first token arrived without a jwt")
	}

	// A day of silence: the pass forgets the room, as it should - nothing can still be seated on
	// a token that lived at most an hour.
	c.advance(25 * time.Hour)
	if _, _, err := server.svc.ReconcileLiveKitRooms(context.Background()); err != nil {
		t.Fatalf("the reconcile pass failed: %v", err)
	}

	// And the next call in the same Matrix room asks for the same LiveKit room name, because the
	// name is derived, not chosen. This is the request that died for four days.
	second := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberGhost",
	}, http.StatusOK)
	if second.String("jwt") == "" {
		t.Error("the token after the sweep arrived without a jwt")
	}
}

// TestASeatRewrittenAfterTheSweepIsStillJudged is the same trap on the seat ledger, and the reason
// Touch heals rather than only deletes hard from now on: seats are forgotten with their room (since
// this test, the pass actually does it - the ledger's comment promised "bounded to the calls in
// progress" while nothing called ForgetSeat at all), and a seat whose row was forgotten and rewritten
// has to be judged *ours* again. A ghost there does not fail a request - the seat write only logs -
// it does worse: the reconcile pass consults the visible rows to tell "their claim ended, take the
// seat" from "I never signed for this one, leave it alone", and an invisible row makes a seat of ours
// read as a stranger's. The field shape of that is a participant whose call ended and whose media
// stays on the SFU until their token dies, because the pass that protects the room declined to act.
//
// The assertion is the pass's own verdict: after the sweep and a fresh token, a participant sitting
// with an expired claim is removed by us, not left alone.
func TestASeatRewrittenAfterTheSweepIsStillJudged(t *testing.T) {
	c := &clock{now: time.Now()}
	server, sfu := liveKitClockServer(t, c)
	session := server.Register("ghostseat", "hunter22")
	roomID := startCallRoom(t, server, session, "memberSeat")

	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberSeat",
	}, http.StatusOK)
	ours, err := service.LiveKitParticipantIdentity(session.UserID, "memberSeat")
	if err != nil {
		t.Fatalf("deriving the participant identity: %v", err)
	}

	// A day later the sweep has forgotten the room and its seats; the join claim expired an hour
	// into that day. A caller who is still sitting is a caller whose call ended.
	c.advance(25 * time.Hour)
	if _, _, err := server.svc.ReconcileLiveKitRooms(context.Background()); err != nil {
		t.Fatalf("the reconcile pass failed: %v", err)
	}

	// They ask for a fresh token and sit again on the strength of it - the seat row is written
	// again, and must be visible again, whatever a previous sweep left under the same key.
	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberSeat",
	}, http.StatusOK)
	sfu.mu.Lock()
	sfu.participants = []string{ours}
	sfu.mu.Unlock()

	removed, _, err := server.svc.ReconcileLiveKitRooms(context.Background())
	if err != nil {
		t.Fatalf("the reconcile pass failed: %v", err)
	}
	_, removals := sfu.snapshot()
	found := false
	for _, identity := range removals {
		if identity == ours {
			found = true
		}
	}
	if !found {
		t.Errorf("the pass removed %v and counted %d; this server signed for %s an instant ago and their only claim expired - the seat is ours to take, and an unforgotten ghost made it read as a stranger's", removals, removed, ours)
	}
}

// TestRTCTransportsAreAnnouncedOnlyWithAnSFU pins both halves of the announcement: an SFU is
// listed with the type and URL the specification names, and a server without one does not even
// have the route.
func TestRTCTransportsAreAnnouncedOnlyWithAnSFU(t *testing.T) {
	server, _ := liveKitServer(t)
	session := server.Register("announcer", "hunter22")

	// Two entries, and that is still one SFU. The amendment to this test on 2026-12-06 is the point:
	// it used to pin "one SFU, one announcement", and the second announcement is the older type
	// spelling - a client built before MSC4195's rename asks for "livekit", found only m.livekit
	// here, and reported a configuration fault of this server. The assertion was wrong about the
	// world rather than the world being wrong about the SFU, so it now pins two spellings of one URL
	// and no third, which is the thing actually being promised.
	response := server.MustDo(http.MethodGet, "/_matrix/client/v1/rtc/transports", session.As(), nil, http.StatusOK)
	announced := announcedTransports(t, response.Body["transports"], "/v1/rtc/transports")
	if announced[0]["type"] != "m.livekit" {
		t.Errorf("the first announced type is %v; MSC4195 names m.livekit and a client takes the first",
			announced[0]["type"])
	}
	if announced[0]["url"] != liveKitTestURL || announced[1]["url"] != liveKitTestURL {
		t.Errorf("the announced URLs are %v and %v, the operator typed %s: what clients are told is what the tokens were minted for",
			announced[0]["url"], announced[1]["url"], liveKitTestURL)
	}

	// A deployment without an SFU keeps answering M_UNRECOGNIZED, like every endpoint it has
	// not implemented: the route does not exist.
	plain := NewServer(t)
	bare := plain.Register("quiet", "hunter22")
	absent := plain.MustDo(http.MethodGet, "/_matrix/client/v1/rtc/transports", bare.As(), nil, http.StatusNotFound)
	if absent.ErrCode() != "M_UNRECOGNIZED" {
		t.Errorf("a server with no SFU answers %s; it should say it has no such endpoint", absent.ErrCode())
	}
}

// TestVersionsSayCallingIsStable checks the flags MSC4143 and MSC4195 prescribe for a server that
// serves the stable paths before a spec revision carries them - and that they are absent when
// there is no SFU, because advertising an endpoint that does not exist is a call that fails for
// a reason nobody can read.
func TestVersionsSayCallingIsStable(t *testing.T) {
	server, _ := liveKitServer(t)
	withSFU := server.MustDo(http.MethodGet, "/_matrix/client/versions", "", nil, http.StatusOK)
	features := versionsFeatures(withSFU)
	for _, flag := range []string{"org.matrix.msc4143.stable", "org.matrix.msc4195.stable"} {
		if features[flag] != true {
			t.Errorf("%s is not advertised while an SFU is configured: %v", flag, features)
		}
	}

	plain := NewServer(t)
	without := versionsFeatures(plain.MustDo(http.MethodGet, "/_matrix/client/versions", "", nil, http.StatusOK))
	for _, flag := range []string{"org.matrix.msc4143.stable", "org.matrix.msc4195.stable"} {
		if without[flag] {
			t.Errorf("%s is advertised by a server with no SFU", flag)
		}
	}
}

func versionsFeatures(response Response) map[string]bool {
	out := map[string]bool{}
	features, _ := response.Body["unstable_features"].(map[string]any)
	for name, value := range features {
		out[name], _ = value.(bool)
	}
	return out
}

// TestLiveKitTokenGrants reads the token back and checks it field by field.
//
// This is the test that keeps the grants honest, and each of them has a reason MSC4195 states:
// `roomCreate` is false because that grant also allows deleting any room; `hidden` is false
// because a hidden participant could subscribe to everybody without being seen;
// `canUpdateOwnMetadata` is false because nothing uses it; `canSubscribe` is true so that one
// token per SFU covers publishing and listening. `nbf` is now rather than a minute ago because
// LiveKit uses it for revocation, and a token valid before it was issued cannot be revoked that
// way.
func TestLiveKitTokenGrants(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("caller", "hunter22")
	roomID := startCallRoom(t, server, session, "memberAlice")

	response := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url":       liveKitTestURL,
		"room_id":   roomID,
		"slot_id":   "m.call#room",
		"member_id": "memberAlice",
	}, http.StatusOK)
	claims := decodeLiveKitToken(t, response.String("jwt"))

	wantRoom, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name: %v", err)
	}
	wantIdentity, err := service.LiveKitParticipantIdentity(session.UserID, "memberAlice")
	if err != nil {
		t.Fatalf("deriving the participant identity: %v", err)
	}
	if claims.Issuer != liveKitTestKey {
		t.Errorf("`iss` is %q, the SFU knows this token only as signed by key %q", claims.Issuer, liveKitTestKey)
	}
	if claims.Subject != wantIdentity {
		t.Errorf("`sub` is %q, the derived participant identity is %q", claims.Subject, wantIdentity)
	}
	video := claims.Video
	if video.Room != wantRoom {
		t.Errorf("`video.room` is %q, derived room name is %q", video.Room, wantRoom)
	}
	if video.RoomCreate {
		t.Error("`video.roomCreate` is true: that grant also deletes any room, which is a denial of service against every call on the SFU")
	}
	if !video.RoomJoin {
		t.Error("`video.roomJoin` is false, so the token admits nobody")
	}
	if !video.CanPublish || !video.CanSubscribe {
		t.Errorf("canPublish=%t canSubscribe=%t: a caller must be able to speak and to hear", video.CanPublish, video.CanSubscribe)
	}
	// canPublishData is the grant MSC4195 does not write and LiveKit E2EE needs. The field is
	// absent from the specification's own example payload, so a server that follows MSC4195
	// literally leaves it at LiveKit's zero value: false. LiveKit's frame-key handshake for
	// end-to-end-encrypted calls runs over a reliable data channel, and a participant that may not
	// publish data cannot take part in it - it receives the packets and cannot decrypt them, which
	// the client words as "waiting for media". Measured 2026-12-06: a call in which every published
	// track carried encryption "GCM", the participant on a Lattice token saw no video from a peer
	// while that peer saw its own video just fine, and the same room worked between two clients
	// holding tokens from the standalone JWT service, which grants this.
	if !video.CanPublishData {
		t.Error("`video.canPublishData` is false: LiveKit's E2EE key handshake needs a data channel")
	}
	if video.CanUpdateOwnMetadata {
		t.Error("`video.canUpdateOwnMetadata` is true; MSC4195 says SHOULD be false and no MatrixRTC application uses it")
	}
	if video.Hidden {
		t.Error("`video.hidden` is true, which lets a participant lurk and subscribe unseen")
	}
	if video.RoomAdmin {
		t.Error("`video.roomAdmin` is true: that is the right to call the SFU's own API, and it never belongs to a client")
	}
	if claims.ExpiresAt == nil || !claims.ExpiresAt.After(claims.IssuedAt.Time) {
		t.Errorf("the token does not expire after it was issued: issued=%v expires=%v", claims.IssuedAt, claims.ExpiresAt)
	}
	if claims.NotBefore == nil || claims.NotBefore.Time.After(time.Now().Add(time.Minute)) {
		t.Errorf("`nbf` must be now: LiveKit's revocation mechanism keys off it. Got %v", claims.NotBefore)
	}

	// MSC4195 requires the room to exist before the token is handed out, and the stand-in
	// records the order because nothing else in the response says so.
	created, _ := sfu.snapshot()
	if len(created) != 1 || created[0] != wantRoom {
		t.Fatalf("the SFU was asked to create %v; the token's room %s has to exist before a client is pointed at it", created, wantRoom)
	}
}

// TestLiveKitTokenRefusals walks the rejections MSC4195 states, and no others. In particular a
// token is issued before any member event exists - the MSC's own sequence has the client connect
// to the SFU and only then publish the event that records the connection - so an open slot is not
// asked for here.
func TestLiveKitTokenRefusals(t *testing.T) {
	server, _ := liveKitServer(t)
	insider := server.Register("insider", "hunter22")
	outsider := server.Register("outsider", "hunter22")
	roomID := server.CreateRoom(insider, map[string]any{})

	cases := []struct {
		name   string
		token  string
		body   map[string]any
		status int
		code   string
	}{
		{
			name:   "a member of the room is served",
			token:  insider.As(),
			body:   map[string]any{"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "m1"},
			status: http.StatusOK,
		},
		{
			name:   "somebody outside the room is refused",
			token:  outsider.As(),
			body:   map[string]any{"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "m1"},
			status: http.StatusForbidden,
			code:   "M_FORBIDDEN",
		},
		{
			name:   "an SFU that is not ours is refused",
			token:  insider.As(),
			body:   map[string]any{"url": "wss://livekit.somebody-else.org", "room_id": roomID, "slot_id": "m.call#room", "member_id": "m1"},
			status: http.StatusBadRequest,
			code:   "M_INVALID_PARAM",
		},
		{
			name:   "the same SFU spelled as an https origin is the same SFU",
			token:  insider.As(),
			body:   map[string]any{"url": "https://livekit.example.org/", "room_id": roomID, "slot_id": "m.call#room", "member_id": "m1"},
			status: http.StatusOK,
		},
		{
			name:   "a missing member_id is named",
			token:  insider.As(),
			body:   map[string]any{"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room"},
			status: http.StatusBadRequest,
			code:   "M_MISSING_PARAM",
		},
		{
			name:   "a missing slot_id is named",
			token:  insider.As(),
			body:   map[string]any{"url": liveKitTestURL, "room_id": roomID, "member_id": "m1"},
			status: http.StatusBadRequest,
			code:   "M_MISSING_PARAM",
		},
		{
			name:   "a room this server does not hold is refused",
			token:  insider.As(),
			body:   map[string]any{"url": liveKitTestURL, "room_id": "!nowhere:elsewhere.org", "slot_id": "m.call#room", "member_id": "m1"},
			status: http.StatusForbidden,
			code:   "M_FORBIDDEN",
		},
		{
			name:   "a token for another server's SFU cannot be signed here",
			token:  insider.As(),
			body:   map[string]any{"server_name": "elsewhere.org", "url": "wss://livekit.elsewhere.org", "room_id": roomID, "slot_id": "m.call#room", "member_id": "m1"},
			status: http.StatusBadGateway,
			code:   "M_UNKNOWN",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := server.Do(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", tc.token, tc.body)
			if response.Status != tc.status {
				t.Fatalf("got %d (%s), want %d: %s", response.Status, response.ErrCode(), tc.status, string(response.Raw))
			}
			if tc.code != "" && response.ErrCode() != tc.code {
				t.Errorf("error code %s, want %s", response.ErrCode(), tc.code)
			}
			if tc.status == http.StatusOK && response.String("jwt") == "" {
				t.Error("a 200 with no token in it")
			}
		})
	}
}

// TestLiveKitIdentityFollowsTheRequester is the test that keeps a forgery out: the `member_id`
// names which of the requester's own memberships to derive an identity for, and never who the
// token is issued to. Alice holding Bob's member id gets Alice's identity, hashed with her own
// user id - so the most she can do is impersonate herself.
func TestLiveKitIdentityFollowsTheRequester(t *testing.T) {
	server, _ := liveKitServer(t)
	alice := server.Register("alice", "hunter22")
	bob := server.Register("bob", "hunter22")
	roomID := server.CreateRoom(alice, map[string]any{})
	// Bob is in the room too, and has published a member event under this member id.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/invite", alice.As(),
		map[string]any{"user_id": bob.UserID}, http.StatusOK)
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.As(), map[string]any{}, http.StatusOK)
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/send/m.rtc.member/bobjoin?sticky_duration_ms=600000",
		bob.As(), map[string]any{
			"slot_id": "m.call#room",
			"member":  map[string]any{"id": "stolenMember", "membership": "join"},
		}, http.StatusOK)

	response := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", alice.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "stolenMember",
	}, http.StatusOK)
	claims := decodeLiveKitToken(t, response.String("jwt"))

	bobIdentity, err := service.LiveKitParticipantIdentity(bob.UserID, "stolenMember")
	if err != nil {
		t.Fatalf("deriving bob's identity: %v", err)
	}
	if claims.Subject == bobIdentity {
		t.Fatalf("alice was issued bob's LiveKit identity %q: the sender half of the derivation must be whoever authenticated", bobIdentity)
	}
	aliceIdentity, err := service.LiveKitParticipantIdentity(alice.UserID, "stolenMember")
	if err != nil {
		t.Fatalf("deriving alice's identity: %v", err)
	}
	if claims.Subject != aliceIdentity {
		t.Errorf("the token carries %q, alice's own derivation of the same member id is %q", claims.Subject, aliceIdentity)
	}
}

// TestLiveKitWebhookNeedsTheSFUsToken checks the webhook's authentication, which is not a Matrix
// token at all: the SFU mints a JWT from the operator's API key, and anything else is somebody
// guessing at a URL.
func TestLiveKitWebhookNeedsTheSFUsToken(t *testing.T) {
	server, sfu := liveKitServer(t)
	const path = "/_lattice/livekit/webhook"

	if response := server.Do(http.MethodPost, path, "", map[string]any{"event": "participant_joined"}); response.Status != http.StatusUnauthorized {
		t.Errorf("an unauthenticated webhook is answered %d; it must be refused", response.Status)
	}
	forged := server.Do(http.MethodPost, path, "", map[string]any{"event": "participant_joined"})
	if forged.Body["errcode"] == nil {
		t.Error("the refusal carries no error code")
	}
	// A token signed with the wrong secret is the same refusal, and it must not be treated as
	// a caller who merely forgot the header: the point of verifying is to say no.
	wrong := signLiveKitTokenForTest(t, liveKitTestKey, "another secret entirely")
	if response := server.DoRaw(http.MethodPost, path, wrong, contentTypeJSON, liveKitWebhookBody(map[string]any{"event": "participant_joined"})); response.Status != http.StatusUnauthorized {
		t.Errorf("a webhook signed with the wrong secret is answered %d", response.Status)
	}

	// A genuine one is accepted, and a participant this server never authorised is removed from
	// the LiveKit room - which is MSC4195's answer to a token that cannot be revoked.
	right := signLiveKitTokenForTest(t, liveKitTestKey, liveKitTestSecret)
	accepted := server.DoRaw(http.MethodPost, path, right, contentTypeJSON, liveKitWebhookBody(map[string]any{
		"event":       "participant_joined",
		"room":        map[string]any{"name": "aRoomNobodyCreated"},
		"participant": map[string]any{"identity": "somebody"},
	}))
	if accepted.Status != http.StatusOK {
		t.Fatalf("a signed webhook is answered %d: %s", accepted.Status, string(accepted.Raw))
	}
	// A room this server did not create is left alone; it is not ours to police.
	_, removed := sfu.snapshot()
	if len(removed) != 0 {
		t.Errorf("the SFU was asked to remove %v from a room this server never made", removed)
	}
}

// TestLiveKitWebhookRemovesAnExpiredParticipant is the case the webhook exists for: a person
// whose Matrix presence in the call has ended, still connected because their token is.
func TestLiveKitWebhookRemovesAnExpiredParticipant(t *testing.T) {
	server, sfu := liveKitServer(t)
	caller := server.Register("caller", "hunter22")
	memberID := "memberExpiring"
	roomID := startCallRoom(t, server, caller, memberID)

	identity, err := service.LiveKitParticipantIdentity(caller.UserID, memberID)
	if err != nil {
		t.Fatalf("deriving the identity: %v", err)
	}
	liveRoom, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the room name: %v", err)
	}
	token := signLiveKitTokenForTest(t, liveKitTestKey, liveKitTestSecret)

	// While the member event is sticky, the participant stays.
	if response := server.DoRaw(http.MethodPost, "/_lattice/livekit/webhook", token, contentTypeJSON, liveKitWebhookBody(map[string]any{
		"event":       "participant_joined",
		"room":        map[string]any{"name": liveRoom},
		"participant": map[string]any{"identity": identity},
	})); response.Status != http.StatusOK {
		t.Fatalf("the webhook was answered %d: %s", response.Status, string(response.Raw))
	}
	if _, removed := sfu.snapshot(); len(removed) != 0 {
		t.Fatalf("a live, sticky member was removed from the SFU: %v", removed)
	}

	// Leaving ends it, and MSC4195 asks the homeserver to remove the identity as well.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/leave", caller.As(), map[string]any{}, http.StatusOK)
	for attempt := 0; attempt < 40; attempt++ {
		_, removed := sfu.snapshot()
		if len(removed) > 0 {
			if removed[0] != identity {
				t.Fatalf("the SFU was asked to remove %v, expected %q", removed, identity)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, removed := sfu.snapshot()
	t.Fatalf("leaving the room did not reach the SFU (removed %v): a person who left a call can still be in it", removed)
}

// TestStickyEventSurvivesATinyTimeline is MSC4354's promise in one case: an event the timeline
// window cannot show still arrives, with the time it has left on it.
func TestStickyEventSurvivesATinyTimeline(t *testing.T) {
	server := NewServer(t)
	session := server.Register("sticky", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{})

	// Ten ordinary messages push the sticky one out of a window of one.
	for i := 0; i < 10; i++ {
		server.Send(session, roomID, txnID("fill"), "ordinary message")
	}
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/send/m.rtc.member/sticky1?sticky_duration_ms=600000",
		session.As(), map[string]any{
			"slot_id": "m.call#room",
			"member":  map[string]any{"id": "memberA", "membership": "join"},
		}, http.StatusOK)
	for i := 0; i < 10; i++ {
		server.Send(session, roomID, txnID("after"), "message after the sticky one")
	}

	// A sync from the beginning with the smallest possible timeline: the sticky event is not in
	// the timeline, so the specification requires it here.
	fromStart := server.MustSync(session, "?timeout=0&since=0")
	room, ok := fromStart.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room %s is not in the sync at all", roomID)
	}
	if room.Sticky == nil || len(room.Sticky.Events) == 0 {
		t.Fatalf("no sticky section, and the timeline holds %d event(s): MSC4354's promise is that this event is reliably delivered",
			len(room.Timeline.Events))
	}
	found := false
	for _, event := range room.Sticky.Events {
		if event.Type != "m.rtc.member" {
			continue
		}
		found = true
		remaining, ok := event.Unsigned["sticky_duration_remaining_ms"]
		if !ok {
			t.Fatalf("the sticky event carries no remaining duration: %v", event.Unsigned)
		}
		value, _ := remaining.(float64)
		if value <= 0 {
			t.Errorf("the remaining duration is %v; a sticky event must carry a positive one", remaining)
		}
		if event.Sticky == nil {
			t.Error("the event does not carry its own top-level sticky object, which is what makes it one")
		}
	}
	if !found {
		t.Errorf("the sticky member event is missing from the section: %d event(s) listed", len(room.Sticky.Events))
	}

	// The same event is not delivered twice: a later sync that shows it in the timeline leaves it
	// out of the sticky section.
	repeat := server.MustSync(session, "?timeout=0&since=0&limit=100")
	if repeatRoom := repeat.Rooms.Join[roomID]; repeatRoom.Sticky != nil {
		for _, event := range repeatRoom.Sticky.Events {
			for _, timeline := range repeatRoom.Timeline.Events {
				if event.ID != "" && event.ID == timeline.ID {
					t.Errorf("event %s is in both the timeline and the sticky section", event.ID)
				}
			}
		}
	}
}

// TestStickyDurationIsRefusedOrClamped checks the two ends of MSC4354's arithmetic: a duration
// that is not a strictly positive integer is refused rather than ignored, and one over the hour
// is clamped - the remaining time a client is told agrees with when the server will stop treating
// the event as sticky.
func TestStickyDurationIsRefusedOrClamped(t *testing.T) {
	server := NewServer(t)
	session := server.Register("clamp", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{})
	path := "/_matrix/client/v3/rooms/" + roomID + "/send/m.rtc.member/"

	for _, bad := range []string{"0", "-5", "abc", "1.5"} {
		response := server.Do(http.MethodPut, path+txnID("bad")+"?sticky_duration_ms="+bad, session.As(),
			map[string]any{"slot_id": "m.call#room", "member": map[string]any{"id": "x", "membership": "join"}})
		if response.Status != http.StatusBadRequest {
			t.Errorf("sticky_duration_ms=%q answered %d; a duration that is not strictly positive is a client's mistake", bad, response.Status)
		}
	}

	// A day's stickiness, asked for: the hour is the ceiling, and the number the client is given
	// has to agree with that, or a client will hold a membership open that the server has closed.
	server.MustDo(http.MethodPut, path+txnID("long")+"?sticky_duration_ms=86400000", session.As(),
		map[string]any{"slot_id": "m.call#room", "member": map[string]any{"id": "y", "membership": "join"}}, http.StatusOK)
	// A timeline of one shows the newest event, which is a later message: the sticky event is
	// only *required* in the sticky section when the timeline does not carry it, and pushing it
	// out is what makes this a test of the clamp rather than of the dedupe.
	for i := 0; i < 3; i++ {
		server.Send(session, roomID, txnID("later"), "after the sticky event")
	}
	synced := server.MustSync(session, "?timeout=0&since=0&limit=1")
	room := synced.Rooms.Join[roomID]
	if room.Sticky == nil {
		t.Fatal("the clamped event is missing from the sticky section")
	}
	hour := int64(time.Hour / time.Millisecond)
	for _, event := range room.Sticky.Events {
		remaining, _ := event.Unsigned["sticky_duration_remaining_ms"].(float64)
		if remaining > float64(hour) {
			t.Errorf("the server says this event has %v ms left, and MSC4354's ceiling is %d ms", remaining, hour)
		}
		if remaining <= 0 {
			t.Errorf("a sticky event was delivered with %v ms left", remaining)
		}
	}
}

// TestCallSlotIsBornWithTheRoom is MSC4196's default: a room made for a few people can hold a
// call without anybody having to be powerful later, and a public room does not get one.
func TestCallSlotIsBornWithTheRoom(t *testing.T) {
	server := NewServer(t)
	session := server.Register("host", "hunter22")

	cases := []struct {
		name    string
		body    map[string]any
		want    bool
		wantEnc bool
	}{
		{name: "private_chat", body: map[string]any{"preset": "private_chat"}, want: true},
		{name: "trusted_private_chat", body: map[string]any{"preset": "trusted_private_chat"}, want: true},
		{name: "no preset", body: map[string]any{}, want: true},
		{name: "public_chat", body: map[string]any{"preset": "public_chat"}, want: false},
		{
			name: "encrypted private_chat",
			body: map[string]any{
				"preset": "private_chat",
				"initial_state": []map[string]any{
					{"type": "m.room.encryption", "state_key": "", "content": map[string]any{"algorithm": "m.megolm.v1.aes-sha2"}},
				},
			},
			want: true, wantEnc: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			roomID := server.CreateRoom(session, tc.body)
			state := server.MustDo(http.MethodGet, "/_matrix/client/v3/rooms/"+roomID+"/state", session.As(), nil, http.StatusOK)
			var slot map[string]any
			for _, entry := range state.Array {
				event, _ := entry.(map[string]any)
				if event["type"] == "m.rtc.slot" && event["state_key"] == "m.call#room" {
					slot, _ = event["content"].(map[string]any)
				}
			}
			if !tc.want {
				if slot != nil {
					t.Errorf("a %s room was born with an open call slot: %v", tc.name, slot)
				}
				return
			}
			if slot == nil {
				t.Fatalf("a %s room holds no m.rtc.slot for m.call#room: MSC4196 says the room is created with it, so that a plain member can start a call", tc.name)
			}
			if slot["status"] != "open" {
				t.Errorf("the slot's status is %v, not open", slot["status"])
			}
			application, _ := slot["application"].(map[string]any)
			if application["type"] != "m.call" {
				t.Errorf("the slot's application is %v, expected m.call", application)
			}
			encryption, _ := slot["encryption"].(map[string]any)
			if tc.wantEnc {
				if encryption["type"] != "m.per_member" {
					t.Errorf("an encrypted room's slot must name an encryption type, got %v", slot["encryption"])
				}
			} else if _, present := slot["encryption"]; present {
				t.Errorf("an unencrypted room's slot must carry no encryption block: %v", slot["encryption"])
			}
		})
	}
}

// --- helpers ---

// liveKitTokenClaims is the payload of a LiveKit access token, read back for assertions.
type liveKitTokenClaims struct {
	Issuer    string          `json:"iss"`
	Subject   string          `json:"sub"`
	IssuedAt  *jwtNumericDate `json:"iat"`
	ExpiresAt *jwtNumericDate `json:"exp"`
	NotBefore *jwtNumericDate `json:"nbf"`
	Video     struct {
		Room                 string `json:"room"`
		RoomCreate           bool   `json:"roomCreate"`
		RoomJoin             bool   `json:"roomJoin"`
		CanPublish           bool   `json:"canPublish"`
		CanSubscribe         bool   `json:"canSubscribe"`
		CanPublishData       bool   `json:"canPublishData"`
		CanUpdateOwnMetadata bool   `json:"canUpdateOwnMetadata"`
		Hidden               bool   `json:"hidden"`
		RoomAdmin            bool   `json:"roomAdmin"`
	} `json:"video"`
}

type jwtNumericDate struct{ time.Time }

func (d *jwtNumericDate) UnmarshalJSON(raw []byte) error {
	var seconds float64
	if err := json.Unmarshal(raw, &seconds); err != nil {
		return err
	}
	d.Time = time.Unix(int64(seconds), 0)
	return nil
}

// decodeLiveKitToken checks the signature with the configured secret and returns the payload.
// Verifying rather than just base64-decoding matters: an unsigned token would pass a test that
// only reads the claims, and the SFU would be the one to reject it - in production.
func decodeLiveKitToken(t *testing.T, token string) liveKitTokenClaims {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("a LiveKit token is three dot separated parts, got %d", len(parts))
	}
	if !validLiveKitSignature(t, token, liveKitTestSecret) {
		t.Fatal("the token is not signed with the configured LiveKit secret")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decoding the token payload: %v", err)
	}
	var claims liveKitTokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("the token payload is not the payload of a LiveKit grant: %v", err)
	}
	return claims
}

// signLiveKitTokenForTest mints a token the way the SFU would, so the webhook's verification can
// be exercised from both sides.
func signLiveKitTokenForTest(t *testing.T, key, secret string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	now := time.Now()
	payloadMap := map[string]any{
		"iss": key,
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	payload, err := json.Marshal(payloadMap)
	if err != nil {
		t.Fatalf("encoding the webhook token: %v", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := header + "." + encoded
	return signingInput + "." + liveKitSign(signingInput, secret)
}

func validLiveKitSignature(t *testing.T, token, secret string) bool {
	t.Helper()
	parts := strings.Split(token, ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decoding the token signature: %v", err)
	}
	want, err := base64.RawURLEncoding.DecodeString(liveKitSign(parts[0]+"."+parts[1], secret))
	if err != nil {
		t.Fatalf("decoding the signature computed here: %v", err)
	}
	return hmac.Equal(signature, want)
}

// liveKitSign is HS256 over the signing input, which is what a LiveKit access token is.
func liveKitSign(signingInput, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(signingInput))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// contentTypeJSON is the content type the webhook POSTs carry.
const contentTypeJSON = "application/json"

// liveKitWebhookBody encodes a webhook envelope, so a test can write the event as a literal.
func liveKitWebhookBody(event map[string]any) []byte {
	encoded, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	return encoded
}

// txnCounter hands out transaction ids, because two sends under one id are the same request and
// the second is answered from the transaction log.
var txnCounter atomic.Int64

func txnID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, txnCounter.Add(1))
}

// rtcMemberBody is the content of one MSC4143 member event, as a client writes it: the slot it
// belongs to and a member object carrying the id the token request will name.
func rtcMemberBody(memberID, membership string) map[string]any {
	return map[string]any{
		"slot_id": "m.call#room",
		"member":  map[string]any{"id": memberID, "membership": membership},
	}
}

// TestLiveKitAPITokenCarriesBothGrants pins the shape of the token Lattice signs *for the SFU*,
// which is a different token from the one a client gets and is invisible from the client side.
//
// The grant set is not a style choice: measured against a running LiveKit, a token with
// `roomAdmin` alone is refused the right to create a room, and a token with `roomCreate` alone is
// refused the right to list or remove participants in it. A grant that narrowed by a refactor would
// show up as 401s from the SFU and a call that never starts - in production, with no local test
// failing.
func TestLiveKitAPITokenCarriesBothGrants(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("signer", "hunter22")
	roomID := startCallRoom(t, server, session, "memberGrant")

	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberGrant",
	}, http.StatusOK)

	sfu.mu.Lock()
	grants := append([]map[string]any(nil), sfu.apiGrants...)
	sfu.mu.Unlock()
	if len(grants) == 0 {
		t.Fatal("the SFU was called without a token it could read the grants of")
	}
	for _, grant := range grants {
		if grant["roomAdmin"] != true {
			t.Errorf("an API token without roomAdmin cannot list or remove participants: %v", grant)
		}
		if grant["roomCreate"] != true {
			t.Errorf("an API token without roomCreate cannot create the room MSC4195 requires to exist: %v", grant)
		}
		if _, naming := grant["room"]; !naming {
			t.Errorf("an API token that names no room could act on any of them: %v", grant)
		}
	}

	// And the client's token must NOT carry either: `roomCreate` doubles as the right to delete
	// any room, which is a denial of service against every call on the SFU.
	client := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberGrant",
	}, http.StatusOK)
	if claims := decodeLiveKitToken(t, client.String("jwt")); claims.Video.RoomCreate || claims.Video.RoomAdmin {
		t.Errorf("the client was handed a token that can create or administer rooms: %+v", claims.Video)
	}
}

// TestReconcileClearsASeatItSignedAndLeavesAStrangerAlone is the last line of defence, and the one
// that has to work when the webhook did not: somebody sitting on the SFU with a token that is still
// valid and a Matrix membership that is not.
//
// It has two halves because a live deployment taught the second one on 2026-12-06. The first version
// of this pass removed every identity the room's state did not name, which sounds right until a
// second issuer hands out tokens for the same LiveKit room - the standalone LiveKit JWT service
// beside a Synapse does exactly that - and the identity it minted cannot be derived from any claim
// in the room by anybody. Removing such a seat does not end their call, it ends their media: the
// report from the field was a session where video ran for a minute and then went black on both
// sides, with this server's log holding the kick. A seat this server did not sign for belongs to
// whoever signed it.
func TestReconcileClearsASeatItSignedAndLeavesAStrangerAlone(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("reconcile", "hunter22")
	roomID := startCallRoom(t, server, session, "memberReconcile")

	// A token issued into the room is what puts it on the reconcile pass's work list, and the seat
	// it records is what makes this participant ours to judge.
	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberReconcile",
	}, http.StatusOK)
	ours, err := service.LiveKitParticipantIdentity(session.UserID, "memberReconcile")
	if err != nil {
		t.Fatalf("deriving the participant identity: %v", err)
	}

	liveRoom, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name: %v", err)
	}
	if created, _ := sfu.snapshot(); len(created) != 1 || created[0] != liveRoom {
		t.Fatalf("the reconcile pass can only know about %q if issuing a token named it; the SFU was told about %v", liveRoom, created)
	}

	// The SFU holds both kinds of seat at once: ours, still claimed, and a participant this server
	// never signed for, in the room this server made.
	sfu.mu.Lock()
	sfu.participants = []string{ours, "aStrangerOnTheSFU"}
	sfu.mu.Unlock()

	removed, forgotten, err := server.svc.ReconcileLiveKitRooms(context.Background())
	if err != nil {
		t.Fatalf("the reconcile pass failed: %v", err)
	}
	_, removedIdentities := sfu.snapshot()
	if len(removedIdentities) != 0 {
		t.Fatalf("the SFU was asked to remove %v; a seat this server signed for and a seat it never signed for are both entitled to stay", removedIdentities)
	}
	if removed != 0 {
		t.Errorf("the pass counted %d removed; nothing here had ended", removed)
	}
	if forgotten != 0 {
		t.Errorf("the pass forgot %d room(s) that were still in use", forgotten)
	}

	// And a LiveKit that answers "that participant does not exist" is a success, not an error. The
	// pass runs every minute: treating an already-clean room as a failure fills a log, and treating
	// it as "nothing removed" hides that the thing we wanted is true.
	//
	// This assertion is here because a live SFU caught the first version of it. The code matched on
	// the substring `"code":"not_found"`, which is what the body holds - but the error the caller
	// sees has already been rendered into a sentence by the function that reads that body, so the
	// match never fired, the live webhook logged a failure for a participant who was simply gone,
	// and every test still passed because the stand-in SFU's answer went through the same
	// rendering.
	// The call itself is over: the slot says closed, which ends every claim on it - the call's
	// end is a fact of the room, so it is asked of a foreign seat too.
	server.MustDo(http.MethodPut, "/_matrix/client/v3/rooms/"+roomID+"/state/m.rtc.slot/m.call%23room",
		session.As(), map[string]any{
			"application": map[string]any{"type": "m.call"},
			"status":      "closed",
		}, http.StatusOK)
	sfu.mu.Lock()
	sfu.absentIdentities = []string{"aStrangerOnTheSFU"}
	sfu.participants = []string{"aStrangerOnTheSFU"}
	sfu.mu.Unlock()
	removed, forgotten, err = server.svc.ReconcileLiveKitRooms(context.Background())
	if err != nil {
		t.Fatalf("a not_found answer to a removal was treated as a failure: %v", err)
	}
	if removed != 1 || forgotten != 0 {
		t.Errorf("the pass counted %d removed and %d forgotten; the participant was gone and that is the outcome wanted", removed, forgotten)
	}
}

// TestReconcileClearsASeatWhoseClaimHasEnded is the protective half of the same pass: a seat this
// server signed for, with a token that still has minutes to live and a Matrix claim that does not.
//
// It was written skipped on 2026-12-06, when the pass honoured the join beneath a newer leave, and
// it is green since the same day's newest-first read. What the skip comment asked for - retiring
// the claim a replacement ends, at the moment the replacement is appended - turned out to be the
// wrong remedy, and un-skipping it says so with a measurement on each side:
//
//   - MSC4354 as merged (2026-10-20) is blunt: "There is no mechanism for sticky events to expire
//     earlier than their timeout value." Replacement by `(sender, type)` is future work that needs
//     a first-class sticky key; the addendum's own remedy is that the client sends the leave as a
//     sticky event, which is what both SDKs do.
//   - Synapse measures the same way: its `sticky_events` table (PR #19365) is only ever pruned of
//     *expired* rows by a background cleanup; appending a new sticky event deletes nothing. And its
//     `/state` endpoint parses no sticky parameter at all - stickiness rides on `/send` and the
//     delayed-event body only.
//
// So the row's expiry is left exactly as the MSC computes it, and what retires the seat is the
// read: the newest claim for this slot and member answers, and a leave says leave. The assertion
// was seen red again by building the original bug in - iterating the claims oldest-first - and the
// pass then counted 0 removed while the seat of a person who had written their leave stayed.
func TestReconcileClearsASeatWhoseClaimHasEnded(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("ended", "hunter22")
	roomID := startCallRoom(t, server, session, "memberEnded")

	// The seat: a token signed into the room is what puts the room on the pass's work list and
	// the identity on the pass's judgement list.
	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberEnded",
	}, http.StatusOK)
	ours, err := service.LiveKitParticipantIdentity(session.UserID, "memberEnded")
	if err != nil {
		t.Fatalf("deriving the participant identity: %v", err)
	}
	sfu.mu.Lock()
	sfu.participants = []string{ours}
	sfu.mu.Unlock()

	// The call ends the way both SDKs end it: the claim that replaces the join is itself sticky -
	// MSC4354 offers no earlier expiry, so a leave that is not sticky would not reach the maps of
	// the clients that track them - and it says leave.
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/send/m.rtc.member/"+txnID("leave")+"?sticky_duration_ms=600000",
		session.As(), rtcMemberBody("memberEnded", "leave"), http.StatusOK)

	removed, _, err := server.svc.ReconcileLiveKitRooms(context.Background())
	if err != nil {
		t.Fatalf("the reconcile pass failed: %v", err)
	}
	_, removals := sfu.snapshot()
	found := false
	for _, identity := range removals {
		if identity == ours {
			found = true
		}
	}
	if !found {
		t.Errorf("the pass removed %v; their newest claim says leave, so a seat this server signed for stayed on the SFU for the rest of its stickiness", removals)
	}
	if removed != 1 {
		t.Errorf("the pass counted %d removed; one seat had ended", removed)
	}
}

// TestWebhookToleratesAParticipantAlreadyGone is the same fact on the path a live SFU took it: the
// participant-joined webhook decides somebody must go, and the SFU answers that they already did.
//
// The webhook's own answer to the SFU is always 200 - a homeserver that replies 500 tells the SFU
// nothing it will act on - so what this pins is the handler's error, which is the only place the
// difference between "removed" and "could not find, which is removal" is visible.
func TestWebhookToleratesAParticipantAlreadyGone(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("webhookgone", "hunter22")
	roomID := startCallRoom(t, server, session, "memberGone")
	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(), map[string]any{
		"url": liveKitTestURL, "room_id": roomID, "slot_id": "m.call#room", "member_id": "memberGone",
	}, http.StatusOK)
	liveRoom, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name: %v", err)
	}
	sfu.mu.Lock()
	sfu.absentIdentities = []string{"someoneWithNoMembership"}
	sfu.mu.Unlock()

	event := service.LiveKitWebhookEvent{Event: "participant_joined"}
	event.Room.Name = liveRoom
	event.Room.SID = "RM_probe"
	event.Participant.Identity = "someoneWithNoMembership"
	event.Participant.SID = "PA_ghost"
	if err := server.svc.HandleLiveKitWebhook(context.Background(), event); err != nil {
		t.Errorf("the webhook reported a failure for a participant who was already gone: %v", err)
	}
	// The other answer would be a bug of its own: a participant the room *does* speak for must
	// never be sent a removal, whatever else this pass decides.
	_, removals := sfu.snapshot()
	for _, identity := range removals {
		if identity != "someoneWithNoMembership" {
			t.Errorf("the webhook removed %q, which a live member event of this room names", identity)
		}
	}
}

// TestUnstableStickyParameterMakesTheMemberEventSticky is the reason both spellings of MSC4354's
// parameter are read. The proposal is not in a spec release, and its own Unstable Prefix section
// names the query parameter `org.matrix.msc4354.sticky_duration_ms`, so that is what a client
// written today sends - and MSC4195 makes a Lattice homeserver remove any SFU participant that no
// *live sticky* member event names. Honouring only the stable name therefore did not merely lose an
// optimisation: it ended calls.
func TestUnstableStickyParameterMakesTheMemberEventSticky(t *testing.T) {
	server, _ := liveKitServer(t)
	session := server.Register("dualname", "hunter22")
	roomID := startCallRoom(t, server, session, "memberDual")
	path := "/_matrix/client/v3/rooms/" + roomID + "/send/m.rtc.member/"
	for i := 0; i < 10; i++ {
		server.Send(session, roomID, txnID("fill"), "ordinary message")
	}
	stable := server.MustDo(http.MethodPut, path+txnID("stable")+"?sticky_duration_ms=600000", session.As(),
		rtcMemberBody("memberStable", "join"), http.StatusOK)
	for i := 0; i < 10; i++ {
		server.Send(session, roomID, txnID("between"), "ordinary message")
	}
	unstable := server.MustDo(http.MethodPut, path+txnID("unstable")+"?org.matrix.msc4354.sticky_duration_ms=600000",
		session.As(), rtcMemberBody("memberUnstable", "join"), http.StatusOK)
	// Both sticky events have to be behind the timeline window now, because MSC4354 forbids an
	// event from appearing in both sections - and an event that is the newest thing in the room is
	// in the timeline, which is not the thing this test is about.
	for i := 0; i < 10; i++ {
		server.Send(session, roomID, txnID("tail"), "ordinary message")
	}

	fromStart := server.MustSync(session, "?timeout=0&since=0")
	room, ok := fromStart.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room %s is not in the sync at all", roomID)
	}
	if room.Sticky == nil {
		t.Fatal("no sticky.events section, so neither spelling of the parameter made an event sticky")
	}
	remaining := map[string]int64{}
	for _, event := range room.Sticky.Events {
		value, _ := event.Unsigned["sticky_duration_remaining_ms"].(float64)
		remaining[event.ID] = int64(value)
	}
	for name, response := range map[string]Response{"stable": stable, "unstable": unstable} {
		id := response.String("event_id")
		left, ok := remaining[id]
		if !ok {
			t.Errorf("the %s spelling of sticky_duration_ms produced an ordinary event (%s is not in sticky.events)", name, id)
			continue
		}
		if left <= 0 {
			t.Errorf("the %s spelling produced a sticky event with %d ms left", name, left)
		}
	}
}

// TestASlotNamedInTheOldSpellingIsTheSameCall is the field bug: the Element clients in this field
// still send the slot literal from before MSC4196 fixed it as `room`, so they ask for
// `m.call#ROOM`. The LiveKit room name is a hash over (room id, slot id), so taking that spelling
// at face value points this client at a LiveKit room nobody else joins - a call in which the
// participants cannot hear each other, and no amount of token correctness fixes that.
func TestASlotNamedInTheOldSpellingIsTheSameCall(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("spellcaster", "hunter22")
	roomID := startCallRoom(t, server, session, "memberSpelled")

	canonical, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name: %v", err)
	}
	literalSpelling, err := service.LiveKitRoomName(roomID, "m.call#ROOM")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name of the old spelling: %v", err)
	}
	if canonical == literalSpelling {
		t.Fatal("both spellings hash to one name; the test no longer proves anything about spellings")
	}

	response := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
		map[string]any{
			"url":       liveKitTestURL,
			"room_id":   roomID,
			"slot_id":   "m.call#ROOM",
			"member_id": "memberSpelled",
		}, http.StatusOK)
	claims := decodeLiveKitToken(t, response.String("jwt"))
	if granted := claims.Video.Room; granted != canonical {
		t.Errorf("a client that typed %q was pointed at LiveKit room %q, want the room of the slot the room holds (%q)",
			"m.call#ROOM", granted, canonical)
	}
	created, _ := sfu.snapshot()
	if contains(created, literalSpelling) {
		t.Errorf("this server created a LiveKit room named after the client's spelling: %v", created)
	}
	if !contains(created, canonical) {
		t.Errorf("the call's own LiveKit room was not created: %v", created)
	}

	// What was recorded is what a webhook is answered from, so it has to say the slot's name and
	// not the string a client happened to type.
	row, err := server.svc.DB().LiveKitRoomRepo.Get(canonical)
	if err != nil {
		t.Fatalf("the LiveKit room of %s was not recorded: %v", canonical, err)
	}
	if row.SlotID != "m.call#room" {
		t.Errorf("the row records slot %q; a reconcile pass comparing that against the room's state would find nothing and throw the caller out", row.SlotID)
	}
}

// TestASlotTheRoomNeverOpenedIsRefused keeps a token from creating a shadow LiveKit room. MSC4143
// makes an open `m.rtc.slot` event a condition of joining; a server that signs anyway hands out a
// token that its own webhook takes back seconds later, which a caller experiences as a connection
// lost right after dialling.
// TestASlotTheRoomClosedIsRefused is the half that must stay: a room that *said* it closed the
// slot has ended this application, and a token for it would be a call the room refused. (The name
// used to be TestASlotTheRoomNeverOpenedIsRefused, which is no longer true of this server: a room
// that never opened a slot is a room that predates slots - see
// TestACallInARoomThatHasNoSlotEventStillRuns.)
func TestASlotTheRoomClosedIsRefused(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("closer", "hunter22")
	roomID := startCallRoom(t, server, session, "memberCloser")

	server.MustDo(http.MethodPut, "/_matrix/client/v3/rooms/"+roomID+"/state/m.rtc.slot/m.call%23room",
		session.As(), map[string]any{
			"application": map[string]any{"type": "m.call"},
			"status":      "closed",
		}, http.StatusOK)

	refused := server.Do(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
		map[string]any{
			"url":       liveKitTestURL,
			"room_id":   roomID,
			"slot_id":   "m.call#room",
			"member_id": "memberCloser",
		})
	if refused.Status != http.StatusForbidden || refused.ErrCode() != "M_FORBIDDEN" {
		t.Fatalf("a token for a closed slot answered %d %s, want 403 M_FORBIDDEN", refused.Status, refused.Raw)
	}
	if reason, _ := refused.Body["error"].(string); !strings.Contains(reason, "m.call#room") {
		t.Errorf("the refusal did not name the slot: %s", refused.Raw)
	}
	if created, _ := sfu.snapshot(); len(created) != 0 {
		t.Errorf("refusing the token still created a LiveKit room: %v", created)
	}
}

// TestASlotOpenedInTheOldSpellingIsStillHonoured covers the other direction: a room whose slot was
// opened under the unstable literal. A state key cannot be rewritten - an event's id is a hash over
// its own bytes - so honouring an open slot nobody can rename is the difference between a call and
// a room where nobody can call.
func TestASlotOpenedInTheOldSpellingIsStillHonoured(t *testing.T) {
	server, _ := liveKitServer(t)
	session := server.Register("relic", "hunter22")
	roomID := startCallRoom(t, server, session, "memberRelic")

	// The room's own slot closes, and only the old spelling is open - the state a server would
	// inherit from a client that opened the slot before MSC4196 settled the name. The `#` is
	// percent-encoded throughout: unencoded it ends the URL and the state key that arrives is
	// `m.call`, which makes a test pass without testing anything.
	server.MustDo(http.MethodPut, "/_matrix/client/v3/rooms/"+roomID+"/state/m.rtc.slot/m.call%23room",
		session.As(), map[string]any{
			"application": map[string]any{"type": "m.call"},
			"status":      "closed",
		}, http.StatusOK)
	server.MustDo(http.MethodPut, "/_matrix/client/v3/rooms/"+roomID+"/state/m.rtc.slot/m.call%23ROOM",
		session.As(), map[string]any{
			"application": map[string]any{"type": "m.call"},
			"status":      "open",
		}, http.StatusOK)

	granted := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
		map[string]any{
			"url":       liveKitTestURL,
			"room_id":   roomID,
			"slot_id":   "m.call#room",
			"member_id": "memberRelic",
		}, http.StatusOK)
	claims := decodeLiveKitToken(t, granted.String("jwt"))
	wantRoom, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name: %v", err)
	}
	if claims.Video.Room != wantRoom {
		t.Errorf("the open slot in the old spelling was not honoured: token for %q, want %q", claims.Video.Room, wantRoom)
	}
}

// TestALiveKitRoomRecordedUnderTheOldSpellingIsForgotten is the repair for the rooms this server
// already created that way: the row keeps a name that no slot of that room answers to, and the
// reconcile pass would keep asking about the people inside it and removing them.
func TestALiveKitRoomRecordedUnderTheOldSpellingIsForgotten(t *testing.T) {
	server, _ := liveKitServer(t)
	session := server.Register("archivist", "hunter22")
	roomID := startCallRoom(t, server, session, "memberArchivist")

	staleName, err := service.LiveKitRoomName(roomID, "m.call#ROOM")
	if err != nil {
		t.Fatalf("deriving the name of the old spelling: %v", err)
	}
	liveName, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the room's own name: %v", err)
	}
	db := server.svc.DB()
	if err := db.LiveKitRoomRepo.Touch(&persist.LiveKitRoom{
		Name: staleName, RoomID: roomID, SlotID: "m.call#ROOM",
		CreatedTS: 1, SeenTS: 1,
	}); err != nil {
		t.Fatalf("seeding the stale row: %v", err)
	}

	dropped, err := server.svc.RepairLiveKitSlotNames(context.Background())
	if err != nil {
		t.Fatalf("repairing the recorded LiveKit rooms: %v", err)
	}
	if dropped != 1 {
		t.Errorf("the repair dropped %d row(s), want 1", dropped)
	}
	if _, err := db.LiveKitRoomRepo.Get(staleName); err == nil {
		t.Error("the row naming a slot this server does not honour is still there to kick people with")
	}
	// A row that already spells the slot correctly is the ledger of a live call and stays.
	if err := db.LiveKitRoomRepo.Touch(&persist.LiveKitRoom{
		Name: liveName, RoomID: roomID, SlotID: "m.call#room", CreatedTS: 1, SeenTS: 1,
	}); err != nil {
		t.Fatalf("seeding the live row: %v", err)
	}
	if dropped, err = server.svc.RepairLiveKitSlotNames(context.Background()); err != nil || dropped != 0 {
		t.Errorf("the repair dropped %d row(s) (%v) although every row spells its slot correctly", dropped, err)
	}
}

// TestACallerWhoseMembershipIsWrittenInTheLegacyDialectIsNotRemoved is RTC-PLAN L8: the gate reads
// the dialect the clients in this field write, not only the one MSC4143 settled.
//
// The clients in this field write their calling membership as
// `org.matrix.msc3401.call.member` - a state event at `_<mxid>_<device_id>_m.call` carrying a
// `membershipID`, a `scope` and an `expires` - and they do not write MSC4143's `m.rtc.member` at all
// (measured on the operator's peer: 35 of the former, none of the latter). They still ask MSC4195's
// token endpoint, and the identity they get is derived from the legacy event's `membershipID`, which
// is why their media reaches the SFU at all. Lattice's gate honours only the sticky `m.rtc.member`,
// so the caller is thrown out with "no live m.rtc.member event in this slot names that participant" -
// one wall further than the slot spelling, and the reason a call still does not come up on a Lattice
// account with today's Element.
//
// Honouring it is what "drop-in replacement" asks for, and the cost of not doing it was measured
// rather than imagined: this server's own reconcile log removed the whole call, once a minute, with
// "no live m.rtc.member event in this slot names that participant". The MSC4143 path stays the first
// one asked - a sticky m.rtc.member is still the primary claim - and the legacy event is what a
// server falls back to when nothing else names the person.
func TestACallerWhoseMembershipIsWrittenInTheLegacyDialectIsNotRemoved(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("legacy", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{})

	// The membership as matrix-js-sdk writes it: legacy type, legacy state key, no sticky duration
	// (the state event is the claim), and the member id inside the content.
	legacyMemberID := session.UserID + ":" + session.DeviceID
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/org.matrix.msc3401.call.member/"+
			"_"+session.UserID+"_"+session.DeviceID+"_m.call", session.As(), map[string]any{
			"application": "m.call",
			"call_id":     "",
			"device_id":   session.DeviceID,
			"expires":     14400000,
			"foci_preferred": []any{map[string]any{
				"type": "livekit", "url": liveKitTestURL}},
			"focus_active": map[string]any{
				"focus_selection": "multi_sfu", "type": "livekit"},
			"membershipID": legacyMemberID,
			"scope":        "m.room",
		}, http.StatusOK)

	granted := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
		map[string]any{
			"url":       liveKitTestURL,
			"room_id":   roomID,
			"slot_id":   "m.call#ROOM",
			"member_id": legacyMemberID,
		}, http.StatusOK)
	claims := decodeLiveKitToken(t, granted.String("jwt"))

	// The SFU now asks the question MSC4195 gives it: may this participant be here.
	identity, err := service.LiveKitParticipantIdentity(session.UserID, legacyMemberID)
	if err != nil {
		t.Fatalf("deriving the participant identity: %v", err)
	}
	event := service.LiveKitWebhookEvent{Event: "participant_joined"}
	event.Room.Name = claims.Video.Room
	event.Room.SID = "RM_legacy"
	event.Participant.Identity = identity
	event.Participant.SID = "PA_legacy"
	if err := server.svc.HandleLiveKitWebhook(context.Background(), event); err != nil {
		t.Fatalf("answering the webhook: %v", err)
	}
	_, removed := sfu.snapshot()
	if contains(removed, identity) {
		t.Errorf("a caller whose membership is written the way today's Element writes it was removed from the call: %v", removed)
	}

	// The same person can also be in the SFU room under the identity the standalone service used:
	// the member id in the clear. A room where both services handed out tokens holds both, and
	// neither is a stranger - the entitlement is the room's state either way.
	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
		map[string]any{
			"url":       liveKitTestURL,
			"room_id":   roomID,
			"slot_id":   "m.call#room",
			"member_id": "anotherDeviceOfLegacy",
		}, http.StatusOK)
	clear := service.LiveKitWebhookEvent{Event: "participant_joined"}
	clear.Room.Name = claims.Video.Room
	clear.Room.SID = "RM_legacy"
	clear.Participant.Identity = legacyMemberID
	clear.Participant.SID = "PA_legacy_clear"
	if err := server.svc.HandleLiveKitWebhook(context.Background(), clear); err != nil {
		t.Fatalf("answering the webhook for the unhashed identity: %v", err)
	}
	_, removed = sfu.snapshot()
	if contains(removed, legacyMemberID) {
		t.Errorf("the identity the standalone service issues in the clear was removed, although the room speaks for it: %v", removed)
	}
}

// TestACallMembershipThatRanOutIsRemoved covers the reason the legacy claim carries a lifetime: a
// browser that never sent its leave event must not hold a call seat for ever.
func TestACallMembershipThatRanOutIsRemoved(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("expired", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{})

	memberID := session.UserID + ":" + session.DeviceID
	// One second of claimed life, so the event is written for real and is simply over by the time
	// the SFU asks.
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/org.matrix.msc3401.call.member/"+
			"_"+session.UserID+"_"+session.DeviceID+"_m.call", session.As(), map[string]any{
			"application":  "m.call",
			"device_id":    session.DeviceID,
			"expires":      1,
			"membershipID": memberID,
			"scope":        "m.room",
		}, http.StatusOK)
	time.Sleep(30 * time.Millisecond)

	// The webhook is only asked about a LiveKit room this server vouched for, so the token comes
	// first: without that row the answer is "somebody else's LiveKit room", and the test would pass
	// by asking nothing.
	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
		map[string]any{
			"url": liveKitTestURL, "room_id": roomID,
			"slot_id": "m.call#room", "member_id": memberID,
		}, http.StatusOK)

	roomName, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name: %v", err)
	}
	identity, err := service.LiveKitParticipantIdentity(session.UserID, memberID)
	if err != nil {
		t.Fatalf("deriving the participant identity: %v", err)
	}
	event := service.LiveKitWebhookEvent{Event: "participant_joined"}
	event.Room.Name = roomName
	event.Room.SID = "RM_expired"
	event.Participant.Identity = identity
	event.Participant.SID = "PA_expired"
	if err := server.svc.HandleLiveKitWebhook(context.Background(), event); err != nil {
		t.Fatalf("answering the webhook: %v", err)
	}
	_, removed := sfu.snapshot()
	if !contains(removed, identity) {
		t.Errorf("a call membership that ran past the lifetime it claimed is still seated on the SFU: %v", removed)
	}
}

// TestACallerWhoLeftTheRoomIsRemovedCoversBothDialects is the half MSC4195 asks for hardest: leaving
// or being thrown out of a room ends the call, whichever dialect the membership came in.
func TestACallerWhoLeftTheRoomIsRemovedCoversBothDialects(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("leaver", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{})

	memberID := session.UserID + ":" + session.DeviceID
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/org.matrix.msc3401.call.member/"+
			"_"+session.UserID+"_"+session.DeviceID+"_m.call", session.As(), map[string]any{
			"application":  "m.call",
			"device_id":    session.DeviceID,
			"expires":      14400000,
			"membershipID": memberID,
			"scope":        "m.room",
		}, http.StatusOK)

	server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
		map[string]any{
			"url": liveKitTestURL, "room_id": roomID,
			"slot_id": "m.call#room", "member_id": memberID,
		}, http.StatusOK)

	// The room, not the SFU, is what ends the call.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/leave", session.As(), nil, http.StatusOK)

	roomName, err := service.LiveKitRoomName(roomID, "m.call#room")
	if err != nil {
		t.Fatalf("deriving the LiveKit room name: %v", err)
	}
	identity, err := service.LiveKitParticipantIdentity(session.UserID, memberID)
	if err != nil {
		t.Fatalf("deriving the participant identity: %v", err)
	}
	event := service.LiveKitWebhookEvent{Event: "participant_joined"}
	event.Room.Name = roomName
	event.Room.SID = "RM_leaver"
	event.Participant.Identity = identity
	event.Participant.SID = "PA_leaver"
	if err := server.svc.HandleLiveKitWebhook(context.Background(), event); err != nil {
		t.Fatalf("answering the webhook: %v", err)
	}
	_, removed := sfu.snapshot()
	if !contains(removed, identity) {
		t.Errorf("a person who left the room still holds a seat in its call: %v", removed)
	}
}

// TestTheSendershapeAnswerAgreesWithTheWebhookGateOnALegacyClaim keeps the two readings of the same
// question from parting company.
//
// The webhook gate is what removes people; RTCMemberIsJoined is what an operator or a check asks
// when it wants the answer in the shape MSC4143 writes it, with a sender and a member id. If only
// the first learned the legacy dialect, a caller could be seated by one answer and refused by the
// other - which reads as a server that contradicts itself, and would send whoever is chasing the
// legacy event (docs/LEGACY.md row L1) looking in the wrong place.
func TestTheSendershapeAnswerAgreesWithTheWebhookGateOnALegacyClaim(t *testing.T) {
	server, _ := liveKitServer(t)
	session := server.Register("twoshapes", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{})

	memberID := session.UserID + ":" + session.DeviceID
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/org.matrix.msc3401.call.member/"+
			"_"+session.UserID+"_"+session.DeviceID+"_m.call", session.As(), map[string]any{
			"application":  "m.call",
			"device_id":    session.DeviceID,
			"expires":      14400000,
			"membershipID": memberID,
			"scope":        "m.room",
		}, http.StatusOK)

	allowed, reason, err := server.svc.RTCMemberIsJoined(context.Background(), roomID, "m.call#room",
		session.UserID, memberID)
	if err != nil {
		t.Fatalf("asking whether the caller may be in the call: %v", err)
	}
	if !allowed {
		t.Errorf("the sender-shaped answer refuses a caller the room speaks for: %s", reason)
	}

	// And it still refuses the person the room let go, which is the half that must not be lost
	// while being generous about a dialect.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/leave", session.As(), nil, http.StatusOK)
	allowed, reason, err = server.svc.RTCMemberIsJoined(context.Background(), roomID, "m.call#room",
		session.UserID, memberID)
	if err != nil {
		t.Fatalf("asking again after the leave: %v", err)
	}
	if allowed {
		t.Error("the sender-shaped answer still seats a person who left the room")
	}
	if reason == "" {
		t.Error("a refusal without a reason cannot be told apart from a bug")
	}
}

// TestTheLegacyCallClaimIsCounted is what turns "may we drop this now?" into a question about the
// log rather than about judgement: docs/LEGACY.md row L1 may go when this number stops growing.
func TestTheLegacyCallClaimIsCounted(t *testing.T) {
	server, _ := liveKitServer(t)
	session := server.Register("counted", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{})

	memberID := session.UserID + ":" + session.DeviceID
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/org.matrix.msc3401.call.member/"+
			"_"+session.UserID+"_"+session.DeviceID+"_m.call", session.As(), map[string]any{
			"application":  "m.call",
			"device_id":    session.DeviceID,
			"expires":      14400000,
			"membershipID": memberID,
			"scope":        "m.room",
		}, http.StatusOK)

	before := service.LegacyCallMembershipUses()
	if _, _, err := server.svc.RTCMemberIsJoined(context.Background(), roomID, "m.call#room",
		session.UserID, memberID); err != nil {
		t.Fatalf("asking whether the caller may be in the call: %v", err)
	}
	if after := service.LegacyCallMembershipUses(); after != before+1 {
		t.Errorf("a call seat resting on the legacy claim was not counted: %d before, %d after", before, after)
	}
}

// TestTheCallTransportIsInBothPlacesAClientMayLook pins what a client is told about the SFU, in
// every place and every spelling it may be looking for, and the reason is a field report rather than
// a reading of the specification.
//
// Discovery has three places: /versions (a client that does not see the flag never asks), the
// homeserver's transports endpoint (element-call's first source) and org.matrix.msc4143.rtc_foci in
// the client well-known (Element Web's fallback). Lattice answered the second and not the first two
// weeks of it: the well-known carried m.homeserver and nothing else, so a client reading only that
// said "The server is not configured to work with Element Call" (MISSING_MATRIX_RTC_TRANSPORT) about
// a room this server hosted while this server minted tokens for the same SFU all day.
//
// Then the same client, answered in both places, still refused: it asks for a transport of type
// "livekit", and the answer said m.livekit. Another client in the same room asked for m.livekit and
// called without trouble. So the answer had to carry both names for one SFU, and the paths this
// transport had before MSC4195 got stable names had to answer too - as twins of the same handler,
// which is what keeps them deletable. docs/LEGACY.md row L7.
func TestTheCallTransportIsInBothPlacesAClientMayLook(t *testing.T) {
	server, _ := liveKitServer(t)
	session := server.Register("discoverer", "hunter22")

	wellKnown := server.MustDo(http.MethodGet, "/.well-known/matrix/client", "", nil, http.StatusOK)
	fromWellKnown := announcedTransports(t, wellKnown.Body[service.RTCFociWellKnownKey], "the well-known")

	stable := server.MustDo(http.MethodGet, "/_matrix/client/v1/rtc/transports", session.As(), nil, http.StatusOK)
	fromStable := announcedTransports(t, stable.Body["transports"], "/v1/rtc/transports")

	// One SFU: every place agrees, entry for entry, or a client's answer depends on where it looked.
	if len(fromWellKnown) != len(fromStable) {
		t.Fatalf("the well-known lists %d transports and /v1/rtc/transports %d: %s against %s",
			len(fromWellKnown), len(fromStable), wellKnown.Raw, stable.Raw)
	}
	for i := range fromWellKnown {
		if fromWellKnown[i]["type"] != fromStable[i]["type"] || fromWellKnown[i]["url"] != fromStable[i]["url"] {
			t.Errorf("entry %d differs: well-known %v, /v1/rtc/transports %v", i, fromWellKnown[i], fromStable[i])
		}
	}

	// The unstable path is a twin, not a second dialect: the same list under both field names.
	unstable := server.MustDo(http.MethodGet,
		"/_matrix/client/unstable/org.matrix.msc4143/rtc/transports", session.As(), nil, http.StatusOK)
	fromUnstable := announcedTransports(t, unstable.Body["rtc_transports"], "the unstable rtc_transports")
	if fromUnstable[0]["url"] != fromStable[0]["url"] {
		t.Errorf("the unstable path answers %v where /v1 answers %v", fromUnstable[0]["url"], fromStable[0]["url"])
	}
	if twin, _ := unstable.Body["transports"].([]any); len(twin) != len(fromStable) {
		t.Errorf("the unstable path answers transports differently from rtc_transports: %s", unstable.Raw)
	}

	// The session's copy of the well-known moves with the document: a client trusts whichever it
	// read first, and two answers about one SFU is worse than none.
	created := server.Do(http.MethodPost, "/_matrix/client/v3/register", "", map[string]any{
		"username": "secondcaller",
		"password": "hunter22",
		"auth":     map[string]any{"type": "m.login.dummy"},
	})
	withSession, _ := created.Body["well_known"].(map[string]any)
	if len(announcedTransports(t, withSession[service.RTCFociWellKnownKey], "the session's well-known")) != len(fromStable) {
		t.Errorf("the session's copy of the transports differs from /.well-known/matrix/client: %s", created.Raw)
	}

	// A server with no SFU keeps its hands off all of it: absent, not empty. An empty list is still
	// a statement about calls, and a false one.
	plain := NewServer(t)
	bare := plain.MustDo(http.MethodGet, "/.well-known/matrix/client", "", nil, http.StatusOK)
	if _, ok := bare.Body[service.RTCFociWellKnownKey]; ok {
		t.Errorf("a server with no SFU publishes a call transport: %s", bare.Raw)
	}
	for _, path := range []string{
		"/_matrix/client/v1/rtc/transports",
		"/_matrix/client/unstable/org.matrix.msc4143/rtc/transports",
		"/_matrix/client/unstable/io.element.msc4195/rtc/livekit/get_token",
	} {
		absent := plain.MustDo(http.MethodGet, path, "", nil, http.StatusNotFound)
		if absent.ErrCode() != "M_UNRECOGNIZED" {
			t.Errorf("%s answers %s where no SFU is configured; it should say it has no such endpoint", path, absent.ErrCode())
		}
	}
}

// TestTheTokenEndpointExistsUnderEveryNameClientsAskFor proves the twins by the house rule: a
// registered route answers an unsigned request with M_MISSING_TOKEN, and a route that does not exist
// answers M_UNRECOGNIZED. The signing itself is the other tests' business; this one only pins that a
// client built on the older name is not stopped at a 404.
func TestTheTokenEndpointExistsUnderEveryNameClientsAskFor(t *testing.T) {
	server, _ := liveKitServer(t)
	for _, path := range []string{
		"/_matrix/client/v1/rtc/livekit/get_token",
		"/_matrix/client/unstable/org.matrix.msc4195/rtc/livekit/get_token",
		"/_matrix/client/unstable/io.element.msc4195/rtc/livekit/get_token",
	} {
		response := server.MustDo(http.MethodPost, path, "", map[string]any{}, http.StatusUnauthorized)
		if response.ErrCode() != "M_MISSING_TOKEN" {
			t.Errorf("%s answers %s to an unsigned request; a registered route says M_MISSING_TOKEN: %s",
				path, response.ErrCode(), response.Raw)
		}
	}
}

// announcedTransports reads the transports a document announces and pins what every entry owes: the
// newest type name first, the older spelling after it, one URL for both, and no livekit_service_url
// in either - that field names a standalone LiveKit JWT service, and this server signs its own
// tokens, so pointing at one would turn "no transport" into a 404 at a service nobody deployed.
func announcedTransports(t *testing.T, announced any, where string) []map[string]any {
	t.Helper()
	list, _ := announced.([]any)
	if len(list) != 2 {
		t.Fatalf("%s announces %v, want two spellings of one transport", where, announced)
	}
	entries := make([]map[string]any, 0, len(list))
	for i, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s[%d] is %T, want an object", where, i, item)
		}
		entries = append(entries, entry)
	}
	if entries[0]["type"] != "m.livekit" || entries[1]["type"] != "livekit" {
		t.Errorf("%s spells the transport %v then %v; the specification's name comes first, the "+
			"older spelling after it, so a client takes the one it understands", where, entries[0]["type"], entries[1]["type"])
	}
	for i, entry := range entries {
		if entry["url"] != liveKitTestURL {
			t.Errorf("%s[%d] announces %v, the operator typed %s", where, i, entry["url"], liveKitTestURL)
		}
		if _, ok := entry["livekit_service_url"]; ok {
			t.Errorf("%s[%d] points at a LiveKit JWT service this server is not: %v", where, i, entry)
		}
	}
	return entries
}

// TestACallInARoomThatHasNoSlotEventStillRuns is the imported-room case, and it is the reason
// calls worked before a takeover and stopped after it.
//
// MSC4196 lets the *client* open a slot by putting the event in the `initial_state` of a
// `private_chat` or `trusted_private_chat` `/createRoom`, "without depending on a room
// administrator to send the slot event later". A room written by an older server has never seen
// one, so requiring it makes every imported room a room where calls are forbidden - measured on
// 2026-12-06 in a direct message imported from Synapse, where both people were joined, both
// dialled, and every token request came back `403 slot m.call#room is not open`: the room's only
// call state was the legacy `org.matrix.msc3401.call.member` rows the import had carried.
//
// `public_chat` is the preset Lattice creates without a slot event (see
// TestCallSlotIsBornWithTheRoom), so it stands in for a room that arrived from elsewhere: what the
// token has to rest on is the membership, which is what MSC4195 makes the authorisation.
func TestACallInARoomThatHasNoSlotEventStillRuns(t *testing.T) {
	server, sfu := liveKitServer(t)
	session := server.Register("vintage", "hunter22")
	roomID := server.CreateRoom(session, map[string]any{"preset": "public_chat"})

	// The room really holds no slot event, otherwise this test proves nothing.
	state := server.MustDo(http.MethodGet, "/_matrix/client/v3/rooms/"+roomID+"/state", session.As(), nil, http.StatusOK)
	for _, entry := range state.Array {
		event, _ := entry.(map[string]any)
		if event["type"] == "m.rtc.slot" {
			t.Fatalf("the fixture room holds a slot event after all: %v", event)
		}
	}

	before := service.SlotlessRoomUses()
	for _, slot := range []string{"m.call#room", "m.call#ROOM"} {
		issued := server.MustDo(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", session.As(),
			map[string]any{
				"url":       liveKitTestURL,
				"room_id":   roomID,
				"slot_id":   slot,
				"member_id": "memberVintage",
			}, http.StatusOK)
		// MSC4195's field is `jwt` - the LiveKit token itself.
		if token, _ := issued.Body["jwt"].(string); token == "" {
			t.Errorf("no token for slot %s in a room that never named one: %s", slot, issued.Raw)
		}
	}

	if grew := service.SlotlessRoomUses() - before; grew != 2 {
		t.Errorf("ledger row L9 counted %d uses, want 2: the fallback ran but was not counted, so its "+
			"exit criterion will never be readable (GET /_lattice/legacy)", grew)
	}
	// And it was a real call room: the SFU was asked for it.
	if created, _ := sfu.snapshot(); len(created) == 0 {
		t.Error("the token was signed without preparing the LiveKit room")
	}

	// Somebody who is not in the room is still refused - the fallback is about the slot event, not
	// about who may call.
	stranger := server.Register("passerby", "hunter22")
	refused := server.Do(http.MethodPost, "/_matrix/client/v1/rtc/livekit/get_token", stranger.As(),
		map[string]any{
			"url":       liveKitTestURL,
			"room_id":   roomID,
			"slot_id":   "m.call#room",
			"member_id": "memberPasserby",
		})
	if refused.Status != http.StatusForbidden || refused.ErrCode() != "M_FORBIDDEN" {
		t.Errorf("a stranger to the room got %d %s, want 403 M_FORBIDDEN", refused.Status, refused.Raw)
	}
}
