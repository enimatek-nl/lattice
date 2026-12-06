package compat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enimatek-nl/lattice/internal/api"
	"github.com/enimatek-nl/lattice/internal/cli"
	"github.com/enimatek-nl/lattice/internal/mediastore"
	"github.com/enimatek-nl/lattice/internal/persist"
	"github.com/enimatek-nl/lattice/internal/service"
)

// Where content bytes live. A Lattice row is the authority over *what exists* and the content store
// holds the substance, which is what lets both shapes exist at once: an upload written after a
// content directory was configured lands in a file, an older row keeps its bytes inside itself and
// keeps serving, and `lattice media-unspool` closes the gap when the operator decides.
//
// The tests here are written against the failure each choice is most likely to produce, not against
// the happy path only: a byte that changed on the way in, a file deleted from under a row, a sweep
// that ate a live upload, an import that wrote into a directory no server reads.

// TestContentIsStoredInFilesAndServedByteForByte is the shape of a normal upload once a server has a
// content directory: the row describes the file, the file holds the bytes, and neither the row nor the
// file alone is the whole story.
func TestContentIsStoredInFilesAndServedByteForByte(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	server := NewServerWithDatabase(t, filepath.Join(dir, "lattice.db"), api.Config{},
		service.WithMediaDir(mediaDir))
	alice := server.Register("alice", "w1nter-snow")

	payload := bytes.Repeat([]byte("a picture is worth a thousand rows. "), 400)
	response := server.DoRaw(http.MethodPost, "/_matrix/media/v3/upload?filename=notes.txt",
		alice.Token, "text/plain", payload)
	if response.Status != http.StatusOK {
		t.Fatalf("upload: %d %s", response.Status, response.Raw)
	}
	mediaID := localMediaID(t, server, response.String("content_uri"))

	row, err := server.db.MediaRepo.Get(server.serverName, mediaID)
	if err != nil {
		t.Fatalf("reading the row back: %v", err)
	}
	if row.Storage != persist.MediaStorageFile {
		t.Errorf("the row says its bytes are in %q, not in a file", row.Storage)
	}
	if len(row.Blob) != 0 {
		t.Errorf("the row carries %d bytes of its own on top of the file: the database is meant to stop growing here",
			len(row.Blob))
	}
	if row.Size != int64(len(payload)) {
		t.Errorf("the row claims %d bytes, the upload was %d", row.Size, len(payload))
	}
	sum := sha256.Sum256(payload)
	if row.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("the row's hash is %q, not of the bytes that were sent", row.SHA256)
	}
	if len(row.StorageKey) < 4 {
		t.Fatalf("the row names no file: %q", row.StorageKey)
	}
	// The layout is xx/yy/<rest>, so a directory holding 100 000 files still lists quickly. A flat
	// directory is the shape that makes an operator's own `ls` the slow thing in the deployment.
	path := filepath.Join(mediaDir, row.StorageKey[:2], row.StorageKey[2:4], row.StorageKey[4:])
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the file is not where the layout says (%s): %v", path, err)
	}
	if !bytes.Equal(onDisk, payload) {
		t.Error("the file holds different bytes than the client sent")
	}

	got := server.MustDo(http.MethodGet, "/_matrix/media/v3/download/"+server.serverName+"/"+mediaID,
		"", nil, http.StatusOK)
	if !bytes.Equal(got.Raw, payload) {
		t.Errorf("download served %d bytes of %d", len(got.Raw), len(payload))
	}
	// The length comes from the row and the bytes are streamed, so a client that checks the length
	// before reading must not be told a number that does not match what arrives.
	if want := strconv.FormatInt(int64(len(payload)), 10); got.Headers.Get("Content-Length") != want {
		t.Errorf("Content-Length is %q, the payload is %s bytes", got.Headers.Get("Content-Length"), want)
	}
	if got.Headers.Get("Content-Type") != "text/plain" {
		t.Errorf("the download answers %q, the upload said text/plain", got.Headers.Get("Content-Type"))
	}
}

// TestAFileThatIsGoneIsNotFoundAndCounted is the failure a content directory can have and a blob
// column cannot: the row survives, the file does not. The client has to be told "not found" rather
// than handed an empty body or a retry-me promise, and the operator has to be told in a number,
// because the alternative is learning from a room full of grey circles.
func TestAFileThatIsGoneIsNotFoundAndCounted(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	server := NewServerWithDatabase(t, filepath.Join(dir, "lattice.db"), api.Config{},
		service.WithMediaDir(mediaDir))
	alice := server.Register("alice", "w1nter-snow")

	payload := []byte("the only copy of the holiday photograph")
	uploaded := server.DoRaw(http.MethodPost, "/_matrix/media/v3/upload", alice.Token, "image/jpeg", payload)
	mediaID := localMediaID(t, server, uploaded.String("content_uri"))
	row, err := server.db.MediaRepo.Get(server.serverName, mediaID)
	if err != nil {
		t.Fatalf("reading the row back: %v", err)
	}

	path := filepath.Join(mediaDir, row.StorageKey[:2], row.StorageKey[2:4], row.StorageKey[4:])
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the file to simulate the damage: %v", err)
	}

	response := server.Do(http.MethodGet, "/_matrix/media/v3/download/"+server.serverName+"/"+mediaID, "", nil)
	if response.Status != http.StatusNotFound {
		t.Errorf("content whose file is gone: %d %s, want 404", response.Status, response.Raw)
	}
	if code := response.String("errcode"); code != "M_NOT_FOUND" {
		t.Errorf("a lost file answers %q: a client must be able to tell this from a reservation still waiting", code)
	}
	if status, err := server.svc.MediaStatus(); err != nil || status.MissingNow == 0 {
		t.Errorf("a lost file went uncounted (missing %d, err %v): the operator's only signal is this number",
			status.MissingNow, err)
	}
	// A row that was never uploaded to is a different case and keeps its 504: a client racing its own
	// PUT needs the retry, a client asking for destroyed content does not.
	reserved := server.Do(http.MethodPost, "/_matrix/media/v3/create", alice.Token, map[string]any{"size": 5})
	pending := localMediaID(t, server, reserved.String("content_uri"))
	if resp := server.Do(http.MethodGet, "/_matrix/media/v3/download/"+server.serverName+"/"+pending, "", nil); resp.Status !=
		http.StatusGatewayTimeout {
		t.Errorf("an empty reservation: %d %s, want 504 (the upload may still be coming)", resp.Status, resp.Raw)
	}
}

// localMediaID is the id part of a content_uri this server handed out.
func localMediaID(t *testing.T, server *Server, uri string) string {
	t.Helper()
	prefix := "mxc://" + server.serverName + "/"
	if !strings.HasPrefix(uri, prefix) {
		t.Fatalf("content_uri %q is not one of %s", uri, server.serverName)
	}
	return strings.TrimPrefix(uri, prefix)
}

// TestMixedStorageServesBothShapes is the state every real server is in for a while: rows written
// before a content directory holds its bytes inside itself, rows written after hold a file. One
// server has to serve both, because the alternative is a migration window in which old pictures
// break.
func TestMixedStorageServesBothShapes(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "lattice.db")
	mediaDir := filepath.Join(dir, "media")

	// An old row, written by a server that had no content directory: bytes in the row, storage column
	// empty as it was before that column existed.
	db := openTarget(t, database)
	old := []byte("a screenshot from before the content directory")
	if err := db.MediaRepo.Create(&persist.Media{
		MediaID: "oldrow0000000000000001", Origin: "test.server", UserID: "@alice:test.server",
		FileName: "old.txt", ContentType: "text/plain", Size: int64(len(old)), Blob: old,
	}); err != nil {
		t.Fatalf("writing the old inline row: %v", err)
	}

	server := NewServerWithDatabase(t, database, api.Config{}, service.WithMediaDir(mediaDir))
	alice := server.Register("alice", "w1nter-snow")
	payload := []byte("a screenshot written after it")
	uploaded := server.DoRaw(http.MethodPost, "/_matrix/media/v3/upload", alice.Token, "text/plain", payload)
	newID := localMediaID(t, server, uploaded.String("content_uri"))

	for _, tc := range []struct{ name, id string }{
		{"the row that keeps its bytes inside itself", "oldrow0000000000000001"},
		{"the row that names a file", newID},
	} {
		got := server.MustDo(http.MethodGet, "/_matrix/media/v3/download/test.server/"+tc.id, "", nil, http.StatusOK)
		if len(got.Raw) == 0 {
			t.Errorf("%s served nothing", tc.name)
		}
	}

	// And the row whose bytes are in the row stays in the row: a server starting up does not move
	// content by itself, because an operator decides when a few hundred megabytes move.
	if row, err := db.MediaRepo.Get("test.server", "oldrow0000000000000001"); err != nil ||
		row.Storage != persist.MediaStorageInline || len(row.Blob) == 0 {
		t.Errorf("the inline row was rewritten by a restart (storage %q, %d bytes): the move is a command, not a side effect",
			row.Storage, len(row.Blob))
	}
}

// TestSweepRemovesWhatNoRowClaims is the ownership pass over a content directory. The two answers it
// must not confuse: a file nothing points at is garbage to remove, and a file that is young is
// possibly an upload in flight and must be left alone however unclaimed it looks.
func TestSweepRemovesWhatNoRowClaims(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "lattice.db")
	mediaDir := filepath.Join(dir, "media")
	db := openTarget(t, database)

	// A live row's file, an orphan old enough to be residue, an orphan too young to touch, and a
	// half-written upload's temporary part.
	write := func(rel string, body string, age time.Duration) string {
		t.Helper()
		path := filepath.Join(mediaDir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatalf("ageing %s: %v", path, err)
		}
		return path
	}
	const claimedKey = "abcdeadeadbeef00000000000000000000000000000001"
	live := write(filepath.Join("ab", "cd", claimedKey[4:]), "the content a row points at", 30*24*time.Hour)
	orphan := write(filepath.Join("ff", "ee", "deadbeef00000000000000000000000000000001"),
		"nobody's bytes", 30*24*time.Hour)
	young := write(filepath.Join("11", "22", "young00000000000000000000000000000000001"),
		"an upload that is still arriving", time.Minute)
	partial := write(filepath.Join("incoming", "part-abc123"), "a write that died halfway", 30*24*time.Hour)
	// A row whose file is gone: not repairable, so counted.
	if err := db.MediaRepo.Create(&persist.Media{
		MediaID: "missingfile0000000000001", Origin: "test.server", Size: 12,
		Storage: persist.MediaStorageFile, StorageKey: "9999ffdeadbeef000000000000000000000000001",
	}); err != nil {
		t.Fatalf("writing the row whose file is gone: %v", err)
	}
	if err := db.MediaRepo.Create(&persist.Media{
		MediaID: claimedKey[:20], Origin: "test.server", Size: 30,
		Storage: persist.MediaStorageFile, StorageKey: claimedKey,
	}); err != nil {
		t.Fatalf("writing the live row: %v", err)
	}

	swept, err := mediastore.SweepDir(mediaDir, db.MediaRepo, time.Hour)
	if err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	if swept.Scanned != 4 {
		t.Errorf("the pass looked at %d file(s), not 4: the walk misses part of the tree", swept.Scanned)
	}
	if swept.Orphans != 2 || swept.Missing != 1 {
		t.Errorf("the sweep found %d orphan(s) and %d lost row(s), want 2 and 1", swept.Orphans, swept.Missing)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("the sweep removed the file a row claims: %v", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Error("the orphan no row claims is still there")
	}
	if _, err := os.Stat(young); err != nil {
		t.Errorf("the sweep removed a file younger than its window: an upload in flight just lost its bytes (%v)", err)
	}
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Error("the half-written part file is still there to be swept")
	}
}

// TestMediaUnspoolMovesTheBytesOutOfTheDatabase is the migration of what a server already holds: the
// command has to leave the content readable, under the same media id, with the row emptied and the
// hash agreeing, and it has to say that the database file itself did not shrink.
func TestMediaUnspoolMovesTheBytesOutOfTheDatabase(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "lattice.db")
	mediaDir := filepath.Join(dir, "media")

	first := []byte("the avatar of a room from the days before files")
	second := []byte("a picture somebody sent in a DM in the same era")
	db := openTarget(t, database)
	for _, tc := range []struct {
		id   string
		body []byte
	}{{"inline0000000000000000001", first},
		{"inline0000000000000000002", second}} {
		if err := db.MediaRepo.Create(&persist.Media{
			MediaID: tc.id, Origin: "test.server", UserID: "@alice:test.server", FileName: tc.id,
			ContentType: "text/plain", Size: int64(len(tc.body)), Blob: tc.body,
		}); err != nil {
			t.Fatalf("writing an inline row: %v", err)
		}
	}

	report := operator(t, cli.MediaUnspool, "-db", database, "-sweep")
	for _, want := range []string{"content in the database: 2 piece(s)", "moved 2 piece(s)", "VACUUM"} {
		if !strings.Contains(report, want) {
			t.Errorf("the run did not report %q:\n%s", want, report)
		}
	}

	// The rows: file now, no copy inside, hash of what was there before.
	for _, tc := range []struct {
		id   string
		body []byte
	}{{"inline0000000000000000001", first},
		{"inline0000000000000000002", second}} {
		row, err := db.MediaRepo.Get("test.server", tc.id)
		if err != nil {
			t.Fatalf("%s did not survive its own move: %v", tc.id, err)
		}
		if row.Storage != persist.MediaStorageFile || len(row.Blob) != 0 {
			t.Errorf("%s: storage %q with %d bytes still inside the row", tc.id, row.Storage, len(row.Blob))
		}
		sum := sha256.Sum256(tc.body)
		if row.SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("%s was moved without its hash matching what was moved", tc.id)
		}
		if row.Size != int64(len(tc.body)) {
			t.Errorf("%s: the row now claims %d bytes, it held %d", tc.id, row.Size, len(tc.body))
		}
	}

	// And the visible proof: a server reading the same directory serves the same bytes under the same
	// media id, which is what every room and client cache already holds.
	server := NewServerWithDatabase(t, database, api.Config{}, service.WithMediaDir(mediaDir))
	for _, tc := range []struct {
		id   string
		body []byte
	}{{"inline0000000000000000001", first},
		{"inline0000000000000000002", second}} {
		got := server.MustDo(http.MethodGet, "/_matrix/media/v3/download/test.server/"+tc.id, "", nil, http.StatusOK)
		if !bytes.Equal(got.Raw, tc.body) {
			t.Errorf("%s serves %q after the move", tc.id, got.Raw)
		}
	}

	// A second run has nothing left to do and says so, because the command is how an operator checks
	// whether the job finished.
	again := operator(t, cli.MediaUnspool, "-db", database)
	if !strings.Contains(again, "nothing to move") {
		t.Errorf("a second run had work left to do:\n%s", again)
	}
}

// TestARowThatPredatesTheStorageColumnIsStillMoved is the shape a real upgrade produces: the storage
// column is added to a table that already holds uploads, and SQLite gives the existing rows NULL -
// not the empty string the Go zero value writes. A predicate reading `storage = ”` matches nothing
// against NULL, so the command exists and reports "nothing to move" over 9.7 MB of content. That is
// exactly how a migration quietly fails to happen, so the row is written here the way the migration
// writes it, with the column left out of the INSERT.
func TestARowThatPredatesTheStorageColumnIsStillMoved(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "lattice.db")
	db := openTarget(t, database)
	body := []byte("an upload from before the storage column existed")
	if err := db.GORM().Exec(
		`INSERT INTO media (media_id, origin, user_id, file_name, content_type, size, blob, created_at, updated_at)
		 VALUES ('predates000000000000001', 'test.server', '@alice:test.server', 'old.png', 'image/png', ?, ?, datetime('now'), datetime('now'))`,
		len(body), body).Error; err != nil {
		t.Fatalf("writing a row the way the migration leaves them: %v", err)
	}
	// The column really is NULL, or this test proves nothing.
	var storage *string
	if err := db.GORM().Raw("SELECT storage FROM media WHERE media_id = 'predates000000000000001'").
		Scan(&storage).Error; err != nil {
		t.Fatalf("reading the column back: %v", err)
	}
	if storage != nil {
		t.Fatalf("the fixture row has storage %q, not NULL", *storage)
	}

	rows, bytes, err := db.MediaRepo.InlineTotals()
	if err != nil {
		t.Fatalf("counting: %v", err)
	}
	if rows != 1 || bytes != int64(len(body)) {
		t.Errorf("the row that predates the column is invisible to the report (%d rows, %d bytes): the unspool would say \"nothing to move\"",
			rows, bytes)
	}

	report := operator(t, cli.MediaUnspool, "-db", database)
	if !strings.Contains(report, "moved 1 piece(s)") {
		t.Errorf("the unspool did not move the row:\n%s", report)
	}

	server := NewServerWithDatabase(t, database, api.Config{}, service.WithMediaDir(filepath.Join(dir, "media")))
	got := server.MustDo(http.MethodGet, "/_matrix/media/v3/download/test.server/predates000000000000001",
		"", nil, http.StatusOK)
	if !bytesEqual(got.Raw, body) {
		t.Errorf("the moved row serves %q", got.Raw)
	}
	if totals, err := db.MediaRepo.StorageTotals(); err != nil || len(totals) != 1 ||
		totals[0].Storage != "file" || totals[0].Rows != 1 {
		t.Errorf("the health line does not see the moved row: %+v (err %v)", totals, err)
	}
}

// bytesEqual compares a response body with what was stored.
func bytesEqual(got, want []byte) bool { return string(got) == string(want) }

// TestVacuumGivesTheSpaceBack is the last step of the move, and the one an operator cannot skip by
// accident: emptying the blob column does not shrink the file, because SQLite keeps freed pages for
// reuse. The command has to say the difference out loud, and with -vacuum actually close it - which
// matters on a machine where `sqlite3` is not installed at all, image deployments included.
func TestVacuumGivesTheSpaceBack(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "lattice.db")

	db := openTarget(t, database)
	body := bytes.Repeat([]byte("a photograph is a lot of bytes to keep in a row. "), 400) // ~17 kB
	var ids []string
	for n := 0; n < 40; n++ {
		id := fmt.Sprintf("bulk%021d", n)
		ids = append(ids, id)
		if err := db.MediaRepo.Create(&persist.Media{
			MediaID: id, Origin: "test.server", UserID: "@alice:test.server", FileName: id,
			ContentType: "image/jpeg", Size: int64(len(body)), Blob: body,
		}); err != nil {
			t.Fatalf("writing bulk row %d: %v", n, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing before the move: %v", err)
	}
	full, err := os.Stat(database)
	if err != nil {
		t.Fatalf("sizing the database: %v", err)
	}

	// The move empties the column; the file stays the size it was. That is not a bug to hide, it is
	// what SQLite does, and the run says so.
	moved := operator(t, cli.MediaUnspool, "-db", database)
	if !strings.Contains(moved, "moved 40 piece(s)") || !strings.Contains(moved, "VACUUM") {
		t.Errorf("the run did not both move and tell:\n%s", moved)
	}
	afterMove, err := os.Stat(database)
	if err != nil {
		t.Fatalf("sizing after the move: %v", err)
	}
	if afterMove.Size() < full.Size()/2 {
		t.Errorf("the file shrank on its own (%d to %d): the test no longer proves what VACUUM is for",
			full.Size(), afterMove.Size())
	}

	vacuumed := operator(t, cli.MediaUnspool, "-db", database, "-vacuum")
	if !strings.Contains(vacuumed, "vacuumed") {
		t.Errorf("the run did not report a vacuum:\n%s", vacuumed)
	}
	small, err := os.Stat(database)
	if err != nil {
		t.Fatalf("sizing after the vacuum: %v", err)
	}
	if small.Size() >= afterMove.Size() {
		t.Errorf("the vacuum gave nothing back: %d bytes before, %d after", afterMove.Size(), small.Size())
	}

	// And the content still resolves afterwards, because the whole point is that the bytes moved
	// rather than vanished.
	server := NewServerWithDatabase(t, database, api.Config{}, service.WithMediaDir(filepath.Join(dir, "media")))
	got := server.MustDo(http.MethodGet, "/_matrix/media/v3/download/test.server/"+ids[0],
		"", nil, http.StatusOK)
	if !bytesEqual(got.Raw, body) {
		t.Errorf("after the vacuum the content serves %d bytes instead of %d", len(got.Raw), len(body))
	}
}
