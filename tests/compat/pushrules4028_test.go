package compat

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/api"
)

// The two names of one rule: the MSC's own and the one servers shipped while it was still
// a proposal, which is the one settings screens of today look for.
const (
	encryptedEventRule        = ".m.rule.encrypted_event"
	encryptedEventRuleUnnamed = ".org.matrix.msc4028.encrypted_event"
)

// TestEncryptedEventsCanBePushedForTheClientToJudge is MSC4028 on the wire.
//
// A homeserver cannot tell whether an encrypted message mentions the person it is
// encrypted for: the mention is inside the ciphertext. A room set to
// "mentions and keywords only" therefore silences everything, because the rule that would
// have notified cannot read the event and the room's own rule beats the underride that
// pushes encrypted messages. The client could decide, if it were only handed the event.
//
// MSC4028's answer is one more override rule that matches every encrypted event and
// notifies, so the push arrives and the client re-runs the rules after decrypting. It is
// offered under both names, because Synapse shipped the unstable one and today's clients
// ask for that one by name.
func TestEncryptedEventsCanBePushedForTheClientToJudge(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")

	for _, ruleID := range []string{encryptedEventRule, encryptedEventRuleUnnamed} {
		rule := pushRuleOf(t, server, alice, "override", ruleID)
		if rule["default"] != true {
			t.Errorf("%s: default = %v, want true: a rule a person can switch off but never "+
				"has to write is a server default", ruleID, rule["default"])
		}
		if rule["enabled"] != false {
			t.Errorf("%s: enabled = %v, want false: pushing every encrypted event turns every "+
				"encrypted message into an unread notification until a client asks for it",
				ruleID, rule["enabled"])
		}
		if actions := actionsOf(rule["actions"]); !actions.notifies() || actions.hasTweak("highlight") {
			t.Errorf("%s: actions are %v, want a plain notify: the push wakes the client, it is "+
				"not itself a reason to light up a screen", ruleID, rule["actions"])
		}
		requireCondition(t, rule, ruleID, 0, map[string]any{
			"kind": "event_match", "key": "type", "pattern": "m.room.encrypted",
		})
	}

	// Position is the promise of the MSC: "just after the .m.rule.master push rule", so
	// the rule is seen before every other server default and a person's own rules are
	// still seen before that (the next test).
	order := ruleOrder(t, server.MustDo(http.MethodGet, "/_matrix/client/v3/pushrules/",
		alice.Token, nil, http.StatusOK).Body, "override")
	for i, want := range []string{".m.rule.master", encryptedEventRule, encryptedEventRuleUnnamed} {
		if order[i] != want {
			t.Fatalf("the override list starts %v, want %v first: %v",
				order[:3], []string{".m.rule.master", encryptedEventRule, encryptedEventRuleUnnamed}, order)
		}
		_ = i
	}

	// One rule, two names: a switch that moves one of them and leaves the other would
	// either ignore what the person switched, or keep pushing what they turned off.
	enable := func(ruleID string, on bool) {
		server.MustDo(http.MethodPut,
			"/_matrix/client/v3/pushrules/global/override/"+url.PathEscape(ruleID)+"/enabled",
			alice.Token, map[string]any{"enabled": on}, http.StatusOK)
	}
	for _, check := range []struct {
		via  string
		want bool
	}{
		{via: encryptedEventRuleUnnamed, want: true},
		{via: encryptedEventRule, want: false},
		{via: encryptedEventRuleUnnamed, want: true},
	} {
		enable(check.via, check.want)
		for _, ruleID := range []string{encryptedEventRule, encryptedEventRuleUnnamed} {
			if rule := pushRuleOf(t, server, alice, "override", ruleID); rule["enabled"] != check.want {
				t.Errorf("switching %s to %v left %s at %v", check.via, check.want, ruleID, rule["enabled"])
			}
		}
	}
}

// TestAMutedRoomStaysSilentWhileTheClientDecides is the "except for muted rooms" half, and
// the half that needs the ordering the specification states: the rules a person wrote are
// evaluated before the server defaults.
//
// Element mutes a room by writing an override rule of its own that names the room and
// asks for nothing. Mentions-and-keywords-only is the weaker thing: a room rule, which the
// override rules of the server are evaluated before. So one rule has to sit between the
// two — above every server default, below whatever the person wrote.
func TestAMutedRoomStaysSilentWhileTheClientDecides(t *testing.T) {
	server := NewServer(t)
	alice := server.Register("alice", "wonderland")
	bob := server.Register("bob", "rubberduck")

	// One room mentioned by nothing at all, so no other rule can be what notified: the
	// body carries no localpart and no m.mentions.
	room := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+room, bob.Token, nil, http.StatusOK)

	// "Mentions and keywords only" is a room rule that asks for nothing.
	server.MustDo(http.MethodPut, "/_matrix/client/v3/pushrules/global/room/"+url.PathEscape(room),
		alice.Token, map[string]any{"actions": []any{}, "enabled": true}, http.StatusOK)

	// A second room, muted outright: the MSC's own shape, an override rule the person wrote.
	muted := server.CreateRoom(alice, map[string]any{"preset": "public_chat"})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+muted, bob.Token, nil, http.StatusOK)
	server.MustDo(http.MethodPut, "/_matrix/client/v3/pushrules/global/override/"+url.PathEscape(muted),
		alice.Token, map[string]any{
			"conditions": []any{map[string]any{
				"kind": "event_match", "key": "room_id", "pattern": muted,
			}},
			"actions": []any{}, "enabled": true,
		}, http.StatusOK)

	// The encrypted-event rule on, under the name a settings screen of today uses.
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/pushrules/global/override/"+url.PathEscape(encryptedEventRuleUnnamed)+"/enabled",
		alice.Token, map[string]any{"enabled": true}, http.StatusOK)

	sendEncrypted := func(from *Session, roomID, txn string) string {
		resp := server.MustDo(http.MethodPut,
			"/_matrix/client/v3/rooms/"+roomID+"/send/m.room.encrypted/"+txn,
			from.Token, map[string]any{
				"algorithm":  "m.megolm.v1.aes-sha2",
				"sender_key": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"session_id": "one",
				"ciphertext": "AwgBEoQBAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
			}, http.StatusOK)
		return resp.String("event_id")
	}
	mentionsOnly := sendEncrypted(bob, room, "enc-1")
	quiet := sendEncrypted(bob, muted, "enc-2")
	// An ordinary message in the same mentions-only room stays quiet: the rule pushes
	// encrypted events, not everything.
	ordinary := server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/"+room+"/send/m.room.message/enc-plain",
		bob.Token, map[string]any{"msgtype": "m.text", "body": "an ordinary message"},
		http.StatusOK).String("event_id")

	seen := map[string]bool{}
	listed := server.MustDo(http.MethodGet, "/_matrix/client/v3/notifications", alice.Token, nil, http.StatusOK)
	for _, raw := range listed.Body["notifications"].([]any) {
		entry, _ := raw.(map[string]any)
		event, _ := entry["event"].(map[string]any)
		id, _ := event["event_id"].(string)
		seen[id] = true
	}
	if !seen[mentionsOnly] {
		t.Errorf("an encrypted event in a mentions-only room was never pushed, so the client was "+
			"never given the chance to decrypt and decide: %v", seen)
	}
	if seen[quiet] {
		t.Errorf("a room the person muted by hand still pushed: their own rule is the one the "+
			"specification evaluates first (%s)", muted)
	}
	if seen[ordinary] {
		t.Errorf("an ordinary message in a mentions-only room was pushed: the rule matches encrypted "+
			"events only (%s)", ordinary)
	}
}

// TestAnAccountWrittenBeforeTheEncryptedEventRuleIsGivenIt keeps the promise on the
// accounts that already exist: default rules are rows written once, so a rule this build
// learns has to arrive on an account written by the previous one — without touching what
// that person had switched off.
func TestAnAccountWrittenBeforeTheEncryptedEventRuleIsGivenIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lattice.db")
	server := NewServerWithDatabase(t, path, api.Config{})
	aged := server.Register("aged", "wonderland")

	// What an account of the previous release looks like: the same rows, minus the two new
	// ones, one rule the person had switched off, and the marker that says which set it holds.
	for _, ruleID := range []string{encryptedEventRule, encryptedEventRuleUnnamed} {
		server.MustDo(http.MethodDelete,
			"/_matrix/client/v3/pushrules/global/override/"+url.PathEscape(ruleID),
			aged.Token, nil, http.StatusOK)
	}
	server.MustDo(http.MethodPut,
		"/_matrix/client/v3/pushrules/global/override/.m.rule.reaction/enabled",
		aged.Token, map[string]any{"enabled": false}, http.StatusOK)
	if err := server.db.UserRepo.SetPushRulesVersion(aged.UserID, 5); err != nil {
		t.Fatalf("writing the rule set version the previous release leaves: %v", err)
	}
	if order := ruleOrder(t, server.MustDo(http.MethodGet, "/_matrix/client/v3/pushrules/",
		aged.Token, nil, http.StatusOK).Body, "override"); len(order) != 12 {
		t.Fatalf("the account is meant to hold twelve override rules without the new two, got %d: %v",
			len(order), order)
	}

	// A start is what runs the repair, so the account is read back from a new server.
	restarted := NewServerWithDatabase(t, path, api.Config{})
	body := restarted.MustDo(http.MethodGet, "/_matrix/client/v3/pushrules/",
		aged.Token, nil, http.StatusOK).Body
	order := ruleOrder(t, body, "override")
	if strings.Join(order[:3], " ") != ".m.rule.master "+encryptedEventRule+" "+encryptedEventRuleUnnamed {
		t.Fatalf("the repaired list does not start with the master rule and the two new ones: %v", order)
	}
	if len(order) != 14 {
		t.Fatalf("the repaired account holds %d override rules, want 14: %v", len(order), order)
	}
	if rule := pushRuleOf(t, restarted, aged, "override", ".m.rule.reaction"); rule["enabled"] != false {
		t.Errorf("the repair switched reaction notifications back on for somebody who turned them off")
	}
	for _, ruleID := range []string{encryptedEventRule, encryptedEventRuleUnnamed} {
		if rule := pushRuleOf(t, restarted, aged, "override", ruleID); rule["enabled"] != false {
			t.Errorf("%s arrived enabled: the repair must give an old account what a new one "+
				"gets, and a new one starts off (%v)", ruleID, rule["enabled"])
		}
	}
}
