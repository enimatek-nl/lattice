package service

// A peer's media answer is a multipart body: a JSON description and the bytes. Both halves belong
// to the peer, and this parses both. What the description names - a media type, an upload name -
// ends up in a response header that *this* server writes to our own users' clients
// (internal/api/media.go sets Content-Type from the type and Content-Disposition from the name), so
// the claim to hold is not "parse without crashing" but "nothing a peer wrote comes out able to
// speak as one of our headers".
//
//   go test ./internal/service -run '^$' -fuzz '^FuzzAPeersMediaAnswerStaysAValue$' -fuzztime=60s
//
// The interesting inputs are the ones where the boundary is missing, empty or repeated, where the
// description is not an object, where the type is a number, and where a type or a name carries the
// characters a header value may not hold - which JSON can spell, so those bytes do arrive.

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"
)

func FuzzAPeersMediaAnswerStaysAValue(f *testing.F) {
	f.Add("multipart/mixed; boundary=X", "--X\r\nContent-Type: application/json\r\n\r\n"+
		`{"media_type":"image/png","upload_name":"kat.jpg"}`+"\r\n--X\r\nContent-Type: image/png\r\n\r\n"+
		"bytes!\r\n--X--\r\n")
	// Not multipart at all: then the answer's own header is the media type.
	f.Add("image/jpeg", "\xff\xd8\xff\xe0 rauwe jpeg")
	// A type and a name carrying what a header value may not contain: this is the shape that
	// matters, because the characters ride inside a JSON string rather than on the wire.
	f.Add("multipart/mixed; boundary=B", "--B\r\n\r\n"+
		`{"media_type":"text/plain\r\nX-Hostile: 1","upload_name":"a\r\nb.jpg"}`+"\r\n--B--\r\n")
	// The same, complete: a description that carries the hostile spelling AND a content part after
	// it, so the answer is not refused and the declared type is what gets handed to a caller.
	f.Add("multipart/mixed; boundary=B", "--B\r\n\r\n"+
		`{"media_type":"text/plain\r\nX-Hostile: 1","upload_name":"a\r\nb.jpg"}`+
		"\r\n--B\r\n\r\ncontent\r\n--B--\r\n")
	// A description that is a list; a type that is a number; a second part that never arrives.
	f.Add("multipart/mixed; boundary=B", "--B\r\n\r\n[1,2,3]\r\n--B--\r\n")
	f.Add("multipart/mixed; boundary=B", "--B\r\n\r\n"+`{"media_type":42}`+"\r\n--B\r\n")
	// An empty boundary, and no header at all.
	f.Add("multipart/mixed; boundary=", "--\r\n{}\r\n")
	f.Add("", "{}")
	// A description past the cap and a boundary repeated until the reader gives up.
	f.Add("multipart/mixed; boundary=B", "--B\r\n\r\n{\"a\":\""+strings.Repeat("y", 4096)+
		"\"}\r\n--B\r\n--B\r\n--B\r\n")

	f.Fuzz(func(t *testing.T, contentTypeHeader, body string) {
		deadline := time.Now().Add(500 * time.Millisecond)
		header := http.Header{}
		if contentTypeHeader != "" {
			header.Set("Content-Type", contentTypeHeader)
		}
		raw := []byte(body)

		mediaType, fileName, part, err := splitMediaMultipart(header, raw)
		if time.Since(deadline) > 0 {
			t.Fatalf("reading a peer's media answer of %d bytes took more than half a second", len(raw))
		}
		// Same answer, same reading - a client must not get a different type per request.
		otherType, otherName, otherPart, otherErr := splitMediaMultipart(header, raw)
		if (err == nil) != (otherErr == nil) || mediaType != otherType || fileName != otherName ||
			!bytes.Equal(part, otherPart) {
			t.Fatalf("the same answer parsed twice differently: (%q,%q,%d,%v) and (%q,%q,%d,%v)",
				mediaType, fileName, len(part), err, otherType, otherName, len(otherPart), otherErr)
		}

		if err != nil {
			// A refusal hands back nothing usable, so a caller cannot read "no answer" as "an
			// answer with empty content".
			if mediaType != "" || fileName != "" || part != nil {
				t.Fatalf("a refused answer still returned type %q name %q %d bytes: %v",
					mediaType, fileName, len(part), err)
			}
			return
		}
		// The content is a piece of what arrived, never something invented or grown.
		if len(part) > 0 && !bytes.Contains(raw, part) {
			t.Fatalf("the content part is not a piece of the answer: %d bytes out of %d", len(part), len(raw))
		}
		// Both strings reach response headers. Nothing a peer chose may end our header line and
		// start another, or slip a NUL into it.
		for name, value := range map[string]string{"media type": mediaType, "upload name": fileName} {
			if i := strings.IndexAny(value, "\r\n\x00"); i >= 0 {
				t.Fatalf("the peer's %s reaches a response header carrying a control character at %d: %q",
					name, i, value)
			}
		}
	})
}
