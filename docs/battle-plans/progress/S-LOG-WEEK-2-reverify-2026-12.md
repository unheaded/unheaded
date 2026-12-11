<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-LOG-WEEK-2: re-verification of 2026-12-11

Plan: `docs/battle-plans/S-LOG-WEEK-2-battle-plan.md` (written 2026-11-17). Re-verified by S-LOOSE-ENDS Phase 5 (Steps 103-109) on 2026-12-11 between 15:28Z and 16:10Z, against develop `d6fb19b8`, with the stack up (17 containers). Read only: no store was written, no unit installed, no container stopped. The one query sent to the Well is a size and date read of `log_events`. Raw output: `~/.local/state/unheaded/loose-ends/lw2-preflight.txt` on west.

## For the sitting

**When the week can start.** It can start only after plan 4's sitting A (S-WEST-GROUND Phases 4 and 5): Step 42 wants the Postgres volume on the NVMe, and today it is on `sdb`. Decision pack row 47 removes the wait for plan 4's reboot, but not the wait for the move. In order:
1. plan 4 sitting A;
2. this plan's Phase 2 (20 min, read only; Step 44 asks him one question, below);
3. Phase 3's 24 h baseline with the writer stopped;
4. Phase 4's start;
5. seven days with one timed reading a day;
6. the close.

**What must not happen during the week** (rule 16 of the 2026-11-15 series, which this plan carries; it starts at the baseline):
- nothing restarts or burdens Vector, ClickHouse or Postgres;
- nothing stops the stack;
- no walk of `/var` or of Docker's data;
- no change to ClickHouse's or Vector's settings.

A reboot moves the week's end (row 47). West was stopped three times in the week of 2026-12-04 and rebooted on 12-10 and 12-11, so plan the week for a stretch with no shutdown planned. The kanban card work of pack rows 34 and 58 changes the table the Well's latency probe reads (10% bar): do it before the baseline or after the close.

**His word is wanted twice:**
1. **Step 44:** plan 2's W-30 missed one bar (Postgres I/O pressure 20.9% of before, bar 20%; better than before, so it was not rolled back). The step says the week starts only on his word.
2. **Step 87:** the verdict (pack row 12: ClickHouse stays unless Postgres passes all five tests; if it passes all five, stop and ask).

The rulings LW1 to LW5 are on record (2026-11-17: A, C, A, A, A).

**What an agent may run before he sits down:** Phase 2's reads (Steps 39 to 45) at any time. `scripts/well/test-logstore-budget.sh` already passes in `scripts/ci-local.sh` (today's run, "log store reading budget (throwaway Well)").

## Assumptions against today

| # | Assumption (plan) | Command | 2026-12-11 | |
|---|---|---|---|---|
| 1 | Week 1 is closed and Stevie answered Step 284 (Steps 2-5) | the TSV's last line; `grep "Step 284"` | Closing reading 2026-11-17T18:57Z (file unchanged since 11-17 19:07). "Step 284: Stevie's verdict (2026-11-18, about 00:30Z)" in S-E1-LIVE's progress | holds |
| 2 | LW1 to LW5 asked in Steps 8-12 | the progress file's "Rulings" | ruled 2026-11-17: A, C, A, A, A | holds (Steps 8-12 ask nothing) |
| 3 | Phase 1: the instrument and the reckoner, in a worktree | `scripts/test-logstore-measure.sh`; `pytest tests/scripts/test_logstore_reckon.py` | Done and merged into develop (`sprint/s-log-week-2` is in develop). 47 passed, 0 failed; 16 passed | changed: Phase 1 is done |
| 4 | The container test `scripts/well/test-logstore-budget.sh` waits for a coordinator | today's `scripts/ci-local.sh` | PASS on develop and on `feat/key-gate` | changed: done |
| 5 | The meta-gate cannot run on develop (`well/batch-apply` unclassified) | `scripts/check-gates-can-fail.sh --quick` | Runs to the end on develop (S-HOMECOMING's gates, 2026-12-11); only the three known items are not green | changed: fixed |
| 6 | The user timer is not installed (Step 54 installs it) | `systemctl --user list-timers --all`; `~/.config/systemd/user` | absent | holds |
| 7 | Step 41: Vector's ClickHouse sink batches at 30 s | `config/vector/vector.yaml` | `batch: timeout_secs: 30` in the `clickhouse` sink; plan 2 records it live since 2026-11-21 19:20:48Z | holds |
| 8 | Step 41: Postgres and ClickHouse both at 2 GiB and 1.0 CPU | `docker inspect` | both `2147483648 1000000000`. Postgres since 2026-11-21 19:24:44Z | holds |
| 9 | Step 42: the Postgres volume on the NVMe | `findmnt -T <mountpoint>` | on `/dev/sdb`: plan 4's Phase 5 has not run | holds (the step stops until sitting A) |
| 10 | Step 40: three lines, the third plan 4's "new layout since" | Step 39's `grep` | plan 2's two lines are there; plan 4 has no "new layout" line | holds (waits for sitting A) |
| 11 | Step 43: plan 2's 24 h afters for W-28 and W-30 | Step 43's `grep` | W-28 met on all three bars; W-30 met on three, missed one (I/O pressure 20.9%, bar 20%) | holds (Step 44 asks him, as written) |
| 12 | Step 45: at least 12 GB free on the Postgres volume | `sudo df -B1G` | 1,311 GB free on `sdb` today. After the move, the 32 GiB volume is what Step 45 must read | holds |
| 13 | G8 and LW3: the copy holds week 1's rows and nears the 4 GiB ceiling about 2026-11-22 | size and dates of `log_events` | 638 MB in 16 daily partitions, 2026-11-28 to today. Migration 048's 14 days now drop old partitions, so week 1's rows are already gone and the ceiling is far off. Truncating (LW3 A) deletes about two weeks of copied rows; ClickHouse keeps every row for 90 days | changed: Step 10's cost note amended |
| 14 | G6 and the coordinator's item 4: VictoriaMetrics holds Vector's three series | the plan's `count by (__name__)` query | all three present | holds |
| 15 | The coordinator's item 5: the Well's backup at 03:30 plus jitter; three more backups in the night | `systemctl list-timers` | Well 03:46, Zhen 04:02, ClickHouse 04:19, VictoriaMetrics 04:45 next (today's) | holds |
| 16 | Versions the plan runs against | `docker inspect` | Postgres `16.15-alpine`; ClickHouse `24.12.6.70` (pinned by digest); Vector `0.43.1-debian` (pinned by digest); the writer built from the tree. The plan pins none itself | holds |
| 17 | Plan 4's reboot past before the week (Step 40, Prerequisite) | pack row 47 | Not needed: the week starts without it; a reboot inside the week moves its end | holds (already amended on Step 40) |
| 18 | ADR-151 (accepted 2026-11-18, after this plan): the writer becomes the Postgres driver | ADR-151 | The rider's `pg_trgm` and two indexes are made by hand on the live Well, outside the migration ledger; read Step 89's "DROP TABLE and the removal of the writer" with ADR-151 | holds (noted in the progress file's list, item 8) |

## Scripts the plan calls

Step 107's check, 2026-12-11: every script exists and parses. The check reports two false hits. `scripts/test_logstore_reckon.py` is `tests/scripts/test_logstore_reckon.py`, matched inside the longer path. `scripts/check-live-paths.sh` never existed; the progress file says so (Steps 33-34), and the live-path inventory is the meta-gate row `live-path-inventory`.
