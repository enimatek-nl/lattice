package synapseimport

import (
	"fmt"
	"os"
	"sort"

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
// A file is read whole. That is the trade of this design - Lattice keeps content in its database,
// so the bytes have to pass through memory once - and -media-max is what bounds it.
func (t *Target) ApplyMedia(sel MediaSelection) (*MediaTally, error) {
	tally := &MediaTally{}
	if !sel.Active() {
		return tally, nil
	}
	if t.Source == nil {
		return tally, fmt.Errorf("the content section needs the source to be handed to the target")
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
		// Blob disagree is a row the download path treats as an unfinished upload.
		media := &persist.Media{
			MediaID:     object.MediaID,
			Origin:      t.ServerName,
			UserID:      object.UserID,
			FileName:    object.FileName,
			ContentType: object.ContentType,
			Size:        int64(len(blob)),
			Blob:        blob,
		}
		if err := t.DB.MediaRepo.Save(media); err != nil {
			tally.Errors = append(tally.Errors, object.MediaID+": "+err.Error())
			continue
		}
		tally.Written++
		tally.Bytes += int64(len(blob))
	}
	return tally, nil
}
