package synapseimport

import (
	"fmt"
	"strings"
)

// Reading the notification half of an account: the push rules a person set, and the endpoints
// their devices registered to be knocked at.
//
// Two shapes are worth writing down before the code, because both are ways this section goes
// wrong quietly:
//
//   - A rule's identity is a *path*, not an id. `push_rules.rule_id` holds
//     "global/room/!abc:example.org": scope, kind, and the rule id itself, which for a room rule
//     is a room id and for a content rule is arbitrary text. The split is therefore made on the
//     first two separators only - a rule id is allowed to contain what a path separator is.
//   - The enabled state is not in `push_rules` at all. That table has no enabled column: the
//     state lives in `push_rules_enable`, one row per rule whose state the user touched, and the
//     absence of a row means enabled. Reading the rules table alone re-enables every rule a
//     person muted, and nothing in a report would show it.
//
// The account column is `user_name` in these tables where the rest of Synapse says `user_id`,
// which is what a schema that grew for eleven years looks like from the outside.

// PushRuleRow is one push rule of a source, in the order the source would evaluate it.
type PushRuleRow struct {
	// Scope is the first part of the rule path. "global" is the only scope a client can write;
	// anything else names a rule Lattice has no place for and is reported.
	Scope  string
	Kind   string
	RuleID string
	// Actions and Conditions are JSON as the specification writes them, which is the same shape
	// Lattice stores. An empty string means the source stored nothing for this rule rather than
	// an empty list, and the difference decides whether the rule is worth carrying.
	Actions    string
	Conditions string
	// Enabled is read from push_rules_enable, so that muting a rule survives the move.
	Enabled bool
	// Class and Priority are how the source orders its own rules: it sorts by these two before
	// picking the first match. They become positions on this server, within a kind.
	Class    int64
	Priority int64
}

// PushRules reads the push rules of one account, oldest rule of a class first.
func (s *Source) PushRules(mxid string) ([]PushRuleRow, error) {
	ok, err := s.TableExists("push_rules")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("push_rules")
	if err != nil {
		return nil, err
	}
	owner := ownerColumn(columns)
	enabled, err := s.pushRuleStates(mxid)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(fmt.Sprintf(`select rule_id, coalesce(priority_class, 0), coalesce(priority, 0),
		coalesce(conditions, ''), coalesce(actions, '') from push_rules where %s = ?
		order by priority_class asc, priority asc`, owner), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the push rules of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var rules []PushRuleRow
	for rows.Next() {
		var rule PushRuleRow
		var path string
		if err := rows.Scan(&path, &rule.Class, &rule.Priority, &rule.Conditions, &rule.Actions); err != nil {
			return nil, fmt.Errorf("reading the push rules of %s: %w", mxid, err)
		}
		// Three parts, and the third keeps whatever is left: a room id or a pattern may itself
		// hold the separator, and cutting it short would name a rule that does not exist.
		parts := strings.SplitN(path, "/", 3)
		if len(parts) == 3 {
			rule.Scope, rule.Kind, rule.RuleID = parts[0], parts[1], parts[2]
		} else {
			// A source row that is not a path is a rule this server cannot place. It travels on
			// with an empty kind, which the writing half reports rather than guesses at.
			rule.RuleID = path
		}
		// Absence means enabled: `push_rules_enable` holds one row per rule somebody touched, and
		// reading a missing row as "off" would arrive as a person's whole notification set muted.
		rule.Enabled = true
		if on, stated := enabled[path]; stated {
			rule.Enabled = on
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

// pushRuleStates reads the switch a user set on each rule. Absent means enabled, which is why the
// map defaults to true rather than being consulted with a "missing means off" reading.
func (s *Source) pushRuleStates(mxid string) (map[string]bool, error) {
	states := map[string]bool{}
	ok, err := s.TableExists("push_rules_enable")
	if err != nil || !ok {
		return states, err
	}
	columns, err := s.Columns("push_rules_enable")
	if err != nil {
		return nil, err
	}
	if !hasString(columns, "rule_id") {
		// A source that keys these switches by something else cannot be read without guessing
		// which rule a switch belongs to, so every rule keeps the meaning it has without one.
		return states, nil
	}
	rows, err := s.db.Query(fmt.Sprintf(`select rule_id, coalesce(enabled, 1) from push_rules_enable
		where %s = ?`, ownerColumn(columns)), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the enabled push rules of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var path string
		var on int
		if err := rows.Scan(&path, &on); err != nil {
			return nil, fmt.Errorf("reading the enabled push rules of %s: %w", mxid, err)
		}
		states[path] = on != 0
	}
	return states, rows.Err()
}

// PusherRow is one notification endpoint a device registered with the old server.
type PusherRow struct {
	Kind       string
	AppID      string
	PushKey    string
	AppName    string
	DeviceName string
	ProfileTag string
	Lang       string
	// Data is the JSON the app registered: for an http pusher the gateway URL and the format,
	// which is the whole point of carrying the pusher over.
	Data string
	// Active is whether the endpoint is switched on. A pusher the person turned off stays off;
	// switching it back on for them is a decision about their phone that is not this command's.
	Active bool
	// DeviceID is the session the pusher belongs to. Synapse kept only an access token there for
	// a long time, so an empty DeviceID is answered by looking the token up.
	DeviceID string
	TokenID  int64
}

// Pushers lists the notification endpoints of one account, oldest registration first.
func (s *Source) Pushers(mxid string) ([]PusherRow, error) {
	ok, err := s.TableExists("pushers")
	if err != nil || !ok {
		return nil, err
	}
	columns, err := s.Columns("pushers")
	if err != nil {
		return nil, err
	}
	// Two shapes of the same question: newer rows carry `enabled`, older ones only a `deleted`
	// flag, and a source with neither has nothing to say about the switch.
	state := "1"
	switch {
	case hasString(columns, "enabled"):
		state = "coalesce(enabled, 1)"
	case hasString(columns, "deleted"):
		state = "case when coalesce(deleted, 0) = 0 then 1 else 0 end"
	}
	device := "''"
	if hasString(columns, "device_id") {
		device = "coalesce(device_id, '')"
	}
	token := "0"
	if hasString(columns, "access_token") {
		token = "coalesce(access_token, 0)"
	}
	rows, err := s.db.Query(fmt.Sprintf(`select coalesce(kind, ''), coalesce(app_id, ''),
		coalesce(pushkey, ''), coalesce(app_display_name, ''), coalesce(device_display_name, ''),
		coalesce(profile_tag, ''), coalesce(lang, ''), coalesce(data, ''), %s, %s, %s
		from pushers where %s = ? order by id asc`, state, device, token, ownerColumn(columns)), mxid)
	if err != nil {
		return nil, fmt.Errorf("reading the pushers of %s: %w", mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var pushers []PusherRow
	for rows.Next() {
		var pusher PusherRow
		var isActive int
		if err := rows.Scan(&pusher.Kind, &pusher.AppID, &pusher.PushKey, &pusher.AppName,
			&pusher.DeviceName, &pusher.ProfileTag, &pusher.Lang, &pusher.Data, &isActive,
			&pusher.DeviceID, &pusher.TokenID); err != nil {
			return nil, fmt.Errorf("reading the pushers of %s: %w", mxid, err)
		}
		pusher.Active = isActive != 0
		pushers = append(pushers, pusher)
	}
	return pushers, rows.Err()
}

// DeviceForToken answers which session an access token belonged to, for a source whose pushers
// name a token rather than a device. An unknown token is an empty answer, not an error: the
// caller reports the pusher it could not place.
func (s *Source) DeviceForToken(tokenID int64) (string, error) {
	if tokenID == 0 {
		return "", nil
	}
	ok, err := s.TableExists("access_tokens")
	if err != nil || !ok {
		return "", err
	}
	columns, err := s.Columns("access_tokens")
	if err != nil {
		return "", err
	}
	if !hasString(columns, "device_id") {
		return "", nil
	}
	var device string
	err = s.db.QueryRow(`select coalesce(device_id, '') from access_tokens where id = ?`, tokenID).Scan(&device)
	if err != nil {
		return "", nil
	}
	return device, nil
}

// ownerColumn names the column a table uses for the account. The push tables say user_name where
// the rest of a Synapse says user_id, and a query that guessed either way fails on the other.
func ownerColumn(columns []string) string {
	if hasString(columns, "user_name") {
		return "user_name"
	}
	return "user_id"
}
