package unit

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/mediastore"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// FuzzContentPathNeverLeavesTheStore points every name a row could carry at the one rule that matters:
// a row may name *content*, it may not name a file.
//
// The store states the rule itself - the key is generated here, so anything else arriving in a row is
// "a corrupted or hand-edited database rather than a path to follow", and it is refused rather than
// cleaned. That is the right call, and it is also a handful of character checks standing between a
// database column and `filepath.Join`. The column is the part an operator can repair with a text
// editor, and `lattice media-unspool` writes it by hand on purpose, so "nobody would" is not a
// boundary. Nothing may be read, reported present, or deleted outside the directory the store was
// opened on.
func FuzzContentPathNeverLeavesTheStore(t *testing.F) {
	root := t.TempDir()
	store, err := mediastore.FileStore(filepath.Join(root, "media"))
	if err != nil {
		t.Fatalf("opening a content directory: %v", err)
	}

	// What a leaking path would find: one level above the store, so a single `..` reaches it, and two
	// levels *inside* it, because the layout splits a key across directories and a `..` that survives
	// one split has to survive the next.
	above := filepath.Join(root, "secret")
	inside := filepath.Join(root, "media", "zz", "deep")
	sentinels := map[string][]byte{
		above:  []byte("content a row was never allowed to name"),
		inside: []byte("content sitting in the layout a split key walks through"),
	}
	for path, body := range sentinels {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("planting %s: %v", path, err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatalf("planting %s: %v", path, err)
		}
	}
	before := fuzzListing(t, root)

	// The seeds are the shapes an editor slips on, not a theory about a parser: the parent reference in
	// each spelling somebody might type, the same thing seen through the layout's own split characters,
	// a name that is nothing but separators, and a name whose second half must never be looked at.
	for _, seed := range []string{
		"", ".", "..", "...", "../secret", "../../secret", "..\\secret", "..%2f..%2fsecret",
		"a/b/c", "/etc/passwd", "zz/deep", "zz/../zz/deep", "secret", "secret/", ".incoming",
		"../../../../../../etc/passwd", "\x00secret", "zz\x00/../deep", " ", "\u00a9\u202e/f",
	} {
		t.Add(seed)
	}

	t.Fuzz(func(t *testing.T, key string) {
		// A row that says its bytes are a file, under a key nobody issued.
		row := &persist.Media{MediaID: "probe", Origin: "test.server", Storage: persist.MediaStorageFile, StorageKey: key}

		// Nothing was ever written under an invented key, so a successful read is itself the finding:
		// the bytes can only have come from a file this store does not own.
		if got, err := store.Bytes(row); err == nil {
			t.Fatalf("storage key %q read %d byte(s) %q - this store holds no content for that name",
				key, len(got), fuzzTrim(got))
		}
		if store.Has(row) {
			t.Fatalf("storage key %q reports content present; nothing was ever written under it", key)
		}

		// Reading politely is the best an attacker gets either way, so the write half gets the same
		// question: a name that reaches outside must not take a file with it.
		store.Remove(row)

		for path, body := range sentinels {
			held, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(held, body) {
				t.Fatalf("storage key %q damaged %s (read err %v)", key, path, err)
			}
		}
		if after := fuzzListing(t, root); !fuzzSame(before, after) {
			t.Fatalf("storage key %q changed the tree: %s", key, fuzzDifference(before, after))
		}
	})
}

// fuzzReporter is what both a test and a fuzz target hand to these helpers: *testing.T and *testing.F
// share the words the helpers need and nothing else.
type fuzzReporter interface {
	Helper()
	Fatalf(format string, args ...any)
}

// fuzzListing names every file under root, relative and sorted, so a change is reportable.
func fuzzListing(t fuzzReporter, root string) []string {
	t.Helper()
	var names []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		t.Fatalf("listing %s: %v", root, err)
	}
	sort.Strings(names)
	return names
}

func fuzzSame(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func fuzzDifference(before, after []string) string {
	seen := make(map[string]bool, len(before))
	for _, name := range before {
		seen[name] = true
	}
	var added []string
	for _, name := range after {
		if !seen[name] {
			added = append(added, "+"+name)
		}
	}
	for _, name := range before {
		found := false
		for _, other := range after {
			if other == name {
				found = true
				break
			}
		}
		if !found {
			added = append(added, "-"+name)
		}
	}
	if len(added) == 0 {
		return "nothing"
	}
	return strings.Join(added, " ")
}

func fuzzTrim(got []byte) string {
	const room = 48
	if len(got) > room {
		return string(got[:room]) + "…"
	}
	return string(got)
}
