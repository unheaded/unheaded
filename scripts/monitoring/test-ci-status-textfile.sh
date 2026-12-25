#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-ci-status-textfile.sh: ci-status-textfile.sh against a fake curl on
# PATH that answers from testdata/ci-runs-*.json. It never asks the network.
#   CI_STATUS_SCRIPT   another copy of the script (a mutant, to see this fail)
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="${CI_STATUS_SCRIPT:-$HERE/ci-status-textfile.sh}"
command -v jq >/dev/null || { echo "test-ci-status-textfile: jq is required" >&2; exit 2; }
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin" "$T/out"
pass=0 fail=0
check() {
	local name="$1"; shift
	if "$@"; then echo "[PASS] $name"; pass=$((pass + 1)); else echo "[FAIL] $name"; fail=$((fail + 1)); fi
}
# The fake: the last argument is the URL. It is written down, and answered
# from the fixture of its kind; FAKE_DOWN names a kind that does not answer.
cat >"$T/bin/curl" <<FAKE
#!/usr/bin/env bash
url="\${!#}"
printf '%s\n' "\$url" >>"$T/urls"
kind=branch
[[ "\$url" == *"event=schedule"* ]] && kind=scheduled
[[ "\${FAKE_DOWN:-}" != "\$kind" ]] || { echo "curl: (22) The requested URL returned error: 403" >&2; exit 22; }
cat "\${FAKE_DIR:-$HERE/testdata}/ci-runs-\$kind.json"
FAKE
chmod +x "$T/bin/curl"
F="$T/out/ci_status.prom"
run() { PATH="$T/bin:$PATH" CI_STATUS_API=http://fake.invalid bash "$SCRIPT" "$T/out"; }
epoch() { date -u -d "$1" +%s; }
success() { grep -qxF "unheaded_ci_run_success{workflow=\"$1\"} $2" "$F"; }
finished() { grep -qxF "unheaded_ci_run_finished_timestamp_seconds{workflow=\"$1\"} $(epoch "$2")" "$F"; }

run
# What the script wrote before S-MONITOR-MONITORS, held here too.
check "the latest decided run of a workflow: success is 1" success "GPL Boundary Check" 1
check "a run in progress is skipped: the one before failed, 0" success "Static Analysis" 0
check "a cancelled run is skipped: the one before succeeded, 1" success "CodeQL" 1
check "a quote and a backslash in a name are escaped" grep -qxF 'unheaded_ci_run_success{workflow="Odd \"name\" \\ here"} 1' "$F"
check "when the status was read" grep -qE '^unheaded_ci_run_checked_timestamp_seconds [0-9]+$' "$F"

# Step 79: when each scheduled workflow last finished a scheduled run.
check "the newest scheduled run that finished" finished security.yml 2026-12-24T02:17:45Z
check "a run that failed has finished" finished lich.yml 2026-12-24T04:40:00Z
check "in progress and cancelled are skipped: the last one that finished" finished codeql.yml 2026-12-14T05:31:10Z
check "a push run is not a scheduled run, whatever the API sends" finished scorecard.yml 2026-12-20T03:02:30Z
check "only a skipped run: no line" bash -c "! grep -q 'finished.*sbom-audit' '$F'"
check "the label is the workflow's file, not its display name" bash -c "! grep -E '^unheaded_ci_run_finished' '$F' | grep -qv 'workflow=\"[a-z-]*\\.yml\"'"
check "Dependabot's runs, a quote in a path, a subdirectory, a time in words: no line" bash -c "[[ \$(grep -c '^unheaded_ci_run_finished_timestamp_seconds{' '$F') == 4 ]]"
check "both questions were asked, the scheduled one of every branch" bash -c "
	[[ \$(wc -l <'$T/urls') == 2 ]] &&
	grep -qF '/repos/unheaded/unheaded/actions/runs?branch=develop&per_page=30' '$T/urls' &&
	grep -qF '/repos/unheaded/unheaded/actions/runs?event=schedule&status=completed&per_page=100' '$T/urls' &&
	! grep 'event=schedule' '$T/urls' | grep -q 'branch='"
check "mode 0644, nothing else left" bash -c "[[ \$(stat -c %a '$F') == 644 && \$(ls -A '$T/out' | wc -l) == 1 ]]"
# Every line must pass huginn's filter (cmd/huginn/textfile.go).
check "every line passes huginn's regex" bash -c "! grep -vE '^(# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?|[a-zA-Z_:][a-zA-Z0-9_:]*(\{[^{}]*\})?[[:space:]]+[0-9.]+)$' '$F'"
check "one HELP and one TYPE for the new series" bash -c "[[ \$(grep -c '^# \(HELP\|TYPE\) unheaded_ci_run_finished_timestamp_seconds ' '$F') == 2 ]]"

# An answer that does not come: the file stays as it was, whichever one it is.
cp "$F" "$T/before"
for kind in branch scheduled; do
	FAKE_DOWN=$kind run >/dev/null 2>&1 && st=0 || st=$?
	check "the $kind answer does not come: exit 1, the old file stays" bash -c "[[ $st == 1 ]] && cmp -s '$F' '$T/before' && [[ \$(ls -A '$T/out' | wc -l) == 1 ]]"
done
mkdir "$T/bad"
cp "$HERE/testdata/ci-runs-branch.json" "$T/bad/"
echo '<html>rate limited</html>' >"$T/bad/ci-runs-scheduled.json"
FAKE_DIR="$T/bad" run >/dev/null 2>&1 && st=0 || st=$?
check "a scheduled answer that is not JSON: exit 1, the old file stays" bash -c "[[ $st == 1 ]] && cmp -s '$F' '$T/before'"
echo '{"message": "API rate limit exceeded"}' >"$T/bad/ci-runs-scheduled.json"
FAKE_DIR="$T/bad" run >/dev/null 2>&1 && st=0 || st=$?
check "a scheduled answer with no list of runs is not 'no run': exit 1, the old file stays" bash -c "[[ $st == 1 ]] && cmp -s '$F' '$T/before'"

# No scheduled run has finished (GitHub switches a schedule off after 60 days
# without a commit): the file is written, with no line of the new series. The
# rule's absent twin says the rest.
echo '{"total_count": 0, "workflow_runs": []}' >"$T/bad/ci-runs-scheduled.json"
FAKE_DIR="$T/bad" run && st=0 || st=$?
check "no scheduled run: written, success lines there, no finished line" bash -c "[[ $st == 0 ]] && grep -q '^unheaded_ci_run_success{' '$F' && ! grep -q '^unheaded_ci_run_finished_timestamp_seconds{' '$F'"

for bad in 0 101 many -5; do
	CI_STATUS_SCHEDULED_RUNS=$bad run >/dev/null 2>&1 && st=0 || st=$?
	check "CI_STATUS_SCHEDULED_RUNS=$bad is refused with exit 2" test "$st" -eq 2
done
: >"$T/urls"
CI_STATUS_SCHEDULED_RUNS=40 run
check "CI_STATUS_SCHEDULED_RUNS=40 is asked for" grep -qF 'event=schedule&status=completed&per_page=40' "$T/urls"

echo "ci-status-textfile: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
