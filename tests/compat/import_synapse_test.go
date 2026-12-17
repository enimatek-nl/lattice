package compat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/unicode/norm"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/cli"
	"github.com/enimatek-nl/lattice/internal/matrix"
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
	// Amended on 2026-12-04, when the last data section was built. This test used to name "keys"
	// and "backup" as the pending ones; today a default run asks for nothing this build cannot
	// write - the sections it leaves out are not part of its promise, and one of them (access
	// tokens) is left out on purpose. Naming a pending section is what makes it a gap worth a
	// sentence, so that is what is asserted now.
	if strings.Contains(written, "not written by this build yet") {
		t.Errorf("a default run should not apologise for sections it never claimed:\n%s", written)
	}
	named := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,receipts", "-db", filepath.Join(t.TempDir(), "other.db"),
		"-server-name", synapseDomain)
	for _, want := range []string{"not written by this build yet", "receipts"} {
		if !strings.Contains(named, want) {
			t.Errorf("naming a section this build cannot write should say so (%q):\n%s", want, named)
		}
	}
}

// M4: the devices, the keys, and the trust that hangs off them.
//
// The claim these tests exist for is that a person's devices look the same on the new server:
// the same sessions, the same key material, and still marked as belonging to them. The last
// part is the one that fails quietly, because the signature that says "this device is mine"
// does not live inside the device key object - it lives in a table of its own.

// keyFixture builds a source with real key material: two visible devices, one dehydrated, a
// rotation of the cross-signing chain behind it, a pool of one-time keys and a used fallback.
func keyFixture(t *testing.T, mutate func(*fixtures.SynapseUser)) (string, *fixtures.KeyRing) {
	t.Helper()
	ring := fixtures.NewKeyRing("@alice:" + synapseDomain)
	ring.AddDevice("LAPTOP", "Alice's laptop").AddDevice("PHONE", "Alice's phone")
	ring.HideDevice("dehydrated-1")
	ring.Rotate()
	user := fixtures.SynapseUser{
		Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""),
		DisplayName: "Alice Ajoulade", Keys: ring,
		OneTimeKeys: 5, FallbackKeys: 2, FallbackUsed: 1,
	}
	if mutate != nil {
		mutate(&user)
	}
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	source := fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95, DeviceListStream: 1211,
		Accounts: []fixtures.SynapseUser{user}}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path, ring
}

func openTarget(t *testing.T, database string) *persist.Database {
	t.Helper()
	db, err := persist.NewDatabase(database)
	if err != nil {
		t.Fatalf("opening the target: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// storedKeyVerifies is what a client does with an imported device: check the object's own
// signature against its own key, over the bytes this server now holds. A key that got here
// through a re-encoding or a truncation fails here and works nowhere.
func storedKeyVerifies(t *testing.T, raw string) matrix.Object {
	t.Helper()
	reader := strings.NewReader(raw)
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()
	var object matrix.Object
	if err := decoder.Decode(&object); err != nil {
		t.Fatalf("the stored key object is not JSON: %v", err)
	}
	keys, _ := object["keys"].(map[string]any)
	keyID := ""
	for id := range keys {
		if strings.HasPrefix(id, "ed25519:") {
			keyID = id
		}
	}
	if keyID == "" {
		t.Fatalf("the stored key object names no ed25519 key: %s", raw)
	}
	encoded, _ := keys[keyID].(string)
	publicKey, err := matrix.DecodeEd25519Key(encoded)
	if err != nil {
		t.Fatalf("the stored key object holds a key this server cannot read: %v", err)
	}
	userID, _ := object["user_id"].(string)
	if err := matrix.VerifyEd25519Signature(object, userID, keyID, publicKey); err != nil {
		t.Fatalf("the stored key does not verify against itself: %v", err)
	}
	return object
}

func TestImportSynapseCarriesTheKeysAndTheTrustWithThem(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source, ring := keyFixture(t, nil)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,devices,keys", "-db", database, "-server-name", synapseDomain)
	for _, want := range []string{"devices (2 sessions)", "2 device keys", "3 cross-signing keys",
		"one-time keys", "fallback keys", "signatures merged in"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}
	// What stayed behind, said in the same breath as what came along.
	for _, want := range []string{"hidden device(s) not imported", "superseded cross-signing row(s)",
		"used fallback key(s)", "signature(s) dropped"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}
	// The number peers have already seen under this domain, and the sentence about it.
	for _, want := range []string{"1211", "files a lower number as stale"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not say what it did about the source's device-list position (%q):\n%s", want, out)
		}
	}

	db := openTarget(t, database)
	alice := "@alice:" + synapseDomain

	// The device key object: the same bytes for everything a signature covers, plus the
	// signature that lived in another table.
	stored, err := db.DeviceKeyRepo.Get(alice, "LAPTOP")
	if err != nil {
		t.Fatalf("the imported device key is missing: %v", err)
	}
	object := storedKeyVerifies(t, stored.KeyJSON)
	fromSource := storedKeyVerifies(t, ring.DeviceKeyJSON("LAPTOP"))
	for _, field := range []string{"user_id", "device_id"} {
		if object[field] != fromSource[field] {
			t.Errorf("the stored key names %v as %s, the source's says %v", object[field], field, fromSource[field])
		}
	}
	if fmt.Sprint(object["keys"]) != fmt.Sprint(fromSource["keys"]) {
		t.Error("the stored key object holds different keys than the source's object")
	}
	if fmt.Sprint(object["algorithms"]) != fmt.Sprint(fromSource["algorithms"]) {
		t.Error("the stored key object holds different algorithms than the source's object")
	}
	signatures, _ := object["signatures"].(map[string]any)
	bySigner, _ := signatures[alice].(map[string]any)
	if len(bySigner) != 2 {
		t.Fatalf("the stored object carries %d signatures by its own user, want the self-signature and the one from the self-signing key: %v", len(bySigner), bySigner)
	}
	if _, ok := bySigner["ed25519:LAPTOP"]; !ok {
		t.Error("the device's own signature is gone from the stored object")
	}
	if _, ok := bySigner[ring.SelfSigningKeyID()]; !ok {
		t.Error("the self-signing key's signature over the device was not merged in, so every client will show this device as unverified")
	}

	// The object nobody had to touch comes back as the same bytes. This is the assertion that
	// keeps "we copy key material" honest: an import that re-encoded every object would still
	// produce something that verifies, and something a client may still refuse.
	master, masterID, superseded := ring.CurrentKey("master")
	if superseded == 0 {
		t.Fatal("the fixture stopped keeping rotation history, so the test proves nothing")
	}
	if _, _, signing := ring.CurrentKey("user_signing"); signing == 0 {
		t.Fatal("the fixture has no user-signing key")
	}
	storedUserSigning, err := db.CrossSigningRepo.ByUsage(alice, "user_signing")
	if err != nil {
		t.Fatalf("the user-signing key is missing: %v", err)
	}
	want := ring.CurrentKeyJSON("user_signing")
	if storedUserSigning.Data != want {
		t.Errorf("the user-signing key did not come back byte for byte:\n stored %s\n source %s", storedUserSigning.Data, want)
	}
	storedKeyVerifies(t, storedUserSigning.Data)

	// The keys the account has, not the keys the account had.
	keys, err := db.CrossSigningRepo.List(alice)
	if err != nil {
		t.Fatalf("reading the cross-signing keys: %v", err)
	}
	if len(keys) != 3 {
		t.Errorf("the target holds %d cross-signing keys, want 3 (the source also holds %d superseded rows)", len(keys), superseded)
	}
	storedMaster, err := db.CrossSigningRepo.Get(alice, masterID)
	if err != nil {
		t.Fatalf("the current master key is not among what was imported: %v (the keys are %v)", err, importedKeyIDs(keys))
	}
	storedKeyVerifies(t, storedMaster.Data)
	if !strings.Contains(storedMaster.Data, "ed25519:LAPTOP") {
		t.Error("the device's signature over the master key was not merged in, so the master key has no device vouching for it")
	}
	if master == "" {
		t.Error("the fixture lost its master key")
	}

	// The dehydrated device is not a session, and its key is not a device to trust.
	devices, err := db.DeviceRepo.List(alice)
	if err != nil {
		t.Fatalf("reading the imported devices: %v", err)
	}
	if len(devices) != 2 {
		t.Errorf("the target holds %d devices, want the 2 that are real sessions", len(devices))
	}
	if _, err := db.DeviceKeyRepo.Get(alice, "dehydrated-1"); err == nil {
		t.Error("a hidden device's key was imported, publishing a device the person never had")
	}

	// The pool a peer claims from, and the fallback that was already spent.
	counts, err := db.OneTimeKeyRepo.Counts(alice, "LAPTOP")
	if err != nil {
		t.Fatalf("counting the imported one-time keys: %v", err)
	}
	if counts["signed_curve25519"] == 0 {
		t.Error("no one-time keys were imported, so a peer's first message after the move has to wait for the device to reconnect")
	}

	// A source counts its pool and its fallback keys in two sequences that both start at the
	// beginning, so the same id turns up twice. Lattice stores both kinds under one (device, id)
	// index, so one of them would overwrite the other: the pool keeps the id, and the run has to
	// say that out loud rather than arrive with one key fewer.
	collision := fixtures.OlmKeyID(1)
	available, err := db.OneTimeKeyRepo.Available(alice, "PHONE", "signed_curve25519", false, 50)
	if err != nil {
		t.Fatalf("reading the imported pool of PHONE: %v", err)
	}
	kept := false
	for _, key := range available {
		if key.KeyID == collision {
			kept = true
		}
	}
	if !kept {
		t.Errorf("the pool key under the id %s is not available as a one-time key; a fallback row took its place", collision)
	}
	if !strings.Contains(out, "fallback key(s) not imported") {
		t.Errorf("the run should say which fallback keys it could not place:\n%s", out)
	}

	// And the API serves it: /keys/query is what a client, or another homeserver, asks.
	// A second account to ask the question with: /keys/query needs a caller, and the imported
	// account's password is not part of this run's sections.
	if out := operator(t, cli.AddUser, "witness", "-password", takenOverPassword, "-db", database,
		"-server-name", synapseDomain); !strings.Contains(out, "created") {
		t.Fatalf("creating the witness account said %q", out)
	}
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	witness := server.Login("witness", takenOverPassword)
	queried := server.MustDo(http.MethodPost, "/_matrix/client/v3/keys/query", witness.Token, map[string]any{
		"device_keys": map[string][]string{alice: {}},
	}, http.StatusOK)
	var answer struct {
		DeviceKeys map[string]map[string]map[string]any `json:"device_keys"`
	}
	if err := json.Unmarshal(queried.Raw, &answer); err != nil {
		t.Fatalf("decoding the key query: %v (%s)", err, queried.Raw)
	}
	if len(answer.DeviceKeys[alice]) != 2 {
		t.Errorf("/keys/query answers %d devices for the imported account, want 2", len(answer.DeviceKeys[alice]))
	}
	if served, ok := answer.DeviceKeys[alice]["LAPTOP"]; !ok {
		t.Error("/keys/query does not serve the imported device")
	} else if served["device_id"] != "LAPTOP" {
		t.Errorf("/keys/query serves device_id %v", served["device_id"])
	}
}

// importedKeyIDs names a set of keys for a failure message.
func importedKeyIDs(keys []*persist.CrossSigningKey) []string {
	var ids []string
	for _, key := range keys {
		ids = append(ids, key.Usage+"/"+key.KeyID)
	}
	return ids
}

func TestImportSynapseSectionsAreSeparable(t *testing.T) {
	// `-only` exists so that a run can be a step rather than a leap, which only works if a
	// section means what its name says. Devices without keys is the cautious first step; keys
	// without device rows has to keep working too, because the rule about which devices exist is
	// about the source, not about what this run happened to write.
	t.Run("devices without keys", func(t *testing.T) {
		database := filepath.Join(t.TempDir(), "lattice.db")
		source, _ := keyFixture(t, nil)
		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
			"-only", "identity,devices", "-db", database, "-server-name", synapseDomain)
		if !strings.Contains(out, "devices (2 sessions)") {
			t.Errorf("the run did not report the sessions it wrote:\n%s", out)
		}
		if strings.Contains(out, "keys (") {
			t.Errorf("a run without the keys section wrote key material:\n%s", out)
		}
		db := openTarget(t, database)
		if keys, err := db.DeviceKeyRepo.List("@alice:" + synapseDomain); err != nil || len(keys) != 0 {
			t.Errorf("%d device keys arrived without the section asking for them (err %v)", len(keys), err)
		}
	})

	t.Run("keys without device rows", func(t *testing.T) {
		database := filepath.Join(t.TempDir(), "lattice.db")
		source, _ := keyFixture(t, nil)
		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
			"-only", "identity,keys", "-db", database, "-server-name", synapseDomain)
		if !strings.Contains(out, "2 device keys") {
			t.Errorf("the keys section did not write the keys:\n%s", out)
		}
		db := openTarget(t, database)
		if devices, err := db.DeviceRepo.List("@alice:" + synapseDomain); err != nil || len(devices) != 0 {
			t.Errorf("%d device rows arrived without the section asking for them (err %v)", len(devices), err)
		}
		if _, err := db.DeviceKeyRepo.Get("@alice:"+synapseDomain, "LAPTOP"); err != nil {
			t.Errorf("the key of a device this run did not write is missing, though the device exists in the source: %v", err)
		}
	})
}

func TestImportSynapseRefusesAKeyItCannotVouchFor(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source, _ := keyFixture(t, func(user *fixtures.SynapseUser) { user.TamperDeviceKey = true })

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,devices,keys", "-db", database, "-server-name", synapseDomain)
	if !strings.Contains(out, "key(s) refused") {
		t.Errorf("a key object whose signature does not match its key should be refused by name:\n%s", out)
	}
	db := openTarget(t, database)
	alice := "@alice:" + synapseDomain
	if _, err := db.DeviceKeyRepo.Get(alice, "LAPTOP"); err == nil {
		t.Error("the tampered key was imported anyway")
	}
	// The rest of the account still arrives: one broken object is a sentence about that object,
	// not a reason to leave the person without their phone.
	if _, err := db.DeviceKeyRepo.Get(alice, "PHONE"); err != nil {
		t.Errorf("the untampered device key did not arrive: %v", err)
	}
	if keys, err := db.CrossSigningRepo.List(alice); err != nil || len(keys) != 3 {
		t.Errorf("the cross-signing keys arrived as %v (err %v), want the 3 of them", importedKeyIDs(keys), err)
	}
}

func TestImportSynapseLeavesOtherServersAccountsAndKeys(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	local := fixtures.SynapseUser{Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""), DisplayName: "Alice Ajoulade"}
	// One Synapse, two domains: the shape a deployment that swallowed another server leaves
	// behind, and the one an importer must not silently merge into the domain it is serving.
	foreign := fixtures.SynapseUser{Localpart: "carol", DomainOverride: "elsewhere.example", PasswordHash: synapseHash(t, takenOverPassword, "")}
	source := fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95, DeviceListStream: 1211,
		// And the cross-signing keys this source cached of users it does not serve.
		ForeignKeySigners: []string{"@someone:matrix.org", "@other:peer.example.org"},
		Accounts:          []fixtures.SynapseUser{local, foreign}}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}

	out := operator(t, cli.ImportSynapse, "-source", path, "-all", "-yes",
		"-only", "identity,keys", "-db", database, "-server-name", synapseDomain)
	if !strings.Contains(out, "accounts of "+synapseDomain+" are taken over") {
		t.Errorf("a source with more than one domain should say which accounts this run writes:\n%s", out)
	}
	if !strings.Contains(out, "would rename it") {
		t.Errorf("the account of the other domain should be skipped with the reason:\n%s", out)
	}

	db := openTarget(t, database)
	count, err := db.UserRepo.Count()
	if err != nil {
		t.Fatalf("counting accounts: %v", err)
	}
	if count != 1 {
		t.Errorf("the target holds %d accounts, want the 1 whose domain this server serves", count)
	}
	// A cached key of another homeserver's user is not this server's to serve: a client that
	// trusts it would be trusting a claim this server is not in a position to make.
	for _, foreignUser := range []string{"@someone:matrix.org", "@other:peer.example.org"} {
		keys, err := db.CrossSigningRepo.List(foreignUser)
		if err != nil {
			t.Fatalf("reading the cross-signing keys of %s: %v", foreignUser, err)
		}
		if len(keys) != 0 {
			t.Errorf("%d cross-signing key(s) of %s were written, which would make this server answer for keys it cannot vouch for", len(keys), foreignUser)
		}
	}
}

// M5: the client's own data, the encrypted secrets, and the key backup.
//
// Lattice cannot read any of this and does not need to. What it has to do is carry the bytes
// unchanged and say which of them it could not carry: a secret whose MAC no longer matches, or a
// backup signed by a master key that is not on this server, arrives as "unlocking failed" on
// somebody's phone with a green migration report behind it.

func secretFixture(t *testing.T, mutate func(*fixtures.SynapseUser)) (string, *fixtures.KeyRing) {
	t.Helper()
	ring := fixtures.NewKeyRing("@alice:" + synapseDomain)
	ring.AddDevice("LAPTOP", "Alice's laptop")
	// A rotation, so that a test can tell the master key that stands from the one that was
	// replaced - which is the difference a backup's signature is checked against.
	ring.Rotate()
	user := fixtures.SynapseUser{
		Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""),
		DisplayName: "Alice Ajoulade", Keys: ring,
		AccountData: []string{"m.direct", "m.ignored_user_list",
			"m.cross_signing.master", "m.cross_signing.self_signing",
			"m.secret_storage.default_key", "m.megolm_backup.v1"},
		RoomAccount: []string{"im.vector.flagged"},
	}
	if mutate != nil {
		mutate(&user)
	}
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	source := fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95,
		DeviceListStream: 1211, AccountDataStream: 41431,
		Accounts: []fixtures.SynapseUser{user}}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path, ring
}

func TestImportSynapseCarriesTheAccountDataAndItsSecrets(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source, _ := secretFixture(t, nil)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password,account", "-db", database, "-server-name", synapseDomain)
	for _, want := range []string{"account (6 global, 1 per room",
		"secrets: m.cross_signing.master, m.cross_signing.self_signing, m.megolm_backup.v1, m.secret_storage.default_key",
		"rooms this server does not have yet"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}

	db := openTarget(t, database)
	alice := "@alice:" + synapseDomain
	positions := map[string]uint64{}
	// Byte for byte. A MAC is checked over the exact ciphertext, and a JSON round trip that
	// re-ordered or re-escaped this object would still look right to a person reading the report.
	for _, dataType := range []string{"m.cross_signing.master", "m.megolm_backup.v1",
		"m.secret_storage.default_key", "m.direct", "m.ignored_user_list"} {
		stored, err := db.AccountDataRepo.Get(alice, "", dataType)
		if err != nil {
			t.Errorf("the account data %s did not arrive: %v", dataType, err)
			continue
		}
		if stored.Content != fixtures.AccountDataContent(dataType) {
			t.Errorf("%s did not come back byte for byte:\n stored %s\n source %s",
				dataType, stored.Content, fixtures.AccountDataContent(dataType))
		}
		// A position of this server's own, and a different one per type: that is what makes each
		// of them a change a client syncing from an older token receives, rather than one type
		// arriving with five hidden behind it. The source's account-data position is deliberately
		// not carried over - sync tokens are per homeserver, so no client arrives holding a number
		// from the old one, unlike the device-list position, which peers do compare across servers.
		if stored.StreamPos == 0 {
			t.Errorf("%s carries no stream position", dataType)
		}
		positions[dataType] = stored.StreamPos
	}

	for firstType, firstPos := range positions {
		for otherType, otherPos := range positions {
			if otherType != firstType && otherPos == firstPos {
				t.Errorf("%s and %s share the position %d, so a client syncing from a token in between would see only one of them",
					firstType, otherType, firstPos)
			}
		}
	}

	// The person's own sync after the move: their ignore list and their DM map are there.
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	session := server.Login("alice", takenOverPassword)
	synced := server.MustSync(session, "")
	types := map[string]bool{}
	if synced.AccountData != nil {
		for _, event := range synced.AccountData.Events {
			types[event.Type] = true
		}
	}
	for _, want := range []string{"m.direct", "m.ignored_user_list", "m.cross_signing.master",
		"m.megolm_backup.v1"} {
		if !types[want] {
			t.Errorf("/sync does not carry the imported account data %s (it carries %v)", want, sortedTypeNames(types))
		}
	}
}

func TestImportSynapseCarriesTheKeyBackupWithItsSignaturesIntact(t *testing.T) {
	t.Run("a backup signed by a key this server holds", func(t *testing.T) {
		database := filepath.Join(t.TempDir(), "lattice.db")
		source, ring := secretFixture(t, func(user *fixtures.SynapseUser) {
			user.BackupVersions, user.BackupSessions, user.BackupDeleted = 3, 7, true
		})

		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
			"-only", "identity,password,keys,backup", "-db", database, "-server-name", synapseDomain)
		for _, want := range []string{"backup (2 versions (2-3), 4 sessions)",
			"deleted backup version(s) not imported",
			"session(s) of deleted backup version(s) not imported"} {
			if !strings.Contains(out, want) {
				t.Errorf("the run did not report %q:\n%s", want, out)
			}
		}

		db := openTarget(t, database)
		alice := "@alice:" + synapseDomain
		version, err := db.KeyBackupRepo.LatestVersion(alice)
		if err != nil {
			t.Fatalf("the imported backup version is missing: %v", err)
		}
		if version.Version != 3 {
			t.Errorf("the newest backup is version %d, want the source's 3", version.Version)
		}
		if version.AuthData != ring.BackupAuthData() {
			t.Errorf("the auth_data did not come back byte for byte:\n stored %s\n source %s",
				version.AuthData, ring.BackupAuthData())
		}
		if version.Algorithm != "m.megolm_backup.v1.aes-sha2" {
			t.Errorf("the backup algorithm reads %q", version.Algorithm)
		}
		// The discarded version and its sessions stay discarded.
		if _, err := db.KeyBackupRepo.GetVersion(alice, 1); err != persist.ErrNoBackup {
			t.Errorf("the deleted backup version came along (err %v)", err)
		}
		counted, err := db.KeyBackupRepo.CountKeys(alice, 1, "")
		if err != nil || counted != 0 {
			t.Errorf("%d sessions were imported under the deleted version (err %v)", counted, err)
		}
		kept, err := db.KeyBackupRepo.CountKeys(alice, 2, "")
		if err != nil || kept != 2 {
			t.Errorf("version 2 holds %d sessions, want 2 (err %v)", kept, err)
		}
		keys, err := db.KeyBackupRepo.Keys(alice, 2, nil)
		if err != nil || len(keys) == 0 {
			t.Fatalf("reading the imported sessions: %v", err)
		}
		if !strings.HasPrefix(keys[0].Data, `{"ciphertext":"encrypted-`) {
			t.Errorf("a session's ciphertext reads %q; the bytes a client wrote have to come back unchanged", keys[0].Data)
		}

		// And the endpoints the person's client actually calls.
		server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
		session := server.Login("alice", takenOverPassword)
		answer := server.MustDo(http.MethodGet, "/_matrix/client/v3/room_keys/version", session.Token, nil, http.StatusOK)
		// The newest version is what an endpoint without a version number means, and the client
		// reads back the same auth_data the source stored.
		if fmt.Sprint(answer.Body["version"]) != "3" || answer.String("algorithm") != "m.megolm_backup.v1.aes-sha2" {
			t.Errorf("/room_keys/version answers %s", answer.Raw)
		}
		if answer.Int("count") != 2 {
			t.Errorf("/room_keys/version reports %d sessions, want the 2 that version 3 holds: %s", answer.Int("count"), answer.Raw)
		}
		bundle := server.MustDo(http.MethodGet, "/_matrix/client/v3/room_keys/keys", session.Token, nil, http.StatusOK)
		var rooms struct {
			Rooms map[string]struct {
				Total    int                        `json:"total"`
				Sessions map[string]json.RawMessage `json:"sessions"`
			} `json:"rooms"`
		}
		if err := json.Unmarshal(bundle.Raw, &rooms); err != nil {
			t.Fatalf("decoding /room_keys/keys: %v (%s)", err, bundle.Raw)
		}
		total := 0
		for roomID, room := range rooms.Rooms {
			total += len(room.Sessions)
			// The specification and Synapse answer a whole-account read as a per-room SUMMARY
			// ("total"), while ruma - and the rust clients built on it - read "sessions". A room
			// entry naming only one of the two leaves the other school counting nothing, and a
			// restoring rust client that sees total 0 never asks for the room at all. Answer both.
			if room.Total != len(room.Sessions) {
				t.Errorf("room %s says total %d but carries %d sessions: %s", roomID, room.Total, len(room.Sessions), bundle.Raw)
			}
		}
		// Without a version, the endpoint answers the current backup - not the sum of every
		// version the import carried.
		if total != 2 {
			t.Errorf("/room_keys/keys returns %d sessions across rooms, want the 2 of the current backup", total)
		}
	})

	t.Run("a backup whose signature is not here is said out loud", func(t *testing.T) {
		database := filepath.Join(t.TempDir(), "lattice.db")
		source, _ := secretFixture(t, func(user *fixtures.SynapseUser) {
			user.BackupVersions, user.BackupSessions = 1, 2
		})
		// Keys not in the sections: the backup arrives without the master key its auth_data was
		// signed by. The client will refuse to restore from it, and a report that stayed quiet
		// would send the operator looking at the backup instead of at the missing keys.
		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
			"-only", "identity,backup", "-db", database, "-server-name", synapseDomain)
		if !strings.Contains(out, "no cross-signing keys") {
			t.Errorf("a backup without the key that signs it should be reported:\n%s", out)
		}

		// The other shape of the same problem: the keys are there, but they are not the ones that
		// signed - a backup made before a rotation and never re-signed.
		other := filepath.Join(t.TempDir(), "lattice.db")
		stale, _ := secretFixture(t, func(user *fixtures.SynapseUser) {
			user.BackupVersions, user.BackupSessions, user.BackupAuthDataStale = 1, 2, true
		})
		names := operator(t, cli.ImportSynapse, "-source", stale, "-user", "alice", "-yes",
			"-only", "identity,keys,backup", "-db", other, "-server-name", synapseDomain)
		if !strings.Contains(names, "does not hold for") || !strings.Contains(names, "refuse to restore") {
			t.Errorf("a backup signed by a superseded master key should be named with the key id:\n%s", names)
		}
	})
}

// sortedTypeNames is for failure messages about sets of account data types.
func sortedTypeNames(values map[string]bool) []string {
	var keys []string
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// M6: the rules that decide whether a phone buzzes, and the endpoints to buzz.
//
// A Synapse keeps only what a person changed: the rules of the specification come from its code.
// Copying the table alone therefore hands the new server two room mutes and no mention rules, and
// the person finds out by never being pinged for their own name. So this test is mostly about what
// must NOT be copied - and about the one message the whole section exists for.

func pushFixture(t *testing.T, gateway string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	source := fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95, DeviceListStream: 1211,
		Accounts: []fixtures.SynapseUser{{
			Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""),
			DisplayName: "Alice Ajoulade", Devices: 3, Pushers: 5, PushRules: 7, Tokens: 2,
			PushGateway: gateway,
		}}}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path
}

func TestImportSynapseCarriesThePushRulesAndPushers(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := pushFixture(t, "https://push.example/_matrix/push/v1/notify")

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password,push", "-db", database, "-server-name", synapseDomain)
	alice := "@alice:" + synapseDomain
	defaults := len(service.DefaultPushRules(alice))
	for _, want := range []string{fmt.Sprintf("push (4 rules on top of this server's %d defaults, 5 pushers)", defaults),
		"kind is not one this server evaluates",
		"they name neither a match nor an action",
		"keep the switch the source held",
		"needed nothing",
		"registered for a device this server does not have",
		"traced to their device through an access token",
		"imported switched off"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}

	db := openTarget(t, database)
	// Every rule row belongs to the account: a default rule written without a user is 20 rows
	// nobody owns, and the settings screen of the person who migrated shows none of them.
	counted, err := db.PushRuleRepo.Count(alice)
	if err != nil || counted != int64(defaults)+3 {
		t.Errorf("the account holds %d push rules, want its %d defaults plus 3 of its own (err %v)",
			counted, defaults, err)
	}
	// The mute the person set, with the actions the source held.
	mute, err := db.PushRuleRepo.Get(alice, "room", "!muted0:example.org")
	if err != nil {
		t.Fatalf("the room mute did not arrive: %v", err)
	}
	if mute.Actions != `["dont_notify"]` || !mute.Enabled || mute.Default {
		t.Errorf("the imported room mute reads %+v", mute)
	}
	// A rule the person switched off but kept: the switch is the point of the row.
	off, err := db.PushRuleRepo.Get(alice, "content", "@annoying1:elsewhere.example")
	if err != nil {
		t.Fatalf("the content rule did not arrive: %v", err)
	}
	if off.Enabled {
		t.Errorf("a rule the person turned off arrived switched on, which is what reading only " +
			"push_rules does: the switch lives in push_rules_enable, not beside the rule")
	}

	// This server's own default rule: the source moved its switch and nothing else.
	reaction, err := db.PushRuleRepo.Get(alice, "override", ".m.rule.reaction")
	if err != nil {
		t.Fatalf("the default rule is missing: %v", err)
	}
	seeds := service.DefaultPushRules(alice)
	var seeded *persist.PushRule
	for i := range seeds {
		if seeds[i].RuleID == ".m.rule.reaction" {
			seeded = &seeds[i]
			break
		}
	}
	if seeded == nil {
		t.Fatal("this build no longer seeds .m.rule.reaction, so the test needs a different default")
	}
	if reaction.Enabled {
		t.Errorf("the source turned %s off and this server left it on", seeded.RuleID)
	}
	if reaction.Actions != seeded.Actions {
		t.Errorf("a source column that held nothing rewrote a default rule's actions:\n stored %s\n seed %s",
			reaction.Actions, seeded.Actions)
	}

	// A source row that only repeats what this server already holds changes nothing, and the two
	// rules the person relies on keep the definitions this server's rule engine understands. The
	// real source was found holding exactly these rows, and copying their empty lists turned a rule
	// that notifies on messages into one that matches every event and notifies on nothing.
	for _, id := range []string{".m.rule.encrypted", ".m.rule.message"} {
		kept, err := db.PushRuleRepo.Get(alice, "underride", id)
		if err != nil {
			t.Fatalf("the underride rule %s is missing: %v", id, err)
		}
		if !hasJSONList(kept.Actions) || !hasJSONList(kept.Conditions) {
			t.Errorf("%s arrived with the source's empty columns instead of this server's definition: "+
				"actions %s, conditions %s", id, kept.Actions, kept.Conditions)
		}
	}

	// The two rules that must not be written are not, and both are named.
	for _, absent := range []struct{ kind, id string }{{"override", ".m.rule.empty3"}, {"nonsense", "rule4"}} {
		if _, err := db.PushRuleRepo.Get(alice, absent.kind, absent.id); err == nil {
			t.Errorf("the rule %s/%s was imported, though it either matches everything while saying "+
				"nothing or names a kind this server never evaluates", absent.kind, absent.id)
		}
	}

	// The source's own precedence inside a kind: the mute that came first is still first, and the
	// defaults of the same kind land behind it.
	list, err := db.PushRuleRepo.List(alice, "room")
	if err != nil || len(list) != 2 {
		t.Fatalf("the room rules read %v (err %v)", list, err)
	}
	if list[0].RuleID != "!muted0:example.org" || list[1].RuleID != "!muted6:example.org" {
		t.Errorf("the room rules are in the order %s, %s; the source put !muted0 first",
			list[0].RuleID, list[1].RuleID)
	}
	if list[0].Positions >= list[1].Positions {
		t.Errorf("the two imported mutes share an order: %d and %d", list[0].Positions, list[1].Positions)
	}

	// An account that was migrated holds this server's rule set, marked as such: the marker is what
	// keeps the startup repair from promising it a second time over the person's changes.
	account, err := db.UserRepo.GetByID(alice)
	if err != nil {
		t.Fatalf("reading the imported account: %v", err)
	}
	if account.PushRulesVersion != service.DefaultRulesVersion {
		t.Errorf("the account says it holds rule set %d, want %d", account.PushRulesVersion, service.DefaultRulesVersion)
	}

	// What the person's client sees.
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	session := server.Login("alice", takenOverPassword)
	answer := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/pushrules/global/room/"+url.PathEscape("!muted0:example.org"),
		session.Token, nil, http.StatusOK)
	if !strings.Contains(string(answer.Raw), "dont_notify") {
		t.Errorf("/pushrules does not answer the imported mute: %s", answer.Raw)
	}
	listed := server.MustDo(http.MethodGet, "/_matrix/client/v3/pushers", session.Token, nil, http.StatusOK)
	var pushers struct {
		Pushers []struct {
			PushKey    string         `json:"pushkey"`
			AppID      string         `json:"app_id"`
			DeviceName string         `json:"device_display_name"`
			Active     bool           `json:"active"`
			Data       map[string]any `json:"data"`
		} `json:"pushers"`
	}
	if err := json.Unmarshal(listed.Raw, &pushers); err != nil {
		t.Fatalf("decoding /pushers: %v (%s)", err, listed.Raw)
	}
	if len(pushers.Pushers) != 5 {
		t.Fatalf("/pushers answers %d endpoints, want the 5 the source held: %s", len(pushers.Pushers), listed.Raw)
	}
	byKey := map[string]struct {
		AppID      string
		DeviceName string
		Active     bool
		URL        string
	}{}
	for _, pusher := range pushers.Pushers {
		byKey[pusher.PushKey] = struct {
			AppID      string
			DeviceName string
			Active     bool
			URL        string
		}{pusher.AppID, pusher.DeviceName, pusher.Active, fmt.Sprint(pusher.Data["url"])}
	}
	if got := byKey["pushkey00"]; !got.Active || got.URL != "https://push.example/_matrix/push/v1/notify" {
		t.Errorf("the ordinary pusher reads %+v; the gateway URL is the reason to carry a pusher over", got)
	}
	if got := byKey["pushkey01"]; got.Active {
		t.Errorf("the endpoint the person switched off arrived switched on: %+v", got)
	}
	if got := byKey["pushkey04"]; got.AppID != "net.oele.smaltino" || got.DeviceName != "phone 4" {
		t.Errorf("a pusher's own names did not come along: %+v", got)
	}
	// An endpoint whose device could not be traced keeps its endpoint and stays without a
	// device_id: the field is optional, and an empty string in it is not a session.
	if strings.Contains(string(listed.Raw), `"device_id":""`) {
		t.Errorf("/pushers answers an empty device_id for an endpoint without a device: %s", listed.Raw)
	}
}

// TestImportedPushersAreStillKnockedAt is the exit criterion of M6 in one message: the endpoint
// the app registered with the old server is still an endpoint this server knocks at.
func TestImportedPushersAreStillKnockedAt(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	gateway := newPushGateway(t)
	source := pushFixture(t, gateway.url())

	operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password,devices,push", "-db", database, "-server-name", synapseDomain)

	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	stop := server.svc.StartPushDelivery(t.Context())
	t.Cleanup(stop)

	alice := server.Login("alice", takenOverPassword)
	bob := server.Register("bob", "rubberduck")
	roomID := server.CreateRoom(alice, map[string]any{"invite": []string{bob.UserID}})
	server.MustDo(http.MethodPost, "/_matrix/client/v3/join/"+roomID, bob.Token, nil, http.StatusOK)
	eventID := server.Send(bob, roomID, "ping-1", "hello alice")

	call, ok := gateway.awaitEvent(t, 5*time.Second, eventID)
	if !ok {
		t.Fatalf("the migrated homeserver never knocked at the gateway the app registered with the old one")
	}
	if !strings.Contains(call.raw, "pushkey00") {
		t.Errorf("the gateway was told about somebody else's endpoint: %s", call.raw)
	}
}

// hasJSONList is the test's reading of "this rule still says something": the column holds a JSON
// list with at least one entry in it.
func hasJSONList(raw string) bool {
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return false
	}
	return len(entries) > 0
}

// M7: the filters a client saved, and the sessions a person is signed in with.
//
// A filter's id is part of the filter: a client stores the id and sends it on every /sync, so
// renumbering is losing. A token is a credential: importing one puts a key that already works on
// this server in whoever holds the string, which is the feature (an Element that has to log in
// again is a migration that failed quietly) and the reason the section is off unless it is asked
// for. Both halves of that are tested here - the ids that come back, and the fact that a default
// run never made a key live.

func sessionFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	source := fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95, DeviceListStream: 1211,
		Accounts: []fixtures.SynapseUser{{
			Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""),
			DisplayName: "Alice Ajoulade", Devices: 3, Filters: 4, Tokens: 5, HiddenDevices: 1,
		}}}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path
}

func TestImportSynapseCarriesTheSavedFilters(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := sessionFixture(t)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password,filters", "-db", database, "-server-name", synapseDomain)
	for _, want := range []string{"filters (4 saved, their own ids)", "client that stored filter 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}

	db := openTarget(t, database)
	alice := "@alice:" + synapseDomain
	// Synapse counts filters from zero, and a client that was handed "0" asks for "0".
	for _, id := range []string{"0", "1", "2", "3"} {
		stored, err := db.FilterRepo.Get(alice, id)
		if err != nil {
			t.Errorf("filter %s did not arrive: %v", id, err)
			continue
		}
		if !strings.Contains(stored.Body, `"limit":5`) {
			t.Errorf("filter %s holds %s", id, stored.Body)
		}
	}

	// The endpoint the client uses, and the id it gets when it saves a new one: never one a client
	// already holds, which is what the imported ids would otherwise collide with.
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	session := server.Login("alice", takenOverPassword)
	known := server.MustDo(http.MethodGet, "/_matrix/client/v3/user/"+alice+"/filter/0",
		session.Token, nil, http.StatusOK)
	if !strings.Contains(string(known.Raw), `"limit":5`) {
		t.Errorf("/filter/0 answers %s", known.Raw)
	}
	issued := server.MustDo(http.MethodPost, "/_matrix/client/v3/user/"+alice+"/filter",
		session.Token, matrix.Object{"room": matrix.Object{"timeline": matrix.Object{"limit": 20}}},
		http.StatusOK)
	if issued.String("filter_id") == "" {
		t.Fatalf("saving a filter returned no id: %s", issued.Raw)
	}
	fresh := issued.String("filter_id")
	for _, taken := range []string{"0", "1", "2", "3"} {
		if fresh == taken {
			t.Errorf("the server issued filter id %q, which a migrated client already holds: the new "+
				"filter would replace the person's saved one", fresh)
		}
	}
}

func TestImportSynapseSessionsAreOnlyWhatYouAskFor(t *testing.T) {
	source := sessionFixture(t)
	quiet := filepath.Join(t.TempDir(), "no-tokens.db")

	// The security property of the section, stated as the smallest thing that shows it: a run that
	// did not name -sessions writes no credentials, whatever else it copied.
	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-db", quiet, "-server-name", synapseDomain)
	if strings.Contains(out, "live tokens") {
		t.Errorf("a default run imported sessions it was not asked for:\n%s", out)
	}
	db := openTarget(t, quiet)
	alice := "@alice:" + synapseDomain
	if held, err := db.SessionRepo.ListByUser(alice); err != nil || len(held) != 0 {
		t.Errorf("a default run left %d access tokens live on this server (err %v)", len(held), err)
	}
	// Filters are part of an ordinary run: they are data, not a key.
	if _, err := db.FilterRepo.Get(alice, "0"); err != nil {
		t.Errorf("a default run should carry the saved filters: %v", err)
	}

	// -sessions *adds* the tokens to the usual set instead of becoming the whole of it: an operator
	// who types it on a full run expects a migrated account with its keys, not an account that is
	// nothing but tokens.
	loud := filepath.Join(t.TempDir(), "with-tokens.db")
	operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes", "-sessions",
		"-db", loud, "-server-name", synapseDomain)
	withTokens := openTarget(t, loud)
	held, err := withTokens.SessionRepo.ListByUser(alice)
	if err != nil || len(held) == 0 {
		t.Errorf("-sessions wrote no sessions (err %v)", err)
	}
	if _, err := withTokens.FilterRepo.Get(alice, "0"); err != nil {
		t.Errorf("-sessions stopped carrying the rest of the account: %v", err)
	}
}

func TestImportSynapseCarriesTheSessionsAndTheyWork(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := sessionFixture(t)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes",
		"-only", "identity,password,devices,sessions", "-sessions",
		"-db", database, "-server-name", synapseDomain)
	for _, want := range []string{"warning: -sessions is on",
		"sessions (3 live tokens, 1 with a refresh token)",
		"their source expiry has passed",
		"they act as another user",
		"2 device row(s) created because a session belongs to them",
		"kept hidden as a dehydrated device",
		"ACCESS TOKEN(S) NOW WORK ON THIS SERVER"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}

	db := openTarget(t, database)
	alice := "@alice:" + synapseDomain
	held, err := db.SessionRepo.ListByUser(alice)
	if err != nil {
		t.Fatalf("reading the imported sessions: %v", err)
	}
	if len(held) != 3 {
		t.Fatalf("%d sessions imported, want 3 (the expired and the puppeted row stay behind)", len(held))
	}
	byDevice := map[string]persist.Session{}
	for _, session := range held {
		byDevice[session.DeviceID] = *session
	}
	// The refresh token's own limits decide: the source let the access token live for ten years and
	// the session for one hour, and the hour is the limit the person set.
	deep, there := byDevice["NEWDIV9"]
	if !there {
		t.Fatalf("the session with the refresh token is missing: %v", held)
	}
	if deep.RefreshToken == "" {
		t.Errorf("the refresh token did not come along")
	}
	if left := time.Until(time.UnixMilli(deep.ValidUntilTS)); left < 50*time.Minute || left > time.Hour {
		t.Errorf("the session expires in %s; the refresh token's own expiry is the one to honour", left)
	}
	// A token that never expires in the source reads as never expiring here too.
	if plain := byDevice["DEV00"]; plain.ValidUntilTS != 0 {
		t.Errorf("a source token with no expiry arrived with one: %d", plain.ValidUntilTS)
	}

	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})

	// The exit criterion, in one line of HTTP: the client that was signed in at the old server is
	// signed in here, with the token it already had.
	who := server.MustDo(http.MethodGet, "/_matrix/client/v3/account/whoami", "sYnAPsEtOkEn00", nil,
		http.StatusOK)
	if who.String("user_id") != alice || who.String("device_id") != "DEV00" {
		t.Errorf("whoami with an imported token answers %s", who.Raw)
	}
	synced := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync", "sYnAPsEtOkEn00", nil, http.StatusOK)
	if synced.String("next_batch") == "" {
		t.Errorf("an imported session cannot sync: %s", synced.Raw)
	}

	// Revocation is a row being deleted, not a signature being honoured: nothing about the string
	// keeps it alive after /logout.
	server.MustDo(http.MethodPost, "/_matrix/client/v3/logout", "sYnAPsEtOkEn00", nil, http.StatusOK)
	if status := server.Do(http.MethodGet, "/_matrix/client/v3/account/whoami", "sYnAPsEtOkEn00", nil).Status; status != http.StatusUnauthorized {
		t.Errorf("a logged-out imported token still answers with %d", status)
	}
	// And a string that is not a session this server holds is refused the way it always was.
	if status := server.Do(http.MethodGet, "/_matrix/client/v3/account/whoami", "sYnAPsEtOkEn99", nil).Status; status != http.StatusUnauthorized {
		t.Errorf("an unknown token got %d, want 401", status)
	}
	// The token the source said was expired was never imported, so it works nowhere.
	if status := server.Do(http.MethodGet, "/_matrix/client/v3/account/whoami", "sYnAPsEtOkEn01", nil).Status; status != http.StatusUnauthorized {
		t.Errorf("the source's expired token was imported (it answers %d)", status)
	}
}

// everythingFixture is a Synapse with one account that has all of it: sessions, keys, secrets,
// backup, notifications, filters and tokens. The verify test needs a source where every question
// has an answer, because a check with nothing to compare proves nothing.
func everythingFixture(t *testing.T) (string, *fixtures.KeyRing) {
	t.Helper()
	ring := fixtures.NewKeyRing("@alice:" + synapseDomain)
	ring.AddDevice("LAPTOP", "Alice's laptop")
	// A rotation, so the source holds a superseded master key the way a real account does, and a
	// backup signed by the key that stands.
	ring.Rotate()
	user := fixtures.SynapseUser{
		Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""),
		DisplayName: "Alice Ajoulade", Keys: ring, Devices: 1, HiddenDevices: 1,
		AccountData: []string{"m.direct", "m.ignored_user_list", "m.secret_storage.default_key",
			"m.megolm_backup.v1", "m.cross_signing.master"},
		RoomAccount: []string{"im.vector.flagged"},
		// Three versions with the lowest one deleted, as in the backup's own test: the questions
		// about what counts as live need a source that has both kinds.
		BackupVersions: 3, BackupSessions: 7, BackupDeleted: true,
		OneTimeKeys: 4, FallbackKeys: 2, FallbackUsed: 1,
		Pushers: 2, PushRules: 4, Filters: 2, Tokens: 3,
		// Channels, so that `-verify` has a rooms question with something behind it: a check that
		// compares two empties proves nothing.
		Rooms: []fixtures.SynapseRoom{
			{ID: "!dwelling:matrix.test", Name: "The Rabbit Hole", Encrypted: true,
				Members: []string{"@beth:other.example"}},
			{ID: "!meeting:matrix.test", Name: "Tuesday Standing", Membership: "invite"},
		},
	}
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	source := fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95,
		DeviceListStream: 1211, AccountDataStream: 41431,
		Accounts: []fixtures.SynapseUser{user}}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path, ring
}

// TestImportSynapseVerifyIsTheMigrationSExitCode is docs/IMPORT-PLAN.md#m8 at the level of the
// command: a run that can be the last thing a cutover script does, whose exit code means
// something, and whose differences name the thing rather than a count.
func TestImportSynapseVerifyIsTheMigrationSExitCode(t *testing.T) {
	source, _ := everythingFixture(t)
	database := filepath.Join(t.TempDir(), "lattice.db")
	alice := "@alice:" + synapseDomain
	verifyArgs := []string{"-source", source, "-user", "alice", "-db", database,
		"-server-name", synapseDomain, "-verify", "-sessions"}

	// Asking about a server that was never written is not a migration failure, it is a mistake,
	// and the sentence says so instead of reporting every account as missing.
	if got := operatorFails(t, cli.ImportSynapse, verifyArgs...); !strings.Contains(got, "imported into") {
		t.Errorf("verifying a server with no database said %q, want that it was never imported into", got)
	}

	// The database exists now, and holds nothing: the account is the difference, said once
	// rather than as fourteen holes.
	db := openTarget(t, database)
	out, err := operatorOn(t, "w1nter-snow\n", cli.ImportSynapse, verifyArgs...)
	if err == nil {
		t.Fatalf("verifying an empty server was expected to fail, said:\n%s", out)
	}
	if !strings.Contains(out, alice) || !strings.Contains(out, "the account is on this server") {
		t.Errorf("the report did not name the missing account:\n%s", out)
	}
	// One difference, not a page of them: every other question would only repeat that the account
	// is not here.
	verdict := out[strings.Index(out, "comparing this server"):]
	for _, section := range []string{"devices ", "keys ", "backup ", "push ", "filters ", "sessions "} {
		if strings.Contains(verdict, section) {
			t.Errorf("verifying a server with no account went on to ask about %q:\n%s", section, verdict)
		}
	}

	// The import, then the same question: the two sides agree, in both output forms.
	operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes", "-sessions",
		"-db", database, "-server-name", synapseDomain)
	out = operator(t, cli.ImportSynapse, verifyArgs...)
	if !strings.Contains(out, "comparing this server ("+synapseDomain+")") {
		t.Errorf("the report did not say what it compared:\n%s", out)
	}
	if strings.Contains(out, "DIFF") {
		t.Errorf("a freshly imported account should match its source, differences:\n%s", out)
	}
	// The things that are allowed to differ are said as notes, so that a person can see the
	// report is not silent about them.
	// The rooms answer comes in two lines on purpose: "still in them" and "can speak in them" are
	// different questions, and a single folded line would let a report say rooms match about an
	// account that cannot send a message.
	for _, want := range []string{"note:", "dehydrated", "superseded",
		"the rooms they belong to", "each room's current state"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report said nothing about %q, which this source has:\n%s", want, out)
		}
	}
	jsonOut := operator(t, cli.ImportSynapse, append(verifyArgs, "-json")...)
	var report struct {
		OK       bool `json:"ok"`
		Accounts []struct {
			MXID   string `json:"mxid"`
			OK     bool   `json:"ok"`
			Checks []struct {
				Section string `json:"section"`
				OK      bool   `json:"ok"`
			} `json:"checks"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &report); err != nil {
		t.Fatalf("the verify report is not the JSON a script can gate on: %v\n%s", err, jsonOut)
	}
	if !report.OK || len(report.Accounts) != 1 || !report.Accounts[0].OK ||
		report.Accounts[0].MXID != alice || len(report.Accounts[0].Checks) < 10 {
		t.Errorf("the JSON says %s, want one matching account with every question answered: %s",
			report.Accounts[0].MXID, jsonOut)
	}

	// A run asked about one section asks one section's questions. Narrowing is what makes the
	// command usable after a `-only` import, where the rest was deliberately left alone.
	out = operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-db", database,
		"-server-name", synapseDomain, "-verify", "-only", "identity")
	verdict = out[strings.Index(out, "comparing this server"):]
	if strings.Contains(verdict, "sessions ") || strings.Contains(verdict, "push ") {
		t.Errorf("verifying one section asked about others too:\n%s", out)
	}

	// A pool that grew here is a difference, although nothing was lost: keys cannot appear from
	// nowhere. This is also where double counting shows up - Lattice keeps a device's one-time
	// keys and its fallback keys in one table, so counting a fallback key as both makes a fresh
	// import read bigger than the source it came from.
	// Five, which is more than this source holds per device: the check compares the account's
	// totals, and the point to pin is the direction, not the arithmetic of one fixture.
	var invented []*persist.OneTimeKey
	for index := 0; index < 5; index++ {
		invented = append(invented, &persist.OneTimeKey{
			UserID: alice, DeviceID: "LAPTOP", Algorithm: "signed_curve25519",
			KeyID:   fmt.Sprintf("signed_curve25519:invented%d", index),
			KeyJSON: fmt.Sprintf(`{"key":"invented%d","signatures":{}}`, index), StoredTS: 1,
		})
	}
	if err := db.OneTimeKeyRepo.Add(invented); err != nil {
		t.Fatalf("adding keys nobody uploaded: %v", err)
	}
	out, err = operatorOn(t, "w1nter-snow\n", cli.ImportSynapse, verifyArgs...)
	if err == nil || !strings.Contains(out, "appeared from nowhere") {
		t.Errorf("a pool bigger than the source was not reported as a difference (err %v):\n%s", err, out)
	}

	// A pool that shrank is the other story and is not a migration error: the person's own devices
	// hand out one-time keys with every encrypted message, and a tool that failed for that would
	// be right for a day and useless after it.
	if err := db.OneTimeKeyRepo.Delete(alice, "LAPTOP"); err != nil {
		t.Fatalf("taking a device's one-time keys away: %v", err)
	}
	out = operator(t, cli.ImportSynapse, verifyArgs...)
	if strings.Contains(out, "DIFF") {
		t.Errorf("consumed one-time keys were reported as a difference:\n%s", out)
	}
	if !strings.Contains(out, "consumed by") {
		t.Errorf("a smaller pool went unexplained:\n%s", out)
	}

	// Now the failures, one per section, each named by the thing that is gone or changed.
	if err := db.DeviceKeyRepo.Delete(alice, "LAPTOP"); err != nil {
		t.Fatalf("deleting a device key: %v", err)
	}
	if err := db.AccountDataRepo.Set(alice, "", "m.direct", `{"changed":true}`, 1); err != nil {
		t.Fatalf("changing account data: %v", err)
	}
	if _, err := db.KeyBackupRepo.DeleteKeys(alice, 2, "", ""); err != nil {
		t.Fatalf("deleting a backup's sessions: %v", err)
	}
	pushers, err := db.PusherRepo.List(alice)
	if err != nil || len(pushers) == 0 {
		t.Fatalf("the imported pushers are missing: %v", err)
	}
	if err := db.PusherRepo.Delete(alice, pushers[0].PushKey, pushers[0].AppID); err != nil {
		t.Fatalf("deleting a pusher: %v", err)
	}
	filter, err := db.FilterRepo.Get(alice, "0")
	if err != nil {
		t.Fatalf("the imported filter is missing: %v", err)
	}
	filter.Body = `{"changed":true}`
	if err := db.FilterRepo.Set(filter); err != nil {
		t.Fatalf("changing a filter: %v", err)
	}
	// The channel itself: a room the person is no longer in is the difference they would notice
	// first, so it has to be in the list a script gates on.
	if err := db.MembershipRepo.Forget("!dwelling:matrix.test", alice); err != nil {
		t.Fatalf("taking the person out of their room: %v", err)
	}
	// A token this server holds and the source never had is the one extra row that is a
	// difference: nobody migrated it, so nobody knows what it signs in to.
	if err := db.SessionRepo.Create(&persist.Session{
		UserID: alice, Token: "s_invented_on_this_server", DeviceID: "LAPTOP",
	}); err != nil {
		t.Fatalf("creating a session out of nothing: %v", err)
	}

	out, err = operatorOn(t, "w1nter-snow\n", cli.ImportSynapse, verifyArgs...)
	if err == nil {
		t.Fatalf("verifying a server with six holes was expected to fail, said:\n%s", out)
	}
	for _, want := range []string{
		"device LAPTOP has no key here",
		"m.direct differs in its bytes",
		"keys", "account", "backup", "push", "filters", "sessions", "rooms",
		"!dwelling:matrix.test as join", "were not migrated",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report did not name %q:\n%s", want, out)
		}
	}
	// The account line says it failed, and the exit sentence says what to do next.
	if !strings.Contains(out, alice+" does not match the source") ||
		!strings.Contains(err.Error(), "Fix the differences") {
		t.Errorf("the report did not close with what it means: %v\n%s", err, out)
	}
}

// roomFixture is an account with channels: one room it talks in, one it has been invited to, one
// the source lists without any state, and one it left. Those four are the cases the section has to
// tell apart, and a fixture with only the easy one would test the happy path and nothing else.
func roomFixture(t *testing.T) string {
	t.Helper()
	user := fixtures.SynapseUser{
		Localpart: "alice", PasswordHash: synapseHash(t, takenOverPassword, ""),
		DisplayName: "Alice Ajoulade", Devices: 1, Tokens: 2,
		Rooms: []fixtures.SynapseRoom{
			{ID: "!dwelling:matrix.test", Name: "The Rabbit Hole", Encrypted: true,
				Members: []string{"@beth:other.example", "@carol:other.example"}},
			{ID: "!meeting:matrix.test", Name: "Tuesday Standing", Membership: "invite",
				Members: []string{"@beth:other.example"}},
			{ID: "!ghost:matrix.test", Name: "A Room With No State", NoState: true},
			{ID: "!gone:matrix.test", Name: "Old Job", Membership: "leave",
				Members: []string{"@beth:other.example"}},
		},
	}
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	source := fixtures.Synapse{Domain: synapseDomain, SchemaVersion: 95, DeviceListStream: 1211,
		Accounts: []fixtures.SynapseUser{user}}
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture Synapse: %v", err)
	}
	return path
}

// TestImportSynapseLeavesThePersonInTheirChannels is the acceptance criterion for the whole feature,
// in the words the operator used: the account moves, Lattice is a drop-in replacement in its most
// basic form, and the person is still in their channels.
//
// A room list is the visible half; the two halves underneath it are the ones that decide whether
// "still in it" means anything. Without the room's current state this server cannot authorise a new
// event, so the channel is a name you cannot speak in. Without the *other* members' rows it has
// nobody to send to, so a message goes nowhere and nobody says so.
func TestImportSynapseLeavesThePersonInTheirChannels(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	source := roomFixture(t)
	alice := "@alice:" + synapseDomain

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-yes", "-sessions",
		"-db", database, "-server-name", synapseDomain)
	for _, want := range []string{"rooms (4 rooms (2 joined, 1 invited, 1 left)", "state events",
		"4 other members", "no message history comes with a room",
		"room(s) the source holds no state for"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run did not report %q:\n%s", want, out)
		}
	}

	db := openTarget(t, database)

	// The room's state is here, and it is the state of the room: the rules decide what the account
	// may do, and the peers are what a message has to go to.
	if content, err := db.StateRepo.Content("!dwelling:matrix.test", "m.room.power_levels", ""); err != nil ||
		len(content) == 0 {
		t.Errorf("the imported room has no power levels (err %v): a message sent here cannot be authorised", err)
	}
	if content, err := db.StateRepo.Content("!dwelling:matrix.test", "m.room.encryption", ""); err != nil {
		t.Errorf("the imported room lost its encryption flag (err %v)", err)
	} else if !strings.Contains(string(content), "m.megolm.v1.aes-sha2") {
		t.Errorf("the encryption flag reads %s", content)
	}
	joined, err := db.MembershipRepo.Members("!dwelling:matrix.test", matrix.MembershipJoin)
	if err != nil {
		t.Fatalf("the imported room has no members: %v", err)
	}
	if len(joined) != 3 {
		t.Errorf("the imported room holds %d members, want alice and the two peers: %v", len(joined), joined)
	}
	standings := map[string]string{}
	for _, row := range joined {
		standings[row.UserID] = row.Membership
	}
	if standings[alice] != matrix.MembershipJoin {
		t.Errorf("alice stands in her own room as %q: %v", standings[alice], standings)
	}
	if standings["@beth:other.example"] != matrix.MembershipJoin {
		t.Errorf("the peer a message has to reach is not a member here: %v", standings)
	}

	// An imported state event is the source's bytes. An event's id is a hash over its reference
	// form, so a reader that re-serialised one would have written a different event and named it
	// with the old id.
	stored, err := db.EventRepo.Get("$state0000")
	if err != nil {
		t.Fatalf("the imported create event is missing: %v", err)
	}
	if !strings.Contains(stored.JSON, `"room_version":"10"`) {
		t.Errorf("the imported event object was rewritten: %s", stored.JSON)
	}
	if stored.NotInTimeline {
		// Correct, and worth pinning in both directions: the state is where our knowledge ends, not
		// a timeline to show the person.
		_ = stored
	} else {
		t.Error("imported state was put in the timeline, which would show a person events as messages")
	}

	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	token := "sYnAPsEtOkEn00"

	// The visible half: a sync on the migrated account answers with the rooms, by name, and the
	// invite is an invite rather than a room that looks joined. The room ids are read out of a map
	// rather than a path, because an id contains dots and a path would take them for steps.
	first := server.MustDo(http.MethodGet, "/_matrix/client/v3/sync?timeout=0", token, nil, http.StatusOK)
	var synced struct {
		Rooms struct {
			Join   map[string]json.RawMessage `json:"join"`
			Invite map[string]json.RawMessage `json:"invite"`
		} `json:"rooms"`
	}
	if err := json.Unmarshal(first.Raw, &synced); err != nil {
		t.Fatalf("the sync is not the shape this test reads: %v\n%s", err, first.Raw)
	}
	dwelling, there := synced.Rooms.Join["!dwelling:matrix.test"]
	if !there {
		t.Errorf("the room the person talks in is not in their sync: %s", first.Raw)
	}
	// The name travels as the room's own `m.room.name` state, which is where Lattice has always
	// looked and where Element reads it: the sync response has no top-level `name` field for any
	// room, migrated or not, so this is the observable that decides whether the room is recognisable.
	if name := stateEventContent(dwelling, "m.room.name"); name != "The Rabbit Hole" {
		t.Errorf("the imported room's name did not come along (got %q): %s", name, dwelling)
	}
	if heroes := gjsonString(gjsonBytes(dwelling, "summary"), "m.joined_member_count"); heroes != "3" {
		t.Errorf("the imported room reports %q members, want the three the state names: %s", heroes, dwelling)
	}
	if _, there := synced.Rooms.Join["!ghost:matrix.test"]; !there {
		t.Errorf("the room the source lists without state disappeared from the sync: %s", first.Raw)
	}
	if _, there := synced.Rooms.Invite["!meeting:matrix.test"]; !there {
		t.Errorf("the pending invite did not come along: %s", first.Raw)
	}
	if _, there := synced.Rooms.Join["!gone:matrix.test"]; there {
		t.Errorf("a room the person left came back as joined: %s", first.Raw)
	}

	// The half that decides whether they are *in* it: this server can authorise a new event against
	// the imported state, and the event reaches the sync of the same account.
	sent := server.MustDo(http.MethodPut,
		"/_matrix/client/v3/rooms/!dwelling:matrix.test/send/m.room.message/txn-after-import", token,
		map[string]any{"msgtype": "text", "body": "still here"}, http.StatusOK)
	eventID := sent.String("event_id")
	if eventID == "" {
		t.Fatalf("sending into an imported room answered %s", sent.Raw)
	}
	next := server.MustDo(http.MethodGet,
		"/_matrix/client/v3/sync?since="+first.String("next_batch")+"&timeout=0", token, nil, http.StatusOK)
	if !strings.Contains(string(next.Raw), "still here") {
		t.Errorf("the message sent into the imported room did not come back on the next sync: %s", next.Raw)
	}

	// And the graph points somewhere: a message sent afterwards attaches to what this server knows
	// instead of having no predecessor at all, which is a message no peer would look at.
	extremities, err := db.EventRepo.ForwardExtremities("!dwelling:matrix.test", 20)
	if err != nil || len(extremities) == 0 {
		t.Errorf("the imported room has no forward extremities after a send (err %v): %v", err, extremities)
	}
}

// gjsonString reads one field out of a chunk of JSON as text, whether it was written as a string or
// a number - which is what an assertion about a count and an assertion about a name can share.
func gjsonString(raw json.RawMessage, field string) string {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return ""
	}
	var value string
	if err := json.Unmarshal(object[field], &value); err == nil {
		return value
	}
	return strings.TrimSpace(string(object[field]))
}

// stateEventContent reads one string field of one state event out of a synced room, which is how a
// test asks what a client asks: what does this room say about itself.
func stateEventContent(room json.RawMessage, eventType string) string {
	var chunk struct {
		State struct {
			Events []struct {
				Type    string          `json:"type"`
				Content json.RawMessage `json:"content"`
			} `json:"events"`
		} `json:"state"`
	}
	if err := json.Unmarshal(room, &chunk); err != nil {
		return ""
	}
	for _, event := range chunk.State.Events {
		if event.Type != eventType {
			continue
		}
		var content map[string]string
		if err := json.Unmarshal(event.Content, &content); err != nil {
			return ""
		}
		for _, key := range []string{"name", "join_rule", "history_visibility"} {
			if value := content[key]; value != "" {
				return value
			}
		}
	}
	return ""
}

// gjsonBytes digs one object out of a chunk by name, for the fields a path cannot address.
func gjsonBytes(raw json.RawMessage, field string) json.RawMessage {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil
	}
	return object[field]
}

// TestImportSynapseCarriesTheProfileUnderEitherSpelling is about the name a room shows.
//
// A real Synapse (schema 95, measured on the source this feature was built against) keys its
// `profiles` table by the **localpart** and keeps the MXID in `full_user_id`. The importer read
// `where user_id = <mxid>`, which matches no row and raises no error: accounts arrived without a
// name, and `GET /profile` answered `{}`. The consequence was not cosmetic - a bot in a federated
// room resolving a mention over `/_matrix/federation/v1/query/profile` received an empty string
// and could not identify the person it was talking to. The fixture now writes the measured shape,
// so this test fails on the old reading instead of agreeing with it.
func TestImportSynapseCarriesTheProfileUnderEitherSpelling(t *testing.T) {
	database := filepath.Join(t.TempDir(), "lattice.db")
	server := NewServerWithDatabase(t, database, api.Config{ServerName: synapseDomain})
	legacy := fixtures.SynapseUser{
		Localpart: "carol", PasswordHash: synapseHash(t, "carol-password", ""),
		DisplayName: "Carol", AvatarURL: "mxc://matrix.test/carol",
		ProfileSpelling: fixtures.ProfileSpellingKeyedByMXID,
	}
	source := takenOverFixture(t, synapseHash(t, takenOverPassword, ""),
		legacy,
		fixtures.SynapseUser{Localpart: "dave", PasswordHash: synapseHash(t, "dave-password", "")},
	)

	out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice", "-user", "carol", "-user", "dave",
		"-yes", "-only", "identity", "-db", database, "-server-name", synapseDomain)
	if !strings.Contains(out, "created") {
		t.Fatalf("the run did not create the accounts:\n%s", out)
	}

	// alice: localpart in user_id, MXID in full_user_id. carol: the older shape, MXID in user_id.
	for _, want := range []struct{ localpart, name, avatar string }{
		{"alice", "Alice Ajoulade", "mxc://matrix.test/avatar"},
		{"carol", "Carol", "mxc://matrix.test/carol"},
	} {
		profile := server.MustDo(http.MethodGet, "/_matrix/client/v3/profile/@"+want.localpart+":"+synapseDomain,
			"", nil, http.StatusOK)
		if got := profile.Body["displayname"]; got != want.name {
			t.Errorf("%s: displayname = %v, want %q (%s)", want.localpart, got, want.name, profile.Raw)
		}
		if got := profile.Body["avatar_url"]; got != want.avatar {
			t.Errorf("%s: avatar_url = %v, want %q (%s)", want.localpart, got, want.avatar, profile.Raw)
		}
	}

	// An account with no profile row stays without one: the importer invents nothing, and a name
	// it made up would be shown to everyone in every room the account speaks in.
	quiet := server.MustDo(http.MethodGet, "/_matrix/client/v3/profile/@dave:"+synapseDomain, "", nil, http.StatusOK)
	if _, found := quiet.Body["displayname"]; found {
		t.Errorf("dave got a display name out of nothing: %s", quiet.Raw)
	}
}
