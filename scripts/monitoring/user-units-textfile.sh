#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# user-units-textfile.sh: which of this account's own (systemctl --user)
# units have failed, for huginn's textfile collector. `systemctl --failed`
# does not show them, and neither does host-state-textfile.sh, which runs as
# root in a sandbox without a way to a user's manager: the git mirror to east
# failed 744 times in a row before anyone saw it (2026-11-24 to 12-14).
#
# As the operator, from unheaded-user-units.timer (a user unit) every 5
# minutes. It only reads (systemctl --user show).
#
# Usage: user-units-textfile.sh <dir>     writes <dir>/user_units_<uid>.prom
#   USER_UNITS   unit names or patterns (default "unheaded-*.service
#                unheaded-*.timer zhen-*.service zhen-*.timer"; a host's own
#                list goes in ~/.config/unheaded/user-units.env); loaded units
#                only, so a unit that has never failed and is not running may
#                have no line, and one that failed always has.
#
# Writes (host is added by huginn):
#   unheaded_user_unit_failed{uid,unit}                  1 failed, 0 not
#   unheaded_user_unit_active{uid,unit}                  1 active, 0 anything else
#   unheaded_user_timer_last_trigger_timestamp_seconds{uid,unit}
#                                                        when a timer last fired
#   unheaded_user_units_last_run_timestamp_seconds{uid}
#
# The last two of a unit are what the warden reads of a user timer (ADR-116):
# it runs as its own account and cannot ask another account's manager. A
# timer that has not fired since its manager started has no trigger line (the
# manager forgets the last run of a timer without Persistent=true at every
# start): no line is "not known", never 0. Whether a unit is enabled is not
# written.
#
# A unit that systemd keeps restarting (Restart=always) never reaches "failed"
# unless its start limit trips: a loop is not seen here.
#
# When the user's manager does not answer it writes nothing and fails:
# UserUnitsStale fires on the last run's age.
set -euo pipefail

dir="${1:?usage: user-units-textfile.sh <textfile dir>}"
units="${USER_UNITS:-unheaded-*.service unheaded-*.timer zhen-*.service zhen-*.timer}"
[[ "$units" =~ ^[A-Za-z0-9\ @_.*-]+$ ]] || { echo "user-units: setting '$units' has characters outside [A-Za-z0-9 @_.*-]" >&2; exit 2; }
[[ -d "$dir" ]] || { echo "user-units: $dir is not a directory" >&2; exit 2; }
uid="$(id -u)"

set -f # the patterns are systemctl's, not the shell's
# shellcheck disable=SC2086 # one pattern a word
show="$(systemctl --user show --timestamp=unix --property=Id,LoadState,ActiveState,LastTriggerUSec $units)" ||
	{ echo "user-units: the user manager does not answer" >&2; exit 1; }
set +f
# series <failed|active|trigger>: one family's lines. A time is written only
# when systemctl printed Unix seconds (@1798170120) for a timer: "n/a", a date
# in words from a systemd that does not know --timestamp, or nothing is no line.
series() {
	awk -v uid="$uid" -v want="$1" '
	function flush() {
		if (id != "" && load != "not-found" && id ~ /^[A-Za-z0-9@:._-]+$/) {
			if (want == "failed")
				printf "unheaded_user_unit_failed{uid=\"%s\",unit=\"%s\"} %d\n", uid, id, (active == "failed")
			if (want == "active")
				printf "unheaded_user_unit_active{uid=\"%s\",unit=\"%s\"} %d\n", uid, id, (active == "active")
			if (want == "trigger" && id ~ /\.timer$/ && trig ~ /^@[0-9]+$/ && length(trig) <= 13 && trig != "@0")
				printf "unheaded_user_timer_last_trigger_timestamp_seconds{uid=\"%s\",unit=\"%s\"} %s\n", uid, id, substr(trig, 2)
		}
		id = load = active = trig = ""
	}
	/^$/ { flush(); next }
	{ k = $0; sub(/=.*/, "", k); v = substr($0, length(k) + 2) }
	k == "Id" { id = v } k == "LoadState" { load = v } k == "ActiveState" { active = v } k == "LastTriggerUSec" { trig = v }
	END { flush() }
	' <<<"$show"
}
failed="$(series failed)"
active="$(series active)"
trigger="$(series trigger)"

out="$dir/user_units_$uid.prom"
# What a killed run of this account left there goes after an hour.
find "$dir/" -maxdepth 1 -type f -user "$(id -u)" -name ".user_units.*" -mmin +60 -delete 2>/dev/null || true
tmp="$(mktemp "$dir/.user_units.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
{
	echo "# HELP unheaded_user_unit_failed 1 if the account's own systemd unit is in the failed state (user-units-textfile.sh)"
	echo "# TYPE unheaded_user_unit_failed gauge"
	[[ -z "$failed" ]] || printf '%s\n' "$failed"
	echo "# HELP unheaded_user_unit_active 1 if the account's own systemd unit is active (user-units-textfile.sh)"
	echo "# TYPE unheaded_user_unit_active gauge"
	[[ -z "$active" ]] || printf '%s\n' "$active"
	echo "# HELP unheaded_user_timer_last_trigger_timestamp_seconds When the account's own systemd timer last fired; no line when its manager does not know"
	echo "# TYPE unheaded_user_timer_last_trigger_timestamp_seconds gauge"
	[[ -z "$trigger" ]] || printf '%s\n' "$trigger"
	echo "# HELP unheaded_user_units_last_run_timestamp_seconds When user-units-textfile.sh last ran"
	echo "# TYPE unheaded_user_units_last_run_timestamp_seconds gauge"
	echo "unheaded_user_units_last_run_timestamp_seconds{uid=\"$uid\"} $(date +%s)"
} >"$tmp"
chmod 0644 "$tmp"
mv -fT "$tmp" "$out"
trap - EXIT
