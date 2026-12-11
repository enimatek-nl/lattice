package api

import (
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/enimatek-nl/lattice/internal/auth"
	"github.com/enimatek-nl/lattice/internal/matrix"
)

// handleMediaUpload implements POST /_matrix/media/v3/upload and the PUT form
// used for reserved media IDs.
//
//	@Summary	Upload media
//	@Tags		media
//	@Accept		application/octet-stream
//	@Produce	json
//	@Param		serverName	path	string	false	"Reserved media server name"
//	@Param		mediaId		path	string	false	"Reserved media ID"
//	@Success	200			{object}	map[string]string
//	@Router		/_matrix/media/v3/upload [post]
func (a *App) handleMediaUpload(w http.ResponseWriter, r *http.Request) {
	userID := auth.GetUserID(r)
	filename := queryValue(r, "filename", "")
	contentType := r.Header.Get("Content-Type")

	// The body is handed to the service as a reader. An upload used to be read into a slice first,
	// which made the server's peak memory the size of the largest file a client chose to send and
	// threw all of it away a moment later; the ceiling is enforced by the copy that stores the bytes.
	mediaID := r.PathValue("mediaId")
	var err error
	if mediaID == "" {
		mediaID, err = a.svc.UploadMediaStream(r.Context(), userID, filename, contentType, r.Body)
	} else {
		err = a.svc.UploadToReservedMediaStream(r.Context(), userID, mediaID, filename, contentType, r.Body)
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"content_uri": "mxc://" + a.svc.ServerName() + "/" + mediaID,
	})
}

// handleMediaCreate implements POST /_matrix/media/v3/create.
//
//	@Summary	Reserve a media ID
//	@Tags		media
//	@Accept		json
//	@Produce	json
//	@Success	200	{object}	matrix.Object
//	@Router		/_matrix/media/v3/create [post]
func (a *App) handleMediaCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string `json:"name"`
		Type          string `json:"type"`
		Size          int64  `json:"size"`
		ContentLength int64  `json:"content_length"`
	}
	if err := decodeBody(r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	size := body.Size
	if size == 0 {
		size = body.ContentLength
	}
	reservation, err := a.svc.ReserveMedia(r.Context(), auth.GetUserID(r), body.Name, body.Type, size)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reservation)
}

// handleMediaCommit implements POST /_matrix/media/v3/commit/{serverName}/{mediaId},
// which finishes the async upload flow: create reserves the id, the client PUTs
// the bytes, commit says they are all there.
//
//	@Summary	Commit an uploaded file
//	@Tags		media
//	@Accept		json
//	@Produce	json
//	@Param		serverName	path		string	true	"Media origin"
//	@Param		mediaId		path		string	true	"Media ID"
//	@Param		timeout		query		int		false	"Milliseconds to wait for the upload"
//	@Success	200	{object}	matrix.Object
//	@Router		/_matrix/media/v3/commit/{serverName}/{mediaId} [post]
func (a *App) handleMediaCommit(w http.ResponseWriter, r *http.Request) {
	timeout, err := queryDurationMS(r, "timeout", 0)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.svc.CommitMedia(r.Context(), auth.GetUserID(r), r.PathValue("mediaId"), timeout); err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, matrix.Object{})
}

// handleMediaDownload implements GET /_matrix/media/v3/download/{serverName}/{mediaId} and the
// same path with a trailing file name, plus the authenticated /_matrix/client/v1/media forms.
//
//	@Summary	Download media
//	@Tags		media
//	@Produce	application/octet-stream
//	@Param		serverName	path	string	true	"Media origin"
//	@Param		mediaId		path	string	true	"Media ID"
//	@Success	200			{file}	binary
//	@Router		/_matrix/client/v1/media/download/{serverName}/{mediaId} [get]
//	@Router		/_matrix/media/v3/download/{serverName}/{mediaId} [get]
func (a *App) handleMediaDownload(w http.ResponseWriter, r *http.Request) {
	handle, media, err := a.svc.MediaStream(r.Context(), r.PathValue("serverName"), r.PathValue("mediaId"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	defer func() { _ = handle.Close() }()
	if media.ContentType != "" {
		w.Header().Set("Content-Type", media.ContentType)
	}
	// A download may name the file it wants. The name is a suggestion from whoever asked, not a
	// fact about the content, so it never decides which bytes are served - it only labels them.
	if name := downloadName(r.PathValue("fileName"), media.FileName); name != "" {
		w.Header().Set("Content-Disposition", contentDisposition(name))
	}
	w.Header().Set("Content-Length", strconv.FormatInt(media.Size, 10))
	w.WriteHeader(http.StatusOK)
	// Streaming rather than writing a loaded slice, so a download of a large file costs a buffer
	// and not the file.
	_, _ = io.Copy(w, handle)
}

// downloadName chooses the name a download is labelled with: the one the requester asked for, or
// the one the uploader gave the content. Separators are dropped from the requested name because a
// careless client turns whatever it is handed into a path.
func downloadName(requested, stored string) string {
	if requested == "" {
		return stored
	}
	requested = strings.ReplaceAll(requested, "/", "_")
	return strings.ReplaceAll(requested, "\\", "_")
}

// handleMediaThumbnail implements GET /_matrix/media/v3/thumbnail/{serverName}/{mediaId}.
//
//	@Summary	Download a media thumbnail
//	@Tags		media
//	@Produce	image/png
//	@Success	200	{file}	binary
//	@Router		/_matrix/media/v3/thumbnail/{serverName}/{mediaId} [get]
func (a *App) handleMediaThumbnail(w http.ResponseWriter, r *http.Request) {
	width, err := queryInt(r, "width", 128)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	height, err := queryInt(r, "height", 128)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	data, contentType, err := a.svc.Thumbnail(r.Context(), r.PathValue("serverName"), r.PathValue("mediaId"),
		width, height, queryValue(r, "method", "scale"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// handleMediaConfig implements GET /_matrix/media/v3/config.
//
//	@Summary	Read media limits
//	@Tags		media
//	@Produce	json
//	@Success	200	{object}	matrix.Object
//	@Router		/_matrix/media/v3/config [get]
func (a *App) handleMediaConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.svc.MediaConfig())
}

// handleMediaPreviewURL implements GET /_matrix/media/v3/preview_url: it fetches the page the
// client linked, answers what the page says about itself, and stores the page's picture as this
// server's own content so the client can load it from here.
//
// The endpoint is off unless the operator asked for it, because it is the one place where this
// server goes out to an address a user chose. What that costs, and where the guard sits, is written
// in internal/urlpreview.
func (a *App) handleMediaPreviewURL(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("url")
	if strings.TrimSpace(target) == "" {
		a.writeError(w, r, matrix.ErrMissingParam("url is required"))
		return
	}
	userID := auth.GetUserID(r)
	preview, err := a.previews.Preview(r.Context(), userID, target)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

// readUploadBody reads an upload body, enforcing the configured size limit.
// contentDisposition renders a safe Content-Disposition header.
func contentDisposition(filename string) string {
	return `inline; filename="` + escapeHeader(filename) + `"`
}

// escapeHeader removes characters that would break a HTTP header value.
func escapeHeader(value string) string {
	out := make([]rune, 0, len(value))
	for _, r := range value {
		switch r {
		case '"', '\\', '\n', '\r':
			continue
		default:
			if r < 0x20 {
				continue
			}
			out = append(out, r)
		}
	}
	return string(out)
}
