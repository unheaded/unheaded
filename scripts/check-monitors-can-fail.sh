#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-monitors-can-fail.sh: a monitor that cannot fail is no monitor
# (ADR-116 R4). check-gates-can-fail.sh holds the gates to that; this holds
# the monitors: every alert and every evaluator of the registry of expected
# signals has a test in which it speaks.
#
#   1. Every alert in monitoring/prometheus/rules/*.yml and in each module's
#      rules has a case in its own tests/ that expects it to FIRE: an
#      `alertname:` whose `exp_alerts:` is not empty. A quiet case alone
#      proves that the rule is quiet, which a rule that cannot fire is too.
#   2. Every alert cmd/warden can generate has such a case on the fixtures
#      (cmd/warden/testdata/rules/tests), where each kind of generated rule is
#      tested by hand: the tree's own registry has no row for some of them.
#   3. Every generated rule of form over (ExpectedSeriesOver) carries an
#      expression a person wrote in the registry; each such row has a firing
#      case of its own, by its signal. A row that makes its own rule unable
#      to fire is otherwise found by nobody.
#   4. Every evaluator pkg/expectations/evaluators.go names can be provoked:
#        prometheus  the alert has a firing case (1 or 2)
#        warden      func <name>( is in cmd/warden/*_test.go
#        ci          the script exists and check-gates-can-fail.sh provokes it
#        mailer      a test of cmd/alert-mailer names it
#      or it stands in docs/policy/monitors-unprovoked.txt, which may only
#      shrink: a line there whose evaluator can be provoked now fails, and so
#      does a line that names no evaluator.
#
# Nothing else is excused.
#
#   MONITORS_RULES_DIR   check this one rules directory only (1 and 3), for
#                        the meta-gate and for trying a change by hand
#
# Exit 0 every monitor can fail, 1 one cannot, 2 the check itself could not run.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT" || exit 2

TABLE=pkg/expectations/evaluators.go
GENERATOR=cmd/warden/rules.go
FIXTURES=cmd/warden/testdata/rules
UNPROVOKED=docs/policy/monitors-unprovoked.txt
fail=0
bad() {
    echo "[FAIL] $*" >&2
    fail=1
}

# alerts DIR: the alert names of the rule files directly in DIR.
alerts() {
    sed -n 's/^ *- alert: *"\{0,1\}\([A-Za-z0-9_]*\)"\{0,1\} *$/\1/p' "$1"/*.yml 2>/dev/null | sort -u
}

# fires DIR: the alert names with a case in DIR/tests that expects one alert
# at least: `alertname: X` and then `exp_alerts:` with something under it.
fires() {
    local f
    for f in "$1"/tests/*_test.yml; do
        [[ -f "$f" ]] || continue
        awk '
            /^ *alertname:/ { name = $2; gsub(/"/, "", name); next }
            name != "" && /^ *exp_alerts: *\[ *\] *$/ { name = ""; next }
            name != "" && /^ *exp_alerts: *(&[A-Za-z0-9_]+ *)?$/ { print name; name = ""; next }
            name != "" && /^ *exp_alerts: *\*[A-Za-z0-9_]+ *$/ { print name; name = ""; next }
            name != "" && /^ *exp_alerts: *\[/ { print name; name = ""; next }
        ' "$f"
    done | sort -u
}

# check_dir DIR LABEL: 1 and 3 for one rules directory.
check_dir() {
    local dir="$1" label="$2" a firing sig n=0
    firing="$(fires "$dir")"
    while IFS= read -r a; do
        [[ -n "$a" ]] || continue
        n=$((n + 1))
        if ! grep -qx "$a" <<<"$firing"; then
            bad "${label}: alert ${a} has no test that fires it (a case in ${dir}/tests with alertname: ${a} and exp_alerts that is not empty)"
        fi
    done < <(alerts "$dir")
    if [[ "$n" -eq 0 ]]; then
        bad "${label}: no alert found in ${dir}/*.yml; refusing to pass on nothing"
    fi
    # Rows of form over: the signal of each has to stand in a hand-written
    # test (the generated one never expects such a row to fire).
    while IFS= read -r sig; do
        [[ -n "$sig" ]] || continue
        if ! grep -qsE "signal: \"?${sig}\"?[,} ]|signal: \"?${sig}\"?\$" "$dir"/tests/*_test.yml; then
            bad "${label}: ${sig} has its own expression (form over) and no test fires it: add a case to ${dir}/tests"
        fi
    done < <(awk '
        /^ *- alert:/ { over = ($3 == "ExpectedSeriesOver") }
        over && /^ *signal:/ { s = $2; gsub(/"/, "", s); print s }
    ' "$dir"/*.yml 2>/dev/null | sort -u)
    checked=$((checked + n))
}

checked=0
if [[ -n "${MONITORS_RULES_DIR:-}" ]]; then
    [[ -d "$MONITORS_RULES_DIR" ]] || { echo "[FAIL] MONITORS_RULES_DIR ${MONITORS_RULES_DIR} is no directory" >&2; exit 2; }
    check_dir "$MONITORS_RULES_DIR" "${MONITORS_RULES_DIR}"
    if [[ "$fail" -ne 0 ]]; then
        exit 1
    fi
    echo "[PASS] monitors can fail: ${checked} alerts in ${MONITORS_RULES_DIR} each have a test that fires them"
    exit 0
fi

check_dir monitoring/prometheus/rules platform
while IFS= read -r mdir; do
    [[ -n "$mdir" ]] || continue
    check_dir "$mdir" "module $(cut -d/ -f2 <<<"$mdir")"
done < <(find modules -mindepth 3 -maxdepth 3 -type d -path '*/prometheus/rules' 2>/dev/null | sort)

# 2: what the generator can make, on the fixtures.
mapfile -t generated < <(sed -n 's/^\talert[A-Za-z]* *= *"\([A-Za-z]*\)"$/\1/p' "$GENERATOR" | sort -u)
if [[ ${#generated[@]} -eq 0 ]]; then
    echo "[FAIL] no alert name found in ${GENERATOR}; this check reads its const block" >&2
    exit 2
fi
fixture_firing="$(fires "$FIXTURES")"
for a in "${generated[@]}"; do
    if ! grep -qx "$a" <<<"$fixture_firing"; then
        bad "cmd/warden can generate ${a} and no test under ${FIXTURES}/tests fires it"
    fi
done

# 4: the evaluators of the registry.
all_firing="$(
    {
        fires monitoring/prometheus/rules
        find modules -mindepth 3 -maxdepth 3 -type d -path '*/prometheus/rules' 2>/dev/null | while IFS= read -r mdir; do fires "$mdir"; done
        echo "$fixture_firing"
    } | sort -u
)"
mapfile -t evaluators < <(grep -o '{In[A-Za-z]*, "[^"]*"' "$TABLE" | sed 's/^{//; s/, "/ /; s/"$//' | sort -u)
if [[ ${#evaluators[@]} -eq 0 ]]; then
    echo "[FAIL] no evaluator found in ${TABLE}; this check reads its table" >&2
    exit 2
fi
if [[ ! -f "$UNPROVOKED" ]]; then
    echo "[FAIL] ${UNPROVOKED} is missing; an empty list is a file with comments only" >&2
    exit 2
fi
mapfile -t listed < <(grep -vE '^\s*(#|$)' "$UNPROVOKED" | awk '{print $1}' | sort -u)
is_listed() {
    local l
    for l in "${listed[@]:-}"; do [[ "$l" == "$1" ]] && return 0; done
    return 1
}
names=()
for e in "${evaluators[@]}"; do
    where="${e%% *}" name="${e#* }"
    names+=("$name")
    can=false
    case "$where" in
        InStack) grep -qx "$name" <<<"$all_firing" && can=true ;;
        InWarden) grep -qsE "^func ${name}\(" cmd/warden/*_test.go && can=true ;;
        InCI) [[ -f "$name" ]] && grep -q "^$(basename "$name" .sh)|" scripts/check-gates-can-fail.sh && can=true ;;
        InMailer) grep -qsF "\"${name}\"" cmd/alert-mailer/*_test.go && can=true ;;
        *) bad "${TABLE}: ${name} is evaluated ${where}, which this check does not know" ;;
    esac
    if [[ "$can" == true ]] && is_listed "$name"; then
        bad "${name} can be provoked now: take it out of ${UNPROVOKED} (the list only shrinks)"
    elif [[ "$can" == false ]] && ! is_listed "$name"; then
        bad "${name} (${where}) is an evaluator of the registry and nothing provokes it: write its test; ${UNPROVOKED} is for what a later phase builds"
    fi
done
for l in "${listed[@]:-}"; do
    [[ -n "$l" ]] || continue
    found=false
    for n in "${names[@]}"; do [[ "$n" == "$l" ]] && found=true; done
    if [[ "$found" == false ]]; then
        bad "${UNPROVOKED} lists ${l}, which ${TABLE} does not name: take the line out"
    fi
done

if [[ "$fail" -ne 0 ]]; then
    exit 1
fi
echo "[PASS] monitors can fail: ${checked} alerts and ${#generated[@]} generated ones each have a test that fires them; ${#evaluators[@]} evaluators, ${#listed[@]} still to be built (${UNPROVOKED})"
