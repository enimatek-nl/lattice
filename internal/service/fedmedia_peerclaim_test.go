package service

// A peer's media answer names its own content type and file name, and both are stored: the type
// goes into this server's media row and out through the response header of every client that asks
// for the cached content afterwards. So the type has to be a value, not a sentence aimed at the
// header line - and unlike a wire header, JSON can spell CR, LF and NUL inside a string.
//
// Go's own server is measured rather than trusted here: writing a header value containing CR and LF
// does not let a peer start a second header (the bytes come out as spaces) but does put the peer's
// words in our response. This server does not pass them on at all.

import (
	"net/http"
	"strings"
	"testing"
)

func TestAMediaTypeThatSpeaksAsAHeaderIsNotPassedOn(t *testing.T) {
	hostile := "text/plain\r\nX-Hostile: 1"
	// The CR and LF have to arrive as JSON escapes: JSON forbids a literal control character in a
	// string, and this server's parser refuses one. Escaped, they unmarshal into exactly the bytes
	// a header line cannot hold.
	answer := "--B\r\n\r\n" +
		`{"media_type":"text/plain\r\nX-Hostile: 1","upload_name":"kat\r\n.jpg"}` +
		"\r\n--B\r\nContent-Type: image/png\r\n\r\nbytes\r\n--B--\r\n"
	header := http.Header{"Content-Type": []string{"multipart/mixed; boundary=B"}}

	contentType, fileName, body, err := splitMediaMultipart(header, []byte(answer))
	if err != nil {
		t.Fatalf("a complete multipart answer was refused: %v", err)
	}
	if strings.ContainsAny(contentType, "\r\n\x00") || contentType == hostile {
		t.Fatalf("the peer's %q is handed to a caller, and from there to a header and the media row: %q",
			hostile, contentType)
	}
	// The declaration is dropped, so the type comes from the part that carries the content.
	if contentType != "image/png" {
		t.Fatalf("the type came from %q, want the content part's own image/png", contentType)
	}
	if strings.ContainsAny(fileName, "\r\n\x00") {
		t.Fatalf("the peer's file name reaches a Content-Disposition with a control character: %q", fileName)
	}
	if !strings.HasPrefix(fileName, "kat") || !strings.HasSuffix(fileName, ".jpg") {
		t.Fatalf("the name lost more than its control characters: %q", fileName)
	}
	if string(body) != "bytes" {
		t.Fatalf("the content is %q, want bytes", body)
	}
}

func TestAMediaTypeOfNothingUsableIsARefusal(t *testing.T) {
	// Not multipart, and the media type the answer names is not a type but an attempt at a header.
	header := http.Header{"Content-Type": []string{"image/png\x00X-Hostile: 1"}}
	if contentType, _, body, err := splitMediaMultipart(header, []byte("data")); err == nil {
		t.Fatalf("an answer whose only media type is unusable was accepted as %q (%d bytes)", contentType, len(body))
	}
	// The same answer with a plain media type is what the leniency exists for: it still works.
	header = http.Header{"Content-Type": []string{"image/png"}}
	contentType, _, body, err := splitMediaMultipart(header, []byte("data"))
	if err != nil || contentType != "image/png" || string(body) != "data" {
		t.Fatalf("a peer that answers with plain media is no longer passed through: %q, %d bytes, %v",
			contentType, len(body), err)
	}
}
