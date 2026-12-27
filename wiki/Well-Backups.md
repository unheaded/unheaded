# Well Backups

How [[The Well|The-Well]] is backed up, where every copy lives, and how to restore. Decision record: ADR-016 amendment 2026-10-15 (Accepted): nightly dumps, **RPO 24 h**, two weeks kept, no point-in-time recovery yet.

**The Well is down.** The backup and retention units wait for the container `unheaded-postgres` to have started, up to 20 hours (`unheaded-wait-container@.service`, [[Systemd Units|Systemd-Units]]), so `systemctl start unheaded-well-backup` by hand hangs then where it used to fail at once. Start the Well first, or use `--no-block`.

## Where the copies live

| Copy | Host | Path | Disk | Kept |
|---|---|---|---|---|
| Live data | west | `/var/lib/docker/volumes/unheaded-dev_postgres-data` | sdb (`/var`) | n/a |
| Backup sets | west | `/srv/backups/unheaded-well/<YYYY-MM-DD>/well-<HHMMSS>Z/` | NVMe (`/`) | newest 14 |
| Offsite copies | east | `/var/backups/unheaded-well-west/sets/` | sda | newest 14, and every set held 30 days or less |
| Legacy DB archive | west | `~/backups/well/2026-10-15/unheaded-legacy-final.dump` | NVMe | kept |

The volume `unheaded-well-data` (a Postgres cluster of March 2026 that nothing mounted, 77M) was deleted on west on 2026-11-21 (ADR-147 decision 24). The Well's only data volume is `unheaded-dev_postgres-data`.

The sets are kept on a different physical disk from the data, so one dead disk cannot take both. The backup unit sets `WELL_BACKUP_OTHER_DISK=1`, and the backup refuses to run if the two ever share a disk.

`LATEST` (world-readable) in each root names the newest set; the sets themselves are root-only (0700/0600).

## What a set holds

`globals.sql` (roles, **no password hashes**), one `pg_dump -Fc` per database, `cluster.env` (superuser name, server version), `rowcounts.tsv` (exact counts in each dump's snapshot), `SHA256SUMS`. A set appears only when every step passed. One backup runs at a time per root (a lock on the directory); what a killed run left (`.partial-well-*`, a whole dump) is removed by the next one.

**Training captures are in it.** Once migration 033 is applied, `unheaded_app.zhen_captures` holds the prompts and answers of both brains (Kingdom data, T0/T1, redacted and re-scanned at ingest; only `app_zhen` and the owner can read them) and `zhen_capture_labels` their outcomes. Both are in the nightly `unheaded_app` dump and so in the east offsite copy. A capture removed by `zhen_captures_purge()` (retention: 180 days unless an export references it; quarantined captures at once) is still in the sets taken before the purge until they rotate out: two weeks later on west, 30 days on east (`WELL_OFFSITE_KEEP_DAYS`). To get one out of the backups sooner, the set has to be deleted. See [[Zhen Training Data|Zhen-Training-Data]].

## Schedule

West is not up 24/7. Every timer is `Persistent=`, so a run missed while west was off starts within ~20 min of the next boot.

| Unit (west unless noted) | When | Does |
|---|---|---|
| `unheaded-well-backup.timer` | nightly 03:30 | `db-backup.sh` as `well_backup` |
| `unheaded-well-offsite.service` | after each good backup | verifies the set, SFTPs it to east |
| `unheaded-well-drill.timer` | Sundays 05:00 | restores the newest set into a throwaway container, compares every row count |
| `unheaded-well-offsite-check.timer` (east) | daily 06:00 | verifies every set's SHA256SUMS (a set without one is bad), newest < 36 h, enough room on the disk; prunes a set only beyond the newest 14 that verify and held for more than 30 days |

East's account `well-backup-copy` is nologin, key-only and chrooted, and it can add files but never delete or rename them. East's check fails while west has been off for more than 36 h, because the offsite copy really is stale.

**Pruning on east.** `offsite-check.sh` removes a set only when both hold: `WELL_OFFSITE_KEEP` (14) newer sets verified, and east has held it for more than `WELL_OFFSITE_KEEP_DAYS` (30). By the count alone, 14 newer sets from a compromised west would have pushed the real ones out.

- "Held" starts when east first verified the set and is counted from run to run by east's uptime, in `/var/lib/unheaded-well-offsite-check/held`, outside the sender's chroot. Names and mtimes are west's to write, and east's clock follows west's NTP server, so none of them is used. Time east was off does not count. If the record is lost, every set starts again at 0; if it is damaged, the check fails and prunes nothing.
- The record has the hash of each set's `SHA256SUMS` as first verified. A set overwritten later is `BAD`, also when its new sums fit.
- With less than `WELL_OFFSITE_MIN_FREE_MB` (1024) free, the check prints `DISK FULL` and fails. It never removes a set to make room. A set is about 45 MB (2026-12-26).
- A copy cut short stays `BAD`, and the unit red, until it too is beyond both limits. Remove it by hand on east once a later set is good.

**What a compromised west can still do.** Overwrite or empty the files of sets already on east (the SFTP server refuses remove and rename, not a write to an existing file): the next check says `BAD`, but that copy is gone. Fill east's disk, so that no later set fits. Send bad data in sets that verify: if nobody notices for 30 days, the last real set is pruned. Slow the check's days a little through NTP (chrony slews by at most about 8%). The first of these needs a change on east that is not made: files the sending account cannot write again once the check has passed them.

**Zhen's set (ADR-149, since 2026-11-22).** `unheaded_zhen` is left out of the platform's set (`WELL_BACKUP_EXCLUDE`) and has its own: `unheaded-zhen-backup.timer` (part of `unheaded-zhen.target`, so only while Zhen is on) writes `/srv/backups/unheaded-zhen/`, local only, no offsite copy; `zhen_backup.prom` carries five `unheaded_zhen_backup_*` series and `ZhenBackupStale` reads them. The first set was drilled 2026-11-22 (1 database, 256 rows).

## Alerts

Each job writes a `.prom` file to `/var/lib/unheaded/textfile` on success only; Huginn forwards it. `monitoring/prometheus/rules/well.yml`: backup late (> 26 h), missing (> 50 h), offsite late (> 26 h), drill late (> 8 days), metrics absent. Each waits 45 min so the boot catch-up does not fire them.

The monitoring Prometheus on west evaluates these rules (FND-001: stack running since 2026-10-20). They are all `urgency: none`, so none mails anyone; what notifies is the `well-backups` SLO, as a ticket in the daily digest (the mailer is in `send` since 2026-11-22, [[Alerting]]). By hand: `journalctl -u unheaded-well-backup` and `curl -s localhost:9110/metrics | grep unheaded_well_`.

## Commands

```bash
sudo systemctl start unheaded-well-backup.service          # a set now (also copies to east)
sudo systemctl start unheaded-well-drill.service           # prove the newest set restores
journalctl -u unheaded-well-backup -u unheaded-well-offsite -u unheaded-well-drill
sudo cat /srv/backups/unheaded-well/LATEST
ssh govan@east sudo systemctl start unheaded-well-offsite-check.service
```

The scripts behind the units (installed as root-owned copies under `/usr/local/lib/unheaded/well/`, never run from the checkout): `scripts/db-backup.sh` (the set), `scripts/well/offsite-copy.sh` (west: verify the newest set against its `SHA256SUMS`, then SFTP it to east as `well-backup-copy`, which can write but not delete), `scripts/well/offsite-check.sh` (east: verify every set, fail if the newest is older than `WELL_OFFSITE_MAX_AGE_H`, prune beyond `WELL_OFFSITE_KEEP` and `WELL_OFFSITE_KEEP_DAYS`), `scripts/well/restore-drill.sh [SET_DIR]` (restore a set into a throwaway container and prove it).

## Restore

1. Prove the set first: `sudo /usr/local/lib/unheaded/well/restore-drill.sh /srv/backups/unheaded-well/<set>`. `WELL_DRILL_READY_SECS` (default 300) is how long its throwaway server may take to answer.
2. Restore into a server bootstrapped with the superuser named in the set's `cluster.env` (globals grant `GRANTED BY` it): globals, then `pg_restore` each dump.
3. Set role passwords again from `.env`: `scripts/well/set-role-passwords.sh` (sets carry none).
4. If west's disk is gone, copy the set back from east's `/var/backups/unheaded-well-west/sets/` first.

Runbooks: `runbooks/deploy/emergency-rollback.yaml`, `runbooks/data/postgresql-migration.yaml`.

---

> **Source:** [THE_WELL_OPERATIONS.md](../docs/architecture/THE_WELL_OPERATIONS.md) · [ADR-016](../docs/adr/ADR-016-postgres-the-well.md) · [db-backup.sh](../scripts/db-backup.sh) · [deploy/systemd/](../deploy/systemd/)

## ClickHouse and VictoriaMetrics

ADR-147 decision 6 (S-SEE-AND-SURVIVE Phases 9 and 13): the two stores that had no copy get the Well's pattern. Code and units are in the repository; **installed on west 2026-11-18** (Phase 13), the three timers enabled.

Measured on west at install (2026-11-18 20:13Z, data on `sdb`, sets on the NVMe):

| Store | Size of the store | Set | Backup | Restore drill |
|---|---|---|---|---|
| ClickHouse | `unheaded_logs` 431 MiB, 6.19 million rows | 452,494,148 bytes, 6,176,230 rows in the counted window | 10 s | passed, 6,176,230 rows, 12 s |
| VictoriaMetrics | 15,208 series at the cutoff | 275,060,550 bytes | 15 s | passed, 15,208 series, 5 s |

On a host whose `install` is uutils coreutils (west: 0.2.2), `install -d -o 16707 -g 16707` refuses the numeric owner because uid 16707 has no passwd entry there: make the directory with `install -d -m 0700` and then `chown 16707:16707` it.

| Store | What | Set root (NVMe) | Set | Kept |
|---|---|---|---|---|
| ClickHouse | database `unheaded_logs` (audit logs, 455 days) | `/srv/backups/unheaded-clickhouse.sets` (0700, root) | `ch-<UTC>/` written by ClickHouse's own `BACKUP DATABASE ... TO File()` into its directory `/srv/backups/unheaded-clickhouse` (0700, uid 16707, mounted in its container) and copied from there | newest 14 |
| VictoriaMetrics | the whole storage (SLO window, host series) | `/srv/backups/unheaded-victoria` (0700, root) | `vm-<UTC>/`, a snapshot, copied | newest 14 |

Offsite: SS5 A (with plan 6, east as second home: its chroot account gets two more directories); until then the sets are local only.

**What a set holds.** Beside each set: `<name>.SHA256SUMS` (every file of the set), `<name>.meta.env` (ClickHouse: `NAME`, `DB`, `TABLE`, `FROM`, `CUTOFF`, `ROWS`, `IMAGE`, `BYTES`; VictoriaMetrics: `NAME`, `CUTOFF`, `SERIES`, `SNAPSHOT`, `IMAGE`, `BYTES`) and `LATEST` (the newest set's name). ClickHouse's `ROWS` is `count()` `FINAL` of the logs between `CUTOFF` - 89 days and `CUTOFF` (5 minutes before the backup): inside every TTL, so merges and TTL passes in a restored copy cannot change it. VictoriaMetrics' `SERIES` is `count({__name__!=""})` at `CUTOFF` (two minutes before the snapshot).

**Schedule.** `unheaded-clickhouse-backup.timer` 04:15, `unheaded-victoria-backup.timer` 04:45 (after the Well's 03:30), `unheaded-store-drill.timer` Sundays 05:40 (after the Well's drill at 05:00). All `Persistent=`.

**The scripts.** `scripts/backup/clickhouse-backup.sh` and `scripts/backup/victoria-backup.sh` make one set each; `scripts/backup/clickhouse-drill.sh [set]` and `scripts/backup/victoria-drill.sh [set]` prove one (default: the set `LATEST` names); `scripts/backup/lib-disks.sh` holds what they share (the other-disk refusal, the strict `meta.env` parser, the textfile writer).

**Root and a container's directory.** The scripts run as root, and a store's container can put any name in its own directories: a link to a host file, a pipe, a file swapped between two looks. So (since 2026-12-26):

- Sets, checksums, `meta.env`, `LATEST` and temporary files are in directories that are root's alone and in no container's reach; each script refuses to run when a running container can write there.
- What a container made is read only by `scripts/backup/store-set.py`: every step by descriptor, no link followed, regular files and directories only, at most `STORE_SET_MAX_BYTES` (default 20 GiB) and `STORE_SET_MAX_FILES` (default 200000). The links VictoriaMetrics puts in a snapshot are checked to be exactly its own, and the directory each stands for is opened by name.
- One run at a time writes in a set directory (a lock on it), and it first removes the partial set a killed run left. A run whose retention cannot list the sets fails.
- No text of a container's reaches the log: counts, sizes and reasons only. A failed drill shows the container's state, not its log.
- A drill starts only an image of `CH_IMAGE_REPO` (default `clickhouse/clickhouse-server`) or `VM_IMAGE_REPO` (default `victoriametrics/victoria-metrics`).
- `scripts/check-root-in-container-dirs.sh` (CI) fails a root unit's script that is given a path in such a directory in any other way.

**The layout before 2026-12-26** had ClickHouse's sets, their side files and `LATEST` in `/srv/backups/unheaded-clickhouse`. Each run of `clickhouse-backup.sh` copies the sets there that are not in the new directory yet: a set is taken when its side files are root's own and all its files match its checksums. The old copies stay until they are older than the oldest set kept, so for that time they take their space twice and the old scripts can be put back. A set that is not taken over is named in the log with the reason. `LATEST` there is no longer read or written.

**The drill.** `scripts/backup/store-drill.sh` runs both drills every time and fails if either does. Each checks the set against its checksums ("set damaged"), reads the meta through a strict parser, restores into a throwaway container of the image that made it (ClickHouse: no network, read-only, 2 GiB, the one set mounted read-only, scratch `/srv/backups/.drill-clickhouse`; VictoriaMetrics: 1 GiB on `127.0.0.1:26428`, scratch `/srv/backups/.drill-victoria`, no scrape config) and compares the count. A trap removes the container and the scratch.

**Commands.**

```bash
sudo systemctl start unheaded-clickhouse-backup.service    # a set now
sudo systemctl start unheaded-victoria-backup.service
sudo systemctl start unheaded-store-drill.service          # both drills
journalctl -u unheaded-clickhouse-backup -u unheaded-victoria-backup -u unheaded-store-drill -n 40
sudo cat /srv/backups/unheaded-clickhouse.sets/LATEST /srv/backups/unheaded-victoria/LATEST
```

The VictoriaMetrics admin key (volume `unheaded-dev_victoria-auth`) reaches `curl` on stdin, never argv; never print it. A killed run can leave a snapshot behind: S-SEE-AND-SURVIVE Appendix A 5 lists and deletes it.

**Alerts and SLO.** `rules/backups.yml`: StoreBackupLate (over 26 h, for 45m), StoreBackupMissing (over 50 h), StoreDrillLate (over 8 days); the `store-backups` SLO (99%, tickets) is what notifies. Each job writes `store_backup_<store>.prom` or `store_drill_<store>.prom` in `/var/lib/unheaded/textfile` on success only. Runbook: `runbooks/data/store-backup-late.yaml`. Tested end to end by `scripts/backup/test-store-backups.sh` (CI, `security.yml`).

**Other-disk rule.** Each backup refuses ("refusing ... share disk") when its set root is on the same physical disk as the store's data (`CH_BACKUP_OTHER_DISK=1`, `VM_BACKUP_OTHER_DISK=1` in the units). Today the data is on west's `/var` (sdb) and the sets on the NVMe. **After S-WEST-GROUND moves the database volumes to the NVMe, the sets must leave it:** change `CH_BACKUP_DIR` and `VM_BACKUP_DIR` (one `Environment=` line each in the units) and `CLICKHOUSE_BACKUP_DIR` (compose's `.env`, the bind source of ClickHouse's `/backups`), recreate ClickHouse, run both backups and the drill again. The units refuse to run until then.

## Not The Well: the repository (FND-005)

Commits not yet pushed to GitHub exist only on west's disk. `scripts/backup/git-mirror.sh push` copies every ref to a bare repository on east every 30 minutes (user timer `deploy/systemd/user/unheaded-git-mirror.timer`). It never prunes, and the bare repository keeps reflogs forever and refuses deletions, so a branch deleted or rewritten on west (re-signing) stays recoverable on east. `git-mirror.sh check` fails while any ref is behind, and a push fails once the mirror passes `GIT_MIRROR_MAX_MB` (default 2048 MiB), so growth shows up as a failed unit. **Installed 2026-10-22**: bare repository `govan@east:~/backups/unheaded.git` (156 MiB at install), destination in `~/.config/unheaded/git-mirror.env`; install steps in the service file's header.
