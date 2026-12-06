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
WELLKNOWN=${WELLKNOWN:-"$HOME/iac/caddy/well-known-client.json"}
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

echo "== 3. the delta (-force is what makes this rerunnable, -sessions carries open clients)"
podman exec "$CONTAINER" lattice import-synapse \
	-source "/import/$(basename "$COPY")" -db /data/lattice.db \
	"${ACCOUNTS[@]}" -server-name "$DOMAIN" \
	-password verbatim -sessions -force -yes | tee "$DIR/report.switch.$STAMP.txt"

echo "== 4. restart so the instance picks up everything, and read it back as itself"
systemctl --user restart "$CONTAINER".service
sleep 2
curl -fsS "http://127.0.0.1:$PORT/" | python3 -c 'import json,sys; print("  ", json.load(sys.stdin))'
curl -fsS "http://127.0.0.1:$PORT/_matrix/client/versions" >/dev/null && echo "    /_matrix/client/versions answers"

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

echo "== 5. flip: the port in the Caddyfile, and the transport in the client well-known"
cp "$CADDYFILE" "$DIR/Caddyfile.bak.$STAMP"
cp "$WELLKNOWN" "$DIR/well-known-client.json.bak.$STAMP"
echo "   backups: $DIR/Caddyfile.bak.$STAMP $DIR/well-known-client.json.bak.$STAMP"

if ! grep -q "reverse_proxy /_matrix/\* 127.0.0.1:8008" "$CADDYFILE"; then
	echo "   the line 'reverse_proxy /_matrix/* 127.0.0.1:8008' is not in $CADDYFILE - it is either"
	echo "   already flipped or the file moved. Edit it by hand and reload; nothing else was changed."
	exit 1
fi
sed -i 's#reverse_proxy /_matrix/\* 127.0.0.1:8008#reverse_proxy /_matrix/* 127.0.0.1:'"$PORT"'#' "$CADDYFILE"
cp "$HERE/well-known-client.json" "$WELLKNOWN"
podman exec caddy caddy reload --config /etc/caddy/Caddyfile

echo "== 6. read it back over the public name"
curl -fsS "https://$DOMAIN/_matrix/client/versions" >/dev/null && echo "   /_matrix/client/versions answers over $DOMAIN"
curl -fsS "https://$DOMAIN/.well-known/matrix/client" | python3 -c 'import json,sys; print("  ", json.load(sys.stdin))'
podman logs --since 2m "$CONTAINER" >"$DIR/live.$STAMP.log" 2>&1 || true
echo "   instance log: $DIR/live.$STAMP.log"
echo
echo "Rollback inside the window: $HERE/rollback.sh   (three commands, nothing was written)"
