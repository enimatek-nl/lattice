package synapseimport

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Section is one part of an account that can be imported, and named in -only and -skip.
// The names are the operator's interface, so adding one is a decision about a command
// line and not just about a query.
type Section struct {
	Name    string
	Summary string
	// Tables are the source tables this section reads. The report uses them to say which
	// sections the source can actually serve.
	Tables []string
	// Ready marks a section this build writes, and it is the difference between a report an
	// operator can plan a migration from and one they have to distrust. The first step of the
	// plan was deliberately a command that wrote nothing, and a report that overstates what the
	// build does is that same lie in the other direction: it makes an operator believe a
	// section arrived that they will discover, weeks later, was never written.
	Ready bool
	// OptIn marks a section that stays out of a run unless it is named. One section needs it:
	// importing access tokens makes credentials this server honours, so it cannot be something a
	// default run does on the way past.
	OptIn bool
}

// Sections lists the parts of an account, in the order an operator reads them.
var Sections = []Section{
	{Name: "identity", Summary: "the account itself, its flags and its profile", Ready: true},
	{Name: "password", Summary: "the stored hash, verified against the source's form", Ready: true},
	{Name: "devices", Summary: "device ids, display names and last activity (dehydrated sessions stay out)", Ready: true},
	{Name: "keys", Summary: "device keys, one-time keys, fallback keys, cross-signing keys and signatures", Ready: true},
	{Name: "backup", Summary: "server-side key backup versions and their stored sessions", Ready: true},
	{Name: "account", Summary: "account data, global and per room, including the SSSS secrets", Ready: true},
	{Name: "push", Summary: "push rules and the endpoints a gateway is knocked at", Ready: true},
	{Name: "filters", Summary: "saved /user_filter bodies, under the ids clients hold", Ready: true},
	// The section that answers "am I still in my channels". It is not history: it is which rooms the
	// person belongs to and what those rooms are right now, without which a migrated account syncs to
	// an empty list while the world still believes they are in twelve of them.
	{Name: "rooms", Summary: "the rooms they belong to, and each room's current state (never its history)",
		Tables: []string{"local_current_membership", "current_state_events", "event_json", "rooms"},
		Ready:  true},
	// OptIn: a session is a credential. The section never runs because it was not excluded; it
	// runs because somebody typed -sessions.
	{Name: "sessions", Summary: "access tokens: live sessions, only with -sessions",
		Ready: true, OptIn: true},
	// OptIn like sessions, for a different reason: content is bytes rather than rows, and a run
	// should not carry a gigabyte because a flag was forgotten. -media says which files, and the
	// section only names the work.
	{Name: "media", Summary: "the content the old server holds, under the ids the state already names",
		Ready: true, OptIn: true},
	{Name: "history", Summary: "the conversation of the window, as far back as -history-since reaches",
		Ready: true, OptIn: true},
	{Name: "receipts", Summary: "read markers and receipts, for rooms this server has"},
}

// SectionNames lists the section names, for a flag's usage text and for validating input.
func SectionNames() []string {
	names := make([]string, 0, len(Sections))
	for _, section := range Sections {
		names = append(names, section.Name)
	}
	return names
}

// DefaultSectionNames lists the sections a run takes when nobody named any: every ready one, and
// not the opt-in ones. Naming a section with -only or -sessions overrides this.
func DefaultSectionNames() []string {
	var names []string
	for _, section := range Sections {
		if section.Ready && !section.OptIn {
			names = append(names, section.Name)
		}
	}
	return names
}

// LookupSection finds a section by name.
func LookupSection(name string) (Section, bool) {
	for _, section := range Sections {
		if section.Name == name {
			return section, true
		}
	}
	return Section{}, false
}

// expectedTables is what this package knows to look for, with the role each table plays.
// It is a description of intent, not a requirement: a source missing an optional table
// loses that section of the import and gains a line in the report.
var expectedTables = []struct {
	Name  string
	Role  string
	Needs bool // without it, the source is not a Synapse worth importing from
}{
	{Name: "users", Role: "the accounts", Needs: true},
	{Name: "profiles", Role: "display name and avatar"},
	{Name: "devices", Role: "device ids and last activity"},
	{Name: "e2e_device_keys_json", Role: "device keys, self-signature included"},
	{Name: "e2e_cross_signing_keys", Role: "master, self-signing and user-signing keys"},
	{Name: "e2e_cross_signing_signatures", Role: "who signed which key"},
	{Name: "e2e_one_time_keys_json", Role: "one-time keys"},
	{Name: "e2e_fallback_keys_json", Role: "fallback keys"},
	{Name: "account_data", Role: "global account data"},
	{Name: "room_account_data", Role: "per-room account data"},
	{Name: "e2e_room_keys_versions", Role: "key backup versions"},
	{Name: "e2e_room_keys", Role: "stored key backup sessions"},
	{Name: "pushers", Role: "push endpoints"},
	{Name: "push_rules", Role: "push rules"},
	{Name: "push_rules_enable", Role: "push rules that were switched off"},
	{Name: "user_filters", Role: "saved filters"},
	{Name: "user_threepids", Role: "email addresses and phone numbers"},
	{Name: "erased_users", Role: "accounts that were erased on request"},
	{Name: "device_lists_stream", Role: "device-list changes, and the position peers last saw"},
	{Name: "stream_positions", Role: "where each Synapse stream generator stands"},
	{Name: "access_tokens", Role: "live sessions"},
	{Name: "receipts_linearized", Role: "read receipts"},
	{Name: "user_ips", Role: "login history"},
	{Name: "deleted_pushers", Role: "pushers that were removed"},
	{Name: "push_rules_stream", Role: "push-rule change stream"},
	{Name: "ignored_users", Role: "ignored users, derived from account data"},
	{Name: "dehydrated_devices", Role: "dehydrated (MSC3202) devices"},
}

// Inventory is what a read of a source says: the source itself, what it holds, per
// account, and what would be left behind.
type Inventory struct {
	Source struct {
		Path           string `json:"path"`
		SchemaVersion  int    `json:"schema_version"`
		SchemaUpgraded bool   `json:"schema_upgraded"`
		// Domain is where the accounts live, taken from their ids. It is what the
		// takeover check is compared against, and it is the answer to "which Synapse is
		// this" when a directory of dump files is on the table.
		Domain string `json:"domain"`
		// Domains lists every domain the source's accounts are on, busiest first. A Synapse
		// that serves more than one is not a mistake, and an operator moving one domain at a
		// time needs the report to say so instead of leaving the field empty.
		Domains []string `json:"domains,omitempty"`
	} `json:"source"`

	// Target is the homeserver this report was run against - the one the accounts would
	// arrive in. A report that does not name it is a report about nothing, and a fresh
	// file is a different answer from a server that already holds three of these accounts.
	Target struct {
		Path   string `json:"path"`
		Name   string `json:"name"`
		Exists bool   `json:"exists"`
	} `json:"target"`

	// DryRun marks a run that reported and wrote nothing, which is what -dry-run promises
	// and what an operator rerunning a command needs to see before anything else.
	DryRun bool `json:"dry_run"`
	// MediaMode and HistoryWindow say what this run carries of the two sections that belong to the
	// server rather than to a person. They are here because the drop list is printed from this
	// report, and a line saying "media stays behind" next to `-media all` is a report that cannot
	// be read. Empty means the run carries neither.
	MediaMode     string `json:"media_mode,omitempty"`
	HistoryWindow string `json:"history_window,omitempty"`

	Tables      []TableState     `json:"tables"`
	Accounts    []AccountDetails `json:"accounts"`
	Streams     StreamPositions  `json:"streams"`
	Drops       []Drop           `json:"drops"`
	BuildWrites bool             `json:"build_writes"`
}

// TableState is one expected table, and what the source had to say about it.
type TableState struct {
	Name  string `json:"name"`
	Role  string `json:"role"`
	Found bool   `json:"found"`
	Rows  int64  `json:"rows"`
	Note  string `json:"note,omitempty"`
}

// StreamPositions are the positions a peer may already hold a copy of, which is why they
// are read at all: an importer that continues below them publishes news the network files
// as stale. Synapse keeps the generators in stream_positions and the history in
// device_lists_stream; a source with neither has no published position to exceed.
type StreamPositions struct {
	DeviceListStream      int64 `json:"device_list_stream"`
	DeviceListStreamKnown bool  `json:"device_list_stream_known"`
	AccountData           int64 `json:"account_data"`
	AccountDataKnown      bool  `json:"account_data_known"`
}

// Drop is one thing that will not be carried over, with the reason and the number of
// rows it concerns. Silence about a dropped thing is how a migration looks finished.
type Drop struct {
	What   string `json:"what"`
	Reason string `json:"reason"`
	Rows   int64  `json:"rows,omitempty"`
}

// AccountDetails is one account as the source holds it, with a count per section.
type AccountDetails struct {
	Account
	Counts   AccountCounts `json:"counts"`
	Secrets  []string      `json:"secrets,omitempty"`
	Existing bool          `json:"existing_on_target"`
	Concerns []string      `json:"concerns,omitempty"`
}

// AccountCounts holds the per-section row counts. The field names read as the plan's
// mapping table does, so a report line and a row of that table say the same thing.
type AccountCounts struct {
	Profile              int64 `json:"profile"`
	Threepids            int64 `json:"threepids"`
	Devices              int64 `json:"devices"`
	DeviceKeys           int64 `json:"device_keys"`
	OneTimeKeys          int64 `json:"one_time_keys"`
	FallbackKeys         int64 `json:"fallback_keys"`
	CrossSigningKeys     int64 `json:"cross_signing_keys"`
	CrossSigningSignedBy int64 `json:"cross_signing_signatures_received"`
	BackupVersions       int64 `json:"backup_versions"`
	BackupSessions       int64 `json:"backup_sessions"`
	AccountData          int64 `json:"account_data"`
	RoomAccountData      int64 `json:"room_account_data"`
	PushRules            int64 `json:"push_rules"`
	Pushers              int64 `json:"pushers"`
	Filters              int64 `json:"filters"`
	AccessTokens         int64 `json:"access_tokens"`
	Rooms                int64 `json:"rooms"`
	RoomStateEvents      int64 `json:"room_state_events"`
	Receipts             int64 `json:"receipts"`
}

// Inventory reads everything the report needs. The source is not modified: every query
// here is a count or a select, on a handle opened mode=ro.
func (s *Source) Inventory(accounts []Account) (*Inventory, error) {
	inventory := &Inventory{}
	inventory.Source.Path = s.path
	inventory.Source.SchemaVersion, inventory.Source.SchemaUpgraded = s.SchemaVersion()
	inventory.Source.Domain = s.domain
	inventory.Source.Domains = s.Domains()

	for _, expected := range expectedTables {
		state := TableState{Name: expected.Name, Role: expected.Role}
		ok, err := s.TableExists(expected.Name)
		if err != nil {
			return nil, err
		}
		state.Found = ok
		if ok {
			if state.Rows, err = s.Count(expected.Name); err != nil {
				return nil, err
			}
		} else if expected.Needs {
			// probe() already refuses the one table this can never work without; a later
			// requirement is reported rather than being a second refusal path.
			state.Note = "required by a later step"
		}
		inventory.Tables = append(inventory.Tables, state)
	}

	var err error
	if inventory.Streams.DeviceListStream, inventory.Streams.DeviceListStreamKnown, err = s.deviceListPosition(); err != nil {
		return nil, err
	}
	if inventory.Streams.AccountData, inventory.Streams.AccountDataKnown, err = s.GeneratorPosition("account_data"); err != nil {
		return nil, err
	}

	for _, account := range accounts {
		details := AccountDetails{Account: account}
		if details.Counts, err = s.counts(account); err != nil {
			return nil, err
		}
		if details.Secrets, err = s.secretTypesHeld(account.MXID); err != nil {
			return nil, err
		}
		details.Concerns = concerns(account, details.Counts)
		inventory.Accounts = append(inventory.Accounts, details)
	}

	inventory.Drops = s.drops(inventory)
	return inventory, nil
}

// counts asks for one account's rows per section. Tables the source does not have yield
// zero, which is the same answer they yield in a Synapse that never had that feature.
func (s *Source) counts(account Account) (AccountCounts, error) {
	mxid := account.MXID
	var counts AccountCounts
	ask := func(table, predicate string, into *int64) error {
		count, err := s.CountWhere(table, predicate, mxid)
		if err != nil {
			return err
		}
		*into = count
		return nil
	}
	// askByUser counts through [Source.countByUser], which reads whichever user column the table
	// carries and does not assume it holds the MXID.
	askByUser := func(table string, into *int64) error {
		count, err := s.countByUser(table, mxid)
		if err != nil {
			return err
		}
		*into = count
		return nil
	}
	// profiles, keyed by localpart on the schema measured here and by MXID on others - see
	// [Source.UserPredicate]. Counting it by MXID reported 0 for accounts that had a name,
	// which is the report agreeing with the importer's own mistake.
	if err := askByUser("profiles", &counts.Profile); err != nil {
		return counts, err
	}
	if err := ask("user_threepids", "user_id = ?", &counts.Threepids); err != nil {
		return counts, err
	}
	if err := ask("devices", "user_id = ?", &counts.Devices); err != nil {
		return counts, err
	}
	if err := ask("e2e_device_keys_json", "user_id = ?", &counts.DeviceKeys); err != nil {
		return counts, err
	}
	if err := ask("e2e_one_time_keys_json", "user_id = ?", &counts.OneTimeKeys); err != nil {
		return counts, err
	}
	if err := ask("e2e_fallback_keys_json", "user_id = ?", &counts.FallbackKeys); err != nil {
		return counts, err
	}
	if err := ask("e2e_cross_signing_keys", "user_id = ?", &counts.CrossSigningKeys); err != nil {
		return counts, err
	}
	// The signatures table names the signer and the signed; what matters for one account
	// is how often it was signed by others, which is the target side of the row.
	if err := ask("e2e_cross_signing_signatures", "target_user_id = ?", &counts.CrossSigningSignedBy); err != nil {
		return counts, err
	}
	if err := ask("e2e_room_keys_versions", "user_id = ?", &counts.BackupVersions); err != nil {
		return counts, err
	}
	if err := ask("e2e_room_keys", "user_id = ?", &counts.BackupSessions); err != nil {
		return counts, err
	}
	if err := ask("account_data", "user_id = ?", &counts.AccountData); err != nil {
		return counts, err
	}
	if err := ask("room_account_data", "user_id = ?", &counts.RoomAccountData); err != nil {
		return counts, err
	}
	// Synapse names the user column of its push tables user_name; the same is asked here
	// of whichever column the source actually has, so a source that words it differently
	// is not a reason to report no rules at all.
	pushRules, err := s.countByUser("push_rules", mxid)
	if err != nil {
		return counts, err
	}
	counts.PushRules = pushRules
	if err := ask("access_tokens", "user_id = ?", &counts.AccessTokens); err != nil {
		return counts, err
	}
	// Synapse has keyed its saved filters by localpart and, later, by full user id - the
	// table carries both columns for exactly that reason - so a count that asks one column
	// for one spelling reports no filters at all to somebody who has eight.
	if counts.Filters, err = s.filterCount(account); err != nil {
		return counts, err
	}
	if err := ask("local_current_membership", "user_id = ?", &counts.Rooms); err != nil {
		return counts, err
	}
	// The state count is not a per-user table: it is the current state of the rooms this account is
	// in, which is what the `rooms` section copies. Asked here, so the report says what the section
	// will write rather than leaving an operator to read the row count of a whole server.
	if ok, tableErr := s.TableExists("local_current_membership"); tableErr != nil {
		return counts, tableErr
	} else if ok {
		if err := s.db.QueryRow(`select count(*) from current_state_events c
			join event_json e on e.event_id = c.event_id
			where c.room_id in (select room_id from local_current_membership where user_id = ?)`, mxid).
			Scan(&counts.RoomStateEvents); err != nil {
			return counts, fmt.Errorf("counting the state of the rooms of %s: %w", mxid, explainOpen(err))
		}
	}
	if err := ask("receipts_linearized", "user_id = ?", &counts.Receipts); err != nil {
		return counts, err
	}
	pushers, err := s.countByUser("pushers", mxid)
	if err != nil {
		return counts, err
	}
	counts.Pushers = pushers
	return counts, nil
}

// filterCount counts an account's saved filters under whichever user column the source
// uses, matching the localpart as well as the full id because Synapse has stored both.
func (s *Source) filterCount(account Account) (int64, error) {
	columns, err := s.Columns("user_filters")
	if err != nil || len(columns) == 0 {
		return 0, err
	}
	var predicate []string
	var args []any
	if hasString(columns, "user_id") {
		predicate = append(predicate, `"user_id" = ?`, `"user_id" = ?`)
		args = append(args, account.Localpart, account.MXID)
	}
	if hasString(columns, "full_user_id") {
		predicate = append(predicate, `"full_user_id" = ?`)
		args = append(args, account.MXID)
	}
	if len(predicate) == 0 {
		return 0, nil
	}
	return s.CountWhere("user_filters", strings.Join(predicate, " or "), args...)
}

// secretTypesHeld names which of the identity-carrying account-data types an account has.
func (s *Source) secretTypesHeld(mxid string) ([]string, error) {
	ok, err := s.TableExists("account_data")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := s.db.Query(`select account_data_type, count(*) from account_data
	                          where user_id = ?
	                            and (account_data_type like 'm.secret_storage.key.%'
	                              or account_data_type in ('m.secret_storage.default_key',
	                                                        'm.cross_signing.master',
	                                                        'm.cross_signing.self_signing',
	                                                        'm.cross_signing.user_signing',
	                                                        'm.megolm_backup.v1'))
	                          group by account_data_type order by account_data_type`, mxid)
	if err != nil {
		return nil, fmt.Errorf("asking %s about the secrets of %s: %w", s.path, mxid, explainOpen(err))
	}
	defer func() { _ = rows.Close() }()
	var held []string
	for rows.Next() {
		var name string
		var count int
		if err := rows.Scan(&name, &count); err != nil {
			return nil, err
		}
		held = append(held, name)
	}
	return held, rows.Err()
}

// concerns is what an operator should know about this account before importing it. These
// are not errors; they are the reasons a later section may need a decision.
func concerns(account Account, counts AccountCounts) []string {
	var notes []string
	if account.Deactivated {
		notes = append(notes, "deactivated in the source: its password, devices and keys come too unless it is skipped")
	}
	if account.Guest {
		notes = append(notes, "a guest account: Lattice has the flag, but a guest of another server is rarely worth a migration")
	}
	if account.UserType != "" {
		notes = append(notes, "user_type "+account.UserType+": Lattice has no column for it, so the account arrives as an ordinary one")
	}
	if account.AppserviceID != "" {
		notes = append(notes, "owned by the application service "+account.AppserviceID+": its password is not the thing its owner uses to sign in")
	}
	switch {
	case strings.HasPrefix(account.PasswordKind, "argon2"),
		strings.HasPrefix(account.PasswordKind, "pbkdf2"),
		strings.HasPrefix(account.PasswordKind, "unrecognised"):
		notes = append(notes, "password hash is "+account.PasswordKind+": Lattice verifies bcrypt only, so this account needs a password reset")
	case account.PasswordKind == "none stored":
		notes = append(notes, "no password stored: the account signs in another way, and only another way")
	}
	if counts.Threepids > 0 {
		notes = append(notes, fmt.Sprintf("%d contact address(es) will be dropped: Lattice stores none", counts.Threepids))
	}
	if counts.Devices > 0 && counts.DeviceKeys == 0 {
		notes = append(notes, "devices without device keys: sessions that never enabled end-to-end encryption, imported as devices only")
	}
	return notes
}

// deviceListPosition is the highest device-list position this source published, from
// either the history table or the generator that feeds it - whichever says more.
func (s *Source) deviceListPosition() (int64, bool, error) {
	var highest int64
	known := false
	fromTable, tableFound, err := s.MaxInt64("device_lists_stream", "stream_id")
	if err != nil {
		return 0, false, err
	}
	if tableFound {
		highest, known = fromTable, true
	}
	fromGenerator, generatorFound, err := s.GeneratorPosition("device_lists_stream")
	if err != nil {
		return 0, false, err
	}
	if generatorFound && (!known || fromGenerator > highest) {
		highest, known = fromGenerator, true
	}
	return highest, known, nil
}

// drops collects what will not be carried over, so the report ends with the list rather
// than with the operator finding out later. The counts come from the inventory it was
// handed, which is why it runs last.
func (s *Source) drops(inventory *Inventory) []Drop {
	var drops []Drop

	var threepids int64
	for _, account := range inventory.Accounts {
		threepids += account.Counts.Threepids
	}
	if threepids > 0 {
		drops = append(drops, Drop{
			What:   "contact addresses (user_threepids)",
			Reason: "Lattice keeps no third-party identifiers, so counts are reported and the addresses themselves never leave the source",
			Rows:   threepids,
		})
	}
	if state, found := tableState(inventory.Tables, "devices"); found && state.Rows > 0 {
		drops = append(drops, Drop{
			What:   "device user agents and hidden flags (devices)",
			Reason: "Lattice's device record has no column for either",
		})
	}
	if _, found := tableState(inventory.Tables, "deleted_pushers"); found {
		drops = append(drops, Drop{What: "deleted_pushers", Reason: "a tombstone, not a wish"})
	}
	for _, derived := range []string{"ignored_users", "user_directory", "profile_updates", "push_rules_stream"} {
		if state, found := tableState(inventory.Tables, derived); found && state.Rows > 0 {
			drops = append(drops, Drop{
				What:   state.Name,
				Reason: "derived from rows that are imported; carrying it would let it disagree with its own source",
				Rows:   state.Rows,
			})
		}
	}
	if state, found := tableState(inventory.Tables, "user_ips"); found && state.Rows > 0 {
		drops = append(drops, Drop{
			What:   "user_ips",
			Reason: "Lattice keeps no login history",
			Rows:   state.Rows,
		})
	}
	if state, found := tableState(inventory.Tables, "dehydrated_devices"); found && state.Rows > 0 {
		drops = append(drops, Drop{
			What:   "dehydrated_devices",
			Reason: "an ephemeral device a client re-creates; MSC3202 material is not portable between servers",
			Rows:   state.Rows,
		})
	}
	// The things that are never in the mapping, named once so that nobody reads the
	// report as an accident of implementation.
	// The narrow thing, said narrowly. M10 carries room membership and each room's current state, so
	// claiming to leave "rooms and state" behind contradicts the counts column of the same report -
	// which is what the first live preparation run showed on 2026-12-06: `rooms 32, room_state_events
	// 244` for @operator next to a drop line that said rooms were not coming. M11 and M12 taught the
	// same lesson a second time: these two lines have to describe the run that prints them, because a
	// report that says media stays behind next to a `-media all` run is the report an operator cannot
	// use to decide anything.
	history := Drop{What: "message history (the timeline of events)",
		Reason: "a room's past is not an attribute of a user; what was written before the join comes from the peers that still hold it, asked for when somebody scrolls back"}
	if inventory.HistoryWindow != "" {
		history.What = "message history older than the window this run carries"
		history.Reason = "the window ends somewhere; what lies before it stays with the old server, and a late joiner's scroll back still ends at what this server holds"
	}
	media := Drop{What: "media (local_media_repository and its files)",
		Reason: "MXC ids belong to the server that issued them"}
	if mode := inventory.MediaMode; mode != "" && mode != string(MediaNone) {
		media.What = fmt.Sprintf("media outside the %s selection", mode)
		media.Reason = "content is picked by the selection, and an mxc URI outside it keeps naming the old server - which is why an empty selection is not a safe default for a takeover"
	}
	drops = append(drops, history, media,
		Drop{What: "private Olm and cross-signing keys", Reason: "they live in client storage and in SSSS ciphertext, not in any database"},
	)
	return drops
}

// tableState finds one table's row in the inventory.
func tableState(tables []TableState, name string) (TableState, bool) {
	for _, state := range tables {
		if state.Name == name {
			return state, true
		}
	}
	return TableState{}, false
}

// WriteJSON prints the inventory for a script.
func (i *Inventory) WriteJSON(out io.Writer) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(i)
}

// WriteText prints the inventory for a person. The shape is the one the plan asks of
// -dry-run: what the source is, what it holds, one line per account, and then the list of
// what stays behind.
func (i *Inventory) WriteText(out io.Writer) {
	say(out, "source   %s\n", i.Source.Path)
	if i.Source.SchemaVersion > 0 {
		upgraded := "not marked upgraded"
		if i.Source.SchemaUpgraded {
			upgraded = "upgraded"
		}
		say(out, "         Synapse schema version %d (%s)\n", i.Source.SchemaVersion, upgraded)
	} else {
		sayText(out, "         no schema_version table, so the Synapse version is unknown\n")
	}
	if len(i.Source.Domains) > 1 {
		say(out, "         accounts of %s\n", strings.Join(i.Source.Domains, ", "))
	} else if i.Source.Domain != "" {
		say(out, "         accounts of %s\n", i.Source.Domain)
	} else {
		sayText(out, "         accounts of more than one domain, or none\n")
	}
	if i.DryRun {
		sayText(out, "\n         DRY RUN: this run reports and writes nothing.\n")
	}

	say(out, "\nsections   %d accounts\n", len(i.Accounts))
	for _, section := range Sections {
		marker := " "
		if section.Ready {
			marker = "w"
		}
		say(out, "  %s %-9s %s\n", marker, section.Name, section.Summary)
	}
	sayText(out, "  (w marks a section this build writes; the rest are reported, not written)\n")

	if len(i.Accounts) > 0 {
		sayText(out, "\nper account        dev  keys  otk   fbk   xsgn  sigs  bkv   bksess  pdata  rdata  push  filt  tok  room state\n")
		for _, account := range i.Accounts {
			counts := account.Counts
			say(out, "  %-16s %s %s %s %s %s %s %s %s %s %s %s %s %s %s %s  %s\n",
				account.Localpart,
				column(counts.Devices, 4), column(counts.DeviceKeys, 5), column(counts.OneTimeKeys, 4),
				column(counts.FallbackKeys, 4), column(counts.CrossSigningKeys, 4), column(counts.CrossSigningSignedBy, 5),
				column(counts.BackupVersions, 4), column(counts.BackupSessions, 6),
				column(counts.AccountData, 5), column(counts.RoomAccountData, 6),
				column(counts.Pushers, 4), column(counts.Filters, 4), column(counts.AccessTokens, 4),
				column(counts.Rooms, 4), column(counts.RoomStateEvents, 5),
				account.PasswordKind)
		}
		for _, account := range i.Accounts {
			if len(account.Secrets) > 0 {
				say(out, "  %-16s secrets: %s\n", account.Localpart, strings.Join(account.Secrets, ", "))
			}
			for _, note := range account.Concerns {
				say(out, "  %-16s note: %s\n", account.Localpart, note)
			}
		}
	}

	sayText(out, "\ntarget     ")
	if i.Target.Exists {
		say(out, "%s serving %s\n", i.Target.Path, i.Target.Name)
	} else {
		say(out, "%s does not exist yet - a homeserver to be, serving %s\n", i.Target.Path, i.Target.Name)
	}

	sayText(out, "\nstream positions the source published (an importer has to start above these):\n")
	if i.Streams.DeviceListStreamKnown {
		say(out, "  device-list position  %d\n", i.Streams.DeviceListStream)
	} else {
		sayText(out, "  device-list position  none published\n")
	}
	if i.Streams.AccountDataKnown {
		say(out, "  account-data position %d\n", i.Streams.AccountData)
	} else {
		sayText(out, "  account-data position none published\n")
	}

	sayText(out, "\ntables\n")
	for _, state := range i.Tables {
		if !state.Found {
			say(out, "  %-31s absent%s\n", state.Name, suffixed(state.Note))
			continue
		}
		say(out, "  %-31s %-9s %d\n", state.Name, state.Role, state.Rows)
	}

	if len(i.Drops) > 0 {
		sayText(out, "\nwhat stays behind\n")
		for _, drop := range i.Drops {
			say(out, "  %-52s %s%s\n", drop.What, drop.Reason, suffixed(countNote(drop.Rows)))
		}
	}

	if missing := missingRequired(i.Tables); len(missing) > 0 {
		say(out, "\nthis source cannot be imported from: %s\n", strings.Join(missing, ", "))
	}
}

// missingRequired lists the tables a later step needs that the source does not have.
func missingRequired(tables []TableState) []string {
	var missing []string
	for _, expected := range expectedTables {
		if expected.Needs && !tableFound(tables, expected.Name) {
			missing = append(missing, expected.Name)
		}
	}
	return missing
}

// tableFound reports whether a table in the inventory list exists in the source.
func tableFound(tables []TableState, name string) bool {
	state, found := tableState(tables, name)
	return found && state.Found
}

// say writes a line of the report. The error is dropped on purpose: a report whose output
// stream fails - a pipe closed by `| head`, a terminal that went away - changes nothing
// about what was read from the source, and internal/cli/cli.go spells out the same rule
// for the same reason. The run's outcome is reported by its exit status, not by this.
func say(out io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(out, format, args...)
}

// sayText writes report text without formatting it.
func sayText(out io.Writer, text string) {
	_, _ = fmt.Fprint(out, text)
}

// column right-justifies a count in a column of the given width.
func column(value int64, width int) string {
	text := fmt.Sprintf("%d", value)
	for len(text) < width {
		text = " " + text
	}
	if len(text) > width {
		text = strings.Repeat("~", width)
	}
	return text
}

// suffixed prints a parenthetical note only when there is one.
func suffixed(note string) string {
	if note == "" {
		return ""
	}
	return " (" + note + ")"
}

// countNote is the drop report's row count, empty when it concerns no rows.
func countNote(rows int64) string {
	if rows <= 0 {
		return ""
	}
	return fmt.Sprintf("%d row(s)", rows)
}
