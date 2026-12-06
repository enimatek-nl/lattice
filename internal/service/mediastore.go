package service

import (
	"time"

	"github.com/enimatek-nl/lattice/internal/mediastore"
)

// Where the bytes of a piece of content live, and what it costs either way.
//
// The row is the authority over *what exists*; the backend holds the substance. That split is
// deliberate and it comes from a measurement, not from taste: the Synapse this project imports from
// keeps its content in files and its promises in a table, and the two disagree - 3 345 upload rows
// against 1 057 files, 1 179 MB recorded against 383 MB present. A blob column cannot disagree with
// itself, which is genuinely worth something. It also makes the database the size of the
// conversation and never gives the space back, because a delete in SQLite extends a freelist and
// only VACUUM shrinks the file, which cannot happen with a server writing to it.
//
// So both backends exist, one row shape serves both, and the two failure modes of a file store are
// watched rather than assumed away: a row whose file has gone answers "not found" and is counted,
// and a file no row claims is swept away once it is older than the window in which a write could
// still be in flight.

// errContentTooLarge is what the content store says when a payload passes the ceiling. It is the
// service's own error value so that the API can answer with the server's limit; the store reports the
// same condition through [mediastore.ErrTooLarge].
var errContentTooLarge = mediastore.ErrTooLarge

// MediaStore and MediaSweep are the content store and its sweep report, from
// [github.com/enimatek-nl/lattice/internal/mediastore]. They are named here because the service is
// the only writer of content and its operator-facing status talks about them by these names.
type (
	MediaStore = mediastore.Store
	MediaSweep = mediastore.Sweep
)

// DefaultMediaDir is where a server keeps content when nobody said: a media directory beside the
// database. The rule lives in [mediastore.DefaultDir] so that the server, `lattice media-unspool` and
// the Synapse importer cannot each invent their own answer to "where is our content".
func DefaultMediaDir(databasePath string) string { return mediastore.DefaultDir(databasePath) }

// NewFileMediaStore and NewInlineMediaStore are the two places content bytes can live. A deployment
// that names no content directory gets the inline one, which is what every row it already has is.
func NewFileMediaStore(dir string) (MediaStore, error) {
	store, err := mediastore.FileStore(dir)
	if err != nil {
		return nil, err
	}
	return store, nil
}

func NewInlineMediaStore() MediaStore { return mediastore.Inline() }

// sweepContent runs the ownership pass over the content directory. A server that keeps its payloads
// inside its rows has no directory to sweep, and says so by returning nothing rather than pretending.
func (s *Service) sweepContent(grace time.Duration) (MediaSweep, error) {
	if s.mediaDir == "" {
		return MediaSweep{}, nil
	}
	return mediastore.SweepDir(s.mediaDir, s.db.MediaRepo, grace)
}
