#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# lib-disks.sh: which physical disks hold a path, and a refusal when a backup
# set would share one with the data it copies (ADR-147 decision 6, the
# Well's rule). Sourced by scripts/backup/{clickhouse,victoria}-backup.sh.
#
# disks_of_dev and disks_of_path are scripts/db-backup.sh:64-83, moved here
# verbatim (db-backup.sh keeps its own copy: the Well's installed script is
# standalone). Also what the four scripts share: store-set.py (the one that
# touches what a container can write), the check that a set directory is in
# no container's reach, the meta.env parser and the textfile writer. Disks come from sysfs: through device-mapper/LVM slaves down
# to the whole disk of a partition.

disks_of_dev() {
	local d s found=0
	d="$(readlink -f "/sys/dev/block/$1")" && [[ -d "$d" ]] || return 1
	for s in "$d"/slaves/*; do
		[[ -e "$s/dev" ]] || continue
		found=1
		disks_of_dev "$(<"$s/dev")" || return 1
	done
	((found)) && return 0
	if [[ -f "$d/partition" ]]; then basename "$(dirname "$d")"; else basename "$d"; fi
}
disks_of_path() {
	local mm
	mm="$(findmnt -no MAJ:MIN -T "$1" | tr -d "[:space:]")" && [[ -n "$mm" ]] || return 1
	disks_of_dev "$mm" | sort -u
}

# refuse_shared_disk <data-path> <set-root> <tag>: exit 1 unless the two
# paths are on different physical disks (as db-backup.sh:84-94 does for
# WELL_BACKUP_OTHER_DISK=1). A list of disks that broke off half way (one leg
# of a volume group) counts as no list.
refuse_shared_disk() {
	local data="$1" root="$2" tag="$3" data_disks set_disks shared
	data_disks="$(disks_of_path "$data" | paste -sd' ')" || data_disks=""
	set_disks="$(disks_of_path "$root" | paste -sd' ')" || set_disks=""
	[[ -n "$data_disks" ]] || { echo "[$tag] cannot tell which disk holds $data" >&2; exit 1; }
	[[ -n "$set_disks" ]] || { echo "[$tag] cannot tell which disk holds $root" >&2; exit 1; }
	shared="$(comm -12 <(tr ' ' '\n' <<<"$data_disks") <(tr ' ' '\n' <<<"$set_disks") | paste -sd' ')" ||
		{ echo "[$tag] cannot compare the disks of $data and $root" >&2; exit 1; }
	[[ -z "$shared" ]] || { echo "[$tag] refusing: $root and the data ($data) share disk(s): $shared" >&2; exit 1; }
	echo "[$tag] data on $data_disks, sets on $set_disks"
}

# store_set <args>: store-set.py beside this file. -I: no module from the
# working directory or the environment.
STORE_SET_PY="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/store-set.py"
store_set() { python3 -I "$STORE_SET_PY" "$@"; }

# refuse_mounted <dir> <tag>: exit 1 when a running container can write in
# <dir>, or above it. What root keeps there is only root's while that holds.
refuse_mounted() {
	local dir="$1" tag="$2" ids id src srcs now
	ids="$("${DOCKER[@]}" ps -q --no-trunc)" || { echo "[$tag] cannot list the containers" >&2; exit 1; }
	for id in $ids; do
		srcs="$("${DOCKER[@]}" inspect "$id" --format '{{range .Mounts}}{{if .RW}}{{println .Source}}{{end}}{{end}}' 2>/dev/null)" || {
			# One that has ended since the list was made mounts nothing.
			now="$("${DOCKER[@]}" ps -q --no-trunc)" || { echo "[$tag] cannot list the containers" >&2; exit 1; }
			grep -qxF -- "$id" <<<"$now" || continue
			echo "[$tag] refusing: cannot see what container ${id:0:12} can write" >&2
			exit 1
		}
		while IFS= read -r src; do
			[[ -n "$src" ]] || continue
			src="$(readlink -m -- "$src")" # $dir is resolved too
			src="${src%/}"
			if [[ "$dir/" == "$src/"* || "$src/" == "$dir/"* ]]; then
				echo "[$tag] refusing: container ${id:0:12} can write in $dir" >&2
				exit 1
			fi
		done <<<"$srcs"
	done
}

# image_of <image> <repository>: the image a set names must be one of the
# store's own, so a set cannot choose what a drill starts.
image_of() { [[ "$1" =~ ^[A-Za-z0-9._/:@-]+$ && ( "$1" == "$2" || "$1" == "$2":* || "$1" == "$2"@* ) ]]; }

# write_prom <dir> <file> <lines...>: a .prom file for huginn, atomically,
# 0644, only # HELP / # TYPE comments. Other accounts write in that
# directory too, so the file is made under a name nobody can guess.
write_prom() {
	local dir="$1" file="$2"
	shift 2
	printf '%s\n' "$@" | store_set put "$dir" "$file" 0644
}

# read_meta <file>: KEY=VALUE lines into META_<KEY> variables, accepting only
# ^[A-Z]+=[A-Za-z0-9_:./@-]*$ (no quotes, no spaces, nothing a shell would
# run). Any other line: exit 1, and the line is not shown.
read_meta() {
	local line k v n=0
	while IFS= read -r line || [[ -n "$line" ]]; do
		n=$((n + 1))
		[[ "$line" =~ ^([A-Z]+)=([A-Za-z0-9_:./@-]*)$ ]] || { echo "[meta] refusing: line $n is not KEY=VALUE" >&2; exit 1; }
		k="${BASH_REMATCH[1]}" v="${BASH_REMATCH[2]}"
		printf -v "META_$k" '%s' "$v"
	done <"$1"
}
