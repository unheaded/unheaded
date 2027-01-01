<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-MONITOR-MONITORS BATTLE PLAN: 15 Phases, 259 Steps

**Date**: 2026-12-24
**Status**: Phases 1 to 9 built and merged into develop 2026-12-26 (`2ee0ecd4c`); on west since that day but for drill 212 (Phase 10); the soak week runs since 2026-12-27 (Phase 11). In work since 2026-12-25. Stevie lifted the freeze for ADR-116 alone on 2026-12-24 (~23:45Z) and chose this plan as the next unattended sprint; Q1 to Q16 are taken on their recommendations until he says otherwise. Phase 0 is done: `~/.local/state/unheaded/mon-mon/preflight.md`. East (Phase 12) and Phase 13 wait for him.
**Boxes** (ticked 2026-12-28 from the lane reports, the merges and `~/.local/state/unheaded/mon-mon/west-rollout.md`): a tick means that a record shows the step done, in some places otherwise than worded; each lane's report says where. Left open:
- the exit gates of Phases 0 and 2 to 8: the last review on file of each of Phases 2 to 8 reads "not ready". Its findings were mended and the lane merged, then the whole run and the review of the whole (Steps 180 to 183) stood for all of them; no second "ready" was written;
- 1, 3, 4, 16 and 18: no record of each by itself;
- 141: `scripts/monitoring/test-alert-path.sh` has eight promises; the two about the canary and the beat are not in it;
- 151, 153 and 210: the probe is built; the control `UH-MON-01` waits for the quiet week (Stevie, 2026-12-26);
- 191, 197, 200, 205, 207 and 215: no reading on file;
- 212 (with him awake), Phase 11 from the nine cases to the promotions, Phase 12 (east), Phase 13 and Phase 14.
**Sprint**: S-MONITOR-MONITORS. ADR-116 (his pitch of 2026-10-31, high emphasis): every expected signal has a stated expectation, and its absence is an alert that reaches him by a road that does not depend on what went missing.
**Prerequisite**: his word that the freeze lifts for this plan; develop clean; Q1 to Q4 answered or taken on their recommendations; not inside S-LOG-WEEK-2's nine days (Q16).
**Target**:
- `config/monitoring/expectations.yaml` names every service, timer, log source, backup, generated document and page, with a window and what its absence means. A gate fails the build for one with no expectation, and for an expectation nothing evaluates.
- On each host a warden outside the stack reads units, timers, files, `/ready` and pages every minute, and tells the other host what it found. Neither host's silence is quiet.
- The alert mailer runs as a host unit, so it outlives the stack; it judges a silent peer by itself and carries one daily line: how many signals were checked and which are missing.
- Delivery is proven every day by a receipt, not assumed from a rule that fired.
- The nine cases under "What went unseen" would each have been caught, and the step that catches each is named.
**Estimated duration**: 6 unattended nights (4 of building with three agents at a time, 1 for the one whole run, review and merge, 1 for west), then 7 days of soak in which nothing is done, then about 4 hours of Stevie's time over two sittings (east; the legs that leave the house).
**Agent strategy**: one coordinator; eight build agents, one phase each, at most three at a time, each in its own worktree; one fresh reviewer per phase, never beside a heavy run; the coordinator alone merges, runs the whole suite and touches a host.
**Commit cadence**: at every exit gate and every 5 steps; signed, or `--no-gpg-sign` when gpg is locked (listed for a re-sign before the push); files by name; never pushed.
**Stuck protocol**: skip after three times a step's estimate or two failed debug attempts; mark `[STUCK]`, commit, go on with the next independent phase. On a host, stuck means the step's undo first, then the mark.

This plan builds on what exists and replaces none of it: the SLOs, the 127 alert names, the pipeline receipt, the digest and the heartbeat stay as they are.

## Sources read

| Source | What it gave |
|---|---|
| `docs/adr/ADR-116-monitor-the-monitors.md` | R1 to R10, "What exists", the answers of 2026-11-03 and 2026-11-04, the note of 2026-11-22 |
| `config/monitoring/expectations.yaml`, `monitoring/prometheus/rules/detection.yml` | one row (alert mail volume, DP-710) and the one rule that reads it |
| ADR-100, `observability/alerting/policy.yaml`, `wiki/Alerting.md` | urgency, `delivery: digest`, the `immediate` list, the pipeline receipt, the boot line, promotion by reason |
| `cmd/alert-mailer` | the heartbeat receiver (19131), `pipelineCheck`, `Tick` (no digest when nothing is open), the Wotan client made in `main` |
| `monitoring/docker-compose.yml`, `monitoring/prometheus/prometheus.yml`, `config/victoria/scrape.yml` | the mailer is a compose service; Prometheus evaluates, VictoriaMetrics scrapes 16 jobs |
| `monitoring/prometheus/rules/*.yml` and `tests/` | which absences already have a rule (backups, schedules, user units, host state, crypto facts, KEV) and which names have no test |
| `config/logging/sources.yaml`, `pkg/logsources`, `scripts/check-log-sources.sh` | 196 rows with `max_silence`; the gate this plan's gate is modelled on |
| S-SEE-AND-SURVIVE, S-WATCH-TRUE (plans and progress) | Drill 4, the watcher rules, the host-state textfile, lessons on rules that read a series nobody makes |
| ADR-150 and its answers of 2026-11-18 | east has no way out of its own; the mailer on east; E1; east's mail route; the two beats from west |
| ADR-123, ADR-117, ADR-147, ADR-160 | the sink watcher ("probably part of that"), Prometheus stays as evaluator, decisions 1 to 4, `CryptoTelemetryAbsent` as an absence rule |
| `wiki/Tripwire.md` | on east a new inbound port or a new account's outbound flow pages at once |
| `~/.local/state/unheaded/roll-call/comb.md`, S-ROLL-CALL "What the day of 2026-12-22 did" | cases (a) to (c) in his framing; Step 22a |
| `~/tmp/next.md`, 2026-12-22 to 2026-12-24; the coordinator's note of 2026-12-24 15:10Z | cases (d) to (i); the fifth round that asked for this plan |
| `configs/zhen-schedules.yaml`, `modules/zhen/prometheus/rules/zhen.yml` | the scheduler exports each job's last success; the one rule reads its heartbeat only |
| West, read only, 2026-12-24 06:32Z | the table below |

## State found (2026-12-24 06:32Z)

| # | Reading | Value |
|---|---|---|
| F1 | develop | `14a48116f`, 52 ahead of origin, signed, not pushed; gpg locked |
| F2 | The registry | one row, no schema line, read by people and by one hand-written rule; no loader, no gate |
| F3 | The warden | not built: no `cmd/warden`, no unit, no account |
| F4 | The mailer | a compose service of the monitoring project. No `unheaded-alert-mailer.service`. The answer of 2026-11-03 (host units) is not carried out |
| F5 | The receipt | Alertmanager hands `AlertPipelineHeartbeat` to the mailer every 5 minutes; 20 silent minutes is "alert pipeline silent" (Drill 4, 2026-11-22). It proves the path to the mailer's door, not a mail accepted by the relay |
| F6 | The heartbeat | east to west only, a shared token over plain HTTP on the cable, judged by a Prometheus rule on west. Nothing outside west watches west |
| F7 | The policy | `mode: send`, `delivery: digest` since 2026-11-17, ten names under `immediate`, caps 6 a day and 3 an hour. No digest goes out on a day with nothing open |
| F8 | West | 17 containers and one throwaway drill, 19 of 19 targets, 177 alerting rules loaded, no failed unit, 18 system timers, 5 user timers. Firing: `AlertPipelineHeartbeat`, `ComplianceFindingsOverdue`, `ComplianceFindingsUntriaged`, `KeyOverAge` (2), `SSHClassicalOffered`, `SSHLoginNewSource` |
| F9 | `/ready` | nothing polls it. Akira, the six-hourly sweep and the container health checks ask `/health`; the SLOs read `up`. The sweep script of 2026-12-22 walks Prometheus's 19 targets, cannot resolve three of them from the host, and never sees the seven services only VictoriaMetrics scrapes |
| F10 | Log sources | 196 rows: 9 `shipped`, 64 `gap`, 34 `blocked:FND-001`, 3 `blocked:D7`, 86 `excluded`. `max_silence` is validated and read by nothing. `syslog_relay_source_last_seen_timestamp_seconds` is exported and no rule reads it |
| F11 | Rule tests | 127 alert names; six appear in no test file: `AlertMailVolumeHigh`, `ComplianceCriticalFindingOpen`, `ComplianceEvidenceSilent`, `ComplianceFindingsOverdue`, `ComplianceFindingsUntriaged`, `ComplianceMetricsMissing` |
| F12 | East | not read (no session to east was opened for this plan). From the record: no Wotan by plan, decoys in alert mode, its dashboard ready since 2026-12-22, its heartbeat sender installed 2026-11-10 |

## What went unseen, and the step that catches each

These are the plan's acceptance cases. Phase 11 replays each one that can be replayed safely.

| # | What happened | Why nothing said so | Caught by |
|---|---|---|---|
| a | 2026-12-22: west's dashboard answered `/ready` 503 for eight and a half hours after a restore; container healthy, target up | health checks and SLOs read `/health` and `up`; only `ErrorBudgetBurn` at ticket urgency moved | the readiness gauge and `ServiceNotReady` (Steps 71, 47); the warden's `/ready` sweep (Step 92); replayed at Step 216 |
| b | East's dashboard `/ready` 503 "wotan down" from at least 2026-12-12 | nothing polls east's `/ready`; the SLO read west only | the same gauge, on the scrape west already makes of east, so no new flow reaches a host in alert mode (Step 47); east's own warden later (Step 241) |
| c | The Zhen chat front listened on its port for weeks with no process behind its socket | a listening port looks alive; nobody asked for a page | the `page` kind: a GET of the front's own page must not answer 502, 503 or 504 (Step 93); the gate asks for a `page` row for every front (Step 25) |
| d | 2026-12-23: the mailer's `/metrics` hung for ever when it started before Wotan | `AlertMailerDown` fired at urgency none; the mailer cannot mail about itself | the fix and its test (Steps 112, 113); the warden's bounded GET of local `/metrics` (Step 94); the mailer's silence seen from the other host (Step 120) |
| e | One of the Pi-hole's four log sources was silent, first seen 2026-12-22 | `max_silence` is read by nothing; the relay's last-seen gauge has no rule | `ExpectedLogSourceSilent` from each row's own `max_silence` (Step 48) |
| f | The Kanban board was fed by nobody for six weeks | a board that does not change has no failing check | an artifact-freshness row on a new gauge of the board's newest change (Steps 77, 49) |
| g | Hop and lab units do not come back after a boot | they are not failed, only not started; `UnitFailed` reads failures | the `unit` kind reads "active" and "enabled", so a unit expected at boot and not enabled is a finding before the boot (Step 90); a unit started by hand is named in the daily line after each boot (Step 136) |
| h | The cause of (e): since west's kernel 7.0 the container's AppArmor profile refused the datagrams, so its journal never reached its rsyslog at all (mended 2026-12-24, `deploy/pihole/apparmor-local-rsyslogd` on `fix/r5-finds`) | the row said `gap`: known not to arrive, so nothing was owed. A source with zero lines has no last-seen series either, so a rule on the gauge's age stays quiet | a source never seen fires the absent twin, not silence (Step 48); a `gap` is counted in the daily line every day and named once it is older than `gap_max_age` (Steps 21, 135) |
| i | Two scheduled runbook jobs of west's zhen-agentd have not succeeded since 2026-11-12 | the scheduler's heartbeat beats while its jobs fail; `zhen_scheduler_job_last_success_timestamp_seconds` is exported and no rule reads it | the `job` kind: the gate asks for a row for every job of a schedules file (Step 25); `ExpectedJobLate` (Step 50) |

## Rulings that already cover this plan

### Every ruling in ADR-116's decision sections, and where this plan carries it out

| Ruling | Words | Phase and steps |
|---|---|---|
| 2026-11-03, 1 | Out-of-band last resort: all three. Native (east mails directly), a CI job that expects a daily signed report, an outside check-in service; the outside service goes through the third-party sitting first | native: Phase 5 (Steps 110-131), live on east at Phase 12 (Steps 239 to 246). CI job: Phase 8 (Steps 163-175), live at Step 247. Outside service: Step 250, nothing built before the sitting |
| 2026-11-03, 2 | Host units for alert-mailer and the heartbeat receiver, out of the compose stack | built in Phase 5 (Steps 116 to 131); west moved at Steps 203 to 204 |
| 2026-11-03, 3 | Email and phone push for the absence alerts that page; self-hosted push first, a third-party push only via the sitting | email: Phases 5 and 6. Push: Q5 and Step 251. Read with the later ruling of 2026-11-17 (below), which holds every mail but an intrusion sign for the digest |
| 2026-11-03, 4 | Accept the default windows, tune per signal | the registry's `defaults:` block and a per-row override (Step 21); heartbeat 10 min, timers twice their period, daily jobs 26 h, volume drop 90 % below the 7-day median |
| 2026-11-03, 5 | Separate small units. The warden watches; logcov and the collectors keep their own timers and accounts | D1 and D3: the warden reads and reports, it mails nothing and collects nothing; the report publisher of Phase 8 is its own unit and account |
| 2026-11-03, 6 | Install east's heartbeat sender: yes | done 2026-11-10 (S-E1-LIVE). Step 15 reads that it still beats; Step 245 retires it only after the warden's beat has run a week |
| 2026-11-04, DP-710 | Outbound alert mail gets its own expectation: send-only, no listening relay, a per-hour cap, every send logged, a volume alert | built 2026-11 (the registry's one row, `AlertMailVolumeHigh`, the caps). Step 31 carries the row into the schema unchanged in meaning; Step 59 gives its rule the test it lacks; Step 116 keeps the host unit send-only |
| Note 2026-11-22 | R4's receipt is built for the alert path; warden, mutual heartbeats and out-of-band paths are not | Phase 6 adds the part of the receipt that was missing (a mail the relay accepted); Phases 4 to 6, 8 and 12 build the rest |

### R1 to R10 (the ADR's direction), by phase

| R | Phase |
|---|---|
| R1 one principle | every phase; `wiki/Expectations.md` states it once (Step 38) |
| R2 registry and gate | Phase 1 |
| R3 layers: in-stack rules, warden, mutual heartbeats, last resort | Phases 2, 4, 5 and 6, 8 and 13 |
| R4 prove that alerts arrive; monitors can fail; game day | Phase 6 (canary, receipt), Phase 2 (`check-monitors-can-fail`), Step 252 |
| R5 volume drops | Phase 2 (Step 51), Phase 3 for a series that is missing |
| R6 artifact freshness | Phase 7 (Step 154) |
| R7 the monitoring path monitors itself | registry rows of Step 34; Phase 5 for the mailer |
| R8 a positive daily signal | Phase 6 (Step 135), Q2 |
| R9 audit and logging | Phase 7 |
| R10 no new third party | every phase; the only outside parts are the two that wait for a sitting (Steps 250, 251) |

### Other rulings this plan stands on

| From | Ruling | Used by |
|---|---|---|
| Stevie, 2026-11-17 (`policy.yaml`) | one digest mail a day; only an intrusion or an indicator of compromise from an IDS or IPS mails at once | "At once, or the digest" below; D8; Q1 |
| ADR-100, 2026-10-20 | only an SLO burning notifies; every hand-written rule is `urgency: none`; a cause alert is promoted with a reason | Phase 2: every new rule is `none`, promoted to `ticket` after the soak (D8) |
| ADR-100 section 4 | every alert has a runbook link and a test that makes it fire | Steps 46, 60 |
| ADR-147 decision 1 | restart stays `no` on west: what stops stays down until a person starts it | why absence of a unit or container must be said, not healed |
| ADR-147 decision 3 | east watches west | Phases 5, 6, 12 |
| ADR-147 decision 4 | `ci-develop` leaves the alert set until CI is fixed | workflow rows are counted and not named (Q15) |
| ADR-150 answer 11 (2026-11-18) | east's mail route: a second credential for today's sender, kept on east | Step 238, his hands |
| ADR-150 answer 13 | rule evaluation on east: the mailer-only watcher, no Prometheus on east | D1; Phase 5's judgement inside the mailer |
| ADR-150 answer 15 | west's stack does not start at boot; the digest says "west booted, stack down" | the mailer as a host unit is enabled at boot; the stack is not (Step 203) |
| ADR-150, starting point | east reaches DNS, time and the internet only through west | the limit written under "Who sees what": a dead west cannot be mailed about from east until east has its uplink |
| ADR-117 M-201.1 (2026-11-21) | Prometheus stays as rule evaluator "until ADR-116's warden exists" | Q12: this warden evaluates no PromQL, so Prometheus stays after this plan |
| ADR-123 (Stevie, 2026-11-04) | the log sink's watcher is "probably part of" the warden; its interval is a setting | parked beside this plan until the log store is ruled (Q11) |
| DP-304 (2026-11-03) | a Lore sitting names the warden | Q3 |
| Decision pack 2026-11-18, standing limits | Claude never pushes, never changes west's hold; credentials never enter the repository or a log | every phase |
| Round 5, 2026-12-24 | merge and roll on west after a clean whole run; east and anything that can lock him out wait for him | Phases 9 to 12 |
| S-ROLL-CALL lessons | per-package tests are not the suite; `docker` reaches the live Well without sudo; build static for a unit with `NoExecPaths=/`; try a unit's restrictions with `systemd-run -p` first | Appendix B, Steps 195, 104 |

## The design

### The registry

`config/monitoring/expectations.yaml`, schema `unheaded.monitoring.expectations/v1`. One row per expected signal on one host.

```yaml
schema: unheaded.monitoring.expectations/v1
defaults:                       # the answer of 2026-11-03, 4; any row may override
  heartbeat_max_silence: 10m
  timer_factor: 2               # a timer may be silent for twice its period
  daily_max_silence: 26h
  ready_max_silence: 5m
  gap_max_age: 30d              # a log source may be a known gap this long before the daily line names it
  volume: {below: 0.10, of: median, over: 7d, min_days: 4}
hosts:
  west: {warden: planned}       # planned | live: rules that read the warden exist only for a live host (D9)
  east: {warden: planned}
include:
  log_sources: config/logging/sources.yaml    # one list, not two (ADR-123 question 10)
expectations:
  - signal: west/unit/unheaded-tyrin          # unique; host/kind/name
    host: west
    kind: unit
    match: unheaded-tyrin.service
    boot: enabled                             # enabled | manual (started by hand, by ruling)
    max_silence: 5m
    absence: Tyrin is not running; the verdicts page is empty and the gate cannot read the register
    owner: stevie
    runbook: wiki/Expectations.md#unit
    urgency: ticket                           # none | ticket; page only with his word
    status: expected                          # expected | planned:<why> | waived:<why>
    decided: ADR-113
```

Fields: `signal`, `host`, `kind`, `match`, `cadence` (how often it is due), `max_silence`, `min_volume` and `over` (where volume or excess matters), `absence` (plain words: what it means when it is missing), `owner`, `runbook`, `urgency`, `status`, `decided`, and by kind `boot`, `form`, `expect_status`, `generator`. A row with `status: planned` or `waived` satisfies the gate, is evaluated by nothing, and is counted apart in the daily line, so a waiver stays visible.

### How each kind is evaluated

| Kind | The gate asks for one per | Evaluated in the stack (Prometheus rule, generated) | Evaluated outside it (the warden, every minute) |
|---|---|---|---|
| `scrape` | scrape job in `prometheus.yml` and `config/victoria/scrape.yml` | `up{job="J"} == 0 or absent(up{job="J"})` for `max_silence` | for a target on its own host: a GET of `/metrics` that must answer within 4 s |
| `series` | row only (R7, producers) | `form: present`: `absent_over_time(S[max_silence])`. `form: timestamp`: `time() - max(S) > max_silence or absent(S)`. `over:` an excess expression (the DP-710 row) | none |
| `unit` | long-running `deploy/systemd/*.service`, compose service (as `container`) | `unheaded_expectation_missing{signal=...} == 1` from the warden's textfile, while the host's warden is `live` | `systemctl show`: `ActiveState` not `active`, or `boot: enabled` and `UnitFileState` not `enabled` |
| `container` | compose service of both compose files | the same | read from `host_state.prom` (root's 30 s timer writes it; the warden never opens the Docker socket): `unheaded_container_running` 0, or the file older than 5 minutes |
| `timer` | `*.timer`, system and user | the same; and `unheaded_schedule_last_success_timestamp_seconds` where a platform schedule writes it | `systemctl show` of the timer and its service: timer not active or not enabled; `Result` not `success`; `LastTriggerUSec` older than `max_silence` (default twice `cadence`). User timers: read from the operator's user-units textfile (Step 78) |
| `file` | backup set (`LATEST`), textfile, receipt | `time() - huginn_textfile_mtime_seconds{file=F} > max_silence` where huginn sees the file | `stat`: missing, or mtime older than `max_silence`, or smaller than `min_volume` |
| `artifact` | generated document: every `scripts/gen-*` and `scripts/generate-*` output, and R6's list | none | in CI: `scripts/check-artifact-freshness.sh` (the last commit that touched the path against HEAD's commits since, as `check-timeline-freshness.sh` does for one file) |
| `ready` | first-party service with a listener | `unheaded_service_ready == 0` for `max_silence`, or absent (a gauge every service makes about itself; Phase 3) | a GET of `/ready` on the host's own listeners, with the deployment CA: three answers in a row that are not 200 |
| `page` | front that serves pages (`cmd/*` with embedded `*.html`) | none | a GET of the page through the front's own listener: 502, 503, 504 or no answer is a finding; 200, a redirect to the login or 401 is present |
| `log-source` | `shipped` row of `sources.yaml` (by inclusion); a `gap` row is counted, and named after `gap_max_age` | journal units and containers: `increase(unheaded_log_lines_total{host,unit}[max_silence]) == 0` while the host still ships. Syslog devices: `time() - syslog_relay_source_last_seen_timestamp_seconds{source} > max_silence`, and the gauge absent for a source never seen | on west: the relay's gauge read from its loopback `/metrics` |
| `volume` | row only (R5) | the last hour's rate under `below` times the median of the same hour over 7 days (4 days needed), and the median at or above `min_volume`; modelled on `logs.yml`'s baseline | none: history lives in VictoriaMetrics, so a volume drop is judged in the stack and the stack's own death outside it |
| `job` | job of a scheduler inside a program (`configs/zhen-schedules.yaml`) | `time() - S{job=J} > max_silence or absent(S{job=J})` on the scheduler's own last-success series, window twice the job's `every`; a module's rows are generated into the module's rules directory, with its tests | none |
| `workflow` | scheduled workflow in `.github/workflows` | the newest finished run older than twice the cron period, from the CI status textfile | none |
| `heartbeat` | host | `HeartbeatMissing` as today | the other host's mailer, by itself (Phase 5) |
| `delivery` | mailer | `time() - unheaded_alert_mailer_last_delivery_timestamp_seconds > 26h` | the receipt file's age |

"An expectation nothing evaluates" fails in three places: the generator's `--check` (a row of a rule kind with no rule in `expectations.yml`); a producer check (a rule that reads a series named nowhere in the tree and not in `config/monitoring/external-series.txt`); and at run time one rule per live host, `ExpectationsNotEvaluated`, when the warden reports fewer signals than the registry holds for that host, or reports nothing.

### The wardens, and who sees what

One binary, `cmd/warden`, one unit and one account per host. It reads; it holds no mail credential and sends no mail (the answer of 2026-11-03, 5). The mailer, as a host unit on each host, receives, judges and sends (the answer of 2026-11-03, 2; ADR-150 answer 13).

What the warden may read: the registry's installed copy; `systemctl show` for the units it is given (fixed argv, no shell); `stat` of the files it is given; the textfile directory; its own host's listeners over HTTP(S) for `/ready`, `/metrics` and one page each. What it may not: the Docker socket, journal text, the Well, ClickHouse, VictoriaMetrics, any credential but its own service key.

Every `beat_interval` (2 minutes) it sends one beat to its own host's mailer and to the other host's: TLS with the deployment CA, its own service token (ADR-103), a body of at most 16 KiB: host, boot id, sequence number, signals checked, signals missing, up to 50 missing signal ids with their since-times, when the local mailer last saw a pipeline receipt, the date of the last digest sent. A beat carries no log text and no address.

| What is down | Who sees it | How it reaches him |
|---|---|---|
| One unit, timer, file, page, `/ready` on west | west's warden; the generated rule while the stack is up | west's digest (ticket) |
| West's whole stack, west up (the boot of 2026-10-28) | west's warden (containers gone) and west's mailer (pipeline silent), both host units | west's digest, first line; and east's mailer sees "west up, alert path down" in the beat |
| West's mailer | west's warden (its local post fails) says so in the beat to east | east's mailer, as the standby (D15), while east can reach the relay through west |
| West's warden | west's mailer (local findings stale) and east's mailer (no beat) | west's digest |
| West, dead or off | east's mailer: no beat from the warden, none from the mailer | **not by mail today**: east's only way out is through west (ADR-150). The daily report's CI job fails the next day (Phase 8) and the daily line does not arrive (R8). Closed by east's uplink (ADR-150 choice 3), not by this plan |
| East, dead or off | west's mailer, by itself, and `HeartbeatMissing` | west's digest, under "Urgent" |
| East's warden or mailer | west's mailer (no beat; no standby beat) | west's digest |
| The cable, both alive | both mailers | west's digest names east silent; east's standby holds its line until it can send |
| Both hosts, or the house | nothing inside | the CI job; the outside check-in after its sitting; the missing daily line |

### At once, or the digest

| Signal | Ruling today | This plan |
|---|---|---|
| The ten names under `mailer.immediate` (decoys, canary key, MFA reset, a blind traffic watch, a refused approval) | at once (Stevie 2026-11-17; ADR-153, ADR-154, ADR-157) | unchanged; none added |
| A host's beat missing | a page since 2026-10-27; since 2026-11-17 a page leads the digest | the digest, under "Urgent" |
| The alert pipeline silent | the digest's first line; the digest goes out for it alone | Q1's row below, by the mailer that takes the alerts, now from a host unit (2026-12-25) |
| An expected signal missing (unit, timer, file, ready, page, series, log source, volume) | none: a hand-written rule is `none` until promoted with a reason | `none` for a 7-day soak, then `ticket`: the digest (D8) |
| The whole alert path gone, as the other host or the host-unit mailer sees it | none | **Q1.** Recommended: at once, one mail per outage, because while it lasts no intrusion mail can leave; the same reason `TrafficWatchBlind` is on the list. Without his yes: the digest |
| The canary not delivered | none | a line in the next digest that can be sent; from the standby when west's mailer cannot |
| The daily line on a day with nothing open | none: today no digest goes out | **Q2.** Recommended: yes, the one mail a day |
| Phone push | 2026-11-03, 3: self-hosted first | **Q5.** Nothing built before his answer |

### Proven delivery

Three things can be proven, and they are named apart:

1. **The path to the mailer** (exists): a rule fired, Alertmanager routed it, the mailer took it. Every 5 minutes, the pipeline receipt.
2. **A mail the relay accepted** (this plan): `DeliveryCanary` fires in a daily window before `digest_at` at urgency `ticket`, so it travels the route real tickets travel. The mailer knows it by name, lists it nowhere as an open ticket, and when the day's mail is accepted by the relay writes one receipt: date, the canary's fire time, the relay's reply code, the message id. `unheaded_alert_mailer_last_delivery_timestamp_seconds` exports it; the warden reads the receipt file's age; 26 hours without one is a finding that travels in the beat, so the other host says it.
3. **A mail he saw** (not provable by a machine here without reading his mailbox, which this plan does not do): the daily line. He learns that it comes every day; the day it does not is the signal (R8).

Proof, for this plan's exit, is 1 and 2 recorded every day for the soak week, and his word once that the line of a named day reached his inbox and not his spam folder (Step 224). The `immediate` route is proven in CI on throwaway containers (`scripts/monitoring/test-alert-path.sh`) and live only at a game day with him (Step 252): a scheduled live test of it would be a mail at once every time.

## Decisions taken unless Stevie says otherwise

These are my calls, not his rulings. Each is a `[DECIDE]` step and can be flipped by editing it before a run.

| # | Taken | Why |
|---|---|---|
| D1 | The warden sends beats and the mailer receives and judges them. No warden-to-warden listener | his answer 2 puts the receiver with the mailer as a host unit, his answer 5 keeps the warden to watching, ADR-150 answer 13 puts the judgement in the mailer; R3's "warden to warden" was my wording of 10-31 and is read through those |
| D2 | Log sources stay in `config/logging/sources.yaml` and enter the registry by inclusion | one list; `max_silence`, owner and status are already there |
| D3 | The warden never opens the Docker socket, reads no journal text, has no database login. Containers come from `host_state.prom`; log silence is judged in the stack and from the relay's gauge | the socket is root; group `systemd-journal` reads every log line. R3 named "journald's last-entry time": narrowed here, and said so |
| D4 | The warden calls `/usr/bin/systemctl show` with a fixed argv | there is no first-party D-Bus client, and a module for it would be a new third party |
| D5 | The warden's series go through huginn's textfile; its loopback listener serves `/health` and `/ready` only | no new scrape job, no listener off loopback |
| D6 | The beat uses TLS and the service token of ADR-103 on a new route. The old shared-token route stays until east's old sender is retired | a findings digest should not ride a shared secret over plain HTTP; this is the house pattern |
| D7 | Every new alert's `runbook_url` is a section of `wiki/Expectations.md` (a repo file, as `AuthUsersFileRefused` links `wiki/Service-Auth.md`) | a new file under `runbooks/` changes the manifest and voids his seal until he seals again. Runbooks follow in one batch for his seal (Step 253) |
| D8 | Soak, then promote: every new alert name is `urgency: none` for 7 days after west's rollout, then `ticket`. None is `page`, none is `immediate`, without his word | his "no noise" of 2026-10-20 and 2026-11-17; the first week shows what would have filled the digest |
| D9 | Rules that read the warden's series are generated only for a host marked `warden: live` | West's Prometheus reads its rules from the main checkout every 30 s, so a merge is a rollout; this keeps the merge quiet |
| D10 | Readiness is a gauge each service makes about itself in the shared middleware, read by the scrape that already exists | catches (a) and (b) with no new flow to east, where a new inbound flow pages at once |
| D11 | Eight lanes merge into one branch, `feat/monitor-monitors`; one whole run, one review of the whole diff, one merge into develop | one 45-minute run instead of eight; the lanes share `pkg/expectations` |
| D12 | The daily report that leaves the house holds a date, two counts and a signature. No host name, signal name or address | it is public |
| D13 | "Generated document" means an output of a `scripts/gen-*` or `scripts/generate-*` script plus R6's list; "page" means a `cmd/*` that embeds `*.html` | the gate needs something it can count; Step 20 checks both against the tree first |
| D14 | Rows for what does not run are `planned`: Heimdall's lost-event counters (no host runs it), east's Wotan, the log sink's hello | R7 names them; a rule for a producer that is not there is the defect S-WATCH-TRUE removed |
| D15 | East's mailer is a standby: it sends the day's digest only when west's did not, and otherwise nothing | one digest a day stays true with two mailers |
| D16 | Proof of delivery is the receipt (1 and 2 above) plus his word once (3) | reading his mailbox is user data |
| D18 | DNS volume is one total. R5's "per client class" would put a count per LAN client into the metrics | personal data in a label; classes with ADR-118 |
| D19 | Only the dashboard and the board are rebuilt for the readiness gauge at west's rollout; every other service gets it with its next ordinary image | no restart of the whole Kingdom for one gauge; the warden's own sweep reads the others meanwhile |
| D20 | Rows found wrong on the host are tuned in one branch after the soak, with one whole run | the host's copy stays the repository's; at `none` a wrong row costs nothing |
| D17 | A `gap` or `blocked` log-source row that VictoriaMetrics shows shipping for 7 days is set to `shipped`, with the reading as evidence | F10: 34 rows wait on FND-001, closed 2026-12-22; an expectation is only as true as the list |

## Asks for Stevie

Four at a time, each with a recommendation. Round 1 shapes what is built; the rest can be answered while the lanes build.

| Round | # | Question | Recommendation |
|---|---|---|---|
| 1 | Q1 | When the whole alert path is gone (west's stack or mailer silent, as the mailer that still stands sees it), is that mailed at once, once per outage? No ruling covers it | yes: while it lasts no intrusion mail can leave, which is why a blind traffic watch already mails at once. Otherwise it waits for 09:00 |
| 1 | Q2 | R8's daily line: does the digest go out every day, with "Checked N expected signals. All present." when nothing is open? Today a quiet day sends nothing | yes: still one mail a day, and its absence is the only signal left when both hosts or the house are dark |
| 1 | Q3 | The warden's name. DP-304 left it to a Lore sitting that has not named it | keep `warden`: it says what it does, which was the point of renaming Watchdog |
| 1 | Q4 | Where the daily signed report goes (answer 1's CI job): (a) a small public repository of its own, written by one deploy key that opens nothing else; (b) a branch of the main repository; (c) wait | (a): a key on west that can write to the main repository is authority this plan should not create |
| 2 | Q5 | Phone push (answer 3). Nothing first-party reaches a phone without an app or a vendor's push service: (a) wait for the third-party sitting, mail stays the one channel; (b) browser push from the dashboard, which passes through the browser vendor's service and whose standard requires P-256 and AES-128-GCM (two crypto exceptions); (c) a self-hosted relay with its app (a third-party tool) | (a) |
| 2 | Q6 | Proof that a mail arrived: your word once and the daily line (D16), or a canary mailbox on bellis.tech that the mailer may read? | your word and the line. No mailbox is read |
| 2 | Q7 | East's second credential for the sender (ADR-150 answer 11): at this plan's east sitting, or with S-EAST-PAIR? | at this plan's sitting: it is the only road by which "west's mailer is dead" reaches you before east has its uplink |
| 2 | Q8 | Should the dashboard's and Wotan's SLOs count "not ready" as bad, besides `up`? | yes, after the soak week: case (a) would have burned the fast tier inside the hour |
| 3 | Q9 | Units started by hand (hop, the lab namespaces, the Zhen chat, llama): named in the daily line after each boot as "waiting for a manual start", or enabled at boot? | named in the line. Enabling hop at boot stays your open question of 2026-12-22 |
| 3 | Q10 | The outside check-in service: hold the third-party sitting now, or after the CI report has run a month? orion could be the witness with no third party, but it is outside Unheaded | after a month of the CI leg; orion only if you want Unheaded code on it |
| 3 | Q11 | The log sink's own check (ADR-123: a hello line per service, a read-only ClickHouse user): in this plan, or after S-LOG-WEEK-2's verdict? | after: the log store it would read may change |
| 3 | Q12 | ADR-117 keeps Prometheus "until ADR-116's warden exists". This warden evaluates no PromQL. Does Prometheus stay after this plan? | yes. A native evaluator for 177 rules is its own ADR |
| 4 | Q13 | Game days (R4): how often, and with you present? | quarterly, the first at this plan's close, inside the chaos allowlist, with you |
| 4 | Q14 | A new control, `UH-MON-01` ("every expected signal is present, or its absence is on record"), one host probe a host. It opens a finding whenever a signal stays missing past its window | yes, after the soak week; the probe is built either way |
| 4 | Q15 | Scheduled CI runs that are missing: named in the daily line, or counted only while ADR-147 decision 4 stands? | counted only, until CI is fixed |
| 4 | Q16 | Order: before or after S-WEST-GROUND's input filter (sitting 5) and S-EAST-PAIR? | after the input filter, so the mailer's host listener is written into it once; outside S-LOG-WEEK-2's nine days; before S-EAST-PAIR, which then inherits the mailer on east |

## Preflight hypotheses

Each is read in Phase 0 and written to `$S/preflight.md` as held, or as what was found instead. A hypothesis that fails changes the step named.

| # | Hypothesis | Read by | If it fails |
|---|---|---|---|
| H1 | The freeze is lifted for this plan in his words, in `~/tmp/next.md` or the ADR | Step 2 | STOP. Nothing below runs |
| H2 | No `cmd/warden`, no `pkg/expectations`, no `unheaded-alert-mailer.service` exists yet | Step 5 | read what exists; the phase that would build it becomes a review of it |
| H3 | The mailer's `/metrics` hang (case d) is still there | Step 6 | fixed already: Steps 112 and 113 become "the test exists and is red on a mutant" |
| H4 | `Instrument(mux, next)` in `pkg/httputil/middleware.go` still holds the mux, and every first-party HTTP service goes through it | Step 7 | a service outside it gets its own gauge in Phase 3, or a `waived` row with the reason |
| H5 | The next free account numbers and ports are as `pkg/uids` and `pkg/ports` say on the day (2026-12-24: 16766 next in its tier; 19132 free) | Step 8 | take the next free ones; other lanes of the day may have taken these |
| H6 | The gate accepts a wiki path as `runbook_url` (`go run ./cmd/alert-policy -runbooks`) | Step 9 | D7 falls: the runbooks are written first and wait for his seal before the rules merge |
| H7 | `gopkg.in/yaml.v3`, `pkg/metrics`, `pkg/tls`, `pkg/auth` and `pkg/crypto/mlsig` give everything the new code needs | Step 10 | STOP that part and write it under "For Stevie": no new module |
| H8 | East reaches the mail relay through west today (ADR-150: its only way out) | Step 15 | the standby's mail cannot leave at all; Phase 12 installs the watcher and waits for the uplink for the mail |
| H9 | On east, peer west's `in` list and the outbound profiles do not cover a new port or a new account (`wiki/Tripwire.md`) | Step 15 | they do: Steps 234 and 235 are a read, not a change |
| H10 | An unprivileged account can run `systemctl show` under `ProtectSystem=strict`, `ProtectProc=invisible` and `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6` | Step 195 | the property that blocks it is loosened in the unit, named in the review, never the sandbox as a whole |
| H11 | The backup sets' `LATEST` files and the textfile directory are readable by an account with no group | Step 12 | an ACL for the warden on those paths (the house pattern of `unheaded-ci-status`), never a wider mode |
| H12 | GitHub mails him when a scheduled workflow of a repository he owns fails | Step 249 | the CI leg proves the report is missing but tells nobody: it waits for the outside check-in |
| H13 | The six alert names of F11 are still without a test | Step 11 | the baseline of `check-monitors-can-fail` is what is found |
| H14 | West's input filter (S-WEST-GROUND sitting 5) is not applied yet | Step 13 | applied: the mailer's host listener needs its line in `deploy/nftables/west.nft` before Step 203 |

## Known-failures baseline

Develop `14a48116f`, the whole run of 2026-12-24 (`rc3live.out`): suite 252 ok, 0 FAIL. Allowed reds, and nothing else:

- gosec: 27 findings.
- `pkg/cartridge` `TestLoad_VerifierBudget`, as root (the 7.0 budget row is held, ADR-108).
- the meta-gate's `check-sbom-trend`.

Step 16 takes the baseline again on the day. A red that is not in it is this plan's until shown otherwise. A `FAIL` that passes alone three times with `-count=3` is a flake: name it and go on. `HostOOMKill` at every whole run is known noise (`pkg/sandbox`'s two deliberate kills).

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes a host, names its undo · [TEST] written first, seen red · [DECIDE] my call with its reason · [STEVIE] his hands or his word · [DOC-UPDATE] records · [P] may run beside another [P] phase

```
R=$(git -C "${UNHEADED_REPO:-$HOME/tmp/unheaded}" rev-parse --show-toplevel)   # the main checkout, on develop
ST=${XDG_STATE_HOME:-$HOME/.local/state}/unheaded
S=$ST/monitor-monitors          # reports, reviews, readings
WT=$(dirname "$R")/wt           # worktrees: $WT/mm-<lane>, branch feat/mm-<lane>
I=$WT/mm                        # the integration branch feat/monitor-monitors
C=$WT/mm-clean                  # a clean detached worktree for the whole run
T=$ST/tools                     # q.sh: PromQL against west's Prometheus
V=$ST/run-verify.sh             # the whole suite, ci-local, the meta-gate
BK=/var/backups/monitor-monitors
LIM='systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M'
HEAVY='systemd-run --user --scope -q -p MemoryHigh=6G -p MemoryMax=7G -p MemorySwapMax=1G -p CPUWeight=20 -p IOWeight=20'
```

A build agent runs only the packages it touched, always as `$LIM go test -race -count=1 -p 2 <packages>`; never `./...`, never `scripts/ci-local.sh`, never the meta-gate. Appendix B is the brief each one is given.

---

# LANE B: built in worktrees, no host changed

When a lane's exit gate passes, the coordinator merges it into `$I` at once: build and vet of what it touched, its package tests, and every generated file regenerated, never merged by hand. A later lane branches from every earlier one.

## PHASE 0: PREFLIGHT (Steps 1-18)

**Goal**: the freeze is lifted in his words, the tables "State found" and "Preflight hypotheses" are read again, and the baseline is taken. **Time**: 30 minutes and one whole run. **Agent**: coordinator.

- [ ] **Step 1** [B] ~1m: `mkdir -p $S/bin && cd $R && git status --short && git log -1 --format='%h %G? %s' && git rev-list --count origin/develop..develop`
- [x] **Step 2** [R][V] ~3m: H1. `grep -n -i 'monitor' ~/tmp/next.md | head -20; sed -n 5,8p $R/docs/adr/ADR-116-monitor-the-monitors.md`. His words that lift the freeze for this plan are copied, with their date, to the top of `$S/preflight.md`.
  - Found → go on. Not found → STOP: this plan's Status line holds.
- [ ] **Step 3** [B] ~1m: gpg: `cd $R && git commit-tree -S 'HEAD^{tree}' -m probe </dev/null >/dev/null 2>&1 && echo GPG_OK || echo GPG_LOCKED`. Locked: `--no-gpg-sign` from here on, each hash listed in the hand-off.
- [ ] **Step 4** [B] ~1m: `~/tmp/west-hold/west-hold --status`. Expect `hold=true`. Never changed here.
- [x] **Step 5** [B] ~2m: H2. `cd $R && ls -d cmd/warden pkg/expectations deploy/systemd/unheaded-alert-mailer.service 2>&1; git log --oneline -8 -- config/monitoring/expectations.yaml cmd/alert-mailer monitoring/docker-compose.yml`
- [x] **Step 6** [R] ~15m: H3. `cd $R && git log --oneline --since=2026-12-23 -- cmd/alert-mailer pkg/wotan-client pkg/transport pkg/metrics; git log --oneline develop..fix/r5-finds 2>/dev/null | head` (the finds of 2026-12-24 were being mended on that branch). Then read what `/metrics` waits for: `grep -n 'HandlerFor\|DefaultRegistry' cmd/alert-mailer/main.go pkg/metrics/*.go | head`, and what the Wotan client registers in the default registry and under which lock. Two lines in `$S/preflight.md`: the cause, and whether it is fixed.
- [x] **Step 7** [B] ~3m: H4. `cd $R && grep -n 'func (m \*ServiceMetrics) Instrument' pkg/httputil/middleware.go; for f in $(grep -rl 'http.Server{' cmd services --include='*.go' | grep -v _test); do d=$(dirname $f); grep -rqs 'NewServiceMetrics' $d || echo "outside the middleware: $d"; done | sort -u | tee $S/outside-middleware.txt`
- [x] **Step 8** [B] ~1m: H5. `cd $R && grep -n 'Next free\|= 167[6-9][0-9]' pkg/uids/uids.go | tail -8; grep -n '= 1913[0-9]' pkg/ports/ports.go; git branch --list 'feat/*' | head -20` (another lane may hold a number on a branch not merged yet).
- [x] **Step 9** [B] ~2m: H6. `cd $R && go run ./cmd/alert-policy -runbooks; echo rc=$?; grep -n 'runbook_url: "wiki/' monitoring/prometheus/rules/*.yml | head -3`
- [x] **Step 10** [B] ~1m: H7. `cd $R && grep -n 'gopkg.in/yaml.v3' go.mod && ls -d pkg/metrics pkg/tls pkg/auth pkg/crypto/mlsig pkg/statefile pkg/logsources`
- [x] **Step 11** [B] ~1m: H13. Appendix C's "alert names with no test" loop, to `$S/untested.txt`.
- [x] **Step 12** [B] ~2m: H11. `ls -l /srv/backups/*/LATEST 2>&1 | head; ls -ld /var/lib/unheaded/textfile; getfacl -p /var/lib/unheaded/textfile 2>/dev/null | head -12`
- [x] **Step 13** [S][B] ~1m: H14, a read. `sudo nft list tables; systemctl is-active unheaded-nft 2>/dev/null; grep -n '1913[0-9]' $R/deploy/nftables/west.nft`
- [x] **Step 14** [B] ~5m: the live readings again, to `$S/state.txt`: `docker ps --format '{{.Names}} {{.Status}}' | sort; systemctl --failed --no-legend; systemctl --user --failed --no-legend; systemctl list-timers --all --no-legend 'unheaded-*' | wc -l; curl -s http://127.0.0.1:9093/api/v2/alerts | jq -r '.[].labels.alertname' | sort | uniq -c`; then Appendix C's `/ready` sweep.
- [x] **Step 15** [B] ~5m: H8, H9 and answer 6, read only, and **no probe**: a new outbound flow from east, or a new inbound port, pages at once. `timeout 15 ssh -o BatchMode=yes govan@east 'systemctl is-active unheaded-heartbeat.timer; systemctl --failed --no-legend; ip route show default; sudo -n grep -n -E "^(peers|profiles|windows)|address|in:|accounts|ports" /etc/unheaded/watch.yaml | head -60'`; on west `sudo nft list ruleset | grep -n -i -E 'masquerade|snat' | head`. Write: does east still beat; is east's default route west; which inbound ports peer west may open; which accounts may send to port 587 or 465.
- [ ] **Step 16** [B] ~45m: the baseline. `cd $R && git worktree add --detach $C develop && $HEAVY env V_DIR=$S $V $C baseline; tail -30 $S/baseline.out`. Nothing else heavy runs beside it.
- [x] **Step 17** [W] ~10m: `$S/preflight.md`: H1 to H14, each "held" or what was found, and the step it changes.
- [ ] **Step 18** [V]: **PHASE 0 EXIT GATE**: `$S/preflight.md` has 14 rows; `$S/baseline.out` shows only the allowed reds; H1 held.
  - A red outside the baseline → find the commit that brought it (`git log --oneline 14a48116f..develop | head -30`); it is not this plan's, and it is named in the hand-off before any lane starts.

**Definition of done**: every hypothesis read on the day; nothing built on a reading older than the day.

## PHASE 1: THE REGISTRY AND ITS GATE (Steps 19-43)

**Goal**: the schema, a loader that refuses a bad file, every service, timer, log source, backup, generated document and page named in it, and a gate that fails for one that is not. **Prerequisite**: Phase 0. **Time**: one night. **Agent**: build agent A, lane `registry`; a fresh reviewer after.

- [x] **Step 19** [B] ~1m: `cd $R && git worktree add -b feat/mm-registry $WT/mm-registry develop`
- [x] **Step 20** [R] ~20m: the model: `pkg/logsources/logsources.go` and its test (how units, compose services and hosts are enumerated; the env overrides the meta-gate uses), `scripts/check-log-sources.sh`, the `check-log-sources` line and `provoke_log_sources` in `scripts/check-gates-can-fail.sh`. Then what D13's enumerators find today, to `$S/enumerators.txt`: `cd $WT/mm-registry && ls scripts/gen-* scripts/generate-* 2>/dev/null; find cmd -name '*.html' | cut -d/ -f2 | sort -u; ls deploy/systemd/*.timer deploy/systemd/user/*.timer | wc -l; grep -l 'schedule:' .github/workflows/*.yml; grep -h 'job_name' monitoring/prometheus/prometheus.yml config/victoria/scrape.yml | sort -u`
  - [DECIDE] D13 stands when both lists look like what a person would call the generated documents and the fronts. Override only if a list is empty or names test fixtures: then the enumerator is an explicit list in the registry's header, and the gate checks the list against the tree both ways.
- [x] **Step 21** [TEST] ~40m: `pkg/expectations/expectations_test.go`:
  1. a good file loads; `defaults:` fills a row that leaves its window out, and a row's own value wins;
  2. an unknown field, an unknown kind, a duplicate `signal`, a `signal` that does not start with its own host and kind, a host not under `hosts:`: each refused, all findings joined in one error;
  3. a window that is not `<n>m|h|d`, or zero: refused;
  4. `absence` shorter than 20 characters, or equal to the signal's name: refused;
  5. `status: waived` or `planned` with no reason: refused; `urgency: page`: refused (it takes his word and a code change);
  6. `runbook` that names no file in the repository: refused;
  7. `include.log_sources` that cannot be read: refused, never skipped;
  8. `ForHost("west")` returns only west's rows; `EvaluatedBy(kind)` is never empty for a kind in `Kinds`.
- [x] **Step 22** [B][V] ~2m: red: `cd $WT/mm-registry && $LIM go test -race -count=1 -p 2 ./pkg/expectations/`
- [x] **Step 23** [W] ~90m: `pkg/expectations/expectations.go` (types, `Load` with `KnownFields(true)`, `Validate`, the defaults, `ForHost`, `Kinds`, `EvaluatedBy`) and `pkg/expectations/beat.go`: the beat's wire type with its bounds and its own `Validate` (16 KiB, 50 findings, ids matching the signal pattern), written here once so Phases 4, 5 and 6 share one type. `cmd/warden/main.go`: a subcommand table (`cmdline` conventions) with one subcommand, `check [--host H]`, which loads the registry and prints the count by host and kind; later phases add one file and one table line each.
- [x] **Step 24** [B][V] ~2m: green, the same command and `./cmd/warden/`.
- [x] **Step 25** [TEST] ~40m: `pkg/expectations/coverage_test.go`, each on a fixture tree under `testdata/`: a long-running unit file with no row; a timer with no row (system, then user); a compose service of either file; a scrape job of either file; a scheduled workflow; a `scripts/gen-*` output; a `cmd/<x>` with an embedded page and no `page` row; a backup, drill, offsite or mirror unit with a `timer` row and no `file` or `series` row for what it produces; a job in a schedules file with no `job` row: case (i); a first-party listener with no `ready` row and no `ready: none` reason. Each fails and names the missing row. And the other way: a row whose `match` names nothing in the tree fails as stale.
- [x] **Step 26** [B][V] ~2m: red.
- [x] **Step 27** [W] ~90m: `pkg/expectations/coverage.go`: the enumerators, each with an env override for the meta-gate (`EXPECTATIONS_FILE`, `EXPECTATIONS_UNITS_DIR`, `EXPECTATIONS_COMPOSE`, `EXPECTATIONS_SCRAPE`, `EXPECTATIONS_WORKFLOWS`, `EXPECTATIONS_SCRIPTS`, `EXPECTATIONS_CMD`, `EXPECTATIONS_SCHEDULES`).
- [x] **Step 28** [B][V] ~2m: green.
- [x] **Step 29** [B][V] ~25m: mutants, at least ten, each seen red and restored, to `$S/registry-mutants.txt`: each of the ten enumerators returning nothing; strict fields off; the waiver reason not required; the stale-row check off.
- [x] **Step 30** [C]: commit (`feat(expectations): the registry's schema, loader and coverage check`).
- [x] **Step 31** [W] ~10m: the one existing row, carried over with its meaning: `signal: west/series/alert-mail-volume`, `kind: series`, `match: unheaded_alert_mailer_messages_total{outcome="sent"}`, `over:` the cap sentence, `decided: DP-710, 2026-11-04`. `detection.yml`'s comment on `AlertMailVolumeHigh` still names the file truly.
- [x] **Step 32** [B] ~5m: D17's reading, a read of west: `. $T/q.sh; q 'count by (host, unit) (increase(unheaded_log_lines_total[7d]) > 0)' | sort > $S/sources-truth.txt; q 'syslog_relay_source_last_seen_timestamp_seconds' >> $S/sources-truth.txt`
- [x] **Step 33** [W] ~20m: [DECIDE] D17. In `config/logging/sources.yaml`, each `gap` or `blocked` row that `$S/sources-truth.txt` shows shipping becomes `shipped`, its `note` gaining "seen shipping 7 days to <date>". A row the reading does not show stays as it is. Override only if he wants S-LOG-HARVEST to own every status: then no row changes and the list goes under "For Stevie".
- [x] **Step 34** [W] ~3h: the rows, by enumerator, in blocks with a comment header each (later lanes append to their own block, so merges add and do not collide). Run `go test ./pkg/expectations/ -run TestCoverage -v` after each block: it lists what is still missing.
  - units and timers: west's and east's, by where `wiki/Systemd-Units.md` says each is installed; `boot: manual` for what a ruling starts by hand (`unheaded-hop`, `unheaded-lab-netns@`, `unheaded-zhen-app`, `unheaded-llama`, the wire-compliance pair: 2026-12-22 and 2026-12-24);
  - containers of both compose files; one-shots (`volume-init`, `clickhouse-schema`) `waived: exits 0 by design`;
  - scrape jobs of both files; the five scheduled workflows (`urgency: none`, Q15); every job of `configs/zhen-schedules.yaml`, window twice its `every`;
  - backups: each timer, and the `LATEST` file or the last-success series it produces;
  - R6: the SBOM and inventory, `references/timeline.md` and its mirrors, `wiki/ADR-Index.md` against `docs/adr/ADR-INDEX.md`, the CBOM, the compliance evidence's newest time, the findings register, the Kanban board's newest change (its series comes in Phase 3);
  - R7: Prometheus rule-evaluation failures and scrapes, Alertmanager's failed notifications (its scrape job comes in Phase 3), the mailer's failed sends and open tickets, Vector's buffer and sink errors (their rules exist), the warden's own cycle time; `planned` for Heimdall's lost-event counters, east's Wotan, the sink's hello (D14);
  - `ready` and `page` rows for every first-party listener and every front.
- [x] **Step 35** [B][V] ~3m: `cd $WT/mm-registry && $LIM go test -race -count=1 -p 2 ./pkg/expectations/ ./pkg/logsources/ && go run ./cmd/warden check | tee $S/registry-counts.txt`. Green against the real tree; the counts by host and kind are the figures the daily line will carry.
  - [D] a row the coverage test still wants and that should not exist (a unit file that is an example, a template never instantiated) → `waived` with that reason, never an edit to the enumerator to make it go away.
- [x] **Step 36** [W] ~20m: `scripts/check-expectations.sh` (the wrapper, as `check-log-sources.sh` is), its line in `scripts/check-gates-can-fail.sh` (`check-expectations|provoke_expectations|fast|a systemd timer with no row in config/monitoring/expectations.yaml`) with `provoke_expectations` beside `provoke_log_sources`, and its step in the workflow that runs `check-log-sources.sh` (`grep -rn check-log-sources .github/workflows scripts/ci-local.sh`).
- [x] **Step 37** [B][V] ~3m: `scripts/check-expectations.sh; echo rc=$?` (0); the provocation by hand: `d=$(mktemp -d -p $S) && cp deploy/systemd/*.timer $d/ && cp deploy/systemd/unheaded-well-backup.timer $d/unheaded-mm-probe.timer && EXPECTATIONS_UNITS_DIR=$d scripts/check-expectations.sh; echo rc=$?; rm -r $d` (1, naming the probe); `shellcheck scripts/check-expectations.sh; scripts/check-spdx.sh`. The meta-gate itself is the coordinator's (Step 180).
- [x] **Step 38** [W][DOC-UPDATE] ~40m: `wiki/Expectations.md`: R1 in one paragraph; the schema; one section per kind (its anchor is the `runbook` target: what the absence means, the first three checks, how to waive or tune a row); the defaults of 2026-11-03 and how a row overrides one. A link from `wiki/Alerting.md` and the sidebar.
- [x] **Step 39** [C]: commit (`feat(expectations): every unit, timer, job, document and page has a row; the gate`).
- [x] **Step 40** [B] ~60m: one fresh reviewer, Appendix D's brief, the range `develop...feat/mm-registry`, output `$S/review-registry.md`. Its own points: can a row be written that satisfies the gate and is evaluated by nothing; can a waiver hide; does a malformed include pass.
- [x] **Step 41** [D] ~60m: each finding medium or higher gets a test seen red, then the fix; lows under 15 minutes are fixed, the rest listed.
- [x] **Step 42** [B] ~2m: the integration branch: `cd $R && git worktree add -b feat/monitor-monitors $I develop && cd $I && git merge --no-ff --no-edit feat/mm-registry 2>/dev/null || git merge --no-ff --no-edit --no-gpg-sign feat/mm-registry; $LIM go test -race -count=1 -p 2 ./pkg/expectations/ ./cmd/warden/`
- [x] **Step 43** [V]: **PHASE 1 EXIT GATE**: the last review reads `VERDICT: ready`; `scripts/check-expectations.sh` is 0 in `$I` and 1 on the provocation; `$S/registry-mutants.txt` counts ten or more.
  - If fail → do not start Phases 2 to 4: they all read this package.

**Definition of done**: steps run or `[STUCK]` with the log; the mutants counted; no new module in `go.mod` (`git diff develop -- go.mod go.sum` is empty); the wiki page names every field.

## PHASE 2: RULES FROM THE REGISTRY (Steps 44-69) [P]

**Goal**: every row of a rule kind has a generated Prometheus rule with a test that fires it; a monitor that cannot fail fails the build; nothing here mails yet. **Prerequisite**: Phase 1. **Time**: one night. **Agent**: build agent B, lane `rules`.

- [x] **Step 44** [B] ~1m: `cd $R && git worktree add -b feat/mm-rules $WT/mm-rules feat/monitor-monitors`
- [x] **Step 45** [R] ~25m: how a generated rule file is made and held here: `cmd/alert-policy/main.go` (`--check`, the refusal of a hand rule that is not `urgency: none`, `-runbooks`), `go run ./cmd/crypto-inventory rules --check`, `monitoring/prometheus/rules/crypto.yml` and `tests/crypto_test.yml`, `logs.yml`'s `baseline7d` rules, `scripts/gen-prom-keep-list.py`'s header, `scripts/check-prometheus-rules.sh` (it starts throwaway Prometheus containers and touches no store: read it before running it).
- [x] **Step 46** [TEST] ~90m: `cmd/warden/rules_test.go`, golden files under `testdata/`: one registry fixture per kind gives exactly the rule text expected; output is sorted and the same on every run; every alert carries `signal`, `kind`, `host`, `urgency: none`, a summary made from the row's `absence`, and `runbook_url` from its `runbook`; every rule that reads a series has its `absent()` twin, so no data is never quiet; a host marked `warden: planned` gets no rule that reads the warden's series (D9); `rules --check` exits 1 on a stale file and names the row. And `monitoring/prometheus/rules/tests/expectations_test.yml`: for each alert name of Appendix C a firing case and a quiet case.
- [x] **Step 47** [TEST] ~15m: within it, `ServiceNotReady`: `unheaded_service_ready == 0` for the row's window fires with the service and host in the summary; a missing gauge on a target that is `up` fires the same alert with "reports no readiness"; a target that is down does not (that is `ExpectedScrapeDown`'s, one alert a cause). Fixture rows for both hosts' dashboards: cases (a) and (b).
- [x] **Step 48** [TEST] ~15m: `ExpectedLogSourceSilent`, both forms: a `shipped` journal row with no line for its own `max_silence` while its host still ships; a syslog-device row whose last-seen gauge is older than its `max_silence`, with `pihole/journal` at 24 h as the fixture: case (e). A `shipped` source with no series at all fires the absent twin: zero lines ever is not quiet, case (h). Quiet: a `gap` row (the daily line's business, Step 135); a host whose whole journal stopped (that is `JournalNotShipping`'s). The two `<host>/log-source/any` rows (added 2026-12-25): no line of any source for 30 minutes by the wall clock fires, and so does the series being absent; quiet for `boot_grace` after west boots.
- [x] **Step 49** [TEST] ~10m: `ExpectedSeriesStale` on `form: timestamp`, with the board's gauge 15 days old against 14 d as the fixture: case (f). Quiet at 13 days. The absent twin fires when the gauge is gone.
- [x] **Step 50** [TEST] ~15m: `ExpectedJobLate`: a job whose last success is older than twice its `every` fires and names the job; one that has never succeeded has no series and fires the absent twin; a job inside its window is quiet. The fixture is a weekly job last good on 2026-11-12: case (i). Zhen's rows are generated into `modules/zhen/prometheus/rules/`, with their tests in that directory's `tests/`, so they load only while the module is on.
- [x] **Step 51** [TEST] ~20m: `ExpectedVolumeDrop`: the last hour at 5 % of the 7-day median fires after the window; 50 % does not; three days of history do not (four are needed); a median under `min_volume` does not; the series gone fires the absent twin, not the drop.
- [x] **Step 52** [B][V] ~3m: red: `cd $WT/mm-rules && $LIM go test -race -count=1 -p 2 ./cmd/warden/`
- [x] **Step 53** [W] ~3h: `cmd/warden/rules.go` (`warden rules [--check] [--exprs]`) and its output `monitoring/prometheus/rules/expectations.yml`, headed "generated from config/monitoring/expectations.yaml; do not edit". `--exprs` prints `signal<TAB>expression`, for Step 62.
- [x] **Step 54** [B][V] ~3m: green; `go run ./cmd/warden rules --check; echo rc=$?` (0).
- [x] **Step 55** [B] ~1m: the keep list, by its script and never by hand: `python3 scripts/gen-prom-keep-list.py && git diff --stat monitoring/prometheus/`
- [x] **Step 56** [B][V] ~10m: `$LIM scripts/check-prometheus-rules.sh 2>&1 | tail -15`. Both Prometheus versions pass every test file; the keep list is current.
  - [D] a template function one version lacks → write the summary without it; the two majors differ (the script's header).
  - [D] "series not in rule-series.txt" → the generator was not rerun after the last registry edit; rerun the step above.
- [x] **Step 57** [B][V] ~30m: mutants, at least ten, to `$S/rules-mutants.txt`: a threshold turned round; a `for:` dropped; the absent twin dropped; the host guard of `ExpectedLogSourceSilent` dropped; `min_days` 4 to 1; the D9 guard dropped (a planned host gets warden rules); `urgency` written as `ticket`; the sort removed; `--check` always 0; the `runbook_url` left empty. Each red in a golden test, a promtool test or `alert-policy --check`.
- [x] **Step 58** [C]: commit.
- [x] **Step 59** [TEST][W] ~60m: a firing and a quiet case for each name in `$S/untested.txt` (on 2026-12-24: `AlertMailVolumeHigh` and five compliance rules), in the test file of the rule's own file.
- [x] **Step 60** [W] ~45m: `scripts/check-monitors-can-fail.sh`: every alert name in `monitoring/prometheus/rules/*.yml` and in each module's rules appears as an `alertname:` in a test file; every kind in `pkg/expectations.Kinds` has a `TestProvoke_<Kind>` in the tree (Phase 4 writes them; until that lane merges the names are in a shrink-only list, `docs/policy/monitors-unprovoked.txt`); nothing else is excused. Registered in the meta-gate: `check-monitors-can-fail|provoke_monitors_can_fail|fast|an alert rule with no test that fires it`.
- [x] **Step 61** [B][V] ~3m: `scripts/check-monitors-can-fail.sh; echo rc=$?` (0); by hand, a copy of the rules directory with one alert renamed, pointed at by `MONITORS_RULES_DIR`: 1. `shellcheck`, `scripts/check-spdx.sh`.
- [x] **Step 62** [B] ~15m: what would fire the minute this merges, read from west and written to `$S/day-one.txt`: `. $T/q.sh; go run ./cmd/warden rules --exprs | while IFS=$'\t' read -r sig expr; do n=$(q "$expr" | wc -l); [ "$n" -gt 0 ] && echo "$sig $n"; done`
- [x] **Step 63** [W][V] ~40m: each line of `$S/day-one.txt` gets one of three ends, written beside it: a true finding (kept; listed for Stevie with what it means); a wrong window (the row's own value, his answer 4); not expected after all (`planned` or `waived`, with the reason). None is ended by loosening a default.
- [x] **Step 64** [B][V] ~2m: `go run ./cmd/alert-policy --check && go run ./cmd/alert-policy -runbooks; echo rc=$?`. No `promote:` entry is added here (D8).
- [x] **Step 65** [DOC-UPDATE] ~20m: `wiki/Alerting.md`'s table gains the alert names of Appendix C with "none (soak), then ticket"; `wiki/Expectations.md` gains, per kind, the alert that speaks for it.
- [x] **Step 66** [C]: commit.
- [x] **Step 67** [B] ~60m: one fresh reviewer, Appendix D, `feat/monitor-monitors...feat/mm-rules`, output `$S/review-rules.md`. Its own points: a row that makes its own rule unable to fire; an expression that is quiet when the series is gone; a label that could carry free text.
- [x] **Step 68** [D] ~60m: medium and higher fixed with tests.
- [x] **Step 69** [V]: **PHASE 2 EXIT GATE**: `VERDICT: ready`; the rule script green in both versions; `rules --check` 0; `$S/day-one.txt` has an end on every line; the mutants counted. *Third review, 2027-01-01: ready. Both images are Prometheus 3.15.1 today, so "both versions" is one run.*
  - If fail → Phase 9 does not start; the other lanes go on.

**Definition of done**: every alert name of Appendix C has a firing and a quiet test; the six of F11 have theirs; no rule mails.

## PHASE 3: THE SERIES THAT ARE MISSING (Steps 70-87) [P]

**Goal**: each expectation that needs a series nobody makes today gets its producer, with a test: readiness, the board's freshness, user timers, CI run times, Alertmanager's own counters. **Prerequisite**: Phase 1. **Time**: one night. **Agent**: build agent C, lane `series`.

- [x] **Step 70** [B] ~1m: `cd $R && git worktree add -b feat/mm-series $WT/mm-series feat/monitor-monitors`
- [x] **Step 71** [TEST] ~60m: `pkg/httputil/ready_test.go` (run with `-count=1`: the package's metrics registry does not survive `-count=N`):
  1. a mux whose `GET /ready` answers 200 exports `unheaded_service_ready` 1 and a checked-at time; 503 exports 0;
  2. the check runs on its own ticker (`READY_CHECK_INTERVAL`, default 15s; zero or negative refused at start), in process, with no socket;
  3. a `/ready` handler that hangs gives 0 after 5 s and `/metrics` still answers at once;
  4. the check's own request is not counted in `unheaded_http_requests_total`;
  5. a mux with no `/ready` pattern exports neither series;
  6. the ticker stops with its context.
- [x] **Step 72** [B][V] ~2m: red: `cd $WT/mm-series && $LIM go test -race -count=1 -p 2 ./pkg/httputil/`
- [x] **Step 73** [W] ~90m: the gauge, inside `Instrument` or beside it, so every service that already calls the shared middleware gets it with no change of its own (D10).
- [x] **Step 74** [B][V] ~3m: green; mutants (the timeout removed: test 3 red; the self-count exclusion removed: test 4 red; the interval check removed: test 2 red) to `$S/series-mutants.txt`.
- [x] **Step 75** [W] ~30m: each directory in `$S/outside-middleware.txt` that has a listener and a `ready` row: its own gauge by the same helper, or the row set to `ready: none` with the reason. The Zhen front's loopback listener and the mailer are read first.
- [x] **Step 76** [C]: commit.
- [x] **Step 77** [TEST][W] ~75m: kanban-app exports `kanban_board_last_change_timestamp_seconds`: the newest `updated_at` on the board, asked of the Well every `KANBAN_FRESHNESS_INTERVAL` (default 5m), not read from what the board loaded at start; no series while the Well does not answer. The test uses the package's fake of the Well; it never dials a port (`docker` reaches the live Well on this machine).
- [x] **Step 78** [TEST][W] ~45m: `scripts/monitoring/test-user-units-textfile.sh` first, red: the textfile also carries `unheaded_user_timer_last_trigger_timestamp_seconds{uid,unit}` and `unheaded_user_unit_active{uid,unit}`. Then `user-units-textfile.sh`. `shellcheck`.
- [x] **Step 79** [TEST][W] ~30m: `scripts/monitoring/ci-status-textfile.sh` writes `unheaded_ci_run_finished_timestamp_seconds{workflow}` beside the success gauge; its test first (a recorded API answer as the fixture; the script is not run against the network here).
- [x] **Step 80** [R][W] ~40m: R5's volumes. Read which series carries each: `grep -n 'unheaded_log_lines_total' config/vector/vector.yaml | head -3; grep -rn '_backup_bytes' scripts/backup scripts/well | head`. Missing ones are added where the number is already known (a `.prom` line in the Well backup script, as the ClickHouse and VictoriaMetrics backups write `unheaded_store_backup_bytes`), each with its neighbour's test. Pi-hole's DNS volume: the relay's written count per source (label bounded by `sources.yaml`'s ids) only if no existing series carries it. No per-client label (D18).
- [x] **Step 81** [W] ~25m: R7's Alertmanager counters: a scrape job `alertmanager` in `monitoring/prometheus/prometheus.yml`, its `scrape` row and the `series` row for failed notifications in this lane's block of the registry; then `python3 scripts/gen-prom-keep-list.py`.
- [x] **Step 82** [B][V] ~12m: `$LIM go test -race -count=1 -p 2 ./pkg/httputil/ ./cmd/kanban-app/... ./pkg/expectations/ && scripts/monitoring/test-user-units-textfile.sh && $LIM scripts/check-prometheus-rules.sh 2>&1 | tail -5 && scripts/check-expectations.sh`
  - [D] `promtool check config` refuses the new job → read the job above it; the keep markers must sit inside the job.
- [x] **Step 83** [DOC-UPDATE] ~20m: each new key in the wiki page that owns its service (`READY_CHECK_INTERVAL` in the developer guide's "required endpoints" and in `wiki/Expectations.md`; `KANBAN_FRESHNESS_INTERVAL` in the board's page); the new series in `wiki/Alerting.md`.
- [x] **Step 84** [C]: commit.
- [x] **Step 85** [B] ~50m: one fresh reviewer, Appendix D, `feat/monitor-monitors...feat/mm-series`, output `$S/review-series.md`. Its own points: can the readiness check slow or hang a scrape; can it call a handler that changes state; does a gauge lie after the Well comes back.
- [x] **Step 86** [D] ~45m: medium and higher fixed with tests.
- [x] **Step 87** [V]: **PHASE 3 EXIT GATE**: `VERDICT: ready`; Step 82 green; every new series has a registry row and a line in the wiki. *second review of 2026-12-28: ready; Step 82 green.*

**Definition of done**: no producer without a test; no new label with free text; the series budget named in the hand-off (two series a service for readiness).

## PHASE 4: THE WARDEN (Steps 88-109) [P]

**Goal**: one static binary that reads a host's rows every minute and says what is missing, to the textfile, the journal and a status file, under an account that can read and nothing more. **Prerequisite**: Phase 1. **Time**: one to two nights. **Agent**: build agent D, lane `warden`.

- [x] **Step 88** [B] ~1m: `cd $R && git worktree add -b feat/mm-warden $WT/mm-warden feat/monitor-monitors`
- [x] **Step 89** [R] ~30m: the neighbours: `cmd/unheaded-watch` (a long-running sampler that writes a textfile) and `deploy/systemd/unheaded-watch-sample.service`; `cmd/healthprobe` (the TLS client from the environment, no redirects); `cmd/huginn/textfile.go` (what a textfile line must look like to be forwarded); `pkg/statefile`; `deploy/systemd/README.md#isolation`; `pkg/cmdline`'s Spec.
- [x] **Step 90** [TEST] ~60m: `cmd/warden/eval_unit_test.go`, `systemctl` behind a function the test replaces:
  1. `ActiveState=active` is present; anything else is missing, with the state as the reason;
  2. `boot: enabled` and `UnitFileState` not `enabled`: missing, "will not come back after a boot", even while active: case (g);
  3. `boot: manual` and cleanly inactive (`expectations.NotStarted`: `ActiveState=inactive`, `Result=success`): state `manual`, not missing. One that failed was started and is missing (amended 2026-12-25, second review of Phase 1);
  4. the argv is exactly `systemctl show --no-pager --property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts -- <units>`; a unit name outside `[A-Za-z0-9@:._-]` is refused when the registry loads;
  5. `systemctl` not answering in 10 s: `unknown`; unknown for longer than the row's window is missing ("could not be read");
  6. timers: the timer not active or not enabled; its service's `Result` not `success`; `LastTriggerUSec` older than the window; inside `boot_grace` (30m) after a boot a timer that has not fired yet is not missing.
- [x] **Step 91** [TEST] ~40m: `eval_file_test.go`: missing, too old, smaller than `min_volume`; a relative path, a path with `..`, a path outside `WARDEN_FILE_ROOTS`, a symlink that leaves the roots: refused at load. `host_state.prom` read with a 1 MiB cap: a container not running is missing; the file older than 5 minutes makes every container row `unknown`. The operator's user-units textfile read the same way for user timers.
- [x] **Step 92** [TEST] ~50m: `eval_http_test.go`, against `httptest` servers with a throwaway CA:
  1. `/ready` 200 is present; three answers in a row that are not 200 are missing, with at most 64 characters of the body, cut to `[a-z0-9 _.:-]`, as the reason ("wotan down");
  2. a redirect is not followed; a certificate the deployment CA did not sign is a failure; 4 s is the limit;
  3. a row whose address is not loopback and not in `WARDEN_LOCAL_ADDRS` is refused at load: the warden asks its own host only.
- [x] **Step 93** [TEST] ~20m: the `page` kind: 502, 503, 504 or no answer is missing ("the front answers and nothing is behind it"): case (c). 200, a redirect or 401 is present. No credential is sent and the body is not read.
- [x] **Step 94** [TEST] ~20m: the local `scrape` kind: a `/metrics` whose handler never returns is missing after 4 s: case (d). At most 4 MiB is read. The relay's last-seen gauge is taken from such a read by name.
- [x] **Step 95** [TEST] ~40m: `state_test.go` and `output_test.go`: a finding keeps its first-seen time across cycles and across a restart; it clears after two good cycles; the journal gets one line when it opens and one when it clears, none per cycle; `warden.prom` is replaced atomically and holds `unheaded_expectation_missing{signal,kind}`, `unheaded_warden_signals{state}`, `unheaded_warden_last_cycle_timestamp_seconds`; every label value comes from the registry and passes huginn's textfile check; `status.json` is 0640.
- [x] **Step 96** [TEST] ~20m: `main_test.go`: `--interval` zero or negative refused ("a warden that never checks must not look healthy"); a row of this host whose kind it cannot evaluate: refuses to start and names it; `/ready` is 503 until one full cycle has ended; `--version` and `--help` in the house shape.
- [x] **Step 97** [B][V] ~3m: red: `cd $WT/mm-warden && $LIM go test -race -count=1 -p 2 ./cmd/warden/`
- [x] **Step 98** [W] ~6h: `cmd/warden/run.go` and one file per evaluator. Settings, each a flag with an environment twin and a default: `--registry` (`/etc/unheaded/expectations.yaml`), `--host`, `--interval` (1m), `--textfile-dir`, `--state-dir`, `--listen` (`127.0.0.1:19132`), `WARDEN_FILE_ROOTS`, `WARDEN_LOCAL_ADDRS`, the timeouts. `run --once` does one cycle and exits; `--dry-run` prints what it found and writes nothing: Phase 10's trial runs both. The beat's sender is an interface with nothing behind it until Phase 6.
- [x] **Step 99** [B][V] ~3m: green.
- [x] **Step 100** [TEST][W] ~40m: `provoke_test.go`: one `TestProvoke_<Kind>` for each kind the warden evaluates: the kind's own failure, planted, is reported. Phase 2's gate reads these names.
- [x] **Step 101** [B][V] ~40m: mutants, at least twelve, to `$S/warden-mutants.txt`: `active` compared wrongly; the enabled check dropped; manual treated as missing; unknown never turning into missing; the three-in-a-row rule at one; redirects followed; the address guard dropped; the root guard dropped; a read cap removed; first-seen reset each cycle; the interval check dropped; `/ready` true before a cycle.
- [x] **Step 102** [C]: commit.
- [x] **Step 103** [W] ~60m: what a new binary owes the tree: `deploy/systemd/unheaded-warden.service` (the shared sandbox block; `User=unheaded-warden`; no capability; `IPAddressDeny=any` with loopback allowed, the host's own and the peer's addresses in a per-host drop-in; `StateDirectory=`; `MemoryMax=` and `GOMEMLIMIT`; a start limit that can trip; enabled at boot); the account in `pkg/uids` and `deploy/sysusers.d/unheaded.conf` (Step 8's number); the port in `pkg/ports` and `configs/port-registry.yaml`; the binary in `scripts/build-binaries.sh`'s map; `docs/LIVE-PATHS.md`; its rows in `config/logging/sources.yaml` (`retention: audit`: its lines are the record R9 asks for) and, in this lane's block, its own `unit` and `ready` rows in the registry.
- [x] **Step 104** [B][V] ~8m: `cd $WT/mm-warden && CGO_ENABLED=0 go build -trimpath -o $S/bin/warden ./cmd/warden && ! grep -qa '/lib64/ld-linux' $S/bin/warden && $S/bin/warden --version && scripts/gen-man.sh && scripts/check-version-flag.sh && scripts/build-binaries.sh --check-units && scripts/check-log-sources.sh && scripts/check-expectations.sh && scripts/check-spdx.sh && scripts/check-nosec-ratchet.sh`
  - [D] `gen-man` or the unit gates name the new binary → read the neighbour they name; a binary with a unit owes each of them one line.
- [x] **Step 105** [DOC-UPDATE] ~30m: `wiki/Service-Warden.md` (what it reads and may not; every setting with its default; what each state means), a row in `wiki/Systemd-Units.md`, the port in the port page.
- [x] **Step 106** [C]: commit.
- [x] **Step 107** [B] ~75m: one fresh reviewer, Appendix D, `feat/monitor-monitors...feat/mm-warden`, output `$S/review-warden.md`. Its own points: a registry row that makes the warden ask another host or read another file; an argument that reaches `systemctl` as an option; an unbounded read; a label that breaks the textfile; any input that makes it quiet instead of loud.
- [x] **Step 108** [D] ~90m: medium and higher fixed with tests; a second reviewer only if the first found a high.
- [x] **Step 109** [V]: **PHASE 4 EXIT GATE**: the last review `VERDICT: ready`; the static build runs; twelve or more mutants red; the gates of Step 104 green. *second review of 2026-12-28: ready; static build live on west; 258 mutants red.*

**Definition of done**: the warden holds no credential but its service key, opens no socket but loopback and its host's own listeners, and every refusal has a test.

## PHASE 5: THE MAILER OUTSIDE THE STACK (Steps 110-131) [P]

**Goal**: the mailer can run as a host unit on either host, cannot be hung by Wotan, takes a beat from a warden and judges a silent peer by itself, and as a standby never sends a second digest. **Prerequisite**: Phase 1 (the beat's type). **Time**: one to two nights. **Agent**: build agent E, lane `mailer`.

- [x] **Step 110** [B] ~1m: `cd $R && git worktree add -b feat/mm-mailer $WT/mm-mailer feat/monitor-monitors`
- [x] **Step 111** [R] ~40m: `cmd/alert-mailer` whole (`heartbeat.go` and its fuzz test, `pipelineCheck`, `Tick`, `boot.go`, the tests that pin the listeners as plain HTTP); the mailer's service in `monitoring/docker-compose.yml` with its mounts and `monitoring/alert-mailer/`; `wiki/Alerting.md` "Dead-man's switch" and "A boot of the host"; ADR-150 "What east must have and run", items 3 to 5; `pkg/auth`'s `NewServiceHandler`; how Tyrin, a host unit, is reached from the containers (`host.docker.internal`, `scripts/check-scrape-publish.sh`).
- [x] **Step 112** [TEST] ~40m: case (d). `cmd/alert-mailer/hang_test.go`: with `WOTAN_ADDR` at a listener that accepts and never answers, and again at one that refuses, `/metrics`, `/health`, `/ready` and the three webhooks each answer inside 2 s; the critical-alert publisher counts its errors and mail is unaffected. Red on today's tree (H3); if Step 6 found it fixed, the test is shown red on a mutant of the fix.
- [x] **Step 113** [W] ~90m: no handler waits on the Wotan client. If Step 6 put the cause in a shared package (`pkg/wotan-client`, `pkg/metrics`), the fix and a test go there, and that package's tests run too: every service that holds a client has the same defect.
- [x] **Step 114** [B][V] ~3m: `cd $WT/mm-mailer && $LIM go test -race -count=1 -p 2 ./cmd/alert-mailer/ <the shared package, if touched>`: green.
- [x] **Step 115** [C]: commit (`fix(alert-mailer): /metrics answers when Wotan does not`).
- [x] **Step 116** [TEST] ~60m: the host-unit shape, `hostunit_test.go` and the unit-file policy test the neighbours have:
  1. `--addr` may be given more than once; each is bound; an address that is not loopback or private is refused, and so is the unspecified address;
  2. `--check-config` loads the policy, the relay settings and every credential file, binds nothing, sends nothing, prints what it would run as without a secret, and exits 0 or 2;
  3. `/ready` is 503 until the first tick has saved its state, and 503 when the state directory is not writable;
  4. the boot record and the host-state file are read from host paths given by their existing variables;
  5. the unit file denies every bind but its two ports (`SocketBindDeny=any`, two `SocketBindAllow=`), has no capability, and names no port 25 or 587 listener: DP-710's "send-only, no listening relay", held by a test.
- [x] **Step 117** [W] ~2h: the flags; `deploy/systemd/unheaded-alert-mailer.service` (`User=unheaded-alert-mailer`, the account `pkg/uids` already holds; `StateDirectory=unheaded/alert-mailer`; `LoadCredential=` for the relay password, the heartbeat token, the webhook token and the two keys; `EnvironmentFile=/etc/unheaded/alert-mailer.env`; enabled at boot); `monitoring/compose.mailer-host.yml`, an overlay that switches the compose mailer off and makes the name `alert-mailer` resolve to the host for Prometheus and Alertmanager, so neither generated file changes and the merge moves nothing by itself; the unit's rows in `sources.yaml` and the registry; `scripts/build-binaries.sh`'s map.
- [x] **Step 118** [B][V] ~5m: green; `docker compose -f monitoring/docker-compose.yml -f monitoring/compose.mailer-host.yml config >/dev/null; echo rc=$?` (a render, nothing started); the compose gates that read `monitoring/docker-compose.yml` (`grep -ln 'monitoring/docker-compose' scripts/check-*.sh`), each run.
- [x] **Step 119** [C]: commit.
- [x] **Step 120** [TEST] ~90m: `beat_test.go`, with a clock the test owns:
  1. `POST /v1/beat/{host}` on a TLS listener (deployment CA, the strict profile) takes a beat only with a service token whose subject is `warden`, from a caller in `AUTH_ALLOW_CALLERS`, for a host in `BEAT_HOSTS`, whose body names the same host as the path; anything else is 401 or 403 and counted;
  2. the body is `expectations.Beat`, at most 16 KiB, strict fields; the pair of boot id and sequence must move forward (a replayed beat is refused); "last seen" is the mailer's own clock, never the sender's;
  3. the judgement is the mailer's (ADR-150 item 4): no beat from a host for `beat.silent_after` (default 10m) records "<host> silent since <time>" once, and "back" once;
  4. a beat whose `alert_path` says the sender's mailer has no pipeline receipt, or did not answer its warden, records "<host> up, alert path down";
  5. `unheaded_beat_last_seen_timestamp_seconds{host}` and `unheaded_beat_state{host,state}` are exported; the old `/heartbeat/{host}` route and its gauge behave as before;
  6. `FuzzBeat` beside the heartbeat's fuzz test: no input panics, none over the cap is read whole.
- [x] **Step 121** [TEST] ~60m: `standby_test.go` (D15): with `ALERT_MAILER_ROLE=standby` the mailer takes no webhook; it sends the digest at `digest_at` plus `mailer.standby_delay` (default 30m) only when the primary's last beat does not carry today's digest date or the primary is silent; on any other day it sends nothing; two mailers given the same day's inputs send one digest between them, in every order of arrival. With `beat.immediate: true` (off unless Q1 says yes) "alert path down" or "silent" is one mail at once per outage and per `immediate_key_window`, under the caps.
  - Amended 2026-12-25 (review of Phase 5). The standby holds on silence and never sends a digest it cannot know to be the only one; it says at once, with `beat.immediate`, that the primary's host is silent and that no digest comes from it. "ok" in a beat is about mail that was accepted (`alert_path: no-relay` when the relay refuses, with since when and how many mails that go at once wait), and the standby says at once that an intrusion page waits there. A mail at once that may not go yet (window, cap) waits and is not dropped. A shutdown in order is a goodbye (`Beat.leaving`) and no mail; `beat.planned_max` (24h) bounds it. Q1 holds for the mailer's own Alertmanager too.
  - Amended 2026-12-26 (second review). An intrusion's page stays owed when its alert ends and goes when it can; past the caps and `mailer.immediate_past_cap` one mail a window names every place touched. A relay that never answers is a broken relay (`relay-silent`): the standby says it at once and writes every second day's digest. The planned night excuses a stack nobody has started, not one that was started and is broken.
  - Amended 2026-12-26 (third review, and Stevie's answers). The digest goes at 12:00 Chicago and past a spent cap. An intrusion's end is a digest line and no mail. An alert is news by its own start, whether it is handed over as firing or only as ended.
- [x] **Step 122** [B][V] ~3m: red.
- [x] **Step 123** [W] ~5h: `cmd/alert-mailer/beat.go`, `standby.go`; the policy keys `beat.silent_after`, `beat.immediate`, `mailer.standby_delay`, read by the mailer alone like the `boot:` block; `cmd/alert-policy --check` knows them and refuses a zero window.
- [x] **Step 124** [B][V] ~5m: green: `$LIM go test -race -count=1 -p 2 ./cmd/alert-mailer/ ./cmd/alert-policy/ ./pkg/expectations/`; the fuzz target for 60 s: `$LIM go test ./cmd/alert-mailer/ -run '^$' -fuzz '^FuzzBeat$' -fuzztime 60s`
- [x] **Step 125** [B][V] ~40m: mutants, at least twelve, to `$S/mailer-mutants.txt`: the subject check dropped; the host-equals-path check dropped; the replay check dropped; the sender's clock trusted; the cap removed; silent never recorded; "back" recorded twice; the standby sending when the primary did; the standby's delay at zero; `beat.immediate` ignoring the window; the bind refusal dropped; `/ready` true before a tick.
- [x] **Step 126** [B][V] ~3m: `CGO_ENABLED=0 go build -trimpath -o $S/bin/alert-mailer ./cmd/alert-mailer && $S/bin/alert-mailer --version && scripts/gen-man.sh && scripts/check-version-flag.sh && scripts/check-nosec-ratchet.sh && scripts/check-spdx.sh && scripts/check-expectations.sh`
- [x] **Step 127** [DOC-UPDATE] ~30m: `wiki/Alerting.md`: "Where the mailer runs" (host unit; the overlay file; what moves and what does not), "Beats" (the route, the three states, the keys), "The standby"; every key with its default. `wiki/Systemd-Units.md`'s row.
- [x] **Step 128** [C]: commit.
- [x] **Step 129** [B] ~75m: one fresh reviewer, Appendix D, `feat/monitor-monitors...feat/mm-mailer`, output `$S/review-mailer.md`. Its own points: forge or replay a beat; make the standby send a second digest, or none on a day the primary is dead; reach a webhook through the beat's listener; a secret in a log line or in `--check-config`'s output; a bind wider than asked.
- [x] **Step 130** [D] ~90m: medium and higher fixed with tests; a second reviewer if the first found a high.
- [x] **Step 131** [V]: **PHASE 5 EXIT GATE**: the last review `VERDICT: ready`; the hang test green and red on its mutant; twelve or more mutants red; the overlay renders. *Third review, 2027-01-01: ready; no finding above low.*

**Definition of done**: one tree runs the mailer either way; nothing in it changes what west does until a host setting says so.

## PHASE 6: THE BEAT, THE DAILY LINE, THE CANARY (Steps 132-147)

**Goal**: the warden tells both mailers what it found; the digest carries one plain line about it; a canary travels the ticket route every day and its delivery leaves a receipt. **Prerequisite**: Phases 4 and 5 merged into the integration branch. **Time**: one night. **Agent**: build agent F, lane `beat`.

- [x] **Step 132** [B] ~10m: the coordinator makes sure every finished lane is in first: `cd $I && for b in feat/mm-series feat/mm-rules feat/mm-warden feat/mm-mailer; do git merge --no-ff --no-edit $b 2>/dev/null || git merge --no-ff --no-edit --no-gpg-sign $b; done; go build ./cmd/warden/ ./cmd/alert-mailer/ ./pkg/expectations/ && go vet ./cmd/warden/ ./cmd/alert-mailer/ ./pkg/expectations/ && $LIM go test -race -count=1 -p 2 ./cmd/warden/ ./cmd/alert-mailer/ ./pkg/expectations/`. Then `git worktree add -b feat/mm-beat $WT/mm-beat feat/monitor-monitors`.
  - [D] a conflict in `config/monitoring/expectations.yaml` → keep both lanes' blocks; then `go run ./cmd/warden rules` and `python3 scripts/gen-prom-keep-list.py`: a generated file is regenerated, never merged by hand.
  - [D] the build fails on a helper both lanes added → keep one, in `pkg/expectations`; rerun.
- [x] **Step 133** [TEST] ~50m: `cmd/warden/beat_test.go`: one beat per `--beat-interval` (default 2m) to each address in `--beat-to` (the host's own mailer and the peer's), TLS with the deployment CA, a token minted for that target; the body is inside its bounds whatever the findings are (51 findings send 50 and a count); a failed post to the own host's mailer becomes a finding carried to the peer ("mailer on <host> does not answer"); a failed post to the peer is noted locally and is not reported as the peer being dead; one try an interval, 5 s, no retry loop; the sequence number survives a restart.
  - Amended 2026-12-25 (review of Phase 5), the sender's half of what the mailer now holds: (1) the sequence starts from the Unix time and not from 1, so a warden that lost its file inside a boot is not refused 409 until the host reboots; (2) `no-answer` is said only when nothing answered (refused connection, no reply in time) and the ask was tried once more after 5 s; a refusal (401, 403, 409, 429) or a TLS failure is `unknown` with no role, on which the standby holds; the role and the digest day last heard are kept across a failed ask; (3) `alert_path` of the mailer's answer is carried as it is (`no-relay` and `relay-silent` with `since` and `owed`; `open`); (4) the goodbye: at a stop while `systemctl is-system-running` says `stopping`, ask the own mailer once more, then send one beat with `leaving: true` to the peer, out of turn, inside the unit's stop time; every beat sent while the system is stopping carries it; a stop or restart of the warden alone sends none, and a test named for it holds that (amended 2026-12-26). The unit is ordered after the network, and the mailer's, so that both are still there when it stops.
- [x] **Step 134** [W] ~2h: `cmd/warden/beat.go`.
- [x] **Step 135** [TEST] ~60m: `cmd/alert-mailer/line_test.go`, R8's line from the newest beats:
  1. nothing missing: `Checked 212 expected signals on west and 41 on east. All present.`;
  2. missing: `3 missing:` then one line each, signal, what its absence means (the row's own sentence, carried in the beat by id and looked up in the mailer's copy of the registry), since when; at most 20, then "and N more";
  3. `Waived 4, planned 9, 64 log sources known not to arrive.` when any is not zero, so a waiver and a gap stay in sight; a gap older than `gap_max_age` is named, with its age: case (h). Decided 2026-12-25: gaps of one cause share one sentence with their count (64 on that day, of several causes), so a cause is named every day and no list of 64 lines is;
  4. a host whose newest beat is older than three intervals: `west's warden has not reported since 08:12: nothing is known about west's signals`. The words "All present" never appear over stale data;
  5. `mailer.daily_line: when-open` (the default until Q2 is answered) adds the line only to a digest that goes anyway; `always` sends the digest every day; the subject gains `, all present` or `, 3 missing`;
  6. `GET /v1/line` (behind the webhook token) shows the line as it would be sent now.
- [x] **Step 136** [TEST] ~15m: within it, case (g): after a boot the line names what waits for a hand: `Waiting for a manual start since west booted Dec 23 13:59: unheaded-hop, unheaded-lab-netns@lab125`, once per boot, beside the boot's own line. Amended 2026-12-25 (second review of Phase 1): that is for units and containers. A page that waits for a hand start is named in the daily line every day it lasts, whatever the boot: a page nobody can open is not old news on the second day.
- [x] **Step 137** [TEST] ~60m: `canary_test.go` and `cmd/alert-policy`'s test: the policy block `canary: {alert: DeliveryCanary, window_utc: "16:00-17:00"}` (amended 2026-12-26: the digest is at 12:00 Chicago, 17:00Z in summer and 18:00Z in winter; it was 13:00-14:00 for a digest at 09:00) generates one rule that fires in that hour at urgency `ticket`; the mailer knows it by name, never lists it as an open ticket and never counts it in the subject; when a digest is accepted by the relay it appends one receipt (day, the canary's arrival time, the message id) to `receipts.jsonl` (the newest 90 kept, 0640) and moves `unheaded_alert_mailer_last_delivery_timestamp_seconds`; a refused or capped mail writes none; a digest due with no canary in 26 h says "Delivery canary not seen since <time>: the ticket route is broken" in its first lines.
- [x] **Step 138** [B][V] ~3m: red.
- [x] **Step 139** [W] ~4h: `line.go`, `canary.go`; the generator's canary rule and its promtool case; the `delivery` row in the registry reading the receipt's age (the warden's `file` kind) and the gauge (a rule).
- [x] **Step 140** [B][V] ~12m: green: `$LIM go test -race -count=1 -p 2 ./cmd/warden/ ./cmd/alert-mailer/ ./cmd/alert-policy/`; `go run ./cmd/alert-policy && go run ./cmd/alert-policy --check && $LIM scripts/check-prometheus-rules.sh 2>&1 | tail -5`
- [x] **Step 141** [W][B][V] ~40m: `scripts/monitoring/test-alert-path.sh` gains two promises on its throwaway containers: 8, the canary crosses the ticket route, is listed nowhere and leaves a receipt after the digest; 9, a beat with two missing signals puts the line in that digest. Read the script before running it (it starts only its own containers); then `$LIM scripts/monitoring/test-alert-path.sh 2>&1 | tail -20`. *Done 2027-01-01: the good run passes its ten checks, and each of seven planted breaks ends 1 on the promise it breaks.*
- [x] **Step 142** [B][V] ~30m: mutants, at least ten, to `$S/beat-mutants.txt`: "All present" over a stale beat; the canary listed as a ticket; a receipt written for a refused mail; the 20-line cut removed; the token minted for the wrong target; the own-mailer failure not carried; `when-open` sending on a quiet day; `always` not sending; a unit's manual line repeated every day; a waiting page named once per boot and not every day (amended 2026-12-25, with Step 136); the receipt file world-readable.
- [x] **Step 143** [DOC-UPDATE] ~25m: `wiki/Alerting.md`: "The daily line", "The delivery canary and its receipt", the three kinds of proof in the words of "Proven delivery" above; `wiki/Service-Warden.md`: the beat.
- [x] **Step 144** [C]: commit.
- [x] **Step 145** [B] ~60m: one fresh reviewer, Appendix D, `feat/monitor-monitors...feat/mm-beat`, output `$S/review-beat.md`. Its own points: any input that makes the line say "All present" when it is not known; a signal id or sentence that injects text into the mail; a receipt that can be written without a mail.
- [x] **Step 146** [D] ~60m: medium and higher fixed with tests.
- [x] **Step 147** [V]: **PHASE 6 EXIT GATE**: `VERDICT: ready`; the alert-path test passes its nine promises; ten or more mutants red. *second review of 2026-12-28: ready; Step 141 caught its seven breaks on 2027-01-01.*

**Definition of done**: no data is never "All present"; a quiet day changes nothing until Q2 is answered.

## PHASE 7: THE RECORD: EVIDENCE AND ARTIFACT FRESHNESS (Steps 148-162) [P]

**Goal**: a finding that lasts leaves a record under the audit class and can become a register finding by the road that exists; generated documents have a freshness gate, not one file's. **Prerequisite**: Phase 4 merged. **Time**: one night. **Agent**: build agent G, lane `record`.

- [x] **Step 148** [B] ~1m: `cd $R && git worktree add -b feat/mm-record $WT/mm-record feat/monitor-monitors`
- [x] **Step 149** [R] ~30m: how a host probe becomes evidence and a finding: the three controls of S-CNSA-NOW Step 154 (`grep -n 'UH-PKI-01' -B2 -A30 compliance/catalog/controls.yaml`), the probe code they read (`grep -rn 'host-probe' pkg/compliance cmd/unheaded-baseline | head -20`), `wiki/Security.md` on `well sync` and `well findings`; `scripts/check-timeline-freshness.sh` whole, and its line in the meta-gate.
- [x] **Step 150** [TEST] ~45m: the probe `expectations-present`, beside its neighbours: it reads the warden's `status.json`; PASS when the file is under three intervals old and no finding has outlived its row's window; FAIL with the signal ids when one has; no record at all (not a pass) when the file is missing or stale.
- [ ] **Step 151** [W] ~90m: the probe. The control `UH-MON-01` ("every expected signal is present, or its absence is on record"), one source a host, is written on this branch in its own commit: it enters the catalog only with Q14's yes, because it opens a finding the first day a signal stays missing.
- [x] **Step 152** [B][V] ~5m: `cd $WT/mm-record && $LIM go test -race -count=1 -p 2 $(go list ./... | grep -i -E 'complian|baseline' | tr '\n' ' ')`: green; the catalog's own gates (`grep -ln 'controls.yaml' scripts/*.sh scripts/compliance/*.sh`), each run.
- [ ] **Step 153** [C]: commit (two commits: the probe; the control).
- [x] **Step 154** [TEST] ~50m: `scripts/test-check-artifact-freshness.sh`, on a throwaway git repository under `$S/tmp` (`/tmp` is a small tmpfs): an `artifact` row whose `inputs:` have a commit newer than the artifact's own last commit by more than its window fails and names both; a fresh one passes; an artifact that is missing fails; a mirror pair (`wiki/ADR-Index.md` and `docs/adr/ADR-INDEX.md`) fails when a number is in one and not the other; a bare run with no mode checks (the lesson in `check-timeline-freshness.sh`'s header); `ARTIFACT_MAX_AGE_DAYS=-1` fails everything, for the meta-gate.
- [x] **Step 155** [W] ~2h: `scripts/check-artifact-freshness.sh`, reading the registry's `artifact` rows through `go run ./cmd/warden check --artifacts` (one parser, not a second in shell); its line and provocation in the meta-gate; its step beside `check-timeline-freshness` in the workflow. `check-timeline-freshness.sh` stays as it is: ADR-052's own gate, and its row says so.
- [x] **Step 156** [B][V] ~5m: the test script green; `scripts/check-artifact-freshness.sh | tee $S/artifacts-day-one.txt; echo rc=$?`; `shellcheck`; `scripts/check-spdx.sh`.
- [x] **Step 157** [W][V] ~40m: each artifact `$S/artifacts-day-one.txt` names as stale gets one end: regenerated by its own script, when that script needs no network and no root; or its row `waived: <reason>, until <date>`, listed for Stevie. None is ended by a longer default.
- [x] **Step 158** [DOC-UPDATE] ~15m: `wiki/Expectations.md`'s `artifact` section; `wiki/Log-Aggregation.md`: the warden's and the mailer's lines are audit class.
- [x] **Step 159** [C]: commit.
- [x] **Step 160** [B] ~45m: one fresh reviewer, Appendix D, `feat/monitor-monitors...feat/mm-record`, output `$S/review-record.md`. Its own points: a probe that passes on a missing file; a gate mode that cannot fail.
- [x] **Step 161** [D] ~45m: medium and higher fixed with tests.
- [x] **Step 162** [V]: **PHASE 7 EXIT GATE**: `VERDICT: ready`; both gates fail on their provocation; every stale artifact has an end. *second review of 2026-12-28: ready; the review notes that the database half was read, not run.*

## PHASE 8: THE DAILY SIGNED REPORT (Steps 163-175) [P]

**Goal**: the second leg of answer 1, in code: west signs one small report a day and a scheduled job elsewhere fails when it is missing or wrong. Nothing leaves the house in this phase. **Prerequisite**: Phase 4 merged; Q4 answered or taken as (a). **Time**: one night. **Agent**: build agent H, lane `report`.

- [x] **Step 163** [B] ~1m: `cd $R && git worktree add -b feat/mm-report $WT/mm-report feat/monitor-monitors`
- [x] **Step 164** [R] ~20m: `pkg/crypto/mlsig` (sign, verify, the key file form) and one caller; `scripts/monitoring/platform-schedule.sh` (how a timer's run writes its last-success series); one existing workflow for how actions are pinned; `scripts/monitoring/ci-status-textfile.sh` (which repository it asks).
- [x] **Step 165** [TEST] ~60m: `cmd/warden/report_test.go`:
  1. `warden report --status F --key K --out O` writes `{v, day, checked, missing, hosts}` and a signature; `day` is a UTC date, `hosts` a number. A test fails if the report ever holds another string: no host name, signal or address (D12);
  2. `warden verify-report --pub P --max-age 26h FILE` exits 0 only for a true signature, a known version, a day no older than the limit and no more than a day ahead; 1 otherwise, saying which;
  3. an unsigned report, an extra field, a file over 4 KiB: refused;
  4. a stale `status.json` makes `report` write `hosts: 0` and exit 0: a report that says "nothing is known" still proves west is alive and reaching out;
  5. `FuzzVerifyReport`.
- [x] **Step 166** [W] ~2h: `cmd/warden/report.go`.
- [x] **Step 167** [TEST][W] ~90m: `scripts/monitoring/test-daily-report.sh` first, against a bare repository in `$S/tmp` and no network: `scripts/monitoring/daily-report.sh` makes the report, commits it as the only commit of branch `report` and pushes it to `DAILY_REPORT_REMOTE` with the key in its credential directory and a pinned `known_hosts`; unset, it says "not configured" and exits 0; a push that fails exits 1; the key never appears in argv, the environment or the log. Then `deploy/systemd/unheaded-daily-report.{service,timer}` (its own account; daily, with a zone written out, `Persistent=true`; run through `platform-schedule.sh`), the account, the unit's rows in `sources.yaml` and the registry (`planned` until Step 247).
- [x] **Step 168** [W] ~30m: `deploy/ci/daily-report/expect-report.yml`: a scheduled workflow for the report's repository (it is copied there by hand, Step 247): it builds `warden` from this repository at a pinned commit, runs `verify-report --max-age 26h`, and fails otherwise. Actions pinned as this repository pins them. `ci-status-textfile.sh` learns `CI_STATUS_EXTRA_REPOS`, so west also reads whether that job ran: each leg watches the other.
- [x] **Step 169** [B][V] ~8m: `cd $WT/mm-report && $LIM go test -race -count=1 -p 2 ./cmd/warden/ && scripts/monitoring/test-daily-report.sh && shellcheck scripts/monitoring/daily-report.sh && scripts/build-binaries.sh --check-units && scripts/check-log-sources.sh && scripts/check-expectations.sh && scripts/check-spdx.sh`; the fuzz target for 60 s.
- [x] **Step 170** [B][V] ~25m: mutants, at least eight, to `$S/report-mutants.txt`: the signature not checked; the age not checked; a future day accepted; an extra field accepted; a host name written into the report; the stale status reported as "all present"; the key passed in argv; the push's failure swallowed.
- [x] **Step 171** [DOC-UPDATE] ~20m: `wiki/Service-Warden.md` "The daily report"; `wiki/Expectations.md` "When both hosts are dark": the three legs of answer 1, which exist, and what each can and cannot say.
- [x] **Step 172** [C]: commit.
- [x] **Step 173** [B] ~45m: one fresh reviewer, Appendix D, `feat/monitor-monitors...feat/mm-report`, output `$S/review-report.md`. Its own points: what the public file gives away; a report replayed under a new date; the verifier passing with no key; where the push key could leak.
- [x] **Step 174** [D] ~45m: medium and higher fixed with tests.
- [x] **Step 175** [V]: **PHASE 8 EXIT GATE**: `VERDICT: ready`; the test script green with no network; eight or more mutants red; the unit is installed nowhere. *second review of 2026-12-28: ready; its test passes offline; 119 mutants red; no such unit on west.*

## PHASE 9: ONE BRANCH, ONE WHOLE RUN, ONE REVIEW, ONE MERGE (Steps 176-186)

**Goal**: the eight lanes are one branch, verified once as a whole, read once as a whole, and merged. [DECIDE] D11. **Prerequisite**: the exit gates of Phases 1 to 8. **Time**: one night. **Agent**: coordinator.

- [x] **Step 176** [B] ~20m: any lane not yet in, one at a time: `git branch --no-merged feat/monitor-monitors --list 'feat/mm-*'` (expect `feat/mm-record`, `feat/mm-report`, `feat/mm-beat` at most). After each: `go build` and `go vet` of the packages it touched, their tests under `$LIM`, then `go run ./cmd/warden rules && python3 scripts/gen-prom-keep-list.py && git status --short` (a generated file that changed is committed with the merge, never edited).
- [x] **Step 177** [B] ~2m: `cd $I && git merge --no-edit develop 2>&1 | tail -1 && git diff --stat develop...feat/monitor-monitors -- go.mod go.sum | wc -l` (0: no new module) `&& git diff --stat develop...feat/monitor-monitors -- monitoring/ | tail -3`
- [x] **Step 178** [B][V] ~15m: what the whole run does not run, first: `cd $I && scripts/check-nosec-ratchet.sh && scripts/gen-man.sh && go run ./cmd/alert-policy --check && go run ./cmd/warden rules --check && scripts/check-expectations.sh && scripts/check-monitors-can-fail.sh && scripts/check-artifact-freshness.sh && scripts/runbook-manifest.sh --check`. The last must be unchanged: no file under `runbooks/` is touched by this branch (D7).
- [x] **Step 179** [R][V] ~10m: what goes live on west by the merge itself: the generated in-stack rules, all `urgency: none`, and nothing that reads the warden (D9). `grep -c 'urgency: none' monitoring/prometheus/rules/expectations.yml; grep -c 'urgency: ' monitoring/prometheus/rules/expectations.yml` (equal); `git diff develop -- observability/alerting/policy.yaml | grep -c '^+.*urgency: \(ticket\|page\)'` (0).
- [x] **Step 180** [B] ~45m: `git -C $C checkout -q --detach feat/monitor-monitors && $HEAVY env V_DIR=$S $V $C mm-final; tail -30 $S/mm-final.out`. One heavy run at a time; no reviewer beside it.
- [x] **Step 181** [V]: suite 0 FAIL; only the baseline's reds; the meta-gate names only `check-sbom-trend`, and says each new gate bit.
  - [D] a new red → a test and a fix on the branch, the run again. Twice red on the same thing → `[STUCK]`, nothing merges.
  - [D] a `FAIL` that passes alone three times → a flake: named in the hand-off.
- [x] **Step 182** [B] ~90m: one fresh reviewer over the whole diff, Appendix D, `develop...feat/monitor-monitors`, a 90-minute box, its file `$S/review-whole.md` created first. Its own points: what a lane's review could not see: two lanes disagreeing about a bound; a row one lane added that another's evaluator cannot read; anything that mails.
- [x] **Step 183** [D] ~2h: medium and higher fixed with tests; if code changed, Step 180 again (`mm-final2`).
- [x] **Step 184** [C] ~1m: **MERGE**, alone in its command: `cd $R && test -z "$(git status --short --untracked-files=no)" && { git merge --no-ff -S -q feat/monitor-monitors -m 'Merge feat/monitor-monitors: expectations registry, warden, the mailer as a host unit (ADR-116)' 2>/dev/null || git merge --no-ff --no-gpg-sign -q feat/monitor-monitors -m 'Merge feat/monitor-monitors: expectations registry, warden, the mailer as a host unit (ADR-116)'; }`
- [x] **Step 185** [B][V] ~1m: `cd $R && test "$(git rev-parse 'develop^{tree}')" = "$(git rev-parse 'feat/monitor-monitors^{tree}')" && echo SAME_TREE`. The same tree: the run of Step 180 stands for the merge. Not the same → the whole run again on develop (`mm-merged`).
- [x] **Step 186** [V]: **PHASE 9 EXIT GATE**: develop holds the merge; its tree is a verified one; `git status --short` shows only `?? demos/doom/`; nothing pushed.
  - If the merge must come back out → `git revert -m 1 <merge>`, alone in its command (Appendix A1).

**Definition of done**: no new red, no new module, no file under `runbooks/` changed, no alert above `none` but the canary, every review file ending `VERDICT: ready`.

---

# LANE W: west, root steps, the coordinator only

No build agent and no reviewer runs a step of this lane. Every `[LIVE]` step names its undo. No step restarts Vector, ClickHouse or Postgres, and none stops the stack.

## PHASE 10: WEST (Steps 187-215)

**Goal**: on west the new rules are loaded, the warden runs under its own account, the mailer runs as a host unit that outlives the stack, the two dashboards report their readiness, and three drills have times. **Prerequisite**: Phase 9; west's hold on; not inside S-LOG-WEEK-2's nine days. **Time**: one night, about 3 hours of steps. **Agent**: coordinator, sudo.

### Before

- [x] **Step 187** [B][LIVE] ~1m: `cd $R && scripts/monitoring/maintenance.sh 3h "S-MONITOR-MONITORS on west" && ~/tmp/west-hold/west-hold --status`. Undo: the silence ends by itself.
- [x] **Step 188** [S][B] ~3m: the befores, to `$S/west-before.txt`: `sudo install -d -m 0700 $BK; docker ps --format '{{.Names}} {{.Status}}' | sort; systemctl --failed --no-legend; curl -s http://127.0.0.1:9090/api/v1/targets | jq -r '.data.activeTargets | "\(map(select(.health=="up"))|length)/\(length)"'; curl -s http://127.0.0.1:9093/api/v2/alerts | jq -r '.[].labels.alertname' | sort | uniq -c`; the mailer's open tickets and outbox length, read from its `/v1/status` with Alertmanager's token passed on stdin and never printed.
- [x] **Step 189** [B] ~5m: the binaries, static, from develop: `cd $R && for b in warden alert-mailer; do CGO_ENABLED=0 go build -trimpath -ldflags "-X unheaded/pkg/cmdline.Version=$(git describe --always)" -o $S/bin/$b ./cmd/$b && ! grep -qa '/lib64/ld-linux' $S/bin/$b && $S/bin/$b --version; done`

### The rules

- [x] **Step 190** [S][B][LIVE] ~2m: Prometheus reads the merged rules: `sudo docker kill -s HUP unheaded-prometheus; sleep 40; curl -s http://127.0.0.1:9090/api/v1/rules | jq -r '[.data.groups[] | select(.file | test("expectations"))] | "\(length) groups, \([.[].rules[]] | length) rules, \([.[].rules[] | select(.health != "ok")] | length) not ok"'`. Undo: `git revert -m 1 <merge>` alone in its command, then the same HUP.
- [x] **Step 191** [V] ~3m: 0 not ok; what fires from the new file is the kept list of `$S/day-one.txt` and nothing else: `curl -s http://127.0.0.1:9093/api/v2/alerts | jq -r '.[] | select(.labels.signal) | "\(.labels.alertname) \(.labels.signal)"' | sort`. None reaches a receiver (`urgency: none`). *Read 2027-01-01: 0 not ok. One fires that the list does not hold, `ExpectedSeriesStale` for the board; it is true, and reaches no receiver.*
  - [D] a rule not ok → its error text is in the same API answer; a series the keep list lacks reads as absent: `python3 scripts/gen-prom-keep-list.py --check`.
  - [D] something fires that the list does not hold → read whether it is true. True: it is a find, written down. False: the row is wrong; it goes on the tuning list of Step 197; at `none` it costs nothing meanwhile.

### The warden

- [x] **Step 192** [S][B][LIVE] ~2m: the account, by itself (west's copy of the sysusers file is behind; the whole file is not applied here): the `unheaded-warden` line of `deploy/sysusers.d/unheaded.conf`, through `sudo systemd-sysusers --inline '<that line>'`; `getent passwd unheaded-warden`. Undo: `sudo userdel unheaded-warden`.
- [x] **Step 193** [S][B][LIVE] ~3m: its service key, made on the host and never shown: the command `wiki/Service-Auth.md` gives for a new identity (`unheaded-keygen`, identity `warden-west`, amended 2026-12-26: one name a host, which the mailers bind to it), `/etc/unheaded/keys/warden-west.key` 0400 and owned by the account, its `.pub` into the mailer's trust directory. Undo: remove both files.
- [x] **Step 194** [S][B][LIVE] ~2m: `sudo install -m 0644 $R/config/monitoring/expectations.yaml /etc/unheaded/expectations.yaml; sudo install -D -m 0644 $R/config/logging/sources.yaml /etc/unheaded/logging/sources.yaml; sudo setfacl -m u:unheaded-warden:rwx /var/lib/unheaded/textfile`, and by Step 12's reading an ACL to read each backup's `LATEST`. Undo: remove the two files, `setfacl -x u:unheaded-warden`.
- [x] **Step 195** [S][B] ~5m: H10. One cycle under the unit's own restrictions, writing nothing, before the unit exists: `sudo systemd-run --wait --collect --pipe -p User=unheaded-warden -p NoNewPrivileges=yes -p ProtectSystem=strict -p ProtectHome=yes -p PrivateTmp=yes -p ProtectProc=invisible -p RestrictAddressFamilies='AF_UNIX AF_INET AF_INET6' -p CapabilityBoundingSet= -p IPAddressDeny=any -p IPAddressAllow=localhost -p IPAddressAllow=<west's own addresses, from the drop-in> $S/bin/warden run --once --dry-run --host west --registry /etc/unheaded/expectations.yaml | tee $S/west-dry-run.txt | tail -40`
- [x] **Step 196** [V] ~15m: the dry run names every row of west as present, missing, manual, planned, waived or unknown, and none as "cannot be evaluated". Each `missing` and each `unknown` is checked by hand against the host and written beside it: true, or the row is wrong.
  - [D] `systemctl show` is refused → which restriction: drop them one at a time in the same command. The one that blocks is loosened in the unit by a reviewed commit, with the reason; never the sandbox as a whole.
  - [D] a file row is `unknown` → the ACL of the step before; a path the account cannot traverse.
  - [D] every `ready` row fails → the CA path in the drop-in, or the host's own address is not in `IPAddressAllow`.
- [ ] **Step 197** [W] ~10m: `$S/tune.md`: each wrong row with what it should say and the evidence. Nothing is tuned on the host; the host's copy stays the repository's.
- [x] **Step 198** [S][B][LIVE] ~3m: `sudo install -m 0755 $S/bin/warden /usr/local/bin/warden; sudo install -m 0644 $R/deploy/systemd/unheaded-warden.service /etc/systemd/system/; sudo install -D -m 0644 <the west drop-in: addresses, beat targets> /etc/systemd/system/unheaded-warden.service.d/west.conf; sudo systemctl daemon-reload; sudo systemctl enable --now unheaded-warden`. Undo: `sudo systemctl disable --now unheaded-warden`, remove the three files, `daemon-reload`.
- [x] **Step 199** [V] ~4m: after two minutes: `systemctl show unheaded-warden -p ActiveState -p NRestarts -p MemoryCurrent; curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:19132/ready; ls -l /var/lib/unheaded/textfile/warden.prom; . $T/q.sh; q 'unheaded_warden_signals'; q 'huginn_textfile_rejected_lines'; journalctl -u unheaded-warden -b --no-pager | tail -15`. Active, 0 restarts, 200, the series there, 0 rejected lines, one journal line per open finding and no more.
  - [D] huginn rejects lines → `journalctl -u huginn | tail`; a label the textfile check refuses is a defect: stop the unit, a test and a fix on a branch.
  - [D] it restarts → Appendix A4.

### The mailer becomes a host unit

- [ ] **Step 200** [R] ~5m: what will change, read before it does: `cd $R/monitoring && docker compose -f docker-compose.yml -f compose.mailer-host.yml config | grep -n -A3 'extra_hosts\|alert-mailer' | head -40`; Step 13's reading: with an input filter live, the mailer's listener on the containers' gateway address needs its line in `deploy/nftables/west.nft` first (a reviewed commit), or Alertmanager cannot reach it.
- [x] **Step 201** [S][B][LIVE] ~6m: what the unit needs, copied unseen: `sudo install -d -m 0700 -o unheaded-alert-mailer -g unheaded-alert-mailer /etc/unheaded/alert-mailer`; into it, each 0400 and owned by the account, the relay password, the heartbeat token, the two keys (from the directory `ALERT_MAILER_SECRETS_DIR` names) and the mailer's copy of the webhook token (from the `alert_webhook` volume); `/etc/unheaded/alert-mailer.env` with the mailer's keys of `monitoring/.env` (relay host, user, from, to, the Wotan address, `HEARTBEAT_HOSTS`) and the listen addresses; `/etc/unheaded/alerting/policy.yaml` from develop. No value is printed: only `ls -l` and `grep -c`. Undo: remove the directory and the two files.
- [x] **Step 202** [S][B] ~3m: the same trial as the warden's: `sudo systemd-run --wait --collect --pipe -p User=unheaded-alert-mailer -p EnvironmentFile=/etc/unheaded/alert-mailer.env <the unit's restrictions and credentials> $S/bin/alert-mailer --check-config`. Expect exit 0 and "mode send, relay configured, 3 listeners" (amended 2026-12-25: the webhooks on two addresses and the old heartbeat), with no secret in the output. Exit 2 also names a policy key the mailer does not read.
- [x] **Step 203** [S][B][LIVE] ~8m: the move, in this order, each line seen to succeed before the next:
  1. `cd $R && scripts/monitoring/planned-stop.sh unheaded-alert-mailer 20m`;
  2. `sudo docker stop -t 30 unheaded-alert-mailer`;
  3. the state: `sudo install -d -m 0750 -o unheaded-alert-mailer -g unheaded-alert-mailer /var/lib/unheaded/alert-mailer && sudo cp -a "$(sudo docker volume inspect -f '{{.Mountpoint}}' monitoring_alert_mailer_data)/." /var/lib/unheaded/alert-mailer/ && sudo cp -a /var/lib/unheaded/alert-mailer $BK/alert-mailer-state.$(date -u +%Y%m%dT%H%M%SZ)` (caps, open tickets, outbox, the boots already reported, the pipeline's last receipt);
  4. `sudo install -m 0755 $S/bin/alert-mailer /usr/local/bin/alert-mailer; sudo install -m 0644 $R/deploy/systemd/unheaded-alert-mailer.service /etc/systemd/system/; sudo systemctl daemon-reload; sudo systemctl enable --now unheaded-alert-mailer`;
  5. `COMPOSE_FILE=docker-compose.yml:compose.mailer-host.yml` appended to `monitoring/.env`, then `cd $R/monitoring && sudo docker compose up -d --no-build 2>&1 | tail -4` (Prometheus and Alertmanager are recreated to learn the name's new address; Prometheus exits 137 on a stop and replays its log: slow, not broken).
  Undo: remove that line from `monitoring/.env`; `sudo systemctl disable --now unheaded-alert-mailer`; `cd $R/monitoring && sudo docker compose up -d --no-build`. Before that start the state goes back (amended 2026-12-26: without it the compose mailer comes back with the state of line 2, sends a digest the unit has already sent and counts the day from there): `sudo cp -a /var/lib/unheaded/alert-mailer/state.json "$(sudo docker volume inspect -f '{{.Mountpoint}}' monitoring_alert_mailer_data)/"`. The older version reads the newer file; it drops what is owed, so an owed page is read from `/v1/status` before the stop.
- [x] **Step 204** [V] ~10m: `systemctl show unheaded-alert-mailer -p ActiveState -p NRestarts`; `sudo ss -ltnp | grep -E ':1913[01]\b'` (the two ports, on the addresses asked and no other); the target is up (`. $T/q.sh; q 'up{job="alert-mailer"}'`); a pipeline receipt arrives inside 6 minutes (`q 'time() - unheaded_alert_mailer_pipeline_last_seen_timestamp_seconds'` falls under 360); Alertmanager is not failing to notify (`curl -s http://127.0.0.1:9093/metrics | grep '^alertmanager_notifications_failed_total' | head -3`, flat across two readings); open tickets and outbox length equal Step 188's; `curl -s -m 5 -o /dev/null -w '%{http_code}\n' http://127.0.0.1:19130/metrics` is 200.
  - [D] no receipt, and Alertmanager logs "connection refused" or a timeout → the name's address inside the container (`sudo docker exec unheaded-alertmanager getent hosts alert-mailer` is a read) against the unit's listen address; an input filter (Step 13).
  - [D] 401 in the mailer's log → the webhook token copy differs from Alertmanager's: copy it again from the volume, restart the unit.
  - [D] two failed attempts → the Undo above, `[STUCK]`, Appendix A2. Mail must not stay broken overnight.
- [x] **Step 205** [V] ~2m: DP-710 on the host: `systemctl show unheaded-alert-mailer -p SocketBindDeny -p SocketBindAllow -p CapabilityBoundingSet; sudo ss -ltnp | grep -c -E ':(25|465|587)\b'` (deny any, two allows, no capability, 0). *Done 2027-01-01: deny any, no capability, 0; three allows, the third is the beat port.*
- [x] **Step 206** [S][B][LIVE] ~2m: the warden learns its own mailer: `deploy/systemd/unheaded-warden.service.d/west-beats.conf` installed beside `west.conf` (amended 2026-12-26: a drop-in of its own), after the mailer's `west-beats.conf`; `sudo systemctl restart unheaded-warden`; then `. $T/q.sh; q 'time() - unheaded_beat_last_seen_timestamp_seconds{host="west"}'` under 240 and `curl -s <with the token> http://127.0.0.1:19130/v1/line`. Undo: the drop-in away, `daemon-reload`, restart.
- [x] **Step 207** [V] ~1m: what a boot will bring: `systemctl is-enabled unheaded-warden unheaded-alert-mailer` (enabled, enabled); the stack stays as answer 15 leaves it. The proof by a real boot is the next planned one (S-WEST-GROUND's reboot proof): after it, `curl -s -m 5 http://127.0.0.1:19130/metrics | head -1` before Wotan is up is case (d) live. *Read 2027-01-01: enabled, enabled. Case (d) still waits for a boot.*

### Readiness, and the record

- [x] **Step 208** [S][B][LIVE] ~15m: the dashboard's and the board's images from develop, one at a time, each with a rollback tag (`:pre-monitor-monitors`), by the script the last rollouts used (`$ST/cnsa-now/live/roll.sh`; read it first). [DECIDE]: the other services get the gauge with their next ordinary image; until then the warden's own sweep reads their `/ready` and their rows' rule half is `planned`. Override only if he wants every service restarted once for it. Undo: the rollback tag, recreate.
- [x] **Step 209** [V] ~3m: `. $T/q.sh; q 'unheaded_service_ready'` (1 for both, west; east's dashboard has none until its own binary is rolled in Phase 12); `ServiceNotReady` loaded and quiet; Appendix C's `/ready` sweep.
- [ ] **Step 210** [S][B][LIVE] ~5m: only with Q14's yes, and only if the control's commit was merged: `compliance-evidence well sync -dry-run` read first, then without the flag (a write to the Well; `wiki/Security.md`). Undo: the catalog commit reverted and the sync again.

### Three drills, inside the silence

- [x] **Step 211** [S][B][LIVE] ~15m: **a unit.** `cd $R && scripts/monitoring/planned-stop.sh unheaded-kev-poller 15m; date -u +%T; sudo systemctl stop unheaded-kev-poller`. Read, with times: the warden's journal line (within one interval), `unheaded_expectation_missing{signal="west/unit/unheaded-kev-poller"}`, the beat at the mailer (`/v1/line` names it with its sentence). `sudo systemctl start unheaded-kev-poller`; the cleared line after two cycles. Undo: the start.
- [ ] **Step 212** [S][B][LIVE] ~30m: **the alert path** (Drill 4 of 2026-11-22 again, now with the mailer outside): mark `unheaded-alertmanager` 45m, `sudo docker stop unheaded-alertmanager`; read when the host-unit mailer records "alert pipeline silent" (bar: 20 to 23 minutes) and that the warden names the container within a minute; start it; "back" within 2 minutes. Undo: the start.
- [x] **Step 213** [S][B][LIVE] ~15m: **the mailer.** `sudo systemctl stop unheaded-alert-mailer` for 6 minutes: the warden's next beat fails locally and its journal says "mailer on west does not answer"; `AlertMailerDown` fires at `none`. Start it; the pipeline receipt returns; nothing was mailed twice (`/v1/outbox`). Until east runs its half, nobody else hears this: the gap Phase 12 closes. Undo: the start.
- [x] **Step 214** [W] ~15m: `$S/west-rollout.md`: every step with its time (`date -u`, read, not remembered), each undo taken or not, the three drills' times, the tuning list.
- [ ] **Step 215** [V]: **PHASE 10 EXIT GATE**: both units active with 0 restarts for an hour; 19 of 19 targets (20 with Alertmanager's job); a receipt every 5 minutes; the alert set is Step 188's plus the kept list; no failed unit; the silence ended or lifted.
  - If fail → each `[LIVE]` step's undo in reverse order, down to the last one that verified; write where it stopped.

**Definition of done**: every live step has a time and a verification on file; the rollback copies are in `$BK`; mail was never broken for more than the move's minutes.

## PHASE 11: THE NINE CASES, THE SOAK, THE PROMOTION (Steps 216-231)

**Goal**: each of the nine cases of "What went unseen" is shown caught; a week shows what the new alerts would have mailed; then they join the digest and the daily line starts. **Prerequisite**: Phase 10. **Time**: 2 hours, 7 days of one reading a day, one night for the tuning merge. **Agent**: coordinator.

- [x] **Step 216** [B] ~20m: cases (a), (b), (c) and (d) on a stand-in, so no real service is broken to prove a point: a scratch listener under `$S/drill/` (a few lines of Go, outside the repository, on a loopback port) that answers `/ready` 503 "wotan down", its page 502, and never answers `/metrics`; `$S/drill.yaml` with one `ready`, one `page` and one `scrape` row for it; `$S/bin/warden run --once --dry-run --host west --registry $S/drill.yaml`. *Done 2027-01-01.*
- [x] **Step 217** [V] ~2m: three findings, with reasons "wotan down", "the front answers and nothing is behind it", "no answer in 4 s". The rule half of (a) and (b) is Step 47's test; the live half is `unheaded_service_ready` reading 1 for both dashboards and a real boot. *Done 2027-01-01: the three findings; readiness opens on the third bad cycle in a row, as set.*
- [x] **Step 218** [B][V] ~3m: cases (e) and (h): `. $T/q.sh; q 'time() - syslog_relay_source_last_seen_timestamp_seconds'; curl -s http://127.0.0.1:9093/api/v2/alerts | jq -r '.[] | select(.labels.alertname=="ExpectedLogSourceSilent") | .labels.signal'`. The cause was mended on 2026-12-24, so the live reading should be the gauge's age for all four Pi-hole sources, each under its window, and `pihole/journal` set to `shipped` by D17; the proof that a source with zero lines is not quiet is Step 48's never-seen case and `/v1/line`'s count of gaps. *Done 2027-01-01: four ages, none past its window.*
- [x] **Step 219** [B][V] ~2m: case (i), live and true on the day this was written: `q 'time() - zhen_scheduler_job_last_success_timestamp_seconds'` and what `ExpectedJobLate` names. Two jobs last good on 2026-11-12 are firing unless someone has mended them; either way the reading is written down. *Read 2027-01-01: no series; the scheduler has no jobs since its two moved to the platform schedules.*
- [x] **Step 220** [B][V] ~2m: case (f): `q 'time() - kanban_board_last_change_timestamp_seconds'`: the board's age in seconds, a number where there was none. Case (g): `grep -E 'manual|not enabled' $S/west-dry-run.txt`: hop and the lab units are named, as waiting for a hand or as "will not come back after a boot", by what their rows say. *Read 2027-01-01; the gauge is `unheaded_kanban_board_last_change_timestamp_seconds`.*
- [ ] **Step 221** [W] ~10m: `$S/cases.md`: the nine, each with the output that shows it caught and the step it came from.
- [ ] **Step 222** [B] ~5m a day, 7 days: the soak's one reading, appended to `$S/soak.md` with `date -u`: `q 'count(unheaded_expectation_missing == 1)'` and the signals; what fires from the new rule file; `/v1/line`; the newest receipt's age; `systemctl show unheaded-warden unheaded-alert-mailer -p NRestarts -p MemoryCurrent`; the warden's journal lines of the day, counted. Nothing is changed during the week; a wrong row goes on `$S/tune.md`.
- [ ] **Step 223** [V] after 7 days: 7 receipts on days a digest went (or 7 of 7 with Q2's yes); no restart; the journal's lines a day are in the tens, not the thousands; every signal that was missing during the week has an end on `$S/tune.md`: true and mended, true and open, or a wrong row.
  - [D] the warden wrote thousands of lines → a finding that flaps: its row's window is too tight, or the two-good-cycles rule is not holding; a defect, with a test, before any promotion.
- [ ] **Step 224** [STEVIE]: his word that the digest of one named day reached his inbox, not his spam folder: the third proof of "Proven delivery".
- [ ] **Step 225** [W] ~2h: the tuning branch, `chore/mm-tune`, in its own worktree: the rows of `$S/tune.md`, each with its evidence in the commit message; `hosts.west.warden: live`; `go run ./cmd/warden rules && python3 scripts/gen-prom-keep-list.py`; a `promote:` entry at `ticket`, with a reason each, for the alert names of Appendix C (D8), never `page`; by his answers: `mailer.daily_line` (Q2), `beat.immediate` (Q1), readiness in the dashboard's and Wotan's `good:` (Q8), the control's commit (Q14); `go run ./cmd/alert-policy`. No answer: that key keeps its default.
- [ ] **Step 226** [B][V] ~10m: `go run ./cmd/alert-policy --check && go run ./cmd/warden rules --check && $LIM scripts/check-prometheus-rules.sh 2>&1 | tail -5 && scripts/check-expectations.sh && scripts/check-monitors-can-fail.sh`
- [ ] **Step 227** [B] ~45m: one fresh reviewer, Appendix D, `develop...chore/mm-tune`, output `$S/review-tune.md`. Its own point: does any row's tuning hide the thing the soak showed.
- [ ] **Step 228** [B][V] ~45m: the whole run on the branch (`mm-tune`), only the baseline's reds; then the merge, alone in its command, as Phase 9's.
- [ ] **Step 229** [S][B][LIVE] ~5m: `sudo install -m 0644 $R/config/monitoring/expectations.yaml /etc/unheaded/expectations.yaml; sudo install -m 0644 $R/observability/alerting/policy.yaml /etc/unheaded/alerting/policy.yaml; sudo systemctl restart unheaded-warden unheaded-alert-mailer; sudo docker kill -s HUP unheaded-prometheus; curl -s -X POST http://127.0.0.1:9093/-/reload`; with `WELL_DB` set, `go run ./cmd/alert-policy -sync-well` (a write to the Well: the SLO rows). Undo: `git revert -m 1 <merge>`, the same installs and reloads.
- [ ] **Step 230** [V] the next noon: the 12:00 digest carries the line (or, with `when-open` and nothing open, `/v1/line` shows it and no mail went); its receipt is written; `ExpectationsNotEvaluated` is loaded and quiet; the mailer's count for the day is 1.
  - [D] the digest is long → Appendix A7: a `snooze_until` on the entry that floods, with its reason; the promotion is not undone wholesale.
- [ ] **Step 231** [V]: **PHASE 11 EXIT GATE**: `$S/cases.md` has nine rows; the soak has seven readings; the tuning merge's tree is a verified one; one digest with the line and its receipt exists.

---

# LANE E: east, waiting for Stevie

Nothing in this lane runs without him in the chair. East is in alert mode: a new inbound port or a new account's outbound flow mails at once (`wiki/Tripwire.md`), so the watch learns each flow before the flow exists.

## PHASE 12: EAST (Steps 232-246)

**Goal**: east runs its own warden and a standby mailer; each host's silence is the other's to say. **Prerequisite**: Phase 11; his word; Q7 answered. **Time**: one sitting of 2 to 3 hours, then a week before the old sender is retired. **Agent**: coordinator, with Stevie.

- [ ] **Step 232** [STEVIE]: his yes for the sitting; `scripts/monitoring/maintenance.sh 3h "S-MONITOR-MONITORS on east"` on west.
- [ ] **Step 233** [B] ~5m: the befores, read only: the decoys' counters and east's journal for them, as S-ROLL-CALL Step 24 reads them; `ssh govan@east 'systemctl --failed --no-legend; sudo unheaded-watch status'` to `$S/east-before.txt`.
- [ ] **Step 234** [STEVIE][S][LIVE] ~15m: the watch first. In east's `/etc/unheaded/watch.yaml` (a copy to `$BK` on east before the edit): peer west's `in:` gains the mailer's beat port; one profile lets the account `unheaded-alert-mailer`, and no other, send to the relay's port; nothing is added for the warden (it asks only east's own listeners, and outbound to a peer is always fine). `sudo unheaded-watch check`, then the reload `wiki/Tripwire.md` gives, in its order. Undo: the copy back, the same reload.
- [ ] **Step 235** [V] ~3m: `sudo unheaded-watch status` shows the new entries; on west `. $T/q.sh; q 'unheaded_watch_table_present'` stayed 1 through the reload; no `EastTrafficUnexpected`, no `TrafficWatchBlind`.
  - [D] the table was absent for a scrape → a `TrafficWatchBlind` mail is true and his to read; go on only when the table is back and he says so.
- [ ] **Step 236** [S][B][LIVE] ~8m: the two accounts on east by `systemd-sysusers --inline`; the two static binaries copied from west and their `--version` read; the registry, the sources file and the policy installed as on west; the textfile ACL. Undo: remove them.
- [ ] **Step 237** [S][B][LIVE] ~5m: keys: east's `warden` service key made on east; its `.pub` to west's mailer's trust directory, and west's warden's `.pub` to east's; east's mailer listens for beats with the host's existing certificate from the deployment CA (`ls /etc/unheaded/tls/` on east, read first). [DECIDE]: no new certificate is issued here; a certificate of its own for the mailer comes with the certificate sitting (S-ROLL-CALL Phase 10). Override if that sitting has already run: then it has one. Undo: remove the key and the two `.pub` files.
- [ ] **Step 238** [STEVIE][S][LIVE] ~10m: ADR-150 answer 11, his hands: the second credential for the sender, into `/etc/unheaded/alert-mailer/` on east, 0400, owned by the account. It is typed by him, shown to nobody, written in no file of the repository and no log. Undo: he removes the file and revokes the credential at the sender.
- [ ] **Step 239** [S][B][LIVE] ~10m: the mailer on east: `/etc/unheaded/alert-mailer.env` with `ALERT_MAILER_ROLE=standby`, `ALERT_MAILER_PEER=west`, `BEAT_HOSTS=west,east`, `AUTH_ALLOW_CALLERS=warden-west,warden-east` (amended 2026-12-25: it was `BEAT_HOSTS=west`, with which east refuses its own warden; the mailer now refuses to start so), the beat listener on east's cable and overlay addresses; the `--check-config` trial under the unit's restrictions; then the unit, enabled. West's half (Step 242) follows in the same sitting and before the next noon: until west names its peer it sends a late digest all day, and east sends one too (west's digest says so). `mailer.digest_at` is an hour at which west is on: a west switched on after 12:15 leaves the day to east (amended 2026-12-25; the digest is at 12:00 by his word of 2026-12-26). Undo: `disable --now`, remove the files.
- [ ] **Step 240** [V] ~3m: on east: active, 0 restarts; `ss -ltnp` shows its two ports on the addresses asked; its status says standby, relay configured; it has sent nothing (outbox empty).
- [ ] **Step 241** [S][B][LIVE] ~10m: the warden on east: the dry run under its restrictions first (`--host east`), each `missing` read by hand; then the unit with `east.conf` (its own mailer and west's as beat targets), enabled. East's dashboard and board are rolled to develop by the script that rolled them on 2026-12-22, so east's readiness gauge exists. Undo: `disable --now`; the old binaries back (`$BK` on east).
- [ ] **Step 242** [S][B][LIVE] ~3m: west's half: `ALERT_MAILER_PEER=east`, `BEAT_HOSTS=west,east` and `AUTH_ALLOW_CALLERS=warden-west,warden-east` in west's mailer's env file (amended 2026-12-25: it was `BEAT_HOSTS=east`, with which west refuses its own warden and east sends a second digest every day; the mailer now refuses to start so), `--check-config` read before the restart, and east's mailer as the second beat target in `west.conf`; restart both units on west. Undo: the two lines out, restart.
- [ ] **Step 243** [V] ~5m: both directions: on west `q 'time() - unheaded_beat_last_seen_timestamp_seconds{host="east"}'` under 240; on east the mailer's status shows west's beat under 240 s old and west's digest date; `/v1/line` on west now counts east's signals; the decoys' counters are what Step 233 read; `unheaded_service_ready` exists for east's dashboard: case (b) has its series.
  - [D] a count on a decoy moved with no line in east's journal to explain it → STOP: a real page (Appendix A3).
- [ ] **Step 244** [STEVIE][S][LIVE] ~30m: two drills with him, inside the silence. (1) West's mailer stopped for 12 minutes: east's standby records "west up, alert path down"; with Q1's yes, one mail arrives at once and he says where it landed; with no, east's status shows the line it holds for 12:30. (2) West's warden stopped for 12 minutes: both mailers record west's warden silent; west's digest would say so. Each started again and "back" read. The standby's digest itself is not drilled live (it needs west's mailer dead across noon); its tests stand for it. Undo: start what was stopped.
- [ ] **Step 245** [B] a week later: the old sender is retired only now: a small branch that points `HeartbeatMissing` at the beat's gauge, with its test and its row, a review, the whole run, the merge; then on east `sudo systemctl disable --now unheaded-heartbeat.timer`, on west `HEARTBEAT_HOSTS` out of the env file. The same branch sets `hosts.east.warden: live` and regenerates the rules.
- [ ] **Step 246** [V]: **PHASE 12 EXIT GATE**: beats both ways for a week; one digest a day in that week, never two; east's decoys untouched; his word on the drill's mail if Q1 was yes.

**Definition of done**: every row of "Who sees what" is true as written, but "west, dead or off", which waits for east's uplink (ADR-150).

## PHASE 13: THE LEGS THAT WAIT FOR A SITTING (Steps 247-254)

**Goal**: what leaves the house, or needs his seal, is done with him or stays undone and said so. **Agent**: coordinator, with Stevie. None of these blocks the plan's exit.

- [ ] **Step 247** [STEVIE][S][LIVE] ~40m: answer 1's CI job, on Q4's answer (as (a)): he makes the repository and adds the workflow from `deploy/ci/daily-report/` and the report key's public half; on west the report key (`unheaded-keygen -algo mldsa87`, identity `daily-report`) and a deploy key that can write to that repository only, both made on the host, 0400, shown to nobody; the remote's host key pinned from the fingerprint GitHub publishes; `DAILY_REPORT_REMOTE` set; the account by `systemd-sysusers --inline`; the timer enabled; the unit's rows `expected`. Undo: the timer off, the deploy key removed at the repository.
- [ ] **Step 248** [V] ~10m: the first push by `sudo systemctl start unheaded-daily-report`; the workflow run by hand is green; the file holds a date, two counts, a number of hosts and a signature, and nothing else.
- [ ] **Step 249** [STEVIE][V] over two days: it can fail, and he hears: the timer off for 27 hours; the scheduled run goes red; GitHub's mail reaches him (H12); the timer on again; west's own CI status reading shows the red run and then the green one.
  - [D] no mail from GitHub → his notification setting for failed workflow runs; if it cannot be made to mail, this leg proves and tells nobody, and Q10's sitting moves up.
- [ ] **Step 250** [STEVIE]: answer 1's outside check-in service: the third-party sitting (Q10). Nothing is built before it. With his yes for a named service: one key (`CHECKIN_URL`, empty by default) in the report's unit, one GET after each good push, a verdict row in Tyrin and a line in `THIRD_PARTY.md`.
- [ ] **Step 251** [STEVIE]: answer 3's phone push, on Q5. With (a): nothing; the mail at once of Q1 is what reaches his phone. With (b) or (c): its own ADR first; it is a new surface, not a step.
- [ ] **Step 252** [STEVIE] ~1h: the first game day (R4, Q13), inside the chaos allowlist: Yaldabaoth stops the one unit the allowlist names on east; time to the warden's finding, to the beat, to the line; written as `docs/gamedays/<date>-monitor-monitors-1.md` from the template.
- [ ] **Step 253** [STEVIE] ~30m: D7's other half: a branch with one runbook a kind under `runbooks/observe/` (drafts, authored by Claude), `scripts/runbook-manifest.sh --write`, and the registry's `runbook:` fields moved to them. It merges only in a sitting where he reads and seals, so the seal is never left void overnight.
- [ ] **Step 254** [V]: **PHASE 13 EXIT GATE**: each of the five has his answer, a date, or "not done" with the reason, in `~/tmp/next.md`.

## PHASE 14: CLOSE (Steps 255-259)

**Goal**: the documents say what runs; nothing is left in a worktree. **Prerequisite**: Phase 11's exit gate; Phases 12 and 13 closed or handed over by name. **Time**: 90 minutes. **Agent**: coordinator.

- [ ] **Step 255** [DOC-UPDATE] ~60m: Appendix F's ripple, row by row, then `scripts/check-artifact-freshness.sh` and `scripts/check-spdx.sh`.
- [ ] **Step 256** [B] ~2m: `cd $R && for l in registry rules series warden mailer beat record report clean; do git worktree remove $WT/mm-$l 2>/dev/null; done; git worktree remove $I; git branch -d feat/monitor-monitors feat/mm-registry feat/mm-rules feat/mm-series feat/mm-warden feat/mm-mailer feat/mm-beat feat/mm-record feat/mm-report chore/mm-tune; git worktree list`
- [ ] **Step 257** [W] ~15m: for Stevie, in `~/tmp/next.md`: what is live on each host with its rollback copies; every commit that is unsigned; the true findings the first week showed; the limit that stays ("west dead" until east's uplink) as a proposed register finding, his to open; Phase 13's five.
- [ ] **Step 258** [C]: commit the documents.
- [ ] **Step 259** [V]: **PLAN EXIT**: every box ticked or `[STUCK]` with its reason; every Ask has an answer or "parked"; `git status --short` shows only `?? demos/doom/`; no failed unit on either host; one digest a day.

---

## Parked beside this plan

Listed so nobody takes this plan for more than it is. None is scope here.

- The log sink's own check (ADR-123: a hello line per service, a read-only ClickHouse user): after S-LOG-WEEK-2's verdict (Q11).
- A native evaluator for the PromQL rules, and Prometheus leaving (ADR-117): its own ADR (Q12).
- East's uplink, the second path, the Well's standby, promotion (ADR-150, S-EAST-PAIR): that plan inherits the mailer and the warden on east and adds east's local checks (ADR-150 item 6).
- DNS volume per client class (R5): with ADR-118 (D18).
- Sudden spikes as the mirror of volume drops (R5's last line): `LogSpam` and `OutboundVolumeDeviation` exist; a general "over" rule waits for a case.
- Heimdall's lost-event counters (R7): `planned` rows until a host runs Heimdall.
- Readiness in every SLO: Q8 answers two; the rest by the same edit when he wants them.

## APPENDIX A: EMERGENCY PROCEDURES

**A1. A merge turned a rule red on west, or something mails that should not.** `cd $R && git revert -m 1 <merge>`, alone in its command; `sudo docker kill -s HUP unheaded-prometheus`; `go run ./cmd/alert-policy --check`; `curl -s -X POST http://127.0.0.1:9093/-/reload`. Then read what it was.

**A2. The mailer does not come up as a host unit, or no receipt arrives.** Step 203's undo, whole: the line out of `monitoring/.env`, the unit disabled, `docker compose up -d --no-build`. Check a pipeline receipt inside 6 minutes. The host unit's state stays in `/var/lib/unheaded/alert-mailer` for the next try; the compose mailer's volume was never changed.

**A3. A page from east during Phase 12.** Compare the decoy's counter with east's journal before believing or dismissing it. A count with no journal line is real until shown otherwise: stop, tell him, touch nothing more on east.

**A4. The warden restarts, floods the journal, or huginn rejects its file.** `sudo systemctl disable --now unheaded-warden`; `sudo rm /var/lib/unheaded/textfile/warden.prom`. Nothing else depends on it while `hosts.<host>.warden` is `planned`; once it is `live`, `ExpectationsNotEvaluated` fires at ticket urgency, which is the truth. A test and a fix on a branch before it is enabled again.

**A5. West runs out of memory.** One heavy run at a time, always under `$HEAVY`; build agents under `$LIM`; never a whole run beside a reviewer. sshd has memory of its own.

**A6. gpg is locked.** `--no-gpg-sign`, the hashes listed in the hand-off, re-signed with `scripts/resign-unpushed.py . origin/develop --only-needed --merges` once he has cached the key, before the push. Records that quote a hash are corrected after.

**A7. The digest is flooded after the promotion.** `snooze_until` with a `snooze_reason` on the one `promote:` entry that floods (`wiki/Alerting.md`, "Planned work"), `go run ./cmd/alert-policy`, reload Alertmanager. Then the row or the rule is mended on a branch. The caps hold meanwhile: six mails a day at most.

**A8. Two digests in one day.** East's mailer to `ALERT_MAILER_ROLE=standby` checked first; then `sudo systemctl stop unheaded-alert-mailer` on east until the cause is read from both outboxes. One host's digest is enough for a day; west's is the one that stays.

**A9. A build agent's test reached something live.** Stop the agent. Read the Well's and ClickHouse's logs for its minutes, as on 2026-12-22. Write what was touched first in the hand-off. `docker` needs no sudo on west: a test that dials a port or runs `docker exec unheaded-*` reaches the real thing.

## APPENDIX B: THE BUILDER'S BRIEF

Given to each build agent with its phase's steps and Appendix C.

> You build one phase of S-MONITOR-MONITORS in the worktree named in your phase's first step, on its branch, and nowhere else. Read `CLAUDE.md` at its top first, then ADR-116 and "The design" in the plan.
> - No change to a live host: no `sudo`, no `ssh`, no write under `/etc`, `/usr`, `/srv`, `/var`; no `docker` start, stop, restart or `exec` on a running `unheaded-*` container. Read-only looks are fine. Read any script before you run it: only throwaway containers it starts itself. No test dials a database port.
> - No new module, package, image or tool. If the work seems to need one, stop that part and say so.
> - Tests first, seen red. Every behaviour has a mutant that turns its test red; count them. Run only your packages: `$LIM go test -race -count=1 -p 2 <packages>`; never `./...`, `scripts/ci-local.sh` or the meta-gate.
> - No value an adopter may want to change is a constant: a flag or variable with a default, and a line in the wiki page that owns the service. Say "VictoriaMetrics" by name. New files carry their neighbours' SPDX header. No file under `runbooks/` is touched, and no dated record.
> - Rows you add to `config/monitoring/expectations.yaml` go in your lane's own block. A generated file is regenerated, never edited.
> - No credential, token or MAC address in code, tests, fixtures or logs.
> - Commit on your branch, files by name, conventional subjects, signed or `--no-gpg-sign` (say which), with the two trailers your session's attribution reminder gives. Never push, merge or rebase.
> - Report to `$S/report-<lane>.md`: what is built, what is not and why, every file, the tests and the mutant count, the gates run with results, what needs Stevie, and what you found wrong outside your phase (listed, not fixed).

## APPENDIX C: QUICK REFERENCE

**Alert names** (each `urgency: none` until Phase 11's promotion to `ticket`; each with a firing and a quiet test):

| Alert | Speaks for |
|---|---|
| `ExpectedScrapeDown` | a scrape job down or gone |
| `ExpectedSeriesAbsent`, `ExpectedSeriesStale`, `ExpectedSeriesOver` | a `series` row by its form |
| `ServiceNotReady` | a `ready` row (the gauge) |
| `ExpectedLogSourceSilent` | a `shipped` log source past its own `max_silence` |
| `ExpectedVolumeDrop` | a `volume` row under its own baseline |
| `ExpectedJobLate` | a scheduler's job with no success inside twice its period, or none ever |
| `ExpectedRunMissing` | a scheduled workflow that did not run |
| `ExpectationMissing` | anything the warden found missing, by `signal` and `kind` |
| `ExpectationsNotEvaluated` | a live host's warden reporting fewer signals than the registry holds, or nothing |
| `DeliveryReceiptMissing` | no accepted mail's receipt for 26 h |
| `DeliveryCanary` | not an alert for a person: the canary itself, urgency `ticket` by design |

**Settings** (each with a flag or variable, a default, and a line in its wiki page):

| Key | Default | Where |
|---|---|---|
| `defaults:` in the registry | 10m, factor 2, 26h, 5m, a gap named after 30d, 90 % under a 7-day median with 4 days | `wiki/Expectations.md` |
| `WARDEN_INTERVAL`, `--beat-interval`, `boot_grace` | 1m, 2m, 30m | `wiki/Service-Warden.md` |
| `WARDEN_FILE_ROOTS`, `WARDEN_LOCAL_ADDRS`, `--beat-to` | none: set per host in the drop-in | `wiki/Service-Warden.md` |
| `READY_CHECK_INTERVAL` | 15s | developer guide |
| `KANBAN_FRESHNESS_INTERVAL` | 5m | the board's page |
| `beat.silent_after`, `beat.immediate` | 10m, false | `wiki/Alerting.md` |
| `mailer.daily_line`, `mailer.standby_delay`, `ALERT_MAILER_ROLE` | `when-open`, 30m, `primary` | `wiki/Alerting.md` |
| `canary.alert`, `canary.window_utc` | `DeliveryCanary`, one hour before `digest_at` | `wiki/Alerting.md` |
| `DAILY_REPORT_REMOTE`, `CHECKIN_URL` | empty: off | `wiki/Service-Warden.md` |

**The whole run** (about 45 minutes; one at a time; never beside a reviewer):
```bash
git -C $C checkout -q --detach <branch>; $HEAVY env V_DIR=$S $V $C <tag>; tail -30 $S/<tag>.out
```

**The `/ready` sweep of west, both scrape files** (read only):
```bash
cd $R && grep -h -A12 'job_name' monitoring/prometheus/prometheus.yml config/victoria/scrape.yml | grep -o "\[[0-9a-f:]*\]:[0-9]*\|host.docker.internal:[0-9]*" | sed 's/host.docker.internal/127.0.0.1/' | sort -u | while read -r a; do for s in https http; do c=$(curl -sk -m 4 -o /dev/null -w '%{http_code}' "$s://$a/ready"); [ "$c" != 000 ] && break; done; echo "$c $a"; done
```
200 is ready; 503 names its failed dependency in the body; 404 is an exporter with no `/ready`.

**Alert names with no test:**
```bash
cd $R && for a in $(grep -h 'alert:' monitoring/prometheus/rules/*.yml | awk '{print $3}' | sort -u); do grep -q "alertname: $a" monitoring/prometheus/rules/tests/*.yml || echo "$a"; done
```

**PromQL:** `. $T/q.sh; q '<query>'`. `check-prometheus-rules.sh` takes 8 minutes.

**Never:** push; change `~/tmp/west-hold.conf`; print a value from `/etc/unheaded`; `git add -A`; a credential or a MAC address in any file; a new outside module or tool without his yes; a probe from or to east that the watch does not already know; a write to east without him.

## APPENDIX D: THE REVIEWER'S BRIEF

A fresh agent with no part in the code. Give it the range, not a conclusion.

> You are reviewing code you did not write: `<range>` in `<worktree>`. Create `<file>` first, with your method in five lines, then fill it; you have `<minutes>` minutes. Change nothing in the tree. Read ADR-116 and "The design" of `docs/battle-plans/S-MONITOR-MONITORS-battle-plan.md`, then the diff. This code exists to say when something is missing, so look hardest for the ways it stays quiet:
> - an input, a clock, a restart, a missing or stale file, a full disk that makes it report "present" or "All present" when it does not know;
> - a registry row that satisfies the gate and is evaluated by nothing, or that makes its own check unable to fail;
> - anything that widens what the warden or the mailer can read, reach or bind, or that puts a secret, an address or free text into a label, a log line, a mail or the public report;
> - anything that mails, or mails twice, against "one digest a day";
> - the phase's own points, listed in its review step.
>
> Weaken each check in a copy (`go test -overlay` from a scratch directory under `$S`) and see whether a test goes red. Run only package-level tests, as `systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M go test -race -count=1 -p 2 <packages>`; never the whole suite, no sudo, no ssh, no `docker exec` into a running container. Findings as a table: `id | critical, high, medium or low | file:line | how it fails or stays quiet | fix`. The last line is exactly `VERDICT: ready` or `VERDICT: not ready`.

## APPENDIX E: AGENTS, ORDER, NIGHTS

| Phase | Who | Beside | Needs | Time |
|---|---|---|---|---|
| 0 Preflight | coordinator | nothing (one whole run) | his word | 30 min and 45 min |
| 1 Registry and gate | agent A, reviewer | nothing | 0 | night 1 |
| 2 Rules | agent B, reviewer | 3, 4 | 1 | night 2 |
| 3 Missing series | agent C, reviewer | 2, 4 | 1 | night 2 |
| 4 Warden | agent D, reviewer | 2, 3 | 1 | nights 2 and 3 |
| 5 Mailer | agent E, reviewer | 7, 8 | 1 | nights 3 and 4 |
| 6 Beat, line, canary | agent F, reviewer | 7 or 8 | 4, 5 | night 4 |
| 7 Record | agent G, reviewer | 5, 8 | 4 | night 3 or 4 |
| 8 Daily report | agent H, reviewer | 5, 7 | 4 | night 3 or 4 |
| 9 One run, one review, one merge | coordinator, reviewer | nothing | 1 to 8 | night 5 |
| 10 West | coordinator | nothing | 9 | night 6 |
| 11 Cases, soak, promotion | coordinator, reviewer | nothing | 10 | 7 days, then one night |
| 12 East | coordinator and Stevie | nothing | 11 | one sitting, 2 to 3 h; a week; a small merge |
| 13 Sittings | Stevie | any | 8, 10 | about 2 h in all |
| 14 Close | coordinator | nothing | 11 | 1 h |

At most three build agents at once, each under `$LIM`; a reviewer counts as one of the three; nothing beside a whole run.

**Critical path**: 0 → 1 → 4 → 6 → 9 → 10 → the soak → 11. Phase 5 must end before 6 starts; 2, 3, 7 and 8 have slack.

**Estimate**: 6 unattended nights to west live; 7 calendar days of soak with five minutes a day; one more night for the tuning merge; then his time: the east sitting (2 to 3 hours) and Phase 13 (about 2 hours over several days). The plan's own exit does not wait for Phase 13.

## APPENDIX F: THE DOCS RIPPLE

| Document | What changes | When |
|---|---|---|
| `wiki/Expectations.md` (new) | the principle, the schema, each kind, the defaults, how to waive | Phases 1, 2, 7, 8 |
| `wiki/Service-Warden.md` (new) | what it reads and may not, settings, states, the beat, the daily report | Phases 4, 6, 8 |
| `wiki/Alerting.md` | the new alert names; where the mailer runs; beats; the standby; the daily line; the canary and its receipt; the new keys | Phases 2, 5, 6, 11 |
| `wiki/Systemd-Units.md`, the port page, `configs/port-registry.yaml`, `CLAUDE.md`'s port table | the two units, the report's timer, 19132 | Phases 4, 5, 8 |
| `wiki/Log-Aggregation.md`, `config/logging/sources.yaml` | the new units' rows; D17's statuses | Phases 1, 4, 5, 7 |
| `wiki/Home.md`, the sidebar | links to the two new pages | Phase 1 |
| `docs/LIVE-PATHS.md` | `cmd/warden` | Phase 4 |
| `docs/adr/ADR-116-monitor-the-monitors.md` | a dated section, "Built <date> (S-MONITOR-MONITORS)": what exists, what waits, each answer of this plan's Asks. The status word is his | Phase 14 |
| `docs/adr/ADR-INDEX.md` and its mirror `wiki/ADR-Index.md` | row 116, both, in step | Phase 14 |
| ADR-117, ADR-123, ADR-150 | one dated note each: Q12's answer; Q11's answer; items 3 to 5 built here, S-EAST-PAIR inherits | Phase 14 |
| ADR-100 | a dated note: the heartbeat's judgement moved into the mailer; `HeartbeatMissing` reads the beat | after Step 245 |
| `CLAUDE.md` | "Required endpoints": a service's readiness is also a gauge; the mailer is a host unit; one line for the registry and its gate beside the other ratchets | Phase 14 |
| `references/timeline.md` and its two mirrors | one entry | Phase 14 |
| `docs/battle-plans/S-ROLL-CALL-battle-plan.md` | nothing in its steps; its Step 22a's sweep is the warden's from now: said in this plan's close, not by editing that one | none |
| `THIRD_PARTY.md`, `go.mod`, the SBOM | unchanged, and the close says so; a row only after Step 250 | Phase 14 |
| The Kanban board | one card per open sitting of Phases 12 and 13, from the Well | Phase 14 |
| `~/tmp/next.md` | after every night; the close | every phase |

## APPENDIX G: RISKS

| Risk | What it would cost | What holds it |
|---|---|---|
| The mailer's move breaks mail | no digest, no intrusion mail, until someone looks | the trial before, the receipt check inside 6 minutes, one undo that needs no copy back (A2), a maintenance silence so nothing is lost in the gap |
| The new alerts flood the digest | his "I might read 5" | D8's soak at `none`; `$S/day-one.txt` and `$S/soak.md` before any promotion; snooze per entry (A7); the caps |
| East pages at once because of this plan's own flows | a false intrusion mail, and trust in the tripwire | the watch learns each flow first (Step 234); no probe from east, ever; the warden asks its own host only |
| A watcher that is wrong and quiet | the defect this ADR exists for, one level up | "no data is never present" as a test in every evaluator; `ExpectationsNotEvaluated`; the beat seen from the other host; the reviewer's brief |
| A registry nobody keeps | waivers pile up; the gate is satisfied by lies | a waiver needs a reason and is counted in the daily line; a stale row fails the gate |
| "West dead" still reaches nobody by mail | the worst case stays the least covered | said plainly in "Who sees what"; the CI job and the missing daily line cover it a day late; closed by east's uplink |
| Two plans build the mailer on east | conflicting units and settings | this plan builds it; ADR-150's note says S-EAST-PAIR inherits it (Appendix F) |
| The public report says more than meant | the lab's state readable by anyone | D12 as a test: no string but a date and a version |
| A rule reads a series nobody makes | an alert that can never fire, as S-WATCH-TRUE found | the producer check in the generator; the absent twin of every rule |
| The whole run finds what package tests did not | a night lost | Phase 9's pre-checks (the nosec ratchet and the man pages, which `ci-local` does not run); one branch, one run |

---

*S-MONITOR-MONITORS, forged 2026-12-24. 15 phases, 259 steps: on paper until the freeze lifts for it.*
