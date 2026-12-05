package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Talking to the SFU.
//
// MSC4195 gives the homeserver two jobs at the SFU: make sure the LiveKit room exists before
// handing out a token for it, and take participants away when their Matrix membership ends.
// Both are RoomService calls, and this file is those two calls plus the listing the
// reconcile loop needs - about forty lines of protocol.
//
// The official SDK is deliberately not used. `github.com/livekit/server-sdk-go/v2` pulls in
// pion/webrtc, a cgo opus binding, grpc, psrpc, protobuf, cel-go and a couple of hundred
// modules behind them, and this server's release image is built with CGO_ENABLED=0 precisely
// so that it runs on a host with no toolchain. Three Twirp methods do not weigh up against
// that, and the wire format is a JSON POST with a JWT we already know how to sign.

// liveKitSFUTimeout bounds one RoomService call. It is short on purpose: a token request
// waits on the room existing, so an SFU that has stopped answering must fail the request
// rather than hold it, and the homeserver must keep working while the SFU is down.
const liveKitSFUTimeout = 5 * time.Second

// liveKitSFU is the client for one SFU's RoomService API.
type liveKitSFU struct {
	cfg    *LiveKitConfig
	client *http.Client
}

// newLiveKitSFU builds the client for a configuration. The base URL is the address this
// server calls, which is not always the address clients dial: `-livekit-url` is what a client
// is told, and a deployment whose SFU sits on the container network behind a proxy names that
// proxy to clients and the SFU itself to Lattice.
func newLiveKitSFU(cfg *LiveKitConfig) *liveKitSFU {
	return &liveKitSFU{
		cfg: cfg,
		client: &http.Client{
			Timeout: liveKitSFUTimeout,
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
				MaxIdleConnsPerHost: 4,
			},
		},
	}
}

// baseURL returns the HTTPS origin of the SFU's API.
func (c *liveKitSFU) baseURL() (string, error) {
	raw := c.cfg.APIURL
	if raw == "" {
		raw = c.cfg.URL
	}
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("the LiveKit URL %q is not reachable as an API address", raw)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "wss":
		parsed.Scheme = "https"
	case "ws":
		parsed.Scheme = "http"
	case "http", "https":
	default:
		return "", fmt.Errorf("the LiveKit URL %q has no scheme an API call can use", raw)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawQuery, parsed.Fragment = "", ""
	return parsed.String(), nil
}

// call posts one RoomService method and returns the decoded answer.
//
// The body is the JSON form of the request message, which is what LiveKit's Twirp gateway
// accepts alongside protobuf. Only fields the message defines are ever sent: the gateway
// refuses an unknown field rather than ignoring it, so a field invented here would fail every
// call with an error that says nothing about the invention.
func (c *liveKitSFU) call(ctx context.Context, method, room string, body matrix.Object) (matrix.Object, error) {
	base, err := c.baseURL()
	if err != nil {
		return nil, err
	}
	token, err := c.cfg.apiToken(room, time.Now())
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encoding the %s request: %w", method, err)
	}
	endpoint := base + "/twirp/livekit.RoomService/" + method
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("building the %s request: %w", method, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("reaching the LiveKit SFU at %s: %w", endpoint, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reading the %s answer: %w", method, err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, newLiveKitAPIError(method, response.StatusCode, payload)
	}
	answer := matrix.Object{}
	if len(bytes.TrimSpace(payload)) > 0 {
		if err := json.Unmarshal(payload, &answer); err != nil {
			return nil, fmt.Errorf("the LiveKit SFU answered %s with something that is not JSON: %w", method, err)
		}
	}
	return answer, nil
}

// liveKitAPIError is a refusal from the SFU, with LiveKit's own code kept as a member.
//
// Keeping the code rather than only its prose is the whole point. The first version matched on
// `strings.Contains(err.Error(), "\"code\":\"not_found\"")`, which reads the body as it arrives -
// and the body never reaches the comparison, because this function renders it into a sentence
// first. The webhook therefore treated "that participant does not exist" as a failure on a live
// SFU while every test passed: the fake SFU's answer and the real one are rendered by the same
// code, and both lost the quotes. A code that must be branched on is a value, not a substring.
type liveKitAPIError struct {
	Method string
	Status int
	Code   string
	Detail string
}

func (e *liveKitAPIError) Error() string {
	return fmt.Sprintf("the LiveKit SFU refused %s with HTTP %d %s: %s", e.Method, e.Status, e.Code, e.Detail)
}

// liveKitCodeOf returns LiveKit's code for an error, or "" when the error is not a refusal from
// the SFU at all - a DNS failure and a 404 are different questions and only one of them has a code.
func liveKitCodeOf(err error) string {
	refusal := &liveKitAPIError{}
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}

// IsLiveKitRoomExists reports the one error a room-creation call continues on.
func IsLiveKitRoomExists(err error) bool {
	return liveKitCodeOf(err) == "room_already_exists"
}

// createRoom asks the SFU for a room.
//
// Two people starting one call ask at once, so "it is already there" is a normal answer. A live
// LiveKit says so in the friendliest way possible - it returns the existing room with HTTP 200, so
// the call is idempotent at the wire level already - and the case below is for a gateway or a
// version that reports `room_already_exists` instead. Both are success; nothing else is, because "the
// room could not be made and we pretended otherwise" hands a client a token for a LiveKit room that
// does not exist, which is a call that joins nothing.
func (c *liveKitSFU) createRoom(ctx context.Context, name string) error {
	_, err := c.call(ctx, "CreateRoom", name, matrix.Object{"name": name})
	if err != nil && !IsLiveKitRoomExists(err) {
		return err
	}
	return nil
}

// isLiveKitAbsent recognises the answers that mean "what you wanted is already true". A live SFU
// spells them `{"code":"not_found","msg":"participant does not exist"}` - measured, because the
// obvious guess (`participant_not_found`) is not what it returns - and the same code for a room that
// is gone. Both are tolerated because removal is housekeeping, and housekeeping that errors on
// "already clean" turns a reconcile pass into a log spammer and an SFU restart into an outage report.
func isLiveKitAbsent(err error) bool {
	return liveKitCodeOf(err) == "not_found"
}

// newLiveKitAPIError reads LiveKit's body - `{"code":"not_found","msg":"..."}` - and keeps the
// code as a value. The message is capped because it goes into a log line and, for a request that
// fails, into an operator's terminal.
func newLiveKitAPIError(method string, status int, payload []byte) error {
	detail := matrix.Object{}
	_ = json.Unmarshal(payload, &detail)
	code, _ := detail["code"].(string)
	message, _ := detail["msg"].(string)
	if message == "" {
		message = strings.TrimSpace(string(payload))
	}
	if len(message) > 300 {
		message = message[:300] + "…"
	}
	return &liveKitAPIError{Method: method, Status: status, Code: code, Detail: message}
}

// removeParticipant takes one participant out of one LiveKit room.
//
// It is not a revocation: a self-hosted LiveKit cannot revoke a token yet, so somebody removed
// this way can walk back in on the JWT they already hold. That is why the webhook re-checks on
// every join (see [Service.HandleLiveKitWebhook]) and why a token's life is short.
func (c *liveKitSFU) removeParticipant(ctx context.Context, room, identity string) error {
	_, err := c.call(ctx, "RemoveParticipant", room, matrix.Object{"room": room, "identity": identity})
	if err != nil && isLiveKitAbsent(err) {
		// Nobody there to remove is the outcome the caller wanted.
		return nil
	}
	return err
}

// participants lists the identities connected to one LiveKit room, which is what the
// reconcile loop compares Matrix state against.
func (c *liveKitSFU) participants(ctx context.Context, room string) ([]string, error) {
	answer, err := c.call(ctx, "ListParticipants", room, matrix.Object{"room": room})
	if err != nil {
		return nil, err
	}
	list, _ := answer["participants"].([]any)
	identities := make([]string, 0, len(list))
	for _, entry := range list {
		participant, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if identity, ok := participant["identity"].(string); ok && identity != "" {
			identities = append(identities, identity)
		}
	}
	return identities, nil
}

// sfu returns the SFU client, or nil when no SFU is configured. Every caller is on a path
// that already refuses to do anything without one; returning nil rather than an error keeps
// that refusal in one place.
func (s *Service) sfu() *liveKitSFU {
	if s.livekit == nil {
		return nil
	}
	if s.sfuClient == nil {
		s.sfuClient = newLiveKitSFU(s.livekit)
	}
	return s.sfuClient
}

// ensureLiveKitRoom creates the LiveKit room a token is about to point at.
//
// MSC4195 makes this a requirement rather than a nicety: joining a LiveKit room that does not
// exist fails, and leaving it to the SFU's auto-create would mean any holder of any token can
// create rooms - which is why the grants keep `roomCreate` false and the homeserver does the
// creating.
func (s *Service) ensureLiveKitRoom(ctx context.Context, roomName string) error {
	sfu := s.sfu()
	if sfu == nil {
		return fmt.Errorf("no LiveKit SFU is configured")
	}
	return sfu.createRoom(ctx, roomName)
}

// recordLiveKitRoom remembers which Matrix room and slot a LiveKit room name stands for, so
// that a webhook or a reconcile pass can be answered at all.
func (s *Service) recordLiveKitRoom(ctx context.Context, roomName, roomID, slotID string) error {
	now := s.NowMS()
	return s.db.LiveKitRoomRepo.Touch(&persist.LiveKitRoom{
		Name:      roomName,
		RoomID:    roomID,
		SlotID:    slotID,
		CreatedTS: now,
		SeenTS:    now,
	})
}
