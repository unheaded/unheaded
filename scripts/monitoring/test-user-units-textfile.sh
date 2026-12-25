#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-user-units-textfile.sh: user-units-textfile.sh against a fake systemctl
# on PATH. Touches no unit; runs as any user.
set -euo pipefail

# USER_UNITS_SCRIPT: another copy of the script (a mutant, to see this test fail).
SCRIPT="${USER_UNITS_SCRIPT:-$(cd "$(dirname "$0")" && pwd)/user-units-textfile.sh}"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin" "$T/out"
pass=0 fail=0
check() {
	local name="$1"; shift
	if "$@"; then echo "[PASS] $name"; pass=$((pass + 1)); else echo "[FAIL] $name"; fail=$((fail + 1)); fi
}
cat >"$T/bin/systemctl" <<FAKE
#!/usr/bin/env bash
[[ -z "\${FAKE_DOWN:-}" ]] || { echo "Failed to connect to bus" >&2; exit 1; }
[[ "\$1 \$2" == "--user show" ]] || exit 1
printf '%s\n' "\$@" >"$T/args"
cat "$T/show.txt"
FAKE
chmod +x "$T/bin/systemctl"
cat >"$T/show.txt" <<'SHOW'
Id=unheaded-git-mirror.service
LoadState=loaded
ActiveState=failed

Id=unheaded-git-mirror.timer
LoadState=loaded
ActiveState=active

Id=unheaded-gone.service
LoadState=not-found
ActiveState=failed

Id=bad"name.service
LoadState=loaded
ActiveState=failed

Id=unheaded-compliance-evidence.service
LoadState=loaded
ActiveState=activating
SHOW
# ADR-116: what the warden reads of a user timer. The fixture so far has one
# timer with no LastTriggerUSec at all (a systemd that does not print it).
cat >>"$T/show.txt" <<'SHOW'

Id=unheaded-user-units.timer
LoadState=loaded
ActiveState=active
LastTriggerUSec=@1798170120

Id=unheaded-stopped.timer
LoadState=loaded
ActiveState=inactive
LastTriggerUSec=@1798000000

Id=unheaded-never.timer
LoadState=loaded
ActiveState=active
LastTriggerUSec=n/a

Id=unheaded-wordy.timer
LoadState=loaded
ActiveState=active
LastTriggerUSec=Fri 2026-12-25 03:30:29 UTC

Id=unheaded-odd.service
LoadState=loaded
ActiveState=inactive
LastTriggerUSec=@1798170000

Id=unheaded-epoch.timer
LoadState=loaded
ActiveState=active
LastTriggerUSec=@0

Id=unheaded-far.timer
LoadState=loaded
ActiveState=active
LastTriggerUSec=@17981701200000
SHOW
uid="$(id -u)"
F="$T/out/user_units_$uid.prom"
run() { PATH="$T/bin:$PATH" bash "$SCRIPT" "$T/out"; }
(cd "$T" && touch unheaded-trap.service && run) # a file that matches a pattern is not a unit
check "a failed unit is 1" grep -qxF "unheaded_user_unit_failed{uid=\"$uid\",unit=\"unheaded-git-mirror.service\"} 1" "$F"
check "units that have not failed are 0" bash -c "[[ \$(grep -c '^unheaded_user_unit_failed.* 0$' '$F') == 9 ]]"
# S-MONITOR-MONITORS Step 78: active, and when a timer last fired.
active() { grep -qxF "unheaded_user_unit_active{uid=\"$uid\",unit=\"$1\"} $2" "$F"; }
check "an active timer is active 1" active unheaded-git-mirror.timer 1
check "a stopped timer is active 0" active unheaded-stopped.timer 0
check "a failed unit is active 0" active unheaded-git-mirror.service 0
check "a unit that is starting is not yet active" active unheaded-compliance-evidence.service 0
check "every unit with a failed line has an active line" bash -c "[[ \$(grep -c '^unheaded_user_unit_active{' '$F') == \$(grep -c '^unheaded_user_unit_failed{' '$F') ]]"
trigger() { grep -qxF "unheaded_user_timer_last_trigger_timestamp_seconds{uid=\"$uid\",unit=\"$1\"} $2" "$F"; }
check "when a timer last fired" trigger unheaded-user-units.timer 1798170120
check "a stopped timer still says when it last fired" trigger unheaded-stopped.timer 1798000000
check "never fired, a time in words, no time printed: no line, not a guess" bash -c "[[ \$(grep -c '^unheaded_user_timer_last_trigger_timestamp_seconds{' '$F') == 2 ]]"
check "a time of 0 is 'never', and one of 14 digits is no time in seconds: no line" bash -c "! grep -qE 'last_trigger.*(epoch|far)' '$F'"
check "a service has no trigger time, whatever systemctl prints" bash -c "! grep -q 'last_trigger.*odd' '$F'"
check "systemctl is asked for Unix times" grep -qxF -- '--timestamp=unix' "$T/args"
check "a unit that is not there and a bad name have no line" bash -c "! grep -qE 'gone|bad' '$F'"
check "the last run" grep -qE "^unheaded_user_units_last_run_timestamp_seconds\{uid=\"$uid\"\} [0-9]+$" "$F"
check "the patterns reach systemctl as they are" grep -qxF 'unheaded-*.service' "$T/args"
check "mode 0644, nothing else left" bash -c "[[ \$(stat -c %a '$F') == 644 && \$(ls -A '$T/out' | wc -l) == 1 ]]"
# Every line must pass huginn's filter (cmd/huginn/textfile.go).
check "every line passes huginn's regex" bash -c "! grep -vE '^(# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?|[a-zA-Z_:][a-zA-Z0-9_:]*(\{[^{}]*\})?[[:space:]]+[0-9.]+)$' '$F'"

cp "$F" "$T/before"
FAKE_DOWN=1 run >/dev/null 2>&1 && st=0 || st=$?
check "a manager that does not answer: exit 1, the old file stays" bash -c "[[ $st == 1 ]] && cmp -s '$F' '$T/before' && [[ \$(ls -A '$T/out' | wc -l) == 1 ]]"
USER_UNITS='a;b' run >/dev/null 2>&1 && st=0 || st=$?
check "a bad setting is refused with exit 2" test "$st" -eq 2

echo "user-units-textfile: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
