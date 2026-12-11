<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-WEST-GROUND: re-verification of 2026-12-11

Plan: `docs/battle-plans/S-WEST-GROUND-battle-plan.md` (written 2026-11-15). Re-verified by S-LOOSE-ENDS Phase 5 (Steps 95-102) on 2026-12-11 between 15:26Z and 16:00Z, against develop `cc3762f3`. Read only: no host change; sudo only for reads (`vgs`, `lvs`, `nft list`, `docker inspect`, `cat LATEST`). Raw output: `~/.local/state/unheaded/loose-ends/wg-preflight.txt` on west.

## For the sitting

**Rulings already on record.** Stevie ruled WG1 to WG5 and the reboot on 2026-11-17, all A ("Yes but document and ensure this isn't hard coded, and is configurable": commit `54c7c3dc`). The decision pack of 2026-11-18 rules WG6 (row 9), WG7 (row 10) and Phase 9's east changes (row 5), and it skips the reboot for now (row 4). See `ADR147-LIVE-RUN-ORDER.md`, "Steps that no longer wait for Stevie". Steps 17 to 21 ask nothing.

**Order and length** (the run order's block I):

| Sitting | Phases | Length | What stops, and for how long | Stevie has at hand |
|---|---|---|---|---|
| A | 0, 1 (befores), 4 (swap, huge pages), 5 (the five stores to the NVMe) | 2.5 h | The whole stack for 10 to 15 minutes in Phase 5. Prometheus stops with it; Alertmanager and the mailer stay up | Nothing but his yes to start |
| B | 6 (input filter), 7 (Steps 234-244 only: the host units' slices) | 3 h | Nothing stops. The filter is applied first as a rehearsal that reverts by itself | West's console (the firewall rehearsal); a laptop on the LAN and a phone on cellular (Steps 189, 200, 210, 239); the `AUTH_ANONYMOUS_FROM` ruling (below) |
| C | 8 (host settings, drift gate live), 9 (`iperf3`, link and WireGuard measured) | 2 h | Nothing stops. `iperf3` is installed from the distribution on both hosts | His yes for `iperf3` on east, if a sudo prompt appears there |
| D | 10 (read-ahead on `sdb`), 11 (reboot proof), 12 (close) | 2 h of work over at least 14 h | Nothing stops, but the measurement wants west quiet for 6 h on each side (Step 280's freeze, not yet ruled) | His yes for the 13 h freeze; the reboot question (below) |

**His three questions:**
1. **`AUTH_ANONYMOUS_FROM` on west** (S-HOMECOMING Step 115 kept the tighter default; plan Step 225). Who may read the dashboard's `/metrics` and the kanban task list without a credential: only what the compose default allows, or also west's two networks? The plan's line names the networks, and Claude appends it to `/etc/unheaded/compose.env` without printing the file.
2. **The reboot (row 4).** The boot proof of Phase 11 is skipped "for now". West has rebooted five times since (12-04, 12-07, 12-08, 12-10 and 12-11), but always on the old layout, so none of them proves the new mounts, filter, swap or sysctls. Should the next planned reboot after sitting A be the proof? Each of those boots also brought the RTC back 6 h behind (four of the last five), so units that start before chrony log times 6 h in the past. The BIOS clock is his.
3. **Step 280's freeze**: 13 h with nothing heavy on west, for the read-ahead measurement.

**What an agent may run before he sits down:** Steps 2-5 (clock and the week, read only), Step 8 (alerts loaded), Step 9 (the Well's LATEST), Step 11, Step 15 (counts only), Step 16, Step 22, and Phase 1's readings R1, R2, R4 to R7 (read only, about 30 minutes, on a quiet west: no build or backup running). Step 29's R3 and Steps 35, 37 and 39 are reads under sudo, and may run the same way. Every other step waits for him.

## Assumptions against today

| # | Assumption (plan) | Command | 2026-12-11 | |
|---|---|---|---|---|
| 1 | The OS and kernel of 2026-11-15, before the release upgrade | `lsb_release -ds; uname -r; systemctl --version` | Ubuntu 26.04.1 LTS, kernel 7.0.0-44, systemd 259 | changed |
| 2 | Slice units verify clean (Step 53: `systemd-analyze verify` silent) | `systemd-analyze verify deploy/systemd/*.slice` | systemd 259 warns on every slice: "Support for option CPUAccounting= has been removed and it is ignored". CPU accounting is always on under cgroup v2 | changed: Step 53 amended |
| 3 | G1: 538 GiB free in `ubuntu-vg`, one LV | `sudo vgs; sudo lvs` | 538.46 GiB free of 928.46; one LV `ubuntu-lv` 390 GiB; no `unheaded-data` | holds |
| 4 | G2: five store volumes under `/var/lib/docker` on `sdb` | `docker volume inspect`, `findmnt -T /var/lib/docker` | same five paths; `/var` is `/dev/sdb` | holds |
| 5 | G5: the Well's sets on the NVMe | `findmnt -T /srv/backups`; `LATEST` | `/srv/backups` is on the root LV (NVMe); LATEST `2026-12-11/well-140245Z` | holds |
| 6 | G6 / Step 11: Vector's ClickHouse sink has no `batch:` | Step 11's `awk` | `BATCH_IN_REPO`: plan 2's fix is in. WG1 is not asked | changed: Step 11 amended |
| 7 | G7: swap `/swap.img` 4 GiB plus `/var/swapfile4` 30 GiB; swapfile2 and 3 unused | `/proc/swaps`, `ls`, `/etc/fstab` | the same four files, the same two active (`/swap.img` 0.8 GiB used, swapfile4 3 MiB) | holds |
| 8 | G8: `vm.nr_hugepages = 1024` in `/etc/sysctl.d/99-unheaded.conf` | `/proc/meminfo`, `grep` | 1024 total, 750 free; same line 57 | holds |
| 9 | G8 / Steps 49-50: `scripts/bootstrap-llm-lab.sh` writes the sysctl file | `ls scripts/` | Deleted 2026-11-21 (`6c2473cf`). Steps 46-51 were done before that (`17c58623`); `scripts/install-prerequisites.sh` now installs the source named after the host (`SYSCTL_SOURCE`) | changed: Steps 49-50 amended |
| 10 | G9 / Steps 7-8: no swap, pressure, OOM or container alert loaded | Step 8's query | 146 alerting rules; `HostSwapping`, `HostSwapNearFull`, `HostMemoryPressure`, `HostOOMKill`, `MemoryKill*`, `ContainerStopped` and others loaded. Plan 1's store backups run nightly (four units succeeded today) | changed: Step 8 amended |
| 11 | G10: no input filter on west; `unheaded-nft` uid 969 exists | `systemctl is-enabled unheaded-nft`; `nft list tables`; `id` | `not-found`; no `/usr/local/lib/unheaded/nft/`; tables: Docker's, `inet unheaded_chaos_guard`, `inet lxd`; uid 969 present | holds |
| 12 | Pack row 13: `west.nft` loses 16666 before the install | `grep 16666 deploy/nftables/west.nft` | `LAN_TCP` and `LAN_FWD_PORTS` still list 16666 | holds (still to do before Step 192) |
| 13 | G11: 9100, 9110, 9323, 19120, 19012, 8443 on the wildcard address; global IPv6 on `wlp17s0` | `ss -tlnH` | Wildcard now: 179 (BGP), 7375 (sshd), 21080 and 21443 (haproxy), 19012. 9100, 9110, 9323, 19120 and 8443 are no longer on the wildcard address. `wlp17s0` holds 2 global IPv6 addresses | changed: Step 34's expectation amended |
| 14 | G15: thread limit 115,473; no pid limit; 23 + 4 services | `/proc/sys/kernel/threads-max`; `docker inspect` | 116,403. Steps 215-233 done under S-HOMECOMING (2026-12-10): 17 containers, 512 each and ClickHouse 2,048, sum 10,240 = 8.8 %, all under `unheaded.slice/unheaded-env.slice` | changed: Phase 7 amended |
| 15 | G16: only `system.slice` and `user.slice`; `user-1000.slice` caps `TasksMax=4096`, `MemoryMax=12G` | `systemctl list-units --type=slice`; the drop-in | `unheaded.slice` and `unheaded-env.slice` active; `unheaded-host.slice` and `tenant.slice` installed and inactive (nothing in them yet). The user slice now reads `TasksMax=2048`, `MemoryMax=12G` | changed (user slice: plan 8's, not touched) |
| 16 | Services: 23 in the main file, 4 in monitoring | `docker ps` | 17 running: 14 from the main file, 3 from monitoring. Removed since: architect, captain, micromanager, monad, sophia (ADR-147). Added: Tyrin, osv-poller and wiki-server, all host units, not containers | changed |
| 17 | G18: `read_ahead_kb` 8,192 on the rotational disks, `mq-deadline` | `/sys/block/*/queue` | `sda`, `sdb` 8,192 `mq-deadline`; `sdc`, `nvme0n1` 128 | holds |
| 18 | G19: `iperf3` absent on both hosts | `command -v iperf3` | absent on both; east's temperature not read today (Phase 9 reads it at the time) | holds |
| 19 | G20: the override sets `restart: "no"` on 18 services; 18 `no`, 5 `unless-stopped` | `grep -c`; `docker inspect` | the override has 13 entries (five role services gone); containers: 14 `no`, 8 `unless-stopped` (the init containers counted) | changed: Step 16's expectation amended |
| 20 | Tools (Step 22) | `command -v` | all present | holds |
| 21 | PostgreSQL client on the host | `psql --version` | not installed. The plan reaches the Well only through `docker exec` | holds |
| 22 | Phase 11's reboot proves the layout | run order row 4 | skipped for now; `~/tmp/west-hold.conf` blocks `sudo reboot` while Claude or tmux runs. The RTC came up 6 h behind on four of the last five boots | holds (still open) |
| 23 | Compose v2 renders `pids_limit` beside `deploy.resources.limits` | `docker compose version` | Compose v5.4.0; fixed on develop `a8fef0c2` (every limits block carries `pids`) | changed (done) |

## Scripts the plan calls

Step 99's check, 2026-12-11: every `scripts/*.sh` and `*.py` the plan names exists and parses, except `scripts/bootstrap-llm-lab.sh` (row 9).
