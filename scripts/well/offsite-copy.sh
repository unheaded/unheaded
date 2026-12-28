#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Copies the newest backup set of The Well to east (ERDA 1.2), over SFTP
# as east's well-backup-copy account: nologin, key only, chrooted to
# /var/backups/unheaded-well-west, and unable to delete or rename anything
# there (deploy/east/sshd-well-offsite.conf). It can add sets, and it can
# overwrite a file in place. east prunes its own (offsite-check.sh), and only
# sets it has held for WELL_OFFSITE_KEEP_DAYS, so newer sets from a
# compromised west do not push the real ones out before that. What such a
# west can still do: wiki/Well-Backups.md.
#
# Run by unheaded-well-offsite.service after every successful backup. The
# set is verified against its SHA256SUMS before it leaves; on success the
# set name and time go to $WELL_BACKUP_DIR/OFFSITE and the timestamp to the
# metrics file (ERDA 1.4).
#
#   WELL_OFFSITE_DEST=well-backup-copy@192.168.13.1 scripts/well/offsite-copy.sh
set -euo pipefail
DIR="${WELL_BACKUP_DIR:-/srv/backups/unheaded-well}"
DEST="${WELL_OFFSITE_DEST:?set WELL_OFFSITE_DEST (user@host)}"
KEYDIR="${WELL_OFFSITE_KEYDIR:-/etc/unheaded/well-offsite}"
METRICS="${WELL_METRICS_DIR:-}"

SET="$(cat "$DIR/LATEST")"
[[ "$SET" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}/well-[0-9]{6}Z$ ]] || { echo "[offsite] LATEST names no set: $SET" >&2; exit 1; }
(cd "$DIR/$SET" && sha256sum --quiet --strict -c SHA256SUMS) || { echo "[offsite] $SET fails its SHA256SUMS; not copied" >&2; exit 1; }
day="${SET%%/*}"

# LATEST on east names the set copied here: a backup that ends meanwhile
# rewrites $DIR/LATEST, and east holds no copy of that one yet.
LATEST="$(mktemp)" m=""
trap 'rm -f -- "$LATEST" ${m:+"$m"}' EXIT
printf '%s\n' "$SET" >"$LATEST"
chmod 0644 "$LATEST"

# '-' before mkdir: an existing day directory is not an error.
sftp -q -b - -i "$KEYDIR/id_ed25519" \
	-o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes \
	-o UserKnownHostsFile="$KEYDIR/known_hosts" "$DEST" <<EOF
-mkdir /sets/$day
put -r $DIR/$SET /sets/$day/
put $LATEST /sets/LATEST
EOF

now="$(date +%s)"
printf 'set=%s\ntime=%s\n' "$SET" "$now" >"$DIR/.OFFSITE.tmp"
chmod 0644 "$DIR/.OFFSITE.tmp"
mv -f "$DIR/.OFFSITE.tmp" "$DIR/OFFSITE"
if [[ -n "$METRICS" ]]; then
	# Other accounts write in that directory: a name nobody could take before.
	# What a killed run of this account left there goes after an hour.
	find "$METRICS/" -maxdepth 1 -type f -user "$(id -u)" -name ".well_offsite.prom.*" -mmin +60 -delete 2>/dev/null || true
	m="$(mktemp "$METRICS/.well_offsite.prom.XXXXXXXX")"
	printf '# HELP unheaded_well_offsite_last_success_timestamp_seconds Last backup set copied to east.\n# TYPE unheaded_well_offsite_last_success_timestamp_seconds gauge\nunheaded_well_offsite_last_success_timestamp_seconds %s\n' "$now" >"$m"
	chmod 0644 "$m"
	mv -fT "$m" "$METRICS/well_offsite.prom"
fi
echo "[offsite] $SET -> $DEST"
