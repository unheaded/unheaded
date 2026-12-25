#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-check-artifact-freshness.sh: holds scripts/check-artifact-freshness.sh
# to what its header says, on throwaway git repositories whose commits are
# dated by hand. Nothing of this repository is changed; the registry in each
# throwaway is read by this repository's own `warden check --artifacts`.
#
# The throwaways go under $TMPDIR (set it to a disk on a host whose /tmp is a
# small tmpfs). Needs git and go. Exit 0 every case held, 1 one did not.
set -uo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
GATE="$REPO/scripts/check-artifact-freshness.sh"
WORK="$(mktemp -d)" || exit 1
trap 'rm -rf "$WORK"' EXIT

fails=0
cases=0
DAY=86400
T0=1750000000 # a fixed day; every commit is dated from here

HEAD_YAML='schema: unheaded.monitoring.expectations/v1
defaults:
  heartbeat_max_silence: 10m
  timer_factor: 2
  daily_max_silence: 26h
  ready_max_silence: 5m
  gap_max_age: 30d
  review_after: 90d
  host_up_limit: 14d
  ceilings: {scrape: 1d, series: 1d, unit: 1d, container: 1d, artifact: 30d, ready: 1d, page: 1d, log-source: 14d, volume: 1d, job: 14d, heartbeat: 1d, delivery: 3d, stated: 7d}
  volume: {below: 0.10, of: median, over: 7d, min_days: 4}
hosts:
  west: {warden: planned}
include:
  log_sources: config/logging/sources.yaml
expectations:'

# row <name> <line>...: one artifact row.
row() {
	local name="$1" l
	shift
	printf '  - signal: west/artifact/%s\n    host: west\n    kind: artifact\n' "$name"
	printf '    absence: the document says something the tree does not\n    owner: stevie\n    runbook: wiki/Page.md#artifact\n'
	for l in "$@"; do printf '    %s\n' "$l"; done
}

# new <dir>: an empty repository with what every registry needs beside it.
new() {
	R="$WORK/$1"
	mkdir -p "$R/config/monitoring" "$R/config/logging" "$R/wiki" "$R/scripts" "$R/docs" "$R/src"
	git -C "$R" init -q -b main
	git -C "$R" config user.name test
	git -C "$R" config user.email test@example.invalid
	git -C "$R" config commit.gpgsign false
	printf 'schema: unheaded.logging.sources/v1\nsources:\n  - {id: west/app, host: west, kind: journal-unit, match: app.service, retention: operational, max_silence: 6h, canary: logger, owner: architect, status: shipped}\n' >"$R/config/logging/sources.yaml"
	printf '# Page\n\n## Artifact\n\ntext\n' >"$R/wiki/Page.md"
	# One generator a tree must have, or the list of them is empty and
	# refused; its row is waived in every registry below.
	printf '#!/bin/sh\nexit 0\n' >"$R/scripts/gen-keep.sh"
	chmod +x "$R/scripts/gen-keep.sh"
}

# registry <row>...: writes the registry of $R.
registry() {
	{
		printf '%s\n' "$HEAD_YAML"
		[ "$#" -eq 0 ] || printf '%s\n' "$@"
		row keep 'match: configs/keep' 'generator: scripts/gen-keep.sh' 'status: "waived: kept out of git"' 'since: "2025-06-01"'
	} >"$R/config/monitoring/expectations.yaml"
}

# commit <days after T0> <message> [path...]: commits the paths (all, if none).
commit() {
	local at=$((T0 + $1 * DAY)) msg="$2"
	shift 2
	if [ "$#" -eq 0 ]; then git -C "$R" add -A; else git -C "$R" add -- "$@"; fi
	GIT_AUTHOR_DATE="@$at +0000" GIT_COMMITTER_DATE="@$at +0000" git -C "$R" commit -q --allow-empty -m "$msg"
}

# expect <name> <want exit> <pattern in the output, or ""> [VAR=value...] [-- mode]
expect() {
	local name="$1" want="$2" pattern="$3" out rc
	shift 3
	local envs=() mode=()
	while [ "$#" -gt 0 ]; do
		if [ "$1" = "--" ]; then
			shift
			mode=("$@")
			break
		fi
		envs+=("$1")
		shift
	done
	cases=$((cases + 1))
	out="$(env ARTIFACT_ROOT="$R" "${envs[@]}" "$GATE" "${mode[@]}" 2>&1)"
	rc=$?
	if [ "$rc" -ne "$want" ]; then
		fails=$((fails + 1))
		printf 'FAIL %s: exit %s, want %s\n%s\n\n' "$name" "$rc" "$want" "$out"
		return
	fi
	if [ -n "$pattern" ] && ! printf '%s\n' "$out" | grep -q -E -- "$pattern"; then
		fails=$((fails + 1))
		printf 'FAIL %s: no line like %s in\n%s\n\n' "$name" "$pattern" "$out"
		return
	fi
	printf 'ok   %s\n' "$name"
}

# refuse <name> <pattern that must NOT be in the output> [VAR=value...]
refuse() {
	local name="$1" pattern="$2" out
	shift 2
	cases=$((cases + 1))
	out="$(env ARTIFACT_ROOT="$R" "$@" "$GATE" 2>&1)"
	if printf '%s\n' "$out" | grep -q -E -- "$pattern"; then
		fails=$((fails + 1))
		printf 'FAIL %s: a line like %s in\n%s\n\n' "$name" "$pattern" "$out"
		return
	fi
	printf 'ok   %s\n' "$name"
}

LIST="$(row list 'match: docs/list.md' 'inputs: [src]' 'max_silence: 7d')"

# --- dated rows -------------------------------------------------------------

new fresh
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
commit 0 "all"
expect "a document made with its inputs passes" 0 '^\[PASS\] west/artifact/list: docs/list.md'
expect "a dated row is named as only dated" 0 'Could only be dated .*: 1$'
expect "no window below zero holds (ARTIFACT_MAX_AGE_DAYS=-1)" 1 'west/artifact/list: docs/list.md: a window below zero holds for nothing' ARTIFACT_MAX_AGE_DAYS=-1
expect "a setting that is no number is refused" 2 'no whole number of days' ARTIFACT_MAX_AGE_DAYS=soon
expect "an unknown mode is refused" 2 'unknown mode' -- --chek
expect "two modes are refused" 2 'one mode at most' -- --check --report

new inside
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
commit 0 "all"
echo b >"$R/src/a"
commit 7 "the input, seven days on" src/a
expect "an input seven days newer is inside a window of seven" 0 '^\[PASS\] west/artifact/list'
expect "the window can be made tighter" 1 'is behind input src .*by 7 days; it may be 3' ARTIFACT_MAX_AGE_DAYS=3

new behind
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
commit 0 "all"
echo b >"$R/src/a"
commit 8 "the input, eight days on" src/a
expect "an input newer by more than the window fails, and both are named" 1 'west/artifact/list: docs/list.md \(2025-06-15, [0-9a-f]+\) is behind input src \(2025-06-23, [0-9a-f]+\) by 8 days; it may be 7'
refuse "a row with a finding is not also called a pass" '^\[PASS\] west/artifact/list'
expect "a bare run checks" 1 'is behind input src'
expect "the same with --check" 1 'is behind input src' -- --check
expect "--report says the same and exits 0" 0 'is behind input src' -- --report
expect "a setting cannot make a window longer" 1 'is behind input src' ARTIFACT_MAX_AGE_DAYS=9999

new follow
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
echo x >"$R/other"
commit 0 "all"
echo b >"$R/src/a"
commit 3 "the input, three days on" src/a
echo c >"$R/src/a"
commit 6 "the input again, six days on" src/a
echo y >"$R/other"
commit 9 "something else" other
expect "six days after its input changed a document may still follow" 0 '^\[PASS\] west/artifact/list'
echo z >"$R/other"
commit 11 "something else again" other
expect "eight days after, it did not follow" 1 'west/artifact/list: docs/list.md \(2025-06-15, [0-9a-f]+\) did not follow input src, which changed on 2025-06-18 \([0-9a-f]+\), 8 days before HEAD; it may take 7'
echo list2 >"$R/docs/list.md"
commit 12 "the document follows" docs/list.md
expect "a document that followed passes again" 0 '^\[PASS\] west/artifact/list'

new two-inputs
registry "$(row list 'match: docs/list.md' 'inputs: [src, lib]' 'max_silence: 7d')"
mkdir -p "$R/lib"
echo a >"$R/src/a"
echo a >"$R/lib/a"
echo list >"$R/docs/list.md"
commit 0 "all"
echo b >"$R/lib/a"
commit 8 "the second input, eight days on" lib/a
expect "every input is looked at, not the first alone" 1 'west/artifact/list: docs/list.md .* is behind input lib '

new missing
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
commit 0 "all"
git -C "$R" rm -q docs/list.md
commit 1 "the document is deleted"
expect "a document that is gone fails" 1 'west/artifact/list: docs/list.md is not in the tree'
mkdir -p "$R/docs"
echo list >"$R/docs/list.md"
expect "a document git does not hold fails" 1 'west/artifact/list: docs/list.md is not in git'

new input-gone
registry "$LIST"
echo list >"$R/docs/list.md"
rmdir "$R/src"
commit 0 "all"
expect "an input that is gone fails" 1 'west/artifact/list: input src is not in the tree'

# --- mirrors ----------------------------------------------------------------

TABLE='# Index

| ADR | Title |
|-----|-------|
| [001](ADR-001-a.md) | one |
| [002](ADR-002-b.md) | two |
'
new mirror
registry "$(row copy 'match: wiki/Index.md' 'mirrors: docs/INDEX.md' 'max_silence: 1d')"
printf '%s' "$TABLE" >"$R/docs/INDEX.md"
printf '%s' "${TABLE//ADR-00/..\/docs\/ADR-00}" >"$R/wiki/Index.md"
commit 0 "all"
expect "a mirror with the same rows passes, whatever its links point at" 0 '^\[PASS\] west/artifact/copy: wiki/Index.md'
printf '| [003](ADR-003-c.md) | three |\n' >>"$R/docs/INDEX.md"
expect "a number the original has and the mirror does not fails" 1 'west/artifact/copy: rows of docs/INDEX.md that wiki/Index.md does not have: 003'
git -C "$R" checkout -q docs/INDEX.md
printf '| [004](../docs/ADR-004-d.md) | four |\n' >>"$R/wiki/Index.md"
expect "a number the mirror has and the original does not fails" 1 'west/artifact/copy: rows of wiki/Index.md that docs/INDEX.md does not have: 004'
git -C "$R" checkout -q wiki/Index.md
printf '\nmore words\n' >>"$R/docs/INDEX.md"
commit 2 "the original, two days on" docs/INDEX.md
expect "a mirror older than its original by more than its window fails" 1 'west/artifact/copy: wiki/Index.md .* is behind the document it mirrors, docs/INDEX.md .* by 2 days; it may be 1'
printf '# Index\n\nno table\n' >"$R/docs/INDEX.md"
printf '# Index\n\nno table\n' >"$R/wiki/Index.md"
commit 3 "both lose their tables"
expect "a mirror of no rows is no pass" 1 'docs/INDEX.md holds no table row'

# --- compared rows ----------------------------------------------------------

CMP="$(row list 'match: docs/list.md' 'generator: scripts/gen-list.sh' 'inputs: [src]' 'max_silence: 7d' 'compare: scripts/gen-list.sh --check')"
# gen-list.sh --check: the document must be the input's first line.
# shellcheck disable=SC2016  # the script's own text
gen='#!/bin/sh
[ "$1" = "--check" ] || exit 9
[ "$(cat docs/list.md)" = "$(cat src/a)" ]
'
new compared
registry "$CMP" "$(row after 'match: docs/after.md' 'inputs: [src]' 'max_silence: 7d')"
printf '%s' "$gen" >"$R/scripts/gen-list.sh"
chmod +x "$R/scripts/gen-list.sh"
echo a >"$R/src/a"
echo a >"$R/docs/list.md"
echo after >"$R/docs/after.md"
commit 0 "all"
expect "a compared row passes when its compare does" 0 'Compared with what their generator writes: 1\.'
expect "a compared row is not among the dated ones" 0 'Could only be dated .*: 1$'
echo b >"$R/src/a"
commit 1 "the input changes" src/a
# shellcheck disable=SC2016  # backticks of the gate's own message
expect "a compare that fails is a finding, with its exit code" 1 'west/artifact/list: docs/list.md is not what `scripts/gen-list.sh --check` would write now \(exit 1\)'
echo a2 >"$R/docs/list.md"
commit 2 "the document is touched and still wrong" docs/list.md
# shellcheck disable=SC2016
expect "touching the document does not satisfy a compare" 1 'is not what `scripts/gen-list.sh --check` would write now'
expect "the row after a failing compare is still judged" 1 '^\[PASS\] west/artifact/after: docs/after.md'
echo b >"$R/docs/list.md"
commit 3 "the document is made anew" docs/list.md
expect "the document made anew passes" 0 '^\[PASS\] west/artifact/list'
echo b >"$R/src/b"
commit 40 "an input changes that the document does not show" src/b
refuse "a compared row is not also dated" 'west/artifact/list.*(is behind|did not follow)'
expect "ARTIFACT_MAX_AGE_DAYS=-1 fails a compared row too" 1 'west/artifact/list: docs/list.md: a window below zero' ARTIFACT_MAX_AGE_DAYS=-1

new stdin
registry "$CMP" "$(row after 'match: docs/after.md' 'inputs: [src]' 'max_silence: 7d')" "$(row zed 'match: docs/zed.md' 'inputs: [src]' 'max_silence: 7d')"
printf '#!/bin/sh\ncat >/dev/null\nexit 0\n' >"$R/scripts/gen-list.sh"
chmod +x "$R/scripts/gen-list.sh"
echo a >"$R/src/a"
for d in list after zed; do echo "$d" >"$R/docs/$d.md"; done
commit 0 "all"
expect "a compare that reads its stdin does not eat the rows after it" 0 'Artifact rows judged: 3\.'

new slow
registry "$CMP"
printf '#!/bin/sh\nsleep 30\n' >"$R/scripts/gen-list.sh"
chmod +x "$R/scripts/gen-list.sh"
echo a >"$R/src/a"
echo a >"$R/docs/list.md"
commit 0 "all"
expect "a compare that does not end is cut, and is a finding" 1 'would write now \(exit 124\)' ARTIFACT_COMPARE_TIMEOUT=1

new python
registry "$(row list 'match: docs/list.md' 'inputs: [src]' 'max_silence: 7d' 'compare: scripts/cmp.py --check')"
printf 'import sys\nsys.exit(0 if sys.argv[1:] == ["--check"] else 3)\n' >"$R/scripts/cmp.py"
echo a >"$R/src/a"
echo a >"$R/docs/list.md"
commit 0 "all"
expect "a Python compare is run by python3, with its flag" 0 'Compared with what their generator writes: 1\.'

# --- the list itself --------------------------------------------------------

new no-row
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
printf '#!/bin/sh\n' >"$R/scripts/generate-other.sh"
commit 0 "all"
expect "a generator with no row fails, and nothing is judged" 1 'scripts/generate-other.sh writes something, and no artifact row has generator'
refuse "... and no row is called a pass" '^\[PASS\]'
expect "... also with --report, which exits 0" 0 'no row was judged' -- --report

new generator-gone
registry "$(row list 'match: docs/list.md' 'generator: scripts/gen-gone.sh' 'inputs: [src]' 'max_silence: 7d')"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
commit 0 "all"
expect "a row whose generator is gone fails" 1 'west/artifact/list: its generator scripts/gen-gone.sh is gone'

new waived
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
commit 0 "all"
expect "a waived row is named and not judged" 0 'west/artifact/keep \(waived\)'
expect "... and does not count as judged" 0 'Artifact rows judged: 1\.'

new only-waived
registry
commit 0 "all"
expect "a registry with no expected artifact is no pass" 2 'no artifact row is expected'

new broken
printf 'schema: nonsense\n' >"$R/config/monitoring/expectations.yaml"
commit 0 "all"
expect "a registry that does not load is no pass" 1 'no row was judged'

new shallow-origin
registry "$LIST"
echo a >"$R/src/a"
echo list >"$R/docs/list.md"
commit 0 "all"
echo b >"$R/src/a"
commit 8 "the input, eight days on" src/a
git clone -q --depth 1 "file://$R" "$WORK/shallow"
R="$WORK/shallow"
expect "a shallow clone cannot be dated, and is no pass" 2 'a shallow clone'

new no-git
rm -rf "$R/.git"
expect "no git, no pass" 2 'not in a git repository' GIT_CEILING_DIRECTORIES="$WORK"

echo
if [ "$fails" -gt 0 ]; then
	echo "FAIL: $fails of $cases cases"
	exit 1
fi
echo "PASS: $cases cases"
