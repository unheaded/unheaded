# Expectations

Every signal the Kingdom expects to see has a row in `config/monitoring/expectations.yaml` (ADR-116). The row says how long the signal may be missing and what it means when it is. "No data" is never "fine": a thing that stops reporting is a finding, not a quiet day. A unit, timer, container, scrape job, page, backup or generated document with no row fails the build, and so does a row that names nothing in the tree.

`pkg/expectations` reads the file, `scripts/check-expectations.sh` is the gate, and `go run ./cmd/warden check` counts the rows. Log sources stay in `config/logging/sources.yaml` ([[Log Aggregation|Log-Aggregation]]) and come in by inclusion: one list, not two.

**State (2026-12-25).** The registry and its gate exist; so do the series that rows needed and nobody made (readiness as a gauge, the board's freshness, user timers, scheduled CI runs, Alertmanager's counters: [[Alerting]], "Series made for it"), and the warden that reads units, files and pages on a host ([[Warden|Service-Warden]]), which is installed on no host yet. The rules made from the registry and the daily line are other phases of S-MONITOR-MONITORS. Until an evaluator is built, and for a warden until its host is `live`, the rows it will judge count as *unwatched*, never as *covered*.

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
| `cadence` | How often it is due. A `timer`, `file`, `workflow`, named `job` and `form: timestamp` row must have one; it is refused where nothing is periodic (`artifact`, job `*`, the other forms of a series). The gate compares it with the timer, the timer of `produced_by`, the schedule file or the workflow's cron. A minute is the shortest |
| `cadence_from` | Where the cadence comes from when the tree has no schedule to hold it against (a program's own `--interval`, a chained start). Required then, refused otherwise. Such a row's `max_silence` also has a ceiling, `stated` |
| `max_silence` | How long it may be missing: `<n>m`, `<n>h` or `<n>d`, above zero. With a `cadence`: never shorter than it and never more than ten times it (up to a day is always allowed). Without one: at most the kind's ceiling (`defaults.ceilings`). Left out, a default fills it |
| `clock` | What `max_silence` counts. `wall` (the default): every hour. `host-up`: only the hours the host was up. See [Which hours count](#which-hours-count) |
| `absence` | What it means for a person that this is missing. At least 20 characters, one line; the signal's own name is refused |
| `owner` | Who looks |
| `runbook` | A file of the repository, with its section. Both must exist |
| `urgency` | `none` (the default) or `ticket`. A new row starts at `none` and is raised after a soak week. `page` is refused: it takes Stevie's word (ADR-100) |
| `status` | `expected` (the default), `"planned: <why>"` or `"waived: <why>"`. See [Waive or plan a row](#waive-or-plan-a-row) |
| `since` | `planned`, `waived`: the day that was last decided, `YYYY-MM-DD`, not to come. Required there and refused elsewhere |
| `decided` | The ruling behind the row |
| `note` | Anything else, such as where the window comes from |
| `module` | The optional module the row belongs to (`modules/<name>`, ADR-149). Nothing is owed while its switch is off |

By kind:

| Field | Kinds | Meaning |
|---|---|---|
| `boot` | unit, container | `enabled`: owed, and enabled at boot. `manual`: started by hand by a ruling; while it is not started it is named after a boot, not reported missing |
| `scope` | unit, timer | `system` (the default) or `user` (`deploy/systemd/user/`) |
| `outside` | unit, timer, container | Why the tree holds no file for it (a unit of the distribution's, a container made by hand) |
| `runtime` | container | `docker` (the default) or `lxd`, which needs `outside` |
| `form` | series, volume | series: `present`, `timestamp` or `over`. volume: `counter` or `gauge` |
| `over` | series | With `form: over`, the PromQL that is true when there is too much of it. `max_silence` is then how long it must hold, as `for:` in a rule, and has to be given. It must read the series of `match`, with the same `host` or `instance` label, compare it with something, close its brackets and hold no comment: such a row has no absence to be missed by, so one that is about nothing would be quiet for ever |
| `produced_by` | series, volume, file | The unit or container that makes it |
| `min_volume` | file, volume | file: the least size in bytes. volume: the least median worth judging |
| `account` | file | The account that writes the file: a name of the host's own accounts, or a number. A file anybody else owns is missing; a directory many accounts may write to makes that worth saying. An account the host does not have is refused when its warden starts. Left out, the owner is not asked |
| `volume` | volume | The row's own baseline, in place of `defaults.volume` |
| `series` | job | The scheduler's last-success series; its label `schedule` is the `match` |
| `refused` | job `*` | The series that is there for every job, 1 for a refused one |
| `url`, `tls_name` | scrape, ready, page, job `*` | What the host's warden asks: scheme, IP address, port and path. A `ready` one ends in `/ready`: `/health` answers 200 while a program cannot do its work. `tls_name` is the name the certificate must carry when it is not the address |
| `expect_status` | page | Statuses that also mean present, 200 to 499 |
| `depends_on` | ready | The signal of an expected `boot: manual` unit row on the same host. The signal must be a `unit` row with a unit file in the tree. While that unit is not started the row waits: the beat counts it and names it. Nothing else excuses an absence |
| `behind` | page | The same for a page. While that unit is not started the page is named as waiting for a manual start. See [page](#page) |
| `hand_why` | ready, page | Why the row hangs on a unit that starts another program than its own. Required then, refused otherwise |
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
| `timer_factor` | 2 | a timer, file or series with a `cadence`: this many periods |
| `daily_max_silence` | 26h | the same with a cadence of one day; the delivery receipt |
| `ready_max_silence` | 5m | units, containers, scrapes, readiness, pages |
| `gap_max_age` | 30d | how long a log source may be a known gap before it is named |
| `review_after` | 90d | how long a row may stay planned or waived before it is named again |
| `host_up_limit` | 14d | where a `host-up` window ends by the wall clock, or twice the row's own `max_silence` if that is longer |
| `ceilings` | unit, container, scrape, ready, page, series, volume, heartbeat 1d; delivery 3d; log-source, job 14d; artifact 30d; stated 7d | the longest `max_silence` of a row with no cadence, and of one with `cadence_from`. Raise one here when a host of yours needs it, for the whole kind |
| `volume` | below 0.10 of the median over 7d, 4 days needed | volumes |

These are the windows accepted on 2026-11-03. All must be set; none is assumed in the code, which only bounds them: a ceiling at most 30d, `gap_max_age` and `review_after` 180d, `host_up_limit` 60d. A row's own `max_silence` or `volume` wins. A scheduler job or a workflow may miss one slot: twice its cadence, daily ones too. A `volume` row, a `series` row without a cadence and an `artifact` row name their window themselves.

`hosts:` names each host and its warden: `planned`, `live`, or `none` with `watched_by: <host>`. Rules that read a warden's series exist only for a `live` one. The Pi-hole and the LAN devices (`lan`) have none and are watched from west.

`on_hosts:` lists every `<kind>/<name>` that has rows on more than one host, and every instance of a template unit, with its hosts. The gate holds the list and the rows together both ways: a row that goes is named, and so is a second host that is not listed. A log source is not listed; `sources.yaml` is its own list.

## Which hours count

West is off on many nights and east may be off for days. `clock` says what the window counts:

| Value | Missing when | For |
|---|---|---|
| `wall` | now minus the last time is more than `max_silence` | everything that is caught up after a boot, or that should not be old whatever the reason |
| `host-up` | the hours the host was up since the last time add up to more than `max_silence`, or the last time is longer ago than `host_up_limit` by the wall clock | a timer with `Persistent=false`; every log source |

The hours count from the last run, across boots, never from the last boot. systemd forgets the last run of a timer with `Persistent=false` at every boot, and west is rarely up for as long as such a window. So the warden keeps, for each such row in its state file, the last run it saw and the hours up since (`Seen` in `pkg/expectations/seen.go`). With no record it starts to count at its first look. A rule counts the steps in which the host's `node_boot_time_seconds` exists.

The hours are the host's own. For a host with no warden they are those of the host that watches it: the Pi-hole's are west's. They are not the hours in which lines arrived, or sources that fall silent together would stop their own clock.

The hard end is there for a host that is up for an hour a day, or off for weeks: the hours alone would hide a dead timer for months. After a longer time off than that, such rows are missing until they have run again.

A row with `host-up` must still have a window its host can reach. The two night timers have 3d: in 29 days west was up for at most 46 hours between two of their slots.

## Counts

`go run ./cmd/warden check [--host H]` prints the rows by host and kind:

| Column | Meaning |
|---|---|
| COVERED | expected, and something evaluates it today (`pkg/expectations/evaluators.go`; a warden's rows only where it is `live`) |
| UNWATCHED | expected, and evaluated by nothing yet |
| PLANNED | `status: planned` |
| WAIVED | `status: waived`, and log sources that ship but have no window (`max_silence: n/a`) |
| GAP | log sources known not to arrive (`gap`, `blocked:`) |

Below the table: the rows that wait for a person while their unit is stopped (the unit, and the `ready` and `page` rows that hang on it: what the beat counts as `waiting` when none is started), the gaps older than `gap_max_age`, and the planned and waived rows older than `review_after`.

The daily line says the known gaps in one sentence with their count, not by name, while they are all of one cause.

| Option | Default | |
|---|---|---|
| `--root` | `.` | the repository; empty for an installed copy, where runbook links are not checked |
| `--registry`, `WARDEN_REGISTRY` | `config/monitoring/expectations.yaml` under `--root` | the file |
| `--log-sources`, `WARDEN_LOG_SOURCES` | the registry's `include.log_sources` | the log sources, where the include's path is not there |

## Waive or plan a row

- **Tune**: give the row its own `max_silence` and say in `note` where the number comes from. Never loosen a default for one row.
- **Plan**: `status: "planned: <why>"` when the thing is wanted and not there yet. Say what it waits for.
- **Waive**: `status: "waived: <why>"` when nothing will ever judge it: a one-shot, a demo, a unit no host runs.

Both satisfy the gate, need a reason of at least 8 characters and `since:`, are evaluated by nothing, and are counted apart, so they stay in sight. Once `since:` is older than `defaults.review_after` the row is named again: build the thing, or say anew why not and put today's date. A log source that ships with `max_silence: n/a` counts as waived and needs `since:` too. A date moved forward under the same reason looks like a new decision: only the diff shows it. When the thing is gone from the tree, delete the row: a stale one fails.

## The gate

`scripts/check-expectations.sh` runs the tests of `pkg/expectations`. The first check on a red run is the message: it names the file or the row.

| Looked for | Needs |
|---|---|
| timers in `deploy/systemd/`, its `user/`, `systemd/`, and anywhere under `modules/` | a `timer` row |
| every other `.service`, `.path`, `.socket`, `.target`, `.slice`, `.mount` there | a `unit` row. A service with a timer of its own name is spoken for by the timer's row. A oneshot with no timer needs a row too, usually waived: it can never be owed as active |
| services of `docker-compose.yml`, `monitoring/docker-compose.yml` and every compose file under `docker/` and `deploy/*/` | a `container` row. A service that names no container, image or build of its own is an overlay on the earlier one |
| jobs of `monitoring/prometheus/prometheus.yml`, `config/victoria/scrape.yml` and `modules/*/prometheus/scrape/*.yml` | a `scrape` row; one a target when the first of these files that has the job gives it several. A target that only a later file has is not asked for: VictoriaMetrics names the same programs by other addresses |
| workflows with a `schedule:` | a `workflow` row |
| `gen-*` and `generate-*` anywhere under `scripts/` | an `artifact` row with that `generator` |
| programs under `cmd/` with an HTML file or template, or a page in their Go source | a `page` row |
| programs under `cmd/` and `services/` that serve something or call `net.Listen` | a `ready` row, waived when it has no `/ready` |
| units named backup, drill, offsite, mirror or snapshot, and units that write to the textfile directory | a `file` or `series` row with that `produced_by`: a timer that fires proves nothing about what it left, and a size stays as it was when nothing new is made |
| jobs of `configs/zhen-schedules.yaml` | a `job` row each, and one with match `*` for those added to the running scheduler |
| hosts with a warden | a `heartbeat` row |
| hosts with a log source that ships | a `log-source` row with match `*`: all of them together |
| `depends_on`, `behind` | a unit file in the tree, whose `ExecStart` is the row's own program (or a `hand_why`) |
| `cadence` | a schedule in the tree, or `cadence_from` |
| `since:` | a day that has come. Looked for here and not when the file is read: the syslog relay reads `sources.yaml` at its start, and a slow clock must not stop it |
| rows on two hosts, instances of a template | their entry in `on_hosts:`, and every row it names |
| a `series` or `volume` row whose producer runs on two hosts | a `host` or `instance` matcher with `=` (a pattern may mean any host), or one host's fresh series hides the other's old one |
| `include.log_sources` | `config/logging/sources.yaml` itself: a short copy would be as valid |

An enumerator that finds nothing, or a file it cannot read, fails. A timer's cadence is compared when its unit uses one `OnCalendar=` of a known form (`daily`, `weekly`, `*-*-* HH:MM`, `Sun *-*-* HH:MM`, `*-*-* H/N:MM`, `*:M/N`) or one `OnUnitActiveSec=`; any other form is not compared and needs `cadence_from`. A workflow's is compared when it has one cron line, daily or weekly.

### What the gate cannot see

Rows for these are kept by hand:

- On which host a unit is installed, and which instances of a template run: `on_hosts:` is the list.
- LXD containers (the Pi-hole): nothing in the tree makes them.
- Units of the distribution's (`outside:`): the rows are docker, `wg-quick@wg0`, auditd, chrony and `ssh.socket`. nginx, haproxy, frr and fail2ban run on west with a log source and no unit row.
- User units that a person keeps in their own `~/.config/systemd/user`, outside the tree.
- A container started with `docker run`, or from a project outside the tree.
- Jobs added to the running scheduler, and the host's own copy of the schedule file: the `job` row `*` is for the warden to hold on the host.
- Compose files under `tomb/` (a lab) and in `runbooks/`: no host runs them. One directly in `deploy/`, or three directories down, is not looked for; the tree has none.
- A server made with `net.ListenConfig`: the tree has none.
- Quadlet files (`.container`), `.automount` and `.swap` units, cron files: the tree has none, and nobody looks for a first one.
- A program whose server is started inside a package it imports (`cmd/anomaly`): the row stands under the package, `services/anomaly`.
- A textfile written by a script that no unit starts (`planned_stop.prom`).

Overrides, for the meta-gate: `EXPECTATIONS_FILE`, `EXPECTATIONS_UNITS_DIR`, `EXPECTATIONS_COMPOSE`, `EXPECTATIONS_SCRAPE`, `EXPECTATIONS_WORKFLOWS`, `EXPECTATIONS_SCRIPTS`, `EXPECTATIONS_CMD`, `EXPECTATIONS_SCHEDULES` (lists are separated by colons).

## Kinds

Each section is where an alert about that kind leads. "Will be judged by" names what a later phase builds.

### scrape

`match` is a scrape job. Missing: Prometheus gets no figures from the program, so every alert that reads them is blind. Will be judged by a rule on `up` and, with `url`, by the warden: a `/metrics` that never answers is a finding of its own.

1. `curl -s 127.0.0.1:9090/api/v1/targets | jq -r '.data.activeTargets[] | select(.health != "up") | .labels.job + " " + .lastError'`
2. Is the program up: its `unit` or `container` row, then `systemctl status` or `docker ps`.
3. Its log: `journalctl -u <unit> -n 50` or `docker logs --tail 50 <container>`.

### series

`match` is a series, with at most one set of label matchers. `present`: it must exist. `timestamp`: its value is a Unix time that must not be older than `max_silence`. `over`: too much of it is the finding; a counter that has never counted has no series yet, which is no finding by itself. A condition that fires and that nobody reads is such a row too. It starts at `urgency: none` like every row, and becomes a `ticket` after the soak week: that is what gets it read. No two rows may have the same `match`. Will be judged by rules.

1. Ask for it: `curl -s 127.0.0.1:9090/api/v1/query --data-urlencode 'query=<match>'`.
2. No answer: read `produced_by`, then its log and its textfile in `/var/lib/unheaded/textfile`.
3. An old time: the job runs and fails, or does not run. `systemctl list-timers <unit>` and `journalctl -u <unit>`.

### unit

`match` is a unit file's name, an instance for a template. Missing: it is not active, or not enabled and will not come back after a boot. Will be judged by the warden.

1. `systemctl status <unit>`
2. `journalctl -u <unit> -b -n 50`
3. `systemctl is-enabled <unit>`. A unit that gave up needs `systemctl reset-failed <unit>` before it starts ([[Systemd Units|Systemd-Units]], "Start limits").

### container

`match` is the container's name. West does not start the stack at boot (ADR-150, answer 15). Will be judged by the warden, from `host_state.prom`; it never opens the Docker socket. An `lxd` one runs while `/sys/fs/cgroup/lxc.payload.<match>` is there; its steps are `lxc list` and `lxc info --show-log <match>`.

1. `docker ps -a --filter name=<container>`
2. `docker logs --tail 50 <container>`
3. All of them gone: west booted or the stack was stopped. `scripts/monitoring/planned-stop.sh` says whether on purpose.

### timer

`match` is a timer. Missing: it is not active or enabled, its service failed, or it last fired longer ago than `max_silence`. What it leaves behind has rows of its own (`series`, `file`). Will be judged by the warden.

A `scope: user` timer belongs to another account's manager, which the warden cannot ask. It reads that account's textfile instead (`user_units_<uid>.prom`, written every 5 minutes by `unheaded-user-units.timer`): `unheaded_user_unit_active{unit}`, `unheaded_user_unit_failed{unit}` and `unheaded_user_timer_last_trigger_timestamp_seconds{unit}`. A timer that has not fired since its manager started has no trigger line; whether a user unit is enabled is not written. Only loaded units have lines at all: a user unit that was never started after a boot has no `active` line, and the reader must take "no active line" as not active, never as unknown-so-fine.

1. `systemctl list-timers --all <timer>` (`systemctl --user` for `scope: user`)
2. `journalctl -u <service> -n 50`
3. By hand: `systemctl start <service>`

### file

`match` is an absolute path on the host. Missing: it is not there, empty, older than `max_silence`, smaller than `min_volume` bytes, or not owned by its `account`. Will be judged by the warden and, for a textfile, by a rule on `huginn_textfile_mtime_seconds`.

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

`match` is a program's directory. Missing: the program runs and says it cannot do its work, or says nothing. With `depends_on` it waits while that unit is not started; a unit that failed was started, and the row is missing. Will be judged by a rule on the readiness gauge (`job`, `service`) and by the warden (`url`).

The gauge is `unheaded_service_ready{service}`, with `unheaded_service_ready_checked_timestamp_seconds{service}` beside it: what the program's own `GET /ready` answers, asked in process every `READY_CHECK_INTERVAL` (15s), on the scrape that already exists. 1 is a 200; 0 is any other answer, none within `READY_CHECK_TIMEOUT` (5s), or a panic. No series means nothing is known, and that is a finding too: the program has no `/ready`, runs a build from before the gauge, has answered nothing yet, or its check has stopped. Every service behind the shared middleware has it with no code of its own ([[Developer Guide|Developer-Guide]], "Every service"). Six programs are outside the middleware and start the check themselves:

| Program | Its gauge is |
|---|---|
| akira, trace-collector | its `/ready`: one sweep done; one event processed |
| syslog-relay | its `/ready` (a constant 200 before 2026-12-25): ready until the journal refuses a line. Then not ready, until the journal takes a line, or until no line has been refused for a minute and the journal's socket takes a connection again. The second is for a relay nobody is sending to; a journal that is there and takes nothing keeps refusing and stays not ready |
| zhen-agentd | vor alone. Its `/ready` also asks the model, which runs by hand or at night, so `/ready` is 503 most of the day with nothing wrong and the row has no `url` |
| honeypot (no `/ready`) | every decoy that is switched on listens, and every persona that is on wrote its counters within a minute |
| huginn (no `/ready`) | VictoriaMetrics took a push within three push periods, where it pushes, and the textfile directory can be read |

A gauge can only be as true as the `/ready` behind it. Three of them are a constant 200 (wotan, unheaded-auth, alert-mailer) and two latch (akira after its first sweep, trace-collector after its first event): their gauge is 1 or absent, and their rows say so in `note:`.

The checked-at time is read too. `west/series/readiness-checked` (`form: over`) is true for any readiness gauge in Prometheus whose verdict is more than five minutes old: `time() - unheaded_service_ready_checked_timestamp_seconds > 300`, held for a minute, one alert a series. A program drops its own verdict after two rounds (40s at the defaults); this row is the reader outside the program, for a 1 that has stopped being checked and is still being served.

`service` is the label a rule sees. Prometheus gives the dashboard's and Wotan's targets a `service` label of its own (`dashboard-backend`, `wotan`), which wins over the program's (`dashboard`, kept as `exported_service`); the rows name what Prometheus has. A service with no scrape job (chaos-controller, the Zhen chat and its front) exports the gauge and only the warden's `url` speaks for it.

1. `curl -sk <url>`: the body names the dependency that is down.
2. That dependency's own row.
3. A program that stays not ready after its dependency is back: restart it.

### page

`match` is the program that holds the page; `url` goes through the front a person uses. Missing: 502, 503, 504 or no answer: the front stands and nothing is behind it. 200, a redirect to the login or 401 is a page. Will be judged by the warden.

A page is owed whenever its front should serve, and the fronts run from boot on. One whose program is started by hand says so with `behind`. It has three states, and none of them is silence:

| The front answers | The unit in `behind` | State |
|---|---|---|
| as above, a page | either | present |
| 502, 503 or 504 | cleanly inactive | *started by hand, not running*: neither present nor missing. The beat counts it as `waiting` and names the page itself in `manual`; the daily line names it every day it lasts |
| 502, 503 or 504 | active, or failed | missing |
| nothing | either | missing |

Cleanly inactive is `ActiveState=inactive` with `Result=success` (`NotStarted`). A program that crashed was started: it is missing, and so is what hangs on it.

1. `curl -sk -o /dev/null -w '%{http_code}\n' <url>`
2. The program behind the front: its `unit` or `container` row, and `depends_on`.
3. The front's own log.

### log-source

`match: "*"`, written in the registry, stands for all sources of a host together: missing when no line of that host has arrived for `max_silence`, a day at most, by the wall clock. For the Pi-hole and west that is 30 minutes. Will be judged by a rule on `sum(increase(unheaded_log_lines_total{host="<host>"}[<max_silence>]))` that is 0 or not there at all.

Every other one is a row of `config/logging/sources.yaml`; its signal is `<host>/log-source/<name>`. A `shipped` one is missing when no line has arrived for its own `max_silence`, counted in the hours its host was up (`clock: host-up`; several windows are shorter than the longest quiet by the wall clock, because west was off), or when none ever did. One whose kind has no counter and no gauge (`file`, today) cannot be `shipped`: nothing would judge it. `gap` and `blocked:` rows are known not to arrive: they need `since:`, the day that was first known, are counted, and are named once older than `gap_max_age`. Excluded rows are not expected. A device is named by the last part of its address, under `lan`. Will be judged by a rule, and for the relay's sources by the warden.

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

`match: "*"` stands for every job the running scheduler has, those added at run time among them. The host's warden reads `url`: a job whose `refused` series is 1 is missing at once, and so is one whose `series` is older than `max_silence`, twice the longest period in use. No job at all is no finding.

1. `curl -s 127.0.0.1:20111/api/v1/scheduler/list` with a token, or the cards of type `scheduled-run` on the board.
2. A refused runbook (`zhen_scheduler_job_refused`): it is not approved ([[Runbooks]]).
3. `journalctl -u zhen-agentd -n 100`

### workflow

`match` is a file in `.github/workflows` with a schedule. Missing: no run has finished for twice its period. Counted, not named, until CI is fixed (ADR-147 decision 4). Will be judged by a rule on `unheaded_ci_run_finished_timestamp_seconds{workflow="<match>"}`: when that file's newest scheduled run finished, failed or not, as `unheaded-ci-status.timer` last read it from GitHub. A workflow with no finished scheduled run among the last 100 has no series.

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

`pkg/expectations/beat.go` holds what a host's warden will tell both mailers: host, boot id, sequence, how many signals were checked, missing, unreadable and waiting for a manual start, up to 50 missing signal ids with their times, up to 50 waiting ones (units, and the `ready` and `page` rows that hang on them, each under its own name), the state of its own alert path, and the day of the last digest. At most 16 KiB; no log text, no address, no free words. Refused: a beat that checked nothing, whose counts do not add up, that names a kind there is none of, or that is not byte for byte what the sender's own encoder writes (a count left out would read as 0). That the host and the number checked are the right ones is the receiver's to hold, against the token's identity and its own registry.

---

> **Source:** [ADR-116](../docs/adr/ADR-116-monitor-the-monitors.md) · [`config/monitoring/expectations.yaml`](../config/monitoring/expectations.yaml) · [`pkg/expectations`](../pkg/expectations)
