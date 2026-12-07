#!/usr/bin/env bash
# Phase A of docs/SWITCHOVER.md: prepare the second Lattice instance while Synapse still
# serves everything. Nothing here can affect the live server - the source database is
# opened read-only and the new instance has its own volume that nothing points at yet.
#
#   ./phase-a.sh            copy the source, dry-run, show the report
#   ./phase-a.sh --write    also write it into the shadow database, then run -verify
#
# Run it on the host, as the user that owns the podman units (operator).
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC_DB=${SRC_DB:-/srv/matrix/synapse/db/homeserver.db}
DIR=${DIR:-"$HOME/switch"}
CONTAINER=${CONTAINER:-lattice-homeserver}
DOMAIN=${DOMAIN:-matrix.example.org}
PORT=${PORT:-8010}
COPY="$DIR/homeserver.copy.db"

mapfile -t USERS < <(grep -vE '^[[:space:]]*(#|$)' "$HERE/accounts.txt")
ACCOUNTS=()
for user in "${USERS[@]}"; do ACCOUNTS+=(-user "$user"); done
echo "== accounts: ${USERS[*]}"

mkdir -p "$DIR"
echo "== 1. a consistent copy of $SRC_DB"
echo "   (online backup over a read-only connection; cp of a live WAL database is not a snapshot)"
# All three files: a leftover -wal or -shm from an earlier copy does not match the new main file, and
# SQLite then answers "unable to open database file" for a database that is perfectly readable.
rm -f "$COPY" "$COPY-wal" "$COPY-shm"
python3 - "$SRC_DB" "$COPY" <<'PY'
import sqlite3, sys
source = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
target = sqlite3.connect(sys.argv[2])
source.backup(target)
# Synapse stores its database in WAL mode, and a backup copies the header that says so. A WAL database
# cannot be opened read-only without its -shm file, and the -shm cannot be created on the read-only
# mount the container gets - which is the "unable to open database file" a perfectly readable file
# produced here. Taking the copy back to the rollback journal makes it one self-contained file.
target.execute("PRAGMA journal_mode=delete")
target.commit()
target.close()
source.close()
PY
rm -f "$COPY-wal" "$COPY-shm"

# SELinux, because this host is Enforcing and a file created afterwards in a directory the container
# already mounts does not pick up a label the container may read. `z` on the mount sets the directory;
# this sets it for the file, and it is harmless where SELinux is disabled.
chcon -t container_file_t "$COPY"* 2>/dev/null || true

echo "== 2. the instance has to answer on :$PORT with its own database"
if ! curl -fsS "http://127.0.0.1:$PORT/_matrix/client/versions" >/dev/null 2>&1; then
	echo "   lattice-homeserver is not up. Install it once:"
	echo "     cp $HERE/lattice-homeserver.container ~/.config/containers/systemd/"
	echo "     cp $HERE/lattice-homeserver.env.example ~/.config/lattice-homeserver.env   # fill it in, chmod 600"
	echo "     systemctl --user daemon-reload"
	echo "     systemctl --user start lattice-homeserver.service"
	exit 1
fi
# There is no handler at / on this server, so liveness and identity come from the two endpoints that
# do exist: the well-known names the domain, /_matrix/client/versions names the build.
curl -fsS "http://127.0.0.1:$PORT/.well-known/matrix/client" | DOMAIN="$DOMAIN" python3 -c '
import json, os, sys
known = json.load(sys.stdin)
want = "https://" + os.environ["DOMAIN"]
assert known.get("m.homeserver", {}).get("base_url") == want, known
print("   the well-known says this server is", want)'
curl -fsS "http://127.0.0.1:$PORT/_matrix/client/versions" | python3 -c '
import json, sys
info = json.load(sys.stdin)
print("   ", info.get("server_version"), "default room version", info.get("default_room_version"))'

run_import() {
	podman exec "$CONTAINER" lattice import-synapse \
		-source "/import/$(basename "$COPY")" -db /data/lattice.db \
		"${ACCOUNTS[@]}" -server-name "$DOMAIN" "$@"
}

summarise() {
	python3 - "$1" <<'PY'
import json, sys

document = json.load(open(sys.argv[1]))
if not isinstance(document, dict):
    print("   unexpected report:", type(document).__name__)
    sys.exit(0)

# Two shapes, one function: the report of what the source holds ("tables", "accounts[].counts",
# "drops") and the report of -verify ("accounts[].checks[]", each an answer with ok/source/target).
if any("checks" in account for account in document.get("accounts", [])):
    failed = 0
    for account in document.get("accounts", []):
        checks = account.get("checks", [])
        bad = [check for check in checks if not check.get("ok")]
        failed += len(bad)
        print("   %-32s %d questions, %d not ok%s" % (account.get("mxid"), len(checks), len(bad),
                                                      "" if account.get("ok") else "  <-- READ THIS"))
        for check in bad:
            print("       %s: %s (source %s, here %s)" % (check.get("section"), check.get("question"),
                                                          check.get("source"), check.get("target")))
    print("   verdict: %s" % ("clean" if document.get("ok") and failed == 0 else "DIFFERENCES - do not flip"))
    sys.exit(0 if document.get("ok") and failed == 0 else 1)

source, target = document.get("source", {}), document.get("target", {})
print("   %s schema %s -> %s (%s)%s" % (source.get("domain"), source.get("schema_version"),
                                       target.get("name"), target.get("path"),
                                       "  DRY RUN" if document.get("dry_run") else ""))

for account in document.get("accounts", []):
    counts = {name: n for name, n in (account.get("counts") or {}).items() if n}
    flags = []
    if account.get("admin"):
        flags.append("admin")
    if account.get("existing_on_target"):
        flags.append("already on target")
    print("   %-32s %-18s %s" % (account.get("mxid"), account.get("password_kind"),
                                 ", ".join(flags) or "-"))
    print("       ", ", ".join("%s %d" % (name, n) for name, n in sorted(counts.items())) or "nothing")
    if account.get("secrets"):
        print("        SSSS secret names:", ", ".join(sorted(account["secrets"])))

for entry in document.get("drops", []):
    if isinstance(entry, dict):
        rows = entry.get("rows")
        print("   left behind: %s%s - %s" % (entry.get("what"), "" if rows is None else " (%s rows)" % rows,
                                             entry.get("reason")))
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
if run_import -verify -json >"$DIR/report.verify.json"; then
	summarise "$DIR/report.verify.json"
else
	summarise "$DIR/report.verify.json" || true
	echo "   -verify said no. Read $DIR/report.verify.json before anything else - the flip has to wait."
	exit 1
fi
echo "   reports: $DIR/report.dry.json $DIR/report.verify.json"
