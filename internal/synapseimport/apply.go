package synapseimport

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// The writing half of an import: what the source says about an account, turned into rows on
// this homeserver. docs/IMPORT-PLAN.md numbers the steps; this file covers M2 (the account
// and its profile) and M3 (the password they already type), and the sections after that are
// not here yet - which is reported as such rather than left as a silent gap.

// PasswordMode is what an import does with an account's password.
type PasswordMode int

const (
	// PasswordVerbatim carries the stored hash over and marks it as a Synapse hash, so the
	// login path checks it the way the server that made it did. This is the default: it is
	// the difference between "moving" and "everyone chooses a new password on a new server".
	PasswordVerbatim PasswordMode = iota
	// PasswordReset sets a given password in this server's own form, for an operator who
	// would rather not carry the source's pepper in a server's environment at all.
	PasswordReset
	// PasswordLock imports everything except a usable password, and tells the person so.
	// Better than a login that fails forever with a message blaming them.
	PasswordLock
)

// ParsePasswordMode reads the -password flag: verbatim, reset:<password>, or lock.
func ParsePasswordMode(value string) (PasswordMode, string, error) {
	switch {
	case value == "" || value == "verbatim":
		return PasswordVerbatim, "", nil
	case value == "lock":
		return PasswordLock, "", nil
	case strings.HasPrefix(value, "reset:"):
		password := strings.TrimPrefix(value, "reset:")
		if strings.TrimSpace(password) == "" {
			return PasswordVerbatim, "", errors.New("-password reset: needs a password after the colon")
		}
		return PasswordReset, password, nil
	default:
		return PasswordVerbatim, "", fmt.Errorf("-password wants verbatim, lock, or reset:<password>, got %q", value)
	}
}

// String names the mode for a report.
func (m PasswordMode) String() string {
	switch m {
	case PasswordReset:
		return "reset"
	case PasswordLock:
		return "lock"
	default:
		return "verbatim"
	}
}

// AccountRow is one account as its own row holds it, profile included. The password hash is
// here because the password section needs it; nothing below prints it.
type AccountRow struct {
	MXID         string
	Localpart    string
	Admin        bool
	Deactivated  bool
	Guest        bool
	CreatedMS    int64
	DisplayName  string
	AvatarURL    string
	PasswordHash string
	PasswordKind string
	// Erased is the guard that runs before anything else about an account: someone in
	// erased_users asked the old server to forget them, and carrying that account over would
	// undo the one thing they asked for.
	Erased bool
}

// AccountRow reads one account's own row and its profile.
func (s *Source) AccountRow(mxid string) (AccountRow, error) {
	row := AccountRow{MXID: mxid}
	_, after, _ := strings.Cut(mxid, ":")
	row.Localpart = strings.TrimPrefix(strings.TrimSuffix(mxid, ":"+after), "@")

	columns, err := s.Columns("users")
	if err != nil {
		return row, err
	}
	selected := []string{"name", "password_hash"}
	for _, optional := range []string{"admin", "deactivated", "is_guest", "creation_ts"} {
		if hasString(columns, optional) {
			selected = append(selected, optional)
		} else {
			selected = append(selected, "null as "+optional)
		}
	}
	var (
		admin, deactivated, guest, created sql.NullInt64
		hash                               string
	)
	err = s.db.QueryRow(`select `+strings.Join(selected, ", ")+` from users where name = ?`, mxid).
		Scan(&row.MXID, &hash, &admin, &deactivated, &guest, &created)
	if err != nil {
		return row, fmt.Errorf("reading the account %s from %s: %w", mxid, s.path, explainOpen(err))
	}
	row.PasswordHash = hash
	row.PasswordKind = PasswordKind(hash)
	row.Admin, row.Deactivated, row.Guest = admin.Int64 != 0, deactivated.Int64 != 0, guest.Int64 != 0
	row.CreatedMS = created.Int64 * 1000 // users.creation_ts counts seconds, everything else here counts milliseconds

	// The name and the avatar, from whichever column this source names the account with.
	displayname, avatar, err := s.profileOf(mxid)
	if err != nil {
		return row, err
	}
	row.DisplayName, row.AvatarURL = displayname, avatar

	if ok, err := s.TableExists("erased_users"); err != nil {
		return row, err
	} else if ok {
		var erased int
		if err := s.db.QueryRow(`select count(*) from erased_users where user_id = ?`, mxid).Scan(&erased); err != nil {
			return row, fmt.Errorf("asking %s whether %s was erased: %w", s.path, mxid, explainOpen(err))
		}
		row.Erased = erased > 0
	}
	return row, nil
}

// Target is the homeserver an import writes to, and the choices the operator made about it.
type Target struct {
	DB *persist.Database
	// Source is read again for the sections whose rows are wider than one account: the key
	// material travels as objects and signatures that only the source can join up.
	Source     *Source
	ServerName string
	// Sections are the sections this run writes. A section the operator asked for that this
	// build cannot write is reported, not ignored: a run that quietly skipped the key
	// material would be the migration lying the plan exists to prevent.
	Sections []string
	Password PasswordMode
	// ResetPassword is the password to set when Password is PasswordReset.
	ResetPassword string
	// Force lets a run update an account this server already holds. Without it an existing
	// account is left alone, because whose keys win is not a question a tool should answer
	// by default.
	Force bool
	// ServerNameMatchesSource is set by the caller; writing is refused when it is not, since
	// the identity of an account is its MXID and a takeover is the only case where the
	// source's rows are the same identity as this server's.
	ServerNameMatchesSource bool
	// Media is the answer about the old server's content store. It belongs to the server rather
	// than to a person, so it is written by ApplyServerSections, after the accounts.
	Media MediaSelection
	// MediaDir is where this server keeps content bytes: a directory writes them there, an empty
	// value keeps them in the row. It has to be the directory the running server is configured
	// with, because content written to a path nobody reads is content that was never imported -
	// which is why the flag defaults to the same place the server's own default points at.
	MediaDir string
	// HistorySince is how far back the old server's conversation travels; zero leaves every
	// timeline where it is, which is what a run did before this section existed.
	HistorySince time.Duration

	// streamPos is where this run's positions start and then climb from. Positions are
	// allocated here rather than through a running service because an import writes to a
	// database that is not being served - and because the start has to be chosen once, above
	// anything the source published under this same domain. See seedPositions.
	streamPos  int64
	raisedFrom int64
	raisedTo   int64
}

// AccountResult is what happened to one account.
type AccountResult struct {
	MXID      string   `json:"mxid"`
	Localpart string   `json:"localpart"`
	Written   []string `json:"written,omitempty"`
	Skipped   []string `json:"skipped,omitempty"`
	// Created distinguishes a new account from an existing one touched by -force.
	Created bool `json:"created"`
}

// Apply writes the selected sections for each account. It returns one result per account and
// an error only for the whole run - a per-account problem is a skipped section with a
// reason, because an operator migrating six accounts should get five migrated and a clear
// sentence about the sixth, not a rollback and a guess.
func (t *Target) Apply(rows []AccountRow) ([]AccountResult, error) {
	if !t.ServerNameMatchesSource {
		return nil, errors.New("this server does not serve the source's domain: an import writes accounts under this server's own name, so the takeover has to be decided before anything is written")
	}
	if t.Source == nil && (t.writes("keys") || t.writes("devices") || t.writes("account") ||
		t.writes("backup") || t.writes("push") || t.writes("rooms")) {
		return nil, errors.New("the devices and keys sections need the source to be handed to the target; refusing to write accounts without their sessions")
	}
	if err := t.seedPositions(); err != nil {
		return nil, err
	}
	var results []AccountResult
	for _, row := range rows {
		result, err := t.applyOne(row)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

// applyOne writes one account, honouring the selected sections.
func (t *Target) applyOne(row AccountRow) (AccountResult, error) {
	result := AccountResult{MXID: row.MXID, Localpart: row.Localpart}
	localpart := strings.ToLower(row.Localpart)

	if row.Erased {
		result.Skipped = append(result.Skipped,
			"everything: the source lists this account in erased_users, and importing it would undo that request")
		return result, nil
	}
	if !matrix.ValidLocalpart(localpart) {
		result.Skipped = append(result.Skipped,
			"everything: the name is not one this server can hold (lower case letters, numbers, dot, dash, underscore, equals, slash)")
		return result, nil
	}
	// A Synapse can serve several domains, and the tables around an account hold rows for
	// users of other servers too - measured on a real source: cross-signing keys of six
	// domains, only one of them its own. An account of a domain this server does not serve
	// cannot be imported at all: writing it would mint a second identity that borrows a
	// localpart, whose signed material was made for somebody else's user id.
	if domain := matrix.DomainOf(row.MXID); domain != "" && domain != t.ServerName {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"everything: %s belongs to %s and this server serves %s, so importing it would rename it", row.MXID, domain, t.ServerName))
		return result, nil
	}
	// A run only reaches the database when at least one of the sections it asked for exists.
	// Saying it in terms of "which sections does this build write" rather than naming two of
	// them means a new section cannot reopen this door by accident.
	if len(t.Sections) == len(PendingSections(t.Sections)) {
		result.Skipped = append(result.Skipped,
			"everything: none of the selected sections is built yet (docs/IMPORT-PLAN.md numbers them)")
		return result, nil
	}

	existing, err := t.DB.UserRepo.GetByLocalpart(localpart)
	if err != nil && !persist.IsNotFound(err) {
		return result, fmt.Errorf("looking for @%s on this server: %w", localpart, err)
	}
	created := persist.IsNotFound(err)

	if !created && !t.Force {
		result.Skipped = append(result.Skipped,
			"everything: this server already holds @"+localpart+" and -force was not given (whose values win is not a default)")
		return result, nil
	}

	user := existing
	if created {
		user = &persist.User{
			ID:        matrix.UserMxid(localpart, t.ServerName),
			Localpart: localpart,
		}
		if row.CreatedMS > 0 {
			user.Model.CreatedAt = time.UnixMilli(row.CreatedMS)
		}
	}

	if t.writes("identity") {
		user.Admin = row.Admin
		user.Deactivated = row.Deactivated
		user.Guest = row.Guest
		result.Written = append(result.Written, "identity")
	}

	if t.writes("password") {
		switch t.Password {
		case PasswordLock:
			user.PasswordHash, user.PasswordScheme = "", ""
			result.Written = append(result.Written, "password (locked: no usable password, the person has to reset it)")
		case PasswordReset:
			hash, err := bcrypt.GenerateFromPassword([]byte(t.ResetPassword), bcrypt.DefaultCost)
			if err != nil {
				return result, fmt.Errorf("hashing the replacement password for @%s: %w", localpart, err)
			}
			user.PasswordHash, user.PasswordScheme = string(hash), ""
			result.Written = append(result.Written, "password (replaced with the -password reset value)")
		default:
			if !strings.HasPrefix(row.PasswordKind, "bcrypt") {
				result.Skipped = append(result.Skipped,
					"password: the source stores "+row.PasswordKind+" and Lattice verifies bcrypt, so this account needs -password reset:<new>")
			} else if row.PasswordHash == "" {
				result.Skipped = append(result.Skipped, "password: the source stores none")
			} else {
				user.PasswordHash = row.PasswordHash
				// The marker is what lets the login path check a hash made over
				// NFKC(password) plus a pepper, and it is cleared on the first successful
				// login so the pepper can leave the deployment.
				user.PasswordScheme = persist.PasswordSchemeSynapse
				result.Written = append(result.Written, "password (verbatim as "+row.PasswordKind+", rewritten on first sign-in)")
			}
		}
	}

	if created {
		if err := t.DB.UserRepo.Create(user); err != nil {
			return result, fmt.Errorf("creating @%s: %w", localpart, err)
		}
		result.Created = true
	} else if err := t.DB.UserRepo.Save(user); err != nil {
		return result, fmt.Errorf("updating @%s: %w", localpart, err)
	}

	if t.writes("identity") {
		profile, err := t.applyProfile(user.ID, row)
		if err != nil {
			return result, err
		}
		if profile != "" {
			result.Written = append(result.Written, "profile ("+profile+")")
		}
	}
	if t.writes("devices") || t.writes("keys") {
		if err := t.applyM4(user.ID, &result); err != nil {
			return result, err
		}
	}
	if t.writes("account") {
		if err := t.applyAccount(user.ID, &result); err != nil {
			return result, err
		}
	}
	if t.writes("backup") {
		if err := t.applyBackup(user.ID, &result); err != nil {
			return result, err
		}
	}
	if t.writes("push") {
		if err := t.applyPush(user.ID, &result); err != nil {
			return result, err
		}
	}
	if t.writes("rooms") {
		if err := t.applyRooms(user.ID, &result); err != nil {
			return result, err
		}
	}
	if t.writes("filters") {
		if err := t.applyFilters(user.ID, user.Localpart, &result); err != nil {
			return result, err
		}
	}
	if t.writes("sessions") {
		if err := t.applySessions(user.ID, &result); err != nil {
			return result, err
		}
	}
	for _, section := range t.unbuiltSections() {
		result.Skipped = append(result.Skipped, section+": this build has not written that section yet (docs/IMPORT-PLAN.md numbers them)")
	}
	return result, nil
}

// applyProfile writes the display name and avatar the source holds, skipping whichever are
// empty rather than erasing what this server may already have.
func (t *Target) applyProfile(userID string, row AccountRow) (string, error) {
	var written []string
	if row.DisplayName != "" {
		if err := t.DB.ProfileRepo.Set(userID, "displayname", row.DisplayName); err != nil {
			return "", fmt.Errorf("storing the display name of %s: %w", userID, err)
		}
		written = append(written, "display name")
	}
	if row.AvatarURL != "" {
		if err := t.DB.ProfileRepo.Set(userID, "avatar_url", row.AvatarURL); err != nil {
			return "", fmt.Errorf("storing the avatar of %s: %w", userID, err)
		}
		written = append(written, "avatar")
	}
	return strings.Join(written, ", "), nil
}

// writes reports whether a section is selected.
func (t *Target) writes(section string) bool {
	for _, selected := range t.Sections {
		if selected == section {
			return true
		}
	}
	return false
}

// builtSections are the ones this build can write; the plan numbers the rest.
var builtSections = map[string]bool{
	"identity": true, "password": true, "devices": true, "keys": true,
	"account": true, "backup": true, "push": true, "filters": true, "sessions": true,
	"rooms": true, "media": true, "history": true,
}

// ImportedRooms lists the rooms the given accounts are members of on this server, which is the
// scope a timeline window reads: the rooms this run carried a person into, and nothing else. A
// server-wide window would pull in rooms nobody here is part of.
func (t *Target) ImportedRooms(mxids []string) ([]string, error) {
	seen := map[string]bool{}
	var rooms []string
	for _, mxid := range mxids {
		if !strings.HasPrefix(mxid, "@") {
			continue
		}
		list, err := t.DB.MembershipRepo.RoomsFor(mxid, matrix.MembershipJoin)
		if err != nil {
			return nil, fmt.Errorf("listing the rooms of %s: %w", mxid, err)
		}
		for _, roomID := range list {
			if !seen[roomID] {
				seen[roomID] = true
				rooms = append(rooms, roomID)
			}
		}
	}
	sort.Strings(rooms)
	return rooms, nil
}

// ApplyServerSections writes the two sections that belong to a server rather than to a person:
// the content store and the conversation of the window. Both run after Apply because both read
// what the accounts left behind - the state that names the avatars, the membership rows that say
// which rooms' history is worth carrying.
//
// It returns the lines the operator should read: one per section, then every reason something
// stayed behind. An error is only the whole section failing, never one file or one event.
func (t *Target) ApplyServerSections(mxids []string) ([]string, error) {
	var notes []string
	if t.writes("media") {
		tally, err := t.ApplyMedia(t.Media)
		if err != nil {
			return notes, err
		}
		notes = append(notes, tally.describe())
		for _, note := range tally.Skipped {
			notes = append(notes, "note: "+note)
		}
		for _, problem := range tally.Errors {
			notes = append(notes, "problem: "+problem)
		}
	}
	if t.writes("history") {
		if t.HistorySince <= 0 {
			return notes, fmt.Errorf("the timeline section needs a window: -history-since 90d")
		}
		rooms, err := t.ImportedRooms(mxids)
		if err != nil {
			return notes, err
		}
		if len(rooms) == 0 {
			notes = append(notes, "timeline: nothing written, no imported account is a member of a room here")
			return notes, nil
		}
		tally, err := t.ApplyHistory(rooms, t.HistorySince)
		if err != nil {
			return notes, err
		}
		notes = append(notes, tally.describe())
		for _, note := range tally.Skipped {
			notes = append(notes, "note: "+note)
		}
		for _, problem := range tally.Errors {
			notes = append(notes, "problem: "+problem)
		}
	}
	return notes, nil
}

// PendingSections lists the selected sections this build cannot write yet, in the order the
// operator asked for them. It is exported because the command says it to the operator after
// a run, and a section silently missing from that sentence is exactly how a migration ends
// up looking finished.
func PendingSections(selected []string) []string {
	var pending []string
	for _, section := range selected {
		if !builtSections[section] {
			pending = append(pending, section)
		}
	}
	return pending
}

// unbuiltSections is the target's own view of the same list.
func (t *Target) unbuiltSections() []string { return PendingSections(t.Sections) }

// seedPositions decides where this run's stream positions start.
//
// The number is the one the whole of M4 is arranged around. A device-list position is not
// private to a homeserver: peers have seen this domain publish positions, and they keep the
// highest one they saw per user (a Synapse holds them in device_lists_remote_extremeties).
// A takeover keeps the domain, so an import that starts at 1 does not look like a fresh
// server to those peers - it looks like an update older than the one they already have, and
// they file it and never ask again. The imported keys are then perfectly stored and invisible.
//
// So the run starts above both: whatever this database already holds, and whatever the source
// published as its device-list position. Measured on the source this feature was written
// against, that number was 1211.
func (t *Target) seedPositions() error {
	latest, err := t.DB.LatestStreamPos()
	if err != nil && !errors.Is(err, persist.ErrNoStreamPos) {
		return fmt.Errorf("asking this server for its highest stream position: %w", err)
	}
	t.streamPos = int64(latest)
	if t.Source == nil {
		return nil
	}
	position, found, err := t.Source.deviceListPosition()
	if err != nil {
		return err
	}
	if found && position > t.streamPos {
		t.raisedFrom, t.raisedTo = int64(latest), position
		t.streamPos = position
	}
	return nil
}

// nextPos hands out the next position. Nothing in an import shares the counter with a running
// server, because there is no running server: see PositionNote.
func (t *Target) nextPos() int64 {
	t.streamPos++
	return t.streamPos
}

// currentPos is where this server's stream stands without taking a number: a session that starts
// now reads its first sync from here, the way a fresh login does.
func (t *Target) currentPos() uint64 { return uint64(t.streamPos) }

// PositionNote is the sentence an operator needs when the import had to start above where this
// server was. A server that is already running keeps its counter in memory, so an import under
// its feet would leave it handing out positions from before the imported ones - and its own
// clients would then treat the imported changes as something they had already seen.
func (t *Target) PositionNote() string {
	if t.raisedTo == 0 {
		return ""
	}
	return fmt.Sprintf("stream positions for the imported rows start at %d, above the %d this database had: the source published device-list positions up to %d under this same domain, and a peer that cached one of those files a lower number as stale and never asks again. Let this server start after the import, so its own counter begins above them.",
		t.raisedTo+1, t.raisedFrom, t.raisedTo)
}

// profileOf reads an account's display name and avatar from a source's `profiles` table,
// whichever way that table names the account.
//
// The table is the reason this is a function and not one query. Schema 95, measured on a live
// source on 2026-12-06, keys `user_id` by the **localpart** and carries the MXID in
// `full_user_id`:
//
//	user_id='operator'  full_user_id='@operator:matrix.example.org'  displayname='<the operator>'
//
// A single `where user_id = <mxid>` matched no row and reported no error, so every imported
// account arrived nameless and the operator's Element showed nothing where a name belongs -
// while a bot in a federated room, asking over `/_matrix/federation/v1/query/profile`, got an
// empty display name and could not resolve the user it was addressing at all.
//
// The fullest spelling is tried first, and a row found by localpart alone is accepted only when
// it does not name a different account: one Synapse can serve several domains, and a localpart
// identifies a person only within one of them.
func (s *Source) profileOf(mxid string) (displayname, avatar string, err error) {
	ok, err := s.TableExists("profiles")
	if err != nil || !ok {
		return "", "", err
	}
	columns, err := s.Columns("profiles")
	if err != nil || len(columns) == 0 {
		return "", "", err
	}
	const selected = `displayname, avatar_url, `
	scans := func(clause string, args ...any) (bool, error) {
		var name, pic, keyedBy sql.NullString
		q := `select ` + selected + `coalesce(full_user_id, '') from profiles where ` + clause
		if !hasString(columns, "full_user_id") {
			q = `select ` + selected + `'' from profiles where ` + clause
		}
		if err := s.db.QueryRow(q, args...).Scan(&name, &pic, &keyedBy); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, fmt.Errorf("reading the profile of %s from %s: %w", mxid, s.path, explainOpen(err))
		}
		if keyedBy.String != "" && keyedBy.String != mxid {
			// Another domain's account with the same local part.
			return false, nil
		}
		displayname, avatar = name.String, pic.String
		return true, nil
	}
	localpart := LocalpartOf(mxid)
	if hasString(columns, "full_user_id") {
		if found, err := scans(`"full_user_id" = ? or "user_id" = ?`, mxid, mxid); err != nil || found {
			return displayname, avatar, err
		}
	}
	for _, column := range []string{"user_id", "user_name"} {
		if hasString(columns, column) {
			if _, err := scans(`"`+column+`" = ?`, localpart); err != nil {
				return "", "", err
			}
			return displayname, avatar, nil
		}
	}
	return "", "", nil
}
