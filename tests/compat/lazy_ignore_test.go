package compat

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// TestLazyLoadedMessages checks the state block of a lazy loaded /messages page: the membership
// events of the people whose events the page carries, and nothing else. A client paging through a
// room it is not looking at said it does not want the room's member list, and the member list is
// most of what a state block is made of.
func TestLazyLoadedMessages(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "mirror")
	carol := server.Register("carol", "hat")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	for _, guest := range []*Session{bob, carol} {
		server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/join", guest.Token, nil, http.StatusOK)
	}
	server.Send(bob, roomID, "txn-bob", "from bob")
	next := server.MustSync(alice, "?timeout=0").NextBatch

	page := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=3&from="+next+
			"&filter="+url.QueryEscape(`{"lazy_load_members": true}`),
		alice.Token, nil, http.StatusOK)
	events := chunkOf(string(page.Raw))
	if len(events) == 0 {
		t.Fatalf("the page carries nothing: %s", page.Raw)
	}
	// The state block is exactly the memberships the page needs: one per sender, and the room's
	// other state - which the client paging a room it is not looking at said it does not want -
	// is not there at all.
	spoken := map[string]bool{}
	for _, event := range events {
		spoken[event.Sender] = true
	}
	state := stateOf(string(page.Raw))
	if len(state) != len(spoken) {
		t.Errorf("a lazy loaded page carries %d state events for %d senders, want one each: %s", len(state), len(spoken), page.Raw)
	}
	for _, event := range state {
		if event.Type != matrix.TypeMember {
			t.Errorf("a lazy loaded state block carries %s, which is not what lazy loading asked to drop: %s", event.Type, page.Raw)
		}
		if event.StateKey == nil || !spoken[*event.StateKey] {
			t.Errorf("a lazy loaded state block carries a membership for somebody whose words this page does not carry: %s", page.Raw)
		}
	}
	// The same page without the request is the room's whole state, which is what the flag exists
	// to avoid: carol joined, said nothing, and is in it.
	plain := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/rooms/"+roomID+"/messages?dir=b&limit=3&from="+next,
		alice.Token, nil, http.StatusOK)
	found := false
	for _, event := range stateOf(string(plain.Raw)) {
		if event.Type == matrix.TypeMember && event.StateKey != nil && *event.StateKey == carol.UserID {
			found = true
		}
	}
	if !found {
		t.Errorf("without lazy loading the page is expected to carry the room's state, carol's membership included: %s", plain.Raw)
	}
}

// TestLazyLoadedSync checks the same promise on a sync: a filter that asks for lazy loaded
// members gets the memberships of the people the timeline speaks for, the reader's own, and
// the room's heroes — and the room's other state arrives untouched.
func TestLazyLoadedSync(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "mirror")
	carol := server.Register("carol", "hat")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	for _, guest := range []*Session{bob, carol} {
		server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/join", guest.Token, nil, http.StatusOK)
	}
	server.Send(bob, roomID, "txn-bob", "from bob")

	filter := `{"room":{"timeline":{"limit":1},"state":{"lazy_load_members":true}}}`
	synced, resp := server.Sync(alice, "?timeout=0&filter="+url.QueryEscape(filter))
	room, ok := synced.Rooms.Join[roomID]
	if !ok {
		t.Fatalf("the room is missing from the join section: %s", resp.Raw)
	}
	if len(room.Timeline.Events) != 1 || room.Timeline.Events[0].Sender != bob.UserID {
		t.Fatalf("the filter asked for one timeline event and got: %s", resp.Raw)
	}
	// Which memberships the state carries, and which names the summary offers.
	holding, heroes := map[string]bool{}, map[string]bool{}
	for _, hero := range room.Summary.Heroes {
		heroes[hero] = true
	}
	for _, event := range room.State.Events {
		if event.Type == matrix.TypeMember && event.StateKey != nil {
			holding[*event.StateKey] = true
		}
	}
	// Carol joined last and said nothing, which makes her one of the room's heroes — and a
	// hero the state does not vouch for is a name no client can render. The rule is a MUST:
	// "When lazy-loading room members is enabled, the membership events for the heroes MUST be
	// included in the `state`, unless they are redundant".
	//
	// This test asserted the opposite until 2026-12-04: it pinned the violation, naming carol
	// as somebody who had no business being in the state block. Amended rather than relaxed,
	// and written here so it is not "fixed" back; TestLazyLoadedSyncCarriesTheHeroesOfItsSummary
	// is where the promise is weighed on its own.
	if !heroes[carol.UserID] {
		t.Fatalf("%s joined last in a room of three and is not one of its heroes: %s", carol.UserID, resp.Raw)
	}
	if !holding[carol.UserID] {
		t.Errorf("a lazy loaded sync hides the membership of %s, whom its own summary names a hero: %s", carol.UserID, resp.Raw)
	}
	for member := range holding {
		if member != bob.UserID && member != alice.UserID && !heroes[member] {
			t.Errorf("a lazy loaded state block carries the membership of %s, who is neither a sender of the window, the reader, nor a hero of the room: %s", member, resp.Raw)
		}
	}
	// The room's other state is not what lazy loading is about: a client that cannot see the
	// room's join rules or power levels cannot show the room at all.
	kinds := map[string]bool{}
	for _, event := range room.State.Events {
		kinds[event.Type] = true
	}
	for _, want := range []string{matrix.TypeCreate, matrix.TypePowerLevels, matrix.TypeJoinRules} {
		if !kinds[want] {
			t.Errorf("the state block of a lazy loaded sync has no %s: %s", want, resp.Raw)
		}
	}
	// And the same sync with the flag off shows carol, which is the payload the flag bought back.
	plain := server.MustSync(alice, "?timeout=0&filter="+url.QueryEscape(`{"room":{"timeline":{"limit":1}}}`))
	shown := false
	for _, event := range plain.Rooms.Join[roomID].State.Events {
		if event.Type == matrix.TypeMember && event.StateKey != nil && *event.StateKey == carol.UserID {
			shown = true
		}
	}
	if !shown {
		t.Errorf("without lazy loading the sync is expected to carry the room's member state: %+v", plain.Rooms.Join[roomID].State)
	}
}

// TestIgnoredUsers checks MSC3023 on the server rather than the client: the words of somebody a
// user has ignored are not sent to them, an invite from them is not handed over at all, and their
// membership events still are, because a room a user can see has to be able to say who joined.
func TestIgnoredUsers(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "mirror")
	shared := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+shared+"/join", bob.Token, nil, http.StatusOK)

	server.MustDo(http.MethodPut, "/_matrix/client/v3/user/"+alice.UserID+"/account_data/"+matrix.TypeIgnoredUserList,
		alice.Token, map[string]any{"ignored_users": map[string]any{bob.UserID: map[string]any{}}}, http.StatusOK)

	server.Send(bob, shared, "txn-ignored", "you will not read this")
	other := server.CreateRoom(bob, map[string]any{"preset": "private_chat", "invite": []string{alice.UserID}})

	synced, resp := server.Sync(alice, "?timeout=0")
	if _, invited := synced.Rooms.Invite[other]; invited {
		t.Errorf("an invite from somebody on the ignore list was handed over: %s", resp.Raw)
	}
	for _, event := range synced.Rooms.Join[shared].Timeline.Events {
		if event.Sender == bob.UserID && event.Type != matrix.TypeMember {
			t.Errorf("the words of the ignored %s were sent to %s: %s", bob.UserID, alice.UserID, resp.Raw)
		}
	}
	joined := false
	for _, event := range synced.Rooms.Join[shared].Timeline.Events {
		if event.Type == matrix.TypeMember && event.StateKey != nil && *event.StateKey == bob.UserID {
			joined = true
		}
	}
	if !joined && !strings.Contains(string(resp.Raw), bob.UserID) {
		t.Errorf("the room cannot say that the ignored user is in it: %s", resp.Raw)
	}
	// Somebody not on the list is unaffected.
	carol := server.Register("carol", "hat")
	server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+shared+"/join", carol.Token, nil, http.StatusOK)
	server.Send(carol, shared, "txn-carol", "still readable")
	synced, resp = server.Sync(alice, "?timeout=0&since="+synced.NextBatch)
	spoken := false
	for _, event := range synced.Rooms.Join[shared].Timeline.Events {
		if event.Sender == carol.UserID {
			spoken = true
		}
	}
	if !spoken {
		t.Errorf("carol's message did not reach %s: %s", alice.UserID, resp.Raw)
	}
}

// chunkOf and stateOf read the two arrays of a /messages answer. The wire form of an event is not
// the shape the server holds it in, so the test reads the three keys it asks about.
func chunkOf(raw string) []wireEvent {
	var page struct {
		Chunk []wireEvent `json:"chunk"`
	}
	_ = json.Unmarshal([]byte(raw), &page)
	return page.Chunk
}

func stateOf(raw string) []wireEvent {
	var page struct {
		State []wireEvent `json:"state"`
	}
	_ = json.Unmarshal([]byte(raw), &page)
	return page.State
}

type wireEvent struct {
	Type     string  `json:"type"`
	StateKey *string `json:"state_key"`
	Sender   string  `json:"sender"`
}

// events of the wire form, read for the three keys the assertions ask about.

// TestLazyLoadedSyncCarriesTheHeroesOfItsSummary covers the one state promise lazy loading
// does not make: "When lazy-loading room members is enabled, the membership events for the
// heroes MUST be included in the `state`, unless they are redundant". A summary that names
// five people whose memberships the state hides is a room list that cannot render a single
// name, and a client which has to fetch the member list to name a room it is already syncing
// is exactly the round trip the rule exists to prevent.
//
// The room is synced with a timeline of one event, because on a first sync the memberships of
// a small room ride in the timeline itself and the rule excuses the state from repeating them
// — which is what the first version of this test tripped over, and why it is worth pinning
// that the state block stays empty when the timeline already speaks those keys.
func TestLazyLoadedSyncCarriesTheHeroesOfItsSummary(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	roomID := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	members := []*Session{server.Register("bob", "mirror")}
	for _, localpart := range []string{"w1", "w2", "w3", "w4", "w5", "w6", "w7"} {
		members = append(members, server.Register(localpart, "torch"))
	}
	for _, guest := range members {
		server.MustDo(http.MethodPost, "/_matrix/client/v3/rooms/"+roomID+"/join", guest.Token, nil, http.StatusOK)
	}
	speaker := members[0]
	server.Send(speaker, roomID, "spoken", "the one message this window holds")

	synced, resp := server.Sync(alice,
		"?timeout=0&filter="+url.QueryEscape(`{"room":{"timeline":{"limit":1},"state":{"lazy_load_members":true}}}`))
	room := server.joined(t, synced, roomID)
	if len(room.Timeline.Events) != 1 {
		t.Fatalf("the filter asked for a window of one event and the sync sent %d: %s",
			len(room.Timeline.Events), resp.Raw)
	}
	if len(room.Summary.Heroes) == 0 {
		t.Fatalf("the lazy loaded sync carries no heroes to look for: %s", resp.Raw)
	}
	if len(room.Summary.Heroes) != 5 {
		t.Errorf("a room of nine members named %d heroes, want the five the rule caps it at: %s",
			len(room.Summary.Heroes), resp.Raw)
	}

	// Sort what the sync sent into the three groups the rule speaks of: keys the timeline
	// already carries, memberships the state carries, and the people the room holds.
	spoken, holding, holds := map[string]bool{}, map[string]bool{}, map[string]bool{alice.UserID: true}
	for _, event := range room.Timeline.Events {
		if event.StateKey != nil {
			spoken[*event.StateKey] = true
		}
		if event.Type == matrix.TypeMessage {
			holds[event.Sender] = true
		}
	}
	for _, event := range room.State.Events {
		if event.Type == matrix.TypeMember && event.StateKey != nil {
			holding[*event.StateKey] = true
		}
	}
	for _, hero := range room.Summary.Heroes {
		if spoken[hero] {
			if holding[hero] {
				t.Errorf("%s speaks in the timeline of %s and their membership came again in the state, which is the redundancy the rule excuses: %s",
					hero, roomID, resp.Raw)
			}
			continue
		}
		if !holding[hero] {
			t.Errorf("%s is named a hero of %s and their membership event is not in the lazy loaded state, so no client can render the name: %s",
				hero, roomID, resp.Raw)
		}
	}
	if !holding[alice.UserID] {
		t.Errorf("a lazy loaded state block left out the reader's own membership of %s: %s", roomID, resp.Raw)
	}
	// Lazy loading still means what it says: a member who is nobody's hero, said nothing in
	// the window and is not the reader stays out of the state. Seven silent joins beside a
	// cap of five guarantee at least one such member.
	absent := 0
	for _, member := range members {
		if holds[member.UserID] || spoken[member.UserID] {
			continue
		}
		isHero := false
		for _, hero := range room.Summary.Heroes {
			if hero == member.UserID {
				isHero = true
			}
		}
		if !isHero && holding[member.UserID] {
			t.Errorf("%s is no hero, said nothing and is not the reader, and still arrived in the lazy loaded state of %s: %s",
				member.UserID, roomID, resp.Raw)
		}
		if !isHero {
			absent++
		}
	}
	if absent == 0 {
		t.Errorf("no member of the room was outside the heroes, so this room cannot show what lazy loading leaves out: %s", resp.Raw)
	}
}
