// MatrixRTC over LiveKit: what this server signs, and what it says about the SFU.
//
// MSC4143 put the RTC session in room events, and MSC4195 put the LiveKit transport's
// token endpoint on the homeserver. That second move is why this file is here rather
// than in a sidecar: the media never passes through Lattice, but the decision about who
// may publish it does, and the two facts that decision rests on - who is asking, and
// whether they are in the room - are already rows in this database. A deployment is
// therefore Lattice plus one LiveKit instance, with no application service, no admin
// API hop and no OpenID exchange between them.
//
// What Lattice does not do is run the SFU, or pretend to know what one is capable of.
// Without the three flags of [LiveKitConfig] nothing in here is mounted at all: the
// transport is not announced, the endpoints do not exist, and the server behaves exactly
// as it did before calling was wired up.
package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"sync/atomic"
)

// LiveKitTransportType is the transport identifier MSC4195 announces.
//
// The reference implementations still say "livekit"; the specification says
// "m.livekit", and the type has to follow the Common Namespaced Identifier Grammar,
// which "livekit" does not. Lattice answers the question as the specification asks it.
const LiveKitTransportType = "m.livekit"

// LegacyLiveKitTransportType is the spelling this transport had before the rename: MSC4195's own
// list of implementation differences records that the reference implementations still say
// "livekit", and a client built in the middle of that change asks for exactly that.
//
// Lattice announces both spellings for one SFU (see RTCFoci) rather than one of them, and the
// reason is a field report, not a theory: Element Web on a real deployment asked this server for a
// transport, got the correct answer [{type: "m.livekit", url: wss://…}], matched nothing in it, and
// told the operator "the server is not configured to work with Element Call". Another client on the
// same server and the same room, asking for m.livekit, called fine. So the type name was the wall.
const LegacyLiveKitTransportType = "livekit"

// RTCFociWellKnownKey is the key MSC4143 publishes the call transports under, in the
// /.well-known/matrix/client document — and in the copy of that document /login and /register
// return with a session.
//
// It is a second place a client may look, not a duplicate to skip. The component that places a
// call asks the homeserver's /rtc/transports; the shell around it falls back to this key, and a
// client that finds neither concludes the server has no call infrastructure at all. That reading
// is what an operator saw on 2026-12-06 as "Call is not supported … MISSING_MATRIX_RTC_TRANSPORT"
// in a room this server hosted, while this server was signing tokens for the same SFU all day.
const RTCFociWellKnownKey = "org.matrix.msc4143.rtc_foci"

// LiveKitSlotApplication is the application type of the call application MSC4196
// defines, and LiveKitDefaultSlot its default slot: the slot id is the state key of the
// m.rtc.slot event, "{application}#{application_slot_id}".
const (
	LiveKitSlotApplication = "m.call"
	LiveKitDefaultSlot     = "m.call#room"
)

// DefaultLiveKitTokenTTL bounds a join token's life.
//
// MSC4195 wants a short `exp` because a self-hosted LiveKit cannot revoke a token yet:
// removing a participant does not invalidate the JWT they walked in on, so the expiry is
// the only thing that ends a token's power. An hour is the lifetime the MSC's own example
// uses, and it is also the ceiling MSC4354 puts on the stickiness that says a member is
// still present - so a token does not outlive the membership that justifies it.
const DefaultLiveKitTokenTTL = time.Hour

// LiveKitConfig is the whole of what an operator says about an SFU: where clients reach
// it, and the key pair it trusts tokens signed with.
type LiveKitConfig struct {
	// URL is announced to clients exactly as it was typed. What the container reports for
	// itself is not this: an SFU behind a reverse proxy answers on an address nobody
	// outside the host can dial, and a deployment whose announced URL differs from the one
	// its tokens were minted for shows up as media that never arrives.
	URL string
	// Key and Secret are one entry of the SFU's `keys:` map. The key id goes into the
	// token's `iss`; the secret is what signs it.
	Key    string
	Secret string
	// TokenTTL bounds an issued token. Zero means [DefaultLiveKitTokenTTL].
	TokenTTL time.Duration
	// APIURL is where Lattice itself reaches the SFU, when that is not the address clients
	// use - an SFU published through a proxy, called directly inside the container network.
	// Empty means URL.
	APIURL string
}

// normalised returns the URL with its scheme's transport spelling, for comparing a URL a
// client sent against the one the operator typed.
//
// A client asks for `wss://sfu.example`, an operator writes `https://sfu.example/` because
// that is what a proxy listens on and what a browser's developer tools show. They name the
// same SFU, and rejecting one of them for spelling the other would refuse a join rather
// than a forgery. Only scheme and host are compared: the path of a LiveKit signalling URL
// is not the operator's to choose.
func (c *LiveKitConfig) matches(candidate string) bool {
	want := liveKitURLKey(c.URL)
	got := liveKitURLKey(candidate)
	return want != "" && got != "" && subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// liveKitURLKey reduces a LiveKit URL to the form that says which SFU it names:
// lower-cased host and port, scheme folded onto its WebSocket spelling, no trailing slash.
func liveKitURLKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		// Not a URL at all. Comparing the trimmed text is still the right answer for a
		// bare host:port, which is how an operator may name an SFU on its own network.
		return strings.ToLower(strings.TrimRight(raw, "/"))
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
		scheme = "wss"
	case "http":
		scheme = "ws"
	}
	return scheme + "://" + strings.ToLower(parsed.Host)
}

// WithLiveKit points this server at an SFU.
//
// The option takes an already validated [LiveKitConfig]: [ValidateLiveKit] is what a start-up
// calls, and a configuration that reaches here unvalidated is a programming error rather than
// an operator's mistake. Passing nil, or a config with nothing in it, leaves calling off.
func WithLiveKit(config *LiveKitConfig) Option {
	return func(s *Service) {
		if config == nil || config.URL == "" || config.Key == "" || config.Secret == "" {
			return
		}
		s.livekit = config
	}
}

// LiveKitEnabled reports whether this server has an SFU to speak of.
func (s *Service) LiveKitEnabled() bool { return s.livekit != nil }

// LiveKitURL is the SFU address announced to clients, empty when there is none.
func (s *Service) LiveKitURL() string {
	if s.livekit == nil {
		return ""
	}
	return s.livekit.URL
}

// ValidateLiveKit checks what an operator named about the SFU at the moment the server
// starts, where a mistake is a line they read instead of a call that fails an hour later
// in somebody's living room.
//
// Half a configuration is the mistake worth catching: a key with no secret, or a secret
// with no key, makes every token this server signs one the SFU refuses, and the client's
// complaint is about media, not about signatures.
func ValidateLiveKit(rawURL, key, secret string) (*LiveKitConfig, error) {
	rawURL, key, secret = strings.TrimSpace(rawURL), strings.TrimSpace(key), strings.TrimSpace(secret)
	if rawURL == "" && key == "" && secret == "" {
		return nil, nil
	}
	if rawURL == "" {
		return nil, errors.New("a LiveKit key and secret were given without -livekit-url: clients would have no address to connect to")
	}
	if key == "" || secret == "" {
		return nil, fmt.Errorf("-livekit-url is set but %s is not: the SFU trusts only a token signed with the secret of the key id it knows, so an incomplete pair means every call fails",
			func() string {
				if key == "" {
					return "-livekit-key"
				}
				return "-livekit-secret"
			}())
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("-livekit-url %q is not a URL a client can dial: name the SFU as wss://host[:port]", rawURL)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "wss", "https", "ws", "http":
	default:
		return nil, fmt.Errorf("-livekit-url %q has the scheme %q; clients reach a LiveKit SFU over wss:// (or https://, which is the same proxy port)", rawURL, parsed.Scheme)
	}
	if strings.ToLower(parsed.Scheme) == "ws" {
		return nil, fmt.Errorf("-livekit-url %q is plain ws: the token this server signs would cross the network in the clear, and the media key material with it", rawURL)
	}
	return &LiveKitConfig{URL: rawURL, Key: key, Secret: secret}, nil
}

// RTCTransports answers GET /_matrix/client/v1/rtc/transports: the transports this
// server supports, in the order it would prefer a client to use them.
//
// The answer is empty rather than absent when no SFU is configured - but the route is not
// registered then either, so an empty list means "this server speaks MatrixRTC discovery
// and has no infrastructure of its own", which is a real state for a deployment whose
// users publish on somebody else's SFU.
func (s *Service) RTCTransports() matrix.Array {
	return s.RTCFoci()
}

// RTCFoci is the one sentence this server says about its SFU, in every shape a client may be
// looking for it: the entries for GET /v1/rtc/transports and for org.matrix.msc4143.rtc_foci in the
// client well-known are built here and nowhere else, so the two cannot drift.
//
// The newest spelling comes first, because a client takes the first entry of its most preferred
// type, and the older spelling follows it as a copy of the same transport: one SFU, one URL, two
// names it has been called. Nothing else is duplicated into the copy — in particular no
// livekit_service_url, because that field names a standalone LiveKit JWT service and this server
// signs the tokens itself. A client old enough to require that field is a client that needs a JWT
// service, and docs/LEGACY.md row L7 says so out loud rather than pointing it at one.
func (s *Service) RTCFoci() matrix.Array {
	foci := matrix.Array{}
	if s.livekit == nil {
		return foci
	}
	for _, kind := range []string{LiveKitTransportType, LegacyLiveKitTransportType} {
		foci = append(foci, matrix.Object{
			"type":        kind,
			"url":         s.livekit.URL,
			"server_name": s.serverName,
		})
	}
	return foci
}

// LiveKitRoomName derives the LiveKit room name of one MatrixRTC slot.
//
//	livekit_room_name = base64url_unpadded( SHA256( CanonicalJSON([ room_id, slot_id ]) ) )
//
// Two rules hang off this function, both MUSTs in MSC4195: different slots must never map
// to the same LiveKit room, and all members of one slot must map to the same one. Getting
// the first wrong puts two calls in one room; getting the second wrong splits one call
// across rooms, and what the participants see is a call where nobody answers.
//
// The pseudonymisation is the point of hashing at all: the SFU should not learn which
// Matrix room is being talked about, nor which slot of it.
func LiveKitRoomName(roomID, slotID string) (string, error) {
	return liveKitHash(roomID, slotID)
}

// CanonicalRTCSlotID folds the spellings of a calling slot onto the one MSC4196 names.
//
// MSC4196 fixes the calling application's slot literal as `room`, so the id is `m.call#room`.
// The Element clients in this field still send the literal from before that decision,
// `m.call#ROOM` (matrix-js-sdk's CallScope.ROOM), and the service Lattice replaces maps it onto
// the stable spelling for the reason that applies here word for word: the LiveKit room name is a
// hash over (room id, slot id), so two spellings are two LiveKit rooms, and a call whose
// participants arrive on different spellings sits split across them with nobody answering.
//
// Only the calling application's literal is folded, and only the part after the `#`: the
// application type is a namespace somebody else owns, and a slot of an application this server
// does not know keeps its own spelling.
func CanonicalRTCSlotID(slotID string) string {
	application, literal, found := strings.Cut(slotID, "#")
	if !found || application != matrix.RTCApplicationCall {
		return slotID
	}
	return application + "#" + strings.ToLower(literal)
}

// rtcSlotLookupKeys are the state keys at which a slot may be found open, canonical spelling
// first. The second is for a room whose slot was opened by a client still sending the unstable
// literal: state keys cannot be rewritten (an event's id is a hash over its own bytes), so the
// room keeps what it was given, and honouring an open slot nobody can rename is the difference
// between a call and a room where nobody can call.
func rtcSlotLookupKeys(slotID string) []string {
	canonical := CanonicalRTCSlotID(slotID)
	application, literal, found := strings.Cut(canonical, "#")
	if !found || application != matrix.RTCApplicationCall {
		return []string{canonical}
	}
	upper := application + "#" + strings.ToUpper(literal)
	if upper == canonical {
		return []string{canonical}
	}
	return []string{canonical, upper}
}

// LiveKitParticipantIdentity derives the LiveKit identity of one member of one slot, from
// the sender of their m.rtc.member event and that event's member.id.
//
// The sender is in the hash because a member id is not owned by anybody: without it,
// reading someone else's member id out of an event would be enough to take their identity
// on the SFU. With it, a member id can only be impersonated by the user whose event named
// it, which harms nobody but them.
func LiveKitParticipantIdentity(sender, memberID string) (string, error) {
	return liveKitHash(sender, memberID)
}

// liveKitHash is the derivation both of the above share: canonical JSON of a two-element
// array, hashed with SHA-256, encoded in unpadded base64.
func liveKitHash(first, second string) (string, error) {
	encoded, err := matrix.CanonicalJSON(matrix.Array{first, second})
	if err != nil {
		return "", fmt.Errorf("canonicalising %q and %q: %w", first, second, err)
	}
	sum := sha256.Sum256(encoded)
	return base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// liveKitVideoGrant is the `video` claim of a LiveKit access token. Only the fields
// MSC4195 prescribes are ever written, and each of them is prescribed for a reason:
//
//   - roomCreate doubles as the right to delete any room, which is a denial of service
//     against every call on the SFU, so it stays false and the homeserver creates the room
//     itself;
//   - hidden would let a participant sit in the room subscribing to everyone without ever
//     being seen, which is the opposite of a call;
//   - canSubscribe is true for every token, so that one token per SFU covers publishing
//     and subscribing, which is what keeps a session's connection count down;
//   - canPublishData is true because LiveKit's end-to-end-encrypted calls carry their frame-key
//     handshake over a reliable data channel. MSC4195 does not mention this grant - it is absent
//     from the example payload in the proposal - so a server that follows the text literally leaves
//     it at LiveKit's zero value, false, and the participant then receives encrypted media it
//     cannot ask anyone to unlock. Measured on 2026-12-06 as one direction of one call: every
//     published track carried encryption "GCM", the holder of a Lattice token saw no video and
//     said "waiting for media", the peer saw that holder's video fine, and the same two clients
//     called each other successfully while both held tokens from the standalone JWT service,
//     which grants this.
type liveKitVideoGrant struct {
	Room                 string `json:"room"`
	RoomCreate           bool   `json:"roomCreate"`
	RoomJoin             bool   `json:"roomJoin"`
	CanPublish           bool   `json:"canPublish"`
	CanSubscribe         bool   `json:"canSubscribe"`
	CanPublishData       bool   `json:"canPublishData"`
	CanUpdateOwnMetadata bool   `json:"canUpdateOwnMetadata"`
	Hidden               bool   `json:"hidden"`
	// RoomAdmin is the right to call the SFU's RoomService API for that room - creating it,
	// listing and removing participants. It never goes into a client token: only into the
	// tokens Lattice signs for the SFU itself.
	RoomAdmin bool `json:"roomAdmin,omitempty"`
}

// liveKitClaims is the payload of a LiveKit access token: the registered claims LiveKit
// reads, plus the video grant.
type liveKitClaims struct {
	jwt.RegisteredClaims
	Video liveKitVideoGrant `json:"video"`
}

// joinToken signs the token a client presents to the SFU to join one LiveKit room as one
// participant.
//
// `nbf` is now, not a minute ago: LiveKit uses the not-before timestamp for token
// revocation, and a token valid before it was issued is a token that cannot be revoked by
// that mechanism. `exp` is the fallback for a self-hosted SFU, which cannot revoke at all
// yet - see [DefaultLiveKitTokenTTL].
func (c *LiveKitConfig) joinToken(identity, room string, canPublish bool, now time.Time, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = DefaultLiveKitTokenTTL
	}
	claims := liveKitClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    c.Key,
			Subject:   identity,
			NotBefore: jwt.NewNumericDate(now),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
		Video: liveKitVideoGrant{
			Room:         room,
			RoomCreate:   false,
			RoomJoin:     true,
			CanPublish:   canPublish,
			CanSubscribe: true,
			// Not in MSC4195's list, and needed anyway: see the grant's comment above. The SFU
			// reads this out of the token, so there is nothing for the operator to configure.
			CanPublishData: true,
			Hidden:         false,
		},
	}
	return c.sign(claims)
}

// apiToken signs a token for the SFU's own RoomService API: Lattice asking the SFU to create a
// room, list its participants or remove one. It carries two grants, and a live SFU is what said so:
// `roomAdmin` alone is refused the right to create a room, and `roomCreate` alone is refused the
// right to list or remove in it. Neither is enough on its own, and both belong together in one
// token because one token request creates the room and a later one on the same call clears it.
//
// `roomCreate` is the grant MSC4195 forbids in a *client* token, because it doubles as the right to
// delete any room. That prohibition is about the token that leaves this process; this one never
// does, which is exactly why the two are separate functions rather than one with a flag.
func (c *LiveKitConfig) apiToken(room string, now time.Time) (string, error) {
	claims := liveKitClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    c.Key,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
		},
		Video: liveKitVideoGrant{Room: room, RoomAdmin: true, RoomCreate: true},
	}
	return c.sign(claims)
}

// sign writes the HS256 JWT. The algorithm is pinned on the way out the same way it would
// be pinned on the way in: a token whose algorithm is whatever the header says is a token
// whose verification is the attacker's choice.
func (c *LiveKitConfig) sign(claims jwt.Claims) (string, error) {
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(c.Secret))
	if err != nil {
		return "", fmt.Errorf("signing a LiveKit token: %w", err)
	}
	return signed, nil
}

// VerifyWebhookToken checks the `Authorization: Bearer <jwt>` an SFU puts on its webhook
// POSTs.
//
// It is not a comparison of a shared secret: the SFU mints that token from one of its own
// API keys, so the checks are the ones any token gets - the algorithm, the key id it
// claims against the one configured, and the signature - plus the expiry the SFU wrote.
func (c *LiveKitConfig) VerifyWebhookToken(raw string) error {
	token, err := jwt.ParseWithClaims(raw, &liveKitClaims{}, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("the webhook token is signed with %v, not an HMAC", tok.Method.Alg())
		}
		issuer, err := tok.Claims.GetIssuer()
		if err != nil {
			return nil, fmt.Errorf("the webhook token names no issuer: %w", err)
		}
		if issuer != c.Key {
			return nil, fmt.Errorf("the webhook token claims to come from %q, which is not the configured LiveKit key", issuer)
		}
		return []byte(c.Secret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil {
		return fmt.Errorf("the webhook token does not verify: %w", err)
	}
	if !token.Valid {
		return errors.New("the webhook token does not verify")
	}
	return nil
}

// LiveKitWebhookAuthorized checks the `Authorization` header of a webhook POST from the SFU.
// It is the whole of the request's authentication: there is no Matrix token in play, and the
// SFU proves itself with a JWT minted from the same key pair the tokens it admits are signed
// with. An unconfigured server refuses, because a webhook arriving at a server with no SFU is
// somebody's misconfiguration and the answer to that is a refusal, not a shrug.
func (s *Service) LiveKitWebhookAuthorized(authorization string) error {
	if s.livekit == nil {
		return errors.New("this server has no LiveKit SFU, so no webhook from one is expected")
	}
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(authorization), "Bearer "))
	if raw == "" || raw == authorization && strings.TrimSpace(authorization) != "" {
		return errors.New("the webhook carries no bearer token")
	}
	return s.livekit.VerifyWebhookToken(raw)
}

// LiveKitTokenRequest is the body of POST /_matrix/client/v1/rtc/livekit/get_token, plus
// the `user_id` that only the federation form carries.
type LiveKitTokenRequest struct {
	// ServerName is the server whose SFU the token is for. Empty means this server.
	ServerName string
	// URL is the SFU address the client got from /rtc/transports or from another member's
	// m.rtc.member event.
	URL string
	// RoomID and SlotID name the MatrixRTC session.
	RoomID string
	SlotID string
	// MemberID is the `member.id` of the requester's own m.rtc.member event. It is never
	// taken as the identity of the requester: the sender half of the derivation is whoever
	// authenticated, whatever this field says.
	MemberID string
	// UserID is present only on the federation endpoint, where the peer asks on behalf of
	// one of its own users.
	UserID string
}

// LiveKitToken answers a token request for a local user, or relays it to the server that
// owns the SFU being asked for.
//
// The rejections are the MSC's, and no more than the MSC's. In particular this does not
// require an open slot or a live m.rtc.member event: the MSC's own sequence has the client
// get its token, connect to the SFU, and only then publish the member event that records
// the connection, so a gate here would refuse the join it exists to authorise. Slot and
// membership validity are enforced where the decision is actually made - at the SFU's
// participant-joined webhook, in [LiveKitParticipantAllowed] - and the short expiry bounds
// the window in between.
func (s *Service) LiveKitToken(ctx context.Context, userID string, req LiveKitTokenRequest) (string, *matrix.Error) {
	if s.livekit == nil {
		return "", matrix.ErrUnrecognized("this server supports no LiveKit transport")
	}
	if err := requireRTCCallFields(req); err != nil {
		return "", err
	}
	serverName := strings.TrimSpace(req.ServerName)
	if serverName == "" {
		serverName = s.serverName
	}
	if serverName != s.serverName {
		return s.relayLiveKitToken(ctx, userID, req, serverName)
	}
	if !s.livekit.matches(req.URL) {
		// The client was told which URL to ask for. A URL that is not ours is a client that
		// has been told something else - or is asking this server to sign for an SFU it has
		// no business vouching for.
		return "", matrix.ErrInvalidParam("url %q is not this server's LiveKit SFU", req.URL)
	}
	return s.issueLiveKitToken(ctx, userID, req)
}

// requireRTCCallFields checks the four properties MSC4195 marks REQUIRED, naming the one
// that is missing rather than answering a bare 400.
func requireRTCCallFields(req LiveKitTokenRequest) *matrix.Error {
	for _, field := range []struct{ name, value string }{
		{"url", req.URL},
		{"room_id", req.RoomID},
		{"slot_id", req.SlotID},
		{"member_id", req.MemberID},
	} {
		if strings.TrimSpace(field.value) == "" {
			return matrix.ErrMissingParam("%s", field.name)
		}
	}
	return nil
}

// issueLiveKitToken derives the LiveKit room and identity, makes sure the room exists, and
// signs.
func (s *Service) issueLiveKitToken(ctx context.Context, userID string, req LiveKitTokenRequest) (string, *matrix.Error) {
	joined, err := s.roomJoined(ctx, req.RoomID, userID)
	if err != nil {
		return "", err
	}
	if !joined {
		// The MSC's own reason, verbatim in kind: a token is a key to a room, and somebody
		// who left or was kicked must not hold one.
		return "", matrix.ErrForbidden("you are not joined to %s", req.RoomID)
	}
	// The spelling the client typed is not the slot's name. Two clients in one call that write
	// it two ways would otherwise be pointed at two LiveKit rooms, which is a call where the
	// participants cannot hear each other - and this server would then create a LiveKit room for
	// a slot the room never opened, only to throw its participants out of it seconds later.
	slotID := CanonicalRTCSlotID(req.SlotID)
	// MSC4143: a member joins a slot the room opened. Refusing here is the honest answer; the
	// alternative, which is what this function used to do, is to hand out a token the room's own
	// webhook takes back a few seconds later, and a caller experiences that as a connection lost
	// right after dialling.
	slot, slotErr := s.rtcSlotState(ctx, req.RoomID, slotID)
	if slotErr != nil {
		var refused *matrix.Error
		if errors.As(slotErr, &refused) {
			return "", refused
		}
		return "", matrix.ErrInternal(slotErr)
	}
	if !slot.allowed() {
		return "", matrix.ErrForbidden("slot %s is not open in %s: %s", slotID, req.RoomID, slot.reason)
	}
	if slot.noEvent {
		slotlessRoomUses.Add(1)
	}
	roomName, plainErr := LiveKitRoomName(req.RoomID, slotID)
	if plainErr != nil {
		return "", matrix.ErrInternal(err)
	}
	identity, plainErr := LiveKitParticipantIdentity(userID, req.MemberID)
	if plainErr != nil {
		return "", matrix.ErrInternal(err)
	}
	// The room has to exist before the client is pointed at it: joining a LiveKit room that
	// is not there fails, and an SFU configured to create on demand would let any token
	// holder create rooms. So the homeserver creates it, and the grants keep `roomCreate`
	// false.
	// The room has to exist before a client is pointed at it: joining a LiveKit room that is
	// not there fails, and an SFU left to create rooms on demand lets any holder of any token
	// create them. So the homeserver creates it, and the grants keep `roomCreate` false.
	if err := s.ensureLiveKitRoom(ctx, roomName); err != nil {
		// The SFU being down costs calls, not the homeserver: this fails the token request
		// and says why, and every other endpoint keeps answering.
		return "", matrix.NewError(matrix.ErrCodeUnknown, http.StatusBadGateway,
			fmt.Sprintf("the LiveKit SFU could not prepare the room for %s", req.RoomID)).WithCause(err)
	}
	// Which Matrix room and slot this LiveKit room stands for is the question a webhook and a
	// reconcile pass have to answer, and only this server knows it.
	if err := s.recordLiveKitRoom(ctx, roomName, req.RoomID, slotID); err != nil {
		return "", matrix.ErrInternal(err)
	}
	token, tokenErr := s.livekit.joinToken(identity, roomName, true, s.Now(), s.livekit.TokenTTL)
	if tokenErr != nil {
		return "", matrix.ErrInternal(tokenErr)
	}
	// The seat is recorded after the signature exists and before the token leaves: the reconcile
	// pass decides whether a participant may stay, and the row saying "this server signed for that
	// identity in that room" is what makes that judgement about a seat of ours rather than somebody
	// else's. Losing the row costs a stricter pass, never a wrong removal of a foreign seat, so a
	// failure here is logged and the token still goes out.
	if seatErr := s.recordLiveKitSeat(ctx, roomName, identity, userID); seatErr != nil {
		log.Printf("livekit: the seat of %s in %s could not be recorded: %v", identity, roomName, seatErr)
	}
	return token, nil
}

// recordLiveKitSeat notes that this server signed a join token for one identity in one LiveKit room.
func (s *Service) recordLiveKitSeat(ctx context.Context, roomName, identity, userID string) error {
	if err := ctx.Err(); err != nil {
		return matrix.ErrInternal(err)
	}
	now := s.NowMS()
	if err := s.db.LiveKitSeatRepo.Touch(&persist.LiveKitSeat{
		RoomName: roomName,
		Identity: identity,
		UserID:   userID,
		IssuedTS: now,
		SeenTS:   now,
	}); err != nil {
		return matrix.ErrInternal(err)
	}
	return nil
}

// LiveKitParticipantAllowed re-answers the question the SFU just asked: may this
// participant be in this room right now.
//
// It is the enforcement point MSC4195 puts on the SFU's webhook, and it checks the four
// things MSC4143 says make a member joined: the room membership is join, an open slot
// exists, the member's own sticky member event says join for that slot, and that event is
// still sticky. A fifth answer comes from the SFU's own name for the room: an identity
// derived from a sender and a member id is only valid inside the room those came from.
func (s *Service) LiveKitParticipantAllowed(ctx context.Context, roomID, slotID, sender, memberID string) (bool, string, error) {
	joined, err := s.roomJoined(ctx, roomID, sender)
	if err != nil {
		return false, "", err
	}
	if !joined {
		return false, "sender is not joined to the room", nil
	}
	open, reason, slotErr := s.rtcSlotOpen(ctx, roomID, slotID)
	if slotErr != nil {
		return false, "", slotErr
	}
	if !open {
		return false, reason, nil
	}
	return s.rtcMemberJoined(ctx, roomID, slotID, sender, memberID)
}

// rtcSlotOpen asks the room whether a call may run in this slot.
//
// Three situations matter, and collapsing the middle one into the last is what stopped calls in
// direct messages on a server people had just moved to: `403 slot m.call#room is not open in
// !phWiIi…:matrix.example.org`, in a room where both people were sitting and calling.
//
//   - the room holds an open `m.rtc.slot` for the slot: calls run;
//   - the room holds **none at all**: calls run too. MSC4196 puts the event there through the
//     *client*, which includes it in the `initial_state` of a `private_chat` or
//     `trusted_private_chat` `/createRoom` - "Including the slot event at room creation time,
//     ensures that room members are able to have calls in the room without depending on a room
//     administrator to send the slot event later". So a room created before a client did that has
//     no event to be found: every room imported from Synapse, and every room created by a client
//     whose slots flag is off (it is a labs flag, off by default). Reading an absent event as a
//     refusal turns "nobody ever wrote the invitation" into "this room forbids calls", and it is
//     the room's *membership* that MSC4195 makes the authorisation;
//   - the room holds an event that says anything other than open: the room ended this application,
//     which is a real decision and gets its own reason.
//
// The exit for the second case is RTC step L7 (Lattice writing the open slot itself when a room is
// created with those presets, which the MSC names as the server-side alternative), after which a
// room without a slot event really would mean "not enabled".
func (s *Service) rtcSlotOpen(ctx context.Context, roomID, slotID string) (bool, string, error) {
	state, err := s.rtcSlotState(ctx, roomID, slotID)
	return state.allowed(), state.reason, err
}

// rtcSlotState is rtcSlotOpen with the distinction callers need to count: whether the room holds
// an event naming the slot at all. [slotlessRoomUses] counts the tokens that went out because the
// room predated slot events, and that number is the exit criterion of ledger row L9.
func (s *Service) rtcSlotState(ctx context.Context, roomID, slotID string) (rtcSlotAnswer, error) {
	var sawEvent bool
	for _, key := range rtcSlotLookupKeys(slotID) {
		event, err := s.db.StateRepo.Get(roomID, matrix.TypeRTCSlot, key)
		if err != nil {
			if persist.IsNotFound(err) {
				continue
			}
			return rtcSlotAnswer{}, matrix.ErrInternal(err)
		}
		sawEvent = true
		var content struct {
			Status string `json:"status"`
		}
		if err := matrix.DecodeContent(matrix.RawMessage(event.Content), &content); err != nil {
			// An event that exists and cannot be read is not an absent one: the room did say
			// something about this slot, and this server will not guess what.
			return rtcSlotAnswer{closed: true, reason: "the slot event's content cannot be read"}, nil
		}
		if content.Status == "open" {
			return rtcSlotAnswer{}, nil
		}
	}
	if !sawEvent {
		return rtcSlotAnswer{noEvent: true}, nil
	}
	return rtcSlotAnswer{closed: true, reason: "the room closed this slot"}, nil
}

// rtcSlotAnswer is what a room says about one slot: it opened it, it closed it, or it never said
// anything - the last being the case a room created before slot events is in.
type rtcSlotAnswer struct {
	closed  bool
	noEvent bool
	reason  string
}

// allowed is the decision: open (nothing to read means open, see [Service.rtcSlotOpen]) unless the
// room closed the slot.
func (a rtcSlotAnswer) allowed() bool { return !a.closed }

// slotlessRoomUses counts tokens signed for a slot the room never named. Row L9's exit is this
// counter staying still while the rooms that came from another server are gone.
var slotlessRoomUses atomic.Int64

// SlotlessRoomUses is the counter behind ledger row L9.
func SlotlessRoomUses() int64 { return slotlessRoomUses.Load() }

// roomJoined answers the question every RTC decision starts from: is this user joined to this
// room right now.
//
// It is here rather than in the caller because three endpoints and one webhook ask it, and a
// fourth reading of "joined" - counting a invite, a knock or a leave as good enough - would be
// a different bug in each of them.
func (s *Service) roomJoined(ctx context.Context, roomID, userID string) (bool, *matrix.Error) {
	if err := ctx.Err(); err != nil {
		return false, matrix.ErrInternal(err)
	}
	row, err := s.db.MembershipRepo.Get(roomID, userID)
	if err != nil {
		if persist.IsNotFound(err) {
			return false, nil
		}
		return false, matrix.ErrInternal(err)
	}
	return row.Membership == matrix.MembershipJoin, nil
}

// rtcMemberJoined asks whether a member's own sticky m.rtc.member event still joins them to a
// slot. It is the third of the three checks MSC4143 makes a joined participant, after room
// membership and an open slot.
//
// A leave is not a membership: MSC4143 says a member leaves by sending a member event with
// `membership: leave`, and what ends their presence is that event arriving, not the old join
// event ceasing to be the newest thing. So the event found here has to say join.
func (s *Service) rtcMemberJoined(ctx context.Context, roomID, slotID, sender, memberID string) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	event, err := s.db.EventRepo.StickyOfMember(roomID, slotID, sender, memberID, s.NowMS())
	if err != nil {
		return false, "", matrix.ErrInternal(err)
	}
	if event == nil {
		// The dialect the clients in this field write. Asked this way the caller names a sender and a
		// member id rather than an SFU identity, so the question is whether a legacy claim names them
		// and lives on; docs/LEGACY.md row L1 carries the reason and the exit.
		return s.legacyClaimJoins(ctx, roomID, sender, memberID)
	}
	if facts, ok := persist.RTCMemberOf(event.Content); ok && facts.Membership != matrix.MembershipJoin {
		return false, fmt.Sprintf("the member event says %q, not join", facts.Membership), nil
	}
	return true, "", nil
}

// RTCMemberIsJoined is the webhook's question in one call: may this participant still be in
// this room, and if not, why not. The reason is for the log and the operator, never for the
// SFU, which gets a remove either way.
func (s *Service) RTCMemberIsJoined(ctx context.Context, roomID, slotID, sender, memberID string) (bool, string, error) {
	return s.LiveKitParticipantAllowed(ctx, roomID, slotID, sender, memberID)
}
