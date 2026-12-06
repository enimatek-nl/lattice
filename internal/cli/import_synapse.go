package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/mediastore"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/synapseimport"
)

// import-synapse: bring the accounts of a Synapse homeserver over to this one.
//
// The command exists because the alternative is asking people to start again: a new
// device identity, so every device that ever verified theirs has to do it again; no key
// backup; notifications that stop until the app is reconfigured; and the loss of the
// account data that holds who they ignore, who is a direct message, their secret-storage
// keys and the encrypted copy of their master key. None of that is visible until it is
// gone, which is why this is an operator command with a report rather than a background
// migration.
//
// What it reads is a copy of a Synapse database, opened read-only: whoever runs this is
// allowed to be wrong about the file they pointed at without costing them the original.
// The plan, the mapping of Synapse tables to Lattice's models, and the two ways this goes
// quietly wrong, are in docs/IMPORT-PLAN.md.
//
// This build reads and reports. It writes nothing, and says so in its own output rather
// than letting a run imply more: the first step of the plan is a command that can be
// trusted to have changed nothing, because everything after it is judged against that.
func runImportSynapse(inv Invocation) error {
	s := &settings{}
	fs := newFlagSet(inv, ImportSynapse, s)
	sourcePath := fs.String("source", "", "a copy of the Synapse SQLite database (homeserver.db); opened read-only")
	all := fs.Bool("all", false, "every local account of the source")
	dryRun := fs.Bool("dry-run", false, "report only, write nothing")
	asJSON := fs.Bool("json", false, "print the report as JSON, for a script that migrates accounts in a loop")
	only := fs.String("only", "", "comma list of sections to consider: "+strings.Join(synapseimport.SectionNames(), ","))
	skip := fs.String("skip", "", "comma list of sections to leave alone")
	password := fs.String("password", "verbatim",
		"what to do with the password: verbatim (it keeps working), reset:<password>, or lock")
	pepper := fs.String("pepper", "",
		"the source's password_config.pepper, if it has one; this server needs it at sign-in until every imported account has logged in once")
	force := fs.Bool("force", false, "update an account this server already holds, instead of leaving it alone")
	sessions := fs.Bool("sessions", false,
		"import access tokens too: every one of them becomes a live session on this server for whoever "+
			"holds the string, with no password, which is what keeps an open client signed in")
	verify := fs.Bool("verify", false,
		"compare this server with the source, account by account, and exit non-zero on any difference; writes nothing")
	mediaMode := fs.String("media", "none",
		"carry content out of the old server: avatars (what the imported state points at), recent (the "+
			"-media-since window plus every avatar), all, or none")
	mediaStore := fs.String("media-store", "",
		"the old server's media_store directory (the one with local_content in it); needed by any -media but none")
	mediaSince := fs.String("media-since", "90d", "how far back -media recent reaches, e.g. 30d, 12h, 90m")
	mediaMax := fs.String("media-max", "0",
		"the most bytes a run carries, e.g. 500MB or 2GB; 0 means no cap, and what does not fit is named in the report")
	mediaPath := fs.String("media-path", "",
		"where THIS server keeps content bytes; empty means a media directory beside -db, which is where the "+
			"server itself looks. Pass the same value the server runs with, or imported media lands somewhere "+
			"no request ever reads")
	historySince := fs.String("history-since", "",
		"carry the conversation of the imported rooms this far back, e.g. 90d; empty leaves every timeline where it is")
	yes := fs.Bool("yes", false, "do not ask for confirmation before writing")
	var accounts stringList
	fs.Var(&accounts, "user", "an account to look at, MXID or localpart; repeatable")
	if err := parse(fs, inv); err != nil {
		return err
	}
	if *sourcePath == "" {
		return errors.New("name the Synapse database to read from with -source, e.g. `lattice import-synapse -source ./homeserver-copy.db -all -dry-run`")
	}
	sections, err := selectedSections(*only, *skip, *sessions)
	if err != nil {
		return err
	}
	// The two server-wide sections are named by their own flag, the way -sessions names its own:
	// they add to the choice rather than replacing it, and a -skip naming the same section is a
	// contradiction said out loud rather than a precedence to guess at.
	media, err := mediaSelection(*mediaMode, *mediaStore, *mediaSince, *mediaMax)
	if err != nil {
		return err
	}
	if media.Active() {
		sections, err = addSection(sections, *skip, "media")
		if err != nil {
			return err
		}
	}
	historyWindow, err := parseWindow(*historySince)
	if err != nil {
		return err
	}
	if historyWindow > 0 {
		sections, err = addSection(sections, *skip, "history")
		if err != nil {
			return err
		}
	}
	if len(accounts) == 0 && !*all {
		return errors.New("say which accounts: -user @alice:example.org (repeatable) or -all")
	}
	mode, resetPassword, err := synapseimport.ParsePasswordMode(*password)
	if err != nil {
		return err
	}
	// The token warning belongs next to the writing, not in a flag's usage text: an operator who
	// typed -sessions knows what it is, and an operator who did not will not have this in their run.
	// The warning is prose for a person reading a terminal. With -json the answer goes to a
	// script, and the same fact is in the report: every account line carries the note about the
	// tokens it made live. Mixing a sentence into a JSON document would make both harder to use.
	if containsString(sections, "sessions") && !*dryRun && !*asJSON {
		warning := "-sessions is on: the access tokens of these accounts become live sessions on this " +
			"server, usable by whoever holds the string and without a password. That is what keeps a " +
			"person's open client signed in - and it is why the copy of the source database is a set " +
			"of secrets to delete when the migration ends."
		if *all {
			warning += " With -all that is every account of the source at once."
		}
		_, _ = fmt.Fprintln(inv.out, "warning: "+warning)
	}

	// -dry-run is honoured by the report itself, which says DRY RUN at the top and marks
	// the run in -json. A note printed here would be the first line of a JSON document,
	// which is how a report-only flag once turned a script's input into a parse error.

	source, err := synapseimport.OpenSQLite(*sourcePath)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()

	found, err := source.LocalAccounts()
	if err != nil {
		return err
	}
	picked, err := chooseAccounts(found, accounts, *all)
	if err != nil {
		return err
	}

	inventory, err := source.Inventory(picked)
	if err != nil {
		return err
	}
	inventory.BuildWrites = true
	inventory.DryRun = *dryRun
	// The two server-wide selections belong in the report because the report is where the run says
	// what stays behind, and a `-media all` run must not print that media stays behind.
	inventory.MediaMode = string(media.Mode)
	if historyWindow > 0 {
		inventory.HistoryWindow = strings.TrimSpace(*historySince)
	}
	inventory.Target.Path = s.dbPath
	inventory.Target.Name = s.serverName
	inventory.Target.Exists = fileExists(s.dbPath)

	// A report about a database that is not there yet says so and does not create it: an
	// operator who is still deciding must not find the decision made by a side effect. A run
	// that writes opens it for real, which is also the setup path - this command can fill the
	// database a homeserver is about to start on for the first time.
	if *verify && !inventory.Target.Exists {
		return fmt.Errorf("verifying needs a server that has been imported into: %s is not there", s.dbPath)
	}

	var db *persist.Database
	if inventory.Target.Exists || !*dryRun {
		// A setup run points -db at a directory that is not there yet, because the container
		// or the systemd unit that owns it has not started. Making it here is what lets the
		// command be the thing that initialises a homeserver rather than needing one; it is
		// done only on the path that writes.
		if err := os.MkdirAll(filepath.Dir(s.dbPath), 0o750); err != nil {
			return fmt.Errorf("creating the directory for %s: %w", s.dbPath, err)
		}
		opened, _, err := open(*s)
		if err != nil {
			return err
		}
		defer func() { _ = opened.Close() }()
		db = opened
		inventory.Target.Exists = true
		markExisting(db, inventory)
	}

	if *asJSON && !*verify {
		if err := inventory.WriteJSON(inv.out); err != nil {
			return err
		}
	} else if !*verify || !*asJSON {
		// A script that asked for -verify wants one document: the comparison. The inventory is
		// still printed for a person, whose eye needs the source picture above the verdict.
		inventory.WriteText(inv.out)
		// The domain verdict is the first thing an operator needs from a report and the last
		// thing they will think to ask, so it is said out loud rather than left to the plan.
		sayTakeover(inv, s.serverName, inventory.Source.Domains)
		saySections(inv, sections, *dryRun)
		if *dryRun {
			sayExisting(inv, inventory)
		}
	}
	if *dryRun {
		// A content run is the one part of an import whose size an operator cannot read off a row
		// count, so a dry run answers the question they will otherwise ask afterwards: how many
		// files and how many bytes would this carry, and what stayed behind.
		if media.Active() {
			if plan, err := source.MediaPlan(media, s.serverName); err == nil {
				sayLine(inv.out, "")
				sayLine(inv.out, mediaPlanLine(plan))
				for _, reason := range plan.SortedRefusals() {
					say(inv.out, "      %5d  %s\n", plan.Refused[reason], reason)
				}
				for _, note := range plan.Notes {
					sayLine(inv.out, "note: "+note)
				}
			} else {
				sayLine(inv.out, "note: the content store could not be read yet: "+err.Error())
			}
		}
		// The window is sized from the source for the same reason: a dry run has written no
		// membership rows, so the rooms have to come from the database that still holds them.
		if historyWindow > 0 {
			mxids := make([]string, 0, len(inventory.Accounts))
			for _, account := range inventory.Accounts {
				mxids = append(mxids, fmt.Sprintf("@%s:%s", account.Localpart, inventory.Target.Name))
			}
			rooms, count, size, err := source.HistoryScopePreview(mxids, historyWindow)
			if err != nil {
				sayLine(inv.out, "note: the timeline window could not be sized yet: "+err.Error())
			} else {
				say(inv.out, "timeline: %d event(s) in %d room(s) (%s of event JSON) would travel\n",
					count, rooms, humanBytes(size))
			}
		}
		return nil
	}
	if *verify {
		// Comparing is not writing, so it does not go through the takeover refusal or the
		// confirmation: an operator who is checking a migration they did halfway must be able to
		// ask the question, and the answer must be the exit code.
		return runVerify(inv, db, source, s.serverName, picked, sections, *asJSON)
	}

	// Writing is a takeover or nothing. An account's identity is its MXID, so copying a
	// Synapse's accounts under a different server name would produce accounts that look like
	// the source's and cannot be the source's - the signed material would name identities the
	// clients no longer hold. The explanation is above; the refusal is here.
	// One of the source's domains is enough: a Synapse can serve several, and taking one of
	// them over is the normal case. The accounts of the domains this run is not about are
	// skipped one by one, and said, rather than being written under a name that is not theirs.
	takeover := hasString(source.Domains(), s.serverName)
	if !takeover {
		return fmt.Errorf("refusing to write: this server serves %s and the source serves %s. "+
			"Take one of those domains over by running this server with -server-name <that domain> (and stopping the Synapse that serves it)",
			s.serverName, describeDomains(source.Domains()))
	}
	if !*yes && isTerminal(inv.stdin) {
		say(inv.out, "\nThis writes into %s and makes this server the homeserver of %s.\nType the domain to confirm: ",
			s.dbPath, s.serverName)
		typed, err := readLine(inv)
		if err != nil {
			return err
		}
		if typed != s.serverName {
			return errors.New("that is not the domain, so nothing was written")
		}
	}

	rows := make([]synapseimport.AccountRow, 0, len(inventory.Accounts))
	for _, account := range inventory.Accounts {
		row, err := source.AccountRow(account.MXID)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	target := &synapseimport.Target{
		DB:                      db,
		Source:                  source,
		ServerName:              s.serverName,
		Sections:                sections,
		Password:                mode,
		ResetPassword:           resetPassword,
		Force:                   *force,
		ServerNameMatchesSource: takeover,
		Media:                   media,
		MediaDir:                resolveImportMediaDir(*mediaPath, s.dbPath),
		HistorySince:            historyWindow,
	}
	results, err := target.Apply(rows)
	if err != nil {
		return err
	}
	sayResults(inv, results)
	// The two sections that belong to the server rather than to a person run after the accounts:
	// the content is chosen by what the imported state points at, and the timeline window by the
	// rooms those accounts were carried into.
	mxids := make([]string, 0, len(rows))
	for _, row := range rows {
		mxids = append(mxids, row.MXID)
	}
	serverNotes, err := target.ApplyServerSections(mxids)
	if err != nil {
		return err
	}
	if len(serverNotes) > 0 {
		sayLine(inv.out, "")
		for _, note := range serverNotes {
			sayLine(inv.out, note)
		}
	}
	// The number an import had to start above is the one thing about a takeover that a peer
	// notices and an operator cannot see, so it is said while it still means something.
	if note := target.PositionNote(); note != "" {
		sayLine(inv.out, "")
		sayLine(inv.out, "note: "+note)
	}
	if anyKeys(results) {
		// What this build does not do, said by the run that did the rest: keys that are stored
		// are not yet announced, and an operator who expects peers to notice on their own will
		// watch them send encrypted messages to nothing.
		sayLine(inv.out, "")
		sayLine(inv.out, "note: this build stores the keys but does not send the m.device_list_update EDUs, so peers")
		sayLine(inv.out, "      and other devices learn of them when one of these devices next uploads a key.")
		sayLine(inv.out, "      docs/IMPORT-PLAN.md numbers that step.")
	}
	if mode == synapseimport.PasswordVerbatim && strings.TrimSpace(*pepper) == "" && anyVerbatimHash(results) {
		sayLine(inv.out, "note: the imported password hashes are checked in Synapse's form. If that Synapse configured a")
		sayLine(inv.out, "      password_config.pepper, start this server with -synapse-pepper (or LATTICE_SYNAPSE_PEPPER)")
		sayLine(inv.out, "      until every imported account has signed in once - after that the hashes live here.")
	}
	return nil
}

// sayExisting names the accounts this server already holds, since -dry-run is precisely the
// run an operator uses to find out what a write would touch.
func sayExisting(inv Invocation, inventory *synapseimport.Inventory) {
	for _, account := range inventory.Accounts {
		if account.Existing {
			say(inv.out, "note: @%s:%s already exists on this server; importing over it needs -force, and a decision about whose values win\n",
				account.Localpart, inventory.Target.Name)
		}
	}
}

// sayResults prints what each account gained and what it did not, which is the part an
// operator reads after a write and the part that must not be an empty silence.
func sayResults(inv Invocation, results []synapseimport.AccountResult) {
	sayLine(inv.out, "")
	for _, result := range results {
		if len(result.Written) == 0 {
			say(inv.out, "%-24s left alone\n", result.MXID)
		} else {
			say(inv.out, "%-24s %s: %s\n", result.MXID, verb(result.Created), strings.Join(result.Written, ", "))
		}
		for _, skipped := range result.Skipped {
			say(inv.out, "%-24s   not written: %s\n", "", skipped)
		}
	}
}

// verb distinguishes the accounts that are new here from the ones -force touched.
func verb(created bool) string {
	if created {
		return "created"
	}
	return "updated"
}

// anyVerbatimHash reports whether a run stored a hash that still needs the source's form to
// verify, which is the only case where the pepper matters.
func anyVerbatimHash(results []synapseimport.AccountResult) bool {
	for _, result := range results {
		for _, written := range result.Written {
			if strings.HasPrefix(written, "password (verbatim") {
				return true
			}
		}
	}
	return false
}

// usageImportSynapse explains the command the way `lattice import-synapse -h` should.
func usageImportSynapse(out io.Writer) {
	say(out, "Usage: lattice import-synapse -source <synapse.db> [-user <mxid>]... [-all] [flags]\n\n")
	say(out, "Reads the accounts of a Synapse homeserver out of its own SQLite database, so that the\n")
	say(out, "people on it do not have to start over here: the password they already type, their device\n")
	say(out, "ids and key material, their key backup, and the account data that holds their secrets and\n")
	say(out, "their ignore list.\n\n")
	say(out, "Writing is a takeover: this server must be running as the source's domain, because an\n")
	say(out, "account's identity is its user ID. docs/IMPORT-PLAN.md says which sections exist yet.\n\n")
	say(out, "Flags:\n")
	say(out, "  -source <path>      a copy of Synapse's homeserver.db, opened read-only. A PostgreSQL\n")
	say(out, "                      DSN is not supported: this reads SQLite, the way Synapse stores it\n")
	say(out, "                      when there is no PostgreSQL behind it.\n")
	say(out, "  -user <mxid>        an account to look at, @name:domain or a bare localpart. Repeatable.\n")
	say(out, "  -all                every local account of the source.\n")
	say(out, "  -dry-run            report only, write nothing. Always the first run.\n")
	say(out, "  -password MODE      verbatim (default: the stored hash keeps working), reset:<password>,\n")
	say(out, "                      or lock (everything but a usable password).\n")
	say(out, "  -pepper VALUE       the source's password_config.pepper. This server needs it, as\n")
	say(out, "                      -synapse-pepper or LATTICE_SYNAPSE_PEPPER, until every imported\n")
	say(out, "                      account has signed in once - each one rewrites its own hash.\n")
	say(out, "  -force              update an account this server already holds.\n")
	say(out, "  -yes                write without asking; in a terminal the domain has to be typed.\n")
	say(out, "  -sessions           carry the source's access tokens too, so a client that is open stays signed in.\n")
	say(out, "                      Off by default: every token becomes a live session here for whoever holds\n")
	say(out, "                      the string, with no password.\n")
	say(out, "  -only / -skip       comma lists over %s.\n", strings.Join(synapseimport.SectionNames(), "|"))
	say(out, "  -verify             read both sides and report every difference, writing nothing; exits non-zero\n")
	say(out, "                      when something is missing or changed, so a script can gate on it.\n")
	say(out, "  -json               the report as JSON.\n")
	say(out, "  -db / -server-name  this homeserver's database and name, as the server takes them.\n")
	say(out, "\nThe source should be a consistent copy, not a cp of a live database: a write-ahead log can\n")
	say(out, "be split mid-checkpoint. python3 -c 'import sqlite3 as s; a=s.connect(\n")
	say(out, "  \"file:homeserver.db?mode=ro\",uri=True); b=s.connect(\"copy.db\"); a.backup(b)' does it\n")
	say(out, "without writing to the source and without stopping Synapse.\n")
}

// stringList collects a repeatable flag.
type stringList []string

// String implements flag.Value.
func (l *stringList) String() string { return strings.Join(*l, ",") }

// Set implements flag.Value, keeping each occurrence in the order it was typed.
func (l *stringList) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			*l = append(*l, trimmed)
		}
	}
	return nil
}

// selectedSections resolves -only and -skip against the sections this package knows.
// A name that is not one of them is refused rather than ignored: a migration that
// silently did not include the section the operator spelled wrong is the failure this
// command exists to avoid.
// selectedSections turns -only, -skip and -sessions into the list of sections a run writes.
//
// The default set is not "every section that exists" but "every ready section that is not opt-in":
// an access token is a credential, so it joins a run because somebody asked for it by name and not
// because the run did not exclude it.
func selectedSections(only, skip string, withSessions bool) ([]string, error) {
	all := synapseimport.DefaultSectionNames()
	keep := func(text string) ([]string, error) {
		if text == "" {
			return nil, nil
		}
		var names []string
		for _, part := range strings.Split(text, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			if _, known := synapseimport.LookupSection(name); !known {
				return nil, fmt.Errorf("%q is not a section; the sections are %s", name, strings.Join(all, ", "))
			}
			names = append(names, name)
		}
		return names, nil
	}
	wanted, err := keep(only)
	if err != nil {
		return nil, err
	}

	excluded, err := keep(skip)
	if err != nil {
		return nil, err
	}
	if len(wanted) > 0 {
		all = wanted
	}
	var selected []string
	for _, name := range all {
		if !containsString(excluded, name) {
			selected = append(selected, name)
		}
	}
	// -sessions adds the opt-in section to whatever else was chosen, rather than becoming the
	// whole choice: `-sessions` alone means "the usual set, and the tokens too", and
	// `-only identity,sessions` means exactly those two.
	if withSessions && !containsString(excluded, "sessions") && !containsString(selected, "sessions") {
		selected = append(selected, "sessions")
	}
	return selected, nil
}

// chooseAccounts filters the source's accounts by the names the operator gave. A bare
// localpart means the same account it means on this server, so it is matched against the
// source's own domain as well as verbatim; an unknown name is an error rather than a run
// that quietly did nothing.
func chooseAccounts(found []synapseimport.Account, wanted stringList, all bool) ([]synapseimport.Account, error) {
	if all {
		return found, nil
	}
	var picked []synapseimport.Account
	for _, name := range wanted {
		localpart := name
		if strings.HasPrefix(name, "@") {
			_, after, _ := strings.Cut(name, ":")
			if after != "" {
				localpart = strings.TrimPrefix(strings.TrimPrefix(name, "@"), "")
				localpart, _, _ = strings.Cut(localpart, ":")
			}
		}
		var matched []synapseimport.Account
		for _, account := range found {
			if account.MXID == name || account.Localpart == strings.ToLower(localpart) {
				matched = append(matched, account)
			}
		}
		if len(matched) == 0 {
			return nil, fmt.Errorf("%q is not an account of this source (%d local accounts; -all lists them)", name, len(found))
		}
		picked = append(picked, matched...)
	}
	return picked, nil
}

// fileExists reports whether a database file is there, without creating it.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// markExisting notes which of the accounts this server already holds. It is the difference
// between "import these six" and "these three are here, and their keys are not the
// source's", which is the question an operator asks the second time they run anything.
func markExisting(db *persist.Database, inventory *synapseimport.Inventory) {
	for index, account := range inventory.Accounts {
		if _, err := db.UserRepo.GetByLocalpart(account.Localpart); err == nil {
			inventory.Accounts[index].Existing = true
		}
	}
}

// sayTakeover states what the source's domain means for this server's name. It is the one
// decision an operator cannot recover from by rerunning a command: a takeover carries the
// signed material, a new identity cannot.
func sayTakeover(inv Invocation, serverName string, sourceDomains []string) {
	serves := describeDomains(sourceDomains)
	switch {
	case len(sourceDomains) == 0:
		sayLine(inv.out, "\ndomain   no account was found in the source, so there is nothing to take over.")
		sayLine(inv.out, "         Check the copy: it may not be the database you meant.")
	case hasString(sourceDomains, serverName) && len(sourceDomains) > 1:
		// The case a single-domain answer would have called unimportable: one Synapse, several
		// domains, and an operator moving them one at a time. The domains left behind are not a
		// loss - they keep their homeserver - but saying so is what stops the run looking like
		// it forgot accounts.
		sayLine(inv.out, "\ndomain   the source serves "+serves+". This server serves "+serverName+", so")
		sayLine(inv.out, "         the accounts of "+serverName+" are taken over and the accounts of the others")
		sayLine(inv.out, "         stay with the homeserver that serves them: an account's identity is its")
		sayLine(inv.out, "         user id, and writing one under another domain would rename it.")
	case sourceDomains[0] == serverName:
		sayLine(inv.out, "\ndomain   this server is "+serverName+", the source's own domain: a takeover, so the")
		sayLine(inv.out, "         accounts keep their MXIDs and the signed material - device keys,")
		sayLine(inv.out, "         cross-signing keys, key backup - can come along.")
	default:
		sayLine(inv.out, "\ndomain   the source serves "+serves+", this server serves "+serverName+".")
		sayLine(inv.out, "         Under a different name the signed material cannot be carried: device")
		sayLine(inv.out, "         keys and cross-signing keys sign the user id, and a key backup's")
		sayLine(inv.out, "         signatures were made by the old account's master key. To take the")
		// Naming the domain to type is the useful half of this sentence, so it is named when
		// there is only one thing it could be.
		suggested := "one of those"
		if len(sourceDomains) == 1 {
			suggested = sourceDomains[0]
		}
		sayLine(inv.out, "         domain over, run this server with -server-name "+suggested+" (and stop")
		sayLine(inv.out, "         the Synapse that serves it, because one domain is one homeserver).")
	}
}

// saySections says what the run did not do: in a dry run that is everything, and in a write
// it is the sections this build has not implemented. Both belong at the end of the output,
// where an operator looks for "is it finished" - which is why it must not claim a dry run
// after a run that wrote, or a write after a run that skipped half the sections.
func saySections(inv Invocation, sections []string, dryRun bool) {
	if len(sections) == 0 {
		return
	}
	if dryRun {
		sayLine(inv.out, "\nsections considered: "+strings.Join(sections, ", "))
		sayLine(inv.out, "a dry run writes nothing. Drop -dry-run to take the ready sections over.")
		return
	}
	if pending := synapseimport.PendingSections(sections); len(pending) > 0 {
		sayLine(inv.out, "\nnot written by this build yet: "+strings.Join(pending, ", ")+
			" (docs/IMPORT-PLAN.md numbers the steps that add them)")
	}
}

// containsString reports whether a list holds a value.
func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// describeDomains names the domains a source serves, for the sentence that refuses to write
// without one of them.
func describeDomains(domains []string) string {
	if len(domains) == 0 {
		return "no domain of its own (no accounts to be found)"
	}
	return strings.Join(domains, ", ")
}

// hasString is the ordinary membership test, spelled out because the standard library's
// slices.Contains would import another package for one line.
func hasString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// anyKeys reports whether a run wrote key material, which is when the sentence about peers
// belongs on the screen.
func anyKeys(results []synapseimport.AccountResult) bool {
	for _, result := range results {
		for _, written := range result.Written {
			if strings.HasPrefix(written, "keys (") {
				return true
			}
		}
	}
	return false
}

// runVerify is the migration's exit code: the same questions the import's tests ask, asked of the
// operator's two real databases. It writes nothing, and it fails loudly, because the point of the
// command is to be the thing a cutover script gates on (docs/IMPORT-PLAN.md#m8, docs/MIGRATE.md).
func runVerify(inv Invocation, db *persist.Database, source *synapseimport.Source, serverName string,
	accounts []synapseimport.Account, sections []string, asJSON bool) error {
	rows := make([]synapseimport.AccountRow, 0, len(accounts))
	for _, account := range accounts {
		row, err := source.AccountRow(account.MXID)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	target := &synapseimport.Target{
		DB: db, Source: source, ServerName: serverName, Sections: sections,
		// The domain question was already answered by choosing these accounts; verifying an
		// account of another domain would compare a name this server never wrote.
		ServerNameMatchesSource: true,
	}
	results, err := target.Verify(rows)
	if err != nil {
		return err
	}
	if asJSON {
		return writeVerifyJSON(inv.out, serverName, results)
	}
	sayVerifyText(inv.out, serverName, results)
	if synapseimport.Failed(results) {
		failed := 0
		for _, result := range results {
			if !result.OK {
				failed++
			}
		}
		return fmt.Errorf("%s differs from the source. Fix the differences above, or import the section again; "+
			"the run that writes reports what it left behind and why", describeAccounts(len(accounts), failed))
	}
	return nil
}

// sayVerifyText prints the comparison. A difference is put under the question it answers rather
// than in a list of its own, because "keys: 3 differences" is not actionable and "device GHTHMB
// has no key here" is.
func sayVerifyText(out io.Writer, serverName string, results []synapseimport.VerifyResult) {
	sayLine(out, "")
	say(out, "comparing this server (%s) with the source\n", serverName)
	if len(results) == 0 {
		sayLine(out, "nothing was compared: none of the chosen accounts belongs to this server's domain.")
		return
	}
	for _, result := range results {
		sayLine(out, "")
		say(out, "%s %s\n", mark(result.OK), result.MXID)
		for _, check := range result.Checks {
			say(out, "  %-8s %-58s source %d, here %d  %s\n",
				check.Section, truncate(check.Question, 58), check.Source, check.Target, mark(check.OK))
			for _, difference := range check.Differences {
				say(out, "             - %s\n", difference)
			}
			for _, note := range check.Notes {
				say(out, "       note: %s\n", note)
			}
		}
		if result.OK {
			continue
		}
		say(out, "  %s does not match the source.\n", result.MXID)
	}
}

// writeVerifyJSON is the machine-readable form of the same answer, so that a runbook step can be a
// script rather than a person reading a table.
func writeVerifyJSON(out io.Writer, serverName string, results []synapseimport.VerifyResult) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(struct {
		ServerName string                       `json:"server_name"`
		Accounts   []synapseimport.VerifyResult `json:"accounts"`
		OK         bool                         `json:"ok"`
	}{ServerName: serverName, Accounts: results, OK: !synapseimport.Failed(results)})
}

// mark is the yes/no a report reads as a word rather than a boolean.
func mark(ok bool) string {
	if ok {
		return "ok  "
	}
	return "DIFF"
}

// truncate keeps a report column straight without cutting a name in a way that hides it.
func truncate(text string, width int) string {
	if len(text) <= width {
		return text
	}
	return text[:width-1] + "…"
}

// describeAccounts words a failure count for an error message, in the shape a person reading a log
// line wants: one name when there is one account, a count when there are several.
func describeAccounts(total, failed int) string {
	switch {
	case failed == 0:
		return "nothing"
	case total == 1:
		return "this account"
	default:
		return fmt.Sprintf("%d of %d accounts", failed, total)
	}
}

// mediaSelection turns the four content flags into the answer the importer works from. The
// parsing is here rather than in the flag definitions because the error has to say which flag to
// fix and what it accepts, in one sentence, before anything is opened.
func mediaSelection(mode, store, since, max string) (synapseimport.MediaSelection, error) {
	parsed, err := synapseimport.ParseMediaMode(mode)
	if err != nil {
		return synapseimport.MediaSelection{}, err
	}
	selection := synapseimport.MediaSelection{Mode: parsed, Store: store}
	if !selection.Active() {
		return selection, nil
	}
	if selection.Since, err = parseWindow(since); err != nil {
		return selection, fmt.Errorf("-media-since: %w", err)
	}
	if parsed == synapseimport.MediaRecent && selection.Since <= 0 {
		return selection, errors.New("-media recent needs a window: -media-since 90d")
	}
	if selection.MaxBytes, err = parseByteSize(max); err != nil {
		return selection, fmt.Errorf("-media-max: %w", err)
	}
	return selection, nil
}

// parseWindow reads a span of time in the spelling an operator reaches for when they mean
// months: 90d and 2w, next to everything time.ParseDuration already accepts.
func parseWindow(text string) (time.Duration, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, nil
	}
	if value, err := time.ParseDuration(trimmed); err == nil {
		return value, nil
	}
	lower := strings.ToLower(trimmed)
	multiplier := time.Duration(0)
	switch {
	case strings.HasSuffix(lower, "w"):
		multiplier = 7 * 24 * time.Hour
	case strings.HasSuffix(lower, "d"):
		multiplier = 24 * time.Hour
	default:
		return 0, fmt.Errorf("%q is not a length of time (try 30m, 12h, 90d, 2w)", text)
	}
	number, err := strconv.ParseFloat(strings.TrimSpace(lower[:len(lower)-1]), 64)
	if err != nil || number < 0 {
		return 0, fmt.Errorf("%q is not a length of time (try 30m, 12h, 90d, 2w)", text)
	}
	return time.Duration(number * float64(multiplier)), nil
}

// parseByteSize reads a cap in the spelling a disk offers: 500MB, 2GB, 1.5G, or a plain number of
// bytes. An unparsable cap is refused rather than read as no cap, because the difference between
// the two is measured in gigabytes.
func parseByteSize(text string) (int64, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, nil
	}
	lower := strings.ToLower(trimmed)
	multiplier := float64(1)
	for _, suffix := range []struct {
		name  string
		value float64
	}{
		{"kb", 1 << 10}, {"k", 1 << 10},
		{"mb", 1 << 20}, {"m", 1 << 20},
		{"gb", 1 << 30}, {"g", 1 << 30},
		{"tb", 1 << 40}, {"t", 1 << 40},
		{"b", 1},
	} {
		if strings.HasSuffix(lower, suffix.name) {
			multiplier = suffix.value
			lower = strings.TrimSpace(strings.TrimSuffix(lower, suffix.name))
			break
		}
	}
	number, err := strconv.ParseFloat(lower, 64)
	if err != nil || number < 0 {
		return 0, fmt.Errorf("%q is not a size (try 0, 500MB, 2GB)", text)
	}
	return int64(number * multiplier), nil
}

// addSection adds an opt-in section that its own flag named. A -skip that names the same section
// is refused: two flags saying opposite things is a question for the operator, not a precedence
// this tool should invent.
func addSection(sections []string, skip, name string) ([]string, error) {
	for part := range strings.SplitSeq(skip, ",") {
		if strings.TrimSpace(part) == name {
			return nil, fmt.Errorf("-skip %s contradicts the flag that asks for it; drop one of the two", name)
		}
	}
	if containsString(sections, name) {
		return sections, nil
	}
	return append(sections, name), nil
}

// mediaPlanLine words what a content selection would carry, for the dry run that answers the
// question before the bytes move.
func mediaPlanLine(plan *synapseimport.MediaPlan) string {
	line := fmt.Sprintf("content: %d of %d file(s) in the store would travel (%s)",
		len(plan.Objects), plan.Considered, humanBytes(plan.Bytes))
	if plan.MaxBytes > 0 {
		line += fmt.Sprintf(", under a cap of %s", humanBytes(plan.MaxBytes))
	}
	return line
}

// humanBytes renders a byte count the way a report reads rather than the way a program does.
func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// resolveImportMediaDir answers where this run writes content bytes. The default is the server's own
// default - a media directory beside the database - because the two only have to agree once, and the
// way they usually disagree is an operator passing -media-path to one command and not the other.
func resolveImportMediaDir(flagValue, database string) string {
	if trimmed := strings.TrimSpace(flagValue); trimmed != "" {
		return trimmed
	}
	return mediastore.DefaultDir(database)
}
