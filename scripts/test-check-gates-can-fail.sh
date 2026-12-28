#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# The meta-gate's rows can be diagnosed: an INCONCLUSIVE, ERROR or FAIL row
# names a file holding the output behind it and shows the tail, a clean verdict
# leaves no file behind, and no exit leaves an empty log directory. Run in a clone, because the
# meta-gate needs a clean tree and this needs a red gate. The meta-gate under
# test is this checkout's, committed there.
set -uo pipefail
# Run from a git hook, these would point the git calls below at the caller's repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
T="$(mktemp -d "${TMPDIR:-/var/tmp}/test-gates-can-fail.XXXXXX")"
trap 'rm -rf "$T"' EXIT
C="$T/clone"
git_clone() { command git -C "$C" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }

command git clone -q --shared --no-tags "$REPO_ROOT" "$C" || exit 1
cp "$REPO_ROOT/scripts/check-gates-can-fail.sh" "$C/scripts/check-gates-can-fail.sh"
cp "$REPO_ROOT/scripts/lib/annotate.sh" "$C/scripts/lib/annotate.sh"
git_clone add scripts/lib/annotate.sh
git_clone commit -qam "the meta-gate under test" --allow-empty

fail=0
ok() { # ok DESC COMMAND...
	local desc=$1
	shift
	if "$@"; then printf '[ok] %s\n' "$desc"; else printf '[FAIL] %s\n' "$desc"; fail=1; fi
}

ok "the gate passes in the clone" env GATE_LOG_DIR="$T/clean-logs" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/clean.out" 2>&1
ok "a clean verdict leaves no output behind" [ -z "$(ls -A "$T/clean-logs" 2>/dev/null)" ]

sed -i 's|^    --http-port 18000 \\$|    --no-such-flag \\\n&|' "$C/deploy/systemd/unheaded-wotan.service"
git_clone commit -qam "a red gate"
rc=0
GATE_LOG_DIR="$T/red-logs" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/red.out" 2>&1 || rc=$?
ok "a gate red on a clean tree fails the meta-gate" [ "$rc" -ne 0 ]
ok "and its row says INCONCLUSIVE" grep -q 'INCONCLUSIVE' "$T/red.out"
row_diagnosed() { # row_diagnosed WORD TEXT OUT: its row names a file with TEXT and shows it
	local log
	log="$(sed -n 's/^ *output: //p' "$3" | head -n 1)"
	ok "$1: the row names a file that exists" [ -f "${log:-/nonexistent}" ]
	ok "$1: the file holds the gate's own output" grep -q "$2" "${log:-/dev/null}"
	ok "$1: the row shows its tail, for a run whose disk is gone" grep -q "| .*$2" "$3"
}
row_diagnosed INCONCLUSIVE 'wotan has no flag -no-such-flag' "$T/red.out"
annotated() { grep '^::error title=gate check-unit-flags%2C ' "$1" | grep -q 'wotan has no flag -no-such-flag'; }
env GITHUB_ACTIONS=true GATE_LOG_DIR="$T/ci-logs" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/ci.out" 2>&1
ok "on a GitHub runner the row's reason is an annotation" annotated "$T/ci.out"
env -u GITHUB_ACTIONS GATE_LOG_DIR="$T/no-ci-logs" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/no-ci.out" 2>&1
ok "and nowhere else" [ "$(grep -c '^::' "$T/no-ci.out")" -eq 0 ]

# ERROR: the provocation's anchor is gone, and the gate still passes clean.
git_clone reset -q --hard HEAD~1
sed -i 's|^    --http-port 18000 \\$|    --http-port=18000 \\|' "$C/deploy/systemd/unheaded-wotan.service"
git_clone commit -qam "an anchor gone"
GATE_LOG_DIR="$T/error-logs" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/error.out" 2>&1
ok "a provocation that cannot be applied fails the meta-gate" [ $? -ne 0 ]
ok "and its row says ERROR" grep -q 'ERROR' "$T/error.out"
row_diagnosed ERROR 'provocation anchor missing' "$T/error.out"

# FAIL: a gate that passes whatever it is shown.
git_clone reset -q --hard HEAD~1
sed -i 's|^set -euo pipefail$|&\necho "fixture: passes regardless"; exit 0|' "$C/scripts/check-unit-flags.sh"
git_clone commit -qam "a gate that cannot fail"
GATE_LOG_DIR="$T/fail-logs" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/fail.out" 2>&1
ok "a gate that passes while violated fails the meta-gate" [ $? -ne 0 ]
ok "and its row says FAIL" grep -q 'FAIL — PASSED WHILE VIOLATED' "$T/fail.out"
row_diagnosed FAIL 'fixture: passes regardless' "$T/fail.out"

# BROKE: exit 2 says "could not run", and so does a command that is not there. A
# gate that only broke has not found the violation (it read as caught until
# 2026-12-27). A row that is there to prove the refusal is declared.
stub_gate() { # stub_gate RC: green on a clean tree, RC on a changed one
	git_clone reset -q --hard "$BASE"
	printf '#!/bin/sh\n# exit 2 in a comment is no exit code\ngit diff --quiet && exit 0\necho "fixture: ends with %s"\n%s\n' "$1" "$2" >"$C/scripts/check-unit-flags.sh"
	[ -z "${3:-}" ] || sed -i "s/^EXPECTS_BROKEN=\"\$/&\n$3|fixture/" "$C/scripts/check-gates-can-fail.sh"
	git_clone commit -qam "a gate that ends with $1"
	rc=0
	GATE_LOG_DIR="$T/broke-logs-$1${3:+-declared}" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/broke.out" 2>&1 || rc=$?
}
git_clone reset -q --hard HEAD~1
BASE="$(git_clone rev-parse HEAD)"
FN="$(sed -n 's/^check-unit-flags|\([a-z_]*\)|.*/\1/p' "$C/scripts/check-gates-can-fail.sh" | head -n 1)"
ok "check-unit-flags has a provocation to declare" [ -n "$FN" ]
stub_gate 2 'exit 2'
ok "a provoked gate that exits 2 fails the meta-gate" [ "$rc" -eq 1 ]
ok "and its row says BROKE" grep -q 'check-unit-flags .*BROKE — .*(exit 2)' "$T/broke.out"
row_diagnosed BROKE 'fixture: ends with 2' "$T/broke.out"
ok "and it is not listed as having no exit code for it" [ "$(grep -c '^    check-unit-flags$' "$T/broke.out")" -eq 0 ]
stub_gate 127 '/nonexistent/tool'
ok "a provoked gate whose tool is missing fails the meta-gate" [ "$rc" -eq 1 ]
ok "and its row says BROKE too" grep -q 'check-unit-flags .*BROKE — .*(exit 127)' "$T/broke.out"
stub_gate 1 'exit 1'
ok "a provoked gate that exits 1 has bitten" [ "$rc" -eq 0 ]
ok "and is listed when nothing in it exits 2, comments aside" grep -q '^    check-unit-flags$' "$T/broke.out"
stub_gate 2 'exit 2' "$FN"
ok "a declared refusal passes with exit 2" [ "$rc" -eq 0 ]
stub_gate 1 'exit 1' "$FN"
ok "and fails with any other" [ "$rc" -eq 1 ]
ok "and says what it must do" grep -q 'must say that it could not run (exit 2), exits 1' "$T/broke.out"
git_clone reset -q --hard "$BASE"
git_clone commit -q --allow-empty -m "nothing"

# A provocation that fails half way leaves nothing for the row after it. In
# every collation another check-unit-ceilings row follows the broken one.
git_clone reset -q --hard HEAD~1
sed -i '/^provoke_unit_ceilings_compose_yaml() {$/,/^}$/s/^    return 0$/    return 1/' "$C/scripts/check-gates-can-fail.sh"
git_clone commit -qam "a provocation that fails after it has written"
GATE_LOG_DIR="$T/half-logs" "$C/scripts/check-gates-can-fail.sh" --only check-unit-ceilings >"$T/half.out" 2>&1
ok "a provocation that fails half way fails the meta-gate" [ $? -ne 0 ]
ok "in one ERROR row" [ "$(grep -c 'ERROR — provocation' "$T/half.out")" -eq 1 ]
ok "and the rows after it still run on a clean tree" [ "$(grep -c 'OK — bites' "$T/half.out")" -eq 2 ]
ok "and the tree is clean at the end" [ -z "$(git_clone status --porcelain)" ]

# A row whose script is gone is a failure, whichever row was asked for.
git_clone reset -q --hard HEAD~1
git_clone rm -q scripts/test-lab-netns.sh
git_clone commit -qm "a registered script gone"
"$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/gone.out" 2>&1
ok "a registry row without its script fails the meta-gate" [ $? -eq 1 ]
ok "and is named" grep -q 'does not exist: test-lab-netns$' "$T/gone.out"
git_clone reset -q --hard HEAD~1

# Nothing looked at is no pass: a git that cannot answer, an empty registry.
mkdir "$T/nogit" "$T/nosort"
printf '#!/bin/sh\n[ "$1" = status ] && exit 128\nexec /usr/bin/git "$@"\n' >"$T/nogit/git"
printf '#!/bin/sh\ncat >/dev/null\n' >"$T/nosort/sort"
chmod +x "$T/nogit/git" "$T/nosort/sort"
PATH="$T/nogit:$PATH" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >"$T/nogit.out" 2>&1
ok "a git status that fails is not a clean tree" [ $? -eq 2 ]
ok "and says so" grep -q 'git status failed' "$T/nogit.out"
PATH="$T/nosort:$PATH" "$C/scripts/check-gates-can-fail.sh" >"$T/none.out" 2>&1
ok "a run of no gate at all fails" [ $? -eq 1 ]
ok "and says so" grep -q 'FAIL: no gate was run' "$T/none.out"
# For the section below, which steps back over one commit.
git_clone commit -q --allow-empty -m "nothing"

# Shards: every registered gate is in exactly one, and slow rows are spread.
git_clone reset -q --hard HEAD~1
gates_listed() { "$C/scripts/check-gates-can-fail.sh" "$@" | tail -n +2; }
gates_listed --list | sort >"$T/all.list"
for k in 1 2 3; do gates_listed --list --shard "$k/3" >"$T/shard$k.list"; done
sort "$T/shard1.list" "$T/shard2.list" "$T/shard3.list" >"$T/shards.list"
ok "the registry lists something" [ -s "$T/all.list" ]
ok "three shards together are every gate, once each" cmp -s "$T/all.list" "$T/shards.list"
shard_slow_rows() { awk '$2 == "slow"' "$T/shard$1.list" | wc -l; }  # the speed column, not a description that says "slow"
ok "no shard carries all the slow gates" [ "$(shard_slow_rows 1)" -lt "$(awk '$2 == "slow"' "$T/all.list" | wc -l)" ]
ok "slow gates differ by at most one between shards" [ "$(($(shard_slow_rows 1) - $(shard_slow_rows 3)))" -le 1 ]
for bad in 4/3 0/3 three 1/0; do
	"$C/scripts/check-gates-can-fail.sh" --list --shard "$bad" >/dev/null 2>&1
	ok "--shard $bad is refused" [ $? -eq 2 ]
done
"$C/scripts/check-gates-can-fail.sh" --no-such-flag >/dev/null 2>&1
ok "an unknown flag is refused, not run as a full pass" [ $? -eq 2 ]

# check-ebpf-insns on a kernel its baseline was not measured on, which is what
# a hosted runner is: the row still proves the gate, needs no load, and says so.
mkdir "$T/elsewhere"
printf '#!/bin/sh\n[ "$1" = -r ] && { echo 0.0.0-elsewhere; exit 0; }\nexec /usr/bin/uname "$@"\n' >"$T/elsewhere/uname"
printf '#!/bin/sh\nexit 1\n' >"$T/elsewhere/sudo"
chmod +x "$T/elsewhere/uname" "$T/elsewhere/sudo"
rc=0
CI=true PATH="$T/elsewhere:$PATH" GATE_LOG_DIR="$T/kernel-logs" "$C/scripts/check-gates-can-fail.sh" --only check-ebpf-insns >"$T/kernel.out" 2>&1 || rc=$?
ok "in CI off the baseline's kernel the insns row still passes" [ "$rc" -eq 0 ]
ok "and it says the gate bit" grep -q 'check-ebpf-insns .*OK — bites when provoked' "$T/kernel.out"
ok "and that nothing was loaded" grep -q 'on the recorded numbers, no load' "$T/kernel.out"

# The same kernel outside CI: this host could load, and a baseline compared with
# itself proves nothing, so the row stays red. A stub stands in for the load.
printf '#!/bin/sh\necho "the load ran"\nexit 1\n' >"$C/scripts/check-ebpf-loads.sh"
git_clone commit -qam "a load that cannot run"
rc=0
env -u CI PATH="$T/elsewhere:$PATH" GATE_LOG_DIR="$T/host-logs" "$C/scripts/check-gates-can-fail.sh" --only check-ebpf-insns >"$T/host.out" 2>&1 || rc=$?
ok "outside CI a changed kernel fails the row" [ "$rc" -ne 0 ]
ok "and it says INCONCLUSIVE, not bit" grep -q 'check-ebpf-insns .*INCONCLUSIVE' "$T/host.out"
ok "and the load was tried" grep -q 'the load ran' "$T/host.out"
git_clone reset -q --hard HEAD~1

# The recorded-numbers settings stop at the insns row. The next row's gate is a
# stub that writes down what it was given; --only is widened to reach it.
next_row="$(gates_listed --list | awk '/^ *check-ebpf-insns /{getline; print $1}')"
ok "a row follows check-ebpf-insns" [ -n "$next_row" ]
sed -i "s/\[ \"\${name}\" != \"\${ONLY}\" \]/[ \"\${name}\" != \"\${ONLY}\" ] \&\& [ \"\${name}\" != \"$next_row\" ]/" "$C/scripts/check-gates-can-fail.sh"
printf '#!/bin/sh\necho "from=${EBPF_INSNS_FROM:-} any=${EBPF_INSNS_ANY_KERNEL:-}" >>"%s"\nexit 1\n' "$T/next-row" >"$C/scripts/$next_row.sh"
git_clone commit -qam "a row that writes down its environment"
CI=true PATH="$T/elsewhere:$PATH" GATE_LOG_DIR="$T/next-logs" "$C/scripts/check-gates-can-fail.sh" --only check-ebpf-insns >"$T/next.out" 2>&1
ok "the next row ran" [ -s "$T/next-row" ]
ok "and got none of the settings" grep -qx 'from= any=' "$T/next-row"
git_clone reset -q --hard HEAD~1

# A run leaves no empty log directory, however it ends.
mkdir "$T/tmp"
TMPDIR="$T/tmp" "$C/scripts/check-gates-can-fail.sh" --list >/dev/null 2>&1
ok "--list leaves no log directory" [ -z "$(ls -A "$T/tmp")" ]
: >"$C/dirty"
TMPDIR="$T/tmp" "$C/scripts/check-gates-can-fail.sh" --only check-unit-flags >/dev/null 2>&1
ok "a refused dirty tree exits 2" [ $? -eq 2 ]
ok "and leaves no log directory" [ -z "$(ls -A "$T/tmp")" ]

[ "$fail" -eq 0 ] || { tail -n 12 "$T/red.out" "$T/error.out" "$T/fail.out" "$T/kernel.out" "$T/host.out" "$T/next.out" | sed 's/^/  | /'; exit 1; }
echo "[PASS] meta-gate rows can be diagnosed"
