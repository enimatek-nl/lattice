#!/usr/bin/env bash
# Phase B of docs/SWITCHOVER.md: the switch itself. Stops Synapse, imports what changed since
# phase A (with carried sessions), and - only when told to - points the name at Lattice.
#
#   ./phase-b.sh --yes-i-am-ready          freeze, copy, import, restart; Caddy untouched
#   ./phase-b.sh --yes-i-am-ready --flip   ... and flip Caddy to Lattice and reload it
#
# Between the two there is a moment worth using: the instance answers on :$PORT, nobody can
# reach it through the domain, and `curl -X POST .../v3/login` with a real password still
# proves the account story before a single client notices anything.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DIR=${DIR:-"$HOME/switch"}
CADDYFILE=${CADDYFILE:-"$HOME/iac/caddy/Caddyfile"}
CONTAINER=${CONTAINER:-lattice-enimatek}
DOMAIN=${DOMAIN:-matrix.enimatek.nl}
PORT=${PORT:-8010}
COPY="$DIR/homeserver.copy.db"
STAMP=$(date -u +%Y%m%dT%H%M%SZ)

[[ "${1:-}" == "--yes-i-am-ready" ]] || {
	echo "Refusing: this stops Synapse. Re-run with --yes-i-am-ready (add --flip to also switch the name)."
	exit 1
}

mapfile -t USERS < <(grep -vE '^[[:space:]]*(#|$)' "$HERE/accounts.txt")
ACCOUNTS=()
for user in "${USERS[@]}"; do ACCOUNTS+=(-user "$user"); done
echo "== accounts: ${USERS[*]}"

echo "== 1. freeze: no writes to import, and never two servers answering one domain"
podman stop synapse-livekit synapse
sleep 2
if podman ps --format '{{.Names}}' | grep -qE '^(synapse|synapse-livekit)$'; then
	echo "   Synapse is still running; stopping it is the point of this step. Aborting."
	exit 1
fi
echo "   stopped at $STAMP (start them again with: podman start synapse synapse-livekit)"

echo "== 2. a fresh copy - with the source stopped, database plus WAL is a clean snapshot"
rm -f "$COPY" "$COPY-wal" "$COPY-shm"
cp /opt/storage/enimatek/synapse/db/homeserver.db "$COPY"
for extra in wal shm; do
	[[ -f "/opt/storage/enimatek/synapse/db/homeserver.db-$extra" ]] &&
		cp "/opt/storage/enimatek/synapse/db/homeserver.db-$extra" "$COPY-$extra" || true
done
# SELinux again: newly created files do not inherit a label the container may read (phase A hits the
# same thing and says why).
chcon -t container_file_t "$COPY"* 2>/dev/null || true
# Same WAL story as phase A: checkpoint and take the copy off the WAL so it is one file the container
# can open read-only without wanting to create a -shm it is not allowed to create.
python3 - "$COPY" <<'PY'
import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
db.execute("PRAGMA journal_mode=delete")
db.commit()
db.close()
PY
rm -f "$COPY-wal" "$COPY-shm"

echo "== 3. the delta (-force is what makes this rerunnable, -sessions carries open clients)"
podman exec "$CONTAINER" lattice import-synapse \
	-source "/import/$(basename "$COPY")" -db /data/lattice.db \
	"${ACCOUNTS[@]}" -server-name "$DOMAIN" \
	-password verbatim -sessions -force -yes | tee "$DIR/report.switch.$STAMP.txt"

echo "== 4. restart so the instance picks up everything, and read it back as itself"
systemctl --user restart "$CONTAINER".service
sleep 2
curl -fsS "http://127.0.0.1:$PORT/_matrix/client/versions" | python3 -c '
import json, sys
info = json.load(sys.stdin)
print("   ", info.get("server_version"), "- the instance is up on loopback, the name has not moved yet")'

if [[ "${2:-}" != "--flip" ]]; then
	cat <<EOF

Caddy is untouched: $DOMAIN still answers from Synapse (which is now stopped, so clients
see an outage until you flip). When you are ready:

     $0 --yes-i-am-ready --flip      # or edit the two files yourself, see docs/SWITCHOVER.md phase B

Then read it back as a user, and do not send anything you would hate to lose for the first
thirty minutes - rollback after Lattice has written is a repair, not a flip.
EOF
	exit 0
fi

echo "== 5. flip: the port, and the well-known handed back to the homeserver"
cp "$CADDYFILE" "$DIR/Caddyfile.bak.$STAMP"
echo "   backup: $DIR/Caddyfile.bak.$STAMP"

if ! grep -q "reverse_proxy /_matrix/\* 127.0.0.1:8008" "$CADDYFILE"; then
	echo "   the line 'reverse_proxy /_matrix/* 127.0.0.1:8008' is not in $CADDYFILE - it is either"
	echo "   already flipped or the file moved. Edit it by hand and reload; nothing else was changed."
	exit 1
fi
sed -i 's#reverse_proxy /_matrix/\* 127.0.0.1:8008#reverse_proxy /_matrix/* 127.0.0.1:'"$PORT"'#' "$CADDYFILE"

# Lattice answers /.well-known/matrix/client and /.well-known/matrix/server itself: the client one
# built from -base-url plus both transport spellings, the server one as <server_name>:443, both with
# the CORS header a browser needs (measured on lattice.cybertim.net). So the static files beside
# Synapse are not rewritten with newer ones - they are taken out, or Caddy keeps answering for a
# homeserver that is no longer there. That is also how a stale livekit_service_url keeps clients
# knocking on a JWT service nobody runs any more.
python3 - "$CADDYFILE" "$DOMAIN" <<'PY'
import re, sys

path, site = sys.argv[1], sys.argv[2]
lines = open(path).read().split("\n")
start = next((i for i, line in enumerate(lines) if re.match(r"^\s*" + re.escape(site) + r"\s*\{", line)), None)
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
if dropped:
    open(path, "w").write("\n".join(lines[:start] + out + lines[end + 1:]))
print("   %s: %d static well-known handle block(s) removed; the homeserver answers them now"
      % (site, dropped))
PY

podman exec caddy caddy reload --config /etc/caddy/Caddyfile

echo "== 6. read it back over the public name"
curl -fsS "https://$DOMAIN/_matrix/client/versions" >/dev/null && echo "   /_matrix/client/versions answers over $DOMAIN"
curl -fsS "https://$DOMAIN/.well-known/matrix/client" | DOMAIN="$DOMAIN" python3 -c '
import json, os, sys
raw = sys.stdin.read()
known = json.loads(raw)
assert "m.homeserver" in known, known
assert "livekit_service_url" not in raw, "the client well-known still names a JWT service: %s" % known
foci = known.get("org.matrix.msc4143.rtc_foci", [])
assert {entry.get("type") for entry in foci} == {"m.livekit", "livekit"}, known
print("   client well-known:", known)'
curl -fsS "https://$DOMAIN/.well-known/matrix/server" | DOMAIN="$DOMAIN" python3 -c '
import json, os, sys
known = json.load(sys.stdin)
assert known.get("m.server", "").startswith(os.environ["DOMAIN"]), known
print("   server well-known:", known)'
podman logs --since 2m "$CONTAINER" >"$DIR/live.$STAMP.log" 2>&1 || true
echo "   instance log: $DIR/live.$STAMP.log"
echo
echo "Rollback inside the window: $HERE/rollback.sh   (three commands, nothing was written)"
