package service

import (
	"log"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// Presence is derived from activity, not from a message a client chooses to send.
//
// The field existed and did nothing of the kind: it reported whatever a `PUT
// /presence/{user}/status` had last said, and a client that never touches an availability button
// never sends one. The result on a server people had just moved to was that everybody in every
// room looked offline - including the person reading the room list themselves. Synapse derives
// presence from request activity, so Lattice does the same, and takes its three intervals from
// Synapse's own configuration defaults so one room behaves the same on both servers.
const (
	// presenceOnlineTimeout is how long an account counts as online after the last request
	// (Synapse `presence.sync_online_timeout`, 60 s).
	presenceOnlineTimeout = 60_000
	// presenceIdleTimeout is how long it counts as unavailable after that
	// (Synapse `presence.idle_timeout`, 5 min).
	presenceIdleTimeout = 5 * 60_000
	// presenceWriteGranularity is the shortest distance between two writes of the same
	// account's activity (Synapse `presence.last_active_granularity`, 30 s). Without it a
	// server with a few hundred clients syncing every thirty seconds would spend its writes
	// on nothing else.
	presenceWriteGranularity = 30_000
)

// RecordActivity notes that this server just saw an authenticated request from an account. It is
// called from the authentication wrapper, so every endpoint that knows who is asking keeps the
// account present, `/sync` above all: a client holding a long poll is a client that is there.
//
// The write is throttled in memory rather than by asking the database, and a failure is logged
// rather than returned: presence is a courtesy, and a request must not fail because the clock
// could not be written.
func (s *Service) RecordActivity(userID string) {
	if userID == "" {
		return
	}
	now := s.NowMS()
	if last, seen := s.presenceSeen.Load(userID); seen && now-last.(int64) < presenceWriteGranularity {
		return
	}
	s.presenceSeen.Store(userID, now)
	if err := s.db.PresenceRepo.Touch(userID, now); err != nil {
		log.Printf("presence: could not record activity for %s: %v", userID, err)
	}
}

// PresenceAnswer builds the body of `GET /presence/{userId}/status` from what is stored, at the
// given moment. It is a function of its inputs so the timeouts can be tested at the second
// instead of by waiting through them.
//
// A state the account set by hand is honoured, but it can only ever lower the answer, never
// raise it: someone who chose "unavailable" and then kept typing stays unavailable, and someone
// who chose "online" and then closed the laptop does not stay online forever.
func PresenceAnswer(record *persist.Presence, nowMS int64) matrix.Object {
	lastMS := int64(0)
	if record != nil {
		lastMS = record.LastActiveMS
	}
	state := "offline"
	if lastMS > 0 {
		switch age := nowMS - lastMS; {
		case age <= presenceOnlineTimeout:
			state = "online"
		case age <= presenceIdleTimeout:
			state = "unavailable"
		}
	}
	if record != nil && record.Presence != "" && presenceRank(record.Presence) < presenceRank(state) {
		state = record.Presence
	}

	out := matrix.Object{
		"presence":         state,
		"currently_active": lastMS > 0 && nowMS-lastMS <= presenceOnlineTimeout,
	}
	// The age is reported in units of the write granularity: the stored moment is only that
	// accurate to begin with, and a client shown 41 782 ms reads a precision the server never
	// had. An account this server has never seen has no age to report, and the specification
	// makes the field conditional for exactly that reason - inventing 0 would say "a moment ago".
	if lastMS > 0 {
		out["last_active_ago"] = ((nowMS - lastMS) / presenceWriteGranularity) * presenceWriteGranularity
	}
	if record != nil && record.StatusMsg != "" {
		out["status_msg"] = record.StatusMsg
	}
	return out
}

// presenceRank orders the three states by how present they claim to be, so the lesser of a
// stated one and a measured one can be taken.
func presenceRank(state string) int {
	switch state {
	case "online":
		return 2
	case "unavailable":
		return 1
	default:
		return 0
	}
}
