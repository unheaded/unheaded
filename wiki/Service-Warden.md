# Warden: what is missing on this host

`warden run` looks at every row the registry of expected signals ([[Expectations]], ADR-116) holds for its host, once an interval, and says what is missing: to huginn's textfile directory, to the journal and to a status file. It reads and reports. It starts, stops and restarts nothing, holds no capability, sends no mail and evaluates no PromQL.

**Status (2026-12-25):** built; installed on no host. West gets it in Phase 10 of S-MONITOR-MONITORS, east in Phase 12. Until a host's warden is `live` in the registry, no rule reads its series (D9) and its rows count as *unwatched*. The beat to the mailers is Phase 6: the type is there, nothing sends it.

## Running

| | |
|---|---|
| Binary | `cmd/warden`, static (`CGO_ENABLED=0`; `scripts/build-binaries.sh`) |
| Unit | `deploy/systemd/unheaded-warden.service`, enabled at boot, with a host's own drop-in from `deploy/systemd/unheaded-warden.service.d/` |
| Account | `unheaded-warden`, uid 16766 (`pkg/uids.Warden`), no login, no group, no capability |
| Port | `127.0.0.1:19132` (`pkg/ports.Warden`): `/health` and `/ready` only, loopback only |
| Reads | `/etc/unheaded/expectations.yaml`, `/etc/unheaded/logging/sources.yaml`, the deployment CA |
| Writes | `warden.prom` in the textfile directory (by ACL, like every writer there); `state.json` and `status.json` in `/var/lib/unheaded/warden` |
| Memory | `MemoryMax=96M`, `GOMEMLIMIT=72MiB`; a cycle on west peaks near 20 MiB |

`warden run --once` does one cycle, writes it down and exits. `warden run --dry-run` does one cycle, prints one line a row and writes nothing: no state, no textfile. `warden check` counts the registry's rows ([[Expectations]], "Counts").

Install and first run: the comment at the top of the unit file. The unit's restrictions can be tried before it exists, as the account, with `systemd-run -p ... warden run --dry-run`.

## What it may read, and what it may not

| It reads | How |
|---|---|
| units and timers | `/usr/bin/systemctl show --no-pager --property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts -- <units>`; for timers `--timestamp=unix` with `Unit` and `LastTriggerUSec`; for the services they start `ConditionResult`, `AssertResult`, `ConditionTimestamp`, `InactiveExitTimestamp`; for units with a static unit file `WantedBy`, `RequiredBy`, `TriggeredBy`, `BoundBy`, `UpheldBy`. Four fixed argv, `show` only, no shell, the names after `--`; a name outside `[A-Za-z0-9@:._-]` and a bare template are refused when the registry loads and again where a name becomes an argument. One call a list; if a call fails, one a unit, so a name systemd refuses costs its own row only. A block is taken only under the name it was asked by. The child gets `LC_ALL=C` and nothing else, and is killed and waited for at `--systemctl-timeout` |
| files | `stat`, never the contents. Only under `WARDEN_FILE_ROOTS`; a path outside them, and a link that leaves its root or is not relative, is refused at the start. A row may name the account that writes its file (`account:`, [[Expectations]]); an account this host does not have is refused at the start |
| containers | `host_state.prom` in the textfile directory, which root's timer writes (`scripts/monitoring/host-state-textfile.sh`): the state Docker itself names, and its restart count. An LXD container: `/sys/fs/cgroup/lxc.payload.<name>` and its `cgroup.events` |
| the operator's units and timers | the user-units file in the textfile directory (`scripts/monitoring/user-units-textfile.sh`) |
| a module's switch | `module_<name>.prom` in the textfile directory |
| `/ready`, `/metrics`, a page | a GET to this host's own listeners: loopback, or an address in `WARDEN_LOCAL_ADDRS`. https is verified against the deployment CA and nothing else. No redirect is followed, no proxy is used, no credential is sent, each request is a new connection. The dialer refuses any other address again where the connection is made |
| this boot | `/proc/sys/kernel/random/boot_id`, `btime` in `/proc/stat` |

It does not open the Docker socket, LXD's socket or the journal, has no login to the Well, ClickHouse or VictoriaMetrics, and holds no credential. The unit denies every address but loopback (`IPAddressDeny=any`), may execute only itself and `systemctl` (`NoExecPaths=/`), and makes the three sockets inaccessible by path as well.

**Nothing it opens can hold it.** A file is opened without waiting (`O_NONBLOCK`: a named pipe with no writer would block for ever) and without following a link, the open descriptor is asked what it is, and only a regular file is read, under its cap. Each read of the host's files has `--read-timeout`: one that does not come back (a dead mount) is left behind, its rows are *unknown* and say "cut", the cycle goes on, and the same read is not begun again while the first still hangs. When a cycle's own time is spent before an address is asked, that row is *unknown* ("not asked"), not missing.

Every writer of the textfile directory can replace any file in it, and none can give a file to another account. So a file there is believed only when its own writer owns it: `host_state.prom` root, the user-units file the operator, a module's switch the modules account (`--host-state-uid`, `--user-units-uid`, `--modules-uid`). One that is not is unknown, and a switch that is not leaves its module's rows owed.

Everything it reads is bounded and read strictly: a textfile of at most 1 MiB, a `/metrics` of at most 4 MiB (of which only the series a row reads are kept: no body outlives its request), 1 MiB of `systemctl`'s answer, 64 KiB of response headers. A textfile longer than its bound, older than it may be, or with a line that is no sample, is not half-read: every row that depends on it is *unknown*. What a unit, a file or a service says never reaches a label. In a reason it is cut to `[a-z0-9 _.:-]`, 64 characters of a `/ready`'s body and 160 of a reason in all.

## States

| State | Meaning |
|---|---|
| `present` | looked at, and there |
| `missing` | looked at, and not there, or not there for longer than the row's window. A finding is open |
| `unknown` | could not be read, or was never seen. Never counted as present. Unknown for longer than the row's `max_silence` is missing ("could not be read"); the count ends only after `--clear-after` looks in a row that could be read, so a thing that is unreadable two looks of every three is found |
| `manual` | started by hand and not started: the unit itself, or a `ready` or `page` row that hangs on it (`depends_on`, `behind`). The beat counts these as `waiting` |
| `planned`, `waived`, `gap` | the row's own status: not looked at |
| `off` | the row's module is switched off. Only a switch that says off does this: no file, or one that says nothing, leaves the rows owed |
| `elsewhere` | judged by a rule, the mailer or CI, not by a warden |

A cycle that is cut short by a stop judges nothing and writes nothing. A finding keeps the time it was first seen, across cycles, restarts and boots. It closes after `--clear-after` good cycles in a row (2); `present` and `manual` are good, `unknown` is not. The journal gets one line when a finding opens and one when it closes, never one a cycle.

## How each kind is judged

| Kind | Missing when |
|---|---|
| `unit` | not loaded; `ActiveState` not `active` (the state is the reason); restarted since the last look (`NRestarts` rose: it is active at both looks and was down between them); `boot: enabled` and the unit file not `enabled` or `generated`, even while it runs: it will not come back after a boot. A `static` unit comes back only if something wants, requires, triggers, binds or upholds it. `boot: manual` waits (`manual`) only while the unit is loaded, `inactive` and its `Result` is `success`; one that failed was started |
| `timer` | the timer not loaded, not active or not enabled; its service not loaded, its `Result` not `success`, skipped at its last start by a `Condition=` or `Assert=`, or `activating` for longer than the window (systemd moves a timer's last trigger when it queues the start, whether or not anything ran); the last run older than the window. A last run dated ahead of now by more than `--clock-skew`: unknown. A timer the host has never named a run for is unknown ("never seen running"), then missing once its window has passed. Inside `--boot-grace` after a boot a timer that has not fired since that boot is not missing, unless a finding is already open on it: an open finding survives a boot with its first-seen time |
| `unit`, `timer` with `scope: user` | from the user-units file: failed, not active, the timer's service failed, the last trigger older than the window. Whether it is enabled is not in the file and is not judged. The file older than `--user-units-max-age`: unknown |
| `container` | Docker names its state anything but `running` (`restarting`, `paused`, `exited`, `dead`, `created`, `removing`), or the container has no line, or its restart count rose since the last look. Docker's own boolean is true for a container that restarts in a loop, so it is not asked. `host_state.prom` older than `--host-state-max-age`, written while Docker did not answer, or by a collector that does not say the state yet: unknown. LXD: no cgroup, a cgroup with no process in it, or frozen |
| `file` | not there, not a regular file, empty, smaller than `min_volume`, not owned by the row's `account`, or older than the window. An mtime further ahead than `--clock-skew`: unknown |
| `ready` | `--not-ready-after` answers in a row (3) that are not 200, no answer counted like one. Before that: unknown. With `depends_on`, while that unit is not started: `manual`, and not asked |
| `page` | 502, 503, 504 or no answer; any other status that is not 200, a redirect, 401 or in `expect_status`. With `behind`, 502, 503 or 504 while that unit is not started: `manual`. The body is not read |
| `scrape` | anything but a 200 whose body is the text format, whole and at most `--max-metrics-bytes`, inside `--http-timeout`: no answer, a refusal (401, 403), a redirect (not followed), a body past the cap, a line that is no sample. A `/metrics` that refuses the host itself has no `url` in its row and is judged by the rule on `up` alone |
| `log-source` through the relay | the relay's `syslog_relay_source_last_seen_timestamp_seconds{source}` older than the window, in hours this host was up. A source the relay has never seen has no series: it is unknown ("never seen"), and missing once its window has passed. A last line dated ahead of now, or the relay not readable: unknown |
| `job` with match `*` | any job with the `refused` series at 1; any whose last success is older than the window. No job at all is no finding |

**Which hours count.** For a row with `clock: host-up`, and for every timer, the warden keeps the last run it saw and the hours up since in `state.json` (`expectations.Seen`), because systemd forgets the last run of a timer with `Persistent=` off at every boot. The hours are added across boots, and the window also ends by the wall clock at the registry's `host_up_limit` ([[Expectations]], "Which hours count"). With no record, the count begins at the first look.

**The state file** is written whole or not at all (temporary file, fsync, rename), is 0600, and holds one record a judged row, so it cannot grow past the registry. One that is torn, of another schema, another host's, or written in time to come is refused whole: it is put aside as `state.json.refused`, the journal says why, `unheaded_warden_state_refused` is 1 until the next start, and first-seen times and hours up begin anew. A start that finds no state file says so too, in the journal and as `unheaded_warden_state_found 0`: a first start and a file somebody deleted look alike, and neither gives a row a new window in silence, because a row never seen running is unknown, not present. A host whose clock is behind at boot refuses its own state for that reason: the unit starts after `time-sync.target`.

## What it writes

`warden.prom`, replaced whole each cycle; huginn adds the `host` label:

| Series | |
|---|---|
| `unheaded_expectation_missing{signal,kind}` | 1 missing, 0 not; one line a row the warden judges. Labels are signal ids and kinds of the registry, nothing else |
| `unheaded_warden_signals{state}` | rows by state, all nine. They add up to the rows the registry holds for the host and for the hosts it watches; `present`, `missing`, `unknown` and `manual` are what was checked |
| `unheaded_warden_last_cycle_timestamp_seconds` | when the last cycle ended. A cycle that could not be written down does not move it |
| `unheaded_warden_cycle_duration_seconds` | |
| `unheaded_warden_state_refused` | 1 when the state file found at the start was refused |
| `unheaded_warden_state_found` | 1 when a state file was found at the start and taken; 0 after a first start, a deleted file or a refused one |
| `unheaded_warden_textfile_rows_left_out` | rows with no line because the file would pass `--max-out-bytes`; the missing ones are written first, the counts are always whole |

`status.json` (0640; the directory is 0750, so the group may read it): host, boot id, the counts, and every row with its state, the reduced reason, for a finding since when, and for a row that is `off` the module whose switch took it away. The compliance collector's probe `expectations-present` reads it as a member of that group, without the reasons, when a control of the catalog names it; from that come the control's evidence and the Well's record of what stayed missing ([[Expectations]], "The record"). The warden writes neither and has no login to the Well.

`/health` is 200 while a cycle has begun within three intervals and a cycle's longest time. `/ready` is 503 until one whole cycle has ended and been written down, and again when the last one could not be written or is that old.

## Settings

Each is a flag of `warden run` and a variable; the flag wins. A variable set to nothing is said on purpose: for `WARDEN_USER_UNITS` and `WARDEN_RELAY_METRICS` it switches that reader off, and a row that needs it is then refused at the start.

| Flag | Variable | Default | |
|---|---|---|---|
| `--registry` | `WARDEN_REGISTRY` | `/etc/unheaded/expectations.yaml` | the registry's installed copy |
| `--log-sources` | `WARDEN_LOG_SOURCES` | `/etc/unheaded/logging/sources.yaml` | the log sources it includes |
| `--host` | `WARDEN_HOST` | this host's short name | whose rows it answers for; must have a warden in the registry |
| `--interval` | `WARDEN_INTERVAL` | `1m` | how often every row is looked at; zero, a negative one or less than a second is refused |
| `--textfile-dir` | `WARDEN_TEXTFILE_DIR` | `/var/lib/unheaded/textfile` | where `warden.prom` goes and the other writers' files are read |
| `--state-dir` | `WARDEN_STATE_DIR` | `$STATE_DIRECTORY`, else `/var/lib/unheaded/warden` | `state.json` |
| `--status-file` | `WARDEN_STATUS_FILE` | `status.json` in the state directory | |
| `--listen` | `WARDEN_LISTEN` | `127.0.0.1:19132` | `/health`, `/ready`; anything but loopback is refused |
| `--file-roots` | `WARDEN_FILE_ROOTS` | none | directories a `file` row may lie under, separated by colons; `/` is refused. Set per host in the drop-in |
| `--local-addrs` | `WARDEN_LOCAL_ADDRS` | none | this host's own addresses besides loopback, separated by commas. Each also needs `IPAddressAllow=` in the drop-in |
| `--ca` | `WARDEN_CA` | `$UNHEADED_TLS_CA_CERT` | the deployment CA. Without one an https row is refused at the start |
| `--systemctl` | `WARDEN_SYSTEMCTL` | `/usr/bin/systemctl` | |
| `--systemctl-timeout` | `WARDEN_SYSTEMCTL_TIMEOUT` | `10s` | after it, every unit of that call is unknown |
| `--http-timeout` | `WARDEN_HTTP_TIMEOUT` | `4s` | for one request, body included |
| `--boot-grace` | `WARDEN_BOOT_GRACE` | `30m` | |
| `--not-ready-after` | `WARDEN_NOT_READY_AFTER` | `3` | |
| `--clear-after` | `WARDEN_CLEAR_AFTER` | `2` | |
| `--probes` | `WARDEN_PROBES` | `8` | addresses asked at once |
| `--host-state` | `WARDEN_HOST_STATE` | `host_state.prom` | a name in the textfile directory |
| `--host-state-uid` | `WARDEN_HOST_STATE_UID` | `0` | the account whose host-state file is believed |
| `--host-state-max-age` | `WARDEN_HOST_STATE_MAX_AGE` | `5m` | |
| `--user-units` | `WARDEN_USER_UNITS` | `user_units_1000.prom` | the operator's file; the number is their uid |
| `--user-units-uid` | `WARDEN_USER_UNITS_UID` | `1000` | the operator's account |
| `--user-units-max-age` | `WARDEN_USER_UNITS_MAX_AGE` | `30m` | |
| `--relay-metrics` | `WARDEN_RELAY_METRICS` | `http://127.0.0.1:9599/metrics` | the syslog relay's own `/metrics` |
| `--modules-uid` | `WARDEN_MODULES_UID` | `16716` | the account whose `module_<name>.prom` is believed (`pkg/uids.Modules`) |
| `--max-textfile-bytes` | `WARDEN_MAX_TEXTFILE_BYTES` | `1048576` | |
| `--max-metrics-bytes` | `WARDEN_MAX_METRICS_BYTES` | `4194304` | |
| `--max-out-bytes` | `WARDEN_MAX_OUT_BYTES` | `61440` | huginn forwards 64 KiB of a file |
| `--lxd-cgroup-root` | `WARDEN_LXD_CGROUP_ROOT` | `/sys/fs/cgroup` | |
| `--read-timeout` | `WARDEN_READ_TIMEOUT` | `5s` | how long one read of a file, a textfile or a cgroup may take before its row is cut |
| `--clock-skew` | `WARDEN_CLOCK_SKEW` | `5m` | how far ahead of the clock a time in a file, of a timer or of the relay may be |

`/etc/unheaded/warden.env` is read by the unit if it is there. The windows themselves (`max_silence`, `host_up_limit`) are the registry's, not the warden's.

## When it says something is missing

0. `systemctl status unheaded-warden`: a unit that is `failed` with exit code 3 was given a registry or a setting that does not hold (2: a flag that is none). It says which row once and does not restart: mend the file, then `systemctl restart`.
1. `cat /var/lib/unheaded/warden/status.json | jq '.rows[] | select(.state == "missing" or .state == "unknown")'` (as root, or in the account's group).
2. The row's own section of [[Expectations]] has the steps for its kind.
3. `journalctl -u unheaded-warden -b`: when the finding opened, and whether the state file was refused.
4. A row that is wrong for this host is changed in the repository and installed again; nothing is tuned on the host.

## Limits

- A warden cannot say that it is dead itself. The rule on `unheaded_warden_last_cycle_timestamp_seconds` does while the stack is up, and the other host's mailer will from the beat (Phase 6).
- A clock that jumps forward makes every age longer at once: findings open that a correct clock would not have opened. They close two cycles after the clock is right.
- A user unit's enabled state, and the reason a container stopped, are not in the files it reads. A container's health check is not read either: `unheaded_container_healthy` has its own rule (`ContainerUnhealthy`).
- A timer whose service is meant to stay up (`active`) after it is started is not asked whether that service still does its work; a service that is `activating` is given the row's window before it counts as hung.
- A static unit is held to "something pulls it in", not to "what pulls it in is itself enabled".
- A `/ready` that answers 200 is ready, whatever its body says; a page that redirects is a page, wherever it leads.
- The warden reads no readiness gauge: it asks `/ready` itself. The gauge and its checked-at time (`unheaded_service_ready_checked_timestamp_seconds`) are the rule's to read.
- Before `host-state-textfile.sh` writes `unheaded_container_state` on a host, every container row there is unknown, and missing after its window: install the script with the warden.
- What the warden writes into the textfile directory any writer of that directory could replace. huginn forwards `unheaded_expectation_*` and `unheaded_warden_*` only from a file the warden's account owns (`textfile_warden_uid`), so a line under those names in another account's file is dropped; a file put in `warden.prom`'s place by another account is dropped with it, which the rule on the last-cycle time then sees.
- Before `user-units-textfile.sh` writes `unheaded_user_unit_active` and `unheaded_user_timer_last_trigger_timestamp_seconds` on a host, that host's user timers are unknown, and missing once their window has passed.

---

> **Source:** [ADR-116](../docs/adr/ADR-116-monitor-the-monitors.md) · [`cmd/warden`](../cmd/warden) · [`deploy/systemd/unheaded-warden.service`](../deploy/systemd/unheaded-warden.service) · [`pkg/expectations`](../pkg/expectations)
