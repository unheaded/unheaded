# Expectations

Every signal the Kingdom expects to see has a row in `config/monitoring/expectations.yaml` (ADR-116). The row says how long the signal may be missing and what it means when it is. "No data" is never "fine": a thing that stops reporting is a finding, not a quiet day. A unit, timer, container, scrape job, page, backup or generated document with no row fails the build, and so does a row that names nothing in the tree.

`pkg/expectations` reads the file, `scripts/check-expectations.sh` is the gate, and `go run ./cmd/warden check` counts the rows. Log sources stay in `config/logging/sources.yaml` ([[Log Aggregation|Log-Aggregation]]) and come in by inclusion: one list, not two.

**State (2026-12-25).** The registry and its gate exist. The rules made from it, the warden that reads units, files and pages on each host, and the daily line are later phases of S-MONITOR-MONITORS. Until one is built, the rows it will judge count as *planned*, never as *covered*.

## A row

```yaml
  - signal: west/timer/unheaded-ci-status
    host: west
    kind: timer
    match: unheaded-ci-status.timer
    cadence: 10m
    max_silence: 2h
    absence: whether develop builds is not known; the last answer of GitHub is shown as if it were new
    owner: stevie
    runbook: wiki/Expectations.md#timer
    note: "the window is the ci-develop SLO's"
```

| Field | Meaning |
|---|---|
| `signal` | `<host>/<kind>/<name>`, unique. The name has at most 64 letters, digits and `@._-`, and holds no IP address: it becomes a label and a line of a mail |
| `host` | One of `hosts:` |
| `kind` | One of the sections below |
| `match` | What to look for; its form depends on the kind |
| `cadence` | How often it is due. For a timer and a scheduler job the gate compares it with the unit or schedule file. A minute is the shortest |
| `max_silence` | How long it may be missing: `<n>m`, `<n>h` or `<n>d`, above zero and at most 400d, never shorter than `cadence` and never more than ten times it (up to a day is always allowed). Left out, a default fills it |
| `absence` | What it means for a person that this is missing. At least 20 characters, one line; the signal's own name is refused |
| `owner` | Who looks |
| `runbook` | A file of the repository, with its section. Both must exist |
| `urgency` | `none` (the default) or `ticket`. A new row starts at `none` and is raised after a soak week. `page` is refused: it takes Stevie's word (ADR-100) |
| `status` | `expected` (the default), `"planned: <why>"` or `"waived: <why>"`. See [Waive or plan a row](#waive-or-plan-a-row) |
| `decided` | The ruling behind the row |
| `note` | Anything else, such as where the window comes from |
| `module` | The optional module the row belongs to (`modules/<name>`, ADR-149). Nothing is owed while its switch is off |

By kind:

| Field | Kinds | Meaning |
|---|---|---|
| `boot` | unit, container | `enabled`: owed, and enabled at boot. `manual`: started by hand by a ruling; while it is not started it is named after a boot, not reported missing |
| `scope` | unit, timer | `system` (the default) or `user` (`deploy/systemd/user/`) |
| `outside` | unit, timer, container | Why the tree holds no file for it (a unit of the distribution's) |
| `form` | series, volume | series: `present`, `timestamp` or `over`. volume: `counter` or `gauge` |
| `over` | series | With `form: over`, the PromQL that is true when there is too much of it |
| `produced_by` | series, volume, file | The unit or container that makes it |
| `min_volume` | file, volume | file: the least size in bytes. volume: the least median worth judging |
| `volume` | volume | The row's own baseline, in place of `defaults.volume` |
| `series` | job | The scheduler's last-success series; its label `job` is the `match` |
| `url`, `tls_name` | scrape, ready, page | What the host's warden asks: scheme, IP address, port and path. `tls_name` is the name the certificate must carry when it is not the address |
| `expect_status` | page | Statuses that also mean present, 200 to 499 |
| `depends_on` | ready, page | The signal of a `boot: manual` row on the same host. While that one is not started, nothing is owed. Nothing else excuses an absence |
| `service`, `job` | ready | The label and the scrape job of its readiness gauge; they go together |
| `instance` | scrape, ready | One target of a job that has several |
| `generator` | artifact | The script that writes it |
| `inputs` | artifact | What it is made from |
| `mirrors` | artifact | The document it is a copy of |

An unknown field, a field on the wrong kind, a duplicate signal and a second YAML document are refused. Every fault is named in one run.

## Defaults and hosts

| Key | Value | Used for |
|---|---|---|
| `heartbeat_max_silence` | 10m | heartbeats |
| `timer_factor` | 2 | a timer, file, series or artifact with a `cadence`: this many periods |
| `daily_max_silence` | 26h | the same with a cadence of one day; the delivery receipt |
| `ready_max_silence` | 5m | units, containers, scrapes, readiness, pages |
| `gap_max_age` | 30d | how long a log source may be a known gap before it is named |
| `volume` | below 0.10 of the median over 7d, 4 days needed | volumes |

These are the windows accepted on 2026-11-03. All must be set; none is assumed in the code. A row's own `max_silence` or `volume` wins. A scheduler job or a workflow may miss one slot: twice its cadence, daily ones too. A `volume` row, a `series` row without a cadence and an `artifact` row name their window themselves.

`hosts:` names each host and its warden: `planned`, `live`, or `none` with `watched_by: <host>`. Rules that read a warden's series exist only for a `live` one. The Pi-hole and the LAN devices (`lan`) have none and are watched from west.

## Counts

`go run ./cmd/warden check [--host H]` prints the rows by host and kind:

| Column | Meaning |
|---|---|
| COVERED | expected, and something evaluates it today (`pkg/expectations/evaluators.go`; a warden's rows only where it is `live`) |
| PLANNED | `status: planned`, or expected and evaluated by nothing yet |
| WAIVED | `status: waived`, and log sources that ship but have no window (`max_silence: n/a`) |
| GAP | log sources known not to arrive (`gap`, `blocked:`) |

| Option | Default | |
|---|---|---|
| `--root` | `.` | the repository; empty for an installed copy, where runbook links are not checked |
| `--registry`, `WARDEN_REGISTRY` | `config/monitoring/expectations.yaml` under `--root` | the file |
| `--log-sources`, `WARDEN_LOG_SOURCES` | the registry's `include.log_sources` | the log sources, where the include's path is not there |

## Waive or plan a row

- **Tune**: give the row its own `max_silence` and say in `note` where the number comes from. Never loosen a default for one row.
- **Plan**: `status: "planned: <why>"` when the thing is wanted and not there yet. Say what it waits for.
- **Waive**: `status: "waived: <why>"` when nothing will ever judge it: a one-shot, a demo, a unit no host runs.

Both satisfy the gate, need a reason of at least 8 characters, are evaluated by nothing, and are counted apart, so they stay in sight. When the thing is gone from the tree, delete the row: a stale one fails.

## The gate

`scripts/check-expectations.sh` runs the tests of `pkg/expectations`. The first check on a red run is the message: it names the file or the row.

| Looked for | Needs |
|---|---|
| `deploy/systemd/*.timer`, `user/*.timer` | a `timer` row |
| every other `.service`, `.path`, `.socket`, `.target` there | a `unit` row. A service with a timer of its own name is spoken for by the timer's row. A oneshot with no timer needs a row too, usually waived: it can never be owed as active |
| services of `docker-compose.yml` and `monitoring/docker-compose.yml` | a `container` row |
| jobs of `monitoring/prometheus/prometheus.yml`, `config/victoria/scrape.yml` and `modules/*/prometheus/scrape/*.yml` | a `scrape` row; one a target when the first of these files that has the job gives it several |
| workflows with a `schedule:` | a `workflow` row |
| `scripts/gen-*`, `scripts/generate-*` | an `artifact` row with that `generator` |
| programs under `cmd/` with an `*.html` file or a page in their Go source | a `page` row |
| programs under `cmd/` and `services/` that serve something | a `ready` row, waived when it has no `/ready` |
| units named backup, drill, offsite or mirror | a `file`, `series` or `volume` row with that `produced_by`: a timer that fires proves nothing about what it left |
| jobs of `configs/zhen-schedules.yaml` | a `job` row |
| hosts with a warden | a `heartbeat` row |

An enumerator that finds nothing fails. A timer's cadence is compared when its unit uses one `OnCalendar=` of a known form (`daily`, `weekly`, `*-*-* HH:MM`, `Sun *-*-* HH:MM`, `*-*-* H/N:MM`, `*:M/N`) or one `OnUnitActiveSec=`; any other form is not compared.

The gate cannot know on which host a unit is installed: a row for one host satisfies it. Rows for a second host are kept by hand.

Overrides, for the meta-gate: `EXPECTATIONS_FILE`, `EXPECTATIONS_UNITS_DIR`, `EXPECTATIONS_COMPOSE`, `EXPECTATIONS_SCRAPE`, `EXPECTATIONS_WORKFLOWS`, `EXPECTATIONS_SCRIPTS`, `EXPECTATIONS_CMD`, `EXPECTATIONS_SCHEDULES` (lists are separated by colons).

## Kinds

Each section is where an alert about that kind leads. "Will be judged by" names what a later phase builds.

### scrape

`match` is a scrape job. Missing: Prometheus gets no figures from the program, so every alert that reads them is blind. Will be judged by a rule on `up` and, with `url`, by the warden: a `/metrics` that never answers is a finding of its own.

1. `curl -s 127.0.0.1:9090/api/v1/targets | jq -r '.data.activeTargets[] | select(.health != "up") | .labels.job + " " + .lastError'`
2. Is the program up: its `unit` or `container` row, then `systemctl status` or `docker ps`.
3. Its log: `journalctl -u <unit> -n 50` or `docker logs --tail 50 <container>`.

### series

`match` is a series, with at most one set of label matchers. `present`: it must exist. `timestamp`: its value is a Unix time that must not be older than `max_silence`. `over`: too much of it is the finding; a counter that has never counted has no series yet, which is no finding by itself. Will be judged by rules.

1. Ask for it: `curl -s 127.0.0.1:9090/api/v1/query --data-urlencode 'query=<match>'`.
2. No answer: read `produced_by`, then its log and its textfile in `/var/lib/unheaded/textfile`.
3. An old time: the job runs and fails, or does not run. `systemctl list-timers <unit>` and `journalctl -u <unit>`.

### unit

`match` is a unit file's name, an instance for a template. Missing: it is not active, or not enabled and will not come back after a boot. Will be judged by the warden.

1. `systemctl status <unit>`
2. `journalctl -u <unit> -b -n 50`
3. `systemctl is-enabled <unit>`. A unit that gave up needs `systemctl reset-failed <unit>` before it starts ([[Systemd Units|Systemd-Units]], "Start limits").

### container

`match` is the container's name. West does not start the stack at boot (ADR-150, answer 15). Will be judged by the warden, from `host_state.prom`; it never opens the Docker socket.

1. `docker ps -a --filter name=<container>`
2. `docker logs --tail 50 <container>`
3. All of them gone: west booted or the stack was stopped. `scripts/monitoring/planned-stop.sh` says whether on purpose.

### timer

`match` is a timer. Missing: it is not active or enabled, its service failed, or it last fired longer ago than `max_silence`. What it leaves behind has rows of its own (`series`, `file`). Will be judged by the warden.

1. `systemctl list-timers --all <timer>` (`systemctl --user` for `scope: user`)
2. `journalctl -u <service> -n 50`
3. By hand: `systemctl start <service>`

### file

`match` is an absolute path on the host. Missing: it is not there, older than `max_silence`, or smaller than `min_volume` bytes. Will be judged by the warden and, for a textfile, by a rule on `huginn_textfile_mtime_seconds`.

1. `ls -l <path>`
2. The unit in `produced_by`: `systemctl status`, `journalctl -u`.
3. Disk space and permissions of its directory.

Backups: [[Well Backups|Well-Backups]].

### artifact

`match` is a document in the repository. Missing: it is not there, or its `inputs` changed and it did not follow inside `max_silence`; a copy no longer says what the document it `mirrors` says. Will be judged in CI. The rows stand under west by convention.

1. `git log -1 -- <match>` against `git log -1 -- <inputs>`
2. Run its `generator`, or the command in `note`.
3. Read the diff before committing it.

### ready

`match` is a program's directory. Missing: the program runs and says it cannot do its work, or says nothing. Will be judged by a rule on the readiness gauge (`job`, `service`) and by the warden (`url`).

1. `curl -sk <url>`: the body names the dependency that is down.
2. That dependency's own row.
3. A program that stays not ready after its dependency is back: restart it.

### page

`match` is the program that holds the page; `url` goes through the front a person uses. Missing: 502, 503, 504 or no answer: the front stands and nothing is behind it. 200, a redirect to the login or 401 is a page. Will be judged by the warden.

1. `curl -sk -o /dev/null -w '%{http_code}\n' <url>`
2. The program behind the front: its `unit` or `container` row, and `depends_on`.
3. The front's own log.

### log-source

A row of `config/logging/sources.yaml`; its signal is `<host>/log-source/<name>`. A `shipped` one is missing when no line has arrived for its own `max_silence` while its host still ships, or when none ever did. `gap` and `blocked:` rows are known not to arrive: they need `since:`, the day that was first known, are counted, and are named once older than `gap_max_age`. Excluded rows are not expected. A device is named by the last part of its address, under `lan`. Will be judged by a rule, and for the relay's sources by the warden.

1. On the host: `journalctl -u <match> -n 5`. Lines there and none in the store: shipping is broken.
2. A relay source: `curl -s 127.0.0.1:9599/metrics | grep last_seen`.
3. Vector: `docker logs --tail 50 unheaded-vector`, and [[Log Aggregation|Log-Aggregation]].

### volume

`match` is a counter or gauge whose size matters. Missing: it is still there and has fallen below a tenth of its usual size for that hour. DNS volume is one total: no figure per client. Will be judged by a rule.

1. Draw it over 8 days in Grafana.
2. What feeds it: `produced_by`, and the sources before that.
3. A quiet week is not a fault: raise `min_volume` or give the row its own `volume`.

### job

`match` is a job of a scheduler inside a program. Missing: its last success is older than twice its period, or it never had one, while the scheduler itself still ticks. Will be judged by a rule in the module's own rules directory. `configs/zhen-schedules.yaml` holds no job today.

1. `curl -s 127.0.0.1:20111/api/v1/scheduler/list` with a token, or the cards of type `scheduled-run` on the board.
2. A refused runbook (`zhen_scheduler_job_refused`): it is not approved ([[Runbooks]]).
3. `journalctl -u zhen-agentd -n 100`

### workflow

`match` is a file in `.github/workflows` with a schedule. Missing: no run has finished for twice its period. Counted, not named, until CI is fixed (ADR-147 decision 4). Will be judged by a rule.

1. The repository's Actions page: GitHub switches off a schedule after 60 days without a commit.
2. The last run's log.
3. `systemctl status unheaded-ci-status`: west may be the one that does not know.

### heartbeat

`match` is the series that says when the other host was last heard. East to west is judged today by `HeartbeatMissing` ([[Alerting]], "Dead-man's switch"); west to east waits for a mailer on east.

1. Is the host up: `ping`, then `ssh`.
2. Up: `systemctl status unheaded-heartbeat.timer` there.
3. The way between them: `wg show`, `ip route`.

### delivery

`match` is the time the relay last accepted a mail. Missing: no mail has left for over a day, and silence means nothing. Will be judged by a rule and by the receipt's age.

1. `curl -s 127.0.0.1:19130/ready` and `docker logs --tail 50 unheaded-alert-mailer`
2. The mailer's outcomes: `unheaded_alert_mailer_messages_total`.
3. The relay's own answer, in the log line of the last try.

## The beat

`pkg/expectations/beat.go` holds what a host's warden will tell both mailers: host, boot id, sequence, how many signals were checked, missing and unreadable, up to 50 missing signal ids with their times, the units waiting for a manual start, the state of its own alert path, and the day of the last digest. At most 16 KiB; no log text, no address, no free words. A beat that contradicts itself is refused.

---

> **Source:** [ADR-116](../docs/adr/ADR-116-monitor-the-monitors.md) · [`config/monitoring/expectations.yaml`](../config/monitoring/expectations.yaml) · [`pkg/expectations`](../pkg/expectations)
