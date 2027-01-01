# Expectations

Every signal the Kingdom expects to see has a row in `config/monitoring/expectations.yaml` (ADR-116). The row says how long the signal may be missing and what it means when it is. "No data" is never "fine": a thing that stops reporting is a finding, not a quiet day. A unit, timer, container, scrape job, page, backup or generated document with no row fails the build, and so does a row that names nothing in the tree.

`pkg/expectations` reads the file, `scripts/check-expectations.sh` is the gate, and `go run ./cmd/warden check` counts the rows. Log sources stay in `config/logging/sources.yaml` ([[Log Aggregation|Log-Aggregation]]) and come in by inclusion: one list, not two.

**State (2026-12-27).** The registry and its gate exist; so do the series that rows needed and nobody made (readiness as a gauge, the board's freshness, user timers, scheduled CI runs, Alertmanager's counters: [[Alerting]], "Series made for it"), the Prometheus rules made from the registry ([The rules](#the-rules); every generated alert is `urgency: none`), the warden that reads units, files and pages on a host ([[Warden|Service-Warden]]), which runs on west since 2026-12-26 and on no other host (its entry under `hosts:` is still `warden: planned`, so no rule reads its series yet), the gate that judges generated documents ([artifact](#artifact)), and the record of what stayed missing ([The record](#the-record); its table, migration 077, is on west's Well since 2026-12-26) and the digest's daily line ([[Alerting]], "The daily line"). Until an evaluator is built, and for a warden until its host is `live`, the rows it will judge count as *unwatched*, never as *covered*.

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
| `clock` | What `max_silence` counts. `wall` (the default): every hour. `host-up`: only the hours the host was up; refused on a `series` and on a named `job`, which no warden reads. See [Which hours count](#which-hours-count) |
| `absence` | What it means for a person that this is missing. At least 20 characters, one line; the signal's own name is refused |
| `owner` | Who looks |
| `runbook` | A file of the repository, with its section. Both must exist |
| `urgency` | `none` (the default) or `ticket`. A new row starts at `none` and is raised after a soak week. `page` is refused: it takes Stevie's word (ADR-100) |
| `status` | `expected` (the default), `"planned: <why>"` or `"waived: <why>"`. See [Waive or plan a row](#waive-or-plan-a-row) |
| `since` | `planned`, `waived`: the day that was last decided, `YYYY-MM-DD`, not to come. Required there and refused elsewhere |
| `decided` | The ruling behind the row |
| `note` | Anything else, such as where the window comes from |
| `module` | The optional module the row belongs to (`modules/<name>`, ADR-149). Nothing is owed while its switch is off |
| `rule_held`, `rule_held_since` | Why no rule is made for an expected row that a rule could judge, and the day that was decided. See [Hold a rule back](#hold-a-rule-back) |

By kind:

| Field | Kinds | Meaning |
|---|---|---|
| `boot` | unit, container | `enabled`: owed, and enabled at boot. `manual`: started by hand by a ruling; while it is not started it is named after a boot, not reported missing |
| `scope` | unit, timer | `system` (the default) or `user` (`deploy/systemd/user/`) |
| `outside` | unit, timer, container | Why the tree holds no file for it (a unit of the distribution's, a container made by hand) |
| `runtime` | container | `docker` (the default) or `lxd`, which needs `outside` |
| `form` | series, volume | series: `present`, `timestamp` or `over`. volume: `counter` or `gauge` |
| `over` | series | With `form: over`, the PromQL that is true when there is too much of it. `max_silence` is then how long it must hold, as `for:` in a rule, and has to be given. It must read the series of `match`, with the same `host` or `instance` label, compare it with something, close its brackets and hold no comment: such a row has no absence to be missed by, so one that is about nothing would be quiet for ever |
| `produced_by` | series, volume, file, scrape | The unit or container that makes it. scrape: the container that answers, an expected `container` row of the same host, reached by a port it publishes or by its service's name (the gate compares them); a program of the host itself has none. It ties a planned-stop mark for that container to the row: [Planned stops](#planned-stops) |
| `min_volume` | file, volume | file: the least size in bytes. volume: the least median worth judging |
| `account` | file | The account that writes the file: a name of the host's own accounts, or a number. A file anybody else owns is missing; a directory many accounts may write to makes that worth saying. An account the host does not have is refused when its warden starts. Left out, the owner is not asked |
| `volume` | volume | The row's own baseline, in place of `defaults.volume` |
| `series` | job | The scheduler's last-success series; its label `schedule` is the `match` |
| `refused` | job `*` | The series that is there for every job, 1 for a refused one |
| `url`, `tls_name` | scrape, ready, page, job `*` | What the host's warden asks: scheme, IP address, port and path. A `ready` one ends in `/ready`: `/health` answers 200 while a program cannot do its work. `tls_name` is the name the certificate must carry when it is not the address |
| `expect_status` | page | Statuses that also mean present, 200 to 499 |
| `depends_on` | ready | The signal of an expected `boot: manual` unit row on the same host. The signal must be a `unit` row with a unit file in the tree. While that unit is not started the row waits: the beat counts it and names it. Nothing else excuses an absence |
| `waits_for` | ready, scrape | The signal of an expected `scrape` row of the same host, without which this one cannot be judged: what the program needs (huginn: VictoriaMetrics), or what answers at the same address (the federation: VictoriaMetrics). While that target is down or gone its own row says so and this row's `not-ready` or `down` is quiet; once it is back this row has its whole window again. Refused: the row's own target, a row whose rule is held back or whose module may be off, and one that waits for something itself, because then nobody would speak. A `ready` row needs `service` and `job` for it. Only the rule reads it, never the warden |
| `behind` | page | The same as `depends_on` for a page. While that unit is not started the page is named as waiting for a manual start. See [page](#page) |
| `hand_why` | ready, page | Why the row hangs on a unit that starts another program than its own. Required then, refused otherwise |
| `service`, `job` | ready | The label and the scrape job of its readiness gauge; they go together |
| `instance` | scrape, ready | One target of a job that has several |
| `generator` | artifact | The script that writes it |
| `inputs` | artifact | What it is made from |
| `mirrors` | artifact | The document it is a copy of |
| `compare` | artifact | The command that judges the document by what it and its inputs hold, and writes nothing: a script under `scripts/` and up to four `--flags`, nothing else (the gate runs the words as they stand, never through a shell). A row with one is judged by it alone. The registry is trusted as far as the repository's scripts are: read a changed `compare` line as code |
| `age_only` | artifact | Why a document with `inputs` has no `compare`: nothing can make it anew. It is then judged by its age alone. An expected row with `inputs` has one of the two, or the registry is refused |

An unknown field, a field on the wrong kind, a duplicate signal and a second YAML document are refused. So is a string that is not one line of valid text: a control character, or one of the line breaks YAML knows beside the newline (U+0085, U+2028, U+2029). Every string of a row goes into a generated rule file, and a file that does not parse silences every rule in it. Every fault is named in one run.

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
| `boot_grace` | 30m | the least time the monitoring stack has to have run before a rule by the wall clock speaks: what was due while the host was off catches up after a start, and a host's whole log is silent until its first line. A row with a longer `cadence` has that. At most 6h. A registry no rule is made from may leave it out; `warden rules` refuses to guess it |
| `planned_stop_max` | 30d | the longest planned-stop mark: `planned-stop.sh` writes none longer, the rules honour none. At most 90d. Left out: 30d. See [Planned stops](#planned-stops) |
| `ceilings` | unit, container, scrape, ready, page, series, volume, heartbeat 1d; delivery 3d; log-source, job 14d; artifact 30d; stated 7d | the longest `max_silence` of a row with no cadence, and of one with `cadence_from`. Raise one here when a host of yours needs it, for the whole kind |
| `volume` | below 0.10 of the median over 7d, 4 days needed | volumes |

These are the windows accepted on 2026-11-03. All must be set but `boot_grace` and `planned_stop_max`; none of the others is assumed in the code, which only bounds them: a ceiling at most 30d, `gap_max_age` and `review_after` 180d, `host_up_limit` 60d. A row's own `max_silence` or `volume` wins. A scheduler job or a workflow may miss one slot: twice its cadence, daily ones too. A `volume` row, a `series` row without a cadence and an `artifact` row name their window themselves.

`hosts:` names each host and its warden: `planned`, `live`, or `none` with `watched_by: <host>`. Rules that read a warden's series exist only for a `live` one. The Pi-hole and the LAN devices (`lan`) have none and are watched from west.

`on_hosts:` lists every `<kind>/<name>` that has rows on more than one host, and every instance of a template unit, with its hosts. The gate holds the list and the rows together both ways: a row that goes is named, and so is a second host that is not listed. A log source is not listed; `sources.yaml` is its own list.

A log source has no `module:` of its own: the log of a unit whose unit or timer row names a module is that module's, and its rule is in the module's file, loaded only while the switch is on.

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

Below the table: the rows that wait for a person while their unit is stopped (the unit, and the `ready` and `page` rows that hang on it: what the beat counts as `waiting` when none is started), the rows whose rule is held back (`rule_held`), the gaps older than `gap_max_age`, and the planned, waived and held rows older than `review_after`, each of those by name with its day and its reason.

The daily line ([[Alerting]], "The daily line") says the known gaps in one sentence for each cause, with their count and the oldest day, not by name. The cause is the source's `cause:` in `config/logging/sources.yaml`: the same words on every row of one cause.

| Option | Default | |
|---|---|---|
| `--root` | `.` | the repository; empty for an installed copy, where runbook links are not checked |
| `--registry`, `WARDEN_REGISTRY` | `config/monitoring/expectations.yaml` under `--root` | the file |
| `--log-sources`, `WARDEN_LOG_SOURCES` | the registry's `include.log_sources` | the log sources, where the include's path is not there |
| `--artifacts` | off | print the `artifact` rows a line each for `scripts/check-artifact-freshness.sh` and count nothing; exit 1, with no line printed, when the list does not hold both ways, 3 when the registry cannot be read ([artifact](#artifact)) |

## Waive or plan a row

- **Tune**: give the row its own `max_silence` and say in `note` where the number comes from. Never loosen a default for one row.
- **Plan**: `status: "planned: <why>"` when the thing is wanted and not there yet. Say what it waits for.
- **Waive**: `status: "waived: <why>"` when nothing will ever judge it: a one-shot, a demo, a unit no host runs.

Both satisfy the gate, need a reason of at least 8 characters and `since:`, are evaluated by nothing, and are counted apart, so they stay in sight. Once `since:` is older than `defaults.review_after` the row is named again: build the thing, or say anew why not and put today's date. A log source that ships with `max_silence: n/a` counts as waived and needs `since:` too. A date moved forward under the same reason looks like a new decision: only the diff shows it. When the thing is gone from the tree, delete the row: a stale one fails.

### Hold a rule back

`rule_held: "<why>"` with `rule_held_since: <YYYY-MM-DD>` is for an expected row whose rule would fire from its first minute because what it reads is not on the host yet: a gauge that comes with the program's next image, a series whose producer is not installed. Or for one whose rule would fire on a normal boot, which no rule may. No rule is made for the row. It stays expected, the host's warden still answers for it, it counts as unwatched while nothing else judges it, and `warden check` counts it. Refused on a row that is not expected, where no rule could judge the row, without a reason, without its day and with a day to come. Once the day is older than `defaults.review_after`, `warden check` names the row with its day and its reason, as it names a planned or waived row of that age: nothing fails on the age, so the list under "to be looked at again" is where it is seen. Take both fields out when the series is there: in the raw store (`curl -s 127.0.0.1:8428/api/v1/query --data-urlencode 'query=<series>'`), because Prometheus drops a series until a rule reads it, and look first at what a restart, a boot and a planned stop do to the rule.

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

Each section is where an alert about that kind leads. "Judged by the warden" holds on a host that runs one; the row counts as watched, and a rule speaks for it, once `hosts:` in the registry calls that warden `live`.

### scrape

`match` is a scrape job. Missing: Prometheus gets no figures from the program, so every alert that reads them is blind. Judged by `ExpectedScrapeDown`: every sample of the job's `up` in the window is 0 (`finding: down`), or there is none (`absent`), in both cases once the stack has run for the window. `down` needs a series that was there when the window began: a job that comes back with the federation and answers its first scrape with nothing has the whole window. Both are quiet under a planned stop of the host, and `down` under one of the target's container ([Planned stops](#planned-stops)). A job that only VictoriaMetrics scrapes reaches Prometheus by federation; its absence is said only while the federation works. With `url`, the warden judges it too: a `/metrics` that never answers is a finding of its own.

1. `curl -s 127.0.0.1:9090/api/v1/targets | jq -r '.data.activeTargets[] | select(.health != "up") | .labels.job + " " + .lastError'`
2. Is the program up: its `unit` or `container` row, then `systemctl status` or `docker ps`.
3. Its log: `journalctl -u <unit> -n 50` or `docker logs --tail 50 <container>`.

### series

`match` is a series, with at most one set of label matchers. `present`: it must exist. `timestamp`: its value is a Unix time that must not be older than `max_silence`. `over`: too much of it is the finding; a counter that has never counted has no series yet, which is no finding by itself. A condition that fires and that nobody reads is such a row too. It starts at `urgency: none` like every row, and becomes a `ticket` after the soak week: that is what gets it read. No two rows may have the same `match`. Judged by `ExpectedSeriesAbsent` (`present`: no sample in the window), `ExpectedSeriesStale` (`timestamp`: the newest value of the window is older than it, or no sample at all) and `ExpectedSeriesOver` (`over`: the row's own expression held for `max_silence`, at most an hour, with `increase()` read so that a counter's first count is a rise).

1. Ask for it: `curl -s 127.0.0.1:9090/api/v1/query --data-urlencode 'query=<match>'`.
2. No answer: read `produced_by`, then its log and its textfile in `/var/lib/unheaded/textfile`.
3. An old time: the job runs and fails, or does not run. `systemctl list-timers <unit>` and `journalctl -u <unit>`.

### unit

`match` is a unit file's name, an instance for a template. Missing: it is not active, or not enabled and will not come back after a boot. Judged by the warden.

1. `systemctl status <unit>`
2. `journalctl -u <unit> -b -n 50`
3. `systemctl is-enabled <unit>`. A unit that gave up needs `systemctl reset-failed <unit>` before it starts ([[Systemd Units|Systemd-Units]], "Start limits").

### container

`match` is the container's name. West does not start the stack at boot (ADR-150, answer 15). Judged by the warden, from `host_state.prom`; it never opens the Docker socket. An `lxd` one runs while `/sys/fs/cgroup/lxc.payload.<match>` is there; its steps are `lxc list` and `lxc info --show-log <match>`.

1. `docker ps -a --filter name=<container>`
2. `docker logs --tail 50 <container>`
3. All of them gone: west booted or the stack was stopped. `scripts/monitoring/planned-stop.sh` says whether on purpose.

### timer

`match` is a timer. Missing: it is not active or enabled, its service failed, or it last fired longer ago than `max_silence`. What it leaves behind has rows of its own (`series`, `file`). Judged by the warden.

A `scope: user` timer belongs to another account's manager, which the warden cannot ask. It reads that account's textfile instead (`user_units_<uid>.prom`, written every 5 minutes by `unheaded-user-units.timer`): `unheaded_user_unit_active{unit}`, `unheaded_user_unit_failed{unit}` and `unheaded_user_timer_last_trigger_timestamp_seconds{unit}`. A timer that has not fired since its manager started has no trigger line; whether a user unit is enabled is not written. Only loaded units have lines at all: a user unit that was never started after a boot has no `active` line, and the reader must take "no active line" as not active, never as unknown-so-fine.

1. `systemctl list-timers --all <timer>` (`systemctl --user` for `scope: user`)
2. `journalctl -u <service> -n 50`
3. By hand: `systemctl start <service>`

### file

`match` is an absolute path on the host. Missing: it is not there, empty, older than `max_silence`, smaller than `min_volume` bytes, or not owned by its `account`. A textfile (`.prom`) is judged by `ExpectedSeriesStale` on `huginn_textfile_mtime_seconds`; every file is judged by the warden.

1. `ls -l <path>`
2. The unit in `produced_by`: `systemctl status`, `journalctl -u`.
3. Disk space and permissions of its directory.

Backups: [[Well Backups|Well-Backups]].

### artifact

`match` is a document in the repository. Missing: it is not there, or it no longer says what the things it is made from say. Judged in CI by `scripts/check-artifact-freshness.sh`, for every expected row. The rows stand under west by convention.

| The row has | Judged how | Fails when |
|---|---|---|
| `compare` | the command is run, with `CI` unset and no input; `.py` by `python3`. It makes the document anew and compares, holds a digest of the inputs against the one written when the document was made (the SBOM: `sbom/INPUTS.sha256`), or loads the document against what it is triage for (the findings register against the catalog) | it exits other than 0, or does not end inside `ARTIFACT_COMPARE_TIMEOUT` (900 s) |
| `mirrors`, both Markdown | the table rows of the two by their first cell (a link counts as its text), and by the first word of the `Status` column where the table has one. The rest of a row may be worded differently | a row is in one and not in the other, a decision has another status, or the original has no table row. A mirror that is not Markdown needs a `compare` |
| `age_only`, with its reason | by git: the document's last commit and the first later change to one of its `inputs`, both on the line HEAD is on (`--first-parent`) | an input changed and the document is older than HEAD by more than `max_silence` |
| any | the document is in the tree and in git | it is not |

No date is asked but for an `age_only` row. So a commit that only touches a document satisfies nothing, a day on which nothing changed turns nothing red, and an input that comes in by a branch merged late is seen on the merge. `max_silence` of the other rows is only what `ARTIFACT_MAX_AGE_DAYS` can tighten. An `age_only` row is the weak kind: a commit that touches the document makes it young again. Every run names those (today the timeline, whose own gate is `scripts/check-timeline-freshness.sh`), and the planned and waived ones, which it does not judge.

What this asks of a change: a dependency that is added, removed or moved to another version needs `scripts/generate-sbom.sh` run in the same change (a second or two; a comment, the toolchain line or a wheel's hash does not), and an ADR whose row or status changes in `docs/adr/ADR-INDEX.md` changes in `wiki/ADR-Index.md` too.

The gate holds the list both ways before it judges anything (`go run ./cmd/warden check --artifacts`, which prints the rows it reads): a `gen-*` or `generate-*` script with no row, and a row whose `generator` or `compare` is gone, fail with no row judged. What could not run is exit 2, never a pass and never a finding: no git, a shallow clone (every path's last commit is the same one there), a registry that cannot be read.

**What a registry line can make the gate run**: any file under `scripts/` with up to four `--flags`, from the root of the tree, in the caller's environment. Nothing ties a row's `compare` to its `match`.

| Setting | Default | |
|---|---|---|
| `ARTIFACT_MAX_AGE_DAYS` | none | tightens every window to at most this many days; it never loosens one. Below zero nothing holds |
| `ARTIFACT_COMPARE_TIMEOUT` | 900 | seconds one `compare` may take |
| `ARTIFACT_ROOT` | this repository | the tree to judge |

A bare run checks; `--report` prints the same and exits 0. `scripts/test-check-artifact-freshness.sh` holds the gate to this on throwaway repositories. `scripts/check-timeline-freshness.sh` stays ADR-052's own gate for the timeline.

1. The gate's line names the document and what differs; for a compared row, the last lines of the command's own output (for the SBOM, the manifests that changed).
2. Run its `generator`, its `compare` without the checking flag, or the command in `note`.
3. Read the diff before committing it. A hand-kept document (the timeline, the register) is read against its inputs and edited, not touched.

### ready

`match` is a program's directory. Missing: the program runs and says it cannot do its work, or says nothing. With `depends_on` it waits while that unit is not started; a unit that failed was started, and the row is missing. Judged by `ServiceNotReady` on the readiness gauge of `job` and `service`: every sample in the window is 0 and the first of them is as old as the window (`not-ready`), or the target is up and no gauge came (`no-gauge`: "reports no readiness"). A target that is down is `ExpectedScrapeDown`'s. A program that starts again after a longer stop says 0 until its first round is through, and has the whole window for it. `not-ready` is not said under a planned-stop mark for `all` on the row's host (`scripts/monitoring/planned-stop.sh`); a mark for one container or one SLO excuses nobody who needs it: a dependency that is stopped for longer than the window and two minutes is said by everyone who asks for it, but for a row that names it in `waits_for`. Until a program runs an image with the gauge its row says `rule_held`. The warden asks `url`.

The gauge is `unheaded_service_ready{service}`, with `unheaded_service_ready_checked_timestamp_seconds{service}` beside it: what the program's own `GET /ready` answers, asked in process every `READY_CHECK_INTERVAL` (15s), on the scrape that already exists. 1 is a 200; 0 is any other answer, none within `READY_CHECK_TIMEOUT` (5s), or a panic. No series means nothing is known, and that is a finding too: the program has no `/ready`, runs a build from before the gauge, has answered nothing yet, or its check has stopped. Every service behind the shared middleware has it with no code of its own ([[Developer Guide|Developer-Guide]], "Every service"). Six programs are outside the middleware and start the check themselves: akira, trace-collector, syslog-relay, zhen-agentd, the honeypot and huginn. What a gauge says, program by program:

| Program | Its gauge is |
|---|---|
| wotan | its `/ready`: the gRPC listener is open, somebody can be admitted (`topics.auto_approve` is not empty, or `-admin` is on), the message store, where there is one, took the last write, and no stop has begun. It depends on nothing outside |
| unheaded-auth | its `/ready`: a user is loaded or an identity provider is set, and the last security key's touch could be saved. Neither the providers nor the Well behind them are asked: the local users sign in without them |
| kanban | its `/ready`: the Well answers, without which no card is read or saved. Wotan is not asked: without the bus the board still does both |
| chaos-controller (no scrape job) | its `/ready`: auth is on, an SLO guard is set and the revert journal can be read, and written where it is a file. VictoriaMetrics is not asked, and what refuses an experiment on purpose (the abort file, a critical alert) is no fault |
| akira | its `/ready`: a sweep of every target ended within the last 90 seconds, the time its votes count. What the sweep found is no part of it |
| trace-collector | its `/ready`: every enabled program is loaded and attached, and a packet event came within `--ready-event-window` (5m; `0` for an interface that is quiet by nature). Wotan is not asked: `/health` says `wotan_connected` |
| syslog-relay | its `/ready` (a constant 200 before 2026-12-25): ready until the journal refuses a line. Then not ready, until the journal takes a line, or until no line has been refused for a minute and the journal's socket takes a connection again. The second is for a relay nobody is sending to; a journal that is there and takes nothing keeps refusing and stays not ready |
| zhen-agentd | vor alone. Its `/ready` also asks the model, which runs by hand or at night, so `/ready` is 503 most of the day with nothing wrong and the row has no `url` |
| honeypot (no `/ready`) | every decoy that is switched on listens, and every persona that is on wrote its counters within a minute |
| huginn (no `/ready`) | VictoriaMetrics took a push within three push periods, where it pushes, and the textfile directory can be read |

A gauge can only be as true as the `/ready` behind it.

West's programs are judged by the rule since 2026-12-26. Held back still (`rule_held`): both rows of east, dashboard-backend and kev-poller. Huginn comes up at boot by itself and VictoriaMetrics waits for a person, so its gauge is 0 until then: its row has `waits_for: west/scrape/victoria`, whose `ExpectedScrapeDown` says that VictoriaMetrics is away (so does `VictoriaMetricsDown`, written by hand: [[Alerting]]). The price: a textfile directory huginn cannot read is not said while VictoriaMetrics is away, or as long as it never answers for five minutes on end.

Who acts on a 503: Akira and the dashboard's status page for the dashboard and the Zhen front, the warden for the rows with a `url`, and the gauge's rule. No container's health check, no `restart:` and no proxy reads `/ready` here: those ask `/health`, which stays "the process answers", so a program that is not ready is named and never restarted for it. On Kubernetes the generated manifests use `/ready` for readiness and `/health` for liveness ([[IaC Backends|IaC-Backends]]).

The checked-at time is read too. `west/series/readiness-checked` (`form: over`) is true for any readiness gauge in Prometheus whose verdict is more than five minutes old: `time() - unheaded_service_ready_checked_timestamp_seconds > 300`, held for a minute, one alert a series. A program drops its own verdict after two rounds (40s at the defaults); this row is the reader outside the program, for a 1 that has stopped being checked and is still being served.

`service` is the label a rule sees. Prometheus gives the dashboard's and Wotan's targets a `service` label of its own (`dashboard-backend`, `wotan`), which wins over the program's (`dashboard`, kept as `exported_service`); the rows name what Prometheus has. A service with no scrape job (chaos-controller, the Zhen chat and its front) exports the gauge and only the warden's `url` speaks for it.

1. `curl -sk <url>`: the body names the dependency that is down.
2. That dependency's own row.
3. A program that stays not ready after its dependency is back: restart it.

### page

`match` is the program that holds the page; `url` goes through the front a person uses. Missing: 502, 503, 504 or no answer: the front stands and nothing is behind it. 200, a redirect to the login or 401 is a page. Judged by the warden.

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

`match: "*"`, written in the registry, stands for all sources of a host together: missing when no line of that host has arrived for `max_silence`, a day at most, by the wall clock. For the Pi-hole and west that is 30 minutes. Judged by `ExpectedLogSourceSilent` on `sum(increase(unheaded_log_lines_total{host="<host>"}[<max_silence>]))` that is 0 or not there at all, quiet for `defaults.boot_grace` after the monitoring stack starts and under a planned stop of Vector's container or of its host. "0" needs a count that was there when the window began: the first line after a longer silence makes the series, and it is not "no line for 30m".

Every other one is a row of `config/logging/sources.yaml`; its signal is `<host>/log-source/<name>`. A `shipped` one is missing when no line has arrived for its own `max_silence`, counted in the hours its host was up (`clock: host-up`; several windows are shorter than the longest quiet by the wall clock, because west was off), or when none ever did. One whose kind has no counter and no gauge (`file`, today) cannot be `shipped`: nothing would judge it. `gap` and `blocked:` rows are known not to arrive: they need `since:`, the day that was first known, are counted, and are named once older than `gap_max_age`. Excluded rows are not expected. A device is named by the last part of its address, under `lan`. Judged by `ExpectedLogSourceSilent` as far as a rule can know ([What a rule can say of hours up](#what-a-rule-can-say-of-hours-up)): a journal unit or a container by Vector's count of its lines, where a new series counts as a line; a relay source by the relay's last-seen gauge. Never seen at all inside the hard end is `finding: absent`. While the host's whole log is silent, only the host's own row speaks. The relay's sources are judged by the warden too.

1. On the host: `journalctl -u <match> -n 5`. Lines there and none in the store: shipping is broken.
2. A relay source: `curl -s 127.0.0.1:9599/metrics | grep last_seen`.
3. Vector: `docker logs --tail 50 unheaded-vector`, and [[Log Aggregation|Log-Aggregation]].

### volume

`match` is a counter or gauge whose size matters. Missing: it is still there and has fallen below a tenth of its usual size for that hour. DNS volume is one total: no figure per client. Judged by `ExpectedVolumeDrop`: the rise of a counter over `max_silence` (a gauge: its value) is under `below` times the median of the same hour on each day of `over`, with `min_days` of them and a median of `min_volume` at least. A window that began before the series was there is not judged (an hour that began with a boot is short, not low), and a drop that lasts becomes the usual. Gone for `max_silence` is `finding: absent`. Both are quiet under a planned stop of the container in `produced_by`.

1. Draw it over 8 days in Grafana.
2. What feeds it: `produced_by`, and the sources before that.
3. A quiet week is not a fault: raise `min_volume` or give the row its own `volume`.

### job

`match` is a job of a scheduler inside a program. Missing: its last success is older than twice its period, or it never had one, while the scheduler itself still ticks. Judged by `ExpectedJobLate` on `series` with the label `schedule`, in the module's own rules directory for a module's row. `configs/zhen-schedules.yaml` holds no job today.

`match: "*"` stands for every job the running scheduler has, those added at run time among them. The host's warden reads `url`: a job whose `refused` series is 1 is missing at once, and so is one whose `series` is older than `max_silence`, twice the longest period in use. No job at all is no finding.

1. `curl -s 127.0.0.1:20111/api/v1/scheduler/list` with a token, or the cards of type `scheduled-run` on the board.
2. A refused runbook (`zhen_scheduler_job_refused`): it is not approved ([[Runbooks]]).
3. `journalctl -u zhen-agentd -n 100`

### workflow

`match` is a file in `.github/workflows` with a schedule. Missing: no run has finished for twice its period. Counted, not named, until CI is fixed (ADR-147 decision 4). Judged by `ExpectedRunMissing` on `unheaded_ci_run_finished_timestamp_seconds{workflow="<match>"}`: when that file's newest scheduled run finished, failed or not, as `unheaded-ci-status.timer` last read it from GitHub. A workflow with no finished scheduled run among the last 100 has no series. A workflow that ran and failed is not missing: whether it succeeded is `unheaded_ci_run_success`'s business. After a start of the stack each row is quiet for one period, a week for a weekly one: on a host that is seldom up that long it is seldom judged.

1. The repository's Actions page: GitHub switches off a schedule after 60 days without a commit.
2. The last run's log.
3. `systemctl status unheaded-ci-status`: west may be the one that does not know.

### heartbeat

`match` is the series that says when the other host was last heard. East to west is judged today by `HeartbeatMissing` ([[Alerting]], "Dead-man's switch"); west to east waits for a mailer on east. A mailer that takes the wardens' beats judges a silent host by itself, with no rule (`unheaded_beat_state`; [[Alerting]], "Beats").

1. Is the host up: `ping`, then `ssh`.
2. Up: `systemctl status unheaded-heartbeat.timer` there.
3. The way between them: `wg show`, `ip route`.

### delivery

`match` is the time the relay last accepted a mail. Missing: no day's digest was accepted for over a day, and silence means nothing. Judged twice: by `DeliveryReceiptMissing` on the mailer's gauge, once the stack has run for six hours (after a day with the host off the last receipt is old until that day's digest goes), and by the warden on the age of `receipts.jsonl` (`west/file/delivery-receipt`, a `file` row that counts the host's hours up), whose finding travels in the beat, so that the other host's mailer says it.

1. `curl -s 127.0.0.1:19130/ready` and `docker logs --tail 50 unheaded-alert-mailer` (as a host unit: `journalctl -u unheaded-alert-mailer -n 50`); the last lines of its `receipts.jsonl`
2. The mailer's outcomes: `unheaded_alert_mailer_messages_total`.
3. The relay's own answer, in the log line of the last try.

## The rules

`go run ./cmd/warden rules` writes, from the registry: `monitoring/prometheus/rules/expectations.yml`, a module's rows into `modules/<name>/prometheus/rules/expectations.yml` (loaded only while its switch is on), and beside each its promtool test, `tests/expectations_test.yml`. Then `python3 scripts/gen-prom-keep-list.py`, so that Prometheus keeps what the new rules read. None of these files is edited by hand. `--check` exits 1 on a stale file and names the row; `go test ./cmd/warden` runs it. `--exprs` prints `signal<TAB>expression` for a reading of what would fire today.

| Alert | Speaks for | `finding` |
|---|---|---|
| `ExpectedScrapeDown` | a [scrape](#scrape) row | `down`, `absent` |
| `ExpectedSeriesAbsent`, `ExpectedSeriesStale`, `ExpectedSeriesOver` | a [series](#series) row by its form; `Stale` also a [file](#file) that is a textfile | `absent`; `stale`, `absent`; `over` |
| `ServiceNotReady` | a [ready](#ready) row with `job` and `service` | `not-ready`, `no-gauge` |
| `ExpectedLogSourceSilent` | a [log-source](#log-source) row | `silent`, `absent` |
| `ExpectedVolumeDrop` | a [volume](#volume) row | `drop`, `absent` |
| `ExpectedJobLate` | a named [job](#job) row | `late`, `absent` |
| `ExpectedRunMissing` | a [workflow](#workflow) row | `late`, `absent` |
| `DeliveryReceiptMissing` | the [delivery](#delivery) row | `stale`, `absent` |
| `ExpectationMissing` | a row the host's warden finds missing, where the warden is `live` | `missing` |
| `ExpectationsNotEvaluated` | a `live` warden itself | `fewer`, `absent` |

Every alert carries `signal`, `kind`, `host` and `finding` from the registry, `urgency: none` (raised by `promote:` in the alert policy after a soak, never here), a summary that ends in the row's `absence`, and the row's `runbook` as `runbook_url`. What holds for all of them:

- **No data is never quiet.** Each rule that reads a series has a twin that fires when the series is not there. The exception is `over`: a counter that has never counted has no series.
- **A long window stands in the expression, never in `for:`.** Prometheus forgets a pending alert when it is down for over an hour, and west is off on many nights. `for:` is two evaluations; only an `over` row holds for its `max_silence` there, and one over an hour is refused.
- **No rule fires on a normal boot.** A rule by the wall clock is quiet until the monitoring stack has run for a grace: the producer's `cadence` for a time of last success (a poller that runs every four hours has four, and needs them when it reaches its feed only through a host that has just started), `defaults.boot_grace` at least; the row's own window for a scrape or a readiness gauge, so that "no scrape answered for 5m" is said of a stack that has run for five. The grace stands in the expression and counts from the start of the Prometheus that evaluates the rule (`process_start_time_seconds` of `--stack-job`), not from the kernel's boot: west's stack is started by hand, often hours later. On a host that is seldom up for as long as a producer's period such a row is seldom judged by its rule; that is the price, and its timer's or file's row with `clock: host-up` is what the warden judges. With no start time to read, nothing is held back.
- **A rule on too much of a counter sees its first count.** `increase(x[w])` in a row's `over` is read as the last value of the window less the last value of the window before it. `increase()` itself needs two samples: a counter that a program makes at its first event (Vector's) is born at 1 and is no rise to it. Where there is no window before, the whole value is the rise; where the counter began again and stands lower, its whole value is, never a negative one. Where the counter began again and has reached its old value or passed it, too much is taken off: there a series counts by `increase()`, which sees the fall in between, whenever that says more. Two limits: a program that alone starts again and makes its counter anew at the very value it last had shows no fall, and hides that many events (1, a restart, 1 again), unless it makes the series at 0 when it starts and is scraped before the first event, as the mailer does for its outcomes since 2027-01-01; and a counter Prometheus first sees with a history it never had (a series new to the keep list) reads as a rise for one window. An `increase()` with an offset, an `@` or a subquery is refused.
- **A window Prometheus does not keep is refused** (`--retention`, `WARDEN_RULES_RETENTION`, default 30d, the stack's own setting).
- **A series nobody makes is refused**: one named in no program, script, unit or config file of the tree and not in `config/monitoring/external-series.txt` (other projects' programs, names a script builds from parts). A row whose series is still to come says `rule_held`.

| Option | Default | |
|---|---|---|
| `--retention`, `WARDEN_RULES_RETENTION` | 30d | how far back a rule may read |
| `--node-job`, `WARDEN_RULES_NODE_JOB` | `node_exporter` | the scrape job whose `node_boot_time_seconds` says when a host was up; the host's `scrape` row of that job gives the instance |
| `--stack-job`, `WARDEN_RULES_STACK_JOB` | `prometheus` | the scrape job of the Prometheus that evaluates the rules: a grace counts from its `process_start_time_seconds` |
| `--log-job`, `WARDEN_RULES_LOG_JOB` | `vector` | the scrape job of the program that counts log lines |

`monitoring/prometheus/keep-extra.txt` holds what the keep list cannot find by itself: `up`, which for a job that only VictoriaMetrics scrapes is a scraped series of the federation job. A module's series that a platform's job carries (huginn's textfiles) is kept by the script: only a series that the module's rules pin to the module's own scrape job stays off the list.

### Planned stops

A mark of `scripts/monitoring/planned-stop.sh` keeps these quiet until it ends; what is still away then is said within two evaluations.

| Alert | Mark for `all` on the host | Mark for one container |
|---|---|---|
| `ExpectedScrapeDown` | quiet | `down` of the targets whose `produced_by` it is |
| `ServiceNotReady` | `not-ready` quiet; `no-gauge` said | said |
| `ExpectedLogSourceSilent`, match `*` | quiet | quiet for the container of the log job (Vector) |
| `ExpectedVolumeDrop`, `ExpectedSeriesAbsent` of a `present` row | quiet where `produced_by` is an expected container | quiet for that container |
| every other | said | said |

"The host" is the row's own for a target and a readiness gauge, and for the rest the one that watches it: the Pi-hole's lines are counted on west. What a unit makes does not stop with the stack, so no mark excuses it. A mark for an SLO's name excuses no row.

Two things outside the registry are excused by a mark too: an SLO's minute (`slo:good`, by the marks of its own hosts) and `ContainerStopped` ([[Alerting]], "Planned stops"). They hold it to the same bound.

Whose mark counts: root's. Every collector writes in the textfile directory, so huginn forwards the series only from a file root owns (`textfile_planned_stop_uid`, [[Huginn|Service-Huginn]]) and only for its own host, and `planned-stop.sh` itself, `boot-event.sh` and the evidence collector's alert-route probe read no other file. Where the directory has its sticky bit ([[Huginn|Service-Huginn]], "The textfile directory") no other account can take the file away; without it one can, which ends the mark, or can put an older file of root's back, whose marks end when they were to end.

What bounds a mark: the script writes at most `defaults.planned_stop_max` (30 days), and `kingdom-shutdown.sh` 2 hours unless it is told otherwise. A mark that ends later than that from now was not written by the script (a file edited by hand, a wrong clock) and excuses nothing, in the generated rules, in the SLOs and in `ContainerStopped`. Inside that time nothing shortens a forgotten one but `--end` or the next `kingdom-startup.sh`: `planned-stop.sh --list`. The mark reaches Prometheus through the host's huginn: while huginn is away, as in a stop of a whole other host, there is no mark and what is down is said.

To change the longest mark, set `planned_stop_max` in `config/monitoring/expectations.yaml`, run `go run ./cmd/warden rules`, write the same number of seconds in `monitoring/prometheus/rules/containers.yml` (`cmd/alert-policy` refuses another one and names the rule), run `go run ./cmd/alert-policy`, and install the rules and the registry. Under 2h it also refuses `kingdom-shutdown.sh`'s own mark. A `warden` or `alert-mailer` built before the key existed refuses a registry that has it: install the new programs first. The script reads the key by itself, without a YAML parser, so the key stays on a line of its own:

| Read in this order | |
|---|---|
| `PLANNED_STOP_MAX` | a duration, for one call or a host without a registry. Over the registry's value it writes marks the generated rules do not honour |
| `PLANNED_STOP_REGISTRY` | the path of a registry, instead of the next two |
| `config/monitoring/expectations.yaml` | of the repository the script is in |
| `/etc/unheaded/expectations.yaml` | for a copy of the script on a host |
| none of them, or no such key | 30d |

A value it cannot read is refused and no mark is written; `--list` and `--end` work all the same. `planned-stop.sh --max` prints the limit. `beat.planned_max` of the alerting policy is another setting: how long alert-mailer takes a host whose warden said goodbye at a shutdown for `away` ([[Alerting]]). It needs no mark, and neither setting changes the other.

On a boot without a mark, targets nobody has started yet are said once the stack has run for their window, and so are the host's silent log and the counts of stopped containers after theirs: all of it is true.

### What a rule can say of hours up

A row with `clock: host-up` counts only its host's hours up since the last time, and PromQL cannot add those up. For a timer or a file the warden keeps the hours, and such a row has no rule that reads a time by the wall clock: it would fire at every boot after a night off. Where the host's warden is `live` its rule is the warden's verdict (`ExpectationMissing`); where it is not, nothing judges the row and it counts as unwatched. A log source has no warden for its journal, so its rule says what it can know, and both statements are true whenever they fire:

- nothing came while the host was up for the row's whole window inside the last one, two or four windows by the wall clock (its `node_boot_time_seconds` was there in that many steps of ten minutes);
- nothing came for `host_up_limit` (or twice the window) by the wall clock: the hard end.

Between the two a rule is late by up to twice the true time. The warden keeps the hours exactly for what it reads (timers, files, the relay's sources); a journal unit or a container has the rule alone.

A line has come when a source's count moved, or when one of its series is new: Vector makes a series at a unit's first line after each start, and `increase()` does not see that one. A series is new only where Vector (`--log-job`) was scraped without it ten minutes before, or where Vector itself has run for under twenty minutes. That matters after a gap of Prometheus alone: every counter is there again when it comes back, and none of them is a line. Without that test such a gap would start every source's silence anew. What is left: if Vector also starts again inside a gap of Prometheus that lasts over twenty minutes, a unit's first line after it is not counted until its second. The log sources' rules read up to four weeks of samples and are evaluated every five minutes: `prometheus_rule_group_last_duration_seconds{rule_group=~".*expectations-log-source"}` says what that costs.

### The tests

`scripts/check-prometheus-rules.sh` runs them. What each kind of rule does is tested by hand on fixtures: `cmd/warden/testdata/rules` holds one small registry a kind, the rule file `warden rules` makes from it, and `tests/`. The test beside the tree's own rule file is generated: every row there and nothing fires; no row's series there and every twin fires, with every `over` row quiet. An `over` row carries an expression a person wrote, so each has a firing case of its own in `monitoring/prometheus/rules/tests/expectations-over_test.yml`. `scripts/check-monitors-can-fail.sh` fails an alert that no test fires, an `over` row without its case, and an evaluator of `pkg/expectations/evaluators.go` that nothing provokes and that is not in `docs/policy/monitors-unprovoked.txt`. It reads rule and test files as YAML: only a case whose `exp_alerts` holds something counts as firing. The list only shrinks: the gate holds it to the names in its own source, so a new line fails, and the phase that builds an evaluator takes its name out of both. `scripts/test-check-monitors-can-fail.sh` holds the gate to all of that on a copy of the files it reads.

### ExpectationsNotEvaluated

A live warden looks at fewer signals than the registry holds for its host, or reports nothing: what is missing there goes unsaid.

1. `systemctl status unheaded-warden` and `journalctl -u unheaded-warden -n 50` on the host.
2. Its textfile: `ls -l /var/lib/unheaded/textfile/warden.prom`; huginn drops a file it cannot parse.
3. Fewer signals: the host's installed copy of the registry is older than the repository's.

## The record

A signal that stays missing leaves a record, and can become a finding of the compliance register (ADR-116 R9). Both come from one reading: the compliance collector (`cmd/compliance-evidence`, every two hours on west, [[Security]]) runs the host probe `expectations-present` on each host a control names it for. The warden itself writes no record and has no login to anything: it says what is missing now, in its status file.

**What the probe reads.** The warden's status file, `/var/lib/unheaded/warden/status.json`, with the host's own clock, and with no privilege: the file is 0640, the directory 0750, both of the group `unheaded-warden`, and the collector's account is a member of that group (below). The command opens only a regular file that the warden's account owns; a link, a named pipe, a directory or another account's file is named by its kind and left alone. It opens without waiting, reads at most 2 MiB and is cut after ten seconds. Of each row only the signal, the kind, the state, the first-seen time and, for a row that is off, its module leave the host: the command cuts every reason away there, because a reason may hold what a unit or a service said. The windows and the sentences come from the registry in the collector's repository.

**Who may read it.** On each host with a warden: `sudo usermod -aG unheaded-warden <the collector's account>`, the operator's on west, the account its ssh logs in as on east. What else that lets the account read: the names in that directory, nothing more. `state.json` is 0600, and nothing else the install steps make is the group's. On east the next ssh login has the group. On west the collector is a user unit, and a user manager that was already running keeps the groups it started with: `systemd-run --user --wait --pipe id` says which it has; without `unheaded-warden` in the answer, `sudo systemctl restart user@<uid>.service` (it stops the account's user units) or the next boot. Until then the source has no record, and stderr says why.

| Verdict | When |
|---|---|
| pass | the file is fresh, the warden looked at every row the registry gives it (rows it left out because their module's switch is off on the host are counted apart: a choice, not a finding), and nothing it found missing has been missing for longer than its own row's `max_silence`, counted to the end of the cycle the file tells of |
| fail | a signal has outlived its window: each is named with its first-seen time, the oldest first, ten at most and the rest counted. Or a row the registry gives the host's warden is not among those it looked at, with no module named that explains it (the host's copy of the registry is behind) |
| no record | the file is missing, cannot be read, is no regular file of the warden's account, is another host's, tells of a cycle more than ten seconds ahead of the host's clock, or is older than `EXPECTATIONS_STATUS_MAX_AGE`; a row has a field the probe does not know; the registry does not load and nothing is missing; or the warden's first-seen times began anew at its last start (no state file, or one it refused) while something is missing inside its window. Nothing is known then, which is never a pass: the collector says why on stderr, the source stays not assessed, and a pass on record grows stale after the control's `freshness_days` |

A fail is an open finding of the register by the road every probe takes: `go run ./cmd/compliance-evidence findings` names it, untriaged until `compliance/findings/register.yaml` has an entry for `host-probe:<host>:expectations-present`. That needs a control that names the probe (`UH-MON-01`, once it is in `compliance/catalog/controls.yaml`); while none does, the collector does not run the probe and nothing below is written.

**What is kept.** When the collector's environment holds `EXPECTATION_RECORDER_PASSWORD`, each reading is also appended to `unheaded_ops.expectation_findings` (migration 077), as a login of its own, `expectation_recorder`. The ops writer's login, which six programs share, does not open the record:

| Event | Written when | Holds |
|---|---|---|
| `lasting` | a signal has outlived its window and has no open finding | host, signal, kind, when the warden first saw it missing, the window, the registry's `absence` sentence, the cycle the collector saw it in |
| `cleared` | a later reading finds it present | the same, with that reading's cycle |
| `withdrawn` | a later reading finds its row planned, waived, off, waiting for a manual start, judged elsewhere or gone: it stopped being owed, it did not come back | the same |

Nothing else is in a row: no reason, no log line, no address. A signal the warden has missing and the collector's registry does not hold (the host's copy is ahead, or the row was deleted) is recorded with a window of 0 and a sentence that says so, ten a reading at most; the rest are counted in the evidence and on stderr. `host` is the host of the warden that watched, so a row may say `west` for a signal of the Pi-hole's.

The table holds itself: `id` and `recorded_at` are the server's, a reading's own time lies within a day before and ten minutes after the server's clock, a closing row needs the `lasting` row it closes and closes it once, a signal has one open finding. `expectation_recorder` may insert the eight columns a reading gives and read the view of open findings, nothing else; `ops_reader` reads. Its retention class is `expectation-findings` (`compliance/retention/classes.yaml`): the audit class's 455 days, measured by `well-retention` and never deleted by it. `SELECT * FROM expectation_findings_open` is what is still open. Without the password the evidence file is all there is, and the collector says so for each host with a lasting finding.

**Append-only is by trigger.** No login of a program can change or remove a row. The table's owner (`well_ops_owner`, which migrations run as) and a superuser can switch the trigger off, rewrite a row and switch it on again, and no ledger row shows it.

| Setting | Default | |
|---|---|---|
| `EXPECTATIONS_STATUS_MAX_AGE` | 3m | how old a status file may be: three of the warden's intervals. A host whose warden runs at another `WARDEN_INTERVAL` sets it to three of those. From 1m to 1h; anything else is said and the default stands |
| `EXPECTATIONS_STATUS_FILE` | `/var/lib/unheaded/warden/status.json` | where the hosts' wardens keep it (`--status-file`); one value for every host. A path that is not plain and absolute is refused, and then no host can pass |
| `EXPECTATIONS_WARDEN_ACCOUNT` | `unheaded-warden` | the account that must own it |
| `EXPECTATION_RECORDER_PASSWORD` | none | the record's login on the Well; unset, nothing is recorded there. `WELL_HOST`, `WELL_PORT`, `WELL_SSLMODE`, `WELL_SSLROOTCERT` and `WELL_OPS_DB` as for the collector's other connections, `EXPECTATION_RECORDER_USER` for another name. On west: `~/.config/unheaded/compliance-evidence.env`, 0600, which the user unit reads |

Limits, as built:

- **The record is as fine as the collector's rounds (two hours).** No row is not "nothing was missing". A finding that outlives its window and clears between two rounds is in the warden's journal (a line when it opened, one when it cleared) and not in the Well. A `cleared` row carries the cycle of the first reading that found the signal back, up to one round after the fact.
- **One open finding a signal.** A warden that lost its state file begins its first-seen times anew; while the finding it had is open, the later time adds nothing, and the record keeps the earlier one.
- **It is no better than its witness.** The warden's account writes the status file; a file that says `present` closes a finding. And one login writes for every host.
- **A warden that lost its first-seen times closes nothing.** Its reading may open findings; what it calls present, it may not have looked at for long enough.
- **Unreadable is neither.** An open finding whose signal cannot be read now stays open: it is not called cleared.

## When both hosts are dark

Every rule, warden and mailer runs in the house. When the house is dark, or west is while east's only way out is through it, none of them can say so. What is left is somebody outside who waits for a sign and does not get it. The answer of 2026-11-03 names three such legs:

| Leg | State (2026-12-26) | Can say | Cannot say |
|---|---|---|---|
| Native: the other host's mailer sends by itself | built (S-MONITOR-MONITORS Phases 5, 6). West's warden beats to west's mailer since 2026-12-26; no host hears the other one yet: east's mailer and warden come at its sitting (Phase 12) | which host fell silent, within minutes | anything while the house has no line, or while east's line is west's |
| A job outside that expects a signed report each day | built and off: whether to have one is not decided (2026-12-25), so there is no repository and no key ([[Warden|Service-Warden]], "The daily report") | that west did not reach out today, or that somebody else signed. Within a day | why; what is missing inside; whether west was switched off on purpose; anything sooner than its one run a day |
| A check-in service of a third party | not built: waits for the third-party sitting | the same within minutes or an hour, on the phone | what the job cannot either |

Beside them stands the daily line of the digest: it comes every day, and the day it does not is a sign too, for a person who notices.

A leg that has stopped looks like one with nothing to say, so each is watched by another: west reads whether the job outside ran, was red, or has been switched off by GitHub (`west/series/daily-report-job`, `-job-red`, `-job-off`), the job fails when west's report does not come, and `west/series/daily-report` is missing when the repository has taken none for 26 hours, or never. If GitHub switches the schedule off while west is dark, nobody is told: two of them must fail together for that.

1. The job is red, or its mail came: [[Warden|Service-Warden]], "When the job is red".
2. `west/timer/unheaded-daily-report` or `west/series/daily-report` missing: `journalctl -u unheaded-daily-report -n 50`; `unheaded_daily_report_configured` 0 is a remote that is not set.
3. `west/series/daily-report-job-off`: the Actions page of the report's repository, the workflow, "Enable workflow". GitHub switches a schedule off after 60 days in which nothing happened there.
4. `west/series/daily-report-job-red`: the last run's last step says why. With a report that holds, the job itself is broken, and would be as red on a dark day.
5. `west/series/daily-report-job`: no run for two days with the workflow switched on: GitHub's status page, then `systemctl status unheaded-ci-status`: west may be the one that does not know.

## The beat

`pkg/expectations/beat.go` holds what a host's warden tells the mailers ([[Service-Warden]], "The beat"): host, boot id, sequence, how many signals were checked, missing, unreadable, waiting for a manual start and not looked at because their module is off, a hash of the rows it went through, up to 50 missing signal ids with their times, up to 50 waiting ones (units, and the `ready` and `page` rows that hang on them, each under its own name, the pages first), the state of its own alert path, and the day of the last digest. At most 16 KiB; no log text, no address, no free words. Refused: a beat that checked nothing, whose counts do not add up, that names a kind there is none of, or that is not byte for byte what the sender's own encoder writes (a count left out would read as 0). That the host and the number checked are the right ones is the receiver's to hold, against the token's identity and its own registry.

---

> **Source:** [ADR-116](../docs/adr/ADR-116-monitor-the-monitors.md) · [`config/monitoring/expectations.yaml`](../config/monitoring/expectations.yaml) · [`pkg/expectations`](../pkg/expectations)
