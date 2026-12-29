#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# textfile-owners.sh: names every file in huginn's textfile directory that its
# writer could not replace once the directory is sticky (mode 1775,
# deploy/tmpfiles.d/unheaded-textfile.conf). It only reads.
#
#   scripts/monitoring/textfile-owners.sh [directory]
#
# With the sticky bit an account can replace and delete its own files alone;
# root owns the directory and can replace all. So a file left there by root, by
# hand or by a unit that has since been given an account, stops its writer:
# `sudo rm` it, and the writer's next run makes its own.
#
# Exit 0: every file is its writer's. 1: some are not. 2: usage or unreadable.
set -euo pipefail

dir="${1:-/var/lib/unheaded/textfile}"
(($# <= 1)) && [[ -d "$dir" && -r "$dir" && -x "$dir" ]] || {
    echo "usage: textfile-owners.sh [directory]: '$dir' is not a directory this account can read" >&2
    exit 2
}

# owner FILE: the account that writes it; empty when none is known.
owner() {
    case "$1" in
        planned_stop.prom | host_boot.prom | host_state.prom | crypto_facts.prom | unheaded_host_settings.prom) echo root ;;
        store_backup_*.prom | store_drill_*.prom | well_backup.prom | zhen_backup.prom | well_drill.prom | well_offsite.prom) echo root ;;
        warden.prom) echo unheaded-warden ;;
        module_listeners.prom) echo unheaded-module-guard ;;
        host_inventory.prom) echo unheaded-host-inventory ;;
        module_*.prom) echo unheaded-modules ;;
        schedule_service-health-sweep.prom) echo unheaded-health-sweep ;;
        schedule_ioc-audit.prom) echo unheaded-ioc-audit ;;
        schedule_audit-chain.prom) echo unheaded-audit-chain ;;
        schedule_daily-report.prom | daily_report.prom) echo unheaded-daily-report ;;
        crypto_inventory.prom) echo unheaded-crypto-reconcile ;;
        unheaded_baseline.prom) echo unheaded-baseline ;;
        unheaded_aide.prom) echo unheaded-aide ;;
        osv_poller.prom) echo unheaded-osv-poller ;;
        ci_status.prom | ci_status_extra.prom) echo unheaded-ci-status ;;
        well_retention.prom) echo unheaded-well-retention ;;
        watch.prom) echo unheaded-watch ;;
        audit-stream.prom) echo unheaded-audit-sender ;;
        git_mirror.prom) echo "a person" ;; # a user unit, of whoever has the clone
        user_units_*.prom) f="${1#user_units_}" && echo "uid ${f%.prom}" ;;
    esac
}

bad=0 n=0
say() {
    printf '%s\n' "$*"
    bad=1
}
while IFS=$'\t' read -r -d '' file type uid user; do
    name="$(printf '%q' "$file")"
    if [[ "$file" != *.prom || "$file" == .* ]]; then
        echo "note: $name ($user) is no metrics file; its writer removes its own after an hour"
        continue
    fi
    n=$((n + 1))
    want="$(owner "$file")"
    if [[ "$type" != f ]]; then
        say "$name: not a regular file"
    elif [[ -z "$want" ]]; then
        say "$name: owned by $user, and no writer of it is known"
    elif [[ "$want" == "a person" ]]; then
        ((uid >= 1000 && uid < 16384)) || say "$name: owned by $user, its writer is a person's user unit"
    elif [[ "$want" != "$user" && "$want" != "uid $uid" ]]; then
        say "$name: owned by $user, its writer is $want"
    fi
done < <(find "$dir/" -mindepth 1 -maxdepth 1 -printf '%f\t%y\t%U\t%u\0')
((bad)) || echo "ok: $n files, each its writer's"
exit "$bad"
