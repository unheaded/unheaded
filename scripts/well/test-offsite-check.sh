#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Checks scripts/well/offsite-check.sh (east's verify-and-prune of the
# offsite copies) on sets made in a temporary directory; no database, no
# east. A copy cut short (no SHA256SUMS yet, or a dump missing) must fail
# the check. Pruning keeps the newest WELL_OFFSITE_KEEP sets that verify and
# every set held for WELL_OFFSITE_KEEP_DAYS or less, so neither broken copies
# nor newer sets from a compromised west push the good ones out.
#
#   scripts/well/test-offsite-check.sh
set -euo pipefail

R="$(cd "$(dirname "$0")/../.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf -- "$TMP"' EXIT
fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }

mkset() { # root day time [partial]: a set as offsite-copy.sh leaves it
	local d="$1/sets/$2/well-$3Z"
	mkdir -p "$d"
	printf 'superuser=unheaded\n' >"$d/cluster.env"
	printf 'dump %s %s\n' "$2" "$3" >"$d/unheaded_app.dump"
	(cd "$d" && sha256sum cluster.env unheaded_app.dump >SHA256SUMS)
	case "${4:-}" in
	nosums) rm "$d/SHA256SUMS"; return ;;      # LATEST follows only a whole copy
	nodump) rm "$d/unheaded_app.dump"; return ;;
	esac
	printf '%s/well-%sZ\n' "$2" "$3" >"$1/sets/LATEST"
}
check() { # root [keep]; the record of what east holds is in ROOT.state
	mkdir -p "$1.state"
	WELL_OFFSITE_DIR="$1" WELL_OFFSITE_STATE="$1.state" WELL_OFFSITE_KEEP="${2:-14}" WELL_OFFSITE_MIN_FREE_MB="${MIN_FREE:-1}" "$R/scripts/well/offsite-check.sh"
}
later() { # root days: every set on record has been held that much longer
	[[ -f "$1.state/held" ]] || { fail "$(basename "$1"): the check left no record of what it holds"; return 0; }
	awk -v s=$(($2 * 86400)) '$1 == "set" { $2 += s } 1' "$1.state/held" >"$1.state/new"
	mv "$1.state/new" "$1.state/held"
}
count() { find "$1/sets" -mindepth 2 -maxdepth 2 -type d -name 'well-*Z' | wc -l; }

# Every set verifies.
A="$TMP/a"
mkset "$A" 2026-10-20 033000
mkset "$A" 2026-10-21 033000
if check "$A" >/dev/null 2>&1; then pass "good sets verify"; else fail "good sets fail the check"; fi

# A copy cut short before SHA256SUMS arrived is not a good set.
B="$TMP/b"
mkset "$B" 2026-10-20 033000
mkset "$B" 2026-10-21 033000 nosums
if out="$(check "$B" 2>&1)"; then fail "a set without SHA256SUMS passes"
elif [[ "$out" == *"BAD 2026-10-21/well-033000Z"* ]]; then pass "a set without SHA256SUMS fails the check"
else fail "set without SHA256SUMS: $(tail -1 <<<"$out")"; fi

# A copy missing a dump SHA256SUMS lists.
C="$TMP/c"
mkset "$C" 2026-10-20 033000
mkset "$C" 2026-10-21 033000 nodump
if out="$(check "$C" 2>&1)"; then fail "a set missing a dump passes"
elif [[ "$out" == *"BAD 2026-10-21/well-033000Z"* ]]; then pass "a set missing a dump fails the check"
else fail "set missing a dump: $(tail -1 <<<"$out")"; fi

# Pruning counts sets that verify: with keep 2, two good old sets and two
# newer broken copies, both good sets stay.
D="$TMP/d"
mkset "$D" 2026-10-17 033000
mkset "$D" 2026-10-18 033000
mkset "$D" 2026-10-19 033000
mkset "$D" 2026-10-20 033000 nosums
mkset "$D" 2026-10-21 033000 nosums
check "$D" 2 >/dev/null 2>&1 || true
later "$D" 31
check "$D" 2 >/dev/null 2>&1 || true
if [[ -f "$D/sets/2026-10-19/well-033000Z/SHA256SUMS" && -f "$D/sets/2026-10-18/well-033000Z/SHA256SUMS" ]]; then
	pass "pruning keeps the newest 2 good sets"
else fail "pruning removed good sets: $(cd "$D/sets" && find . -name 'well-*' | sort | paste -sd' ')"; fi
[[ ! -d "$D/sets/2026-10-17/well-033000Z" ]] && pass "the oldest good set is pruned" || fail "the oldest good set was kept"

# Retention on good sets only.
E="$TMP/e"
for day in 17 18 19 20; do mkset "$E" "2026-10-$day" 033000; done
check "$E" 2 >/dev/null 2>&1 || true
later "$E" 31
# The newest arrived today.
sed -i "/2026-10-20/s/^set [0-9]*/set 0/" "$E.state/held"
if check "$E" 2 >/dev/null 2>&1; then pass "keep 2 over 4 good sets passes"; else fail "keep 2 over 4 good sets fails"; fi
n=$(count "$E")
((n == 2)) && pass "retention keeps 2" || fail "retention left $n sets"

# The newest copy is too old: the sender stopped, and no set is bad.
F="$TMP/f"
mkset "$F" 2026-10-21 033000
touch -d '-50 hours' "$F/sets/2026-10-21/well-033000Z/SHA256SUMS"
if out="$(check "$F" 2>&1)"; then fail "a newest set 50 h old passes"
elif [[ "$out" == *"h old (> 36h)"* ]]; then pass "a newest set 50 h old fails the check"
else fail "newest set 50 h old: $(tail -1 <<<"$out")"; fi

# The same with an mtime west has set to now.
mkset "$TMP/f2" 2026-10-21 033000
check "$TMP/f2" >/dev/null 2>&1 || true
later "$TMP/f2" 2
touch "$TMP/f2/sets/2026-10-21/well-033000Z/SHA256SUMS"
if out="$(check "$TMP/f2" 2>&1)"; then fail "a newest set held for 2 days passes as new"
elif [[ "$out" == *"h old (> 36h)"* ]]; then pass "a newest set held for 2 days fails the check, whatever its mtime"
else fail "newest set held for 2 days: $(tail -1 <<<"$out")"; fi

# LATEST names a set that is not there.
G="$TMP/g"
mkset "$G" 2026-10-21 033000
echo 2026-10-22/well-033000Z >"$G/sets/LATEST"
if out="$(check "$G" 2>&1)"; then fail "LATEST naming an absent set passes"
elif [[ "$out" == *"is not here"* ]]; then pass "LATEST naming an absent set fails the check"
else fail "LATEST naming an absent set: $(tail -1 <<<"$out")"; fi

# A listing that ends in an error is not the whole list, and nothing is pruned.
H="$TMP/h"
for day in 19 20 21; do mkset "$H" "2026-10-$day" 033000; done
check "$H" 2 >/dev/null 2>&1 || true
later "$H" 31
mkdir "$TMP/bin"
printf '#!/bin/sh\n"%s" "$@"\nexit 1\n' "$(command -v find)" >"$TMP/bin/find"
chmod 755 "$TMP/bin/find"
if out="$(PATH="$TMP/bin:$PATH" check "$H" 2 2>&1)"; then fail "a directory that cannot be read passes"
elif [[ -d "$H/sets/2026-10-19/well-033000Z" ]]; then pass "a directory that cannot be read fails the check and prunes nothing"
else fail "a directory that cannot be read: a set was pruned"; fi

# A compromised west: 14 newer sets with good checksums, the old names and
# mtimes made ancient. The 14 real ones, held for 29 days, all stay.
I="$TMP/i"
for day in {01..14}; do mkset "$I" "2026-10-$day" 033000; done
check "$I" >/dev/null 2>&1 || fail "14 good sets fail the check"
later "$I" 29
for day in {01..14}; do mkset "$I" "2099-01-$day" 033000; done
find "$I/sets" -path '*/2026-*' -exec touch -d 2001-01-01 {} +
check "$I" >/dev/null 2>&1 || fail "28 good sets fail the check"
n=$(count "$I")
((n == 28)) && pass "14 newer sets do not push out sets held for 29 days" || fail "14 newer sets pushed real ones out: $n of 28 left"
later "$I" 2
check "$I" >/dev/null 2>&1 || true
[[ ! -d "$I/sets/2026-10-14" && -d "$I/sets/2099-01-01" ]] && pass "beyond the count and held for 31 days, they go" || fail "old sets beyond the count are never pruned"

# Held is east's uptime between two runs, whatever the clock says; after a
# reboot it is the uptime since then.
J="$TMP/j"
mkset "$J" 2026-10-20 033000
check "$J" >/dev/null 2>&1 || true
read -r up _ </proc/uptime
up="${up%.*}"
held() { awk '$1 == "set" { print $2 }' "$J.state/held"; }
sed -i "1s/ [0-9]*\$/ $((up > 100 ? up - 100 : 0))/" "$J.state/held"
check "$J" >/dev/null 2>&1 || true
h="$(held)"
((h >= (up > 100 ? 100 : up) && h < 160)) && pass "the time between two runs is counted" || fail "100 s between two runs counted as $h"
sed -i -e "1s/.*/boot another 999999999/" -e "2s/^set [0-9]*/set 0/" "$J.state/held"
check "$J" >/dev/null 2>&1 || true
h="$(held)"
((h >= up && h < up + 60)) && pass "after a reboot the uptime is counted" || fail "after a reboot $h counted, uptime $up"

# A name made ahead of its set gains no time.
K="$TMP/k"
mkset "$K" 2026-10-20 033000
mkset "$K" 2026-10-21 033000 nosums
check "$K" >/dev/null 2>&1 || true
later "$K" 40
mkset "$K" 2026-10-21 033000
check "$K" >/dev/null 2>&1 || true
grep -Eq '^set 0 [0-9a-f]{64} 2026-10-21/' "$K.state/held" && pass "a set is held from when it first verified" || fail "a directory made ahead of its set counts as held: $(cat "$K.state/held")"

# A set overwritten in place, with checksums that fit.
L="$TMP/l"
mkset "$L" 2026-10-20 033000
mkset "$L" 2026-10-21 033000
check "$L" >/dev/null 2>&1 || true
echo other >"$L/sets/2026-10-20/well-033000Z/unheaded_app.dump"
(cd "$L/sets/2026-10-20/well-033000Z" && sha256sum cluster.env unheaded_app.dump >SHA256SUMS)
for run in first second; do
	if out="$(check "$L" 2>&1)"; then fail "an overwritten set passes the $run time"
	elif [[ "$out" == *"BAD 2026-10-20/well-033000Z: not the set"* ]]; then pass "an overwritten set fails the check, $run time"
	else fail "an overwritten set: $(tail -1 <<<"$out")"; fi
done

# Too little room: said, and nothing is pruned for it.
M="$TMP/m"
for day in 18 19 20 21; do mkset "$M" "2026-10-$day" 033000; done
if out="$(MIN_FREE=999999999 check "$M" 2 2>&1)"; then fail "a full disk passes"
elif [[ "$out" == *"DISK FULL"* && "$(count "$M")" == 4 ]]; then pass "a full disk fails the check and prunes nothing"
else fail "a full disk: $(count "$M") of 4 sets left, $(tail -1 <<<"$out")"; fi

# The record: damaged, absent, or where the sender can write it.
N="$TMP/n"
for day in 18 19 20 21; do mkset "$N" "2026-10-$day" 033000; done
check "$N" 2 >/dev/null 2>&1 || true
later "$N" 31
cp "$N.state/held" "$TMP/held"
for damage in '1d' '$s/.*/set 1/' '1s/.*/boot x -5/'; do
	sed "$damage" "$TMP/held" >"$N.state/held"
	if out="$(check "$N" 2 2>&1)"; then fail "a damaged record passes ($damage)"
	elif [[ "$out" == *"is damaged"* && "$(count "$N")" == 4 ]]; then pass "a damaged record fails the check and prunes nothing ($damage)"
	else fail "a damaged record ($damage): $(tail -1 <<<"$out")"; fi
done
cp "$TMP/held" "$N.state/held"
mkdir "$N.state/held.tmp" # so the new record cannot be written
if out="$(check "$N" 4 2>&1)"; then fail "a record that cannot be written passes"
elif [[ "$out" == *"cannot write"* ]]; then pass "a record that cannot be written fails the check"
else fail "a record that cannot be written: $(tail -1 <<<"$out")"; fi
mkdir "$N/sets/state"
for dir in "$N/sets/state" "$TMP/absent"; do
	rc=0
	WELL_OFFSITE_DIR="$N" WELL_OFFSITE_STATE="$dir" "$R/scripts/well/offsite-check.sh" >/dev/null 2>&1 || rc=$?
	((rc == 2)) && pass "refused: a record in ${dir#"$TMP"/}" || fail "a record in ${dir#"$TMP"/}: exit $rc"
done

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
