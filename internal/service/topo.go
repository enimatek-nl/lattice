package service

import (
	"context"
	"encoding/json"
	"log"
	"strconv"

	"github.com/enimatek-nl/lattice/internal/persist"
)

// Every timeline read in this server sorts by the position an event holds in its room's graph,
// and this file is where that position is decided. It is decided here rather than read off the
// event because the number an event carries is the sending server's own claim: `depth` counts
// hops from the room's beginning in the sender's idea of the graph, and nothing verifies it. A
// sender that is broken, or that means well for itself, can put any number in it and reorder a
// room for everybody who believes it.
//
// So the position is counted: one past the highest position this server holds among the event's
// predecessors. Where it holds none of them - the usual case for a batch of history handed over
// by a join, arriving without the events it attaches to - the claim is all there is to go by, and
// it is used as the fallback. Within one room the claimed depths are at least comparable to each
// other, and that is all the fallback has to get right: a batch that arrives backwards still
// lands in the graph's own order rather than in the order the postman delivered it.
//
// Which event is newer is therefore a question about the graph here, never about which write
// arrived last. State that took on arrival would otherwise let an older member event overwrite a
// newer one, and a member whose leave this server holds is resurrected by the join that arrives
// after it - which keeps the server they left on the room's destination list for good.

// topoPositionsVersion names the counting pass this build runs. Bump it when the counting rule
// changes, so every room is counted again the new way.
const topoPositionsVersion = 1

// topoPositionsKey is the meta row recording which version counted the events on disk.
const topoPositionsKey = "topoPositionsVersion"

// topoPosition counts where an event belongs in a room's graph.
//
// The predecessors are asked, not the sender. `claimedDepth` is used only when this server holds
// none of them with a counted position, and a highest-known fallback covers an event that
// neither cites a held predecessor nor claims a depth of its own. A position of 0 means
// "uncounted", which is what a row written before this column existed holds, so it never wins a
// comparison against a counted one.
func topoPosition(events persist.EventRepo, roomID string, prevIDs []string, claimedDepth int64) int64 {
	known, err := events.TopoPositionsOf(prevIDs)
	if err != nil {
		// Asking the graph failed. The claim is the honest last resort, and a silent
		// fallback is worse than a loud one, so this says so before it uses one.
		log.Printf("federation: the graph positions of %s's predecessors could not be read: %v", roomID, err)
		known = nil
	}
	if len(known) > 0 {
		highest := known[0]
		for _, position := range known[1:] {
			if position > highest {
				highest = position
			}
		}
		return highest + 1
	}
	if claimedDepth > 0 {
		return claimedDepth
	}
	highest, err := events.HighestTopoPosition(roomID)
	if err != nil {
		return 1
	}
	return highest + 1
}

// stateTakes reports whether an arriving state event should replace what the room holds for its
// key, and returns the position it was compared against (0 when there was nothing to compare).
//
// Three cases answer "take it", because refusing state is the dangerous direction and each of
// them says less about the graph than it looks: the key is empty so there is nothing to displace;
// the incumbent was never counted, which is a row this server cannot place and therefore cannot
// defend; or the arrival itself was never counted, which cannot outrank anything.
func stateTakes(states persist.StateRepo, events persist.EventRepo, roomID string, event *persist.Event) (bool, int64) {
	current, err := states.Get(roomID, event.Type, event.StateKey)
	if err != nil || current.EventID == event.EventID {
		return true, 0
	}
	held, ok := events.TopoPositionOf(current.EventID)
	if !ok || event.TopoPos == 0 {
		return true, 0
	}
	// Equal positions take: two events can only share a position when one of them was counted
	// from a claim rather than from the graph, and then the arrival is at least as good evidence
	// as what is on the row.
	return event.TopoPos >= held, held
}

// RepairTopoPositions counts graph positions for the events already on disk.
//
// Rows written before this column existed hold 0, and 0 would sort every one of them ahead of
// anything counted. So the first start after an upgrade walks the rooms that hold uncounted
// events and counts them: a room's events in the order a walk over the graph settles them
// (claimed depth, then arrival), each counted by the rule the arrival path uses.
//
// The meta row records which version did the work, so it runs once per counting rule rather than
// once per start: a room with a hundred thousand events is not walked again to learn the same
// thing twice.
func (s *Service) RepairTopoPositions(ctx context.Context) error {
	stored, err := s.db.MetaRepo.Get(topoPositionsKey)
	if err == nil && stored == strconv.Itoa(topoPositionsVersion) {
		return nil
	}
	rooms, err := s.db.EventRepo.RoomsNeedingTopoPositions(0)
	if err != nil {
		return err
	}
	counted := 0
	for _, roomID := range rooms {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		events, err := s.db.EventRepo.RoomEventsForTopoRepair(roomID, 0)
		if err != nil {
			return err
		}
		// One pass in the order a walk settles the room: an event's predecessors were written
		// before it and claim a lower depth, so counting as it goes means every event is
		// counted with its predecessors already holding a position.
		for _, event := range events {
			if event.TopoPos > 0 {
				continue
			}
			pos := topoPosition(s.db.EventRepo, roomID, storedIDs(event.PrevEvents), event.Depth)
			if err := s.db.EventRepo.SetTopoPosition(event.EventID, pos); err != nil {
				return err
			}
			counted++
		}
	}
	if err := s.db.MetaRepo.Set(topoPositionsKey, strconv.Itoa(topoPositionsVersion)); err != nil {
		return err
	}
	if counted > 0 {
		log.Printf("maintenance: counted the graph position of %d event(s) in %d room(s)", counted, len(rooms))
	}
	return nil
}

// storedIDs decodes one of the JSON id arrays a row keeps its graph edges in.
func storedIDs(encoded string) []string {
	if encoded == "" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(encoded), &ids); err != nil {
		return nil
	}
	return ids
}

// graphLeavesVersion names the rule that builds the recorded leaves of a room. Bump it when that
// rule changes, so every room is rebuilt by the new rule rather than kept as the old answer.
const graphLeavesVersion = 1

// graphLeavesKey is the meta row recording which rule built them.
const graphLeavesKey = "graphLeavesVersion"

// RepairGraphLeaves rebuilds the recorded leaves of every room from the graph they describe.
//
// The table is a cache, and a cache that is only ever added to drifts. Measured on the room where
// a client's messages arrived in the wrong order for everybody else: 245 rows recorded as leaves,
// 156 of them events that another event this server holds cites - branches walked past and never
// retired - while the same table held no row for real leaves at all. That table is what a new
// event attaches to, so a local message was built on stale branches, some of them outliers from
// 2021 whose claimed depth is the largest number in the room, and every other server in the room
// then had to place that message inside a fork. Two wrong tables later this is the honest answer:
// ask the graph, once per rule, and keep the rows it prints.
func (s *Service) RepairGraphLeaves(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stored, err := s.db.MetaRepo.Get(graphLeavesKey)
	if err == nil && stored == strconv.Itoa(graphLeavesVersion) {
		return nil
	}
	dropped, written, err := s.db.EventRepo.RepairGraphLeaves()
	if err != nil {
		return err
	}
	if err := s.db.MetaRepo.Set(graphLeavesKey, strconv.Itoa(graphLeavesVersion)); err != nil {
		return err
	}
	if dropped > 0 || written > 0 {
		log.Printf("maintenance: rebuilt the recorded graph leaves: %d leaf row(s) were stale, "+
			"%d leaf row(s) were missing", dropped, written)
	}
	return nil
}
