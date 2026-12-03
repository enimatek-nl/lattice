package federation

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// `make_join`, `make_knock` and `make_leave` answer one question in three corners of the
// protocol: which events must a membership the asking server is about to sign build on.
// The answer is a shape and not an authorisation — the room decides that when the signed
// event arrives — which is why all three are worth pinning from the outside: a shape that
// is subtly wrong surfaces as a refusal by the peer's own auth rules, far from the code
// that built it.
//
// The three differ in two places, and both are pinned here. Only a join names a witness,
// and only a join or a leave reports what the membership being replaced held; a knock
// carries neither, because a knock ends nothing it could explain.

// shapeOf reads the room version and the event template out of a make_* answer, failing
// the test on anything that is not the pair the specification describes.
func shapeOf(t *testing.T, answer response) (string, matrix.Object) {
	t.Helper()
	if answer.Status != http.StatusOK {
		t.Fatalf("make_* answered %d: %s", answer.Status, answer.Raw)
	}
	version, _ := answer.Body["room_version"].(string)
	if version == "" {
		t.Fatalf("the answer carries no room version: %s", answer.Raw)
	}
	event, ok := answer.Body["event"].(map[string]any)
	if !ok {
		t.Fatalf("the answer carries no event: %s", answer.Raw)
	}
	return version, event
}

// assertMembershipShape pins what every membership template owes its peer, whatever the
// membership is: it names this room, this user on both sides of the membership, and the
// graph it would attach to.
func assertMembershipShape(t *testing.T, event matrix.Object, roomID, userID, membership string) {
	t.Helper()
	if event["type"] != matrix.TypeMember {
		t.Errorf("the template's type is %v, want %s", event["type"], matrix.TypeMember)
	}
	if event["room_id"] != roomID {
		t.Errorf("the template names room %v, want %s", event["room_id"], roomID)
	}
	if event["sender"] != userID || event["state_key"] != userID {
		t.Errorf("the template is sender %v state_key %v, want %s on both",
			event["sender"], event["state_key"], userID)
	}
	content, ok := event["content"].(map[string]any)
	if !ok {
		t.Fatalf("the template carries no content: %v", event["content"])
	}
	if content["membership"] != membership {
		t.Errorf("the template's membership is %v, want %s", content["membership"], membership)
	}
	if ts, ok := event["origin_server_ts"].(float64); !ok || ts <= 0 {
		t.Errorf("the template's origin_server_ts is %v, want a positive number", event["origin_server_ts"])
	}
	if depth, ok := event["depth"].(float64); !ok || depth < 1 {
		t.Errorf("the template's depth is %v, want at least 1", event["depth"])
	}
	// Both lists have to be there and non-empty. A template that cites no leaf is signed
	// into a fork of its own, and one with no auth chain is refused on arrival.
	if leaves := idList(t, event["prev_events"]); len(leaves) == 0 {
		t.Errorf("the template cites no prev_events: %v", event["prev_events"])
	}
	if auth := idList(t, event["auth_events"]); len(auth) == 0 {
		t.Errorf("the template cites no auth_events: %v", event["auth_events"])
	}
}

// idList reads a list of event ids, which is a list of strings on the wire.
func idList(t *testing.T, value any) []string {
	t.Helper()
	entries, ok := value.([]any)
	if !ok {
		t.Fatalf("an id list arrived as %T: %v", value, value)
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		id, ok := entry.(string)
		if !ok {
			t.Fatalf("an id in the list is %T: %v", entry, entry)
		}
		out = append(out, id)
	}
	return out
}

// makeEndpoints are the three questions, as paths a peer signs.
var makeEndpoints = []struct {
	name string
	path func(version, roomID, userID string) string
}{
	{name: "make_join", path: func(version, roomID, userID string) string {
		return "/_matrix/federation/v1/make_join/" + roomID + "/" + userID + "?ver=" + url.QueryEscape(version)
	}},
	{name: "make_knock", path: func(_, roomID, userID string) string {
		return "/_matrix/federation/v1/make_knock/" + roomID + "/" + userID
	}},
	{name: "make_leave", path: func(_, roomID, userID string) string {
		return "/_matrix/federation/v1/make_leave/" + roomID + "/" + userID
	}},
}

// TestMakeLeaveAnswersTheShapeOfADeparture pins the answer a server gets for a user who is
// in the room: the shape of a leave, and — because the room's own server is the only one
// that knows what the departure ends — what the membership held before it.
func TestMakeLeaveAnswersTheShapeOfADeparture(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := shareRoomByJoin(t, one, two, alice, bob)

	version, event := shapeOf(t, federationGET(t, two, one,
		"/_matrix/federation/v1/make_leave/"+roomID+"/"+bob.UserID))
	assertMembershipShape(t, event, roomID, bob.UserID, matrix.MembershipLeave)
	if version == "" {
		t.Error("the answer carries no room version")
	}

	// The unsigned block is neither signed nor hashed, and it is the difference between a
	// client seeing "bob left" and seeing "bob's invite was withdrawn".
	unsigned, ok := event["unsigned"].(map[string]any)
	if !ok {
		t.Fatalf("a leave of a joined user answers no unsigned block: %v", event["unsigned"])
	}
	previous, ok := unsigned["prev_content"].(map[string]any)
	if !ok {
		t.Fatalf("the unsigned block names no prev_content: %v", unsigned)
	}
	if previous["membership"] != matrix.MembershipJoin {
		t.Errorf("prev_content holds membership %v, want %s", previous["membership"], matrix.MembershipJoin)
	}
	if unsigned["prev_sender"] != bob.UserID {
		t.Errorf("the unsigned block names prev_sender %v, want %s", unsigned["prev_sender"], bob.UserID)
	}
}

// TestMakeKnockAnswersTheShapeOfAKnock is the same shape with the two join-and-leave-only
// parts missing: no witness to name, and no previous membership to explain.
func TestMakeKnockAnswersTheShapeOfAKnock(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	cara := two.register("cara", "piano")
	roomID := shareRoomByJoin(t, one, two, alice, bob)

	_, event := shapeOf(t, federationGET(t, two, one,
		"/_matrix/federation/v1/make_knock/"+roomID+"/"+cara.UserID))
	assertMembershipShape(t, event, roomID, cara.UserID, matrix.MembershipKnock)

	if _, held := event["content"].(map[string]any)["join_authorised_via_users_server"]; held {
		t.Error("a knock template names a witness; only a restricted join needs one")
	}
	// A knock by a user this room never held has nothing to report about a membership it
	// did not end.
	if unsigned := event["unsigned"]; unsigned != nil {
		t.Errorf("a knock by a user this room never held answers an unsigned block: %v", unsigned)
	}
}

// TestMakeJoinNegotiatesTheRoomVersion pins the rule that belongs to the join alone: the
// room's version is the holder's to name, and the versions a peer offers are the room's to
// refuse — with the version it holds, because "no version in common" teaches a peer nothing
// until it knows which version was missing.
func TestMakeJoinNegotiatesTheRoomVersion(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := shareRoomByJoin(t, one, two, alice, bob)

	// The room's own version, read from an endpoint that does not negotiate.
	version, _ := shapeOf(t, federationGET(t, two, one,
		"/_matrix/federation/v1/make_leave/"+roomID+"/"+bob.UserID))

	refused := federationGET(t, two, one,
		"/_matrix/federation/v1/make_join/"+roomID+"/"+bob.UserID+"?ver="+url.QueryEscape(version+"-never-spoken"))
	if refused.Status != http.StatusBadRequest {
		t.Fatalf("a version the room is not was answered %d: %s", refused.Status, refused.Raw)
	}
	if got := refused.errCode(); got != string(matrix.ErrCodeIncompatibleRoomVer) {
		t.Errorf("the refusal is %s, want %s", got, matrix.ErrCodeIncompatibleRoomVer)
	}
	if named, _ := refused.Body["room_version"].(string); named != version {
		t.Errorf("the refusal carries room_version %q, want the room's own %q", named, version)
	}

	// Offered the room's own version back, the join is answered.
	_, event := shapeOf(t, federationGET(t, two, one,
		"/_matrix/federation/v1/make_join/"+roomID+"/"+bob.UserID+"?ver="+url.QueryEscape(version)))
	assertMembershipShape(t, event, roomID, bob.UserID, matrix.MembershipJoin)
}

// TestMakeEndpointsRefuseWhatTheyCannotAnswer walks the refusals all three share: a room
// this server does not hold, a name that is not a user id, and a server the room has
// excluded.
func TestMakeEndpointsRefuseWhatTheyCannotAnswer(t *testing.T) {
	c := newCluster(t)
	one, two := c.one(), c.two()
	alice := one.register("alice", "wonderland")
	bob := two.register("bob", "rubberduck")
	roomID := shareRoomByJoin(t, one, two, alice, bob)
	version, _ := shapeOf(t, federationGET(t, two, one,
		"/_matrix/federation/v1/make_leave/"+roomID+"/"+bob.UserID))

	for _, endpoint := range makeEndpoints {
		// A room this server holds nothing for is not a room it can shape a membership for.
		unknown := federationGET(t, two, one, endpoint.path(version, "!absent:"+one.name, bob.UserID))
		if unknown.Status != http.StatusNotFound || unknown.errCode() != string(matrix.ErrCodeNotFound) {
			t.Errorf("%s for a room this server does not hold: %d %s, want 404 %s",
				endpoint.name, unknown.Status, unknown.Raw, matrix.ErrCodeNotFound)
		}

		// A name that is not a user id is not a membership template either: the peer could
		// sign nothing usable with it.
		unnamed := federationGET(t, two, one, endpoint.path(version, roomID, "not-a-user-id"))
		if unnamed.Status != http.StatusBadRequest {
			t.Errorf("%s for a name that is not a user id: %d %s, want 400",
				endpoint.name, unnamed.Status, unnamed.Raw)
		}
	}

	// The room closes its door on the asking server. The exclusion is read before the graph
	// is, so an excluded peer learns nothing about the room's shape.
	one.mustDo(http.StatusOK, http.MethodPut,
		"/_matrix/client/v3/rooms/"+roomID+"/state/"+matrix.TypeServerACL, alice.Token,
		matrix.Object{"deny": []any{two.name}})

	for _, endpoint := range makeEndpoints {
		excluded := federationGET(t, two, one, endpoint.path(version, roomID, bob.UserID))
		if excluded.Status != http.StatusForbidden || excluded.errCode() != string(matrix.ErrCodeForbidden) {
			t.Errorf("%s from a server the room excludes: %d %s, want 403 %s",
				endpoint.name, excluded.Status, excluded.Raw, matrix.ErrCodeForbidden)
		}
	}
}
