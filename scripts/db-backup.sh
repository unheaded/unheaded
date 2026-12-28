#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# The Well: one backup set of the whole cluster.
#
#   scripts/db-backup.sh [--keep N]
#
# A set is a directory <root>/<YYYY-MM-DD>/well-<HHMMSS>Z/ holding
#   globals.sql      roles and tablespaces (pg_dumpall --globals-only
#                    --no-role-passwords: no password hashes; role passwords
#                    come from the environment, W-07, and are set again after
#                    a restore with scripts/well/set-role-passwords.sh)
#   <db>.dump        pg_dump -Fc of every database that accepts connections
#                    (enumerated from pg_database, never a fixed list),
#                    except WELL_BACKUP_EXCLUDE (Zhen's database has its own
#                    set, ADR-149)
#   cluster.env      superuser=<name> and server_version=<num>: a restore
#                    needs a server bootstrapped with the same superuser
#                    (globals.sql grants GRANTED BY it)
#   rowcounts.tsv    db, table, exact row count, taken in the same snapshot
#                    as that database's dump (pg_export_snapshot), so a
#                    restore drill can compare like with like
#   SHA256SUMS       over every file above
# It is written under a .partial name and renamed only when every step has
# passed, including pg_restore -l over each dump. Any failure exits non-zero
# and leaves no set behind; what a killed run left is removed by the next
# one. One run at a time per root (flock). Retention deletes only complete well-* sets.
#
# Environment:
#   WELL_BACKUP_DIR  root (default ~/backups/unheaded; refused inside the repo)
#   WELL_CONTAINER   container running The Well (default unheaded-postgres)
#   WELL_BACKUP_KEEP sets to keep (default 14; --keep overrides)
#   WELL_BACKUP_ROLE role to dump as (default well_backup: pg_read_all_data,
#                    db/migrations/023; read-only, never the superuser)
#   WELL_BACKUP_OTHER_DISK=1  refuse when the root shares a physical disk
#                    with the container's data directory
#   WELL_BACKUP_DATABASES  space-separated: dump only these (each must exist,
#                    else exit 1); unset: every database but the excluded
#   WELL_BACKUP_EXCLUDE    space-separated: leave these out (default
#                    unheaded_zhen, the Zhen module's own set; empty keeps all)
#   WELL_BACKUP_SET  the set's name, [a-z]{1,16} (exit 2 otherwise): empty is
#                    the platform's set (well_backup.prom,
#                    unheaded_well_backup_*); a name writes <name>_backup.prom
#                    and unheaded_<name>_backup_* (Zhen's: WELL_BACKUP_SET=zhen,
#                    deploy/systemd/unheaded-zhen-backup.service)
#
# After each set, <root>/LATEST (0644) names it: recency is visible to a
# probe that cannot read the 0700 sets themselves.
#
# Restore and verify a set: scripts/well/restore-drill.sh <set-dir>.
set -euo pipefail
umask 077

KEEP="${WELL_BACKUP_KEEP:-14}"
if [[ "${1:-}" == --keep ]]; then KEEP="${2:?--keep needs a number}"; shift 2; fi
(($# == 0)) || { echo "usage: $0 [--keep N]" >&2; exit 2; }
[[ "$KEEP" =~ ^[1-9][0-9]*$ ]] || { echo "[well] keep must be a positive integer, got '$KEEP'" >&2; exit 2; }
SET="${WELL_BACKUP_SET:-}"
if [[ -n "$SET" && ! "$SET" =~ ^[a-z]{1,16}$ ]]; then
	echo "[well] WELL_BACKUP_SET must be [a-z]{1,16}, got '$SET'" >&2; exit 2
fi
EXCLUDE="${WELL_BACKUP_EXCLUDE-unheaded_zhen}"
ONLY="${WELL_BACKUP_DATABASES:-}"

ROOT="${WELL_BACKUP_DIR:-$HOME/backups/unheaded}"
C="${WELL_CONTAINER:-unheaded-postgres}"
R="$(cd "$(dirname "$0")/.." && pwd)"

mkdir -p "$ROOT"
ROOT="$(cd "$ROOT" && pwd -P)"
case "$ROOT/" in "$(cd "$R" && pwd -P)"/*)
	echo "[well] refusing to write backups inside the repo: $ROOT" >&2; exit 2 ;;
esac

DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
ROLE="${WELL_BACKUP_ROLE:-well_backup}"
[[ "$ROLE" =~ ^[a-z_][a-z0-9_]*$ ]] || { echo "[well] bad role name '$ROLE'" >&2; exit 2; }
"${DOCKER[@]}" exec "$C" pg_isready -q -U "$ROLE" -d postgres || { echo "[well] $C is not running or not accepting connections" >&2; exit 1; }

# WELL_BACKUP_OTHER_DISK=1: refuse unless the sets live on a different
# physical disk from the cluster's data, so one dead disk cannot take both.
# Disks come from sysfs: through device-mapper/LVM slaves down to the whole
# disk of a partition.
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
if [[ "${WELL_BACKUP_OTHER_DISK:-0}" == 1 ]]; then
	DATA="$("${DOCKER[@]}" inspect "$C" --format '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Source}}{{end}}{{end}}')"
	[[ -n "$DATA" ]] || { echo "[well] cannot find $C's data directory on the host" >&2; exit 1; }
	data_disks="$(disks_of_path "$DATA" | paste -sd' ')" || data_disks=""
	set_disks="$(disks_of_path "$ROOT" | paste -sd' ')" || set_disks=""
	[[ -n "$data_disks" ]] || { echo "[well] cannot tell which disk holds $DATA" >&2; exit 1; }
	[[ -n "$set_disks" ]] || { echo "[well] cannot tell which disk holds $ROOT" >&2; exit 1; }
	shared="$(comm -12 <(tr ' ' '\n' <<<"$data_disks") <(tr ' ' '\n' <<<"$set_disks") | paste -sd' ')" ||
		{ echo "[well] cannot compare the disks of $DATA and $ROOT" >&2; exit 1; }
	[[ -z "$shared" ]] || { echo "[well] refusing: $ROOT and the data ($DATA) share disk(s): $shared" >&2; exit 1; }
	echo "[well] data on $data_disks, sets on $set_disks"
fi
# The bootstrap superuser (oid 10): globals grant GRANTED BY it, so a restore
# must bootstrap with the same name (scripts/well/restore-drill.sh).
SU="$("${DOCKER[@]}" exec "$C" psql -X -At -v ON_ERROR_STOP=1 -U "$ROLE" -d postgres -c 'SELECT rolname FROM pg_roles WHERE oid = 10')" ||
	{ echo "[well] cannot connect as $ROLE (db/migrations/023 not applied?)" >&2; exit 1; }

DAY="$(date -u +%F)" T="$(date -u +%H%M%S)"
FINAL="$ROOT/$DAY/well-${T}Z"
PART="$ROOT/$DAY/.partial-well-${T}Z"
[[ ! -e "$FINAL" ]] || { echo "[well] $FINAL already exists" >&2; exit 1; }
exec {LOCK}<"$ROOT"
flock -n "$LOCK" || { echo "[well] another backup writes in $ROOT" >&2; exit 1; }
# Nobody else writes here now, so a .partial set is a killed run's: a whole
# dump, which nothing else would ever remove.
find "$ROOT" -mindepth 2 -maxdepth 2 -type d -name '.partial-well-[0-9][0-9][0-9][0-9][0-9][0-9]Z' \
	-path "$ROOT/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]/*" -exec rm -rf -- {} + -printf '[well] removed what a killed run left: %f\n'
mkdir -p "$PART"
cleanup() { [[ -d "$PART" ]] && rm -rf -- "$PART"; }
trap cleanup EXIT

exec_su() { "${DOCKER[@]}" exec -i "$C" "$@"; }

echo "[well] backing up $C into $FINAL"
exec_su pg_dumpall -U "$ROLE" --globals-only --no-role-passwords >"$PART/globals.sql"
! grep -qiE "PASSWORD '(SCRAM|md5)" "$PART/globals.sql" || { echo "[well] globals dump holds password hashes" >&2; exit 1; }
grep -q '^CREATE ROLE' "$PART/globals.sql" || { echo "[well] globals dump has no roles" >&2; exit 1; }
[[ "$SU" =~ ^[a-z_][a-z0-9_]*$ ]] || { echo "[well] unexpected superuser name '$SU'" >&2; exit 1; }
VERSION="$(exec_su psql -X -At -v ON_ERROR_STOP=1 -U "$ROLE" -d postgres -c 'SHOW server_version_num')" && [[ "$VERSION" =~ ^[0-9]+$ ]] ||
	{ echo "[well] cannot read the server's version" >&2; exit 1; }
printf 'superuser=%s\nserver_version=%s\n' "$SU" "$VERSION" >"$PART/cluster.env"

mapfile -t DBS < <(exec_su psql -X -At -v ON_ERROR_STOP=1 -U "$ROLE" -d postgres \
	-c "SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY 1")
((${#DBS[@]} > 0)) || { echo "[well] no databases found" >&2; exit 1; }
# Which databases this set holds (ADR-149): WELL_BACKUP_DATABASES names them,
# each of which must exist; otherwise all but WELL_BACKUP_EXCLUDE.
if [[ -n "$ONLY" ]]; then
	KEPT=()
	for want in $ONLY; do
		found=0
		for db in "${DBS[@]}"; do [[ "$db" == "$want" ]] && found=1; done
		((found)) || { echo "[well] WELL_BACKUP_DATABASES names $want, which does not exist" >&2; exit 1; }
		KEPT+=("$want")
	done
	DBS=("${KEPT[@]}")
elif [[ -n "$EXCLUDE" ]]; then
	KEPT=()
	for db in "${DBS[@]}"; do
		skip=0
		for x in $EXCLUDE; do [[ "$db" == "$x" ]] && skip=1; done
		((skip)) || KEPT+=("$db")
	done
	DBS=("${KEPT[@]}")
fi
((${#DBS[@]} > 0)) || { echo "[well] no databases left to back up" >&2; exit 1; }

printf 'db\ttable\trows\n' >"$PART/rowcounts.tsv"
# One row per ordinary or partitioned table outside the system schemas, with
# an exact count. query_to_xml lets one statement count every table.
COUNTS="SELECT format('%I.%I', n.nspname, c.relname),
       (xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM %I.%I', n.nspname, c.relname), false, true, '')))[1]::text
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema')
   AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'
 ORDER BY 1;"

for db in "${DBS[@]}"; do
	[[ "$db" =~ ^[A-Za-z0-9_]+$ ]] || { echo "[well] unexpected database name '$db'" >&2; exit 1; }
	# Hold a REPEATABLE READ transaction open, export its snapshot, dump in
	# that snapshot, then count in the same transaction.
	coproc PSQL { exec_su psql -X -q -At -v ON_ERROR_STOP=1 -U "$ROLE" -d "$db" 2>&1; }
	echo "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SELECT pg_export_snapshot();" >&"${PSQL[1]}"
	IFS= read -r -t 30 snap <&"${PSQL[0]}" || { echo "[well] $db: no snapshot" >&2; exit 1; }
	[[ "$snap" =~ ^[0-9A-F]+-[0-9A-F]+-[0-9]+$ ]] || { echo "[well] $db: bad snapshot '$snap'" >&2; exit 1; }
	exec_su pg_dump -U "$ROLE" -Fc --snapshot="$snap" -d "$db" >"$PART/$db.dump"
	printf '%s\n' "$COUNTS" "SELECT '__end__';" >&"${PSQL[1]}"
	while IFS= read -r -t 300 line <&"${PSQL[0]}"; do
		[[ "$line" == __end__ ]] && break
		[[ "$line" == *'|'* ]] || { echo "[well] $db: count failed: $line" >&2; exit 1; }
		printf '%s\t%s\t%s\n' "$db" "${line%%|*}" "${line#*|}" >>"$PART/rowcounts.tsv"
	done
	[[ "${line:-}" == __end__ ]] || { echo "[well] $db: counts did not finish" >&2; exit 1; }
	echo "COMMIT;" >&"${PSQL[1]}"
	fd=${PSQL[1]}
	exec {fd}>&-
	wait "$PSQL_PID" || { echo "[well] $db: snapshot session failed" >&2; exit 1; }
	exec_su pg_restore -l <"$PART/$db.dump" >/dev/null || { echo "[well] $db: dump does not list" >&2; exit 1; }
	echo "[well]   $db: $(du -h "$PART/$db.dump" | cut -f1), $(awk -F'\t' -v d="$db" '$1==d' "$PART/rowcounts.tsv" | wc -l) tables"
done

(cd "$PART" && sha256sum cluster.env globals.sql ./*.dump rowcounts.tsv | sed 's# \./# #' >SHA256SUMS)
chmod 0600 "$PART"/*
mv -- "$PART" "$FINAL"
chmod 0700 "$FINAL"
trap - EXIT
printf '%s\n' "${FINAL#"$ROOT"/}" >"$ROOT/.LATEST.tmp"
chmod 0644 "$ROOT/.LATEST.tmp"
mv -f "$ROOT/.LATEST.tmp" "$ROOT/LATEST"

# Retention: newest $KEEP complete sets survive. Only well-<time>Z
# directories directly under a date directory are candidates.
FOUND="$(find "$ROOT" -mindepth 2 -maxdepth 2 -type d -name 'well-[0-9][0-9][0-9][0-9][0-9][0-9]Z' \
	-path "$ROOT/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]/*" | sort -r)" ||
	{ echo "[well] $FINAL is kept, but retention cannot list $ROOT" >&2; exit 1; }
mapfile -t SETS <<<"$FOUND"
for old in "${SETS[@]:KEEP}"; do
	rm -rf -- "$old"
	rmdir --ignore-fail-on-non-empty -- "$(dirname "$old")"
	echo "[well] retention removed $old"
done
# ERDA 1.4: on success only, so a failed backup shows as a stale timestamp.
if [[ -n "${WELL_METRICS_DIR:-}" ]]; then
	file=well_backup.prom metric=unheaded_well_backup what="The Well"
	if [[ -n "$SET" ]]; then
		file="${SET}_backup.prom" metric="unheaded_${SET}_backup" what="the $SET set of The Well"
	fi
	# Other accounts write in that directory: a name nobody could take before.
	# What a killed run of this account left there goes after an hour.
	find "$WELL_METRICS_DIR/" -maxdepth 1 -type f -user "$(id -u)" -name ".$file.*" -mmin +60 -delete 2>/dev/null || true
	m="$(mktemp "$WELL_METRICS_DIR/.$file.XXXXXXXX")"
	trap 'rm -f -- "$m"' EXIT
	{
		echo "# HELP ${metric}_last_success_timestamp_seconds Last complete backup set of $what."
		echo "# TYPE ${metric}_last_success_timestamp_seconds gauge"
		echo "${metric}_last_success_timestamp_seconds $(date +%s)"
		echo "${metric}_duration_seconds $SECONDS"
		echo "${metric}_size_bytes $(du -sb "$FINAL" | cut -f1)"
		echo "${metric}_databases ${#DBS[@]}"
		echo "${metric}_rows $(awk -F'\t' 'NR > 1 {n += $3} END {print n + 0}' "$FINAL/rowcounts.tsv")"
	} >"$m"
	chmod 0644 "$m"
	mv -fT "$m" "$WELL_METRICS_DIR/$file"
	trap - EXIT
fi
echo "[well] backup complete: $FINAL ($(du -sh "$FINAL" | cut -f1)); sets retained: $((${#SETS[@]} < KEEP ? ${#SETS[@]} : KEEP))"
