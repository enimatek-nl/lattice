#!/usr/bin/env bash
# Run the three checks that are not tests, and publish what each one says.
#
# Each tool answers a question the others cannot:
#
#   govulncheck  "is there a published CVE in a library this code can actually reach?" - it is the
#                official Go tool and it resolves *symbols*, so a vulnerable package whose vulnerable
#                function is never called is reported as not affecting us rather than as red.
#   gitleaks     "did a credential get into what we publish?" - with .gitleaks.toml, which names the
#                credential shapes this project actually uses; the generic rules report 71 fixtures
#                here and are off for that reason, written down in that file.
#   gosec        "does this Go code pattern look dangerous?" - OWASP-ish static analysis.
#
# All three gate the pipeline, because all three are at zero today and a check that is allowed to be
# red quietly stops being looked at. Where a rule is genuinely noise for this codebase it is excluded
# *in this file*, with the reason beside it, so the exclusions are a list a person can argue with -
# not a configuration nobody remembers touching.
#
# Environment: SECURITY_OUT (where reports go), GITHUB_STEP_SUMMARY (the run page, on Actions).
set -uo pipefail

OUT="${SECURITY_OUT:-/tmp/security-report}"
mkdir -p "$OUT"

GOVULNCHECK_VERSION=v1.11.0
GOSEC_VERSION=v2.30.0
GITLEAKS_VERSION=v8.30.1

# gosec rules excluded, and why. Each of these was read at every site it fired, on 2026-12-10:
#   G104  "unhandled error" - the idiom in this codebase is `_ = f()`; gosec does not count that.
#   G115  "integer overflow conversion" - all 21 are the uint64 stream position into an int64 column.
#         Wrapping needs 9.2e18 events, which is not a thing this server can hold.
#   G101  "hardcoded credentials" - both sites are test fixtures holding an obviously fake token.
GOSEC_EXCLUDE="G104,G115,G101"

BIN="$(go env GOPATH)/bin"
status=0

echo "== gereedschap =="
go install "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION}" \
    && go install "github.com/securego/gosec/v2/cmd/gosec@${GOSEC_VERSION}" \
    && go install "github.com/zricethezav/gitleaks/v8@${GITLEAKS_VERSION}" || {
    echo "the security tools could not be installed" >&2
    exit 2
}

rows=""

echo "== govulncheck: een CVE die onze code kan bereiken =="
if "$BIN/govulncheck" ./... >"$OUT/govulncheck.txt" 2>&1; then
    vuln_verdict="green"
    vuln_note="$(grep -oE 'affected by [0-9]+ vulnerabilit[^.]*' "$OUT/govulncheck.txt" | head -1)"
else
    vuln_verdict="**RED**"; status=1
    cat "$OUT/govulncheck.txt"
fi
modules=$(go list -m all 2>/dev/null | wc -l | tr -d ' ')
[ -n "${vuln_note:-}" ] || vuln_note="0 vulnerabilities"
echo "   ${vuln_note} (${modules} modules in de graaf)"
rows="${rows}| govulncheck ${GOVULNCHECK_VERSION} | a published CVE in a library this code can reach | ${vuln_verdict} — ${vuln_note}, over ${modules} modules |\n"

echo "== gitleaks: een credential in wat we publiceren =="
leak_note="no credentials found"
# Scan the published tree, not the working directory. `git archive HEAD` is exactly what a checkout and
# a release contain, so the answer means something — and a local run can never sweep an untracked file
# into an uploaded report. This machine keeps a 25 MB chat transcript beside the source, which is not
# something a security artifact should ever hold.
TREE="$OUT/tree"
rm -rf "$TREE" && mkdir -p "$TREE"
if git archive HEAD 2>/dev/null | tar -x -C "$TREE" 2>/dev/null; then
    scan_source="$TREE"
else
    echo "   nothing committed to export; scanning the working directory instead" >&2
    scan_source="."
fi
if "$BIN/gitleaks" detect --no-git --source "$scan_source" --config .gitleaks.toml --redact \
    --report-format json --report-path "$OUT/gitleaks.json" >"$OUT/gitleaks.txt" 2>&1; then
    leak_verdict="green"
    leak_note="no credentials found"
else
    leak_verdict="**RED**"; status=1
    # Never print the finding itself: the report on the page is redacted, and this log stays that way.
    grep -E "leaks found|Rules" "$OUT/gitleaks.txt" | head -5
    echo "   (values are redacted in the artifact; .gitleaks.toml says what is looked for)"
fi
leak_count=$(python3 - "$OUT/gitleaks.json" <<'PY' 2>/dev/null || echo "?"
import json, os, sys
path = sys.argv[1]
print(len(json.load(open(path))) if os.path.exists(path) and os.path.getsize(path) else 0)
PY
)
echo "   ${leak_note} (${leak_count} trefers, scanned from ${scan_source})"
rows="${rows}| gitleaks ${GITLEAKS_VERSION} | a credential in what we publish | ${leak_verdict} — ${leak_note} |\n"

echo "== gosec: een Ge-patroon dat gevaarlijk staat =="
if "$BIN/gosec" -exclude="$GOSEC_EXCLUDE" ./... >"$OUT/gosec.txt" 2>&1; then
    gosec_verdict="green"
    gosec_note="0 findings"
else
    gosec_verdict="**RED**"; status=1
    grep -E '\] - G[0-9]{3}' "$OUT/gosec.txt" | head -20
fi
gosec_count=$(grep -cE '\] - G[0-9]{3}' "$OUT/gosec.txt" 2>/dev/null || echo 0)
[ "$gosec_verdict" = "green" ] || gosec_note="${gosec_count} findings"
echo "   ${gosec_note} (uitgezonderd met reden: ${GOSEC_EXCLUDE})"
rows="${rows}| gosec ${GOSEC_VERSION} | a dangerous Go pattern (OWASP-ish) | ${gosec_verdict} — ${gosec_note}, excluding ${GOSEC_EXCLUDE} with reasons in this file |\n"

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    {
        echo "## Security"
        echo
        echo "| check | what it asks | verdict |"
        echo "|---|---|---|"
        printf "%b" "$rows"
        echo
        echo "Nothing here is a test of behaviour: the tests answer *does the server do what the"
        echo "specification says*, these three answer *is anything in the tree dangerous to run*."
        echo "What is deliberately **not** covered by gitleaks is a credential shaped like none of the"
        echo "patterns in \`.gitleaks.toml\`; the file says so in its own words."
    } >>"$GITHUB_STEP_SUMMARY"
fi

echo "security: status=${status}"
exit "$status"
