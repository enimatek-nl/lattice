package synapseimport

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/push"
	"github.com/enimatek-nl/lattice/internal/service"
)

// Writing M6: the rules that decide whether a phone buzzes, and the endpoints to buzz.
// docs/IMPORT-PLAN.md#m6.
//
// The section has one rule that outranks the rest: an imported account must not end up with
// *fewer* rules than it had. A Synapse keeps only what a person changed in its database - the
// rules of the specification come from its code - so copying the table alone gives an account
// two room mutes and no mention rules, and the person discovers the migration by never being
// pinged for their own name. So the defaults of this server are seeded first, and what the
// source says is applied on top of them.
//
// Applying on top has its own trap. A source row whose id is one of this server's default rules
// is a row about *that* rule, and the only field of it worth copying is the switch: the actions
// and conditions of a default rule mean something to the rule engine that wrote them. A source
// that carries an empty actions list beside a known id is not a person who silenced the rule, it
// is a column that was never filled.

// pushTally counts what the push section did, in the terms the report speaks.
type pushTally struct {
	rules      int
	switches   int      // default rules whose enabled state the source moved
	unchanged  int      // source rows that said nothing this server did not already hold
	redefined  []string // default rules the source carries a definition of of its own
	unknown    []string // rules whose kind this server does not evaluate
	empty      []string // rules that matched nothing and did nothing
	scopes     map[string]int
	order      map[string][]string // kind -> the rule ids this run wrote, in the source's order
	pushers    int
	inactive   int
	gone       []string // pushers whose device is not on this server
	unresolved int      // pushers whose endpoint could only be traced through an access token
}

// applyPush writes the push rules and pushers of one account.
func (t *Target) applyPush(userID string, result *AccountResult) error {
	rules, err := t.Source.PushRules(userID)
	if err != nil {
		return err
	}
	pushers, err := t.Source.Pushers(userID)
	if err != nil {
		return err
	}
	if len(rules) == 0 && len(pushers) == 0 {
		result.Skipped = append(result.Skipped, "push: the source holds no rules and no pushers for this account")
		return nil
	}
	tally := &pushTally{scopes: map[string]int{}, order: map[string][]string{}}

	seeded, err := t.ensureDefaultPushRules(userID)
	if err != nil {
		return err
	}
	if len(rules) > 0 {
		if err := t.writePushRules(userID, rules, tally); err != nil {
			return err
		}
	}
	if len(pushers) > 0 {
		if err := t.writePushers(userID, pushers, tally); err != nil {
			return err
		}
	}

	written := fmt.Sprintf("push (%d rules, %d pushers)", tally.rules, tally.pushers)
	if seeded > 0 {
		written = fmt.Sprintf("push (%d rules on top of this server's %d defaults, %d pushers)",
			tally.rules, seeded, tally.pushers)
	}
	result.Written = append(result.Written, written)
	result.Skipped = append(result.Skipped, tally.notes()...)
	return nil
}

// ensureDefaultPushRules gives an account the rule set this build seeds, and says how many rows
// that added. An account that already has rules keeps them: the run is idempotent, and a second
// pass must not resurrect defaults a person deleted in the meantime.
func (t *Target) ensureDefaultPushRules(userID string) (int, error) {
	count, err := t.DB.PushRuleRepo.Count(userID)
	if err != nil {
		return 0, fmt.Errorf("asking this server about the push rules of %s: %w", userID, err)
	}
	if count > 0 {
		return 0, nil
	}
	rules := service.DefaultPushRules(userID)
	for i := range rules {
		if err := t.DB.PushRuleRepo.Set(&rules[i]); err != nil {
			return 0, fmt.Errorf("storing the default push rule %s/%s: %w", rules[i].Kind, rules[i].RuleID, err)
		}
	}
	// The marker is what keeps the startup repair from promising the set a second time, and what
	// tells a client its rule set is this build's.
	if err := t.DB.UserRepo.SetPushRulesVersion(userID, service.DefaultRulesVersion); err != nil {
		return 0, fmt.Errorf("marking the push rule set of %s: %w", userID, err)
	}
	return len(rules), nil
}

// writePushRules applies the source's rules over the defaults and keeps the source's order within
// each kind, which is what decides whether a mute wins over a mention rule.
func (t *Target) writePushRules(userID string, rules []PushRuleRow, tally *pushTally) error {
	// One read per kind rather than a lookup per row: what a repo's "absent" means is not this
	// file's business, and a map cannot misread it.
	held := map[string]map[string]persist.PushRule{}
	for _, kind := range push.Kinds {
		list, err := t.DB.PushRuleRepo.List(userID, kind)
		if err != nil {
			return fmt.Errorf("reading the %s push rules of %s: %w", kind, userID, err)
		}
		byID := map[string]persist.PushRule{}
		for _, rule := range list {
			byID[rule.RuleID] = *rule
		}
		held[kind] = byID
	}

	for _, row := range rules {
		if row.Scope != "" && row.Scope != "global" {
			tally.scopes[row.Scope]++
			continue
		}
		if row.Kind == "" || !slices.Contains(push.Kinds, row.Kind) {
			tally.unknown = append(tally.unknown, describeRule(row))
			continue
		}
		// Neither an empty column nor an empty JSON list is a definition. A real Synapse writes
		// `[]` into both columns of a rule it only switched, and taking that as the person's own
		// definition of `.m.rule.message` gives the account an underride rule with no conditions -
		// which matches every event - and no actions, which notifies nothing. Everything standing
		// behind it in the kind goes quiet with it.
		defined := hasEntries(row.Actions) || hasEntries(row.Conditions)

		existing, there := held[row.Kind][row.RuleID]
		switch {
		case there:
			changed := false
			if existing.Enabled != row.Enabled {
				existing.Enabled = row.Enabled
				changed = true
				tally.switches++
			}
			if defined && (row.Actions != existing.Actions || row.Conditions != existing.Conditions) {
				existing.Actions = orEmptyList(row.Actions)
				existing.Conditions = orEmptyList(row.Conditions)
				changed = true
				tally.redefined = append(tally.redefined, describeRule(row))
			}
			if !changed {
				// A row that names a rule this server also defines, and says nothing beyond the
				// switch it is already in, is a no-op. It is counted rather than left out of the
				// report: a source with 13 rules and a server that wrote 11 should not leave the
				// operator looking for the two that are missing.
				tally.unchanged++
				continue
			}
			if err := t.DB.PushRuleRepo.Set(&existing); err != nil {
				return fmt.Errorf("applying what the source says about %s: %w", describeRule(row), err)
			}
			tally.rules++
		case !defined:
			// A rule that names no match and gives no action cannot be told apart from a column
			// nobody filled in - and in Lattice, as in Synapse, an override rule without
			// conditions matches everything, so writing one could silence every rule behind it.
			// It takes no part in the ordering either: it is not on this server.
			tally.empty = append(tally.empty, describeRule(row))
			continue
		default:
			rule := persist.PushRule{
				UserID: userID, Kind: row.Kind, RuleID: row.RuleID, Enabled: row.Enabled,
				Actions: orEmptyList(row.Actions), Conditions: orEmptyList(row.Conditions),
				Positions: int64(t.nextPos()),
			}
			if err := t.DB.PushRuleRepo.Set(&rule); err != nil {
				return fmt.Errorf("storing the push rule %s: %w", describeRule(row), err)
			}
			tally.rules++
		}
		if !hasString(tally.order[row.Kind], row.RuleID) {
			tally.order[row.Kind] = append(tally.order[row.Kind], row.RuleID)
		}
	}

	// The source's own precedence, per kind. Rules this run did not name keep their relative
	// order at the end of the kind, so a mute the person placed first is still first.
	for _, kind := range push.Kinds {
		if len(tally.order[kind]) < 2 {
			continue
		}
		if err := t.DB.PushRuleRepo.Order(userID, kind, tally.order[kind]); err != nil {
			return fmt.Errorf("ordering the %s push rules of %s: %w", kind, userID, err)
		}
	}
	return nil
}

// writePushers registers the notification endpoints again. A pusher belongs to a device, and the
// device may not be here: it was deleted, or it is a dehydrated session this server does not
// model. Those pushers are still written - a person's phone should not go quiet because the
// session that registered it is gone - but they are named, because an endpoint nobody can list
// is an endpoint nobody can revoke from a client.
func (t *Target) writePushers(userID string, rows []PusherRow, tally *pushTally) error {
	devices, err := t.DB.DeviceRepo.List(userID)
	if err != nil {
		return fmt.Errorf("reading the devices of %s: %w", userID, err)
	}
	here := map[string]bool{}
	for _, device := range devices {
		here[device.DeviceID] = true
	}
	for _, row := range rows {
		device := row.DeviceID
		if device == "" && row.TokenID != 0 {
			// Older Synapses stored a token where a device should be.
			traced, err := t.Source.DeviceForToken(row.TokenID)
			if err != nil {
				return err
			}
			device = traced
			if device != "" {
				tally.unresolved++
			}
		}
		if device != "" && !here[device] {
			tally.gone = append(tally.gone, fmt.Sprintf("%s on %s", shortKey(row.PushKey), row.AppID))
		}
		pusher := persist.Pusher{
			PushKey: row.PushKey, Kind: row.Kind, AppID: row.AppID, UserID: userID,
			AppName: row.AppName, DeviceName: row.DeviceName, ProfileTag: row.ProfileTag,
			DeviceID: device, Lang: row.Lang, Data: row.Data, Active: row.Active,
		}
		if pusher.Kind == "" {
			pusher.Kind = "http"
		}
		if err := t.DB.PusherRepo.Set(&pusher); err != nil {
			return fmt.Errorf("registering the pusher %s of %s: %w", shortKey(row.PushKey), userID, err)
		}
		tally.pushers++
		if !row.Active {
			tally.inactive++
		}
	}
	return nil
}

// notes says what the section left out, and why.
func (p *pushTally) notes() []string {
	var notes []string
	if len(p.unknown) > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d push rule(s) not imported: their kind is not one this server evaluates (%s)",
			len(p.unknown), strings.Join(p.unknown, ", ")))
	}
	if len(p.empty) > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d push rule(s) not imported: they name neither a match nor an action, and a rule with "+
				"no conditions matches every event, so writing one could silence everything behind it (%s)",
			len(p.empty), strings.Join(p.empty, ", ")))
	}
	if len(p.redefined) > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d of this server's own default rule(s) carry the person's definition from the source now (%s)",
			len(p.redefined), strings.Join(p.redefined, ", ")))
	}
	if p.unchanged > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d rule(s) needed nothing: they name a rule this server already defines and add no "+
				"match, action or switch to it", p.unchanged))
	}
	if p.switches > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d of this server's default rule(s) keep the switch the source held: a rule the person "+
				"turned off stays off, and this server's definition of it stays itself", p.switches))
	}
	for scope, count := range p.scopes {
		notes = append(notes, fmt.Sprintf(
			"%d rule(s) of scope %q not imported: this server knows the global scope only", count, scope))
	}
	if len(p.gone) > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d pusher(s) registered for a device this server does not have (%s): they are stored and "+
				"will still be knocked at, because a phone should not go quiet over a session record - "+
				"they are also the endpoints a client cannot list to revoke", len(p.gone),
			strings.Join(p.gone, ", ")))
	}
	if p.unresolved > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d pusher(s) traced to their device through an access token: the source recorded a token "+
				"where a device belongs", p.unresolved))
	}
	if p.inactive > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d pusher(s) imported switched off, the way the person left them", p.inactive))
	}
	return notes
}

// describeRule names a rule the way the source wrote it, so a person recognising a rule in the
// report can find it again with the id their old server used.
func describeRule(row PushRuleRow) string {
	if row.Kind == "" {
		return row.RuleID
	}
	return fmt.Sprintf("%s/%s", row.Kind, row.RuleID)
}

// hasEntries reports whether a JSON list column carries anything at all. An absent column, an
// empty string, `[]` and `null` are the same statement - the source has nothing to say about this
// rule - and it is not the statement "this rule matches nothing" or "this rule does nothing".
func hasEntries(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return false
	}
	return len(entries) > 0
}

// orEmptyList turns a column the source left empty into the JSON empty list, which is what a rule
// with no conditions needs on this side.
func orEmptyList(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "[]"
	}
	return raw
}

// shortKey keeps a pushkey recognisable in a report without printing a registration secret in
// full: some pushkeys are long opaque tokens whose first characters identify the endpoint well
// enough to a person who is looking for it.
func shortKey(key string) string {
	if len(key) <= 12 {
		return key
	}
	return key[:12] + "…"
}
