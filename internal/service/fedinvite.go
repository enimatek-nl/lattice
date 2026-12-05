package service

import (
	"context"
	"fmt"
	"log"
	"net/url"

	"github.com/enimatek-nl/lattice/internal/eventcrypto"
	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"gorm.io/gorm"
)

// An invite is the one membership a server receives without having asked. Every other
// handshake starts with the invited server knocking - make_join, make_leave - because it
// needs the room's graph to build an event. An invite goes the other way: the inviting
// server already has the room, and it ships the invite together with the piece of the
// room's state the invite is authorised by, so a server that has never heard of the room
// can still tell its user they have been invited.
//
// That is also why the endpoint exists rather than an ordinary event relay: a relay
// delivers an invite citing events the invited server has never been told about, and the
// invited server spends a round trip per event it lacks before it can say anything to its
// user.

// ServeInvite takes an invite a peer has made for a user this server hosts. The body
// carries the invite and the stripped state that authorises it; the answer is the same
// invite with this server's signature added, which is what lets the inviting server - and
// later anybody else - show that the invited server agreed to be part of the room.
func (s *Service) ServeInvite(ctx context.Context, roomID, eventID string, body matrix.Object, peer string) (matrix.Object, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, hasEvent := body["event"]
	if !hasEvent {
		return nil, matrix.ErrInvalidRequest("the invite carries no event")
	}
	event, ok := raw.(matrix.Object)
	if !ok {
		event = objectOf(body, "event")
	}
	if federation.EventField(event, "room_id") != roomID {
		return nil, matrix.ErrInvalidRequest("the invite is for room %s, not %s",
			federation.EventField(event, "room_id"), roomID)
	}
	invitee, problem := membershipForEndpoint(event, eventID, roomID, "invite", matrix.MembershipInvite)
	if problem != nil {
		return nil, problem
	}
	if !s.LocalUser(invitee) {
		// The endpoint is addressed to the server of the invited user. Taking an invite for
		// somebody else would be this server promising an invitation it cannot deliver.
		return nil, matrix.ErrForbidden("%s is not a user this server hosts", invitee)
	}
	state := stateListOf(body, "invite_room_state")
	version, err := s.roomVersionOfInvite(ctx, event, eventID, state, inviteRoomVersionClaim(body))
	if err != nil {
		return nil, err
	}
	if !s.roomVersionIsSupported(version) {
		return nil, matrix.ErrForbidden("the room is version %s, which this server cannot speak", version)
	}
	if eventcrypto.UsesHashedRoomIDs(version) {
		if !shipsCreateEvent(state) {
			// In this version of room nothing else in the invite says what the room is called:
			// the room id is the hash of the create event, and an invited server that was not
			// given that event cannot check the id it is being asked to keep a room under, nor
			// the id every event in it will carry. MSC4311 asks that this be refused by name.
			return nil, matrix.ErrMissingParam("the invite for %s ships no m.room.create, and in room version %s that event is the room's name", roomID, version)
		}
		if tuple := firstIncompleteEvent(state); tuple != "" {
			// And the same reasoning covers the shape of the rest. A room whose id is a hash is
			// only as trustworthy as the events it can re-derive that hash from; a tuple - a type,
			// a state key, a sender and a content object, with no hashes, signatures, depth or
			// prev_events - names nothing, verifies nothing and joins nothing. An invite that
			// arrives as tuples in this version is an invite about a room nobody can check.
			return nil, matrix.ErrMissingParam("the invite for %s ships %s as a stripped state event, and in room version %s the invited server has to be able to check it", roomID, tuple, version)
		}
	}
	if problem := s.inviteIsBackedByTheRoom(event, state, roomID); problem != "" {
		return nil, matrix.ErrForbidden("%s", problem)
	}
	judged, reason := s.judgeIncomingPDU(ctx, withEventID(event, eventID), version)
	if reason != "" {
		return nil, matrix.ErrUnauthorized("the invite sent for %s is not one this server can accept: %s", roomID, reason)
	}
	if err := s.storeInvitedRoom(ctx, roomID, version, state, judged, eventID); err != nil {
		return nil, err
	}
	// This server signs the invitation it accepted. The inviter's signature stays on the
	// event - a signature is made over the event, not over the copy somebody else made of
	// it - and the copy that goes back carries both.
	key, err := s.SigningKey(ctx)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	signed, err := eventcrypto.HashAndSign(judged, version, key.Private, s.serverName, key.ID)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	return matrix.Object{"event": signed}, nil
}

// inviteIsBackedByTheRoom reports why the state shipped with an invite does not support
// it, or "" when it does. The check is deliberately small: an invited server holds no
// graph, so it cannot run the room's rules, and pretending otherwise means refusing honest
// invites over a detail the room's own server never claimed. What it can insist on is that
// the room is named (its create event is there) and that the inviter is described as
// somebody in it - an invite from a server that will not say the inviter joined is a claim
// about a room nobody can recognise.
func (s *Service) inviteIsBackedByTheRoom(event matrix.Object, state []matrix.Object, roomID string) string {
	sender := federation.EventField(event, "sender")
	create := false
	joined := false
	for _, ev := range state {
		switch federation.EventField(ev, "type") {
		case matrix.TypeCreate:
			create = true
		case matrix.TypeMember:
			if federation.EventField(ev, "state_key") != sender {
				continue
			}
			if membership, _ := objectOf(ev, "content")["membership"].(string); membership == matrix.MembershipJoin {
				joined = true
			}
		}
	}
	if !create {
		return fmt.Sprintf("the invite for %s ships no m.room.create, so it names no room", roomID)
	}
	if !joined {
		return fmt.Sprintf("the invite for %s does not describe %s as joined to the room", roomID, sender)
	}
	return ""
}

// shipsCreateEvent says whether an invite's accompanying state names the room by its create
// event.
func shipsCreateEvent(state []matrix.Object) bool {
	for _, ev := range state {
		if federation.EventField(ev, "type") == matrix.TypeCreate {
			return true
		}
	}
	return false
}

// firstIncompleteEvent names the first state event of a list that is not a complete event,
// or the empty string when every one of them is.
func firstIncompleteEvent(state []matrix.Object) string {
	for _, ev := range state {
		if !hasHashes(ev) {
			key := federation.EventField(ev, "type")
			if stateKey, isState := ev["state_key"].(string); isState && stateKey != "" {
				key += "/" + stateKey
			}
			return key
		}
	}
	return ""
}

// inviteRoomVersionClaim is the room version the inviting server named in the invite body, if
// it named one.
func inviteRoomVersionClaim(body matrix.Object) string {
	claim, _ := body["room_version"].(string)
	return claim
}

// roomVersionOfInvite works out which room version an invite belongs to. The room row
// answers when this server holds the room; otherwise the event is hashed under each
// version this server speaks and the one that reproduces the id the peer named wins,
// because in those versions the id is the hash and a wrong version cannot reproduce it.
// Only when neither works does this server fall back to its default, which is a guess it
// will have to confirm at the join handshake.
func (s *Service) roomVersionOfInvite(ctx context.Context, event matrix.Object, eventID string, state []matrix.Object, named string) (string, error) {
	roomID := federation.EventField(event, "room_id")
	if room, err := s.db.RoomRepo.Get(roomID); err == nil {
		return RoomVersionOf(room), nil
	} else if !persist.IsNotFound(err) {
		return "", matrix.ErrInternal(err)
	}
	// The peer that invited may have said which version the room is: version 2 of the invite
	// endpoint carries room_version, and m.room.create carries it in the state that comes with
	// the invite. That is worth more than a guess, because the version decides the hash every
	// event id in the room is made of: a room recorded under the wrong version is signed and
	// hashed wrongly from then on, and every event this server later makes in it is refused by
	// the servers that got the version right.
	claims := []string{}
	if named != "" {
		claims = append(claims, named)
	}
	for _, ev := range state {
		if federation.EventField(ev, "type") != matrix.TypeCreate {
			continue
		}
		if version, ok := objectOf(ev, "content")["room_version"].(string); ok && version != "" && version != named {
			claims = append(claims, version)
		}
	}
	if eventID == "" {
		if len(claims) > 0 {
			return claims[0], nil
		}
		return DefaultRoomVersion, nil
	}
	matches := 0
	version := ""
	for _, candidate := range s.roomVersions {
		derived, err := eventcrypto.EventID(withEventID(event, eventID), candidate)
		if err != nil || derived != eventID {
			continue
		}
		matches++
		version = candidate
	}
	if matches == 1 {
		return version, nil
	}
	if matches > 1 {
		// More than one version reproduces the id, which happens for the versions that hash
		// alike. A peer that named the room's version settles it.
		for _, claim := range claims {
			if derived, err := eventcrypto.EventID(withEventID(event, eventID), claim); err == nil && derived == eventID {
				return claim, nil
			}
		}
	}
	// Nothing reproduces the id. A version the inviter named is still the best answer this
	// server has: it is the room's own server describing its room, and writing this server's
	// default into the row would sign and hash the room's events under a version the room has
	// never had.
	if len(claims) > 0 {
		log.Printf("service: %s invited %s to %s, which %s says is room version %s; no version this server speaks reproduces its event ids",
			federation.EventField(event, "sender"), federation.EventField(event, "state_key"), roomID,
			matrix.DomainOf(roomID), claims[0])
		return claims[0], nil
	}
	// An id that no version reproduces is not a reason to refuse an invitation: an older
	// room version this server does not speak, or an id the peer invented, both look the
	// same from here. The default is kept, and the join handshake is where a wrong guess
	// surfaces - there, this server asks for the room version and the state together.
	if state != nil {
		log.Printf("service: the invite of %s in %s names an id no room version this server speaks reproduces",
			federation.EventField(event, "sender"), roomID)
	}
	return DefaultRoomVersion, nil
}

// storeInvitedRoom keeps what an invite brought: the room, the state that authorises the
// invite, and the invite itself. The state is kept as another server's description of the
// room rather than as this server's history - it is not in the timeline - and the invite is
// applied like any other membership, because a user who is not told they have been invited
// cannot answer.
func (s *Service) storeInvitedRoom(ctx context.Context, roomID, version string, state []matrix.Object, invite matrix.Object, eventID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	joinRule := matrix.JoinRulesInvite
	for _, ev := range state {
		if federation.EventField(ev, "type") != matrix.TypeJoinRules {
			continue
		}
		if rule, ok := objectOf(ev, "content")["join_rule"].(string); ok && rule != "" {
			joinRule = rule
		}
	}
	if err := s.db.Tx(func(tx *gorm.DB) error {
		return persist.NewRoomRepo(tx).Create(&persist.Room{
			ID:          roomID,
			RoomVersion: version,
			JoinRule:    joinRule,
		})
	}); err != nil && !persist.IsDuplicate(err) {
		return matrix.ErrInternal(err)
	}
	if err := s.keepInviteState(ctx, roomID, version, state); err != nil {
		return err
	}
	outcome, reason, err := s.applyIncomingPDU(ctx, invite, version, federation.EventField(invite, "sender"), eventID)
	if err != nil {
		return err
	}
	if outcome == OutcomeRejected {
		return matrix.ErrForbidden("this server refuses the invite of %s: %s",
			federation.EventField(invite, "state_key"), reason)
	}
	// The chain of an invite into a room this server has just learned about cites state the
	// peer shipped rather than events it can name, so a soft failure here is expected: the
	// user has been invited, and the room's graph will be filled in by the join handshake.
	if outcome == OutcomeSoftFailed {
		log.Printf("service: the invite of %s in %s is kept without the room's full graph: %s",
			federation.EventField(invite, "state_key"), roomID, reason)
	}
	return nil
}

// InviteRemoteServer hands an invite to the server of a user this room has invited, for
// the case the ordinary relay cannot reach: a server that is not in the room has nothing to
// relay to it from, and an invite is the one event a room sends before the receiving
// server is part of it.
func (s *Service) InviteRemoteServer(ctx context.Context, roomID, invitee string) error {
	_, err := s.inviteServer(ctx, roomID, invitee)
	return err
}

// InviteDelivery is what one server said about one invitation.
//
// It exists because a room's decision and a peer's answer are two different facts. The
// invitation stands when this server wrote it - that is the room's business, and a peer that is
// not answering cannot undo it - but the person who invited wants to know whether the other
// server agrees, and until now that answer only ever reached the log.
type InviteDelivery struct {
	Server string `json:"server"`
	// Outcome is "delivered", "refused" or "unreachable": the peer took it, the peer read it
	// and said no, or the peer was not there to be told. The difference between the last two
	// is the whole question when an invitation appears to do nothing.
	Outcome string `json:"outcome"`
	// Error is what the peer said, or why it could not be asked.
	Error string `json:"error,omitempty"`
}

// InviteReport is the outcome of an invitation, per server.
type InviteReport struct {
	// Local says the invited user belongs to this server, so the invitation needs no
	// journey and no peer has been asked anything.
	Local bool `json:"local,omitempty"`
	// Relay says the invited user's server already speaks for this room, so the membership
	// travels with the room's ordinary outbox rather than the invite endpoint. Nothing is
	// known about it yet: an outbox item is a promise, not an answer.
	Relay bool `json:"relay,omitempty"`
	// Servers holds one entry per server that was asked.
	Servers []InviteDelivery `json:"servers,omitempty"`
}

// Refused names the servers that read the invitation and said no.
func (r InviteReport) Refused() []InviteDelivery {
	out := make([]InviteDelivery, 0, len(r.Servers))
	for _, delivery := range r.Servers {
		if delivery.Outcome == "refused" {
			out = append(out, delivery)
		}
	}
	return out
}

// Empty says there is nothing to report: a local invitation, or a relay with no answer yet.
func (r InviteReport) Empty() bool {
	return len(r.Servers) == 0
}

// inviteServer hands the invitation to the invited user's server and says what came back.
// The error it returns is the old shape - the refusal itself - because the caller that only
// wants to know whether the peer took it is still a useful question.
func (s *Service) inviteServer(ctx context.Context, roomID, invitee string) (InviteDelivery, error) {
	server := matrix.DomainOf(invitee)
	delivery := InviteDelivery{Server: server, Outcome: "delivered"}
	transport := s.federationTransport()
	if transport == nil {
		delivery.Outcome = "unreachable"
		delivery.Error = "this server does not speak to other servers"
		return delivery, fmt.Errorf("%s", delivery.Error)
	}
	row, err := s.db.StateRepo.Get(roomID, matrix.TypeMember, invitee)
	if err != nil {
		if persist.IsNotFound(err) {
			message := fmt.Sprintf("this server holds no invite of %s in %s", invitee, roomID)
			delivery.Outcome = "refused"
			delivery.Error = message
			return delivery, fmt.Errorf("%s", message)
		}
		delivery.Outcome = "unreachable"
		delivery.Error = err.Error()
		return delivery, matrix.ErrInternal(err)
	}
	stored, err := s.db.EventRepo.Get(row.EventID)
	if err != nil {
		delivery.Outcome = "unreachable"
		delivery.Error = err.Error()
		return delivery, matrix.ErrInternal(err)
	}
	room, err := s.db.RoomRepo.Get(roomID)
	if err != nil {
		delivery.Outcome = "unreachable"
		delivery.Error = err.Error()
		return delivery, matrix.ErrInternal(err)
	}
	version := RoomVersionOf(room)
	// The room version travels with the invite. A v2 invite event is a v3-format event, and
	// which format the bytes are in is a property of the room, not of the endpoint: a receiving
	// server that is not yet in the room has no copy of the room to read the version from, and
	// without it it cannot say whether the event it is being handed is signed over the old keys
	// or the new ones.
	event, err := transportPDU(stored.JSON, version)
	if err != nil {
		message := fmt.Sprintf("the invite event of %s cannot be prepared: %v", roomID, err)
		delivery.Outcome = "refused"
		delivery.Error = message
		return delivery, fmt.Errorf("%s", message)
	}
	body := matrix.Object{
		"event":             event,
		"invite_room_state": s.inviteStateForPeer(ctx, roomID, invitee),
		"room_version":      version,
	}
	path := fmt.Sprintf("/_matrix/federation/v2/invite/%s/%s",
		url.PathEscape(roomID), url.PathEscape(row.EventID))
	_, v2Err := transport.Put(ctx, server, path, body)
	if v2Err == nil {
		return delivery, nil
	}
	// The v1 endpoint is tried only for a server that does not have v2 at all. Retrying a
	// refusal there would be a second question about a different thing - v1 invites carry no
	// room version, so a server answering one assumes the oldest format, which is why a real
	// refusal of a v11 invite comes back from v1 as `Missing params: ['type', 'depth']`. The
	// first answer is the one an operator needs, so it is the one kept.
	if !isUnrecognized(v2Err) {
		// Whether the peer was there and said no, or was not there at all, is the peer's
		// answer to a question the inviter is entitled to. The invitation itself stands: a
		// room does not unmake a membership because a neighbour is unreachable.
		if peerRefusedTheBytes(v2Err) {
			delivery.Outcome = "refused"
		} else {
			delivery.Outcome = "unreachable"
		}
		delivery.Error = fmt.Sprintf("%s would not take the invite of %s: %v", server, invitee, v2Err)
		return delivery, fmt.Errorf("%s would not take the invite of %s: %w", server, invitee, v2Err)
	}
	path = fmt.Sprintf("/_matrix/federation/v1/invite/%s/%s",
		url.PathEscape(roomID), url.PathEscape(row.EventID))
	if _, fallbackErr := transport.Put(ctx, server, path, body); fallbackErr != nil {
		err = fallbackErr
		if peerRefusedTheBytes(fallbackErr) {
			delivery.Outcome = "refused"
		} else {
			delivery.Outcome = "unreachable"
		}
		delivery.Error = fmt.Sprintf("%s would not take the invite of %s: %v; and the older endpoint: %v",
			server, invitee, v2Err, err)
		return delivery, fmt.Errorf("%s would not take the invite of %s: %v; and the older endpoint: %w",
			server, invitee, v2Err, err)
	}
	return delivery, nil
}

// hasHashes says whether an event arrives with the hashes that make it an event rather than
// a description of one. MSC4311 hands complete events in an invite's state; a peer that
// still sends the older tuples sends nothing like this.
func hasHashes(pdu matrix.Object) bool {
	_, ok := pdu["hashes"].(map[string]any)
	return ok
}

// inviteStateForPeer is the state an inviting server hands to the invited one. MSC4311 asks
// for complete events here rather than the trimmed tuples a client is shown: the invited
// server holds no copy of this room, so an event it cannot hash - a tuple with no hashes,
// signatures, depth or prev_events - is an event it cannot verify, cannot put in a graph,
// and in a room whose id is the hash of its create event, cannot even name the room with.
// Which pieces of state travel is the same choice the client API makes (see inviteStateRows).
func (s *Service) inviteStateForPeer(ctx context.Context, roomID, invitee string) []matrix.Object {
	rows := s.inviteStateRows(ctx, roomID, invitee)
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.EventID)
	}
	if len(ids) == 0 {
		return []matrix.Object{}
	}
	events, err := s.db.EventRepo.GetByIDs(ids)
	if err != nil {
		return nil
	}
	room, err := s.db.RoomRepo.Get(roomID)
	if err != nil {
		return nil
	}
	version := RoomVersionOf(room)
	out := make([]matrix.Object, 0, len(rows))
	for _, row := range rows {
		stored, ok := events[row.EventID]
		if !ok {
			continue
		}
		// MSC4311: the state an invite carries is complete rather than a four-field sketch, and
		// complete means it obeys the room's version - which for version 11 and later is another
		// way of saying it does not name itself.
		pdu, err := transportPDU(stored.JSON, version)
		if err != nil {
			continue
		}
		out = append(out, pdu)
	}
	return out
}

// keepInviteState keeps the state a peer shipped alongside an invite or a knock. A peer that
// follows MSC4311 hands complete events, and a complete event of a room version from 3
// onwards carries no id inside itself - the id is the hash of the event - so hashing is how
// this server gets the name the event will be met by in the room's graph. In a room version
// whose id is the hash of its create event, that is also the only way this server can learn
// the room's id at all before it joins.
func (s *Service) keepInviteState(ctx context.Context, roomID, version string, state []matrix.Object) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, ev := range state {
		id := federation.EventField(ev, "event_id")
		if id == "" && hasHashes(ev) {
			// MSC4311 hands complete events, and a complete event of a room version from 3
			// onwards carries no id inside itself: the id is the hash of the event. Hashing it
			// here is how this server gets the name it will meet again in the room's graph - and
			// in a version whose room id is the hash of its create event, it is the only way this
			// server can learn the room's id at all.
			derived, err := eventcrypto.EventID(ev, version)
			if err != nil {
				log.Printf("federation: the state of the invite of %s carries an event this server cannot hash: %v", roomID, err)
				continue
			}
			id = derived
		}
		if id == "" {
			// A tuple - type, state key, sender, content, with no hashes on it - is not an
			// event this server can name or check, and hashing the tuple would invent an id no
			// server has ever seen for a piece of state whose real event is elsewhere. It is
			// left out, and the join that follows brings the room's own events.
			continue
		}
		if _, err := s.keepCitedState(ev, id, version, roomID); err != nil {
			return err
		}
	}
	return nil
}

// stateListOf reads a list of events out of a federation body, tolerating the empty
// member as well as a missing one.
func stateListOf(body matrix.Object, field string) []matrix.Object {
	raw, ok := body[field]
	if !ok {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]matrix.Object, 0, len(list))
	for _, entry := range list {
		if ev, ok := entry.(matrix.Object); ok {
			out = append(out, ev)
			continue
		}
		if encoded, ok := entry.(map[string]any); ok {
			out = append(out, matrix.MustParseObject(matrix.Encode(encoded)))
		}
	}
	return out
}
