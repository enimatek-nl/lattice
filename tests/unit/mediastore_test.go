package unit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/mediastore"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// TestFileStoreWritesTheLayoutItReads pins the three things a content directory is judged on: the
// bytes arrive unchanged, the row's columns describe them, and the file sits where the rule says - so
// that an operator's own `ls`, a backup and the server agree on one shape without anyone reading code.
func TestFileStoreWritesTheLayoutItReads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "content")
	store, err := mediastore.FileStore(dir)
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	body := []byte(strings.Repeat("twenty-seven bytes of nothing much", 30))
	stored, err := store.Put(bytes.NewReader(body), 1<<20)
	if err != nil {
		t.Fatalf("storing: %v", err)
	}
	if stored.Storage != persist.MediaStorageFile {
		t.Errorf("the store says storage %q", stored.Storage)
	}
	if stored.Size != int64(len(body)) {
		t.Errorf("the store claims %d bytes for %d", stored.Size, len(body))
	}
	sum := sha256.Sum256(body)
	if stored.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("hash %q is not of the bytes stored", stored.SHA256)
	}
	if len(stored.StorageKey) < 4 {
		t.Fatalf("storage key %q is too short to split", stored.StorageKey)
	}
	path := filepath.Join(dir, stored.StorageKey[:2], stored.StorageKey[2:4], stored.StorageKey[4:])
	if onDisk, err := os.ReadFile(path); err != nil || !bytes.Equal(onDisk, body) {
		t.Errorf("the bytes are not at %s (err %v)", path, err)
	}

	handle, size, err := store.Open(&persist.Media{
		Storage: persist.MediaStorageFile, StorageKey: stored.StorageKey, Size: stored.Size,
	})
	if err != nil {
		t.Fatalf("opening: %v", err)
	}
	defer func() { _ = handle.Close() }()
	read, err := io.ReadAll(handle)
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	if !bytes.Equal(read, body) || size != int64(len(body)) {
		t.Errorf("read %d of %d bytes (size %d)", len(read), len(body), size)
	}
}

// TestFileStoreRefusesOneBytePastTheCeiling is the difference between a 200 and a 413, and the store
// is where it has to be decided: a caller that stops reading at the limit cannot see that a client
// had more to send.
func TestFileStoreRefusesOneBytePastTheCeiling(t *testing.T) {
	store, err := mediastore.FileStore(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	body := bytes.Repeat([]byte("x"), 100)
	if _, err := store.Put(bytes.NewReader(body), 99); err == nil {
		t.Error("a payload over the ceiling was accepted")
	}
	if _, err := store.Put(bytes.NewReader(body), 100); err != nil {
		t.Errorf("a payload of exactly the ceiling was refused: %v", err)
	}
	// A caller meaning "no ceiling" passes the largest number it has. Adding one to that wraps, and
	// a wrapped limit reads as "no bytes at all" - which is a silent, empty, hashed file.
	stored, err := store.Put(bytes.NewReader(body), math.MaxInt64)
	if err != nil {
		t.Fatalf("a ceiling of MaxInt64 means no ceiling: %v", err)
	}
	if stored.Size != 100 {
		t.Errorf("an uncapped store wrote %d bytes of 100", stored.Size)
	}
}

// TestFileStoreStillReadsRowsThatCarryTheirOwnBytes is the mixed state every real server passes
// through: rows written before a content directory exists keep their payload inside themselves, and
// the server that grew a directory has to keep serving them.
func TestFileStoreStillReadsRowsThatCarryTheirOwnBytes(t *testing.T) {
	store, err := mediastore.FileStore(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	old := &persist.Media{MediaID: "old", Size: 5, Blob: []byte("hello")}
	if !store.Has(old) {
		t.Error("a file store does not see an inline row's bytes, so every pre-directory picture breaks")
	}
	if store.Has(&persist.Media{MediaID: "gone", Size: 5, Storage: persist.MediaStorageFile, StorageKey: "aabbcc"}) {
		t.Error("a file that is not there was reported as present")
	}
}

// TestDefaultDirIsBesideTheDatabase pins the one rule three commands share: the server, the unspool
// command and the importer all arrive at the same directory from the same -db value.
func TestDefaultDirIsBesideTheDatabase(t *testing.T) {
	if got, want := mediastore.DefaultDir("/data/lattice.db"), filepath.Join("/data", "media"); got != want {
		t.Errorf("default content dir is %q, want %q", got, want)
	}
	if got := mediastore.DefaultDir("lattice.db"); got != "media" {
		t.Errorf("a relative database path gives %q, want a directory beside it", got)
	}
	if got := mediastore.DefaultDir(""); got != "" {
		t.Errorf("no database named should mean no default, got %q", got)
	}
}

// TestSweepLeavesAFileItCouldStillBeWaitingFor is the difference between garbage and an upload in
// flight, told apart by age alone.
func TestSweepLeavesAFileItCouldStillBeWaitingFor(t *testing.T) {
	dir := t.TempDir()
	db, err := persist.NewDatabase(filepath.Join(dir, "lattice.db"))
	if err != nil {
		t.Fatalf("opening the database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	media := filepath.Join(dir, "media")
	young := filepath.Join(media, "11", "22", "youngone")
	old := filepath.Join(media, "33", "44", "oldone")
	for _, path := range []string{young, old} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte("bytes"), 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}
	yesterday := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(old, yesterday, yesterday); err != nil {
		t.Fatalf("ageing: %v", err)
	}
	swept, err := mediastore.SweepDir(media, db.MediaRepo, time.Hour)
	if err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	if swept.Scanned != 2 || swept.Orphans != 1 {
		t.Errorf("scanned %d, removed %d: want 2 looked at and 1 removed", swept.Scanned, swept.Orphans)
	}
	if _, err := os.Stat(young); err != nil {
		t.Error("a file one minute old was removed - an upload in flight just lost its bytes")
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the day-old file no row claims is still there")
	}
}
