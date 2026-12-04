package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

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
	dryRun := fs.Bool("dry-run", false, "report only, write nothing (this build does nothing else, so this is always true)")
	asJSON := fs.Bool("json", false, "print the report as JSON, for a script that migrates accounts in a loop")
	only := fs.String("only", "", "comma list of sections to consider: "+strings.Join(synapseimport.SectionNames(), ","))
	skip := fs.String("skip", "", "comma list of sections to leave alone")
	var accounts stringList
	fs.Var(&accounts, "user", "an account to look at, MXID or localpart; repeatable")
	if err := parse(fs, inv); err != nil {
		return err
	}
	if *sourcePath == "" {
		return errors.New("name the Synapse database to read from with -source, e.g. `lattice import-synapse -source ./homeserver-copy.db -all -dry-run`")
	}
	sections, err := selectedSections(*only, *skip)
	if err != nil {
		return err
	}
	if len(accounts) == 0 && !*all {
		return errors.New("say which accounts: -user @alice:example.org (repeatable) or -all")
	}
	if *dryRun {
		// Accepted rather than ignored: an operator's runbook quotes it, and honouring it
		// is what the command already does.
		say(inv.out, "note: -dry-run asked for; this build writes nothing either way\n")
	}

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
	inventory.BuildWrites = false
	inventory.Target.Path = s.dbPath
	inventory.Target.Name = s.serverName
	inventory.Target.Exists = fileExists(s.dbPath)
	// A report-only build does not create the database it is reporting about. Opening a
	// missing file would do exactly that, since the service builds the schema it is handed
	// - and "lattice import-synapse -dry-run" must be safe to type before the operator has
	// decided anything.
	if inventory.Target.Exists {
		if err := markExisting(*s, inventory); err != nil {
			return err
		}
	}

	if *asJSON {
		return inventory.WriteJSON(inv.out)
	}
	inventory.WriteText(inv.out)
	// The domain verdict is the first thing an operator needs from a report and the last
	// thing they will think to ask, so it is said out loud rather than left to the plan.
	sayTakeover(inv, s.serverName, inventory.Source.Domain)
	for _, account := range inventory.Accounts {
		if account.Existing {
			say(inv.out, "note: @%s:%s already exists on this server; importing over it needs a decision about whose keys win\n",
				account.Localpart, inventory.Target.Name)
		}
	}
	saySections(inv, sections)
	return nil
}

// usageImportSynapse explains the command the way `lattice import-synapse -h` should.
func usageImportSynapse(out io.Writer) {
	say(out, "Usage: lattice import-synapse -source <synapse.db> [-user <mxid>]... [-all] [flags]\n\n")
	say(out, "Reads the accounts of a Synapse homeserver out of its own SQLite database, so that the\n")
	say(out, "people on it do not have to start over here: the password they already type, their device\n")
	say(out, "ids and key material, their key backup, and the account data that holds their secrets and\n")
	say(out, "their ignore list.\n\n")
	say(out, "This build reports and writes nothing. docs/IMPORT-PLAN.md says what comes when.\n\n")
	say(out, "Flags:\n")
	say(out, "  -source <path>      a copy of Synapse's homeserver.db, opened read-only. A PostgreSQL\n")
	say(out, "                      DSN is not supported: this reads SQLite, the way Synapse stores it\n")
	say(out, "                      when there is no PostgreSQL behind it.\n")
	say(out, "  -user <mxid>        an account to look at, @name:domain or a bare localpart. Repeatable.\n")
	say(out, "  -all                every local account of the source.\n")
	say(out, "  -dry-run            report only. This build does nothing else.\n")
	say(out, "  -only / -skip       comma lists over %s.\n", strings.Join(synapseimport.SectionNames(), "|"))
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
func selectedSections(only, skip string) ([]string, error) {
	all := synapseimport.SectionNames()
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
func markExisting(s settings, inventory *synapseimport.Inventory) error {
	db, _, err := open(s)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	for index, account := range inventory.Accounts {
		if _, err := db.UserRepo.GetByLocalpart(account.Localpart); err == nil {
			inventory.Accounts[index].Existing = true
		}
	}
	return nil
}

// sayTakeover states what the source's domain means for this server's name. It is the one
// decision an operator cannot recover from by rerunning a command: a takeover carries the
// signed material, a new identity cannot.
func sayTakeover(inv Invocation, serverName, sourceDomain string) {
	switch {
	case sourceDomain == "":
		sayLine(inv.out, "\ndomain   the source's accounts do not share one domain, so no account can be")
		sayLine(inv.out, "         taken over by this server. Check the copy: it may hold more than one")
		sayLine(inv.out, "         homeserver's database.")
	case sourceDomain == serverName:
		sayLine(inv.out, "\ndomain   this server is "+serverName+", the source's own domain: a takeover, so the")
		sayLine(inv.out, "         accounts keep their MXIDs and the signed material - device keys,")
		sayLine(inv.out, "         cross-signing keys, key backup - can come along.")
	default:
		sayLine(inv.out, "\ndomain   the source serves "+sourceDomain+", this server serves "+serverName+".")
		sayLine(inv.out, "         Under a different name the signed material cannot be carried: device")
		sayLine(inv.out, "         keys and cross-signing keys sign the user id, and a key backup's")
		sayLine(inv.out, "         signatures were made by the old account's master key. To take the")
		sayLine(inv.out, "         domain over, run this server with -server-name "+sourceDomain+" (and stop")
		sayLine(inv.out, "         the Synapse that serves it, because one domain is one homeserver).")
	}
}

// saySections closes a report with what the operator asked for and what this build can do
// with it, so that a run with -only does not read as a promise.
func saySections(inv Invocation, sections []string) {
	if len(sections) == 0 {
		return
	}
	sayLine(inv.out, "\nsections considered: "+strings.Join(sections, ", "))
	sayLine(inv.out, "none of them written: this build reports. docs/IMPORT-PLAN.md numbers the steps")
	sayLine(inv.out, "that write them, starting with the account and its password.")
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
