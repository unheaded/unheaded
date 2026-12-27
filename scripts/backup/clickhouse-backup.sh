#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# clickhouse-backup.sh: one backup set of ClickHouse's log database (ADR-147
# decision 6, S-SEE-AND-SURVIVE Phase 9). ClickHouse holds the audit logs
# for 455 days and had no copy (Erda F15).
#
# Two directories, and the line between them is the point:
#
#   CH_BACKUP_DIR   ClickHouse's own (uid 16707), mounted in its container at
#                   /backups. BACKUP DATABASE ... TO File('<name>') writes
#                   there (config/clickhouse/backups.xml allows only that
#                   path). Everything in it is data from a container: this
#                   script reads it through store-set.py alone, which follows
#                   no name, and prints none of it.
#   CH_SETS_DIR     root's alone (0700), in no container's reach. The set is
#                   copied there, and beside each one:
#     <name>.SHA256SUMS   over every file of the set, as copied
#     <name>.meta.env     NAME, DB, TABLE, FROM, CUTOFF, ROWS, IMAGE, BYTES
#     LATEST              the newest set's name
#
# ROWS is count() FINAL of the logs between FROM (CUTOFF - 89 days) and
# CUTOFF (5 minutes before the backup): inside every TTL, so neither a
# merge nor a TTL pass can change it after a restore. clickhouse-drill.sh
# restores the set into a throwaway container and must count the same.
# The newest CH_BACKUP_KEEP sets are kept.
#
# The old layout (until 2026-12-26: sets, side files and LATEST all in
# CH_BACKUP_DIR) is taken over by itself. Each run copies the old sets not in
# CH_SETS_DIR yet: one is taken when its side files are root's own and every
# file matches its SHA256SUMS. The old copies stay where they are, so the old
# scripts can still be put back, and go when they are older than the oldest
# set kept.
#
# Root: the sets belong to ClickHouse's uid, and docker's socket is root
# anyway. The password stays in the container's environment, where the client
# reads it: a process in there is one of the host, and so are its arguments.
#
# Environment:
#   CH_CONTAINER          default unheaded-clickhouse
#   CH_BACKUP_DIR         ClickHouse's directory on the host (default /srv/backups/unheaded-clickhouse)
#   CH_SETS_DIR           the sets, root's alone (default CH_BACKUP_DIR with .sets after it)
#   CH_BACKUP_KEEP        sets kept (default 14)
#   CH_BACKUP_DB          database (default unheaded_logs)
#   CH_BACKUP_TABLE       table counted (default logs)
#   CH_UID                ClickHouse's uid and group, who may read a set in the drill (default 16707)
#   CH_BACKUP_OTHER_DISK  1: refuse when the sets share a disk with the data (the unit sets it)
#   STORE_SET_MAX_BYTES   a set larger than this is refused (default 20 GiB)
#   STORE_SET_MAX_FILES   and one of more files than this (default 200000)
#   STORE_METRICS_DIR     write store_backup_clickhouse.prom there on success
set -euo pipefail
umask 077

C="${CH_CONTAINER:-unheaded-clickhouse}"
DROP="${CH_BACKUP_DIR:-/srv/backups/unheaded-clickhouse}"
SETS="${CH_SETS_DIR:-${DROP%/}.sets}"
KEEP="${CH_BACKUP_KEEP:-14}"
DB="${CH_BACKUP_DB:-unheaded_logs}"
TABLE="${CH_BACKUP_TABLE:-logs}"
CH_UID="${CH_UID:-16707}"
TAG=clickhouse-backup
# shellcheck source=scripts/backup/lib-disks.sh
. "$(dirname "$0")/lib-disks.sh"

[[ "$KEEP" =~ ^[1-9][0-9]*$ ]] || { echo "[$TAG] CH_BACKUP_KEEP must be a positive integer" >&2; exit 2; }
[[ "$CH_UID" =~ ^[0-9]+$ ]] || { echo "[$TAG] CH_UID is a number" >&2; exit 2; }
[[ "$DB" =~ ^[a-z_][a-z0-9_]*$ && "$TABLE" =~ ^[a-z_][a-z0-9_]*$ ]] || { echo "[$TAG] bad database or table name" >&2; exit 2; }
[[ "$C" =~ ^[A-Za-z0-9_.-]+$ ]] || { echo "[$TAG] bad container name" >&2; exit 2; }
command -v python3 >/dev/null || { echo "[$TAG] python3 is required" >&2; exit 2; }
[[ -d "$DROP" ]] || { echo "[$TAG] $DROP does not exist (install -d -m 0700 -o 16707 -g 16707 it)" >&2; exit 1; }
[[ -d "$SETS" ]] || { echo "[$TAG] $SETS does not exist (install -d -m 0700 it, root's)" >&2; exit 1; }
DROP="$(cd "$DROP" && pwd -P)"
SETS="$(cd "$SETS" && pwd -P)"
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
START=$SECONDS

mount_src() { "${DOCKER[@]}" inspect "$C" --format "{{range .Mounts}}{{if eq .Destination \"$1\"}}{{.Source}}{{end}}{{end}}"; }
BACKUPS_SRC="$(mount_src /backups)" || { echo "[$TAG] cannot inspect $C" >&2; exit 1; }
[[ -n "$BACKUPS_SRC" && "$(cd "$BACKUPS_SRC" 2>/dev/null && pwd -P)" == "$DROP" ]] ||
	{ echo "[$TAG] ClickHouse has no /backups mount of $DROP: recreate it from docker-compose.yml" >&2; exit 1; }
refuse_mounted "$SETS" "$TAG"
if [[ "${CH_BACKUP_OTHER_DISK:-0}" == 1 ]]; then
	DATA="$(mount_src /var/lib/clickhouse)"
	[[ -n "$DATA" ]] || { echo "[$TAG] cannot find $C's data directory on the host" >&2; exit 1; }
	refuse_shared_disk "$DATA" "$SETS" "$TAG"
fi

# ch <query>: one query, as the container's own user, password from its env.
# The answer is a container's: at most 4 KiB of it is read.
ch() {
	# shellcheck disable=SC2016 # expanded inside the container, on purpose
	"${DOCKER[@]}" exec -i "$C" sh -c 'exec clickhouse-client --user "${CLICKHOUSE_USER:-default}" --query "$1"' sh "$1" 2>/dev/null | head -c 4096
}

# The old layout: what is there and not here. Only names with side files of
# root's own beside them are looked at: any other is ClickHouse's doing.
taken=0
OLD="$(store_set names --own "$DROP" ch)" || { echo "[$TAG] the old layout is not read (reason above); the backup goes on" >&2; OLD=""; }
for name in $OLD; do
	if got="$(store_set --gid "$CH_UID" adopt "$DROP" "$name" "$SETS")"; then
		[[ "$got" == there ]] || { taken=$((taken + 1)); echo "[$TAG] taken over from the old layout: $name (files, bytes: ${got#adopted })"; }
	else
		echo "[$TAG] $name in the old layout is not taken over (reason above)" >&2
	fi
done

NAME="ch-$(date -u +%Y%m%dT%H%M%SZ)"
CUTOFF=$(($(date +%s) - 300))
FROM=$((CUTOFF - 89 * 86400))
ROWS="$(ch "SELECT count() FROM $DB.$TABLE FINAL WHERE timestamp >= toDateTime64($FROM, 3, 'UTC') AND timestamp < toDateTime64($CUTOFF, 3, 'UTC')")" ||
	{ echo "[$TAG] cannot count $DB.$TABLE" >&2; exit 1; }
[[ "$ROWS" =~ ^[0-9]{1,19}$ ]] || { echo "[$TAG] the count of $DB.$TABLE is not a number" >&2; exit 1; }

echo "[$TAG] BACKUP DATABASE $DB TO File('$NAME') ($ROWS rows in the window)"
ANSWER="$(ch "BACKUP DATABASE $DB TO File('$NAME')")" || { echo "[$TAG] BACKUP failed" >&2; exit 1; }
[[ "$(awk '{print $2; exit}' <<<"$ANSWER")" == BACKUP_CREATED ]] || { echo "[$TAG] BACKUP did not answer BACKUP_CREATED (${#ANSWER} bytes of answer)" >&2; exit 1; }

got="$(store_set --gid "$CH_UID" copy "$DROP" "$NAME" "$SETS" "$NAME")" || { echo "[$TAG] the set was not copied (reason above)" >&2; exit 1; }
read -r FILES BYTES <<<"$got"
IMAGE="$("${DOCKER[@]}" inspect -f '{{.Config.Image}}' "$C")"
printf 'NAME=%s\nDB=%s\nTABLE=%s\nFROM=%s\nCUTOFF=%s\nROWS=%s\nIMAGE=%s\nBYTES=%s\n' \
	"$NAME" "$DB" "$TABLE" "$FROM" "$CUTOFF" "$ROWS" "$IMAGE" "$BYTES" | store_set put "$SETS" "$NAME.meta.env" 0600
# On the disk before LATEST names it and ClickHouse's own copy goes.
sync -f "$SETS"
printf '%s\n' "$NAME" | store_set put "$SETS" LATEST 0600
store_set drop "$DROP" "$NAME" || echo "[$TAG] ClickHouse's copy of $NAME is still in $DROP" >&2

# Retention: the newest KEEP here; there, whatever is older than those.
NAMES="$(store_set names "$SETS" ch)" || { echo "[$TAG] the set $NAME is kept, but retention cannot list $SETS" >&2; exit 1; }
mapfile -t HAVE <<<"$NAMES"
for old in "${HAVE[@]:KEEP}"; do
	store_set drop "$SETS" "$old"
	echo "[$TAG] retention removed $old"
done
if ((${#HAVE[@]} >= KEEP)); then
	# The new set is complete: what stays there is a warning, not a failure.
	gone="$(store_set prune "$DROP" ch "${HAVE[KEEP - 1]}")" || echo "[$TAG] old sets are left in ClickHouse's directory (reason above)" >&2
	[[ "$gone" =~ ^[0-9]+$ ]] || gone=0
	((gone == 0)) || echo "[$TAG] retention removed $gone from ClickHouse's directory"
fi

if [[ -n "${STORE_METRICS_DIR:-}" ]]; then
	write_prom "$STORE_METRICS_DIR" store_backup_clickhouse.prom \
		"# HELP unheaded_store_backup_last_success_timestamp_seconds Last complete backup set of the store (scripts/backup)." \
		"# TYPE unheaded_store_backup_last_success_timestamp_seconds gauge" \
		"unheaded_store_backup_last_success_timestamp_seconds{store=\"clickhouse\"} $(date +%s)" \
		"unheaded_store_backup_bytes{store=\"clickhouse\"} $BYTES" \
		"unheaded_store_backup_duration_seconds{store=\"clickhouse\"} $((SECONDS - START))"
fi
echo "[$TAG] backup complete: $SETS/$NAME ($FILES files, $BYTES bytes, $ROWS rows in the window); taken over: $taken; sets retained: $(( ${#HAVE[@]} < KEEP ? ${#HAVE[@]} : KEEP ))"
