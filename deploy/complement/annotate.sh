#!/bin/sh
# annotate.sh — turn a run-suites.sh output directory into GitHub workflow annotations.
#
# Why this exists rather than a line in the log: a job's log is a click, and reading it over the API
# needs a token the shell this repository is developed in does not have. Annotations are on the run
# page and readable through the checks API without one, so the names a red run produced arrive as
# news instead of as a mystery. The first run of .github/workflows/complement.yml was exactly that:
# a step that failed after three minutes - the suite clearly ran - with nothing to show which name.
#
# So three things are reported, and the third is the reason the script is written down rather than
# typed into YAML:
#
#   * every red name, as an error;
#   * every green name, at a level the caller chooses (`notice` for the job whose whole purpose is
#     finding names that pass, `off` for the regression run where green is the expectation);
#   * when a suite exits non-zero without naming a single failure, the tail of its log. That is not a
#     hypothetical: a Complement run that panics inside the harness, or a suite whose test binary
#     never started, produces a non-zero exit and a results file with nothing in it, and the pair
#     "exit 1, no failures" is precisely the shape a pipeline reports as "Process completed with exit
#     code 1" and nothing else.
#
# Usage: annotate.sh <output-dir> [green-level]   green-level: notice (default) | off
set -u

OUT="${1:?usage: annotate.sh <output-dir> [green-level]}"
GREEN="${2:-notice}"

# A workflow command's message must not contain a raw % or a newline: %0A is the documented escape,
# %25 the escape for the escape itself, and the order of the two matters.
esc() {
  sed -e 's/%/%25/g' | awk 'BEGIN{ORS=""} {if(NR>1) printf "%%0A"; printf "%s", $0}'
}

emit() { # level message
  printf '::%s::%s\n' "$1" "$2"
}

for log in "$OUT"/*.log; do
  [ -e "$log" ] || continue
  suite=$(basename "$log" .log)
  results="$OUT/$suite.results"
  code=$(cat "$OUT/$suite.exit" 2>/dev/null || echo 1)

  if [ ! -s "$results" ]; then
    emit error "$suite produced no results (exit $code): compile, launch or abort - see log tail"
    emit error "$suite log tail: $(tail -12 "$log" | esc)"
    continue
  fi

  green=$(grep -c '^PASS ' "$results"); red=$(grep -c '^FAIL ' "$results")
  skipped=$(grep -c '^SKIP ' "$results")
  emit notice "$suite: $green green, $red red, $skipped skipped (exit $code)"

  grep '^FAIL ' "$results" | while read -r _ name; do emit error "$suite red: $name"; done
  [ "$GREEN" = notice ] || continue
  grep '^PASS ' "$results" | while read -r _ name; do
    emit notice "$suite passes: $name"
  done

  # Non-zero without a named failure: the run stopped rather than the test failing. Count deployments
  # before believing a tally - docs/COMPLEMENT.md's rule for exactly this shape.
  if [ "$code" != 0 ] && [ "$red" = 0 ]; then
    emit error "$suite exited $code with no failures named - the run stopped early; log tail: $(tail -20 "$log" | esc)"
  fi
done
