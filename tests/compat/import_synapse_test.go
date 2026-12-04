package compat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/unicode/norm"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/cli"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
	"github.com/enimatek-nl/lattice/tests/fixtures"
)

// import-synapse is the operator's route off Synapse, and its first version is the part
// that has to be trustworthy before any of the writing exists: a report that changed
// nothing, on a source that stays exactly as it was, naming what it cannot carry.
//
// These run the command the way a person does - the words after `lattice` - against a
// fixture Synapse and a Lattice database of their own, and then check the two claims that
// matter more than the report's wording: nothing was written here, and nothing was written
// there.

const (
	synapseBcryptHash = "$2b$12$J9oJ7d2Q1Yl3lQ3lPz0lU1lP0kQ3lPz0lU1lP0kQ3lPz0lU1lP0"
	synapseDomain     = "matrix.test"
)

// fixtureSynapse writes a Synapse database with three accounts of substance: one with the
// secret-storage material a real migration is about, one that already exists on the target,
// and one deactivated bot.
func fixtureSynapse(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	if err := (fixtures.Synapse{
		Domain:            synapseDomain,
		SchemaVersion:     95,
		DeviceListStream:  1211,
		AccountDataStream: 41414,
		Accounts: []fixtures.SynapseUser{
			{
				Localpart: "alice", PasswordHash: synapseBcryptHash, DisplayName: "Alice",
				Devices: 3, DeviceKeys: 3, OneTimeKeys: 5, CrossSigning: 3, SignaturesIn: 2,
				BackupVersions: 2, BackupSessions: 7,
				AccountData: []string{"m.direct", "m.secret_storage.default_key",
					"m.cross_signing.master", "m.megolm_backup.v1"},
				Pushers: 1, PushRules: 2, Filters: 1, Tokens: 3,
				Threepids: []string{"alice@example.org"},
			},
			{Localpart: "existing", PasswordHash: synapseBcryptHash, Devices: 1, DeviceKeys: 1},
			{Localpart: "oldbot", PasswordHash: synapseBcryptHash, Deactivated: true, UserType: "bot", Devices: 1},
		},
	}).Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path
}

// fileDigest is how "the source was not touched" gets checked rather than asserted.
func fileDigest(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func TestImportSynapseReportsWithoutWriting(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	if out := operator(t, cli.AddUser, "existing", "-db", database, "-server-name", synapseDomain); !strings.Contains(out, "created") {
		t.Fatalf("setting up the target account said %q", out)
	}
	source := fixtureSynapse(t)
	before := fileDigest(t, source)

	out := operator(t, cli.ImportSynapse, "-source", source, "-all", "-dry-run", "-db", database, "-server-name", synapseDomain)

	for _, want := range []string{
		"DRY RUN",
		"Synapse schema version 95",
		"alice",
		"oldbot",
		"device-list position  1211",
		"secrets: m.cross_signing.master",
		"contact addresses",
		"what stays behind",
		"already exists on this server",
		"user_type bot",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report does not contain %q:\n%s", want, out)
		}
	}

	// The source is somebody else's server. A report-only run leaves it byte for byte as it
	// was found, which is checked by digest because "we only ran SELECTs" is what every
	// tool says about itself.
	if after := fileDigest(t, source); after != before {
		t.Error("the source database changed while it was being reported on")
	}

	// And this server gained nothing: not an account, not a device, not a key.
	db, err := persist.NewDatabase(database)
	if err != nil {
		t.Fatalf("opening the target: %v", err)
	}
	defer func() { _ = db.Close() }()
	count, err := db.UserRepo.Count()
	if err != nil {
		t.Fatalf("counting accounts: %v", err)
	}
	if count != 1 {
		t.Errorf("the target holds %d accounts after the report, want the 1 that was there before", count)
	}
}

func TestImportSynapseSaysWhatTheDomainMeans(t *testing.T) {
	source := fixtureSynapse(t)
	database := filepath.Join(t.TempDir(), "lattice.db")

	t.Run("the same domain is a takeover", func(t *testing.T) {
		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "@alice:"+synapseDomain,
			"-dry-run", "-db", database, "-server-name", synapseDomain)
		for _, want := range []string{"a takeover", "keep their MXIDs"} {
			if !strings.Contains(out, want) {
				t.Errorf("the report does not name the takeover (%q):\n%s", want, out)
			}
		}
	})

	t.Run("another domain cannot carry the signed material", func(t *testing.T) {
		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice",
			"-dry-run", "-db", database, "-server-name", "elsewhere.example")
		for _, want := range []string{"cannot be carried", "-server-name " + synapseDomain} {
			if !strings.Contains(out, want) {
				t.Errorf("the report does not explain the domain (%q):\n%s", want, out)
			}
		}
	})
}

func TestImportSynapseDoesNotCreateTheDatabaseItReportsAbout(t *testing.T) {
	// A setup run before the server has ever started: the operator is deciding, and a
	// command that reports must not decide for them by writing a schema to a new file.
	source := fixtureSynapse(t)
	database := filepath.Join(t.TempDir(), "not-yet", "lattice.db")

	out := operator(t, cli.ImportSynapse, "-source", source, "-all", "-dry-run", "-db", database, "-server-name", synapseDomain)
	if !strings.Contains(out, "does not exist yet") {
		t.Errorf("the report should say the target is a homeserver to be:\n%s", out)
	}
	if _, err := os.Stat(database); !os.IsNotExist(err) {
		t.Error("a report created the target database")
	}
}

func TestImportSynapseRefusesToGuess(t *testing.T) {
	source := fixtureSynapse(t)
	// The target database exists here, because one of the refusals is pointing -source at
	// it: the other file in the directory an operator reaches for by mistake.
	database := filepath.Join(t.TempDir(), "lattice.db")
	if db, err := persist.NewDatabase(database); err != nil {
		t.Fatalf("creating the target database: %v", err)
	} else {
		_ = db.Close()
	}

	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"no source at all", []string{"-all", "-db", database, "-server-name", synapseDomain}, "-source"},
		{"neither -user nor -all", []string{"-source", source, "-db", database, "-server-name", synapseDomain}, "which accounts"},
		{"a section that is not one", []string{"-source", source, "-all", "-only", "keys,secrets",
			"-db", database, "-server-name", synapseDomain}, "is not a section"},
		{"an account the source does not have", []string{"-source", source, "-user", "@ghost:" + synapseDomain,
			"-db", database, "-server-name", synapseDomain}, "not an account of this source"},
		{"a file that is not a Synapse database", []string{"-source", database, "-all",
			"-db", database, "-server-name", synapseDomain}, "looks like a Lattice database"},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, err := operatorOn(t, "", cli.ImportSynapse, test.args...)
			if err == nil {
				t.Fatalf("the command succeeded and said:\n%s", out)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error was %q, want it to mention %q", err.Error(), test.want)
			}
		})
	}
}

func TestImportSynapseJSONIsForScripts(t *testing.T) {
	source := fixtureSynapse(t)
	database := filepath.Join(t.TempDir(), "lattice.db")

	out := operator(t, cli.ImportSynapse, "-source", source, "-all", "-json", "-dry-run",
		"-db", database, "-server-name", synapseDomain)
	var report struct {
		Source struct {
			Domain        string `json:"domain"`
			SchemaVersion int    `json:"schema_version"`
		} `json:"source"`
		Target struct {
			Exists bool `json:"exists"`
		} `json:"target"`
		Accounts []struct {
			MXID   string `json:"mxid"`
			Counts struct {
				BackupSessions int64 `json:"backup_sessions"`
			} `json:"counts"`
		} `json:"accounts"`
		BuildWrites bool `json:"build_writes"`
		DryRun      bool `json:"dry_run"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &report); err != nil {
		t.Fatalf("the -json report does not parse: %v\n%s", err, out)
	}
	if report.Source.Domain != synapseDomain || report.Source.SchemaVersion != 95 {
		t.Errorf("source is %+v", report.Source)
	}
	if len(report.Accounts) != 3 {
		t.Errorf("%d accounts in the JSON report, want 3", len(report.Accounts))
	}
	if report.Accounts[0].Counts.BackupSessions != 7 {
		t.Errorf("alice's backup sessions read %d, want 7", report.Accounts[0].Counts.BackupSessions)
	}
	// Two different claims, and a script gates on the second one: build_writes says the
	// command is capable of writing (which changed when M2 landed), dry_run says this run did
	// not. Amended 2026-12-04 rather than deleted, because the distinction is the point.
	if !report.BuildWrites {
		t.Error("the report says this build cannot write, and it can")
	}
	if report.Target.Exists {
		t.Error("the target was created to answer a report")
	}
	if !report.DryRun {
		t.Error("the JSON does not say this was a dry run")
	}
}

// The steps after the report: M2 (the account and its profile) and M3 (the password they
// already type). The claim these tests exist for is a single sentence — a person moved by
// this command signs in with the password they already know, and the trust their devices had
// is not thrown away — and the interesting failures are all in how a hash made by another
// server's code can fail to match.

const takenOverPassword = "w1nter-snow-correct-horse"

// synapseHash makes the hash a Synapse would have stored: bcrypt over NFKC(password) with
// its pepper appended, at the cost current installations use. Reproducing that here, rather
// than trusting a fixture string, is what makes a change in the importer's own normalisation
// show up as a failed login.
func synapseHash(t *testing.T, password, pepper string) string {
	t.Helper()
	input := append([]byte(norm.NFKC.String(password)), []byte(pepper)...)
	hash, err := bcrypt.GenerateFromPassword(input, 12)
	if err != nil {
		t.Fatalf("making the source hash: %v", err)
	}
	return string(hash)
}

func takenOverFixture(t *testing.T, hash string, extra ...fixtures.SynapseUser) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	accounts := append([]fixtures.SynapseUser{{
		Localpart: "alice", PasswordHash: hash, DisplayName: "Alice Ajoulade", AvatarURL: "mxc://matrix.test/avatar",
		Devices: 2, DeviceKeys: 2, CrossSigning: 3,
		AccountData: []string{"m.direct", "m.cross_signing.master", "m.megolm_backup.v1"},
	}}, extra...)
	if err := (fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95, DeviceListStream: 1211, Accounts: accounts}).Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path
}

func storedUser(t *testing.T, database, localpart string) *persist.User {
	t.Helper()
	db, err := persist.NewDatabase(database)
	if err != nil {
		t.Fatalf("opening the target: %v", err)
	}
	defer func() { _ = db.Close() }()
	user, err := db.UserRepo.GetByLocalpart(localpart)
	if err != nil {
		t.Fatalf("reading @%s after the import: %v", localpart, err)
	}
	return user
}

func TestImportSynapseTakesOverAnAccountWithItsPassword(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	source := takenOverFixture(t, synapseHash(t, takenOverPassword, ""))

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password", "-db", database, "-server-name", synapseDomain)
	for _, want := range []string{"created", "identity", "password (verbatim as bcrypt cost 12"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}

	// The password they already type. This is the sentence the feature exists for.
	session := server.Login("alice", takenOverPassword)
	if session.UserID != "@alice:"+synapseDomain {
		t.Fatalf("the imported account signed in as %s, want @alice:%s", session.UserID, synapseDomain)
	}

	// The first successful sign-in rewrote the hash in this server's form, at the source's
	// cost, and cleared the marker. Lattice's own default is one lower than the twelve every
	// imported hash here carries, so a rewrite that fell back to it would quietly halve the
	// work factor while appearing to migrate the account.
	user := storedUser(t, database, "alice")
	// What has to be true after the first sign-in: the hash no longer needs a pepper (the
	// synapse marker is gone), the work factor is the one the source used, and the account
	// keeps Synapse's spelling rule (the nfkc marker) rather than becoming letter-sensitive.
	if user.PasswordScheme == persist.PasswordSchemeSynapse || user.PasswordScheme == "" {
		t.Errorf("the scheme after a successful sign-in is %q, want %q", user.PasswordScheme, persist.PasswordSchemeNFKC)
	}
	if cost := bcryptCost(t, user.PasswordHash); cost != 12 {
		t.Errorf("the rewritten hash carries cost %d; the imported cost 12 should have been kept. Lattice's own default is 10, so falling back to it would halve the work factor while appearing to migrate the account", cost)
	}

	// The rewritten hash still works, and a wrong password is still a wrong password.
	if again := server.Login("alice", takenOverPassword); again.UserID != session.UserID {
		t.Error("the second sign-in with the same password did not work")
	}
	refused := server.Do(http.MethodPost, "/_matrix/client/v3/login", "", map[string]any{
		"type": "m.login.password", "user": "alice", "password": "guessed-it",
	})
	if refused.Status != http.StatusForbidden || refused.ErrCode() != "M_FORBIDDEN" {
		t.Errorf("a wrong password got %d %s, want 403 M_FORBIDDEN", refused.Status, refused.ErrCode())
	}
}

func TestImportSynapsePepperedHashNeedsThePepperAndThenStopsNeedingIt(t *testing.T) {
	pepper := "s3cr3t-from-the-other-homeserver"
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := takenOverFixture(t, synapseHash(t, takenOverPassword, pepper))

	operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password", "-db", database, "-server-name", synapseDomain)

	// Without the pepper the hash cannot be checked: the right password is refused. Saying so
	// with an ordinary "invalid credentials" is honest, and the log names the flag.
	unconfigured := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	refused := unconfigured.Do(http.MethodPost, "/_matrix/client/v3/login", "", map[string]any{
		"type": "m.login.password", "user": "alice", "password": takenOverPassword,
	})
	if refused.Status != http.StatusForbidden {
		t.Fatalf("a peppered hash without -synapse-pepper got %d, want 403", refused.Status)
	}

	// With it, the account signs in - and the sign-in rewrites the hash, so the pepper is a
	// setting for the migration and not one for the rest of the deployment's life.
	configured := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain},
		service.WithSynapsePasswordPepper(pepper))
	session := configured.Login("alice", takenOverPassword)
	if session.UserID != "@alice:"+synapseDomain {
		t.Fatalf("the peppered account signed in as %s", session.UserID)
	}
	if user := storedUser(t, database, "alice"); user.PasswordScheme == persist.PasswordSchemeSynapse {
		t.Errorf("the account still carries the Synapse scheme (%q), so this server would still need the pepper", user.PasswordScheme)
	}

	// A third server, no pepper anywhere: the account still works, because it no longer holds
	// a Synapse hash. This is the line in docs/MIGRATE.md that tells an operator when they can
	// delete the flag.
	retired := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	if again := retired.Login("alice", takenOverPassword); again.UserID != session.UserID {
		t.Error("the account stopped working once the pepper was removed, though its hash was rewritten")
	}
}

func TestImportSynapseNormalisesThePasswordTheWaySynapseDoes(t *testing.T) {
	// A password containing a combining accent hashes to different bytes under NFKC than
	// under the bytes a client sends. Skipping the normalisation rejects a correct password
	// for exactly the people whose passwords contain such a character - and that arrives as a
	// bug report three weeks after the migration, not as a test failure.
	combining := "cafe\u0301-snow"
	precomposed := "caf\u00e9-snow"
	if combining == precomposed {
		t.Skip("the test strings collapsed; nothing to normalise")
	}
	database := filepath.Join(t.TempDir(), "lattice.db")
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	source := takenOverFixture(t, synapseHash(t, combining, ""))

	operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password", "-db", database, "-server-name", synapseDomain)

	if session := server.Login("alice", combining); session.UserID == "" {
		t.Error("the un-normalised password was refused")
	}
	if session := server.Login("alice", precomposed); session.UserID == "" {
		t.Error("the precomposed spelling of the same password was refused")
	}
}

func TestImportSynapsePasswordModes(t *testing.T) {
	t.Run("reset replaces it in this server's own form", func(t *testing.T) {
		database := filepath.Join(t.TempDir(), "lattice.db")
		server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
		source := takenOverFixture(t, synapseHash(t, takenOverPassword, "pepper-that-stays-away"))

		operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
			"-password", "reset:n3w-start-h3re", "-db", database, "-server-name", synapseDomain)

		if session := server.Login("alice", "n3w-start-h3re"); session.UserID != "@alice:"+synapseDomain {
			t.Fatalf("the reset password did not sign in (%s)", session.UserID)
		}
		user := storedUser(t, database, "alice")
		if user.PasswordScheme != "" {
			t.Error("a reset password is hashed here and must not carry the Synapse scheme")
		}
	})

	t.Run("lock imports everything but a usable password", func(t *testing.T) {
		database := filepath.Join(t.TempDir(), "lattice.db")
		server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
		source := takenOverFixture(t, synapseHash(t, takenOverPassword, ""))

		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
			"-password", "lock", "-db", database, "-server-name", synapseDomain)
		if !strings.Contains(out, "locked") {
			t.Errorf("the run should say the account was locked:\n%s", out)
		}
		// Not a 500 about a hash that is too short: an account without a password is a
		// correct refusal.
		refused := server.Do(http.MethodPost, "/_matrix/client/v3/login", "", map[string]any{
			"type": "m.login.password", "user": "alice", "password": takenOverPassword,
		})
		if refused.Status != http.StatusForbidden || refused.ErrCode() != "M_FORBIDDEN" {
			t.Errorf("a locked account got %d %s, want 403 M_FORBIDDEN", refused.Status, refused.ErrCode())
		}
	})

	t.Run("a hash Lattice cannot verify is reported, not attempted", func(t *testing.T) {
		database := filepath.Join(t.TempDir(), "lattice.db")
		source := takenOverFixture(t, "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aG9wZWxlc3NoYXNo")

		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
			"-only", "identity,password", "-db", database, "-server-name", synapseDomain)
		if !strings.Contains(out, "not written: password") || !strings.Contains(out, "needs -password reset") {
			t.Errorf("the run should name the un-verifiable hash and the way out:\n%s", out)
		}
		if user := storedUser(t, database, "alice"); user.PasswordHash != "" {
			t.Error("an unverifiable hash was carried over anyway")
		}
	})
}

func TestImportSynapseRefusesToWriteAnotherDomainsAccounts(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := takenOverFixture(t, synapseHash(t, takenOverPassword, ""))

	// The report explains the domain; the write refuses. An account's identity is its user ID,
	// so accounts copied under a name that is not the source's would look like the source's
	// and could never hold its signed material.
	_, err := operatorOn(t, "", cli.ImportSynapse, "-source", source, "-all", "-yes",
		"-db", database, "-server-name", "elsewhere.example")
	if err == nil || !strings.Contains(err.Error(), "refusing to write") {
		t.Fatalf("error was %v, want the refusal to write under another domain", err)
	}
	db, dbErr := persist.NewDatabase(database)
	if dbErr != nil {
		t.Fatalf("opening the target: %v", dbErr)
	}
	defer func() { _ = db.Close() }()
	if count, err := db.UserRepo.Count(); err != nil || count != 0 {
		t.Errorf("%d accounts were written under a domain that was not taken over (err %v)", count, err)
	}
}

func TestImportSynapseInitialisesADatabaseThatDoesNotExistYet(t *testing.T) {
	// The setup story: a homeserver that has never started, filled from the Synapse it is
	// replacing, and then started for the first time on what the command wrote.
	directory := t.TempDir()
	database := filepath.Join(directory, "fresh", "lattice.db")
	source := takenOverFixture(t, synapseHash(t, takenOverPassword, ""))

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password", "-db", database, "-server-name", synapseDomain)
	if !strings.Contains(out, "created") {
		t.Errorf("the run did not create the account:\n%s", out)
	}
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	if session := server.Login("alice", takenOverPassword); session.UserID != "@alice:"+synapseDomain {
		t.Fatalf("the first sign-in on a server initialised by the import gave %s", session.UserID)
	}
}

func TestImportSynapseLeavesAnExistingAccountAloneUnlessForced(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	if out := operator(t, cli.AddUser, "alice", "-password", takenOverPassword,
		"-display-name", "Already Here", "-db", database, "-server-name", synapseDomain); !strings.Contains(out, "created") {
		t.Fatalf("setting up the existing account said %q", out)
	}
	source := takenOverFixture(t, synapseHash(t, takenOverPassword, ""))

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity", "-db", database, "-server-name", synapseDomain)
	if !strings.Contains(out, "left alone") || !strings.Contains(out, "-force") {
		t.Errorf("an existing account should be skipped with the reason:\n%s", out)
	}
	if name := storedProfile(t, database, "@alice:"+synapseDomain); name != "Already Here" {
		t.Errorf("the untouched account's display name reads %q, want the one this server had", name)
	}

	forced := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes", "-force",
		"-only", "identity", "-db", database, "-server-name", synapseDomain)
	if !strings.Contains(forced, "updated") {
		t.Errorf("-force should report an update:\n%s", forced)
	}
	if name := storedProfile(t, database, "@alice:"+synapseDomain); name != "Alice Ajoulade" {
		t.Errorf("after -force the display name reads %q, want the source's", name)
	}
}

// bcryptCost reads the work factor out of a stored hash. The prefix Go's bcrypt writes
// ($2a$) differs from the one Python's writes ($2b$) and verification accepts both, so the
// cost is the only part of the string worth asserting.
func bcryptCost(t *testing.T, hash string) int {
	t.Helper()
	fields := strings.Split(hash, "$")
	if len(fields) < 4 {
		t.Fatalf("%q is not a bcrypt hash", hash)
	}
	cost, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatalf("cost field %q of %q: %v", fields[2], hash, err)
	}
	return cost
}

// storedProfile reads what this server holds as a user's display name.
func storedProfile(t *testing.T, database, userID string) string {
	t.Helper()
	db, err := persist.NewDatabase(database)
	if err != nil {
		t.Fatalf("opening the target: %v", err)
	}
	defer func() { _ = db.Close() }()
	value, err := db.ProfileRepo.Get(userID, "displayname")
	if err != nil {
		t.Fatalf("reading the profile of %s: %v", userID, err)
	}
	return value
}

func TestImportedPasswordRulesDoNotWidenNativeAccounts(t *testing.T) {
	// The NFKC rule travels with the accounts that came from a Synapse, because that is how
	// their passwords have always behaved. Applying it to accounts this server created would
	// silently change what authenticates them, so this pins the boundary: a native account
	// keeps taking exactly the bytes it was given.
	database := filepath.Join(t.TempDir(), "lattice.db")
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	if out := operator(t, cli.AddUser, "native", "-password", "cafe\u0301-snow", "-db", database,
		"-server-name", synapseDomain); !strings.Contains(out, "created") {
		t.Fatalf("creating the native account said %q", out)
	}
	server.Login("native", "cafe\u0301-snow")

	refused := server.Do(http.MethodPost, "/_matrix/client/v3/login", "", map[string]any{
		"type": "m.login.password", "user": "native", "password": "caf\u00e9-snow",
	})
	if refused.Status != http.StatusForbidden {
		t.Errorf("the precomposed spelling of a native account's password got %d, want 403: the import must not widen what authenticates an account this server made", refused.Status)
	}
}

func TestImportSynapseSaysWhatItDidNotDo(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := takenOverFixture(t, synapseHash(t, takenOverPassword, ""))

	// A dry run must not read as a write, and a write must not read as though every section
	// existed. Those two sentences are what an operator takes away from a run.
	dry := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-dry-run",
		"-db", database, "-server-name", synapseDomain)
	if !strings.Contains(dry, "a dry run writes nothing") {
		t.Errorf("a dry run should say so:\n%s", dry)
	}
	if strings.Contains(dry, "not written by this build yet") {
		t.Errorf("a dry run should not list pending sections as the reason nothing happened:\n%s", dry)
	}

	written := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", database, "-server-name", synapseDomain)
	if strings.Contains(written, "a dry run writes nothing") {
		t.Errorf("a run that wrote must not say it wrote nothing:\n%s", written)
	}
	for _, want := range []string{"not written by this build yet", "keys", "backup"} {
		if !strings.Contains(written, want) {
			t.Errorf("the write run should name the sections it cannot write yet (%q):\n%s", want, written)
		}
	}
}
