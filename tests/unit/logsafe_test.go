package unit

import (
	"strings"
	"testing"

	"github.com/enimatek-nl/lattice/internal/matrix"
)

// A peer chooses the media id, the room id, the path it asks on and the message it gets shown, and
// this server writes some of those into its own log. A newline in a logged value is a new entry to
// journald and to every log shipper, so without this a stranger gets to author log lines carrying
// this server's timestamp and program name.

func TestAPeerValueCannotAuthorALogLine(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"plain text is left alone", "mxc://example.org/abcdefgh", "mxc://example.org/abcdefgh"},
		{"a newline is gone", "abc\r\ndef", "abcdef"},
		{"a lone carriage return is gone", "abc\rdef", "abcdef"},
		{"a tab becomes a space", "abc\tdef", "abc def"},
		{"a NUL is gone", "abc\x00def", "abcdef"},
		{"an escape is gone", "abc\x1b[31mdef", "abc[31mdef"},
		{"an empty value stays empty", "", ""},
	} {
		if got := matrix.LogSafe(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	// A value cannot be both kept whole and longer than the cap: the truncation has to be visible,
	// so an operator reading the line knows the peer said more.
	long := strings.Repeat("x", 4096)
	got := matrix.LogSafe(long)
	if !strings.HasSuffix(got, "…(truncated)") {
		t.Fatalf("a 4096-byte value came back unmarked: %d bytes ending %q", len(got), got[len(got)-20:])
	}
	if len(got) > 220 {
		t.Fatalf("the cap did not cap: %d bytes", len(got))
	}
	// And nothing that comes out can carry a line break, whatever went in.
	for _, in := range []string{"\n", "a\nb", "\r\n\r\n", "x\x00\ry", strings.Repeat("\n", 100)} {
		if strings.ContainsAny(matrix.LogSafe(in), "\r\n") {
			t.Errorf("%q still holds a line break after LogSafe: %q", in, matrix.LogSafe(in))
		}
	}
}
