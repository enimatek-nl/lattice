package service

// MSC4140: events a device asks this server to send later.
//
// The feature exists for one thing a client cannot do by itself: keep a promise alive while it is
// not connected. Element's call membership is the case in the field - a client schedules the
// "I have left the call" event an hour ahead and restarts that timer while it is still running, so
// that a phone which dies silently is eventually assumed to have left, and a call does not keep a
// ghost participant for ever. Without these routes the client has no way to say so and the
// homeserver has nothing to keep.
//
// Three rules shape the implementation. A scheduled event belongs to the device that scheduled it,
// so another device cannot cancel it by guessing an id. A scheduled event is validated when it is
// scheduled - "do not store what cannot be sent" - because a client that is told nothing will not
// come back and look. And when the time comes the event goes through the ordinary send path: it is
// an event of this room by this sender, not a privileged one, and the room's rules are what decide
// it.

import (
	"context"
	"log"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// The bounds of a scheduled event. A day is the longest wait this server keeps, which is well
// above what a call needs (an hour) and below the point where "later" means a client that has
// forgotten it asked. The count per user is the answer to one device filling the database with
// promises; a device that wants more is scheduling a different feature.
const (
	MaxDelayedEventDelay    = 24 * time.Hour
	MaxDelayedEventsPerUser = 100

	// delayedEventsPerTick bounds one pass, because a delivery costs the same as a message
	// send and a server with a thousand due events should not spend its whole tick on them.
	delayedEventsPerTick = 50
	// delayedEventRetry is how long a delivery that failed for a reason that may pass waits
	// before it is tried again, and delayedEventMaxTries is when it stops and says so.
	delayedEventRetry    = time.Minute
	delayedEventMaxTries = 5
)

// ScheduleDelayedEvent stores an event to be sent later and hands back the handle the client
// will restart, cancel or send with.
func (s *Service) ScheduleDelayedEvent(ctx context.Context, userID, deviceID, roomID, eventType, txnID string,
	stateKey *string, content matrix.RawMessage, delayMS, stickyMS int64) (string, error) {
	if delayMS <= 0 {
		return "", matrix.ErrInvalidParam("a delayed event needs a delay greater than zero, in milliseconds")
	}
	if delayMS > MaxDelayedEventDelay.Milliseconds() {
		return "", matrix.ErrDelayTooLarge("the requested delay (%dms) exceeds the allowed maximum (%dms)",
			delayMS, MaxDelayedEventDelay.Milliseconds())
	}
	if len(content) == 0 {
		return "", matrix.ErrInvalidParam("a delayed event needs content to send")
	}
	var asObject matrix.Object
	if err := matrix.DecodeContent(content, &asObject); err != nil {
		return "", matrix.ErrInvalidParam("the content of a delayed event has to be a JSON object")
	}
	room, err := s.MustRoom(ctx, roomID)
	if err != nil {
		return "", err
	}
	// A scheduled event that could not be sent now is a promise this server would break in
	// silence, so the room's rules are asked before anything is stored. One kind of event is
	// left out: a person's own membership, which is the event a client schedules when it is
	// not in the room yet, and whose rules are what they are at the moment it is sent.
	schedulesOwnMembership := eventType == matrix.TypeMember && stateKey != nil && *stateKey == userID
	if !schedulesOwnMembership {
		if err := s.RequireSend(ctx, room.ID, userID); err != nil {
			return "", err
		}
	}
	waiting, err := s.db.DelayedRepo.Count(userID)
	if err != nil {
		return "", matrix.ErrInternal(err)
	}
	if waiting >= MaxDelayedEventsPerUser {
		return "", matrix.ErrLimitExceeded(delayedEventRetry.Milliseconds())
	}
	// A retry of the same request is the same promise. Without this, the second PUT a client
	// makes after a lost answer would schedule a second event, and the client holds only the
	// one delay id it was given - so the extra event would be un-cancellable.
	if txnID != "" {
		if existing, err := s.db.DelayedRepo.ByTxn(userID, deviceID, roomID, txnID); err == nil {
			return existing.DelayID, nil
		} else if !persist.IsNotFound(err) {
			return "", matrix.ErrInternal(err)
		}
	}
	delayID, err := persist.NewDelayedEventID()
	if err != nil {
		return "", matrix.ErrInternal(err)
	}
	now := s.NowMS()
	event := &persist.DelayedEvent{
		DelayID:   delayID,
		UserID:    userID,
		DeviceID:  deviceID,
		RoomID:    room.ID,
		EventType: eventType,
		StateKey:  stateKey,
		Content:   string(content),
		TxnID:     txnID,
		DelayMS:   delayMS,
		StickyMS:  stickyMS,
		CreatedTS: now,
		SendTS:    now + delayMS,
	}
	if err := s.db.DelayedRepo.Add(event); err != nil {
		return "", matrix.ErrInternal(err)
	}
	return delayID, nil
}

// DelayedEventInfo is what a client is told about one of its scheduled events.
//
// The shape is the one the clients in this field send their requests against, including the two
// names an earlier revision of the proposal used: `delay` and `running_since` say the same thing
// as `delay_ms` and `delayed_since_ts`, and a client reading the older pair gets nothing at all
// when only the newer one is sent.
func DelayedEventInfo(event *persist.DelayedEvent) matrix.Object {
	info := matrix.Object{
		"delay_id":         event.DelayID,
		"room_id":          event.RoomID,
		"type":             event.EventType,
		"delay_ms":         event.DelayMS,
		"delayed_since_ts": event.CreatedTS,
		"delay":            event.DelayMS,
		"running_since":    event.CreatedTS,
		"status":           event.Status,
	}
	if event.StateKey != nil {
		info["state_key"] = *event.StateKey
	}
	var content matrix.Object
	if err := matrix.DecodeContent([]byte(event.Content), &content); err == nil {
		info["content"] = content
	}
	if event.Failure != "" {
		info["failure"] = event.Failure
	}
	return info
}

// ReadDelayedEvent returns one scheduled event of this user.
func (s *Service) ReadDelayedEvent(ctx context.Context, userID, deviceID, delayID string) (matrix.Object, error) {
	event, err := s.db.DelayedRepo.Get(delayID, userID, deviceID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no delayed event %s is waiting for this user", delayID)
		}
		return nil, matrix.ErrInternal(err)
	}
	return DelayedEventInfo(event), nil
}

// ReadDelayedEvents lists this user's scheduled events, due soonest first.
func (s *Service) ReadDelayedEvents(ctx context.Context, userID, deviceID string) (matrix.Array, error) {
	events, err := s.db.DelayedRepo.List(userID, deviceID)
	if err != nil {
		return nil, matrix.ErrInternal(err)
	}
	out := make(matrix.Array, 0, len(events))
	for _, event := range events {
		out = append(out, DelayedEventInfo(event))
	}
	return out, nil
}

// CancelDelayedEvent takes a scheduled event back, so it is never sent.
func (s *Service) CancelDelayedEvent(ctx context.Context, userID, deviceID, delayID string) error {
	found, err := s.db.DelayedRepo.Cancel(delayID, userID, deviceID)
	if err != nil {
		return matrix.ErrInternal(err)
	}
	if !found {
		return matrix.ErrNotFound("no delayed event %s is waiting for this user", delayID)
	}
	return nil
}

// RestartDelayedEvent runs the timer of a scheduled event again, which is the heartbeat a client
// sends while it is still there. The id does not change: the event is the same promise, only later.
func (s *Service) RestartDelayedEvent(ctx context.Context, userID, deviceID, delayID string) error {
	event, err := s.db.DelayedRepo.Get(delayID, userID, deviceID)
	if err != nil {
		if persist.IsNotFound(err) {
			return matrix.ErrNotFound("no delayed event %s is waiting for this user", delayID)
		}
		return matrix.ErrInternal(err)
	}
	found, err := s.db.DelayedRepo.Restart(delayID, userID, deviceID, s.NowMS()+event.DelayMS)
	if err != nil {
		return matrix.ErrInternal(err)
	}
	if !found {
		return matrix.ErrNotFound("no delayed event %s is waiting for this user", delayID)
	}
	return nil
}

// SendDelayedEventNow sends a scheduled event immediately, which is what a client does when the
// user decides: the call ended, the message was meant for now after all.
func (s *Service) SendDelayedEventNow(ctx context.Context, userID, deviceID, delayID string) (string, error) {
	event, err := s.db.DelayedRepo.Get(delayID, userID, deviceID)
	if err != nil {
		if persist.IsNotFound(err) {
			return "", matrix.ErrNotFound("no delayed event %s is waiting for this user", delayID)
		}
		return "", matrix.ErrInternal(err)
	}
	sent, err := s.deliverDelayedEvent(ctx, event, deviceID)
	if err != nil {
		return "", err
	}
	if err := s.db.DelayedRepo.Finish(event.ID, ""); err != nil {
		return "", matrix.ErrInternal(err)
	}
	return sent, nil
}

// FlushDelayedEvents sends everything whose time has come, and reports how many events went.
func (s *Service) FlushDelayedEvents(ctx context.Context) (int, error) {
	now := s.NowMS()
	due, err := s.db.DelayedRepo.Take(now, delayedEventsPerTick)
	if err != nil {
		return 0, matrix.ErrInternal(err)
	}
	sent := 0
	for _, event := range due {
		if _, err := s.deliverDelayedEvent(ctx, event, event.DeviceID); err != nil {
			// The room refused an event it accepted when it was scheduled, which is the
			// event's own story rather than the queue's: it is said once, and kept.
			if permanentSendProblem(err) || event.Tries+1 >= delayedEventMaxTries {
				if failErr := s.db.DelayedRepo.Finish(event.ID, err.Error()); failErr != nil {
					return sent, matrix.ErrInternal(failErr)
				}
				continue
			}
			if postponeErr := s.db.DelayedRepo.Postpone(event.ID, s.NowMS()+delayedEventRetry.Milliseconds()); postponeErr != nil {
				return sent, matrix.ErrInternal(postponeErr)
			}
			continue
		}
		if err := s.db.DelayedRepo.Finish(event.ID, ""); err != nil {
			return sent, matrix.ErrInternal(err)
		}
		sent++
	}
	return sent, nil
}

// StartDelayedEvents keeps the scheduled events of this server on time.
func (s *Service) StartDelayedEvents(ctx context.Context, period time.Duration) func() {
	// A row left in `sending` belongs to a delivery this process did not finish, because it
	// stopped between claiming the row and retiring it. Asked once, here, where nothing of our
	// own can still be in flight: without it a server that restarted during a call would keep
	// the call's end-of-membership event un-sent for ever, unseen by any listing that only
	// counts what is owed.
	if requeued, err := s.db.DelayedRepo.RequeueSending(); err != nil {
		log.Printf("delayed events: could not reclaim the deliveries left unfinished: %v", err)
	} else if requeued > 0 {
		log.Printf("delayed events: %d scheduled event(s) left unfinished by an earlier run are owed again", requeued)
	}
	return every(ctx, period, func(loopCtx context.Context) {
		if _, err := s.FlushDelayedEvents(loopCtx); err != nil {
			log.Printf("delayed events: %v", err)
		}
	})
}

// deliverDelayedEvent sends one scheduled event through the ordinary path, so the room decides it
// the same way it decides a message typed now.
func (s *Service) deliverDelayedEvent(ctx context.Context, event *persist.DelayedEvent, deviceID string) (string, error) {
	content := matrix.RawMessage(event.Content)
	if event.StateKey != nil {
		sent, err := s.SetRoomState(ctx, event.RoomID, event.UserID, deviceID, event.EventType,
			*event.StateKey, content, "")
		if err != nil {
			return "", err
		}
		return sent.EventID, nil
	}
	sent, err := s.SendRoomEvent(ctx, event.RoomID, event.UserID, deviceID, event.EventType, content, "", event.StickyMS)
	if err != nil {
		return "", err
	}
	return sent.EventID, nil
}

// permanentSendProblem names the refusals that a second attempt answers the same way: the room has
// said this event is not this sender's to send, or it does not exist any more. Everything else -
// a database that is busy, a peer that is not answering the relay - is worth another try.
func permanentSendProblem(err error) bool {
	return matrix.HasCode(err, matrix.ErrCodeForbidden) ||
		matrix.HasCode(err, matrix.ErrCodeNotFound) ||
		matrix.HasCode(err, matrix.ErrCodeInvalidParam)
}
