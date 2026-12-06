package unit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/synapseimport"
	"github.com/enimatek-nl/lattice/tests/fixtures"
)

// The importer reads somebody else's running server, and reads it as it is rather than as
// a remembered list of tables. These tests are the difference between those two claims:
// they build Synapse-shaped databases - including sources missing tables a newer Synapse
// would have - and ask whether the report says what the file actually holds.

const bcryptCost12 = "$2b$12$J9oJ7d2Q1Yl3lQ3lPz0lU1lP0kQ3lPz0lU1lP0kQ3lPz0lU1lP0"

// synapseSource builds a fixture and opens it the way the command does, closing it when
// the test ends.
func synapseSource(t *testing.T, source fixtures.Synapse) *synapseimport.Source {
	t.Helper()
	path := filepath.Join(t.TempDir(), "homeserver-copy.db")
	if err := source.Build(path); err != nil {
		t.Fatalf("building the fixture: %v", err)
	}
	opened, err := synapseimport.OpenSQLite(path)
	if err != nil {
		t.Fatalf("opening the fixture: %v", err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	return opened
}

// report renders what an operator would see, so the assertions read as claims about the
// report rather than about a struct nobody shows anyone.
func report(t *testing.T, source *synapseimport.Source, accounts []synapseimport.Account) string {
	t.Helper()
	inventory, err := source.Inventory(accounts)
	if err != nil {
		t.Fatalf("reading the inventory: %v", err)
	}
	inventory.DryRun = true // what -dry-run sets, and what the text below promises
	var out bytes.Buffer
	inventory.WriteText(&out)
	return out.String()
}

func TestSynapseProbeReadsWhatTheSourceIs(t *testing.T) {
	source := synapseSource(t, fixtures.Synapse{
		Domain:            "matrix.example.org",
		SchemaVersion:     95,
		DeviceListStream:  1211,
		AccountDataStream: 41414,
		Accounts: []fixtures.SynapseUser{
			{Localpart: "alice", PasswordHash: bcryptCost12, Admin: true, DisplayName: "Alice",
				Devices: 2, DeviceKeys: 2},
			{Localpart: "bob", PasswordHash: bcryptCost12, Deactivated: true},
		},
	})

	if version, upgraded := source.SchemaVersion(); version != 95 || !upgraded {
		t.Errorf("schema version %d upgraded=%v, want 95 upgraded=true", version, upgraded)
	}
	if domain := source.Domain(); domain != "matrix.example.org" {
		t.Errorf("domain %q, want matrix.example.org - it comes from the user ids", domain)
	}

	accounts, err := source.LocalAccounts()
	if err != nil {
		t.Fatalf("listing accounts: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("got %d accounts, want 2", len(accounts))
	}
	alice := accounts[0]
	if alice.MXID != "@alice:matrix.example.org" || alice.Localpart != "alice" || !alice.Admin {
		t.Errorf("first account is %+v, want @alice:matrix.example.org, admin", alice)
	}
	if alice.PasswordKind != "bcrypt cost 12" {
		t.Errorf("alice's password reads %q, want the bcrypt cost the source stores", alice.PasswordKind)
	}
	if !accounts[1].Deactivated {
		t.Errorf("bob should read as deactivated: %+v", accounts[1])
	}
}

func TestSynapseRefusesWhatItIsNotPointedAt(t *testing.T) {
	t.Run("a text file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "notes.txt")
		if err := os.WriteFile(path, []byte("this is not a database"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := synapseimport.OpenSQLite(path)
		if err == nil || !strings.Contains(err.Error(), "not a readable SQLite database") {
			t.Fatalf("error was %v, want it to say the file is not a readable SQLite database", err)
		}
	})

	t.Run("Lattice's own database", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lattice.db")
		db, err := persist.NewDatabase(path)
		if err != nil {
			t.Fatalf("building a Lattice database: %v", err)
		}
		_ = db.Close()
		_, err = synapseimport.OpenSQLite(path)
		if err == nil || !strings.Contains(err.Error(), "looks like a Lattice database") {
			t.Fatalf("error was %v, want it to name the file the operator probably meant", err)
		}
	})

	t.Run("a SQLite file with no users table", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "other.db")
		if err := fixtures.EmptySQLite(path); err != nil {
			t.Fatalf("building the fixture: %v", err)
		}
		_, err := synapseimport.OpenSQLite(path)
		if err == nil || !strings.Contains(err.Error(), "no users table") {
			t.Fatalf("error was %v, want it to say this is not a homeserver database", err)
		}
	})

	t.Run("a missing file", func(t *testing.T) {
		_, err := synapseimport.OpenSQLite(filepath.Join(t.TempDir(), "nowhere.db"))
		if err == nil || !strings.Contains(err.Error(), "no such file") {
			t.Fatalf("error was %v, want the reason the operator can act on", err)
		}
	})
}

func TestSynapseInventoryCountsWhatEachAccountHolds(t *testing.T) {
	source := synapseSource(t, fixtures.Synapse{
		Domain:            "matrix.example.org",
		SchemaVersion:     95,
		DeviceListStream:  1211,
		AccountDataStream: 41414,
		Accounts: []fixtures.SynapseUser{
			{
				Localpart:      "alice",
				PasswordHash:   bcryptCost12,
				Devices:        3,
				DeviceKeys:     2,
				OneTimeKeys:    4,
				FallbackKeys:   2,
				FallbackUsed:   1,
				CrossSigning:   3,
				SignaturesIn:   2,
				BackupVersions: 2,
				BackupSessions: 5,
				AccountData: []string{"m.direct", "m.secret_storage.default_key",
					"m.secret_storage.key.AAA", "m.cross_signing.master", "m.megolm_backup.v1"},
				RoomAccount: []string{"m.fully_read"},
				Pushers:     2,
				PushRules:   3,
				Filters:     8,
				Tokens:      2,
				Threepids:   []string{"alice@example.org"},
			},
			{Localpart: "tokbot", PasswordHash: bcryptCost12, UserType: "bot", Devices: 1},
		},
	})

	accounts, err := source.LocalAccounts()
	if err != nil {
		t.Fatalf("listing accounts: %v", err)
	}
	inventory, err := source.Inventory(accounts)
	if err != nil {
		t.Fatalf("reading the inventory: %v", err)
	}

	alice := inventory.Accounts[0].Counts
	for name, pair := range map[string]struct{ got, want int64 }{
		"devices":             {alice.Devices, 3},
		"device keys":         {alice.DeviceKeys, 2},
		"one-time keys":       {alice.OneTimeKeys, 4},
		"fallback keys":       {alice.FallbackKeys, 2},
		"cross-signing keys":  {alice.CrossSigningKeys, 3},
		"signatures received": {alice.CrossSigningSignedBy, 2},
		"backup versions":     {alice.BackupVersions, 2},
		"backup sessions":     {alice.BackupSessions, 5},
		"account data":        {alice.AccountData, 5},
		"room account data":   {alice.RoomAccountData, 1},
		"push rules":          {alice.PushRules, 3},
		"pushers":             {alice.Pushers, 2},
		"filters":             {alice.Filters, 8},
		"access tokens":       {alice.AccessTokens, 2},
		"contact addresses":   {alice.Threepids, 1},
		"profile":             {alice.Profile, 1},
	} {
		if pair.got != pair.want {
			t.Errorf("%s: got %d, want %d", name, pair.got, pair.want)
		}
	}

	// The secrets are named per account because their absence is the quiet loss: without
	// them a client cannot recover the cross-signing private keys after the move.
	joined := strings.Join(inventory.Accounts[0].Secrets, ",")
	for _, want := range []string{"m.secret_storage.default_key", "m.secret_storage.key.AAA",
		"m.cross_signing.master", "m.megolm_backup.v1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("secrets %q do not name %s", joined, want)
		}
	}
	if len(inventory.Accounts[1].Secrets) != 0 {
		t.Errorf("tokbot should hold no secrets, got %v", inventory.Accounts[1].Secrets)
	}

	concerns := strings.Join(inventory.Accounts[0].Concerns, " | ")
	if !strings.Contains(concerns, "contact address") {
		t.Errorf("alice's concerns should name the dropped contact address, got %q", concerns)
	}
	botConcerns := strings.Join(inventory.Accounts[1].Concerns, " | ")
	if !strings.Contains(botConcerns, "user_type bot") {
		t.Errorf("an account with a user_type should be reported, got %q", botConcerns)
	}

	if !inventory.Streams.DeviceListStreamKnown || inventory.Streams.DeviceListStream != 1211 {
		t.Errorf("device-list position %d (known=%v), want 1211: an importer has to start above it",
			inventory.Streams.DeviceListStream, inventory.Streams.DeviceListStreamKnown)
	}
	if !inventory.Streams.AccountDataKnown || inventory.Streams.AccountData != 41414 {
		t.Errorf("account-data position %d (known=%v), want 41414",
			inventory.Streams.AccountData, inventory.Streams.AccountDataKnown)
	}

	text := report(t, source, accounts)
	for _, want := range []string{
		"contact addresses", // the drop the operator has to be told about
		// The ones that never come. This line used to read "rooms, events and state", which the
		// rooms section (M10) had already contradicted: memberships and current state do come, and
		// the first live preparation run on 2026-12-06 printed `rooms 32, room_state_events 244`
		// beside a drop row claiming rooms were not. The narrow non-goal is the timeline.
		"message history",
		"media",
		"private Olm",
		"user_type bot",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report does not mention %q:\n%s", want, text)
		}
	}
}

func TestSynapseReadsBothSpellingsOfAGeneratorPosition(t *testing.T) {
	// Synapse has called the position column both id and stream_id. The history table can
	// be absent from a source entirely, so these runs pin the generator reading alone: if
	// the position comes back, it came from whichever column the source has.
	for _, column := range []string{"stream_id", "id"} {
		t.Run(column, func(t *testing.T) {
			source := synapseSource(t, fixtures.Synapse{
				Domain:               "matrix.example.org",
				SchemaVersion:        80,
				StreamPositionColumn: column,
				DeviceListStream:     4242,
				AccountDataStream:    99,
				OmitTables:           []string{"device_lists_stream"},
				Accounts:             []fixtures.SynapseUser{{Localpart: "alice", PasswordHash: bcryptCost12}},
			})
			accounts, err := source.LocalAccounts()
			if err != nil {
				t.Fatalf("listing accounts: %v", err)
			}
			inventory, err := source.Inventory(accounts)
			if err != nil {
				t.Fatalf("reading the inventory: %v", err)
			}
			if !inventory.Streams.DeviceListStreamKnown || inventory.Streams.DeviceListStream != 4242 {
				t.Errorf("device-list position %d (known=%v) read from a %s column, want 4242",
					inventory.Streams.DeviceListStream, inventory.Streams.DeviceListStreamKnown, column)
			}
			if !inventory.Streams.AccountDataKnown || inventory.Streams.AccountData != 99 {
				t.Errorf("account-data position %d (known=%v), want 99",
					inventory.Streams.AccountData, inventory.Streams.AccountDataKnown)
			}
		})
	}
}

func TestSynapseSourceMissingTablesCostsASectionNotARun(t *testing.T) {
	// An older Synapse, or one that never had end-to-end encryption: the importer works out
	// what is there instead of failing on what is not.
	source := synapseSource(t, fixtures.Synapse{
		Domain:        "old.example.org",
		SchemaVersion: 80,
		OmitTables: []string{"room_account_data", "pushers", "push_rules", "user_threepids",
			"e2e_room_keys", "e2e_room_keys_versions", "device_lists_stream", "stream_positions",
			"user_filters", "receipts_linearized", "ignored_users", "user_ips", "dehydrated_devices"},
		Accounts: []fixtures.SynapseUser{{Localpart: "carol", PasswordHash: bcryptCost12, Devices: 1}},
	})

	accounts, err := source.LocalAccounts()
	if err != nil {
		t.Fatalf("listing accounts: %v", err)
	}
	inventory, err := source.Inventory(accounts)
	if err != nil {
		t.Fatalf("a missing table should not fail the inventory: %v", err)
	}

	counts := inventory.Accounts[0].Counts
	if counts.Devices != 1 {
		t.Errorf("devices %d, want 1 - that table is there", counts.Devices)
	}
	if counts.Pushers != 0 || counts.BackupSessions != 0 || counts.RoomAccountData != 0 {
		t.Errorf("absent tables should count as nothing, got %+v", counts)
	}
	if inventory.Streams.DeviceListStreamKnown || inventory.Streams.AccountDataKnown {
		t.Errorf("a source with no published positions must say so, got %+v", inventory.Streams)
	}

	text := report(t, source, accounts)
	for _, name := range []string{"pushers", "e2e_room_keys"} {
		if !strings.Contains(text, name) {
			t.Errorf("the table list should name %s as absent:\n%s", name, text)
		}
	}
	if !strings.Contains(text, "absent") {
		t.Errorf("the table list should show what the source does not have:\n%s", text)
	}
}

func TestPasswordKindNamesWithoutCarrying(t *testing.T) {
	for _, pair := range []struct{ hash, want string }{
		{"", "none stored"},
		{"$2b$12$abcdefghij", "bcrypt cost 12"},
		{"$2a$10$abcdefghij", "bcrypt cost 10"},
		{"$argon2id$v=19$m=65536", "argon2 (Lattice cannot verify this yet)"},
		{"!1000:salt$hash", "legacy pbkdf2 (Lattice cannot verify this yet)"},
	} {
		if got := synapseimport.PasswordKind(pair.hash); got != pair.want {
			t.Errorf("hash %q reads %q, want %q", pair.hash, got, pair.want)
		}
	}
}

func TestInventoryRendersForAPersonAndForAScript(t *testing.T) {
	source := synapseSource(t, fixtures.Synapse{
		Domain:           "matrix.example.org",
		SchemaVersion:    95,
		DeviceListStream: 1211,
		Accounts: []fixtures.SynapseUser{{
			Localpart: "alice", PasswordHash: bcryptCost12, Devices: 2, DeviceKeys: 2,
			AccountData: []string{"m.direct"}, BackupVersions: 1, BackupSessions: 3,
		}},
	})
	accounts, err := source.LocalAccounts()
	if err != nil {
		t.Fatalf("listing accounts: %v", err)
	}
	text := report(t, source, accounts)
	for _, want := range []string{
		"DRY RUN",
		"matrix.example.org",
		"alice",
		"device-list position  1211",
		"what stays behind",
		"does not exist yet",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report does not contain %q:\n%s", want, text)
		}
	}

	inventory, err := source.Inventory(accounts)
	if err != nil {
		t.Fatalf("reading the inventory: %v", err)
	}
	var encoded bytes.Buffer
	if err := inventory.WriteJSON(&encoded); err != nil {
		t.Fatalf("encoding: %v", err)
	}
	var readBack struct {
		Source struct {
			Domain        string `json:"domain"`
			SchemaVersion int    `json:"schema_version"`
		} `json:"source"`
		Accounts []struct {
			Localpart string `json:"localpart"`
			Counts    struct {
				BackupSessions int64 `json:"backup_sessions"`
			} `json:"counts"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(encoded.Bytes(), &readBack); err != nil {
		t.Fatalf("the JSON report does not parse: %v", err)
	}
	if readBack.Source.Domain != "matrix.example.org" || readBack.Source.SchemaVersion != 95 {
		t.Errorf("JSON source is %+v", readBack.Source)
	}
	if len(readBack.Accounts) != 1 || readBack.Accounts[0].Counts.BackupSessions != 3 {
		t.Errorf("JSON accounts are %+v, want alice with 3 backed-up sessions", readBack.Accounts)
	}
}
