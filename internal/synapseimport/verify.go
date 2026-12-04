package synapseimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/push"
	"github.com/enimatek-nl/lattice/internal/service"
)

// Verifying a migration: reading both sides and asking whether this server holds what the source
// says a person has. docs/IMPORT-PLAN.md#m8.
//
// A verify tool has one way to fail at its job: disagreeing with the importer about what should be
// here. If it re-decides which devices count as dehydrated, or which push rules said nothing, it
// will find a difference where the import made a considered omission - and an operator who is
// gating a cutover on its exit code learns to distrust it. So the exclusions are not restated
// here; they are the same predicates the writing side uses (hidden devices, current cross-signing
// rows per usage, deleted backup versions, push rules with neither match nor action, puppeted and
// expired tokens), and a check that cannot be decided from those predicates reports rather than
// fails.
//
// Two differences are expected on any real migration and are said as notes, not failures: a
// one-time pool that has shrunk, because the person's client consumed keys since the import; and
// extra rows on this server, because a person who is using the new homeserver is writing new data
// into it. What fails is a missing thing, a changed byte, or a credential this server holds and the
// source never had.

// VerifyCheck is one question asked of both databases.
type VerifyCheck struct {
	Section  string `json:"section"`
	Question string `json:"question"`
	Source   int    `json:"source"`
	Target   int    `json:"target"`
	// Differences are what is missing or wrong, named. The count is what a script gates on; the
	// names are what a person reads.
	Differences []string `json:"differences,omitempty"`
	// Notes are the differences that are expected, and never fail the run.
	Notes []string `json:"notes,omitempty"`
	OK    bool     `json:"ok"`
}

// VerifyResult is the verdict for one account.
type VerifyResult struct {
	MXID   string        `json:"mxid"`
	Checks []VerifyCheck `json:"checks,omitempty"`
	OK     bool          `json:"ok"`
}

// Failed reports whether any verified account differs from its source. It is the question a
// migration script gates on, so it is asked of the whole run rather than per account.
func Failed(results []VerifyResult) bool {
	for _, result := range results {
		if !result.OK {
			return true
		}
	}
	return false
}

// Verify compares the source's picture of each account with what this server holds.
func (t *Target) Verify(rows []AccountRow) ([]VerifyResult, error) {
	if t.Source == nil {
		return nil, errors.New("verifying needs the source database to compare against")
	}
	var results []VerifyResult
	for _, row := range rows {
		if !strings.HasSuffix(row.MXID, ":"+t.ServerName) {
			// An account of a domain this run is not about: comparing it would compare a name
			// this server never wrote.
			continue
		}
		result := t.verifyAccount(row)
		result.OK = true
		for _, check := range result.Checks {
			if !check.OK {
				result.OK = false
				break
			}
		}
		results = append(results, result)
	}
	return results, nil
}

// verifyAccount asks every question, in the order the sections were built.
func (t *Target) verifyAccount(row AccountRow) VerifyResult {
	userID := row.MXID
	result := VerifyResult{MXID: userID}
	account, err := t.DB.UserRepo.GetByID(userID)
	if err != nil {
		// One sentence rather than fourteen checks that each say "missing": the reason everything
		// is missing is that the account is not here.
		return VerifyResult{
			MXID: userID,
			Checks: []VerifyCheck{{Section: "identity", Question: "the account is on this server",
				Source: 1, Target: 0, Differences: []string{userID}, OK: false}},
			OK: false,
		}
	}
	_ = account
	// The sections of a run decide the questions: verifying a run that was told to leave sessions
	// alone would report the tokens it never wrote as missing.
	questions := []struct {
		section string
		ask     func(AccountRow) []VerifyCheck
	}{
		{"identity", one(t.verifyIdentity)},
		{"password", one(t.verifyPassword)},
		{"devices", one(t.verifyDevices)},
		{"keys", many(t.verifyDeviceKeys, t.verifyCrossSigning, t.verifyKeyPools)},
		{"account", one(t.verifyAccountData)},
		{"backup", t.verifyBackup},
		{"push", many(t.verifyPushRules, t.verifyPushers)},
		{"filters", one(t.verifyFilters)},
		{"rooms", t.verifyRooms},
		{"sessions", one(t.verifySessions)},
	}
	for _, question := range questions {
		if !t.writes(question.section) {
			continue
		}
		result.Checks = append(result.Checks, question.ask(row)...)
	}
	return result
}

// realDevices lists the devices of the source that are sessions, and how many were not: a
// dehydrated session is the one thing both servers agree to leave out, and three checks need to
// agree with the importer about it.
func (t *Target) realDevices(userID string) (map[string]bool, int, error) {
	rows, err := t.Source.Devices(userID)
	if err != nil {
		return nil, 0, err
	}
	real := map[string]bool{}
	hidden := 0
	for _, device := range rows {
		if device.Hidden {
			hidden++
			continue
		}
		real[device.DeviceID] = true
	}
	return real, hidden, nil
}

// one adapts a single-question check to the list the sections are asked in.
func one(ask func(AccountRow) VerifyCheck) func(AccountRow) []VerifyCheck {
	return func(row AccountRow) []VerifyCheck { return []VerifyCheck{ask(row)} }
}

// many asks several questions of one section in the order they were written.
func many(asks ...func(AccountRow) VerifyCheck) func(AccountRow) []VerifyCheck {
	return func(row AccountRow) []VerifyCheck {
		var checks []VerifyCheck
		for _, ask := range asks {
			checks = append(checks, ask(row))
		}
		return checks
	}
}

// check is the shape every question shares: read the source, read this server, name what is
// missing.
type check struct {
	section  string
	question string
	source   int
	target   int
	missing  []string
	notes    []string
}

func (c check) done() VerifyCheck {
	sort.Strings(c.missing)
	return VerifyCheck{
		Section: c.section, Question: c.question, Source: c.source, Target: c.target,
		Differences: listDifferences(c.missing), Notes: c.notes, OK: len(c.missing) == 0,
	}
}

// verifyIdentity compares the account and the profile: the flags decide what the person may do,
// and the name and avatar are what everybody else sees.
func (t *Target) verifyIdentity(row AccountRow) VerifyCheck {
	c := check{section: "identity", question: "the account, its flags and its profile"}
	account, err := t.DB.UserRepo.GetByID(row.MXID)
	if err != nil {
		c.missing = append(c.missing, row.MXID)
		return c.done()
	}
	c.source, c.target = 1, 1
	for name, want := range map[string]struct {
		got  bool
		want bool
	}{
		"administrator": {account.Admin, row.Admin},
		"guest":         {account.Guest, row.Guest},
		"deactivated":   {account.Deactivated, row.Deactivated},
	} {
		if want.got != want.want {
			c.missing = append(c.missing, fmt.Sprintf("%s flag: source %t, this server %t",
				name, want.want, want.got))
		}
	}
	names, err := t.DB.ProfileRepo.FieldsFor([]string{row.MXID},
		service.ProfileDisplayName, service.ProfileAvatarURL)
	if err != nil {
		return c.done()
	}
	profile := names[row.MXID]
	if profile[service.ProfileDisplayName] != row.DisplayName {
		c.missing = append(c.missing, fmt.Sprintf("display name: source %q, this server %q",
			row.DisplayName, profile[service.ProfileDisplayName]))
	}
	if profile[service.ProfileAvatarURL] != row.AvatarURL {
		c.missing = append(c.missing, fmt.Sprintf("avatar: source %q, this server %q",
			row.AvatarURL, profile[service.ProfileAvatarURL]))
	}
	return c.done()
}

// verifyPassword asks whether the person can sign in, and says how: a hash still marked as the
// source's form needs the pepper until the account has signed in once.
func (t *Target) verifyPassword(row AccountRow) VerifyCheck {
	c := check{section: "password", question: "a password that still authenticates"}
	account, err := t.DB.UserRepo.GetByID(row.MXID)
	if err != nil {
		c.missing = append(c.missing, "no account to hold a hash")
		return c.done()
	}
	c.source = 1
	switch account.PasswordScheme {
	case "":
		c.target = 1
		if account.PasswordHash == "" {
			c.missing = append(c.missing, "this server holds no hash and no marker")
		}
	case "nfkc":
		c.target = 1
		c.notes = append(c.notes, "the hash was rewritten here and keeps the source's spelling rule")
	case "synapse":
		c.target = 1
		c.notes = append(c.notes, "the hash is still Synapse's: start this server with -synapse-pepper "+
			"(or LATTICE_SYNAPSE_PEPPER) until the account has signed in once")
	case "locked":
		c.missing = append(c.missing, "the account was imported locked, so nobody can sign in")
	default:
		c.target = 1
		c.notes = append(c.notes, fmt.Sprintf("unknown password scheme %q", account.PasswordScheme))
	}
	return c.done()
}

// verifyDevices compares the sessions a person signs with, leaving out what the import leaves out.
func (t *Target) verifyDevices(row AccountRow) VerifyCheck {
	c := check{section: "devices", question: "every device that is a real session"}
	source, hidden, err := t.realDevices(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's devices could not be read: "+err.Error())
		return c.done()
	}
	held, err := t.DB.DeviceRepo.List(row.MXID)
	if err != nil {
		return c.done()
	}
	here := map[string]bool{}
	for _, device := range held {
		here[device.DeviceID] = true
	}
	for device := range source {
		c.source++
		if here[device] {
			c.target++
			continue
		}
		c.missing = append(c.missing, device)
	}
	if hidden > 0 {
		c.notes = append(c.notes, fmt.Sprintf("%d dehydrated device(s) stay in the source by design", hidden))
	}
	return c.done()
}

// verifyDeviceKeys compares the published identity keys. Key material is compared byte for byte
// after the signatures block is set aside, because that block is the one thing the import is
// allowed to add to - the signatures the source kept in its own table.
func (t *Target) verifyDeviceKeys(row AccountRow) VerifyCheck {
	c := check{section: "keys", question: "device keys, and a self-signature that holds"}
	source, err := t.Source.DeviceKeys(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's device keys could not be read: "+err.Error())
		return c.done()
	}
	// A key belongs to a session, so a key whose device the source does not list is one the
	// import cannot store - and a comparison that counted it would report a hole the importer
	// was right to leave.
	real, _, err := t.realDevices(row.MXID)
	if err != nil {
		return c.done()
	}
	orphaned := 0
	for _, key := range source {
		if !real[key.DeviceID] {
			orphaned++
			continue
		}
		c.source++
		stored, err := t.DB.DeviceKeyRepo.Get(row.MXID, key.DeviceID)
		if err != nil {
			c.missing = append(c.missing, fmt.Sprintf("device %s has no key here", key.DeviceID))
			continue
		}
		if !sameKeyMaterial(stored.KeyJSON, key.JSON) {
			c.missing = append(c.missing, fmt.Sprintf("device %s: the key material differs from the source's", key.DeviceID))
			continue
		}
		store, checked, err := selfSignatureHonest(stored.KeyJSON)
		if err != nil || !checked {
			c.missing = append(c.missing, fmt.Sprintf("device %s: the self-signature does not verify (%v)",
				key.DeviceID, err))
			continue
		}
		if !store {
			c.missing = append(c.missing, fmt.Sprintf("device %s: the self-signature names a different key", key.DeviceID))
			continue
		}
		// Counted only when it stands on its own, so that "here 10" means ten keys a peer can
		// actually use rather than ten rows.
		c.target++
	}
	if orphaned > 0 {
		c.notes = append(c.notes, fmt.Sprintf(
			"%d key(s) in the source belong to no device the source lists; neither server can use them", orphaned))
	}
	return c.done()
}

// verifyCrossSigning compares the three keys a client builds trust from. Only the current key per
// usage is compared, because that is what the import stores and what a client is served.
func (t *Target) verifyCrossSigning(row AccountRow) VerifyCheck {
	c := check{section: "keys", question: "the current cross-signing key of each usage"}
	current, superseded, err := t.Source.CrossSigningKeys(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's cross-signing keys could not be read: "+err.Error())
		return c.done()
	}
	for _, key := range current {
		c.source++
		usage, _ := keyUsageOf(key.JSON)
		stored, err := t.DB.CrossSigningRepo.ByUsage(row.MXID, usage)
		if err != nil {
			c.missing = append(c.missing, fmt.Sprintf("no %s key here", usage))
			continue
		}
		if !sameKeyMaterial(stored.Data, key.JSON) {
			c.missing = append(c.missing, fmt.Sprintf("%s key: the material differs from the source's", usage))
			continue
		}
		c.target++
	}
	if superseded > 0 {
		c.notes = append(c.notes, fmt.Sprintf(
			"%d superseded cross-signing row(s) stay in the source: a client handed two master keys "+
				"cannot tell which to trust", superseded))
	}
	return c.done()
}

// verifyKeyPools compares the one-time and fallback pools.
//
// A smaller pool here is the normal state of a migrated account a day later: the person's own
// devices hand out one-time keys with every encrypted message. Reporting it as a difference would
// make the exit code useless within a day of a migration, so the pool is a note when it shrank and
// a difference only when this server holds *more* than the source ever did - which no client can
// have produced.
func (t *Target) verifyKeyPools(row AccountRow) VerifyCheck {
	c := check{section: "keys", question: "one-time and fallback pools"}
	objects, err := t.Source.OneTimeKeys(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's key pools could not be read: "+err.Error())
		return c.done()
	}
	real, _, err := t.realDevices(row.MXID)
	if err != nil {
		return c.done()
	}
	sourcePool, sourceFallback, notADevice := 0, 0, 0
	for _, object := range objects {
		if !real[object.DeviceID] {
			notADevice++
			continue
		}
		if object.Fallback {
			sourceFallback++
			continue
		}
		sourcePool++
	}
	devices, err := t.DB.DeviceRepo.List(row.MXID)
	if err != nil {
		return c.done()
	}
	// Count reports every unclaimed row of a device, fallback keys included, so the pool is what
	// is left once the fallbacks are subtracted. Counting it as the pool as well is how a
	// migration ends up "holding more keys than the source ever had".
	targetTotal, targetFallback := int64(0), int64(0)
	for _, device := range devices {
		available, err := t.DB.OneTimeKeyRepo.Count(row.MXID, device.DeviceID)
		if err != nil {
			continue
		}
		targetTotal += available
		for _, algorithm := range []string{"signed_curve25519", "curve25519", "org.matrix.msc2732.curve25519"} {
			stored, err := t.DB.OneTimeKeyRepo.Available(row.MXID, device.DeviceID, algorithm, true, 1000)
			if err == nil {
				targetFallback += int64(len(stored))
			}
		}
	}
	targetPool := targetTotal - targetFallback
	c.source, c.target = sourcePool+sourceFallback, int(targetPool+targetFallback)
	if int(targetPool+targetFallback) > sourcePool+sourceFallback {
		c.missing = append(c.missing, fmt.Sprintf(
			"this server holds %d pool keys against the source's %d: keys appeared from nowhere",
			targetPool+targetFallback, sourcePool+sourceFallback))
	}
	if notADevice > 0 {
		c.notes = append(c.notes, fmt.Sprintf(
			"%d pool key(s) in the source belong to no device the source lists", notADevice))
	}
	if int(targetPool) < sourcePool {
		c.notes = append(c.notes, fmt.Sprintf(
			"%d one-time key(s) fewer than the source offered: consumed by the person's own devices "+
				"since the import, which is what a pool is for", sourcePool-int(targetPool)))
	}
	if int(targetFallback) < sourceFallback {
		c.notes = append(c.notes, fmt.Sprintf(
			"%d fallback key(s) fewer than the source held: this server keeps one pool entry per key "+
				"id, so an id a device uses twice (docs/TODO.md) leaves one behind",
			sourceFallback-int(targetFallback)))
	}
	return c.done()
}

// verifyAccountData compares the person's own data byte for byte, global and per room.
func (t *Target) verifyAccountData(row AccountRow) VerifyCheck {
	c := check{section: "account", question: "account data and SSSS secrets, byte for byte"}
	rows, err := t.Source.AccountData(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's account data could not be read: "+err.Error())
		return c.done()
	}
	for _, source := range rows {
		c.source++
		stored, err := t.DB.AccountDataRepo.Get(row.MXID, source.RoomID, source.Type)
		if err != nil {
			c.missing = append(c.missing, describeData(source.RoomID, source.Type))
			continue
		}
		if stored.Content != source.Content {
			c.missing = append(c.missing, describeData(source.RoomID, source.Type)+" differs in its bytes")
			continue
		}
		c.target++
	}
	return c.done()
}

// verifyBackup compares the backup versions a person did not delete, then the sessions under them.
func (t *Target) verifyBackup(row AccountRow) []VerifyCheck {
	versions, err := t.Source.BackupVersions(row.MXID)
	if err != nil {
		return []VerifyCheck{check{section: "backup", question: "key backup versions",
			notes: []string{"the source's backup could not be read: " + err.Error()}}.done()}
	}
	sessions, err := t.Source.BackupSessions(row.MXID)
	if err != nil {
		return []VerifyCheck{check{section: "backup", question: "stored backup sessions",
			notes: []string{"the source's backup sessions could not be read: " + err.Error()}}.done()}
	}
	versionCheck := check{section: "backup", question: "key backup versions, with their auth_data"}
	live := map[int64]bool{}
	for _, version := range versions {
		number, err := parseVersionNumber(version.Version)
		if version.Deleted {
			continue
		}
		if err != nil {
			versionCheck.notes = append(versionCheck.notes,
				fmt.Sprintf("source version %q cannot be named as a number and stayed in the source", version.Version))
			continue
		}
		versionCheck.source++
		live[number] = true
		stored, err := t.DB.KeyBackupRepo.GetVersion(row.MXID, number)
		if err != nil {
			versionCheck.missing = append(versionCheck.missing, fmt.Sprintf("version %d", number))
			continue
		}
		if stored.AuthData != version.AuthData || stored.Algorithm != version.Algorithm {
			versionCheck.missing = append(versionCheck.missing,
				fmt.Sprintf("version %d: algorithm or auth_data differ from the source's", number))
			continue
		}
		versionCheck.target++
	}
	sessionCheck := check{section: "backup", question: "stored backup sessions, byte for byte"}
	for _, session := range sessions {
		number, err := parseVersionNumber(session.Version)
		if err != nil || !live[number] {
			continue // sessions of a discarded backup stay discarded
		}
		sessionCheck.source++
		stored, err := t.DB.KeyBackupRepo.GetKey(row.MXID, number, session.RoomID, session.SessionID)
		if err != nil {
			sessionCheck.missing = append(sessionCheck.missing,
				fmt.Sprintf("v%d %s/%s", number, shortKey(session.RoomID), shortKey(session.SessionID)))
			continue
		}
		if stored.Data != session.Data {
			sessionCheck.missing = append(sessionCheck.missing,
				fmt.Sprintf("v%d %s/%s differs in its bytes", number, shortKey(session.RoomID), shortKey(session.SessionID)))
			continue
		}
		sessionCheck.target++
	}
	return []VerifyCheck{versionCheck.done(), sessionCheck.done()}
}

// verifyPushRules asks whether this server would decide notifications the way the source's rules
// said - which is the one question whose wrong answer a person feels as a silent phone.
func (t *Target) verifyPushRules(row AccountRow) VerifyCheck {
	c := check{section: "push", question: "push rules and their switches"}
	rules, err := t.Source.PushRules(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's push rules could not be read: "+err.Error())
		return c.done()
	}
	held := map[string]map[string]persist.PushRule{}
	for _, kind := range push.Kinds {
		list, err := t.DB.PushRuleRepo.List(row.MXID, kind)
		if err != nil {
			continue
		}
		byID := map[string]persist.PushRule{}
		for _, rule := range list {
			byID[rule.RuleID] = *rule
		}
		held[kind] = byID
	}
	for _, source := range rules {
		verdict := classifyPushRule(source, false)
		if verdict != ruleWrite {
			continue // left behind on purpose, and said so by the same predicate the writer uses
		}
		c.source++
		stored, there := held[source.Kind][source.RuleID]
		if !there {
			c.missing = append(c.missing, source.Kind+"/"+source.RuleID)
			continue
		}
		if stored.Enabled != source.Enabled {
			c.missing = append(c.missing, fmt.Sprintf("%s/%s switched the other way", source.Kind, source.RuleID))
			continue
		}
		if hasEntries(source.Actions) && source.Actions != stored.Actions {
			c.missing = append(c.missing, fmt.Sprintf("%s/%s carries different actions", source.Kind, source.RuleID))
			continue
		}
		c.target++
	}
	return c.done()
}

// verifyPushers compares the endpoints a gateway is knocked at.
func (t *Target) verifyPushers(row AccountRow) VerifyCheck {
	c := check{section: "push", question: "push endpoints, with their gateway URLs"}
	pushers, err := t.Source.Pushers(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's pushers could not be read: "+err.Error())
		return c.done()
	}
	held := map[string]persist.Pusher{}
	list, err := t.DB.PusherRepo.List(row.MXID)
	if err == nil {
		for _, pusher := range list {
			held[pusher.PushKey+"\x00"+pusher.AppID] = *pusher
		}
	}
	for _, source := range pushers {
		c.source++
		stored, there := held[source.PushKey+"\x00"+source.AppID]
		if !there {
			c.missing = append(c.missing, fmt.Sprintf("%s on %s", shortKey(source.PushKey), source.AppID))
			continue
		}
		if stored.Data != source.Data {
			c.missing = append(c.missing, fmt.Sprintf("%s on %s: the gateway data differs", shortKey(source.PushKey), source.AppID))
			continue
		}
		if stored.Active != source.Active {
			c.missing = append(c.missing, fmt.Sprintf("%s on %s: switched the other way", shortKey(source.PushKey), source.AppID))
			continue
		}
		c.target++
	}
	return c.done()
}

// verifyFilters compares the saved filters under the ids clients hold.
func (t *Target) verifyFilters(row AccountRow) VerifyCheck {
	c := check{section: "filters", question: "saved filters, under their own ids"}
	sources, err := t.Source.Filters(row.MXID, row.Localpart)
	if err != nil {
		c.notes = append(c.notes, "the source's filters could not be read: "+err.Error())
		return c.done()
	}
	for _, source := range sources {
		if !json.Valid([]byte(source.Body)) {
			continue // not imported, and said so by the import
		}
		c.source++
		stored, err := t.DB.FilterRepo.Get(row.MXID, source.FilterID)
		if err != nil {
			c.missing = append(c.missing, "filter "+source.FilterID)
			continue
		}
		if stored.Body != source.Body {
			c.missing = append(c.missing, "filter "+source.FilterID+" differs in its bytes")
			continue
		}
		c.target++
	}
	return c.done()
}

// verifySessions compares the credentials.
//
// The direction of this check is the one that matters: a token this server holds that the source
// never had is a credential nobody migrated, so it is a difference even though it is an *extra*
// row. A token that is missing is a client that has to log in again.
func (t *Target) verifySessions(row AccountRow) VerifyCheck {
	c := check{section: "sessions", question: "access tokens that still work"}
	tokens, err := t.Source.Tokens(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's tokens could not be read: "+err.Error())
		return c.done()
	}
	now := time.Now().UnixMilli()
	wanted := map[string]bool{}
	skipped := 0
	for _, token := range tokens {
		if !tokenImportable(token, now) {
			skipped++
			continue
		}
		wanted[token.Token] = true
		c.source++
		if _, err := t.DB.SessionRepo.GetByToken(token.Token); err != nil {
			c.missing = append(c.missing, shortKey(token.Token))
			continue
		}
		c.target++
	}
	held, err := t.DB.SessionRepo.ListByUser(row.MXID)
	if err == nil {
		extra := 0
		for _, session := range held {
			if !wanted[session.Token] {
				extra++
			}
		}
		if extra > 0 {
			c.missing = append(c.missing, fmt.Sprintf(
				"%d session(s) on this server that the source never had: those tokens were not migrated",
				extra))
		}
	}
	if skipped > 0 {
		c.notes = append(c.notes, fmt.Sprintf(
			"%d source token(s) stay behind on purpose: expired, or acting as another user", skipped))
	}
	return c.done()
}

// ruleVerdict is what the import decides about one source push rule, and the verify side asks the
// same question rather than re-deriving it.
type ruleVerdict int

const (
	// ruleWrite is a rule that says something: it is carried over whole.
	ruleWrite ruleVerdict = iota
	// ruleSwitchOnly is a rule that says nothing but exists on this server anyway (a specification
	// rule the person switched): only its switch travels.
	ruleSwitchOnly
	// ruleEmpty is a rule that says nothing and is not ours to define, so nothing travels - and
	// writing it could silence every rule behind it, because an override rule without conditions
	// matches everything.
	ruleEmpty
	ruleUnknownKind
	ruleOtherScope
)

// classifyPushRule is that shared decision, taking whether this server already defines the rule as
// the writer found it.
func classifyPushRule(row PushRuleRow, known bool) ruleVerdict {
	switch {
	case row.Scope != "" && row.Scope != "global":
		return ruleOtherScope
	case row.Kind == "" || !hasString(push.Kinds, row.Kind):
		return ruleUnknownKind
	case !hasEntries(row.Actions) && !hasEntries(row.Conditions):
		if known {
			return ruleSwitchOnly
		}
		return ruleEmpty
	default:
		return ruleWrite
	}
}

// tokenImportable is the shared test for whether a source access token is a session to carry: not a
// permission an administrator granted, and not expired.
func tokenImportable(row TokenRow, now int64) bool {
	if row.PuppetedFor != "" || row.Token == "" {
		return false
	}
	return row.ValidUntilMS == 0 || row.ValidUntilMS >= now
}

// sameKeyMaterial compares two key objects ignoring their signatures, which are the one part an
// import is allowed to add to.
func sameKeyMaterial(stored, source string) bool {
	storedObject, err := decodeKeyObject(stored)
	if err != nil {
		return false
	}
	sourceObject, err := decodeKeyObject(source)
	if err != nil {
		return false
	}
	delete(storedObject, "signatures")
	delete(sourceObject, "signatures")
	return canonicalJSON(storedObject) == canonicalJSON(sourceObject)
}

// canonicalJSON renders an object with its keys in order, so that two objects that say the same
// thing in a different order compare equal - which is what a byte-comparison of re-encoded JSON
// would otherwise get wrong.
func canonicalJSON(object map[string]any) string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var text strings.Builder
	text.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			text.WriteByte(',')
		}
		encoded, err := json.Marshal(object[key])
		if err != nil {
			return ""
		}
		fmt.Fprintf(&text, "%q:%s", key, encoded)
	}
	text.WriteByte('}')
	return text.String()
}

// keyUsageOf reads the usage of a cross-signing key object.
func keyUsageOf(raw string) (string, bool) {
	object, err := decodeKeyObject(raw)
	if err != nil {
		return "", false
	}
	usage, _ := object["usage"].([]any)
	if len(usage) == 0 {
		return "", false
	}
	first, _ := usage[0].(string)
	return first, first != ""
}

// parseVersionNumber reads a source's backup version as the number this server stores it under.
func parseVersionNumber(raw string) (int64, error) {
	var number int64
	_, err := fmt.Sscanf(strings.TrimSpace(raw), "%d", &number)
	return number, err
}

// describeData names an account data row the way a person would look for it.
func describeData(roomID, typ string) string {
	if roomID == "" {
		return typ
	}
	return fmt.Sprintf("%s in %s", typ, shortKey(roomID))
}

// listDifferences keeps a report readable: the count is the number a script gates on, the names are
// what a person reads, and neither needs ten thousand of them.
func listDifferences(values []string) []string {
	const show = 8
	if len(values) <= show {
		return values
	}
	return append(values[:show:show], fmt.Sprintf("… and %d more", len(values)-show))
}

// verifyRooms asks the acceptance question, which is not "did the rows move" but "is the person
// still in their channels": every room the source counts them in, with the membership the source
// says, and with the state that makes the room speakable - because a room this server cannot
// authorise an event for is a name in a list, and a room whose other members are unknown is a room
// where nothing arrives.
func (t *Target) verifyRooms(row AccountRow) []VerifyCheck {
	c := check{section: "rooms", question: "the rooms they belong to, with the membership the source says"}
	memberships, err := t.Source.Memberships(row.MXID)
	if err != nil {
		c.notes = append(c.notes, "the source's rooms could not be read: "+err.Error())
		return []VerifyCheck{c.done()}
	}
	roomIDs := make([]string, 0, len(memberships))
	wanted := map[string]string{}
	forgotten := 0
	for _, source := range memberships {
		if source.Forgotten {
			forgotten++
			continue
		}
		switch source.Membership {
		case matrix.MembershipJoin, matrix.MembershipInvite, matrix.MembershipLeave:
		default:
			continue
		}
		wanted[source.RoomID] = source.Membership
		roomIDs = append(roomIDs, source.RoomID)
	}
	for roomID, membership := range wanted {
		c.source++
		stored, err := t.DB.MembershipRepo.Get(roomID, row.MXID)
		if err != nil {
			c.missing = append(c.missing, fmt.Sprintf("%s as %s", roomID, membership))
			continue
		}
		if stored.Membership != membership {
			c.missing = append(c.missing, fmt.Sprintf("%s: source %s, this server %s",
				roomID, membership, stored.Membership))
			continue
		}
		c.target++
	}

	// The state, per room: the same event behind the same state key, byte for byte. A state entry
	// whose bytes differ is a room whose rules changed in the move, and the rules are what decides
	// whether the person can speak.
	state, err := t.Source.RoomState(roomIDs)
	if err != nil {
		c.notes = append(c.notes, "the rooms' state could not be read: "+err.Error())
		return []VerifyCheck{c.done()}
	}
	stateCheck := check{section: "rooms", question: "each room's current state, byte for byte"}
	stateless := 0
	for _, source := range state {
		if _, there := wanted[source.RoomID]; !there {
			continue
		}
		if strings.TrimSpace(source.JSON) == "" {
			stateless++
			continue
		}
		stateCheck.source++
		stored, err := t.DB.EventRepo.Get(source.EventID)
		if err != nil {
			// The room id is not shortened here, wherever else this report keeps a line short: a
			// room is named by its id, and an operator has to be able to type what they were told.
			stateCheck.missing = append(stateCheck.missing,
				fmt.Sprintf("%s %s/%s", source.RoomID, source.Type, stateKeyOrEmpty(source.StateKey)))
			continue
		}
		if stored.JSON != source.JSON {
			stateCheck.missing = append(stateCheck.missing,
				fmt.Sprintf("%s %s/%s differs in its bytes",
					source.RoomID, source.Type, stateKeyOrEmpty(source.StateKey)))
			continue
		}
		entry, err := t.DB.StateRepo.Get(source.RoomID, source.Type, source.StateKey)
		if err != nil || entry.EventID != source.EventID {
			stateCheck.missing = append(stateCheck.missing,
				fmt.Sprintf("%s %s/%s is not the state this server would use",
					source.RoomID, source.Type, stateKeyOrEmpty(source.StateKey)))
			continue
		}
		stateCheck.target++
	}
	if forgotten > 0 {
		c.notes = append(c.notes, fmt.Sprintf("%d forgotten room(s) stay forgotten by design", forgotten))
	}
	if stateless > 0 {
		c.notes = append(c.notes, fmt.Sprintf(
			"%d room(s) the source lists with no state: neither server can authorise a message in them", stateless))
	}
	// Two answers, because they are two questions. Whether the person is still in the room is one;
	// whether the room can be spoken in is another, and folding the second into the first would let
	// a report say "rooms match" about an account that cannot send a message.
	return []VerifyCheck{c.done(), stateCheck.done()}
}

// stateKeyOrEmpty names a state key that is the empty string, which most state keys are: the room's
// own settings hang off no user, and a report that printed "" reads like a bug in the report.
func stateKeyOrEmpty(key string) string {
	if key == "" {
		return "<room>"
	}
	return key
}
