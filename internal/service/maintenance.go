package service

import (
	"context"
	"log"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// Retention windows of the short-lived data the specification gives a lifetime
// to. The client-server spec asks servers to keep to-device messages and
// remembered transaction ids for at least a day, so that is what Lattice keeps.
const (
	ToDeviceLifetime  = 24 * time.Hour
	TxnLifetime       = 24 * time.Hour
	TypingGracePeriod = 30 * time.Second
	// KeyRetention is how long one-time keys and device list changes are kept.
	// Claimed keys have to stay listed long enough that a replayed claim cannot
	// hand the same key out twice, and device list changes must outlive the
	// longest reasonable gap between two syncs.
	KeyRetention = 30 * 24 * time.Hour
	// MaintenancePeriod is how often the housekeeping loop runs by default.
	MaintenancePeriod = time.Minute
)

// MaintenanceReport counts what one housekeeping pass removed.
type MaintenanceReport struct {
	ToDeviceRemoved      int64 `json:"to_device_removed"`
	TxnsRemoved          int64 `json:"transactions_removed"`
	TypingRemoved        int64 `json:"typing_removed"`
	AuthSessionsDropped  int64 `json:"auth_sessions_dropped"`
	KeysRemoved          int64 `json:"one_time_keys_removed"`
	DeviceChangesRemoved int64 `json:"device_list_changes_removed"`
	ReservationsDropped  int64 `json:"media_reservations_dropped"`
	OutboxPruned         int64 `json:"federation_outbox_pruned"`
	OutboxTxnsRetired    int64 `json:"federation_transactions_retired"`
}

// empty reports whether the pass had nothing to do.
func (r MaintenanceReport) empty() bool {
	return r.ToDeviceRemoved == 0 && r.TxnsRemoved == 0 && r.TypingRemoved == 0 &&
		r.AuthSessionsDropped == 0 && r.KeysRemoved == 0 && r.DeviceChangesRemoved == 0 &&
		r.ReservationsDropped == 0 && r.OutboxPruned == 0 && r.OutboxTxnsRetired == 0
}

// RunMaintenance prunes expired to-device messages, forgotten transaction ids
// and stale typing indicators. Typing rows are the tricky ones: a client that
// disappears without saying goodbye leaves a row behind, and sync keeps
// re-sending it to anybody whose sync token predates it.
func (s *Service) RunMaintenance(ctx context.Context) (MaintenanceReport, error) {
	var report MaintenanceReport
	if err := ctx.Err(); err != nil {
		return report, matrix.ErrInternal(err)
	}
	now := s.NowMS()

	expired, err := s.db.ToDeviceRepo.Expire(now - ToDeviceLifetime.Milliseconds())
	if err != nil {
		return report, matrix.ErrInternal(err)
	}
	report.ToDeviceRemoved = expired

	expired, err = s.db.TxnRepo.Expire(now - TxnLifetime.Milliseconds())
	if err != nil {
		return report, matrix.ErrInternal(err)
	}
	report.TxnsRemoved = expired

	expired, err = s.db.TypingRepo.Prune(now, TypingGracePeriod.Milliseconds())
	if err != nil {
		return report, matrix.ErrInternal(err)
	}
	report.TypingRemoved = expired

	// Traffic owed to a peer that does not answer. A horizon is the only thing that keeps
	// this table finite, and [persist.OutboxRepo.Prune] carries the argument for it: a PDU
	// a day late is a PDU the room has moved past, reachable again through the room's
	// graph, while the retry that keeps promising it fills a queue until an operator stops
	// reading it. Zero means the operator chose "deliver or keep", so nothing is dropped.
	if s.outboxAge > 0 {
		expired, err = s.db.OutboxRepo.Prune(now - s.outboxAge.Milliseconds())
		if err != nil {
			return report, matrix.ErrInternal(err)
		}
		report.OutboxPruned = expired
	}
	// Retired whether or not this pass pruned: a transaction whose queue is empty retries
	// a payload no row supports any more, and a leftover from before the horizon existed
	// should not outlive the pass that can see it.
	retired, err := s.db.OutboxRepo.RetireEmptyTransactions()
	if err != nil {
		return report, matrix.ErrInternal(err)
	}
	report.OutboxTxnsRetired = retired

	report.AuthSessionsDropped = s.expireAuthSessions(now)

	expired, err = s.db.OneTimeKeyRepo.Expire(now - KeyRetention.Milliseconds())
	if err != nil {
		return report, matrix.ErrInternal(err)
	}
	report.KeysRemoved = expired

	expired, err = s.db.DeviceListRepo.Expire(now - KeyRetention.Milliseconds())
	if err != nil {
		return report, matrix.ErrInternal(err)
	}
	report.DeviceChangesRemoved = expired

	// Media ids promised to a client that never sent the bytes. The create response
	// advertises a deadline, so dropping them after it keeps a promise rather than
	// breaking one.
	expired, err = s.db.MediaRepo.DeleteReservationsBefore(now - s.reservationWindow.Milliseconds())
	if err != nil {
		return report, matrix.ErrInternal(err)
	}
	report.ReservationsDropped = expired

	return report, nil
}

// StartMaintenance runs RunMaintenance on a ticker until the context is
// cancelled or the returned stop function is called. The stop function waits
// for the loop to finish, which keeps the process free of stray goroutines.
func (s *Service) StartMaintenance(ctx context.Context, period time.Duration) func() {
	// A non-positive interval switches housekeeping off.
	//
	// The pass runs under the caller's context rather than the loop's: stopping
	// maintenance waits for the sweep that is running instead of cutting it short
	// halfway through a deletion, which is what it did before this loop moved here.
	return every(ctx, period, func(context.Context) {
		report, err := s.RunMaintenance(ctx)
		if err != nil {
			log.Printf("maintenance: %v", err)
			return
		}
		if !report.empty() {
			log.Printf("maintenance: dropped %d to-device messages, %d transactions, %d typing rows, "+
				"%d keys, %d device list changes, %d media reservations, "+
				"%d federation queue item(s) older than %s (%d transaction(s) in flight retired with an empty queue)",
				report.ToDeviceRemoved, report.TxnsRemoved, report.TypingRemoved,
				report.KeysRemoved, report.DeviceChangesRemoved, report.ReservationsDropped,
				report.OutboxPruned, s.outboxAge, report.OutboxTxnsRetired)
		}
	})
}
