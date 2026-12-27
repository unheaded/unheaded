#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# East's side of the offsite copies (ERDA 1.2): every set under
# $WELL_OFFSITE_DIR/sets must verify against its SHA256SUMS and the newest
# must be younger than $WELL_OFFSITE_MAX_AGE_H hours. A set is removed (the
# sender cannot delete) only when both hold: $WELL_OFFSITE_KEEP newer sets
# verified, and east has held it for more than $WELL_OFFSITE_KEEP_DAYS days.
# The count alone would let a compromised west push the real sets out with
# 14 newer ones; the days alone would empty east after a long power-off.
#
# "Held" is counted here, from one run to the next, by east's uptime: not by
# a name or an mtime, which west writes, nor by east's clock, which west
# serves (NTP over the P2P link). Time east was off is not counted. The
# record also has the hash of each set's SHA256SUMS as first verified: the
# account can overwrite a file in place, and a set changed that way is BAD
# even when its new sums fit. The record is outside the sender's chroot.
#
# With less than $WELL_OFFSITE_MIN_FREE_MB free it says so and fails; it
# never removes a set to make room.
# Exit 1 on any bad or missing set, so the unit fails visibly.
#
# Run daily by unheaded-well-offsite-check.service as well-backup-copy.
set -euo pipefail
die() { echo "[offsite-check] $1" >&2; exit "${2:-1}"; }
BASE="${WELL_OFFSITE_DIR:-/var/backups/unheaded-well-west}"
ROOT="$BASE/sets"
KEEP="${WELL_OFFSITE_KEEP:-14}"
KEEP_DAYS="${WELL_OFFSITE_KEEP_DAYS:-30}"
MIN_FREE_MB="${WELL_OFFSITE_MIN_FREE_MB:-1024}"
MAX_AGE_H="${WELL_OFFSITE_MAX_AGE_H:-36}"
STATE_DIR="${WELL_OFFSITE_STATE:-${STATE_DIRECTORY:-/var/lib/unheaded-well-offsite-check}}"
for name in KEEP KEEP_DAYS MIN_FREE_MB MAX_AGE_H; do
	[[ "${!name}" =~ ^[1-9][0-9]{0,8}$ ]] || die "WELL_OFFSITE_$name must be a positive integer" 2
done
[[ -d "$STATE_DIR" ]] || die "no directory $STATE_DIR for the record of what east holds (the unit's StateDirectory=); nothing pruned" 2
case "$(realpath -- "$STATE_DIR")/" in
"$(realpath -m -- "$BASE")"/*) die "$STATE_DIR is where the sender can write; nothing pruned" 2 ;;
esac
STATE="$STATE_DIR/held"

# The record: "boot ID UPTIME", then "set SECONDS_HELD HASH NAME" a line.
# One that cannot be read whole ends the check before anything is pruned.
declare -A held=() sums=()
read -r up _ </proc/uptime
up="${up%.*}"
boot="$(cat /proc/sys/kernel/random/boot_id)"
if [[ -e "$STATE" ]]; then
	record="$(cat "$STATE")" || die "cannot read $STATE; nothing pruned"
	read -r word was_boot was_up <<<"$record"
	[[ "$word" == boot && "$was_up" =~ ^[0-9]{1,12}$ ]] || die "$STATE is damaged; nothing pruned"
	passed="$up"
	[[ "$was_boot" != "$boot" ]] || passed=$((up - was_up))
	((passed >= 0)) || die "$STATE is damaged; nothing pruned"
	while read -r word seconds sum name; do
		[[ "$word" == set && "$seconds" =~ ^[0-9]{1,12}$ && "$sum" =~ ^(-|[0-9a-f]{64})$ && -n "$name" ]] || die "$STATE is damaged; nothing pruned"
		held["$name"]=$((10#$seconds + passed))
		sums["$name"]="$sum"
	done < <(tail -n +2 <<<"$record")
fi

# Newest first. A set counts once it verifies; one without SHA256SUMS (a
# copy cut short) is BAD, not skipped, so broken copies never push good
# sets out.
# A directory that cannot be read ends the check before anything is pruned.
found="$(find "$ROOT" -mindepth 2 -maxdepth 2 -type d -name 'well-[0-9][0-9][0-9][0-9][0-9][0-9]Z' \
	-path "$ROOT/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]/*" | sort -r)" || { echo "[offsite-check] cannot read every set under $ROOT" >&2; exit 1; }
SETS=()
[[ -z "$found" ]] || mapfile -t SETS <<<"$found"
bad=0 n=0 record="boot $boot $up"
for set_dir in "${SETS[@]}"; do
	name="${set_dir#"$ROOT"/}"
	seconds="${held[$name]:-0}" first="${sums[$name]:--}"
	if ((n >= KEEP && seconds > KEEP_DAYS * 86400)); then
		rm -rf -- "$set_dir"
		rmdir --ignore-fail-on-non-empty -- "$(dirname "$set_dir")"
		echo "[offsite-check] pruned $name"
		continue
	elif [[ -f "$set_dir/SHA256SUMS" ]] && (cd "$set_dir" && sha256sum --quiet --strict -c SHA256SUMS); then
		sum="$(sha256sum <"$set_dir/SHA256SUMS")"
		sum="${sum%% *}"
		if [[ "$first" == - ]]; then
			# Held from here on: a name made ahead of its set gains nothing.
			seconds=0 first="$sum"
		fi
		if [[ "$first" == "$sum" ]]; then
			n=$((n + 1))
		else
			echo "[offsite-check] BAD $name: not the set east first verified, it was overwritten" >&2
			bad=$((bad + 1))
		fi
	else
		echo "[offsite-check] BAD $name" >&2
		bad=$((bad + 1))
	fi
	held["$name"]="$seconds"
	record+=$'\n'"set $seconds $first $name"
done
{ printf '%s\n' "$record" >"$STATE.tmp" && mv -f -- "$STATE.tmp" "$STATE"; } || die "cannot write $STATE (disk full?): how long east has held each set is not recorded"

free_mb="$(df --output=avail -B1M -- "$ROOT" | tail -n 1)" || die "cannot tell how much room $ROOT has"
if ((free_mb < MIN_FREE_MB)); then
	echo "[offsite-check] DISK FULL: ${free_mb// /} MiB free under $ROOT (< $MIN_FREE_MB), ${#SETS[@]} set(s) seen. No set is removed to make room: look at what west sent, then remove by hand" >&2
	bad=$((bad + 1))
fi
((n > 0)) || { echo "[offsite-check] no good sets in $ROOT" >&2; exit 1; }

latest="$(cat "$ROOT/LATEST" 2>/dev/null || true)"
[[ "$latest" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}/well-[0-9]{6}Z$ && -f "$ROOT/$latest/SHA256SUMS" ]] || { echo "[offsite-check] LATEST ($latest) is not here" >&2; exit 1; }
# The older of what the file says and what east has counted.
age=$(($(date +%s) - $(stat -c %Y "$ROOT/$latest/SHA256SUMS")))
((age >= ${held[$latest]:-0})) || age="${held[$latest]}"
age_h=$((age / 3600))
((age_h <= MAX_AGE_H)) || { echo "[offsite-check] newest set $latest is ${age_h}h old (> ${MAX_AGE_H}h)" >&2; bad=$((bad + 1)); }
((bad == 0)) || exit 1
echo "[offsite-check] $n set(s) verified; newest $latest (${age_h}h)"
