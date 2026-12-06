package service

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// DefaultMaxUploadSize is the media upload limit (10 MiB).
const DefaultMaxUploadSize = 10 * 1024 * 1024

// DefaultMediaReservationWindow is how long a media id minted by
// POST /_matrix/media/v3/create waits for the bytes that were promised for it.
// The specification gives this 24 hours; a shorter window makes abandoned uploads
// (a client that crashed mid-upload) disappear sooner, a longer one keeps a
// client able to resume.
const DefaultMediaReservationWindow = 24 * time.Hour

// MaxUploadSize is the largest upload this server accepts. It is configured
// through the server options.
func (s *Service) MaxUploadSize() int64 { return s.maxUploadSize }

// SetMaxUploadSize configures the upload limit.
func (s *Service) SetMaxUploadSize(size int64) {
	if size > 0 {
		s.maxUploadSize = size
	}
}

// MediaConfig describes the media repository of this homeserver.
func (s *Service) MediaConfig() matrix.Object {
	return matrix.Object{
		"m.upload.size":      s.maxUploadSize,
		"content_repository": "",
	}
}

// UploadMedia stores content and returns its media id.
func (s *Service) UploadMedia(ctx context.Context, userID, filename, contentType string, data []byte) (string, error) {
	return s.UploadMediaStream(ctx, userID, filename, contentType, bytes.NewReader(data))
}

// UploadMediaStream takes the bytes of an upload from a reader rather than as a slice, and that is
// the whole reason it exists: reading an upload into memory to write it into a database row means a
// server's peak memory is the largest file somebody chose to send. The reader is copied to wherever
// this server keeps content - a file, or the row's own column for a server that has no content
// directory - and the row is written last, so a download never sees a promise without substance.
func (s *Service) UploadMediaStream(ctx context.Context, userID, filename, contentType string, r io.Reader) (string, error) {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	stored, err := s.content.Put(r, s.maxUploadSize)
	if err != nil {
		if errors.Is(err, errContentTooLarge) {
			return "", matrix.ErrTooLarge(s.maxUploadSize)
		}
		return "", matrix.ErrInternal(err)
	}
	mediaID := matrix.NewMediaID()
	media := &persist.Media{
		MediaID:     mediaID,
		Origin:      s.serverName,
		UserID:      userID,
		FileName:    filename,
		ContentType: contentType,
		Size:        stored.Size,
		Storage:     stored.Storage,
		StorageKey:  stored.StorageKey,
		SHA256:      stored.SHA256,
		Blob:        stored.Blob,
	}
	if err := s.db.MediaRepo.Create(media); err != nil {
		// The row is the promise and the file is the substance: taking the substance away leaves
		// neither, which is what a sweep should not have to reason about.
		s.content.Remove(media)
		return "", matrix.ErrInternal(err)
	}
	return mediaID, nil
}

// ReserveMedia handles POST /_matrix/media/v3/create, which mints a media id
// and MXC URI before the client uploads the bytes. The response also carries the
// URL to upload to and when the reservation expires, both of which the
// specification asks for: Element and matrix-js-sdk use this async flow for
// every upload, including the room avatar, so a reservation without a promised
// upload URL and deadline is a client left guessing.
func (s *Service) ReserveMedia(ctx context.Context, userID, filename, contentType string, size int64) (matrix.Object, error) {
	if size > s.maxUploadSize {
		return nil, matrix.NewError(matrix.ErrCodeLimit, 413,
			"file too large, maximum "+strconv.FormatInt(s.maxUploadSize, 10)+" bytes")
	}
	// The reservation is a row and nothing else. It deliberately does not touch the content store:
	// writing an empty file per reservation would leave one behind for every client that minted an id
	// and never came back, and a file no upload filled is indistinguishable from an upload of nothing.
	mediaID := matrix.NewMediaID()
	if err := s.db.MediaRepo.Create(&persist.Media{
		MediaID:     mediaID,
		Origin:      s.serverName,
		UserID:      userID,
		FileName:    filename,
		ContentType: contentType,
		Storage:     persist.MediaStorageInline,
	}); err != nil {
		return nil, matrix.ErrInternal(err)
	}
	expires := s.NowMS() + s.reservationWindow.Milliseconds()
	return matrix.Object{
		"content_uri": "mxc://" + s.serverName + "/" + mediaID,
		// The same path the authenticated upload uses: Lattice has no unauthenticated
		// media writes, so a client that follows this URL sends its token like always.
		"upload_url":    "/_matrix/media/v3/upload/" + s.serverName + "/" + mediaID,
		"expires_ms":    s.reservationWindow.Milliseconds(),
		"expires_at_ts": expires,
	}, nil
}

// CommitMedia finishes an async upload: POST /_matrix/media/v3/commit/{server}
// /{mediaId} tells the server the bytes have been sent, and a client that gets
// there first may wait up to timeout for the PUT to arrive.
//
// There is no "uploaded" flag to flip. A media row either holds bytes or it is a
// reservation, so committing means confirming that content arrived; if it has
// not, this waits for it and then reports the reservation as unknown, which is
// also what a download of a content-less media id says.
func (s *Service) CommitMedia(ctx context.Context, userID, mediaID string, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		media, err := s.db.MediaRepo.Get(s.serverName, mediaID)
		switch {
		case err != nil && !persist.IsNotFound(err):
			return matrix.ErrInternal(err)
		case err == nil && s.hasContent(media):
			if media.UserID != "" && media.UserID != userID {
				return matrix.ErrForbidden("media %s belongs to another user", mediaID)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return matrix.ErrNotFound("no content was uploaded for media id %s", mediaID)
		case <-ticker.C:
		}
	}
}

// UploadToReservedMedia stores bytes against a media id created by
// POST /_matrix/media/v3/create. The reservation row is replaced in place, so a
// media id can only receive content once.
func (s *Service) UploadToReservedMedia(ctx context.Context, userID, mediaID, filename, contentType string, data []byte) error {
	if int64(len(data)) > s.maxUploadSize {
		return matrix.NewError(matrix.ErrCodeLimit, 413,
			"file too large, maximum "+strconv.FormatInt(s.maxUploadSize, 10)+" bytes")
	}
	return s.uploadIntoReserved(mediaID, userID, filename, contentType, bytes.NewReader(data))
}

// UploadToReservedMediaStream is the streaming form of [Service.UploadToReservedMedia], which is the
// path every Element upload takes: POST /create mints the id, PUT /upload/{server}/{id} carries the
// bytes.
func (s *Service) UploadToReservedMediaStream(ctx context.Context, userID, mediaID, filename, contentType string, r io.Reader) error {
	return s.uploadIntoReserved(mediaID, userID, filename, contentType, r)
}

// uploadIntoReserved is the one implementation behind both forms. The bytes are put first and the row
// written after, for the same reason the fresh-upload path does it in that order.
func (s *Service) uploadIntoReserved(mediaID, userID, filename, contentType string, r io.Reader) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	existing, err := s.db.MediaRepo.Get(s.serverName, mediaID)
	switch {
	case err != nil && !persist.IsNotFound(err):
		return matrix.ErrInternal(err)
	case err == nil && existing.UserID != "" && existing.UserID != userID:
		return matrix.ErrForbidden("media %s belongs to another user", mediaID)
	case err == nil && s.hasContent(existing):
		// The id already holds content. M_CANNOT_OVERWRITE_MEDIA is the code the
		// specification gives this collision: the media repository never replaces a
		// file, so an id that was used once is permanently taken and a client that
		// reuses one must mint a new id rather than retry. The check belongs here rather
		// than in the byte-taking wrapper, because both ways of handing over bytes have to
		// meet it - the one that skipped it would be the hole a client could write through.
		return matrix.ErrConflict(matrix.ErrCodeCannotOverwrite, "media id %s already has content", mediaID)
	}
	stored, err := s.content.Put(r, s.maxUploadSize)
	if err != nil {
		if errors.Is(err, errContentTooLarge) {
			return matrix.ErrTooLarge(s.maxUploadSize)
		}
		return matrix.ErrInternal(err)
	}
	media := &persist.Media{
		MediaID:     mediaID,
		Origin:      s.serverName,
		UserID:      userID,
		FileName:    filename,
		ContentType: contentType,
		Size:        stored.Size,
		Storage:     stored.Storage,
		StorageKey:  stored.StorageKey,
		SHA256:      stored.SHA256,
		Blob:        stored.Blob,
	}
	if err := s.db.MediaRepo.Save(media); err != nil {
		s.content.Remove(media)
		return matrix.ErrInternal(err)
	}
	return nil
}

// Media returns stored content by origin and media id.
func (s *Service) Media(ctx context.Context, origin, mediaID string) (*persist.Media, error) {
	if mediaID == "" {
		return nil, matrix.ErrNotFound("no such media id")
	}
	if origin != s.serverName {
		// The content belongs to another server, but this one may already hold a copy of it -
		// that is the point of caching. The copy is served without a round trip; only the first
		// ask for a piece of content leaves the building.
		if media, err := s.db.MediaRepo.Get(origin, mediaID); err == nil && s.hasContent(media) {
			return media, nil
		}
		// A client is entitled to ask its own server for anybody's mxc URI - that is what the URI
		// means - so this is answered by fetching from the server the URI names and keeping the
		// copy, rather than telling the client to go introduce itself.
		return s.RemoteMedia(ctx, origin, mediaID)
	}
	media, err := s.db.MediaRepo.Get(origin, mediaID)
	if err != nil {
		if persist.IsNotFound(err) {
			return nil, matrix.ErrNotFound("no such media id")
		}
		return nil, matrix.ErrInternal(err)
	}
	if !s.hasContent(media) {
		if media.Storage == persist.MediaStorageFile {
			// The row names a file and the file is not there. That is not an upload still on its
			// way: it is content this server has promised and can no longer deliver, either because
			// the directory lost the file or because this server was started without the content
			// directory the row was written into. Either way a client retrying changes nothing, so
			// the answer is "not found" and the reason is in the log the hasContent look wrote.
			return nil, matrix.ErrNotFound("no such media id")
		}
		// A media id minted by POST /create whose bytes have not arrived yet. The
		// reservation is real, so the honest answer is "not yet" (504) rather than
		// "does not exist": a client that uploads a room avatar and reads it back is
		// racing its own PUT, and a retry is the only recovery that works.
		return nil, matrix.ErrNotYetUploaded("media %s has no content yet", mediaID)
	}
	return media, nil
}

// Thumbnail scales an image to fit the requested box. method is "scale" or
// "crop". Non-image content yields a not found error, which is how homeservers
// report missing thumbnails.
// hasContent reports whether a row's bytes are here. A row with a size and no substance is either a
// reservation (an id minted by POST /create whose upload never came) or a promise this server can no
// longer keep (the file was deleted from under it). Both are answered "not there", and the second is
// counted, because a content directory that loses files is the failure an operator wants to hear
// about from a number rather than from a room full of broken images.
func (s *Service) hasContent(media *persist.Media) bool {
	// A row claiming no bytes is a reservation: an id minted by POST /create whose upload has not
	// arrived. A content directory makes that an empty file, which is a file and is not content, so
	// the size the row claims decides before the store is asked.
	if media.Size == 0 && len(media.Blob) == 0 {
		return false
	}
	if s.content.Has(media) {
		return true
	}
	seen := s.mediaMissing.Add(1)
	if seen == 1 || seen%100 == 0 {
		if s.mediaDir == "" {
			// The content is very likely sitting on this machine, in a directory this server was
			// never told about. Without this line the operator's only evidence is a wall of grey
			// circles in a client.
			log.Printf("media: row %s/%s names a file, but this server has no content directory; "+
				"start it with -media-path (or LATTICE_MEDIA_PATH) pointing at it (%d such look since this server started)",
				media.Origin, media.MediaID, seen)
		} else {
			log.Printf("media: row %s/%s names the file %s, which is not in %s (%d such look since this server started)",
				media.Origin, media.MediaID, media.StorageKey, s.mediaDir, seen)
		}
	}
	return false
}

// MediaStream returns a reader for content's bytes along with the row that describes them. It is
// what a download should use: a server that hands out a picture by first loading the whole picture
// into a slice has made its memory proportional to the largest file it has ever been asked for.
// MediaStream returns a reader for the content's bytes together with the row that describes them. It
// is what a download should use: a server that hands out a picture by first loading the whole picture
// into a slice has made its memory proportional to the largest file it has ever been asked for.
func (s *Service) MediaStream(ctx context.Context, origin, mediaID string) (io.ReadCloser, *persist.Media, error) {
	media, err := s.Media(ctx, origin, mediaID)
	if err != nil {
		return nil, nil, err
	}
	handle, _, err := s.content.Open(media)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, matrix.ErrNotFound("no such media id")
		}
		return nil, nil, matrix.ErrInternal(err)
	}
	return handle, media, nil
}

// MediaStreamOf is [Service.MediaStream] for a row this server already looked up, which is what the
// federation answer does: it has the row, and it must not read it twice just to get its bytes.
func (s *Service) MediaStreamOf(media *persist.Media) (io.ReadCloser, error) {
	if !s.hasContent(media) {
		return nil, matrix.ErrNotFound("no such media id")
	}
	handle, _, err := s.content.Open(media)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, matrix.ErrNotFound("no such media id")
		}
		return nil, matrix.ErrInternal(err)
	}
	return handle, nil
}

// MediaStatusLine is what an operator is told about the content store: how many pieces live where,
// how many rows promise a file that is not there, and what the start-time sweep removed.
type MediaStatusLine struct {
	Backend    string                 `json:"backend"`
	Directory  string                 `json:"directory,omitempty"`
	Storage    []persist.StorageTotal `json:"storage"`
	MissingNow int64                  `json:"missing_looks_since_start"`
	LastSweep  *MediaSweep            `json:"last_sweep,omitempty"`
}

// MediaStatus answers that line. It reads the table rather than a cached number, because an operator
// asks this question precisely when they do not trust what is remembered.
func (s *Service) MediaStatus() (MediaStatusLine, error) {
	status := MediaStatusLine{
		Backend:    s.content.Name(),
		Directory:  s.mediaDir,
		MissingNow: s.mediaMissing.Load(),
	}
	if swept := s.mediaSweep.Load(); swept != nil {
		value := *swept
		status.LastSweep = &value
	}
	totals, err := s.db.MediaRepo.StorageTotals()
	if err != nil {
		return status, matrix.ErrInternal(err)
	}
	status.Storage = totals
	return status, nil
}

func (s *Service) Thumbnail(ctx context.Context, origin, mediaID string, width, height int, method string) ([]byte, string, error) {
	if origin != s.serverName {
		// Scaling content this server does not hold would mean pulling the whole original down for
		// a picture a few kilobytes wide, so the server that has it is asked and its answer is
		// passed on. A copy already here is scaled here, because the file is on the disk and the
		// peer is not owed a second look at it.
		if media, err := s.db.MediaRepo.Get(origin, mediaID); err == nil && s.hasContent(media) {
			return s.thumbnailOf(media, width, height, method)
		}
		return s.RemoteThumbnail(ctx, origin, mediaID, width, height, method)
	}
	media, err := s.Media(ctx, origin, mediaID)
	if err != nil {
		return nil, "", err
	}
	return s.thumbnailOf(media, width, height, method)
}

// thumbnailOf scales the bytes of a media row. It is separate from the lookup because a
// thumbnail can be made from a copy this server holds of somebody else's content as well as
// from content this server hosts.
func (s *Service) thumbnailOf(media *persist.Media, width, height int, method string) ([]byte, string, error) {
	if width <= 0 || height <= 0 {
		return nil, "", matrix.ErrInvalidParam("width and height must be positive")
	}
	payload, err := s.content.Bytes(media)
	if err != nil {
		return nil, "", matrix.ErrNotFound("no such media id")
	}
	src, _, err := image.Decode(bytes.NewReader(payload))
	if err != nil {
		return nil, "", matrix.ErrNotFound("media %s has no thumbnail", media.MediaID)
	}
	scaled := scaleImage(src, width, height, method == "crop")
	var buf bytes.Buffer
	if err := png.Encode(&buf, scaled); err != nil {
		return nil, "", matrix.ErrInternal(err)
	}
	return buf.Bytes(), "image/png", nil
}

// scaleImage resizes an image with a box filter, cropping or fitting to the
// requested size.
func scaleImage(src image.Image, width, height int, crop bool) image.Image {
	bounds := src.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	targetW, targetH := width, height
	if !crop {
		if srcW >= srcH {
			targetH = srcH * width / srcW
			targetW = width
		} else {
			targetW = srcW * height / srcH
			targetH = height
		}
		if targetW < 1 {
			targetW = 1
		}
		if targetH < 1 {
			targetH = 1
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	for y := 0; y < targetH; y++ {
		for x := 0; x < targetW; x++ {
			srcX := bounds.Min.X + x*srcW/targetW
			srcY := bounds.Min.Y + y*srcH/targetH
			dst.Set(x, y, src.At(srcX, srcY))
		}
	}
	return dst
}

// ParseMediaSize reads the width, height and method query parameters of a
// thumbnail request.
func ParseMediaSize(values map[string]string) (width, height int, method string) {
	width = 320
	height = 240
	method = "scale"
	if value, err := strconv.Atoi(values["width"]); err == nil && value > 0 {
		width = value
	}
	if value, err := strconv.Atoi(values["height"]); err == nil && value > 0 {
		height = value
	}
	if value, ok := values["method"]; ok && value != "" {
		method = value
	}
	return width, height, method
}

// MXC parses an mxc:// URI into origin and media id.
func MXC(uri string) (origin, mediaID string, ok bool) {
	if !strings.HasPrefix(uri, "mxc://") {
		return "", "", false
	}
	rest := strings.TrimPrefix(uri, "mxc://")
	origin, mediaID, found := strings.Cut(rest, "/")
	if !found || origin == "" || mediaID == "" {
		return "", "", false
	}
	return origin, mediaID, true
}
