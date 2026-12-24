#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
# test-commit-msg.sh — tests for scripts/git-hooks/commit-msg (ADR-038), in
# throwaway repositories with the hook installed the way `make install-hooks`
# installs it.
#
#   T1  no card stated                 → the message is byte for byte as written.
#   T2  KANBAN_TASK=<guid>             → one `Task: <guid>`, before the two
#                                        trailers every commit here ends with.
#   T3  git config branch.<b>.kanbanTask → that branch's commits carry it;
#                                        another branch's do not.
#   T4  a subject and nothing else     → a blank line, then the trailer.
#   T5  an upper-case GUID             → written in lower case.
#   T6  the message already has one    → untouched (same card, another card,
#                                        or a `Task:` line in the body).
#   T7  git commit --amend             → still one trailer; an amend with
#                                        another card stated keeps the first.
#   T8  a merge commit                 → no trailer, the merge succeeds.
#   T9  rebase and cherry-pick         → replayed messages are not touched.
#   T10 a value that is no GUID        → the commit succeeds, no trailer, a
#                                        line on stderr; nothing is executed.
#   T11 an editor's message (comment lines, the -v scissors and a diff)
#                                      → the trailer joins the trailer block,
#                                        above the comments; a message of
#                                        comments only is left alone.
#   T12 no argument, a missing file, a file that cannot be written
#                                      → exit 0.
#   T13 a linked worktree              → the shared hook works there, and its
#                                        own merge state is seen.
#   T14 the environment wins over the branch's card; KANBAN_TASK=none (or
#       empty) silences the branch's card for one commit.
#
# Run: bash scripts/git-hooks/test-commit-msg.sh
# TMPDIR chooses where the throwaway repositories go.

set -uo pipefail

HOOK="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/commit-msg"

# Run from a real hook or a linked worktree, these would point every git call
# below at the caller's repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE KANBAN_TASK
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
REPO="$TMP/repo"

A=f543319f-c65d-484d-b074-a66cf619b66c
B=0b1e6a52-3c1d-4d6e-9a7f-5d2c8e4f1a90
CO='Co-Authored-By: Claude Fable 5.2 <noreply@anthropic.com>'
SE='Claude-Session: https://claude.ai/code/session_01TzL3TtTbCgh6LPeadHtrFZ'

g() { git -c commit.gpgsign=false -c user.name=t -c user.email=t@example.invalid "$@"; }

# The counter is a file: commit is also called inside $( ) and ( ).
echo 0 >"$TMP/n"
commit() { # commit MESSAGE [git commit options]: one new commit
	local m="$1" n
	shift
	n=$(($(cat "$TMP/n") + 1))
	echo "$n" >"$TMP/n"
	echo "$n" >"f$n"
	g add -- "f$n"
	g commit -q -m "$m" "$@"
}
body() { g log -1 --format=%B "${1:-HEAD}"; }
count() { body "${1:-HEAD}" | grep -c '^Task: ' || true; }

fails=0
result() { # result NAME STATUS
	if [[ "$2" == 0 ]]; then
		echo "[PASS] $1"
	else
		echo "[FAIL] $1"
		fails=$((fails + 1))
	fi
}

if [[ ! -x "$HOOK" ]]; then
	echo "[FAIL] $HOOK is missing or not executable"
	exit 1
fi

git init -q -b develop "$REPO"
cd "$REPO" || exit 1
ln -s "$HOOK" .git/hooks/commit-msg

FULL="$(printf 'feat(x): a change\n\nWhy it changed.\n\n%s\n%s' "$CO" "$SE")"

# T1
commit "$FULL"
rc=0
[[ "$(body)" == "$FULL" ]] || rc=1
result "T1 no card stated: untouched" "$rc"

# T2
KANBAN_TASK=$A commit "$FULL"
rc=0
want="$(printf 'feat(x): a change\n\nWhy it changed.\n\nTask: %s\n%s\n%s' "$A" "$CO" "$SE")"
[[ "$(body)" == "$want" ]] || rc=1
b="$(body)"
[[ "$(tail -n 2 <<<"$b")" == "$(printf '%s\n%s' "$CO" "$SE")" ]] || rc=1
[[ "$(g log -1 --format='%(trailers:key=Task,valueonly)' | tr -d '\n')" == "$A" ]] || rc=1
result "T2 KANBAN_TASK: one trailer, before the two closing lines" "$rc"

# T3
g checkout -q -b card-a
g config branch.card-a.kanbanTask "$A"
commit "$FULL"
rc=0
[[ "$(count)" == 1 ]] || rc=1
g checkout -q -b other
commit "$FULL"
[[ "$(count)" == 0 ]] || rc=1
g checkout -q develop
commit "$FULL"
[[ "$(count)" == 0 ]] || rc=1
result "T3 the branch's card, and only that branch's" "$rc"

# T4
KANBAN_TASK=$A commit 'fix: a subject and nothing else'
rc=0
[[ "$(body)" == "$(printf 'fix: a subject and nothing else\n\nTask: %s' "$A")" ]] || rc=1
result "T4 a subject alone gets a blank line and the trailer" "$rc"

# T5
KANBAN_TASK=${A^^} commit "$FULL"
rc=0
[[ "$(body | grep '^Task: ')" == "Task: $A" ]] || rc=1
result "T5 an upper-case GUID is written in lower case" "$rc"

# T6
rc=0
same="$(printf 'feat: typed by hand\n\nTask: %s\n%s\n%s' "$A" "$CO" "$SE")"
KANBAN_TASK=$A commit "$same"
[[ "$(body)" == "$same" ]] || rc=1
other="$(printf 'feat: typed by hand\n\nTask: %s\n%s\n%s' "$B" "$CO" "$SE")"
KANBAN_TASK=$A commit "$other"
[[ "$(body)" == "$other" ]] || rc=1
inbody="$(printf 'feat: named in the body\n\nTask: %s\n\nMore words after it.\n\n%s\n%s' "$B" "$CO" "$SE")"
KANBAN_TASK=$A commit "$inbody"
[[ "$(body)" == "$inbody" ]] || rc=1
result "T6 a message that already names a card is untouched" "$rc"

# T7
rc=0
KANBAN_TASK=$A commit "$FULL"
before="$(body)"
KANBAN_TASK=$A g commit -q --amend --no-edit
[[ "$(body)" == "$before" ]] || rc=1
KANBAN_TASK=$B g commit -q --amend --no-edit
[[ "$(body)" == "$before" ]] || rc=1
KANBAN_TASK=$B g commit -q --amend -m "$(printf 'feat: reworded\n\n%s\n%s' "$CO" "$SE")"
[[ "$(body | grep '^Task: ')" == "Task: $B" ]] || rc=1
commit "$FULL"
KANBAN_TASK=$A g commit -q --amend --no-edit
[[ "$(count)" == 1 ]] || rc=1
result "T7 amend: one trailer, the first card stays; a card can be added" "$rc"

# T8
rc=0
g checkout -q -b side
commit "$FULL"
g checkout -q develop
commit "$FULL"
KANBAN_TASK=$A g merge -q --no-ff side -m "$(printf 'Merge side\n\n%s\n%s' "$CO" "$SE")" || rc=1
[[ "$(g rev-list --parents -1 HEAD | wc -w)" == 3 ]] || rc=1
[[ "$(count)" == 0 ]] || rc=1
g config branch.develop.kanbanTask "$A"
g checkout -q -b side2
commit "$FULL"
[[ "$(count)" == 0 ]] || rc=1
g checkout -q develop
commit "$FULL"
g merge -q --no-ff side2 -m 'Merge side2' || rc=1
[[ "$(count)" == 0 ]] || rc=1
g config --unset branch.develop.kanbanTask
result "T8 a merge commit gets no trailer and succeeds" "$rc"

# T9
rc=0
g checkout -q -b replay HEAD~3
KANBAN_TASK=$A commit "$FULL"
commit "$FULL"
want1="$(body HEAD~1)"
want2="$(body)"
KANBAN_TASK=$B g rebase -q develop || rc=1
[[ "$(body HEAD~1)" == "$want1" && "$(body)" == "$want2" ]] || rc=1
# A rebase that stops to reword runs `git commit`: the hook is called, and
# must still leave a replayed message alone.
KANBAN_TASK=$B GIT_SEQUENCE_EDITOR='sed -i -e "s/^pick/reword/"' GIT_EDITOR=true g rebase -q -i HEAD~2 >/dev/null || rc=1
[[ "$(body HEAD~1)" == "$want1" && "$(body)" == "$want2" ]] || rc=1
picked="$(g rev-parse HEAD)"
g checkout -q develop
KANBAN_TASK=$B GIT_EDITOR=true g cherry-pick -e "$picked" >/dev/null || rc=1
[[ "$(body)" == "$want2" ]] || rc=1
KANBAN_TASK=$B GIT_EDITOR=true g revert "$picked" >/dev/null || rc=1
[[ "$(count)" == 0 ]] || rc=1
result "T9 rebase, reword, cherry-pick and revert leave messages alone" "$rc"

# T10
rc=0
for bad in 'not-a-guid' "$A;touch $TMP/pwned" '$(touch '"$TMP"'/pwned)' "${A}0" "${A%?}" '--trailer=x' "$A"$'\n'"Evil: 1"; do
	err="$(KANBAN_TASK=$bad commit "$FULL" 2>&1)" || rc=1
	[[ "$(body)" == "$FULL" ]] || rc=1
	[[ "$err" == *"not a card GUID"* ]] || rc=1
done
[[ ! -e "$TMP/pwned" ]] || rc=1
g config branch.develop.kanbanTask 'zhen/card-7'
err="$(commit "$FULL" 2>&1)" || rc=1
[[ "$(body)" == "$FULL" && "$err" == *"not a card GUID"* ]] || rc=1
g config --unset branch.develop.kanbanTask
result "T10 a value that is no GUID: no trailer, a note, the commit succeeds" "$rc"

# T11: the hook on a message file as an editor leaves it.
rc=0
f="$TMP/EDITMSG"
{
	printf 'feat(x): from the editor\n\nA body line.\n\n%s\n%s\n\n' "$CO" "$SE"
	printf '# Please enter the commit message for your changes. Lines starting\n'
	printf "# with '#' will be ignored, and an empty message aborts the commit.\n#\n"
	printf '# ------------------------ >8 ------------------------\n'
	printf '# Do not modify or remove the line above.\n'
	printf 'diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -0,0 +1 @@\n+Task: %s\n' "$B"
} >"$f"
KANBAN_TASK=$A "$HOOK" "$f" || rc=1
[[ "$(grep -c "^Task: $A\$" "$f")" == 1 ]] || rc=1
[[ "$(grep -n "^Task: $A\$" "$f" | cut -d: -f1)" == 5 ]] || rc=1
[[ "$(sed -n 6p "$f")" == "$CO" && "$(sed -n 7p "$f")" == "$SE" ]] || rc=1
[[ "$(tail -n 1 "$f")" == "+Task: $B" ]] || rc=1
KANBAN_TASK=$A "$HOOK" "$f" || rc=1
[[ "$(grep -c "^Task: " "$f")" == 1 ]] || rc=1
printf '\n# Please enter the commit message for your changes.\n#\n' >"$f"
cp "$f" "$f.want"
KANBAN_TASK=$A "$HOOK" "$f" || rc=1
cmp -s "$f" "$f.want" || rc=1
# The same with `git commit -v`: the diff under the scissors is not a message.
{
	printf '\n# Please enter the commit message for your changes.\n#\n'
	printf '# ------------------------ >8 ------------------------\n'
	printf 'diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -0,0 +1 @@\n+a line\n'
} >"$f"
cp "$f" "$f.want"
KANBAN_TASK=$A "$HOOK" "$f" || rc=1
cmp -s "$f" "$f.want" || rc=1
result "T11 an editor's message: above the comments; comments alone untouched" "$rc"

# T12
rc=0
KANBAN_TASK=$A "$HOOK" || rc=1
KANBAN_TASK=$A "$HOOK" "$TMP/no-such-file" || rc=1
printf 'feat: read-only\n' >"$TMP/ro"
chmod 0400 "$TMP/ro"
KANBAN_TASK=$A "$HOOK" "$TMP/ro" 2>/dev/null || rc=1
[[ "$(cat "$TMP/ro")" == 'feat: read-only' || "$(id -u)" == 0 ]] || rc=1
(cd "$TMP" && KANBAN_TASK=$A "$HOOK" "$TMP/ro" 2>/dev/null) || rc=1
result "T12 nothing to work on: exit 0" "$rc"

# T13
rc=0
g worktree add -q -b wt-branch "$TMP/wt" develop
(
	cd "$TMP/wt" || exit 1
	KANBAN_TASK=$A commit "$FULL" || exit 1
	[[ "$(count)" == 1 ]] || exit 1
	g checkout -q -b wt-side
	commit "$FULL"
	g checkout -q wt-branch
	commit "$FULL"
	KANBAN_TASK=$A g merge -q --no-ff wt-side -m 'Merge wt-side' || exit 1
	[[ "$(count)" == 0 ]] || exit 1
) || rc=1
result "T13 a linked worktree: the trailer, and no trailer on its merge" "$rc"

# T14
rc=0
g config branch.develop.kanbanTask "$A"
KANBAN_TASK=$B commit "$FULL"
[[ "$(body | grep '^Task: ')" == "Task: $B" ]] || rc=1
err="$(KANBAN_TASK=none commit "$FULL" 2>&1)" || rc=1
[[ "$(body)" == "$FULL" && -z "$err" ]] || rc=1
KANBAN_TASK='' commit "$FULL"
[[ "$(body)" == "$FULL" ]] || rc=1
commit "$FULL"
[[ "$(count)" == 1 ]] || rc=1
g config --unset branch.develop.kanbanTask
result "T14 the environment wins; KANBAN_TASK=none silences the branch's card" "$rc"

# No temporary file is left beside a message.
rc=0
[[ -z "$(find "$REPO/.git" "$TMP" -maxdepth 3 -name '*.kanban-task.*' 2>/dev/null)" ]] || rc=1
result "no temporary file left behind" "$rc"

echo
if [[ "$fails" == 0 ]]; then
	echo "commit-msg hook: all tests passed"
else
	echo "commit-msg hook: $fails test(s) failed"
	exit 1
fi
