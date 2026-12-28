<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-ROLL-CALL BATTLE PLAN: 20 Phases, 168 Steps

**Date**: 2026-12-22
**Status**: forged 2026-12-22. Phases 0 and 1 run the same day on Stevie's word ("Restore only"): the Kingdom is up. Phase 2 run as far as the calendar allows (Steps 35 and 36 wait for 12-23). Q1, Q2 and Q3 answered. Lane U started that night on his word ("/loop on pending battle plans - going to bed, churn unattended applying your recommendations to any potential prompts"): Phases 3, 5 and 6 are done and merged (`d32f9ff0d`), Phase 4 handed to him by its own rule and built on his word the same day (Steps 56 to 60), Phase 7 in part. See "What the night of 2026-12-22 did" at the end.
**Sprint**: S-ROLL-CALL. Every open item in `~/tmp/next.md`, the git history since 2026-12-10 and the session memory, called once by name and put in one order. Stevie, 2026-12-22: "review next.md, git history, your memory - roll into battle plan". That word lifts ADR-112's freeze for this plan only; a new idea found while executing becomes a parked `Proposed` ADR, never scope.
**Prerequisite**: develop `1f5406903` or later, clean but for `?? demos/doom/`; west's hold on.
**Target**:
- The Kingdom is back up after the hard stop of 2026-12-19, and what the stop cost is written down.
- Nothing dated passes unseen: the AES-128 exception (today), the acceptances of 12-29 and 12-30, the gates that go red with the calendar.
- The small unattended residue is built, reviewed, merged: the start-time fix's independent review, S-CNSA-NOW's Step 154, the ADR index recount, two small defects.
- Every sitting that waits on Stevie has one place in one order, with what an agent prepares before he sits down and the steps of the plan it belongs to.
**Estimated duration**: Lane U 8 to 10 hours unattended. Lane S about 14 hours of Stevie's time over six sittings, then S-LOG-WEEK-2's nine days.
**Agent strategy**: one coordinator; one fresh reviewer at a time; never a verification beside a reviewer (west ran out of memory on 2026-12-15).
**Commit cadence**: at every exit gate and every 5 steps; signed, or `--no-gpg-sign` when gpg is locked (re-sign before the push); files by name; never pushed.
**Stuck protocol**: skip after three times a step's estimate or two failed debug attempts; mark `[STUCK]`, commit, go on with the next independent phase.

This plan re-authors nothing. Where a step belongs to an older plan it names that plan's step, and the older plan stays the authority for the command.

## Sources read

| Source | What it gave |
|---|---|
| `~/tmp/next.md`, sections 2026-12-10 to 12-19 | the resume line (nothing half done), "Waiting on Stevie", "Later (12-17)", the open lows |
| `git log develop` since `origin/develop` (24 commits, all signed on 12-19) | what merged after the series closed: old lows X-02 to X-04, the crypto rules' scrape gap, the start-time fix (not independently reviewed) |
| `SPRINT-SERIES-2026-12-10.md` | plans 1 to 5 closed in code; what each still waits for |
| `~/.local/state/unheaded/cnsa-now/sitting.md` | the seven items of the S-CNSA-NOW sitting |
| `progress/S-WEST-GROUND-reverify-2026-12.md`, `progress/S-LOG-WEEK-2-reverify-2026-12.md` | sittings A to D, the week's conditions, what an agent may read first |
| `docs/adr/ADR-INDEX.md`, ADR-165 | what is parked; H2 to H5 open; the counts table stale at 149 |
| West and east, read only, 2026-12-22 04:35Z | the table below |

## State found (2026-12-22 04:35Z)

| # | Reading | Value |
|---|---|---|
| F1 | develop | `1f5406903`, 24 ahead of origin, tree clean but `demos/doom/` |
| F2 | West's last journal line before this boot | 2026-12-19T18:09:17Z, mid-operation, no shutdown sequence. A hard stop |
| F3 | This boot | stamped 2026-12-21 21:40:50 by the RTC, true time about 2026-12-22 03:41Z; fsck recovered the journals of `nvme0n1p2` and `sdb`; `system.journal` was replaced as uncleanly shut down |
| F4 | RTC | chrony stepped 21,599.9 s. Six hours to the second, again: the shape of a clock kept in a time zone six hours west of UTC, not of a drifting one |
| F5 | The stack | 5 containers; `unheaded-logstore-writer` restarts every minute (no `postgres` to resolve); 93 alerts in Alertmanager |
| F6 | Failed units on west | well-backup, zhen-backup, clickhouse-backup, victoria-backup, well-retention, health-sweep, ioc-audit, crypto-reconcile, tyrin, zhen-agentd |
| F7 | East | up 28 days; one failed unit, `unheaded-well-offsite-check` (no new set from west) |
| F8 | West's hold | `hold=true`, lock held |
| F9 | `/etc/unheaded/crypto-policy.yaml` on west | `TLS_AES_128_GCM_SHA256` on strict links `until: 2026-12-22`; P-256 on strict and browser links until 2027-03-15 |
| F10 | `compliance/findings/register.yaml` | 60 acceptances end 2026-12-29 or 2026-12-30 (Step 38: 53 lab SSH and password rows, 2 east password login, 2 ssh forwarding, 2 sudo-rs logfile, 1 traefik certificate) |
| F11 | Nightly backup sets | none can exist for 12-20 and 12-21 |

## Rulings that already cover this plan

| From | Ruling | Used by |
|---|---|---|
| Series 12-10, ruling 2 | an unattended agent may restore the stack on west when a live step needs it | Phase 1 |
| Series 12-10, ruling 3 | an agent merges a finished branch after the whole suite with `-race` and every gate in a clean worktree; nothing is pushed | Phase 5 |
| Series 12-10, ruling 4 | S-WEST-GROUND and S-LOG-WEEK-2 run with Stevie present | Phases 13 to 18 |
| Series 12-10, ruling 6 | deferred stays deferred; work in progress is finished | "Parked" below |
| 12-15 | tool pins past their cooldown are bumped from each project's own release | Step 78 |
| 12-15 | `HostOOMKill` from `pkg/sandbox`'s tests: leave it | Appendix C |
| 12-15 | one heavy run at a time, under the memory limits | Appendix C |
| S-CNSA-NOW, decision 7 | the agent does not reissue certificates or roll keys on hosts | Phase 10 |
| Standing | west's hold is never changed; Claude commits, Stevie pushes; staging only on his word | every phase |

## Decisions taken unless Stevie says otherwise

These are my calls, not his rulings. Each is a `[DECIDE]` step and can be flipped by editing it before a run.

| # | Taken | Why |
|---|---|---|
| D1 | The restore's planned-stop mark covers the restore's own minutes only. The outage of 12-19 to 12-22 stays in the SLO windows | it was not planned; `ErrorBudgetBurn` is true |
| D2 | The expired AES-128 exception line is removed from west's and east's policy file, with a backup | `wiki/Crypto-Policy.md`: an expired entry is "seen and removed"; it is already ignored |
| D3 | Phases 3 to 5 share one branch, `chore/roll-call`, one review and one merge | one whole-suite verification instead of three |
| D4 | The `#item=` fix gets no rollout of its own | the redirect login is switched on nowhere, so nobody meets the defect |
| D5 | Certificates for the key gate's name (`S-KEY-GATE` Step 186) are issued in the certificate sitting, so the sitting order is certificates, then the drill, then the providers | one new root in his browser instead of two; WebAuthn needs the trusted name; the providers' redirect addresses need the same name |
| D6 | West's sshd to hybrid-only is done in the same sitting as S-WEST-GROUND's input filter | both can lock him out, both want the console and a LAN client at hand |
| D7 | PostgreSQL 18 goes before S-LOG-WEEK-2's baseline, not after | the week judges Postgres as a log store; it should judge the version that will run. Asked as Q12 |
| D8 | Compliance findings are triaged on paper only; the register is not edited without his word | an acceptance is his |

## Asks for Stevie

Four at a time, each with a recommendation. None blocks Lane U.

| Round | # | Question | Recommendation |
|---|---|---|---|
| 1 | Q1 | What happened to west on 2026-12-19 18:09Z: a power cut, or his hand? | **Answered 2026-12-22: his hand.** No power risk to plan the week around |
| 1 | Q2 | The acceptances that end 12-29 and 12-30: renew with the same reasons, fix, or let them lapse? | **Answered 2026-12-22: renew.** He was offered 2027-03-31; the register allows 90 days (`maxAcceptance`), so all 60 run from 2026-12-22 to 2027-03-22. Branch `chore/renew-acceptances` |
| 1 | Q3 | The RTC: may `sudo hwclock --systohc --utc` be run once NTP is in sync (Step 113 reads it first)? | **Answered 2026-12-22: read first.** Read: `LocalRTC=no`, chrony has `rtcsync`, and the RTC is right in UTC while west runs. So the command would change nothing: something outside Linux puts local time into the RTC while west is off or as it starts (the firmware, or another system on the machine). His to look at |
| 1 | Q4 | Roll the start-time fix to the six other binaries whose units set `ProcSubset=pid` (honeypot, syslog-relay, osv-poller, watch-sample, zhen-ui-front, tyrin-enrich), and with it the canary counter at 0 (tripwire review G1)? | **Taken on the recommendation, west only (2026-12-22 night):** tyrin, wiki-server, syslog-relay, osv-poller and zhen-ui-front run develop `d32f9ff0d` (rollback `/var/backups/roll-call-2026-12/`). East's honeypot and watch-sample were NOT rolled: the tripwire rules read the decoys' own `counting_since` gauge, not the process start time, so the gain is a digest line at most, against touching decoys in alert mode with nobody awake. With east's next rollout, or on his word. **East rolled 2026-12-22 13:29Z on his word** (honeypot and watch-sample on `751e128ad`; the first try died at exec because the build had cgo on and the roll script put the old binaries back; static rebuild clean, listeners unchanged) |
| 2 | Q5 | The 12-17 "later" list: (1) the "Add a security key" window says the steps, where the code comes from and which keys are enrolled; (4) Pi-hole's stale local records go; (6) `DISCOVERY_ADDR` on the eight host units that announce `west` | all three, (1) before the drill. **Answered 2026-12-22: all three.** Pi-hole's nine stale records removed 13:32Z; `DISCOVERY_ADDR` set 13:33Z on the two host units that announce today (chaos-controller, trace-collector; the eight of 12-17 had become two); the window text built (`chore/rc2-keygate`) |
| 2 | Q6 | `deploy/docker/daemon.json` (adopters' default) against west's Pi-hole-first file | a DNS setting of `install-prerequisites.sh`; the shipped default unchanged. **Not picked 2026-12-22** |
| 2 | Q7 | Does east ship its logs to west (prepared in `wiki/Log-Aggregation.md`, never installed)? | yes, after S-LOG-WEEK-2 closes, so the week measures one host |
| 2 | Q8 | East's trace collector: installed, an older build, off. Update and run (closes FND-044), or leave off? | update and run after sitting A; ADR-155 will turn it idle by default later |
| 3 | Q9 | ADR-165 H2 to H5 | A, A, A, A, as the ADR recommends; H3 needs his reading of ADR-128 to ADR-134 |
| 3 | Q10 | ADR-160 question 1: is a refused peer on a strict link an intrusion sign that mails at once? | yes, once the certificates are new and the count has been 0 for a week |
| 3 | Q11 | S-WEST-GROUND's three: `AUTH_ANONYMOUS_FROM` on west; the next planned reboot as the boot proof; the 13 h freeze | the tighter default; yes; yes, on a night with no backup moved |
| 3 | Q12 | PostgreSQL 18 before or after S-LOG-WEEK-2 (D7) | before |
| 4 | Q13 | S-KEY-GATE's lows F6, F7, F8; S-FEDERATE's F6; the executor's R4-2 and R4-3 | fix F6 (key gate) and F6 (federate: key accounts by issuer and subject); leave the rest recorded. **Answered 2026-12-22: the two F6.** Built: `chore/rc2-keygate` and `chore/rc2-federate` (migration 073) |
| 4 | Q14 | The Lich beyond the UPC: amend ADR-062 or a standalone ADR; the draft's eight questions (`~/.local/state/unheaded/lich-adr/`) | amend ADR-062; parked until he reads it |
| 4 | Q15 | The network report's recommendations of 12-11 (Pi-hole tripwire entries, DNS egress, guest network), not applied | his network, his call |
| 4 | Q16 | Promote develop to staging after his push? Last promotion 2026-09-24 | his word only. **Answered 2026-12-22: no.** "main is after staging and i'm still not satisfied with develop at this point": he asked for a comb through the pending Kanban cards and the ADRs nobody has seen working instead (`~/.local/state/unheaded/roll-call/comb.md`) |

Left in their ADRs, for a reading sitting: ADR-159's ten questions and ADR-160's other seven.

## Dated

| Date | What | Step |
|---|---|---|
| 2026-12-22 | AES-128 on strict links ends by itself | 30-35 |
| 2026-12-26 | `check-timeline-freshness` goes red if HEAD has moved since the 12-19 entry | 77 |
| 2026-12-29, 12-30 | the acceptances of F10 end | 38, 90, Q2 |
| 2027-01-17 | bellis.tech's certificate (orion, outside Unheaded; noted only) | none |
| 2027-03-15 | the P-256 certificate exception ends | 122 |
| 2027-05-31 | Vector's exception at logstore-writer ends | 166 |
| 2027-06-30 | ML-DSA-65 is no longer verified | 120 |

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes a host, names its undo · [TEST] written first, seen red · [DECIDE] my call with its reason · [STEVIE] his hands or his word · [DOC-UPDATE] records

```
R=/home/govan/tmp/unheaded
S=/home/govan/.local/state/unheaded/roll-call
C=/home/govan/tmp/wt/cnsa-prereview     # the clean worktree for V-SUITE and V-GATES
W=/home/govan/tmp/wt/roll-call          # branch chore/roll-call
T=/home/govan/.local/state/unheaded/tools
```

---

# LANE U: unattended

## PHASE 0: PREFLIGHT (Steps 1-9)

**Goal**: the table "State found" still holds. **Time**: 10 minutes.

- [x] **Step 1** [B]: `mkdir -p $S && cd $R && git status --short && git log -1 --format='%h %G? %s' && git rev-list --count origin/develop..develop`
- [x] **Step 2** [V]: F1 holds, or develop is later only by this plan's commits.
- [x] **Step 3** [B]: `cd $R && git log --format='%G?' origin/develop..develop | sort | uniq -c`. Anything but `G` is listed in the hand-off for a re-sign before the push.
- [x] **Step 4** [B]: gpg: `cd $R && git commit-tree -S 'HEAD^{tree}' -m probe </dev/null >/dev/null 2>&1 && echo GPG_OK || echo GPG_LOCKED`. Locked: commit with `--no-gpg-sign` and say so; do not stall.
- [x] **Step 5** [B]: `~/tmp/west-hold/west-hold --status`. Expect `hold=true`. Never changed here.
- [x] **Step 6** [B]: `timedatectl show -p NTPSynchronized --value; journalctl -b 0 --no-pager -t chronyd | grep -m1 'System clock wrong'; journalctl --list-boots --no-pager | tail -3` to `$S/preflight.txt`.
- [x] **Step 7** [B]: `sudo docker ps --format '{{.Names}} {{.Status}}' | sort | tee $S/containers.before | wc -l; systemctl --failed --no-legend | tee $S/failed.before | wc -l; systemctl --user --failed --no-legend`
- [x] **Step 8** [B]: `timeout 12 ssh -o BatchMode=yes govan@east 'uptime; systemctl --failed --no-legend; systemctl --user --failed --no-legend'`
- [x] **Step 9** [V]: **PHASE 0 EXIT GATE**: `$S/preflight.txt` holds Steps 1 to 8. The stack already up (someone restored it) → skip to Step 16.

## PHASE 1: THE KINGDOM COMES BACK AFTER THE HARD STOP (Steps 10-29)

**Goal**: every container and host unit runs, every store says what it recovered, the backups are current, and the outage is on record. **Prerequisite**: Phase 0. **Time**: 30 minutes, then one rerun 70 minutes later. **Agent**: coordinator, sudo.

- [x] **Step 10** [B][LIVE] ~1m: the mark first (lesson of 12-11: it must reach Prometheus before its first evaluations). `cd $R && scripts/monitoring/planned-stop.sh all 15m && scripts/monitoring/planned-stop.sh --list`. Undo: it ends by itself. [DECIDE] D1.
- [x] **Step 11** [S][B][LIVE] ~2m: monitoring. `cd $R/monitoring && sudo docker compose up -d --no-build 2>&1 | tail -3; until curl -sf http://127.0.0.1:9093/-/ready >/dev/null; do sleep 3; done; echo ALERTMANAGER_READY`. Undo: `sudo docker compose stop -t 60`.
- [x] **Step 12** [B][LIVE] ~1m: `cd $R && scripts/monitoring/maintenance.sh 15m "restore after the hard stop of 2026-12-19"`
- [x] **Step 13** [B] ~1m: no container is recreated for a changed definition (the trap of 12-14): `cd $R && git diff --stat 72800f2a6..HEAD -- docker-compose.yml docker/ monitoring/docker-compose.yml | tail -3`. Expect nothing. Something listed → read it before Step 14 and name the containers it will recreate in the hand-off.
- [x] **Step 14** [S][B][LIVE] ~4m: the main stack. Pi-hole must answer first (Docker resolves through it since 12-17): `dig +short +time=2 @10.10.20.252 west | head -1`; then `cd $R && sudo docker compose up -d --no-build 2>&1 | tail -4`. Undo: `sudo docker compose stop -t 60`. After a hard stop Postgres syncs its whole data directory on `sdb` first (about 90 s on 12-22) and compose gives up with "container unheaded-postgres is unhealthy": wait for `sudo docker inspect -f '{{.State.Health.Status}}' unheaded-postgres` to read `healthy`, then the same `up -d` again.
- [x] **Step 15** [V] ~3m: `sleep 120; sudo docker ps --format '{{.Names}} {{.Status}}' | grep -v healthy`. Expect only `unheaded-coredns` and `unheaded-vector` (no health check, on purpose); 17 containers in all.
- [x] **Step 16** [S][B] ~5m: what each store said about the unclean stop, to `$S/recovery.txt`: `cd $R && sudo docker compose ps --format '{{.Service}}' | sort`; then for the Postgres and ClickHouse services `sudo docker compose logs --since 20m <service> 2>&1 | grep -i -E 'recover|redo|replay|corrupt|invalid|broken|detach|PANIC|FATAL' | tail -20`; the same in `$R/monitoring` for Prometheus and VictoriaMetrics. On 12-22 `docker logs unheaded-postgres` read forward showed nothing after 12-18 while `--tail` showed the day's lines; the proof used instead was a full `pg_dump` of every database (the Well backup of Step 20).
- [x] **Step 17** [V]: recovery ended clean in each (Postgres "database system is ready", no ClickHouse part detached as broken). Not so → Appendix A1. Do not delete data.
- [x] **Step 18** [S][B][LIVE] ~2m: host units. `sudo systemctl reset-failed; sudo systemctl start unheaded-zhen.target zhen-agentd unheaded-tyrin unheaded-wiki-server unheaded-trace-collector; sudo systemctl restart haproxy unheaded-tyrin unheaded-kev-poller` (the last three started on the boot clock or before their address existed). Undo: `systemctl stop` of the same.
- [x] **Step 19** [B] ~1m: `systemctl list-timers --all --no-legend 'unheaded-*' | wc -l; systemctl is-active unheaded-baseline.path`. Expect 17 and `active`.
- [x] **Step 20** [S][B] ~6m: the reruns. `sudo systemctl start unheaded-well-backup unheaded-clickhouse-backup unheaded-well-retention unheaded-health-sweep unheaded-crypto-reconcile`, and only when the Well's backup has ended `sudo systemctl start unheaded-zhen-backup` (beside it, it fails with "too many connections for role well_backup"); VictoriaMetrics' backup counts series at now minus 120 s, so `sleep 150; sudo systemctl start unheaded-victoria-backup`.
- [x] **Step 21** [V]: `systemctl --failed --no-legend; systemctl --user --failed --no-legend`. Expect nothing (ioc-audit is Step 27).
- [x] **Step 22** [B] ~1m: `curl -s http://127.0.0.1:9090/api/v1/targets | jq -r '.data.activeTargets | "\(map(select(.health=="up"))|length)/\(length)"'`. Expect `19/19`.
- [ ] **Step 22a** [V] ~2m (added 2026-12-22, after the restore missed it): every first-party service answers `/ready` with 200, not only its container's health check. The sweep: for each active target of `curl -s http://127.0.0.1:9090/api/v1/targets`, `curl -sk -m 4 -o /dev/null -w '%{http_code}' <target>/ready`; a 503 names its failed dependency in the body. Known and not a failure: east's dashboard ("wotan down", east runs no bus), and the exporters that have no `/ready` (404).
- [x] **Step 23** [D] ~10m: a target down → that unit's journal or container's log; restart tyrin and the host haproxy once more; a second failure is `[STUCK]` with the log lines.
- [x] **Step 24** [B] ~3m: east. The decoys answer over the overlay and nothing was touched while west was blind: `curl -s --max-time 5 'http://[fd00:dead:beef::2]:19150/metrics' | grep -c honeypot`; `ssh govan@east "journalctl -u 'unheaded-honeypot@*' --since 2026-12-19 --no-pager | tail -20"`; then `ssh govan@east 'sudo systemctl start unheaded-well-offsite-check; systemctl --failed --no-legend'` once Step 20's set has been copied.
- [x] **Step 25** [V]: the decoy counts on east are what its journal explains. A count with no journal line → STOP, this is a real page: tell Stevie at once.
- [x] **Step 26** [B] ~2m: `curl -s http://127.0.0.1:9093/api/v2/alerts | jq -r '.[].labels.alertname' | sort | uniq -c`. The known set: `AlertPipelineHeartbeat`, `ComplianceFindingsOverdue`, `ComplianceFindingsUntriaged`, `KeyOverAge`, `SSHClassicalOffered`; for some hours `ErrorBudgetBurn` (D1) and `UnitRestartLoop` for zhen-agentd. Anything else is named in the hand-off.
- [x] **Step 27** [S][B] ~1m, 70 minutes after Step 14: `sudo systemctl start unheaded-ioc-audit; systemctl is-failed unheaded-ioc-audit`
- [x] **Step 28** [W] ~10m: `$S/outage.txt`: F2 to F4 with their journal lines; down from 2026-12-19T18:09Z to the minute of Step 15; the newest set of each store before and after (`sudo find /srv/backups -maxdepth 3 -name LATEST -exec sh -c 'echo "$1: $(cat "$1")"' _ {} \;`); what recovery said (Step 16); that the git mirror to east ran before the stop (`ssh govan@east` and the mirror's newest ref date).
- [x] **Step 29** [V]: **PHASE 1 EXIT GATE**: Steps 15, 17, 21, 22, 25 hold and `$S/outage.txt` is written.

**Definition of done**: every step run or `[STUCK]` with its log; no store started on damaged data; the known alert set only.

## PHASE 2: WHAT THE CALENDAR BRINGS (Steps 30-41)

**Goal**: the AES-128 allowance ended without a refused link; every other date is listed with its owner. **Prerequisite**: Phase 1. **Time**: 40 minutes.

Read on 12-22: an exception is over from the day after its date, in UTC (`Date.Over`), and is asked at each handshake (`Policy.Exception(what, link, now)`), so a running program needs no restart. The allowance is live through 12-22; Steps 35 and 36 run on or after 12-23. The line is in three files: west's `crypto-policy.yaml` and `crypto-policy.logstore-writer.yaml`, east's `crypto-policy.yaml`. On 12-22 no program on west or east had ever negotiated AES-128 since its start (every handshake `TLS_AES_256_GCM_SHA384`), and nothing was refused.

- [x] **Step 30** [S][R] ~2m: `sudo grep -n 'until' /etc/unheaded/crypto-policy.yaml /etc/unheaded/crypto-policy.logstore-writer.yaml; ssh govan@east 'sudo grep -n until /etc/unheaded/crypto-policy*.yaml'` to `$S/dated.txt`. No value but the dates is printed.
- [x] **Step 31** [R] ~5m: where the date is applied: `cd $R && grep -n -i 'until' pkg/cryptopolicy/*.go | grep -v _test | head -20`. At load only, or at each handshake? East's programs have run since before 12-22; write which it is.
- [x] **Step 32** [B] ~2m: a restarted service counts the entry as expired in its start-up line: `sudo journalctl -b 0 -u unheaded-tyrin --no-pager | grep -i -m3 -E 'expired|crypto policy'`
- [x] **Step 33** [B] ~16m: after 15 minutes of running, `. $T/q.sh; q 'increase(unheaded_tls_refused_total[15m]) > 0'; q 'increase(unheaded_tls_handshakes_total[15m]) > 0' | grep -c AES_128`
- [x] **Step 34** [V]: no refusal that names a suite; no AES-128 handshake on a strict link, west or east. One found → name both ends, do NOT extend the date (an exception's date is Stevie's), write it first in the hand-off, skip Steps 35 and 36.
- [x] **Step 35** [S][B][LIVE] ~3m: [DECIDE] D2. on or after 2026-12-23, for each of west's two files (`F=crypto-policy.yaml`, then `F=crypto-policy.logstore-writer.yaml`): `sudo cp -p /etc/unheaded/$F /var/backups/$F.before-2026-12-23 && sudo sed -i '/TLS_AES_128_GCM_SHA256, link: strict, until: 2026-12-22/d' /etc/unheaded/$F && sudo grep -c AES_128 /etc/unheaded/$F`. Expect 0. The same for east's one file. Undo: copy the backup back.
- [x] **Step 36** [V] ~3m: the file still loads: with the loader's own check if a command has one (`grep -rn 'cryptopolicy\.Load' cmd/ | head -3`), else `sudo python3 -I -c 'import yaml; print(len(yaml.safe_load(open("/etc/unheaded/crypto-policy.yaml"))["exceptions"]))'`. Expect 2 (3 for the logstore-writer file, which keeps Vector's). No restart is made for it.
- [x] **Step 37** [B] ~2m: the calendar's gates: `cd $R && MAX_AGE_DAYS=7 scripts/check-timeline-freshness.sh --check; echo timeline=$?; scripts/check-tool-freshness.sh > $S/tool-freshness.txt 2>&1; echo tools=$?`. A red one is Step 77 or 78.
- [x] **Step 38** [B] ~2m: the acceptances: `cd $R && grep -c 'until: 2026-12-\(29\|30\)' compliance/findings/register.yaml; grep 'until: 2026-12-\(29\|30\)' compliance/findings/register.yaml | sed 's/.*reason: "\([^"]*\)".*until: \([0-9-]*\).*/\2 | \1/' | sort | uniq -c` to `$S/acceptances.txt`.
- [x] **Step 39** [B] ~2m: certificates inside 45 days: `. $T/q.sh; q '(min by (job) (unheaded_tls_cert_not_after_seconds) - time()) < 86400*45'`. Expect nothing.
- [ ] **Step 40** [W] ~5m: this file's "Dated" table corrected to what Steps 30 to 39 found.
- [ ] **Step 41** [V]: **PHASE 2 EXIT GATE**: `$S/dated.txt` and `$S/acceptances.txt` written; Step 34 holds or is first in the hand-off.

## PHASE 3: THE START-TIME FIX GETS ITS INDEPENDENT REVIEW (Steps 42-51)

**Goal**: `6eea4c96d`, `04eea799c` and `5eda55515` are read by someone who did not write them. They are merged and live on west with a self-review only. **Time**: 1 to 2 hours.

- [x] **Step 42** [B] ~1m: `cd $R && git worktree add -b chore/roll-call $W develop && git show --stat --format='%h %s' 6eea4c96d 04eea799c 5eda55515 | grep -v '^$'`
- [x] **Step 43** [B] ~40m: one fresh reviewer, Appendix B's brief, output `$S/start-time-review.md`, last line `VERDICT: ready` or `VERDICT: not ready`. Nothing heavy runs beside it.
- [x] **Step 44** [V]: ready with nothing medium or higher → Step 50. Else Step 45.
- [x] **Step 45** [TEST] ~30m: each finding medium or higher gets a test in `$W`, seen red.
- [x] **Step 46** [W] ~30m: the fix.
- [x] **Step 47** [B][V] ~5m: `cd $W && go test -race -count=1 ./pkg/metrics/... ./pkg/httputil/...`; each test's mutant red.
- [x] **Step 48** [C]: commit.
- [x] **Step 49** [B] ~30m: a second reviewer only if the first found a high.
- [x] **Step 50** [W] ~5m: lows: fixed in `$W`, or listed in the hand-off with the reason.
- [x] **Step 51** [V]: **PHASE 3 EXIT GATE**: the last review reads ready. A changed `pkg/metrics` means tyrin and wiki-server are rebuilt at Step 85.

## PHASE 4: S-CNSA-NOW STEP 154, THE THREE CONTROLS (Steps 52-60)

**Goal**: `UH-PQC-04`, `UH-PKI-01`, `UH-PKI-02` are in the catalog with probes on the live series, or handed to Stevie if the catalog has no state for a new control. The plan's own step, word for word. **Time**: 1 hour.

- [x] **Step 52** [R] ~10m: `cd $W && sed -n 1378,1470p compliance/catalog/controls.yaml`: how `UH-PQC-01` to `03` are written, and the catalog's state for a control that is new and not attested.
- [x] **Step 53** [B] ~2m: the series exist: `. $T/q.sh; q 'count by (__name__) ({__name__=~"unheaded_tls_handshakes_total|unheaded_tls_cert_not_after_seconds|unheaded_crypto_cert_not_after_seconds|unheaded_crypto_key_oldest_seconds"})'`
- [x] **Step 54** [DECIDE]: the state exists → Step 55. It does not → add nothing, write the three under "For Stevie", go to Step 59. Override only if he has named a state.
- [x] **Step 55** [R] ~5m: the gate that reads the catalog: `grep -ln 'controls.yaml' scripts/*.sh scripts/compliance/*.sh | head`
- [x] **Step 56** [W] ~20m: the three controls: live key exchange matches policy; no certificate inside its urgent window; no key over age.
- [x] **Step 57** [B][V] ~5m: Step 55's gates green; `go test -race -count=1 $(go list ./... | grep -i complian)`.
- [x] **Step 58** [DOC-UPDATE] ~5m: `S-CNSA-NOW-battle-plan.md` Step 154's box and its two notes; the control count wherever a document states one (`grep -rn 'controls' wiki/Compliance*.md | head`).
- [x] **Step 59** [C]: commit.
- [x] **Step 60** [V]: **PHASE 4 EXIT GATE**: three controls with green gates, or three lines for Stevie. First three lines for Stevie (Step 54); on his third round, the same day, built on three host probes: `UH-PKI-01`, `UH-PKI-02` and `UH-PQC-04` are in `compliance/catalog/controls.yaml` (S-CNSA-NOW Step 154). `UH-PQC-04` reads the daily reconcile's verdict, narrower than Step 56 words it.

## PHASE 5: SMALL RESIDUE, THEN ONE REVIEW AND ONE MERGE (Steps 61-86)

**Goal**: four small things on `chore/roll-call`, verified, reviewed and merged under ruling 3. **Time**: 4 to 5 hours.

### The ADR index's counts (stale at 149 since ADR-152)

- [x] **Step 61** [B] ~2m: `cd $W && awk -F'|' '/^\| \[/{print $4}' docs/adr/ADR-INDEX.md | sed 's/[*]//g; s/^ *//' | awk '{print tolower($1)}' | sort | uniq -c; grep -c '^| \[' docs/adr/ADR-INDEX.md`
- [x] **Step 62** [W] ~15m: the counts table and one dated line in its note (recounted through ADR-165). The index's own rule: the first word of each status, case and trailing punctuation ignored.
- [x] **Step 63** [V]: the rows sum to the Total, and the Total is Step 61's row count.
- [x] **Step 64** [C]: commit.

### `scripts/test-go-root.sh` reuses stale eBPF objects (the trap of 12-11)

- [x] **Step 65** [R] ~5m: `grep -n 'load-gate\|EBPF_LOAD_TARGET_DIR' scripts/test-go-root.sh`
- [x] **Step 66** [W] ~20m: rebuild when any file under `ebpf/` is newer than the objects (`find ebpf -newer <object> -name '*.rs' -print -quit`); say so in one line when it rebuilds.
- [x] **Step 67** [B][V] ~10m: touch one source, run with a fresh `EBPF_LOAD_TARGET_DIR`: the rebuild line appears; run again: it does not. `shellcheck scripts/test-go-root.sh`.
- [x] **Step 68** [C]: commit.

### A verdicts link loses `#item=` across the redirect login

- [x] **Step 69** [R] ~10m: `grep -rn 'location.hash\|#item=' cmd/dashboard-backend/static/js/ cmd/tyrin/ pkg/bff/ | head -20`: where the fragment goes when the front sends the browser to the issuer.
- [x] **Step 70** [TEST] ~20m: a jstest case: a page opened with `#item=<id>` and no session comes back from login with the same fragment. Red.
- [x] **Step 71** [W] ~30m: keep the fragment in `sessionStorage` under a fixed key before the redirect, restore it once after, checked against `^#item=[A-Za-z0-9._:@/-]{1,200}$`, deleted on read. DOM calls only.
- [x] **Step 72** [B][V] ~5m: jstest and `check-js-lint` green; a fragment that fails the pattern is dropped (a second case).
- [x] **Step 73** [DECIDE]: D4, no rollout of its own; it goes out with the dashboard's next image.
- [x] **Step 74** [C]: commit.
- [x] **Step 75** [V]: the three parts above are committed, tree clean.

### What Step 37 found

- [x] **Step 76** [B] ~1m: `cat $S/tool-freshness.txt | tail -15`
- [x] **Step 77** [W][C] ~15m: timeline: one entry, 2026-12-19 to today (the hard stop, the restore, this plan), with its JSON and YAML mirrors as the last entry was made (`git show --stat fe6c202af`).
- [x] **Step 78** [W][C] ~30m: each tool past its cooldown: the pin and its sha256 from the project's own release; rerun the gates that use it. A tool inside its cooldown waits. On 12-22: oxlint 1.98.0 and pyyaml 6.0.5. Also new that day, red on a clean tree: `check-python-audit` names `transformers` CVE-2026-145808 (`raft/requirements.txt` pins 5.17.0): bump to the fixed version and relock, or a line in `docs/policy/python-audit-accepted.txt` with a finding, which is Stevie's.

### Verify, review, merge

- [x] **Step 79** [B] ~1m: `cd $W && git merge --no-edit develop 2>&1 | tail -1; git diff --stat develop...chore/roll-call -- monitoring/prometheus/rules | wc -l`. Expect 0: a merge into develop is a rules rollout on west, and this branch must not be one.
- [x] **Step 80** [B] ~45m: `git -C $C checkout -q --detach chore/roll-call`, then Appendix C's heavy run with `TAG=final`.
- [x] **Step 81** [V]: `$S/final.out`: suite 0 FAIL; only the allowed reds (Appendix C). A new red → fix on the branch, rerun.
- [x] **Step 82** [B] ~40m: one fresh reviewer over `git diff develop...chore/roll-call`, Appendix B's brief, output `$S/roll-call-review.md`.
- [x] **Step 83** [V]: `VERDICT: ready`, nothing medium or higher open. Else fix with tests, Step 80 again, one more review.
- [x] **Step 84** [B] ~1m: the merge, alone in its command: `cd $R && git merge --no-ff --no-edit -S chore/roll-call 2>/dev/null || git merge --no-ff --no-edit --no-gpg-sign chore/roll-call`
- [x] **Step 85** [B][V] ~45m: `git -C $C checkout -q --detach develop`, Appendix C's heavy run with `TAG=merged`: the baseline again. Only if Step 51 said so: [S][LIVE] tyrin and wiki-server rebuilt from develop (`CGO_ENABLED=0 go build -trimpath`), the running ones copied to `/var/backups/roll-call-2026-12/` first, both restarted, `process_start_time_seconds` equal to systemd's. Undo: the copies back, restart.
- [x] **Step 86** [V]: **PHASE 5 EXIT GATE**: develop holds the merge, `$S/merged.out` is the baseline, `git status --short` shows only `?? demos/doom/`.

## PHASE 6: TRIAGE ON PAPER (Steps 87-93)

**Goal**: Stevie can answer Q2 and clear two alerts in one reading. Nothing in the register changes. **Time**: 1 hour.

- [x] **Step 87** [B] ~2m: `cd $R && grep -n 'alert:\|expr:' monitoring/prometheus/rules/compliance.yml | head -20; . $T/q.sh; q 'unheaded_compliance_findings_overdue'; q '{__name__=~"unheaded_compliance_findings_.*"}'`
- [x] **Step 88** [R] ~15m: which findings the two counts name: the register's header comment for its fields, then the rows that are overdue or have no triage, as the dashboard counts them (`grep -rn 'findings_overdue\|findings_untriaged' cmd/dashboard-backend pkg | head`).
- [x] **Step 89** [W] ~25m: `$S/triage.md`: one row a finding: id, what, since when, the evidence today, my proposal (fix, accept until a date with a reason, or close with the evidence that passes).
- [x] **Step 90** [W] ~10m: the same file, second table: Step 38's acceptances by reason and date, with a proposal for each group.
- [x] **Step 91** [DECIDE]: D8. Without his word the register stays; on 12-29 and 12-30 the acceptances lapse and the counts rise, which is what the register is for.
- [x] **Step 92** [W]: with his word (Q2): the register edit on a branch, then the whole suite (lesson of 12-11: Go tests outside `compliance/` read the register), a merge under ruling 3. Done 2026-12-22: 60 acceptances, `accepted_on` 2026-12-22, `until` 2027-03-22; suite 250 ok, 0 FAIL, `ci-local` at the 12-19 baseline; merged `2a5df2dbc` (its tree is the verified one). **Not done, and a live write to the Well:** the page and `unheaded_compliance_findings_*` read the register from the Well, so the new dates count only after `compliance-evidence well sync` (`-dry-run` first), before 12-29.
- [x] **Step 93** [V]: **PHASE 6 EXIT GATE**: `$S/triage.md` written; the register's `git diff` is empty unless Step 92 ran.

## PHASE 7: WHAT AN AGENT MAY READY BEFORE HE SITS DOWN (Steps 94-102)

**Goal**: each sitting starts on today's facts, not those of 12-11. Read only, and one branch brought up to date without a merge. **Time**: 2 hours on a quiet west (no build, no backup running).

- [ ] **Step 94** [B] ~1m: quiet: `uptime; systemctl list-units --state=activating --no-legend | head -5`
- [ ] **Step 95** [B] ~40m: S-WEST-GROUND's reads, as its re-verification allows: Steps 2 to 5, 8, 9, 11, 15, 16, 22, Phase 1's R1, R2, R4 to R7, and under sudo R3 and Steps 35, 37, 39. Output `$S/wg-reads.txt`.
- [ ] **Step 96** [B] ~20m: S-LOG-WEEK-2's Phase 2 reads, Steps 39 to 45. Output `$S/lw2-reads.txt`.
- [ ] **Step 97** [W] ~20m: what moved since 12-11 (kernel 7.0.0-48, Docker's DNS through Pi-hole, sshd on 7375, 17 timers, the stores after a hard stop): only if an assumption changed, a new dated file beside each of `progress/S-WEST-GROUND-reverify-2026-12.md` and `progress/S-LOG-WEEK-2-reverify-2026-12.md`. The 12-11 files are not edited.
- [ ] **Step 98** [B] ~50m: the sealed branch, for sitting 1: in `~/tmp/wt/cnsa-sealed`, `git merge --no-edit develop`, then Appendix C's heavy run in `$C` at its tip with `TAG=sealed`. NOT merged into develop: the merge voids his seal on `runbooks/MANIFEST.sha256` until he seals again, and live runbook runs are refused meanwhile.
- [x] **Step 99** [W] ~15m: `deploy/nftables/west.nft` loses 16666 from `LAN_TCP` and `LAN_FWD_PORTS` (decision pack row 13, due before S-WEST-GROUND Step 192), on a branch `chore/west-nft-16666` with its gate; merged under ruling 3. Installed nowhere: the install is sitting 5.
- [ ] **Step 100** [W] ~10m: `$S/sittings.md`: for each of Phases 9 to 18, what he needs at hand, how long, what stops, the first command.
- [ ] **Step 101** [C]: commit what Steps 97 and 99 wrote.
- [ ] **Step 102** [V]: **PHASE 7 EXIT GATE**: three read files, `sealed.out` at the baseline, `$S/sittings.md`.

## PHASE 8: LANE U CLOSES (Steps 103-108)

- [ ] **Step 103** [B]: `cd $R && git worktree remove $W && git branch -d chore/roll-call; git worktree list`
- [ ] **Step 104** [DOC-UPDATE]: this file's boxes and Status line; `SPRINT-SERIES-2026-12-10.md`'s pointer to this plan.
- [ ] **Step 105** [B]: the mirror to east ran: `systemctl --user list-timers --no-legend | grep -i mirror; systemctl --user --failed --no-legend`
- [ ] **Step 106** [W]: `~/tmp/next.md`, a new first section: what is live, what is merged and unsigned, the asks by round, the sitting order, where `$S/sittings.md` and `$S/triage.md` are.
- [ ] **Step 107** [C]: commit.
- [ ] **Step 108** [V]: **LANE U EXIT GATE**: `git status --short` shows only `?? demos/doom/`; no failed unit on west or east; the known alert set.

---

# LANE S: sittings with Stevie

Each sitting opens with a planned-stop mark and a maintenance silence when it changes a host, and closes with a line in `~/tmp/next.md`. The order is D5, D6 and D7 above; he can take them in another order where the "Needs" column allows.

| Phase | Sitting | Needs | Length | What stops |
|---|---|---|---|---|
| 9 | 0: push, pages, clock, round 1 | nothing | 20 min | nothing |
| 10 | 1: certificates and signing keys | Phase 7's Step 98 | 2 to 3 h | each service once, one at a time |
| 11 | 2: the key gate drill | sitting 1's certificates; both YubiKeys | 1 h | issuer, dashboard, board recreated |
| 12 | 3: the providers | sitting 2's name; his accounts | 1 to 2 h | nothing |
| 13 | 4: S-WEST-GROUND A | his yes | 2.5 h | the whole stack 10 to 15 min |
| 14 | 5: S-WEST-GROUND B, and sshd | west's console, a LAN laptop, a phone on cellular | 3.5 h | nothing |
| 15 | 6: S-WEST-GROUND C, and the WireGuard PSK | the root SSH key decision | 2.5 h | nothing |
| 16 | S-WEST-GROUND D | a quiet 13 h; a planned reboot | 2 h over 14 h | west, for the reboot proof |
| 17 | PostgreSQL 18 | a restore drill first | its own window | the Well |
| 18 | S-LOG-WEEK-2 | sitting 4; a stretch with no shutdown | 9 days | nothing may |

## PHASE 9: SITTING 0 (Steps 109-115)

- [ ] **Step 109** [STEVIE]: push develop. Before it: `cd $R && git log --format='%G?' origin/develop..develop | sort | uniq -c`; an unsigned commit → `scripts/resign-unpushed.py . origin/develop --only-needed --merges` once gpg is cached.
- [ ] **Step 110** [B] after the push: the branches hold nothing develop lacks: `for b in fix/old-lows fix/crypto-rules-scrape-gap; do git log --oneline --cherry-pick --right-only develop...$b | wc -l; done`. Expect 0 and 0. Then `git worktree remove ~/tmp/wt/start-time; git worktree remove ~/tmp/wt/old-lows; git worktree remove ~/tmp/wt/crypto-gap; git branch -D fix/old-lows fix/crypto-rules-scrape-gap; git update-ref -d refs/backup/develop-before-resign`. `~/tmp/wt/cnsa-prereview` stays: it is `$C`.
- [ ] **Step 111** [STEVIE]: the pages, each the last open step of its plan: `/logs` (S-LOG-VIEWER Step 76), the four latency panels (S-LATENCY-OPS Step 69), `/verdicts` (S-VERDICTS-TABLE Step 64), Flows with its names (S-FLOW-NAMES Step 87) and how it feels now (ADR-161's note of 12-18). Login: `~/tmp/dashboard-login.txt`.
- [ ] **Step 112** [DOC-UPDATE]: his word on each page into that plan's box and Status line.
- [x] **Step 113** [B]: the clock, read only: `timedatectl show -p LocalRTC -p NTPSynchronized; sudo hwclock --show --utc; grep -n rtcsync /etc/chrony/chrony.conf /etc/chrony/conf.d/* 2>/dev/null`. Read 2026-12-22 05:10Z: `LocalRTC=no`, `rtcsync` on, RTC equal to UTC to the second. Linux keeps it right; it comes back six hours behind only across a power-off. [STEVIE]: the firmware's clock setting, or whatever else runs on the machine while the Kingdom's system is down.
- [ ] **Step 114** [STEVIE]: round 1 of the asks (Q1 to Q4), then the others as he has time; each answer goes into this file's table and the plan or ADR it belongs to.
- [ ] **Step 115** [V]: **SITTING 0 GATE**: origin/develop equals develop; four boxes ticked or their findings written as cards.

## PHASE 10: SITTING 1, CERTIFICATES AND SIGNING KEYS (Steps 116-123)

The authority is `~/.local/state/unheaded/cnsa-now/sitting.md`, items 1, 2, 3 and 7, and S-CNSA-NOW Step 193.

- [ ] **Step 116** [B][LIVE]: mark and silence for the sitting's length; rollback tags and copies as `sitting.md` names them.
- [ ] **Step 117** [STEVIE][S][LIVE]: item 1: both CAs and every certificate into a new directory (`scripts/gen-dev-certs.sh`), services onto it one at a time, the old root in the bundle for a week, the browser CA into his browser. [DECIDE] D5: the fronts' certificates carry the `demo.unheaded.org` name of S-KEY-GATE Step 186. Undo: the old directory.
- [ ] **Step 118** [V]: every listener serves the new chain (`unheaded-crypto-reconcile` succeeds; `q 'unheaded_tls_cert_not_after_seconds'` shows the new ends); east too; 19/19.
- [ ] **Step 119** [STEVIE][LIVE]: item 2: merge `feat/cnsa-now-sealed-edits` (verified at Step 98), make the runbook key (`unheaded-keygen -algo mldsa87 runbook-manifest-87`), install its `.pub`, `zhen-claude seal-runbooks -key <it>`. Undo: revert the merge; the old seal is valid again.
- [ ] **Step 120** [STEVIE][LIVE]: item 3: signing keys to ML-DSA-87 one at a time, verifiers first (`wiki/Crypto-Policy.md`, "Rolling a signing key"): akira-health, alerts-critical, runbook-manifest, the compliance seal key, heimdall-drift. The build key waits for its ceremony.
- [ ] **Step 121** [V]: each rolled key signs and its verifier accepts; no `result="refused"` or `"bad_signature"` in the signature counter for 15 minutes.
- [ ] **Step 122** [S][B][LIVE] a week after Step 117: item 7: the old root out of the bundle and the two P-256 exception lines out of `/etc/unheaded/crypto-policy.yaml` on both hosts (backup beside). An agent may do this alone on the date if Step 118 has held all week.
- [ ] **Step 123** [V]: **SITTING 1 GATE**: `KeyOverAge` is left only for the WireGuard PSK; S-CNSA-NOW's sitting items 1, 2, 3 ticked.

## PHASE 11: SITTING 2, THE KEY GATE DRILL (Steps 124-129)

The authority is S-KEY-GATE Steps 186 to 192, with the corrections of 12-14 in `wiki/Security-Keys.md`.

- [ ] **Step 124** [W] before the sitting, on Q5's yes: the "Add a security key" window says the steps, where the one-time code comes from, which keys are enrolled, and that a second key needs a touch of the first. A branch, a test, a review, a merge under ruling 3.
- [ ] **Step 125** [STEVIE][S]: Steps 186 and 187: the name in Pi-hole's local DNS, `AUTH_WEBAUTHN_RP_ID` and `AUTH_WEBAUTHN_ORIGINS` in `/etc/unheaded/compose.env`; `AUTH_MFA_ROLES` unset. The off switch is `AUTH_MFA_ROLES=none` and a recreate of the issuer.
- [ ] **Step 126** [S][B][LIVE]: before 188: `sudo chown 16735:16735 $R/configs/auth && sudo chmod 0700 $R/configs/auth`. Then Step 188: rollback tags, build and recreate auth, dashboard-backend, kanban-app; wiki-server and Tyrin reinstalled.
- [ ] **Step 127** [STEVIE]: Step 189: the YubiKey 5's PIN first; `sudo docker exec unheaded-auth /app/unheaded-auth user key enrol-code <user> --users-file /etc/unheaded/auth/dev-users.json`; enrol the first key with the code, the second with a touch of the first. Both of his touch-to-use keys.
- [ ] **Step 128** [STEVIE]: Steps 190 and 191: the Phase 7 table by hand with `AUTH_MFA_MIN_KEYS` 1 then 2; one `user mfa reset` on purpose, one mail at once; enrol again. Step 192 only if the executor is ever switched on.
- [ ] **Step 129** [V]: **SITTING 2 GATE**: an admin login asks for a key and gets its roles; S-KEY-GATE's Steps 186 to 191 ticked; ADR-157's status line.

## PHASE 12: SITTING 3, THE PROVIDERS (Steps 130-133)

- [ ] **Step 130** [STEVIE]: S-FEDERATE Steps 208 to 211: Google, Entra, Facebook, then GitHub and Discord, each with the redirect address under sitting 2's name.
- [ ] **Step 131** [B]: for each: the providers file entry, a first login, the table row of `wiki/Identity-Providers.md` filled from what the provider really sent.
- [ ] **Step 132** [DOC-UPDATE]: ADR-158's "not tried against a real provider yet".
- [ ] **Step 133** [V]: **SITTING 3 GATE**: one login from each registered provider, or the reason it was left out.

## PHASE 13: SITTING 4, S-WEST-GROUND A (Steps 134-138)

- [ ] **Step 134** [B]: a fresh Well backup and its copy to east, both successful, before anything moves.
- [ ] **Step 135** [STEVIE][S][LIVE]: S-WEST-GROUND Phases 0 and 1 (the befores), 4 (swap, huge pages), 5 (the five stores to the NVMe), as amended by the re-verification and Step 97.
- [ ] **Step 136** [V]: the plan's own exit gates; every store on the NVMe; 19/19; backups rerun.
- [ ] **Step 137** [B] on Q8's yes: east's trace collector updated and started, first tried under its unit's restrictions (`systemd-run -p ...`, the lesson of 12-16); FND-044.
- [ ] **Step 138** [V]: **SITTING 4 GATE**.

## PHASE 14: SITTING 5, THE INPUT FILTER AND SSHD (Steps 139-144)

- [ ] **Step 139** [STEVIE]: at west's console, with a LAN laptop and a phone on cellular. Q11's `AUTH_ANONYMOUS_FROM` answer first.
- [ ] **Step 140** [STEVIE][S][LIVE]: S-WEST-GROUND Phase 6 (the filter, first as a rehearsal that reverts by itself) and Phase 7 Steps 234 to 244 (the host units' slices).
- [ ] **Step 141** [V]: its Steps 189, 200, 210, 239 from the laptop and the phone.
- [ ] **Step 142** [STEVIE][S][LIVE]: [DECIDE] D6. S-CNSA-NOW sitting item 4: west's sshd to hybrid-only, behind the same kind of self-reverting rehearsal, after each of his LAN clients has logged in with a hybrid key exchange once (`ssh -vv ... 2>&1 | grep 'kex: algorithm'`). sshd listens on 7375.
- [ ] **Step 143** [V]: `SSHClassicalOffered` clears on west; he logs in from each client.
- [ ] **Step 144** [V]: **SITTING 5 GATE**.

## PHASE 15: SITTING 6, HOST SETTINGS AND THE WIREGUARD PSK (Steps 145-149)

- [ ] **Step 145** [STEVIE][S][LIVE]: S-WEST-GROUND Phase 8 (host settings, the drift gate live) and Phase 9 (`iperf3` from the distribution on both hosts; the link and WireGuard measured).
- [ ] **Step 146** [STEVIE]: the root SSH key decision of FND-016.
- [ ] **Step 147** [S][B][LIVE]: S-CNSA-NOW sitting item 5: the PSK rotated on both hosts and its weekly timer installed. The policy says 8 days; it is from 2026-10-27.
- [ ] **Step 148** [V]: `KeyOverAge` clears on both hosts; the overlay carries traffic; FND-016's row.
- [ ] **Step 149** [V]: **SITTING 6 GATE**.

## PHASE 16: S-WEST-GROUND D (Steps 150-153)

- [ ] **Step 150** [STEVIE]: Q11's freeze: 13 h with nothing heavy on west.
- [ ] **Step 151** [B]: S-WEST-GROUND Phase 10 (read-ahead on `sdb`, measured on both sides of the change).
- [ ] **Step 152** [STEVIE][LIVE]: Phase 11, the reboot proof: the Kingdom stopped as on 12-18, his reboot (the hold is his to override), the restore of this plan's Phase 1, and the new mounts, filter, swap and sysctls all there. Step 113's clock shows whether it held.
- [ ] **Step 153** [V]: **S-WEST-GROUND EXIT**: its Phase 12 close; the series file's row.

## PHASE 17: POSTGRESQL 18 (Steps 154-158)

[DECIDE] D7, asked as Q12. If he says "after", this phase moves behind Phase 18.

- [x] **Step 154** [B]: a restore drill of the newest Well set into a throwaway PostgreSQL 18, every database, row counts against the live ones. Done 2026-12-24 06:33Z: set `2026-12-24/well-033944Z` on 18.3, PASS, 4 databases, 76 tables, 824,498 rows, 50 s; and the runbook's own proof on 18.6 at its pinned digest, 27 checks passed.
- [x] **Step 155** [W]: the window's own short plan (FND-015; the sealed runbook of Step 119 carries the 1024 hybrid for PostgreSQL 18): the steps, the undo, how long the Well is down. For his reading before the window. Written 2026-12-24: `docs/battle-plans/progress/S-ROLL-CALL-pg18-window-2026-12-24.md`, with six places where the sealed runbook no longer matches west.
- [ ] **Step 156** [STEVIE][S][LIVE]: the window.
- [ ] **Step 157** [V]: every service that reads the Well is healthy; sessions survive; the Well's TLS negotiates the 1024 hybrid; the backups run.
- [ ] **Step 158** [V]: **PHASE 17 EXIT GATE**: FND-015's row; S-CNSA-NOW's sitting item 6.

## PHASE 18: S-LOG-WEEK-2 (Steps 159-163)

- [ ] **Step 159** [STEVIE]: its Step 44: plan 2's W-30 missed one bar; the week starts only on his word. And Q1: a week in which west is not shut down.
- [ ] **Step 160** [B]: its Phase 2 reads again, Phase 3's 24 h baseline with the writer stopped, Phase 4's start.
- [ ] **Step 161** [B]: seven days, one timed reading a day. Rule 16 holds from the baseline: nothing restarts or burdens Vector, ClickHouse or Postgres; nothing stops the stack; no walk of `/var`. Lane U work that builds or verifies waits, or runs under the memory limits and touches no store.
- [ ] **Step 162** [STEVIE]: its Step 87: the verdict (pack row 12).
- [ ] **Step 163** [V]: **S-LOG-WEEK-2 EXIT**; then Q7's east log shipping, if yes.

## PHASE 19: AFTER, AND THE CLOSE (Steps 164-168)

- [ ] **Step 164** [W]: ADR-151's plan (the log store is a setting), which follows the week's verdict. A new plan needs his word (ADR-112).
- [ ] **Step 165** [W]: S-EAST-PAIR (ADR-150): forged once the hardware he adds is there, and Phases 13 to 18 are closed.
- [ ] **Step 166** [B] by 2027-05-31: Vector's exception at logstore-writer: bump Vector to a build with ML-KEM, or the store question of Step 164 has removed the link.
- [ ] **Step 167** [DOC-UPDATE]: the series file's rows, the timeline, `CLAUDE.md`'s lines for what the sittings changed (certificates, the key gate, the stores' disk, PostgreSQL's version).
- [ ] **Step 168** [V]: **PLAN EXIT**: every box ticked or `[STUCK]` with its reason; the asks table has an answer or "parked" in every row.

---

## Parked, and staying parked (ruling 6)

Listed so the roll call is complete. None is scope here.

- Deferred: ADR-009, 013, 014, 040, ADR-69420 Phase 1, ADR-038, the Kubernetes halves of ADR-055 and ADR-088.
- Proposed and parked under ADR-112: ADR-064, 095, 096, 098, 114 (but N5), 115, 116, 118, 119, 121, 122, 123, 126, 128 to 134, 136 (BIND zones: his "later" item 3), 137, 139 (the admin page: "later" item 2), 140 to 146, 148, 152, 155, 156, and what S-CNSA-NOW could not build of ADR-159 and ADR-160 (layer B, the eBPF handshake observer, among it).
- ADR-165 beyond H1 and H6, until Q9.
- The Lich's reach beyond the UPC, until Q14.
- Outside Unheaded: orion and bellis.tech; the home network report; `demos/doom/` (untracked, Doom is the lowest priority).

## APPENDIX A: EMERGENCY PROCEDURES

**A1. A store does not come back after the hard stop.** Stop that one container, leave its volume alone, copy the last 200 log lines to `$S/`. The Well: the newest set before 12-19 is on west (`/srv/backups`) and on east; a restore is `wiki/Well-Backups.md`'s procedure and is Stevie's word, not an agent's. ClickHouse: a part detached as broken is kept, never dropped; the log store can lose days without losing the Kingdom. Prometheus exits 137 on every stop and replays its WAL: slow, not broken. Go on with every phase that does not need that store.

**A2. A decoy page during the restore.** Compare east's counters with its journal (Step 24) before believing or dismissing it. The scrape-gap bug is fixed since 12-16, so a count with no journal line is real until shown otherwise.

**A3. West runs out of memory.** One heavy run at a time, always under Appendix C's limits. ssh has memory of its own and listens on 7375.

**A4. gpg is locked.** `--no-gpg-sign`, list the hashes in the hand-off, re-sign once he has cached the key, before the push.

**A5. A rollout to east fails.** It rolls itself back (`roll-east.sh` pattern). Before the next try, run the binary under the unit's restrictions with `systemd-run -p`; the gates do not cover a unit's `RestrictAddressFamilies` or `ProcSubset`.

**A6. A merge turned a rule red on west.** West's Prometheus reads its rules from the main checkout every 30 s: `git revert -m 1 <merge>` alone in its command is the rollback.

## APPENDIX B: THE REVIEWER'S BRIEF

A fresh agent, with no part in the code. Give it the commit range, not a conclusion.

> Review `<range>` in `/home/govan/tmp/unheaded` as a hostile reader. For each change: is the claim in its commit message true; does its test fail without the fix (weaken the fix and run the test); what input, clock, restart or missing file breaks it; does it widen what a service can read or who can call it. Run only package-level tests, under `systemd-run --user --scope -p MemoryMax=4G`; never the whole suite. Write findings to `<file>` as critical, high, medium or low, each with file and line and how to see it fail. Last line: `VERDICT: ready` or `VERDICT: not ready`.

## APPENDIX C: QUICK REFERENCE

**The heavy run** (V-SUITE, then `ci-local.sh`, then the meta-gate; about 45 minutes; one at a time):
```bash
systemd-run --user --scope --quiet -p MemoryHigh=6G -p MemoryMax=7G -p MemorySwapMax=1G -p CPUWeight=20 -p IOWeight=20 env V_DIR=$S ~/.local/state/unheaded/run-verify.sh $C $TAG; tail -30 $S/$TAG.out
```

**Allowed reds (the baseline of 2026-12-19):** gosec 27; `pkg/cartridge` as root; the meta-gate's `check-sbom-trend`. Since 2026-12-22 the meta-gate also reports `check-python-audit` and `check-tool-freshness` as failing on a clean tree until Step 78 is done (it then says "3 gate(s) did not bite"). Suite: 250 ok, 0 FAIL. A `FAIL` that passes alone three times with `-count=3` is a flake: name it and go on. `-count=N` reuses the metrics registry, so do not judge `pkg/httputil` by it.

**PromQL:** `. $T/q.sh; q '<query>'`. `check-prometheus-rules.sh` takes 8 minutes.

**Known noise:** `HostOOMKill` at every suite run (`pkg/sandbox`'s two deliberate kills; ruled "leave it"). The kernel prints the kills on tty1.

**Never:** push; change `~/tmp/west-hold.conf`; print a value from `/etc/unheaded`; `git add -A`; a credential or a MAC address in any file; a new outside module or tool without his yes.

---

*S-ROLL-CALL, forged 2026-12-22. 20 phases, 168 steps: 108 an agent can run, 60 that wait for Stevie's chair.*

## What the night of 2026-12-22 did (Lane U, unattended)

| Phase | Result |
|---|---|
| 3 | The start-time fix reviewed by a fresh reader: `VERDICT: ready`, six lows (`roll-call/start-time-review.md`). L1 (nothing pinned "read once") and L2 (no fallback when `/proc/stat` is readable without `btime`) fixed with tests. Recorded, not fixed: L3 a process started before chrony's step keeps a start time 6 h early for life; L4 `httputil.Instrument` counts after the handler returns and not in a defer, so a panicking handler is never counted; L5 the tests cannot tell `CLOCK_BOOTTIME` from `CLOCK_MONOTONIC` on a host that never suspends; L6 a stall between the two clock reads |
| 4 | Step 54's rule applied: the catalog has no state for a new, unattested control and no evidence kind that reads a series, so nothing was added. The three controls want three host probes (the reconcile's last result, certificate ends, key ages), which is new evidence and new open findings: Stevie's word |
| 5 | Merged `d32f9ff0d` (tree verified: suite 250 ok / 0 FAIL, `ci-local` at the 12-19 baseline, meta-gate naming only `check-sbom-trend` and `check-python-audit`): the ADR index recounted (162), `test-go-root.sh` rebuilds stale eBPF objects, a link to one item keeps its fragment across the issuer's login, oxlint 1.98.0 and pyyaml 6.0.5, the timeline entry, `west.nft` without 16666, and `compliance-evidence well findings`. Branch review `VERDICT: ready`, nine lows, four fixed (`roll-call/roll-call-review.md`). The first heavy run named two reds of the branch's own that `ci-local` does not run: `check-nosec-ratchet` (per file) and `gen-man`; fixed, run again |
| 5, not done | `transformers` CVE-2026-145808 (`check-python-audit` stays red): the flaw is in `transformers serve`, which nothing here runs; the pin is transitive in `raft/runtime/requirements.txt`, the lock of the live Zhen venv, so a bump means rebuilding that venv with a recall smoke test, and the accepted list may only shrink. His sitting |
| 6 | `roll-call/triage.md`: the 11 untriaged and the 8 overdue, each with a proposal. The register is unchanged by it |
| The Well | Found weeks behind the repository: `well sync` (dry run first) seeded 51 findings, 6 controls, 6 fixes and 1 profile and refreshed 19 controls; open findings 156 to 184, overdue 3 to 8, the repository's truth. Then `well findings` wrote the 116 rows whose triage differed, the 60 renewed acceptances among them; a second run finds 0. One divergence is left on purpose: `profile:lab-hardened` (profiles are the Well's) |
| 7 | Step 99 done (in the merge). Steps 95 to 97 (the pre-sitting reads) not run: they are best taken on the day of a sitting; the 12-11 re-verifications stand, with kernel 7.0.0-48, Docker's DNS through Pi-hole, sshd on 7375 and 17 timers as the known changes. Step 98 (the sealed branch) see `~/tmp/next.md` |
| Live | West: tyrin, wiki-server, syslog-relay, osv-poller, zhen-ui-front from `d32f9ff0d`; each scraped one publishes a start time equal to systemd's; listeners unchanged; 19/19. Rollback: `/var/backups/roll-call-2026-12/`, then restart the unit |

**Lessons for the next plan.** `ci-local` runs neither `check-nosec-ratchet` nor `gen-man`: a moved `#nosec` line or a changed `cmdline.Spec` text needs both before the heavy run. After any merge that changes `compliance/catalog/` or adds a register entry: `compliance-evidence well sync`; after a triage edit: `well findings` (`wiki/Security.md`). A reviewer is told to create its findings file first and is given a time box: the first one of the night wrote nothing in 95 minutes.

**Re-signed 2026-12-22.** Stevie cached gpg and the 17 unsigned commits of this night were re-signed (`scripts/resign-unpushed.py`, tree identical); the hashes in this plan are the new ones. Three records keep the old hash of the merge, `ac1210125` (now `d32f9ff0d`, the same tree): the version stamp of the five binaries rolled to west, the reason text of the 116 findings written to The Well, and `sealed.out`, which names the sealed branch's merge as `12ea92bec` (now `80ce7c0f8`).

## What the day of 2026-12-22 did (Lane U, on Stevie's second round of answers)

He cached gpg (the 17 commits re-signed), confirmed the 04:29Z login was his, and answered two rounds of four ("hit me with prompts needed for you to continue with unattended churn"). The Asks table above carries each answer.

| What | Result |
|---|---|
| Host fixes | West: `unheaded-baseline` and `/usr/share/unheaded/baseline/baseline.yaml` from develop (the agent's report is the repository's baseline again). East: `/etc/issue` without the OS name; `/etc/sudoers.d/10-secure-path` (no `/snap/bin`); honeypot and watch-sample on develop. Pi-hole: nine stale local records removed. `DISCOVERY_ADDR` on chaos-controller and trace-collector. Open findings 179 to 175, untriaged 11 to 7. Rollback copies: `/var/backups/roll-call-2026-12/` on each host |
| Found: the dashboard was not ready for 8.5 hours after the restore | One failed ping while Postgres recovered, no retry: `/ready` 503, health persistence off, `ErrorBudgetBurn` `dashboard-errors`. Restarted 13:30Z. Fixed on the branch: the Well is waited for. Step 22a above is the check the restore lacked |
| Register | FND-001 closed on the drill evidence, FND-011 closed (both CVEs fixed in 7.0.0-31.31; `pro fix` reports resolved on both hosts) |
| S-KEY-GATE F6 | A key removed on the host is gone at the next login with no SIGHUP; a reset is counted across a restart (`mfa-resets.json` in the issuer's state directory). The "Add a security key" window says the steps and where the code comes from; never seen in a real browser yet |
| S-FEDERATE F6 | A federated account is bound to the issuer of its first login and refused under another. **Migration 073** (`identity.users.issuer`): apply it before the next issuer rollout; not applied to the live Well |
| S-CNSA-NOW Step 154 | `UH-PKI-01`, `UH-PKI-02` (west and east) and `UH-PQC-04` (west) on three host probes. `UH-PQC-04` reads the daily reconcile's verdict, which is narrower than the step's wording. `UH-PKI-02` fails on west today: the WireGuard pre-shared key is 56 days old against 8 (sitting 6) |
| Reviews | Review 1: not ready, two mediums of one cause (a refused users file was never read again, so a removed key kept working) and 17 lows. Review 2 of the fix: `VERDICT: ready`, ten lows, four fixed. Both in `~/.local/state/unheaded/roll-call/` |
| Not done | `transformers`: every fixed release needs `huggingface-hub` 2.x and with it `httpx2`, a package that is not in the dependency baseline: his yes is needed. There is no venv to rebuild (retired 12-07; the Zhen app runs nowhere). No alert rule reads `unheaded_auth_users_file_refused` yet |
| The comb he asked for instead of a staging promotion | `~/.local/state/unheaded/roll-call/comb.md`: 17 things decided and built that have never run for him, the Kanban board unfed since 11-11, east's dashboard not ready since at least 12-12, Zhen's web UI with no app behind it, 30 index rows that contradict the code |

**Lessons.** Build anything that goes under a unit with `NoExecPaths=/` with `CGO_ENABLED=0` (`scripts/build-binaries.sh` does): `honeypot check` passes from a shell and the unit dies at exec. After a restore, sweep `/ready`: a healthy container and an up target said nothing about a dashboard that had given up on the Well. Two agents on one package each add the same test helper: build and vet the merge before trusting it. `date -u` before writing a time into a record: three of mine were three hours off.

## What the third and fourth rounds did (2026-12-22 to 2026-12-24)

Stevie's answers: three rounds on 2026-12-22 evening, a fourth on 2026-12-24. Five agent branches, four of them independently reviewed (reports and reviews in `~/.local/state/unheaded/roll-call/rc3-*`), merged as `d272b3667`: suite 252 ok, 0 FAIL, gosec 27, `check-python-audit` green again, reds left: `pkg/cartridge` as root, `check-sbom-trend`.

| Item | Outcome |
|---|---|
| Hugging Face packages | Removed; the Zhen app's memory match is Postgres full-text; the runtime lock went from 65 names to 15 |
| Dashboard | Live on west and east: `/api/v1/topology`, the crypto tile and board (ADR-160), energy per LLM request (ADR-120, migration 074). East says `DASHBOARD_WOTAN=absent` and is ready for the first time since 12-12 |
| Issuer and dashboard of the day before | Rolled 2026-12-22 with migration 073 |
| Tyrin (ADR-113) | Live: the gate reads the Well, signed export (key made), audit rows (migration 075, 39 backfilled), VEX. Warn-only |
| Hop checks (ADR-125), wire compliance (ADR-127) | First runs on a host, in lab namespaces; both ADRs have the numbers |
| Cartridges on 7.0 (ADR-108) | Dropped for now (Stevie, 2026-12-24); the hold of 2026-12-07 stays |
| Zhen | The web chat is installed, off at boot. The overnight worker is on, local model only, 01:00 to 07:00 America/Chicago; it needs a card handed over |
| Pi-hole | `pihole/dns` and `pihole/ftl` in the log store; `lxc.west` gone; the container's own journal still does not arrive |
| Issuer's users file | `AuthUsersFileRefused`, loaded |
| Paper | ADR index, zhend's status, the MAC redaction, the ADR-038 hook (installed on his checkout) |
| Kanban | Fed again (97 cards); the 54 `done` cards checked, 40 changed on his word |

**What the reviews caught before anything was installed.** Tyrin's new binary opened the key directory, which is 0711, and would not have started on a host. Migration 075's functions left `pg_temp` out of their path. A question with a lone surrogate was a 500 in the Zhen app. The Zhen front held the issuer's lockout at 10 and 25 since 12-07, when it became 12 and 30: the test that should have said so looked for names that no longer existed.

**Lessons.** Per-package tests are not the suite: the first whole run found two repository-wide policy tests, two gosec findings and two stale inventories. `docker` needs no sudo on west, so a test that dials `localhost:5432` or runs `docker exec unheaded-postgres` reaches the live Well; two agents' tests did (nothing read or written). West runs on UTC: a timer meant for the night needs a zone. A helper that polls for a running unit misses one that ends at once.

## What the fifth round did (2026-12-24, on Stevie's word)

| Item | Result |
|---|---|
| Sessions in the Well for Tyrin and the Zhen web UI (ADR-114 N5) | Migration 076; live on west 17:23Z to 17:31Z, proven with a temporary account at each front (ADR-114, note of 2026-12-24). The review found that a half-set host would have run every person's call as the front itself: zhen-agentd now refuses a service that names a person unless it is a named front, and the front logs nobody in until the daemon confirms |
| Zhen runs only an approved runbook (ADR-024) | `champion.RunbookApproval`, asked by the Champion and the scheduler; live on west 17:28Z. A job whose runbook is not approved is held and listed with the reason. Hand runs and platform timers are as before (`--require-approved` is set nowhere) |
| Runbook review | `docs/runbooks/RUNBOOK-REVIEW-2026-12-24.md`: 102 read; 14 to approve as they are, 65 to fix first, 16 to retire, 7 his call; twelve questions. No runbook changed |
| eBPF library upgrade | Not done, on his word: the newer lines need crates the repository does not have (ADR-065, addendum) |
| Alert mailer | `/metrics` no longer waits for a mail in flight; live on west 17:26Z |
| Pi-hole's journal | Arrives since 06:40Z (`deploy/pihole/apparmor-local-rsyslogd`) |
| PostgreSQL 18 | Steps 154 and 155 above |
| The Zhen chat in Go (ADR-032) | `S-ZHEN-GO`, in work |
| Plans, not to be run before the freeze lifts for each | `S-MONITOR-MONITORS` (ADR-116), `S-TRACE-GRANT` (ADR-155), `S-ADMIN-PAGE` (ADR-139) |

Whole run on `2cf695940`: suite 252 ok, 0 FAIL; reds as known (gosec 27, `pkg/cartridge` as root, `check-sbom-trend`). Rollback copies: `/var/backups/round5-2026-12/`, `/var/backups/unheaded-env/`, image tag `unheaded/alert-mailer:pre-round5`, pre-batch `/srv/backups/unheaded-well/pre-batch-20261224T172304Z`.
