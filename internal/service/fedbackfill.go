package service

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/enimatek-nl/lattice/internal/eventcrypto"
	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// A server that joins a room learns its state and not its past. `/send_join` hands over the
// members, the rules and the name — enough to speak in the room and to judge the next event —
// and everything said before the join stays where it was. A client notices that within a
// second of joining, because scrolling up is what a person does first in a room they were
// just put in, and what they find is their own join event above a silence.
//
// The endpoint that answers the question has existed since the first specification:
// `GET /_matrix/federation/v1/backfill/{roomId}`, older events walking back from an event the
// asking server names. This server has answered it since `fedhistory.go`; what it never did
// was ask. That asymmetry is the whole of the reported gap, and this file is the asking.
//
// Three things make asking different from being asked.
//
// It has to be judged. Events from a peer are not history because a peer called them that:
// each one goes through the same receipt checks as an event that was pushed here, so a peer
// cannot launder a forged or mis-hashed event through an answer to a question this server
// asked. What cannot be judged is dropped and said out loud, and the rest of the answer is
// kept — one unusable event must not discard a history that did arrive correctly.
//
// It must not move the room. A backfilled event is older than everything this server holds,
// so it goes in without touching the room's leaves and without touching its current state:
// the state a backfilled event carries sits below what is already there, and the state that
// is already there is what the room decided later. Users are not notified either — the
// notification sits in the delivery path, not here, and a person joining a room must not
// receive a hundred knocks about conversations that ended last year.
//
// And it has to stop. The bound is the room's own: a server holding a room's `m.room.create`
// holds its beginning and asks nobody. Beyond that, a peer that answers with nothing older
// is believed for a while, because a client that pages to the bottom of a room asks the same
// question once per page.

const (
	// backfillEvents is the `limit` this server asks for. The specification's default and its
	// maximum are both 100, and this server answers the same question with the same cap, so
	// asking for more would only be refused by a peer that is not Lattice.
	backfillEvents = 100
	// backfillRounds is how many pages one question may pull in. A peer answers a hundred at a
	// time, so a client that asks for three hundred events would be handed a third of them and a
	// `has_more: true` to come back for, when the whole walk fits in the time it is already
	// waiting. Five rounds is five hundred events; the budget below, not this number, is what
	// usually stops it.
	backfillRounds = 5
	// backfillBudget bounds one fill, network and judgement included. It is longer than the
	// gap-fill budget because a backfill walk is a client waiting on the other side of it, and
	// a client that gets a short page will ask again — a slow answer that lands is worth more
	// than a fast one that does not.
	backfillBudget = 12 * time.Second
	// backfillQuietFor is how long a peer that named nothing older is believed for. It is a
	// memory of a *negative* answer, so it must not outlive a room's ability to grow: an hour
	// is long enough to stop a paging client from hammering and short enough that a room whose
	// history arrives late on that peer is found again the same day.
	backfillQuietFor = time.Hour
	// backfillPeers is how many servers one fill asks. Two, because the first may hold nothing
	// and a room's history is usually on more than one server; no more, because the second
	// answer costs a client a longer wait for a smaller chance of more events.
	backfillPeers = 2
)

// The counters of this file, exported for the two places that need them: a test that has to
// know whether a page asked anybody, and an operator wondering whether backfill does anything
// at all on their server. They count this process's lifetime.
var (
	backfillAsks     atomic.Int64
	backfillHeld     atomic.Int64
	backfillAnnounce sync.Once
)

// BackfillAsks is how many backfill requests this process has made of peers.
func BackfillAsks() int { return int(backfillAsks.Load()) }

// BackfillEventsHeld is how many events of other servers' rooms this process has taken in as
// history through those requests.
func BackfillEventsHeld() int { return int(backfillHeld.Load()) }

// quietPeer is a peer that named nothing older, per room.
type quietPeer struct {
	roomID string
	peer   string
	until  time.Time
}

// backfillQuiet is this process's memory of negative answers. It is deliberately in memory: a
// lost entry costs one request, and a durable one would have to be invalidated every time the
// room grows on that peer, which is exactly the fact this server cannot see.
var backfillQuiet struct {
	mu      sync.Mutex
	entries []quietPeer
}

// peerIsQuiet reports whether a peer asked about this room said it had nothing older.
func peerIsQuiet(roomID, peer string) bool {
	backfillQuiet.mu.Lock()
	defer backfillQuiet.mu.Unlock()
	for _, entry := range backfillQuiet.entries {
		if entry.roomID == roomID && entry.peer == peer {
			if time.Now().Before(entry.until) {
				return true
			}
			entry.until = time.Time{}
			return false
		}
	}
	return false
}

// markPeerQuiet believes a peer that named nothing older, for [backfillQuietFor].
func markPeerQuiet(roomID, peer string) {
	backfillQuiet.mu.Lock()
	defer backfillQuiet.mu.Unlock()
	now := time.Now()
	for i, entry := range backfillQuiet.entries {
		if entry.roomID == roomID && entry.peer == peer {
			backfillQuiet.entries[i].until = now.Add(backfillQuietFor)
			return
		}
	}
	if len(backfillQuiet.entries) >= 512 {
		// A bound on the memory itself: the oldest entries are the least likely to be asked
		// about again, and forgetting one costs a request rather than a wrong answer.
		backfillQuiet.entries = backfillQuiet.entries[256:]
	}
	backfillQuiet.entries = append(backfillQuiet.entries, quietPeer{roomID: roomID, peer: peer, until: now.Add(backfillQuietFor)})
}

// fillHistoryFromPeers asks a server that shares this room for events older than the oldest one
// this server holds, and puts what it can use into the room. It answers how many events
// landed, which is the only number the caller has a use for: a page that gained nothing is
// answered as it was, because a room whose history no peer can supply is still a room the
// client may read.
//
// It is called from the read path and nowhere else, behind the room's own readability check,
// so a stranger cannot make this server fetch. That is also why it never asks on behalf of a
// room this server itself created: [oldestHeldEvent] answers "we hold the beginning" and there
// is nothing to ask.
// want is how many events the caller needs to answer its page. Without it a request for three
// hundred events stops after the first hundred a peer hands over, and the client is told to come
// back for a past this server could have fetched while it was already on the phone.
func (s *Service) fillHistoryFromPeers(ctx context.Context, roomID string, want int) int {
	transport := s.federationTransport()
	if transport == nil {
		return 0 // federation off: there is nobody to ask
	}
	peers, err := s.destinationsOfRoom(ctx, roomID)
	if err != nil {
		log.Printf("federation: the servers that share %s could not be listed for a backfill: %v", roomID, err)
		return 0
	}
	room, err := s.db.RoomRepo.Get(roomID)
	if err != nil {
		return 0
	}
	version := RoomVersionOf(room)

	ctx, cancel := context.WithTimeout(ctx, backfillBudget)
	defer cancel()

	applied, asked := 0, 0
	behind := "" // what the last walk was named, kept for the line that says what happened
	for _, peer := range peers {
		if asked >= backfillPeers || applied >= backfillEvents {
			break
		}
		// A peer that already said it has nothing older is not asked again this hour. The
		// counting of `asked` skips it for the same reason: a quiet peer must not spend the
		// budget a peer that could answer still deserves.
		if peerIsQuiet(roomID, peer) {
			continue
		}
		asked++
		for round := 0; round < backfillRounds; round++ {
			if ctx.Err() != nil {
				log.Printf("federation: the budget to fetch the past of %s ran out after %d event(s)", roomID, applied)
				break
			}
			// Where our knowledge ends, named from the far side. A late joiner holds the room's
			// `m.room.create` - the state a join hands over includes it - and that says nothing about
			// whether it holds the room's messages. The honest question is which parents our own
			// events cite that we were never given: an edge into the unknown is the one thing that
			// proves older events exist somewhere, and the id on its far end is exactly what a peer
			// can walk back from. Each round recomputes it, because the answer to one question is
			// where the next one starts.
			frontier := s.backfillFrontier(ctx, roomID)
			if len(frontier) == 0 {
				break
			}
			behind = frontier[0]
			held, sent, why := s.askBackfill(ctx, transport, peer, roomID, version, behind)
			if why != "" {
				log.Printf("federation: asking %s for the history of %s before %s: %s", peer, roomID, behind, why)
			}
			if sent == 0 {
				markPeerQuiet(roomID, peer)
				break
			}
			applied += held
			// Close what this round named before asking the next question. A peer walking back
			// from an event hands over what is behind it, not the event itself, so a round that
			// leaves its own starting point unfetched also leaves the next round naming the very
			// same point: the walk would repeat itself and stop short at every boundary.
			if closed := s.closeHoles(ctx, version, peer, roomID, frontier); closed > 0 {
				applied += closed
			}
			// Whether the walk can go on is what the peer sent, not what this server needed: an
			// answer full of events it already holds is still a full answer, and reading that as a
			// dry peer stops a three-hundred-event page after its first hundred.
			if sent < backfillEvents || applied >= want {
				break
			}
		}
		if applied >= want {
			break
		}
		// And once more for the road: the last round's starting point is still named and still
		// missing, and a client reading the room afterwards would page past a hole. Asking for
		// named holes is what the gap-filling path does for a chunked get_missing_events answer,
		// and it is the same question here.
		if closed := s.closeHoles(ctx, version, peer, roomID, s.backfillFrontier(ctx, roomID)); closed > 0 {
			applied += closed
			log.Printf("federation: %d named hole(s) of %s fetched by id after its backfill", closed, roomID)
		}
	}
	if applied > 0 {
		backfillHeld.Add(int64(applied))
		// The leaves need this, and only backfill needs it this way. A leaf is retired by the write
		// that cites it, and here the order is reversed: the room's own event - the join, which this
		// server wrote first - cites an event that is only written now. Left alone, the room ends up
		// with a leaf per backfilled branch and the next message this server sends is built on all of
		// them, which every peer then has to place inside a fork. Asking the graph for this room is
		// the same repair the start of the server asks for every room.
		if dropped, _, err := s.db.EventRepo.RepairRoomGraphLeaves(roomID, persist.MaxForwardExtremities); err != nil {
			log.Printf("federation: the leaves of %s could not be re-asked after a backfill: %v", roomID, err)
		} else if dropped > 0 {
			log.Printf("federation: %d leaf row(s) of %s were retired by the history that arrived under them", dropped, roomID)
		}
		log.Printf("federation: %d older event(s) of %s taken in from a peer, behind %s", applied, roomID, behind)
	}
	return applied
}

// backfillFrontier names the events this server's knowledge of a room ends at, read from the far
// side: parents that our own held events cite and this server was never given.
//
// Both ends of what this server holds are scanned, and for different reasons. The newest end is
// where a join left the gap - the join event cites the room's end at the moment of joining, an event
// this server holds nothing of - and that is the question a client paging back from the present asks.
// The oldest end is where the answer to the first question will leave the next one: after a fill, the
// room's oldest row on this server is a peer's event whose own parents were not part of the answer,
// and paging further means walking from there.
//
// Empty means there is nothing to ask: our graph is closed, every parent we cite is held, and any
// history a peer has that we lack is not behind anything we have.
func (s *Service) backfillFrontier(ctx context.Context, roomID string) []string {
	if err := ctx.Err(); err != nil {
		return nil
	}
	frontier := s.holeEdges(ctx, roomID)
	oldest, err := s.db.EventRepo.History(roomID, 0, "f", gapFillScan, 0, true)
	if err != nil {
		return frontier
	}
	names := make([]string, 0, len(oldest))
	for _, row := range oldest {
		names = append(names, row.PrevEventIDs()...)
	}
	for _, id := range s.unheld(names) {
		if !slices.Contains(frontier, id) {
			frontier = append(frontier, id)
		}
	}
	return frontier
}

// askBackfill asks one server for events older than `since` and keeps the ones this room can use.
// It answers how many landed, how many the peer sent, and a sentence about anything that went wrong
// on the way - which the caller logs and never turns into a refusal, because a peer that answers
// half a history is still a peer that answered.
//
// The two counts are different questions. What the peer sent is whether it has more to give; what
// landed is what this server did not already hold. Reading the second as the first stops a walk the
// moment one event overlaps, which is how a page of three hundred ended after ninety-nine.
func (s *Service) askBackfill(ctx context.Context, transport *federation.Transport, peer, roomID, version, since string) (applied, sent int, why string) {
	backfillAsks.Add(1)
	backfillAnnounce.Do(func() {
		log.Printf("federation: a room's past that this server does not hold will be asked of a peer (GET /backfill), and what comes back is judged like an event that was pushed here")
	})
	answer, err := transport.Get(ctx, peer, "/_matrix/federation/v1/backfill/"+url.PathEscape(roomID),
		url.Values{
			"limit": []string{fmt.Sprint(backfillEvents)},
			"v":     []string{since},
		})
	if err != nil {
		return 0, 0, fmt.Sprintf("%s: %v", peer, err)
	}
	if origin, _ := answer["origin"].(string); origin != "" && origin != peer {
		// The name on the answer is the name the signing was done under. Reading history out of
		// an answer that names somebody else is not a slip to walk past: it is the signature of
		// an answer this server cannot say it got from whom it asked.
		return 0, 0, fmt.Sprintf("%s answered naming %s, which is not the server this server asked", peer, origin)
	}
	found := pduArray(answer, "pdus")
	if len(found) == 0 {
		return 0, 0, ""
	}
	sent = len(found)

	usable := make([]matrix.Object, 0, len(found))
	seen := map[string]bool{}
	for _, fetched := range found {
		if roomOfPDU(fetched, version, roomID) != roomID {
			log.Printf("federation: %s answered the history of %s with an event of %s", peer, roomID, federation.EventField(fetched, "room_id"))
			continue
		}
		judged, problem := s.judgeIncomingPDU(ctx, fetched, version)
		if problem != "" {
			log.Printf("federation: %s handed over an event of %s this server cannot use: %s", peer, roomID, problem)
			continue
		}
		id := federation.EventField(judged, "event_id")
		if id == "" {
			derived, err := eventcrypto.EventID(judged, version)
			if err != nil {
				continue
			}
			id = derived
		}
		if id == since || seen[id] {
			continue // the event this walk started from is not older than itself
		}
		if _, err := s.db.EventRepo.Get(id); err == nil {
			continue // already had it, which is how overlapping histories close
		}
		seen[id] = true
		usable = append(usable, judged)
	}
	if len(usable) == 0 {
		return 0, sent, fmt.Sprintf("%s answered %d event(s) of %s and none of them could be used", peer, len(found), roomID)
	}

	// Oldest first, for the same reason a gap is closed that way: a parent has to be in the room
	// before the event that cites it, both because the checks read the state an event was built
	// on and because a client reading the room afterwards should not be shown a child before its
	// parent. The counted graph position a row gets is one past the highest position held among
	// its parents, so writing them in this order is also what puts them in the right place below
	// this server's own events.
	sort.SliceStable(usable, func(i, j int) bool {
		di, dj := numberField(usable[i], "depth"), numberField(usable[j], "depth")
		if di != dj {
			return di < dj
		}
		return numberField(usable[i], "origin_server_ts") < numberField(usable[j], "origin_server_ts")
	})

	for _, fetched := range usable {
		if ctx.Err() != nil {
			return applied, sent, "the client stopped waiting"
		}
		id := federation.EventField(fetched, "event_id")
		if id == "" {
			derived, err := eventcrypto.EventID(fetched, version)
			if err != nil {
				continue
			}
			id = derived
		}
		outcome, reason, err := s.applyIncomingPDU(ctx, fetched, version, peer, id)
		if err != nil {
			log.Printf("federation: the history of %s carried %s, which this server could not process: %v", roomID, id, err)
			continue
		}
		if outcome == OutcomeRejected {
			log.Printf("federation: %s handed over %s of %s, which the room refuses: %s", peer, id, roomID, reason)
			continue
		}
		applied++
	}
	return applied, sent, ""
}
