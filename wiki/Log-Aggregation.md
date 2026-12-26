# Log Aggregation — The Chronicler's Well

Centralized structured logging via Wotan message bus.

## Architecture

1. Every program logs to the journal (below). Vector ships it to the log store, ClickHouse `unheaded_logs.logs`.
2. The dashboard's Logs page reads the log store (ADR-164, live since 2026-12-16): every host that ships its journal (west; east's shipping is prepared and not installed, below), the last 90 days, at most 7 days at a time.
3. Services also publish to Wotan's `logs.<service>.<level>` (`zerolog.Hook`). Nobody reads those topics today: the page used to read a ring buffer in the dashboard that nothing filled.

## Package: `pkg/logagg/`

- `ringbuffer.go` — Thread-safe circular buffer with query/filter support
- `publisher.go` — zerolog.Hook that publishes to Wotan topics
- `subscriber.go` — Wotan topic listener feeding into ring buffer
- `query.go` — LogEntry, LogQuery types with filtering (service, level, time range, search)
- `setup.go` — `SetupServiceLogger()` one-liner for services
- `loggerhook.go` — adapts a Publisher to `pkg/logger`'s Hook interface
- `metrics.go` — log-forwarding health counters for `/metrics`

## The log viewer

`/logs` on the dashboard. **Only an admin or an operator** reads logs: they carry names and addresses of people. Anyone else gets 403, and the page says so.

| Endpoint | |
|---|---|
| `GET /api/v1/logs` | The newest lines of a filter, oldest first: `service` (a unit, `unheaded-wotan`, or its short name, `wotan`), `level` (`trace` to `fatal`), `search` (in the line as the page shows it: without colours, a JSON line's message decoded; any case, at most 200 bytes), `from`, `to` (RFC 3339 or Unix seconds; the last hour, at most 7 days), `limit` (100, at most 1,000) |
| `GET /api/v1/logs/services` | What has logged in the last day |
| `GET /ws/logs` | New lines as Server-Sent Events, with the same `service`, `level` and `search`. A line has an `id`: it can come again, and late. Events: `trouble`, `skipped`, `busy`, `renew` |

- **Level** is the program's own where the line carries one (JSON, or a time and then the level), else the journal's. The journal calls everything a container writes to stderr `err`.
- **Late lines.** Vector sends a batch every 30 s, so a line shows up to 30 s after it was written, and hosts' batches cross. The live view asks every 2 s for the last 90 s and sends what it has not sent yet, up to 5,000 lines (or about 12 MB) a look; when a batch is larger it says so.
- **Gaps.** When the store was away, the live view goes back to where it stopped. Whenever it opens again, the page loads the history again (the newest 1,000 lines of the range). A host whose lines come over 90 s late shows there, within 5 minutes.
- **Long lines** are cut at 4,096 bytes, and the line says so. Control characters are left out.
- **Who holds how many:** 32 live views at once, 8 a person. One more says so and reloads every 10 s.
- **Two statuses:** when the history does not load, the status line says it beside the live view's, and the page tries again, after 10 s at first and 5 minutes at most.
- **The live view ends every 5 minutes** and the page opens another: the login is checked when it opens.
- **The status line** says `streaming`, or what is wrong: no answer (a proxy on the way may be buffering; the page then reloads every 10 s), the log store does not answer, none is configured, logged out, not allowed.
- **`unheaded service logs NAME`** reads the same, with an admin's or operator's API key in `UNHEADED_TOKEN`.

The store is read as `dashboard_logs`, a ClickHouse user that can `SELECT` from that table and nothing else, read-only, 5 s, 256 MiB and 1,000 rows a query, 512 MiB for all of them (`config/clickhouse/dashboard-logs-user.sh`, run by `clickhouse-schema` on every `up`; `scripts/test-dashboard-logs-user.sh`). Values are request parameters, never part of a statement (`cmd/dashboard-backend/internal/logsource`).

| Key | Default | |
|---|---|---|
| `CLICKHOUSE_DASHBOARD_LOGS_PASSWORD` (`.env`) | none | that user's password, at least 24 characters: with a shorter one the user is not made (the `clickhouse-schema` log says so; log shipping goes on) and the page says that the store does not answer. Empty: no user, and the page says that no log store is configured |
| `DASHBOARD_LOGS_URL`, `DASHBOARD_LOGS_USER`, `DASHBOARD_LOGS_PASSWORD` | set in compose | the dashboard's side of it |
| `DASHBOARD_LOG_TAIL_INTERVAL`, `DASHBOARD_LOG_TAIL_OVERLAP` | `2s`, `90s` | how often the live view asks, and how far back |
| `DASHBOARD_LOG_KEEPALIVE`, `DASHBOARD_LOG_STREAM_LIFE`, `DASHBOARD_LOG_MAX_STREAMS`, `DASHBOARD_LOG_MAX_STREAMS_EACH` | `15s`, `5m`, `32`, `8` | its longest silence, its life, how many at once, how many a person |

## Topic Format

`logs.<service>.<level>` — e.g., `logs.timeguru.info`, `logs.kanban-app.error`

## Integration

Publishing to `logs.<service>.<level>`: timeguru, kanban-app, dashboard-backend, unheaded-daemon, trace-collector-go. architect, captain, micromanager and the monad and sophia services were removed in 2026-11 (ADR-147) and archived in `unheaded-role-services`.

## Host and Container Logs (Vector)

The Wotan log bus above is the live view. The durable copy is the journal, shipped by Vector:

Which sources exist, whether each arrives and how long it may be silent: `config/logging/sources.yaml` (`docs/policy/log-sources.md`); each row not excluded there is an expected signal ([[Expectations]]).

```
west: host journal + first-party container stdout (compose journald driver)
      → Vector (compose service vector) → ClickHouse unheaded_logs.logs
                                        → Prometheus/VictoriaMetrics (log volume, auth failures)
                                        → logstore-writer → the Well, unheaded_ops.log_events (measured week only)
east: host journal → Vector (host unit vector-east) → west's ClickHouse over 192.168.13.2
```

**Which class a line gets.** ClickHouse keeps a line 455 days when Vector stamped it `audit` and 90 days otherwise (`001-logs.sql`). Vector stamps a journal line `audit` when its syslog facility is 4 or 10 (auth, authpriv) or its transport is the kernel's audit; a line the syslog relay wrote takes the class of its device's row. `retention:` on a `journal-unit` or `journal-container` row of `sources.yaml` says which class the lines ought to have; nothing reads it for those kinds, so a first-party unit that logs to stdout (facility 3) is kept as `operational` whatever its row says. That holds for the warden (`unheaded-warden.service`, a line when a finding opens, one when it clears, one at each start) and will for the mailer as a host unit: their rows say `audit`, their lines are kept 90 days. The record of a missing signal that is kept under the audit class is the Well's `expectation_findings` ([[Expectations]], "The record"), not the journal.

ClickHouse's files in the repository: `config/clickhouse/schema/*.sql` (the whole log schema, `001-logs.sql`: table `unheaded_logs.logs` and its retention, applied idempotently on every `docker compose up` by the `clickhouse-schema` one-shot), and three server drop-ins mounted into `config.d/`: `logger.xml` (log to the console, not files: the root filesystem is read-only), `system-logs.xml` and `backups.xml` (`BACKUP ... TO File()` only under `/backups`, which compose binds to the set root; [[Well Backups|Well-Backups]]).

- **Compose driver**: the fourteen first-party services log with `driver: journald` (anchor `x-logging-journald` in `docker-compose.yml`). Vector labels each line `unit = CONTAINER_NAME`, e.g. `unheaded_log_lines_total{unit="unheaded-wotan"}`. Third-party images and Vector itself keep json-file 3x10MB.
- **Cap**: journald `SystemMaxUse=1G`, `RuntimeMaxUse=200M` (compliance fix `journald-caps`), raised on west to 4G/500M (`journald-caps-west`, DP-09). That fix sets its two caps under `hosts: [west]`: applied on east (the `all` profile takes every fix) it writes a file of comments and east keeps 1G/200M; `pkg/compliance/remediation` tests fail a fix named for one host that sets anything on another. `scripts/check-compose-log-caps.sh` accepts journald only while every host's profile applies that fix.
- **Batching**: Vector inserts into ClickHouse once every 30 s (`batch.timeout_secs` on the `clickhouse` sink in `config/vector/vector.yaml`; at most 100,000 rows or 10 MiB a batch), not once a second, so a line is readable in ClickHouse up to 30 s after it was written. The disk buffer holds it meanwhile. One insert a second had made ClickHouse merge 42 GiB a day to keep 127 MiB (ADR-147).
- **Second copy in the Well (S-E1-LIVE Evening 16)**: for one measured week Vector's `well_logs` sink posts west's own redacted journal rows to `logstore-writer` (port 19140, `data` and `observe` networks, no published port), which inserts them into `unheaded_ops.log_events` as the insert-only role `log_writer` (migration 048). ClickHouse stays the record; the Well copy is derived, kept 14 days in daily partitions, and holds no rows relayed from other devices. The sink drops when it cannot deliver (`when_full: drop_newest`), so a slow or dead writer never holds the ClickHouse sink back; the writer refuses past a row cap per minute (429: 6,000, `--max-rows-per-minute`) and a byte ceiling (503). A start of the host is what it has to hold: Vector reads the journal since it last ran in seconds, up to 143,000 lines on west, so the buffer is 512 MiB on disk (`vector-data`) and a batch is tried for an hour. The backlog is in the Well within half an hour of the start. Until 2026-12-26 it was 5,000 rows in memory and three retries, and west lost rows at ten of eleven starts. Off switch: remove the `well_logs` sink, `docker compose up -d vector`, `docker compose stop logstore-writer`. The daily reading is `scripts/logstore-measure.sh`: row counts, bytes, query timings and Vector buffer figures for both stores, numbers only, appended to `~/.local/state/unheaded/S-E1-LIVE-logstore.tsv` on the host (week 1) or to the file `LOGSTORE_TSV` names (see "The log store reading" below).
- **The Pi-hole's logs (installed on west 2026-12-22; all four sources arrive since 2026-12-24: `pihole/journal` needed `deploy/pihole/apparmor-local-rsyslogd`, because on west's kernel 7.0 the container's AppArmor profile for rsyslogd refused what journald forwards to it)**: `deploy/pihole/60-unheaded-forward.conf` has rsyslog inside the Pi-hole container follow its three log files and send them over TCP to the syslog relay on west (ADR-124). The forward can lose lines in three bounded cases, and the loss is accepted (decision pack 2026-11-18, row 41, M-203.3): the batch in hand (up to 15 lines; 2 of 1000 in the 2026-11-10 test) if rsyslog stops while the relay is down; lines already written to the socket when the relay restarts, since TCP syslog has no acknowledgement; and one batch can arrive twice. Nothing is lost at the source: the Pi-hole's own files and database keep every query. To fill a gap, rerun `scripts/pihole-history.sh` (`export`, `transform`, `load`, `verify`, `clean`), which loads what the relay did not ship; its working directory holds personal data and `clean` removes it. The config's header lists every case and the counter that shows it.
- **Tests**: `scripts/test-vector-config.sh` validates both configs, runs `config/vector/tests/`, and fails if `vector-east.yaml`'s transforms differ from `vector.yaml`'s.
- **Decision record**: ADR-092 (amended 2026-10-27). ADR-086 Muninn is superseded by Vector; ADR-076's topology map is re-scoped to one dashboard-backend endpoint.

### The log store reading (measured weeks)

`scripts/logstore-measure.sh [FILE]` takes one reading of both stores and appends it as `reading_utc<TAB>metric<TAB>value` lines. Read-only on both stores, numbers only, needs `sudo` for docker and for the backup set's size. Exit 0: every value is a number. Exit 1: the block holds an `NA` (a value that could not be read is never written as zero). Exit 2: a bad setting, nothing written. Week 1 (S-E1-LIVE, 2026-11-10 to 11-17) and week 2 (S-LOG-WEEK-2, ADR-147 decision 5) use the same script and the same bar.

What a reading holds, in the order it is taken:

| Metrics | What |
|---|---|
| `{ch,pg}_rows_yesterday`, `{ch,pg}_rows_7d`, `{ch,pg}_bytes`, `{ch,pg}_rows`, `pg_bytes_yesterday` | The row set and its size on disk |
| `well_probe_first_{p50,p95}_ms` | The Well's own latency (one read the Kanban makes) before the three queries load its cache. New in week 2 |
| `{ch,pg}_{q1_last_hour,q2_text_24h,q3_units_7d}_{p50,p95}_ms` and `_runs` | The three queries on each side; `_runs` is how many of the `RUNS` runs finished inside the budget (new in week 2) |
| `well_probe_{p50,p95}_ms` | The same probe after the queries, where week 1 had it |
| `well_calls_total`, `well_exec_ms_total` | `pg_stat_statements` for every statement that does not touch `log_events` (cumulative) |
| `backup_seconds`, `backup_bytes` | The last nightly backup set |
| `vector_record_buffer_events`, `vector_record_buffer_bytes`, `vector_record_sends_over_1s_total`, `vector_well_dropped_total` | From Vector's own page; cumulative since Vector's last start. `vector_well_dropped_total` is `vector_component_discarded_events_total` for the `well_logs` sink: rows the sink itself gave up on |
| `vector_well_buffer_dropped_total` | `vector_buffer_discarded_events_total` for the `well_logs` sink: rows its full buffer turned away (`when_full: drop_newest`), which is what a stopped or slow writer causes and what `VectorSinkDroppingEvents` reads, with the rows given up after the retries. New in week 2 |
| `vector_record_sends_over_1s_24h`, `vector_well_dropped_24h`, `vector_well_buffer_dropped_24h` | The same three counts as `increase(...[24h])` from VictoriaMetrics, which a Vector restart does not reset. New in week 2. No drop series is read as 0 only while Vector's other series answer; otherwise `NA` |
| `ch_started_unix`, `pg_started_unix`, `vector_started_unix`, `writer_started_unix`, `host_boot_unix` | When each container last started and when the host booted: a value that differs between two readings is a restart between them. `writer_started_unix` is `NA` while the writer is stopped, and that alone does not fail the reading. New in week 2 |
| `io_some_avg300` | `/proc/pressure/io`, `some`, 5-minute average. New in week 2 |

The time budget: each query on each side, and each probe, has `QUERY_BUDGET_S` seconds for its `RUNS` runs. On the Postgres side the deadline is kept inside the psql session and `statement_timeout` is set to what is left before every run, so the server ends a run that would pass it; on the ClickHouse side the client is stopped. The p50 and p95 come from the runs that finished when there are five or more; fewer is `NA`. A slow query is therefore a number with its run count, not a broken reading (the reading of 2026-11-16 held `NA` for a query that took 30 s a run and did not fit the old fixed 600 s).

Settings (environment):

| Setting | Default | What |
|---|---|---|
| `LOGSTORE_TSV` | `~/.local/state/unheaded/S-E1-LIVE-logstore.tsv` | The readings file, when no `FILE` is given. Week 2 passes `~/.local/state/unheaded/S-LOG-WEEK-2-logstore.tsv` |
| `RUNS` | `20` | Runs of each query and probe; 5 or more |
| `QUERY_BUDGET_S` | `900` | Seconds each query (each side) and each probe may take for its runs |
| `QUERY_BUDGET_MIN_S` | `60` | The least `QUERY_BUDGET_S` accepted, so a slip cannot turn every query into `NA` |
| `CLICKHOUSE_CONTAINER`, `WELL_CONTAINER`, `VECTOR_CONTAINER`, `LOGSTORE_WRITER_CONTAINER` | `unheaded-clickhouse`, `unheaded-postgres`, `unheaded-vector`, `unheaded-logstore-writer` | The four containers |
| `VECTOR_METRICS_URL` | `http://172.17.0.1:9598/metrics` | Vector's own metrics page |
| `VICTORIA_URL` | `http://127.0.0.1:8428` | VictoriaMetrics, for the two 24 h counts |
| `WELL_BACKUP_DIR` | `/srv/backups/unheaded-well` | Where the nightly sets are |
| `LOGSTORE_PROC` | `/proc` | Where `/proc` is (the test points it at a made-up one) |

The timer: `deploy/systemd/user/unheaded-logstore-measure.{service,timer}` takes the reading daily at 00:15 UTC as the operator ([[Systemd-Units]]). It is enabled for a measured week and disabled when the week closes. Check it with `systemctl --user status unheaded-logstore-measure.service`; a shorter budget for the rest of a week is a drop-in with `Environment=QUERY_BUDGET_S=300`.

The table against the bar: `scripts/logstore-reckon.py FILE --baseline-until T --start T --end T` prints one Markdown table (test, bar, ClickHouse, the Postgres copy, ratio or movement, verdict) and, under it, the five tests of the bar, the readings used, every `NA` by time and metric, run counts under `--runs`, restarts seen, the highest I/O pressure, the copy's growth against the writer's byte ceiling (`--ceiling-bytes`, default the writer's `--max-bytes` of 4 GiB), and whether a backup ran inside the baseline. The bar's two numbers are options (`--ratio-bar 2`, `--move-bar 10`). The readings before `--baseline-until` are the "before": the Well's probe is compared with their median, the backup with the last of them. The Well's row is decided by the probe before the queries when the file has it. An `NA` is listed and left out of its row, never read as zero.

Tests: `scripts/test-logstore-measure.sh` (the script against stub `sudo`, `docker`, `curl`, `systemctl` and `du`; no container; in `scripts/check-gates-can-fail.sh`), `tests/scripts/test_logstore_reckon.py`, and `scripts/well/test-logstore-budget.sh` (the budget against a throwaway PostgreSQL: needs docker).

### East shipping (host window)

Prepared, not installed. Needs ClickHouse on west reachable at `192.168.13.2:8123` from east only.

```bash
# on east, from a checkout
source scripts/lib/tool-pins.sh
curl -fsSL -o /tmp/vector.deb "$VECTOR_DEB_URL"
echo "$VECTOR_DEB_SHA256  /tmp/vector.deb" | sha256sum -c -
sudo apt-get install -y /tmp/vector.deb
sudo systemctl disable --now vector.service   # the package unit uses its own vendor account and /etc/vector; ours replaces it
sudo install -m 0644 deploy/sysusers.d/unheaded.conf /etc/sysusers.d/ && sudo systemd-sysusers
sudo install -d -m 0750 /etc/unheaded/vector
sudo install -m 0644 config/vector/vector-east.yaml /etc/unheaded/vector/
sudo install -m 0600 /dev/null /etc/unheaded/vector/vector-east.env   # add CLICKHOUSE_PASSWORD=...
sudo cp deploy/systemd/vector-east.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now vector-east
```

Check: `systemctl status vector-east`, then from west `curl -s http://192.168.13.1:9598/metrics | grep -c vector_component_sent_events_total`.
