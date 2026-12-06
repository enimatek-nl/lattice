package service

import (
	"log"
	"sync"
	"sync/atomic"
)

// Carried batch tokens: the one thing a migration leaves in the client.
//
// An account that was imported without being logged in again still holds the position the old server
// gave it. Its next /sync names that token, this server cannot read it, and the specification's answer
// is M_UNKNOWN_POS - which the specification also says a client acts on by dropping the token and
// syncing from the start.
//
// That only works if the client implements it. Measured in matrix-js-sdk's src/sync.ts (develop,
// 2026-12-06): the word M_UNKNOWN_POS does not appear anywhere in that file. An error there increments
// failedSyncCount, starts keep-alives, and after three of them puts the client in SyncState.Error -
// retrying with the same token forever. Element Web did exactly that on the day matrix.enimatek.nl
// moved here, while the sliding-sync path (Element X, matrix-rust-sdk pull 1193) restarts transparently
// and worked. So the rule lives here, where it can be counted and dropped, instead of in every client
// that has to be patched first.
//
// What the rule is: a client position this server cannot read is answered as if the parameter had not
// been sent, which is what the client would have done itself one round trip later. It costs one full
// sync per device, because every response carries a position of this server and the client stores it.
//
// What it deliberately does not do: it cannot tell "the token of the server this one replaced" from
// "a token that was mangled in transit", because both are unreadable and a batch token is opaque. That
// is why it is a counted row in the legacy ledger (L8) with a flag to turn it off, and why the log line
// names the token it could not read.
//
// Turning it off is -carried-pos reject (LATTICE_CARRIED_POS=reject): every such token answers
// M_UNKNOWN_POS again, which is the letter of the specification.

// carriedPositionUses counts positions answered as absent since this process started.
var carriedPositionUses atomic.Int64

// carriedPositionSeen keeps one log line per distinct token, so a client polling every thirty seconds
// with the same unreadable token cannot fill a journal.
var (
	carriedPositionMu    sync.Mutex
	carriedPositionSeen  = map[string]struct{}{}
	carriedPositionLimit = 512
)

// CarriedPositionUses is the counter behind ledger row L8.
func CarriedPositionUses() int64 { return carriedPositionUses.Load() }

// PositionOf reads a client-supplied batch position.
//
// An empty token is `absent`, as it always was. A readable token is the position it names. An
// unreadable one is the token of a server this one replaced: with the rule on it reads as `absent` and
// is counted, with the rule off it is the M_UNKNOWN_POS error ParseToken returns.
//
// `absent` is what the endpoint means by "the client named no place": zero for a sync (the start of
// the stream) and zero for a window (no bound, so a backward page starts at the newest event). It is
// the same answer the endpoint already gives when the parameter is missing, which is the whole point -
// the client would have made this request itself one round trip later. A position *above* the newest
// row was tried first and is wrong: `pos < StreamPos()` excludes the newest event itself.
func (s *Service) PositionOf(token string, absent uint64) (uint64, error) {
	if token == "" {
		return absent, nil
	}
	pos, err := s.ParseToken(token)
	if err == nil {
		return pos, nil
	}
	if s.carriedPosRejected {
		return 0, err
	}
	carriedPositionUses.Add(1)
	carriedPositionMu.Lock()
	if _, done := carriedPositionSeen[token]; !done {
		if len(carriedPositionSeen) < carriedPositionLimit {
			carriedPositionSeen[token] = struct{}{}
		}
		carriedPositionMu.Unlock()
		// No "lattice:" prefix here: the process already writes it, and the first release said it twice.
		log.Printf("a batch token from another server arrived (%s): answering as a first sync instead of "+
			"M_UNKNOWN_POS, because matrix-js-sdk keeps sending it - counted as ledger row L8", token)
	} else {
		carriedPositionMu.Unlock()
	}
	return absent, nil
}

// WithCarriedPositions decides what an unreadable client position does. Anything but "reject" keeps
// the migration rule; "reject" answers M_UNKNOWN_POS as the specification's letter says.
func WithCarriedPositions(rule string) Option {
	return func(s *Service) { s.carriedPosRejected = rule == "reject" }
}
