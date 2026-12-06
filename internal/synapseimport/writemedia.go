package synapseimport

import (
	"bytes"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/enimatek-nl/lattice/internal/mediastore"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// MediaTally is what a content section did.
type MediaTally struct {
	Written     int
	AlreadyHere int
	Bytes       int64
	// Left counts the rows this server already holds and was told not to overwrite.
	Left    int
	Errors  []string
	Skipped []string
}

// describe is the report line. The bytes are named because the size of a content migration is the
// one thing an operator asks about and cannot see in a count: ten thousand avatars and three videos
// are the same number and not the same run.
func (m *MediaTally) describe() string {
	line := fmt.Sprintf("content: %d piece(s) written (%s), %d already here",
		m.Written, humanBytes(m.Bytes), m.AlreadyHere)
	if m.Left > 0 {
		line += fmt.Sprintf(", %d left alone (-force overwrites)", m.Left)
	}
	return line
}

// humanBytes renders a byte count the way a report reads.
func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// ApplyMedia writes the selected content into this server's store under the ids the old server
// gave it. Nothing is re-encoded and nothing is renamed: the id is the name a client already holds
// in the imported state, so a rewritten id would leave every picture pointing at the old server.
//
// Where the bytes land is the target's content store: a directory when the operator named one, the
// row itself when they did not. The store is the same one the running server reads, which is the
// whole point of writing through it - a takeover that put bytes anywhere else would produce media
// ids that resolve to nothing the server looks at.
//
// A file is read whole, bounded by -media-max. A directory store that could be written per chunk
// would be better on memory; it is not the trade worth making at 383 MB total.
func (t *Target) ApplyMedia(sel MediaSelection) (*MediaTally, error) {
	tally := &MediaTally{}
	if !sel.Active() {
		return tally, nil
	}
	if t.Source == nil {
		return tally, fmt.Errorf("the content section needs the source to be handed to the target")
	}
	// The content store is opened here rather than by the caller because this is the only path that
	// needs it: a report must not create a directory, and a run with -media none must not either.
	content := t.contentStore()
	if content == nil {
		store, err := mediastore.FileStore(t.MediaDir)
		if err != nil {
			return tally, fmt.Errorf("opening the content directory %s: %w", t.MediaDir, err)
		}
		content = store
	}
	plan, err := t.Source.MediaPlan(sel, t.ServerName)
	if err != nil {
		return nil, err
	}
	if plan.WithoutRow > 0 {
		tally.Skipped = append(tally.Skipped, fmt.Sprintf(
			"%d file(s) had no row in the source's media table: their type was read from their name", plan.WithoutRow))
	}
	tally.Skipped = append(tally.Skipped, plan.Notes...)
	// The reasons are sorted so that two runs over the same source print the same lines.
	reasons := make([]string, 0, len(plan.Refused))
	for reason := range plan.Refused {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	for _, reason := range reasons {
		if plan.Refused[reason] > 0 {
			tally.Skipped = append(tally.Skipped,
				fmt.Sprintf("%d file(s) stayed behind: %s", plan.Refused[reason], reason))
		}
	}
	for _, object := range plan.Objects {
		existing, err := t.DB.MediaRepo.Get(t.ServerName, object.MediaID)
		switch {
		case err == nil && existing.Size == object.Size && !t.Force:
			// Same id, same length: this run has carried it before, or this server was given the
			// content another way. Either way a second copy of the bytes buys nothing.
			tally.AlreadyHere++
			continue
		case err == nil && existing.Size != object.Size && !t.Force:
			// The same name holding different bytes is a real disagreement, and the tool that
			// quietly overwrote it would be the one thing an operator could not audit afterwards.
			tally.Left++
			tally.Errors = append(tally.Errors, fmt.Sprintf(
				"%s: this server holds %d bytes under that id and the source has %d; -force replaces it",
				object.MediaID, existing.Size, object.Size))
			continue
		case err != nil && !persist.IsNotFound(err):
			tally.Errors = append(tally.Errors, object.MediaID+": "+err.Error())
			continue
		}
		blob, err := os.ReadFile(object.Path)
		if err != nil {
			tally.Errors = append(tally.Errors, object.MediaID+": reading "+object.Path+": "+err.Error())
			continue
		}
		// The size the row claims is the size of the bytes written, always: a row whose Size and
		// payload disagree is a row the download path treats as an unfinished upload.
		media := &persist.Media{
			MediaID:     object.MediaID,
			Origin:      t.ServerName,
			UserID:      object.UserID,
			FileName:    object.FileName,
			ContentType: object.ContentType,
		}
		stored, err := content.Put(bytes.NewReader(blob), int64(len(blob)))
		if err != nil {
			tally.Errors = append(tally.Errors, object.MediaID+": storing: "+err.Error())
			continue
		}
		media.Size = stored.Size
		media.Storage = stored.Storage
		media.StorageKey = stored.StorageKey
		media.SHA256 = stored.SHA256
		media.Blob = stored.Blob
		if err := t.DB.MediaRepo.Save(media); err != nil {
			// The row is the promise. Without it the file is nobody's, so it is taken back rather
			// than left for a sweep to guess about.
			content.Remove(media)
			tally.Errors = append(tally.Errors, object.MediaID+": "+err.Error())
			continue
		}
		tally.Written++
		tally.Bytes += stored.Size
	}
	return tally, nil
}

// contentStore is the store a target writes content into: the one it was given, or the inline one
// when no content directory was named, which is how every row written before a content directory
// existed looks.
func (t *Target) contentStore() mediastore.Store {
	if strings.TrimSpace(t.MediaDir) == "" {
		return mediastore.Inline()
	}
	return nil
}
