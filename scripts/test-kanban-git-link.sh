#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
# test-kanban-git-link.sh — tests for scripts/kanban-git-link.sh (ADR-038) in
# a throwaway repository, with a stub in place of psql and of docker (first
# in PATH for the whole run) that records its arguments and its standard
# input. No database and no docker are used: what
# is proved here is what the script reads from git and what it hands to psql,
# not the statement's effect on a server.
#
#   K1  --print lists each commit that names a card (guid, hash, date,
#       subject), in lower case, one row per card; a commit that names none,
#       or whose `Task:` is no GUID, is not listed; --since bounds the scan.
#   K2  the statement on psql's standard input is the same text for every
#       commit and holds no value from a commit; guid, hash, date and subject
#       travel as psql variables (-v), a hostile subject among them, whole.
#   K3  a row answered by psql counts as linked, no row as skipped; a psql
#       that fails makes the script fail.
#   K4  nothing in the repository changes: refs, HEAD, index, work tree.
#   K5  with KANBAN_LINK_PSQL unset the command is docker exec -i
#       <container> psql -U <user> -d <db>, from the three variables.
#   K6  a trailer written by scripts/git-hooks/commit-msg is found.
#   K7  an unknown option is refused before git or psql is touched.
#
# Run: bash scripts/test-kanban-git-link.sh
# TMPDIR chooses where the throwaway repository goes.

set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LINK="$HERE/kanban-git-link.sh"
HOOK="$HERE/git-hooks/commit-msg"

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE KANBAN_TASK KANBAN_LINK_PSQL
unset DOCKER_PG_CONTAINER WELL_USER WELL_DB
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
REPO="$TMP/repo"

A=f543319f-c65d-484d-b074-a66cf619b66c
B=0b1e6a52-3c1d-4d6e-9a7f-5d2c8e4f1a90
EVIL="it's \"x\"'); DROP TABLE kanban_tasks; -- \$(touch $TMP/pwned) | a=b"

g() { git -c commit.gpgsign=false -c user.name=t -c user.email=t@example.invalid "$@"; }

echo 0 >"$TMP/n"
commit() { # commit MESSAGE: one new commit
	local n
	n=$(($(cat "$TMP/n") + 1))
	echo "$n" >"$TMP/n"
	echo "$n" >"f$n"
	g add -- "f$n"
	g commit -q -m "$1"
}

fails=0
result() { # result NAME STATUS
	if [[ "$2" == 0 ]]; then
		echo "[PASS] $1"
	else
		echo "[FAIL] $1"
		fails=$((fails + 1))
	fi
}

# The stub: one line per argument in $CALLS/<n>.args, standard input in
# $CALLS/<n>.sql. It answers with $STUB_ANSWER and exits $STUB_RC.
CALLS="$TMP/calls"
mkdir "$CALLS"
STUB="$TMP/psql-stub"
printf '%s\n' '#!/usr/bin/env bash' \
	'n=$(($(ls "$CALLS" | grep -c "\.args$") + 1))' \
	'printf "%s\n" "$@" >"$CALLS/$n.args"' \
	'cat >"$CALLS/$n.sql"' \
	'[[ -z "${STUB_ANSWER:-}" ]] || printf "%s\n" "$STUB_ANSWER"' \
	'exit "${STUB_RC:-0}"' >"$STUB"
chmod +x "$STUB"
export CALLS
# Nothing below may reach a real server, whatever the script under test does:
# `docker` and `psql` are this stub for the whole run. (On 2026-12-22 this
# test, run against the script as it was, sent its statements to the live
# Well through the real docker; they matched no card.)
mkdir "$TMP/bin"
cp "$STUB" "$TMP/bin/docker"
cp "$STUB" "$TMP/bin/psql"
export PATH="$TMP/bin:$PATH"
[[ "$(command -v docker)" == "$TMP/bin/docker" && "$(command -v psql)" == "$TMP/bin/psql" ]] || {
	echo "[FAIL] the docker and psql stubs are not first in PATH"
	exit 1
}

git init -q -b develop "$REPO"
cd "$REPO" || exit 1

GIT_COMMITTER_DATE='2020-01-01T00:00:00Z' GIT_AUTHOR_DATE='2020-01-01T00:00:00Z' \
	commit "$(printf 'feat: long ago\n\nTask: %s' "$B")"
old="$(g rev-parse HEAD)"
commit 'feat: no card'
# Written three weeks before it was committed: the card gets the author's date.
GIT_AUTHOR_DATE='2026-12-01T10:00:00Z' \
	commit "$(printf 'feat: one card\n\nA body.\n\nTask: %s\nCo-Authored-By: T <t@example.invalid>' "$A")"
one="$(g rev-parse HEAD)"
commit "$(printf 'feat: two cards, one in capitals\n\nTask: %s\nTask: %s' "${A^^}" "$B")"
two="$(g rev-parse HEAD)"
commit "$(printf 'feat: a task that is no card\n\nTask: write the docs\nTask: %s0' "$A")"
commit "$(printf '%s\n\nTask: %s' "$EVIL" "$A")"
evil="$(g rev-parse HEAD)"
g checkout -q -b side
commit "$(printf 'feat: on another branch\n\nTask: %s' "$B")"
side="$(g rev-parse HEAD)"
g checkout -q develop

# K1
rc=0
out="$(bash "$LINK" --print)" || rc=1
[[ "$(wc -l <<<"$out")" == 5 ]] || rc=1
for want in "$A	$one	" "$A	$two	" "$B	$two	" "$A	$evil	" "$B	$side	"; do
	grep -qF -- "$want" <<<"$out" || rc=1
done
grep -qF -- "$one	$(g log -1 --format=%aI "$one")	feat: one card" <<<"$out" || rc=1
grep -qF -- "$one	2026-12-01T10:00:00" <<<"$out" || rc=1
grep -qF -- "	$EVIL" <<<"$out" || rc=1
if grep -q "$old" <<<"$out"; then rc=1; fi
if grep -q '[A-F]' <<<"$(cut -f1 <<<"$out")"; then rc=1; fi
if grep -q 'no card\|that is no card' <<<"$out"; then rc=1; fi
all="$(bash "$LINK" --since='10 years ago' --print)" || rc=1
grep -qF -- "$B	$old	" <<<"$all" || rc=1
[[ "$(wc -l <<<"$all")" == 6 ]] || rc=1
all2="$(bash "$LINK" --print --since '10 years ago')" || rc=1
[[ "$all2" == "$all" ]] || rc=1
[[ -z "$(ls "$CALLS")" ]] || rc=1
result "K1 --print: the commits that name a card, and no database" "$rc"

# K2
rc=0
refs_before="$(g for-each-ref; g rev-parse HEAD; g status --porcelain; g stash list)"
out="$(KANBAN_LINK_PSQL="$STUB -X -q" STUB_ANSWER=card-1 bash "$LINK")" || rc=1
[[ "$(find "$CALLS" -name '*.args' | wc -l)" == 5 ]] || rc=1
first="$(cat "$CALLS/1.sql")"
[[ -n "$first" ]] || rc=1
for f in "$CALLS"/*.sql; do
	[[ "$(cat "$f")" == "$first" ]] || rc=1
done
if grep -qF -e "$A" -e "$B" -e DROP -e "$one" -e 'feat:' "$CALLS"/*.sql; then rc=1; fi
grep -q "UPDATE kanban_tasks" <<<"$first" || rc=1
for v in guid hash date message; do
	grep -qF -- ":'$v'" <<<"$first" || rc=1
done
hit=0
for f in "$CALLS"/*.args; do
	if grep -qxF -- "hash=$evil" "$f"; then
		hit=1
		grep -qxF -- "message=$EVIL" "$f" || rc=1
		grep -qxF -- "guid=$A" "$f" || rc=1
		grep -qxF -- "date=$(g log -1 --format=%aI "$evil")" "$f" || rc=1
		grep -qxF -- "ON_ERROR_STOP=1" "$f" || rc=1
		[[ "$(sed -n 1p "$f")" == -X && "$(sed -n 2p "$f")" == -q ]] || rc=1
	fi
done
[[ "$hit" == 1 ]] || rc=1
[[ ! -e "$TMP/pwned" ]] || rc=1
result "K2 one constant statement; every value is a psql variable" "$rc"

# K3
rc=0
grep -q 'Linked: 5, already linked or no such card: 0' <<<"$out" || rc=1
rm -f "$CALLS"/*
out="$(KANBAN_LINK_PSQL="$STUB" bash "$LINK")" || rc=1
grep -q 'Linked: 0, already linked or no such card: 5' <<<"$out" || rc=1
rm -f "$CALLS"/*
if out="$(KANBAN_LINK_PSQL="$STUB" STUB_RC=3 bash "$LINK" 2>&1)"; then rc=1; fi
grep -q 'psql failed' <<<"$out" || rc=1
if KANBAN_LINK_PSQL="$TMP/no-such-psql" bash "$LINK" >/dev/null 2>&1; then rc=1; fi
result "K3 linked, skipped, and a failing psql fails the run" "$rc"

# K8
rc=0
mkdir "$TMP/badgit"
printf '%s\n' '#!/usr/bin/env bash' 'case "$*" in *--all*) exit 128 ;; esac' "exec $(command -v git) \"\$@\"" >"$TMP/badgit/git"
chmod +x "$TMP/badgit/git"
if out="$(PATH="$TMP/badgit:$PATH" KANBAN_LINK_PSQL="$STUB" bash "$LINK" 2>&1)"; then rc=1; fi
grep -q 'git log failed' <<<"$out" || rc=1
result "K8 a git log that fails is not a run with nothing to link" "$rc"

# K4
rc=0
[[ "$(g for-each-ref; g rev-parse HEAD; g status --porcelain; g stash list)" == "$refs_before" ]] || rc=1
result "K4 the repository is as it was" "$rc"

# K5
rc=0
rm -f "$CALLS"/*
bash "$LINK" >/dev/null || rc=1
[[ "$(sed -n 1,8p "$CALLS/1.args" | tr '\n' ' ')" == 'exec -i unheaded-postgres psql -U unheaded -d unheaded_app ' ]] || rc=1
rm -f "$CALLS"/*
DOCKER_PG_CONTAINER=pg WELL_USER=u WELL_DB=d bash "$LINK" >/dev/null || rc=1
[[ "$(sed -n 1,8p "$CALLS/1.args" | tr '\n' ' ')" == 'exec -i pg psql -U u -d d ' ]] || rc=1
result "K5 the default command is docker exec psql, from three variables" "$rc"

# K6
rc=0
ln -s "$HOOK" .git/hooks/commit-msg
KANBAN_TASK=$B commit 'feat: stamped by the hook'
hooked="$(g rev-parse HEAD)"
out="$(bash "$LINK" --print)" || rc=1
grep -qF -- "$B	$hooked	" <<<"$out" || rc=1
result "K6 a trailer written by the commit-msg hook is found" "$rc"

# K7
rc=0
rm -f "$CALLS"/*
if KANBAN_LINK_PSQL="$STUB" bash "$LINK" --all-of-it >/dev/null 2>&1; then rc=1; fi
if KANBAN_LINK_PSQL="$STUB" bash "$LINK" --since >/dev/null 2>&1; then rc=1; fi
[[ -z "$(ls "$CALLS")" ]] || rc=1
result "K7 an unknown option is refused" "$rc"

echo
if [[ "$fails" == 0 ]]; then
	echo "kanban-git-link: all tests passed"
else
	echo "kanban-git-link: $fails test(s) failed"
	exit 1
fi
