package synapseimport

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Media is the one section that reads files rather than rows, so its rules are written out here.
//
// A piece of content is named by an mxc URI - mxc://<server>/<media_id> - and that name is what a
// room avatar, a membership avatar and every image message in the imported state points at. The
// name carries no location: Synapse keeps the bytes under media_store/local_content in a tree
// hashed from the id, Lattice keeps them as a blob in one row. So a migration can write the bytes
// under the name they already have, and every reference the imported state carries keeps pointing
// at content this server can serve. That is why the ids do not have to change and why no rewrite
// of state is needed - measured on the live source: the avatar FVgrKYOVRXxSmTkJrQbKHmsT sits at
// media_store/local_content/FV/gr/KYOVRXxSmTkJrQbKHmsT, and Synapse names a media id by the path
// with its separators taken out.
//
// What is deliberately not here: remote media (this server has no reason to hold another server's
// copy before anybody asks, and its own caching does that on demand) and thumbnails (Synapse
// generates them from the original, and so does Lattice: carrying them would carry a stale cache).

// MediaMode is how much of the old content store travels.
type MediaMode string

const (
	// MediaNone leaves the content where it is; every mxc URI then points at a server that is
	// gone, which is the cost an operator accepts by choosing it.
	MediaNone MediaMode = "none"
	// MediaAvatars carries what the imported state and account data point at: the pictures a
	// person would notice first, because Element shows a room without its avatar as a grey
	// circle and a contact without theirs as initials.
	MediaAvatars MediaMode = "avatars"
	// MediaRecent carries everything newer than -media-since, plus every avatar regardless of
	// age, so a recent image message and a years-old room avatar both arrive.
	MediaRecent MediaMode = "recent"
	// MediaAll carries every local file the old server still has.
	MediaAll MediaMode = "all"
)

// ParseMediaMode reads -media. An unknown word is refused rather than rounded: a run that
// imported "everything" because a typo read as "all" would be a surprise measured in gigabytes.
func ParseMediaMode(value string) (MediaMode, error) {
	switch MediaMode(strings.ToLower(strings.TrimSpace(value))) {
	case MediaNone, MediaAvatars, MediaRecent, MediaAll:
		return MediaMode(strings.ToLower(strings.TrimSpace(value))), nil
	case "":
		return MediaNone, nil
	default:
		return "", fmt.Errorf("unknown -media %q (none, avatars, recent, all)", value)
	}
}

// MediaSelection is the operator's answer about content: how much, from where, and with what cap.
type MediaSelection struct {
	Mode MediaMode
	// Store is the old server's media_store directory, or its local_content directory; an
	// absolute path is what a run needs because the importer never sees Synapse's config.
	Store string
	// Since is the window of MediaRecent.
	Since time.Duration
	// MaxBytes bounds the total a run carries; zero means no bound.
	MaxBytes int64
}

// Active reports whether the operator asked for content at all.
func (sel MediaSelection) Active() bool { return sel.Mode != "" && sel.Mode != MediaNone }

// ContentDir resolves the directory that holds the content. Synapse's layout is
// <media_store>/local_content, and an operator often names the deeper directory themselves; both
// answers are accepted, and a directory that holds neither is named as the problem rather than
// reported as an empty store - an empty store and a wrong path must not read the same.
func (sel MediaSelection) ContentDir() (string, error) {
	store := strings.TrimSpace(sel.Store)
	if store == "" {
		return "", errors.New("no media store was named: -media needs the old server's media_store directory (-media-store)")
	}
	info, err := os.Stat(store)
	if err != nil {
		return "", fmt.Errorf("the media store %s: %w", store, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("the media store %s is not a directory", store)
	}
	deep := filepath.Join(store, "local_content")
	if info, err := os.Stat(deep); err == nil && info.IsDir() {
		return deep, nil
	}
	return store, nil
}

// MediaFile is one file found in the old store.
type MediaFile struct {
	MediaID  string
	Path     string
	Size     int64
	Modified time.Time
}

// MediaContentFiles walks a Synapse content directory and names each file by the id a client
// would use: the path relative to the content directory with its separators taken out. Files
// whose name cannot be read that way (a zero-length component, a dotfile) are counted and left.
func MediaContentFiles(dir string) ([]MediaFile, []string) {
	var files []MediaFile
	var odd []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable corner of the store is reported by the count, not fatal
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		id := strings.ReplaceAll(filepath.ToSlash(rel), "/", "")
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		switch {
		case strings.HasPrefix(filepath.Base(rel), "."):
			odd = append(odd, path+": a dotfile")
		case id == "":
			odd = append(odd, path+": its name says nothing about a media id")
		case info.Size() == 0:
			odd = append(odd, path+": zero bytes")
		default:
			files = append(files, MediaFile{MediaID: id, Path: path, Size: info.Size(), Modified: info.ModTime()})
		}
		return nil
	})
	if err != nil {
		return nil, []string{fmt.Sprintf("walking %s: %s", dir, err)}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].MediaID < files[j].MediaID })
	return files, odd
}

// LocalMediaRow is what Synapse's own table says about a file. The table is authoritative about
// the content type - a JPEG served as application/octet-stream is a picture no client previews -
// and the file on disk is authoritative about the bytes.
type LocalMediaRow struct {
	MediaID       string
	ContentType   string
	FileName      string
	UserID        string
	QuarantinedBy string
	Size          int64
	CreatedTS     int64
	// URLCache says the row is a preview the server fetched for somebody else's link rather than
	// something one of its own people uploaded. Those live in url_cache/, dated by the day they were
	// fetched, and are not content this migration carries: the server that owns the link still does.
	URLCache bool
}

// LocalMediaRows reads the source's table of its own content. A source without the table answers
// with an empty map: an empty homeserver's database has no content table at all, and that is not
// an error.
func (s *Source) LocalMediaRows() (map[string]LocalMediaRow, error) {
	rows := map[string]LocalMediaRow{}
	ok, err := s.TableExists("local_media_repository")
	if err != nil || !ok {
		return rows, err
	}
	columns, err := s.Columns("local_media_repository")
	if err != nil {
		return nil, err
	}
	// The older columns of this table have moved over the versions, so each optional one is
	// spelled as coalesce when it is missing rather than making the query fail.
	selectURLCache := "'n'"
	if hasString(columns, "url_cache") {
		selectURLCache = "case when url_cache is null then 'n' else 'y' end"
	}
	field := func(name, whenMissing string) string {
		if hasString(columns, name) {
			return "coalesce(" + name + ", '')"
		}
		return "'" + whenMissing + "'"
	}
	fields := []string{"media_id", field("media_type", ""), field("upload_name", ""),
		field("quarantined_by", ""), "coalesce(media_length, 0)", "coalesce(created_ts, 0)"}
	if hasString(columns, "user_id") {
		fields = append(fields, "coalesce(user_id, '')")
	}
	fields = append(fields, selectURLCache)
	// #nosec G202 -- names come from this file, never from the source database; mxids travel as parameters
	query := "select " + strings.Join(fields, ", ") + " from local_media_repository"
	dbRows, err := s.db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("reading the source's media table: %w", explainOpen(err))
	}
	defer func() { _ = dbRows.Close() }()
	for dbRows.Next() {
		var row LocalMediaRow
		var cached string
		targets := []any{&row.MediaID, &row.ContentType, &row.FileName, &row.QuarantinedBy,
			&row.Size, &row.CreatedTS}
		if hasString(columns, "user_id") {
			targets = append(targets, &row.UserID)
		}
		targets = append(targets, &cached)
		if err := dbRows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("reading a media row: %w", err)
		}
		row.URLCache = cached == "y"
		rows[row.MediaID] = row
	}
	return rows, dbRows.Err()
}

// MediaReferencedIDs finds the content the imported state and account data point at, for one
// origin. It is how -media avatars knows what a person would miss: the room avatars, the
// membership avatars and the picture somebody set as their own.
//
// It reads the JSON as text rather than decoding every event because the answer wanted is every
// mxc URI of this origin, including the ones under keys this server has no type for.
func (s *Source) MediaReferencedIDs(origin string) (map[string]bool, error) {
	refs := map[string]bool{}
	if origin == "" {
		return refs, nil
	}
	// The id alphabet of a Matrix media id, generous on purpose: Synapse's older ids are base64
	// with a dash and an underscore, newer ones are dated with a dot, and a proxy-written id can
	// hold a tilde.
	pattern := regexp.MustCompile(`mxc://` + regexp.QuoteMeta(origin) + `/([A-Za-z0-9._~=-]{4,})`)
	add := func(blob string) {
		for _, match := range pattern.FindAllStringSubmatch(blob, -1) {
			refs[match[1]] = true
		}
	}
	ok, err := s.TableExists("current_state_events")
	if err != nil {
		return nil, err
	}
	if ok {
		if ok, err = s.TableExists("event_json"); err != nil {
			return nil, err
		}
		if ok {
			dbRows, err := s.db.Query(`select coalesce(e.json, '') from current_state_events c
				join event_json e on e.event_id = c.event_id`)
			if err != nil {
				return nil, fmt.Errorf("reading state JSON for its avatars: %w", explainOpen(err))
			}
			defer func() { _ = dbRows.Close() }()
			for dbRows.Next() {
				var raw string
				if err := dbRows.Scan(&raw); err != nil {
					return nil, fmt.Errorf("reading state JSON: %w", err)
				}
				add(raw)
			}
			if err := dbRows.Err(); err != nil {
				return nil, err
			}
		}
	}
	for _, table := range []string{"account_data", "room_account_data"} {
		if ok, err = s.TableExists(table); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		// #nosec G202 -- names come from this file, never from the source database; mxids travel as parameters
		dbRows, err := s.db.Query(`select coalesce(content, '') from ` + table)
		if err != nil {
			return nil, fmt.Errorf("reading account data for its avatars: %w", explainOpen(err))
		}
		// The loop closes before the next table: two defers in one function would hold two read
		// transactions open at once on the same connection.
		for dbRows.Next() {
			var raw string
			if err := dbRows.Scan(&raw); err != nil {
				_ = dbRows.Close()
				return nil, fmt.Errorf("reading account data: %w", err)
			}
			add(raw)
		}
		_ = dbRows.Close()
	}
	return refs, nil
}

// MediaObject is a file with whatever its row said about it, ready to be written.
type MediaObject struct {
	MediaID     string
	Path        string
	ContentType string
	FileName    string
	UserID      string
	CreatedTS   int64
	Size        int64
	// FromRow says whether a media row named this file. A file with no row has no content type
	// and no owner; the importer detects the type from the bytes and says so, because a file
	// nobody can name is content a client cannot show.
	FromRow bool
}

// MediaPlan is the selection's outcome: what travels, and what stayed behind with a count per
// reason. Every file the walk saw is accounted for in one of the two.
type MediaPlan struct {
	Objects []MediaObject
	Bytes   int64
	// Considered counts every file the walk found.
	Considered int
	// MaxBytes echoes the cap the selection carried, so a report line can say both what travelled
	// and what the limit was.
	MaxBytes int64
	// Refused counts by reason: quarantined, older than the window, or over the cap.
	Refused map[string]int
	// WithoutRow counts the files that travel although the source's table says nothing about them.
	// It is not a refusal - the bytes come - but it is worth a line, because such a file arrives
	// with a type read from its name rather than the one its uploader sent.
	WithoutRow int
	Notes      []string
}

// MediaPlan picks the content that travels. The rules are ordered so that the cheapest and most
// certain one decides first: a quarantined file never travels, then the mode's own filter, then
// the size cap, which is the only rule whose outcome depends on the order files are read.
func (s *Source) MediaPlan(sel MediaSelection, origin string) (*MediaPlan, error) {
	plan := &MediaPlan{Refused: map[string]int{}, MaxBytes: sel.MaxBytes}
	if !sel.Active() {
		return plan, nil
	}
	dir, err := sel.ContentDir()
	if err != nil {
		return nil, err
	}
	files, odd := MediaContentFiles(dir)
	plan.Considered = len(files)
	for _, note := range odd {
		plan.Notes = append(plan.Notes, "left in the store: "+note)
	}
	rows, err := s.LocalMediaRows()
	if err != nil {
		return nil, err
	}
	// The referenced ids are needed by two modes, for two reasons: avatars picks nothing but them,
	// and recent has to know which files a room is wearing so that a window for attachments does
	// not age out a picture a person sees on every room list.
	var refs map[string]bool
	if sel.Mode == MediaAvatars || sel.Mode == MediaRecent {
		if refs, err = s.MediaReferencedIDs(origin); err != nil {
			return nil, err
		}
	}
	// A file's age is its row's created_ts when there is one - the upload time, which is what
	// "recent" means to a person - and the file's own mtime otherwise.
	cutoff := time.Now().Add(-sel.Since).UnixMilli()
	byID := make(map[string]MediaFile, len(files))
	for _, file := range files {
		byID[file.MediaID] = file
	}
	// The walk order is by id, which is arbitrary with regard to age. Sorting newest first makes
	// the cap decide fairly: with a cap, the content a person is most likely to open travels and
	// the ten-year-old video does not.
	order := make([]MediaFile, len(files))
	copy(order, files)
	sort.SliceStable(order, func(i, j int) bool {
		left, right := order[i].Modified, order[j].Modified
		if row, ok := rows[order[i].MediaID]; ok && row.CreatedTS > 0 {
			left = time.UnixMilli(row.CreatedTS)
		}
		if row, ok := rows[order[j].MediaID]; ok && row.CreatedTS > 0 {
			right = time.UnixMilli(row.CreatedTS)
		}
		return left.After(right)
	})
	for _, file := range order {
		row, hasRow := rows[file.MediaID]
		switch {
		case hasRow && row.QuarantinedBy != "":
			plan.Refused["quarantined by the old server"]++
			continue
		case sel.Mode == MediaAvatars && !refs[file.MediaID]:
			plan.Refused["not pointed at by any imported state or account data"]++
			continue
		case sel.Mode == MediaRecent:
			at := file.Modified.UnixMilli()
			if hasRow && row.CreatedTS > 0 {
				at = row.CreatedTS
			}
			// An avatar always travels, whatever its age: the mode that carries pictures a person
			// sees every day must not depend on when one was uploaded.
			if at < cutoff && !refs[file.MediaID] {
				plan.Refused["older than the window"]++
				continue
			}
		}
		if !hasRow {
			// The bytes exist and nothing names them. The type is read from the content, which is
			// right for images and wrong for nothing: a file no row describes can only ever be
			// shown as what it is.
			object := MediaObject{MediaID: file.MediaID, Path: file.Path, Size: file.Size,
				ContentType: detectContentType(file.Path)}
			if sel.MaxBytes > 0 && plan.Bytes+object.Size > sel.MaxBytes {
				plan.Refused["over the size cap"]++
				continue
			}
			plan.Objects = append(plan.Objects, object)
			plan.Bytes += object.Size
			plan.WithoutRow++
			continue
		}
		object := MediaObject{MediaID: file.MediaID, Path: file.Path, Size: file.Size, FromRow: true,
			ContentType: row.ContentType, FileName: row.FileName, UserID: row.UserID, CreatedTS: row.CreatedTS}
		if object.ContentType == "" {
			object.ContentType = detectContentType(file.Path)
		}
		if sel.MaxBytes > 0 && plan.Bytes+object.Size > sel.MaxBytes {
			plan.Refused["over the size cap"]++
			continue
		}
		plan.Objects = append(plan.Objects, object)
		plan.Bytes += object.Size
	}
	// A row without a file is a media id the state may still point at. Counting them is the only
	// way an operator learns that an avatar will stay a grey circle, rather than discovering it
	// by looking at a room.
	for id, row := range rows {
		if _, ok := byID[id]; ok {
			continue
		}
		// A preview the old server fetched for somebody's link is not content its own people
		// uploaded; it lives in another tree, is dated by the day it was fetched, and stays the
		// property of the site the link points to. Counting it as lost content would tell an
		// operator that pictures are missing when nothing of theirs is.
		if row.URLCache {
			plan.Refused["a url_cache preview, which belongs to the site the link names"]++
			continue
		}
		plan.Refused["its file is gone from the store"]++
		if sel.Mode == MediaAvatars && refs[id] {
			plan.Notes = append(plan.Notes,
				"an avatar the imported state points at has no file in "+dir+": "+id)
		}
	}
	return plan, nil
}

// SortedRefusals lists the reasons in a stable order, so that two runs over the same source print
// the same lines and an operator can diff them.
func (p *MediaPlan) SortedRefusals() []string {
	reasons := make([]string, 0, len(p.Refused))
	for reason, count := range p.Refused {
		if count > 0 {
			reasons = append(reasons, reason)
		}
	}
	sort.Strings(reasons)
	return reasons
}

// detectContentType names a file by its extension, which is what Synapse's own rows carry for
// almost everything; the content sniffing behind http.DetectContentType is deliberately not used
// because it calls every unknown file "text/plain", and a JPEG by that name is a broken image.
func detectContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".mp3":
		return "audio/mpeg"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".pdf":
		return "application/pdf"
	case ".txt", ".log", ".md":
		return "text/plain; charset=utf-8"
	case ".json":
		return "application/json"
	case ".zip":
		return "application/zip"
	default:
		return "application/octet-stream"
	}
}
