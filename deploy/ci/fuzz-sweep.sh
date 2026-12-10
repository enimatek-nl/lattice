#!/usr/bin/env bash
# Run every fuzz target in the repository, once each, and publish what each one did.
#
# The targets are discovered rather than listed. A job with a hand-kept list of targets goes stale
# the day somebody adds one, and a stale fuzz job is worse than none: it says "11 targets, all green"
# about code that has twelve. So the sweep asks the source, and the count in its report is the count
# in the tree.
#
# What makes this affordable on every push is that the search is bounded and the findings are not.
# An input that breaks an invariant is minimised by Go and written to `testdata/fuzz/<target>/`
# beside the code, and `go test` replays those files forever - so a finding keeps being tested at the
# cost of running it once, and this job only ever pays for the looking.
#
# Environment:
#   FUZZ_SECONDS   seconds of search per target (default 20)
#   FUZZ_OUT       directory for the report and the logs (default /tmp/fuzz-report)
#   GITHUB_STEP_SUMMARY   the run's page, when this runs on GitHub Actions
#
# Exit status is non-zero when a target broke: a fuzz finding is a bug, and it should stop the line.
set -uo pipefail

SECONDS_PER_TARGET="${FUZZ_SECONDS:-20}"
OUT="${FUZZ_OUT:-/tmp/fuzz-report}"
mkdir -p "$OUT"

# Discovery: every file holding a fuzz target, and the names inside it. The package is the path
# relative to the repository root, which is what `go test` wants.
root=$(git rev-parse --show-toplevel 2>/dev/null || echo .)
cd "$root" || exit 2

target_count=0
failed=0
report="$OUT/targets.md"
: >"$report"

# Collected first, so the table's header can name the total.
rows=""
while IFS= read -r file; do
    pkg=$(dirname "${file#./}")
    grep -o '^func Fuzz[A-Za-z0-9_]*' "$file" | sed 's/^func //' | while IFS= read -r name; do
        printf '%s\t%s\n' "$pkg" "$name"
    done
done < <(grep -rl --include='*_test.go' -E '^func Fuzz[A-Za-z0-9_]*\(' . 2>/dev/null | sort) >"$OUT/targets.txt"

total=$(wc -l <"$OUT/targets.txt" | tr -d ' ')
if [ "$total" = "0" ]; then
    echo "no fuzz targets found in this tree; that is not expected" >&2
    exit 2
fi

printf '| target | package | inputs tried | result |\n|---|---|---|---|\n' >"$report"

while IFS=$'\t' read -r pkg name; do
    target_count=$((target_count + 1))
    log="$OUT/$name.log"
    echo "::group::$name ($pkg)"
    # -run '^$' keeps the suites out of it: this is the search, not the replay. The corpus files in
    # testdata are still read as seeds, so each target starts from every finding it ever made.
    if go test "./$pkg" -run '^$' -fuzz "^${name}\$" -fuzztime="${SECONDS_PER_TARGET}s" \
        -fuzzminimizetime=30s >"$log" 2>&1; then
        verdict="green"
    else
        verdict="**RED**"
        failed=$((failed + 1))
    fi
    # The last progress line holds the count; a target that failed early may have none.
    execs=$(grep -o 'execs: [0-9]*' "$log" | tail -1 | tr -d ' ' | cut -d: -f2)
    [ -n "$execs" ] || execs="-"
    printf '| `%s` | `%s` | %s | %s |\n' "$name" "$pkg" "$execs" "$verdict" >>"$report"
    if [ "$verdict" != "green" ]; then
        tail -40 "$log"
    fi
    echo "::endgroup::"
done <"$OUT/targets.txt"

# The report: a table on the run's page, with the number that makes it comparable next time.
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    {
        echo "## Fuzzing"
        echo
        echo "$total targets, ${SECONDS_PER_TARGET}s of search each, $(go version | cut -d' ' -f3)."
        echo
        cat "$report"
        echo
        if [ "$failed" -eq 0 ]; then
            echo "Nothing broke. Each input that ever did is kept in \`testdata/fuzz/<target>/\` and is"
            echo "replayed by the \`tests\` job on every push."
        else
            echo "**$failed target(s) found an input that breaks an invariant.** The minimised input is in"
            echo "the \`fuzz-report\` artifact; reproduce it with \`go test -run=<target>/<hash>\`."
        fi
    } >>"$GITHUB_STEP_SUMMARY"
fi

cat "$report"
echo "fuzz sweep: $target_count of $total targets run, $failed red"
[ "$failed" -eq 0 ]
