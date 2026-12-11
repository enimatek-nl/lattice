package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"gorm.io/gorm"
)

// EventDraft describes an event that should be appended to a room.
type EventDraft struct {
	RoomID   string
	Type     string
	StateKey *string
	Sender   string
	Content  matrix.RawMessage
	// TxnID makes the append idempotent for a client transaction. It is only
	// consulted for non-state events sent through SendRoomEvent.
	TxnID string
	// DeviceID is the device TxnID belongs to. It travels with the transaction so the reads
	// can hand the note back to the device that wrote it - and only to that device.
	DeviceID string
	// Kind distinguishes the transaction namespaces of the txn log.
	Kind string
	// StickyDurationMS makes the event sticky for that many milliseconds under MSC4354. It is
	// the `sticky_duration_ms` a client puts on the send endpoint; what lands in the PDU is a
	// top-level `sticky` object, and what lands in the row is the moment the stickiness ends.
	// Zero leaves the event an ordinary one.
	StickyDurationMS int64
	// prebuilt carries an event that was built, hashed, signed and named outside this
	// call. Only a room version 12 create event needs it: such an event names the room it
	// creates by its own hash, so it has to exist before the room row that would let it be
	// appended does.
	prebuilt *pdu
}

// StateKeyOf returns a pointer to a state key, ready for use in an
// [EventDraft].
func StateKeyOf(key string) *string { return &key }

// AppendResult carries the outcome of appending an event.
type AppendResult struct {
	Event     *persist.Event
	PrevBatch uint64
}

// AppendEvent persists an event, updates the current state of the room when the
// event is a state event, keeps the membership table in step with
// m.room.member events and wakes long polling sync calls.
//
// All writes happen in one transaction so a room never observes an event
// without its state change.
func (s *Service) AppendEvent(ctx context.Context, draft *EventDraft) (*persist.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if draft.Type == "" {
		return nil, matrix.ErrInvalidRequest("event type is required")
	}
	if draft.Sender == "" {
		return nil, matrix.ErrForbidden("sender is required")
	}
	content := draft.Content
	if len(content) == 0 {
		content = matrix.RawMessage("{}")
	}

	var created *persist.Event

	// The room version decides the shape of every event in the room, and it is needed
	// after the transaction too: a peer receives the event in the form its room version
	// defines, not the form this server stores for clients.
	version := ""
	// The position is taken inside the attempt, not before it: a retry has to arrive with a number
	// nobody has used in the meantime, and reusing the one that just collided would collide again.
	store := func() error {
		pos := s.nextStreamPos()
		return s.db.Tx(func(tx *gorm.DB) error {
			rooms := persist.NewRoomRepo(tx)
			room, err := rooms.Get(draft.RoomID)
			if err != nil {
				if persist.IsNotFound(err) {
					return matrix.ErrNotFound("no such room %s", draft.RoomID)
				}
				return matrix.ErrInternal(err)
			}

			// The event is first built and signed in the form the room version defines,
			// because its id depends on that form: in room version 3 and later the id is a
			// hash over the event including the events it cites and the hash that covers
			// its content. Doing this inside the transaction is what keeps the cited events
			// the ones that were current when the event was made.
			originServerTS := s.NowMS()
			version = RoomVersionOf(room)
			packet := draft.prebuilt
			if packet == nil {
				built, err := s.BuildPDU(ctx, tx, draft, version, originServerTS)
				if err != nil {
					return err
				}
				packet = built
				if err := s.SignAndIdentify(ctx, packet); err != nil {
					return err
				}
			}
			// The room's rules are asked about this event the same way they are asked about an
			// event arriving from a peer, before anything of it is written.
			if err := s.judgeLocalEvent(ctx, tx, draft.RoomID, version, packet); err != nil {
				return err
			}

			events := persist.NewEventRepo(tx)
			event := &persist.Event{
				EventID:        packet.eventID,
				RoomID:         draft.RoomID,
				StreamPos:      pos,
				Type:           draft.Type,
				Sender:         draft.Sender,
				OriginServerTS: originServerTS,
				Content:        string(content),
				Depth:          depthOf(packet),
				JSON:           packet.encoded,
				PrevEvents:     encodedIDs(packet.prevIDs),
				AuthEvents:     encodedIDs(packet.authIDs),
			}
			if draft.StateKey != nil {
				event.StateKey = *draft.StateKey
				event.IsState = true
			}
			// An event made here is received here, so the two timestamps MSC4354 takes the lesser
			// of are the same one, and the clamp to an hour happens inside the helper.
			event.StickyExpiresTS = persist.StickyExpiry(originServerTS, originServerTS, draft.StickyDurationMS)
			event.RelatesTo, event.RelType = relationOf(content)
			// An event made here cites the room's own leaves, so its place in the graph is counted
			// from them like any other: the depth this server wrote for it is a claim its peers may
			// or may not believe, and the position is what the room's timelines are read in.
			event.TopoPos = topoPosition(events, draft.RoomID, packet.prevIDs, event.Depth)
			if err := events.Create(event); err != nil {
				return fmt.Errorf("insert event at position %d: %w", pos, err)
			}

			if draft.StateKey != nil {
				state := persist.NewStateRepo(tx)
				if err := state.Upsert(&persist.RoomState{
					RoomID:    draft.RoomID,
					Type:      draft.Type,
					StateKey:  *draft.StateKey,
					EventID:   event.EventID,
					StreamPos: pos,
					Sender:    draft.Sender,
					Content:   event.Content,
				}); err != nil {
					return fmt.Errorf("update room state: %w", err)
				}
				if err := s.applySideEffects(tx, draft, event, pos); err != nil {
					return err
				}
			}
			// Redaction is the one message event with a side effect: it strips the
			// event it points at, whichever way the redaction was appended.
			if draft.Type == matrix.TypeRedaction {
				if err := applyRedaction(tx, event); err != nil {
					return err
				}
			}
			// The new event takes the place of the leaves it cited: a graph whose leaves
			// are never retired grows a fork for every concurrent send.
			if err := events.AdvanceForwardExtremities(draft.RoomID, packet.prevIDs, &persist.ForwardExtremity{
				EventID:        event.EventID,
				Depth:          event.Depth,
				OriginServerTS: event.OriginServerTS,
				TopoPos:        event.TopoPos,
			}); err != nil {
				return fmt.Errorf("advance the graph leaves: %w", err)
			}

			if draft.TxnID != "" {
				txn := persist.NewTxnRepo(tx)
				if err := txn.Set(&persist.Txn{
					UserID:    draft.Sender,
					Kind:      txnKind(draft.Kind),
					RoomID:    draft.RoomID,
					TxnID:     draft.TxnID,
					DeviceID:  draft.DeviceID,
					EventID:   event.EventID,
					StreamPos: pos,
					SentTS:    event.OriginServerTS,
				}); err != nil {
					return fmt.Errorf("record transaction: %w", err)
				}
			}
			created = event
			return nil
		})
	}

	err := store()
	if err != nil && persist.IsDuplicate(err) && s.healStreamPos() {
		// The position this attempt took was already used by a writer outside this process - an
		// import run against a live database, a restore, a second server sharing one file. One more
		// attempt from the healed counter is the difference between a message that lands and a 500
		// that nobody in a client can explain. It runs once: a conflict that the counter was not
		// behind is an event id already present, and repeating it would only repeat the error.
		err = store()
	}
	if err != nil {
		return nil, err
	}

	s.Notify()
	if draft.Type == matrix.TypeMember && draft.StateKey != nil && membershipIsJoin(created.Content) {
		// The room gained a server, or a server gained a user, and either way somebody has
		// to be told that a device list exists they cannot ask about yet.
		s.announceDeviceListsOnJoin(ctx, draft.RoomID, *draft.StateKey)
	}
	// The event goes to the peers that share the room through the outbox, not from this
	// call: a peer that is unreachable must not make a local message fail, and the
	// specification's transaction rules make the unit of delivery a queued batch rather
	// than an event.
	s.queueEventForPeers(ctx, created, version)
	if draft.Type == matrix.TypeMember && draft.StateKey != nil {
		if membershipIsJoin(created.Content) {
			// MSC4354: when a new server joins a room, the servers already in it owe it all of
			// their own unexpired sticky events. Nothing else carries them - they are message
			// events, so state resolution never mentions them - and the case that breaks without
			// this is the one sticky events exist for: somebody joining a room where a call is
			// already running, and being shown an empty call.
			s.pushStickyEventsToPeers(ctx, draft.RoomID)
			// And the same for presence: whoever is already there when a server arrives has no
			// change left to announce, so without this push they read offline on that server until
			// they happen to do something.
			s.pushPresenceToPeers(ctx, draft.RoomID)
		} else if s.LiveKitEnabled() {
			// MSC4195: a leave or a ban takes the person's LiveKit identities with it. Off this
			// request, because an SFU that will not answer must not make a room's own state
			// change fail - and the webhook re-check and the reconcile pass are what make the
			// removal stick on a self-hosted SFU, which cannot revoke the token in their pocket.
			go func(roomID, sender string) {
				defer func() {
					if recovered := recover(); recovered != nil {
						log.Printf("livekit: removing the participants of %s after they left %s panicked: %v", sender, roomID, recovered)
					}
				}()
				callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), liveKitSFUTimeout)
				defer cancel()
				s.removeLiveKitParticipants(callCtx, roomID, sender)
			}(draft.RoomID, *draft.StateKey)
		}
	}
	if err := s.notifyParticipants(ctx, draft.RoomID, created); err != nil {
		log.Printf("push rule evaluation for %s failed: %v", created.EventID, err)
	}
	return created, nil
}

// membershipIsJoin reports whether the content of an m.room.member event says join.
func membershipIsJoin(content string) bool {
	decoded, err := matrix.DecodeMemberContent(matrix.RawMessage(content))
	return err == nil && decoded.Membership == matrix.MembershipJoin
}

// applySideEffects keeps derived tables in sync with special state event
// types inside the enclosing transaction.
func (s *Service) applySideEffects(tx *gorm.DB, draft *EventDraft, event *persist.Event, pos uint64) error {
	switch draft.Type {
	case matrix.TypeMember:
		content, err := matrix.DecodeMemberContent(matrix.RawMessage(event.Content))
		if err != nil {
			return fmt.Errorf("decode member content: %w", err)
		}
		members := persist.NewMembershipRepo(tx)
		if err := members.Set(&persist.RoomMembership{
			RoomID:     draft.RoomID,
			UserID:     *draft.StateKey,
			Membership: content.Membership,
			EventID:    event.EventID,
			SentTS:     event.OriginServerTS,
		}); err != nil {
			return fmt.Errorf("update membership: %w", err)
		}
		if content.Membership == matrix.MembershipJoin {
			// A join is a device list appearing. Whoever applied it, the local clients of
			// this room have to learn that somebody's devices may exist that they have never
			// queried - which is what the device_lists section of a sync is for. The change is
			// stamped with the join's own stream position so that a client resuming from
			// before the join sees it without this server having to wake anything.
			if err := persist.NewDeviceListRepo(tx).Append(&persist.DeviceListChange{
				UserID:    *draft.StateKey,
				Kind:      persist.DeviceListChanged,
				StreamPos: int64(pos),
				TS:        event.OriginServerTS,
			}); err != nil {
				return fmt.Errorf("record the device list change of a join: %w", err)
			}
			// A join is also the moment two sets of people start sharing a room, which is the
			// moment the presence of everyone in it becomes news to everyone else in it. Stamped
			// with the join's own position, so a client resuming from before the join reads it
			// without anything having to wake it.
			if matrix.DomainOf(*draft.StateKey) == s.serverName {
				if err := announcePresenceJoinOf(tx, draft.RoomID, *draft.StateKey, pos, s.NowMS()); err != nil {
					return fmt.Errorf("announce the presence of a join: %w", err)
				}
			}
		}
	case matrix.TypeJoinRules:
		var content matrix.JoinRulesContent
		if err := matrix.DecodeContent(matrix.RawMessage(event.Content), &content); err != nil {
			return fmt.Errorf("decode join rules: %w", err)
		}
		rooms := persist.NewRoomRepo(tx)
		room, err := rooms.Get(draft.RoomID)
		if err != nil {
			return err
		}
		room.JoinRule = content.JoinRule
		if err := rooms.Save(room); err != nil {
			return fmt.Errorf("update join rule: %w", err)
		}
	case matrix.TypeCreate:
		// The creator's membership is recorded when the room is created; what is
		// recorded here is the creator itself, which a room joined from another server
		// learns from the create event rather than from having made the room.
		var content matrix.CreateContent
		if err := matrix.DecodeContent(matrix.RawMessage(event.Content), &content); err == nil && content.Creator != "" {
			rooms := persist.NewRoomRepo(tx)
			if room, err := rooms.Get(draft.RoomID); err == nil && room.Creator == "" {
				room.Creator = content.Creator
				if err := rooms.Save(room); err != nil {
					return fmt.Errorf("record the room's creator: %w", err)
				}
			}
		}
	}
	return nil
}

// applyRedaction strips the event an m.room.redaction points at, inside the
// transaction that appended the redaction. Clients may send redaction events
// through PUT /send, so the effect cannot live in the /redact handler.
func applyRedaction(tx *gorm.DB, redaction *persist.Event) error {
	var content matrix.RedactionContent
	if err := matrix.DecodeContent(matrix.RawMessage(redaction.Content), &content); err != nil {
		return fmt.Errorf("decode redaction content: %w", err)
	}
	if content.Redacts == "" {
		return nil
	}
	events := persist.NewEventRepo(tx)
	target, err := events.GetInRoom(redaction.RoomID, content.Redacts)
	if err != nil {
		if persist.IsNotFound(err) {
			return matrix.ErrNotFound("no event %s in room %s", content.Redacts, redaction.RoomID)
		}
		return err
	}
	if target.Type == matrix.TypeCreate || target.Type == matrix.TypeMember ||
		target.Type == matrix.TypeRedaction {
		return matrix.ErrForbidden("cannot redact %s events", target.Type)
	}
	if target.Redacted {
		return nil
	}
	evidence := redaction.Matrix()
	evidence.RoomID = ""
	evidence.Unsigned = nil
	if _, err := events.MarkRedacted(target.EventID, content.Reason, string(matrix.Encode(evidence))); err != nil {
		return fmt.Errorf("redact %s: %w", target.EventID, err)
	}
	return nil
}

// txnKind defaults an empty transaction kind.
func txnKind(kind string) string {
	if kind == "" {
		return "room_event"
	}
	return kind
}

// replayTxn returns the event a client transaction id already produced. ok
// is false when the id is unknown; a stored transaction whose event has gone
// missing counts as unknown too, so the request is processed normally. Only a
// real repository failure returns an error.
func (s *Service) replayTxn(sender, kind, roomID, txnID string) (*persist.Event, bool, error) {
	if txnID == "" {
		return nil, false, nil
	}
	existing, err := s.db.TxnRepo.Get(sender, txnKind(kind), roomID, txnID)
	if persist.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, matrix.ErrInternal(err)
	}
	stored, err := s.db.EventRepo.Get(existing.EventID)
	if err != nil {
		return nil, false, nil
	}
	return stored, true, nil
}

// relationOf extracts the (event id, relation type) pair of an m.relates_to
// content block. Thread and annotation relations are stored directly; legacy
// in-reply-to relations are normalised onto the same columns.
func relationOf(content matrix.RawMessage) (eventID, relType string) {
	var parsed struct {
		RelatesTo *struct {
			EventID   string `json:"event_id"`
			RelType   string `json:"rel_type"`
			InReplyTo *struct {
				EventID string `json:"event_id"`
			} `json:"m.in_reply_to"`
		} `json:"m.relates_to"`
	}
	if err := json.Unmarshal(content, &parsed); err != nil || parsed.RelatesTo == nil {
		return "", ""
	}
	if parsed.RelatesTo.RelType != "" {
		return parsed.RelatesTo.EventID, parsed.RelatesTo.RelType
	}
	if parsed.RelatesTo.InReplyTo != nil {
		return parsed.RelatesTo.InReplyTo.EventID, "m.in_reply_to"
	}
	return "", ""
}

// SendRoomEvent appends a message-like event, honouring the client
// transaction id so retries return the original event. The device that asked
// is recorded with it, because the transaction id is that device's note and
// the reads give it back to nobody else.
// SendRoomEvent appends a message event. stickyDurationMS is MSC4354's `sticky_duration_ms`,
// 0 for an event that is not sticky; the same rules the MSC states are applied there.
func (s *Service) SendRoomEvent(ctx context.Context, roomID, sender, deviceID, typ string, content matrix.RawMessage, txnID string, stickyDurationMS int64) (*persist.Event, error) {
	if event, replayed, err := s.replayTxn(sender, "room_event", roomID, txnID); err != nil {
		return nil, err
	} else if replayed {
		return event, nil
	}
	if err := s.RequireSend(ctx, roomID, sender); err != nil {
		return nil, err
	}
	return s.AppendEvent(ctx, &EventDraft{
		RoomID:           roomID,
		Type:             typ,
		Sender:           sender,
		DeviceID:         deviceID,
		Content:          content,
		TxnID:            txnID,
		Kind:             "room_event",
		StickyDurationMS: stickyDurationMS,
	})
}

// SetRoomState appends a state event, honouring the optional transaction id
// used for idempotent PUT /state requests.
func (s *Service) SetRoomState(ctx context.Context, roomID, sender, deviceID, typ, stateKey string, content matrix.RawMessage, txnID string) (*persist.Event, error) {
	if event, replayed, err := s.replayTxn(sender, "state", roomID, txnID); err != nil {
		return nil, err
	} else if replayed {
		return event, nil
	}
	if err := s.RequireSend(ctx, roomID, sender); err != nil {
		return nil, err
	}
	if err := s.RequireState(ctx, roomID, sender, typ); err != nil {
		return nil, err
	}
	if err := s.validateStateEvent(ctx, roomID, sender, typ, stateKey, content); err != nil {
		return nil, err
	}
	// Writing the state the room already has is not a second statement about the room,
	// and answering it with a new event would let a client that saved twice - or retried
	// after losing the answer - push the room's history forward with copies of one
	// decision. Membership is left out on purpose: re-joining has to be a new event even
	// when its content matches, because what changed is the graph, not the content.
	if existing, same := s.unchangedState(roomID, typ, stateKey, sender, content); same {
		return existing, nil
	}
	return s.AppendEvent(ctx, &EventDraft{
		RoomID:   roomID,
		Type:     typ,
		StateKey: StateKeyOf(stateKey),
		Sender:   sender,
		DeviceID: deviceID,
		Content:  content,
		TxnID:    txnID,
		Kind:     "state",
	})
}

// transactionsFor hands a device back the transaction ids it wrote itself.
//
// `unsigned.transaction_id` is not information about the room; it is the reader's own note
// about a send it made, which is how a client that lost the answer to PUT /send recognises the
// event it is now looking at. So it is looked up per reader - by user *and* device, in one
// query for the whole page - and it is written on nothing else. A reader whose device is empty
// (a server-internal read, a session that has been logged out) is simply not handed notes, and
// events the device did not send keep the unsigned block they already had.
func (s *Service) transactionsFor(userID, deviceID string, events []matrix.Event) error {
	if deviceID == "" || len(events) == 0 {
		return nil
	}
	ids := make([]string, 0, len(events))
	for _, event := range events {
		// A note can only be about a send this user made, so events written by anybody else are
		// not so much refused as never asked about - which is also what keeps the query small in
		// a room where the reader mostly listens.
		if event.Sender != userID {
			continue
		}
		ids = append(ids, event.ID)
	}
	written, err := s.db.TxnRepo.ForSender(userID, deviceID, ids)
	if err != nil {
		return matrix.ErrInternal(err)
	}
	for i, event := range events {
		txnID, ok := written[event.ID]
		if !ok || txnID == "" {
			continue
		}
		if events[i].Unsigned == nil {
			events[i].Unsigned = matrix.Object{}
		}
		events[i].Unsigned["transaction_id"] = txnID
	}
	return nil
}

// unchangedState reports whether the state a client is about to write is the state the
// room already holds: same type, same state key, same sender, and content that is equal
// once canonicalised, so a reordered object or a different number spelling is still the
// same statement. The event it names is returned so the caller can answer with it.
func (s *Service) unchangedState(roomID, typ, stateKey, sender string, content matrix.RawMessage) (*persist.Event, bool) {
	if typ == matrix.TypeMember || typ == matrix.TypeCreate {
		return nil, false
	}
	row, err := s.db.StateRepo.Get(roomID, typ, stateKey)
	if err != nil || row.Sender != sender {
		return nil, false
	}
	var wanted, held any
	if err := json.Unmarshal(content, &wanted); err != nil {
		return nil, false
	}
	if err := json.Unmarshal([]byte(row.Content), &held); err != nil {
		return nil, false
	}
	wantedJSON, err := matrix.CanonicalJSON(wanted)
	if err != nil {
		return nil, false
	}
	heldJSON, err := matrix.CanonicalJSON(held)
	if err != nil || !bytes.Equal(wantedJSON, heldJSON) {
		return nil, false
	}
	existing, err := s.db.EventRepo.GetInRoom(roomID, row.EventID)
	if err != nil {
		return nil, false
	}
	return existing, true
}

// RedactEvent appends an m.room.redaction event and strips the target event.
func (s *Service) RedactEvent(ctx context.Context, roomID, sender, targetEventID, reason, txnID string) (*persist.Event, error) {
	if event, replayed, err := s.replayTxn(sender, "redaction", roomID, txnID); err != nil {
		return nil, err
	} else if replayed {
		return event, nil
	}
	if err := s.RequireSend(ctx, roomID, sender); err != nil {
		return nil, err
	}
	target, err := s.db.EventRepo.GetInRoom(roomID, targetEventID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no such event %s", targetEventID)
		}
		return nil, matrix.ErrInternal(err)
	}
	if target.Type == matrix.TypeCreate || target.Type == matrix.TypeMember ||
		target.Type == matrix.TypeRedaction {
		return nil, matrix.ErrForbidden("cannot redact %s events", target.Type)
	}
	if target.Redacted {
		// The event carries no content left to strip, so the request has no
		// target any more.
		return nil, matrix.ErrNotFound("event %s is already redacted", targetEventID)
	}
	if target.Sender != sender && !s.Allow(ctx, roomID, sender, "redact", 50) {
		return nil, matrix.ErrForbidden("insufficient power level to redact this event")
	}

	content := matrix.Encode(matrix.RedactionContent{Reason: reason, Redacts: targetEventID})
	event, err := s.AppendEvent(ctx, &EventDraft{
		RoomID:  roomID,
		Type:    matrix.TypeRedaction,
		Sender:  sender,
		Content: content,
		TxnID:   txnID,
		Kind:    "redaction",
	})
	if err != nil {
		return nil, err
	}
	// The redaction itself did the stripping: AppendEvent applies the effect of
	// an m.room.redaction inside the transaction that stored it.
	return event, nil
}
