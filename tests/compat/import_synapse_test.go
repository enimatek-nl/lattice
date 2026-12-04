package compat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/cli"
	"github.com/enimatek-nl/lattice/internal/persist"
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

	out := operator(t, cli.ImportSynapse, "-source", source, "-all", "-db", database, "-server-name", synapseDomain)

	for _, want := range []string{
		"REPORT ONLY",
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
			"-db", database, "-server-name", synapseDomain)
		for _, want := range []string{"a takeover", "keep their MXIDs"} {
			if !strings.Contains(out, want) {
				t.Errorf("the report does not name the takeover (%q):\n%s", want, out)
			}
		}
	})

	t.Run("another domain cannot carry the signed material", func(t *testing.T) {
		out := operator(t, cli.ImportSynapse, "-source", source, "-user", "alice",
			"-db", database, "-server-name", "elsewhere.example")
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

	out := operator(t, cli.ImportSynapse, "-source", source, "-all", "-db", database, "-server-name", synapseDomain)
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

	out := operator(t, cli.ImportSynapse, "-source", source, "-all", "-json",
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
	// A script gating on this must not be told the build writes when it does not.
	if report.BuildWrites {
		t.Error("the report claims this build writes")
	}
	if report.Target.Exists {
		t.Error("the target was created to answer a report")
	}
}
