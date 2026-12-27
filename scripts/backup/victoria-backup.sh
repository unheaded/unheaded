#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# victoria-backup.sh: one backup set of VictoriaMetrics (ADR-147 decision 6,
# S-SEE-AND-SURVIVE Phase 9). VictoriaMetrics holds the SLO window and every
# host series and had no copy (Erda F15).
#
# VictoriaMetrics makes an instant snapshot (hard links) through its
# /snapshot/create API; store-set.py copies it into <root>/vm-<UTC>/ and it
# is then deleted. The storage is the container's: no link in it is
# followed. The ones VictoriaMetrics itself puts in a snapshot are checked
# to say what it writes there, and the directory each stands for is opened
# by its own name; any other refuses the set. The set root is root's alone,
# in no container's reach. Beside each set:
#   <name>.SHA256SUMS   over every file of the set
#   <name>.meta.env     NAME, CUTOFF, SERIES, SNAPSHOT, IMAGE, BYTES
#   LATEST              the newest set's name
# SERIES is count({__name__!=""}) at CUTOFF (two minutes before the
# snapshot); victoria-drill.sh serves the set from a throwaway container and
# must answer the same. The newest VM_BACKUP_KEEP sets are kept.
#
# Root: the data directory and the admin key are in the container's volumes.
# The key (volume victoria-auth, docker-compose.yml) goes to curl on stdin
# (--config -), never into argv, and is never printed.
#
# Environment:
#   VM_CONTAINER          default unheaded-victoria
#   VM_URL                default http://127.0.0.1:8428
#   VM_BACKUP_DIR         set root (default /srv/backups/unheaded-victoria)
#   VM_BACKUP_KEEP        sets kept (default 14)
#   VM_BACKUP_OTHER_DISK  1: refuse when the sets share a disk with the data (the unit sets it)
#   STORE_SET_MAX_BYTES   a set larger than this is refused (default 20 GiB)
#   STORE_SET_MAX_FILES   and one of more files than this (default 200000)
#   STORE_METRICS_DIR     write store_backup_victoria.prom there on success
set -euo pipefail
umask 077

C="${VM_CONTAINER:-unheaded-victoria}"
URL="${VM_URL:-http://127.0.0.1:8428}"
ROOT="${VM_BACKUP_DIR:-/srv/backups/unheaded-victoria}"
KEEP="${VM_BACKUP_KEEP:-14}"
TAG=victoria-backup
# shellcheck source=scripts/backup/lib-disks.sh
. "$(dirname "$0")/lib-disks.sh"

[[ "$KEEP" =~ ^[1-9][0-9]*$ ]] || { echo "[$TAG] VM_BACKUP_KEEP must be a positive integer" >&2; exit 2; }
[[ "$C" =~ ^[A-Za-z0-9_.-]+$ ]] || { echo "[$TAG] bad container name" >&2; exit 2; }
[[ "$URL" =~ ^http://(127\.0\.0\.1|localhost|\[::1\]):[0-9]+$ ]] || { echo "[$TAG] VM_URL must be loopback http (the key goes over it)" >&2; exit 2; }
command -v python3 >/dev/null || { echo "[$TAG] python3 is required" >&2; exit 2; }
command -v jq >/dev/null || { echo "[$TAG] jq is required" >&2; exit 2; }
[[ -d "$ROOT" ]] || { echo "[$TAG] $ROOT does not exist (install -d -m 0700 it)" >&2; exit 1; }
ROOT="$(cd "$ROOT" && pwd -P)"
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
START=$SECONDS

mount_src() { "${DOCKER[@]}" inspect "$C" --format "{{range .Mounts}}{{if eq .Destination \"$1\"}}{{.Source}}{{end}}{{end}}"; }
DATA="$(mount_src /victoria-data)" || { echo "[$TAG] cannot inspect $C" >&2; exit 1; }
AUTH="$(mount_src /victoria-auth)"
[[ -n "$DATA" && -d "$DATA" ]] || { echo "[$TAG] cannot find $C's data directory on the host" >&2; exit 1; }
KEY="$(store_set key "${AUTH:-/nonexistent}" admin.key)" || { echo "[$TAG] cannot read the admin key in $C's /victoria-auth volume" >&2; exit 1; }
refuse_mounted "$ROOT" "$TAG"
if [[ "${VM_BACKUP_OTHER_DISK:-0}" == 1 ]]; then
	refuse_shared_disk "$DATA" "$ROOT" "$TAG"
fi

# vmcurl <curl args>: the admin key as authKey, from stdin, never in argv.
vmcurl() { printf 'data-urlencode = "authKey=%s"\n' "$KEY" | curl -fsS -m 300 --config - "$@"; }

CUTOFF=$(($(date +%s) - 120))
SERIES="$(curl -fsS -m 60 -G "$URL/api/v1/query" --data-urlencode 'query=count({__name__!=""})' --data-urlencode "time=$CUTOFF" | head -c 1048576 |
	jq -r '.data.result[0].value[1] // empty')" || { echo "[$TAG] cannot count series" >&2; exit 1; }
[[ "$SERIES" =~ ^[0-9]{1,19}$ ]] || { echo "[$TAG] the series count is not a number" >&2; exit 1; }

SNAP="$(vmcurl -G "$URL/snapshot/create" | head -c 4096 | jq -r 'select(.status == "ok") | .snapshot // empty')" || true
[[ "$SNAP" =~ ^[A-Za-z0-9_-]{1,64}$ ]] || { echo "[$TAG] snapshot/create did not answer ok" >&2; exit 1; }
NAME="vm-$(date -u +%Y%m%dT%H%M%SZ)"
cleanup() {
	vmcurl -G "$URL/snapshot/delete" --data-urlencode "snapshot=$SNAP" >/dev/null 2>&1 ||
		echo "[$TAG] the snapshot was not deleted: Appendix A 5 of the plan lists and deletes it by hand" >&2
	return 0
}
trap cleanup EXIT

got="$(store_set copy --snapshot "$SNAP" "$DATA" "snapshots/$SNAP" "$ROOT" "$NAME")" || { echo "[$TAG] the snapshot was not copied (reason above)" >&2; exit 1; }
read -r FILES BYTES <<<"$got"
IMAGE="$("${DOCKER[@]}" inspect -f '{{.Config.Image}}' "$C")"
printf 'NAME=%s\nCUTOFF=%s\nSERIES=%s\nSNAPSHOT=%s\nIMAGE=%s\nBYTES=%s\n' \
	"$NAME" "$CUTOFF" "$SERIES" "$SNAP" "$IMAGE" "$BYTES" | store_set put "$ROOT" "$NAME.meta.env" 0600
# On the disk before LATEST names it and the snapshot goes.
sync -f "$ROOT"
printf '%s\n' "$NAME" | store_set put "$ROOT" LATEST 0600

NAMES="$(store_set names "$ROOT" vm)" || { echo "[$TAG] the set $NAME is kept, but retention cannot list $ROOT" >&2; exit 1; }
mapfile -t SETS <<<"$NAMES"
for old in "${SETS[@]:KEEP}"; do
	store_set drop "$ROOT" "$old"
	echo "[$TAG] retention removed $old"
done

if [[ -n "${STORE_METRICS_DIR:-}" ]]; then
	write_prom "$STORE_METRICS_DIR" store_backup_victoria.prom \
		"# HELP unheaded_store_backup_last_success_timestamp_seconds Last complete backup set of the store (scripts/backup)." \
		"# TYPE unheaded_store_backup_last_success_timestamp_seconds gauge" \
		"unheaded_store_backup_last_success_timestamp_seconds{store=\"victoria\"} $(date +%s)" \
		"unheaded_store_backup_bytes{store=\"victoria\"} $BYTES" \
		"unheaded_store_backup_duration_seconds{store=\"victoria\"} $((SECONDS - START))"
fi
echo "[$TAG] backup complete: $ROOT/$NAME ($FILES files, $BYTES bytes, $SERIES series at $CUTOFF); sets retained: $(( ${#SETS[@]} < KEEP ? ${#SETS[@]} : KEEP ))"
