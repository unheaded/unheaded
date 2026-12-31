#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
# check-gates-can-fail.sh — the meta-gate. Every gate must be able to FAIL.
#
# WHY THIS EXISTS
#
# Four consecutive promotion batches shipped a gate that was green because it
# could not fail:
#
#   B2  check-gosec-ratchet.sh   guards were unreachable dead code — the script
#                                returned early whenever the exclusion list was
#                                empty, and the same commit emptied it.
#   B3  check-secrets-baseline.sh compared a COUNT, so deleting one fingerprint
#                                and appending a live one passed green. A
#                                missing ceiling file silently re-baselined.
#                                `grep -cE ... || echo 0` yielded "0\n0", making
#                                every later [ -gt ] abort rc=2 and fall through
#                                to PASS.
#   B3  pkg/uids manifest test   matched <service>.yaml while the services live
#                                at <service>/deployment.yaml, so it walked past
#                                all 11 shared-UID violations. Its `found == 0`
#                                backstop could not fire either.
#   B4  check-clippy.sh          only kept file:line:col diagnostics and never
#                                checked cargo's exit code, so two workspaces
#                                that did not build at all counted as zero
#                                warnings and zero errors.
#
# Every one was found by hand, by someone happening to poke it. That does not
# scale and it did not converge — the fourth was in the very script whose own
# header warns about the pattern.
#
# The fix is to stop testing gates one at a time and assert the PROPERTY: a gate
# that cannot fail is not a gate. For each check script this plants a known
# violation, asserts the script exits non-zero, and restores the tree.
#
# THIS SCRIPT IS ITSELF A GATE, so it must obey its own rule. Two ways it fails:
#
#   1. a registered gate does not fail when provoked      (the point)
#   2. a check-*.sh exists with NO registered provocation (the trap)
#
# (2) matters more than it looks. Without it, adding a new unguarded gate would
# silently shrink coverage and this script would keep printing PASS — which is
# precisely the bug, one level up. A new gate is a build failure until someone
# writes the provocation that proves it bites.
#
# "COULD NOT RUN" IS NOT "FOUND SOMETHING"
#
# A gate in this repo exits 1 when it found something and 2 when it could not
# look: a missing tool, an unreadable file. A provocation that only breaks its
# gate proves nothing about what the gate looks for, so a provoked exit of 2 is
# a failing row (BROKE), and so is 124 or more (timed out, not found, killed).
# The few rows whose contract IS that a gate which cannot look says so stand in
# EXPECTS_BROKEN, and must exit 2. A gate that has no such exit code cannot be
# told apart; those are named at the end of every run.
#
# WHAT THIS DOES NOT COVER, deliberately
#
# CI also gates on direct tool invocations that are not scripts:
#   cargo clippy -- -D warnings      (ebpf.yml)
#   cargo fmt -- --check             (ebpf.yml)
#   go build ./... / go vet ./...    (ci.yml)
#   the shellcheck -S warning sweep  (static-analysis.yml)
#
# (that last line is worded to avoid starting with the tool's name — a comment
#  whose first word is "shellcheck" is parsed as a DIRECTIVE, and this exact
#  line broke the file with SC1072/SC1073 when first written)
#
# Those are out of scope on purpose. The failure mode this script exists to
# catch is CUSTOM LOGIC getting the verdict wrong — an unreachable guard, a
# count compared instead of a set, a grep that drops the diagnostic that
# mattered, an exit code never read. A bare `cargo clippy -- -D warnings` has
# no such logic: the tool's own exit status IS the verdict, and there is
# nothing in between to be wrong.
#
# The moment one of them gets wrapped in a script with any logic of its own,
# it becomes discoverable here and must be classified.
#
# USAGE
#   ./scripts/check-gates-can-fail.sh            # all gates
#   ./scripts/check-gates-can-fail.sh --quick    # skip gates marked SLOW
#   ./scripts/check-gates-can-fail.sh --list     # show registry, run nothing
#   ./scripts/check-gates-can-fail.sh --only NAME  # provoke one registered gate
#   ./scripts/check-gates-can-fail.sh --shard K/N  # the Kth of N disjoint shares;
#                                                  # all N together are every gate
#
# A row that is not a clean verdict names a file holding the output behind it
# and shows the tail. Those files stay in GATE_LOG_DIR (default: a new
# directory under TMPDIR or /var/tmp); a clean verdict keeps nothing.
#
# SAFETY
# It mutates tracked files on purpose. It refuses to run on a dirty tree, and an
# EXIT trap restores every file it touched even on Ctrl-C or a failed assertion.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${REPO_ROOT}" || exit 1

# lich-cargo-fuzz defaults to 60 s per target, ten targets, and this script
# runs it twice (clean, then provoked): over 20 minutes, which ran the CI job
# past its 25-minute limit on 2026-10-25. Proving the gate bites needs a few
# seconds per target; lich.yml does the real fuzzing.
export LICH_FUZZ_SECONDS="${LICH_FUZZ_SECONDS:-5}"

MODE=""
ONLY=""
SHARD=""
gates_usage() {
    echo "usage: $0 [--quick | --list | --only <gate name from --list>] [--shard K/N]" >&2
    exit 2
}
while [ "$#" -gt 0 ]; do
    case "$1" in
    --quick | --list) MODE="$1"; shift ;;
    --only) MODE="$1"; ONLY="${2:-}"; [ -n "${ONLY}" ] || gates_usage; shift 2 ;;
    --shard) SHARD="${2:-}"; [ -n "${SHARD}" ] || gates_usage; shift 2 ;;
    *) gates_usage ;;
    esac
done
SHARD_K=1
SHARD_N=1
if [ -n "${SHARD}" ]; then
    [[ "${SHARD}" =~ ^[1-9][0-9]*/[1-9][0-9]*$ ]] || gates_usage
    SHARD_K="${SHARD%/*}"
    SHARD_N="${SHARD#*/}"
    [ "${SHARD_K}" -le "${SHARD_N}" ] || gates_usage
fi
BACKUP_DIR="$(mktemp -d)"
if [ -n "${GATE_LOG_DIR:-}" ]; then
    mkdir -p "${GATE_LOG_DIR}" || exit 1
else
    GATE_LOG_DIR="$(mktemp -d "${TMPDIR:-/var/tmp}/unheaded-gate-logs.XXXXXX")" || exit 1
fi
TOUCHED=()
CREATED=()          # files the provocation brought into existence
CREATED_DIRS=()     # directories it had to mkdir -- see restore_touched
FAILURES=0
CHECKED=0
SKIPPED=0

# ---------------------------------------------------------------------------
# Restore. Registered before ANY mutation happens.
# ---------------------------------------------------------------------------
DID_PROVOKE=0

# shellcheck disable=SC2317  # invoked via trap
restore_all() {
    local rc=$?
    restore_touched
    rm -rf "${BACKUP_DIR}"
    # Nothing to keep: a directory this run made goes with it, on every exit.
    rmdir "${GATE_LOG_DIR}" 2>/dev/null || true

    # Belt and braces: if the tree is still dirty after a run that mutated it,
    # say so loudly rather than leave the operator guessing. Only meaningful if
    # we actually provoked something — otherwise it just reports the operator's
    # own untracked files.
    if [ "${DID_PROVOKE}" -eq 1 ] && [ -n "$(git -C "${REPO_ROOT}" status --porcelain 2>/dev/null)" ]; then
        echo
        echo "  WARNING: working tree is not clean after restore. Inspect:"
        git -C "${REPO_ROOT}" status --short | sed 's/^/    /'
    fi
    exit "${rc}"
}
trap restore_all EXIT INT TERM

# shellcheck disable=SC2317  # called from provoke_* dispatch
# Register a directory the provocation creates, so restore removes it.
#
# This exists because of a real incident: the verify-gpl-boundary provocation
# did `mkdir -p vendor/meta-gate-probe`, restore deleted only the FILE, and the
# empty vendor/ directory it left behind at the module root flipped Go into
# vendoring mode -- `go build ./...` then failed with "inconsistent vendoring"
# across every dependency. Git does not track empty directories, so the
# clean-tree check saw nothing wrong and the damage was invisible.
# shellcheck disable=SC2317  # called from provoke_* dispatch
backup_dir() {
    CREATED_DIRS+=("$1")
}

# shellcheck disable=SC2317  # called from provoke_* dispatch
backup() {
    local f="$1"
    local slug
    slug="$(echo "${f}" | tr '/' '_')"
    TOUCHED+=("${f}")
    if [ -f "${REPO_ROOT}/${f}" ]; then
        cp "${REPO_ROOT}/${f}" "${BACKUP_DIR}/${slug}"
    else
        CREATED+=("${f}")
    fi
}

# Restore every provoked file to its pre-provocation state.
#
# The git-index cleanup is deliberately restricted to files in CREATED. An
# earlier version ran `git rm --cached` over everything in TOUCHED, which would
# have UNTRACKED real files such as .gitleaksignore — a restore step that
# quietly does more damage than the thing it is restoring from.
# shellcheck disable=SC2317  # called from the EXIT trap and the run loop
restore_touched() {
    local f slug
    for f in "${TOUCHED[@]:-}"; do
        [ -n "${f}" ] || continue
        slug="$(echo "${f}" | tr '/' '_')"
        if [ -f "${BACKUP_DIR}/${slug}" ]; then
            cp "${BACKUP_DIR}/${slug}" "${REPO_ROOT}/${f}"
        else
            rm -f "${REPO_ROOT}/${f}"
        fi
    done
    for f in "${CREATED[@]:-}"; do
        [ -n "${f}" ] || continue
        git -C "${REPO_ROOT}" rm --cached -q --force "${f}" >/dev/null 2>&1 || true
    done
    # Deepest-first, and rmdir (never rm -rf) so a directory that unexpectedly
    # still holds something is left alone and reported rather than destroyed.
    local d
    for d in $(printf '%s\n' "${CREATED_DIRS[@]:-}" | awk 'NF' | awk '{print length"\t"$0}' | sort -rn | cut -f2-); do
        rmdir "${REPO_ROOT}/${d}" 2>/dev/null || true
    done
    TOUCHED=()
    CREATED=()
    CREATED_DIRS=()
}

# ---------------------------------------------------------------------------
# Provocations. One per gate. Each plants a violation the gate claims to catch.
#
# Keep them MINIMAL and OBVIOUS. A provocation that is cleverer than the gate
# tests the provocation, not the gate.
# ---------------------------------------------------------------------------

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_gosec_ratchet() {
    # Contract: workflow exclusions must be a subset of the baseline. Append a
    # rule that is not baselined — the "make a red build go green" move.
    local wf=".github/workflows/security.yml"
    backup "${wf}"
    # The exclusion list is currently EMPTY — every rule has been remediated,
    # which is the ratchet working. So there is no `-exclude=G...` to append
    # to; the provocation has to introduce one, which is exactly the move the
    # ratchet exists to block: adding a suppression to turn a red build green.
    #
    # G000 is not a real gosec rule, so it can never legitimately appear in the
    # baseline. If a future edit reintroduces a real -exclude= list, this still
    # works — sed inserts into the gosec command line either way.
    sed -i "s|gosec\"\? -fmt sarif -out gosec-results.sarif |&-exclude=G000 |" "${REPO_ROOT}/${wf}"
    grep -q -- '-exclude=G000' "${REPO_ROOT}/${wf}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_compose_hardening() {
    # Contract (ADR-097, UH-CTR-01): every compose service is least-privilege
    # unless baselined. Drop read_only from a first-party service.
    backup "docker-compose.yml"
    python3 - "${REPO_ROOT}/docker-compose.yml" <<'PROBE'
import re, sys
p = sys.argv[1]
s = open(p).read()
i = s.index("\n  dashboard-backend:\n")
head, tail = s[:i], s[i:]
tail = re.sub(r"\n    read_only: true\n", "\n", tail, count=1)
open(p, "w").write(head + tail)
PROBE
    ! grep -A12 '^  dashboard-backend:' "${REPO_ROOT}/docker-compose.yml" | grep -q 'read_only: true'
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_compose_pids() {
    # Contract (S-WEST-GROUND, ADR-147; BlackMage F19): every container has a
    # pid ceiling. Drop it from the ground anchor every service merges (the
    # anchor's is the only pids_limit at two spaces; whatever its value is).
    local f="docker-compose.yml"
    backup "${f}"
    sed -i '/^  pids_limit: /d' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_manifest_yaml() {
    # Contract: every tracked YAML manifest parses. Plant a file that cannot.
    local f="configs/.meta-gate-probe.yaml"
    backup "${f}"
    printf 'a: "unterminated\nb: [1, 2\n' > "${REPO_ROOT}/${f}"
    git -C "${REPO_ROOT}" add -N "${f}" >/dev/null 2>&1  # gate reads git ls-files
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_secrets_baseline() {
    # Contract: no fingerprint may APPEAR that is not already in the manifest.
    backup ".gitleaksignore"
    echo 'meta/gate/probe.go:generic-api-key:1' >> "${REPO_ROOT}/.gitleaksignore"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_python_syntax() {
    # Contract: every tracked .py compiles.
    local f
    f="$(git -C "${REPO_ROOT}" ls-files '*.py' | head -1)"
    [ -n "${f}" ] || return 1
    backup "${f}"
    printf '\ndef meta_gate_probe(:\n' >> "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_clippy() {
    # Contract: zero clippy warnings, and any workspace that fails to build is
    # an error. Planting a missing-doc violation in a crate that denies it is
    # the cheapest reliable trip.
    local f="crates/upc-api/src/lib.rs"
    backup "${f}"
    cat >> "${REPO_ROOT}/${f}" <<'PROBE'

pub fn meta_gate_probe(s: &String) -> usize {
    s.len()
}
PROBE
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_timeline_freshness() {
    # Contract: timeline.md must be touched within MAX_AGE_DAYS of HEAD.
    # This one needs NO tree mutation — the threshold is an env knob, so a
    # threshold of -1 days must always be violated.
    :
}

# Env-only provocations declare how to invoke the gate under provocation.
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
run_timeline_freshness() {
    MAX_AGE_DAYS=-1 "${REPO_ROOT}/scripts/check-timeline-freshness.sh" --check
}


# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_bpf_verifier_check() {
    # Contract: every BPF program compiles. Plant an undefined symbol.
    local f="ebpf/flow-tracker/src/main.rs"
    backup "${f}"
    printf '\nfn meta_gate_probe() -> u32 { this_symbol_does_not_exist() }\n' >> "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_verify_gpl_boundary() {
    # Contract: no GPL/AGPL license on a non-first-party Cargo.toml.
    # NOT under vendor/. A vendor/ directory at the module root puts Go into
    # vendoring mode, and an empty one left behind breaks `go build ./...` with
    # "inconsistent vendoring" for every dependency. third_party/ is
    # non-first-party as far as is_first_party_cargo() is concerned, which is
    # all this provocation needs, and Go ignores it entirely.
    local f="third_party/meta-gate-probe/Cargo.toml"
    backup_dir "third_party/meta-gate-probe"
    backup_dir "third_party"
    mkdir -p "${REPO_ROOT}/third_party/meta-gate-probe"
    backup "${f}"
    printf '[package]\nname = "meta-gate-probe"\nversion = "0.0.0"\nlicense = "AGPL-3.0"\n' \
        > "${REPO_ROOT}/${f}"
}


# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_ruff() {
    # Contract: ruff reports zero findings, ratcheted by rule ID.
    # F841 (assigned-but-never-used) is default-on, unambiguous, and cannot be
    # mistaken for a style preference. Must NOT go under
    # crates/xv6-mbc/upstream, which the gate excludes as vendored.
    local f
    f="$(git -C "${REPO_ROOT}" ls-files '*.py' \
        | grep -v '^crates/xv6-mbc/upstream/' | head -1)"
    [ -n "${f}" ] || return 1
    backup "${f}"
    cat >> "${REPO_ROOT}/${f}" <<'PROBE'


def _meta_gate_probe():
    unused_local = 42
    return None
PROBE
}

# ---------------------------------------------------------------------------
# Registry: gate basename -> provoke fn : speed : what the provocation plants
# ---------------------------------------------------------------------------
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_compose_log_caps() {
    # Contract (ADR-092): every compose service declares its own log cap.
    # Strip one service's logging block.
    backup "docker-compose.yml"
    python3 - "${REPO_ROOT}/docker-compose.yml" <<'PROBE'
import re, sys
p = sys.argv[1]
s = open(p).read()
# Drop the first service-level logging: block (a mapping, or an alias line
# such as `logging: *journald-logging`).
s = re.sub(r'\n    logging:.*\n(?:      .*\n)*', '\n', s, count=1)
open(p, 'w').write(s)
PROBE
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_log_sources() {
    # Contract (S-LOG-HARVEST Phase 2): every deploy/systemd/*.service has a
    # row in config/logging/sources.yaml. Drop in a unit file nothing lists.
    local f="deploy/systemd/unheaded-zzz-probe.service"
    backup "${f}"
    printf '[Service]\nExecStart=/bin/true\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_expectations() {
    # Contract (ADR-116 R2): every timer has a row in
    # config/monitoring/expectations.yaml. Drop in a timer nothing lists.
    local f="deploy/systemd/unheaded-zzz-probe.timer"
    backup "${f}"
    printf '[Timer]\nOnCalendar=daily\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_monitors_can_fail() {
    # Contract (ADR-116 R4): every alert rule has a test that fires it. Add
    # a rule that no test knows.
    local f="monitoring/prometheus/rules/network.yml"
    backup "${f}"
    printf '\n      - alert: ZzzProbeNeverSeenFiring\n        expr: vector(1)\n        labels:\n          urgency: none\n' >> "${REPO_ROOT}/${f}"
    grep -q 'alert: ZzzProbeNeverSeenFiring' "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_monitors_empty_case() {
    # Contract: a case that expects nothing is no firing case. Add a rule
    # and, for it, a test whose exp_alerts is the empty list.
    local f="monitoring/prometheus/rules/network.yml" t="monitoring/prometheus/rules/tests/network_test.yml"
    backup "${f}"
    backup "${t}"
    printf '\n      - alert: ZzzProbeOnlyEverQuiet\n        expr: vector(1)\n        labels:\n          urgency: none\n' >> "${REPO_ROOT}/${f}"
    printf '\n  - interval: 1m\n    input_series: []\n    alert_rule_test:\n      - eval_time: 5m\n        alertname: ZzzProbeOnlyEverQuiet\n        exp_alerts: []\n' >> "${REPO_ROOT}/${t}"
    grep -q 'alertname: ZzzProbeOnlyEverQuiet' "${REPO_ROOT}/${t}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_monitors_list_grows() {
    # Contract: docs/policy/monitors-unprovoked.txt only shrinks. Name a new
    # evaluator that nothing provokes and excuse it with a new line.
    local f="pkg/expectations/evaluators.go" l="docs/policy/monitors-unprovoked.txt"
    backup "${f}"
    backup "${l}"
    sed -i 's/^\tKindDelivery: .*/&\n\tKindWorkflow + "x": {{InCI, "scripts\/check-zzz-probe.sh", 9, false}},/' "${REPO_ROOT}/${f}"
    printf 'scripts/check-zzz-probe.sh   # a later phase\n' >> "${REPO_ROOT}/${l}"
    grep -q 'check-zzz-probe.sh' "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_test_monitors_can_fail() {
    # Contract: the gate's own test fails a gate that takes an empty
    # exp_alerts for a firing case (the bug of 2026-12-25).
    local f="scripts/check-monitors-can-fail.py"
    backup "${f}"
    sed -i 's/^                if not isinstance(expected, list) or not expected:$/                if not isinstance(expected, list):/' "${REPO_ROOT}/${f}"
    grep -q '^                if not isinstance(expected, list):$' "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_artifact_freshness() {
    # Contract (ADR-116 R6): a mirror holds the rows of its original. Take
    # ADR-116's own row out of the wiki's copy of the index.
    local f="wiki/ADR-Index.md"
    backup "${f}"
    sed -i '/^| \[116\](/d' "${REPO_ROOT}/${f}"
    ! grep -q '^| \[116\](' "${REPO_ROOT}/${f}" || { echo "provocation anchor still in ${f}" >&2; return 1; }
    grep -q '^| \[116\](' "${REPO_ROOT}/docs/adr/ADR-INDEX.md" || { echo "provocation anchor missing in docs/adr/ADR-INDEX.md" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_artifact_freshness_compare() {
    # Contract: a document with a compare is what its generator writes now,
    # whatever its date. Take a series out of the keep list.
    local f="monitoring/prometheus/rule-series.txt"
    backup "${f}"
    sed -i '0,/^up$/{/^up$/d}' "${REPO_ROOT}/${f}"
    ! grep -q '^up$' "${REPO_ROOT}/${f}" || { echo "provocation anchor still in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_artifact_freshness_digest() {
    # Contract: the inventory is made from the dependency manifests as they
    # stand, by what they hold. Add a package to one and leave
    # sbom/INPUTS.sha256 as it was.
    local f=".github/ci-python/requirements.txt"
    backup "${f}"
    printf 'meta-gate-probe==1.0\n' >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_artifact_freshness_register() {
    # Contract: the findings register is triage for the catalog's evidence
    # sources. Name one in it that no control declares.
    local f="compliance/findings/register.yaml"
    backup "${f}"
    sed -i '0,/^  - source: "host-probe:[^"]*"$/s//  - source: "host-probe:west:meta-gate-probe"/' "${REPO_ROOT}/${f}"
    grep -q 'meta-gate-probe' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_artifact_freshness_no_row() {
    # Contract: a script that writes a document by its name has an artifact
    # row. Drop in a generator nothing lists.
    local f="scripts/gen-zzz-probe.sh"
    backup "${f}"
    printf '#!/bin/sh\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_test_artifact_freshness() {
    # Contract: the gate's own test fails a gate that no longer calls a
    # document too old while its input has changed.
    local f="scripts/check-artifact-freshness.sh"
    backup "${f}"
    # shellcheck disable=SC2016  # the gate's own line, as it is written there
    sed -i 's/^\t\t\tif \[ "\$first_ts" -gt 0 \] && \[ \$((head_ts - art_ts)) -gt "\$window" \]; then$/\t\t\tif false; then/' "${REPO_ROOT}/${f}"
    grep -q '^			if false; then$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_haproxy_cfg() {
    # Contract (S-CLEAN-SLATE M-035): both haproxy configs pass `haproxy -c`.
    # Restore the original bug: the internal config logging X-Trace-Id with
    # req.hdr(), which is unavailable when the log line is built (ALERT).
    backup "docker/haproxy/internal/haproxy.cfg"
    python3 - "${REPO_ROOT}/docker/haproxy/internal/haproxy.cfg" <<'PROBE'
import sys
p = sys.argv[1]
s = open(p).read()
s = s.replace("%[var(txn.trace_id),json(utf8s)]", "%[req.hdr(X-Trace-Id)]", 1)
open(p, 'w').write(s)
PROBE
    grep -q '%\[req.hdr(X-Trace-Id)\]' "${REPO_ROOT}/docker/haproxy/internal/haproxy.cfg"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_compose_bind_nesting() {
    # Contract (ADR-091): no bind mount inside another's mountpoint. Recreate
    # the original initdb nesting this ADR was written about.
    backup "docker-compose.yml"
    python3 - "${REPO_ROOT}/docker-compose.yml" <<'PROBE'
import sys
p = sys.argv[1]
s = open(p).read()
anchor = "      - ./db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro"
assert anchor in s, "postgres initdb mount not found"
s = s.replace(anchor, anchor + "\n      - ./db/migrations:/docker-entrypoint-initdb.d:ro", 1)
open(p, 'w').write(s)
PROBE
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_tmp_log_baseline() {
    # Contract (ADR-092): the /tmp log path SET may only shrink. Add one that
    # is not in the baseline. A swap would also fail -- that is the point of
    # comparing the set rather than a count -- but an addition is the simplest
    # violation to plant and restore.
    local f="scripts/demo-reset.sh"
    backup "${f}"
    # Assembled at runtime: check-tmp-log-baseline.sh scans every tracked
    # *.sh, including this one, so writing the literal here would make this
    # script a violation of the gate it is provoking.
    local probe="/tmp/meta-gate-probe"
    printf '\n: > %s.log\n' "${probe}" >> "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_live_path_inventory() {
    # Contract (ADR-093 rule 5): docs/LIVE-PATHS.md matches the tree, so a new
    # binary cannot land unclassified. Plant one OUTSIDE cmd/: a glob over
    # cmd/*/ caught a probe there while missing 14 real main packages
    # elsewhere, so a cmd/ probe proved nothing about enumeration.
    local d="pkg/meta-gate-probe-main"
    mkdir -p "${REPO_ROOT}/${d}"
    CREATED_DIRS+=("${d}")
    local f="${d}/main.go"
    backup "${f}"
    printf 'package main\n\nfunc main() {}\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_ebpf_loads() {
    # Contract: every eBPF program not on the known-failing list passes the
    # kernel verifier. Plant a REAL verifier rejection, not a list edit: the
    # option walk reads a packet byte before it has compared the offset with
    # the packet's end, so the gate has to build, load and see the kernel
    # refuse it. (Until 2026-12-31 this dropped the black_box of aa9260e7;
    # kernel 7.0 follows that bound by itself and loads the program.)
    local f="ebpf/canary-ebpf/src/main.rs"
    backup "${f}"
    local needle="        if offset + 1 > data_end {"
    [ "$(grep -cxF "${needle}" "${REPO_ROOT}/${f}")" = 1 ] || { echo "provocation anchor missing in ${f}" >&2; return 1; }
    sed -i 's|^        if offset + 1 > data_end {$|        if false {|' "${REPO_ROOT}/${f}"
    ! grep -qxF "${needle}" "${REPO_ROOT}/${f}" || { echo "provocation did not apply in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_go_root() {
    # Contract: every Go test that skips unless root passes when run as root.
    # Plant a real defect in code only a root test reaches: OpenPinnedMap
    # stops refusing a per-CPU map, whose values do not fit one buffer.
    local f="pkg/ebpf/pinned_linux.go"
    backup "${f}"
    local needle="	if !mapTypeToMapType(info.Type).elemFitsOneBuffer() {"
    grep -qxF "${needle}" "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
    sed -i 's|^\tif !mapTypeToMapType(info.Type).elemFitsOneBuffer() {$|\tif false \&\& !mapTypeToMapType(info.Type).elemFitsOneBuffer() {|' "${REPO_ROOT}/${f}"
    grep -qF "if false && !mapTypeToMapType" "${REPO_ROOT}/${f}" || { echo "provocation did not apply in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_honeypot_personas() {
    # Contract: no persona can start a flow out of its namespace (ADR-154 P3).
    # Plant the egress table's output policy as accept.
    local f="cmd/honeypot/persona_net.go"
    backup "${f}"
    grep -qF "type filter hook output priority 0; policy drop;" "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
    sed -i 's|type filter hook output priority 0; policy drop;|type filter hook output priority 0; policy accept;|' "${REPO_ROOT}/${f}"
    grep -qF "policy accept;" "${REPO_ROOT}/${f}" || { echo "provocation did not apply in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_prometheus_rules() {
    # Contract: every alert rule parses and its tests pass. Plant a threshold
    # edit that parses fine but no longer fires on the case its test pins.
    local f="monitoring/prometheus/rules/host.yml"
    backup "${f}"
    sed -i 's|expr: host_disk_avail_bytes / host_disk_total_bytes < 0.10$|expr: host_disk_avail_bytes / host_disk_total_bytes < 0.01|' "${REPO_ROOT}/${f}"
    grep -q 'host_disk_total_bytes < 0.01$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_prom_keep_list() {
    # Contract (ADR-147 decisions 9, 10): Prometheus keeps only the series
    # its rules read, so a rule may not read one the keep-list lacks.
    local f="monitoring/prometheus/rules/wotan.yml"
    backup "${f}"
    sed -i 's|(increase(unheaded_wotan_topic_permission_refusals_total\[15m\])) > 0$|(increase(unheaded_wotan_topic_permission_refusals_total[15m])) > 0 or provoke_unlisted_total|' "${REPO_ROOT}/${f}"
    grep -q ' or provoke_unlisted_total$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_module_rules() {
    # Contract (ADR-149): a module's rules are checked like the platform's.
    # Make the module's rule test expect a label the alert does not carry.
    local f="modules/zhen/prometheus/rules/tests/zhen_test.yml"
    backup "${f}"
    sed -i '0,/reason: absent/s//reason: absentX/' "${REPO_ROOT}/${f}"
    grep -q 'reason: absentX' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_prom_config() {
    # Contract: the real prometheus.yml loads in the Prometheus that is
    # deployed. Put back the defect of 2026-11-18: a module glob with a
    # wildcard in a directory, which Prometheus refuses for the whole config
    # ("invalid rule file path"), so it would not start.
    local f="monitoring/prometheus/prometheus.yml"
    backup "${f}"
    sed -i "s|^  - '/etc/unheaded-modules/_prometheus/rules/\*\.yml'\$|  - '/etc/unheaded-modules/*/prometheus/rules/*.yml'|" "${REPO_ROOT}/${f}"
    grep -qxF "  - '/etc/unheaded-modules/*/prometheus/rules/*.yml'" "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_module_binds() {
    # Contract (ADR-149): no module unit listens on a public address. Put
    # zhen-agentd's API on the wildcard.
    local f="deploy/systemd/zhen-agentd.service"
    backup "${f}"
    sed -i 's|-host 127.0.0.1|-host 0.0.0.0|' "${REPO_ROOT}/${f}"
    grep -q -- '-host 0.0.0.0' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_no_client_golang() {
    # Contract (ADR-094 step 6): nothing imports the client_golang family.
    # Plant one import in a fresh package. Untracked on purpose: the gate
    # must catch a file before it is committed.
    local d="pkg/meta-gate-probe-metrics"
    mkdir -p "${REPO_ROOT}/${d}"
    CREATED_DIRS+=("${d}")
    local f="${d}/probe.go"
    backup "${f}"
    printf 'package probe\n\nimport _ "github.com/prometheus/client_golang/prometheus"\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_migrations() {
    # Contract (ADR-101, W-09): no migration file escapes the manifest.
    # Plant an unrouted one, untracked, as a new migration would arrive.
    local f="db/migrations/099_meta_gate_probe.sql"
    backup "${f}"
    printf 'SELECT 1;\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_kanban_genesis() {
    # Contract (S-TWO-BRAINS Step 421): 034 is the JSON, rendered. Edit a
    # card in the JSON without re-rendering.
    local f="db/seed/kanban-genesis.json"
    backup "${f}"
    sed -i 's/"Crest (Kanban Frontend)"/"Crest (Kanban Frontend, edited)"/' "${REPO_ROOT}/${f}"
    grep -q 'Kanban Frontend, edited' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_actions_pinned() {
    # Contract (ADR-095): no action on a mutable tag. Unpin checkout in
    # security.yml's first job.
    local f=".github/workflows/security.yml"
    backup "${f}"
    sed -i '0,/uses: actions\/checkout@[0-9a-f]\{40\}.*/s//uses: actions\/checkout@v4/' "${REPO_ROOT}/${f}"
    grep -q 'uses: actions/checkout@v4$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_ci_verdicts() {
    # Contract (M4): Security Gate fails when any job it needs did not
    # succeed. Make its body record a failure and carry on.
    local f=".github/workflows/security.yml"
    backup "${f}"
    sed -i -E 's/^( +)fail=1$/\1fail=0/' "${REPO_ROOT}/${f}"
    grep -qE '^ +fail=1$' "${REPO_ROOT}/${f}" && { echo "provocation anchor still present in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_http_auth() {
    # Contract (L21): a new HTTP listener outside pkg/auth does not land
    # unseen. Plant one, untracked, as new code would arrive.
    local d="pkg/meta-gate-probe-http"
    mkdir -p "${REPO_ROOT}/${d}"
    CREATED_DIRS+=("${d}")
    local f="${d}/serve.go"
    backup "${f}"
    printf 'package probe\n\nimport "net/http"\n\nfunc Serve() error { return http.ListenAndServe(":0", nil) }\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_test_http_auth() {
    # Contract (L21): pkg/tls's wrappers are listeners. Stop looking for them.
    local f="scripts/check-http-auth.sh"
    backup "${f}"
    sed -i 's/|\\.(ListenAndServe|ListenAndServeTLS|ServeTLS)\\(|\\bMaybeWrapServer\\(//' "${REPO_ROOT}/${f}"
    ! grep -q 'MaybeWrapServer\\(' "${REPO_ROOT}/${f}" || { echo "provocation anchor still present in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_upc_regression_build() {
    # Contract: a failed cargo build is a FAIL in the harness. Restore the
    # shape that hid it, a pipe into grep that pipefail skips.
    local f="scripts/upc-regression.sh"
    backup "${f}"
    sed -i 's/^cargo_build_ok ebpf_cargo_build -p monad-cpu-ebpf --features ascend-linux || fail "ascend build"$/ebpf_cargo_build -p monad-cpu-ebpf --features ascend-linux 2>\&1 | grep -qE "^error" \&\& fail "ascend build"/' "${REPO_ROOT}/${f}"
    grep -q 'grep -qE "^error" && fail "ascend build"' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_test_ci_verdicts() {
    # Contract: every rule of check-ci-verdicts.sh has a case that proves it.
    # Switch one rule off; its cases must now report the gate passing.
    local f="scripts/check-ci-verdicts.sh"
    backup "${f}"
    sed -i 's/^security_gate()$/pass/' "${REPO_ROOT}/${f}"
    grep -qx 'pass' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_compliance_schema() {
    # Contract (W-05): history tables refuse TRUNCATE even for the owner.
    # Drop audit_events' TRUNCATE guard from 015.
    local f="db/migrations/015_ops_history_append_only.sql"
    backup "${f}"
    sed -i '/^CREATE OR REPLACE TRIGGER trg_audit_events_no_truncate$/,/EXECUTE FUNCTION well_append_only();$/d' "${REPO_ROOT}/${f}"
    ! grep -q 'trg_audit_events_no_truncate' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_migrate() {
    # Contract (ADR-101): apply refuses to run past drift. Remove the check.
    local f="pkg/database/migrate/runner.go"
    backup "${f}"
    python3 - "${REPO_ROOT}/${f}" <<'PROBE'
import sys
p = sys.argv[1]
s = open(p).read()
old = "\tif err := p.Drift(); err != nil {\n\t\treturn err\n\t}\n\tmode := \"apply\""
if old not in s:
    sys.exit("anchor missing")
open(p, "w").write(s.replace(old, "\tmode := \"apply\""))
PROBE
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_backup_restore() {
    # Contract (W-01): a backup set holds every database. Leave one out.
    local f="scripts/db-backup.sh"
    backup "${f}"
    sed -i "s/WHERE datallowconn AND NOT datistemplate ORDER BY 1/WHERE datallowconn AND NOT datistemplate AND datname <> 'unheaded_ops' ORDER BY 1/" "${REPO_ROOT}/${f}"
    grep -q "datname <> 'unheaded_ops'" "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_offsite_check() {
    # Contract (ERDA 1.2): a set on east without SHA256SUMS is BAD. Count
    # it as good again, as the check once did by skipping it.
    local f="scripts/well/offsite-check.sh"
    backup "${f}"
    sed -i 's|elif \[\[ -f "\$set_dir/SHA256SUMS" \]\] && (cd|elif [[ ! -f "$set_dir/SHA256SUMS" ]] \|\| (cd|' "${REPO_ROOT}/${f}"
    grep -q 'elif \[\[ ! -f "\$set_dir/SHA256SUMS" \]\] || (cd' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_lint() {
    # Contract (ERDA 3.5): no new schema finding. Plant service code that
    # runs DDL at startup (ddl-outside-ledger), tracked as new code would be.
    local f="pkg/database/zz_meta_gate_probe.go"
    backup "${f}"
    printf 'package database\n\nimport "database/sql"\n\nfunc metaGateProbe(db *sql.DB) { _, _ = db.Exec("CREATE TABLE probe (id int)") }\n' > "${REPO_ROOT}/${f}"
    git -C "${REPO_ROOT}" add -N "${f}" >/dev/null 2>&1  # gate reads git ls-files
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_config() {
    # Contract (ERDA 4.2): service roles reach The Well over TLS only.
    local f="db/pg_hba.conf"
    backup "${f}"
    sed -i 's|^hostssl  all       all       172.28.1.0/24    scram-sha-256|host     all       all       172.28.1.0/24    scram-sha-256|' "${REPO_ROOT}/${f}"
    grep -q '^host     all       all       172.28.1.0/24' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_pq_groups() {
    # Contract (ADR-105): the Well on PG 18 negotiates X25519MLKEM768.
    # Drop the hybrid from the include, leaving only classical groups.
    local f="db/postgresql.pg18.conf.d/10-pq-groups.conf"
    backup "${f}"
    sed -i "s|^ssl_groups = 'X25519MLKEM768:|ssl_groups = '|" "${REPO_ROOT}/${f}"
    grep -q "^ssl_groups = 'X25519:prime256v1'$" "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_llm_requests() {
    # Contract (S-TWO-BRAINS Step 36): llm_requests is append-only even for
    # its owner. Drop the UPDATE/DELETE trigger from 030.
    local f="db/migrations/030_ops_llm_requests.sql"
    backup "${f}"
    sed -i '/^CREATE OR REPLACE TRIGGER trg_llm_requests_append_only$/,/EXECUTE FUNCTION well_append_only();$/d' "${REPO_ROOT}/${f}"
    ! grep -q 'trg_llm_requests_append_only' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_zhen_confirm() {
    # Contract (S-TWO-BRAINS Step 67): confirmation states move one way.
    # Drop the transition trigger. Since ADR-149 the table is built by 052
    # in unheaded_zhen (053 drops 031's copy), so the provocation goes there.
    local f="db/migrations/052_zhen_schema.sql"
    backup "${f}"
    sed -i '/^CREATE TRIGGER trg_zhen_confirm_transition/,/EXECUTE FUNCTION zhen_confirm_transition();$/d' "${REPO_ROOT}/${f}"
    ! grep -q 'TRIGGER trg_zhen_confirm_transition' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_zhen_agent_runs() {
    # Contract (S-TWO-BRAINS Step 202): one active run per card. Drop the
    # partial unique index, so a claim race has several winners. Since
    # ADR-149 the table is built by 052 in unheaded_zhen.
    local f="db/migrations/052_zhen_schema.sql"
    backup "${f}"
    sed -i '/zhen_agent_runs_one_active/d' "${REPO_ROOT}/${f}"
    ! grep -q 'zhen_agent_runs_one_active' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_zhen_captures() {
    # Contract (S-TWO-BRAINS Step 346): re-labelling is idempotent, one
    # label per (capture, kind, source row). Turn the UNIQUE into a no-op.
    # Since ADR-149 the table is built by 052 in unheaded_zhen.
    local f="db/migrations/052_zhen_schema.sql"
    backup "${f}"
    sed -i 's/CONSTRAINT zhen_capture_labels_once UNIQUE (capture_id, kind, source_ref)/CONSTRAINT zhen_capture_labels_once CHECK (true)/' "${REPO_ROOT}/${f}"
    grep -q 'zhen_capture_labels_once CHECK (true)' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_bff_sessions() {
    # Contract (ADR-114 N5): a login front writes sessions only in its own
    # name. Drop the view's check option, and one front's login can insert a
    # session that names another front.
    local f="db/migrations/056_app_bff_sessions.sql"
    backup "${f}"
    sed -i "s/^    WITH CASCADED CHECK OPTION;\$/;/" "${REPO_ROOT}/${f}"
    if grep -q "WITH CASCADED CHECK OPTION;" "${REPO_ROOT}/${f}"; then echo "provocation anchor missing in ${f}" >&2; return 1; fi
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_bff_front_roles() {
    # Contract (ADR-114 N5, note of 2026-12-24): the two later fronts' roles
    # reach the view of their own rows and nothing else. Grant one of them
    # the table, and it reads every front's sessions.
    local f="db/migrations/076_app_bff_front_roles.sql"
    backup "${f}"
    grep -q '^GRANT SELECT, INSERT, UPDATE .* ON bff_sessions_own$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
    printf '\nGRANT SELECT ON bff_sessions TO bff_tyrin;\n' >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_expectation_findings() {
    # Contract (ADR-116 R9, migration 077): nobody changes or removes a
    # record of a signal that stayed missing. Drop the UPDATE/DELETE trigger,
    # so the owner can.
    local f="db/migrations/077_ops_expectation_findings.sql"
    backup "${f}"
    sed -i '/^        CREATE TRIGGER trg_expectation_findings_append_only$/,/EXECUTE FUNCTION well_append_only();$/d' "${REPO_ROOT}/${f}"
    ! grep -q 'TRIGGER trg_expectation_findings_append_only' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
    grep -q 'TRIGGER trg_expectation_findings_no_truncate' "${REPO_ROOT}/${f}" || { echo "the provocation took the TRUNCATE trigger too in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_test_scripts_run() {
    # Contract: every test-*.sh is run by a workflow or listed. Leave the git
    # hooks' target in a comment only: five scripts nothing else runs.
    local f=".github/workflows/static-analysis.yml"
    backup "${f}"
    sed -i 's|^        run: make test-hooks$|        run: "true" # make test-hooks|' "${REPO_ROOT}/${f}"
    grep -q 'run: "true" # make test-hooks' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_test_scripts_list() {
    # Contract: the by-hand list names only scripts that exist and that no
    # workflow runs. List one that CI runs.
    local f="docs/policy/test-scripts-by-hand.tsv"
    backup "${f}"
    printf 'scripts/test-fetch-tool.sh\tby hand, because the meta-gate says so\n' >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_test_test_scripts_run() {
    # Contract: a run whose failure is thrown away is no run. Count it.
    local f="scripts/check-test-scripts-run.sh"
    backup "${f}"
    sed -i 's/^        if not lost:$/        if True:/' "${REPO_ROOT}/${f}"
    grep -qx '        if True:' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_test_compose_pids() {
    # Contract: a pids_limit of 0 or -1 is no limit. Hold only the ceiling.
    local f="scripts/check-compose-pids.sh"
    backup "${f}"
    sed -i 's/elif limit < 1 or limit > PER_SERVICE_MAX:/elif limit > PER_SERVICE_MAX:/' "${REPO_ROOT}/${f}"
    grep -q 'elif limit > PER_SERVICE_MAX:' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_test_host_settings() {
    # Contract: a unit that counts exit 1, a crash, as success is refused.
    # Look for exit 2 only.
    local f="scripts/check-host-settings.sh"
    backup "${f}"
    sed -i '/SuccessExitStatus\[\[:space:\]\]/s/)?\[12\](/)?[2](/' "${REPO_ROOT}/${f}"
    grep -q 'SuccessExitStatus.*)?\[2\](' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_gpl_classifier() {
    # Contract: GPL-2.0-only does not combine with this project. Call it GPL.
    local f="scripts/verify-gpl-boundary.sh"
    backup "${f}"
    sed -i 's/echo "GPL2_ONLY" ;;/echo "GPL" ;;/' "${REPO_ROOT}/${f}"
    ! grep -q 'echo "GPL2_ONLY"' "${REPO_ROOT}/${f}" || { echo "provocation anchor still present in ${f}" >&2; return 1; }
    grep -q '\*GPL-2.0\*) *echo "GPL" ;;' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_lab_netns() {
    # Contract: an interface that is not the lab's pair is a way out of it, and
    # status says so. Stop looking.
    local f="scripts/lab-netns.sh"
    backup "${f}"
    sed -i 's/^    if \[\[ -n \$extra \]\]; then$/    if false; then/' "${REPO_ROOT}/${f}"
    grep -qx '    if false; then' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the scripts' own words; invoked indirectly via REGISTRY dispatch
provoke_well_tyrin_audit() {
    # Contract (ADR-113 R8, 075): Tyrin's login reads its audit trail and
    # writes none of it. Grant it INSERT.
    local f="db/migrations/075_config_tyrin_verdict_audit.sql"
    backup "${f}"
    sed -i 's/^GRANT SELECT ON tyrin.verdict_audit TO tyrin_svc;$/GRANT SELECT, INSERT ON tyrin.verdict_audit TO tyrin_svc;/' "${REPO_ROOT}/${f}"
    grep -q '^GRANT SELECT, INSERT ON tyrin.verdict_audit' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_identity() {
    # Contract (S-FEDERATE Step 77): a public or OAuth-only user holds
    # observer or guest at most. Drop the role-row trigger from 069, so
    # admin for a public user goes in.
    local f="db/migrations/069_config_identity.sql"
    backup "${f}"
    sed -i '/^CREATE TRIGGER user_roles_bounded/,/EXECUTE FUNCTION identity.user_roles_bounded();$/d' "${REPO_ROOT}/${f}"
    ! grep -q '^CREATE TRIGGER user_roles_bounded' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_api_keys() {
    # Contract (S-IRON-GATE Step 105, ADR-103 §5): every API key expires
    # within 366 days of creation. Turn the cap into a no-op.
    local f="db/migrations/036_app_api_keys.sql"
    backup "${f}"
    sed -i "s/CHECK (expires_at <= created_at + interval '366 days')/CHECK (true)/" "${REPO_ROOT}/${f}"
    if grep -q "interval '366 days'" "${REPO_ROOT}/${f}"; then echo "provocation anchor missing in ${f}" >&2; return 1; fi
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_systemd_units() {
    # Contract (ADR-098 FND-003): systemd ignores nothing in deploy/systemd.
    # Restore the original mistake: a `~` on every group, of which systemd
    # honours only the first.
    local f="deploy/systemd/unheaded-timeguru.service"
    backup "${f}"
    sed -i 's/^SystemCallFilter=~@privileged @resources @reboot @module @swap$/SystemCallFilter=~@privileged ~@resources ~@reboot ~@module ~@swap/' "${REPO_ROOT}/${f}"
    grep -q '^SystemCallFilter=~@privileged ~@resources' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_unit_flags() {
    # Contract: a unit passes only flags its binary declares. Restore what
    # east's 1.0.0 unit passed.
    local f="deploy/systemd/unheaded-wotan.service"
    backup "${f}"
    sed -i 's|^    --http-port 18000 \\$|    --config /etc/unheaded/wotan.yaml \\\n&|' "${REPO_ROOT}/${f}"
    grep -q '^    --config ' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_unit_flags_relative() {
    # Contract: a unit whose binary defaults to a ./relative path runs from its
    # own state directory. Stop the gate looking, so unheaded-timeguru as east
    # ran it passes.
    local f="scripts/check-unit-flags.sh"
    backup "${f}"
    sed -i "s/^\t\tsource_has \"\$pkg\" '\"\\\\.\/\[A-Za-z\]' || continue$/\t\tcontinue/" "${REPO_ROOT}/${f}"
    ! grep -q 'source_has "$pkg"' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_git_mirror() {
    # Contract (FND-005): the mirror never loses a ref west deleted. Switch
    # to push --mirror, which prunes them.
    local f="scripts/backup/git-mirror.sh"
    backup "${f}"
    sed -i "s|push --quiet --force \"\$DEST\" '+refs/\*:refs/\*'|push --quiet --mirror \"\$DEST\"|" "${REPO_ROOT}/${f}"
    grep -q 'push --quiet --mirror' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_rotate_psk() {
    # Contract (ADR-105): a rotation that gets no handshake puts both hosts
    # back on the old PSK. Make the rollback a no-op.
    local f="scripts/wireguard/rotate-psk.sh"
    backup "${f}"
    sed -i 's/^rollback() {$/rollback() { return 0/' "${REPO_ROOT}/${f}"
    grep -q '^rollback() { return 0$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_hadolint() {
    # Contract: no new Dockerfile finding lands unrecorded. A RUN that cd's
    # instead of using WORKDIR (DL3003) in the root Dockerfile.
    local f="Dockerfile"
    backup "${f}"
    printf '\nRUN cd /tmp && ls\n' >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_vector_config() {
    # Contract (ADR-100 Phase 3): the log-volume/auth SLIs Vector builds are
    # pinned by config/vector/tests. Break the sudo failure pattern.
    local f="config/vector/vector.yaml"
    backup "${f}"
    sed -i 's|incorrect password attempts?|incorrect passwd attempts?|' "${REPO_ROOT}/${f}"
    grep -q 'incorrect passwd attempts?' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_store_backups() {
    # Contract (ADR-147 decision 6): a drill refuses a set whose bytes no
    # longer match its SHA256SUMS. Make the checksum step always pass.
    local f="scripts/backup/clickhouse-drill.sh"
    backup "${f}"
    sed -i 's|sha256sum -c --quiet --strict "../$NAME.SHA256SUMS" >/dev/null 2>&1)|true)|' "${REPO_ROOT}/${f}"
    ! grep -q 'sha256sum -c --quiet --strict' "${REPO_ROOT}/${f}" || { echo "provocation anchor still present in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_dashboard_logs_user() {
    # Contract (ADR-164 G2): the log viewer's user reads logs and writes none.
    local f="config/clickhouse/dashboard-logs-user.sh"
    backup "${f}"
    sed -i 's|^GRANT SELECT ON|GRANT SELECT, INSERT ON|' "${REPO_ROOT}/${f}"
    grep -q '^GRANT SELECT, INSERT ON' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_pihole_history() {
    # Contract (S-LOG-HARVEST Step 164c): a line the relay already shipped is
    # not imported again. Drop the relay's count from the load's condition.
    local f="scripts/pihole-history/load-lines.sql"
    backup "${f}"
    sed -i 's|i.msg_ordinal + l.shipped <= i.msg_total|i.msg_ordinal <= i.msg_total|' "${REPO_ROOT}/${f}"
    grep -q 'i.from_db = 0 AND i.msg_ordinal <= i.msg_total' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_lich_cargo_fuzz() {
    # Contract (ADR-062): a Rust libFuzzer target that crashes fails the run.
    # Make fuzz_mbc_decode panic on every input.
    local f="crates/monad-mbc/fuzz/fuzz_targets/fuzz_mbc_decode.rs"
    backup "${f}"
    sed -i 's#^fuzz_target!(|data: &\[u8\]| {$#&\n    panic!("lich meta-gate provocation {}", data.len());#' "${REPO_ROOT}/${f}"
    grep -q 'lich meta-gate provocation' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_deb_maintscripts() {
    # Contract (ADR-085 Phase 2): an apt upgrade leaves the service enabled.
    # Make prerm stop and disable on every call, as it used to.
    local f="scripts/lib/deb-maintscripts.sh"
    backup "${f}"
    sed -i 's/^remove|deconfigure)$/*)/' "${REPO_ROOT}/${f}"
    grep -q '^\*)$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_dependency_baseline() {
    # Contract (ADR-096 §3): no package enters the build unrecorded. Add one
    # to a tracked requirements file, as an assistant-suggested import would.
    local f="raft/requirements.txt"
    backup "${f}"
    printf 'meta-gate-probe-package==0.0.1\n' >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_unit_binaries() {
    # Contract (ADR-085): a unit runs only binaries build-binaries.sh builds.
    local f="deploy/systemd/unheaded-akira.service"
    backup "${f}"
    sed -i 's|^ExecStart=/usr/local/bin/akira |ExecStart=/usr/local/bin/akira-unbuilt |' "${REPO_ROOT}/${f}"
    grep -q '^ExecStart=/usr/local/bin/akira-unbuilt ' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_python_audit() {
    # Contract (ADR-096 §3): no unaccepted advisory in pinned Python
    # requirements. Pin a release with published advisories.
    local f="raft/requirements.txt"
    backup "${f}"
    printf 'jinja2==2.10\n' >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_js_lint() {
    # Contract (ADR-006): JavaScript is linted and a finding fails. Restore
    # the bug the first lint run found: a call to a function defined only
    # inside another file's IIFE (no-undef).
    local f="kanban/js/task-modal.js"
    backup "${f}"
    printf '\nfunction provokeSave() { return getFriendlyErrorMessage(new Error("x")); }\nwindow.provokeSave = provokeSave;\n' >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_gitleaks() {
    # Contract: a new secret in a tracked file fails. Plant an AWS access key
    # ID, assembled here so this script never contains one itself.
    local f="docs/compliance/SECRETS-SCAN.md"
    backup "${f}"
    printf '\naws_access_key_id = %s%s\n' "AKIA" "Q7ZK3M5R2TXW4P6N" >>"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_gitleaks_history() {
    # Contract (M5): only findings report; a scan that errored fails. Make
    # every exit status read as findings.
    local f="scripts/check-gitleaks.sh"
    backup "${f}"
    sed -i 's/^\t\*)$/\t*) exit 0 ;;\n\tnever)/' "${REPO_ROOT}/${f}"
    grep -q 'exit 0 ;;' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_gates_output() {
    # Contract: an INCONCLUSIVE row can be diagnosed. Send the clean run's
    # output back to /dev/null, as this script did until 2026-11-05.
    local f="scripts/check-gates-can-fail.sh"
    backup "${f}"
    sed -i 's|"${REPO_ROOT}/${gate}" >"${log}.clean.log" 2>&1 \|\| rc=$?|"${REPO_ROOT}/${gate}" >/dev/null 2>\&1 \|\| rc=$?|' "${REPO_ROOT}/${f}"
    grep -q '"${REPO_ROOT}/${gate}" >/dev/null 2>&1 || rc=' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_generate_sbom() {
    # Contract: the generator writes sbom/SBOM.md. Stop the full run writing it.
    local f="scripts/generate-sbom.sh"
    backup "${f}"
    sed -i '/^write_report$/d' "${REPO_ROOT}/${f}"
    ! grep -q '^write_report$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_sbom_version() {
    # Contract: a version bump fails until sbom/ is regenerated. Bump it.
    local f="debian/changelog"
    backup "${f}"
    sed -i '1s/^unheaded ([^)]*)/unheaded (99.0.0)/' "${REPO_ROOT}/${f}"
    grep -q '^unheaded (99.0.0)' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_fetch_tool() {
    # Contract: a binary keeps running while another gate fetches the same
    # tool. Unpack over it in place again.
    local f="scripts/lib/fetch-tool.sh"
    backup "${f}"
    sed -i 's|tar -xzf "$tarball" -C "$staging" "$member" \|\| rc=2|tar -xzf "$tarball" -C "$cache" "$member" \&\& cp "$cache/$member" "$staging/" \|\| rc=2|' "${REPO_ROOT}/${f}"
    grep -q -- '-C "$cache" "$member"' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_tool_freshness() {
    # Contract: release-pinned tools are not behind a release past its 7-day
    # cooldown. Pin oxlint back to a long-superseded release.
    local f="scripts/lib/tool-pins.sh"
    backup "${f}"
    sed -i 's/^OXLINT_VERSION="[^"]*"/OXLINT_VERSION="1.0.0"/' "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_alert_path() {
    # Contract (ADR-100): an urgency none alert reaches no one. Route
    # Alertmanager's default (urgency none, unlabelled) to the page receiver.
    local f="monitoring/alertmanager/alertmanager.yml"
    backup "${f}"
    python3 - "${REPO_ROOT}/${f}" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
old = "route:\n  receiver: none\n"
if old not in s:
    sys.exit("provocation anchor missing")
open(p, "w").write(s.replace(old, "route:\n  receiver: page\n"))
PY
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_alert_path_canary() {
    # Contract (ADR-116 R4): the delivery canary is listed nowhere. The mailer
    # no longer knows it by name, so it is one more open ticket.
    local f="cmd/alert-mailer/canary.go"
    backup "${f}"
    sed -i 's/if a\.Labels\["alertname"\] != m\.cfg\.Canary {/if true {/' "${REPO_ROOT}/${f}"
    grep -q 'if true {' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_alert_path_beat() {
    # Contract (ADR-116 R8): an old beat is never "all present". The daily line
    # believes a beat a thousand times longer than it may.
    local f="cmd/alert-mailer/line.go"
    backup "${f}"
    sed -i 's/now\.Sub(seen) <= lineFresh\*/now.Sub(seen) <= 1000*lineFresh*/' "${REPO_ROOT}/${f}"
    grep -q '1000\*lineFresh' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_image_tags() {
    # Contract (ADR-102): no image enters at a floating tag.
    local f="docker-compose.yml"
    backup "${f}"
    sed -i -E '0,/image: traefik:v3\.7\.19[^[:space:]]*/s//image: traefik:latest/' "${REPO_ROOT}/${f}"
    grep -q 'image: traefik:latest' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_evidence_pack() {
    # Contract (ADR-105, UH-EVID-01): a manifest reporting a CRITICAL CVE never
    # validates, is never signed, and never verifies. Flip the valid fixture
    # every E2E pack is built from.
    local f="cmd/yggdrasil-evidence/testdata/manifests/valid/minimal.yaml"
    backup "${f}"
    sed -i 's/^  critical: 0$/  critical: 1/' "${REPO_ROOT}/${f}"
    grep -q '^  critical: 1$' "${REPO_ROOT}/${f}"
}

provoke_crypto_inventory() {
    # Contract (ADR-105 decision 4): the checked-in CBOM is exactly what the
    # tree regenerates. Append one component the tree does not contain.
    local f="compliance/crypto/cbom.cdx.json"
    backup "${f}"
    jq '.components += [{"type":"cryptographic-asset","bom-ref":"meta-gate:1:probe","name":"meta-gate probe","cryptoProperties":{"assetType":"protocol","protocolProperties":{"type":"tls"}},"properties":[]}]' \
        "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" >"${REPO_ROOT}/${f}" || return 1
    grep -q 'meta-gate:1:probe' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_crypto_exceptions() {
    # Contract (ADR-159 ruling 5): a row below the profile says what it waits
    # for. Take the WireGuard entry's match away and its rows have no answer.
    local f="compliance/crypto/exceptions.yaml"
    backup "${f}"
    sed -i "s/^    - ' wireguard\$'$/    - ' no-such-kind\$'/" "${REPO_ROOT}/${f}"
    grep -q "no-such-kind" "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_crypto_rules() {
    # Contract (ADR-160): the crypto alert rules are the policy's thresholds.
    # Move one in both copies of the policy and leave the rules as they are.
    local f
    for f in config/crypto-policy.yaml pkg/cryptopolicy/crypto-policy.yaml; do
        backup "${f}"
        sed -i 's/^  cert_expiring_warn: 30d$/  cert_expiring_warn: 45d/' "${REPO_ROOT}/${f}"
        grep -q 'cert_expiring_warn: 45d' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
    done
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_pq_kex() {
    # Contract (ADR-105): no new classical-only key exchange. Plant an
    # untracked Go file pinning CurvePreferences to X25519 only; the lint sees
    # untracked files, so it must fail before the file is ever committed.
    local f="pkg/tls/zz_meta_gate_pq.go"
    backup "${f}"
    printf 'package tls\n\nimport stdtls "crypto/tls"\n\nvar metaGateProbe = &stdtls.Config{MinVersion: stdtls.VersionTLS13, CurvePreferences: []stdtls.CurveID{stdtls.X25519}}\n' >"${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_runbooks() {
    # Contract (ADR-024, S-TWO-BRAINS Phase 8): every runbook follows runbook/v1
    # unless its problem is baselined. Give a clean runbook a risk level the
    # schema does not have.
    local f="runbooks/observe/service-health-sweep.yaml"
    backup "${f}"
    sed -i 's/^  risk: low$/  risk: meta-gate-probe/' "${REPO_ROOT}/${f}"
    grep -q '^  risk: meta-gate-probe$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_spdx() {
    # Contract (S-TRUE-WIRE Phase 9): every tracked first-party .go/.rs file
    # carries an SPDX header. Plant a tracked .rs file without one (in no
    # module tree, so no build sees it).
    local f="crates/upc-api/src/meta_gate_probe.rs"
    backup "${f}"
    printf 'pub fn meta_gate_probe() {}\n' > "${REPO_ROOT}/${f}"
    git -C "${REPO_ROOT}" add -N "${f}" >/dev/null 2>&1  # gate reads git ls-files
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_ebpf_insns() {
    # Contract (ADR-012, S-TRUE-WIRE Phase 7): no program's verified
    # instruction count grows more than 10 % unreviewed. Cut shield-ebpf's
    # baseline rows by 20 %, so today's counts read as 25 % growth.
    local f="docs/policy/ebpf-insns-baseline.tsv"
    backup "${f}"
    awk -F'\t' 'BEGIN{OFS="\t"} NR>1 && $1 ~ /^shield-ebpf\// {$3=int($3*0.8)} {print}' "${REPO_ROOT}/${f}" >"${BACKUP_DIR}/insns.provoked"
    cp "${BACKUP_DIR}/insns.provoked" "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_dep_staleness() {
    # Contract (S-LOW-FRUIT Phase 10): a direct module >36 months old names
    # its findings-register entry. Drop FND-030 from yaml.v3's watch row.
    local f="docs/policy/dependency-watch.md"
    backup "${f}"
    sed -i 's/ · FND-030\*\*/**/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_go_env() {
    # Contract (S-LOW-FRUIT Phase 10): builds pin GOSUMDB. Drop the export from the Makefile.
    local f="Makefile"
    backup "${f}"
    sed -i '/^export GOSUMDB/d' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_mod_integrity() {
    # Contract (S-LOW-FRUIT Phase 10): lock files are as committed. Change one go.sum hash in the working tree.
    local f="go.sum"
    backup "${f}"
    sed -i '1s/h1:./h1:A/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_cargo_locked() {
    # Contract (S-LOW-FRUIT Phase 10): every cargo build is --locked. Drop --locked from CARGO_BUILD_FLAGS.
    local f="Makefile"
    backup "${f}"
    sed -i 's/^CARGO_BUILD_FLAGS := --release --locked/CARGO_BUILD_FLAGS := --release/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_netip() {
    # Contract (S-LOW-FRUIT Phase 8): the net.IP count never rises. Lower the
    # baseline by one, so today's count reads as one new use.
    local f="docs/policy/netip-baseline.txt"
    backup "${f}"
    awk '/^[0-9]+$/ {print $1 - 1; next} {print}' "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" >"${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_forwarded_headers() {
    # Contract (ADR-168 D2): one file reads a client's address from a header.
    # Plant a second reader, untracked, as a new file would be.
    local f="cmd/kanban-app/meta_gate_probe.go"
    backup "${f}"
    printf 'package main\n\nimport "net/http"\n\nfunc metaGateProbe(r *http.Request) string { return r.Header.Get("X-Real-IP") }\n' > "${REPO_ROOT}/${f}"
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_log_levels() {
    # Contract (ADR-168 D6): every program that logs takes LOG_LEVEL.
    local f="cmd/kev-poller/main.go"
    backup "${f}"
    sed -i '/logger\.MustStart(/d' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_mtls_links() {
    # Contract (ADR-168 D8, D11): every link has a row. Take Vector out of the
    # one that says it calls logstore-writer.
    local f="config/tls/links.yaml"
    backup "${f}"
    sed -i '/to: logstore-writer/s/, vector\]/]/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_mtls_links_off() {
    # Contract (ADR-168 D8): no file we ship turns the requirement off.
    local f="docker-compose.yml"
    backup "${f}"
    sed -i '0,/^\( *\)UNHEADED_TLS_ENABLED: "true"$/s//\1UNHEADED_TLS_ENABLED: "true"\n\1UNHEADED_TLS_MTLS_ENABLED: "false"/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_sbom_trend() {
    # Contract (native first, S-LOW-FRUIT Phase 8): the third-party count
    # never rises. Set go_components to one less than today's modules, so they
    # read as one added. One less than the BASELINE was the same thing only
    # while the baseline was exact: with one module gone and the line not
    # lowered, the provoked line met the count and the gate stayed green.
    local f="docs/policy/sbom-count-baseline.txt"
    backup "${f}"
    local now
    now="$(cd "${REPO_ROOT}" && go list -m all | tail -n +2 | wc -l)" && ((now > 1)) || { echo "provocation could not count the modules" >&2; return 1; }
    awk -F= -v now="${now}" '$1 == "go_components" {print $1 "=" now - 1; next} {print}' "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" >"${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_gen_man() {
    # Contract (S-LOW-FRUIT Phase 5): every binary answers --man unless the
    # shrink-only baseline lists it. Hide --man from cmdline.ParseSet, so
    # every page-producing binary stops answering.
    local f="pkg/cmdline/cmdline.go"
    backup "${f}"
    sed -i 's/if fs.Lookup("man") == nil {/if false {/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_unit_ceilings() {
    # Contract (S-LOW-FRUIT Phase 3): every unit running one of our Go
    # binaries sets MemoryMax and GOMEMLIMIT. Drop GOMEMLIMIT from Wotan's.
    local f="deploy/systemd/unheaded-wotan.service"
    backup "${f}"
    sed -i '/^Environment=GOMEMLIMIT=/d' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_unit_start_limits() {
    # Contract (ADR-147 SS3): every restarting unit can trip its start limit.
    # Without StartLimitIntervalSec, kev-poller (RestartSec 30s) falls back to
    # systemd's 10 s / 5 starts, which it can never reach.
    local f="deploy/systemd/unheaded-kev-poller.service"
    backup "${f}"
    sed -i '/^StartLimitIntervalSec=/d' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_unit_ceilings_compose() {
    # Contract (ADR-147 Phase 14): every compose service built from our
    # Dockerfile with a memory limit sets GOMEMLIMIT below it. Drop akira's.
    local f="docker-compose.yml"
    backup "${f}"
    awk '/^  akira:$/ {a=1} /^  [a-z][a-z0-9_-]*:$/ && !/^  akira:$/ {a=0} a && /^ *GOMEMLIMIT:/ {next} {print}' \
        "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" >"${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_unit_ceilings_compose_yaml() {
    # Contract (REV-7): a compose file the check cannot parse fails it. The
    # second file is the one broken: the first's "ok" lines used to carry
    # the count, and the parser's exit code was lost in a process
    # substitution, so the check passed.
    local f="monitoring/docker-compose.yml"
    backup "${f}"
    printf 'services:\n  broken: [unclosed\n' >>"${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_host_settings() {
    # Contract (S-WEST-GROUND, ADR-147 decision 12): west's sysctl source
    # reserves no huge pages. Set them back to 1024.
    local f="deploy/sysctl.d/99-unheaded-west.conf"
    backup "${f}"
    sed -i 's/^vm.nr_hugepages = 0$/vm.nr_hugepages = 1024/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_json_responses() {
    # Contract: no handler encodes JSON to its ResponseWriter. Put one back
    # in Wotan's topic publish, which still imports encoding/json for its
    # decoders, so the provoked file is one that builds.
    local f="services/wotan/internal/api/topics.go"
    backup "${f}"
    sed -i 's|httputil.WriteJSON(w, http.StatusCreated, map\[string\]interface{}{|json.NewEncoder(w).Encode(map[string]interface{}{|' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_http_timeouts() {
    # Contract (S-LOW-FRUIT Phase 2): every http.Server sets
    # ReadHeaderTimeout. Delete the field from timeguru's server.
    local f="services/timeguru/main.go"
    backup "${f}"
    sed -i '/ReadHeaderTimeout:/d' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_version_flag() {
    # Contract (ADR-111, S-LOW-FRUIT Phase 1): every binary answers
    # --version as "NAME (unheaded) VERSION". Drop "(unheaded)" from
    # cmdline.PrintVersion, so all 59 rebuilt binaries print the wrong shape.
    local f="pkg/cmdline/cmdline.go"
    backup "${f}"
    sed -i 's/"%s (unheaded) %s\\n"/"%s %s\\n"/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_usage_errors() {
    # Contract (ADR-111): an unknown option gets one line, the --help hint
    # and exit 2, never the flag package's "Usage of" dump. Let ParseSet's
    # flag set print to stderr again, so every binary built on it dumps.
    local f="pkg/cmdline/cmdline.go"
    backup "${f}"
    sed -i 's/^\tfs\.SetOutput(io\.Discard)$/\tfs.SetOutput(stderr)/' "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_trivy_misconfig() {
    # Contract (S-TRUE-WIRE Step 366): no IaC misconfiguration lands
    # unrecorded. Drop the first baseline row, so a finding the scan still
    # reports is no longer listed.
    local f="docs/policy/trivy-misconfig-baseline.tsv"
    backup "${f}"
    awk 'BEGIN{done=0} /^#/ || done {print; next} {done=1}' "${REPO_ROOT}/${f}" >"${BACKUP_DIR}/trivy.provoked"
    cp "${BACKUP_DIR}/trivy.provoked" "${REPO_ROOT}/${f}"
    cmp -s "${REPO_ROOT}/${f}" "${BACKUP_DIR}/$(echo "${f}" | tr '/' '_')" && { echo "provocation changed nothing in ${f}" >&2; return 1; }
    return 0
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_check_perf_regression() {
    # Contract (S-WELL-SPRING Phase 10, M-089): p99 may grow at most 20 % per
    # scenario. Widen the allowance so the fixture's +50 % run passes.
    local f="scripts/check-perf-regression.sh"
    backup "${f}"
    sed -i 's/^P99_GROWTH="1.20"$/P99_GROWTH="9.00"/' "${REPO_ROOT}/${f}"
    grep -q '^P99_GROWTH="9.00"$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_logstore_measure() {
    # Contract (S-LOG-WEEK-2, G5): a p50 and a p95 come from five finished runs
    # or more; fewer is NA and a failed reading. Drop the floor to zero, so a
    # query that finished twice inside its budget reads as a number.
    local f="scripts/logstore-measure.sh"
    backup "${f}"
    sed -i 's/^MIN_RUNS=5$/MIN_RUNS=0/' "${REPO_ROOT}/${f}"
    grep -q '^MIN_RUNS=0$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_boot_event() {
    # Contract (ADR-116): a boot with no orderly shutdown before it is an unclean end. Call it clean.
    local f="scripts/monitoring/boot-event.sh"
    backup "${f}"
    sed -i 's/^        previous=unclean$/        previous=clean/' "${REPO_ROOT}/${f}"
    grep -q -e '^        previous=clean$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_host_state() {
    # Contract (ADR-116): a container that restarts in a loop is not running. Take
    # Docker's own boolean again, which is true for one.
    local f="scripts/monitoring/host-state-textfile.sh"
    backup "${f}"
    sed -i 's/(if \$st == "running" then 1 else 0 end)/(if .State.Running then 1 else 0 end)/' "${REPO_ROOT}/${f}"
    grep -q -e '(if .State.Running then 1 else 0 end)' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_planned_stop() {
    # Contract (ADR-116): a mark that is past is dropped at the next write. Keep it.
    local f="scripts/monitoring/planned-stop.sh"
    backup "${f}"
    sed -i "s/awk -v now=\"\$now\" '\$2 > now'/cat/" "${REPO_ROOT}/${f}"
    grep -q -e '^        cat$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_user_units() {
    # Contract (ADR-116): a unit in the failed state is 1. Compare with another word.
    local f="scripts/monitoring/user-units-textfile.sh"
    backup "${f}"
    sed -i 's/(active == "failed")$/(active == "broken")/' "${REPO_ROOT}/${f}"
    grep -q -e '(active == "broken")' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_ci_status() {
    # Contract (ADR-116): another repository's red run is not a red develop. Write it
    # under the name the ci-develop SLO reads.
    local f="scripts/monitoring/ci-status-textfile.sh"
    backup "${f}"
    sed -i 's/echo "unheaded_ci_extra_run_success{/echo "unheaded_ci_run_success{/' "${REPO_ROOT}/${f}"
    grep -q -e 'echo "unheaded_ci_run_success{repo' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_wait_container() {
    # Contract (S-MONITOR-MONITORS fix list): a container that is starting is not up. Let
    # any answer of docker end the wait.
    local f="scripts/monitoring/wait-container.sh"
    backup "${f}"
    sed -i 's/healthy | running)/healthy | running | starting)/' "${REPO_ROOT}/${f}"
    grep -q -e 'running | starting)' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_daily_report() {
    # Contract (ADR-116): the push never replaces a commit it did not look at. Make it
    # a plain force.
    local f="scripts/monitoring/daily-report.sh"
    backup "${f}"
    sed -i 's/push -q --force-with-lease="[^"]*"/push -q --force/' "${REPO_ROOT}/${f}"
    grep -q -e 'push -q --force --' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2016,SC2317  # the script's own words; invoked indirectly via REGISTRY dispatch
provoke_monitoring_expect_report() {
    # Contract (ADR-116): the job outside is red a day after the last report. Let one
    # hold for ten days.
    local f="deploy/ci/daily-report/expect-report.yml"
    backup "${f}"
    sed -i 's/verify-report --pub here\/daily-report.pub --max-age 26h/verify-report --pub here\/daily-report.pub --max-age 260h/' "${REPO_ROOT}/${f}"
    grep -q -e '--max-age 260h' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_zhen_mcp() {
    # Contract (S-CHAMPION-HARDENING Step 201): without ZHEN_MCP_ALLOW_WRITE=1
    # the server lists eight read-only tools and file_write is refused. Turn
    # the write tools on unconditionally. The space after the colon is
    # gofmt's column alignment and moves when a longer field joins the
    # struct literal (codeIndexDir did, in S-ZHEN-POLISH): match any width.
    local f="cmd/zhen-mcp/main.go"
    backup "${f}"
    sed -i 's/^\([[:space:]]*\)allowWrite:[[:space:]]*getenv(envAllowWrite) == "1",$/\1allowWrite: true,/' "${REPO_ROOT}/${f}"
    grep -q '^[[:space:]]*allowWrite: true,$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_batch_apply() {
    # Contract (S-WELL-SPRING Phase 1, M-070): --from NNN refuses while an
    # older file is still pending (the ledger disagrees with the repo).
    # Make that branch unreachable.
    local f="scripts/well/batch-apply.sh"
    backup "${f}"
    sed -i 's/^\tif \[\[ -n "\$older" \]\]; then$/\tif [[ -n "$older" ]] \&\& false; then/' "${REPO_ROOT}/${f}"
    grep -q '^[[:space:]]*if \[\[ -n "\$older" \]\] && false; then$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_retention() {
    # Contract (S-WELL-SPRING Phase 4, retention policy v1): retention_runner
    # can read audit_events' timestamp and nothing else of it. Let it delete.
    local f="db/migrations/043_ops_retention.sql"
    backup "${f}"
    sed -i 's/^GRANT SELECT (occurred_at) ON audit_events TO retention_runner;$/GRANT SELECT (occurred_at), DELETE ON audit_events TO retention_runner;/' "${REPO_ROOT}/${f}"
    grep -q '^GRANT SELECT (occurred_at), DELETE ON audit_events TO retention_runner;$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_audit_chain() {
    # Contract (078, pkg/audit/chain): the version 2 hash covers who acted. It
    # did not in version 1, and nothing noticed. Leave the actor out again.
    local f="pkg/audit/chain/row.go"
    backup "${f}"
    sed -i '/^\tfield("actor_id", r.ActorID)$/d' "${REPO_ROOT}/${f}"
    ! grep -q '"actor_id", r.ActorID' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_audit_stream() {
    # Contract (ADR-167): the tap reads audit_events by its place in the chain.
    # Ask for the rows after the one it wants.
    local f="pkg/auditstream/tap/events.go"
    backup "${f}"
    sed -i 's/WHERE chain_seq >= \$1 ORDER/WHERE chain_seq > $1 ORDER/' "${REPO_ROOT}/${f}"
    grep -q 'chain_seq > \$1 ORDER' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_health_partitions() {
    # Contract (063): a month leaves the online table only when the newest
    # well-retention run names it. Stop asking.
    local f="db/migrations/063_ops_health_transitions_archive.sql"
    backup "${f}"
    sed -i "s/^    IF NOT coalesce(run.detail #> '{partition,past}' @> to_jsonb(part), false) THEN\$/    IF false THEN/" "${REPO_ROOT}/${f}"
    grep -q '^    IF false THEN$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_health_bridge() {
    # Contract (015, 061): the bridge writes as ops_writer. Take its INSERT on
    # the partitioned table away.
    local f="db/migrations/061_ops_health_transitions_partitions.sql"
    backup "${f}"
    sed -i 's/^    GRANT SELECT, INSERT ON service_health_transitions TO ops_writer;$/    GRANT SELECT ON service_health_transitions TO ops_writer;/' "${REPO_ROOT}/${f}"
    grep -q '^    GRANT SELECT ON service_health_transitions TO ops_writer;$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_log_events() {
    # Contract (S-E1-LIVE Step 279, migration 048): log_writer inserts log
    # rows and cannot read them back. Let it read.
    local f="db/migrations/048_ops_log_events.sql"
    backup "${f}"
    sed -i 's/^        GRANT INSERT ON log_events TO log_writer;$/        GRANT INSERT, SELECT ON log_events TO log_writer;/' "${REPO_ROOT}/${f}"
    grep -q '^        GRANT INSERT, SELECT ON log_events TO log_writer;$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_logstore_budget() {
    # Contract (S-LOG-WEEK-2, G5): the server ends a run that would pass the
    # reading's time budget. Set no timeout, so the sixth run of five that fit
    # finishes late and is counted.
    local f="scripts/logstore-measure.sh"
    backup "${f}"
    sed -i "s/'SET statement_timeout = :left_ms;'/'SET statement_timeout = 0;'/" "${REPO_ROOT}/${f}"
    grep -q "'SET statement_timeout = 0;'" "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_slo_definitions() {
    # Contract (S-WELL-SPRING Phase 3, migration 040): an SLO objective is
    # strictly between 0 and 1. Turn the CHECK into a no-op.
    local f="db/migrations/040_ops_slo_definitions.sql"
    backup "${f}"
    sed -i 's/CHECK (objective > 0 AND objective < 1)/CHECK (true)/' "${REPO_ROOT}/${f}"
    if grep -q 'objective > 0 AND objective < 1' "${REPO_ROOT}/${f}"; then echo "provocation anchor missing in ${f}" >&2; return 1; fi
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_deploy_journal() {
    # Contract (S-WELL-SPRING Phase 2, migration 039): the chaos journal is
    # append-only. Drop its UPDATE/DELETE trigger, so the owner can edit it.
    local f="db/migrations/039_ops_deploy_chaos.sql"
    backup "${f}"
    sed -i '/^CREATE OR REPLACE TRIGGER trg_chaos_journal_append_only$/,/EXECUTE FUNCTION well_append_only();$/d' "${REPO_ROOT}/${f}"
    ! grep -q 'TRIGGER trg_chaos_journal_append_only' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_zhen_conversations() {
    # Contract (S-ZHEN-POLISH, migration 045): a conversation's client is
    # web or cli. Turn the CHECK into a no-op. Since ADR-149 the table is
    # built by 052 in unheaded_zhen.
    local f="db/migrations/052_zhen_schema.sql"
    backup "${f}"
    sed -i "s/CHECK (client IN ('web', 'cli'))/CHECK (true)/" "${REPO_ROOT}/${f}"
    if grep -q "client IN ('web', 'cli')" "${REPO_ROOT}/${f}"; then echo "provocation anchor missing in ${f}" >&2; return 1; fi
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_zhen_app() {
    # Contract (S-ZHEN-GO gate G8): what a person typed reaches
    # zhen_conversations only through pkg/zhencapture. Drop the redaction of
    # a turn's text from the web app.
    local f="cmd/zhen-app/internal/well/well.go"
    backup "${f}"
    sed -i '/^\tt.Content, _ = zhencapture.Redact(t.Content)$/d' "${REPO_ROOT}/${f}"
    ! grep -q 'Redact(t.Content)' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_board_writers() {
    # Contract: a card is written only as its writer saw it. Drop the version
    # from the update's condition, so an edit on an old card goes through.
    local f="pkg/database/kanban_store.go"
    backup "${f}"
    sed -i '/^\t\t\tprogress    = COALESCE/,/RETURNING/s/ AND updated_at = \$2 / AND $2::timestamptz IS NOT NULL /' "${REPO_ROOT}/${f}"
    grep -q 'AND \$2::timestamptz IS NOT NULL' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_well_zhen_database() {
    # Contract (S-ZHEN-SWITCH Step 196, ADR-149): 053 drops Zhen's tables
    # from unheaded_app only after their rows were copied. Turn the
    # "rows not copied" refusal into a no-op.
    local f="db/migrations/053_app_drop_zhen.sql"
    backup "${f}"
    sed -i "s/^    IF total > 0 AND rec = '' THEN$/    IF false THEN/" "${REPO_ROOT}/${f}"
    grep -q '^    IF false THEN$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_image_digests() {
    # Contract (L23): a pinned compose image keeps its digest. Drop one.
    local f="docker-compose.yml"
    backup "${f}"
    sed -i -E '0,/(image: traefik:v3\.7\.19)@sha256:[0-9a-f]{64}/s//\1/' "${REPO_ROOT}/${f}"
    grep -qE 'image: traefik:v3\.7\.19$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_image_drift() {
    # Contract (ADR-117 step 5): what runs is what the compose file pins. The
    # running side is the state prepare_gate recorded from the clean tree, so
    # moving the file's pin is the host and the file disagreeing.
    local f="docker-compose.yml"
    backup "${f}"
    sed -i -E '0,/(image: grafana\/grafana):11\.5\.10@sha256:/s//\1:11.5.0@sha256:/' "${REPO_ROOT}/${f}"
    grep -qE 'image: grafana/grafana:11\.5\.0@sha256:' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_nosec_ratchet() {
    # Contract (L20): gosec suppressions may only shrink. Add one.
    local f="pkg/database/config.go"
    backup "${f}"
    printf '\n// #nosec G101 -- meta-gate provocation\n' >>"${REPO_ROOT}/${f}"
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_test_nosec_ratchet() {
    # Contract (L20): a gosec config file is one way round the count. Stop
    # looking for it, so its case sees the ratchet pass.
    local f="scripts/check-nosec-ratchet.sh"
    backup "${f}"
    sed -i 's/(nosec-tag|conf|exclude-dir/(nosec-tag|exclude-dir/' "${REPO_ROOT}/${f}"
    ! grep -q 'nosec-tag|conf|' "${REPO_ROOT}/${f}" || { echo "provocation anchor still present in ${f}" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_compose_publish_bind() {
    # Contract (M11): a compose publish names an internal address. Drop the
    # address from one, which is how every bare publish got there.
    backup "docker-compose.yml"
    sed -i 's|"127.0.0.1:8428:8428"|"8428:8428"|' "${REPO_ROOT}/docker-compose.yml"
    grep -q '"8428:8428"' "${REPO_ROOT}/docker-compose.yml"
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_test_compose_publish_bind() {
    # Contract (M11): an address with an empty-is-fine default is not a promise.
    # Accept the colon-less form again, so its case sees the gate pass.
    local f="scripts/check-compose-publish-bind.sh"
    backup "${f}"
    sed -i 's/\[A-Za-z0-9_\]\*:-(\[^}\]\*)/[A-Za-z0-9_]*:?-([^}]*)/' "${REPO_ROOT}/${f}"
    grep -q ':?-(\[^}\]\*)' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_compose_secrets() {
    # Contract (M-201.6): no compose file holds a credential. Write Grafana's
    # admin password into the main file, which is how the one in tomb/ sat.
    backup "docker-compose.yml"
    sed -i 's|^\(      GF_SECURITY_ADMIN_PASSWORD: \).*$|\1meta-gate-probe|' "${REPO_ROOT}/docker-compose.yml"
    grep -q '^      GF_SECURITY_ADMIN_PASSWORD: meta-gate-probe$' "${REPO_ROOT}/docker-compose.yml" || { echo "provocation anchor missing in docker-compose.yml" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_root_in_container_dirs() {
    # Contract (review of 2026-12-26): a root unit's script reads nothing by
    # name in a directory a container writes. Give the drill its old line back:
    # LATEST read in ClickHouse's own directory, which printed what a link
    # there pointed to.
    local f="scripts/backup/clickhouse-drill.sh"
    backup "${f}"
    sed -i 's|cat "$ROOT/LATEST" 2>/dev/null|cat "$DROP/LATEST" 2>/dev/null|' "${REPO_ROOT}/${f}"
    grep -q 'cat "$DROP/LATEST"' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_argv_secrets() {
    # Contract (2026-12-26): no script puts a secret's value in an argument.
    # Give set-role-passwords.sh, which names the variable only, the value.
    local f="scripts/well/set-role-passwords.sh"
    backup "${f}"
    sed -i 's| PW "$C"| PW="${!var}" "$C"|' "${REPO_ROOT}/${f}"
    grep -q ' PW="${!var}" "$C"' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_test_compose_secrets() {
    # Contract (M-201.6): a literal default is a literal. Count ${X:-anything}
    # as a variable again, so its case sees the gate pass.
    local f="scripts/check-compose-secrets.sh"
    backup "${f}"
    sed -i 's/(?::?\\?\[^}\]\*|:?-)?/(?::?\\?[^}]*|:?-[^}]*)?/' "${REPO_ROOT}/${f}"
    grep -q ':?-\[^}\]\*)?' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_scrape_publish() {
    # Contract (M11): what Victoria scrapes at the gateway is published there.
    backup "docker-compose.yml"
    sed -i '/UNHEADED_GATEWAY_BIND:-172.17.0.1}:18000:18000/d' "${REPO_ROOT}/docker-compose.yml"
    ! grep -q 'UNHEADED_GATEWAY_BIND:-172.17.0.1}:18000' "${REPO_ROOT}/docker-compose.yml"
}
# shellcheck disable=SC2317  # invoked indirectly via REGISTRY dispatch
provoke_yggdrasil_anchor() {
    # Contract (OS-FORK-DISCIPLINE §8): the anchor names a real Debian
    # release. Name one that is not.
    local f="nix/yggdrasil/anchor.nix"
    backup "${f}"
    sed -i 's/^  codename = "bookworm";$/  codename = "meta-gate-probe";/' "${REPO_ROOT}/${f}"
    grep -q '^  codename = "meta-gate-probe";$' "${REPO_ROOT}/${f}" || { echo "provocation anchor missing in ${f}" >&2; return 1; }
}

REGISTRY="
check-gosec-ratchet|provoke_gosec_ratchet|fast|an un-baselined rule appended to the workflow exclusion list
check-nosec-ratchet|provoke_nosec_ratchet|fast|one more #nosec in pkg/database/config.go
test-check-nosec-ratchet|provoke_test_nosec_ratchet|fast|check-nosec-ratchet.sh no longer refusing gosec -conf
check-manifest-yaml|provoke_manifest_yaml|fast|a tracked manifest that does not parse
check-secrets-baseline|provoke_secrets_baseline|fast|a new fingerprint appended to .gitleaksignore
check-python-syntax|provoke_python_syntax|fast|a syntax error in a tracked .py file
check-timeline-freshness|provoke_timeline_freshness|fast|MAX_AGE_DAYS=-1, which nothing can satisfy
check-ruff|provoke_ruff|fast|an F841 unused local in a tracked, non-vendored .py
check-clippy|provoke_clippy|slow|a clippy violation in crates/upc-api
bpf-verifier-check|provoke_bpf_verifier_check|slow|an undefined symbol in ebpf/flow-tracker
verify-gpl-boundary|provoke_verify_gpl_boundary|fast|an AGPL license on a non-first-party Cargo.toml
check-compose-log-caps|provoke_compose_log_caps|fast|a compose service with its logging block stripped
check-log-sources|provoke_log_sources|fast|a systemd unit file with no row in config/logging/sources.yaml
check-expectations|provoke_expectations|fast|a systemd timer with no row in config/monitoring/expectations.yaml
check-monitors-can-fail|provoke_monitors_can_fail|fast|an alert rule with no test that fires it
check-monitors-can-fail|provoke_monitors_empty_case|fast|an alert whose only test expects nothing (exp_alerts: [])
check-monitors-can-fail|provoke_monitors_list_grows|fast|a new evaluator excused by a new line in docs/policy/monitors-unprovoked.txt
check-artifact-freshness|provoke_artifact_freshness|fast|a row of docs/adr/ADR-INDEX.md taken out of its mirror, wiki/ADR-Index.md
check-artifact-freshness|provoke_artifact_freshness_compare|fast|a series taken out of the keep list, which its generator would write (a compared row)
check-artifact-freshness|provoke_artifact_freshness_digest|fast|a dependency manifest changed and sbom/INPUTS.sha256 left as it was (a row judged by a digest of its inputs)
check-artifact-freshness|provoke_artifact_freshness_register|fast|an entry of compliance/findings/register.yaml for a source no control declares
check-artifact-freshness|provoke_artifact_freshness_no_row|fast|a scripts/gen-* script with no artifact row in the registry
test-check-artifact-freshness|provoke_test_artifact_freshness|fast|the freshness gate no longer calling a document too old while its input has changed
test-check-monitors-can-fail|provoke_test_monitors_can_fail|fast|the monitors gate taking an empty exp_alerts for a firing case
check-haproxy-cfg|provoke_haproxy_cfg|slow|req.hdr(X-Trace-Id) restored in the internal haproxy config's log-format (needs docker)
check-compose-hardening|provoke_compose_hardening|fast|dashboard-backend with read_only removed
check-compose-pids|provoke_compose_pids|fast|pids_limit removed from the ground anchor
check-systemd-units|provoke_systemd_units|fast|the ignored per-group ~ restored in unheaded-timeguru.service
check-unit-flags|provoke_unit_flags|fast|--config, which wotan does not declare, restored in unheaded-wotan.service
check-compose-bind-nesting|provoke_compose_bind_nesting|fast|ADR-091's original initdb bind nesting, recreated
check-compose-publish-bind|provoke_compose_publish_bind|fast|victoria's 8428 published with no address
test-check-compose-publish-bind|provoke_test_compose_publish_bind|fast|the publish gate accepting \${X-127.0.0.1}, whose empty value binds every interface
check-root-in-container-dirs|provoke_root_in_container_dirs|fast|clickhouse-drill.sh reading LATEST in the directory ClickHouse's container writes
check-argv-secrets|provoke_argv_secrets|fast|set-role-passwords.sh passing docker exec a role's password by value
check-compose-secrets|provoke_compose_secrets|fast|grafana's admin password written as a literal in docker-compose.yml
test-check-compose-secrets|provoke_test_compose_secrets|fast|the secrets gate accepting \${X:-admin}, a literal default
check-scrape-publish|provoke_scrape_publish|fast|wotan's publish on docker0's gateway dropped, so Victoria's scrape is refused
check-tmp-log-baseline|provoke_tmp_log_baseline|fast|a /tmp log path not present in the baseline set
live-path-inventory|provoke_live_path_inventory|fast|a new main package outside cmd/ absent from docs/LIVE-PATHS.md
check-no-client-golang|provoke_no_client_golang|fast|an untracked Go file importing prometheus/client_golang
check-well-migrations|provoke_well_migrations|fast|an untracked migration file the MANIFEST does not route
check-well-lint|provoke_well_lint|fast|service code that runs CREATE TABLE at startup (a new ddl-outside-ledger finding)
check-kanban-genesis|provoke_kanban_genesis|fast|a Genesis card title edited in db/seed/kanban-genesis.json without re-rendering migration 034
check-actions-pinned|provoke_actions_pinned|fast|actions/checkout unpinned back to @v4 in security.yml
check-http-auth|provoke_http_auth|fast|an untracked HTTP listener in a package without pkg/auth
test-check-http-auth|provoke_test_http_auth|fast|check-http-auth.sh no longer looking for pkg/tls's wrappers
test-upc-regression-build|provoke_upc_regression_build|fast|the ascend build verdict back to a pipe into grep, which pipefail skips on a failed build
check-ci-verdicts|provoke_ci_verdicts|fast|Security Gate's body recording a failed need and carrying on
test-check-ci-verdicts|provoke_test_ci_verdicts|fast|one rule of check-ci-verdicts.sh switched off, so its cases see the gate pass
check-test-scripts-run|provoke_test_scripts_run|fast|make test-hooks left only in a comment, so five test scripts run nowhere
check-test-scripts-run|provoke_test_scripts_list|fast|a script CI runs listed as run by hand
test-check-test-scripts-run|provoke_test_test_scripts_run|fast|the test-scripts gate counting a call followed by || true
test-check-compose-pids|provoke_test_compose_pids|fast|the pid gate taking a pids_limit of 0 or -1, which is no limit
test-check-host-settings|provoke_test_host_settings|fast|the host-settings gate letting its unit count exit 1, a crash, as success
test-gpl-boundary-classifier|provoke_gpl_classifier|fast|GPL-2.0-only classified as plain GPL
test-lab-netns|provoke_lab_netns|fast|lab-netns.sh status not looking for a third interface (needs user namespaces, or sudo)
check-dependency-baseline|provoke_dependency_baseline|fast|an unrecorded package added to raft/requirements.txt
check-unit-binaries|provoke_unit_binaries|fast|unheaded-akira.service pointed at a binary nothing builds
check-image-tags|provoke_image_tags|fast|traefik:v3.7.19 floated back to traefik:latest in docker-compose.yml
check-image-digests|provoke_image_digests|fast|traefik's digest dropped from docker-compose.yml
check-image-drift|provoke_image_drift|fast|Grafana's pin moved to another tag in docker-compose.yml while the recorded host state still runs 11.5.10
check-crypto-inventory|provoke_crypto_exceptions|fast|the exception list no longer covers the WireGuard rows
check-crypto-inventory|provoke_crypto_rules|fast|a certificate threshold moved in the crypto policy without regenerating the alert rules
check-crypto-inventory|provoke_crypto_inventory|fast|a component the tree does not contain appended to compliance/crypto/cbom.cdx.json
check-pq-kex|provoke_pq_kex|fast|an untracked Go file pinning CurvePreferences to X25519 only (classical key exchange)
check-python-audit|provoke_python_audit|fast|jinja2==2.10 (five published advisories) pinned in raft/requirements.txt
check-js-lint|provoke_js_lint|fast|the first lint run's real bug restored: a call to a function another file's IIFE hides (no-undef)
check-gitleaks|provoke_gitleaks|fast|an AWS access key ID appended to a tracked doc (downloads the pinned gitleaks once)
test-check-gitleaks-history|provoke_gitleaks_history|fast|check-gitleaks.sh --history treating a failed scan as findings (downloads the pinned tool)
test-check-unit-flags|provoke_unit_flags_relative|fast|check-unit-flags.sh no longer reading relative defaults, so a unit with no working directory passes
test-check-gates-can-fail|provoke_gates_output|fast|a clean run's output sent back to /dev/null, so an INCONCLUSIVE row names nothing
check-sbom-version|provoke_sbom_version|fast|debian/changelog bumped with sbom/ left as it was
test-generate-sbom|provoke_generate_sbom|fast|generate-sbom.sh's full run no longer writing sbom/SBOM.md, as from 2026-03-15
test-fetch-tool|provoke_fetch_tool|fast|fetch-tool.sh unpacking over the cached binary in place, as it did until 2026-11-05
check-tool-freshness|provoke_tool_freshness|fast|oxlint pinned back to 1.0.0, long past the 7-day cooldown (needs the GitHub API)
check-hadolint|provoke_hadolint|slow|a RUN that cd's (DL3003) appended to the root Dockerfile (needs docker)
test-deb-maintscripts|provoke_deb_maintscripts|fast|prerm disabling the service on every call, upgrades included
test-vector-config|provoke_vector_config|slow|the sudo auth-failure pattern in config/vector/vector.yaml edited so its test no longer matches (needs docker)
test-pihole-history|provoke_pihole_history|slow|pihole-history's load no longer skipping the lines the relay already holds (needs docker)
test-dashboard-logs-user|provoke_dashboard_logs_user|slow|the log viewer's ClickHouse user also granted INSERT
lich-cargo-fuzz|provoke_lich_cargo_fuzz|slow|fuzz_mbc_decode panicking on every input (nightly Rust; LICH_FUZZ_SECONDS=5 shortens it)
backup/test-git-mirror|provoke_git_mirror|fast|git-mirror.sh switched to push --mirror, which prunes refs east must keep
wireguard/test-rotate-psk|provoke_rotate_psk|fast|the rollback branch of rotate-psk.sh made a no-op
well/test-compliance-schema|provoke_well_compliance_schema|slow|audit_events' TRUNCATE guard removed from 015 (needs docker)
well/test-migrate|provoke_well_migrate|slow|the runner's drift refusal removed, so apply runs past an edited file (needs docker)
well/test-backup-restore|provoke_well_backup_restore|slow|db-backup.sh leaving unheaded_ops out of the set (needs docker)
well/test-offsite-check|provoke_well_offsite_check|fast|offsite-check.sh counting a set without SHA256SUMS as good
well/test-config|provoke_well_config|slow|pg_hba letting service roles in without TLS (needs docker)
well/test-pq-groups|provoke_well_pq_groups|slow|the hybrid group removed from the PG18 ssl_groups include (needs docker)
well/test-llm-requests|provoke_well_llm_requests|slow|llm_requests' UPDATE/DELETE trigger removed from 030 (needs docker)
well/test-zhen-confirm|provoke_well_zhen_confirm|slow|the one-way transition trigger removed from 052 (needs docker)
well/test-zhen-agent-runs|provoke_well_zhen_agent_runs|slow|the one-active-run index removed from 052, so a claim race has several winners (needs docker)
well/test-zhen-captures|provoke_well_zhen_captures|slow|the one-label-per-source UNIQUE on zhen_capture_labels turned into CHECK (true) in 052 (needs docker)
well/test-api-keys|provoke_well_api_keys|slow|the 366-day expiry cap on api_keys turned into CHECK (true) in 036 (needs docker)
well/test-tyrin-audit|provoke_well_tyrin_audit|slow|tyrin_svc granted INSERT on its own audit trail in 075 (needs docker)
well/test-identity|provoke_well_identity|slow|the role-row trigger dropped from 069, so a public user can be made admin (needs docker)
well/test-bff-sessions|provoke_well_bff_sessions|slow|the check option dropped from bff_sessions_own in 056, so one front can write a session in another's name (needs docker)
well/test-bff-front-roles|provoke_well_bff_front_roles|slow|the sessions table granted to bff_tyrin in 076, so one front can read every front's sessions (needs docker)
well/test-expectation-findings|provoke_well_expectation_findings|slow|the UPDATE/DELETE trigger removed from 077, so the owner can rewrite the record of a missing signal (needs docker)
check-ebpf-loads|provoke_ebpf_loads|slow|canary-ebpf reading a packet byte before its bounds check, a real verifier rejection (needs sudo)
test-go-root|provoke_go_root|slow|pkg/ebpf OpenPinnedMap no longer refuses a per-CPU map, which only a root test reaches (needs sudo)
test-honeypot-personas|provoke_honeypot_personas|slow|the decoy machines' egress table rendered with policy accept, so a persona can start a flow out (needs sudo)
check-prometheus-rules|provoke_prometheus_rules|slow|HostDiskAlmostFull's threshold edited so its tested case no longer fires (needs docker)
check-prometheus-rules|provoke_prom_keep_list|fast|a rule reads a series the keep-list lacks
check-prometheus-rules|provoke_module_rules|slow|a module rule test expects the wrong label (needs docker)
check-prometheus-rules|provoke_prom_config|slow|prometheus.yml globs module rules through a directory wildcard, which Prometheus refuses to load (needs docker)
monitoring/test-alert-path|provoke_alert_path|slow|Alertmanager's default route (urgency none) sent to the page receiver (needs docker)
monitoring/test-alert-path|provoke_alert_path_canary|slow|the mailer taking the delivery canary for a ticket (needs docker)
monitoring/test-alert-path|provoke_alert_path_beat|slow|the daily line saying all present over a beat that is minutes too old (needs docker)
backup/test-store-backups|provoke_store_backups|slow|clickhouse-drill.sh's SHA256SUMS check made to always pass, so a damaged set drills clean (needs docker)
check-evidence-pack|provoke_evidence_pack|fast|a valid fixture manifest edited to report one CRITICAL CVE
check-runbooks|provoke_runbooks|fast|a clean runbook given a risk level runbook/v1 does not have
nix/yggdrasil/scripts/yggdrasil-verify-anchor|provoke_yggdrasil_anchor|fast|anchor.nix's codename set to a name that is not a Debian release
test-check-perf-regression|provoke_check_perf_regression|fast|check-perf-regression.sh's p99 allowance widened from 20 % to 800 %, so the fixture's slow run passes
monitoring/test-boot-event|provoke_monitoring_boot_event|fast|boot-event.sh calling a boot after a power loss clean (fakes)
monitoring/test-host-state-textfile|provoke_monitoring_host_state|fast|host-state-textfile.sh taking Docker's Running boolean, so a restart loop reads as running (fakes)
monitoring/test-planned-stop|provoke_monitoring_planned_stop|fast|planned-stop.sh keeping a mark whose time is over (fakes)
monitoring/test-user-units-textfile|provoke_monitoring_user_units|fast|user-units-textfile.sh never seeing a failed unit (fakes)
monitoring/test-ci-status-textfile|provoke_monitoring_ci_status|fast|ci-status-textfile.sh writing another repository's run under the name the ci-develop SLO reads (fakes)
monitoring/test-wait-container|provoke_monitoring_wait_container|fast|wait-container.sh taking a container that is still starting for one that is up (fakes)
monitoring/test-daily-report|provoke_monitoring_daily_report|fast|daily-report.sh pushing with a plain --force (fakes)
monitoring/test-expect-report|provoke_monitoring_expect_report|fast|the job that waits for the daily report taking one for ten days (fakes)
test-logstore-measure|provoke_logstore_measure|fast|logstore-measure.sh's floor of five finished runs dropped to zero, so two runs inside the budget read as a p95 (stubs; about a minute a run)
check-zhen-mcp|provoke_zhen_mcp|fast|cmd/zhen-mcp enabling file_write without ZHEN_MCP_ALLOW_WRITE=1 (builds the server; needs go and jq)
well/test-batch-apply|provoke_well_batch_apply|slow|batch-apply.sh's --from refusal (older file still pending) made unreachable (needs docker)
well/test-retention|provoke_well_retention|slow|retention_runner granted DELETE on audit_events in 043 (needs docker)
well/test-audit-chain|provoke_well_audit_chain|slow|the actor left out of the version 2 hash of audit_events (needs docker)
well/test-audit-stream|provoke_well_audit_stream|slow|the tap of audit_events reading from behind the row it wants (needs docker)
well/test-health-partitions|provoke_well_health_partitions|slow|063's archive function no longer asking whether the newest retention run names the month (needs docker)
well/test-health-bridge|provoke_well_health_bridge|slow|ops_writer's INSERT on service_health_transitions removed from 061 (needs docker)
well/test-log-events|provoke_well_log_events|slow|log_writer granted SELECT on log_events in 048 (needs docker)
well/test-logstore-budget|provoke_well_logstore_budget|slow|logstore-measure.sh setting no statement_timeout, so a run past the time budget finishes and is counted (needs docker)
well/test-slo-definitions|provoke_well_slo_definitions|slow|the objective-in-(0,1) CHECK turned into CHECK (true) in 040 (needs docker)
well/test-deploy-journal|provoke_well_deploy_journal|slow|chaos_journal's UPDATE/DELETE trigger removed from 039 (needs docker)
well/test-zhen-conversations|provoke_well_zhen_conversations|slow|the web-or-cli CHECK on zhen_conversations.client turned into CHECK (true) in 052 (needs docker)
well/test-zhen-app|provoke_well_zhen_app|slow|cmd/zhen-app no longer redacting a turn's text before the insert (needs docker, go and openssl)
well/test-board-writers|provoke_well_board_writers|slow|an edit of a card written whatever its updated_at is now (needs docker, go, curl and python3)
well/test-zhen-database|provoke_well_zhen_database|slow|053's refusal to drop zhen tables whose rows were not copied turned into IF false (needs docker)
check-ebpf-insns|provoke_ebpf_insns|slow|shield-ebpf's verified-instruction baseline cut by 20 %, so today's counts read as 25 % growth (needs sudo on the baseline's kernel; in CI on any other, the recorded numbers)
check-spdx|provoke_spdx|fast|a tracked .rs file with no SPDX header
check-trivy-misconfig|provoke_trivy_misconfig|slow|the first row of the trivy misconfig baseline dropped, so a finding the scan still reports is unlisted (needs docker and the network once for the pinned checks bundle)
check-dep-staleness|provoke_dep_staleness|fast|FND-030 dropped from yaml.v3's row in dependency-watch.md, so a 53-month-old module on an input boundary has no register entry (needs the module proxy)
check-go-env|provoke_go_env|fast|export GOSUMDB removed from the Makefile
check-mod-integrity|provoke_mod_integrity|fast|one go.sum hash changed in the working tree (runs go mod verify)
check-cargo-locked|provoke_cargo_locked|fast|--locked dropped from the Makefile's CARGO_BUILD_FLAGS
check-log-levels|provoke_log_levels|fast|logger.MustStart removed from kev-poller's main
check-forwarded-headers|provoke_forwarded_headers|fast|a second Go file that reads X-Real-IP
check-mtls-links|provoke_mtls_links|fast|the row for Vector's link to logstore-writer without Vector
check-mtls-links|provoke_mtls_links_off|fast|a compose service that asks nobody for a certificate
check-netip|provoke_netip|fast|the net.IP baseline lowered by one, so today's count reads as a new use
check-sbom-trend|provoke_sbom_trend|fast|go_components baseline set one below today's modules, so they read as one added (needs go)
gen-man|provoke_gen_man|fast|the hidden --man flag removed from cmdline.ParseSet, so no binary answers it (builds all 60; needs go)
check-unit-ceilings|provoke_unit_ceilings|fast|GOMEMLIMIT removed from unheaded-wotan.service
check-unit-start-limits|provoke_unit_start_limits|fast|StartLimitIntervalSec removed from unheaded-kev-poller.service
check-unit-ceilings|provoke_unit_ceilings_compose|fast|GOMEMLIMIT removed from the akira service
check-unit-ceilings|provoke_unit_ceilings_compose_yaml|fast|monitoring/docker-compose.yml no longer parses
check-module-binds|provoke_module_binds|fast|zhen-agentd bound to 0.0.0.0
check-host-settings|provoke_host_settings|fast|vm.nr_hugepages set back to 1024 in west's sysctl source
check-http-timeouts|provoke_http_timeouts|fast|ReadHeaderTimeout deleted from timeguru's http.Server
check-json-responses|provoke_json_responses|fast|Wotan's topic publish encodes straight to its ResponseWriter again (needs go)
check-version-flag|provoke_version_flag|fast|cmdline.PrintVersion stripped of its (unheaded) marker, so every rebuilt binary prints the wrong shape (builds 60: 55 under cmd/, 5 shipped from services/; needs go)
check-usage-errors|provoke_usage_errors|fast|cmdline.ParseSet lets the flag package print to stderr again, so a bad option dumps raw usage (builds all; needs go)
check-gates-can-fail|SELF|self|this script — see the self-exemption note
"

# ---------------------------------------------------------------------------
# NOT a gate. These are referenced by CI/runbooks but produce an ARTIFACT or
# perform an ACTION; they have no pass/fail contract to provoke. Listed
# explicitly rather than filtered by a pattern, so adding one is a decision
# someone made on purpose.
# ---------------------------------------------------------------------------
NOT_A_GATE="
generate-sbom|emits an SBOM; failure surfaces in the jobs that consume it
well/batch-apply|applies the Well's pending migrations behind a backup set (a runbook names it); an operator's tool, not a verdict: its refusals are proven by well/test-batch-apply
build-all-debs|produces .deb artifacts
build-sealed-cask|produces a sealed image
kanban-git-link|writes kanban links, no verdict
drift-detect|reports drift; alerts-only by design (pkg/enkrateia contract)
qa-smoke|prints a score for a human to compare against the previous batch
ci-python-lock|regenerates .github/ci-python/requirements.txt (uv in a throwaway container); no verdict of its own: check-tool-freshness and the --require-hashes installs are the gates
ci-install-tools|installs pinned syft/grype/cosign for CI jobs (lib/tool-pins + lib/fetch-tool, which the check-* scripts also use); no verdict of its own
lib/logpath|prints the durable log path for a service (ADR-092); no verdict of its own
lib/deb-maintscripts|generates the .deb maintainer scripts (build-all-debs); proven by test-deb-maintscripts
rolling-previous|records what rolling-upgrade moves and puts it back; no verdict of its own, proven by tests/runbooks/test_rolling_rollback.py
apt-repo|keeps the signed apt repo on west (runbooks/deploy/apt-repo-publish.yaml); its refusals and signatures are proven by tests/apt/apt_repo_test.sh (security.yml)
well/set-role-passwords|sets role passwords from the environment (runbooks); no verdict of its own
well/set-role-limits|sets role connection limits from the environment; no verdict of its own, proven by tests/scripts/test_set_role_limits.py
fuzz-go-targets|fuzzes every Go target for a few seconds; the verdict on a target is go's, and that none is lost is proven by tests/scripts/test_fuzz_go_targets.py
ci-annotate|runs a command and shows why it failed as an annotation; the verdict is the command's (tests/scripts/test_ci_annotate.py)
lib/fetch-tool|library sourced by ci-install-tools and the check-* scripts (download once, sha256 on every use); no verdict of its own
lib/tool-pins|version, sha256 and digest pins sourced by lib/fetch-tool, the check-* scripts and security.yml's trivy step; no verdict of its own (check-tool-freshness is the gate on it)
verify-release|verifies a published release by tag (needs the network and a real release); its pass/fail contract is proven offline by tests/release/verify_release_test.sh (CI job release-verify)
well/make-tls|makes TLS material outside the repo; exercised by well/test-config, no verdict of its own
db-backup|writes a backup set (runbooks/data/postgresql-backup-restore.yaml); its refusals and the set it writes are proven by well/test-backup-restore
well/restore-drill|needs a backup set to run; its refusals are provoked by well/test-backup-restore (flipped byte, wrong count, unlisted dump)
monitoring/maintenance|creates or ends an Alertmanager silence for planned work (ADR-100); no verdict of its own
monitoring/wait-container|waits for a container before a timer's job (unheaded-wait-container@.service); no verdict of its own, proven by test-wait-container
monitoring/host-state-textfile|writes container and unit state for node_exporter's textfile collector (unheaded-host-state.timer); no verdict of its own, proven by test-host-state-textfile
monitoring/user-units-textfile|writes the account's failed user units for huginn (the user timer unheaded-user-units); no verdict of its own, proven by test-user-units-textfile
monitoring/planned-stop|marks a container stop as planned so ContainerStopped and the SLOs do not count it; no verdict of its own, proven by test-planned-stop
monitoring/boot-event|records each boot of the host for the daily digest (unheaded-boot-event.service); no verdict of its own, proven by test-boot-event
logstore-measure|takes one reading of the two log stores on the host (S-LOG-WEEK-2; the user timer unheaded-logstore-measure); exit 1 is a reading with an NA in it, not a verdict on the tree. Proven by test-logstore-measure (stubs) and well/test-logstore-budget (a throwaway server)
build-binaries|builds the unit binaries (make binaries, build-all-debs); its --check-units verdict is check-unit-binaries
wireguard/rotate-psk|rotates the WireGuard PSK on west/east (dry run unless --apply); its rollback and refusals are proven by wireguard/test-rotate-psk
wireguard/psk-gate|forced command for the rotation key on east (DP-05); what it lets through and what it refuses are proven by wireguard/test-rotate-psk
well/test-converge-live-app|compares the live Well (or a restored set) with a fresh bootstrap; needs that Well, runbook verify step
probe-tls-groups|prints the negotiated group for an endpoint; the Go handshake tests (pkg/tls/pqtest, ADR-105) are the gate
zhen-mcp|launches the Zhen MCP server for Claude Code (.mcp.json, runbooks/security/mcp-write-exec-enablement.yaml); no verdict of its own
backup/git-mirror|pushes every ref to the bare repo on east (FND-005; the timer); its check verdict and the no-prune contract are proven by backup/test-git-mirror
check-perf-regression|compares perf/v1 reports with the committed baseline; needs reports from a running stack (ci-local CI_LOCAL_PERF=1), so its verdict is proven on fixtures by test-check-perf-regression
ci-local|runs the CI pipeline's gates locally (Makefile ci-local, security.yml); every verdict belongs to the gate it calls
gen-dev-certs|generates the gitignored dev CA and per-service TLS material (ADR-105, FND-017); no verdict of its own
lib/deb-packages|the .deb package table sourced by build-all-debs (ADR-026); proven by test-deb-maintscripts and build-all-debs --control
zhen-morning-report|prints the overnight worker's report (S-CHAMPION-HARDENING Phase 13); exit 1 means no report, not a verdict
"

# ---------------------------------------------------------------------------
# Gates we CANNOT provoke here. Each needs sudo, a live BPF/XDP attach, or real
# hardware, so a sandbox result would be meaningless.
#
# Listed, never silently skipped — that distinction is the whole point. If one
# of these becomes runnable in CI, move it into REGISTRY with a provocation.
# ---------------------------------------------------------------------------
NEEDS_HARDWARE="
ascend-linux-smoke|attaches XDP and boots the UPC; needs sudo + a live kernel
check-ebpf-size-pin|needs the build host's pinned Rust nightly (CI's floats: byte sizes are not comparable there); proven by hand 2026-10-27: size edit exit 1, other toolchain exit 2
verify-binding-rune|verifies a sealed-cask image that must be built first; its refusals (appended byte, unsigned cask, wrong build key) are proven by tests/sealed-cask/round_trip_test.sh (CI job sealed-cask-verify)
yggdrasil-verify-overlay|verifies a built overlay image not present in the sandbox
east-bootstrap|bootstraps the EAST host over ssh (WireGuard, BGP, LXD services); needs both hosts
wireguard/setup-wireguard|deploys the WireGuard IPv6 overlay on west and east over ssh with sudo; needs both hosts
wireguard/verify-wireguard|checks the live overlay (handshakes, latency, routes) over ssh; needs both hosts
"

# provoke_* function|why its gate must answer 2 ("could not run"), not 1.
EXPECTS_BROKEN="
"

list_lookup() {
    printf '%s\n' "$2" | awk -F'|' -v k="$1" '$1==k {print $2; exit}'
}

# Every scripts/*.sh a workflow, runbook or smoke script invokes,
# plus every check-*.sh by convention.
#
# Discovery is deliberately NOT a filename glob. The first version globbed
# scripts/check-*.sh, which meant bpf-verifier-check.sh — a real gate, trusted
# by ascend-linux-smoke.sh and by the post-kernel-upgrade runbook — was
# invisible to it. It had exactly the defect this script exists to catch: cargo
# could exit 101 and it still printed "GATE: PASSED". Naming is a convention;
# what CI and the runbooks actually run is the fact.
discover_candidates() {
    {
        grep -rhoE '(\./)?scripts/[A-Za-z0-9._/-]+\.sh' \
            .github/workflows/ runbooks/ scripts/*smoke*.sh 2>/dev/null \
            | sed 's|^\./||' | sed 's|^scripts/||' | sed 's|\.sh$||'
        find scripts -maxdepth 1 -name 'check-*.sh' -printf '%f\n' 2>/dev/null | sed 's|\.sh$||'
    } | sort -u
}

registry_lookup() {
    printf '%s\n' "${REGISTRY}" | awk -F'|' -v k="$1" '$1==k {print; exit}'
}

# The registry rows this run covers, by name. --shard K/N keeps every Nth row,
# counting slow and fast rows apart so each shard gets its share of the slow
# ones. Rows are spread by position, so a new row moves others between shards:
# which shard proves a gate is not stable, that every gate is proven is.
gate_rows() {
    printf '%s\n' "${REGISTRY}" | awk -F'|' 'NF>=3' | sort -t'|' -k1,1 |
        awk -F'|' -v k="${SHARD_K}" -v n="${SHARD_N}" \
            '{ i = ($3 == "slow") ? slow++ : fast++; if (i % n == k - 1) print }'
}

if [ "${MODE}" = "--list" ]; then
    echo "Registered provocations:"
    gate_rows | awk -F'|' 'NF>=4 {printf "  %-26s %-5s %s\n", $1, $3, $4}'
    exit 0
fi

echo "============================================================"
echo "  META-GATE: proving every gate can actually fail"
echo "============================================================"
echo

# ---------------------------------------------------------------------------
# Coverage FIRST, before the dirty-tree refusal.
#
# This check mutates nothing, and a newly added gate arrives UNTRACKED — so
# refusing on a dirty tree first would hide the one message the author of that
# gate most needs to see. Order matters: read-only checks before safety
# refusals that exist to protect mutation.
# ---------------------------------------------------------------------------
UNREGISTERED=""
for name in $(discover_candidates); do
    [ -f "scripts/${name}.sh" ] || continue          # referenced but absent elsewhere
    [ -n "$(registry_lookup "${name}")" ] && continue
    [ -n "$(list_lookup "${name}" "${NOT_A_GATE}")" ] && continue
    [ -n "$(list_lookup "${name}" "${NEEDS_HARDWARE}")" ] && continue
    UNREGISTERED="${UNREGISTERED} ${name}"
done

if [ -n "${UNREGISTERED}" ]; then
    echo "  FAIL: gate script(s) with no classification:"
    for u in ${UNREGISTERED}; do echo "    ${u}"; done
    echo
    echo "  A gate nobody has proven can fail is exactly the defect this"
    echo "  script exists to catch, so an unclassified gate is a build"
    echo "  failure rather than reduced coverage. Put it in exactly one of:"
    echo
    echo "    REGISTRY        + a provoke_* fn that plants a violation"
    echo "    NOT_A_GATE      + why it has no pass/fail contract"
    echo "    NEEDS_HARDWARE  + what it needs that a sandbox lacks"
    echo "============================================================"
    exit 1
fi

# A row whose script is gone proves nothing, and dropping it in silence reads
# as a full pass. Judged for every row, whatever --only or --shard selects.
GONE=""
for name in $(printf '%s\n' "${REGISTRY}" | awk -F'|' 'NF>=3 {print $1}'); do
    [ -f "scripts/${name}.sh" ] || [ -f "${name}.sh" ] || GONE="${GONE} ${name}"
done
if [ -n "${GONE}" ]; then
    echo "  FAIL: registry row(s) whose script does not exist:${GONE}"
    echo "  Name the script's new path, or take the row out with its provocation."
    exit 1
fi

# Only now, immediately before the first mutation. A git that cannot answer is
# not a clean tree.
if ! tree_state="$(git status --porcelain)"; then
    echo "  REFUSING TO RUN: git status failed, so nothing says the tree is clean."
    exit 2
fi
if [ -n "${tree_state}" ]; then
    echo "  REFUSING TO RUN: working tree is dirty."
    echo
    echo "  This script deliberately plants violations in tracked files and"
    echo "  restores them afterwards. On a dirty tree a restore would clobber"
    echo "  your uncommitted work. Commit or stash first."
    echo
    git status --short | sed 's/^/    /'
    exit 2
fi

# row_output LOG: under a row that is not a clean verdict, name the file and
# show the end of it, so the row can be diagnosed once this run is gone. On a
# GitHub runner it is an annotation too, which can be read without a login.
# shellcheck source=scripts/lib/annotate.sh
source "${REPO_ROOT}/scripts/lib/annotate.sh"
row_output() {
    echo "      output: ${1}"
    tail -n 20 "${1}" | sed 's/^/      | /'
    annotate "gate ${name}, $(basename "${1}" .log)" "${1}"
}

# says_broken NAME: the script's own text can exit 2. Comments do not count.
says_broken() {
    local f="scripts/${1}.sh"
    [ -f "${f}" ] || f="${1}.sh"
    awk '/^[[:space:]]*#/ {next}
        /(^|[^[:alnum:]_$-])((exit|return)[[:space:]]+2|sys\.exit\(2\)|rc=2)([^[:alnum:]]|$)/ {found = 1}
        END {exit !found}' "${f}"
}

# check-ebpf-insns refuses (exit 2) on any kernel but the baseline's, by design:
# counts from another verifier are not comparable. A CI runner is never on that
# kernel, and what it can prove is the gate's logic, so there the gate runs on
# the recorded numbers instead of a load: clean they match, provoked they read
# as growth. The row says so, and the settings reach this gate's two runs only.
# Anywhere else a kernel change stays a refusal: a host that can load must
# measure, or its baseline is compared with itself.
prepare_gate() {
    GATE_ENV=()
    ROW_NOTE=""
    if [ "${1}" = "check-image-drift" ]; then
        # check-image-drift reads the containers of the host it runs on. A CI
        # runner has none, and west's are not the tree under test, so both of
        # this gate's runs judge the state the clean tree implies: clean it
        # matches the files, provoked the file has moved away from it.
        "${REPO_ROOT}/scripts/check-image-drift.sh" --expected >"${BACKUP_DIR}/drift.state" || return 0
        GATE_ENV=("IMAGE_DRIFT_STATE=${BACKUP_DIR}/drift.state")
        ROW_NOTE=", on the state the clean tree implies, no docker"
        return 0
    fi
    [ "${1}" = "check-ebpf-insns" ] || return 0
    [ "${CI:-}" = "true" ] || return 0
    local f="docs/policy/ebpf-insns-baseline.tsv" kernel
    kernel="$(awk -F'\t' 'NR==2 {print $4}' "${f}")"
    [ "${kernel}" != "$(uname -r)" ] || return 0
    awk -F'\t' 'BEGIN{OFS="\t"} NR>1 && NF>=3 {print $1, $2, $3}' "${f}" >"${BACKUP_DIR}/insns.recorded"
    GATE_ENV=(EBPF_INSNS_ANY_KERNEL=1 "EBPF_INSNS_FROM=${BACKUP_DIR}/insns.recorded")
    ROW_NOTE=", on the recorded numbers, no load"
}

# ---------------------------------------------------------------------------
# Run each gate: must PASS clean, then must FAIL when provoked.
# ---------------------------------------------------------------------------
# One pass per registry ROW, not per name: a gate with two provocations
# (check-prometheus-rules, check-unit-ceilings) has two rows, and a lookup by
# name ran its first one twice (S-WASTE-OUT Phase 14). Rows come on fd 3, so
# a gate that reads stdin cannot eat them.
while IFS= read -r entry <&3; do
    name="${entry%%|*}"
    # A registry name is scripts/<name>.sh, or a repo path without .sh for
    # a gate that lives elsewhere (nix/yggdrasil/scripts/...).
    gate="scripts/${name}.sh"
    [ -f "${gate}" ] || gate="${name}.sh"
    [ -n "${ONLY}" ] && [ "${name}" != "${ONLY}" ] && continue
    prepare_gate "${name}"
    fn="$(echo "${entry}" | cut -d'|' -f2)"
    speed="$(echo "${entry}" | cut -d'|' -f3)"

    if [ "${fn}" = "SELF" ]; then
        # Self-exemption, and the only one. This script cannot provoke itself
        # without recursing forever. Its own "can it fail?" is covered by the
        # unregistered-gate check above, which is exercised every time a new
        # check-*.sh lands without a provocation.
        printf '  %-26s %s\n' "${name}" "SELF (covered by the unregistered-gate check)"
        continue
    fi

    if [ "${speed}" = "slow" ] && [ "${MODE}" = "--quick" ]; then
        printf '  %-26s %s\n' "${name}" "SKIPPED (--quick)"
        SKIPPED=$((SKIPPED + 1))
        continue
    fi

    # GitHub's runner has an OpenSSL before 3.5, without ML-KEM; the test needs
    # one that has it. It is proven where it runs, in ci-local.sh.
    if [ "${name}" = "well/test-pq-groups" ] && [ "${CI:-}" = "true" ] &&
        ! openssl list -kem-algorithms 2>/dev/null | grep -qi mlkem768; then
        printf '  %-26s %s\n' "${name}" "SKIPPED (this runner's OpenSSL has no ML-KEM)"
        SKIPPED=$((SKIPPED + 1))
        continue
    fi

    CHECKED=$((CHECKED + 1))
    printf '  %-26s ' "${name}"

    # Phase 1 — green on a clean tree. If it is already red, the provocation
    # result would be meaningless.
    log="${GATE_LOG_DIR}/${name//\//_}.${fn}"
    rc=0
    env "${GATE_ENV[@]}" "${REPO_ROOT}/${gate}" >"${log}.clean.log" 2>&1 || rc=$?
    if [ "${rc}" -ne 0 ]; then
        echo "INCONCLUSIVE — already failing on a clean tree (exit ${rc})"
        row_output "${log}.clean.log"
        FAILURES=$((FAILURES + 1))
        continue
    fi

    # Phase 2 — plant the violation.
    DID_PROVOKE=1
    if ! "${fn}" >"${log}.provoke.log" 2>&1; then
        # It may have changed a file before it failed. Left there, the next
        # row runs on it and a second backup of the file keeps the violation.
        restore_touched
        echo "ERROR — provocation ${fn} could not be applied"
        row_output "${log}.provoke.log"
        FAILURES=$((FAILURES + 1))
        continue
    fi

    # Phase 3 — it must now fail.
    if [ "${name}" = "check-timeline-freshness" ]; then
        run_timeline_freshness >"${log}.provoked.log" 2>&1
    else
        env "${GATE_ENV[@]}" "${REPO_ROOT}/${gate}" >"${log}.provoked.log" 2>&1
    fi
    rc=$?

    # Phase 4 — restore before judging, so a verdict never leaves debris.
    restore_touched

    broken_ok="$(list_lookup "${fn}" "${EXPECTS_BROKEN}")"
    if [ "${rc}" -eq 0 ]; then
        echo "FAIL — PASSED WHILE VIOLATED"
        row_output "${log}.provoked.log"
        FAILURES=$((FAILURES + 1))
    elif [ -z "${broken_ok}" ] && { [ "${rc}" -eq 2 ] || [ "${rc}" -ge 124 ]; }; then
        echo "BROKE — the provoked gate could not run, so it found nothing (exit ${rc})"
        row_output "${log}.provoked.log"
        FAILURES=$((FAILURES + 1))
    elif [ -n "${broken_ok}" ] && [ "${rc}" -ne 2 ]; then
        echo "FAIL — must say that it could not run (exit 2), exits ${rc}"
        row_output "${log}.provoked.log"
        FAILURES=$((FAILURES + 1))
    else
        echo "OK — bites when provoked (exit ${rc}${ROW_NOTE})"
        rm -f "${log}.clean.log" "${log}.provoke.log" "${log}.provoked.log"
    fi
done 3< <(gate_rows)

# Print these EVERY run. A gate we cannot test is a real gap in coverage, and a
# gap you cannot see is indistinguishable from one that does not exist.
echo
echo "  Not provable here (needs sudo / live XDP / real hardware):"
printf '%s\n' "${NEEDS_HARDWARE}" | awk -F'|' 'NF>=2 {printf "    %-26s %s\n", $1, $2}'

NO_BROKEN_CODE="$(gate_rows | cut -d'|' -f1 | sort -u | while IFS= read -r name; do
    [ -z "${ONLY}" ] || [ "${name}" = "${ONLY}" ] || continue
    says_broken "${name}" || echo "${name}"
done)"
if [ -n "${NO_BROKEN_CODE}" ]; then
    echo
    echo "  No exit code of their own for \"could not run\" (judged by their text), so a"
    echo "  provocation that only breaks them may read as caught:"
    printf '%s\n' "${NO_BROKEN_CODE}" | sed 's/^/    /'
fi

echo
if [ "${FAILURES}" -gt 0 ]; then
    echo "============================================================"
    echo "  FAIL: ${FAILURES} gate(s) not proven to bite"
    echo "============================================================"
    echo
    echo "  A gate that stays green while its own contract is violated is"
    echo "  worse than no gate: it produces confidence without evidence."
    echo "  Fix the gate, then re-run. If the provocation itself is wrong,"
    echo "  fix the provocation — but prove the gate bites some other way"
    echo "  first."
    echo "============================================================"
    exit 1
fi

if [ "${CHECKED}" -eq 0 ]; then
    echo "FAIL: no gate was run. ${ONLY:+--only ${ONLY} }${SHARD:+--shard ${SHARD} }matched no runnable registered gate (see --list)."
    exit 1
fi

echo "PASS: ${CHECKED} gate(s) proven to fail when violated${SKIPPED:+, ${SKIPPED} skipped}."
exit 0
