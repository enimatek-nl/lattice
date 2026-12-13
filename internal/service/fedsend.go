package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Everything this server owes another server goes through one queue. The queue exists
// because federation traffic cannot be sent inline: the peer may be down, and a local
// user waiting for a slow server across the internet is a user whose message failed for a
// reason that has nothing to do with their homeserver. It also exists because the
// specification's delivery rule is a queue rule: a sender must retry the same transaction
// id and wait for the answer before starting a different transaction to the same server,
// which is only implementable if the unit of work is kept somewhere durable.

// The outbox's timing. A destination that is not reachable is retried with exponential
// backoff from a floor to a ceiling: retrying faster than the floor turns a peer outage
// into a denial of service that this server is administering, and retrying slower than the
// ceiling means a recovered peer sits idle for minutes after it comes back.
const (
	outboxRetryFloor = 5 * time.Second
	// OutboxRetryCeiling is the longest wait this server chooses before asking a peer again -
	// and so the number the queue is measured against at startup: a transaction scheduled out
	// beyond it was put there by something other than the rule below.
	OutboxRetryCeiling = 10 * time.Minute
	// outboxAttemptTimeout bounds one attempt at a transaction. It is shorter than the transport's
	// request timeout on purpose: a peer that is silent rather than refusing still costs a slot,
	// and the queue is meant to come back to it soon rather than after one long wait.
	outboxAttemptTimeout = 10 * time.Second
	// outboxDestinationsPerFlush bounds one pass, so one unreachable peer cannot make
	// a flush run past the lifetime of the request that triggered it.
	outboxDestinationsPerFlush = 16
)

// TypingStatementLifetime bounds how long a typing indicator is worth delivering to a peer.
//
// A typing EDU says "this person is typing", which is true for as long as the client asked it to be
// - thirty seconds is the longest a client may ask for, and the clients in this house ask for ten to
// twenty. A statement delivered after that window is not late news, it is a false one: the peer
// lights an indicator for another window on somebody who put the phone down an hour ago. So the
// statement expires on its own, and what a jammed destination holds is nothing rather than a lie.
const TypingStatementLifetime = time.Minute

// SetFederationTransport hands the service the signed client it uses to talk to peers.
// The transport is built by the API layer because it is configured there, and it takes
// the service as its identity - the pair is a cycle only in construction, never in time:
// the transport sends nothing until a route or the outbox asks it to.
func (s *Service) SetFederationTransport(transport *federation.Transport) {
	s.federationMu.Lock()
	defer s.federationMu.Unlock()
	s.outboxTraffic = transport
}

// federationTransport returns the outbound client, or nil when this server does not
// speak federation.
func (s *Service) federationTransport() *federation.Transport {
	if !s.federationEnabled {
		return nil
	}
	s.federationMu.Lock()
	defer s.federationMu.Unlock()
	return s.outboxTraffic
}

// outboxWanted reports whether traffic should be queued for peers at all. With
// -federation off this server has nobody to talk to, and queueing would be a table of
// rows that can only ever be pruned.
func (s *Service) outboxWanted() bool {
	return s.federationTransport() != nil
}

// destinationsOfRoom lists the servers that have a joined user in a room, which is the
// set a room's events have to reach. This server is left out: it already has the event,
// and a server the room has excluded by ACL is left out too.
//
// The ACL is applied here rather than only on arrival because a room cannot uninvite a
// server that keeps relaying its events: the rule works by every server refusing to carry
// what the room forbids, including the servers that agree with the room.
func (s *Service) destinationsOfRoom(ctx context.Context, roomID string) ([]string, error) {
	members, err := s.db.MembershipRepo.Members(roomID, matrix.MembershipJoin)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	destinations := serverNamesOf(members, s.serverName)
	acl, err := s.roomServerACL(ctx, roomID)
	if err != nil {
		return nil, err
	}
	if len(acl) == 0 {
		return destinations, nil
	}
	allowed := make([]string, 0, len(destinations))
	for _, destination := range destinations {
		if federation.ServerAllowed(acl, destination) {
			allowed = append(allowed, destination)
		}
	}
	return allowed, nil
}

// destinationsOfRoomIgnoringACL is the same list before the room's ACL is applied.
func (s *Service) destinationsOfRoomIgnoringACL(ctx context.Context, roomID string) ([]string, error) {
	members, err := s.db.MembershipRepo.Members(roomID, matrix.MembershipJoin)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	return serverNamesOf(members, s.serverName), nil
}

// roomServerACL reads the m.room.server_acl state of a room, or an empty object when the
// room has none.
func (s *Service) roomServerACL(ctx context.Context, roomID string) (matrix.Object, error) {
	event, err := s.db.StateRepo.Get(roomID, matrix.TypeServerACL, "")
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, nil
		}
		return nil, matrix.ErrInternal(err)
	}
	// The content column holds the content object of the event, which is where the
	// allow and deny lists are.
	content := matrix.Object{}
	if err := json.Unmarshal([]byte(event.Content), &content); err != nil {
		// An ACL that cannot be read is an ACL that cannot be applied. The safe reading
		// of that is to say nothing rather than to let everything through, and to say it
		// loudly enough that an operator notices their room is not being policed.
		log.Printf("federation: the server ACL of %s cannot be read: %v", roomID, err)
		return nil, nil
	}
	return content, nil
}

// destinationsOfUser lists the servers that share a room with a user. Device list updates
// go to exactly those servers, because they are the servers that would otherwise send an
// encrypted message to a device that has been replaced.
//
// A server that shares no room with the user is not told about the user's devices. That is
// the narrower rule the specification allows - it asks for updates to the servers that
// already receive them - and the wider alternative would let any peer that learns a user
// id subscribe to that user's device history.
func (s *Service) destinationsOfUser(ctx context.Context, userID string) ([]string, error) {
	rooms, err := s.db.MembershipRepo.RoomsFor(userID, matrix.MembershipJoin)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	seen := map[string]bool{}
	out := []string{}
	for _, roomID := range rooms {
		destinations, err := s.destinationsOfRoom(ctx, roomID)
		if err != nil {
			return nil, err
		}
		for _, destination := range destinations {
			if destination == matrix.DomainOf(userID) || seen[destination] {
				continue
			}
			seen[destination] = true
			out = append(out, destination)
		}
	}
	return out, nil
}

// serverNamesOf reduces membership rows to the distinct server names in them.
func serverNamesOf(members []*persist.RoomMembership, except string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, member := range members {
		serverName := matrix.DomainOf(member.UserID)
		if serverName == "" || serverName == except || seen[serverName] {
			continue
		}
		seen[serverName] = true
		out = append(out, serverName)
	}
	return out
}

// queueForPeers adds items to the outbox. A failure here is logged rather than returned:
// a local user whose message could not be copied to a peer has sent a message that
// worked, and the room on the other side is this server's problem to repair, not the
// user's to be told about.
func (s *Service) queueForPeers(items ...*persist.OutboxItem) {
	if !s.outboxWanted() || len(items) == 0 {
		return
	}
	stampOutboxItems(items, s.NowMS())
	added, err := s.db.OutboxRepo.Append(items...)
	if err != nil {
		log.Printf("federation: could not queue %d item(s) for peers: %v", len(items), err)
		return
	}
	if added < len(items) {
		log.Printf("federation: %d of %d queued item(s) were already waiting", len(items)-added, len(items))
	}
}

// queueEventForPeers queues a locally created event for every server in its room, in the
// form that room's version defines.
//
// The form matters: room version 3 and later carry no event id in the event, and the
// client-facing copy has one added on the way out. Sending that copy would describe an
// event whose id is part of its own hash.
func (s *Service) queueEventForPeers(ctx context.Context, event *persist.Event, version string) {
	s.queueEventForPeersExcept(ctx, event, version, "")
}

// pushStickyEventsToPeers queues this server's still-live sticky events for the servers in a
// room. MSC4354 requires the push when a server joins; it is called there, and it is safe to
// call whenever a room's membership moves, because the outbox's edge is the event and the
// destination - an event already delivered to a server is not queued a second time, so a
// repeat costs a lookup rather than a transaction.
func (s *Service) pushStickyEventsToPeers(ctx context.Context, roomID string) {
	if !s.outboxWanted() {
		return
	}
	events, err := s.db.EventRepo.StickyFromServer(roomID, s.serverName, s.NowMS())
	if err != nil || len(events) == 0 {
		return
	}
	room, err := s.db.RoomRepo.Get(roomID)
	if err != nil {
		return
	}
	version := RoomVersionOf(room)
	for _, event := range events {
		s.queueEventForPeers(ctx, event, version)
	}
}

// queueEventForPeersExcept relays an event to the servers that share the room, skipping
// one. The server an event arrived from is skipped: relaying an event back to where it
// came from is a round trip that tells that server nothing it did not already know.
func (s *Service) queueEventForPeersExcept(ctx context.Context, event *persist.Event, version, except string) {
	if !s.outboxWanted() || event == nil || event.JSON == "" {
		return
	}
	destinations, err := s.destinationsOfRoom(ctx, event.RoomID)
	if err != nil {
		return
	}
	if event.Type == matrix.TypeMember {
		acl, aclErr := s.roomServerACL(ctx, event.RoomID)
		if aclErr != nil {
			return
		}
		destinations = append(destinations, membershipEventServers(event, acl, s.serverName, destinations)...)
	}
	if event.Type == matrix.TypeServerACL {
		// The ACL itself travels to every server in the room, including the ones it
		// excludes. A ban the banned server is never told about is not a ban: that
		// server keeps relaying the room to everybody else, and the only software that
		// can make it stop is its own.
		withACL, err := s.destinationsOfRoomIgnoringACL(ctx, event.RoomID)
		if err == nil {
			destinations = withACL
		}
	}
	if len(destinations) == 0 {
		return
	}
	pdu, err := transportPDU(event.JSON, version)
	if err != nil {
		log.Printf("federation: the event %s cannot be prepared for peers: %v", event.EventID, err)
		return
	}
	encoded, err := matrix.CanonicalJSON(pdu)
	if err != nil {
		log.Printf("federation: the event %s cannot be encoded for peers: %v", event.EventID, err)
		return
	}
	items := make([]*persist.OutboxItem, 0, len(destinations))
	for _, destination := range destinations {
		if destination == except {
			continue
		}
		items = append(items, &persist.OutboxItem{
			Destination: destination,
			Kind:        "pdu",
			RoomID:      event.RoomID,
			EventID:     event.EventID,
			// The edge is the event and the destination: an event is delivered to a
			// server once, however many rooms and retries carry it there.
			EdgeID:  "pdu:" + destination + ":" + event.EventID,
			Payload: string(encoded),
		})
	}
	s.queueForPeers(items...)
}

// membershipEventServers names the servers a membership event has to reach that the
// room's current membership does not: the server of the user the event is about, and the
// server it was sent from.
//
// This is not a courtesy. A ban, a kick or a leave takes its target out of the room, and
// the destination list is built from the state the event has already changed - so the
// server of the user who just left is no longer a server in the room, and never learns
// why. The consequence is not cosmetic: that server keeps relaying the room's events, and
// its own user keeps being treated as a member by software that was never told otherwise.
func membershipEventServers(event *persist.Event, acl matrix.Object, self string, already []string) []string {
	var out []string
	for _, user := range []string{event.StateKey, event.Sender} {
		server := matrix.DomainOf(user)
		if server == "" || server == self || containsServer(already, server) || containsServer(out, server) {
			continue
		}
		if len(acl) > 0 && !federation.ServerAllowed(acl, server) {
			continue
		}
		out = append(out, server)
	}
	return out
}

// transportPDU renders a stored event as the PDU of its room version.
func transportPDU(stored string, version string) (matrix.Object, error) {
	decoded, err := matrix.DecodeCanonical([]byte(stored))
	if err != nil {
		return nil, fmt.Errorf("the stored event cannot be decoded: %w", err)
	}
	pdu, ok := decoded.(matrix.Object)
	if !ok {
		return nil, fmt.Errorf("the stored event is not an object")
	}
	// Room version 3 and later do not carry an event id in the event: the id is the hash
	// of the event, so an id inside the event would be part of what it hashes to.
	if usesDerivedEventIDs(version) {
		delete(pdu, "event_id")
	}
	return pdu, nil
}

// queueEDUForDestinations queues one ephemeral message for a set of servers.
func (s *Service) queueEDUForDestinations(destinations []string, eduType, edge string, content matrix.Object) {
	if !s.outboxWanted() || len(destinations) == 0 {
		return
	}
	encoded, err := matrix.CanonicalJSON(matrix.Object{"edu_type": eduType, "content": content})
	if err != nil {
		log.Printf("federation: the %s message cannot be encoded: %v", eduType, err)
		return
	}
	items := make([]*persist.OutboxItem, 0, len(destinations))
	for _, destination := range destinations {
		items = append(items, &persist.OutboxItem{
			Destination: destination,
			Kind:        "edu",
			EdgeID:      edgeFor(edge, destination, eduType),
			Payload:     string(encoded),
		})
	}
	s.queueForPeers(items...)
}

// stampOutboxItems fills the two fields a caller does not choose: the time the item entered the
// queue, and an edge id for the items that have no natural identity - which means "no
// de-duplication intended" rather than "this one is never repeated". Every path that writes to the
// outbox goes through here, because an item that enters the queue with no time is, to the age rules
// that read it later, infinitely old.
func stampOutboxItems(items []*persist.OutboxItem, now int64) {
	for _, item := range items {
		if item == nil {
			continue
		}
		if item.CreatedTS == 0 {
			item.CreatedTS = now
		}
		if item.EdgeID == "" {
			item.EdgeID = federation.NewTxnID(time.UnixMilli(item.CreatedTS))
		}
	}
}

// queueStatementForDestinations queues an ephemeral message that describes a state rather than
// something that happened, so each destination holds at most one of them per subject - the newest.
//
// The difference matters only while a peer is unreachable, which is exactly when a queue shows what
// it is for: an event queued ten times has to be delivered ten times, a state queued ten times is
// ten sentences about the same moment, of which the last is true.
func (s *Service) queueStatementForDestinations(destinations []string, eduType, edge string, content matrix.Object) {
	if !s.outboxWanted() || len(destinations) == 0 {
		return
	}
	encoded, err := matrix.CanonicalJSON(matrix.Object{"edu_type": eduType, "content": content})
	if err != nil {
		log.Printf("federation: the %s message cannot be encoded: %v", eduType, err)
		return
	}
	items := make([]*persist.OutboxItem, 0, len(destinations))
	for _, destination := range destinations {
		items = append(items, &persist.OutboxItem{
			Destination: destination,
			Kind:        "edu",
			EdgeID:      edgeFor(edge, destination, eduType),
			Payload:     string(encoded),
		})
	}
	stampOutboxItems(items, s.NowMS())
	if _, err := s.db.OutboxRepo.Replace(items...); err != nil {
		log.Printf("federation: could not queue the %s statement: %v", eduType, err)
	}
}

// edgeFor builds the de-duplication key of an ephemeral message. An empty edge means the
// message has no natural identity - a typing indicator is the same statement whenever it
// is sent - and the caller says so explicitly rather than leaving it to a random id.
func edgeFor(edge, destination, eduType string) string {
	if edge == "" {
		return ""
	}
	return "edu:" + destination + ":" + eduType + ":" + edge
}

// queueTypingForPeers tells the servers in a room that one of this server's users is, or
// is no longer, typing.
func (s *Service) queueTypingForPeers(ctx context.Context, roomID, userID string, typing bool) {
	if !s.outboxWanted() {
		return
	}
	destinations, err := s.destinationsOfRoom(ctx, roomID)
	if err != nil || len(destinations) == 0 {
		return
	}
	// The typing EDU describes a state, so it is queued as one: the newest word about a person in a
	// room replaces the statement that is still waiting for that server. Measured on 2026-12-13 on
	// the live server: 158 `m.typing` items for a single room, addressed to a peer that had not
	// answered for a day, the oldest 23 hours old. Delivered in one burst, every one of them says
	// "typing, right now" - which is how a server that queues faithfully hands out phantom typing
	// indicators. A stop also replaces a start: that is the sentence the peer most needs.
	s.queueStatementForDestinations(destinations, "m.typing", "typing:"+roomID+":"+userID, matrix.Object{
		"room_id": roomID,
		"user_id": userID,
		"typing":  typing,
	})
}

// queueReceiptForPeers tells the servers in a room that one of this server's users read
// an event, in the thread the receipt speaks for.
func (s *Service) queueReceiptForPeers(ctx context.Context, roomID, userID, receiptType, eventID string, ts int64, threadID string) {
	if !s.outboxWanted() || receiptType != ReceiptRead {
		// Only read receipts travel over federation in this server's vocabulary;
		// read markers and the newer receipt types have no EDU of their own yet.
		return
	}
	destinations, err := s.destinationsOfRoom(ctx, roomID)
	if err != nil || len(destinations) == 0 {
		return
	}
	reader := matrix.Object{"ts": ts}
	if threadID != "" {
		reader["thread_id"] = threadID
	}
	// The edge carries the thread, because a receipt moved within a thread is a different
	// statement from the same receipt unthreaded. Two receipts for one event therefore need
	// two edges: on a shared edge the second would overwrite the first in the outbox before
	// it ever reached a peer, and a server that missed the unthreaded receipt cannot put it
	// back the way it was.
	edge := eventID
	if threadID != "" {
		edge = eventID + ":" + threadID
	}
	s.queueEDUForDestinations(destinations, "m.receipt", edge, matrix.Object{
		roomID: matrix.Object{
			receiptType: matrix.Object{
				userID: matrix.Object{
					"data":      reader,
					"event_ids": []any{eventID},
				},
			},
		},
	})
}

// queueToDeviceForPeers forwards a send-to-device message to the servers of the users it
// names. This is the path an Olm handshake takes between two homeservers: without it a
// local device and a remote device can never open a session, and both sides report an
// unreadable conversation.
func (s *Service) queueToDeviceForPeers(ctx context.Context, senderID, senderDevice, eventType, txnID string, messages map[string]map[string]matrix.RawMessage) {
	if !s.outboxWanted() {
		return
	}
	byServer := matrix.Object{}
	for target, byDevice := range messages {
		serverName := matrix.DomainOf(target)
		if serverName == "" || serverName == s.serverName {
			continue
		}
		entries, ok := byServer[serverName].(matrix.Object)
		if !ok {
			entries = matrix.Object{}
			byServer[serverName] = entries
		}
		devices, ok := entries[target].(matrix.Object)
		if !ok {
			devices = matrix.Object{}
			entries[target] = devices
		}
		for device, content := range byDevice {
			if device == "" {
				device = "*"
			}
			body, err := matrix.DecodeCanonical(content)
			if err != nil {
				log.Printf("federation: the %s message for %s is not JSON: %v", eventType, target, err)
				continue
			}
			devices[device] = body
		}
	}
	for serverName, messages := range byServer {
		entries, ok := messages.(matrix.Object)
		if !ok || len(entries) == 0 {
			continue
		}
		// The client's transaction id names the message on the wire, which is what
		// makes a retried PUT /sendToDevice deliver a room key once rather than as many
		// times as the client retried.
		// The edge names the message for de-duplication, and a client's transaction id is only
		// unique within one client session: the same "0", "1", "2" come round for every device
		// and every room. The sender is part of the identity, or two users' messages to the same
		// server cancel each other out.
		s.queueEDUForDestinations([]string{serverName}, "m.direct_to_device", senderID+"|"+txnID, matrix.Object{
			"message_id": txnID,
			"sender":     senderID,
			"type":       eventType,
			"messages":   entries,
		})
	}
}

// queueDeviceListForPeers announces a change to one of this server's users' devices.
//
// Only this server's own users are announced, whoever asked for the announcement: a device
// list belongs to the server whose name is in the user id, and relaying somebody else's
// would attach this server's approval to keys it has no way to check.
//
// destinations says who is told. A device list change goes to every server that shares a
// room with the user; a join names the one server that has just started sharing one, which
// is the difference between telling the server that needs to know and re-telling every
// server that already does.
func (s *Service) queueDeviceListForPeers(ctx context.Context, userID, deviceID string, deleted bool, streamID int64, destinations []string) {
	if !s.outboxWanted() || !s.LocalUser(userID) {
		return
	}
	if len(destinations) == 0 {
		found, err := s.destinationsOfUser(ctx, userID)
		if err != nil {
			return
		}
		destinations = found
	}
	if len(destinations) == 0 {
		return
	}
	// The update is about one device, and `device_id` is Required in it: Synapse pops that key
	// before it looks at anything else, so an update without one is refused outright
	// (KeyError: 'device_id', answered as a 500 for the whole transaction). A whole list that
	// changed is therefore announced a device at a time, which is what queueDeviceListSnapshot
	// does; a user with no devices has nothing to announce and is told nothing.
	if deviceID == "" {
		return
	}
	content := matrix.Object{
		"user_id":   userID,
		"device_id": deviceID,
		"stream_id": streamID,
	}
	if previous, err := s.db.DeviceStreamRepo.Get(userID); err == nil && previous.StreamID > 0 {
		// The EDU names the update it builds on, so a receiver that missed one knows it
		// has to re-query rather than quietly applying a partial picture.
		content["prev_id"] = []any{previous.StreamID}
	}
	if deleted {
		content["deleted"] = true
	} else if deviceID != "" {
		if keys, err := s.db.DeviceKeyRepo.Get(userID, deviceID); err == nil && keys.KeyJSON != "" {
			if object, err := matrix.DecodeCanonical([]byte(keys.KeyJSON)); err == nil {
				content["keys"] = object
			}
		}
		if device, err := s.db.DeviceRepo.Get(userID, deviceID); err == nil && device.DisplayName != "" {
			content["device_display_name"] = device.DisplayName
		}
	}
	if err := s.db.DeviceStreamRepo.Clear(userID, streamID, s.NowMS()); err != nil {
		log.Printf("federation: could not record the device list position of %s: %v", userID, err)
	}
	s.queueEDUForDestinations(destinations, "m.device_list_update", fmt.Sprintf("%s:%d", deviceID, streamID), content)
}

// announceDeviceListsOnJoin pays the federation debt of a join. The specification asks for
// a device list update when a user joins a room that contains servers not already receiving
// updates for that user, and both halves of that matter: the server joining has to hear about
// the device lists already in the room, and the server the user is leaving home from has to
// start telling the room about that user's devices. A client on the far side learns to ask
// for keys it did not know existed only if somebody tells it they exist.
func (s *Service) announceDeviceListsOnJoin(ctx context.Context, roomID, userID string) {
	if !s.outboxWanted() || userID == "" {
		return
	}
	if s.LocalUser(userID) {
		// One of ours just entered a room. Its device list is news to every server there.
		destinations, err := s.destinationsOfRoom(ctx, roomID)
		if err != nil {
			log.Printf("federation: the servers sharing %s are unknown, so the device list of %s stays here: %v", roomID, userID, err)
			return
		}
		s.queueDeviceListSnapshot(ctx, userID, destinations)
		s.deliverQueuedNow(ctx, destinations)
		return
	}
	// A server just joined a room we are in. It has never been told about the device lists of
	// the locals in that room, and it has no way to ask about users it has only just met.
	joiner := matrix.DomainOf(userID)
	members, err := s.db.MembershipRepo.Members(roomID, matrix.MembershipJoin)
	if err != nil {
		log.Printf("federation: the members of %s are unknown, so no device list was announced to %s: %v", roomID, joiner, err)
		return
	}
	for _, member := range members {
		if !s.LocalUser(member.UserID) {
			continue
		}
		s.queueDeviceListSnapshot(ctx, member.UserID, []string{joiner})
	}
	// Deliver now rather than on the timer. This request is the join itself: the peer asked to be
	// told about the room, and its client starts syncing a few milliseconds after the join
	// returns. A device list that leaves on the next tick of the timer arrives after that first
	// sync, so the client is told about the room in one response and about the users in it in a
	// later one - and a client that is working out who to encrypt for has to hold the two apart.
	// A peer that will not answer costs this request its timeout, and the queue still holds the
	// update afterwards.
	s.deliverQueuedNow(ctx, []string{joiner})
}

// deliverQueuedNow puts what is waiting for a destination on the wire, in this request rather
// than on the timer. Failures are logged and left to the queue: the point of sending now is
// promptness, not a different idea of what happens when a peer is not there.
func (s *Service) deliverQueuedNow(ctx context.Context, destinations []string) {
	transport := s.federationTransport()
	if transport == nil {
		return
	}
	for _, destination := range destinations {
		if _, err := s.flushDestination(ctx, transport, destination); err != nil && ctx.Err() == nil {
			log.Printf("federation: delivering to %s: %v", destination, err)
		}
	}
}

// queueDeviceListSnapshot hands a set of servers the whole device list of one of our users,
// one update per device.
//
// A join is not a change to a device list, it is the first time a server is entitled to know
// about one - so there is nothing for a delta to build on, and the list itself goes over. Each
// device gets its own update and its own place in the user's sequence, which is what keeps the
// chain of prev_id values the receiver checks intact.
//
// A user with no devices is announced to nobody. There is no "the whole list changed" form of
// this EDU - the id of the device it describes is Required - and an update without it is refused
// by a strict peer, which is worse than silence: the refusal takes the transaction it travelled
// in down with it.
func (s *Service) queueDeviceListSnapshot(ctx context.Context, userID string, destinations []string) {
	if len(destinations) == 0 {
		return
	}
	// The list is of devices, not of key uploads. A device that has not published keys yet is
	// still a device the user has - it is what a client is before its first key upload - and a
	// peer that is never told about it has no reason to ask, so the user looks like somebody with
	// no devices at all until the first upload happens.
	devices, err := s.db.DeviceRepo.List(userID)
	if err != nil {
		log.Printf("federation: the devices of %s are unknown, so nothing was announced: %v", userID, err)
		return
	}
	for _, device := range devices {
		s.queueDeviceListForPeers(ctx, userID, device.DeviceID, false, int64(s.nextStreamPos()), destinations)
	}
}

// queueSigningKeysForPeers announces new cross-signing keys for one of this server's
// users. The keys are forwarded as the user's own devices uploaded them, signatures and
// all: this server cannot vouch for them and must not change what it cannot vouch for.
func (s *Service) queueSigningKeysForPeers(ctx context.Context, userID string) {
	if !s.outboxWanted() {
		return
	}
	destinations, err := s.destinationsOfUser(ctx, userID)
	if err != nil || len(destinations) == 0 {
		return
	}
	keys, err := s.db.CrossSigningRepo.List(userID)
	if err != nil || len(keys) == 0 {
		return
	}
	content := matrix.Object{"user_id": userID}
	for _, key := range keys {
		object, err := matrix.DecodeCanonical([]byte(key.Data))
		if err != nil {
			continue
		}
		switch key.Usage {
		case "master":
			content["master_key"] = object
		case "self_signing":
			content["self_signing_key"] = object
		case "user_signing":
			content["user_signing_key"] = object
		}
	}
	if len(content) == 1 {
		return
	}
	s.queueEDUForDestinations(destinations, "m.signing_key_update", fmt.Sprintf("%d", s.NowMS()), content)
}

// FederationQueue is what the outbound queue holds, per server, oldest work first.
//
// It exists because the queue is the only place that knows why a room stopped talking to a
// neighbour, and reading it used to mean reading a log: how much is waiting, whether a
// transaction is in flight, how often it has been refused, when it will be asked again, and what
// the peer said the last time it was asked. An operator comparing two servers should not have to
// reconstruct that from lines that scrolled past.
func (s *Service) FederationQueue(ctx context.Context, server string, limit int) ([]persist.OutboxDestination, error) {
	rows, err := s.db.OutboxRepo.States(server, limit)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	return rows, nil
}

// DropFederationDestination throws away what this server still owes ONE peer, and returns a
// receipt. It exists because "retry later" has no end: a destination that stopped answering
// six days ago was still owed 1 541 items after 968 attempts, and the peer it shares them
// with may have been decommissioned outright.
//
// The name has to be spelled out rather than matched loosely. Two destinations in the
// measured queue differed by a few letters, and a drop that took the wrong one loses events
// a live peer was owed. An unknown name is not an error and not silence either: the receipt
// says zero, and `FederationQueue` says what is there.
//
// A zero horizon drops everything queued for that destination.
func (s *Service) DropFederationDestination(ctx context.Context, destination string, olderThan time.Duration) (*persist.OutboxDrop, error) {
	if err := ctx.Err(); err != nil {
		return nil, matrix.ErrInternal(err)
	}
	if destination == "" {
		return nil, matrix.ErrInvalidParam("name the destination to drop, for example peer.example.org")
	}
	before := int64(0)
	if olderThan > 0 {
		before = s.NowMS() - olderThan.Milliseconds()
	}
	drop, err := s.db.OutboxRepo.DropDestination(destination, before)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	return drop, nil
}

// FlushFederationOutbox delivers what is waiting, and reports how many transactions were
// attempted. It is called by the background loop and by an operator or a test that wants
// the queue drained now.
func (s *Service) FlushFederationOutbox(ctx context.Context) (int, error) {
	transport := s.federationTransport()
	if transport == nil {
		return 0, nil
	}
	destinations, err := s.db.OutboxRepo.DueDestinations(s.NowMS(), outboxDestinationsPerFlush)
	if err != nil {
		return 0, matrix.ErrInternal(err)
	}
	if len(destinations) == 0 {
		return 0, nil
	}
	// Destinations are worked on concurrently, and one at a time within each: a peer
	// that is asleep for half a minute must not delay another peer's queue, and the
	// specification's one-outstanding-transaction rule means two transactions to the
	// same server are never in flight together.
	attempted := 0
	var counted sync.Mutex
	var waiting sync.WaitGroup
	for _, destination := range destinations {
		destination := destination
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			sent, err := s.flushDestination(ctx, transport, destination)
			counted.Lock()
			attempted += sent
			counted.Unlock()
			if err != nil && ctx.Err() == nil {
				// A single destination's failure is reported and does not disturb the
				// others: an unreachable peer is a normal state of the internet.
				log.Printf("federation: delivering to %s: %v", destination, err)
			}
		}()
	}
	waiting.Wait()
	return attempted, nil
}

// flushDestination moves one destination's queue forward by a single transaction.
func (s *Service) flushDestination(ctx context.Context, transport *federation.Transport, destination string) (int, error) {
	// Statements whose moment has passed go before anything is packed. A peer that has been quiet
	// for an hour does not want to be told, on the hour, that somebody is typing: the indicator
	// would light for another lifetime on a statement written before the person put the phone down.
	if dropped, err := s.db.OutboxRepo.PruneStaleStatements(s.NowMS() - TypingStatementLifetime.Milliseconds()); err != nil {
		log.Printf("federation: could not look for ephemeral statements that expired: %v", err)
	} else if dropped > 0 {
		log.Printf("federation: %d ephemeral statement(s) went undelivered for longer than they say and "+
			"were dropped", dropped)
	}
	if lock := s.outboxLock(destination); lock != nil {
		// One attempt per destination at a time, from this process: two in-flight
		// transactions to one server would break the ordering the specification asks
		// for, and would make a retry ambiguous about which attempt the answer is for.
		lock.Lock()
		defer lock.Unlock()
	}

	// One attempt gets a shorter bound than an interactive federation query. A peer that has
	// gone quiet without refusing - packets dropped, a container stopped but still named - would
	// otherwise hold this destination for the whole of the request timeout, and the queue's
	// promise is that a recovered peer is retried promptly rather than at the end of one attempt.
	attemptCtx, cancel := context.WithTimeout(ctx, outboxAttemptTimeout)
	defer cancel()

	if outstanding, err := s.db.OutboxRepo.Outstanding(destination); err == nil {
		return s.attemptTransaction(attemptCtx, transport, outstanding)
	} else if !persist.IsNotFound(err) {
		return 0, matrix.ErrInternal(err)
	}

	items, err := s.db.OutboxRepo.NextItems(destination, federation.MaxPDUsPerTransaction, federation.MaxEDUsPerTransaction)
	if err != nil {
		return 0, matrix.ErrInternal(err)
	}
	if len(items) == 0 {
		return 0, nil
	}
	pduList, eduList, ids := packedItems(items)
	txn := &persist.OutboundTxn{
		Destination: destination,
		TxnID:       federation.NewTxnID(time.UnixMilli(s.NowMS())),
		Payload:     string(packedPayload(s.serverName, s.NowMS(), pduList, eduList)),
		Items:       joinIDs(ids),
		PDUs:        len(pduList),
		EDUs:        len(eduList),
		Created:     s.NowMS(),
		NextTry:     s.NowMS(),
	}
	if err := s.db.OutboxRepo.Pack(txn); err != nil {
		return 0, matrix.ErrInternal(err)
	}
	return s.attemptTransaction(attemptCtx, transport, txn)
}

// peerRefusedTheBytes reports that a peer took the transaction in, looked at it, and said no -
// which is not the same thing as a peer that is not there.
//
// A silence keeps the queue waiting: a transport error says nothing about the bytes, and 502, 503,
// 504 and 501 say "come back", which is what the retry does. Anything else at 400 or above is an
// answer about these particular bytes, and asking again asks the same question. That is the
// distinction a live queue needed: a 500 from a peer whose ephemeral handler threw was retried for
// days, and the events behind it never went.
func peerRefusedTheBytes(err error) bool {
	var peerErr *matrix.Error
	if !errors.As(err, &peerErr) {
		return false
	}
	switch peerErr.Status {
	case http.StatusNotImplemented, http.StatusBadGateway, http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return false
	}
	return peerErr.Status >= http.StatusBadRequest
}

// attemptTransaction puts one transaction on the wire and records either the answer or the next
// attempt.
//
// The bytes of a retry are the bytes of the first attempt, which is what lets the receiver's
// transaction log answer a duplicate with the answer it gave before.
func (s *Service) attemptTransaction(ctx context.Context, transport *federation.Transport, txn *persist.OutboundTxn) (int, error) {
	body, err := matrix.DecodeCanonical([]byte(txn.Payload))
	if err != nil {
		return 1, fmt.Errorf("the queued transaction %s cannot be decoded: %w", txn.TxnID, err)
	}
	payload, ok := body.(matrix.Object)
	if !ok {
		return 1, fmt.Errorf("the queued transaction %s is not an object", txn.TxnID)
	}
	// The origin and timestamp of a retry are kept as they were when the transaction was
	// made: a retry is the same request, and a receiver that compares what it answers
	// with what was asked should be able to.
	answer, err := transport.SendTransaction(ctx, txn.Destination, &federation.Transaction{
		TxnID:          txn.TxnID,
		Origin:         payload["origin"].(string),
		OriginServerTS: payloadOriginTS(payload),
		PDUs:           payloadObjects(payload["pdus"]),
		EDUs:           payloadObjects(payload["edus"]),
	})
	if err != nil {
		// A peer that answered has read the bytes and did not take them. Asking again gets the
		// same answer, and for an ephemeral message that is worse than a lost message: the
		// transaction stays outstanding, and one outstanding transaction per destination is
		// what the specification asks a sender to keep - so everything queued behind it waits
		// too. Measured here: three device list updates this server should never have made were
		// refused by a real Synapse for days, and the rooms behind them received nothing.
		//
		// So a refusal costs the ephemeral part and nothing else. Events are kept, because
		// events are the part that has to arrive, and they go again in a transaction of their own.
		if txn.EDUs > 0 && peerRefusedTheBytes(err) {
			dropped, dropErr := s.db.OutboxRepo.DropEphemeral(txn.Destination, txn.TxnID)
			if dropErr != nil {
				log.Printf("federation: %s refused the ephemeral part of a transaction and it "+
					"could not be dropped: %v", txn.Destination, dropErr)
			} else if dropped > 0 {
				log.Printf("federation: %s would not take %d ephemeral message(s); %d event(s) "+
					"kept for another attempt: %v", txn.Destination, dropped, txn.PDUs, err)
				return 1, nil
			}
		}
		delay := OutboxRetryDelay(txn.Tries)
		if markErr := s.db.OutboxRepo.Retry(txn.Destination, txn.TxnID, s.NowMS()+delay.Milliseconds(), truncate(err.Error(), 255)); markErr != nil {
			log.Printf("federation: could not record the retry of %s to %s: %v", txn.TxnID, txn.Destination, markErr)
		} else {
			// Named at the moment it happens, because this is the only point at which the
			// queue's promise - "it will be sent later" - is being kept or broken, and an
			// operator looking at a room that is missing messages needs the attempt, the
			// destination and the wait, not a count that says nothing was sent.
			log.Printf("federation: %s is not answering, transaction %s (%d PDU(s), %d EDU(s)) retried in %dms: %v",
				txn.Destination, txn.TxnID, txn.PDUs, txn.EDUs, delay.Milliseconds(), err)
		}
		return 1, err
	}
	// A per-event problem is not a transport failure: the transaction arrived, was
	// understood, and the peer said what it did with each event. Retrying it would be
	// wrong - the answer is the same every time - and staying silent would leave an
	// operator with a room that is missing messages and no trace of why.
	for eventID, result := range answer {
		if result.Error == "" {
			continue
		}
		// Which event it is and whose event it was are named, because the two look very
		// different from an operator's side. An event this server made being refused is
		// about this server; an event made elsewhere and relayed through here is about the
		// peer that made it, the room's history, and how strict the refusing server is
		// about relays - and the reason alone cannot tell them apart.
		made := "an event this server did not make"
		if event, err := s.db.EventRepo.Get(eventID); err == nil && event.Sender != "" {
			if matrix.DomainOf(event.Sender) == s.serverName {
				made = "sent by " + event.Sender
			} else {
				made = "relayed from " + event.Sender
			}
		}
		log.Printf("federation: %s refused %s (%s): %s", txn.Destination, eventID, made, result.Error)
	}
	if err := s.db.OutboxRepo.Acknowledge(txn.Destination, txn.TxnID); err != nil {
		return 1, matrix.ErrInternal(err)
	}
	return 1, nil
}

// OutboxRetryDelay is how long a destination that has failed `tries` attempts in a row
// is left alone before the next one: doubling from five seconds up to a ceiling of ten
// minutes, with up to a quarter of that taken off at random. Servers that all lose the
// same peer come back in step without that jitter, and a fleet of homeservers retrying
// one recovering server in the same second is an outage the recovering server causes
// itself.
//
// The jitter is subtracted, and measured in the unit of the delay it shaves. This used
// to draw a random number in nanoseconds and subtract it as milliseconds, which moved
// the next attempt up to four years into the past: the backoff never engaged, a dead
// server was due on every flush, and because a flush takes a fixed number of
// destinations ordered by oldest work, five servers that will never answer again
// occupied every slot - so a message for a server that was alive was never sent.
func OutboxRetryDelay(tries int) time.Duration {
	delay := outboxRetryFloor
	for i := 0; i < tries && delay < OutboxRetryCeiling; i++ {
		delay *= 2
	}
	if delay > OutboxRetryCeiling {
		delay = OutboxRetryCeiling
	}
	if jitter := delay / 4; jitter > 0 {
		if n, err := rand.Int(rand.Reader, big.NewInt(int64(jitter))); err == nil {
			delay -= time.Duration(n.Int64())
		}
	}
	return delay
}

// StartFederationOutbox drains the outbox on a timer until the context is cancelled or
// the returned stop function is called.
func (s *Service) StartFederationOutbox(ctx context.Context, period time.Duration) func() {
	if !s.outboxWanted() {
		return func() {}
	}
	return every(ctx, period, func(loopCtx context.Context) {
		if _, err := s.FlushFederationOutbox(loopCtx); err != nil {
			log.Printf("federation: flushing the outbox: %v", err)
		}
	})
}

// outboxLock keeps one attempt per destination in flight within this process.
func (s *Service) outboxLock(destination string) *sync.Mutex {
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	if s.outboxLocks == nil {
		s.outboxLocks = map[string]*sync.Mutex{}
	}
	lock, ok := s.outboxLocks[destination]
	if !ok {
		lock = &sync.Mutex{}
		s.outboxLocks[destination] = lock
	}
	return lock
}

// packedItems sorts queued items into the two lists a transaction carries, keeping the
// ids of the items the transaction covers.
func packedItems(items []*persist.OutboxItem) (pdus, edus matrix.Array, ids []uint) {
	pdus = matrix.Array{}
	edus = matrix.Array{}
	for _, item := range items {
		body, err := matrix.DecodeCanonical([]byte(item.Payload))
		if err != nil {
			log.Printf("federation: dropping a queued %s for %s that cannot be decoded: %v",
				item.Kind, item.Destination, err)
			continue
		}
		if item.Kind == "pdu" {
			pdus = append(pdus, body)
		} else {
			edus = append(edus, body)
		}
		ids = append(ids, item.ID)
	}
	return pdus, edus, ids
}

// packedPayload renders the transaction body for the wire.
func packedPayload(serverName string, now int64, pdus, edus matrix.Array) []byte {
	body := matrix.Object{
		// The origin is this server - the same name the signature is made by. A
		// transaction whose body names somebody else is refused by the receiver, and
		// naming the *destination* here is the easy mistake, since the destination is the
		// value at hand when the row was written.
		"origin":           serverName,
		"origin_server_ts": now,
		"pdus":             pdus,
	}
	if len(edus) > 0 {
		body["edus"] = edus
	}
	encoded, err := matrix.CanonicalJSON(body)
	if err != nil {
		return []byte(`{"pdus":[]}`)
	}
	return encoded
}

// joinIDs renders item ids for storage.
func joinIDs(ids []uint) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, fmt.Sprint(id))
	}
	return strings.Join(parts, ",")
}

// payloadObjects reads an array of objects out of a stored transaction.
func payloadObjects(value any) []matrix.Object {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]matrix.Object, 0, len(list))
	for _, entry := range list {
		if object, ok := entry.(matrix.Object); ok {
			out = append(out, object)
		} else if asMap, mapOK := entry.(map[string]any); mapOK {
			out = append(out, asMap)
		}
	}
	return out
}

// payloadOriginTS reads the timestamp of a stored transaction, or of an event decoded
// from a peer: JSON numbers arrive as float64 unless the decoder was told otherwise,
// and a timestamp read as nothing at all is worse than a late one.
func payloadOriginTS(payload matrix.Object) int64 {
	switch typed := payload["origin_server_ts"].(type) {
	case int64:
		return typed
	case float64:
		return int64(typed)
	case json.Number:
		value, err := typed.Int64()
		if err == nil {
			return value
		}
	}
	return 0
}

// truncate shortens a message for a column.
func truncate(message string, limit int) string {
	if len(message) <= limit {
		return message
	}
	return message[:limit]
}
