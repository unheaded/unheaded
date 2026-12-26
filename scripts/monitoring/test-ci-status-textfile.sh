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
printf '%s\n' "\$*" >>"$T/args"
kind=branch
[[ "\$url" == *"event=schedule"* ]] && kind=scheduled
[[ "\$url" == *"/repos/other/"* ]] && kind=extra
[[ "\$url" == *"/actions/workflows?"* ]] && kind=workflows
[[ "\${FAKE_DOWN:-}" != "\$kind" ]] || { echo "curl: (22) The requested URL returned error: 403" >&2; exit 22; }
cat "\${FAKE_DIR:-$HERE/testdata}/ci-runs-\$kind.json"
FAKE
chmod +x "$T/bin/curl"
F="$T/out/ci_status.prom"
# The script's clock is the fixture's: 2026-12-25 00:00:00 UTC. A test that
# read the machine's would turn with the calendar.
NOW="$(date -u -d 2026-12-25T00:00:00Z +%s)"
run() { PATH="$T/bin:$PATH" CI_STATUS_API=http://fake.invalid CI_STATUS_NOW="$NOW" bash "$SCRIPT" "$T/out"; }
epoch() { date -u -d "$1" +%s; }
success() { grep -qxF "unheaded_ci_run_success{workflow=\"$1\"} $2" "$F"; }
finished() { grep -qxF "unheaded_ci_run_finished_timestamp_seconds{workflow=\"$1\"} $(epoch "$2")" "$F"; }

run
# What the script wrote before S-MONITOR-MONITORS, held here too.
check "the latest decided run of a workflow: success is 1" success "GPL Boundary Check" 1
check "a run in progress is skipped: the one before failed, 0" success "Static Analysis" 0
check "a cancelled run is skipped: the one before succeeded, 1" success "CodeQL" 1
check "a quote and a backslash in a name are escaped" grep -qxF 'unheaded_ci_run_success{workflow="Odd \"name\" \\ here"} 1' "$F"
# The label is bounded, as the finished time's is: a run GitHub makes up
# (Dependabot's, dynamic/...) has a number in its name, so every one of them
# was a series of its own (ten in 30 days on west), and one that failed would
# have been a red develop with nobody's build broken.
check "only workflows of .github/workflows have a line: four of the answer's seven" bash -c "[[ \$(grep -c '^unheaded_ci_run_success{' '$F') == 4 ]] && ! grep -q 'Graph Update\|Nested' '$F'"
check "when the status was read" grep -qE '^unheaded_ci_run_checked_timestamp_seconds [0-9]+$' "$F"

# Step 79: when each scheduled workflow last finished a scheduled run.
check "the newest scheduled run that finished" finished security.yml 2026-12-24T02:17:45Z
check "a run that failed has finished" finished lich.yml 2026-12-24T04:40:00Z
check "in progress and cancelled are skipped: the last one that finished" finished codeql.yml 2026-12-14T05:31:10Z
check "a push run is not a scheduled run, whatever the API sends" finished scorecard.yml 2026-12-20T03:02:30Z
check "only a skipped run: no line" bash -c "! grep -q 'finished.*sbom-audit' '$F'"
check "the label is the workflow's file, not its display name" bash -c "! grep -E '^unheaded_ci_run_finished' '$F' | grep -qv 'workflow=\"[a-z-]*\\.yml\"'"
check "Dependabot's runs, a quote in a path, a subdirectory, a time in words, a name of 130 letters: no line" bash -c "[[ \$(grep -c '^unheaded_ci_run_finished_timestamp_seconds{' '$F') == 5 ]]"
# Review S9: a run dated ahead of now is not believed; an outside service's
# word would make that workflow never late. Five minutes of skew are let by.
check "a run dated 2099 is not the newest: the last one before now is" finished security.yml 2026-12-24T02:17:45Z
check "four minutes ahead is skew, and is written" finished skewed.yml 2026-12-25T00:04:00Z
check "five minutes and a second ahead: no line" bash -c "! grep -q 'finished.*ahead.yml' '$F'"
check "nothing is written that is ahead of now and the skew" bash -c "! awk -v max=$((NOW + 300)) '/^unheaded_ci_run_finished_timestamp_seconds\{/ && \$2 > max { bad = 1 } END { exit !bad }' '$F'"
check "both answers are asked for with a size limit" bash -c "[[ \$(grep -c -- '--max-filesize 4000000' '$T/args') == 2 ]]"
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

# Review S10: what an answer may make the script write is capped. More
# workflows than CI_STATUS_MAX_WORKFLOWS, or an answer over CI_STATUS_MAX_BYTES,
# is refused whole: the old file stays.
jq -n '{workflow_runs: [range(0; 100) | {name: "W\(.)", path: ".github/workflows/w\(.).yml", event: "schedule", status: "completed", conclusion: "success", created_at: "2026-12-24T10:00:00Z", updated_at: "2026-12-24T10:01:00Z"}]}' >"$T/bad/ci-runs-scheduled.json"
FAKE_DIR="$T/bad" run >/dev/null 2>&1 && st=0 || st=$?
check "100 scheduled workflows in one answer: exit 1, the old file stays" bash -c "[[ $st == 1 ]] && cmp -s '$F' '$T/before' && [[ \$(ls -A '$T/out' | wc -l) == 1 ]]"
FAKE_DIR="$T/bad" CI_STATUS_MAX_WORKFLOWS=100 run && st=0 || st=$?
check "CI_STATUS_MAX_WORKFLOWS=100 takes them" bash -c "[[ $st == 0 ]] && [[ \$(grep -c '^unheaded_ci_run_finished_timestamp_seconds{' '$F') == 100 ]]"
cp "$T/before" "$F"
CI_STATUS_MAX_BYTES=1000 run >/dev/null 2>&1 && st=0 || st=$?
check "an answer over CI_STATUS_MAX_BYTES: exit 1, the old file stays" bash -c "[[ $st == 1 ]] && cmp -s '$F' '$T/before'"
for bad in 0 abc 1001; do
	CI_STATUS_MAX_WORKFLOWS=$bad run >/dev/null 2>&1 && st=0 || st=$?
	check "CI_STATUS_MAX_WORKFLOWS=$bad is refused with exit 2" test "$st" -eq 2
done
for bad in -1 soon 3601; do
	CI_STATUS_CLOCK_SKEW=$bad run >/dev/null 2>&1 && st=0 || st=$?
	check "CI_STATUS_CLOCK_SKEW=$bad is refused with exit 2" test "$st" -eq 2
done
CI_STATUS_CLOCK_SKEW=0 run
check "CI_STATUS_CLOCK_SKEW=0: four minutes ahead is ahead" bash -c "! grep -q 'finished.*skewed.yml' '$F'"
cp "$T/before" "$F"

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

# Other repositories (CI_STATUS_EXTRA_REPOS, S-MONITOR-MONITORS Phase 8): the
# job that waits for the daily report lives in one. Their lines go into a file
# of their own, under names of their own: the ci-develop SLO reads
# min(unheaded_ci_run_success), and a red run elsewhere is not a red develop.
X="$T/out/ci_status_extra.prom"
check "no other repository named: no file for one" test ! -e "$X"
extra() { # extra CONCLUSION: what the other repository answers
	jq -n --arg c "$1" '{workflow_runs: [
		{name: "Expect", path: ".github/workflows/expect-report.yml", event: "schedule", status: "completed", conclusion: "success", updated_at: "2026-12-23T12:50:00Z"},
		{name: "Expect", path: ".github/workflows/expect-report.yml", event: "schedule", status: "completed", conclusion: $c, updated_at: "2026-12-24T12:50:00Z"},
		{name: "Expect", path: ".github/workflows/expect-report.yml", event: "workflow_dispatch", status: "completed", conclusion: "success", updated_at: "2026-12-24T13:00:00Z"},
		{name: "Odd", path: ".github/workflows/a\"b.yml", event: "schedule", status: "completed", conclusion: "success", updated_at: "2026-12-24T12:50:00Z"},
		{name: "Late", path: ".github/workflows/ahead.yml", event: "schedule", status: "completed", conclusion: "success", updated_at: "2099-12-24T12:50:00Z"}]}' >"$T/bad/ci-runs-extra.json"
}
schedules() { # schedules STATE: whether GitHub still runs the other repository's workflow
	jq -n --arg s "$1" '{total_count: 3, workflows: [
		{name: "Expect", path: ".github/workflows/expect-report.yml", state: $s},
		{name: "Gone", path: ".github/workflows/gone.yml", state: "deleted"},
		{name: "Odd", path: ".github/workflows/a\"b.yml", state: "active"}]}' >"$T/bad/ci-runs-workflows.json"
}
active() { grep -qxF "unheaded_ci_extra_workflow_active{repo=\"other/daily\",workflow=\"expect-report.yml\"} $1" "$X"; }
schedules active
cp "$HERE/testdata/ci-runs-branch.json" "$HERE/testdata/ci-runs-scheduled.json" "$T/bad/"
run && cp "$F" "$T/before"
extra failure
: >"$T/urls"
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run && st=0 || st=$?
at="$(epoch 2026-12-24T12:50:00Z)"
check "another repository: when its job last finished, and that it failed" bash -c "[[ $st == 0 ]] && grep -qxF 'unheaded_ci_extra_run_finished_timestamp_seconds{repo=\"other/daily\",workflow=\"expect-report.yml\"} $at' '$X' && grep -qxF 'unheaded_ci_extra_run_success{repo=\"other/daily\",workflow=\"expect-report.yml\"} 0' '$X'"
check "another repository: its scheduled runs and its workflows are asked for, once each" bash -c "[[ \$(grep -c '/repos/other/daily/actions/runs?event=schedule&status=completed&per_page=100' '$T/urls') == 1 && \$(grep -c '/repos/other/daily/actions/workflows?per_page=100' '$T/urls') == 1 && \$(wc -l <'$T/urls') == 4 ]]"
check "another repository: a quote in a path, a run dated 2099 and a deleted workflow have no line" bash -c "[[ \$(grep -vc '^#' '$X') == 3 ]]"
check "another repository: GitHub still runs its schedule" active 1
check "another repository: this one's file is what it was" cmp -s "$F" "$T/before"
check "another repository: mode 0644, two files and nothing else" bash -c "[[ \$(stat -c %a '$X') == 644 && \$(ls -A '$T/out' | wc -l) == 2 ]]"
check "every line of it passes huginn's regex" bash -c "! grep -vE '^(# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?|[a-zA-Z_:][a-zA-Z0-9_:]*(\{[^{}]*\})?[[:space:]]+[0-9.]+)$' '$X'"
extra success
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run
check "another repository: green again" grep -qxF 'unheaded_ci_extra_run_success{repo="other/daily",workflow="expect-report.yml"} 1' "$X"
# A schedule GitHub has switched off is not one that is quiet.
for s in disabled_inactivity disabled_manually something_new; do
	schedules $s
	FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run
	check "another repository: its workflow is $s: 0" active 0
done
schedules active
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run
cp "$X" "$T/xbefore"
FAKE_DOWN=workflows FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run >/dev/null 2>&1 && st=0 || st=$?
check "another repository does not say which of its workflows run: exit 1, its file stays" bash -c "[[ $st == 1 ]] && cmp -s '$X' '$T/xbefore'"
echo '{"message": "Not Found"}' >"$T/bad/ci-runs-workflows.json"
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run >/dev/null 2>&1 && st=0 || st=$?
check "another repository's answer is no list of workflows: the same" bash -c "[[ $st == 1 ]] && cmp -s '$X' '$T/xbefore'"
schedules active
# What another repository may make the script write is bounded too.
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily other/second" CI_STATUS_MAX_WORKFLOWS=5 run >/dev/null 2>&1 && st=0 || st=$?
check "five workflows of this repository and two of others are inside CI_STATUS_MAX_WORKFLOWS=5" bash -c "[[ $st == 0 ]] && ! cmp -s '$X' '$T/xbefore'"
cp "$T/xbefore" "$X"
jq -n '{workflow_runs: [range(0; 70) | {name: "W", path: ".github/workflows/w\(.).yml", event: "schedule", status: "completed", conclusion: "success", updated_at: "2026-12-24T10:01:00Z"}]}' >"$T/bad/ci-runs-extra.json"
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run >/dev/null 2>&1 && st=0 || st=$?
check "70 workflows of another repository: over the bound, exit 1, its file stays" bash -c "[[ $st == 1 ]] && cmp -s '$X' '$T/xbefore'"
jq -n '{workflow_runs: [], pad: ("x" * 5000000)}' >"$T/bad/ci-runs-extra.json"
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run >/dev/null 2>&1 && st=0 || st=$?
check "an answer of another repository over CI_STATUS_MAX_BYTES: the same" bash -c "[[ $st == 1 ]] && cmp -s '$X' '$T/xbefore'"
extra success
rm "$F"
FAKE_DOWN=extra FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run >/dev/null 2>&1 && st=0 || st=$?
check "another repository does not answer: exit 1, its file stays, this one's is written" bash -c "[[ $st == 1 ]] && cmp -s '$X' '$T/xbefore' && cmp -s '$F' '$T/before' && [[ \$(ls -A '$T/out' | wc -l) == 2 ]]"
echo '{"message": "Not Found"}' >"$T/bad/ci-runs-extra.json"
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily" run >/dev/null 2>&1 && st=0 || st=$?
check "another repository's answer is no list of runs: the same" bash -c "[[ $st == 1 ]] && cmp -s '$X' '$T/xbefore'"
extra success
FAKE_DIR="$T/bad" CI_STATUS_EXTRA_REPOS="other/daily other/second" run
check "two repositories: both have their lines, under one HELP" bash -c "[[ \$(grep -c 'repo=\"other/second\"' '$X') == 3 && \$(grep -c 'repo=\"other/daily\"' '$X') == 3 && \$(grep -c '^# HELP' '$X') == 3 ]]"
run
check "nobody asked about any more: its old answer does not stay" test ! -e "$X"
for bad in "other" "other/a/b" 'other/a"b' "../x" "a/1 a/2 a/3 a/4"; do
	CI_STATUS_EXTRA_REPOS="$bad" run >/dev/null 2>&1 && st=0 || st=$?
	check "CI_STATUS_EXTRA_REPOS=$bad is refused with exit 2" test "$st" -eq 2
done

# Its unit must outlast every question at its own limit of 20 seconds: two
# about this repository, two about each of three others.
limit="$(sed -n 's/^TimeoutStartSec=\([0-9]*\)s$/\1/p' "$HERE/../../deploy/systemd/unheaded-ci-status.service")"
check "the unit's time limit is longer than every question's together" test "${limit:-0}" -gt $((20 * (2 + 2 * 3)))

echo "ci-status-textfile: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
