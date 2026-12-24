# The PostgreSQL 18 window: the short plan (S-ROLL-CALL Steps 154 and 155)

Written 2026-12-24 for Stevie's reading before the window (S-ROLL-CALL Phase 17, sitting 8; S-CNSA-NOW sitting item 6; FND-015). The window itself is Step 156 and is his. The steps are `runbooks/data/well-pg18-upgrade.yaml`; this page says what they do, how long the Well is down, the undo, what was proven today, and what in the runbook no longer matches west.

## What changes

The Well moves from PostgreSQL 16.15 to 18.6 so its TLS can negotiate a hybrid post-quantum key exchange (16 offers one curve, P-256). The data moves by dump and restore into a new volume; the PostgreSQL 16 volume is never written and stays as the rollback.

## Proven today (nothing live touched)

| Check | Result |
|---|---|
| Step 154: `scripts/well/restore-drill.sh --image postgres:18-alpine` (18.3, the image already on west) on the nightly set `2026-12-24/well-033944Z` | PASS: 4 databases, 76 tables, 824,498 rows equal the set's counts; restore 50 s |
| The runbook's own proof, `scripts/well/test-pq-groups.sh`, on `postgres:18.6-alpine` at the pinned digest (throwaway `qa-pg18-*` containers: 16 classical, 18 hybrid, a full set from 16 restored on 18 and into a new volume, ledger, rows over hybrid TLS) | PASS, 27 checks, 0 failed (second run; the first timed out under load, see the table below); it left no container or volume behind |

The Well holds 569 MB in four databases. The nightly platform set leaves `unheaded_zhen` to Zhen's own set, so the window takes its own set of every database (the runbook's `final-backup`).

## The steps, in the runbook's order

1. Automatic, nothing live: pull the pinned image, the proof above, `well-migrate check`.
2. `ledger-status`: nothing pending but 063 (pending on west by decision; the runbook's "exit 0" will not hold as written, see below).
3. `silence-alerts` (60 minutes), then `freeze-writers`: stop every client of the Well and confirm with the step's query that none is left.
4. `final-backup`: the nightly set and its copy to east, then a set of every database in `pre-pg18-<time>`.
5. `drill-on-18` in a throwaway, then `restore-into-new-volume` (`unheaded-dev_postgres18-data`; refuses a volume that exists).
6. `stop-pg16`. **The Well is down from here.**
7. `config-commit`: image, the new volume and mount, the `conf.d` include, every other `postgres:16.15-alpine` pin.
8. `start-pg18`, `role-passwords` (a set carries no password hashes), `verify-hybrid-live`, `verify-ledger-and-schema`.
9. `thaw`: the clients back, the silence ended. **Last point where the undo loses nothing.**
10. `backup-and-drill-on-18`. `retire-pg16` only after 14 nightly sets and one Sunday drill on 18.

## How long

- Writers are stopped from step 3 to step 9: one backup, one throwaway restore, one restore into the volume, the config commit, the start and the checks. With today's 50 s restore and an 11 s nightly backup, 15 to 20 minutes if the config commit is ready beforehand, longer if it is written in the window.
- The Well itself is down from step 6 to step 8: a few minutes.
- The whole sitting with reading and checks: about an hour.

## The undo

Any failure after `stop-pg16`: stop postgres, revert the config commit, start postgres and the clients, end the silence (`back-to-pg16` in the runbook). The old volume was never written, so the Well is as it was at the freeze, passwords included. After the thaw, rows written on 18 would have to be carried back by hand, so the checks of step 8 are the gate.

## Where the runbook no longer matches west

The runbook is sealed by Stevie's key, so nothing here was changed in it. Each line needs his edit and seal, or his word to work around it on the day.

| Runbook | West today (2026-12-24) | What to do |
|---|---|---|
| `freeze-writers` and `thaw` name `dashboard-backend kanban-app timeguru auth` | Clients seen in `pg_stat_activity`: dashboard-backend (three roles), kanban-app and logstore-writer in compose; on the host huginn, wiki-server and zhen-agentd; at times Tyrin, the Zhen chat when started, the overnight worker, chaos-controller, sword, the backup and retention timers | Stop the host units as well (`huginn`, `unheaded-wiki-server`, `unheaded-tyrin`, `zhen-agentd`, the night timers); the step's query stays the authority: it must print nothing. Start them again at the thaw |
| `ledger-status`: "exit status 0: nothing pending" | 063 is pending on west on purpose (`wiki/The-Well.md`) | Expect exactly that one line; any other pending migration goes in first |
| `verify-hybrid-live` expects `X25519MLKEM768` | The branch `feat/cnsa-now-sealed-edits` changes this runbook by one line for the 1024 hybrid (ADR-159); it waits for the seal of sitting 1 | Sitting 1 before this window, as the plan orders them |
| `config-commit` is written in the window | It can be prepared and verified on a branch beforehand (`scripts/check-image-tags.sh`, `scripts/well/test-config.sh postgres:18.6-alpine`), which is most of the downtime | On his word I prepare the branch; he merges it in the window |
| The image on west tagged `postgres:18-alpine` is 18.3 | The runbook pins `postgres:18.6-alpine` by digest | Nothing: the pinned one is pulled by the first step and was used by today's proof |
| `wait_ready` in `test-pq-groups.sh` allows 120 s for a server to bootstrap | Under a load of 9 the first run today gave "PG 16 did not start"; the rerun on a quieter machine passed | Run the proof with nothing heavy beside it |

## Still his before the window

- Q12: before or after S-LOG-WEEK-2 (recommended: before; the week must not see the Well restart).
- A night with no backup being moved, and the 60-minute silence.
- Sitting 1 first (the seal, and the 1024 hybrid line).
