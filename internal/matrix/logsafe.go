package matrix

import "strings"

// maxLoggedLength caps what one outside value may contribute to a log line. A peer can choose its own
// media id, room id, path and error message; without a cap, one request of any size is worth one line
// of journald of the same size, which is a cheap way for a stranger to fill somebody's disk.
const maxLoggedLength = 200

// LogSafe renders a value that came from outside this server so that writing it into the log cannot
// put words in a line this server did not say.
//
// The reason is not decoration. A newline in a logged value is a new entry as far as journald and
// every log shipper are concerned, so a peer that puts `\n` in a media id gets to author lines that
// carry this server's timestamp and program name; a carriage return rewrites the rest of the line for
// anyone reading it in a terminal. Go's HTTP server sanitises header *values* it writes (CR and LF
// become spaces, measured 2026-12-10) but nothing sanitises what this server writes to its own log.
//
// Control characters are removed and the result is capped. Nothing else is touched: a room id with an
// odd character in it should still be recognisable in the line that refuses it, and a log that cannot
// name what it refused is a log that sends an operator to tcpdump.
func LogSafe(value string) string {
	if value == "" {
		return value
	}
	if strings.ContainsAny(value, "\r\n\t\x00\v\f\x1b") {
		out := make([]rune, 0, len(value))
		for _, r := range value {
			switch {
			case r == '\t':
				out = append(out, ' ')
			case r < 0x20 || r == 0x7f:
				continue
			default:
				out = append(out, r)
			}
		}
		value = string(out)
	}
	if len(value) > maxLoggedLength {
		return value[:maxLoggedLength] + "…(truncated)"
	}
	return value
}
