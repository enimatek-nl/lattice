package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"

	"github.com/enimatek-nl/lattice/internal/federation"
	"github.com/enimatek-nl/lattice/internal/matrix"
	"github.com/enimatek-nl/lattice/internal/persist"
)

// FederationMedia is the media this server hosts, asked for by a peer over the server-server
// API. It is the local read with the origin filled in, because the federation endpoint names
// only the media id: a peer is by definition asking the server whose name is in the mxc URI it
// is holding.
func (s *Service) FederationMedia(ctx context.Context, mediaID string) (*persist.Media, error) {
	return s.Media(ctx, s.serverName, mediaID)
}

// FederationThumbnail is [Service.FederationMedia]'s thumbnail form: the box is given in the
// query, and a peer asking for a thumbnail of somebody else's content is asking the server that
// holds the original.
func (s *Service) FederationThumbnail(ctx context.Context, mediaID string, width, height int, method string) ([]byte, string, error) {
	return s.Thumbnail(ctx, s.serverName, mediaID, width, height, method)
}

// RemoteMedia fetches content this server does not hold from the server its mxc URI names, and
// keeps the copy.
//
// Caching is what makes the client API honest: the specification lets a client ask its own
// server for anybody's content, and a server that refused everything it did not host would push
// every client into talking to every other server - with their access token in the request, in
// front of a server that has no business seeing it.
func (s *Service) RemoteMedia(ctx context.Context, origin, mediaID string) (*persist.Media, error) {
	transport := s.federationTransport()
	if transport == nil {
		return nil, matrix.ErrNotFound("media %s is not hosted here, and this server does not federate", mediaID)
	}
	if !matrix.ValidServerName(origin) {
		return nil, matrix.ErrNotFound("%s is not a server name, so nobody can be asked for %s", origin, mediaID)
	}
	// The peer decides how big its own content is, so this server puts a ceiling on how much of
	// it it is willing to hold in memory rather than agreeing in advance to whatever arrives.
	header, raw, err := askForMedia(ctx, transport, origin, mediaFetchPaths(origin, "download", mediaID, nil), s.MaxUploadSize())
	if err != nil {
		log.Printf("federation: asking %s for the media %s: %v", matrix.LogSafe(origin), matrix.LogSafe(mediaID), err)
		return nil, matrix.ErrNotFound("%s could not be asked for the media %s", origin, mediaID)
	}
	contentType, fileName, body, err := splitMediaMultipart(header, raw)
	if err != nil {
		return nil, matrix.ErrNotFound("%s answered the request for %s in a form this server cannot read", origin, mediaID)
	}
	// The copy a peer handed over goes where this server keeps content, not necessarily into the
	// row: a server that stores content on disk should not hold a cached copy anywhere else.
	stored, err := s.content.Put(bytes.NewReader(body), s.maxUploadSize)
	if err != nil {
		log.Printf("federation: the copy of %s fetched from %s could not be stored: %v", matrix.LogSafe(mediaID), matrix.LogSafe(origin), err)
		return mediaAnswer(mediaID, origin, contentType, fileName, body), nil
	}
	media := &persist.Media{
		MediaID:     mediaID,
		Origin:      origin,
		ContentType: contentType,
		FileName:    fileName,
		Size:        stored.Size,
		Storage:     stored.Storage,
		StorageKey:  stored.StorageKey,
		SHA256:      stored.SHA256,
		Blob:        stored.Blob,
	}
	if err := s.db.MediaRepo.Create(media); err != nil {
		// The row is the promise and the bytes are the substance: without the row the file is
		// nobody's, so it is taken back rather than left for a sweep to reason about. The content
		// stays answerable for this one request from what was fetched, and a peer that asks twice
		// is not owed a second fetch - the next request asks again and probably succeeds.
		s.content.Remove(media)
		log.Printf("federation: the copy of %s fetched from %s could not be stored: %v", matrix.LogSafe(mediaID), matrix.LogSafe(origin), err)
		// The content is still answerable for this one request from what was fetched.
		return mediaAnswer(mediaID, origin, contentType, fileName, body), nil
	}
	return media, nil
}

// mediaAnswer is a row that is answerable for one request but was not stored: it carries its bytes
// inline and no storage marker, which is exactly what the readers of a row already understand.
func mediaAnswer(mediaID, origin, contentType, fileName string, body []byte) *persist.Media {
	return &persist.Media{
		MediaID: mediaID, Origin: origin, ContentType: contentType, FileName: fileName,
		Size: int64(len(body)), Blob: body,
	}
}

// RemoteThumbnail asks the server that holds a piece of content for a thumbnail of it.
//
// The peer's answer is passed on rather than re-made here. Scaling content this server does not
// hold would mean fetching the whole original for every thumbnail request, and the peer has
// already looked at the file once: what it produced is a thumbnail of the same content, which is
// what the client asked for.
func (s *Service) RemoteThumbnail(ctx context.Context, origin, mediaID string, width, height int, method string) ([]byte, string, error) {
	transport := s.federationTransport()
	if transport == nil {
		return nil, "", matrix.ErrNotFound("media %s is not hosted here, and this server does not federate", mediaID)
	}
	if !matrix.ValidServerName(origin) {
		return nil, "", matrix.ErrNotFound("%s is not a server name, so nobody can be asked for %s", origin, mediaID)
	}
	query := url.Values{
		"width":  []string{fmt.Sprintf("%d", width)},
		"height": []string{fmt.Sprintf("%d", height)},
		"method": []string{method},
	}
	header, raw, err := askForMedia(ctx, transport, origin, mediaFetchPaths(origin, "thumbnail", mediaID, query), s.MaxUploadSize())
	if err != nil {
		log.Printf("federation: asking %s for a thumbnail of %s: %v", matrix.LogSafe(origin), matrix.LogSafe(mediaID), err)
		return nil, "", matrix.ErrNotFound("%s could not be asked for a thumbnail of %s", origin, mediaID)
	}
	contentType, _, body, err := splitMediaMultipart(header, raw)
	if err != nil {
		return nil, "", matrix.ErrNotFound("%s answered the thumbnail request for %s in a form this server cannot read", origin, mediaID)
	}
	return body, contentType, nil
}

// splitMediaMultipart reads the two parts a peer's media answer is made of: a JSON description
// and the content itself, in that order, which is what the specification asks for and what every
// server in the wild sends.
//
// An answer that is not multipart at all is accepted as the content with the media type the
// response header names. Servers have sent media that way for years, and a client that is told
// "your peer is badly formed" instead of being shown the picture has lost something either way.
func splitMediaMultipart(header http.Header, raw []byte) (contentType, fileName string, body []byte, err error) {
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" {
		contentType := peerMediaType(header.Get("Content-Type"))
		if contentType == "" {
			return "", "", nil, fmt.Errorf("the answer carries neither a multipart boundary nor a usable media type")
		}
		return contentType, "", raw, nil
	}
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	first, err := reader.NextPart()
	if err != nil {
		return "", "", nil, fmt.Errorf("the description part is missing: %w", err)
	}
	description, err := io.ReadAll(io.LimitReader(first, maxMediaDescription))
	if err != nil {
		return "", "", nil, fmt.Errorf("reading the description part: %w", err)
	}
	_ = first.Close()
	object, err := decodeJSONObject(string(description))
	if err != nil {
		return "", "", nil, fmt.Errorf("the description part is not a JSON object: %w", err)
	}
	// The two endpoints describe their first part differently: a download names media_type and
	// upload_name, a thumbnail names content_type. Reading both spellings is not leniency, it is
	// the fact that they are different endpoints.
	for _, field := range []string{"media_type", "content_type"} {
		if value, ok := object[field].(string); ok {
			// A peer's type is a value, not a header: it is stored in this server's media row and
			// written into the response of every client that asks for the content afterwards.
			if declared := peerMediaType(value); declared != "" {
				contentType = declared
			}
		}
	}
	if value, ok := object["upload_name"].(string); ok {
		fileName = peerName(value)
	}
	second, err := reader.NextPart()
	if err != nil {
		return "", "", nil, fmt.Errorf("the content part is missing: %w", err)
	}
	defer func() { _ = second.Close() }()
	body, err = io.ReadAll(second)
	if err != nil {
		return "", "", nil, fmt.Errorf("reading the content part: %w", err)
	}
	if contentType == "" {
		contentType = peerMediaType(second.Header.Get("Content-Type"))
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return contentType, fileName, body, nil
}

// peerMediaType keeps a media type a peer declared only while it is something this server can write
// into a header of its own. A type carrying a control character is not a type but text aimed at the
// header line: Go's server does not let it start a second header - it turns the CR and LF into
// spaces, measured 2026-12-10 - yet the peer's words still arrive in our response, and here they
// would also be stored and repeated to every client that asks for the cached content. A type that
// cannot be trusted is treated as not declared, which leaves the answer's own header and finally
// application/octet-stream.
func peerMediaType(value string) string {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return value
}

// peerName keeps a file name a peer declared with the characters a header value may not hold taken
// out. The name is worth keeping - it is what a client offers as a save name - and a name with a
// control character in it is either hostile or a mistake, neither of which is a reason to lose it.
func peerName(value string) string {
	out := make([]rune, 0, len(value))
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			continue
		}
		out = append(out, r)
	}
	return string(out)
}

// maxMediaDescription caps the JSON part of a peer's media answer. It describes a file, so a
// kilobyte is already generous, and an answer that spends its first part on something else is
// not a description this server has any use for.
const maxMediaDescription = 4 << 10

// mediaFetchPaths names the places a peer may answer media on, newest first.
//
// The authenticated federation endpoints are where the specification put media, and they name no
// origin: a peer is asked for content by id because the mxc URI the client is holding already says
// whose content it is. The unauthenticated /_matrix/media paths, which carry the origin in the URL,
// are what servers that predate that change answer. Asking only the new one leaves a user looking
// at a broken avatar because the server that hosts it has not caught up, so both are asked.
func mediaFetchPaths(origin, kind, mediaID string, query url.Values) []string {
	if query == nil {
		query = url.Values{}
	}
	suffix := ""
	if encoded := query.Encode(); encoded != "" {
		suffix = "?" + encoded
	}
	id := url.PathEscape(mediaID)
	peer := url.PathEscape(origin)
	return []string{
		"/_matrix/federation/v1/media/" + kind + "/" + id + suffix,
		"/_matrix/media/v3/" + kind + "/" + peer + "/" + id + suffix,
	}
}

// askForMedia walks mediaFetchPaths until a peer answers. Trying the next path after any failure is
// deliberate: a peer without the authenticated endpoint says so in whatever way it knows how -
// M_UNRECOGNIZED, a 404, an error page - and one extra request to a server that truly has no such
// content is cheaper than content that never arrives.
func askForMedia(ctx context.Context, transport *federation.Transport, origin string, paths []string, limit int64) (map[string][]string, []byte, error) {
	var lastErr error
	for _, path := range paths {
		header, raw, err := transport.GetRaw(ctx, origin, path, nil, limit)
		if err == nil {
			return header, raw, nil
		}
		lastErr = err
	}
	return nil, nil, lastErr
}
