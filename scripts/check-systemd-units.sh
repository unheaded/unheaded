#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Every unit file in deploy/systemd is read by systemd exactly as written.
# systemd does not fail on a directive it cannot use: it logs "... is not
# known, ignoring" and runs the service without it. That is how 13 units shipped
# `SystemCallFilter=~@privileged ~@resources ...`, where only @privileged was
# ever denied (FND-003, ADR-098). This gate runs `systemd-analyze verify` on
# all of them in one run and fails on any complaint about the unit itself, except that its
# binary is not installed on this machine.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DIR="${1:-${REPO_ROOT}/deploy/systemd}"
command -v systemd-analyze >/dev/null || { echo "check-systemd-units: systemd-analyze not found" >&2; exit 2; }

shopt -s nullglob
units=("$DIR"/*.service "$DIR"/*.timer "$DIR"/*.path "$DIR"/*.socket)
[[ ${#units[@]} -gt 0 ]] || { echo "check-systemd-units: no units in $DIR; refusing to pass vacuously" >&2; exit 2; }

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# verify UNIT...: what systemd says about these units. It names one by its path
# ("/p/x.service:12: Unknown key") or by its name alone ("x.service: Service has
# no ExecStart="; a template as x@test_instance.service). Lines about any other
# unit are not this gate's, and the binary is expected to be absent here.
verify() {
	{ systemd-analyze verify "$@" 2>&1 || true; } >"$WORK/said"
	printf '%s\n' "$@" | awk '
		NR == FNR { path[$0] = 1; n = $0; sub(/.*\//, "", n); name[n] = 1; next }
		/is not executable|No such file or directory/ { next }
		{ who = $1; sub(/:([0-9]+:)*$/, "", who); sub(/@test_instance\./, "@.", who) }
		who in path || who in name
	' - "$WORK/said"
}

# A systemd-analyze that cannot start here says nothing about any unit, which
# reads like 98 clean ones: it must find both kinds of fault in this one first.
printf '[Service]\nNoSuchKey=1\n' >"$WORK/canary.service"
[[ "$(verify "$WORK/canary.service" | wc -l)" -ge 2 ]] || {
	echo "check-systemd-units: systemd-analyze verify does not judge a unit here; no verdict" >&2
	sed 's/^/  /' "$WORK/said" >&2
	exit 2
}

fail=0
problems="$(verify "${units[@]}")"
if [[ -n "$problems" ]]; then
	printf '%s\n' "$problems" | sed 's/^/[FAIL] /'
	fail=1
fi
if [[ $fail -ne 0 ]]; then
	echo "check-systemd-units: systemd would silently ignore the directives above"
	exit 1
fi

# Every User= is an account deploy/sysusers.d/unheaded.conf creates (its
# header promised this check; it did not exist until 2026-10-19), and
# Group= is that account's own group: a group two services share is a
# shared account. A unit whose user has no line fails to start on a fresh
# host ("Failed to determine user credentials").
SYSUSERS="${REPO_ROOT}/deploy/sysusers.d/unheaded.conf"
declare -A OTHER_ACCOUNTS=(
	[well-backup-copy]="east only, created by useradd with its chroot home (unheaded-well-offsite.service)"
)
accounts=0
for u in "$DIR"/*.service; do
	user="$(sed -n 's/^User=//p' "$u" | tail -1)"
	[[ -n "$user" ]] || continue
	grep -q '^DynamicUser=yes' "$u" && continue
	accounts=$((accounts + 1))
	# A template's User=prefix-%i needs at least one prefix-<name> account
	# (ADR-154: one account per decoy machine).
	if [[ "$user" == *%i ]]; then
		if ! awk -v p="${user%\%i}" '$1 == "u" && index($2, p) == 1 && length($2) > length(p) { f = 1 } END { exit !f }' "$SYSUSERS"; then
			echo "[FAIL] $(basename "$u"): User=$user matches no account in ${SYSUSERS#"$REPO_ROOT"/}"
			fail=1
		fi
	elif [[ -z "${OTHER_ACCOUNTS[$user]:-}" ]] && ! awk -v n="$user" '$1 == "u" && $2 == n { f = 1 } END { exit !f }' "$SYSUSERS"; then
		echo "[FAIL] $(basename "$u"): User=$user has no line in ${SYSUSERS#"$REPO_ROOT"/}"
		fail=1
	fi
	group="$(sed -n 's/^Group=//p' "$u" | tail -1)"
	if [[ -n "$group" && "$group" != "$user" ]]; then
		echo "[FAIL] $(basename "$u"): Group=$group is not User=$user's own group"
		fail=1
	fi
done
if [[ $fail -ne 0 ]]; then
	exit 1
fi
echo "[PASS] ${#units[@]} unit files verify cleanly; ${accounts} run as their own account (sysusers, or named above)"
