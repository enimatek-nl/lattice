#!/usr/bin/env python3
"""Turn a `go test -json` stream into a table on the run's page.

Why a script and not a step in the workflow: the same report is wanted locally, and YAML is a poor
place to discover that a counter is wrong. It reads the JSON events on stdin and writes markdown to
the file named by TEST_REPORT_MD (or the step summary on GitHub Actions).

The exit status is not this script's business: it prints what it saw and exits 0, and the caller
keeps `go test`'s own status. What it publishes is deliberately more than a tick:

  * a line per package with pass / fail / skip counts and the seconds it took,
  * the names of the tests that failed, with the file and line,
  * a total, because a suite that quietly ran nothing is the failure mode this repository has
    already been caught making (a Complement run reporting success on zero tests, 2026-12-05).
"""

import collections
import json
import os
import sys


def main() -> int:
    packages = collections.OrderedDict()
    outputs = collections.defaultdict(list)
    failures = []

    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        action = event.get("Action")
        pkg = (event.get("Package") or "?").removeprefix("github.com/enimatek-nl/lattice/") or "?"
        test = event.get("Test", "")
        row = packages.setdefault(pkg, {"pass": 0, "fail": 0, "skip": 0, "elapsed": 0.0})

        if test:
            # A test's own events. Only its final one counts, so a test that is run, printed over and
            # finally passed is counted once.
            if action in ("pass", "fail", "skip"):
                row[action] += 1
                if action == "fail":
                    failures.append((pkg, test, event.get("Elapsed", 0.0), outputs[(pkg, test)]))
            elif action == "output" and event.get("Output"):
                outputs[(pkg, test)].append(event["Output"])
        else:
            # The package's own result carries its seconds and nothing else: counting it as a test
            # would report one failure more than there is.
            if action in ("pass", "fail", "skip"):
                row["result"] = action
                row["elapsed"] = max(row["elapsed"], event.get("Elapsed", 0.0) or 0.0)
            elif action == "output" and event.get("Output"):
                out = event["Output"]
                # A package that failed to build reports no test events at all; keep its message.
                if "build failed" in out or "cannot find package" in out or "[no test files]" in out:
                    row["note"] = out.strip()[:400]

    lines = ["## Tests", ""]
    asked = [r for r in packages.values() if "result" in r]
    total_pass = sum(r["pass"] for r in asked)
    total_fail = sum(r["fail"] for r in asked)
    total_skip = sum(r["skip"] for r in asked)
    seconds = sum(r["elapsed"] for r in packages.values())
    lines.append(
        f"`go test` over {len(asked)} package{"" if len(asked)==1 else "s"}: **{total_pass} passed**, "
        f"{total_fail} failed, {total_skip} skipped, {seconds:.0f}s of test time."
    )
    lines += ["", "| package | passed | failed | skipped | seconds |", "|---|---|---|---|---|"]
    for pkg, row in packages.items():
        if "result" not in row and not row.get("build"):
            continue
        mark = "" if row.get("result") == "pass" else " ⚠"
        lines.append(
            f"| `{pkg}`{mark} | {row['pass']} | {row['fail']} | {row['skip']} | {row['elapsed']:.1f} |"
        )
        if row.get("note"):
            lines.append(f"| | note: `{row['note'][:200]}` | | | |")

    if failures:
        lines += ["", "### What failed", ""]
        for pkg, test, elapsed, printed in failures:
            lines.append(f"* `{pkg}` **{test}** ({elapsed:.1f}s)")
            # The lines that say where and why - the rest of a failure's output is a stack of
            # things the reader can open in the log if they need it.
            for candidate in "".join(printed).splitlines():
                text = candidate.strip()
                if ".go:" in text or text.startswith("--- FAIL"):
                    lines.append(f"  ```\n  {text[:200]}\n  ```")

    if total_pass == 0 and total_fail == 0:
        lines += [
            "",
            "**Nothing ran.** A suite that reports no results is not a passing suite - check the",
            "package pattern and the build before reading anything into this.",
        ]

    body = "\n".join(lines) + "\n"
    target = os.environ.get("TEST_REPORT_MD") or os.environ.get("GITHUB_STEP_SUMMARY")
    if target:
        with open(target, "a", encoding="utf-8") as handle:
            handle.write(body)
    else:
        sys.stdout.write(body)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
