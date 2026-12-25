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
| units and timers | `/usr/bin/systemctl show --no-pager --property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts -- <units>`, and for timers `--timestamp=unix` with `Unit` and `LastTriggerUSec`. A fixed argv, no shell, the names after `--`; a name outside `[A-Za-z0-9@:._-]` is refused when the registry loads and again where it becomes an argument. One call for all units, one for all timers, one for the timers' services; if a call fails, one a unit, so a name systemd refuses costs its own row only |
| files | `stat`, never the contents. Only under `WARDEN_FILE_ROOTS`; a path outside them, and a link that leaves its root or is not relative, is refused at the start |
| containers | `host_state.prom` in the textfile directory, which root's timer writes. An LXD container: whether `/sys/fs/cgroup/lxc.payload.<name>` is there |
| the operator's units and timers | the user-units file in the textfile directory (`scripts/monitoring/user-units-textfile.sh`) |
| a module's switch | `module_<name>.prom` in the textfile directory |
| `/ready`, `/metrics`, a page | a GET to this host's own listeners: loopback, or an address in `WARDEN_LOCAL_ADDRS`. https is verified against the deployment CA and nothing else. No redirect is followed, no proxy is used, no credential is sent, each request is a new connection. The dialer refuses any other address again where the connection is made |
| this boot | `/proc/sys/kernel/random/boot_id`, `btime` in `/proc/stat` |

It does not open the Docker socket, LXD's socket or the journal, has no login to the Well, ClickHouse or VictoriaMetrics, and holds no credential. The unit denies every address but loopback (`IPAddressDeny=any`), may execute only itself and `systemctl` (`NoExecPaths=/`), and makes the three sockets inaccessible by path as well.

Every writer of the textfile directory can replace any file in it, and none can give a file to another account. So a file there is believed only when its own writer owns it: `host_state.prom` root, the user-units file the operator, a module's switch the modules account (`--host-state-uid`, `--user-units-uid`, `--modules-uid`). One that is not is unknown, and a switch that is not leaves its module's rows owed.

Everything it reads is bounded and read strictly: a textfile of at most 1 MiB, a `/metrics` of at most 4 MiB, 1 MiB of `systemctl`'s answer, 64 KiB of response headers. A textfile longer than its bound, older than it may be, or with a line that is no sample, is not half-read: every row that depends on it is *unknown*. What a unit, a file or a service says never reaches a label. In a reason it is cut to `[a-z0-9 _.:-]`, 64 characters of a `/ready`'s body and 160 of a reason in all.

## States

| State | Meaning |
|---|---|
| `present` | looked at, and there |
| `missing` | looked at, and not there, or not there for longer than the row's window. A finding is open |
| `unknown` | could not be read. Never counted as present. Unknown for longer than the row's `max_silence` is missing ("could not be read") |
| `manual` | started by hand and not started: the unit itself, or a `ready` or `page` row that hangs on it (`depends_on`, `behind`). The beat counts these as `waiting` |
| `planned`, `waived`, `gap` | the row's own status: not looked at |
| `off` | the row's module is switched off. Only a switch that says off does this: no file, or one that says nothing, leaves the rows owed |
| `elsewhere` | judged by a rule, the mailer or CI, not by a warden |

A cycle that is cut short by a stop judges nothing and writes nothing. A finding keeps the time it was first seen, across cycles, restarts and boots. It closes after `--clear-after` good cycles in a row (2); `present` and `manual` are good, `unknown` is not. The journal gets one line when a finding opens and one when it closes, never one a cycle.

## How each kind is judged

| Kind | Missing when |
|---|---|
| `unit` | not loaded; `ActiveState` not `active` (the state is the reason); `boot: enabled` and the unit file neither `enabled`, `static` nor `generated`, even while it runs: it will not come back after a boot. `boot: manual` waits (`manual`) only while the unit is loaded, `inactive` and its `Result` is `success`; one that failed was started |
| `timer` | the timer not loaded, not active or not enabled; its service not loaded, or its `Result` not `success`; the last run older than the window. Inside `--boot-grace` after a boot a timer that has not fired since that boot is not missing |
| `unit`, `timer` with `scope: user` | from the user-units file: failed, not active, the timer's service failed, the last trigger older than the window. Whether it is enabled is not in the file and is not judged. The file older than `--user-units-max-age`: unknown |
| `container` | `unheaded_container_running` is not 1, or the container has no line. `host_state.prom` older than `--host-state-max-age`, or written while Docker did not answer: unknown |
| `file` | not there, not a regular file, smaller than `min_volume`, or older than the window. An mtime further ahead than `--clock-skew`: unknown |
| `ready` | `--not-ready-after` answers in a row (3) that are not 200, no answer counted like one. Before that: unknown. With `depends_on`, while that unit is not started: `manual`, and not asked |
| `page` | 502, 503, 504 or no answer; any other status that is not 200, a redirect, 401 or in `expect_status`. With `behind`, 502, 503 or 504 while that unit is not started: `manual`. The body is not read |
| `scrape` | no answer, or one that does not end, inside `--http-timeout`; a 5xx. A refusal such as 401 is an answer |
| `log-source` through the relay | the relay's `syslog_relay_source_last_seen_timestamp_seconds{source}` older than the window, in hours this host was up. A source the relay has never seen has no series: its hours count from the warden's first look. The relay not readable: unknown |
| `job` with match `*` | any job with the `refused` series at 1; any whose last success is older than the window. No job at all is no finding |

**Which hours count.** For a row with `clock: host-up`, and for every timer, the warden keeps the last run it saw and the hours up since in `state.json` (`expectations.Seen`), because systemd forgets the last run of a timer with `Persistent=` off at every boot. The hours are added across boots, and the window also ends by the wall clock at the registry's `host_up_limit` ([[Expectations]], "Which hours count"). With no record, the count begins at the first look.

**The state file** is written whole or not at all (temporary file, fsync, rename), is 0600, and holds one record a judged row, so it cannot grow past the registry. One that is torn, of another schema, another host's, or written in time to come is refused whole: it is put aside as `state.json.refused`, the journal says why, `unheaded_warden_state_refused` is 1 until the next start, and first-seen times and hours up begin anew. A host whose clock is behind at boot refuses its own state for that reason: the unit starts after `time-sync.target`.

## What it writes

`warden.prom`, replaced whole each cycle; huginn adds the `host` label:

| Series | |
|---|---|
| `unheaded_expectation_missing{signal,kind}` | 1 missing, 0 not; one line a row the warden judges. Labels are signal ids and kinds of the registry, nothing else |
| `unheaded_warden_signals{state}` | rows by state, all nine. They add up to the rows the registry holds for the host and for the hosts it watches; `present`, `missing`, `unknown` and `manual` are what was checked |
| `unheaded_warden_last_cycle_timestamp_seconds` | when the last cycle ended. A cycle that could not be written down does not move it |
| `unheaded_warden_cycle_duration_seconds` | |
| `unheaded_warden_state_refused` | 1 when the state file found at the start was refused |
| `unheaded_warden_textfile_rows_left_out` | rows with no line because the file would pass `--max-out-bytes`; the missing ones are written first, the counts are always whole |

`status.json` (0640; the directory is 0750, so the group may read it): host, boot id, the counts, and every row with its state, the reduced reason and, for a finding, since when.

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
| `--clock-skew` | `WARDEN_CLOCK_SKEW` | `5m` | how far ahead of the clock a time in a file may be |

`/etc/unheaded/warden.env` is read by the unit if it is there. The windows themselves (`max_silence`, `host_up_limit`) are the registry's, not the warden's.

## When it says something is missing

1. `cat /var/lib/unheaded/warden/status.json | jq '.rows[] | select(.state == "missing" or .state == "unknown")'` (as root, or in the account's group).
2. The row's own section of [[Expectations]] has the steps for its kind.
3. `journalctl -u unheaded-warden -b`: when the finding opened, and whether the state file was refused.
4. A row that is wrong for this host is changed in the repository and installed again; nothing is tuned on the host.

## Limits

- A warden cannot say that it is dead itself. The rule on `unheaded_warden_last_cycle_timestamp_seconds` does while the stack is up, and the other host's mailer will from the beat (Phase 6).
- A clock that jumps forward makes every age longer at once: findings open that a correct clock would not have opened. They close two cycles after the clock is right.
- A user unit's enabled state, and the reason a container stopped, are not in the files it reads.
- Before `user-units-textfile.sh` writes `unheaded_user_unit_active` and `unheaded_user_timer_last_trigger_timestamp_seconds` on a host, that host's user timers are unknown, and missing once their window has passed.

---

> **Source:** [ADR-116](../docs/adr/ADR-116-monitor-the-monitors.md) · [`cmd/warden`](../cmd/warden) · [`deploy/systemd/unheaded-warden.service`](../deploy/systemd/unheaded-warden.service) · [`pkg/expectations`](../pkg/expectations)
