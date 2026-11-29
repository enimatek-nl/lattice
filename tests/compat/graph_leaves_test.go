package compat

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
)

// TestGraphLeavesAreRebuiltFromTheGraph repairs the table a new event attaches to.
//
// The room is written by hand because the fault is a table that no honest write path produces:
// rows for events another event cites - leaves that were walked past - and no row for a leaf the
// graph really has. That is what the live server's own database looked like in the room where a
// client's messages arrived in the wrong order for everybody else: 245 rows recorded, 156 of them
// cited by an event this server holds. A new event built on such a table attaches to a branch
// nobody is on, and every other server in the room has to place the message inside a fork.
func TestGraphLeavesAreRebuiltFromTheGraph(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lattice.db")
	db, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	const roomID = "!leaves:test.server"
	if err := db.GORM().Create(&persist.Room{
		ID: roomID, Creator: "@old:test.server", RoomVersion: "11", JoinRule: "invite",
	}).Error; err != nil {
		t.Fatalf("storing the room: %v", err)
	}
	if err := db.GORM().Create(&persist.RoomMembership{
		RoomID: roomID, UserID: "@old:test.server", Membership: matrix.MembershipJoin,
		EventID: "$member", SentTS: time.Now().UnixMilli(), WasJoined: true,
	}).Error; err != nil {
		t.Fatalf("storing the sender's membership: %v", err)
	}
	now := time.Now().UnixMilli()
	// A three-event graph: root -> message -> outlier. The outlier was stored as somebody's
	// description of their past and names a depth larger than anything in the room, which is
	// exactly what makes it tempting to an order that reads the claimed depth.
	events := []*persist.Event{
		{EventID: "$root", RoomID: roomID, StreamPos: 1, Type: matrix.TypeCreate, StateKey: "", IsState: true,
			Sender: "@old:test.server", OriginServerTS: now, Content: `{"creator":"@old:test.server"}`,
			Depth: 1, TopoPos: 1, PrevEvents: `[]`},
		{EventID: "$member", RoomID: roomID, StreamPos: 2, Type: matrix.TypeMember, StateKey: "@old:test.server",
			IsState: true, Sender: "@old:test.server", OriginServerTS: now + 1,
			Content: `{"membership":"join"}`, Depth: 1, TopoPos: 1, PrevEvents: `["$root"]`},
		{EventID: "$power", RoomID: roomID, StreamPos: 3, Type: matrix.TypePowerLevels, StateKey: "",
			IsState: true, Sender: "@old:test.server", OriginServerTS: now + 2,
			Content: `{"users":{"@old:test.server":100}}`, Depth: 1, TopoPos: 1, PrevEvents: `["$root"]`},
		{EventID: "$second", RoomID: roomID, StreamPos: 4, Type: matrix.TypeMessage,
			Sender: "@old:test.server", OriginServerTS: now + 3, Content: `{"msgtype":"m.text","body":"second"}`,
			Depth: 2, TopoPos: 2, PrevEvents: `["$member","$power","$root"]`},
		{EventID: "$outlier", RoomID: roomID, StreamPos: 5, Type: matrix.TypeMessage,
			Sender: "@old:test.server", OriginServerTS: now + 4, Content: `{"msgtype":"m.text","body":"somebody's past"}`,
			Depth: 900000, TopoPos: 3, PrevEvents: `["$root"]`, NotInTimeline: true},
	}
	for _, event := range events {
		// The stored form is filled in too, because that is what a room's rules are read
		// from: an event hand-written without one is a row no authorisation can judge.
		event.JSON = storedForm(t, event, roomID)
		if err := db.GORM().Create(event).Error; err != nil {
			t.Fatalf("storing %s: %v", event.EventID, err)
		}
	}
	// The room's current state, the way auth event selection reads it.
	for _, state := range []*persist.RoomState{
		{RoomID: roomID, Type: matrix.TypeCreate, StateKey: "", EventID: "$root", StreamPos: 1,
			Sender: "@old:test.server", Content: `{"creator":"@old:test.server"}`},
		{RoomID: roomID, Type: matrix.TypeMember, StateKey: "@old:test.server", EventID: "$member", StreamPos: 2,
			Sender: "@old:test.server", Content: `{"membership":"join"}`},
		{RoomID: roomID, Type: matrix.TypePowerLevels, StateKey: "", EventID: "$power", StreamPos: 2,
			Sender: "@old:test.server", Content: `{"users":{"@old:test.server":100}}`},
	} {
		if err := db.GORM().Create(state).Error; err != nil {
			t.Fatalf("storing the room state: %v", err)
		}
	}

	// The table as the drifting server left it: two stale rows, and no row for the real leaf.
	for _, stale := range []*persist.ForwardExtremity{
		{RoomID: roomID, EventID: "$root", Depth: 1, OriginServerTS: now},
		{RoomID: roomID, EventID: "$outlier", Depth: 900000, OriginServerTS: now + 2},
	} {
		if err := db.GORM().Create(stale).Error; err != nil {
			t.Fatalf("storing the stale leaf %s: %v", stale.EventID, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing: %v", err)
	}

	again, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("reopening the database: %v", err)
	}
	defer func() { _ = again.Close() }()

	tokens := auth.NewTokenService("test-secret", auth.WithTTL(100*24*time.Hour))
	svc, err := service.New(again, "test.server", tokens)
	if err != nil {
		t.Fatalf("building a service over the drifted database: %v", err)
	}

	leaves, err := persist.NewEventRepo(again.GORM()).ForwardExtremities(roomID, 10)
	if err != nil {
		t.Fatalf("reading the leaves: %v", err)
	}
	if strings.Join(leaves, ",") != "$second" {
		t.Errorf("the leaves are %v, want the room's one real leaf: the stale rows have to go (an event "+
			"another event cites is no leaf), the outlier has to stay out (somebody's history is not a "+
			"branch to build on), and the state events the leaf cites are not leaves either", leaves)
	}

	// The point of the repair: the next event in the room attaches to the leaf that is left, so
	// what happens here lands where the room's other servers can place it.
	appended, err := svc.AppendEvent(t.Context(), &service.EventDraft{
		RoomID:  roomID,
		Type:    matrix.TypeMessage,
		Sender:  "@old:test.server",
		Content: matrix.RawMessage(`{"msgtype":"m.text","body":"after the repair"}`),
	})
	if err != nil {
		t.Fatalf("appending to the repaired room: %v", err)
	}
	if appended.PrevEvents != `["$second"]` {
		t.Errorf("the new event builds on %s, want the room's real leaf alone", appended.PrevEvents)
	}
	if strings.Contains(appended.PrevEvents, "$outlier") {
		t.Errorf("the new event builds on an outlier kept as somebody's history: %s", appended.PrevEvents)
	}
	// And the leaf the new event took over is retired, so the next one does not fork the room.
	leaves, err = persist.NewEventRepo(again.GORM()).ForwardExtremities(roomID, 10)
	if err != nil {
		t.Fatalf("reading the leaves after the append: %v", err)
	}
	if strings.Join(leaves, ",") != appended.EventID {
		t.Errorf("the leaves after the append are %v, want just the new event", leaves)
	}
	if appended.TopoPos <= 2 {
		t.Errorf("the new event counts %d in the graph, want behind the leaf it cites at 2", appended.TopoPos)
	}
}

// TestGraphLeavesOfAHandwrittenLeafSurviveASecondStart keeps the repair idempotent, like the other
// repairs run when a database is opened: a second start must not find work the first one left, and
// must not narrow the set it settled on.
func TestGraphLeavesOfAHandwrittenLeafSurviveASecondStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lattice.db")
	db, err := persist.NewDatabase(path)
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	if err := db.GORM().Create(&persist.Room{
		ID: "!quiet:test.server", Creator: "@old:test.server", RoomVersion: "11", JoinRule: "invite",
	}).Error; err != nil {
		t.Fatalf("storing the room: %v", err)
	}
	if err := db.GORM().Create(&persist.Event{
		EventID: "$only", RoomID: "!quiet:test.server", StreamPos: 1, Type: matrix.TypeMessage,
		Sender: "@old:test.server", OriginServerTS: time.Now().UnixMilli(),
		Content: `{"msgtype":"m.text","body":"one"}`, Depth: 1, TopoPos: 1, PrevEvents: `[]`,
	}).Error; err != nil {
		t.Fatalf("storing the event: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing: %v", err)
	}
	for round := 1; round <= 2; round++ {
		again, err := persist.NewDatabase(path)
		if err != nil {
			t.Fatalf("reopening the database (round %d): %v", round, err)
		}
		tokens := auth.NewTokenService("test-secret", auth.WithTTL(100*24*time.Hour))
		if _, err := service.New(again, "test.server", tokens); err != nil {
			t.Fatalf("building a service (round %d): %v", round, err)
		}
		leaves, err := persist.NewEventRepo(again.GORM()).ForwardExtremities("!quiet:test.server", 10)
		if err != nil {
			t.Fatalf("reading the leaves (round %d): %v", round, err)
		}
		if strings.Join(leaves, ",") != "$only" {
			t.Errorf("round %d: the leaves are %v, want $only once", round, leaves)
		}
		var rows int64
		if err := again.GORM().Model(&persist.ForwardExtremity{}).Count(&rows).Error; err != nil {
			t.Fatalf("counting the leaf rows: %v", err)
		}
		if rows != 1 {
			t.Errorf("round %d: the table holds %d rows, want one after a repair that runs once", round, rows)
		}
		if err := again.Close(); err != nil {
			t.Fatalf("closing (round %d): %v", round, err)
		}
	}
}

// storedForm writes the columns' own object into the shape a stored event keeps: enough of a PDU
// for the room's rules to be read out of it, without a signature - which a hand-written row
// cannot carry and the local judgement does not ask for.
func storedForm(t *testing.T, event *persist.Event, roomID string) string {
	t.Helper()
	object := map[string]any{
		"event_id":         event.EventID,
		"room_id":          roomID,
		"type":             event.Type,
		"sender":           event.Sender,
		"origin_server_ts": event.OriginServerTS,
		"content":          json.RawMessage(event.Content),
		"prev_events":      []string{},
		"auth_events":      []string{},
		"depth":            event.Depth,
		"hashes":           map[string]any{},
		"signatures":       map[string]any{},
	}
	if event.StateKey != "" {
		object["state_key"] = event.StateKey
	}
	if event.PrevEvents != "" {
		object["prev_events"] = json.RawMessage(event.PrevEvents)
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatalf("writing the stored form of %s: %v", event.EventID, err)
	}
	return string(encoded)
}
