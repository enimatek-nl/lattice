package service

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Keeping the SFU and the room in step.
//
// Matrix and LiveKit hold the same fact - who is in the call - in two places, and the two
// drift: a client disappears without saying goodbye, a webhook is delivered to a process that
// is not listening, Lattice restarts while a call is up. This file is the three ways back into
// agreement: the SFU's webhook, which is the fast path; the removal that follows a Matrix leave
// or ban, which is the polite one; and a reconcile pass, which is the one that works when the
// other two did not happen.
//
// What all three share is the same question, answered from Matrix state rather than from what
// the SFU believes: does this participant have a live, sticky, joined member event in an open
// slot of a room this server is in?

// LiveKitWebhookEvent is the shape LiveKit POSTs to `webhook.urls`.
//
// The envelope is small and stable: an event name, a room, and for participant events a
// participant. Everything else in it - tracks, quality, metadata - is either not a decision
// this server makes or not worth decoding, and a webhook handler that dies because the SFU
// added a field is a handler that stops enforcing.
type LiveKitWebhookEvent struct {
	Event string `json:"event"`
	ID    string `json:"id"`
	Room  struct {
		SID  string `json:"sid"`
		Name string `json:"name"`
	} `json:"room"`
	Participant struct {
		SID      string `json:"sid"`
		Identity string `json:"identity"`
	} `json:"participant"`
}

// HandleLiveKitWebhook answers one webhook event from the SFU.
//
// `participant_joined` is the one MSC4195 asks a homeserver to act on: the SFU admits anybody
// with a valid token, and a token cannot be revoked on a self-hosted SFU, so the person who was
// removed from the room an hour ago can walk back in with the JWT they still hold. The answer
// is to remove them again, immediately, and to keep tokens short.
//
// The handler is idempotent and tolerant of duplicates by construction: every action is
// derived from current Matrix state, so a delivery repeated or arriving out of order does the
// same thing twice or answers the question now. Both are safe.
func (s *Service) HandleLiveKitWebhook(ctx context.Context, event LiveKitWebhookEvent) error {
	sfu := s.sfu()
	if sfu == nil {
		return fmt.Errorf("no LiveKit SFU is configured")
	}
	switch event.Event {
	case "participant_joined":
		allowed, reason, err := s.liveKitParticipantMayBeHere(ctx, event.Room.Name, event.Participant.Identity)
		if err != nil {
			return err
		}
		if allowed {
			return nil
		}
		log.Printf("livekit: removing %s from the LiveKit room of %s (%s)",
			event.Participant.Identity, event.Room.Name, reason)
		return sfu.removeParticipant(ctx, event.Room.Name, event.Participant.Identity)
	default:
		// room_started, room_finished and participant_left need nothing: the SFU owns those
		// facts, and Matrix state does not change because a socket closed. The reconcile pass
		// is what notices the cases where it should.
		return nil
	}
}

// liveKitParticipantMayBeHere answers the webhook's question from a LiveKit room name and a
// LiveKit identity - neither of which is reversible, so the answer is found by deriving
// identities forward from the room's live memberships and looking for a match.
//
// A room name this server never created is left alone rather than emptied: this server's
// authority covers the Matrix rooms it is in, and a LiveKit room it did not make belongs to a
// decision it was not part of. The line is logged, because it is not something that should be
// happening on an SFU configured for one homeserver.
func (s *Service) liveKitParticipantMayBeHere(ctx context.Context, liveRoom, identity string) (bool, string, error) {
	record, err := s.db.LiveKitRoomRepo.Get(liveRoom)
	if err != nil {
		if persist.IsNotFound(err) {
			return true, "this server did not create that LiveKit room", nil
		}
		return false, "", matrix.ErrInternal(err)
	}
	// The name has to still mean what it said: an identity derived from one slot is not valid
	// in another, and a stale row must not be allowed to grant entry.
	if derived, plainErr := LiveKitRoomName(record.RoomID, record.SlotID); plainErr != nil {
		return false, "", matrix.ErrInternal(plainErr)
	} else if derived != liveRoom {
		return false, "the LiveKit room name does not match the slot this server recorded", nil
	}
	open, reason, slotErr := s.rtcSlotOpen(ctx, record.RoomID, record.SlotID)
	if slotErr != nil {
		return false, "", slotErr
	}
	if !open {
		return false, reason, nil
	}
	events, err := s.db.EventRepo.Sticky(record.RoomID, s.NowMS(), 0, stickySyncLimit)
	if err != nil {
		return false, "", matrix.ErrInternal(err)
	}
	// Newest claim first. [persist.EventRepo.Sticky] answers in stream order, and the claim that
	// counts is the last one written at the state key: read the other way, a claim a later event
	// has already ended - the member who wrote their leave - is the one that answers, and a seat
	// whose call was over keeps its place on the SFU. Measured on 2026-12-06 that way: the room
	// held the leave, the gate honoured the join beneath it.
	for next := len(events) - 1; next >= 0; next-- {
		event := events[next]
		if event.Type != matrix.TypeRTCMember {
			continue
		}
		facts, ok := persist.RTCMemberOf(event.Content)
		// Both sides of this comparison arrived from a client, so both are folded: an event that
		// names the slot under the unstable spelling joins the same slot as one that does not.
		if !ok || CanonicalRTCSlotID(facts.SlotID) != CanonicalRTCSlotID(record.SlotID) || facts.MemberID == "" {
			continue
		}
		candidate, plainErr := LiveKitParticipantIdentity(event.Sender, facts.MemberID)
		if plainErr != nil {
			continue
		}
		if candidate != identity {
			continue
		}
		if facts.Membership != matrix.MembershipJoin {
			return false, fmt.Sprintf("their member event says %q", facts.Membership), nil
		}
		mayStay, joinErr := s.roomJoined(ctx, record.RoomID, event.Sender)
		if joinErr != nil {
			return false, "", joinErr
		}
		if !mayStay {
			return false, "their room membership is no longer join", nil
		}
		return true, "", nil
	}
	// The other dialect, which is the one the clients in this field actually write. Their call
	// membership is an `org.matrix.msc3401.call.member` state event that names no slot, and a
	// server that reads only MSC4143's removes every caller in the room on its next pass - which is
	// exactly the instability that was reported: reconnecting, connection lost, a call waiting for
	// media that never arrives. Measured on the operator's call on 2026-12-05, where this was the
	// reason three participants were removed once a minute.
	legacy, reason, legacyErr := s.legacyCallMemberHere(ctx, record.RoomID, identity)
	if legacyErr != nil {
		return false, "", legacyErr
	}
	if legacy {
		return true, "", nil
	}
	if reason != "" {
		return false, reason, nil
	}
	// Nothing in the room's state names this identity in either dialect, and two very different
	// things lead here. Only one of them is ours to act on:
	//
	//   - a seat this server signed for, whose claim has since ended. Their client left, or wrote
	//     the empty claim that means left, and the token still has minutes to live. Taking the seat
	//     is the whole point of this pass;
	//   - a seat this server never signed for. A LiveKit room is addressable by anybody holding a
	//     token for it, and the standalone LiveKit JWT service beside a Synapse hands those out for
	//     the same SFU, so a deployment can hold a participant whose identity no claim in the room
	//     can derive. Measured on 2026-12-06: exactly such a seat was removed on the next pass, and
	//     the field report was a call whose video ran for a minute and then went black on both
	//     sides. Kicking it does not end their call - the server that signed their token can do
	//     that - it only ends their media and leaves the room churning.
	//
	// A token this server did not sign is not its to revoke. The pass leaves the seat alone and
	// says so, so an operator can see two issuers in one room instead of reading a removal that
	// was never a protection.
	if issued, seatErr := s.seatedLiveKitParticipant(record.Name, identity); seatErr != nil {
		return false, "", seatErr
	} else if !issued {
		log.Printf("livekit: leaving %s in the LiveKit room of %s alone: no token this server signed carries that identity, so the seat belongs to whoever signed it (docs/RTC-PLAN.md: one SFU, one issuer per deployment)",
			identity, record.RoomID)
		return true, "", nil
	}
	return false, "no live m.rtc.member or org.matrix.msc3401.call.member event names that participant", nil
}

// seatedLiveKitParticipant reports whether this server signed a join token carrying that identity
// into that LiveKit room: the difference between a seat it granted and one it merely shares.
func (s *Service) seatedLiveKitParticipant(roomName, identity string) (bool, error) {
	identities, err := s.db.LiveKitSeatRepo.Identities(roomName)
	if err != nil {
		return false, matrix.ErrInternal(err)
	}
	for _, candidate := range identities {
		if candidate == identity {
			return true, nil
		}
	}
	return false, nil
}

// legacyCallMemberHere answers the same question from the pre-MSC4143 membership event, the type
// `org.matrix.msc3401.call.member` at the state key `_<user_id>_<device_id>_m.call`.
//
// What makes a person present here: the event names them, it does not say leave, it has not run past
// the lifetime the client itself claimed (`expires`, four hours in matrix-js-sdk - the legacy flow had
// no other way to end a session whose browser never sent its leave), and their room membership is
// still join. The slot is not asked of the event, because the legacy dialect has no slot: the room's
// own call is the slot, and the caller of this function has already settled the slot.
//
// The identity is matched both ways on purpose. MSC4195 hashes (sender, member id) and this server
// mints tokens that way; the standalone service this server replaces used the member id in the clear,
// and a room where both services handed out tokens therefore holds both kinds of participant. Neither
// is a stranger: the entitlement is the room's state, and both spellings come out of the same event.
func (s *Service) legacyCallMemberHere(ctx context.Context, roomID, identity string) (bool, string, error) {
	claims, err := s.legacyCallClaims(ctx, roomID)
	if err != nil {
		return false, "", err
	}
	for _, claim := range claims {
		if !liveKitIdentityMatches(identity, claim.Sender, claim.Facts.MemberID) {
			continue
		}
		return s.legacyClaimLivesOn(ctx, roomID, claim)
	}
	return false, "", nil
}

// legacyClaimJoins asks the same question in the other shape, the one MSC4143's checks are written
// in: a sender and a member id rather than an SFU identity. It is what makes
// LiveKitParticipantAllowed answer a legacy caller the way the webhook gate does - two answers to
// one question would mean an operator's check contradicting the server's own removals.
func (s *Service) legacyClaimJoins(ctx context.Context, roomID, sender, memberID string) (bool, string, error) {
	claims, err := s.legacyCallClaims(ctx, roomID)
	if err != nil {
		return false, "", err
	}
	for _, claim := range claims {
		if claim.Sender != sender {
			continue
		}
		facts := claim.Facts
		named := facts.MemberID == memberID ||
			(facts.DeviceID != "" && memberID == sender+":"+facts.DeviceID)
		if !named {
			continue
		}
		return s.legacyClaimLivesOn(ctx, roomID, claim)
	}
	return false, "", nil
}

// legacyCallClaim is one room member's claim on a call seat in the pre-MSC4143 dialect.
type legacyCallClaim struct {
	Sender   string
	Facts    *persist.LegacyCallMemberFacts
	SentAtMS int64
}

// legacyCallClaims reads every call membership the room wrote in the legacy dialect.
func (s *Service) legacyCallClaims(ctx context.Context, roomID string) ([]legacyCallClaim, error) {
	if err := ctx.Err(); err != nil {
		return nil, matrix.ErrInternal(err)
	}
	events, err := s.db.StateRepo.Events(roomID, []string{matrix.TypeLegacyCallMember})
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	claims := make([]legacyCallClaim, 0, len(events))
	for _, event := range events {
		facts, ok := persist.LegacyCallMemberOf(event.Sender, string(event.Content))
		if !ok {
			continue
		}
		claims = append(claims, legacyCallClaim{Sender: event.Sender, Facts: facts, SentAtMS: event.OriginServerTS})
	}
	return claims, nil
}

// legacyClaimLivesOn decides what a found claim is worth now: it seats its author unless it says
// leave, has run past the lifetime it claimed, or its author no longer holds room membership.
func (s *Service) legacyClaimLivesOn(ctx context.Context, roomID string, claim legacyCallClaim) (bool, string, error) {
	if claim.Facts.Membership != matrix.MembershipJoin {
		return false, fmt.Sprintf("their call membership event says %q", claim.Facts.Membership), nil
	}
	if claim.Facts.ExpiresMS > 0 && claim.SentAtMS+claim.Facts.ExpiresMS <= s.NowMS() {
		return false, fmt.Sprintf("their call membership event reached the %d ms it claimed", claim.Facts.ExpiresMS), nil
	}
	mayStay, joinErr := s.roomJoined(ctx, roomID, claim.Sender)
	if joinErr != nil {
		return false, "", joinErr
	}
	if !mayStay {
		return false, "their room membership is no longer join", nil
	}
	noteLegacyCallMembership()
	return true, "", nil
}

// The legacy readings of this server are counted, so that dropping one is a decision made on
// evidence rather than on hope. docs/LEGACY.md holds the ledger, and a row there says what a zero
// in this counter has to mean before its reading may go.
var (
	legacyCallMembershipUsed atomic.Int64
	legacyCallMembershipSeen sync.Once
	legacyCallMembershipTold atomic.Int64
)

// noteLegacyCallMembership records that a call seat rests on the legacy claim, says so once per
// process, and says again whenever the count has grown - so an operator reading the log after a day
// of calls can tell whether the clients still need it.
func noteLegacyCallMembership() {
	legacyCallMembershipUsed.Add(1)
	legacyCallMembershipSeen.Do(func() {
		log.Printf("livekit: a call seat rests on the legacy org.matrix.msc3401.call.member claim; this server reads that dialect only until the clients write m.rtc.member (docs/LEGACY.md)")
		legacyCallMembershipTold.Store(legacyCallMembershipUsed.Load())
	})
}

// LegacyCallMembershipUses is that count, for a status endpoint, a test, or an operator asking how
// load-bearing the legacy reading still is.
func LegacyCallMembershipUses() int64 { return legacyCallMembershipUsed.Load() }

// liveKitIdentityMatches says whether an SFU identity was derived from this sender and member id -
// either of the two ways a server in this field derives it.
func liveKitIdentityMatches(identity, sender, memberID string) bool {
	if identity == memberID {
		return true
	}
	derived, err := LiveKitParticipantIdentity(sender, memberID)
	return err == nil && derived == identity
}

// removeLiveKitParticipants takes a person's identities out of every LiveKit room of one Matrix
// room. MSC4195 asks for this on a leave and on a ban.
//
// It runs off the request path: throwing somebody out of a room must not fail because an SFU is
// unreachable, and the removal is not what ends their ability to speak - the room's state does,
// and the webhook plus the reconcile pass finish the job if this call does not.
func (s *Service) removeLiveKitParticipants(ctx context.Context, roomID, sender string) {
	sfu := s.sfu()
	if sfu == nil {
		return
	}
	events, err := s.db.EventRepo.StickyOfSender(roomID, sender, s.NowMS())
	if err != nil || len(events) == 0 {
		return
	}
	done := map[string]bool{}
	for _, event := range events {
		if event.Type != matrix.TypeRTCMember {
			continue
		}
		facts, ok := persist.RTCMemberOf(event.Content)
		if !ok || facts.MemberID == "" {
			continue
		}
		identity, plainErr := LiveKitParticipantIdentity(sender, facts.MemberID)
		if plainErr != nil {
			continue
		}
		liveRoom, plainErr := LiveKitRoomName(roomID, CanonicalRTCSlotID(facts.SlotID))
		if plainErr != nil {
			continue
		}
		if done[liveRoom+identity] {
			continue
		}
		done[liveRoom+identity] = true
		if err := sfu.removeParticipant(ctx, liveRoom, identity); err != nil {
			log.Printf("livekit: could not remove %s from %s after %s left %s: %v",
				identity, liveRoom, sender, roomID, err)
		}
	}
}

// liveKitReconcilePeriod is how often the SFU is asked who is connected.
//
// It is a minute: short enough that a webhook lost to a restart costs a participant a minute
// rather than the rest of their token's hour, and long enough that listing participants is not
// a load an SFU has to be sized for.
const liveKitReconcilePeriod = time.Minute

// stickySyncLimit is MSC4354's suggested cap on the `sticky.events` section, and the same
// ceiling keeps a webhook check from reading a room's whole membership.
const stickySyncLimit = 100

// StartLiveKitReconcile keeps the SFU's participant list in step with Matrix state.
//
// Webhooks are not a durable log. One delivery that lands nowhere is otherwise enough to leave
// somebody connected for the remaining life of their token, and the operator's only clue is
// that a person who left a call can still be heard in it. So the loop asks the SFU who is
// there, compares that with what the rooms say, and removes the ones whose membership, slot or
// stickiness no longer holds. The same pass forgets the LiveKit rooms nobody has asked about in
// a day, which is what keeps this server's ledger the size of the calls in progress.
//
// It runs on the maintenance cadence rather than in the request path, and it never blocks a
// call: an SFU that will not answer costs a log line here, not a homeserver.
func (s *Service) StartLiveKitReconcile(ctx context.Context, period time.Duration) func() {
	if s.livekit == nil {
		return func() {}
	}
	if period <= 0 {
		period = liveKitReconcilePeriod
	}
	// Rows written by a server that took a client's spelling of a slot at face value name a
	// LiveKit room that no longer corresponds to any slot this server honours. Asked here, once,
	// before the loop that would otherwise keep matching those names against live participants
	// and throw them out of a call they are entitled to be in.
	if dropped, repairErr := s.RepairLiveKitSlotNames(ctx); repairErr != nil {
		log.Printf("livekit: the recorded LiveKit rooms could not be checked against the slot names this server honours: %v", repairErr)
	} else if dropped > 0 {
		log.Printf("livekit: %d recorded LiveKit room(s) name a slot spelling this server no longer honours and are forgotten", dropped)
	}
	return every(ctx, period, func(context.Context) {
		removed, forgotten, err := s.reconcileLiveKitRooms(ctx)
		if err != nil {
			log.Printf("livekit: reconcile pass did not finish: %v", err)
			return
		}
		if removed > 0 || forgotten > 0 {
			log.Printf("livekit: reconcile removed %d participant(s) whose Matrix membership had ended and forgot %d finished LiveKit room(s)",
				removed, forgotten)
		}
		if used := legacyCallMembershipUsed.Load(); used > legacyCallMembershipTold.Swap(used) {
			log.Printf("livekit: %d call seat(s) so far rest on the legacy org.matrix.msc3401.call.member claim (docs/LEGACY.md: the count is what says when the reading can go)", used)
		}
	})
}

// ReconcileLiveKitRooms is the loop's body, exported so a test and an operator command can run
// one pass without waiting for a timer.
func (s *Service) ReconcileLiveKitRooms(ctx context.Context) (int, int64, error) {
	return s.reconcileLiveKitRooms(ctx)
}

func (s *Service) reconcileLiveKitRooms(ctx context.Context) (int, int64, error) {
	sfu := s.sfu()
	if sfu == nil {
		return 0, 0, fmt.Errorf("no LiveKit SFU is configured")
	}
	now := s.NowMS()
	// A LiveKit room is only interesting while a token issued into it might still be alive, and
	// a token lives at most an hour - which is also MSC4354's ceiling on the membership that
	// justifies it. Asking about rooms idle longer than that answers nothing.
	records, err := s.db.LiveKitRoomRepo.Active(now-tokenTTLMS(s.livekit), 200)
	if err != nil {
		return 0, 0, matrix.ErrInternal(err)
	}
	removed := 0
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return removed, 0, err
		}
		identities, err := sfu.participants(ctx, record.Name)
		if err != nil {
			// One room the SFU will not answer about says nothing about the others, and nothing
			// here may disturb a call running on a working SFU. Worth recording: a room the SFU no
			// longer has is refused rather than reported empty, so an SFU restart reads as one line
			// per room here - and the rows are forgotten a day after anybody last asked about them,
			// which is what keeps the noise finite.
			log.Printf("livekit: cannot list the participants of %s: %v", record.Name, err)
			continue
		}
		for _, identity := range identities {
			allowed, reason, err := s.liveKitParticipantMayBeHere(ctx, record.Name, identity)
			if err != nil {
				return removed, 0, err
			}
			if allowed {
				continue
			}
			if err := sfu.removeParticipant(ctx, record.Name, identity); err != nil {
				log.Printf("livekit: cannot remove %s from %s (%s): %v", identity, record.Name, reason, err)
				continue
			}
			removed++
			log.Printf("livekit: removed %s from %s: %s", identity, record.Name, reason)
		}
	}
	// Rooms nobody has asked about in a day are finished: the SFU closed them when they emptied,
	// and a name kept past that is only a name that could be matched against a future call. The
	// seats go with them - the ledger's promise is the size of the calls in progress, and that
	// promise was a comment until a live ghost showed what an unforgotten seat row costs a server
	// that later writes it again (tests/compat/livekit_test.go).
	cutoff := now - 24*int64(time.Hour/time.Millisecond)
	if _, err := s.db.LiveKitSeatRepo.ForgetSeat(cutoff); err != nil {
		return removed, 0, matrix.ErrInternal(err)
	}
	forgotten, err := s.db.LiveKitRoomRepo.Forget(cutoff)
	if err != nil {
		return removed, 0, matrix.ErrInternal(err)
	}
	return removed, forgotten, nil
}

// tokenTTLMS is the configured token lifetime in milliseconds, with the default applied. A
// reconcile pass asks about rooms for at least that long, because a token can still be alive for
// all of it.
func tokenTTLMS(cfg *LiveKitConfig) int64 {
	if cfg == nil || cfg.TokenTTL <= 0 {
		return int64(DefaultLiveKitTokenTTL / time.Millisecond)
	}
	return int64(cfg.TokenTTL / time.Millisecond)
}

// RepairLiveKitSlotNames forgets the LiveKit rooms this server recorded under a slot spelling it
// no longer honours, and rewrites the ones whose name is unaffected.
//
// The rows exist because this server once took the slot id a client typed at face value, which
// named a LiveKit room by hashing that spelling. The room it points at is a room nobody can rejoin
// under the slot the room actually holds, and the reconcile pass would keep answering "the room
// holds no m.rtc.slot event for this slot" about the people inside it. The SFU closes an empty room
// on its own, so forgetting the row costs nothing and stops the kicks.
func (s *Service) RepairLiveKitSlotNames(ctx context.Context) (int, error) {
	rows, err := s.db.LiveKitRoomRepo.Active(0, 0)
	if err != nil {
		return 0, err
	}
	dropped := 0
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return dropped, err
		}
		slotID := CanonicalRTCSlotID(row.SlotID)
		if slotID == row.SlotID {
			continue
		}
		derived, plainErr := LiveKitRoomName(row.RoomID, slotID)
		if plainErr != nil {
			return dropped, plainErr
		}
		if derived == row.Name {
			// The name did not depend on the spelling, so the row keeps standing for the same
			// room with its slot written the way this server writes it.
			row.SlotID = slotID
			if touchErr := s.db.LiveKitRoomRepo.Touch(row); touchErr != nil {
				return dropped, touchErr
			}
			continue
		}
		if _, dropErr := s.db.LiveKitRoomRepo.Drop(row.Name); dropErr != nil {
			return dropped, dropErr
		}
		dropped++
	}
	return dropped, nil
}
