package federation

import (
	"encoding/json"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// Scratch: what does an invite event look like when the invitation was part of room creation?
func TestScratchInvitePrevEvents(t *testing.T) {
	c := newCluster(t)
	one := c.one()
	alice := one.register("alice", "hunter2")
	listened := c.watch(serverTwo)

	atCreation := one.createRoom(alice, map[string]any{
		"preset": "private_chat", "invite": []any{"@bob:" + serverTwo}})
	afterwards := one.createRoom(alice, map[string]any{"preset": "private_chat"})
	one.mustDo(200, "POST", "/_matrix/client/v3/rooms/"+afterwards+"/invite", alice.Token,
		map[string]any{"user_id": "@carol:" + serverTwo})

	seen := map[string]string{}
	for _, msg := range listened.requests {
		var body matrix.Object
		_ = json.Unmarshal(msg.body, &body)
		event, _ := body["event"].(matrix.Object)
		if event == nil {
			continue
		}
		room, _ := event["room_id"].(string)
		prev, _ := json.Marshal(event["prev_events"])
		auth, _ := json.Marshal(event["auth_events"])
		depth, _ := json.Marshal(event["depth"])
		seen[room] = string(prev) + " auth=" + string(auth) + " depth=" + string(depth)
	}
	t.Logf("created-with-invite %s: %v", shortID(atCreation), seen[atCreation])
	t.Logf("invited-afterwards  %s: %v", shortID(afterwards), seen[afterwards])
}
