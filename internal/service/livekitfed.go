package service

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Tokens across servers.
//
// A MatrixRTC session on the LiveKit transport puts every participant on the SFU of whoever
// published, which means a caller in this room may need a token signed by a server that is not
// this one. MSC4195's answer is a pair of endpoints: the client asks its own homeserver, and
// that homeserver asks the one that owns the SFU. The trust is exactly as wide as it needs to
// be, and no wider: this server signs for its own users on its own SFU, and hands back
// untouched whatever another server signed for its users on its own.

// relayLiveKitToken asks the server that owns the SFU for a token for one of this server's
// users, and passes the answer - or the refusal - on to the client.
//
// The body loses `server_name`, which was this server's way of knowing where to send it and
// means nothing to the receiver, and gains `user_id`, which is the peer's way of knowing whose
// join to authorise. Nothing else travels: not the access token the client authenticated with,
// not this server's signing material, not the SFU's address beyond the URL the client itself
// supplied.
func (s *Service) relayLiveKitToken(ctx context.Context, userID string, req LiveKitTokenRequest, serverName string) (string, *matrix.Error) {
	transport := s.federationTransport()
	if transport == nil {
		return "", matrix.NewError(matrix.ErrCodeUnknown, http.StatusBadGateway,
			fmt.Sprintf("a token for %s's LiveKit SFU needs federation, which this server has not enabled", serverName))
	}
	body := matrix.Object{
		"user_id":   userID,
		"url":       req.URL,
		"room_id":   req.RoomID,
		"slot_id":   req.SlotID,
		"member_id": req.MemberID,
	}
	answer, err := transport.Post(ctx, serverName, "/_matrix/federation/v1/rtc/livekit/get_token", body)
	if err != nil {
		return "", relayedPeerError(serverName, err)
	}
	token, _ := answer["jwt"].(string)
	if token == "" {
		return "", matrix.NewError(matrix.ErrCodeUnknown, http.StatusBadGateway,
			fmt.Sprintf("%s answered the LiveKit token request without a token", serverName))
	}
	return token, nil
}

// relayedPeerError is MSC4195's relaying rule, and it is written once because getting it wrong
// is an information leak: a peer's 403 and 400 go to the client unchanged - they are answers
// about the client's own request - and everything else becomes 502 M_UNKNOWN with a message
// that names the peer and nothing the peer said. A timeout, a malformed body and a signing
// failure are all this server's inability to use the other's answer, not the client's fault,
// and none of them should be quoted back as though they were decisions about the user.
func relayedPeerError(serverName string, err error) *matrix.Error {
	if peer, ok := err.(*matrix.Error); ok {
		if peer.Code == matrix.ErrCodeForbidden || peer.Code == matrix.ErrCodeInvalidParam {
			return peer
		}
	}
	return matrix.NewError(matrix.ErrCodeUnknown, http.StatusBadGateway,
		fmt.Sprintf("%s could not answer the LiveKit token request", serverName))
}

// LiveKitTokenForPeer answers POST /_matrix/federation/v1/rtc/livekit/get_token for a peer
// acting on behalf of one of its own users.
//
// The rejections are the MSC's four, in the order they can be checked. All three membership
// ones answer 403 rather than distinguishing themselves from each other: a peer does not need
// to learn whether this server is out of the room or only that user is, and the difference is
// not the requester's to see.
func (s *Service) LiveKitTokenForPeer(ctx context.Context, peer string, req LiveKitTokenRequest) (string, *matrix.Error) {
	if s.livekit == nil {
		return "", matrix.ErrUnrecognized("this server supports no LiveKit transport")
	}
	if strings.TrimSpace(req.UserID) == "" {
		return "", matrix.ErrMissingParam("user_id")
	}
	if liveKitUserDomain(req.UserID) != peer {
		return "", matrix.ErrForbidden("%s may not ask for a token on behalf of %s", peer, req.UserID)
	}
	if !s.livekit.matches(req.URL) {
		return "", matrix.ErrInvalidParam("url %q is not this server's LiveKit SFU", req.URL)
	}
	if !s.holdsRoom(ctx, req.RoomID) {
		return "", matrix.ErrForbidden("this server is not in %s", req.RoomID)
	}
	joined, err := s.roomJoined(ctx, req.RoomID, req.UserID)
	if err != nil {
		return "", err
	}
	if !joined {
		return "", matrix.ErrForbidden("%s is not joined to %s", req.UserID, req.RoomID)
	}
	// The peer's spelling of the slot is folded onto the stable one for the same reason the
	// local path does it: one call, one LiveKit room. A peer that still says `m.call#ROOM` and a
	// member who says `m.call#room` must not be pointed at different rooms.
	slotID := CanonicalRTCSlotID(req.SlotID)
	roomName, plainErr := LiveKitRoomName(req.RoomID, slotID)
	if plainErr != nil {
		return "", matrix.ErrInternal(plainErr)
	}
	identity, plainErr := LiveKitParticipantIdentity(req.UserID, req.MemberID)
	if plainErr != nil {
		return "", matrix.ErrInternal(plainErr)
	}
	if err := s.ensureLiveKitRoom(ctx, roomName); err != nil {
		return "", matrix.NewError(matrix.ErrCodeUnknown, http.StatusBadGateway,
			"the LiveKit SFU could not prepare the room").WithCause(err)
	}
	if err := s.recordLiveKitRoom(ctx, roomName, req.RoomID, slotID); err != nil {
		return "", matrix.ErrInternal(err)
	}
	// Publishing by a remote user is allowed: MSC4195 recommends it, and the alternative is a
	// session in which the people on somebody else's server can watch and not speak. The grant
	// is still only this server's own SFU, for this one room, for this one participant.
	token, tokenErr := s.livekit.joinToken(identity, roomName, true, s.Now(), s.livekit.TokenTTL)
	if tokenErr != nil {
		return "", matrix.ErrInternal(tokenErr)
	}
	// Recorded as a seat of ours, because it is one: this server signed the token, so this server
	// is the one that can and must take the participant out when their claim ends. A relayed seat
	// left off this ledger would be read as foreign and left sitting on the SFU forever.
	if seatErr := s.recordLiveKitSeat(ctx, roomName, identity, req.UserID); seatErr != nil {
		log.Printf("livekit: the relayed seat of %s in %s could not be recorded: %v", identity, roomName, seatErr)
	}
	return token, nil
}

// holdsRoom reports whether this server is in a room at all, which is a different question from
// whether one of its users is: a server that was kicked out of a room has no business signing
// keys to its SFU for that room.
func (s *Service) holdsRoom(ctx context.Context, roomID string) bool {
	if err := ctx.Err(); err != nil {
		return false
	}
	if roomID == "" {
		return false
	}
	held, err := s.db.RoomRepo.Exists(roomID)
	return err == nil && held
}

// liveKitUserDomain is the homeserver part of a Matrix user id, the bit after the colon. The
// empty string answers "that is not anybody's", which is what a comparison against a peer's
// name needs: an id with no colon must not be trusted because it happens to have no domain to
// disagree about.
func liveKitUserDomain(userID string) string {
	if !strings.HasPrefix(userID, "@") {
		return ""
	}
	_, domain, found := strings.Cut(strings.TrimPrefix(userID, "@"), ":")
	if !found {
		return ""
	}
	return domain
}

// LiveKitRoomOf resolves a LiveKit room name back to the Matrix room and slot it was derived
// from - the question a webhook arrives unable to answer for itself.
func (s *Service) LiveKitRoomOf(ctx context.Context, name string) (*persist.LiveKitRoom, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.db.LiveKitRoomRepo.Get(name)
}
