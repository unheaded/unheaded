#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-check-monitors-can-fail.sh: scripts/check-monitors-can-fail.sh fails
# where a monitor cannot fail, and only there. Each case is one change to a
# copy of the files the gate reads; the tree itself is never changed.
#
# The cases are the ways an alert with no firing test once passed the gate
# (review of S-MONITOR-MONITORS Phase 2, R2): an exp_alerts with nothing in
# it, an alert line the text tools did not see, an over row that was only
# mentioned, a list of excuses that could grow.
#
# No container, no network. Usage: scripts/test-check-monitors-can-fail.sh
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT" || exit 2
gate="${REPO_ROOT}/scripts/check-monitors-can-fail.sh"

work="$(mktemp -d)" || exit 2
trap 'rm -rf "$work"' EXIT
clean="${work}/clean"
mkdir -p "$clean"
# What the gate reads, and nothing else.
while IFS= read -r f; do
    mkdir -p "${clean}/$(dirname "$f")"
    cp "$f" "${clean}/${f}"
done < <(
    find monitoring/prometheus/rules cmd/warden/testdata/rules -type f \( -name '*.yml' -o -name '*.yaml' \)
    find modules -type f -path '*/prometheus/rules/*' -name '*.yml'
    find cmd/warden cmd/alert-mailer -maxdepth 1 -type f -name '*_test.go'
    echo cmd/warden/rules.go pkg/expectations/evaluators.go scripts/check-gates-can-fail.sh scripts/check-artifact-freshness.sh docs/policy/monitors-unprovoked.txt | tr ' ' '\n'
)

fail=0
n=0
# run WANT NAME: the gate on the copy in $root must exit WANT.
run() {
    local want="$1" name="$2" out rc
    out="$(MONITORS_ROOT="$root" "$gate" 2>&1)"
    rc=$?
    n=$((n + 1))
    if [[ "$rc" -ne "$want" ]]; then
        echo "FAIL: ${name}: exit ${rc}, want ${want}" >&2
        printf '%s\n' "$out" | tail -5 >&2
        fail=1
    elif [[ -n "${3:-}" && "$out" != *"$3"* ]]; then
        echo "FAIL: ${name}: exit ${rc} as wanted, and the output does not say \"$3\"" >&2
        printf '%s\n' "$out" | tail -5 >&2
        fail=1
    fi
}
# fresh: a new copy to change.
fresh() {
    root="${work}/case"
    rm -rf "$root"
    cp -a "$clean" "$root"
}
rules="monitoring/prometheus/rules"
probe_rule() {
    printf '\n      - alert: ZzzProbe\n        expr: vector(1)\n        labels:\n          urgency: none\n' >>"${root}/${rules}/network.yml"
}
# probe_case TEXT: a case for ZzzProbe whose exp_alerts is TEXT.
probe_case() {
    printf '\n  - interval: 1m\n    input_series: []\n    alert_rule_test:\n      - eval_time: 5m\n        alertname: ZzzProbe\n        exp_alerts:%s\n' "$1" >>"${root}/${rules}/tests/network_test.yml"
}

fresh
run 0 "the tree as it is"

fresh
probe_rule
run 1 "an alert no test knows" "alert ZzzProbe has no test that fires it"

fresh
probe_rule
probe_case ' []'
run 1 "an alert whose only case expects nothing: exp_alerts: []" "alert ZzzProbe has no test that fires it"

fresh
probe_rule
probe_case ''
run 1 "an alert whose only case has an exp_alerts with nothing under it" "alert ZzzProbe has no test that fires it"

fresh
probe_rule
probe_case $'\n          # - exp_labels: {urgency: none}'
run 1 "an alert whose only case has a comment under exp_alerts" "alert ZzzProbe has no test that fires it"

fresh
probe_rule
printf '\n  - interval: 1m\n    input_series: []\n    alert_rule_test:\n      - eval_time: 1m\n        alertname: IPv6PacketTooBigSustained\n        exp_alerts: &nothing []\n      - eval_time: 5m\n        alertname: ZzzProbe\n        exp_alerts: *nothing\n' >>"${root}/${rules}/tests/network_test.yml"
run 1 "an alert whose only case is an alias to an empty list" "alert ZzzProbe has no test that fires it"

fresh
probe_rule
probe_case $'\n          - exp_labels: {urgency: none}'
run 0 "the same alert with a case that expects it"

fresh
printf '\n      - alert: ZzzProbe   # a comment after the name\n        expr: vector(1)\n' >>"${root}/${rules}/network.yml"
run 1 "a new alert with a comment after its name" "alert ZzzProbe has no test that fires it"

fresh
printf "\n      - alert: 'ZzzProbe'\n        expr: vector(1)\n" >>"${root}/${rules}/network.yml"
run 1 "a new alert in single quotes" "alert ZzzProbe has no test that fires it"

fresh
printf '\n      - expr: vector(1)\n        alert: ZzzProbe\n' >>"${root}/${rules}/network.yml"
run 1 "a new alert with expr: before alert:" "alert ZzzProbe has no test that fires it"

fresh
sed -i 's/^\( *- alert: \)HostDiskFull$/\1HostDiskFullRenamed/' "${root}/${rules}/host.yml"
run 1 "an alert renamed in its rule file" "alert HostDiskFullRenamed has no test that fires it"

# An over row: its signal in a comment, or in a quiet case, is no firing case.
fresh
python3 - "${root}/${rules}/tests/expectations-over_test.yml" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
sig = "west/series/mail-refused"
assert s.count("signal: " + sig) >= 1  # every case of it is renamed below
s = s.replace("signal: " + sig, "signal: west/series/nobody")
s += "\n# signal: %s is tested somewhere, surely\n" % sig
open(p, "w").write(s)
PY
run 1 "an over row whose signal is only in a comment" "west/series/mail-refused has its own expression"

# The list of excuses only shrinks.
fresh
sed -i 's/^\tKindDelivery: .*/&\n\tKindWorkflow + "x": {{InCI, "scripts\/check-nothing.sh", 9, false}},/' "${root}/pkg/expectations/evaluators.go"
grep -q 'check-nothing.sh' "${root}/pkg/expectations/evaluators.go" || { echo "FAIL: the probe did not reach evaluators.go" >&2; fail=1; }
run 1 "a new evaluator that nothing provokes" "scripts/check-nothing.sh (InCI) is an evaluator of the registry and nothing provokes it"
printf 'scripts/check-nothing.sh   # a later phase, surely\n' >>"${root}/docs/policy/monitors-unprovoked.txt"
run 1 "... excused by a new line in the list" "which was not on it: the list only shrinks"

# The next cases need an evaluator that is still to be built. What is still to
# build shrinks with every phase, so the test plants one of its own: a row in
# the copy's table, a line in the copy's list, a name in a copy of the gate's
# tuple, and runs that copy of the gate.
listed() {
    fresh
    mkdir -p "${root}/scripts"
    cp "$(dirname "$gate")/check-monitors-can-fail.sh" "$(dirname "$gate")/check-monitors-can-fail.py" "${root}/scripts/"
    sed -i 's/^\tKindDelivery: .*/&\n\tKindWorkflow + "y": {{InWarden, "TestProvoke_Fixture", 9, false}},/' "${root}/pkg/expectations/evaluators.go"
    printf 'TestProvoke_Fixture   # the test'"'"'s own\n' >>"${root}/docs/policy/monitors-unprovoked.txt"
    sed -i 's/^STILL_TO_BUILD = (/&\n    "TestProvoke_Fixture",/' "${root}/scripts/check-monitors-can-fail.py"
    grep -q TestProvoke_Fixture "${root}/pkg/expectations/evaluators.go" && grep -q TestProvoke_Fixture "${root}/scripts/check-monitors-can-fail.py" ||
        { echo "FAIL: the planted evaluator did not reach the copy" >&2; fail=1; }
}
run_copy() { local keep="$gate"; gate="${root}/scripts/check-monitors-can-fail.sh"; run "$@"; gate="$keep"; }

listed
run_copy 0 "a listed evaluator that is still to be built"

listed
sed -i '/^TestProvoke_Fixture/d' "${root}/docs/policy/monitors-unprovoked.txt"
sed -i '/^    "TestProvoke_Fixture",$/d' "${root}/scripts/check-monitors-can-fail.py"
run_copy 1 "a line taken off the list while nothing provokes its evaluator" "TestProvoke_Fixture"

fresh
printf 'ExpectedScrapeDown   # built\n' >>"${root}/docs/policy/monitors-unprovoked.txt"
run 1 "an evaluator that can be provoked, put on the list" "ExpectedScrapeDown"

listed
printf '\nfunc TestProvoke_Fixture(t *testing.T) {}\n' >>"${root}/cmd/warden/main_test.go"
run_copy 1 "a listed evaluator whose test exists now" "TestProvoke_Fixture can be provoked now"
# Built, and its line taken off the list: the name has to leave the gate's
# own tuple in the same commit, or a later commit could list it again.
sed -i '/^TestProvoke_Fixture/d' "${root}/docs/policy/monitors-unprovoked.txt"
run_copy 1 "a line taken off the list and left in the gate" "TestProvoke_Fixture is gone from docs/policy/monitors-unprovoked.txt and still in STILL_TO_BUILD"

# The mailer's evaluator is a series: its tests name it with its labels.
fresh
sed -i 's/unheaded_beat_state{/unheaded_beat_states{/g; s/"unheaded_beat_state"/"another"/g' "${root}"/cmd/alert-mailer/*_test.go
run 1 "the mailer's evaluator that no test of the mailer names" "unheaded_beat_state (InMailer) is an evaluator of the registry and nothing provokes it"

fresh
rm "${root}/docs/policy/monitors-unprovoked.txt"
run 2 "no list at all"

fresh
printf 'groups: [\n' >"${root}/${rules}/network.yml"
run 2 "a rule file that does not parse" "cannot read is no pass"

# One directory by itself.
fresh
out="$(MONITORS_RULES_DIR="${root}/${rules}" "$gate" 2>&1)" || { echo "FAIL: MONITORS_RULES_DIR on the platform's rules: $out" >&2; fail=1; }
mkdir "${root}/empty"
if MONITORS_RULES_DIR="${root}/empty" "$gate" >/dev/null 2>&1; then
    echo "FAIL: a rules directory with no alert in it passes" >&2
    fail=1
fi
n=$((n + 2))

if [[ "$fail" -ne 0 ]]; then
    exit 1
fi
echo "test-check-monitors-can-fail: OK (${n} cases)"
