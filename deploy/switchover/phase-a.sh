#!/usr/bin/env bash
# Phase A of docs/SWITCHOVER.md: prepare the second Lattice instance while Synapse still
# serves everything. Nothing here can affect the live server - the source database is
# opened read-only and the new instance has its own volume that nothing points at yet.
#
#   ./phase-a.sh            copy the source, dry-run, show the report
#   ./phase-a.sh --write    also write it into the shadow database, then run -verify
#
# Run it on the host, as the user that owns the podman units (enimatek).
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC_DB=${SRC_DB:-/opt/storage/enimatek/synapse/db/homeserver.db}
DIR=${DIR:-"$HOME/switch"}
CONTAINER=${CONTAINER:-lattice-enimatek}
DOMAIN=${DOMAIN:-matrix.enimatek.nl}
PORT=${PORT:-8010}
COPY="$DIR/homeserver.copy.db"

mapfile -t USERS < <(grep -vE '^[[:space:]]*(#|$)' "$HERE/accounts.txt")
ACCOUNTS=()
for user in "${USERS[@]}"; do ACCOUNTS+=(-user "$user"); done
echo "== accounts: ${USERS[*]}"

mkdir -p "$DIR"
echo "== 1. a consistent copy of $SRC_DB"
echo "   (online backup over a read-only connection; cp of a live WAL database is not a snapshot)"
rm -f "$COPY"
python3 - "$SRC_DB" "$COPY" <<'PY'
import sqlite3, sys
source = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
target = sqlite3.connect(sys.argv[2])
source.backup(target)
target.close()
source.close()
PY

echo "== 2. the instance has to answer on :$PORT with its own database"
if ! curl -fsS "http://127.0.0.1:$PORT/" >/dev/null 2>&1; then
	echo "   lattice-enimatek is not up. Install it once:"
	echo "     cp $HERE/lattice-enimatek.container ~/.config/containers/systemd/"
	echo "     cp $HERE/lattice-enimatek.env.example ~/.config/lattice-enimatek.env   # fill it in, chmod 600"
	echo "     systemctl --user daemon-reload"
	echo "     systemctl --user start lattice-enimatek.service"
	exit 1
fi
curl -fsS "http://127.0.0.1:$PORT/" | DOMAIN="$DOMAIN" python3 -c '
import json, os, sys
info = json.load(sys.stdin)
assert info.get("server_name") == os.environ["DOMAIN"], info
print("   answers as", info["server_name"], info.get("version"))'

run_import() {
	podman exec "$CONTAINER" lattice import-synapse \
		-source "/import/$(basename "$COPY")" -db /data/lattice.db \
		"${ACCOUNTS[@]}" -server-name "$DOMAIN" "$@"
}

summarise() {
	python3 - "$1" <<'PY'
import json, sys


def walk(node, key, found):
    if isinstance(node, dict):
        for name, value in node.items():
            if name == key:
                found.append(value)
            walk(value, key, found)
    elif isinstance(node, list):
        for item in node:
            walk(item, key, found)


document = json.load(open(sys.argv[1]))
users, differences, notes = [], [], []
walk(document, "user_id", users)
walk(document, "differences", differences)
walk(document, "notes", notes)
count = sum(len(x) if isinstance(x, list) else 1 for x in differences)
print("   accounts seen: %d, differences: %d, notes: %d"
      % (len({u for u in users if isinstance(u, str)}), count,
         sum(len(n) for n in notes if isinstance(n, list))))
for entry in differences[:10]:
    print("   difference:", entry)
PY
}

echo "== 3. the report, writing nothing -> $DIR/report.dry.json"
run_import -dry-run -json >"$DIR/report.dry.json"
summarise "$DIR/report.dry.json"

if [[ "${1:-}" != "--write" ]]; then
	echo
	echo "Read the report - the drop list names what is left behind and why - then re-run with --write."
	exit 0
fi

echo "== 4. the write. Carried sessions (-sessions) belong to phase B, never to this one."
run_import -password verbatim -yes

echo "== 5. -verify: twelve questions per account, and the exit code is the answer"
run_import -verify -json >"$DIR/report.verify.json"
summarise "$DIR/report.verify.json"
echo "   reports: $DIR/report.dry.json $DIR/report.verify.json"
