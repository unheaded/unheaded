#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-artifact-freshness.sh: every generated or maintained document of the
# registry of expected signals still says what the tree says (ADR-116 R6).
#
# It judges every `artifact` row of config/monitoring/expectations.yaml, read
# through `warden check --artifacts` (the registry's one parser, built once
# here; that command also refuses a list that does not hold both ways: a
# gen-* or generate-* script with no row, a row whose generator or compare is
# gone). For each expected row, by what the row says:
#
#   there      the document is in the tree and in git
#   compare:   a script that judges the document by what it and its inputs
#              hold, and writes nothing: it makes the document anew and
#              compares, or holds a digest of its inputs against the one
#              written when it was made (sbom/INPUTS.sha256), or loads it
#              against what it is triage for. It must exit 0. Such a row is
#              judged by that alone: no date is asked, so a commit that only
#              touches the document cannot satisfy it, an input that arrives
#              by a branch merged later is seen, and a day on which nothing
#              changed cannot turn it red
#   mirrors:   a copy of another document, both Markdown. Their table rows are
#              held together by the first cell, and, in a table with a column
#              named Status, by the first word of it, which is what the ADR
#              index counts by (wiki/ADR-Index.md and docs/adr/ADR-INDEX.md: a
#              number in one and not in the other, a decision Accepted in one
#              and Proposed in the other). The rest of a row may be worded as
#              each likes, and words outside the tables are not compared. No
#              date is asked. A mirror that is not Markdown needs a compare:
#   age_only:  a document nothing can make anew (the timeline: kept by hand
#              from everything that happens). Its age alone: it fails when
#              it is older than HEAD by more than max_silence and one of its
#              inputs has changed since. The weak kind, for a window that a
#              normal month does not break; the registry asks for the reason
#
# A row with inputs: and neither compare: nor age_only: is refused by the
# registry: the date of an input's commit says nothing of what it holds.
#
# Dates are read for an age_only row alone. They are commit dates on the line
# HEAD is on (git log --first-parent): a change counts from the day it reached
# that line, so a branch merged late is seen from its merge, not from the day
# it was written. Such a row is the weak kind: a commit that touches the
# document makes it young again. Every run names them. Planned and waived rows
# are named and not judged.
#
# What a registry line can make this gate run: any file under scripts/, with
# up to four --flags that take no value, from the root of the tree being
# judged, with the caller's environment less CI, no stdin, cut after
# ARTIFACT_COMPARE_TIMEOUT. Nothing ties a row's compare to its match. The
# registry is trusted exactly as far as the repository's scripts are: read a
# changed compare: line as code.
#
# Modes:
#   --check    the default, also with no argument: exit 1 on a finding. A check
#              whose bare run cannot fail is the defect this repository keeps
#              finding in itself (scripts/check-timeline-freshness.sh, header)
#   --report   print the same and exit 0 on a finding; it has to be asked
#              for. What could not run is exit 2 here too
#
# Settings:
#   ARTIFACT_MAX_AGE_DAYS      tightens every row's window to at most this many
#                              days; it never loosens one. Below zero nothing
#                              holds: every expected row fails (the meta-gate)
#   ARTIFACT_COMPARE_TIMEOUT   seconds one compare may take (default 900)
#   ARTIFACT_ROOT              the tree to judge (default: this repository)
#
# Exit: 0 every row holds, 1 a finding (a row, or a list that does not hold
# both ways), 2 the check could not run: no git, a shallow clone, whose dates
# say nothing, cmd/warden does not build, or the registry cannot be read.
set -uo pipefail
# Byte order for sort and comm, whatever the caller's locale says.
export LC_ALL=C

SRC="$(cd "$(dirname "$0")/.." && pwd)"
ROOT="${ARTIFACT_ROOT:-$SRC}"
MODE="${1:---check}"
case "$MODE" in
--check | --report) ;;
-h | --help)
	sed -n '4,74p' "$0"
	exit 0
	;;
*)
	echo "check-artifact-freshness: unknown mode $MODE (--check or --report)" >&2
	exit 2
	;;
esac
[ "$#" -le 1 ] || {
	echo "check-artifact-freshness: one mode at most" >&2
	exit 2
}

max_days="${ARTIFACT_MAX_AGE_DAYS:-}"
if [ -n "$max_days" ] && ! [[ "$max_days" =~ ^-?[0-9]{1,5}$ ]]; then
	echo "check-artifact-freshness: ARTIFACT_MAX_AGE_DAYS=$max_days is no whole number of days" >&2
	exit 2
fi
compare_timeout="${ARTIFACT_COMPARE_TIMEOUT:-900}"
if ! [[ "$compare_timeout" =~ ^[1-9][0-9]{0,5}$ ]]; then
	echo "check-artifact-freshness: ARTIFACT_COMPARE_TIMEOUT=$compare_timeout is no number of seconds" >&2
	exit 2
fi

cd "$ROOT" || exit 2
if ! git rev-parse --show-toplevel >/dev/null 2>&1; then
	echo "check-artifact-freshness: $ROOT is not in a git repository: nothing can be dated" >&2
	exit 2
fi
if [ "$(git rev-parse --is-shallow-repository 2>/dev/null)" != "false" ]; then
	echo "check-artifact-freshness: a shallow clone: every path's last commit is the same one, so no document could be behind (fetch-depth: 0)" >&2
	exit 2
fi
head_ts="$(git log -1 --format=%ct HEAD 2>/dev/null)"
[[ "$head_ts" =~ ^[0-9]+$ ]] || {
	echo "check-artifact-freshness: HEAD has no commit" >&2
	exit 2
}

work="$(mktemp -d)" || exit 2
trap 'rm -rf "$work"' EXIT
rows="$work/rows" log="$work/log"
# Built once and run: `go run` answers 1 for every failure of the program,
# and "the registry cannot be read" must not look like "the list does not
# hold".
if ! (cd "$SRC" && go build -o "$work/warden" ./cmd/warden) >"$log" 2>&1; then
	cat "$log" >&2
	echo "check-artifact-freshness: cmd/warden does not build: nothing was judged" >&2
	exit 2
fi
"$work/warden" check --artifacts --root "$ROOT" >"$rows" 2>"$log"
rc=$?
if [ "$rc" -eq 1 ]; then
	sed 's/^/[FAIL] /' "$log" >&2
	echo "check-artifact-freshness: the list of artifacts does not hold; no row was judged" >&2
	[ "$MODE" = "--report" ] && exit 0
	exit 1
elif [ "$rc" -ne 0 ]; then
	cat "$log" >&2
	echo "check-artifact-freshness: the registry could not be read (warden check --artifacts: exit $rc): nothing was judged" >&2
	exit 2
fi
if ! [ -s "$rows" ]; then
	echo "check-artifact-freshness: no artifact row came back: refusing to pass on nothing" >&2
	exit 2
fi

failures=0
judged=0
compared=()
mirrored=()
dated=()
skipped=()

fail() {
	failures=$((failures + 1))
	echo "[FAIL] $*" >&2
}
day() { date -u -d "@$1" '+%Y-%m-%d' 2>/dev/null || echo "@$1"; }
# last <path>: "<commit time> <short hash>" of the newest commit on HEAD's
# own line that touched it.
last() { git log -1 --first-parent --format='%ct %h' -- "$1" 2>/dev/null; }

# table_rows <file>: "<first cell>|<first word of the Status cell>" for every
# table row of a Markdown document; a link counts as its text, the second part
# is empty in a table without that column. Rule lines (|---|) and rows with an
# empty first cell are left out.
table_rows() {
	sed -E 's/\[([^][]*)\]\([^)]*\)/\1/g' "$1" | awk -F'|' '
	function cell(c) { gsub(/^[ \t]+|[ \t]+$/, "", c); return c }
	!/^\|/ { inside = 0; next }
	{
		if (!inside) {
			inside = 1
			col = 0
			for (i = 3; i <= NF; i++) if (cell($i) == "Status") col = i
		}
		key = cell($2)
		if (key == "" || key ~ /^:?-+:?$/) next
		word = col ? cell($col) : ""
		gsub(/[*~_]/, "", word)
		sub(/[ \t].*$/, "", word)
		sub(/[^A-Za-z0-9]+$/, "", word)
		print key "|" tolower(word)
	}' | sort -u
}

# changed_since <signal> <match> <path>...: reads the document's own last
# commit and the first change to one of its inputs after it. Sets art_ts art_h
# first_ts first_h first_p; returns 1, having said why, when a date is missing.
changed_since() {
	local signal="$1" match="$2" art p t h
	shift 2
	first_ts=0 first_h="" first_p=""
	art="$(last "$match")"
	art_ts="${art%% *}"
	art_h="${art##* }"
	if ! [[ "$art_ts" =~ ^[0-9]+$ ]]; then
		fail "$signal: $match has no commit: its age cannot be told"
		return 1
	fi
	for p in "$@"; do
		if ! [ -e "$p" ]; then
			fail "$signal: input $p is not in the tree"
			return 1
		fi
		if [ -z "$(last "$p")" ]; then
			fail "$signal: input $p has no commit: nothing says when it changed"
			return 1
		fi
		while read -r t h; do
			[[ "$t" =~ ^[0-9]+$ ]] || continue
			[ "$t" -gt "$art_ts" ] || continue
			if [ "$first_ts" -eq 0 ] || [ "$t" -lt "$first_ts" ]; then
				first_ts="$t" first_h="$h" first_p="$p"
			fi
		done < <(git log --first-parent --format='%ct %h' --since="@${art_ts}" -- "$p" 2>/dev/null)
	done
	return 0
}

# mirror <signal> <match> <original>: the two hold the same table rows, with
# the same status.
mirror() {
	local signal="$1" match="$2" orig="$3" only
	# Files, not pipes: west's comm loses lines when both sides are pipes
	# (scripts/lib/sets.sh).
	if ! [ -f "$orig" ]; then
		fail "$signal: the document it mirrors, $orig, is not in the tree"
		return
	fi
	table_rows "$orig" >"$work/rows-a"
	table_rows "$match" >"$work/rows-b"
	if ! [ -s "$work/rows-a" ]; then
		fail "$signal: $orig holds no table row: a mirror of nothing cannot be held to it"
		return
	fi
	cut -d'|' -f1 "$work/rows-a" | sort -u >"$work/keys-a"
	cut -d'|' -f1 "$work/rows-b" | sort -u >"$work/keys-b"
	only="$(comm -23 "$work/keys-a" "$work/keys-b" | head -5 | paste -sd' ' -)"
	[ -z "$only" ] || fail "$signal: rows of $orig that $match does not have: $only"
	only="$(comm -13 "$work/keys-a" "$work/keys-b" | head -5 | paste -sd' ' -)"
	[ -z "$only" ] || fail "$signal: rows of $match that $orig does not have: $only"
	comm -3 "$work/rows-a" "$work/rows-b" | sed 's/^\t//' | cut -d'|' -f1 | sort -u >"$work/keys-other"
	comm -12 "$work/keys-a" "$work/keys-b" >"$work/keys-both"
	only="$(comm -12 "$work/keys-other" "$work/keys-both" | head -5 | paste -sd' ' -)"
	[ -z "$only" ] || fail "$signal: rows with another status in $orig than in $match: $only"
}

# The rows come in on descriptor 3: a compare must not find them on its stdin.
while IFS=$'\t' read -r signal state window match _generator mirrors compare inputs age <&3; do
	[ -n "$signal" ] || continue
	if [ -z "$age" ] || ! [[ "$window" =~ ^[0-9]+$ ]]; then
		echo "check-artifact-freshness: a line of warden check --artifacts does not read: $signal" >&2
		exit 2
	fi
	if [ "$state" != "expected" ]; then
		skipped+=("$signal ($state)")
		continue
	fi
	judged=$((judged + 1))
	before="$failures"
	if [ -n "$max_days" ]; then
		cap=$((max_days * 86400))
		[ "$cap" -lt "$window" ] && window="$cap"
	fi

	# There, and in git.
	if ! [ -e "$match" ]; then
		fail "$signal: $match is not in the tree"
		continue
	fi
	if [ -z "$(git ls-files -- "$match" | head -1)" ]; then
		fail "$signal: $match is not in git: nothing says when it was made"
		continue
	fi
	if [ "$window" -lt 0 ]; then
		fail "$signal: $match: a window below zero holds for nothing (ARTIFACT_MAX_AGE_DAYS=$max_days)"
		continue
	fi

	if [ "$compare" != "-" ]; then
		read -r -a argv <<<"$compare"
		case "${argv[0]}" in
		*.py) argv=(python3 "${argv[@]}") ;;
		*) argv=("./${argv[0]}" "${argv[@]:1}") ;;
		esac
		# CI is taken out: a compare answers one question here, whether the
		# document differs, as it does on a developer's machine.
		if env -u CI timeout "$compare_timeout" "${argv[@]}" >"$log" 2>&1 </dev/null 3<&-; then
			compared+=("$signal")
		else
			rc=$?
			fail "$signal: $match does not hold by \`$compare\` (exit $rc)"
			tail -n 15 "$log" | sed 's/^/         /' >&2
		fi
	elif [ "$age" = "age" ]; then
		paths=()
		IFS=',' read -r -a paths <<<"$inputs"
		if changed_since "$signal" "$match" "${paths[@]}"; then
			if [ "$first_ts" -gt 0 ] && [ $((head_ts - art_ts)) -gt "$window" ]; then
				fail "$signal: $match ($(day "$art_ts"), $art_h) is $(((head_ts - art_ts) / 86400)) days older than HEAD, and its input $first_p has changed since ($(day "$first_ts"), $first_h); it may be $((window / 86400))"
			fi
		fi
		dated+=("$signal")
	elif [ "$mirrors" != "-" ]; then
		mirror "$signal" "$match" "$mirrors"
		mirrored+=("$signal")
	else
		fail "$signal: $match names no compare, no mirror and no age rule: nothing can judge it"
		continue
	fi

	[ "$failures" -eq "$before" ] && echo "[PASS] $signal: $match"
done 3<"$rows"

if [ "$judged" -eq 0 ]; then
	echo "check-artifact-freshness: no artifact row is expected: refusing to pass on nothing" >&2
	exit 2
fi
echo
echo "Artifact rows judged: $judged. By what they and their inputs hold (compare): ${#compared[@]}. By the rows of the document they mirror: ${#mirrored[@]}."
if [ "${#dated[@]}" -gt 0 ]; then
	echo "By their age alone (a commit that touches the document makes it young again): ${#dated[@]}"
	printf '  %s\n' "${dated[@]}"
fi
if [ "${#skipped[@]}" -gt 0 ]; then
	echo "Not judged, by the row's own status: ${#skipped[@]}"
	printf '  %s\n' "${skipped[@]}"
fi
if [ "$failures" -gt 0 ]; then
	echo "check-artifact-freshness: $failures finding(s). Run the row's generator (or the command in its note), read the diff, commit it: wiki/Expectations.md#artifact" >&2
	[ "$MODE" = "--report" ] && exit 0
	exit 1
fi
echo "[PASS] every expected artifact row holds"
exit 0
