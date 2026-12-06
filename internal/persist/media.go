package persist

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Where a row's bytes live. Both are readable at the same time, so moving them is a per-row rewrite
// rather than an outage.
const (
	// MediaStorageInline is the Blob column of the row itself. It is the empty string because
	// that is what every row written before a content directory existed already holds.
	MediaStorageInline = ""
	// MediaStorageFile is a file in this server's media directory, named by StorageKey.
	MediaStorageFile = "file"
)

// Media is one piece of content this server serves.
//
// The bytes live in one of two places, and the row says which. Storage is "file" when the payload
// sits in this server's media directory under StorageKey, and empty (or "db") when it still sits in
// the Blob column of this row. Both are readable at the same time, and that is the point: the
// move from one to the other is a per-row rewrite, not an outage, and a server that half-migrated
// is a server that still answers every one of its old mxc URIs.
//
// Why the bytes moved to the filesystem at all: a blob column makes the database the size of the
// conversation, and SQLite does not hand the space back - a delete extends a freelist, and only
// VACUUM shrinks the file, which cannot run with the server writing to it. The counter-argument is
// real too, and is the reason the row keeps the authority rather than the directory: a store that
// lives only in files is a store where rows and bytes can disagree, and the measured example of
// that is the Synapse this server imports from - 3 345 upload rows against 1 057 files. So a row
// is the promise, a file is the substance, and both missing halves are detected and counted rather
// than served as an empty thing.
type Media struct {
	MediaID     string `json:"media_id" gorm:"uniqueIndex:uq_media_scope;size:255"`
	Origin      string `json:"origin" gorm:"uniqueIndex:uq_media_scope;size:255"`
	UserID      string `json:"user_id" gorm:"index;size:255"`
	FileName    string `json:"filename" gorm:"size:255"`
	ContentType string `json:"content_type" gorm:"size:128"`
	Size        int64  `json:"size"`
	// Storage is "file" or "" / "db"; see the type comment. It is indexed because the sweep and
	// the unspool pass both ask for one of the two groups and neither may turn into a full scan of
	// a table that can hold a hundred thousand rows.
	Storage    string `json:"storage,omitempty" gorm:"size:16;index"`
	StorageKey string `json:"storage_key,omitempty" gorm:"size:255"`
	// SHA256 is the hex digest of the bytes as this server holds them. It is what lets a check
	// answer "is this content intact" without reading the content, which is the difference
	// between verifying a media import and copying it twice.
	SHA256 string `json:"sha256,omitempty" gorm:"size:64"`
	Blob   []byte `json:"-" gorm:"type:blob"`

	gorm.Model
}

// MediaRepo is the contract for media storage access.
type MediaRepo interface {
	Create(media *Media) error
	Save(media *Media) error
	Get(origin, mediaID string) (*Media, error)
	Count() (int64, error)
	DeleteReservationsBefore(createdBefore int64) (int64, error)

	// The three reads the content store's housekeeping needs, none of which a download does:
	// the unspool pass wants the rows that still carry their bytes inline, the sweep wants the
	// keys the rows claim so it can tell an orphan from a fresh write, and the health line wants
	// the totals per place the bytes live.

	// InlineRows lists up to limit rows whose bytes are still in the Blob column and which do
	// have bytes: a reservation with neither size nor blob is not content waiting to move, it is
	// an upload that never came, and DeleteReservationsBefore is the one that retires it.
	InlineRows(limit int) ([]*Media, error)
	// InlineTotals counts the same rows and their bytes, for a report that says what a move
	// would carry before it carries it.
	InlineTotals() (rows, bytes int64, err error)
	// ClaimedStorageKeys returns every file name the rows point at. A key is this server's own
	// random string, so a map of them is cheap to hold and it is the only way to tell a file
	// nobody claims from one whose row is still being written.
	ClaimedStorageKeys() (map[string]bool, error)
	// FileRows lists up to limit rows that name a file, for the pass that asks whether the
	// file is still there.
	FileRows(limit int) ([]*Media, error)
	// SetStorage records where a row's bytes live, rewrites the size from what was actually
	// stored, and drops the inline copy. Dropping it is the whole point of the pass, so it is
	// not left to the caller to remember.
	SetStorage(id int64, storage, key, sha256 string, size int64) error
	// StorageTotals counts rows and bytes per storage value, which is the health line an
	// operator reads to see whether the move is done.
	StorageTotals() ([]StorageTotal, error)
}

// StorageTotal is one row of the health line: how many pieces live where, and how much that is.
type StorageTotal struct {
	Storage string `json:"storage"`
	Rows    int64  `json:"rows"`
	Bytes   int64  `json:"bytes"`
}

// MediaRepoImpl is the GORM backed MediaRepo.
type MediaRepoImpl struct {
	db *gorm.DB
}

// Create implements [MediaRepo].
func (r *MediaRepoImpl) Create(media *Media) error {
	return r.db.Create(media).Error
}

// Save implements [MediaRepo]. The (origin, media id) pair identifies the
// content, so saving again fills in a reservation made by POST /create.
func (r *MediaRepoImpl) Save(media *Media) error {
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "media_id"}, {Name: "origin"}},
		// storage, storage_key and sha256 belong in the upsert for the same reason size does:
		// a media import re-saves a row it wrote before, and a save that quietly reset the place
		// the bytes live in would leave a row pointing at a column it no longer fills.
		DoUpdates: clause.AssignmentColumns([]string{
			"user_id", "file_name", "content_type", "size", "blob", "storage", "storage_key",
			"sha256", "updated_at",
		}),
	}).Create(media).Error
}

// Get implements [MediaRepo].
func (r *MediaRepoImpl) Get(origin, mediaID string) (*Media, error) {
	var media Media
	err := r.db.Where("media_id = ? AND origin = ?", mediaID, origin).First(&media).Error
	return &media, err
}

// Count implements [MediaRepo].
func (r *MediaRepoImpl) Count() (int64, error) {
	var n int64
	err := r.db.Model(&Media{}).Count(&n).Error
	return n, err
}

// DeleteReservationsBefore removes media ids that were reserved by
// POST /_matrix/media/v3/create but never received content, when the reservation
// is older than the given Unix millisecond cutoff. A reservation is a row with
// no bytes in it; clients are expected to commit within the window the create
// response advertises, and after that the id is only taking up space.
func (r *MediaRepoImpl) DeleteReservationsBefore(createdBefore int64) (int64, error) {
	result := r.db.Where("size = 0 AND (blob IS NULL OR length(blob) = 0) AND created_at < ?",
		time.UnixMilli(createdBefore)).Unscoped().Delete(&Media{})
	return result.RowsAffected, result.Error
}

// inlinedCondition names the rows whose bytes are inside the row itself.
//
// NULL has to be spelled out. The storage column was added to a table that already held uploads, and
// SQLite gives existing rows a NULL for a new column - not the empty string the Go zero value uses.
// A predicate reading `storage = ”` therefore matches nothing at all on a database that predates the
// column, which is precisely the database `lattice media-unspool` exists for: the operator is told
// "nothing to move" while 9.7 MB sits in the file. NULL and "" are the same answer here, and the old
// spelling "db" is accepted as well because a hand-edited row should not become unreadable.
const inlinedCondition = "(storage IS NULL OR storage = '' OR storage = 'db')"

// InlineRows implements [MediaRepo].
func (r *MediaRepoImpl) InlineRows(limit int) ([]*Media, error) {
	if limit <= 0 {
		limit = 200
	}
	var rows []*Media
	err := r.db.Where(inlinedCondition + " AND size > 0 AND blob IS NOT NULL AND length(blob) > 0").
		Order("id").Limit(limit).Find(&rows).Error
	return rows, err
}

// InlineTotals implements [MediaRepo].
func (r *MediaRepoImpl) InlineTotals() (int64, int64, error) {
	var rows, bytes int64
	err := r.db.Model(&Media{}).
		Where(inlinedCondition+" AND size > 0 AND blob IS NOT NULL AND length(blob) > 0").
		Select("count(*) as rows, coalesce(sum(length(blob)), 0) as bytes").Row().Scan(&rows, &bytes)
	return rows, bytes, err
}

// ClaimedStorageKeys implements [MediaRepo].
func (r *MediaRepoImpl) ClaimedStorageKeys() (map[string]bool, error) {
	var keys []string
	if err := r.db.Model(&Media{}).Where("storage = 'file' AND storage_key <> ''").
		Pluck("storage_key", &keys).Error; err != nil {
		return nil, err
	}
	claimed := make(map[string]bool, len(keys))
	for _, key := range keys {
		claimed[key] = true
	}
	return claimed, nil
}

// FileRows implements [MediaRepo].
func (r *MediaRepoImpl) FileRows(limit int) ([]*Media, error) {
	if limit <= 0 {
		limit = 500
	}
	var rows []*Media
	err := r.db.Select("media_id", "origin", "storage", "storage_key", "sha256", "size", "content_type").
		Where("storage = 'file'").Order("id").Limit(limit).Find(&rows).Error
	return rows, err
}

// SetStorage implements [MediaRepo].
func (r *MediaRepoImpl) SetStorage(id int64, storage, key, sha256 string, size int64) error {
	return r.db.Model(&Media{}).Where("id = ?", id).Updates(map[string]any{
		"storage": storage, "storage_key": key, "sha256": sha256, "size": size,
		// The inline copy goes with the promise that it is no longer the substance.
		"blob": nil, "updated_at": time.Now(),
	}).Error
}

// StorageTotals implements [MediaRepo].
func (r *MediaRepoImpl) StorageTotals() ([]StorageTotal, error) {
	var totals []StorageTotal
	err := r.db.Model(&Media{}).Select(
		"case when storage is null or storage = '' then 'db' else storage end as storage, " +
			"count(*) as rows, coalesce(sum(size), 0) as bytes").
		Group("storage").Order("storage").Scan(&totals).Error
	return totals, err
}

// NewMediaRepo returns the MediaRepo implementation for db.
func NewMediaRepo(db *gorm.DB) MediaRepo {
	return &MediaRepoImpl{db: db}
}
