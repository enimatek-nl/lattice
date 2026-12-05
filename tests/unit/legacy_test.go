package unit

import (
	"os"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/service"
)

// TestTheLegacyLedgerCanBeHeldAgainstTheCode is what keeps docs/LEGACY.md honest.
//
// A ledger nobody can check becomes a list of stories, and the story a compatibility reading needs
// most is the one that says where it lives and what would have to change before it goes. So the
// shape is pinned here: every row names its code, that code exists, and every row says why, what the
// exit is, and whose change the exit waits for. A row that cannot answer "how would you know it
// stopped happening" is not a row an operator can chase an upstream fix with.
func TestTheLegacyLedgerCanBeHeldAgainstTheCode(t *testing.T) {
	rows := service.LegacyAudit()
	if len(rows) == 0 {
		t.Fatal("the ledger is empty, which either means nothing non-specification is accepted - verify that - or the audit was emptied by mistake")
	}
	seen := map[string]bool{}
	counted := 0
	for _, row := range rows {
		if row.ID == "" || seen[row.ID] {
			t.Errorf("row id %q is empty or used twice; ids are how a row is quoted in a merge request", row.ID)
		}
		seen[row.ID] = true
		for name, value := range map[string]string{
			"kind":  row.Kind,
			"what":  row.What,
			"added": row.Added,
			"code":  row.Code,
			"why":   row.Why,
			"exit":  row.Exit,
			"chase": row.Chase,
		} {
			if strings.TrimSpace(value) == "" {
				t.Errorf("row %s names no %s", row.ID, name)
			}
		}
		if row.Kind != "legacy" && row.Kind != "unstable" && row.Kind != "interop" {
			t.Errorf("row %s has kind %q, which is neither legacy, unstable nor interop", row.ID, row.Kind)
		}
		if _, err := os.Stat("../../" + row.Code); err != nil {
			t.Errorf("row %s points at %s, which is not in the repository: the ledger is stale or the code moved", row.ID, row.Code)
		}
		// The exit has to be an action, not a wish: it names something that ends.
		if !strings.Contains(row.Exit, "drop") && !strings.Contains(row.Exit, "delete") &&
			!strings.Contains(row.Exit, "retire") && !strings.Contains(row.Exit, "corrected") {
			t.Errorf("row %s states an exit nobody could act on: %s", row.ID, row.Exit)
		}
		if row.Uses >= 0 {
			counted++
		}
	}
	if counted == 0 {
		t.Error("no row counts its own use, so no row can be dropped on evidence")
	}
}
