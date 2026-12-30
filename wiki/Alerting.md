# Alerting

Only an SLO burning its error budget notifies anyone (ADR-100). Everything else is recorded, visible in Prometheus, Alertmanager and Grafana, and never sent. The aim is a handful of mails on a bad day and none on a good one.

## The one file

`observability/alerting/policy.yaml` decides what reaches a human:

- **SLOs**: each has a name, an objective (99.5% or 99% over 28 days), whether it can page, and a `good` expression that is 1 when the service is fine this minute. A missing series counts as bad.
- **mailer**: `mode` (`dry-run` or `send`), `delivery` (`digest` or `immediate`), `immediate` (alerts mailed at once whatever `delivery` says), `immediate_key_labels` and `immediate_key_window` (an immediate page is told apart by these labels as well as its name, and one key is mailed at most once per window: `[host, decoy, service, class, bait, method]` and `1h`, so a second decoy touched while the first one's page fires is mailed, the same decoy again within the hour is not; ADR-154 D8, KA-10), `max_per_day` (hard cap, 6), `max_per_hour` (3), `run_days` (raised caps on listed dates), `digest_at` (12:00) and `timezone` (America/Chicago), `daily_line` (`always` or `when-open`: [The daily line](#the-daily-line)).
- **canary**: `alert` and `window_utc`, the [delivery canary](#the-delivery-canary-and-its-receipt).
- **boot**: `state_max_age` (5m), for the digest's line about a boot of the host ([A boot of the host](#a-boot-of-the-host)).
- **beat**: `silent_after` (10m) and `immediate`, and under **mailer** `standby_delay` (30m): how a mailer judges a host by its warden's beats, and how two mailers share one digest a day ([Beats](#beats), [The standby](#the-standby)). Read by the mailer alone, and only where its environment names hosts.
- **page** timing, and **promote**: cause alerts that should notify anyway. Each entry needs a reason; the list is in the policy file.

After an edit: `go run ./cmd/alert-policy` regenerates `monitoring/prometheus/rules/slo.yml`, `monitoring/prometheus/rules/delivery-canary.yml` with its test, and `monitoring/alertmanager/alertmanager.yml`. CI fails if they are stale, or if a hand-written rule is not `urgency: none`. Then restart Prometheus and Alertmanager: `cd monitoring && sudo docker compose up -d --force-recreate prometheus alertmanager`, and the mailer: `docker compose up -d --force-recreate alert-mailer` where it is a container; where it is a host unit, install the policy as `/etc/unheaded/alerting/policy.yaml` and restart `unheaded-alert-mailer`.

**Prometheus keeps what its rules read (ADR-147 decisions 9, 10).** Every scrape job in `monitoring/prometheus/prometheus.yml` but `prometheus` and `alert-mailer` carries a `metric_relabel_configs` keep generated from the rules (`monitoring/prometheus/rule-series.txt`); 30 days of those, nothing else. After adding a rule that reads a new series: `python3 scripts/gen-prom-keep-list.py`. `scripts/check-prometheus-rules.sh` runs `--check` first and fails until you do; a reader of Prometheus' own API that needs a series no rule reads lists it in `monitoring/prometheus/keep-extra.txt`. A series every rule names with a `job` matcher (`job="wotan"`, `job=~"a|b"`) is kept only in those jobs, which then carry their own keep instead of the shared one (2026-11-22: the latency and error SLIs read only Wotan's and the dashboard's request histograms; the list file marks these `# only in job ...`). The `job` label must be the scrape job's name: a job that rewrites it would lose the series. `up` and `scrape_*` are made by Prometheus and always kept.

## Urgency

Every alert carries `urgency`:

| urgency | what happens |
|---|---|
| `page` | Mailed within about 2 minutes. One mail per incident, plus one when everything is clear, plus a reminder after 12 h if it is still burning. |
| `ticket` | Collected, then one digest mail at `mailer.digest_at` (12:00 America/Chicago since 2026-12-26, Stevie: an hour at which west is on; 09:00 before), every day with `mailer.daily_line: always` (the repository's policy since 2026-12-26); with `when-open` only if something is open, resolved since the last digest, or was held back by a cap, or the host booted and the digest has not said so yet. |
| `none` | Nobody. Every hand-written and every expectation rule in `monitoring/prometheus/rules/` (disk, logs, log-volume spam/silence, compliance, Well backups, KEV, trace collector, AlertPipelineHeartbeat, security detections in `detection.yml`: SSH login from a new source, SSH auth-failure bursts, outbound volume, …), except those the policy's `promote:` list names, each with its urgency there. DGA, beaconing and DNS tunnelling have no rule: there is no DNS query log source yet (threat register DET-01). |

`severity` (warning/critical) still describes how bad a cause is. It no longer decides who hears about it.

### One mail a day (`delivery: digest`)

The table above is `delivery: immediate`. Since 2026-11-17 the policy says `delivery: digest` (Stevie: "cap it to 1 digest email per day ... it's a lab"), and the mailer sends the noon digest and nothing else:

| What happens | Under `delivery: digest` |
|---|---|
| A page fires | Not mailed. `/v1/outbox` shows it at once with outcome `digest`; it is listed first in the next digest, under "Urgent", and the subject counts it: `[digest] 3 open (1 urgent)`. |
| A page resolves | One line under "Resolved since the last digest". |
| The alert path goes silent (`pipeline.silent_after`) | With `beat.immediate: true` (the repository's policy since 2026-12-25, the plan's Q1, Stevie's to flip): mailed at once, once an outage, because until it is back no intrusion mail can leave; the next digest opens with it as well while it lasts. A stack nobody has started since a planned boot (`boots.jsonl`: the newest boot is after the last receipt, and the one before it ended `planned` or `clean`) is not that: the digest says it. That excuses the time until the stack is started: once `host_state.prom` has shown it started for `pipeline.silent_after` (a container of `ALERT_STACK_PROJECT`, or more than half of the main stack) a path that is still silent is mailed at once. A boot after a power loss with the stack down is. Without the key: not mailed, the next digest opens with it and goes out for it even with nothing else open. Its return is one resolved line either way. |
| An alert of `mailer.immediate` fires | Mailed at once, [and owed until it has gone](#a-mail-at-once-that-cannot-go). |
| A ticket | As before. |
| The host boots (`unheaded-boot-event.service`) | Not mailed, under either delivery. The next digest carries one plain line for the boot, after the silent alert path's line if there is one, and goes out for it even with nothing else open: `west booted Nov 20 19:44 CST; stack down; previous shutdown: not clean`. One boot is reported once. See [A boot of the host](#a-boot-of-the-host). |
| A day with nothing open, resolved or held back, and no boot to report | With `daily_line: always`: one short mail, [the daily line](#the-daily-line). With `when-open`: none. |

To tune it, edit the `mailer:` block and restart the mailer (no regeneration: the generated files do not read these keys):

| Want | Edit |
|---|---|
| Pages by mail again | `delivery: immediate` |
| One alert mailed at once, the rest in the digest (an intrusion or an indicator of compromise from an IDS or IPS) | Promote it with `urgency: page`, then add its name to `immediate:`. `go run ./cmd/alert-policy --check` refuses a name that is not a promoted page. |
| More or fewer mails on a day when alerts are mailed at once | `max_per_day`, `max_per_hour`; for single dates, `run_days` |
| Another hour for the digest | `digest_at` |

`curl -s localhost:19130/v1/status` shows the delivery in force.

### The daily line

What was expected and what is missing, in the one digest (ADR-116 R8), from the newest [beat](#beats) of each host's warden and the mailer's own copy of the registry ([[Expectations]]). `GET /v1/line`, behind the webhook token, shows it as it would be sent now (`subject`, `text`).

```
[digest] 0 open, 2 missing

Checked 118 expected signals on west and 41 on east. 2 missing; 7 wait for a manual start.

- west/unit/unheaded-tyrin, since Dec 26 09:14 CST
  Tyrin is not running; the verdicts page is empty and the gate cannot read the register
...
```

- **"All present"** is said only of what is known now. It is withheld ("None of them is missing", and why) while a watched host was not heard for three beat intervals or was shut down, while a row could not be read or waits for a hand, while a warden went through other rows than the registry here gives it (another number of them, more left out for a module that is off than have a module, or another copy: the beat carries a hash of its rows; restart the warden after its registry is installed), and while this mailer cannot read its registry.
- **The missing ones** by name, the newest first, twenty at most and then a number. The id and the sentence are the registry's own (`absence:`), never the beat's: an id the registry here does not hold is counted and not printed.
- **What waits for a hand**: a page nobody can open is named every day it lasts, with what to start; units and containers once a boot.
- **What nobody looked at** is counted apart, with what is known of it: rows left out because their module is switched off; rows whose alert rule notes them and mails nobody yet (every generated rule starts at `urgency: none`), and rows whose alert is in the mail when it fires (promoted in the policy); rows judged in CI, by nothing yet, planned, waived. While no heartbeat of the alert stack comes, the line says that nothing is known of the rows only a rule judges.
- **The logs known not to arrive** are named once a week, one sentence for each cause (`cause:` in `config/logging/sources.yaml`), in the digest of `mailer.known_gaps_on` or the next one after it that goes; the other days say their number in one line.
- **One clock**: every time in a mail is in `mailer.timezone`.
- **`mailer.daily_line`**: `always` sends the digest every day, with nothing open too: the day it does not come is itself the sign. `when-open`, the default, adds the line to a digest that goes anyway. The repository's policy says `always` (the plan's Q2, on its recommendation 2026-12-26; Stevie's to flip).
- A mailer that starts after `digest_at` (the host was off at noon) waits up to three beat intervals for the wardens before it sends.

### The delivery canary and its receipt

Three things can be proven, and they are named apart:

1. **The path to the mailer**: a rule fired, Alertmanager routed it, the mailer took it. The pipeline's heartbeat, every 5 minutes, by a route of its own ([Dead-man's switch](#dead-mans-switch)); and once a day the canary, by the route tickets take.
2. **A mail the relay accepted**: the receipt.
3. **A mail you saw**: no machine here can prove that without reading your mailbox, which none does. The daily digest is for it: it comes every day, and the day it does not is the sign.

**The canary** (`canary:` in the policy) is one generated alert, `DeliveryCanary`, that fires every day from 16:00 to 17:00 UTC at urgency `ticket`. The mailer writes down that it came and lists it nowhere: no ticket, no count in a subject, no mail, no place under a cap. A rule knows no clock but UTC, so `--check` holds the window to `digest_at` for every day of the year: it ends before the digest is due and begins at most 6 h before. The rule fires only while a mailer that knows the canary is scraped (`unheaded_alert_mailer_last_delivery_timestamp_seconds`).

When the stack ran through the window (the pipeline's heartbeat came for 15 minutes of it) and no canary did, the next digest opens with "Delivery canary not seen since ...: the ticket route is broken", and goes for it. A stack that did not run in the window fired none and is no fault; past 26 h without one (or after the first digest, when none ever came) the digest says that in a line at its end. What to look at, in this order:

1. `curl -s 'http://127.0.0.1:9090/api/v1/query?query=ALERTS{alertname="DeliveryCanary"}'` between 16:00 and 17:00 UTC. Not firing: is the mailer scraped (`up{job="alert-mailer"}`), and is `delivery-canary.yml` loaded (Prometheus, Status, Rules)?
2. `http://127.0.0.1:9093`: there, and silenced or inhibited? `maintenance.sh` leaves it out of its silences; one made by hand on `urgency="ticket"` does not.
3. Alertmanager's log for the `ticket` receiver: a token (401) or an address the mailer is not on.

**The receipt.** When the relay accepts the day's digest the mailer appends one line to `receipts.jsonl` in its state directory (0640, the newest 90): the day, when, the canary's times if one came since the last, the mail's Message-ID without its domain. A digest that was refused, or that the relay took and never answered for, has none; neither has a page, nor a `dry-run`. `unheaded_alert_mailer_last_delivery_timestamp_seconds` is the newest one's time. Its age is a row of the registry ([[Expectations]], "delivery"), and its day is how the warden knows that a mailer that stopped had sent.

### A mail at once that cannot go

A page of the `mailer.immediate` list is written down as **owed** before it is sent, and leaves that list only when a mail told of it. Until then the mailer tries every minute, and the digest leads with it (subject `, 1 owed`). What keeps it: the relay refused it or did not answer, the caps held it, or the last page for the same key is under `mailer.immediate_key_window` old. These alerts end two minutes after the touch; the page goes all the same, at the first moment it can, and says so: `fired 10:05, has ended`, and how often if it fired again while it was owed. One mail carries everything that is owed. (Any other page, under `delivery: immediate`, that ends unmailed is a line in the digest.) The mail that says the alert pipeline is silent and the mails for a host's [beats](#beats) are owed in the same way.

- **What is news.** An alert that began at a time no mail has told of. Each alert is judged by itself, by its labels and its start, so one kind of traffic that keeps firing hides no other, and a clock that is moved hides none. It is judged the same when it is handed over only as ended: Alertmanager keeps its notification log over a night off and knows an alert there by its labels alone, so the touch of the next morning may reach the mailer two minutes later and only as "resolved". What was told is remembered for seven days (Alertmanager's log keeps five).
- **That it is over** is a line in the next digest and never a mail at once (Stevie, 2026-12-26). A page that is no intrusion, under `delivery: immediate`, still mails its end.
- **The digest is never held by a cap.** It is one a day and goes past a spent cap: held, anybody who can touch decoys before noon could switch it off every day.
- **How many mails an intrusion may cost.** One a key and window. As any mail while the caps are fresh (3 an hour, 6 a day; ends are not mailed). Then `mailer.immediate_past_cap` (4, at most 10) a day past a spent cap, each at once. Then one an hour (`mailer.immediate_key_window`), the first of them at once, that names every place touched since the last: `<the newest> and 9 more places touched (<other alert names> too)`. So a touch behind a flood is told inside an hour, and a flood is one mail an hour. The mails that say the alert pipeline is silent have four a day of their own past the cap.
- **A relay that refuses.** The mailer says so to its own warden (`no-relay`, since when, how many wait), and a standby on the other host mails that at once ([The standby](#the-standby)). "ok" there means that the last mail was accepted, or that nothing has been owed since.
- **A relay that takes mail and does not answer** has not refused it: outcome `unconfirmed`, counted against the caps, and neither delivered nor lost as far as anyone knows. The page stays owed: a second copy a minute later, then after an hour, two, and every four hours; any mail the relay accepts ends the wait. So a relay that is mended is found within four hours, one that refuses within a minute. After two such mails in a row the relay counts as broken: `/ready` names `answer`, the warden is told `relay-silent`, and the standby mails that at once. A digest is never handed over twice on one day; what it told is told again in the next one.
- **A process that ends inside a send** finds the mail owed and counted at its next start. A stop starts no further mail and waits for the one in flight (`TimeoutStopSec=90s`, over twice `SMTP_TIMEOUT`). A digest whose try left no outcome (`unknown`) is tried twice at most and never given to the standby.

`unheaded_alert_mailer_owed_pages`, `unheaded_alert_mailer_relay_refused_since_timestamp_seconds` and `unheaded_alert_mailer_relay_unanswered_mails` show it. In `/v1/outbox` a mail that fails again and again is one entry with `times`.

An alert that fires and ends while no mailer runs is told by nobody: Alertmanager hands over no resolution of an alert it could never hand over. The standby says that the alert path is down; the touch is in Prometheus and in the decoy's journal.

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

`alert-mailer` (uid 16710, `127.0.0.1:19130`) is the only thing that sends alert mail. Alertmanager hands it pages and tickets by webhook and holds no credentials. It runs as a compose service in `monitoring/` or, on west since 2026-12-26, as a host unit outside the stack: [Where the mailer runs](#where-the-mailer-runs).

```bash
curl -s 127.0.0.1:19130/v1/status    # mode, sent today / cap, held back, open tickets
curl -s 127.0.0.1:19130/v1/outbox    # last 50 mails: sent, dry-run, capped, failed, unchanged
curl -s 127.0.0.1:19130/v1/line | jq -r .text   # the daily line as it would be sent now
```

The words of an alert are not the mailer's own: a label may hold what somebody typed at a login prompt. So every label value, annotation and fingerprint is one line before anything reads it, from the webhook and from the state alike: each run of white space, control characters, line and paragraph separators, direction marks and characters that show as nothing is one space, a label value has at most 512 bytes and an annotation 900 (a cut one ends in `…`), and a label whose name is not plain text is left out. An alert cannot write a line of a mail by itself. A subject has at most 200 bytes, and a body line longer than a relay must take is broken and indented.

Its state (cap count, open tickets, outbox) lives in the `alert_mailer_data` volume, or for the host unit in `/var/lib/unheaded/alert-mailer`, and survives restarts.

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

3. Add to `monitoring/.env`, or for the host unit to `/etc/unheaded/alert-mailer.env` without the last line (none of these is a secret):

   ```
   SMTP_SMARTHOST=smtp.gmail.com:587
   SMTP_USERNAME=you@bellis.tech
   ALERT_MAIL_FROM=you@bellis.tech
   ALERT_MAIL_TO=you@bellis.tech
   ALERT_MAILER_SECRETS_DIR=/etc/unheaded/alert-mailer
   ```

4. In the policy, set `mailer.mode: send`, then commit and `docker compose up -d alert-mailer`; for the host unit install the policy and `systemctl restart unheaded-alert-mailer`.

STARTTLS is required, and a login over plaintext is refused. A relay error is not counted against the cap: Alertmanager retries.

### Critical alerts on Wotan (`alerts.critical`)

After the mail decision, mailed or not, the mailer publishes every critical notification (firing and resolved) and a snapshot of what fires every 5 minutes on the Wotan topic `alerts.critical`, signed with ML-DSA or not at all; every service on the bus holds changes while one fires (`pkg/critalert`, ADR-147 Phase 8). An alert that an outsider can fire at will (`CRITICAL_ALERT_OUTSIDER_ALERTS`: the six of the decoys, the canary and the traffic watch) holds Sword's deployments and Zhen's worker for `CRITICAL_ALERT_OUTSIDER_HOLD` (`1h`, `0s` to `168h`) from the first, however many follow; then they go on and say so in their log, until an hour has passed with none. Chaos experiments stay held while one fires. The message is metadata only: fingerprint, alert name, severity, status, host, start time. It is off until a host enrols, and a failure there never touches the mail. The enrolment steps, the signals that it works and what each failure looks like are in [[Wotan Topic Signing|Wotan-Topic-Signing]].

The mailer's settings for it, in `monitoring/.env` (the monitoring stack is started with `-f monitoring/docker-compose.yml`, so no override file is read). The host unit has them under the binary's own names, `WOTAN_ADDR` and `WOTAN_GRPC_ADDR` in `/etc/unheaded/alert-mailer.env` and the two key files in its drop-in ([[Wotan Topic Signing|Wotan-Topic-Signing]]):

| Variable | Default | Meaning |
|---|---|---|
| `ALERT_MAILER_WOTAN_ADDR` | unset: off | Wotan's HTTP address as the monitoring network reaches it: the host address its port is published on, `https://[fd00:dead:beef::1]:18000` on west |
| `ALERT_MAILER_WOTAN_GRPC_ADDR` | the same host, port 18001 | Wotan's gRPC address, `host:port` |
| `ALERT_MAILER_SECRETS_DIR` | an empty directory of the repository | the host directory with `smtp-password`, `heartbeat-token` and, for this, `alert-mailer.key` (Ed25519 service key) and `alerts-critical.key` (ML-DSA private key), each 0400 and owned by uid 16710 |
| `ALERT_MAILER_WOTAN_TLS` | `true` | TLS 1.3 to Wotan with the CA below. Anything else dials plaintext, where the service token is withheld off loopback: for a Wotan without TLS and without auth only |
| `ALERT_MAILER_WOTAN_CA_FILE` | `../configs/certs/dev/ca.pem` (relative to `monitoring/`) | the CA that signed Wotan's certificate; the default is the CA every service of the stack trusts. One file mount: a replaced CA is seen after the container is recreated |
| `ALERT_MAILER_WOTAN_CLIENT_DIR` | `../configs/certs/dev/alert-mailer` (relative to `monitoring/`) | the directory of `alert-mailer.pem` and `alert-mailer-key.pem` (readable by uid 16710): the certificate Wotan asks a caller for |
| `ALERT_MAILER_WOTAN_TLS_SERVER_NAME` | `wotan` | the name Wotan's certificate is verified against, since it does not carry the host address dialled (`WOTAN_TLS_SERVER_NAME`, [[Transport Cascade|Transport-Cascade]]). Verification is never off |

These settings are the Wotan client's. The mailer's webhooks (19130, for Alertmanager and the healthcheck) and old heartbeat (19131) stay plain HTTP whatever `ALERT_MAILER_WOTAN_TLS` says; a test in `cmd/alert-mailer` fails if that changes without the callers. The beats' listener (19133) is TLS by variables of its own ([Beats](#beats)).

Metrics on `127.0.0.1:19130/metrics`: `alert_mailer_critical_published_total` (accepted by Wotan; one more every 5 minutes at least), `alert_mailer_critical_publish_refused_total` (no usable signing key), `alert_mailer_critical_publish_errors_total` (Wotan down or refusing), `alert_mailer_critical_rebuild_errors_total` (Alertmanager's firing alerts not read; no snapshot goes out until one read succeeds).

## Planned work

A reboot or a stack restart burns budget like an outage does. Silence first:

```bash
scripts/monitoring/maintenance.sh 30m "reboot west"   # 30m of work, at most 24h
scripts/monitoring/maintenance.sh --list
scripts/monitoring/maintenance.sh --end
```

**Planned stops (ADR-147 decision 4).** A silence stops mail; the SLO budgets still burn. A planned-stop mark stops that too: `scripts/monitoring/planned-stop.sh all 30m` (or an SLO name, or one container's name) writes `unheaded_planned_stop_until_timestamp_seconds{scope}` into huginn's textfile directory (`planned_stop.prom`, root's: it uses `sudo -n` as a normal user). An SLO's `slo:good` counts a minute under a mark for its name or `all` as good when the mark is of one of its own hosts (`hosts:` in `observability/alerting/policy.yaml`; the host is huginn's label), so run the script on the host that stops: east's mark excuses nothing of west's. Where a part belongs to one host, `good` reads `$planned_<host>`: each host's half of `dashboard`, the offsite copy in `well-backups` (east's), and `kev-feed`, which one host is enough for, only when both are marked, and ContainerStopped stays quiet for the marked container; which generated alerts do is in [[Expectations]], "Planned stops". `planned-stop.sh --list` shows the marks; `--end [scope]` ends them. `maintenance.sh --planned 30m "why"` (or `--planned=<scope>`) silences and marks in one go; `maintenance.sh --end` ends both. `kingdom-shutdown.sh` marks `all` for 2 hours (`--planned 8h` for a longer planned stop, at most `planned_stop_max` of the registry, 30d: [[Expectations]], "Planned stops") and `kingdom-startup.sh` replaces it with 15 minutes of warm-up. It runs on every reboot (`kingdom-shutdown.service`), so its mark ends on its own: until 2026-11-15 it lasted 30 days, and a reboot with no startup muted ContainerStopped and read every SLO good for a month. A live mark still does that while it lasts: `planned-stop.sh --list` after a restart. The `alert-route` compliance probe (each link of the alert path asked directly) passes a link that is down under a mark for its container (`unheaded-prometheus`, `unheaded-alertmanager`, `unheaded-alert-mailer`, `unheaded-postgres`) or `all` only when the mark ends within `planned_stop.probe_max` in `observability/alerting/policy.yaml` (2h; `<n>m` or `<n>h`, 1m to 24h; absent: no mark counts), so a 2-hour shutdown mark reads as planned and a 30-day one still fails. `compliance-evidence` alone reads it.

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

## What the host did not expect

Since 2026-12-29 (S-POSTERN-GATE Phase 7): a tunnel client had run on west for three and a half days and nothing named it. Every minute `scripts/monitoring/host-inventory.sh` (`unheaded-host-inventory.timer`, [[Systemd-Units]]) compares the host with two lists, and every finding is a page:

| Alert | Fires when | Mail |
|---|---|---|
| HostTunnelSeen | a tunnel program (`HOST_TUNNEL_NAMES`: cloudflared, ngrok, tailscaled, zerotier-one, frpc, chisel, bore) or an `ssh` with `-R`, `-D` or `-w` runs outside a unit stated for it. Each process is an alert and a mail of its own (`process`: its id and its start) | at once |
| UnknownProxySeen | a service was reached through a proxy that its `HTTP_TRUSTED_PROXIES` does not name | at once |
| HostUnitUnexpected | a unit file or a drop-in that the units list does not name | digest |
| HostListenerUnexpected | a listener the listeners list does not name, or one on a wider reach than stated, for 10 minutes | digest |
| HostInventoryStale | for 5 minutes: the check has not run for 5 minutes (`finding="old"`), did not read one of its parts whole (`part`: a list, `ss`, a directory, or a limit was hit), or its series is not there on a host whose registry row asks for it (`absent`) | digest |

- **The lists** are `deploy/host-settings/<host>-units.txt` and `<host>-listeners.txt`, installed as `/etc/unheaded/host-inventory/units.txt` and `listeners.txt`. A new unit, drop-in or port on a host gets its row, with the reason, in the same change.
- **A tunnel is stated in one way**: the row of the unit it runs in names it in its second column, and covers one process of that kind. The unit is read from the process's cgroup. An `ssh -R` from a login, from a unit of another name, from a unit of the same name under a user's own manager or in a container is named, and so is a second one inside the stated unit.
- **Nothing of ours quiets the two that mail at once.** `maintenance.sh` silences the urgencies page and ticket, and these carry `none`, like every promoted alert; a planned-stop mark is in none of their rules; `never_quiet: true` in the policy refuses a snooze. `cmd/alert-policy/never_quiet_test.go` runs both scripts and holds it. A silence made by hand does quiet them: Alertmanager's API has no login on loopback, so any local account can silence anything (FND-051). `curl -s http://127.0.0.1:9093/api/v2/silences` lists what is silenced.
- **Dynamic ports** (`net.ipv4.ip_local_port_range`) are counted in `unheaded_host_listener_dynamic`, not named: UDP there, and TCP there on loopback. TCP there that others can reach is named.
- **Limits.** What is read of one process, and the time for all, is bounded, because any account can start processes. A limit that is hit is told as a tunnel. Settings: `/etc/unheaded/host-inventory/settings.env`, listed at the head of the script.
  - `ssh-unread`: an ssh whose options are too long to read, or hidden, as a master in the background does.
  - `past-the-limit`: more than `HOST_TUNNELS_MAX` (20) that no list states. The newest are named, and this one's `process` is the newest of the others and a checksum of them all. So a tunnel that starts is told by its name, whatever stands there already, and a process older than those that becomes one (a start survives `exec`) is told as a change among the others. A process that was told once is not told again, whatever it does later: treat each one named or counted as live until it is gone. When more than 20 start within a minute, those that are not among the newest are only counted.
  - `not-looked-at`: `HOST_INVENTORY_SECONDS` (10) were up. The options of the newest ssh are read first, so what is left out is the oldest; where the time was up before every process was looked at for its name, it is those with the lowest numbers, which may be new. It is told again each hour (`process` is `0-HOUR`).
- **A flood.** The mailer's caps hold, so false tunnels delay the mail about a true one, by up to an hour while nothing else spends the caps. A page of ten alerts or more begins with a line for each kind, the rarest first, with the newest three. A true tunnel among many false ones of its own kind is in the list below that and is not picked out: read `ps` by start time.
- **Not seen**: a tunnel program under another name, a forward set in an ssh config file, asked of a running master or typed at the `~C` prompt of a running ssh, an ssh that wrote over its own arguments, one that lives less than a minute between two runs, any tunnel while the kernel holds the read of one process's command line (the run ends at 60 s with nothing written, and `HostInventoryStale` says so in the digest; not seen on a real kernel), a listener that closes for a run every few minutes (the 10 minutes start again), which program holds a stated port, a server on a dynamic UDP port (counted only), unit files under `/usr/lib/systemd/system` (packages put them there; the package log has them), listeners inside containers and other network namespaces, a changed file of a listed unit (`scripts/check-host-settings.sh` compares some), user units and units made with `systemd-run` as such. What root on the host edits, root can hide.

When one arrives: find the process (`ps -eo pid,user,lstart,cgroup,comm`, `sudo ss -Hlptnu`) or read the unit (`systemctl cat`). If it is not yours, `runbooks/security/incident-response.yaml`.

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

On 2026-12-27 `WotanMessagesLostToReader` joined them, urgency `none`: a reader
of a Wotan topic came back for messages that had left the buffer
([[Wotan|Service-Wotan]], "Messages lost to a reader").

On 2026-12-28 `WotanSignedMessagesEvicted` joined them, urgency `none`: the
signed topics alone were over Wotan's memory budget and lost their oldest
messages ([[Wotan|Service-Wotan]], "Signed messages evicted").
`ChaosRevertFailing` joined them the same day, urgency `none`: a chaos fault on
west could not be taken back, or its revert could not be verified
([[Chaos Engineering|Chaos-Engineering]], "A revert that fails"). It reads the
new scrape job `chaos-controller`, and has no data until the controller on west
serves it.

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
  until a receiver outside both hosts exists. The warden's beat is the route
  that follows it ([Beats](#beats)); this one stays until east's old sender
  is retired.

Off until configured. To turn it on with the compose mailer (the host unit has these settings in `unheaded-alert-mailer.service.d/west.conf`):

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

**The pipeline's own receipt (ADR-147, ADR-116 R4).** A rule cannot report that its own evaluator is down, so the mailer does: Alertmanager hands it `AlertPipelineHeartbeat` every 5 minutes (`POST /v1/alerts/pipeline`, the first route in `alertmanager.yml`, from `pipeline: silent_after: 20m` in the policy). With no receipt for 20 minutes it mails "alert pipeline silent" once (Prometheus, Alertmanager or the route is down), and "alert pipeline back" once when receipts return. Both count against the caps, and both go out even when a cap is spent (nothing else would retry them; review 2026-11-15), at most four such mails a day. Under `delivery: digest` the first is mailed at once only with `beat.immediate: true`, and the second is a line in the digest ([One mail a day](#one-mail-a-day-delivery-digest)). `unheaded_alert_mailer_pipeline_last_seen_timestamp_seconds` is the last receipt. Runbook: `runbooks/observe/alert-pipeline-silent.yaml`.

## A boot of the host

West's stack does not start at boot (Stevie, decision pack 2026-11-18 row 22, ADR-150 choice 15: "2 with plan to change later"): it stays down until a person starts it, and says so. When the host comes up, Prometheus, Alertmanager and the mailer are down with the stack, so no rule can report the boot. The host writes it down itself, and the mailer reads the record when it next runs:

1. **`unheaded-boot-event.service`** (host unit, [[Systemd-Units]]) runs `scripts/monitoring/boot-event.sh record` once, late in boot. It appends one JSON line to `/var/lib/unheaded/boot-event/boots.jsonl` (boot id, boot time, host name, how the boot before ended, the stack's state then; the newest 32 are kept) and writes `host_boot.prom` in huginn's textfile directory: `unheaded_host_boot_timestamp_seconds`, `unheaded_host_boot_previous_shutdown{state}` (1 on `planned`, `clean`, `unclean` or `unknown`) and `unheaded_host_boot_stack_up`. No rule reads those series, so Prometheus does not keep them; VictoriaMetrics does.
2. **alert-mailer** reads `boots.jsonl` when the digest is due (`BOOT_EVENTS_FILE`, a read-only mount) and gives each boot it has not reported one plain line, after the silent alert path's line if there is one and before the alerts. The subject gains `, west booted` (or `, west booted 3 times`).

The line, with the host name from the record (`BOOT_EVENT_HOST`, default the host's short name) and times in `mailer.timezone`:

```
<host> booted <Mon D HH:MM ZONE>; <stack>; previous shutdown: <planned|clean|not clean|unknown>
west booted Nov 20 19:44 CST; stack down; previous shutdown: not clean
```

| `<stack>` | When |
|---|---|
| `stack down` | the newest boot; no container of the stack's compose projects runs now |
| `stack up since Nov 21 08:02 CST` | the newest boot; every one runs now, the last of them started then |
| `stack partly up (12 of 23 containers running)` | the newest boot; some run |
| `stack down at boot (no current host state)` | the newest boot, but `host_state.prom` is missing, older than `boot.state_max_age` (5m), from before the boot, or Docker did not answer: the line says what the boot recorded (`down`, `up`, `partly up`, `state unknown`) |
| `stack down at boot` | an earlier boot (two boots since the last digest give two lines, oldest first) |

"Now" comes from `host_state.prom` (`HOST_STATE_FILE`), which `unheaded-host-state.timer` writes every 30 s whether the stack runs or not. "The stack" is the compose projects in `BOOT_EVENT_STACK_PROJECTS` (default `unheaded-dev`, [[Host-Settings]]); the monitoring project is left out, so with only the mailer started to get the digest out the line still reads `stack down`. The services in `BOOT_EVENT_ONESHOT` never count: one-shots (`volume-init`, `clickhouse-schema`, the default) and, once listed, services that run only on demand; a service stopped by design and not listed there makes the line read `stack partly up`.

`host_state.prom` lies in the textfile directory, where every collector may replace every file, so the mailer believes it only as a regular file owned by the account that writes it (`HOST_STATE_UID`, root): not a link, not a pipe, at most 1 MiB. `boots.jsonl` must be a regular file of at most 256 KiB. A file that is there and is refused, or cannot be read, stops nothing: it is a warning in the log at once, the next digest goes out for it and says `The mailer refuses the host's host_state.prom since <time>: <why>. What it says is not known.` (subject: `a host file refused`), every day while it lasts and once more when it is over; the boot line reads as if the file were missing; and it is no proof that nobody has started the stack, so a silent alert path is then mailed at once after a planned night too. Both files are read before the mailer takes its lock, so a slow disk keeps no page waiting.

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

## Where the mailer runs

One binary, two ways (ADR-116, answer 2 of 2026-11-03). In the stack it is the compose service above. As a host unit, `deploy/systemd/unheaded-alert-mailer.service`, it is up when the stack is not, so it can say that the stack is not: enabled at boot, account `unheaded-alert-mailer` (uid 16710, the compose service's own, so the state it left in the volume is its own on the host), no capability, state in `/var/lib/unheaded/alert-mailer`. One or the other runs on a host, never both: each would count the day's cap from its own state. West's is the host unit since 2026-12-26 (`west.conf` and `west-beats.conf`; it takes the beats of west's warden). East has none yet.

What moves and what does not: the unit takes the same policy, the same relay settings and the same webhook token. Neither generated file changes. `monitoring/compose.mailer-host.yml` is an overlay that puts the compose mailer behind a profile nobody names and makes the name `alert-mailer` the containers' gateway address in Alertmanager and Prometheus:

```
monitoring/.env:   COMPOSE_FILE=docker-compose.yml:compose.mailer-host.yml
```

The move, on a host: stop the compose mailer; copy the volume `monitoring_alert_mailer_data` to `/var/lib/unheaded/alert-mailer` (cap count, open tickets, outbox, boots reported); install the binary, the unit, the host's drop-in and `/etc/unheaded/alert-mailer.env` (`deploy/systemd/alert-mailer.env.example`); `systemctl enable --now unheaded-alert-mailer`; then `docker compose up -d --no-build` with the overlay. Back: the overlay out of `COMPOSE_FILE`, `systemctl disable --now unheaded-alert-mailer`, the state copied back into the volume (`cp -a /var/lib/unheaded/alert-mailer/state.json` over the volume's, before the start: without it the old mailer sends the day's digest a second time and counts the day's mails from the move), `docker compose up -d --no-build`. A host with an input filter must let the stack's networks reach the gateway address on 19130 first.

**Where it may listen.** On a host every listener is on an address the settings name, loopback or private; the unspecified address, a public one and a name are refused at the start. `--in-container` (the image's entry point gives it) allows the unspecified address, because a container's publish line decides who reaches it. The webhooks on an address of the host that is not loopback need `WEBHOOK_TOKEN_FILE`, or the start is refused. An address the host does not hold yet (the containers' gateway before Docker is up, at boot) is tried again every `ALERT_MAILER_BIND_RETRY` while the others serve.

**Send-only (DP-710).** The unit may bind 19130, 19131 and 19133 and nothing else (`SocketBindDeny=any`), holds no capability, and no listener of the mailer speaks SMTP; `cmd/alert-mailer`'s tests hold the unit file to it.

**Nothing it serves waits for another program** (case (d) of ADR-116: on 2026-12-23 its `/metrics` hung behind Wotan). The Wotan client is built beside the listeners, each publish has 5 s, at most 16 webhooks' publishes wait at once and the rest are counted as failed; Alertmanager's API has 10 s; the relay has `SMTP_TIMEOUT` for the connection and again for the conversation. A mail in flight holds the mailer's state for that long at most: `/metrics`, `/health`, `/ready` and the beats do not wait for it, a webhook and `/v1/status` do.

**`--check-config`** loads the policy, the settings and every credential file as a start would, binds nothing, sends nothing, prints what would run with no secret in it, and exits 0, or 2 with what does not hold:

```
sudo systemd-run --wait --collect --pipe -p User=unheaded-alert-mailer -p EnvironmentFile=/etc/unheaded/alert-mailer.env \
  <the unit's Environment=, LoadCredential= and restrictions as -p> /usr/local/bin/alert-mailer --check-config
mode send, relay configured, 2 listeners
```

### What `/ready` says

`GET /ready` is 200, or 503 with the names of what does not hold (until 2026-12-25 it was a constant 200). `unheaded_service_ready{service="alert-mailer"}` is that answer on the scrape, and `ServiceNotReady` its rule. Nothing is asked when `/ready` is: it reads what the checks last found, and a check that has never run counts as failed.

| Name | Holds when |
|---|---|
| `tick` | one tick has ended with the state written, and the last one ended under five minutes ago (`unheaded_alert_mailer_last_tick_timestamp_seconds`): a main loop that stopped is said |
| `state` | the last write of `state.json` held, and a file can be made in the state directory |
| `beats` | the last write of `beats.json` held (with `BEAT_HOSTS`) |
| `certificate` | the beats' listener's certificate is inside its dates (with `BEAT_HOSTS`): past them no warden speaks to it |
| `policy` | the policy on disk still loads: a restart would not fail on it |
| `listeners` | every listen address is bound |
| `relay` | `mode: send`: the relay's port took a connection and greeted with 220, or took a mail since. One connection every `ALERT_MAILER_RELAY_PROBE_INTERVAL`; it reads the greeting, says `QUIT`, logs in nowhere |
| `password` | `mode: send` with a login: the password file is there, not readable by others, not empty |
| `send` | `mode: send`: the last mail handed to the relay was taken |
| `answer` | `mode: send`: the relay has not taken two mails in a row and answered neither |

### Settings

A flag wins over its variable. The relay's and Wotan's settings are above; the policy's keys are in `observability/alerting/policy.yaml`.

| Setting | Default | Meaning |
|---|---|---|
| `--addr`, `ALERT_MAILER_ADDR` | `127.0.0.1:19130` (`:19130` with `--in-container`) | the webhooks' listen addresses; the flag may be given more than once, the variable is a comma-separated list |
| `--heartbeat-addr`, `ALERT_MAILER_HEARTBEAT_ADDR` | `127.0.0.1:19131` (`:19131` with `--in-container`) | the old heartbeat's listen address, used with `HEARTBEAT_HOSTS` |
| `--beat-addr`, `ALERT_MAILER_BEAT_ADDR` | `127.0.0.1:19133` | the beats' listen addresses, used with `BEAT_HOSTS`; never the unspecified address |
| `--policy`, `ALERT_MAILER_POLICY` | `/etc/alert-mailer/policy.yaml` | the alerting policy |
| `--state-dir`, `ALERT_MAILER_STATE_DIR` | `/var/lib/alert-mailer` | `state.json` and `beats.json`, both 0600, and `receipts.jsonl`, 0640 |
| `ALERT_MAILER_REGISTRY` | `unset` | this host's copy of the registry of expected signals, read when the daily line is made: without it what is missing is counted and not named. The unit says `/etc/unheaded/expectations.yaml` |
| `ALERT_MAILER_LOG_SOURCES` | `unset` | the log sources the registry includes; the two go together |
| `--in-container` | off | the network namespace is a container's own |
| `--check-config` | off | print what would run and exit 0 or 2 |
| `SMTP_TIMEOUT` | `30s` | the relay's deadline, for the connection and again for the conversation; 1s to 2m |
| `ALERT_MAILER_PROBE_INTERVAL` | `1m` | how often the local checks of `/ready` run; 5s to 30m |
| `ALERT_MAILER_RELAY_PROBE_INTERVAL` | `10m` | how often the relay's port is asked; 1m to 6h |
| `ALERT_MAILER_RELAY_PROBE_TIMEOUT` | `5s` | how long that may take; 1s to 30s |
| `ALERT_MAILER_BIND_RETRY` | `15s` | how often an address the host does not hold yet is tried; 1s to 10m |
| `HOST_STATE_UID` | `0` | the account that writes `HOST_STATE_FILE`; a file of any other is refused and told ([A boot of the host](#a-boot-of-the-host)). In a container with a user namespace of its own, root's files there may show another number |
| `ALERT_STACK_PROJECT` | `monitoring` | the compose project of Prometheus and Alertmanager, looked up in `HOST_STATE_FILE`: tells a stack that was started after a planned boot and is broken from one nobody has started |
| `ALERT_MAILER_HOST` | unset | this mailer's own host; needed with `BEAT_HOSTS` |
| `ALERT_MAILER_ROLE` | `primary` | `primary` or `standby` ([The standby](#the-standby)); with `ALERT_MAILER_PEER` it must be set |
| `ALERT_MAILER_PEER` | unset | the host of the other mailer; set on the primary only once the standby runs |
| `BEAT_HOSTS` | unset: no beat is taken | the hosts whose wardens beat this mailer: `west,east`, or `west=warden-west,east=warden-east` to name the senders. With `ALERT_MAILER_PEER` set it must name this mailer's own host too, and `AUTH_TRUST_DIR` hold its warden's key, or the start is refused: a mailer that refuses its own warden reads, on the other host, as one that sent nothing |
| `AUTH_ALLOW_CALLERS` | unset | must list every sender of `BEAT_HOSTS` |
| `AUTH_TRUST_DIR` | `/etc/unheaded/trust.d` | the senders' public keys |
| `BEAT_TLS_CERT` | unset | the beats' listener's certificate, of the deployment CA; needed with `BEAT_HOSTS`; one outside its dates is refused at the start |
| `BEAT_TLS_KEY_FILE` | unset | its key, not readable by group or others |
| `BEAT_INTERVAL` | `2m` | the wardens' own beat interval, as this mailer is told: it bounds the two windows below; 10s to 1h |
| `BEAT_CLOCK_SKEW` | `5m` | how far ahead of this mailer's clock a time in a beat may be; 0 to 1h. The token is stricter: see [clocks](#beats) |
| `BEAT_MIN_INTERVAL` | `10s` | a beat sooner than this after the last one taken for its host is refused; under `BEAT_INTERVAL` |
| `BEAT_MAX_CONNS` | `16` | connections the beats' listener holds at once; 1 to 256 |
| `BEAT_MAX_CONNS_PER_SOURCE` | `4` | of those, how many one address may hold; one more is closed unread (`unheaded_beat_connections_turned_away_total`); 1 to `BEAT_MAX_CONNS` |
| `beat.silent_after` (policy) | `10m` | no beat from a host for this long is "silent"; 2m to 24h, at least two beat intervals |
| `beat.planned_max` (policy) | `24h` | how long a host whose warden said goodbye at a shutdown is `away` and not `silent`, from the first goodbye; 1h to 7d, not under `beat.silent_after`. Not the longest planned-stop mark, which is `planned_stop_max` of the registry ([[Expectations]]) |
| `beat.immediate` (policy) | `false` | the loss of the alert path is mailed at once, once an outage: by a standby when the primary's host is silent or its mailer does not answer, by the mailer that takes the alerts when it has had no heartbeat from Alertmanager for `pipeline.silent_after`. The repository's policy says `true` (the plan's Q1, taken on its recommendation 2026-12-25; Stevie's to flip) |
| `mailer.immediate_past_cap` (policy) | `4` | mails of the `immediate` list that may go past a spent cap in one day, each at once, counted apart; past them one a window; 0 to 10 |
| `mailer.daily_line` (policy) | `when-open` | `always`: the digest goes every day, with [the daily line](#the-daily-line); `when-open`: the line goes into a digest that goes anyway |
| `mailer.known_gaps_on` (policy) | `monday` | the weekday whose digest names the logs known not to arrive cause by cause, or `daily` |
| `canary.alert`, `canary.window_utc` (policy) | `none` | the [delivery canary](#the-delivery-canary-and-its-receipt)'s alert name and its window, `HH:MM-HH:MM` inside one UTC day, 30 minutes at least |
| `mailer.standby_delay` (policy) | `30m` | the standby's digest waits this long after `digest_at`, the primary gives the day up after half of it; 10m to 6h, and half of it at least `BEAT_INTERVAL` + `BEAT_CLOCK_SKEW`. With `ALERT_MAILER_PEER` set, `digest_at` + this + `beat.silent_after` must end before midnight |

## Beats

Every two minutes a host's warden ([[Warden|Service-Warden]]) posts one beat to its own host's mailer and to the other host's: counts, the ids of up to 50 missing signals, what its own mailer last told it. The mailer records when it last heard from each host by its own clock and judges silence by itself, so the judgement stands on a host with no Prometheus and while the stack is down (ADR-150, item 4). Off until `BEAT_HOSTS` names hosts, and a warden beats only with its `--beat-to` ([[Service-Warden]], "The beat").

```
POST https://<mailer>:19133/v1/beat/<host>      Authorization: Bearer <the warden's service token>
```

The route is on a listener of its own, which serves nothing else: TLS 1.3 with the strict key-exchange profile and a certificate of the deployment CA (`BEAT_TLS_CERT`, not the process's `UNHEADED_TLS_*`, which are the Wotan client's). A beat is authenticated by the sender's own service token (ADR-103), not a shared one as the old `/heartbeat/{host}` has: it carries findings, and a shared secret would let either host write the other's. Two bindings make that hold:

- **the audience is the mailer on its host**, `alert-mailer-<host>`: a token a warden minted for the other host's mailer opens nothing here, so a mailer cannot replay what it was sent;
- **the subject is the one identity `BEAT_HOSTS` gives the host**, `warden-<host>` unless named: one host's warden cannot speak for another, and one identity for two hosts is refused at the start.

A beat is hostile input. It is refused, with a status and one fixed word on `unheaded_beat_refused_total{reason}`, when there is no token that verifies (`auth`, 401), the token is for another audience or its caller is not allowed (`caller`, 403), the host is not expected or the body names another than the path (`host`, 403), the caller may not speak for the host (`sender`, 403), it comes sooner than `BEAT_MIN_INTERVAL` after the last (`rate`, 429), it is over 16 KiB (`size`, 413), it is not in the exact form `expectations.Beat` encodes (`malformed`, 400), it names a signal of another host `BEAT_HOSTS` names (`foreign`, 400; a warden also reports for hosts that have none, west for the Pi-hole), it carries a time ahead of the mailer's clock by more than `BEAT_CLOCK_SKEW` (`future`, 400), or its boot id and sequence do not move forward (`replay`, 409: an earlier boot, or a sequence not past the last). A goodbye (below) alone may come sooner than `BEAT_MIN_INTERVAL`. Nothing a sender wrote reaches a label or a mail, nor a log line of the mailer's own: a host is named from its settings, a state in its own words, a time by its clock. Two lines are not its own: the shared auth chain writes a refused request's path (decoded, at most 512 bytes, JSON-escaped), and `net/http` one for a failed handshake, of which one a minute reaches the journal and all are counted (`unheaded_beat_server_errors_total`). What is remembered (`beats.json`: last beat, boot, sequence, the 32 boots before) survives a restart; a record that cannot be read is put aside as `beats.json.refused` and said (`unheaded_beat_state_file_refused`).

The mailer answers its own host's warden with its role, its road to a mail (`ok`: the last mail was accepted, or nothing has been owed since; `no-receipt`: Alertmanager is silent; `no-relay`: the relay refuses mail that is owed, with since when and how many mails that go at once wait; `relay-silent`: it takes mail and does not answer, twice in a row; `unknown`), how many alerts it holds open, and the last day whose digest it dealt with; the warden carries that in its next beat, which is how the other mailer learns of it. The other host's warden gets no body.

**The states** (`unheaded_beat_state{host,state}`, 1 on the one that holds; `unheaded_beat_last_seen_timestamp_seconds{host}`; `hosts` and `role` in `GET /v1/status`):

| State | When | What the mailer does |
|---|---|---|
| `unknown` | no beat since this start, inside the window | nothing: not known is neither in order nor missing |
| `ok` | beating | closes an open outage: "in order again", once, in the next digest's resolved list |
| `silent` | no beat for `beat.silent_after`, counted from the later of the last beat and this start | records "`<host>` silent since `<time>`" once; it leads every digest while it lasts |
| `away` | its last beat was a goodbye: the host was shut down or rebooted in order. Until `beat.planned_max` has passed; then `silent` | nothing: a planned night opens no finding and is no mail. A digest that goes anyway has a line for it |
| `path-down` | beating, and its own mailer has no pipeline receipt, or its relay refuses or does not answer, or it does not answer its warden. Judged for the other host only: a mailer's own pipeline check speaks for its own | records "`<host>` up, alert path down" once; it leads every digest while it lasts |

One outage is from the first `silent` or `path-down` until `ok` or `away`; a change between the two is written down and is the same outage. Under `delivery: digest` nothing of this is a mail of its own, with two exceptions, both the **standby's** about the **primary's** host, under the caps:

- with `beat.immediate: true`, when that host is silent, its mailer does not answer its own warden, or its relay takes mail and does not answer: once per outage and at most once per `mailer.immediate_key_window`. Inside the window, or under a spent cap, the mail waits and goes as soon as it may if the outage still stands. The mail says that no digest comes from that host while it lasts, and none from here;
- whatever that key says, when the primary's relay refuses and mail that goes at once waits there (an intrusion page): at once, and again when more wait than were told of. A digest the relay refused is no mail at once: it goes by the day's rule.

A primary whose Alertmanager is silent mails that itself, and the standby does not repeat it. The primary never mails at once for a beat: its own alert path is whole when the standby's host is silent.

**A shutdown and a death.** At an orderly shutdown the warden sends one last beat with `leaving: true`, and only then: when systemd itself is stopping, not when the warden alone is stopped or restarted. A host that died, hung or was cut off sends none and is `silent` after `beat.silent_after`. So west powered off for the night is no mail, and west dead at 03:00 is one at 03:10. What this hides: a host that was shut down in order and then fails to come back is said only after `beat.planned_max`, counted from the first goodbye; a host that beats on with its goodbye for longer than `beat.silent_after` is judged like any other. A host shut down with its alert path broken is told as "still down" in the next digest, not as resolved.

**Clocks.** `BEAT_CLOCK_SKEW` bounds the times in a beat, not the token: a service token is refused when its sender's clock is more than 5 s ahead of the mailer's, or more than 5 minutes behind (`auth`); from half a minute behind some of its beats are. Two hosts further apart than that read as silent to each other while both are alive; the line that says so then adds how many requests the listener has refused since and when the last one was.

A clock that was set back does not shut a host out or hide it: a last beat ahead of the clock counts as heard now.

## The standby

Two mailers, one digest a day (Stevie, 2026-11-17; ADR-116 D15). The primary takes the alerts and sends the day's digest. The standby (`ALERT_MAILER_ROLE=standby`, with `ALERT_MAILER_PEER` the primary's host) runs on the other host, answers every webhook 503, and sends the day's digest only when the primary did not. What one knows of the other is what the other host's warden carries in its beats. With digest time D and `mailer.standby_delay` S:

1. **The day is split in time.** The primary may send the day's digest from D until D + S/2 and not after; the standby from D + S on and not before. The half of S between is longer than a beat takes to carry the primary's word across, clock difference included (the start is refused otherwise), so the two never write at once.
2. **A primary that could not send inside its time gives the day up**: outbox outcome `yielded`, its alerts stay open and lead tomorrow's digest, and it does not try again that day, so a relay that comes back at noon cannot make a second digest. A day with nothing to say is dealt with whenever it is found and is never given up. With no `ALERT_MAILER_PEER` there is nobody to give the day to and the mailer keeps trying all day, as before.
3. **The standby sends only on the primary's own word**, carried by its host's warden: a beat of that host, taken at or after D + S, that holds the primary mailer's answer (or says the mailer gave none) and whose digest day is not today. Its digest says `from the standby on <host>` and why; what the primary holds open is not in it.
4. **A beat that says the primary dealt with today** ends the standby's day with nothing sent, whenever it comes.
5. **When the standby cannot tell** (the primary's host is silent, or no beat with the primary's word comes for a whole `beat.silent_after`) **it sends no digest.** Silence does not say whether the primary is dead or only cut off, and a cut-off primary has sent its own. The standby writes `standby-held` in its outbox once a day and sends the moment a beat gives it rule 3's word. That the primary's host is silent is said apart: a line for the next digest, or with `beat.immediate` one mail at once per outage. A host that is `away` is held the same way, with no mail.
6. **A role is a setting, never the other host's word.** With `ALERT_MAILER_PEER` set there is no default: the start is refused until `ALERT_MAILER_ROLE` says which of the two this mailer is. Nothing a beat says makes a primary stop: inside its own time it sends whatever the other host claims of its mailer's role or day, so the key of the other host's warden cannot silence it. Each mailer tells its own warden its role and the beat carries it over, so two mailers set to the same role are seen on the first beat: `unheaded_alert_mailer_role_conflict` is 1 on both, the log says so, and every digest says so in its first line until one setting is changed. Two primaries each go on as primaries (two digests on a day both have something to say, each naming the fault). Of two standbys, neither of which takes an alert, the one whose host name sorts first sends the digest as a primary would, every day, so that one mail still says the settings are wrong. `unheaded_alert_mailer_role{role}` is the role acted in.

What this costs, and what it cannot do:

- **A relay that never answers** may lose the primary's digest. The day after such a digest is the standby's, whole: the primary sends nothing that day, so none is doubled; the day after that the primary tries again.
- **A primary that starts after its own time gives the day up.** With D 12:00 and S 30m, a west that is switched on at 13:00 finds its time over: the standby writes the day's digest, which says how many alerts west holds open, and those wait for the next day that west is up at noon. Before a standby runs, `mailer.digest_at` wants to be an hour at which the primary is on.
- A split in which the primary cannot send either, or a primary host that is dead, is a day with no digest: the missing mail is the signal (ADR-116 R8), and with `beat.immediate` the standby's one mail at once says why. Today east reaches the relay through west (ADR-150), so a dead west cannot be mailed about from east at all.
- A primary that sends its digest and stops within one beat interval, before its warden has asked it again, is still known to have sent: its warden reads the day from the [delivery receipts](#the-delivery-canary-and-its-receipt). Only a digest the relay took and did not answer for has no receipt.
- The standby believes the primary's host: a warden there that says "dealt with today" when its mailer did not keeps the standby quiet. That is the primary's own host speaking of its own mailer; the reverse, the standby's host silencing the primary, cannot happen (rule 6).
- Both mailers must read the same policy: `digest_at`, `timezone` and `standby_delay` decide whose turn it is, and the digest day is a day in `mailer.timezone`.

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
| AuditChainBroken | `schedules.yml` | the daily check of the Well's audit chain found it broken (5m) | ticket |
| AuditChainNotChecked | `schedules.yml` | that check has given no verdict for over 3 days (30m) | ticket |
| OSVFeedStale | `threat-feeds.yml` | osv-poller has not succeeded for over 3 days (30m) | none |
| ModuleListenerPublic | `modules.yml` | a module listens where the public side can reach it (1m) | page |
| ModuleListenerGuardNotRunning | `modules.yml` | the listener guard has not run for over 30 minutes (10m) | ticket |
| ZhenBackupStale | `modules/zhen/prometheus/rules/zhen.yml` | Zhen's database has had no set for over a day (30m) | ticket |
| ZhenAuditTrailMissing | `modules/zhen/prometheus/rules/zhen.yml` | zhen-agentd was started with `-audit-well` and has no trail, or its last record was refused (10m) | ticket |
| ZhenAuditRecordsLost | `modules/zhen/prometheus/rules/zhen.yml` | zhen-agentd dropped audit records on a full queue, or the Well refused them | ticket |

The schedule rules read the platform's series (`unheaded_schedule_*`), not Zhen's. Zhen's own rules (`ZhenSchedulerStalled`, `ZhenBackupStale`, `ZhenAuditRecordsLost`, `ZhenAuditTrailMissing`) are loaded only while the switch is on.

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

Each carries `signal`, `kind`, `host` and `finding`. Every one is `urgency: none`; a promotion is a `promote:` entry in the policy, by alert name, after the soak week (ADR-116, D8). Some rows repeat a hand-written alert of this page: a scrape job its `...Down`, a time of last success its `...Late` or `...Stale`, six rows of form `over` their own (`AlertMailVolumeHigh`, `HostMemoryPressure`, `VectorBufferFilling` and others). Where the policy promotes the hand-written half, the generated one reaches no receiver, so each event is still said once. No pair is cut before the promotion ruling: after a promotion by name both halves would stand in the one digest. `scripts/check-monitors-can-fail.sh` fails an alert, hand-written or generated, that no test fires. [[Expectations]], "The rules".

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

Prometheus keeps a series only once a rule reads it (`scripts/gen-prom-keep-list.py`), VictoriaMetrics keeps them all.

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
  - the cap holds;
  - the delivery canary comes by the ticket route, is listed nowhere, and is in the receipt of the digest the relay took;
  - two signals a warden finds missing are named in that digest, and a mailer whose warden was killed, or never spoke, does not say "all present".

  The meta-gate (`check-gates-can-fail.sh`) proves it fails when the default route pages, when the mailer takes the canary for a ticket, and when the line believes an old beat.
- `scripts/monitoring/test-boot-event.sh`: the boot record against a fake `/proc`, Docker and systemd: planned, clean, unclean and unknown; the stamp only at a shutdown; one record per boot; the bounded history.
