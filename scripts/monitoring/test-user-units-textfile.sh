#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-user-units-textfile.sh: user-units-textfile.sh against a fake systemctl
# on PATH. Touches no unit; runs as any user.
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/user-units-textfile.sh"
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
uid="$(id -u)"
F="$T/out/user_units_$uid.prom"
run() { PATH="$T/bin:$PATH" bash "$SCRIPT" "$T/out"; }
(cd "$T" && touch unheaded-trap.service && run) # a file that matches a pattern is not a unit
check "a failed unit is 1" grep -qxF "unheaded_user_unit_failed{uid=\"$uid\",unit=\"unheaded-git-mirror.service\"} 1" "$F"
check "active and activating units are 0" bash -c "[[ \$(grep -c '^unheaded_user_unit_failed.* 0$' '$F') == 2 ]]"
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
