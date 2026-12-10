package push

// A push rule is a program the server runs over somebody's messages, and its source is a
// string in a database row: the user's own, the defaults, or - for a rule a peer influenced -
// something that arrived over federation-shaped JSON. Two things must hold while it runs: an
// answer must not depend on anything but the inputs, and it must arrive. A pattern that makes
// matching take minutes is as much a denial of service as one that crashes, and a match that
// answers true once and false the next time decides who gets woken by which message.
//
//   go test ./internal/push -run '^$' -fuzz '^FuzzRuleMatchingAnswersOnceAndAnswersInTime$' -fuzztime=60s
//
// The budget is deliberately generous (a second) because CI machines are slow; a finding here
// is a rule that costs seconds, not microseconds.

import (
	"encoding/json"
	"hash/crc32"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

func FuzzRuleMatchingAnswersOnceAndAnswersInTime(f *testing.F) {
	f.Add("content", `[{"kind":"contains_display_name"}]`, `[{"set_tweak":"sound","value":"ring"}]`, "koekoek")
	f.Add("override", `[{"kind":"event_match","key":"content.body","pattern":"*a*a*a*"}]`, `[{"set_tweak":"highlight"}]`,
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	f.Add("override", `[{"kind":"room_member_count","is":">=2"}]`, `[]`, "body")
	f.Add("sender", `[{"kind":"sender_notification_permission","key":"m.room.message"}]`, `[{"set_tweak":"sound"}]`,
		`@name:example.org mentions koekoek, en koekoek?`)
	// Conditions and actions that are not the shapes the code expects: a rule row can hold
	// anything, and the matcher must treat that as "no match", never as a guess.
	f.Add("override", `{"kind":"event_match"}`, `"actions"`, "x")
	f.Add("", `[{"kind":"event_match","key":"content.body","pattern":".**"},{"kind":"contains_display_name"}]`,
		`[{"set_tweak":"sound","value":null},{"set_tweak":"lang"}]`, "koekoek")

	f.Fuzz(func(t *testing.T, kind, conditionsRaw, actionsRaw, body string) {
		deadline := time.Now().Add(time.Second)
		rule := &persist.PushRule{Kind: kind, RuleID: "fuzz", Enabled: true,
			Conditions: conditionsRaw, Actions: actionsRaw}

		// The rule's own text must not be able to make the answer depend on when it is asked.
		c := &Context{
			Event:       &persist.Event{Type: "m.room.message", Sender: "@sender:example.org", RoomID: "!r:example.org"},
			Content:     contentOf(body),
			Body:        body,
			DisplayName: "koekoek",
			Localpart:   "operator",
			MemberCount: int(crc32.ChecksumIEEE([]byte(body)) % 7),
			SenderLevel: int64(len(body) % 100),
			Notifications: map[string]int64{
				"m.room.message": 50,
			},
		}
		first := Matches(rule, c)
		if time.Since(deadline) > 0 {
			t.Fatalf("matching rule %q with conditions %s took more than a second (body %d bytes)",
				kind, trunc(conditionsRaw, 200), len(body))
		}
		if second := Matches(rule, c); second != first {
			t.Fatalf("the same rule and event matched once and not twice: %v then %v (conditions %s)",
				first, second, trunc(conditionsRaw, 200))
		}
		// The actions are read the same way by two callers; neither may be surprised by them.
		var actions matrix.Array
		if err := json.Unmarshal([]byte(actionsRaw), &actions); err == nil {
			notifies := Notifies(actions)
			if Notifies(actions) != notifies {
				t.Fatalf("Notifies answered twice differently for %s", trunc(actionsRaw, 200))
			}
			_ = HasTweak(actions, "sound")
			_ = HasTweak(actions, "highlight")
		}
		if time.Since(deadline) > 0 {
			t.Fatalf("reading the actions %s took more than a second", trunc(actionsRaw, 200))
		}
	})
}

// contentOf builds the content object the matcher reads its `content.body` and
// `content.msc3402.body` keys from, so that a pattern aimed at either has something to chew on.
func contentOf(body string) matrix.Object {
	return matrix.Object{
		"msgtype":                 "m.text",
		"body":                    body,
		"org.matrix.msc3402.body": matrix.Object{"m.text": body, "m.markdown": body},
	}
}

// trunc shortens a rule or a body for a failure message.
func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
