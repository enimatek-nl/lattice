package unit

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/push"
	"github.com/enimatek-nl/lattice/internal/service"
)

// TestPushRuleOrder pins the precedence of rule kinds. The specification
// evaluates the kinds in a fixed order and stops at the first rule that matches,
// so an override rule always beats a content rule and both beat the underride
// rules that describe "everything else".
func TestPushRuleOrder(t *testing.T) {
	in := []*persist.PushRule{
		{Kind: "underride", RuleID: ".m.rule.message"},
		{Kind: "sender", RuleID: "@alice:example.com"},
		{Kind: "underride", RuleID: ".m.rule.default"},
		{Kind: "content", RuleID: ".m.rule.contains_user_name"},
		{Kind: "override", RuleID: ".m.rule.master"},
		{Kind: "room", RuleID: "!room:example.com"},
		{Kind: "nonsense", RuleID: "first"},
		{Kind: "nonsense", RuleID: "second"},
	}
	want := []string{
		".m.rule.master", ".m.rule.contains_user_name", "!room:example.com",
		"@alice:example.com", ".m.rule.message", ".m.rule.default", "first", "second",
	}
	got := push.OrderRules(in)
	if len(got) != len(want) {
		t.Fatalf("OrderRules dropped rules: %d in, %d out", len(in), len(got))
	}
	for i, rule := range got {
		if rule.RuleID != want[i] {
			t.Errorf("rule %d = %s (%s), want %s", i, rule.RuleID, rule.Kind, want[i])
		}
	}
	// Ordering must not reorder rules inside a kind: the position a client stored
	// is what decides between two rules of the same kind.
	inside := push.OrderRules([]*persist.PushRule{
		{Kind: "override", RuleID: "b", Positions: 2},
		{Kind: "override", RuleID: "a", Positions: 1},
	})
	if inside[0].RuleID != "b" || inside[1].RuleID != "a" {
		t.Errorf("rules inside one kind were reordered: %s, %s", inside[0].RuleID, inside[1].RuleID)
	}
}

// TestAPersonsOwnRuleIsEvaluatedBeforeTheServerDefaults pins the precedence the
// specification states for predefined rules and MSC4028 builds on: inside one kind, the
// rules an account wrote itself are evaluated before the server defaults, because a
// settings screen that mutes a room writes a rule and expects to be obeyed.
// `.m.rule.master` is the one default the specification puts above everything.
func TestAPersonsOwnRuleIsEvaluatedBeforeTheServerDefaults(t *testing.T) {
	in := []*persist.PushRule{
		{Kind: "override", RuleID: ".m.rule.master", Default: true},
		{Kind: "override", RuleID: ".m.rule.encrypted_event", Default: true},
		// Written afterwards by a client, so it carries a later position: precedence is
		// not the order things were inserted.
		{Kind: "override", RuleID: "!room:example.com", Positions: 9},
		{Kind: "override", RuleID: ".m.rule.contains_display_name", Default: true},
		{Kind: "override", RuleID: "keyword-cat", Positions: 10},
	}
	want := []string{".m.rule.master", "!room:example.com", "keyword-cat",
		".m.rule.encrypted_event", ".m.rule.contains_display_name"}
	got := push.OrderRules(in)
	if len(got) != len(want) {
		t.Fatalf("OrderRules dropped rules: %d in, %d out", len(in), len(got))
	}
	for i, rule := range got {
		if rule.RuleID != want[i] {
			t.Errorf("rule %d = %s, want %s", i, rule.RuleID, want[i])
		}
	}
	// Two rules of one class - both written by the account, or both defaults - keep the
	// order they arrived in, which is the order the repository lists them: by the position
	// a client stored.
	inside := push.OrderRules([]*persist.PushRule{
		{Kind: "override", RuleID: "second-word", Positions: 2},
		{Kind: "override", RuleID: "first-word", Positions: 1},
	})
	if inside[0].RuleID != "second-word" || inside[1].RuleID != "first-word" {
		t.Errorf("rules of one class were reordered: %s, %s", inside[0].RuleID, inside[1].RuleID)
	}
}

// TestGlobMatch pins the pattern language of event_match conditions. A pattern
// without a star is a whole word match, which is what stops the mention rule for
// "bob" from firing on "bobby"; a star matches any run of characters.
func TestGlobMatch(t *testing.T) {
	tests := []struct {
		pattern, value string
		want           bool
		comment        string
	}{
		{pattern: "", value: "anything", want: true, comment: "no pattern constrains the value"},
		{pattern: "m.text", value: "m.text", want: true},
		{pattern: "m.text", value: "m.image", want: false},
		{pattern: "bob", value: "hi bob!", want: true, comment: "a word match, case insensitive"},
		{pattern: "bob", value: "bobby", want: false, comment: "no substring mentions"},
		{pattern: "BOB", value: "Hi Bob", want: true},
		{pattern: "*ball*", value: "snap ball", want: true},
		{pattern: "*.example.com", value: "a.example.com", want: true},
		{pattern: "*.example.com", value: "example.com.evil.net", want: false},
		{pattern: "a*b*c", value: "axxbyyc", want: true, comment: "the parts must appear in order"},
		{pattern: "a*b*c", value: "axxcyy", want: false},
		{pattern: "a*", value: "a", want: true, comment: "a star may match nothing"},
		{pattern: "*a*b*", value: "zzazzbzz", want: true},
		{pattern: "m.room.*", value: "m.room.message", want: true},
		{pattern: "m.room.*", value: "m.room", want: false, comment: "the suffix has to be there"},
	}
	for _, tt := range tests {
		if got := push.GlobMatch(tt.pattern, tt.value); got != tt.want {
			t.Errorf("GlobMatch(%q, %q) = %v, want %v (%s)", tt.pattern, tt.value, got, tt.want, tt.comment)
		}
	}
}

// TestWordContains pins the word boundaries of a mention. Anything that is not a
// letter, a digit or a non-ASCII byte separates words, so "bob" is mentioned by
// "bob." and "(bob)" but not by "bobby" or "12bob".
func TestWordContains(t *testing.T) {
	tests := []struct {
		haystack, needle string
		want             bool
		comment          string
	}{
		{haystack: "hi bob", needle: "bob", want: true},
		{haystack: "bob.", needle: "bob", want: true},
		{haystack: "(bob)", needle: "bob", want: true},
		{haystack: "bobby", needle: "bob", want: false},
		{haystack: "12bob", needle: "bob", want: false, comment: "a digit continues the word"},
		{haystack: "Hi Bob", needle: "bob", want: true, comment: "matching is case insensitive"},
		{haystack: "un café!", needle: "café", want: true, comment: "non-ASCII letters are word bytes"},
		{haystack: "café", needle: "caf", want: false},
		{haystack: "bob bob", needle: "bob", want: true},
		{haystack: "bobbob", needle: "bob", want: false},
		{haystack: "", needle: "bob", want: false},
		{haystack: "bob", needle: "", want: false, comment: "an empty name mentions nobody"},
		{haystack: "a b c", needle: "b c", want: true, comment: "a needle may span words"},
	}
	for _, tt := range tests {
		if got := push.WordContains(tt.haystack, tt.needle); got != tt.want {
			t.Errorf("WordContains(%q, %q) = %v, want %v (%s)", tt.haystack, tt.needle, got, tt.want, tt.comment)
		}
	}
}

// TestCompareCount pins the "is" expression of a room_member_count condition,
// which the specification writes as an inequality.
func TestCompareCount(t *testing.T) {
	tests := []struct {
		is      string
		count   int
		want    bool
		comment string
	}{
		{is: "==2", count: 2, want: true},
		{is: "=2", count: 2, want: true, comment: "a single equals sign is the same thing"},
		{is: "2", count: 2, want: true, comment: "a bare number means equality"},
		{is: ">=2", count: 2, want: true},
		{is: ">=2", count: 1, want: false},
		{is: ">2", count: 2, want: false},
		{is: "<=3", count: 3, want: true},
		{is: "<3", count: 3, want: false},
		{is: " >= 3 ", count: 4, want: true, comment: "spaces around the number are tolerated"},
		{is: "", count: 0, want: false, comment: "no expression matches nothing"},
		{is: "abc", count: 0, want: false},
		{is: ">=abc", count: 0, want: false},
	}
	for _, tt := range tests {
		if got := push.CompareCount(tt.is, tt.count); got != tt.want {
			t.Errorf("CompareCount(%q, %d) = %v, want %v", tt.is, tt.count, got, tt.want)
		}
	}
}

// TestPushActions pins the two reads of a matched rule's actions: whether the
// rule notifies at all, and which tweaks it sets.
func TestPushActions(t *testing.T) {
	notify := matrix.Array{"notify", matrix.Object{"set_tweak": "sound", "value": "default"}}
	dontNotify := matrix.Array{"dont_notify"}
	highlight := matrix.Array{"notify", matrix.Object{"set_tweak": "highlight", "value": true}}
	count := matrix.Array{"notify", matrix.Object{"set_tweak": "count"}}

	tests := []struct {
		actions   matrix.Array
		notifies  bool
		highlight bool
		sound     bool
		comment   string
	}{
		{actions: notify, notifies: true, sound: true},
		{actions: dontNotify, notifies: false},
		{actions: highlight, notifies: true, highlight: true},
		{actions: count, notifies: true},
		{actions: matrix.Array{}, notifies: false},
		{actions: matrix.Array{matrix.Object{"set_tweak": "highlight"}}, notifies: false, highlight: true,
			comment: "a tweak without a notify action sets the tweak but does not notify"},
	}
	for _, tt := range tests {
		if got := push.Notifies(tt.actions); got != tt.notifies {
			t.Errorf("Notifies(%v) = %v, want %v", tt.actions, got, tt.notifies)
		}
		if got := push.HasTweak(tt.actions, "highlight"); got != tt.highlight {
			t.Errorf("HasTweak(%v, highlight) = %v, want %v", tt.actions, got, tt.highlight)
		}
		if got := push.HasTweak(tt.actions, "sound"); got != tt.sound {
			t.Errorf("HasTweak(%v, sound) = %v, want %v", tt.actions, got, tt.sound)
		}
	}
}

// TestEventFieldValue pins the dotted keys an event_match condition may name.
func TestEventFieldValue(t *testing.T) {
	event := &persist.Event{
		EventID: "$event", RoomID: "!room:example.com", Type: matrix.TypeMessage, Sender: "@alice:example.com",
	}
	content := matrix.Object{"msgtype": "m.text", "body": "hello", "emote": true}
	tests := []struct {
		key, want string
		comment   string
	}{
		{key: "type", want: matrix.TypeMessage},
		{key: "sender", want: "@alice:example.com"},
		{key: "room_id", want: "!room:example.com"},
		{key: "event_id", want: "$event"},
		{key: "content.msgtype", want: "m.text"},
		{key: "content.body", want: "hello"},
		{key: "content.emote", want: "", comment: "only string values can match"},
		{key: "content.missing", want: ""},
		{key: "content", want: "", comment: "a bare content key names no field"},
		{key: "origin_server_ts", want: "", comment: "the specification defines no comparison for it"},
	}
	for _, tt := range tests {
		if got := push.EventFieldValue(event, content, tt.key); got != tt.want {
			t.Errorf("EventFieldValue(%q) = %q, want %q (%s)", tt.key, got, tt.want, tt.comment)
		}
	}
}

// TestPropertyValuePaths pins the raw values a condition can name, as the
// appendices define a dot-separated property path: a backslash escapes the dot or
// backslash that follows it, and other escape sequences are left as they came. The
// v1.7 mention rules are why this matters — they read `content.m\.mentions.room`,
// one property called m.mentions.
func TestPropertyValuePaths(t *testing.T) {
	event := &persist.Event{
		EventID: "$event", RoomID: "!room:example.com", Type: matrix.TypeMessage,
		Sender: "@alice:example.com", StateKey: "@alice:example.com",
	}
	content := matrix.Object{
		"body": "hello",
		"m.mentions": matrix.Object{
			"user_ids": []any{"@bob:example.com", "@carol:example.com"},
			"room":     true,
		},
		"m.relates_to": matrix.Object{"rel_type": "m.replace", "event_id": "$root"},
		"m.federate":   true,
		"count":        float64(3),
		"odd.name":     "dotted",
		`m\back`:       "backslash",
	}
	tests := []struct {
		key     string
		want    any
		present bool
		comment string
	}{
		{key: "state_key", want: "@alice:example.com", present: true,
			comment: "the name of a state event is readable, which is how room.server_acl says state event"},
		{key: "type", want: matrix.TypeMessage, present: true},
		{key: `content.m\.mentions.room`, want: true, present: true,
			comment: "an escaped dot names one property"},
		{key: `content.m\.mentions.user_ids`, want: content["m.mentions"].(matrix.Object)["user_ids"], present: true},
		{key: `content.m\.relates_to.rel_type`, want: "m.replace", present: true},
		{key: "content.m.mentions.room", present: false,
			comment: "without the escapes the path walks into an object called m, which is not there"},
		{key: `content.odd\.name`, want: "dotted", present: true},
		{key: `content.m\\back`, want: "backslash", present: true,
			comment: "an escaped backslash is one backslash in a property name"},
		{key: `content.m\xmentions`, present: false,
			comment: `\x is not an escape: it is a backslash and an x, and no property is called that`},
		{key: "content.count", want: float64(3), present: true,
			comment: "numbers arrive as JSON numbers, not as strings"},
		{key: "content.missing", present: false},
		{key: `content.m\.mentions.nope`, present: false},
		{key: `content.m\.mentions.room.deeper`, present: false,
			comment: "a value that is not an object holds no property"},
		{key: "origin_server_ts", present: false, comment: "no condition reads it"},
		{key: "", present: false},
	}
	for _, tt := range tests {
		got, ok := push.PropertyValue(event, content, tt.key)
		if ok != tt.present {
			t.Errorf("PropertyValue(%q) present = %v, want %v (%s)", tt.key, ok, tt.present, tt.comment)
			continue
		}
		if !ok {
			continue
		}
		if fmt.Sprintf("%T/%v", got, got) != fmt.Sprintf("%T/%v", tt.want, tt.want) {
			t.Errorf("PropertyValue(%q) = %T/%v, want %T/%v (%s)", tt.key, got, got, tt.want, tt.want, tt.comment)
		}
	}
}

// TestRuleMatches walks the rule shapes the notification path meets. The expected
// results come from the "Push Rule Event" section and the default ruleset: the
// master rule is an off switch, membership events and reactions never wake a
// client, and conditions of one rule are ANDed. The v1.7 condition kinds —
// event_property_is, event_property_contains and sender_notification_permission —
// are what the mention rules and .m.rule.suppress_edits are built from.
func TestRuleMatches(t *testing.T) {
	event := &persist.Event{
		EventID: "$event", RoomID: "!room:example.com", Type: matrix.TypeMessage, Sender: "@alice:example.com",
	}
	content := matrix.Object{"msgtype": "m.text", "body": "hello alice"}
	body := "hello alice"
	mentioned := matrix.Object{"msgtype": "m.text", "body": "hello bob", "m.mentions": matrix.Object{
		"user_ids": []any{"@bob:example.com"},
	}}
	roomMentioned := matrix.Object{"msgtype": "m.text", "body": "everyone", "m.mentions": matrix.Object{"room": true}}
	edited := matrix.Object{"msgtype": "m.text", "body": "* fixed", "m.relates_to": matrix.Object{"rel_type": "m.replace"}}
	// An invite of the recipient themselves, which is what `.m.rule.invite_for_me` is written
	// for: its third condition names the recipient as the state key.
	invited := &persist.Event{
		EventID: "$member", RoomID: "!room:example.com", Type: matrix.TypeMember,
		Sender: "@alice:example.com", StateKey: "@bob:example.com",
	}
	otherwise := &persist.Event{
		EventID: "$other", RoomID: "!room:example.com", Type: matrix.TypeMember,
		Sender: "@alice:example.com", StateKey: "@carol:example.com",
	}
	membership := matrix.Object{"membership": "invite"}

	tests := []struct {
		rule          *persist.PushRule
		event         *persist.Event
		content       matrix.Object
		body          string
		displayName   string
		localpart     string
		memberCount   int
		senderLevel   int64
		notifications map[string]int64
		want          bool
		comment       string
	}{
		{
			rule:    &persist.PushRule{Kind: "override", RuleID: ".m.rule.master", Enabled: true},
			want:    false,
			comment: "the master rule is the off switch: it never matches",
		},
		{
			rule:        &persist.PushRule{Kind: "override", RuleID: ".m.rule.contains_display_name"},
			body:        "nice work Alice",
			displayName: "Alice",
			localpart:   "bob",
			want:        true,
		},
		{
			rule:        &persist.PushRule{Kind: "override", RuleID: ".m.rule.contains_display_name"},
			body:        "alice said wonder",
			displayName: "Alice Wonder",
			localpart:   "bob",
			want:        false,
			comment:     "a display name has to appear as it is written, not one word at a time",
		},
		{
			rule:        &persist.PushRule{Kind: "override", RuleID: ".m.rule.contains_display_name"},
			body:        "nice work Alicia",
			displayName: "Alice",
			localpart:   "bob",
			want:        false,
			comment:     "a mention is a whole word",
		},
		{
			rule:        &persist.PushRule{Kind: "content", RuleID: ".m.rule.contains_user_name"},
			body:        "bob, over here",
			displayName: "",
			localpart:   "bob",
			want:        true,
			comment:     "without a display name the user name rule uses the localpart",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.member_event",
				Conditions: `[{"kind":"event_match","key":"type","pattern":"m.room.member"}]`},
			want:    false,
			comment: "a message is not a membership change, whatever its rule's actions are",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.member_event",
				Conditions: `[{"kind":"event_match","key":"type","pattern":"m.room.member"}]`},
			event: invited,
			want:  true,
			comment: "the rule does match a member event and its empty action list is what keeps the " +
				"client asleep - a rule that never matches would silence everything in a client " +
				"that reads the published conditions",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.reaction",
				Conditions: `[{"kind":"event_match","key":"type","pattern":"m.reaction"}]`},
			want:    false,
			comment: "a message is not a reaction",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.reaction",
				Conditions: `[{"kind":"event_match","key":"type","pattern":"m.reaction"}]`},
			event: &persist.Event{EventID: "$reaction", RoomID: "!room:example.com",
				Type: matrix.TypeReaction, Sender: "@alice:example.com"},
			want:    true,
			comment: "a reaction matches it, and an empty action list is what the specification gives it",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.invite_for_me", Conditions: `[
				{"kind":"event_match","key":"type","pattern":"m.room.member"},
				{"kind":"event_match","key":"content.membership","pattern":"invite"},
				{"kind":"event_match","key":"state_key","pattern":"@bob:example.com"}]`},
			event:   invited,
			content: membership,
			want:    true,
			comment: "an invite of the recipient themselves",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.invite_for_me", Conditions: `[
				{"kind":"event_match","key":"type","pattern":"m.room.member"},
				{"kind":"event_match","key":"content.membership","pattern":"invite"},
				{"kind":"event_match","key":"state_key","pattern":"@bob:example.com"}]`},
			event:   otherwise,
			content: membership,
			want:    false,
			comment: "somebody else being invited is not for this account to hear",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.invite_for_me", Conditions: `[
				{"kind":"event_match","key":"type","pattern":"m.room.member"},
				{"kind":"event_match","key":"content.membership","pattern":"invite"},
				{"kind":"event_match","key":"state_key","pattern":"@bob:example.com"}]`},
			event: invited,
			content: matrix.Object{"membership": "join",
				"displayname": "Bob", "avatar_url": "mxc://example.com/a"},
			want:    false,
			comment: "joining is not an invite",
		},
		{
			rule:    &persist.PushRule{Kind: "underride", RuleID: ".m.rule.notice"},
			want:    false,
			comment: "notices come from bots and are silenced by default",
		},
		{
			rule:    &persist.PushRule{Kind: "room", RuleID: "!room:example.com"},
			want:    true,
			comment: "a room rule is keyed by the room id",
		},
		{
			rule: &persist.PushRule{Kind: "room", RuleID: "!other:example.com"},
			want: false,
		},
		{
			rule:    &persist.PushRule{Kind: "sender", RuleID: "@alice:example.com"},
			want:    true,
			comment: "a sender rule is keyed by the sender",
		},
		{
			rule:    &persist.PushRule{Kind: "underride", RuleID: ".m.rule.default"},
			want:    true,
			comment: "the default underride rule has no conditions and matches every message",
		},
		{
			rule:    &persist.PushRule{Kind: "override", RuleID: "no-conditions"},
			want:    false,
			comment: "a conditionless override rule does not swallow everything",
		},
		{
			rule: &persist.PushRule{Kind: "underride", RuleID: "msgtype",
				Conditions: `[{"kind":"event_match","key":"content.msgtype","pattern":"m.text"}]`},
			body:    body,
			want:    true,
			comment: "the default ruleset keys the message rules on content.msgtype",
		},
		{
			rule: &persist.PushRule{Kind: "underride", RuleID: "msgtype",
				Conditions: `[{"kind":"event_match","key":"content.msgtype","pattern":"m.notice"}]`},
			body: body,
			want: false,
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: "type",
				Conditions: `[{"kind":"event_match","key":"type","pattern":"m.room.message"}]`},
			body: body,
			want: true,
		},
		{
			rule: &persist.PushRule{Kind: "underride", RuleID: "dm",
				Conditions: `[{"kind":"room_member_count","is":"==2"}]`},
			memberCount: 2,
			want:        true,
			comment:     "the one-to-one rules fire in a room of two",
		},
		{
			rule: &persist.PushRule{Kind: "underride", RuleID: "dm",
				Conditions: `[{"kind":"room_member_count","is":"==2"}]`},
			memberCount: 5,
			want:        false,
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: "mention",
				Conditions: `[{"kind":"contains_display_name"}]`},
			body:        "hello alice",
			displayName: "Alice",
			want:        true,
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: "and",
				Conditions: `[{"kind":"event_match","key":"content.msgtype","pattern":"m.text"},` +
					`{"kind":"room_member_count","is":">=1000"}]`},
			memberCount: 3,
			want:        false,
			comment:     "the conditions of a rule are ANDed: the whole body rule stays quiet in a small room",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: "unknown",
				Conditions: `[{"kind":"event_property_matches","key":"content.msgtype","value":"m.text"}]`},
			want:    false,
			comment: "an unknown condition kind makes the rule not match",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_user_mention",
				Conditions: `[{"kind":"event_property_contains","key":"content.m\\.mentions.user_ids","value":"@bob:example.com"}]`},
			content: mentioned,
			want:    true,
			comment: "a mention of the recipient's own Matrix ID is a mention",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_user_mention",
				Conditions: `[{"kind":"event_property_contains","key":"content.m\\.mentions.user_ids","value":"@carol:example.com"}]`},
			content: mentioned,
			want:    false,
			comment: "somebody else in the list is not the recipient",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_user_mention",
				Conditions: `[{"kind":"event_property_contains","key":"content.m\\.mentions.user_ids","value":":example.com"}]`},
			content: mentioned,
			want:    false,
			comment: "array values match exactly, so a piece of one does not",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_user_mention",
				Conditions: `[{"kind":"event_property_contains","key":"content.m\\.mentions.room","value":true}]`},
			content: mentioned,
			want:    false,
			comment: "a property that is not an array cannot contain anything",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_room_mention",
				Conditions: `[{"kind":"event_property_is","key":"content.m\\.mentions.room","value":true},` +
					`{"kind":"sender_notification_permission","key":"room"}]`},
			content:     roomMentioned,
			senderLevel: 100,
			want:        true,
			comment:     "an administrator may mention the room",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_room_mention",
				Conditions: `[{"kind":"event_property_is","key":"content.m\\.mentions.room","value":true},` +
					`{"kind":"sender_notification_permission","key":"room"}]`},
			content:     roomMentioned,
			senderLevel: 0,
			want:        false,
			comment:     "notifications.room defaults to 50, so an ordinary member cannot wake the room",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_room_mention",
				Conditions: `[{"kind":"event_property_is","key":"content.m\\.mentions.room","value":true},` +
					`{"kind":"sender_notification_permission","key":"room"}]`},
			content:       roomMentioned,
			senderLevel:   50,
			notifications: map[string]int64{"room": 50},
			want:          true,
			comment:       "the room's own notification level is read when it names one",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.is_room_mention",
				Conditions: `[{"kind":"event_property_is","key":"content.m\\.mentions.room","value":true},` +
					`{"kind":"sender_notification_permission","key":"room"}]`},
			content:       roomMentioned,
			senderLevel:   50,
			notifications: map[string]int64{"room": 100},
			want:          false,
			comment:       "a room that raised the level is not woken by a level 50 sender",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.suppress_edits",
				Conditions: `[{"kind":"event_property_is","key":"content.m\\.relates_to.rel_type","value":"m.replace"}]`},
			content: edited,
			want:    true,
			comment: "an edit of an earlier message is a replacement, and replacements are silenced",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: ".m.rule.suppress_edits",
				Conditions: `[{"kind":"event_property_is","key":"content.m\\.relates_to.rel_type","value":"m.replace"}]`},
			content: content,
			want:    false,
			comment: "a message that relates to nothing is not an edit",
		},
		{
			rule:    &persist.PushRule{Kind: "override", RuleID: "typed", Conditions: `[{"kind":"event_property_is","key":"content.m\\.federate","value":"true"}]`},
			content: matrix.Object{"m.federate": true},
			want:    false,
			comment: "a string that spells true is not the boolean",
		},
		{
			rule:    &persist.PushRule{Kind: "override", RuleID: "unnamed", Conditions: `[{"kind":"event_property_is","key":"content.body"}]`},
			content: content,
			want:    false,
			comment: "a condition that names no value to compare holds for nothing",
		},
		{
			rule:    &persist.PushRule{Kind: "override", RuleID: "broken", Conditions: "not json"},
			want:    false,
			comment: "a stored rule that cannot be read matches nothing rather than everything",
		},
		{
			rule: &persist.PushRule{Kind: "override", RuleID: "bare"},
			want: false,
			comment: "the specification has a rule without conditions always match, and this server reads " +
				"that only for underride rules - which is why an override rule published without " +
				"conditions silenced every event on a client that follows the specification and " +
				"nothing at all on this server",
		},
	}
	for _, tt := range tests {
		subject := event
		if tt.event != nil {
			subject = tt.event
		}
		ruleContext := &push.Context{
			Event:         subject,
			Content:       content,
			Body:          tt.body,
			DisplayName:   tt.displayName,
			Localpart:     tt.localpart,
			MemberCount:   tt.memberCount,
			SenderLevel:   tt.senderLevel,
			Notifications: tt.notifications,
		}
		if tt.content != nil {
			ruleContext.Content = tt.content
		}
		got := push.Matches(tt.rule, ruleContext)
		if got != tt.want {
			t.Errorf("Matches(%s/%s) = %v, want %v (%s)", tt.rule.Kind, tt.rule.RuleID, got, tt.want, tt.comment)
		}
	}
}

// TestTweaksAreAnObjectNotAnActionList pins the shape the push gateway checks before it looks at
// anything else.
//
// Rules store actions, notifications name keys: Synapse turns
// [{"set_tweak":"sound","value":"default"},{"set_tweak":"highlight"}] into
// {"sound":"default","highlight":true}, defaulting a valueless tweak to true and leaving the
// field out when nothing was set. The list form is refused outright - `400 tweaks is of invalid
// type` - which is how a server with correct rules, a real pusher and written notification rows
// sent not one notification for a day.
func TestTweaksAreAnObjectNotAnActionList(t *testing.T) {
	actions := matrix.Array{
		matrix.Object{"set_tweak": "sound", "value": "default"},
		matrix.Object{"set_tweak": "highlight"},
		matrix.Object{"set_tweak": ""},
		matrix.Object{"not_a_tweak": true},
	}
	got := service.TweaksForGateway(actions)
	want := map[string]any{"sound": "default", "highlight": true}
	if len(got) != len(want) {
		t.Fatalf("tweaks = %v, want %v", got, want)
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("tweak %q = %#v, want %#v", name, got[name], value)
		}
	}

	// Nothing set means the key is absent, not an empty list or an empty object: Synapse guards
	// it with `if tweaks:`, and a gateway that distinguishes the two should never have to.
	if made := service.TweaksForGateway(matrix.Array{}); made != nil {
		t.Errorf("an action list with no tweaks produced %#v, want nothing at all", made)
	}
	body, err := json.Marshal(struct {
		Tweaks matrix.Object `json:"tweaks,omitempty"`
	}{Tweaks: service.TweaksForGateway(matrix.Array{})})
	if err != nil {
		t.Fatalf("marshalling: %v", err)
	}
	if string(body) != "{}" {
		t.Errorf("an empty tweak set serialised as %s, want {}", body)
	}
}
