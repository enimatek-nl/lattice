package compat

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/persist"
)

// TestASendSurvivesAWriterThatTookItsPositions is the shape of a maintenance command run against a
// running homeserver: `lattice import-synapse` allocates its own positions, and every local send
// afterwards collides on the unique index because this server's in-memory counter is still where it
// started the day. Measured on 2026-12-07 after an 18 815-event history import: the database was at
// 27 218 while the server handed out positions from 8 4xx, and PUT /send answered 500 "insert event:
// duplicated key not allowed" to everything - a person in a room they are still in, unable to talk.
//
// The repair is not "restart the homeserver": the collision itself says the counter is behind, so the
// server moves it above the database and writes the event.
func TestASendSurvivesAWriterThatTookItsPositions(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "w1nter-snow")
	room := server.CreateRoom(alice, map[string]any{"name": "positions"})

	if id := server.Send(alice, room, "before-the-import", "first"); id == "" {
		t.Fatal("the send before the interference did not produce an event id")
	}

	// The interference: a second writer, outside this process, taking the next block of positions.
	// A row in a room nobody is a member of is enough - what matters is max(stream_pos), which is
	// where the counter's next number collides.
	behind := server.svc.StreamPos()
	// A block, starting at the very next number: that is what an import does, and it is why the
	// collision is immediate rather than one send in five hundred.
	for offset := uint64(1); offset <= 3; offset++ {
		fake := &persist.Event{
			EventID:   fmt.Sprintf("$writtenElsewhere%037d", offset),
			RoomID:    "!importedbyanotherprocess:import.test",
			Type:      "m.room.message",
			Sender:    "@someone:import.test",
			StreamPos: behind + offset,
			Depth:     1,
			TopoPos:   int64(behind) + int64(offset),
			JSON:      `{"type":"m.room.message","room_id":"!importedbyanotherprocess:import.test"}`,
		}
		if err := server.db.EventRepo.Create(fake); err != nil {
			t.Fatalf("planting the foreign position %d: %v", behind+offset, err)
		}
	}

	// Without the healing this is the 500 the operator saw: same number, unique index, no words for
	// why. With it the message lands above what the other writer took.
	sent := server.Do(http.MethodPut,
		"/_matrix/client/v3/rooms/"+room+"/send/m.room.message/after-the-import", alice.Token,
		map[string]any{"msgtype": "text", "body": "still talking"})
	if sent.Status != http.StatusOK {
		t.Fatalf("a send after a foreign writer took the positions: %d %s", sent.Status, sent.Raw)
	}
	if eventID, _ := sent.Body["event_id"].(string); eventID == "" {
		t.Errorf("the retried write produced no event id: %s", sent.Raw)
	}

	// And the room reads normally afterwards: the message is in the timeline, in front of the first.
	messages := server.MustDo(http.MethodGet, "/_matrix/client/v3/rooms/"+room+"/messages?dir=b&limit=20",
		alice.Token, nil, http.StatusOK)
	var bodies []string
	if chunk, ok := messages.Body["chunk"].([]any); ok {
		for _, item := range chunk {
			event, _ := item.(map[string]any)
			content, _ := event["content"].(map[string]any)
			if body, _ := content["body"].(string); body != "" {
				bodies = append(bodies, body)
			}
		}
	}
	joined := strings.Join(bodies, " / ")
	if !strings.Contains(joined, "still talking") {
		t.Errorf("the message that had to be retried is not in the timeline: %q", joined)
	}
	if strings.Index(joined, "still talking") > strings.Index(joined, "first") && strings.Contains(joined, "first") {
		t.Error("the retried message landed before the one that came first - positions were reused, not moved past")
	}

	// A second send proves the counter stayed healed rather than colliding again on the next message.
	if id := server.Send(alice, room, "second-after-heal", "and the next one"); id == "" {
		t.Error("the send after the healed one failed, so the counter moved only for one write")
	}
}
