package federation

// What this server hands a peer has to be readable by a server that enforces the
// specification instead of forgiving it. The two suites this repo runs - Lattice against
// Lattice, and Complement against Lattice - check the shape of an answer only as far as the
// receiver happens to be strict, and this server accepts things it must not send: an event
// named inside its own JSON, an auth event nobody was given.
//
// Both of those were found by inviting a real user on a real Synapse out of a real v11 room
// here. The invite came back `400 Invalid event JSON`, so no invite popup ever appeared, and
// the join that followed came back `500` from Synapse's own auth-chain assertion. Hence these
// wire-level tests, which assert what arrived rather than what the two ends agreed between
// them.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/eventcrypto"
	"github.com/enimatek-nl/lattice/internal/matrix"
)

// wireMessage is one request that reached a server, or the answer it wrote back.
type wireMessage struct {
	method string
	path   string
	body   []byte
}

// wire is a listener placed in front of a server. It forwards to the real app, so
// signatures still verify and the room still behaves; what it adds is that a test can read
// the bytes a peer was sent instead of inferring them from what the local room then holds.
type wire struct {
	requests  []wireMessage
	responses []wireMessage
}

// watch puts a listener in front of a server and hands back what passes through it.
func (c *cluster) watch(name string) *wire {
	t := c.t
	inner := c.byName(name).app.Handler()
	listened := &wire{}
	c.holders[name].set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading the body of %s %s: %v", r.Method, r.URL.Path, err)
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		listened.requests = append(listened.requests, wireMessage{r.Method, r.URL.Path, raw})
		captured := &capturedResponse{ResponseWriter: w, code: http.StatusOK, body: &bytes.Buffer{}}
		inner.ServeHTTP(captured, r)
		listened.responses = append(listened.responses, wireMessage{r.Method, r.URL.Path, captured.body.Bytes()})
	}))
	t.Cleanup(func() { c.restore(name) })
	return listened
}

// capturedResponse keeps the body a handler wrote so the test can read an answer.
type capturedResponse struct {
	http.ResponseWriter
	code int
	body *bytes.Buffer
}

func (c *capturedResponse) WriteHeader(code int) {
	c.code = code
	c.ResponseWriter.WriteHeader(code)
}

// Write passes the bytes to the peer and keeps a copy, because a listener that ate the body
// would look like a server that answers nothing at all.
func (c *capturedResponse) Write(p []byte) (int, error) {
	c.body.Write(p)
	return c.ResponseWriter.Write(p)
}

// first returns the earliest exchange whose path contains the given text.
func (w *wire) first(substring string) (request, response wireMessage, seen bool) {
	for i, msg := range w.requests {
		if strings.Contains(msg.path, substring) {
			return msg, w.responses[i], true
		}
	}
	return wireMessage{}, wireMessage{}, false
}

// countOf is how many requests reached a path, which is how a test tells a retried call from
// a single one.
func (w *wire) countOf(substring string) int {
	n := 0
	for _, msg := range w.requests {
		if strings.Contains(msg.path, substring) {
			n++
		}
	}
	return n
}

// TestInviteHandsThePeerAnEventOfTheRoomsVersion pins the bytes of a federated invite.
//
// A v3-and-later event is named by a hash over itself, and so carries no event_id inside -
// that is why the id is called a reference hash. This server added one anyway: the invite
// path took the stored JSON, which does hold an event_id of its own making, and passed it on.
// Synapse parses the event it is handed against the room's version and answered every invite
// into a v11 room with 400 Invalid event JSON, so the invited user saw no invite at all while
// the inviting room looked as if it had invited them.
func TestInviteHandsThePeerAnEventOfTheRoomsVersion(t *testing.T) {
	c := newCluster(t)
	one := c.one()
	alice := one.register("alice", "hunter2")
	bob := "@bob:" + serverTwo

	listened := c.watch(serverTwo)
	roomID := one.createRoom(alice, map[string]any{
		"preset": "private_chat", "name": "wired", "invite": []any{bob}})

	request, _, seen := listened.first("/invite/")
	if !seen {
		t.Fatal("no invite reached the peer")
	}
	var body matrix.Object
	if err := json.Unmarshal(request.body, &body); err != nil {
		t.Fatalf("the invite body is not JSON: %v", err)
	}
	if got := body["room_version"]; got != "11" {
		t.Errorf("room_version = %v, want 11: a peer not yet in the room can only parse the "+
			"event with the version it is given", got)
	}
	event, ok := body["event"].(matrix.Object)
	if !ok {
		t.Fatalf("event = %T, want an object", body["event"])
	}
	if got := event["room_id"]; got != roomID {
		t.Errorf("the invited event belongs to %v, not to the room that invited", got)
	}
	// The fields a receiving server has to read to place the event at all.
	for _, field := range []string{"type", "depth", "auth_events", "prev_events", "origin_server_ts",
		"hashes", "signatures", "sender", "state_key", "room_id"} {
		if _, has := event[field]; !has {
			t.Errorf("the invited event carries no %s", field)
		}
	}
	// Membership is content in the versions from 3 onwards, not a field of the event.
	content, _ := event["content"].(matrix.Object)
	if got := content["membership"]; got != matrix.MembershipInvite {
		t.Errorf("content.membership = %v, want invite", got)
	}
	if _, has := event["event_id"]; has {
		t.Errorf("the invited event names itself: event_id = %v. In room version 11 the id is the "+
			"reference hash over the event, so an event that contains one is not valid JSON for that "+
			"version - Synapse answers 400 Invalid event JSON and the invite never arrives.",
			event["event_id"])
	}
	if id, err := eventcrypto.EventID(event, "11"); err != nil {
		t.Errorf("the event handed over cannot even be hashed: %v", err)
	} else if _, has := body["event"].(matrix.Object)["event_id"]; has {
		_ = id
	}
	// The stripped state is the reason the invited user can show a room name before joining.
	state, ok := body["invite_room_state"].([]any)
	if !ok || len(state) == 0 {
		t.Fatalf("invite_room_state = %v, want the stripped state of the room", body["invite_room_state"])
	}
	for _, entry := range state {
		item, ok := entry.(matrix.Object)
		if !ok {
			t.Errorf("stripped state entry %T is not an object", entry)
			continue
		}
		if _, has := item["event_id"]; has {
			t.Errorf("stripped state %v names itself too", item["type"])
		}
	}
}

// TestInviteKeepsTheAnswerThatRefusedIt is about what an operator is told.
//
// The older invite endpoint used to be tried after any failure, and its answer replaced the
// real one. For a v11 room the older endpoint is a different question - it carries no room
// version, so the peer parses the event as the oldest format - and so it refused with
// `Missing params: ['type', 'depth']`. That sentence was what this server logged, and it
// pointed at a field that was present all along.
func TestInviteKeepsTheAnswerThatRefusedIt(t *testing.T) {
	c := newCluster(t)
	one := c.one()
	alice := one.register("alice", "hunter2")
	bob := "@bob:" + serverTwo

	c.blackout(serverTwo)
	roomID := one.createRoom(alice, map[string]any{
		"preset": "private_chat", "invite": []any{bob}})

	refused := &wire{}
	c.holders[serverTwo].set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refused.requests = append(refused.requests, wireMessage{r.Method, r.URL.Path, nil})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		if strings.Contains(r.URL.Path, "/v2/") {
			_, _ = w.Write([]byte(`{"errcode":"M_BAD_JSON","error":"Invalid event JSON"}`))
			return
		}
		_, _ = w.Write([]byte(`{"errcode":"M_BAD_JSON","error":"Missing params: ['type', 'depth']"}`))
	}))
	t.Cleanup(func() { c.restore(serverTwo) })

	err := one.svc.InviteRemoteServer(c.t.Context(), roomID, bob)
	if err == nil {
		t.Fatal("an invite the peer refused reported no error")
	}
	if !strings.Contains(err.Error(), "Invalid event JSON") {
		t.Errorf("the error was %q: it has to carry the peer's refusal of the invite itself", err)
	}
	if strings.Contains(err.Error(), "Missing params") {
		t.Errorf("the error quoted the older endpoint instead: %q", err)
	}
	if n := refused.countOf("/v1/invite/"); n != 0 {
		t.Errorf("the older invite endpoint was called %d times for a refusal, not for a missing endpoint", n)
	}
}

// TestSendJoinHandsOverEveryAuthEventItCites is the rule Synapse enforces and this server
// did not know about.
//
// A server joining a room owns nothing of it, so it cannot look up an auth event: every id in
// every auth_events list of the events handed over has to be an event the same answer brought.
// Synapse dropped all ten events of a real v11 join for want of one - the room's create event
// - then tripped its own assertion about auth chain coverage and answered its client with a
// 500. This server sent no auth_chain at all once the member list was trimmed, and never
// noticed, because a Lattice missing an auth event goes and fetches it.
func TestSendJoinHandsOverEveryAuthEventItCites(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "hunter2")
	bob := two.register("bob", "hunter2")

	listened := c.watch(serverOne)
	roomID := one.createRoom(alice, map[string]any{
		"preset": "private_chat", "name": "wired", "invite": []any{bob.UserID}})
	two.join(bob, roomID)

	request, answer, seen := listened.first("/send_join/")
	if !seen {
		t.Fatal("the guest never sent a join to the host")
	}
	var joinEvent matrix.Object
	if err := json.Unmarshal(request.body, &joinEvent); err != nil {
		t.Fatalf("the join event is not JSON: %v", err)
	}
	var handed matrix.Object
	if err := json.Unmarshal(answer.body, &handed); err != nil {
		t.Fatalf("the send_join answer is not JSON: %v", err)
	}
	// The answer a guest with the member trim asked for is the interesting one, and the real
	// join here asks for the ordinary one, so the same question is asked again with the trim on.
	trimmed, err := one.svc.ServeSendJoin(t.Context(), roomID, joinIDOf(request.path), joinEvent,
		serverTwo, true, true)
	if err != nil {
		t.Fatalf("answering a trimmed send_join: %v", err)
	}
	for _, answer := range []matrix.Object{handed, trimmed} {
		if _, has := answer["auth_chain"]; !has {
			t.Error("the answer carries no auth_chain")
			continue
		}
		if got := answer["membership"]; got != matrix.MembershipJoin {
			t.Errorf("membership = %v, want join", got)
		}
		missing := uncoveredAuthEvents(answer, joinEvent, "11")
		if len(missing) > 0 {
			t.Errorf("the answer cites auth events it does not bring: %s", strings.Join(missing, ", "))
		}
	}
	// MSC4095: the trim is of the other members, never of the events that authorise this join.
	if omitted, _ := trimmed["members_omitted"].(bool); !omitted {
		t.Error("members_omitted was not reported with a trimmed state")
	}
	keep := membershipEventsOf(trimmed, bob.UserID)
	if len(keep) == 0 {
		t.Error("the trimmed state holds no member event of the joining user")
	}
	// MSC4095 says what the state already carries is not shipped again as an auth event - and the
	// room here is version 11, where an event carries no `event_id` of its own, so this only holds
	// for a server that names events the way its peer will: by the hash. Before that, the trim
	// matched nothing at all and the chain went out twice.
	// The join this request carries is not news to the server that sent it, and it is not part of
	// the state the answer describes: Synapse computes the chain from the state before the join.
	// Ours was computed from the state afterwards, so the join rode along in `auth_chain` - and in
	// a trimmed answer that contradicts the trim, because a membership is exactly what was left out.
	if id, err := eventcrypto.EventID(joinEvent, "11"); err == nil {
		for name, answer := range map[string]matrix.Object{"the answer asked for": handed, "the trimmed answer": trimmed} {
			for _, entry := range answer["auth_chain"].([]any) {
				event, _ := entry.(matrix.Object)
				if event == nil {
					continue
				}
				chainID, _ := event["event_id"].(string)
				if chainID == "" {
					chainID, _ = eventcrypto.EventID(event, "11")
				}
				if chainID == id {
					t.Errorf("%s carries the join event %s in its auth chain, which the peer wrote itself", name, id)
				}
			}
		}
	}

	repeated := repeatedBetween(trimmed, "11")
	if len(repeated) > 0 {
		t.Errorf("the trimmed answer sends %d event(s) twice, in `state` and in `auth_chain`: %s",
			len(repeated), strings.Join(repeated, ", "))
	}
}

// repeatedBetween names the events an answer carries in both `state` and `auth_chain`, identifying
// them the way a receiving server does: by the hash, for the room versions that write no
// `event_id` inside an event.
func repeatedBetween(answer matrix.Object, version string) []string {
	idOf := func(entry any) string {
		event, ok := entry.(matrix.Object)
		if !ok {
			return ""
		}
		if id, _ := event["event_id"].(string); id != "" {
			return id
		}
		id, err := eventcrypto.EventID(event, version)
		if err != nil {
			return ""
		}
		return id
	}
	held := map[string]bool{}
	for _, entry := range answer["state"].([]any) {
		if id := idOf(entry); id != "" {
			held[id] = true
		}
	}
	dupes := []string{}
	for _, entry := range answer["auth_chain"].([]any) {
		if id := idOf(entry); id != "" && held[id] {
			dupes = append(dupes, id)
		}
	}
	return dupes
}

// joinIDOf is the event id the peer's path names for this join.
func joinIDOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

// uncoveredAuthEvents returns the auth events an answer cites without bringing, naming them
// the way a peer would: by id, with the citing event beside it.
//
// An event of a version with derived ids carries no event_id of its own, so the id of an event
// is computed the way the receiving server computes it.
func uncoveredAuthEvents(answer matrix.Object, joinEvent matrix.Object, version string) []string {
	brought := map[string]bool{}
	gathered := []matrix.Object{}
	for _, section := range []string{"state", "auth_chain"} {
		list, _ := answer[section].([]any)
		for _, entry := range list {
			event, ok := entry.(matrix.Object)
			if !ok {
				continue
			}
			gathered = append(gathered, event)
			if id, ok := event["event_id"].(string); ok {
				brought[id] = true
				continue
			}
			if id, err := eventcrypto.EventID(event, version); err == nil {
				brought[id] = true
			}
		}
	}
	if id, err := eventcrypto.EventID(joinEvent, version); err == nil {
		brought[id] = true
	} else {
		return []string{"the join event cannot be hashed: " + err.Error()}
	}
	var missing []string
	for _, event := range append(gathered, joinEvent) {
		cited, _ := event["auth_events"].([]any)
		for _, entry := range cited {
			id := authEventID(entry)
			if id == "" || brought[id] {
				continue
			}
			missing = append(missing, fmt.Sprintf("%s of %v cites %s", shortID(id), event["type"], shortID(id)))
		}
	}
	return missing
}

// authEventID reads an entry of an auth_events list, which is a bare id in the versions that
// derive their ids and a pair elsewhere.
func authEventID(entry any) string {
	switch value := entry.(type) {
	case string:
		return value
	case []any:
		if len(value) > 0 {
			if id, ok := value[0].(string); ok {
				return id
			}
		}
	}
	return ""
}

// membershipEventsOf is the state's member events of one user.
func membershipEventsOf(answer matrix.Object, user string) []any {
	list, _ := answer["state"].([]any)
	var out []any
	for _, entry := range list {
		event, ok := entry.(matrix.Object)
		if !ok {
			continue
		}
		if event["type"] == matrix.TypeMember && event["state_key"] == user {
			out = append(out, entry)
		}
	}
	return out
}

// shortID keeps an event id readable in a failure message.
func shortID(id string) string {
	if len(id) > 14 {
		return id[:14]
	}
	return id
}
