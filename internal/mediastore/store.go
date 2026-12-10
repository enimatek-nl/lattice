// Package mediastore keeps the payload of a piece of content, in one of two places: inside the row
// that describes it, or in a directory on the filesystem.
//
// The row stays the authority over *what exists*; the store holds the substance. That split is
// deliberate and it comes from a measurement rather than from taste. The Synapse this project imports
// from keeps its content in files and its promises in a table, and the two disagree - 3 345 upload
// rows against 1 057 files, 1 179 MB recorded against 383 MB present. A blob column cannot disagree
// with itself, which is genuinely worth something. What it also does is make the database the size of
// the conversation and never give the space back, because a delete in SQLite extends a freelist and
// only VACUUM shrinks the file, which cannot happen with a server writing to it.
//
// So both stores exist, one row shape serves both, and the two failure modes of a file store are
// watched rather than assumed away: a row whose file has gone answers "not found" and is counted, and
// a file no row claims is swept away once it is older than the window in which a write could still be
// in flight.
//
// The service uses this package for every read and write of content, and so do `lattice
// media-unspool` and the Synapse importer - which is the reason it is a package rather than a few
// unexported types inside the service. Where bytes go has to be one rule, or a takeover writes
// content into a directory the running server never reads.
package mediastore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// ErrTooLarge is what a backend says when the reader held more than the server agreed to
// hold. It is a sentinel rather than a matrix error because the backend is below the API layer and
// the caller is the one that knows which answer a client should get.
var ErrTooLarge = errors.New("content is larger than this server accepts")

// Store holds the payload of a piece of content. The service uses it for every read and write
// of content, and `lattice media-unspool` uses it directly, because moving bytes between the two
// places must go through the same rules that write them there in the first place.
type Store interface {
	// Name says where bytes live, for the health line and the log.
	Name() string
	// Put stores the bytes read from r, never more than limit of them, and returns the columns
	// that describe what was stored. It does not write the row: the caller does, and only after
	// this returned, so a download can never observe a row whose bytes are not there yet.
	Put(r io.Reader, limit int64) (persist.Media, error)
	// Open reads the payload a row names.
	Open(media *persist.Media) (io.ReadCloser, int64, error)
	// Has reports whether the payload a row names is actually present.
	Has(media *persist.Media) bool
	// Bytes returns the whole payload, for the one reader that cannot work any other way:
	// thumbnail scaling needs the decoded image, so it needs all of it.
	Bytes(media *persist.Media) ([]byte, error)
	// Remove forgets bytes whose row could not be written, so that a failed upload leaves no
	// residue for a sweep to guess about.
	Remove(media *persist.Media)
}

// DefaultDir answers where a server keeps content when nobody said: a media directory beside the
// database file. It is the one place the rule is written, because a server and an operator moving
// that server's bytes into place have to arrive at the same directory without talking to each other.
func DefaultDir(databasePath string) string {
	trimmed := strings.TrimSpace(databasePath)
	if trimmed == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(trimmed), "media")
}

// inlineBackend is the original store: the payload in the row's Blob column. It stays because rows
// written before a media directory existed are still here, still referenced by mxc URIs that clients
// have cached for years, and a migration that serves them from the same endpoint while it moves them
// is a migration nobody notices.
type inline struct{}

// Name implements [Store].
func (inline) Name() string { return "db" }

// Put implements [Store].
func (inline) Put(r io.Reader, limit int64) (persist.Media, error) {
	body, err := io.ReadAll(onePastTheCeiling(r, limit))
	if err != nil {
		return persist.Media{}, err
	}
	if int64(len(body)) > limit {
		return persist.Media{}, ErrTooLarge
	}
	sum := sha256.Sum256(body)
	return persist.Media{
		Storage: persist.MediaStorageInline,
		Size:    int64(len(body)),
		SHA256:  hex.EncodeToString(sum[:]),
		Blob:    body,
	}, nil
}

// Open implements [Store].
func (inline) Open(media *persist.Media) (io.ReadCloser, int64, error) {
	return io.NopCloser(bytes.NewReader(media.Blob)), int64(len(media.Blob)), nil
}

// Has implements [Store]. A row with a size and no payload is a reservation - an id minted
// by POST /create whose upload never came - and a reservation is not content.
func (inline) Has(media *persist.Media) bool { return len(media.Blob) > 0 }

// Bytes implements [Store].
func (inline) Bytes(media *persist.Media) ([]byte, error) { return media.Blob, nil }

// Remove implements [Store]: there is nothing outside the row to take away.
func (inline) Remove(*persist.Media) {}

// The two places a row can say its bytes live in.
// fileBackend keeps payloads under a directory, in the layout an operator recognises from Synapse:
// the key split into <dir>/<xx>/<yy>/<rest>. The key is this server's own random string and has
// nothing to do with the media id, so learning an id from a URL does not tell a caller where bytes
// sit on disk, and a name that must never be guessed cannot be one that is published.
type File struct {
	dir string
}

// incomingDir holds a write until it is complete. It is a directory beside the content rather than
// the system temp directory because os.Rename is only atomic within one filesystem, and a rename
// that is not atomic is a half-written file reachable under its final name.
const incomingDir = ".incoming"

// Name implements [Store].
func (f File) Name() string { return "file:" + f.dir }

// Put implements [Store]. The bytes go to a temporary name, are hashed while they are
// copied, and are renamed into place; nothing about the content is visible under its final name
// before the last byte has arrived.
func (f File) Put(r io.Reader, limit int64) (persist.Media, error) {
	if err := os.MkdirAll(filepath.Join(f.dir, incomingDir), 0o700); err != nil {
		return persist.Media{}, err
	}
	key := matrix.NewMediaID()
	temp, err := os.CreateTemp(filepath.Join(f.dir, incomingDir), "part-")
	if err != nil {
		return persist.Media{}, err
	}
	hasher := sha256.New()
	// One byte past the limit is read on purpose: the difference between "exactly the limit" and
	// "one more byte than the limit" is the answer the client has to get, and a reader that stops
	// at the limit cannot tell them apart.
	written, err := io.Copy(io.MultiWriter(temp, hasher), onePastTheCeiling(r, limit))
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(temp.Name())
		return persist.Media{}, err
	}
	if written > limit {
		_ = os.Remove(temp.Name())
		return persist.Media{}, ErrTooLarge
	}
	final := f.path(key)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		_ = os.Remove(temp.Name())
		return persist.Media{}, err
	}
	if err := os.Rename(temp.Name(), final); err != nil {
		_ = os.Remove(temp.Name())
		return persist.Media{}, err
	}
	return persist.Media{
		Storage:    persist.MediaStorageFile,
		StorageKey: key,
		Size:       written,
		SHA256:     hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

// path resolves a key into a file name. The key is generated here, so anything else arriving in a
// row is a corrupted or hand-edited database rather than a path to follow: it is refused rather than
// cleaned, because a reader that "cleans" a traversal is a reader that will be shown a file outside
// the store by a row someone wrote with a text editor.
func (f File) path(key string) string {
	safe := key
	if safe == "" || strings.ContainsAny(safe, `/\..`) {
		return ""
	}
	parts := []string{safe}
	switch {
	case len(safe) > 4:
		parts = []string{safe[:2], safe[2:4], safe[4:]}
	case len(safe) > 2:
		parts = []string{safe[:2], safe[2:]}
	}
	return filepath.Join(append([]string{f.dir}, parts...)...)
}

// Open implements [Store].
func (f File) Open(media *persist.Media) (io.ReadCloser, int64, error) {
	if media.Storage != persist.MediaStorageFile {
		// A row from before this server had a content directory carries its own bytes, and it keeps
		// serving them until `lattice media-unspool` moves them. A server whose media directory was
		// pointed at a database full of old rows would otherwise answer "not found" to every picture
		// the operator already had.
		return io.NopCloser(bytes.NewReader(media.Blob)), int64(len(media.Blob)), nil
	}
	path := f.path(media.StorageKey)
	if path == "" {
		return nil, 0, fs.ErrNotExist
	}
	handle, err := os.Open(path) // #nosec G304 -- path comes from File.path, which refuses to leave the store
	if err != nil {
		return nil, 0, err
	}
	info, err := handle.Stat()
	if err != nil {
		_ = handle.Close()
		return nil, 0, err
	}
	return handle, info.Size(), nil
}

// Has implements [Store].
func (f File) Has(media *persist.Media) bool {
	if media.Storage != persist.MediaStorageFile {
		return len(media.Blob) > 0
	}
	path := f.path(media.StorageKey)
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Bytes implements [Store].
func (f File) Bytes(media *persist.Media) ([]byte, error) {
	handle, _, err := f.Open(media)
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Close() }()
	// The ceiling is the row's own size plus nothing: a file that grew past its row is content
	// this server did not write and is not asked to hand over.
	return io.ReadAll(io.LimitReader(handle, max(media.Size, 0)+1))
}

// Remove implements [Store].
func (f File) Remove(media *persist.Media) {
	path := f.path(media.StorageKey)
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("media: the bytes of %s could not be removed after the row failed: %v", media.MediaID, err)
	}
}

// Sweep is what a pass over the content directory found.
type Sweep struct {
	// Orphans are files no row claims, older than the grace window, and therefore removed.
	Orphans     int
	OrphanBytes int64
	// Missing are rows whose file is gone. They are not repaired - there is nothing to repair
	// them from - they are counted, because the alternative is a client being handed an empty body
	// for a picture that used to be there.
	Missing int
	// Scanned counts the files the walk looked at, so "0 orphans" can be told apart from
	// "nothing was looked at".
	Scanned int
}

// Inline returns the store that keeps payloads in the row's own Blob column: the shape every row
// written before a content directory has, and the shape a deployment keeps when it names none.
func Inline() Store { return inline{} }

// FileStore returns a store that keeps payloads under dir, creating the directory: a server that
// cannot write to its own content path should find out while it is starting, not while somebody is
// mid-upload.
func FileStore(dir string) (File, error) {
	cleaned := filepath.Clean(strings.TrimSpace(dir))
	if cleaned == "." || cleaned == "" {
		return File{}, errors.New("no content directory named")
	}
	if err := os.MkdirAll(cleaned, 0o700); err != nil {
		return File{}, err
	}
	return File{dir: cleaned}, nil
}

// SweepDir removes files no row claims from dir and counts rows whose file is gone.
//
// The grace window is what makes this safe to run in front of traffic: a file is written and renamed
// before its row exists, so a file younger than the window may be an upload in flight rather than
// garbage. An hour is longer than any upload this server accepts and longer than the reservation
// window a client is told it has.
//
// It is exported because `lattice media-unspool -sweep` runs the same pass an operator would otherwise
// only get by restarting the server, and because one rule for "who owns this file" must not exist
// twice.
func SweepDir(dir string, repo persist.MediaRepo, grace time.Duration) (Sweep, error) {
	store, err := FileStore(dir)
	if err != nil {
		return Sweep{}, err
	}
	return sweep(store, repo, grace)
}

func sweep(store File, repo persist.MediaRepo, grace time.Duration) (Sweep, error) {
	result := Sweep{}
	claimed, err := repo.ClaimedStorageKeys()
	if err != nil {
		return result, err
	}
	cutoff := time.Now().Add(-grace)
	err = filepath.WalkDir(store.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return nil
		}
		rel, relErr := filepath.Rel(store.dir, path)
		if relErr != nil {
			return nil
		}
		result.Scanned++
		key := strings.ReplaceAll(filepath.ToSlash(rel), "/", "")
		if strings.HasPrefix(rel, incomingDir) {
			// A part file older than the window is an upload that died between creating it and
			// renaming it. Nothing can reference it.
			if info.ModTime().After(cutoff) {
				return nil
			}
			if removeErr := os.Remove(path); removeErr == nil { // #nosec G122 -- path is this store's own, built by File.path
				result.Orphans++
				result.OrphanBytes += info.Size()
			}
			return nil
		}
		if claimed[key] || info.ModTime().After(cutoff) {
			return nil
		}
		if removeErr := os.Remove(path); removeErr == nil { // #nosec G122 -- path is this store's own, built by File.path
			result.Orphans++
			result.OrphanBytes += info.Size()
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	// The other half: rows that promise bytes this server can no longer produce.
	rows, err := repo.FileRows(5000)
	if err != nil {
		return result, err
	}
	for _, row := range rows {
		if !store.Has(row) {
			result.Missing++
		}
	}
	if result.Orphans > 0 || result.Missing > 0 {
		log.Printf("media: swept %s - %d orphan file(s) removed (%d bytes), %d row(s) whose file is gone",
			store.dir, result.Orphans, result.OrphanBytes, result.Missing)
	}
	return result, nil
}

// onePastTheCeiling hands a copier a reader that stops one byte after the limit, which is the only
// way to tell "exactly the limit" from "one more byte than the limit" - and the difference is the
// answer the client has to get.
//
// The arithmetic is guarded because a caller who means "no ceiling" passes the largest int64, and
// adding one to that wraps to a negative number, which an io.LimitReader reads as "give me nothing".
// A caller asking for no ceiling would otherwise be handed an empty file and a hash of nothing.
func onePastTheCeiling(r io.Reader, limit int64) io.Reader {
	if limit < 0 || limit >= math.MaxInt64-1 {
		return r
	}
	return io.LimitReader(r, limit+1)
}
