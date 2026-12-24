#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test_zhen_dev.sh — the plan of scripts/zhen-dev.sh (--dry-run), with
# systemctl, ss and curl replaced: what it would start, what it leaves alone,
# and that it starts nothing. No process, no socket, no port.

set -euo pipefail
cd "$(dirname "$0")/../.."

script=scripts/zhen-dev.sh
fail() { echo "FAIL: $*" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/run"

# systemctl is-active --quiet UNIT: active when UNIT is in $tmp/active.
# ss -lntH: the listeners in $tmp/ports. curl: answers for the words in $tmp/up.
{
	echo '#!/bin/sh'
	echo "grep -qxF \"\$3\" '$tmp/active'"
} >"$tmp/bin/systemctl"
{
	echo '#!/bin/sh'
	echo "cat '$tmp/ports'"
} >"$tmp/bin/ss"
{
	echo '#!/bin/sh'
	echo "for a; do last=\$a; done; echo \"\$last\" >>'$tmp/asked'"
	echo "case \" \$* \" in *' --unix-socket '*) last=socket ;; esac"
	echo "grep -qxF \"\$last\" '$tmp/up'"
} >"$tmp/bin/curl"
chmod +x "$tmp/bin/"*

plan() { # plan ARGS...: the dry run's output; its exit code in $rc
	rc=0
	out="$(env -i HOME="$tmp" PATH="$tmp/bin:$PATH" XDG_RUNTIME_DIR="$tmp/run" "${settings[@]}" bash "$script" --dry-run "$@" 2>&1)" || rc=$?
	[ "$rc" -eq 0 ] || fail "$*: exit $rc: $out"
	[ -z "$(ls -A "$tmp/run")" ] || fail "$*: a dry run made something under XDG_RUNTIME_DIR"
}
has() { printf '%s\n' "$out" | grep -qE -- "$1" || fail "the plan has no line like: $1
$out"; }
hasnt() { if printf '%s\n' "$out" | grep -qE -- "$1"; then fail "the plan has a line like: $1
$out"; fi; }
nothing() { : >"$tmp/active"; : >"$tmp/ports"; : >"$tmp/up"; settings=(); }

# ── nothing runs ─────────────────────────────────────────────────────────
nothing
plan
has "^start zhen-app: env ZHEN_PROJECT_ROOT=$PWD $PWD/bin/zhen-app --socket $tmp/run/unheaded-zhen/app/app\.sock\$"
has "^start zhen-ui-front: .* $PWD/bin/zhen-ui-front --listen 127\.0\.0\.1:20103 --socket $tmp/run/unheaded-zhen/app/app\.sock --metrics 127\.0\.0\.1:20112\$"
has "UNHEADED_TLS_CERT=$PWD/configs/certs/dev/zhen-ui-front/zhen-ui-front\.pem UNHEADED_TLS_KEY_FILE=$PWD/configs/certs/dev/zhen-ui-front/zhen-ui-front-key\.pem"
has '^llama-server: not at http://127\.0\.0\.1:8081\. Start it: '
has '^vor: not at http://127\.0\.0\.1:20110\. Start it: '
has '^zhen-agentd: not running; .*-gated'
has 'AUTH_ISSUER_URL is not set: nobody can log in'
hasnt '^start zhen-agentd'
# The app believes only a front of another account: it is one, or that is said.
has 'setpriv --reuid 1 --regid 1 .*zhen-ui-front|^no second account for the front'
hasnt 'setpriv .*bin/zhen-app'

# ── with the daemon, and what is up said ─────────────────────────────────
printf '%s\n' http://127.0.0.1:8081/health http://127.0.0.1:20110/api/health >"$tmp/up"
plan -gated
has "^start zhen-agentd: $PWD/bin/release/zhen-agentd -host 127\.0\.0\.1 -port 20111 -rate-limit [0-9]+ -rate-burst [0-9]+ -project-root $PWD -no-auth\$"
# As its unit has them: the app alone sends more than the daemon's own default.
for flag in -rate-limit -rate-burst; do
	in_unit="$(sed -n "s/^ *$flag \([0-9]*\) .*/\1/p" deploy/systemd/zhen-agentd.service)"
	[ -n "$in_unit" ] || fail "zhen-agentd.service has no $flag"
	has "^start zhen-agentd: .* $flag $in_unit "
done
has '^llama-server: up'
has '^vor: up'
[ "$(printf '%s\n' "$out" | grep -E '^start ' | cut -d' ' -f2 | tr '\n' ' ')" = 'zhen-agentd: zhen-app: zhen-ui-front: ' ] || fail "order: $out"

# An issuer: the daemon verifies people, and never runs without auth.
settings=(AUTH_ISSUER_URL=https://issuer.test)
plan -gated
has '^start zhen-agentd: .* -project-root [^ ]*$'
hasnt 'no-auth'
hasnt 'nobody can log in'

# ── settings ─────────────────────────────────────────────────────────────
settings=(ZHEN_UI_LISTEN=127.0.0.1:29103 ZHEN_UI_METRICS=127.0.0.1:29112 UNHEADED_TLS_CERT=/c.pem UNHEADED_TLS_KEY_FILE=/k.pem VOR_URL=http://vor.test:1)
plan
has '--listen 127\.0\.0\.1:29103 .*--metrics 127\.0\.0\.1:29112$'
has 'UNHEADED_TLS_CERT=/c\.pem UNHEADED_TLS_KEY_FILE=/k\.pem'
has '^vor: not at http://vor\.test:1\.'
grep -qxF http://vor.test:1/api/health "$tmp/asked" || fail "VOR_URL was not asked"

# ── units win ────────────────────────────────────────────────────────────
nothing
printf '%s\n' unheaded-zhen-app.service >"$tmp/active"
plan
hasnt '^start zhen-app'
has '^zhen-app: unheaded-zhen-app\.service runs it, left alone'
has '^start zhen-ui-front: .*--socket /run/unheaded-zhen-ui/app\.sock '
printf '%s\n' unheaded-zhen-app.service unheaded-zhen-ui-front.service zhen-agentd.service >"$tmp/active"
plan -gated
hasnt '^start '

# ── and so does what already answers ─────────────────────────────────────
nothing
echo socket >"$tmp/up"
printf 'LISTEN 0 4096 127.0.0.1:20103 0.0.0.0:*\nLISTEN 0 4096 [::1]:20111 [::]:*\n' >"$tmp/ports"
plan -gated
hasnt '^start '
# Another port is not that one.
nothing
printf 'LISTEN 0 4096 127.0.0.1:12010 0.0.0.0:*\nLISTEN 0 4096 127.0.0.1:2010 0.0.0.0:*\n' >"$tmp/ports"
plan
has '^start zhen-ui-front'

# ── a stop is by PID ─────────────────────────────────────────────────────
if grep -nE '\b(pkill|killall|pgrep|fuser)\b' "$script"; then fail "it looks for processes by pattern"; fi
# shellcheck disable=SC2016 # the script's own text
grep -q 'kill \\$(cat \$state/\$name.pid)' "$script" || fail "no stop line by PID file"

rc=0
bash "$script" --nope >/dev/null 2>&1 || rc=$?
[ "$rc" -eq 2 ] || fail "an unknown flag: exit $rc, want 2"

echo "PASS: zhen-dev plan (starts what does not run, leaves units alone, stops by PID)"
