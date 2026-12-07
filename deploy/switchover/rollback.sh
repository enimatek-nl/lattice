#!/usr/bin/env bash
# Rollback of docs/SWITCHOVER.md phase B: put the name back on Synapse.
#
#   ./rollback.sh
#
# Inside the switch window this is three commands and the downtime is the only cost:
# nothing was written by Lattice, Synapse's database and volumes are untouched, and its
# signing key never left the box.
#
# After Lattice has written, the same commands still bring Synapse back, and the holes that
# follows from are accepted by the operator (2026-12-06): events Lattice sent live with the
# peers and never reach Synapse's own view of those rooms. Rooms keep working because peers
# keep sending new events. What is not recovered is the scrollback of that window, so keep
# the lattice-homeserver container, its volume and $DIR until you are done deciding.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DIR=${DIR:-"$HOME/switch"}
CADDYFILE=${CADDYFILE:-"$HOME/iac/caddy/Caddyfile"}
CONTAINER=${CONTAINER:-lattice-homeserver}
DOMAIN=${DOMAIN:-matrix.example.org}
PORT=${PORT:-8010}

echo "== 1. stop the instance that answers for the domain"
systemctl --user stop "$CONTAINER".service || true

echo "== 2. put the two Caddy files back - newest backup first, otherwise edit the port"
# The newest backup is not automatically the right one: a second flip run backs up an already partly
# changed file, and that file lacks the two /.well-known/matrix/* handle blocks Synapse relied on. So
# prefer the newest backup that still holds both the 8008 line and those blocks, and say which was used.
CADDY_BAK=$(for f in $(ls -1t "$DIR"/Caddyfile.bak.* 2>/dev/null); do
	if grep -qF "127.0.0.1:8008" "$f" && grep -qF "/.well-known/matrix/client" "$f"; then echo "$f"; break; fi
done)
if [[ -n "$CADDY_BAK" ]]; then
	cp "$CADDY_BAK" "$CADDYFILE"
	echo "   restored $CADDYFILE from $CADDY_BAK"
else
	sed -i 's#reverse_proxy /_matrix/\* 127.0.0.1:'"$PORT"'#reverse_proxy /_matrix/* 127.0.0.1:8008#' "$CADDYFILE"
	echo "   no Caddyfile backup with both halves found; setting the port back to 8008 in place, and you"
	echo "   must check /.well-known/matrix/{client,server} again - Synapse's came from those handle blocks"
fi
# There is nothing else to restore: the two /.well-known/matrix/* endpoints are answered by the
# homeserver itself (Lattice builds them from -base-url and its LiveKit settings, Synapse from its
# own config), so the `handle` blocks that used to serve them off disk come back with the Caddyfile.

echo "== 3. reload and start Synapse again"
# `caddy reload` reports success on this box without applying the file (docs/FINDINGS.md), so the
# restart is what is trusted; -t 3 because this container ignores SIGTERM for its whole ten-second grace
# period, and every second of that is every site behind the proxy dark.
podman exec caddy caddy reload --config /etc/caddy/Caddyfile >/dev/null 2>&1 || true
podman restart -t 3 caddy >/dev/null || echo "   (caddy did not restart cleanly - check it by hand)"
podman start synapse synapse-livekit
sleep 5

echo "== 4. read it back"
curl -fsS "https://$DOMAIN/_matrix/client/versions" >/dev/null &&
	echo "   $DOMAIN answers again (from Synapse on :8008)"
echo
echo "The lattice-homeserver volume still holds the imported accounts: to try again, run"
echo "phase-a.sh --write against it (or delete the volume once you are sure you will not)."
