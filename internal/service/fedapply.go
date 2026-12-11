package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/authcheck"
	"github.com/enimatek-nl/lattice/internal/eventcrypto"
	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"gorm.io/gorm"
)

// The outcomes of judging an arriving event. They are recorded in the receipt row,
// and where the event is kept, beside it.
const (
	// OutcomeStored: the event passed, and the room's state was changed by it.
	OutcomeStored = "stored"
	// OutcomeDuplicate: this server already had the event.
	OutcomeDuplicate = "duplicate"
	// OutcomeSoftFailed: the event is stored and relayed, but this room's current
	// state does not support it, so it changes nothing and no client is told.
	OutcomeSoftFailed = "soft_failed"
	// OutcomeRejected: the event itself was refused. It stays in the receipt row with
	// the reason, and is nowhere else.
	OutcomeRejected = "rejected"
)

// maxAuthChainEvents bounds how many events the auth chain of one arriving event may
// cost. An auth chain is small in practice - a handful of state events and the power
// changes behind them - and an unbounded one is a way for a peer to make this server
// fetch a room.
const maxAuthChainEvents = 64

// maxAuthChainDepth bounds how far down the chain this server walks. Every level is
// another round trip to a peer, and a chain deeper than this is either a room with a
// very unusual history or somebody testing what this server spends.
const maxAuthChainDepth = 4

// applyWorkBudget is how long this server keeps working on an event that arrived, on its
// own clock rather than the delivery request's. The work can mean outbound fetches, and a
// sender that stops waiting is not a reason to abandon a judgement half made - but a
// budget keeps an unreachable peer from occupying a server indefinitely.
const applyWorkBudget = 20 * time.Second

// applyIncomingPDU is the consuming half of the federation queue. The event has
// arrived, and its format, signature and content hash have been judged; now the
// room's own rules decide whether it may be in the room and what it does to the
// room's state when it is.
//
// The specification's remaining checks have two different outcomes, and the
// difference is the whole point of doing them this way:
//
//   - The rules read against the event's own auth chain. A rule that refuses here
//     is a rejection: the event is refused as an event, not as a claim. It stays in
//     the receipt row for the operator and nowhere else - not in the timeline, not
//     in the state, never cited as a parent, never a forward extremity.
//   - The rules read against this room's current state. A rule that refuses here is
//     a soft failure: the event is stored, it is relayed on, and it is hidden from
//     clients and from the state. Tomorrow's state may support it; today's does not.
//
// The chain is checked transitively as well. An arriving event that cites a power
// levels event nobody ever authorised would otherwise be judged by rules the sender
// made up, so every event in the chain is put through the rules against its own
// chain, and the arriving event is refused if any of them fails. That is the
// difference between "the room's rules allowed this" and "the sender says the room's
// rules allowed this".

func (s *Service) applyIncomingPDU(ctx context.Context, pdu matrix.Object, version, peer, eventID string) (string, string, error) {
	roomID := roomOfPDU(pdu, version, "")
	if eventID == "" || roomID == "" {
		return OutcomeRejected, "the event names no id or no room", nil
	}
	// An event that cites an empty id cites nothing. This is refused rather than cleaned because the
	// id lists below feed the auth chain, the graph, the room's place in the DAG and its forward
	// extremities: a `""` in one of them is looked up, missed, and then reported as a parent this
	// server has never seen - a hole no backfill walk can fill and no operator can explain. Found by
	// the fuzz target in this package, whose corpus keeps it red if it returns.
	if fields := emptyCitedIDs(pdu); len(fields) > 0 {
		return OutcomeRejected, fmt.Sprintf("the event cites an empty event id in %s",
			strings.Join(fields, ", ")), nil
	}
	// Applying an event can mean asking the peer that delivered it for the events the
	// chain cites, and a context that belongs to the inbound request has that asking - and
	// the judgement that depends on it - canceled the moment the sender stops waiting for
	// an answer it already has. A delivery is not unmade by the server that made it
	// impatient, so this work runs on its own bounded clock.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), applyWorkBudget)
	defer cancel()
	if _, err := s.db.EventRepo.Get(eventID); err == nil {
		return OutcomeDuplicate, "", nil
	} else if !persist.IsNotFound(err) {
		return "", "", matrix.ErrInternal(err)
	}

	// The id a room version from 3 onwards does not carry inside the event is passed in
	// rather than read back out of it: the id is the hash of the event, and writing it
	// into the event would change what it hashes to. The bytes this server stores stay
	// as they arrived; the copy the rules read names itself.
	named := withEventID(pdu, eventID)
	graph := authcheck.NewGraph(version)
	graph.Add(pduEvent(named))
	// This server's own state goes into the graph first. The events it names are the
	// ones an event in this room is expected to cite, so reading them locally keeps a
	// joined room judgeable without a single fetch; only what the chain cites and this
	// room no longer holds has to be asked for.
	// complete records which events in the graph this server holds in full: an event
	// read from its own database, or fetched and judged from a peer. A state summary
	// says what a room's current state holds and is enough to read a rule against, but
	// it carries no prev_events or auth_events, and is therefore not something a chain
	// can be checked with.
	complete := map[string]bool{eventID: true}
	current, err := s.readCurrentState(roomID, graph, complete)
	if err != nil {
		return "", "", err
	}
	chain, learned, problem := s.gatherAuthChain(ctx, graph, named, peer, complete)
	if problem != "" {
		return OutcomeRejected, problem, nil
	}
	// A chain walk that had to fetch has also taught this server state it did not hold.
	// The second check reads the room's current state, so that state is read again: a rule
	// looked up against the state as it stood before the chain arrived would soft-fail an
	// event this server can now see is authorised.
	if learned {
		if current, err = s.readCurrentState(roomID, graph, complete); err != nil {
			return "", "", err
		}
	}

	event := graph.Lookup(eventID)
	if event == nil {
		return OutcomeRejected, "the event is not in the graph built for it", nil
	}
	// An event that builds on an event this server refused is refused the same way: the
	// branch it stands on is not part of the room, and a peer cannot grow one upwards. This
	// is bounded to events this server *decided* about - a parent that is merely unknown is
	// a gap the question above may yet fill, and refusing for that would refuse a room this
	// server has only been told the state of.
	if refused := s.refusedParents(idsOfPDUList(pdu, "prev_events")); len(refused) > 0 {
		return OutcomeRejected, fmt.Sprintf(
			"the event builds on %d events this room refused: %v", len(refused), refused), nil
	}
	// Check one: the room's rules against the events the arriving event cites as its
	// auth events - including the rule that the set it cites is exactly the set the
	// selection algorithm would name, which is the one that catches a sender picking
	// friendlier rules for itself.
	if problem := authcheck.Check(graph, stateOfAuthIDs(graph, event), event); problem != nil {
		return OutcomeRejected, problem.Error(), nil
	}
	// Check two: the same rules against this room's current state.
	softFailure := ""
	if problem := authcheck.Rules(graph, current, event); problem != nil {
		softFailure = problem.Error()
	}
	if problem := s.authChainIsAuthorised(graph, chain, complete, eventID); problem != "" {
		return OutcomeRejected, problem, nil
	}

	if err := s.storeIncomingPDU(ctx, pdu, eventID, roomID, softFailure, false); err != nil {
		return "", "", err
	}
	if softFailure != "" {
		return OutcomeSoftFailed, softFailure, nil
	}
	return OutcomeStored, "", nil
}

// gatherAuthChain adds the events the arriving event cites, and the events those
// cite, to the graph. Events this server does not have are fetched from the peer
// that delivered the event - a rule read against a half-seen room is not the same
// rule - and each fetched event goes through the same receipt checks as one that was
// pushed here, so a peer cannot launder an unsigned event through an auth-chain
// fetch.
//
// It returns the ids it walked, which is what the transitive check reads: the room's
// current state is in the graph too, but those events are not this event's chain and
// are not checked as if they were. The second answer says whether any of it had to be
// fetched and kept, which is state this server did not have when its current state was
// read.
func (s *Service) gatherAuthChain(ctx context.Context, graph *authcheck.Graph, pdu matrix.Object, peer string, complete map[string]bool) (map[string]bool, bool, string) {
	chain := map[string]bool{}
	learned := false
	want := idsOfPDUList(pdu, "auth_events")
	for depth := 0; depth < maxAuthChainDepth && len(want) > 0; depth++ {
		next := make([]string, 0, len(want))
		for _, id := range want {
			if id == "" || chain[id] {
				continue
			}
			chain[id] = true
			next = append(next, id)
		}
		if len(chain) > maxAuthChainEvents {
			return chain, learned, fmt.Sprintf("the auth chain of the event is larger than %d events", maxAuthChainEvents)
		}
		want = nil
		stored, err := s.db.EventRepo.ListByIDs(next)
		if err != nil {
			return chain, learned, fmt.Sprintf("reading the events the auth chain cites: %v", err)
		}
		found := map[string]bool{}
		for _, row := range stored {
			// A stored event of a room version from 3 onwards carries no id inside itself -
			// the id is the hash of the event, and writing it in would change what it hashes
			// to. The graph keys events by id, so the id has to be put back before the copy
			// is added: an unnamed event is dropped, and the graph then falls back to the
			// state summary of the same event, which carries no prev_events and no
			// auth_events. That looks like an event that cites no auth events, and the room
			// refuses an honest ban over it.
			graph.Add(pduEvent(withEventID(matrix.MustParseObject([]byte(row.JSON)), row.EventID)))
			complete[row.EventID] = true
			found[row.EventID] = true
		}
		for _, id := range next {
			if found[id] {
				want = append(want, graph.Lookup(id).AuthIDs...)
				continue
			}
			// Not held as an event. It may still be held as a summary of the room's
			// state, which is enough to read the rules against and not enough to check
			// the chain with - so it is asked for, and the summary is only used when the
			// peer cannot produce the event itself.
			obj, fetchErr := s.fetchEventFromPeer(ctx, peer, id)
			if fetchErr != nil {
				if summary := graph.Lookup(id); summary != nil {
					want = append(want, summary.AuthIDs...)
					continue
				}
				return chain, learned, fmt.Sprintf("the auth chain cites %s, which %s could not give: %v", id, peer, fetchErr)
			}
			judged, problem := s.judgeFetchedEvent(ctx, obj, graph.Version, peer)
			if problem != "" {
				return chain, learned, problem
			}
			// The peer is asked for one id and has to answer with that event. A room
			// version from 3 onwards does not carry an id inside the event, so what the
			// peer sent is hashed and compared: an event that hashes to something else is
			// not the event that was asked for, whoever sent it.
			if got := federation.EventField(judged, "event_id"); got != "" && got != id {
				return chain, learned, fmt.Sprintf("this server asked %s for %s and was given %s", peer, id, got)
			} else if got == "" {
				derived, err := eventcrypto.EventID(judged, graph.Version)
				if err != nil {
					return chain, learned, fmt.Sprintf("the event %s sent for %s cannot be named: %v", peer, id, err)
				}
				if derived != id {
					return chain, learned, fmt.Sprintf("%s sent an event that hashes to %s when %s was asked for", peer, derived, id)
				}
			}
			graph.Add(pduEvent(withEventID(judged, id)))
			complete[id] = true
			// What a peer hands over as authority is kept, not merely consulted: this
			// server is being told what the room's rules and memberships were, and a room
			// whose state cannot be read is a room whose future events cannot be judged.
			if kept, err := s.keepCitedState(judged, id, graph.Version, roomOfPDU(pdu, graph.Version, "")); err != nil {
				return chain, learned, fmt.Sprintf("keeping an event the auth chain cites: %v", err)
			} else if kept {
				learned = true
			}
			want = append(want, idsOfPDUList(judged, "auth_events")...)
		}
	}
	return chain, learned, ""
}

// keepCitedState holds on to a state event a peer handed over as the authority for an
// event it sent, so that the next event from that room is read against a state this
// server has already been told about. It never overwrites what this server holds: a peer
// citing an old power-level event to authorise something of its own is not announcing
// that the room's rules changed, and this server's idea of a room's state comes from the
// room's graph rather than from whoever mentioned an event first.
//
// Keeping nothing is not neutral either. A server that has never been in a room cannot
// read that room's rules: an invite relayed to it cites the inviter's membership, and
// without that membership the invite reads as one made by somebody who is not in the room
// - true on this server alone, and the reason an honest invite is soft-failed into a
// corner nobody has to look at. The kept event is an outlier: it is state this server can
// consult, and not history it will hand to anybody as its own.
func (s *Service) keepCitedState(pdu matrix.Object, eventID, version, inRoom string) (bool, error) {
	key, isState := pdu["state_key"].(string)
	if !isState {
		return false, nil
	}
	roomID := roomOfPDU(pdu, version, inRoom)
	if roomID == "" {
		// The event names no room, this server is not working in one, and it is not the one
		// event of a room version that hashes room ids which cannot name a room. A state event
		// that cannot be placed in a room is not a piece of anybody's state.
		return false, nil
	}
	typ := federation.EventField(pdu, "type")
	if _, err := s.db.StateRepo.Get(roomID, typ, key); err == nil {
		// The room already describes this piece of its state. Whichever event the room
		// itself resolved is the one that stays.
		return false, nil
	} else if !persist.IsNotFound(err) {
		return false, matrix.ErrInternal(err)
	}
	return s.storeCitedState(pdu, eventID, version, roomID)
}

// signedForm returns the copy of a received PDU this server keeps and serves: the event in
// the form its hash was computed over, which is canonical JSON.
//
// The bytes matter more than the fields. A signature covers one particular string of bytes,
// and a copy rebuilt with Go's marshalling differs from the sender's wherever the content
// holds an ampersand, a less-than or a greater-than: the escape is equivalent JSON and a
// different event, one whose recorded sha256 no longer matches. Senders are required by the
// hashing spec to write canonical JSON, so re-encoding the parsed event reproduces their
// bytes exactly — which is also what the create path and the received-PDU row already do.
func signedForm(pdu matrix.Object) (string, error) {
	raw, err := matrix.CanonicalJSON(pdu)
	if err != nil {
		return "", matrix.ErrInternal(fmt.Errorf("the received event cannot be written in the form it was signed in: %w", err))
	}
	return string(raw), nil
}

// storeCitedState writes an event and the piece of state it is, with the side effects that
// go with them, whether or not the room already holds another event for that piece of state.
// A gap filled by resolution ends here: the room has two claims about one key and the
// resolution named which of them the room holds.
func (s *Service) storeCitedState(pdu matrix.Object, eventID, version, roomID string) (bool, error) {
	key, isState := pdu["state_key"].(string)
	if !isState {
		return false, nil
	}
	stored, err := signedForm(pdu)
	if err != nil {
		return false, err
	}
	typ := federation.EventField(pdu, "type")
	pos := s.nextStreamPos()
	encoded := matrix.Encode(objectOf(pdu, "content"))
	draft := &EventDraft{
		Kind:     "room_event",
		RoomID:   roomID,
		Type:     typ,
		StateKey: &key,
		Sender:   federation.EventField(pdu, "sender"),
		Content:  encoded,
	}
	event := &persist.Event{
		EventID:        eventID,
		RoomID:         roomID,
		StreamPos:      pos,
		Type:           typ,
		Sender:         draft.Sender,
		OriginServerTS: numberField(pdu, "origin_server_ts"),
		Content:        string(encoded),
		Depth:          numberField(pdu, "depth"),
		JSON:           stored,
		PrevEvents:     encodedIDs(idsOfPDUList(pdu, "prev_events")),
		AuthEvents:     encodedIDs(idsOfPDUList(pdu, "auth_events")),
		StateKey:       key,
		IsState:        true,
		NotInTimeline:  true,
	}
	event.RelatesTo, event.RelType = relationOf(encoded)
	err = s.db.Tx(func(tx *gorm.DB) error {
		// The room row comes before its state, because what a state event means is
		// written onto the room: the join rule, the creator, who is in it. A server that
		// first hears of a room from an event somebody cites has no room row at all.
		if err := persist.NewRoomRepo(tx).Create(&persist.Room{
			ID:          roomID,
			RoomVersion: version,
			JoinRule:    matrix.JoinRulesInvite,
		}); err != nil && !persist.IsDuplicate(err) {
			return fmt.Errorf("keep the room a cited event belongs to: %w", err)
		}
		events := persist.NewEventRepo(tx)
		// Counted before the row exists, from the predecessors held at this moment.
		event.TopoPos = topoPosition(events, roomID, idsOfPDUList(pdu, "prev_events"), event.Depth)
		if err := events.Create(event); err != nil && !persist.IsDuplicate(err) {
			return fmt.Errorf("keep the event a room cited: %w", err)
		}
		if err := persist.NewStateRepo(tx).Upsert(&persist.RoomState{
			RoomID:    roomID,
			Type:      typ,
			StateKey:  key,
			EventID:   eventID,
			StreamPos: pos,
			Sender:    event.Sender,
			Content:   event.Content,
		}); err != nil {
			return fmt.Errorf("keep the state a room cited: %w", err)
		}
		// The side effects run, because the point of keeping a membership is that the
		// room knows who is in it. The graph leaves are not touched: an event cited as
		// authority is not a leaf this server should build on.
		if err := s.applySideEffects(tx, draft, event, pos); err != nil {
			log.Printf("federation: the side effects of the cited event %s could not be applied: %v", eventID, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// authChainIsAuthorised puts every event of the chain this server holds in full through
// the room's rules, read against that event's own chain. The event that arrives is left
// out: its caller checks it with the stricter rule set. Events held only as a state
// summary are left out too - there is no chain to check them against, and refusing an
// event because this server stores its own state thinly would be refusing the room.
func (s *Service) authChainIsAuthorised(graph *authcheck.Graph, chain map[string]bool, complete map[string]bool, arriving string) string {
	holes := 0
	for id := range chain {
		if id == arriving || !complete[id] {
			continue
		}
		ev := graph.Lookup(id)
		if ev == nil {
			continue
		}
		// An event that cites no authority of its own is a tell of an invented chain in the
		// versions where every event's set has to hold the room's create event. Room version 12
		// selects no create event at all, and a room's earliest events - the creator's own
		// membership, written before there are levels or memberships to select - then have
		// nothing left to cite, so an empty set there is what the selection algorithm produces
		// rather than a tell. Those rooms are left to the rules below, which read the event
		// against the state it cites and refuse a join that is not one of the room's first.
		if !graph.HashedRoomIDs() && ev.Type != matrix.TypeCreate && len(ev.AuthIDs) == 0 {
			return fmt.Sprintf("the auth chain carries %s, which cites no auth events of its own", id)
		}
		auth := stateOfAuthIDs(graph, ev)
		if len(auth) < len(ev.AuthIDs) {
			// The walk above stops at a bounded depth, so an event this deep in a chain cites
			// authority this server never came by. Reading a rule against a snapshot with holes
			// in it turns "I cannot see a membership" into "nobody holds one", and that refuses
			// an honest event because of how far down a room this server chose to look. The event
			// is left unjudged here; the arriving event is still checked against the set it names
			// itself, which is the level where an invented authority shows up.
			holes++
			continue
		}
		if problem := authcheck.Rules(graph, auth, ev); problem != nil {
			return fmt.Sprintf("the auth chain carries %s, which the rules refuse: %v", id, problem)
		}
	}
	if holes > 0 {
		log.Printf("federation: %d events of the auth chain of %s were left unjudged: this server could not see the whole set each of them cites", holes, arriving)
	}
	return ""
}

// stateOfAuthIDs builds the state snapshot an event's own auth events describe, which
// is what the rules read when the state at the event is not stored.
func stateOfAuthIDs(graph *authcheck.Graph, event *authcheck.Event) authcheck.State {
	state := authcheck.State{}
	for _, id := range event.AuthIDs {
		auth := graph.Lookup(id)
		if auth == nil {
			continue
		}
		state[authcheck.Key{Type: auth.Type, StateKey: authcheck.StateKeyOfString(auth.StateKey)}] = auth.ID
	}
	return state
}

// readCurrentState adds this room's current state to the graph and returns it as the
// snapshot the rules read. The events are added as well, because the rules read the
// content of the state and not only which ids hold it.
func (s *Service) readCurrentState(roomID string, graph *authcheck.Graph, complete map[string]bool) (authcheck.State, error) {
	state, err := stateForAuth(s.db.StateRepo, s.db.EventRepo, roomID, graph)
	if err != nil {
		return nil, err
	}
	// Every event this server read out of its own database is held in full, which is what
	// `complete` records: a state summary can be read against, and a chain cannot.
	for _, id := range state {
		complete[id] = true
	}
	return state, nil
}

// fetchEventFromPeer asks the peer for one event by id. An auth chain is not judgeable
// without the events in it, and the peer that cited an event is the one server that is
// known to have it.
func (s *Service) fetchEventFromPeer(ctx context.Context, peer, eventID string) (matrix.Object, error) {
	transport := s.federationTransport()
	if transport == nil || peer == "" {
		return nil, fmt.Errorf("federation is off, so the event cannot be fetched")
	}
	path := "/_matrix/federation/v1/event/" + url.PathEscape(eventID)
	body, err := transport.Get(ctx, peer, path, nil)
	if err != nil {
		return nil, err
	}
	pdus, _ := body["pdus"].([]any)
	for _, entry := range pdus {
		if pdu, ok := entry.(matrix.Object); ok {
			return pdu, nil
		}
	}
	return nil, fmt.Errorf("%s answered with no event", peer)
}

// judgeFetchedEvent runs an event fetched from a peer through the same receipt checks
// as an event that was pushed at this server, so a peer cannot launder an unsigned or
// tampered event through an auth-chain fetch.
func (s *Service) judgeFetchedEvent(ctx context.Context, pdu matrix.Object, version, peer string) (matrix.Object, string) {
	judged, problem := s.judgeIncomingPDU(ctx, pdu, version)
	if problem != "" {
		return nil, fmt.Sprintf("the auth chain cites an event that %s delivered badly: %s", peer, problem)
	}
	return judged, ""
}

// withEventID returns a copy of a PDU that names itself, for the code that works with
// ids. See [Service.applyIncomingPDU] for why the copy and the stored bytes differ.
func withEventID(pdu matrix.Object, eventID string) matrix.Object {
	if eventID == "" || federation.EventField(pdu, "event_id") != "" {
		return pdu
	}
	named := matrix.Object{}
	for field, value := range pdu {
		named[field] = value
	}
	named["event_id"] = eventID
	return named
}

// roomOfPDU names the room an event belongs to. An event usually says so itself; the one
// event of a room version 12 room that cannot is its create event, because there the room
// id is the hash of that event and an event cannot cite an identifier it defines. For that
// event the room is read back out of the event's own id, and a caller already working in
// the room - a join handed this state over, a peer delivered it for that room - says so.
func roomOfPDU(pdu matrix.Object, version, inRoom string) string {
	if roomID := federation.EventField(pdu, "room_id"); roomID != "" {
		return roomID
	}
	if inRoom != "" {
		return inRoom
	}
	if eventcrypto.UsesHashedRoomIDs(version) {
		if id := federation.EventField(pdu, "event_id"); id != "" {
			if roomID, err := matrix.RoomIDFromEventID(id); err == nil {
				return roomID
			}
		}
	}
	return ""
}

// storeIncomingPDU writes an accepted event to the room: the event itself, its place
// in the graph, and the state and side effects it carries when the rules allowed it.
// A soft-failed event is written and nothing else - that is what makes it a claim the
// room does not currently apply.
// notInTimeline says whether the event belongs to this room's timeline. The state that
// arrives with a join from another server does not: see [persist.Event.NotInTimeline].
func (s *Service) storeIncomingPDU(ctx context.Context, pdu matrix.Object, eventID, forRoom, softFailure string, notInTimeline bool) error {
	roomID := roomOfPDU(pdu, "", forRoom)
	stored, err := signedForm(pdu)
	if err != nil {
		return err
	}
	encoded := matrix.Encode(objectOf(pdu, "content"))
	pos := s.nextStreamPos()
	draft := &EventDraft{
		Kind:    "room_event",
		RoomID:  roomID,
		Type:    federation.EventField(pdu, "type"),
		Sender:  federation.EventField(pdu, "sender"),
		Content: encoded,
	}
	event := &persist.Event{
		EventID:        eventID,
		RoomID:         roomID,
		StreamPos:      pos,
		Type:           draft.Type,
		Sender:         draft.Sender,
		OriginServerTS: numberField(pdu, "origin_server_ts"),
		// MSC4354 stickiness arrives on the PDU, and the start is the earlier of this server's
		// clock and the event's own timestamp: a peer stamping an event a year ahead must not
		// thereby make it sticky for a year.
		StickyExpiresTS: persist.StickyExpiry(s.NowMS(), numberField(pdu, "origin_server_ts"),
			numberField(objectOf(pdu, "sticky"), "duration_ms")),
		Content:       string(encoded),
		Depth:         numberField(pdu, "depth"),
		JSON:          stored,
		PrevEvents:    encodedIDs(idsOfPDUList(pdu, "prev_events")),
		AuthEvents:    encodedIDs(idsOfPDUList(pdu, "auth_events")),
		SoftFailed:    softFailure != "",
		NotInTimeline: notInTimeline,
	}
	if key, ok := pdu["state_key"].(string); ok {
		event.StateKey = key
		event.IsState = true
		draft.StateKey = &key
	}
	event.RelatesTo, event.RelType = relationOf(encoded)

	joined := ""
	err = s.db.Tx(func(tx *gorm.DB) error {
		events := persist.NewEventRepo(tx)
		// Where this belongs in the room is decided now, from the predecessors held at this
		// moment: it is what every timeline read of the room sorts by, and it is what says
		// whether this event is newer than the state it carries.
		event.TopoPos = topoPosition(events, roomID, idsOfPDUList(pdu, "prev_events"), event.Depth)
		if err := events.Create(event); err != nil {
			if persist.IsDuplicate(err) {
				// The event is already here: some other path reached it first - the state a
				// join handed over, an event relayed by a peer, the same delivery twice.
				// The copy on disk wins and the side effects are skipped, because running
				// them again would be a second opinion on state this server has already
				// resolved, and because a join that re-presents an event it already holds is
				// a join that should simply succeed.
				if !notInTimeline {
					// One part of that is worth correcting. The copy on disk may have been
					// kept as an outlier - a join handed this server its own join event as
					// part of the room's state - and this arrival is the event happening here,
					// not somebody's history of it. Outliers are kept out of a client's
					// history, so the room would hold a hole where its own join sits.
					promoted, err := events.PromoteToTimeline(eventID, pos)
					if err != nil {
						return fmt.Errorf("bring the event %s into the timeline: %w", eventID, err)
					}
					// An outlier that becomes a timeline event becomes a leaf too, and the
					// leaves it cited stop being leaves. Skipping that is how a room ends up
					// building new events on branches its own graph walked past: the events
					// handed over by a join are stored without touching the leaves - rightly,
					// as somebody's history is not this server's leaf - and this branch is
					// where such an event starts being one.
					if promoted {
						if err := events.AdvanceForwardExtremities(roomID, idsOfPDUList(pdu, "prev_events"),
							&persist.ForwardExtremity{
								EventID:        eventID,
								Depth:          event.Depth,
								OriginServerTS: event.OriginServerTS,
								TopoPos:        event.TopoPos,
							}); err != nil {
							return fmt.Errorf("advance the graph leaves of %s: %w", eventID, err)
						}
					}
				}
				return nil
			}
			return fmt.Errorf("insert the received event: %w", err)
		}
		if softFailure != "" {
			// Stored, and nothing else: not in the state, not applied to the room, and
			// not a leaf of the graph this server sends from or builds on. A later event
			// may cite it, and that is the point of keeping it.
			return nil
		}
		if event.IsState {
			state := persist.NewStateRepo(tx)
			// An event takes a piece of state when it is newer in the graph than what the room
			// holds for that key - not when it arrived later. A peer handing a room's past over
			// backwards delivers a room's old member events after its new ones, and the last
			// write to arrive would resurrect a member whose leave this server already holds.
			// That resurrection is not cosmetic: the server they left goes back on the room's
			// destination list and stays there, receiving a room nobody on it is in.
			takes, heldAt := stateTakes(state, events, roomID, event)
			if !takes {
				log.Printf("federation: %s/%s of %s arrives at %d in the graph and the room holds %d there: the state stands",
					event.Type, event.StateKey, roomID, event.TopoPos, heldAt)
			} else {
				if err := state.Upsert(&persist.RoomState{
					RoomID:    roomID,
					Type:      event.Type,
					StateKey:  event.StateKey,
					EventID:   event.EventID,
					StreamPos: pos,
					Sender:    event.Sender,
					Content:   event.Content,
				}); err != nil {
					return fmt.Errorf("update the room state: %w", err)
				}
				if err := s.applySideEffects(tx, draft, event, pos); err != nil {
					log.Printf("federation: the side effects of %s could not be applied: %v", event.EventID, err)
				}
				// Only a membership that took is a membership this room gained: an older join
				// arriving after a newer leave must not announce devices for it, because the
				// room it names did not gain a member.
				if event.Type == matrix.TypeMember && event.StateKey != "" && membershipIsJoin(event.Content) {
					joined = event.StateKey
				}
			}
		}
		if event.Type == matrix.TypeRedaction && redactionTargetKnown(events, roomID, event) {
			if err := applyRedaction(tx, event); err != nil {
				log.Printf("federation: %s could not redact its target: %v", event.EventID, err)
			}
		}
		if err := events.AdvanceForwardExtremities(roomID, idsOfPDUList(pdu, "prev_events"), &persist.ForwardExtremity{
			EventID:        event.EventID,
			Depth:          event.Depth,
			OriginServerTS: event.OriginServerTS,
			TopoPos:        event.TopoPos,
		}); err != nil {
			return fmt.Errorf("advance the graph leaves: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if joined != "" {
		s.announceDeviceListsOnJoin(ctx, roomID, joined)
		// The same moment in the other direction: whoever is here already has no change left to
		// announce, so telling the arriving server is the only way they ever appear on it.
		s.pushPresenceToPeers(ctx, roomID)
	}
	return nil
}

// redactionTargetKnown reports whether this server holds the event a redaction names.
// A redaction of an event this server never received is still an authorised event; it
// simply has nothing here to do.
func redactionTargetKnown(events persist.EventRepo, roomID string, redaction *persist.Event) bool {
	var content matrix.RedactionContent
	if err := matrix.DecodeContent(matrix.RawMessage(redaction.Content), &content); err != nil {
		return false
	}
	if content.Redacts == "" {
		return false
	}
	_, err := events.GetInRoom(roomID, content.Redacts)
	return err == nil
}

// pduEvent reads a PDU into the shape the authorization rules read. The id arrays come
// from the PDU because they are part of what the event is, not of what the room looks
// like now.
func pduEvent(pdu matrix.Object) *authcheck.Event {
	event := &authcheck.Event{
		ID:             federation.EventField(pdu, "event_id"),
		RoomID:         federation.EventField(pdu, "room_id"),
		Type:           federation.EventField(pdu, "type"),
		Sender:         federation.EventField(pdu, "sender"),
		OriginServerTS: numberField(pdu, "origin_server_ts"),
		Content:        objectOf(pdu, "content"),
		PrevIDs:        idsOfPDUList(pdu, "prev_events"),
		AuthIDs:        idsOfPDUList(pdu, "auth_events"),
	}
	if key, ok := pdu["state_key"].(string); ok {
		event.StateKey = &key
	}
	if redacts, ok := pdu["redacts"].(string); ok {
		event.Redacts = redacts
	}
	if redacts, ok := event.Content["redacts"].(string); ok {
		event.Redacts = redacts
	}
	return event
}

// objectOf reads an object field of a PDU, defaulting to an empty object.
func objectOf(pdu matrix.Object, field string) matrix.Object {
	if value, ok := pdu[field].(matrix.Object); ok {
		return value
	}
	return matrix.Object{}
}

// idsOfPDUList reads a list of event ids out of a PDU, in either of the two shapes the
// specification allows: a bare id, or the v1/v2 pair of id and origin.
//
// An entry that is empty is not an id and is dropped: every caller treats what comes back as events
// that exist, and passing an empty one on turns a malformed document into a parent nobody can find.
// The judgement refuses such an event outright (see [Service.applyIncomingPDU]); this is the same rule
// for the paths that read a document without judging it, like the prototypes a join or knock is built
// from.
func idsOfPDUList(pdu matrix.Object, field string) []string {
	list, _ := pdu[field].([]any)
	ids := make([]string, 0, len(list))
	for _, entry := range list {
		switch value := entry.(type) {
		case string:
			if value == "" {
				continue
			}
			ids = append(ids, value)
		case []any:
			if len(value) > 0 {
				if id, ok := value[0].(string); ok && id != "" {
					ids = append(ids, id)
				}
			}
		}
	}
	return ids
}

// emptyCitedIDs names the id-list fields of a PDU that hold an entry which is not an id. Each field is
// named once, because the answer is a sentence for the operator and a reason to refuse a peer, not a
// count of keystrokes.
func emptyCitedIDs(pdu matrix.Object) []string {
	var fields []string
	for _, field := range []string{"auth_events", "prev_events", "prev_state"} {
		list, ok := pdu[field].([]any)
		if !ok {
			continue
		}
		for _, entry := range list {
			bare := ""
			switch value := entry.(type) {
			case string:
				bare = value
			case []any:
				if len(value) > 0 {
					bare, _ = value[0].(string)
				}
			}
			if bare == "" {
				fields = append(fields, field)
				break
			}
		}
	}
	return fields
}

// numberField reads an integer field of a PDU.
func numberField(pdu matrix.Object, field string) int64 {
	value, _ := numberFieldOK(pdu, field)
	return value
}

// numberFieldOK reads a number and says whether one was there at all. It is the
// difference between a field that is absent and a field that is answered 0, which
// a plain default cannot tell apart - and 0 is a real timestamp.
func numberFieldOK(pdu matrix.Object, field string) (int64, bool) {
	switch value := pdu[field].(type) {
	case int64:
		return value, true
	case int:
		return int64(value), true
	case float64:
		return int64(value), true
	case json.Number:
		n, err := value.Int64()
		return n, err == nil
	}
	return 0, false
}
