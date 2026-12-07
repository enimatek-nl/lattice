package service

import (
	"context"
	"log"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// TypingExpiryPeriod is how often the server looks for typing indicators whose own timeout lapsed.
// Clients ask for twenty to thirty seconds and the sweep costs one indexed query, so twice a second
// bounds how long a wrong picture can survive to the timeout plus this period. The alternative -
// waiting for the next write in the room to notice - means a quiet room keeps its phantom typer for
// as long as it stays quiet, which is the common case: someone typed, then put the phone down.
const TypingExpiryPeriod = 2 * time.Second

// ExpireTyping takes down the typing indicators whose timeout lapsed and announces that those people
// stopped.
//
// The announcement is the whole point. Reading already filters expired states, so a client that syncs
// from scratch sees nobody typing. What has no way to recover is a client that synced *while* the
// indicator was up: its token is past the only write that ever mentioned that person, and a room's
// typing is re-sent when the room's typing *changed* - so unless the expiry is itself a write with a
// position of its own, that client keeps showing "is typing" until somebody reloads the app. Synapse
// solves it with a timer per typing key; here it is one sweep that writes, wakes the waiting long
// polls, and tells the peers.
//
// Only this server's own users are announced to the peers of a room. A typing state of somebody
// else's account is recorded here because a peer told us about it, and that peer gave it its lifetime
// and sweeps it itself. Saying "they stopped" on their behalf would be us vouching for a person we do
// not hold; the row still lapses here, so our own reads stop listing them either way.
func (s *Service) ExpireTyping(ctx context.Context) int {
	rows, err := s.db.TypingRepo.Expire(s.NowMS(), s.nextStreamPos())
	if err != nil {
		log.Printf("typing: could not look for indicators that timed out: %v", err)
		return 0
	}
	if len(rows) == 0 {
		return 0
	}
	for _, row := range rows {
		if matrix.DomainOf(row.UserID) != s.serverName {
			continue
		}
		s.queueTypingForPeers(ctx, row.RoomID, row.UserID, false)
	}
	// The long polls that are open right now are exactly the readers that would otherwise keep the
	// indicator, so they are woken rather than left to their own timeout.
	s.Notify()
	return len(rows)
}

// StartTypingExpiry runs ExpireTyping on a period. A non-positive period falls back to
// [TypingExpiryPeriod] rather than switching the sweep off: unlike a delivery loop, switching this
// one off does not merely delay something, it leaves indicators up forever.
func (s *Service) StartTypingExpiry(ctx context.Context, period time.Duration) func() {
	if period <= 0 {
		period = TypingExpiryPeriod
	}
	return every(ctx, period, func(loopCtx context.Context) { s.ExpireTyping(loopCtx) })
}
