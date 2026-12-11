<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-164: The log viewer reads the log store, and its live tail says what it is doing

**Status:** Proposed. Stevie's queued fix of 2026-12-11 (ADR and battle plan asked for); plan `docs/battle-plans/S-LOG-VIEWER-battle-plan.md`; nothing is built.
**Date:** 2026-12-11
**Grounded on:** `develop` at `d1a069be`; a logged-in probe of the live dashboard on west, 2026-12-11 17:22Z (`~/.local/state/unheaded/loose-ends/logs-probe.sh`).
**Related:** ADR-147 decision 5 and ADR-151 (the log store, a setting), ADR-114 (logins), ADR-092 (log shipping).

## The ask (Stevie, 2026-12-11)

> Log viewer: the page hangs at "connecting" (the SSE `/ws/logs` and `static/js/log-viewer.js`; behind the BFF, check the session cookie, `X-Requested-With`, and proxy buffering).

## What was found

1. **The viewer has no source.**
   - `/api/v1/logs` and `/ws/logs` read a `logagg.RingBuffer` that the dashboard creates (`internal/server/server.go:433`). Nothing writes to it: no `Push` call outside tests.
   - `LogStream.StartBroadcastLoop`, which would carry new entries to the live tail, is never called outside tests.
   - Every service publishes its logs to Wotan's `logs.<service>.<level>`, but no identity may subscribe to them (`configs/wotan.yaml`, `unlisted: deny`).
   - The Kingdom's logs are in the log store: ClickHouse `unheaded_logs.logs`, fed by Vector. That table is ordered by `(host, unit, timestamp, entry)`, partitioned by month, with a 90-day TTL except audit rows. Its one user, `unheaded`, is its administrator.
2. **The live tail is cut every 30 s.**
   - The dashboard's `http.Server` has `WriteTimeout: 30s` (`main.go:227`), and the stream's keepalive is also every 30 s.
   - The probe: headers in 2 ms with status 200, then the stream reset at 30.00 s (curl exit 92, an HTTP/2 stream error), with nothing sent before it but one keepalive.
   - The browser then reconnects every 35 s, and its status shows "disconnected" in between.
3. **"connecting..." is the page's initial text**, replaced only when the history fetch fails or the stream opens or fails. On the direct origin (`:20000`, HTTP/2) the probe saw the headers at once, so the stream opens there.
   - A page left at "connecting..." means the request is held before its headers reach the browser: a front that buffers (Traefik or haproxy on another port), the browser's six-connection limit on HTTP/1.1 (the dashboard keeps other streams open), or a script that never ran.
   - Which one Stevie saw is not known from here. The plan's Phase 0 asks for his browser's network view, and the fix below covers all three.
   - The session cookie and `X-Requested-With` are not the cause: with a cookie the probe got 200; without one the answer is 401, which the page shows as "disconnected".

## Proposed shape

1. **One reader of the log store** (`internal/logsource`), an interface with a ClickHouse implementation (G1 A). ADR-151 makes the store a setting, so Postgres's `log_events` can be the second implementation if that store wins, with no change to the page.
   - Queries use ClickHouse's query parameters (`{service:String}`), never string formatting.
   - They are bounded by `LIMIT`, a time range (default the last hour, at most 7 days) and `max_execution_time` (5 s).
   - Search is `positionCaseInsensitive(message, {q:String}) > 0`, a scan bounded by the time range.
2. **A read-only ClickHouse user**, `dashboard_logs` (G2 A), with `SELECT` on `unheaded_logs.logs` only, a `readonly = 1` profile, a cap on result rows and memory, and its password from `.env` (made and stored unseen, like the Well's roles). The dashboard reaches ClickHouse on `observe`, which both are on already: no new network.
3. **The live tail polls the store** (G3 A): every 2 s, rows newer than the last one sent (by `timestamp`, `entry` as the tie-break), capped per poll. Wotan's `logs.*` stays unread.
4. **The stream lives as long as the page:**
   - the handler lifts its own write deadline with `http.ResponseController.SetWriteDeadline(time.Time{})`; the server's 30 s stays for every other route;
   - a comment is sent at once (`: open`), so a buffering front passes the headers on;
   - the keepalive comes every 15 s;
   - `retry: 5000` sets the browser's reconnect delay.
5. **The page says what it is doing:**
   - "connecting" is set by the script, not the HTML;
   - after 10 s without an open it reads "no answer from the server (a proxy may be buffering)" and falls back to reloading `/api/v1/logs` every 10 s, saying so;
   - on a 401 it says "logged out" (ADR-114's login panel).
6. **The dead parts go:** the ring buffer and the broadcast loop in the dashboard, with their tests. `pkg/logagg` keeps what the services use to publish.

## Decisions for Stevie

| # | Question | Options | Recommendation |
|---|---|---|---|
| G1 | Where the viewer reads | (A) the log store (ClickHouse today, through an interface ADR-151 can swap); (B) subscribe the dashboard to Wotan's `logs.*` and fill its ring | **A.** The store holds every host's and unit's logs, kept 90 days; B holds only what the dashboard saw since it started, and adds a firehose to its one Wotan client |
| G2 | ClickHouse access | (A) a read-only user for the dashboard; (B) the admin user `unheaded` | **A.** Least privilege: the page can read logs and nothing else |
| G3 | The live tail | (A) poll the store every 2 s; (B) a push from Vector | **A.** No new path; 2 s is live enough for a person reading. A setting (`DASHBOARD_LOG_TAIL_INTERVAL`) |
| G4 | Who may read logs | (A) any logged-in user, as today; (B) admin and operator only | **B.** Logs carry usernames, addresses and units; an observer key reads dashboards, not logs. The page says why it refuses |

## Security

- **New:** one read-only ClickHouse user. The dashboard reaches ClickHouse on `observe`, which both already share.
- Every value from the page is a query parameter. The page renders with `textContent` (it does today).
- The read caps (rows, memory, time) keep a search from loading the store.
- G4 narrows who may read.

## Depends on, unblocks

Depends on nothing open. If ADR-151 moves the store to Postgres, the second implementation of `logsource` follows that plan.
