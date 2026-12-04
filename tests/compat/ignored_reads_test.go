package compat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// TestIgnoredUsersAreHiddenWhereverHistoryIsRead moves MSC3023 from the one endpoint it was applied
// to over to the places a client actually reads history.
//
// The specification's sentence is about the reader, not about an endpoint: "the client will no longer
// receive events sent by that user, with the exception of state events". A server that hides those
// words in `/sync` has hidden them in one of several doors. `/messages` hands the same timeline back
// when the user scrolls up; `/search` finds the sentence again and quotes it; `/relations` and the
// thread digest repeat the ignored user's reply and count it; `/context` shows it around a neighbour
// the reader did ask for; and sliding sync is a `/sync` under another name, which the specification's
// "the sync API for all clients" covers by saying all.
//
// One test rather than five, because the failure mode it guards against is exactly one: the rule
// written down in one place and the reads happening in five others.
//
// It is skipped until that one place exists. Every assertion in it was run and seen red against the
// server of 2026-12-04 — /messages, /context, /search, /relations and sliding sync all carried the
// ignored user's words, and the thread digest counted and quoted one — so this is a written-down
// expectation with its evidence attached, not an idea.
func TestIgnoredUsersAreHiddenWhereverHistoryIsRead(t *testing.T) {
	t.Skip("MSC3023 is applied to /sync and to invites today; /messages, /context, /search, /relations, " +
		"sliding sync and the thread digest are open work, inventoried in docs/TODO.md under the ignored-users " +
		"line. This file is the specification of that work - drop the skip when the filter is shared.")

	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "mirror")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/join", bob.Token, nil, http.StatusOK)

	server.MustDo(http.MethodPut, "/_matrix/client/v3/user/"+alice.UserID+"/account_data/"+matrix.TypeIgnoredUserList,
		alice.Token, map[string]any{"ignored_users": map[string]any{bob.UserID: map[string]any{}}}, http.StatusOK)

	root := server.Send(alice, roomID, "root", "the root of the thread")
	server.SendContent(bob, roomID, "reply", matrix.TypeMessage, map[string]any{
		"msgtype": "m.text",
		"body":    "the ignored answer in the thread",
		"m.relates_to": map[string]any{
			"rel_type": "m.thread", "event_id": root, "is_falling_back": true,
		},
	})
	server.Send(bob, roomID, "plain", "the ignored answer in the room")

	// /messages: the timeline the client reads while scrolling up.
	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=50", alice.Token, nil, http.StatusOK)
	if sent := ignoredSpokesman(page.Raw, bob.UserID); sent != "" {
		t.Errorf("/messages handed %s the words of the ignored %s: %s", alice.UserID, bob.UserID, page.Raw)
	}

	// /context: the neighbourhood of an event the reader did ask about.
	context := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/context/"+root+"?limit=20", alice.Token, nil, http.StatusOK)
	if sent := ignoredSpokesman(context.Raw, bob.UserID); sent != "" {
		t.Errorf("/context carried %s, sent by the ignored %s: %s", sent, bob.UserID, context.Raw)
	}

	// /search: a hit is the event, so a hit on an ignored user's sentence is the sentence.
	found := server.MustDo(http.MethodPost, "/_matrix/client/v3/search", alice.Token,
		map[string]any{"search_term": "ignored answer"}, http.StatusOK)
	if sent := ignoredSpokesman(found.Raw, bob.UserID); sent != "" {
		t.Errorf("/search returned %s from the ignored %s: %s", sent, bob.UserID, found.Raw)
	}

	// /relations: the thread's replies, listed.
	relations := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/relations/"+root+"/m.thread", alice.Token, nil, http.StatusOK)
	if sent := ignoredSpokesman(relations.Raw, bob.UserID); sent != "" {
		t.Errorf("/relations listed %s of the ignored %s: %s", sent, bob.UserID, relations.Raw)
	}

	// Sliding sync is a sync: "the sync API for all clients" is not satisfied by the older one.
	sliding := server.slidingSync(t, alice, map[string]any{
		"timeout": 0,
		"lists":   map[string]any{"all": slidingList{"ranges": [][]int{{0, 9}}, "timeline_limit": 30}},
	})
	if raw, err := json.Marshal(slidingRooms(t, sliding)); err == nil {
		if sent := ignoredSpokesman(raw, bob.UserID); sent != "" {
			t.Errorf("sliding sync carried %s of the ignored %s: %s", sent, bob.UserID, raw)
		}
	}

	// The thread digest counts what the reader may see. The specification is explicit that the
	// count "does not include events sent by ignored users", and a digest that counts them says a
	// conversation is longer than the reader is allowed to find it.
	for _, raw := range []string{string(page.Raw)} {
		for _, digest := range threadDigests(raw) {
			if count, ok := digest["num_events"].(float64); ok && count > 1 {
				t.Errorf("the thread digest counted %v events, one of which the reader ignores: %s", count, raw)
			}
			if latest, ok := digest["latest_event"].(map[string]any); ok && latest["sender"] == bob.UserID {
				t.Errorf("the thread digest's latest event is the ignored user's: %s", raw)
			}
		}
	}
}

// TestIgnoredUsersStillSendState is the half of MSC3023 a server gets wrong in the other direction:
// "Servers must still send state events sent by ignored users to clients." A room whose name, topic or
// membership moved has to be able to say so, or it renders as a room where things silently happened —
// which is why the specification's exception covers state events as such and not merely the ignored
// user's own membership.
func TestIgnoredUsersStillSendState(t *testing.T) {
	t.Skip("MSC3023 is applied to /sync and to invites today; /messages, /context, /search, /relations, " +
		"sliding sync and the thread digest are open work, inventoried in docs/TODO.md under the ignored-users " +
		"line. This file is the specification of that work - drop the skip when the filter is shared.")

	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "mirror")
	roomID := server.CreateRoom(alice, map[string]any{
		"preset": "public_chat",
		// State normally costs power 50, and the sentence this test needs is a state event written by
		// the ignored user. Naming the type at zero is what lets an ordinary member write it.
		"power_level_content_override": map[string]any{
			"events": map[string]any{"madeup.test.note": 0},
		},
	})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/join", bob.Token, nil, http.StatusOK)
	server.MustDo(http.MethodPut, "/_matrix/client/v3/user/"+alice.UserID+"/account_data/"+matrix.TypeIgnoredUserList,
		alice.Token, map[string]any{"ignored_users": map[string]any{bob.UserID: map[string]any{}}}, http.StatusOK)

	// A state event of a type anybody in the room may write: power levels leave it at the room's
	// default, so this is the ignored user's own sentence in state form.
	server.MustDo(http.MethodPut, "/_matrix/client/v3/rooms/"+roomID+"/state/madeup.test.note", bob.Token,
		map[string]any{"body": "written by the ignored user"}, http.StatusOK)
	server.Send(bob, roomID, "spoken", "not sent at all")

	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=50", alice.Token, nil, http.StatusOK)
	var chunk struct {
		Chunk []struct {
			Type    string `json:"type"`
			Sender  string `json:"sender"`
			Content struct {
				Body string `json:"body"`
			} `json:"content"`
			StateKey *string `json:"state_key"`
		} `json:"chunk"`
	}
	_ = json.Unmarshal([]byte(page.Raw), &chunk)
	sawState := false
	for _, event := range chunk.Chunk {
		if event.Sender == bob.UserID && event.Type != matrix.TypeMember && event.StateKey == nil {
			t.Errorf("/messages carried the message %q of the ignored %s: %s", event.Content.Body, bob.UserID, page.Raw)
		}
		if event.Type == "madeup.test.note" && event.Sender == bob.UserID {
			sawState = true
		}
	}
	if !sawState {
		t.Errorf("the state event of the ignored user did not reach %s, and the room cannot say what it was renamed to: %s",
			alice.UserID, page.Raw)
	}

	synced, resp := server.Sync(alice, "?timeout=0")
	sawState = false
	for _, event := range synced.Rooms.Join[roomID].Timeline.Events {
		if event.Type == "madeup.test.note" {
			sawState = true
		}
	}
	if !sawState {
		t.Errorf("/sync did not carry the ignored user's state event: %s", resp.Raw)
	}
}

// ignoredSpokesman names the first event in a payload that was sent by somebody the reader ignores
// and is not state. It searches the whole body rather than one field because the endpoints answer
// differently — a chunk, a list of hits, a digest — and the rule is the same for all of them.
func ignoredSpokesman(raw []byte, ignored string) string {
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	var found string
	var walk func(node any)
	walk = func(node any) {
		if found != "" {
			return
		}
		switch value := node.(type) {
		case map[string]any:
			if sender, ok := value["sender"].(string); ok && sender == ignored {
				_, isState := value["state_key"].(string)
				kind, _ := value["type"].(string)
				if !isState {
					body := ""
					if content, ok := value["content"].(map[string]any); ok {
						body, _ = content["body"].(string)
					}
					found = fmt.Sprintf("%s %q", kind, body)
					return
				}
			}
			// A digest's latest_event lives under "unsigned"; a search answer under "results".
			// Walking everything is what keeps a new endpoint from being silently exempt.
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(payload)
	// An "m.relates_to" reply inside unsigned.m.thread.latest_event arrives through the walk above;
	// a body that only mentions the ignored user's id (a membership event, a room's state) is fine.
	return strings.TrimSpace(found)
}

// threadDigests reads the m.thread blocks a payload attaches to its events.
func threadDigests(raw string) []map[string]any {
	var payload struct {
		Chunk []struct {
			Unsigned map[string]any `json:"unsigned"`
		} `json:"chunk"`
	}
	_ = json.Unmarshal([]byte(raw), &payload)
	var digests []map[string]any
	for _, event := range payload.Chunk {
		if digest, ok := event.Unsigned["m.thread"].(map[string]any); ok {
			digests = append(digests, digest)
		}
	}
	return digests
}
