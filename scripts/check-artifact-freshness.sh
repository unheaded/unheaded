#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-artifact-freshness.sh: every generated or maintained document of the
# registry of expected signals still says what the tree says (ADR-116 R6).
#
# It judges every `artifact` row of config/monitoring/expectations.yaml, read
# through `go run ./cmd/warden check --artifacts` (the registry's one parser;
# that command also refuses a list that does not hold both ways: a gen-* or
# generate-* script with no row, a row whose generator or compare is gone).
# For each expected row:
#
#   there      the document is in the tree and in git
#   compared   the row names `compare:`, a script that makes the document anew
#              without writing it: it must exit 0. Such a row is judged by that
#              alone; a commit that only touches the document cannot satisfy it
#   dated      a row without one. With T the document's last commit, it fails
#              when a commit to one of its `inputs:` (or to the document it
#              `mirrors:`) is newer than T by more than max_silence ("behind"),
#              or when the first such commit after T is itself older than HEAD
#              by more than max_silence ("did not follow"). Both are named
#              with their commits
#   mirrored   two Markdown documents, one the mirror of the other, must hold
#              the same table rows by their first cell (wiki/ADR-Index.md and
#              docs/adr/ADR-INDEX.md: a number in one and not in the other)
#
# A dated row is the weak kind: a commit that touches the document makes it
# young again. Every run names the rows it could only date. Planned and waived
# rows are named and not judged.
#
# Modes:
#   --check    the default, also with no argument: exit 1 on a finding. A check
#              whose bare run cannot fail is the defect this repository keeps
#              finding in itself (scripts/check-timeline-freshness.sh, header)
#   --report   print the same and exit 0; it has to be asked for
#
# Settings:
#   ARTIFACT_MAX_AGE_DAYS      tightens every row's window to at most this many
#                              days; it never loosens one. Below zero nothing
#                              holds: every expected row fails (the meta-gate)
#   ARTIFACT_COMPARE_TIMEOUT   seconds one compare may take (default 900)
#   ARTIFACT_ROOT              the tree to judge (default: this repository)
#
# Exit: 0 every row holds, 1 a finding, 2 the check could not run (no git, a
# shallow clone, whose dates say nothing, or the registry could not be read).
set -uo pipefail
# Byte order for sort and comm, whatever the caller's locale says.
export LC_ALL=C

SRC="$(cd "$(dirname "$0")/.." && pwd)"
ROOT="${ARTIFACT_ROOT:-$SRC}"
MODE="${1:---check}"
case "$MODE" in
--check | --report) ;;
-h | --help)
	sed -n '4,46p' "$0"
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

rows="$(mktemp)" || exit 2
log="$(mktemp)" || exit 2
keys_a="$(mktemp)" || exit 2
keys_b="$(mktemp)" || exit 2
trap 'rm -f "$rows" "$log" "$keys_a" "$keys_b"' EXIT
(cd "$SRC" && go run ./cmd/warden check --artifacts --root "$ROOT") >"$rows" 2>"$log"
rc=$?
if [ "$rc" -eq 1 ]; then
	grep -v '^exit status ' "$log" | sed 's/^/[FAIL] /' >&2
	echo "check-artifact-freshness: the list of artifacts does not hold; no row was judged" >&2
	[ "$MODE" = "--report" ] && exit 0
	exit 1
elif [ "$rc" -ne 0 ]; then
	cat "$log" >&2
	echo "check-artifact-freshness: the registry could not be read (exit $rc)" >&2
	exit 2
fi
if ! [ -s "$rows" ]; then
	echo "check-artifact-freshness: no artifact row came back: refusing to pass on nothing" >&2
	exit 2
fi

failures=0
judged=0
compared=()
dated=()
skipped=()

fail() {
	failures=$((failures + 1))
	echo "[FAIL] $*" >&2
}
day() { date -u -d "@$1" '+%Y-%m-%d' 2>/dev/null || echo "@$1"; }
# last <path>: "<commit time> <short hash>" of the newest commit that touched it.
last() { git log -1 --format='%ct %h' -- "$1" 2>/dev/null; }

# keys <file>: the first cell of every table row of a Markdown document, the
# text of a link when the cell is one; rule lines (|---|) left out.
keys() {
	awk -F'|' '/^\|/ {
		k = $2
		gsub(/^[ \t]+|[ \t]+$/, "", k)
		if (k ~ /^:?-+:?$/ || k == "") next
		if (match(k, /^\[[^]]*\]\(/)) k = substr(k, 2, RLENGTH - 3)
		print k
	}' "$1" | sort -u
}

# behind <signal> <match> <window> <what> <path>...: the dated judgement of
# one document against the paths it follows.
behind() {
	local signal="$1" match="$2" window="$3" what="$4"
	shift 4
	local art art_ts art_h p in in_ts in_h newest_ts=0 newest_h="" newest_p="" first_ts=0 first_h="" first_p="" t h
	art="$(last "$match")"
	art_ts="${art%% *}"
	art_h="${art##* }"
	if ! [[ "$art_ts" =~ ^[0-9]+$ ]]; then
		fail "$signal: $match has no commit: its age cannot be told"
		return
	fi
	for p in "$@"; do
		if ! [ -e "$p" ]; then
			fail "$signal: $what $p is not in the tree"
			return
		fi
		in="$(last "$p")"
		in_ts="${in%% *}"
		in_h="${in##* }"
		if ! [[ "$in_ts" =~ ^[0-9]+$ ]]; then
			fail "$signal: $what $p has no commit: nothing says when it changed"
			return
		fi
		if [ "$in_ts" -gt "$newest_ts" ]; then
			newest_ts="$in_ts" newest_h="$in_h" newest_p="$p"
		fi
		# The oldest commit to it that is newer than the document's own.
		while read -r t h; do
			[[ "$t" =~ ^[0-9]+$ ]] || continue
			[ "$t" -gt "$art_ts" ] || continue
			if [ "$first_ts" -eq 0 ] || [ "$t" -lt "$first_ts" ]; then
				first_ts="$t" first_h="$h" first_p="$p"
			fi
		done < <(git log --format='%ct %h' --since="@${art_ts}" -- "$p" 2>/dev/null)
	done
	if [ "$window" -lt 0 ]; then
		fail "$signal: $match: a window below zero holds for nothing (ARTIFACT_MAX_AGE_DAYS=$max_days)"
		return
	fi
	if [ $((newest_ts - art_ts)) -gt "$window" ]; then
		fail "$signal: $match ($(day "$art_ts"), $art_h) is behind $what $newest_p ($(day "$newest_ts"), $newest_h) by $(((newest_ts - art_ts) / 86400)) days; it may be $((window / 86400))"
		return
	fi
	if [ "$first_ts" -gt 0 ] && [ $((head_ts - first_ts)) -gt "$window" ]; then
		fail "$signal: $match ($(day "$art_ts"), $art_h) did not follow $what $first_p, which changed on $(day "$first_ts") ($first_h), $(((head_ts - first_ts) / 86400)) days before HEAD; it may take $((window / 86400))"
		return
	fi
	return 0
}

# The rows come in on descriptor 3: a compare must not find them on its stdin.
while IFS=$'\t' read -r signal state window match _generator mirrors compare inputs <&3; do
	[ -n "$signal" ] || continue
	if [ -z "$inputs" ] || ! [[ "$window" =~ ^[0-9]+$ ]]; then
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

	if [ "$compare" != "-" ]; then
		if [ "$window" -lt 0 ]; then
			fail "$signal: $match: a window below zero holds for nothing (ARTIFACT_MAX_AGE_DAYS=$max_days)"
			continue
		fi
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
			fail "$signal: $match is not what \`$compare\` would write now (exit $rc)"
			tail -n 15 "$log" | sed 's/^/         /' >&2
		fi
	else
		paths=()
		what="input"
		if [ "$inputs" != "-" ]; then
			IFS=',' read -r -a paths <<<"$inputs"
		fi
		if [ "$mirrors" != "-" ]; then
			paths+=("$mirrors")
			[ "$inputs" = "-" ] && what="the document it mirrors,"
		fi
		if [ "${#paths[@]}" -eq 0 ]; then
			fail "$signal: $match names no inputs, no mirror and no compare: nothing can judge it"
			continue
		fi
		behind "$signal" "$match" "$window" "$what" "${paths[@]}"
		dated+=("$signal")
	fi

	# A Markdown mirror holds the rows of its original.
	if [ "$mirrors" != "-" ] && [[ "$match" == *.md ]] && [[ "$mirrors" == *.md ]] && [ -f "$match" ] && [ -f "$mirrors" ]; then
		# Two files, not two pipes: west's comm loses lines when both sides
		# are pipes (scripts/lib/sets.sh).
		keys "$mirrors" >"$keys_a"
		keys "$match" >"$keys_b"
		only_orig="$(comm -23 "$keys_a" "$keys_b" | head -5 | paste -sd' ' -)"
		only_copy="$(comm -13 "$keys_a" "$keys_b" | head -5 | paste -sd' ' -)"
		if ! [ -s "$keys_a" ]; then
			fail "$signal: $mirrors holds no table row: a mirror of nothing cannot be held to it"
		fi
		[ -z "$only_orig" ] || fail "$signal: rows of $mirrors that $match does not have: $only_orig"
		[ -z "$only_copy" ] || fail "$signal: rows of $match that $mirrors does not have: $only_copy"
	fi
	[ "$failures" -eq "$before" ] && echo "[PASS] $signal: $match"
done 3<"$rows"

if [ "$judged" -eq 0 ]; then
	echo "check-artifact-freshness: no artifact row is expected: refusing to pass on nothing" >&2
	exit 2
fi
echo
echo "Artifact rows judged: $judged. Compared with what their generator writes: ${#compared[@]}."
if [ "${#dated[@]}" -gt 0 ]; then
	echo "Could only be dated (a commit that touches the document makes it young again): ${#dated[@]}"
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
