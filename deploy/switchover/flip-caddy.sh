#!/usr/bin/env bash
# The flip of docs/SWITCHOVER.md phase B, as one deliberate step: point matrix.enimatek.nl at the
# Lattice instance, hand the two /.well-known/matrix/* answers back to the homeserver, apply it in
# Caddy, and read the public name back.
#
#   ./flip-caddy.sh            says what it would change and stops
#   ./flip-caddy.sh --yes      does it
#
# phase-b.sh calls this at the end of a freeze-and-import run; it is also the whole of what to do when
# the import already happened and only the name has to move. It is rerunnable: the port line is only
# rewritten when it still names Synapse, and the well-known matcher is only added when it is missing.
#
# It backs the Caddyfile up to $DIR first, and rollback.sh restores a backup - which is enough for
# Synapse too, because its well-known came from the same file.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DIR=${DIR:-"$HOME/switch"}
CADDYFILE=${CADDYFILE:-"$HOME/iac/caddy/Caddyfile"}
CONTAINER=${CONTAINER:-lattice-enimatek}
DOMAIN=${DOMAIN:-matrix.enimatek.nl}
PORT=${PORT:-8010}
STAMP=$(date -u +%Y%m%dT%H%M%SZ)

# Two things that bit us on 2026-12-06, both recorded in docs/FINDINGS.md:
#
#   1. a substitution written with the literal line `reverse_proxy /_matrix/* 127.0.0.1:8008` matched
#      nothing, because `*` in a pattern is a quantifier and not a star - the command exited 0 and the
#      flip reloaded Caddy still pointing at Synapse ("dial tcp 127.0.0.1:8008: connection refused" in
#      its error log while the file on disk was already right). So: a pattern that escapes the star, and
#      a check afterwards that the wanted line is really in the file.
#
#   2. `caddy reload` on this box reports success and does not apply the new config. The running config
#      kept serving the old upstream until the container was restarted. So the reload is attempted and
#      the restart is what is trusted - one second of blank for every site behind this proxy.
FROM_PORT=8008
WANT_MATRIX="reverse_proxy /_matrix/* 127.0.0.1:$PORT"
WANT_KNOWN="reverse_proxy /.well-known/matrix/* 127.0.0.1:$PORT"

fail() {
	echo
	echo "STOPPED: $1"
	echo "   $HERE/rollback.sh puts the name back on Synapse."
	exit 1
}

if [[ "${1:-}" != "--yes" ]]; then
	grep -n "reverse_proxy /_matrix" "$CADDYFILE" || echo "   no /_matrix/* proxy line found"
	echo "   static well-known handle blocks: $(grep -c 'handle /\.well-known/matrix/' "$CADDYFILE")"
	echo "nothing changed; run with --yes to serve $DOMAIN from 127.0.0.1:$PORT"
	exit 0
fi

echo "== 1. the port: from Synapse to the instance"
cp "$CADDYFILE" "$DIR/Caddyfile.bak.$STAMP"
echo "   backup: $DIR/Caddyfile.bak.$STAMP"

if grep -qF "127.0.0.1:$PORT" "$CADDYFILE"; then
	echo "   already at 127.0.0.1:$PORT"
else
	grep -qF "127.0.0.1:$FROM_PORT" "$CADDYFILE" ||
		fail "no proxy to 127.0.0.1:$FROM_PORT in $CADDYFILE - it is either already flipped or the file moved"
	sed -i -E "s|(reverse_proxy[[:space:]]+/_matrix/\\*[[:space:]]+127\\.0\\.0\\.1:)$FROM_PORT|\\1$PORT|" "$CADDYFILE"
	grep -qF "127.0.0.1:$PORT" "$CADDYFILE" ||
		fail "the substitution did not write 127.0.0.1:$PORT into $CADDYFILE - nothing was reloaded"
	echo "   /_matrix/* now proxies to 127.0.0.1:$PORT"
fi

# Lattice answers /.well-known/matrix/client and /.well-known/matrix/server itself - the client one from
# -base-url plus both MSC4143 transport spellings, the server one as <server_name>:443, both with the CORS
# header a browser needs (measured on lattice.cybertim.net). Two consequences, done in one pass:
#
#   - the static `handle` blocks beside Synapse come out, or Caddy keeps answering for a homeserver that
#     is gone and keeps advertising livekit_service_url - which is the "Call is not supported" error;
#   - the site's `root * /www/<domain>` + `file_server` would then answer those paths from disk with a
#     404, so the two well-known paths are added to the proxy rule. Measured right after the first flip:
#     /_matrix/* answering fine and /.well-known/matrix/client a 404 from the file server.
echo "== 2. the well-known: out of the file server, into the homeserver"
python3 - "$CADDYFILE" "$DOMAIN" "$PORT" <<'PYEOF' || fail "the well-known could not be rewired in the site block"
import re, sys

path, site, port = sys.argv[1], sys.argv[2], sys.argv[3]
lines = open(path).read().split("\n")
start = next((i for i, l in enumerate(lines) if re.match(r"^\s*" + re.escape(site) + r"\s*\{", l)), None)
if start is None:
    sys.exit("no site block for %s in %s" % (site, path))
depth, end = 0, None
for i in range(start, len(lines)):
    depth += lines[i].count("{") - lines[i].count("}")
    if depth == 0:
        end = i
        break

body, out, dropped, i = lines[start:end + 1], [], 0, 0
while i < len(body):
    if re.match(r"^\s*handle /\.well-known/matrix/(client|server)\s*\{", body[i]):
        balance = body[i].count("{") - body[i].count("}")
        i += 1
        while i < len(body) and balance > 0:
            balance += body[i].count("{") - body[i].count("}")
            i += 1
        dropped += 1
        continue
    out.append(body[i])
    i += 1

# One path per rule. A single `reverse_proxy /_matrix/* /.well-known/matrix/* upstream` is read as one
# matcher plus TWO upstreams, and Caddy then dials a host called ".well-known"
# ("dial .well-known: unknown network .well-known", measured 2026-12-06).
proxied = 0
for i, line in enumerate(out):
    m = re.match(r"^(\s*)reverse_proxy\s+/_matrix/\*\s+(\S*" + re.escape(port) + r")\s*$", line)
    if m:
        out[i] = "%sreverse_proxy /_matrix/* %s\n%sreverse_proxy /.well-known/matrix/* %s" % (
            m.group(1), m.group(2), m.group(1), m.group(2))
        proxied += 1
    elif re.match(r"^\s*reverse_proxy\s+/_matrix/\*\s+/\.well-known/matrix/\*\s+(\S+)\s*$", line):
        u = re.match(r"^(\s*)reverse_proxy\s+/_matrix/\*\s+/\.well-known/matrix/\*\s+(\S+)\s*$", line)
        out[i] = "%sreverse_proxy /_matrix/* %s\n%sreverse_proxy /.well-known/matrix/* %s" % (
            u.group(1), u.group(2), u.group(1), u.group(2))
        proxied += 1

if dropped or proxied:
    open(path, "w").write("\n".join(lines[:start] + out + lines[end + 1:]))
print("   %d static well-known handle block(s) removed, %d proxy rule(s) split or added" % (dropped, proxied))
PYEOF
grep -qF "$WANT_MATRIX" "$CADDYFILE" || fail "no '$WANT_MATRIX' line in the file"
grep -qF "$WANT_KNOWN" "$CADDYFILE" ||
	fail "no '$WANT_KNOWN' line - the well-known would be answered by the file server with a 404"

echo "== 3. apply it in Caddy"
podman exec caddy caddy validate --config /etc/caddy/Caddyfile >/dev/null 2>&1 && echo "   config validates" ||
	echo "   (validate not available in this image; the restart reports problems itself)"
podman exec caddy caddy reload --config /etc/caddy/Caddyfile >/dev/null 2>&1 || true
# -t 3 because this container ignores SIGTERM for its full ten-second grace period before podman resorts
# to SIGKILL, and every second of that is every site behind the proxy being dark.
podman restart -t 3 caddy >/dev/null || fail "the caddy container did not come back - start it by hand"
sleep 4

echo "== 4. read it back over the public name"
curl -fsS -m 15 "https://$DOMAIN/_matrix/client/versions" | grep -o '"server_version":"[^"]*"' |
	sed 's/^/   /' || fail "https://$DOMAIN/_matrix/client/versions does not answer - the change is not running"

curl -fsS -m 15 "https://$DOMAIN/.well-known/matrix/client" | python3 -c '
import json, sys
raw = sys.stdin.read()
known = json.loads(raw)
assert "m.homeserver" in known, known
assert "livekit_service_url" not in raw, "the client well-known still names a JWT service: %s" % known
foci = known.get("org.matrix.msc4143.rtc_foci", [])
assert {entry.get("type") for entry in foci} == {"m.livekit", "livekit"}, known
print("   client well-known:", known)' || fail "the client well-known is not the homeserver's own answer"

curl -fsS -m 15 "https://$DOMAIN/.well-known/matrix/server" | python3 -c '
import json, sys
known = json.load(sys.stdin)
assert known.get("m.server", "").startswith("matrix.enimatek.nl"), known
print("   server well-known:", known)' || fail "the server well-known is not the homeserver's own answer"

podman logs --since 5m "$CONTAINER" >"$DIR/live.$STAMP.log" 2>&1 || true
echo "   instance log: $DIR/live.$STAMP.log"
echo
echo "$DOMAIN answers from $CONTAINER on 127.0.0.1:$PORT."
echo "Rollback inside the window: $HERE/rollback.sh  (restores a whole Caddyfile, starts Synapse again)"
