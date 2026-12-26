# Alerting

Only an SLO burning its error budget notifies anyone (ADR-100). Everything else is recorded, visible in Prometheus, Alertmanager and Grafana, and never sent. The aim is a handful of mails on a bad day and none on a good one.

## The one file

`observability/alerting/policy.yaml` decides what reaches a human:

- **SLOs**: each has a name, an objective (99.5% or 99% over 28 days), whether it can page, and a `good` expression that is 1 when the service is fine this minute. A missing series counts as bad.
- **mailer**: `mode` (`dry-run` or `send`), `delivery` (`digest` or `immediate`), `immediate` (alerts mailed at once whatever `delivery` says), `immediate_key_labels` and `immediate_key_window` (an immediate page is told apart by these labels as well as its name, and one key is mailed at most once per window: `[host, decoy, service]` and `1h`, so a second decoy touched while the first one's page fires is mailed, the same decoy again within the hour is not; ADR-154 D8, KA-10), `max_per_day` (hard cap, 6), `max_per_hour` (3), `run_days` (raised caps on listed dates), `digest_at` (09:00) and `timezone` (America/Chicago).
- **boot**: `state_max_age` (5m), for the digest's line about a boot of the host ([A boot of the host](#a-boot-of-the-host)).
- **page** timing, and **promote**: cause alerts that should notify anyway. Keep it short; each entry needs a reason. Today: `HeartbeatMissing` (page), `TraceCollectorDown` and `SSHLoginNewSource` (ticket).

After an edit: `go run ./cmd/alert-policy` regenerates `monitoring/prometheus/rules/slo.yml` and `monitoring/alertmanager/alertmanager.yml`. CI fails if they are stale, or if a hand-written rule is not `urgency: none`. Then restart Prometheus and Alertmanager: `cd monitoring && sudo docker compose up -d --force-recreate prometheus alertmanager alert-mailer`.

**Prometheus keeps what its rules read (ADR-147 decisions 9, 10).** Every scrape job in `monitoring/prometheus/prometheus.yml` but `prometheus` and `alert-mailer` carries a `metric_relabel_configs` keep generated from the rules (`monitoring/prometheus/rule-series.txt`, 42 series on 2026-11-15); 30 days of those, nothing else. After adding a rule that reads a new series: `python3 scripts/gen-prom-keep-list.py`. `scripts/check-prometheus-rules.sh` runs `--check` first and fails until you do; a reader of Prometheus' own API that needs a series no rule reads lists it in `monitoring/prometheus/keep-extra.txt`. A series every rule names with a `job` matcher (`job="wotan"`, `job=~"a|b"`) is kept only in those jobs, which then carry their own keep instead of the shared one (2026-11-22: the latency and error SLIs read only Wotan's and the dashboard's request histograms; the list file marks these `# only in job ...`). The `job` label must be the scrape job's name: a job that rewrites it would lose the series. `up` and `scrape_*` are made by Prometheus and always kept.

## Urgency

Every alert carries `urgency`:

| urgency | what happens |
|---|---|
| `page` | Mailed within about 2 minutes. One mail per incident, plus one when everything is clear, plus a reminder after 12 h if it is still burning. |
| `ticket` | Collected, then one digest mail at 09:00, only if something is open, resolved since the last digest, or held back by the cap, or the host booted and the digest has not said so yet. |
| `none` | Nobody. All 44 hand-written rules in `monitoring/prometheus/rules/` (disk, logs, log-volume spam/silence, compliance, Well backups, KEV, trace collector, AlertPipelineHeartbeat, security detections in `detection.yml`: SSH login from a new source, SSH auth-failure bursts, outbound volume, …), except the three the policy promotes: `HeartbeatMissing` (page), `TraceCollectorDown` and `SSHLoginNewSource` (ticket). DGA, beaconing and DNS tunnelling have no rule: there is no DNS query log source yet (threat register DET-01). |

`severity` (warning/critical) still describes how bad a cause is. It no longer decides who hears about it.

### One mail a day (`delivery: digest`)

The table above is `delivery: immediate`. Since 2026-11-17 the policy says `delivery: digest` (Stevie: "cap it to 1 digest email per day ... it's a lab"), and the mailer sends the 09:00 digest and nothing else:

| What happens | Under `delivery: digest` |
|---|---|
| A page fires | Not mailed. `/v1/outbox` shows it at once with outcome `digest`; it is listed first in the next digest, under "Urgent", and the subject counts it: `[digest] 3 open (1 urgent)`. |
| A page resolves | One line under "Resolved since the last digest". |
| The alert path goes silent (`pipeline.silent_after`) | Not mailed. The next digest opens with it and goes out for it even with nothing else open; its return is one resolved line. |
| A ticket | As before. |
| The host boots (`unheaded-boot-event.service`) | Not mailed, under either delivery. The next digest carries one plain line for the boot, after the silent alert path's line if there is one, and goes out for it even with nothing else open: `west booted 2026-11-21 01:44Z; stack down; previous shutdown: not clean`. One boot is reported once. See [A boot of the host](#a-boot-of-the-host). |
| A day with nothing open, resolved or held back, and no boot to report | No mail. |

To tune it, edit the `mailer:` block and restart the mailer (no regeneration: the generated files do not read these keys):

| Want | Edit |
|---|---|
| Pages by mail again | `delivery: immediate` |
| One alert mailed at once, the rest in the digest (an intrusion or an indicator of compromise from an IDS or IPS) | Promote it with `urgency: page`, then add its name to `immediate:`. `go run ./cmd/alert-policy --check` refuses a name that is not a promoted page. |
| More or fewer mails on a day when alerts are mailed at once | `max_per_day`, `max_per_hour`; for single dates, `run_days` |
| Another hour for the digest | `digest_at` |

`curl -s localhost:19130/v1/status` shows the delivery in force.

## SLOs

| SLO | Good when | Objective | Pages |
|---|---|---|---|
| wotan | Wotan `up` on west and east | 99.5% | yes |
| dashboard | dashboard-backend `up` on west and east | 99.5% | yes |
| wotan-latency | Wotan answers under 0.005 s (3x the idle p99 over 24 h, rounded up to a bucket bound; no traffic is good) | 99% | ticket |
| wotan-errors | Wotan answers without a 5xx (no traffic is good) | 99.9% | ticket |
| dashboard-latency | dashboard-backend on west answers under 0.005 s | 99% | ticket |
| dashboard-errors | dashboard-backend on west answers without a 5xx | 99.9% | ticket |
| well | every Well database answers (`huginn_pg_up`) | 99.5% | yes |
| well-backups | backup and offsite under 26 h old, restore drill under 8 days | 99% | ticket |
| overlay | west scrapes east's node_exporter over wg0 | 99% | ticket |
| log-shipping | Vector delivered journal lines to ClickHouse in the last 30 min | 99% | ticket |
| kev-feed | the CISA KEV catalog is under 6 h old on a host | 99% | ticket |
| ci-develop | every GitHub Actions workflow's latest finished run on develop is green, data under 2 h old | 99% | ticket |

`ci-develop`'s SLI comes from `unheaded-ci-status.timer` on west
(`scripts/monitoring/ci-status-textfile.sh`, public Actions API every 10
minutes, no token) through huginn's textfile directory; a cancelled run does
not count, a stale reader counts as red. The same file carries
`unheaded_ci_run_finished_timestamp_seconds{workflow="<file>.yml"}`: when each
scheduled workflow last finished a scheduled run, asked of every branch
(`CI_STATUS_SCHEDULED_RUNS`, 100 runs), for the registry's workflow rows. Runbook `runbooks/observe/ci-red.yaml`
(an SLO may name its own runbook in the policy; the rest share
`slo-error-budget-burn.yaml`).

The Grafana dashboard **SLO Error Budget** (`config/grafana/provisioning/dashboards/kingdom/08_slo_error_budget.json`)
shows each SLO's budget left (red when spent, amber under a quarter), the
burn rate over 1 h, 6 h and 3 d against the tier thresholds, and what is
burning now.

The burn-rate tiers come from the Google SRE Workbook, ch. 5. A tier fires when both its windows burn faster than its rate:

| Tier | Windows | Burn rate | Urgency |
|---|---|---|---|
| fast | 1 h and 5 m | 14.4× | page |
| medium | 6 h and 30 m | 6× | page |
| slow | 1 d and 2 h | 3× | ticket |
| steady | 3 d and 6 h | 1× | ticket |

An SLO with `page: false` sends every tier as a ticket. The rule tests in `monitoring/prometheus/rules/tests/slo_test.yml` pin the behaviour:
- a 3-minute blip with half the fleet down does not fire;
- 15 minutes of it pages;
- a vanished exporter counts as down.

### The same SLOs in The Well

`policy.yaml` is the source you edit and review. The Well holds a copy, one
row per SLO in `unheaded_ops.slo_definitions` (migration 040), with every
change kept in `slo_definitions_history`:

```bash
# after editing policy.yaml and regenerating:
WELL_DB=unheaded_ops WELL_PASSWORD=<ops_writer> go run ./cmd/alert-policy -sync-well
# any time; fails on drift, and fails if the Well cannot be read:
WELL_DB=unheaded_ops WELL_PASSWORD=<ops_writer> go run ./cmd/alert-policy -check
```

Without `WELL_DB`, `-check` only checks the YAML and generated files (what
CI runs). An objective may have at most two decimals in the policy.
Compliance control `UH-SLO-01` reads each SLO's budget from VictoriaMetrics
(`VICTORIA_URL`, default `http://localhost:8428`): PASS while budget is
left, FAIL when spent, NOT_ASSESSED when the series is missing.

## The mailer

`alert-mailer` (compose service in `monitoring/`, uid 16710, `127.0.0.1:19130`) is the only thing that sends alert mail. Alertmanager hands it pages and tickets by webhook and holds no credentials.

```bash
curl -s 127.0.0.1:19130/v1/status    # mode, sent today / cap, held back, open tickets
curl -s 127.0.0.1:19130/v1/outbox    # last 50 mails: sent, dry-run, capped, failed, unchanged
```

Its state (cap count, open tickets, outbox) lives in the `alert_mailer_data` volume and survives restarts.

**Mode (2026-11-15):** `dry-run` on west since 2026-11-10 (Stevie: while the kingdom ran as a test cut); `send` again in `policy.yaml` on Stevie's ADR-147 decision 2, live once S-SEE-AND-SURVIVE Phase 15 restarts the mailer with a test mail. On a date listed in `mailer.run_days.dates` the caps are 24 a day and 6 an hour (a load run's stop marks late in the day still mail); add the date before the run, delete it after. **Since 2026-11-22 06:04Z the mailer is in `send`** (S-SEE-AND-SURVIVE Step 320; the first digest went out 15:00:07Z; the run day of 2026-11-22 was taken out at Step 371).

**Mode was `send` from 2026-10-27 (265badbb).** Short term it sends from personal Gmail to stevie@bellis.tech; the Workspace account below is the longer-term sender. One synthetic page went through `smtp.gmail.com:587` with outbox outcome `sent` before the flip. `dry-run` (2026-10-20 → 10-27) decides everything as if sending, including the cap, and sends nothing; switch back to it in the policy if the outbox shows noise, and fix the SLO, not the mailer.

### Switching to send (Gmail)

Use the Google Workspace account (bellis.tech): it allows 2,000 sends a day against personal Gmail's 500, and keeps alert mail out of a personal inbox. Sending to your own address from your own account through `smtp.gmail.com` is ordinary authenticated mail with Google's own DKIM signature. At 6 a day it is nowhere near any reputation limit.

1. On the account: turn on 2-Step Verification, then create an app password at myaccount.google.com/apppasswords.
2. Store the password outside the repo, so it never passes through a shell history or chat:

   ```bash
   sudo install -d -m 0700 -o 16710 -g 16710 /etc/unheaded/alert-mailer
   sudo sh -c 'read -rs p && printf %s "$p" > /etc/unheaded/alert-mailer/smtp-password'
   sudo chown 16710:16710 /etc/unheaded/alert-mailer/smtp-password && sudo chmod 0400 /etc/unheaded/alert-mailer/smtp-password
   ```

3. Add to `monitoring/.env` (none of these is a secret):

   ```
   SMTP_SMARTHOST=smtp.gmail.com:587
   SMTP_USERNAME=you@bellis.tech
   ALERT_MAIL_FROM=you@bellis.tech
   ALERT_MAIL_TO=you@bellis.tech
   ALERT_MAILER_SECRETS_DIR=/etc/unheaded/alert-mailer
   ```

4. In the policy, set `mailer.mode: send`, then commit and `docker compose up -d alert-mailer`.

STARTTLS is required, and a login over plaintext is refused. A relay error is not counted against the cap: Alertmanager retries.

### Critical alerts on Wotan (`alerts.critical`)

After the mail decision, mailed or not, the mailer publishes every critical notification (firing and resolved) and a snapshot of what fires every 5 minutes on the Wotan topic `alerts.critical`, signed with ML-DSA or not at all; every service on the bus holds changes while one fires (`pkg/critalert`, ADR-147 Phase 8). An alert that an outsider can fire at will (`CRITICAL_ALERT_OUTSIDER_ALERTS`: the six of the decoys, the canary and the traffic watch) holds Sword's deployments and Zhen's worker for `CRITICAL_ALERT_OUTSIDER_HOLD` (`1h`, `0s` to `168h`) from the first, however many follow; then they go on and say so in their log, until an hour has passed with none. Chaos experiments stay held while one fires. The message is metadata only: fingerprint, alert name, severity, status, host, start time. It is off until a host enrols, and a failure there never touches the mail. The enrolment steps, the signals that it works and what each failure looks like are in [[Wotan Topic Signing|Wotan-Topic-Signing]].

The mailer's settings for it, in `monitoring/.env` (the monitoring stack is started with `-f monitoring/docker-compose.yml`, so no override file is read):

| Variable | Default | Meaning |
|---|---|---|
| `ALERT_MAILER_WOTAN_ADDR` | unset: off | Wotan's HTTP address as the monitoring network reaches it: the host address its port is published on, `https://[fd00:dead:beef::1]:18000` on west |
| `ALERT_MAILER_WOTAN_GRPC_ADDR` | the same host, port 18001 | Wotan's gRPC address, `host:port` |
| `ALERT_MAILER_SECRETS_DIR` | an empty directory of the repository | the host directory with `smtp-password`, `heartbeat-token` and, for this, `alert-mailer.key` (Ed25519 service key) and `alerts-critical.key` (ML-DSA private key), each 0400 and owned by uid 16710 |
| `ALERT_MAILER_WOTAN_TLS` | `true` | TLS 1.3 to Wotan with the CA below. Anything else dials plaintext, where the service token is withheld off loopback: for a Wotan without TLS and without auth only |
| `ALERT_MAILER_WOTAN_CA_FILE` | `../configs/certs/dev/ca.pem` (relative to `monitoring/`) | the CA that signed Wotan's certificate; the default is the file Prometheus mounts. One file mount: a replaced CA is seen after the container is recreated |
| `ALERT_MAILER_WOTAN_TLS_SERVER_NAME` | `wotan` | the name Wotan's certificate is verified against, since it does not carry the host address dialled (`WOTAN_TLS_SERVER_NAME`, [[Transport Cascade|Transport-Cascade]]). Verification is never off |

These settings are the Wotan client's. The mailer's own listeners (19130 for Alertmanager and the healthcheck, 19131 for heartbeats) stay plain HTTP inside the monitoring network whatever `ALERT_MAILER_WOTAN_TLS` says; a test in `cmd/alert-mailer` fails if that changes without the callers.

Metrics on `127.0.0.1:19130/metrics`: `alert_mailer_critical_published_total` (accepted by Wotan; one more every 5 minutes at least), `alert_mailer_critical_publish_refused_total` (no usable signing key), `alert_mailer_critical_publish_errors_total` (Wotan down or refusing), `alert_mailer_critical_rebuild_errors_total` (Alertmanager's firing alerts not read; no snapshot goes out until one read succeeds).

## Planned work

A reboot or a stack restart burns budget like an outage does. Silence first:

```bash
scripts/monitoring/maintenance.sh 30m "reboot west"   # 30m of work, at most 24h
scripts/monitoring/maintenance.sh --list
scripts/monitoring/maintenance.sh --end
```

**Planned stops (ADR-147 decision 4).** A silence stops mail; the SLO budgets still burn. A planned-stop mark stops that too: `scripts/monitoring/planned-stop.sh all 30m` (or an SLO name, or one container's name) writes `unheaded_planned_stop_until_timestamp_seconds{scope}` into huginn's textfile directory (`planned_stop.prom`, root's: it uses `sudo -n` as a normal user). Every SLO's `slo:good` counts a minute under a mark for its name or `all` as good, and ContainerStopped stays quiet for the marked container. `planned-stop.sh --list` shows the marks; `--end [scope]` ends them. `maintenance.sh --planned 30m "why"` (or `--planned=<scope>`) silences and marks in one go; `maintenance.sh --end` ends both. `kingdom-shutdown.sh` marks `all` for 2 hours (`--planned 8h` for a longer planned stop, at most 30d) and `kingdom-startup.sh` replaces it with 15 minutes of warm-up. It runs on every reboot (`kingdom-shutdown.service`), so its mark ends on its own: until 2026-11-15 it lasted 30 days, and a reboot with no startup muted ContainerStopped and read every SLO good for a month. A live mark still does that while it lasts: `planned-stop.sh --list` after a restart. The `alert-route` compliance probe (each link of the alert path asked directly) passes a link that is down under a mark for its container (`unheaded-prometheus`, `unheaded-alertmanager`, `unheaded-alert-mailer`, `unheaded-postgres`) or `all` only when the mark ends within `planned_stop.probe_max` in `observability/alerting/policy.yaml` (2h; `<n>m` or `<n>h`, 1m to 24h; absent: no mark counts), so a 2-hour shutdown mark reads as planned and a 30-day one still fails. `compliance-evidence` alone reads it.

**A start of the stack.** `start_grace` in the policy (15m; 5m to 60m; absent: none; regenerate after a change) counts every SLO as good while Prometheus has judged for fewer than 13 of the last 15 minutes. The first evaluation comes before the first scrape, when every target is missing, and that one minute was the whole of the short window: it paged for Wotan, the dashboard and the Well on three starts of west in 30 days with nothing wrong. What is still down after it burns from then on: half a stack that never came is paged about 15 minutes in. It opens again only after a gap of over two minutes in Prometheus itself. A host that reboots every few minutes never leaves it: `HostRebootLoop` (ticket) says three boots in an hour. Sword's canaries and chaos experiments do not take those minutes for a steady state: their SLO guard (`pkg/sloguard`) refuses until the grace is over, by the same count in VictoriaMetrics. The other hand-written alerts that a start used to fire, and what became of each:

| Alert | What a start did | Now |
|---|---|---|
| KEVFeedStale | west's first pull was stamped by a clock six hours slow; east's retries were up to four hours apart | the poller pulls again when the clock is set and retries within 15 minutes ([[KEV Poller|Service-KEV-Poller]]) |
| UnitFailed | the timers that catch up at a boot ran before their store was there | they wait for its container ([[Systemd Units|Systemd-Units]], `unheaded-wait-container@.service`) |
| UnitRestartLoop | Tyrin and zhen-agentd exited every ten seconds without the Well | they wait for it (`WELL_START_WAIT`, [[The Well|The-Well]]) |
| IOCAuditNotSucceeding | after a weekend off the last success is over three days old and the audit is blind for its first hour | quiet until the stack has run for two hours; a blind audit is tried again every 20 minutes, one that found an indicator fails its unit at once |
| ZhenSchedulerStalled (absent) | "none for 15 minutes" was said of a window that held one | said once the stack has run for 15 minutes |
| VectorSinkDroppingEvents | true: rows were lost at ten of eleven starts, and two were seen | the buffer holds a start ([[Log Aggregation|Log-Aggregation]]); the alert sees a counter's first count, and the batches a sink gave up on |
| EastTrafficUnexpected | true: packets reached east while west was off | unchanged ([[Tripwire]], "Packets that come only while west is off") |

**Snooze (Stevie, 2026-11-22).** A manual override per item, in git. Any entry under `promote:` or `slos:` in `observability/alerting/policy.yaml` may carry two lines:

```yaml
    snooze_until: "12-01-2026"       # MM-DD-YYYY, quoted; through the end of that day
    snooze_reason: disk swap pending # required with a date
```

Its alerts are muted in Alertmanager through the end of that day in `mailer.timezone` (America/Chicago): they still fire and show in Prometheus and in Alertmanager (as muted), but reach no receiver, so none is mailed or digested. No line means no snooze. A past date is inactive and may stay; a date more than 90 days ahead, a bad date or a date without a reason is refused by `go run ./cmd/alert-policy --check` (CI). `cmd/alert-policy` renders each snooze as an Alertmanager `time_intervals` entry named `snooze-promote-<alert>` or `snooze-slo-<name>` and a `mute_time_intervals` line on that item's route (a snoozed SLO gets its own page and ticket routes ahead of the shared ones); the interval depends only on the date, so `--check` gives the same answer every day. To apply: `go run ./cmd/alert-policy`, then `curl -X POST localhost:9093/-/reload`. A silence (`maintenance.sh`) is the runtime way for hours; a snooze is the reviewed way for days.

**ci-develop** is recorded and notifies no one (`notify: false`, Stevie 2026-11-15, ADR-147 decision 4: out of the alert set until CI is fixed): its `slo:good` and budget are still there to read.

Alerts still fire and show; only mail stops. The duration is the work; each silence runs past it until the tiers can have cleared: pages +30m (the medium tier's short window), tickets +6h (the steady tier's). A silence that ended with the work mailed about the planned outage after it was over. `cmd/alert-policy`'s tests keep the tails in step with the tiers. `scripts/kingdom-shutdown.sh` silences 30m of work before it stops anything, and `kingdom-startup.sh` 15m of warm-up (both best effort).

## Rules that cannot fire are deleted

A rule on a metric nothing emits is a false sense of coverage. On 2026-10-27
(S-WELL-SPRING Step 163) `monad.yml` (`MonadHbHDropRateHigh`, `BGPSessionDown`,
`BFDFailoverTriggered`, `RoutingHealthDown`) and `loadbalancers.yml` (seven
`HAProxy*`/`Nginx*` rules) were deleted: no binary emits the `unheaded_*`
series and no job scrapes `haproxy_*`/`nginx_*` (checked live: zero series).
`NodeExporterDown`, the one live rule among them, moved to `host.yml`. A
deleted rule comes back with its producer and a promtool test; the load
balancer rules return with an HAProxy/Nginx exporter.

On 2026-11-15 (S-WATCH-TRUE) the `heimdall` rule group and its tests went the
same way, with the `heimdall` scrape jobs in Prometheus and VictoriaMetrics and
the `sword` job in VictoriaMetrics: no host runs heimdall-daemon, and sword is
up only during a deploy. Their code and runbooks stay.

The same sprint added three things that can fire: `WotanTopicPermissionRefused`
(the refusal counter has a bounded `caller` label, and every listed caller's
series starts at zero so a first refusal counts); `ZhenSchedulerStalled` as two
rules under one name, `reason: absent` and `reason: stale`; and
`unheaded_host_events_total` from Vector, which the IOC audit runbook reads
(account changes, crontab edits, untrusted module loads, sudo commands, OOM
kills and segfaults).

## Dead-man's switch

Two alerts watch the watchers (ADR-100 section 4):

- **`AlertPipelineHeartbeat`** (named `Watchdog` until 2026-11-11) is always firing, urgency `none`, and firing is the healthy state. It mails no one; it should
  always be on Alertmanager's page. If it is missing, rule evaluation or
  delivery is broken and every quiet alert is suspect.
- **`HeartbeatMissing{host}`** pages when a watched host has not sent a
  heartbeat for 10 minutes. East POSTs `http://192.168.13.2:19131/heartbeat/east`
  every 2 minutes (`unheaded-heartbeat.timer`, token through `LoadCredential`);
  alert-mailer records it on a heartbeat-only listener and exports
  `unheaded_heartbeat_last_seen_timestamp_seconds`. West dying is not covered
  until a receiver outside both hosts exists.

Off until configured. To turn it on (the E-D host window):

1. Generate a token once and give both hosts the same bytes:
   west `ALERT_MAILER_SECRETS_DIR/heartbeat-token` (0400, uid 16710), east
   `/etc/unheaded/heartbeat.token` (0400 root).
2. `monitoring/.env` on west: `HEARTBEAT_HOSTS=east`,
   `HEARTBEAT_LISTEN=192.168.13.2` (only while the P2P address exists at
   boot: docker will not start a container whose published address is
   missing). `docker compose up -d alert-mailer prometheus alertmanager`.
3. East: install `scripts/monitoring/heartbeat.sh`, the sysusers line and
   `deploy/systemd/unheaded-heartbeat.{service,timer}`; enable the timer.

Runbook: `runbooks/observe/heartbeat-missing.yaml`.

**The pipeline's own receipt (ADR-147, ADR-116 R4).** A rule cannot report that its own evaluator is down, so the mailer does: Alertmanager hands it `AlertPipelineHeartbeat` every 5 minutes (`POST /v1/alerts/pipeline`, the first route in `alertmanager.yml`, from `pipeline: silent_after: 20m` in the policy). With no receipt for 20 minutes it mails "alert pipeline silent" once (Prometheus, Alertmanager or the route is down), and "alert pipeline back" once when receipts return. Both count against the caps, and both go out even when a cap is spent (nothing else would retry them; review 2026-11-15), at most four such mails a day. `unheaded_alert_mailer_pipeline_last_seen_timestamp_seconds` is the last receipt. Runbook: `runbooks/observe/alert-pipeline-silent.yaml`.

## A boot of the host

West's stack does not start at boot (Stevie, decision pack 2026-11-18 row 22, ADR-150 choice 15: "2 with plan to change later"): it stays down until a person starts it, and says so. When the host comes up, Prometheus, Alertmanager and the mailer are down with the stack, so no rule can report the boot. The host writes it down itself, and the mailer reads the record when it next runs:

1. **`unheaded-boot-event.service`** (host unit, [[Systemd-Units]]) runs `scripts/monitoring/boot-event.sh record` once, late in boot. It appends one JSON line to `/var/lib/unheaded/boot-event/boots.jsonl` (boot id, boot time, host name, how the boot before ended, the stack's state then; the newest 32 are kept) and writes `host_boot.prom` in huginn's textfile directory: `unheaded_host_boot_timestamp_seconds`, `unheaded_host_boot_previous_shutdown{state}` (1 on `planned`, `clean`, `unclean` or `unknown`) and `unheaded_host_boot_stack_up`. No rule reads those series, so Prometheus does not keep them; VictoriaMetrics does.
2. **alert-mailer** reads `boots.jsonl` when the digest is due (`BOOT_EVENTS_FILE`, a read-only mount) and gives each boot it has not reported one plain line, after the silent alert path's line if there is one and before the alerts. The subject gains `, west booted` (or `, west booted 3 times`).

The line, with the host name from the record (`BOOT_EVENT_HOST`, default the host's short name) and times in UTC:

```
<host> booted <YYYY-MM-DD HH:MM>Z; <stack>; previous shutdown: <planned|clean|not clean|unknown>
west booted 2026-11-21 01:44Z; stack down; previous shutdown: not clean
```

| `<stack>` | When |
|---|---|
| `stack down` | the newest boot; no container of the stack's compose projects runs now |
| `stack up since 2026-11-21 14:02Z` | the newest boot; every one runs now, the last of them started then |
| `stack partly up (12 of 23 containers running)` | the newest boot; some run |
| `stack down at boot (no current host state)` | the newest boot, but `host_state.prom` is missing, older than `boot.state_max_age` (5m), from before the boot, or Docker did not answer: the line says what the boot recorded (`down`, `up`, `partly up`, `state unknown`) |
| `stack down at boot` | an earlier boot (two boots since the last digest give two lines, oldest first) |

"Now" comes from `host_state.prom` (`HOST_STATE_FILE`), which `unheaded-host-state.timer` writes every 30 s whether the stack runs or not. "The stack" is the compose projects in `BOOT_EVENT_STACK_PROJECTS` (default `unheaded-dev`, [[Host-Settings]]); the monitoring project is left out, so with only the mailer started to get the digest out the line still reads `stack down`. The services in `BOOT_EVENT_ONESHOT` never count: one-shots (`volume-init`, `clickhouse-schema`, the default) and, once listed, services that run only on demand; a service stopped by design and not listed there makes the line read `stack partly up`.

| `previous shutdown` | Means |
|---|---|
| `planned` | an orderly shutdown with a planned-stop mark for `all` open at that time (`kingdom-shutdown.sh` and `maintenance.sh --planned` write one) |
| `clean` | an orderly shutdown (`reboot`, `poweroff`) with no such mark |
| `not clean` | no orderly shutdown was recorded: a power loss, a hang, a long press of the power key. The unit's `ExecStop` stamps `clean-shutdown` while systemd stops the system; a boot that finds no stamp for the boot before it says this |
| `unknown` | no earlier boot on record (the first boot after the unit was installed) |

**Reported once.** The digest that first carries a boot's line, sent or (in `mode: dry-run`) recorded in the outbox, puts its boot id in the mailer's state (`boots_reported` in `state.json`); no later digest repeats it. A digest a cap held back, or the relay refused, reported nothing: the next one carries the line. A boot never mails on its own; it is not on `mailer.immediate` and cannot be put there (it is not an alert).

**When the stack is started at boot** (the intended later change) nothing here changes: the unit still records each boot, and the same line then reads `stack up since ...`. What the boot recorded may be `partly up` (the unit can run while containers are still starting); the digest reads the state when it is written.

To turn it on for a host: install the unit (its header has the commands), then give the mailer the two directories in `monitoring/.env` and recreate it:

```
ALERT_MAILER_BOOT_DIR=/var/lib/unheaded/boot-event
ALERT_MAILER_TEXTFILE_DIR=/var/lib/unheaded/textfile
```

Unset, both mounts are an empty directory of the repository and the digest carries no boot line. Check: `cat /var/lib/unheaded/boot-event/boots.jsonl` (the record), `journalctl -u unheaded-boot-event -b` (one line per boot), `curl -s 127.0.0.1:19130/v1/outbox` (the digest as sent or as it would have been). The mailer's start line logs `boot_line: true` when `BOOT_EVENTS_FILE` is set.

## Containers, resources and the watchers (ADR-147)

Before ADR-147 no alert read a resource, a stopped container or the monitoring path. All of these are `urgency: none` in their rule files; the mail comes from `promote:` in the policy (SS1 A, 2026-11-15, taken on the plan's recommendation: Stevie to confirm). The container and unit series come from `unheaded-host-state.timer` through huginn, the cgroup series from huginn itself ([[Huginn|Service-Huginn]]), the rest from node_exporter and Prometheus.

| Alert | File | Fires when | Urgency | Runbook |
|---|---|---|---|---|
| ContainerStopped | `containers.yml` | a compose container that ran in the last 7 days is stopped for 2m, with no planned-stop mark | page | `container-stopped.yaml` |
| MemoryKill | `containers.yml` | `oom_kill` rises in `system.slice` or `unheaded.slice` (kept 30m) | page | `memory-kill.yaml` |
| HostOOMKill | `containers.yml` | `node_vmstat_oom_kill` rises anywhere (login sessions too) | none | `memory-kill.yaml` |
| ContainerUnhealthy | `containers.yml` | running and failing its healthcheck for 5m | none | `container-stopped.yaml` |
| ContainerCPUThrottled | `containers.yml` | over 25% of CPU periods throttled for 30m | none | `host-pressure.yaml` |
| ContainerMemoryNearLimit | `containers.yml` | over 95% of its memory limit for 30m | none | `memory-kill.yaml` |
| HostMemoryPressure | `resources.yml` | PSI memory full over 10% (5m rate) for 10m | page | `host-pressure.yaml` |
| HostSwapping | `resources.yml` | swap-in over 1,000 pages/s for 15m | ticket | `host-pressure.yaml` |
| HostSwapNearFull | `resources.yml` | swap over 80% used for 30m | ticket | `host-pressure.yaml` |
| HostIOPressure | `resources.yml` | PSI io full over 30% (15m rate) for 30m | ticket | `host-pressure.yaml` |
| HostCPUPressure | `resources.yml` | PSI cpu some over 50% (15m rate) for 30m | none | `host-pressure.yaml` |
| HostTemperatureNearCritical | `resources.yml` | a sensor within 5 C of its critical mark for 10m | ticket | `host-temperature.yaml` |
| SliceTasksNearMax | `resources.yml` | a slice above 80% of its task cap (`TasksMax`) for 5m; on west `user-1000.slice` (2,048) | ticket | `host-pressure.yaml` |
| UnitFailed | `resources.yml` | a watched unit is `failed` for 5m | page | `unit-restart.yaml` |
| UserUnitFailed | `resources.yml` | one of the operator's own (`systemctl --user`) `unheaded-*` or `zhen-*` units is `failed` for 10m | ticket | `unit-restart.yaml` |
| UserUnitsStale | `resources.yml` | nobody looked at them for 30 minutes | ticket | `unit-restart.yaml` |
| UserUnitsMetricsMissing, GitMirrorMetricsMissing | `resources.yml`, `backups.yml` | nothing reports the user units, or the mirror's age, at all, for 30m. A host without a mirror takes the entry out of `policy.yaml` | ticket | `unit-restart.yaml` |
| GitMirrorLate | `backups.yml` | the repository has not reached east for over 6 h, for 1h | ticket | `unit-restart.yaml` |
| UnitRestartLoop | `resources.yml` | 3 restarts in 30 minutes | ticket | `unit-restart.yaml` |
| HostStateStale | `resources.yml` | `host_state.prom` over 5 minutes old, or Docker did not answer | ticket | `monitoring-path.yaml` |
| VictoriaMetricsDown, HuginnDown | `watchers.yml` | `up` 0 for 5m (Prometheus scrapes VictoriaMetrics as job `victoria`) | ticket | `monitoring-path.yaml` |
| AlertMailerDown | `watchers.yml` | `up` 0 for 5m; it cannot mail about itself | none | `monitoring-path.yaml` |
| PrometheusRemoteWriteFailing | `watchers.yml` | samples refused, or the queue over 5 minutes behind, for 15m | ticket | `monitoring-path.yaml` |
| AlertmanagerNotReached | `watchers.yml` | notification errors or no Alertmanager discovered for 10m | none | `monitoring-path.yaml` |

`HostDiskFull` is promoted to a page and `HostDiskAlmostFull` and `NodeExporterDown` to tickets at the same time. Each bar comes from five days of west's own series (`resources.yml`'s header). Two rules that could not fire were repaired: **TraceCollectorHighLatency** now reads the share of flushes to Wotan over 100 ms from `trace_publisher_flush_duration_seconds` (the old `trace_collector_batch_latency_seconds` was never observed), and **VectorSinkDroppingEvents** reads every component's discards (the ClickHouse sink it read blocks and never discards; `well_logs` is the one that can).

### Schedules and modules (ADR-149)

| Alert | File | Fires when | Urgency |
|---|---|---|---|
| HealthSweepNotSucceeding | `schedules.yml` | the platform's health sweep has not succeeded for over a day (30m) | ticket |
| IOCAuditNotSucceeding | `schedules.yml` | the IOC audit has not succeeded for over 3 days (30m, and the stack has run for 2 h) | ticket |
| OSVFeedStale | `threat-feeds.yml` | osv-poller has not succeeded for over 3 days (30m) | none |
| ModuleListenerPublic | `modules.yml` | a module listens where the public side can reach it (1m) | page |
| ModuleListenerGuardNotRunning | `modules.yml` | the listener guard has not run for over 30 minutes (10m) | ticket |
| ZhenBackupStale | `modules/zhen/prometheus/rules/zhen.yml` | Zhen's database has had no set for over a day (30m) | ticket |

The two schedule rules read the platform's series (`unheaded_schedule_*`), not Zhen's. Zhen's own rules (`ZhenSchedulerStalled`, `ZhenBackupStale`) are loaded only while the switch is on.

## Postmortems

Blameless, in `docs/incidents/` from `docs/incidents/TEMPLATE.md`. Written
for an outage of Wotan, the dashboard, The Well or Zhen over 1 h, a silent
failure over a day, or a data-loss near miss; not for a page that cleared
inside the hour (the default until Stevie decides, ADR-100 question 3). Every
action item is an `M-###`, a finding, or "done: <commit>".

## Every expected signal has a row

`config/monitoring/expectations.yaml` lists what must be seen on each host, how long it may be missing and what that means (ADR-116); a unit, timer, job, page or backup with no row fails CI. [[Expectations]] has the fields and the counts.

Rules are generated from it (`go run ./cmd/warden rules`), one alert a row that a rule can judge, each with a twin for the series that is not there:

| Alert | Speaks for | Urgency |
|---|---|---|
| `ExpectedScrapeDown` | a scrape job down or gone | none (soak), then ticket |
| `ExpectedSeriesAbsent`, `ExpectedSeriesStale`, `ExpectedSeriesOver` | a series by its form: not there, a time too old, too much | none (soak), then ticket |
| `ServiceNotReady` | a service that is up and says it is not ready, or says nothing | none (soak), then ticket |
| `ExpectedLogSourceSilent` | a log source past its own window; a host's whole log for 30m | none (soak), then ticket |
| `ExpectedVolumeDrop` | a volume under a tenth of its usual for the hour | none (soak), then ticket |
| `ExpectedJobLate` | a scheduler's job with no success inside twice its period, or none ever | none (soak), then ticket |
| `ExpectedRunMissing` | a scheduled workflow that did not run | none (soak), then ticket |
| `ExpectationMissing`, `ExpectationsNotEvaluated` | what a live warden finds missing; a live warden that looks at too little or reports nothing | none (soak), then ticket |

Each carries `signal`, `kind`, `host` and `finding`. Every one is `urgency: none`; a promotion is a `promote:` entry in the policy, by alert name, after the soak week (ADR-116, D8). About 40 rows repeat a hand-written alert of this page: a scrape job its `...Down`, a time of last success its `...Late` or `...Stale`, six rows of form `over` their own (`AlertMailVolumeHigh`, `HostMemoryPressure`, `VectorBufferFilling` and others). Eighteen of those hand-written alerts are tickets today and one is a page; the generated rule of a pair reaches no receiver, so each event is still said once. No pair is cut before the promotion ruling: after a promotion by name both halves would stand in the one digest. `scripts/check-monitors-can-fail.sh` fails an alert, hand-written or generated, that no test fires. [[Expectations]], "The rules".

### Series made for it (S-MONITOR-MONITORS Phase 3)

Each is absent while its producer does not know: no line is "not known", never 0 and never the last value.

| Series | Producer | Says |
|---|---|---|
| `unheaded_service_ready{service}`, `unheaded_service_ready_checked_timestamp_seconds{service}` | every service, about itself (`pkg/httputil`; `READY_CHECK_INTERVAL` 15s, 1s to 2m; `READY_CHECK_TIMEOUT` 5s, 1s to 1m) | what its own `/ready` answers, and when that was asked. Two series a service. The ready rows read the first; `west/series/readiness-checked` reads the second, so a gauge nobody checks any more is a finding and not a 1. [[Expectations]], "ready" |
| `unheaded_kanban_board_last_change_timestamp_seconds` | kanban-app (`KANBAN_FRESHNESS_INTERVAL` 5m) | the newest change to any card, as the Well says ([[Kanban App|Service-Kanban-App]]) |
| `unheaded_user_unit_active{uid,unit}`, `unheaded_user_timer_last_trigger_timestamp_seconds{uid,unit}` | `unheaded-user-units.timer`, beside `unheaded_user_unit_failed` | whether the operator's own unit is active, and when a timer of theirs last fired: what the warden reads of a user timer |
| `unheaded_ci_run_finished_timestamp_seconds{workflow}` | `unheaded-ci-status.timer`, beside `unheaded_ci_run_success` (`CI_STATUS_SCHEDULED_RUNS` 100) | when a scheduled workflow last finished a scheduled run, failed or not. `workflow` is the file under `.github/workflows`, as the registry's workflow rows name it; the success gauge's is the display name. Both have a line only for such a file: a run GitHub makes up (Dependabot's) has a number in its name and would be a new series each time. GitHub's answer is held to bounds: a run dated more than `CI_STATUS_CLOCK_SKEW` (300s) ahead of now is not believed, a file name over 100 characters gets no line, and more than `CI_STATUS_MAX_WORKFLOWS` (64) workflows or an answer over `CI_STATUS_MAX_BYTES` (4 MB) leaves the old file as it was |
| `unheaded_ci_extra_run_finished_timestamp_seconds{repo,workflow}`, `unheaded_ci_extra_run_success{repo,workflow}`, `unheaded_ci_extra_workflow_active{repo,workflow}` | the same timer, in `ci_status_extra.prom`, for the public repositories in `CI_STATUS_EXTRA_REPOS` (none; at most 3, two questions each a run) | when a scheduled job of another repository last finished, whether it succeeded, and whether GitHub still runs it: the one that waits for the daily report. Names of their own, because `ci-develop` reads every `unheaded_ci_run_success`. A repository that does not answer leaves that file as it was |
| `unheaded_daily_report_configured`, `unheaded_daily_report_last_push_timestamp_seconds`, `unheaded_daily_report_checked` | `unheaded-daily-report.timer` | whether the daily report has somewhere to go, when the repository last took one (no line before the first), and, only with `DAILY_REPORT_COUNTS=on`, how many signals it says were checked ([[Warden|Service-Warden]], "The daily report") |
| `alertmanager_notifications_failed_total` and `up{job="alertmanager"}` | Alertmanager, scraped by Prometheus as job `alertmanager` since Phase 3 | whether Alertmanager could hand an alert to the mailer. Only Prometheus can reach it, so `remote_write` forwards what the keep list lets through |

No rule reads these until the generated rules of Phase 2 are loaded; Prometheus keeps a series only once a rule reads it (`scripts/gen-prom-keep-list.py`), VictoriaMetrics keeps them all.

## Every alert has a runbook

Every alert, generated or hand-written, carries `annotations.runbook_url`
naming a file in this repo: a repo path (`runbooks/observe/log-pipeline.yaml`)
or a GitHub blob/wiki URL to one. `scripts/check-prometheus-rules.sh` fails
otherwise (`go run ./cmd/alert-policy -runbooks`), with no baseline. A new
rule points at an existing runbook or comes with one (runbook/v1,
`status: draft`); `runbooks/observe/log-pipeline.yaml`,
`runbooks/security/kev-feed-stale.yaml`, `trace-collector-down.yaml` and
`high-latency.yaml` were written for the rules that had none (2026-10-27).

## When one arrives

`runbooks/observe/slo-error-budget-burn.yaml`. The mail's `Check:` line holds that SLO's first steps. If it fired and nothing was wrong, that is a false positive: fix the SLI or the objective in the policy.

### Tickets that ended unseen

Alertmanager says "resolved" once. An alert that ended while the stack was off was never said to have ended, and its ticket stayed in every digest (west, until 2026-12-26: 43 of 45, the oldest from 2026-11-15). Every five minutes the mailer asks Alertmanager (`ALERTMANAGER_URL`) what it holds, silenced and inhibited alerts included. A ticket that is missing from twelve answers in a row is closed, and the next digest says so: "ended unseen while the alert path was off", one line when there are more than five. An answer that fails changes nothing, and while no pipeline heartbeat comes the count starts again: an empty Alertmanager may only mean that Prometheus is down.

## Proven by

- `go test ./cmd/alert-policy ./cmd/alert-mailer`:
  - the cap, dry-run, the digest, two mails per incident;
  - a boot of the host: one line, reported once, two boots two lines, nothing in dry-run but the outbox (`boot_test.go`);
  - state across restarts;
  - header injection;
  - STARTTLS refusal;
  - the policy's refusals.
- `scripts/check-prometheus-rules.sh`: the SLO rule tests on two Prometheus versions.
- `scripts/monitoring/test-alert-path.sh`: Prometheus → Alertmanager → alert-mailer → an SMTP sink. It checks that:
  - urgency none mails no one;
  - a page is mailed once;
  - a ticket waits for the digest;
  - the cap holds.

  The meta-gate (`check-gates-can-fail.sh`) proves it fails when the default route pages.
- `scripts/monitoring/test-boot-event.sh`: the boot record against a fake `/proc`, Docker and systemd: planned, clean, unclean and unknown; the stamp only at a shutdown; one record per boot; the bounded history.
