package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/enimatek-nl/lattice/internal/mediastore"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// The command that moves content out of the database and into a directory, one row at a time.
//
// Why it exists as a command rather than as a start-time rewrite: an operator decides when a few
// hundred megabytes move, and a server that rewrites its own content store on the way up is a server
// whose start time depends on how much it has ever been sent. It also exists because the alternative
// - a bulk script against the table - is where a migration of this kind goes wrong: the bytes and the
// row have to agree at every moment, and the only proof that they do is a hash taken over what was
// written and compared with what was read.
//
// What it does not do is shrink the database file. SQLite does not: a delete extends a freelist, and
// only VACUUM gives the space back, which cannot run while the server writes. The command says what
// is left to do rather than pretending the space came back.

func usageMediaUnspool(out io.Writer) {
	sayText(out, `lattice media-unspool [-db PATH] [-media-path DIR] [-batch N] [-report] [-sweep]

Move the content bytes this server holds inside its database into a directory on the filesystem,
one row at a time, verifying each file's SHA-256 against the bytes it replaced before the row is
rewritten. A row whose file does not verify is left exactly as it was and reported.

  -media-path DIR   where the bytes go; empty means a media directory beside -db, which is the same
                    rule the server itself uses, so the two cannot disagree about where content is
  -batch N          rows per step (default 500); the command loops until nothing is left inline
  -report           say what would move and change nothing
  -sweep            afterwards, remove files no row claims and count rows whose file is gone

Media ids do not change, so no mxc URI in a room, a profile or a client's cache has to.

  lattice media-unspool -report
  podman exec lattice lattice media-unspool -sweep
  stop the server, then: sqlite3 /data/lattice.db 'VACUUM'   # returns the freed pages

The database file does not shrink by itself: SQLite keeps freed pages for reuse, and VACUUM cannot
run while a server is writing to the file.
`)
}

func runMediaUnspool(inv Invocation) error {
	s := &settings{}
	fs := newFlagSet(inv, MediaUnspool, s)
	mediaPath := fs.String("media-path", "", "where the bytes go; empty means a media directory beside -db")
	batch := fs.Int("batch", 500, "rows per step")
	report := fs.Bool("report", false, "say what would move and change nothing")
	sweep := fs.Bool("sweep", false, "afterwards, remove files no row claims and count rows whose file is gone")
	if err := parse(fs, inv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("this command takes no names, got %v", fs.Args())
	}
	dir := *mediaPath
	if dir == "" {
		dir = mediastore.DefaultDir(s.dbPath)
	}
	if dir == "" {
		return errors.New("no content directory can be worked out: name -db, or name -media-path")
	}

	db, _, err := open(*s)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	rows, total, err := db.MediaRepo.InlineTotals()
	if err != nil {
		return fmt.Errorf("counting the content held inside %s: %w", s.dbPath, err)
	}
	say(inv.out, "content in the database: %d piece(s), %s\n", rows, humanBytes(total))
	if rows == 0 {
		sayLine(inv.out, "nothing to move: every row already names a file, or there are no rows.")
	}
	if *report {
		say(inv.out, "would move into %s; the rows keep their media ids, so no mxc URI changes.\n", dir)
		return reportSweep(inv, db, dir, *sweep)
	}
	if rows > 0 {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
		store, err := mediastore.FileStore(dir)
		if err != nil {
			return fmt.Errorf("opening the content directory %s: %w", dir, err)
		}
		moved, bytesMoved, failed, err := unspool(db.MediaRepo, store, *batch)
		if err != nil {
			return err
		}
		say(inv.out, "moved %d piece(s) (%s) into %s\n", moved, humanBytes(bytesMoved), dir)
		if failed > 0 {
			say(inv.out, "%d row(s) were left as they were because the written file did not match; see the lines above\n", failed)
		}
		left, leftBytes, err := db.MediaRepo.InlineTotals()
		if err != nil {
			return err
		}
		if left > 0 {
			say(inv.out, "%d piece(s) (%s) are still inline - rerun the command, or raise -batch\n",
				left, humanBytes(leftBytes))
		}
		if rows > 0 {
			sayLine(inv.out, "")
			sayLine(inv.out, "the database file has not shrunk: SQLite keeps freed pages for reuse. To return them,")
			say(inv.out, "stop the server and run: sqlite3 %s 'VACUUM'\n", s.dbPath)
			sayLine(inv.out, "which is reclaiming the space this command just emptied out of it.")
		}
	}
	return reportSweep(inv, db, dir, *sweep)
}

// unspool moves inline payloads until none is left, verifying every file before its row is rewritten.
func unspool(repo persist.MediaRepo, store mediastore.Store, batch int) (moved, bytesMoved int64, failed int, err error) {
	if batch <= 0 {
		batch = 500
	}
	for {
		rows, err := repo.InlineRows(batch)
		if err != nil {
			return moved, bytesMoved, failed, fmt.Errorf("reading the rows that still hold their bytes: %w", err)
		}
		if len(rows) == 0 {
			return moved, bytesMoved, failed, nil
		}
		for _, row := range rows {
			want := sha256.Sum256(row.Blob)
			stored, putErr := store.Put(bytes.NewReader(row.Blob), math.MaxInt64)
			if putErr != nil {
				failed++
				say(os.Stderr, "%s/%s: the bytes could not be written: %v\n", row.Origin, row.MediaID, putErr)
				continue
			}
			if stored.SHA256 != hex.EncodeToString(want[:]) {
				// The file is not what the row held. Removing it and leaving the row alone is the
				// only answer that keeps the content readable.
				store.Remove(&persist.Media{Storage: persist.MediaStorageFile, StorageKey: stored.StorageKey})
				failed++
				say(os.Stderr, "%s/%s: the file written hashes differently from the row, so the row was left alone\n",
					row.Origin, row.MediaID)
				continue
			}
			if setErr := repo.SetStorage(int64(row.ID), persist.MediaStorageFile, stored.StorageKey, stored.SHA256, stored.Size); setErr != nil {
				store.Remove(&persist.Media{Storage: persist.MediaStorageFile, StorageKey: stored.StorageKey})
				failed++
				say(os.Stderr, "%s/%s: the row could not be rewritten: %v\n", row.Origin, row.MediaID, setErr)
				continue
			}
			moved++
			bytesMoved += stored.Size
		}
		if len(rows) < batch {
			return moved, bytesMoved, failed, nil
		}
	}
}

// reportSweep runs the ownership pass over the content directory when the operator asked for it: a
// file no row claims is garbage from a write that died, and a row whose file is gone is content this
// server has promised and can no longer deliver.
func reportSweep(inv Invocation, db *persist.Database, dir string, enabled bool) error {
	if !enabled {
		sayLine(inv.out, "(-sweep also removes files no row claims and counts rows whose file is gone)")
		return nil
	}
	if _, err := os.Stat(dir); err != nil {
		say(inv.out, "no content directory at %s yet, so there is nothing to sweep\n", dir)
		return nil
	}
	started := time.Now()
	swept, err := mediastore.SweepDir(dir, db.MediaRepo, time.Hour)
	if err != nil {
		return fmt.Errorf("sweeping %s: %w", dir, err)
	}
	say(inv.out, "swept %s in %s: %d file(s) looked at, %d orphan(s) removed (%s), %d row(s) whose file is gone\n",
		dir, time.Since(started).Round(time.Millisecond), swept.Scanned, swept.Orphans,
		humanBytes(swept.OrphanBytes), swept.Missing)
	if swept.Missing > 0 {
		sayLine(inv.out, "those rows answer \"not found\" to a client: the content is gone and this server cannot invent it.")
	}
	return nil
}
