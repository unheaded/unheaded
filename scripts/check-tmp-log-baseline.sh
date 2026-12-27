#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# check-tmp-log-baseline.sh — the set of /tmp log paths may only SHRINK.
#
# ADR-092 moves every service log to /var/log/unheaded/<service>/, off /tmp,
# which is world-writable (any local user can pre-create or truncate a log a
# privileged process later opens), cleared on reboot (post-mortem evidence destroyed exactly when it is wanted), tmpfs on
# some hosts (logs consume RAM), and covered by no rotation.
#
# Existing paths may be removed, none may be added. The three in the list were
# there all along: until 2026-12-27 this gate did not read a path with a
# variable in its name.
#
# COMPARES THE PATH SET, NOT A COUNT.
#
# scripts/check-secrets-baseline.sh learned this the hard way and says so:
# comparing totals lets someone delete one entry and add another with the
# total unchanged, so the gate stays green while a new one lands. Membership
# is the property that matters. Removals always pass and lower the ceiling.
#
# Docs are deliberately out of scope. Battle plans and session notes record
# what commands were actually run; rewriting them would be falsifying a
# record, not migrating a call site. Only executable and config surfaces count.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
MANIFEST="${REPO_ROOT}/docs/policy/tmp-log-baseline.txt"
# shellcheck source=scripts/lib/sets.sh
source "${REPO_ROOT}/scripts/lib/sets.sh"

cd "$REPO_ROOT" || exit 2

# Executable and config surfaces only — the things that actually run.
# references/timeline.{yaml,json} mirror the timeline's prose (a record).
# A path may go through directories and hold a variable, $svc or ${KEY}.
files="$(git ls-files '*.sh' '*.py' '*.go' '*.yaml' '*.yml' '*.service' '*.nix' ':!references/timeline.*')"
[[ -n "$files" ]] || { echo "check-tmp-log-baseline: git lists no file here; refusing to pass on nothing" >&2; exit 2; }
# xargs exits 123 when some batch has no match, which is no error.
current="$(tr '\n' '\0' <<<"$files" \
    | { xargs -0r grep -ohE '/tmp/([A-Za-z0-9_*./-]|\$\w+|\$?\{\w+\})*\.log\b' || [[ $? -eq 123 ]]; } \
    | sort -u)" || { echo "check-tmp-log-baseline: the search failed; no verdict" >&2; exit 2; }

baseline=""
if [[ -f "$MANIFEST" ]]; then
    baseline="$(grep -vE '^(#|[[:space:]]*$)' "$MANIFEST" | sort -u)"
fi
# Anything present now that is not in the baseline is a NEW /tmp log path.
added="$(set_comm -23 "$current" "$baseline")" || exit 2
removed="$(set_comm -13 "$current" "$baseline")" || exit 2

if [[ "${1:-}" == "--update" ]]; then
    if [[ -f "$MANIFEST" && -n "$added" ]]; then
        echo "[REFUSED] --update only shrinks. New /tmp log path(s):" >&2
        printf '%s\n' "$added" | sed 's/^/         /' >&2
        exit 1
    fi
    mkdir -p "$(dirname "$MANIFEST")"
    {
        echo "# /tmp log paths remaining, per ADR-092. This set may only SHRINK."
        echo "# Regenerate after migrating call sites: scripts/check-tmp-log-baseline.sh --update"
        echo "# Adding a path here is not a fix — it is how the ratchet stops working."
        printf '%s\n' "$current"
    } >"$MANIFEST"
    echo "[UPDATED] $MANIFEST ($(printf '%s\n' "$current" | grep -c . ) paths)"
    exit 0
fi

if [[ ! -f "$MANIFEST" ]]; then
    echo "[FAIL] $MANIFEST is missing; create it with: $0 --update" >&2
    exit 1
fi

if [[ -n "$added" ]]; then
    echo "[FAIL] new /tmp log path(s) added (ADR-092):" >&2
    printf '%s\n' "$added" | sed 's/^/         /' >&2
    echo >&2
    echo "       /tmp is world-writable, cleared on reboot, and unrotated." >&2
    echo "       Write to /var/log/unheaded/<service>/ instead." >&2
    echo "       Do NOT add the path to $MANIFEST — that defeats the ratchet." >&2
    exit 1
fi

n_current="$(printf '%s\n' "$current" | grep -c .)"
n_baseline="$(printf '%s\n' "$baseline" | grep -c .)"

if [[ -n "$removed" ]]; then
    echo "[PASS] ${n_current} /tmp log paths remain, down from ${n_baseline}. Migrated:"
    printf '%s\n' "$removed" | sed 's/^/         /'
    echo
    echo "       Lower the ceiling: $0 --update"
    exit 0
fi

if [[ "$n_current" -eq 0 ]]; then
    echo "[PASS] no /tmp log paths (ADR-092 call-site migration complete; the gate now refuses any new one)"
else
    echo "[PASS] ${n_current} /tmp log paths, unchanged from the baseline (ADR-092 migration pending)"
fi
