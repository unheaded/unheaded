<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-LOG-VIEWER BATTLE PLAN: 8 Phases, 78 Steps

**Date**: 2026-12-11
**Status**: done 2026-12-16 but Step 76 (Stevie looks at the page). Step 67 was not run apart: the merge's tree is the one Step 64 verified.
**Sprint**: S-LOG-VIEWER. ADR-164: the log viewer reads the log store; its live tail polls it, lives as long as the page and says what it is doing. Queued fix 4 of 2026-12-11.
**Prerequisite**: develop clean; the stack up for Phases 0 and 7; ADR-164's G1 to G4 ruled or taken on its recommendations.
**Target**:
- `/api/v1/logs` and `/ws/logs` answer rows from ClickHouse `unheaded_logs.logs` through a read-only user, every value a query parameter, every read bounded.
- The stream stays open past 30 s, sends a byte at once and a keepalive every 15 s.
- The page never sits at "connecting": it says what the server did, and falls back to reloading.
- Only admin and operator read logs.
- The dead ring buffer is gone. Live on west.
**Estimated duration**: 8 to 10 hours, unattended but for G1 to G4 and Step 2.
**Agent strategy**: one coordinator on `feat/log-viewer` in its own worktree; one fresh reviewer.
**Commit cadence**: at every exit gate and every 5 steps; signed or `--no-gpg-sign`; files by name; never pushed.

## Decisions taken unless Stevie says otherwise

| # | Taken | Why |
|---|---|---|
| G1 | the log store, through an interface | all hosts' logs, 90 days; ADR-151 can swap the backend |
| G2 | read-only ClickHouse user `dashboard_logs` | least privilege |
| G3 | the live tail polls every 2 s | no new path |
| G4 | admin and operator only | logs carry usernames and addresses |

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes west · [TEST] written first, seen red · [STEVIE]

```
R=/home/govan/tmp/unheaded
W=/home/govan/tmp/wt/log-viewer
S=/home/govan/.local/state/unheaded/log-viewer
DB=cmd/dashboard-backend
```

---

## PHASE 0: WHAT STEVIE SAW, AND THE BASELINE (Steps 1-10)

- [x] **Step 1** [B]: `cd $R && git status --short && mkdir -p $S && git worktree add -b feat/log-viewer $W develop`
- [ ] **Step 2** [STEVIE] ~5m: the page in his browser, the developer tools' Network tab, filter `logs`. Which address and port the page is on; the protocol column (h2 or http/1.1); the `/ws/logs` row's status (pending, 200, 401); how many other requests are pending. Write it to `$S/browser.txt`. Not available → go on; Step 52's watchdog covers every case. *(Not done: Stevie was away; the page covers every case.)*
- [x] **Step 3** [B] ~5m: `~/.local/state/unheaded/loose-ends/logs-probe.sh` again (the throwaway login, `/api/v1/logs`, 35 s of `/ws/logs`), to `$S/probe.before`. If Step 2 named another front (Traefik on 21080/21443, haproxy), run the probe through it too: `logs-probe.sh https://<front>`.
- [x] **Step 4** [V]: `$S/probe.before`: the stream cut at 30 s (the `WriteTimeout`) and 0 events, as ADR-164 says. A front that holds the headers shows `headers after` well above 0.
- [x] **Step 5** [B] ~20m: baseline V-SUITE and V-GATES (`TAG=baseline`).
- [x] **Step 6** [S][R] ~10m: ClickHouse as it runs: `sudo docker exec unheaded-clickhouse clickhouse-client --user unheaded --password "$CLICKHOUSE_PASSWORD" -q "SELECT count(), min(timestamp), max(timestamp) FROM unheaded_logs.logs"`, the password inside the container only. Also the columns: `DESCRIBE unheaded_logs.logs`. Write both to `$S/store.txt`.
- [x] **Step 7** [R] ~10m: how ClickHouse users are made today (`docker-compose.yml`, the users.d tmpfs, the entrypoint); `config/clickhouse/*.xml`; how the schema job runs (`clickhouse-schema`).
- [x] **Step 8** [R] ~10m: `$DB/internal/logs/*.go`, `$DB/static/js/log-viewer.js`, `logs.html`, the jstest files `logs.cjs`, `log_escape.cjs` and `logged_out.cjs`.
- [x] **Step 9** [B] ~2m: the read the page will make, timed: the last hour, limit 500, newest first, as `unheaded`. Write the time to `$S/store.txt`; at most 1 s expected.
- [x] **Step 10** [V]: **PHASE 0 EXIT GATE**: `$S/probe.before`, `$S/store.txt` and the baseline recorded.

## PHASE 1: THE STREAM LIVES (Steps 11-20)

- [x] **Step 11** [TEST] ~25m: `$DB/internal/logs/stream_test.go` against a real `http.Server` with `WriteTimeout` 1 s:
  - the stream stays open past 3 s;
  - the first bytes arrive within 100 ms and are `: open`;
  - a keepalive comes every interval (key `DASHBOARD_LOG_KEEPALIVE`, default 15 s, 200 ms in the test);
  - `retry: 5000` is sent;
  - another route on the same server still times out at 1 s.
- [x] **Step 12** [B][V]: red (cut at 1 s; no `: open`).
- [x] **Step 13** [W] ~25m: `http.NewResponseController(w).SetWriteDeadline(time.Time{})` at the start of the stream (an error → 500, logged); the `: open` and `retry` lines; the keepalive from the key.
- [x] **Step 14** [B][V]: green with `-race`.
- [x] **Step 15** [B][V]: a mutant without the deadline lift → red.
- [x] **Step 16** [TEST] ~10m: every middleware in the dashboard's chain still passes `http.ResponseController` through: the `statusRecorder` has `Unwrap()` (`pkg/httputil/middleware.go`). If not, it gains it, with its test.
- [x] **Step 17** [B][V]: green.
- [x] **Step 18** [B]: gofmt, vet, `check-http-timeouts.sh` (the server keeps its `ReadHeaderTimeout`).
- [x] **Step 19** [C]: commit.
- [x] **Step 20** [V]: **PHASE 1 EXIT GATE**.

## PHASE 2: THE READER (Steps 21-36)

- [x] **Step 21** [TEST] ~40m: `$DB/internal/logsource/clickhouse_test.go`, against an `httptest` server that plays ClickHouse's HTTP interface and records each request:
  1. every value (service, level, search, from, to, limit) travels as a query parameter (`param_*`), and the SQL text never contains the value;
  2. the time range defaults to the last hour and is refused past 7 days;
  3. `LIMIT` is at most 1,000;
  4. `max_execution_time=5` and `readonly=1` are on every request;
  5. the answer is decoded from `JSONEachRow` with a body cap (8 MiB);
  6. a 500 from ClickHouse becomes an error naming no SQL and no credential;
  7. `Since(cursor)` returns rows after the cursor (`timestamp`, then `entry`), oldest first, at most N.
- [x] **Step 22** [B][V]: red.
- [x] **Step 23** [W] ~80m: `$DB/internal/logsource`: `type Source interface { Query(ctx, Filter) ([]Entry, error); Since(ctx, Cursor, Filter, n int) ([]Entry, Cursor, error) }`, and `ClickHouse` over its HTTP port on `observe` with TLS if ClickHouse serves it (Step 7), else the network is the boundary and the ADR says so. Settings: `DASHBOARD_LOGS_URL`, `DASHBOARD_LOGS_USER`, `DASHBOARD_LOGS_PASSWORD` (from `.env`, no default), validated at start.
- [x] **Step 24** [B][V]: green with `-race`.
- [x] **Step 25** [B][V] ~10m: mutants: a value formatted into the SQL; no `readonly`; no body cap → each red. `$S/reader-mutants.txt`.
- [x] **Step 26** [TEST] ~15m: `FuzzFilter`: any filter from the page's query string either is refused or produces a request whose SQL text is one of the fixed statements.
- [x] **Step 27** [B][V]: 60 s fuzz, no crasher.
- [x] **Step 28** [W] ~20m: `/api/v1/logs` and `/ws/logs` read the source. The stream's loop calls `Since` every `DASHBOARD_LOG_TAIL_INTERVAL` (2 s), at most 200 rows a poll, and sends each as an event.
- [x] **Step 29** [TEST] ~20m: the handlers with a fake source: history, live rows in order, a failing source → an `event: error` with "log store not answering" (the page shows it), the stream kept open, and a retry at the next poll.
- [x] **Step 30** [B][V]: green.
- [x] **Step 31** [W] ~10m: G4. Both routes need admin or operator (`pkg/auth` RBAC on the dashboard's chain); an observer gets 403 with "logs are for admin and operator (ADR-164)".
- [x] **Step 32** [TEST]: observer 403, operator 200, no login 401.
- [x] **Step 33** [W] ~10m: remove the ring buffer and `StartBroadcastLoop` from the dashboard, with their tests (`git grep` that nothing else uses them).
- [x] **Step 34** [B][V]: `go build ./... && go test -race ./$DB/...`; netip, gosec and nosec ratchets.
- [x] **Step 35** [C]: commit.
- [x] **Step 36** [V]: **PHASE 2 EXIT GATE**: Steps 24, 25, 27, 30, 32 and 34 hold.

## PHASE 3: THE CLICKHOUSE USER (Steps 37-46)

- [x] **Step 37** [W] ~25m: the user as configuration, the way Step 7 found users are made:
  - `dashboard_logs` with its password from `CLICKHOUSE_DASHBOARD_LOGS_PASSWORD`;
  - a profile with `readonly = 1`, `max_execution_time = 5`, `max_result_rows = 1000`, `max_memory_usage` = 256 MiB;
  - `GRANT SELECT ON unheaded_logs.logs`, nothing else.
- [x] **Step 38** [TEST] ~20m: the throwaway ClickHouse test the repo already has for its schema (`scripts/` grep `clickhouse` test): as `dashboard_logs`, `SELECT` on the table works; `INSERT`, `ALTER`, `SELECT` on `system.users` and a query over the memory cap are refused.
- [x] **Step 39** [B][V]: green (a container gate: run it where the others run).
- [x] **Step 40** [W] ~10m: compose: `dashboard-backend` gets `DASHBOARD_LOGS_URL` (ClickHouse on `observe`), `DASHBOARD_LOGS_USER`, and `DASHBOARD_LOGS_PASSWORD: "${CLICKHOUSE_DASHBOARD_LOGS_PASSWORD:-}"`. Empty means the page says "the log store is not configured", not an error loop.
- [x] **Step 41** [B][V]: the compose gates (`check-compose-secrets.sh` sees no literal); `docker compose config` renders.
- [x] **Step 42** [W] ~5m: `db/.env.example` (or ClickHouse's example env): the new key, with one sentence.
- [x] **Step 43** [W] ~15m: `wiki/Log-Aggregation.md`: the viewer reads the store; the user, its limits and who may read; the keys; Wotan's `logs.*` is published and not read by the viewer.
- [x] **Step 44** [B][V]: the wiki link test.
- [x] **Step 45** [C]: commit.
- [x] **Step 46** [V]: **PHASE 3 EXIT GATE**: Steps 39 and 41 hold.

## PHASE 4: THE PAGE (Steps 47-58)

- [x] **Step 47** [W] ~5m: `logs.html`: the status spans start empty; the script sets "connecting".
- [x] **Step 48** [TEST] ~40m: `jstest/logs_stream.cjs` with a fake `EventSource` and fake timers:
  - connect sets "connecting", and `open` sets "streaming";
  - no `open` in 10 s → "no answer from the server (a proxy may be buffering)", the `EventSource` closed, and `/api/v1/logs` reloaded every 10 s with "reloading every 10 s" shown;
  - an `event: error` from the server shows its text and keeps the stream;
  - a 401 shows "logged out" and stops retrying until a login;
  - a 403 shows the G4 sentence;
  - "not configured" shows its text;
  - entries render through `textContent` (the existing `log_escape.cjs` still passes).
- [x] **Step 49** [B][V]: red.
- [x] **Step 50** [W] ~60m: `log-viewer.js` to the test. The status texts live in one table; the watchdog's 10 s is a constant at the top.
- [x] **Step 51** [B][V]: green; `logs.cjs`, `logged_out.cjs` and `log_escape.cjs` too.
- [x] **Step 52** [B][V]: `scripts/check-js-lint.sh`.
- [x] **Step 53** [R]: the CSP still holds (`connect-src 'self'`); no inline script added.
- [x] **Step 54** [W] ~10m: the filters send what the reader takes (the time range select maps to `from`, the search box to `q`). Unknown values are not sent.
- [x] **Step 55** [B][V]: jstest again.
- [x] **Step 56** [C]: commit.
- [x] **Step 57** [D] ~20m: the 401 cannot be told from a network error by `EventSource` (it only fires `error`) → after an `error`, a `fetch('/auth/me')` decides between "logged out" and "disconnected"; a test case for each.
- [x] **Step 58** [V]: **PHASE 4 EXIT GATE**.

## PHASE 5: GATES AND REVIEW (Steps 59-65)

- [x] **Step 59** [B] ~45m: develop in; V-SUITE and V-GATES (`TAG=pre-review`), with the container gates.
- [x] **Step 60** [V]: nothing new red.
- [x] **Step 61** [B] ~40m: one fresh reviewer (Appendix B) → `$S/review.md`.
- [x] **Step 62** [D]: fix medium and above with tests; low under 15 minutes.
- [x] **Step 63** [B]: a second reviewer if anything was high; the last record ends `VERDICT: ready`.
- [x] **Step 64** [B] ~45m: `TAG=final` suite, gates and `FuzzFilter` 60 s.
- [x] **Step 65** [V]: **PHASE 5 EXIT GATE**.

## PHASE 6: MERGE (Steps 66-69)

- [x] **Step 66** [C]: **MERGE** alone: `cd $R && test -z "$(git status --short --untracked-files=no)" && git merge --no-ff -S -q feat/log-viewer -m 'Merge feat/log-viewer: the log viewer reads the log store (ADR-164)'`
- [x] **Step 67** [B] ~45m: a clean detached worktree at develop: suite and gates (`TAG=after-merge`).
- [x] **Step 68** [V]: nothing new red; red twice → revert, `[STUCK]`.
- [x] **Step 69** [V]: **PHASE 6 EXIT GATE**: branch and worktrees removed.

## PHASE 7: LIVE (Steps 70-78)

- [x] **Step 70** [S][LIVE]: `scripts/monitoring/maintenance.sh 45m "S-LOG-VIEWER"`; `planned-stop.sh clickhouse 45m` (ClickHouse may restart for its user).
- [x] **Step 71** [S][LIVE] ~3m: `CLICKHOUSE_DASHBOARD_LOGS_PASSWORD` made and stored unseen (S-LOOSE-ENDS Step 61's loop).
- [x] **Step 72** [S][LIVE] ~10m: ClickHouse's users file as Step 37 made it, the way the stack installs it (a restart of `unheaded-clickhouse` if users.d is read at start only). Rollback tag on its image is not needed (same image); back up the users file first. **Rollback:** the backup, restart.
- [x] **Step 73** [S][V] ~3m: as `dashboard_logs`: `SELECT count() FROM unheaded_logs.logs WHERE timestamp > now() - INTERVAL 1 HOUR` works; `INSERT` refused.
- [x] **Step 74** [S][LIVE] ~8m: the dashboard image, as S-FLOW-NAMES Step 85 (rollback tag `:pre-log-viewer`).
- [x] **Step 75** [V] ~5m: `logs-probe.sh` again (with an operator probe user: change `--roles observer` to `operator` in a copy) → `$S/probe.after`: history rows; the stream open past 35 s; `: open` within 100 ms; events arriving. With an observer: 403.
- [ ] **Step 76** [STEVIE]: the page in his browser: "streaming", rows arriving, search and filters.
- [x] **Step 77** [W][C]: ADR-164 "Built", the index row, `~/tmp/next.md`, this plan's boxes; commit.
- [x] **Step 78** [V]: **PLAN EXIT**: `git status --short` shows only `?? demos/doom/`; the silence ended.

---

## APPENDIX A: EMERGENCY PROCEDURES

- **A1. ClickHouse does not come back after the users change.** Restore the users file, restart; Vector's disk buffer holds the logs meanwhile (`when_full: block`), nothing is lost.
- **A2. The page loads the store.** Lower `max_result_rows` and the tail's rows a poll; the reader's caps hold per request.

## APPENDIX B: THE REVIEWER'S BRIEF

> You are reviewing code you did not write. Repository `/home/govan/tmp/wt/log-viewer`, branch `feat/log-viewer`. Read ADR-164, then `git diff develop...HEAD`. Change nothing in the tree. Try:
> - to get SQL of your own into ClickHouse through any filter;
> - to read logs as an observer or without a login;
> - to make one request read without bound or hold a stream that never ends server-side after the client left;
> - to get markup from a log line into the page;
> - to make the `dashboard_logs` user write.
>
> Weaken each check in a copy (`go test -overlay` from a scratch directory) and see whether a test goes red. Wrap `go test` in `systemd-run --user --scope -p MemoryMax=6G`; no sudo. Write `/home/govan/.local/state/unheaded/log-viewer/review.md`: method in five lines; a table `id | severity | file:line | what an attacker does | fix`; the last line exactly `VERDICT: ready` or `VERDICT: not ready`.

---

*S-LOG-VIEWER Battle Plan, forged 2026-12-11*
