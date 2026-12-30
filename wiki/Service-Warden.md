# Warden: what is missing on this host

`warden run` looks at every row the registry of expected signals ([[Expectations]], ADR-116) holds for its host, once an interval, and says what is missing: to huginn's textfile directory, to the journal and to a status file. It reads and reports, and tells the hosts' mailers. It starts, stops and restarts nothing, holds no capability, sends no mail and evaluates no PromQL.

**Status (2026-12-26):** runs on west, with both drop-ins (`west.conf`, `west-beats.conf`), and beats to west's mailer. East gets it in Phase 12 of S-MONITOR-MONITORS. Until a host's warden is `live` in the registry, no rule reads its series (D9) and its rows count as *unwatched*; west's is still `planned` there.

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
| whether the host is stopping | with `--beat-to`: `systemctl is-system-running`, before each beat and at its own stop, 3 s at most |
| the days of the mailer's delivery receipts | with `--receipts`: `receipts.jsonl` of this host's mailer, 64 KiB at most, through the mailer's group |
| files | `stat`, never the contents. Only under `WARDEN_FILE_ROOTS`; a path outside them, and a link that leaves its root or is not relative, is refused at the start. A row may name the account that writes its file (`account:`, [[Expectations]]); an account this host does not have is refused at the start |
| containers | `host_state.prom` in the textfile directory, which root's timer writes (`scripts/monitoring/host-state-textfile.sh`): the state Docker itself names, and its restart count. An LXD container: `/sys/fs/cgroup/lxc.payload.<name>` and its `cgroup.events` |
| the operator's units and timers | the user-units file in the textfile directory (`scripts/monitoring/user-units-textfile.sh`) |
| a module's switch | `module_<name>.prom` in the textfile directory |
| `/ready`, `/metrics`, a page | a GET to this host's own listeners: loopback, or an address in `WARDEN_LOCAL_ADDRS`. https is verified against the deployment CA and nothing else. No redirect is followed, no proxy is used, no credential is sent, each request is a new connection. The dialer refuses any other address again where the connection is made |
| this boot | `/proc/sys/kernel/random/boot_id`, `btime` in `/proc/stat` |

It does not open the Docker socket, LXD's socket or the journal, has no login to the Well, ClickHouse or VictoriaMetrics, and holds one credential, with `--beat-to` only: its own service key. The unit denies every address but loopback (`IPAddressDeny=any`; a `-beats.conf` drop-in adds the other host's mailer), may execute only itself and `systemctl` (`NoExecPaths=/`), and makes the three sockets inaccessible by path as well.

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

`/health` is 200 while a cycle has begun within three intervals and a cycle's longest time. `/ready` is 503 until one whole cycle has ended and been written down, and again when the last one could not be written or is that old. When that listener stops serving, the warden ends with exit code 1 and systemd starts it again.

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
| `--cert` | `WARDEN_CERT` | `$UNHEADED_TLS_CLIENT_CERT` | the warden's own certificate, shown to a listener or a mailer that asks for one. Our services refuse a caller without one, `/ready` included; `/metrics` of the dashboard, the board, the wiki and Tyrin answers 401. Read at the start |
| `--key` | `WARDEN_KEY` | `$UNHEADED_TLS_CLIENT_KEY_FILE` | its key, readable by the warden's account only. The two go together |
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
| `--clock-skew` | `WARDEN_CLOCK_SKEW` | `5m` | how far ahead of the clock a time in a file, of a timer or of the relay may be; and the end of the last cycle, for `/health`, `/ready` and the beat: after the clock was set back by more, that cycle is told no more |
| `--beat-to` | `WARDEN_BEAT_TO` | none: no beat | the mailers that are told, `west=127.0.0.1:19133,east=192.168.13.1:19133`: this host's own at an address of its own, the others' at one that is not. Needs `--ca`. Another host's address also needs `IPAddressAllow=` in the drop-in |
| `--beat-interval` | `WARDEN_BEAT_INTERVAL` | `2m` | how often; the mailers' `BEAT_INTERVAL` says the same. A round that could outlast it is refused at the start |
| `--beat-timeout` | `WARDEN_BEAT_TIMEOUT` | `5s` | for one post, answer included |
| `--beat-again` | `WARDEN_BEAT_AGAIN` | `5s` | after an ask that nothing answered, the own mailer is asked once more this much later |
| `--beat-identity` | `WARDEN_BEAT_IDENTITY` | `warden-<host>` | the name its tokens carry; the mailers bind it to the host (`BEAT_HOSTS`) |
| `--beat-key` | `WARDEN_BEAT_KEY` | `/etc/unheaded/keys/<identity>.key` | the service key of that name, 0400. With `--beat-to` a key that cannot be read is no start (exit 3) |
| `--receipts` | `WARDEN_RECEIPTS` | none | the own mailer's `receipts.jsonl` |

`/etc/unheaded/warden.env` is read by the unit if it is there. The windows themselves (`max_silence`, `host_up_limit`) are the registry's, not the warden's.

## The beat

Every `--beat-interval` the warden posts one beat to each mailer of `--beat-to` ([[Alerting]], "Beats"): what its last finished cycle found, as counts and signal ids. The body is `pkg/expectations.Beat`; TLS 1.3 with the strict profile and the deployment CA; a service token minted for that one mailer (subject `warden-<host>`, audience `alert-mailer-<the mailer's host>`), so a token shown to one opens nothing at the other.

- **No cycle waits for it.** The sender runs beside the cycles and takes the newest one. A cycle that ended more than three intervals and one cycle's budget ago is not told: a warden that has stopped looking must read as silent, not as in order.
- **The own mailer is asked first**, and what it answers (its role, its road to a mail, the last day it dealt with) goes to the other host in the same round, as it stands.
- **"no-answer" is said only when nothing answered**, twice, `--beat-again` apart: a refused connection, or no reply in time. The other mailer takes that as the word of a mailer that sent nothing. A refusal (401, 403, 409, 429), a TLS failure or an answer that is none is a mailer that runs: `unknown` with no role, on which the other mailer holds.
- **The role and the last digest day are kept** across a failed ask, a restart and a boot (`beat.json` in the state directory, 0600), and the day is read from the mailer's receipts too: a mailer that sent the digest and then stopped is known to have sent it.
- **The sequence** starts from the clock and never goes back, so a lost `beat.json` costs nothing.
- **A failed post to another host's mailer** is one line in the journal, and is never told as that host's death.
- **The goodbye.** At the host's own shutdown or reboot (`systemctl is-system-running` says `stopping`) the last thing the warden does is one more round with `leaving: true`; every beat sent while the system is stopping carries it. A stop or a restart of the warden alone sends none. The unit is ordered after the network, the bus and the mailer, so that they are still there when it stops, and `TimeoutStopSec` is longer than the round.

Install: `unheaded-keygen` makes `/etc/unheaded/keys/warden-<host>.key` (0400, the warden's account); the public half goes into the trust directory of each mailer; then `<host>-beats.conf` beside `<host>.conf`. Check: `journalctl -u unheaded-warden | grep beat` names a mailer that does not take it and why, and `curl -s 127.0.0.1:19130/v1/line` (with the webhook token) shows what the mailer makes of it.

The drop-ins put the warden into the mailer's group for `receipts.jsonl` and hide what else that group opens (`InaccessiblePaths=`: the beats' listener's key, the relay's settings).

After the registry or `sources.yaml` is installed again, restart the warden: it reads them at its start, the mailer at each digest, and until then the daily line says that the warden works from another copy.

## The daily report

Once a day a host signs one small file and pushes it to a public repository of its own; a scheduled job there fails when it is missing or wrong (ADR-116, the second leg of the answer of 2026-11-03; where it stands among the others: [[Expectations]], "When both hosts are dark").

**Status (2026-12-26):** built and off. It is installed on no host, there is no repository, and whether there is to be one is not decided (ADR-116 is not final on it). Until then nothing is sent, no rule reads its series, its registry rows are `planned`, and nothing counts as missing. `warden run` has no part in it: another account (`unheaded-daily-report`, uid 16719) holds the two keys and reaches outside, and the warden still holds none.

### What is in it

```
{"v":1,"day":"2026-12-25"}
<the ML-DSA-87 signature of the first line's bytes, base64, 6172 characters>
```

A version, a UTC day and a signature. The job outside needs no more: it judges the signature and the day. No other field exists, and a test fails when one that could hold a word is added.

`DAILY_REPORT_COUNTS=on` (`warden report --counts`; off unless somebody asks) adds three numbers of the warden's last cycle, in public:

```
{"v":1,"day":"2026-12-25","checked":119,"waiting":7,"missing":1}
```

`checked` is how many signals were judged. Of those, `waiting` have to be started by hand and have not been, and `missing` are missing or could not be read; only the rest was seen present, so 0 never stands for "could not look". `checked` 0 says that nothing is known: the status file was not there, older than `--max-status-age`, from a time to come, not whole, or its counts and rows did not agree. That report is signed and sent like any other, because it still proves that the host is alive and reaches out; why nothing is known is in the journal.

### What a stranger learns

The repository is public, and a commit that was pushed can be found by its hash after the branch has moved on: read it as a record kept for ever.

| Seen | Says, over a year |
|---|---|
| no report on a day | the host, its line or the house was dark that day: a power cut, a move, a holiday with the machine off |
| when the push arrived (GitHub shows it to the minute) | on most days the timer's time. Any other time is when the host was switched on: `Persistent=` sends a missed report at the next boot. The start time and the retries are public in this repository, so a push five, ten or fifteen minutes late says that the line or GitHub failed first |
| the Actions page | a dated green or red run a day, kept with its log for as long as GitHub keeps it. With the counts on, the log repeats them |
| the commit | nothing: names, message and address are fixed words, both times are the start of the day, UTC. A day's commit is the same however often it is pushed |
| the signature, and a changed `daily-report.pub` | that one key made them all, and the day it was replaced |
| `UNHEADED_COMMIT` in the job | which commit the verifier is built from, not which one the host runs |
| the repository's owner, and whom GitHub names for a push | who runs this |

With the counts on, besides:

| Seen | Says, over a year |
|---|---|
| `checked` | roughly how large the installation is, and the day something was added or taken away. The registry is public too: held against its commits, the number says which one the host runs and how late it is updated |
| `waiting` | how much is switched off, and when somebody sat down and started it |
| `missing` | the days on which something was broken, and how long it took. Not what: no name, kind or host. A day on which much is broken is a better day for an attack than another |
| `checked` 0 | the watcher itself was down, or had just started |

### Signing and holding

`warden report --key K --out O` signs with an ML-DSA-87 key of its own (`pkg/crypto/mlsig`, context `unheaded/warden/daily-report/v1`; any other key is refused). One day has one report: a run that finds today's in `O` leaves it as it is, and the same bytes are pushed again. A report of a day to come in `O` fails the run until a person has looked, at the clock first: if the clock is behind now, setting it right is all there is to do. If it was ahead when that report was signed, whoever has it can show it on its day: a new key, then the file deleted.

`warden own-report --key K FILE` says whether a file is a report this key signed, of whatever day. The script asks it about a branch it does not remember making; it is no verifier for anybody else.

`warden verify-report --pub P FILE` trusts nothing in the file. In this order: at most 8 KiB, and a regular file; two lines; the signature over the first line's exact bytes; the one spelling `warden report` writes; counts that add up; the day against the clock; and with `--seen` the last report that was taken. A report under another day does not verify, because the day is signed. No public key, or one that cannot be read, is a refusal. Exit code 0 holds, 1 refused with the reason, 2 usage.

The age counts from the start of the report's day. A job that runs at 12:47 UTC takes today's (12h47m) and refuses yesterday's (36h47m); one that runs before 02:00 UTC would take yesterday's.

| `warden report` | Default | |
|---|---|---|
| `--counts` | off | say the three numbers as well, in public |
| `--status` | `/var/lib/unheaded/warden/status.json` | the warden's status file; this and the three below only with `--counts` |
| `--key` | none | the signing key; needed |
| `--out` | none | where the signed file goes, 0600; needed |
| `--max-status-age` | `3m` | three of the warden's intervals |
| `--wait` | `0s` | how long to wait for a status that young: after a boot the warden needs a cycle |
| `--clock-skew` | `5m` | how far ahead of the clock the status may be |

| `warden verify-report` | Default | |
|---|---|---|
| `--pub` | none | the public half; needed |
| `--max-age` | `26h` | counted from the start of the report's day |
| `--max-ahead` | `5m` | how long before its day a report is taken; a day at most. More than two clocks' difference would let one report stand for two days |
| `--seen` | none | the last report taken: a second one for its day that says something else, or one of an earlier day, is refused |

### Sending

`unheaded-daily-report.timer` (07:20 UTC and up to ten minutes) runs `scripts/monitoring/daily-report.sh` through `platform-schedule.sh`. It makes the report and pushes it as the only file of the only commit of a branch.

It replaces its own last commit and nothing else. Before each push it looks at the repository:

| What it finds | What it does |
|---|---|
| `DAILY_REPORT_BRANCH` is `main`, `master`, `develop` or `staging`, or the repository's default branch under any name | refused |
| no default branch: an empty repository | refused: the first branch pushed to it would become the default |
| no such branch | makes it, and fails if somebody else does so in between |
| the branch at the commit it last pushed there (kept in the state directory, with the remote and the branch) | replaces it |
| the branch at any other commit: the state was lost, or the settings name another remote | fetches that commit, a megabyte at most, and replaces it only if it has no history and its one file is `DAILY_REPORT_FILE`, signed by this host's key. Otherwise refused |

The push is bound to the commit that was looked at (`--force-with-lease`), so one that arrives in between stays. A refusal exits 2 and says what was found. After a new report key with the state lost as well, the old key's report counts as foreign: delete that branch at the repository.

git and ssh get an environment of their own, read no configuration, use no agent, take only the pinned host key and only post-quantum hybrid key exchanges. The keys and `known_hosts` are systemd credentials: their paths appear in arguments, their contents nowhere.

| Variable (`/etc/unheaded/daily-report.env`) | Default | |
|---|---|---|
| `DAILY_REPORT_REMOTE` | empty: off | `user@host:path` or `ssh://user@host/path`; anything else is refused |
| `DAILY_REPORT_BRANCH` | `report` | replaced each day; never the default branch, which holds the job |
| `DAILY_REPORT_COUNTS` | `off` | `on`: the three numbers as well. The account must then read the warden's status file: `SupplementaryGroups=unheaded-warden` in the drop-in |
| `DAILY_REPORT_FILE` | `report.txt` | the file's name there |
| `DAILY_REPORT_STATE_DIR` | `$STATE_DIRECTORY` | keeps the day's signed file and the last pushed commit |
| `DAILY_REPORT_METRICS_DIR` | none; the unit sets it | huginn's textfile directory |
| `DAILY_REPORT_STATUS`, `DAILY_REPORT_STATUS_AGE`, `DAILY_REPORT_STATUS_WAIT` | the warden's file, `3m`, `5m` | with the counts only; as `--status`, `--max-status-age`, `--wait` |
| `DAILY_REPORT_WARDEN` | `/usr/local/bin/warden` | |
| `DAILY_REPORT_TRIES`, `DAILY_REPORT_RETRY_WAIT` | `4`, `300` | how often a push is tried, and the seconds between |
| `DAILY_REPORT_PUSH_TIMEOUT` | `120` | seconds for one look, one fetch or one push |
| `DAILY_REPORT_SSH_KEX` | the ML-KEM-768 and sntrup761 hybrids with X25519 | GitHub offers sntrup761 (since 2025-09). An OpenSSH that does not know all three (before 9.9) refuses the list: name the ones it knows (`ssh -Q kex`) |

| Run | Exit | Said |
|---|---|---|
| no remote | 0 | "not configured", and `unheaded_daily_report_configured 0` |
| pushed | 0 | `unheaded_daily_report_last_push_timestamp_seconds`; with the counts, `unheaded_daily_report_checked` |
| a credential missing or empty, no report, a push not taken after every try | 1: the unit fails | the journal; the time of the last push stays |
| a setting that does not hold, or a repository it will not push to | 2: the unit fails | the journal, with what was found |

The unit may reach neither this host's own listeners nor a private network, but for the resolver its drop-in names (`IPAddressDeny=`).

`platform-schedule.sh` calls a run without a remote a success, because the run was one. So the registry's row reads the time of the last push, which does not exist until a report was taken: a report that was never set up is missing, not well.

### The job outside

`deploy/ci/daily-report/expect-report.yml` is copied by hand to the report's repository. It builds `warden` from a pinned commit of this one, runs `verify-report --max-age 26h` with the public key on the default branch, and keeps the last report it took (`--seen`) in the Actions cache. `scripts/monitoring/test-expect-report.sh` reads the file key by key and refuses any edit that would let it pass without a report.

What the push key can do is more than its use. It writes to every branch no ruleset covers, the default one with the job and the public key among them. And it can bring a workflow of its own onto the branch `report`, which GitHub would run on the push, with whatever token that file asks for: such a token could switch the waiting job off, or merge a pull request that changes the public key. The three settings of "Setting it up", steps 4 to 6, close that; nothing in this repository can. None of it has been tried on GitHub.

West watches the job in turn, with the repository in `CI_STATUS_EXTRA_REPOS` (`/etc/unheaded/ci-status.env`; [[Alerting]], "Series made for it"): that it has not run for two days (`west/series/daily-report-job`), that it ran and is red (`-job-red`), and that GitHub has switched it off (`-job-off`).

### Setting it up

Only once its owner has decided to have one. In this order. Steps 1 to 8 are at GitHub, by the person who owns the repository; the names of its pages are as its documentation has them in December 2026.

1. Make a new public repository with a README, so that it has a default branch (`main`). Nothing else goes into it.
2. On the host, as root, make the two keys (the head of `deploy/systemd/unheaded-daily-report.service` has the commands). Only the two `.pub` files leave the host.
3. Put `daily-report.pub` on `main`, at the top.
4. Settings, Rules, Rulesets, New branch ruleset. Enforcement: Active. Target: all branches, and exclude `report`. Rules: Restrict creations, Restrict updates, Restrict deletions, Block force pushes. Bypass list: Repository admin, and nobody else. Not "Require a pull request" in place of "Restrict updates".
5. Settings, Actions, General. Workflow permissions: read repository contents. "Allow GitHub Actions to create and approve pull requests": off. Allowed actions: those created by GitHub, no others, each pinned to a full commit.
6. Settings, Actions, Policies: a policy for the whole repository, Active, that allows the events `schedule` and `workflow_dispatch` and no other. A push then starts nothing, whatever file it brings.
7. Settings, Deploy keys: add `push-key.pub`, with write access. It is the only deploy key.
8. Copy `deploy/ci/daily-report/expect-report.yml` to `.github/workflows/expect-report.yml` on `main`, with `UNHEADED_COMMIT` set to the full hash of a pushed commit of this repository that has `cmd/warden/report.go`. Commit it yourself: GitHub mails a red run to whoever last changed the schedule.
9. On the host: `known_hosts` checked against the fingerprints GitHub publishes, `/etc/unheaded/daily-report.env`, the drop-in, then `systemctl start unheaded-daily-report`.
10. Run the workflow by hand from the Actions page: green. Then stop the timer for a day, and see that the run goes red and that its mail arrives.
11. `CI_STATUS_EXTRA_REPOS=<owner>/<repository>` in `/etc/unheaded/ci-status.env`, and the registry's five rows from `planned` to `expected`.

### When the job is red

1. The run's last step says why. "No newer one has come", or no branch: on the host `systemctl status unheaded-daily-report.timer unheaded-daily-report`, then `journalctl -u unheaded-daily-report -n 50`.
2. The host does not answer: it is the case this exists for. Power, line, then the host.
3. "Does not verify": the public key in the repository is not the host's, or somebody else has pushed. Compare `daily-report.pub` with the host's; if they are the same, take the deploy key away at the repository first and ask afterwards.
4. The host says "refused, nothing was pushed": the branch holds something this host did not put there. Look at it before deleting anything; somebody else may have the push key.
5. "A second report": the host's `/var/lib/unheaded/daily-report` was lost that day, or the signing key is used elsewhere.
6. Red with a report that holds when run by hand: the job started after 02:00 UTC of the next day, or the pinned commit is not set.

## When it says something is missing

0. `systemctl status unheaded-warden`: a unit that is `failed` with exit code 3 was given a registry or a setting that does not hold (2: a flag that is none). It says which row once and does not restart: mend the file, then `systemctl restart`.
1. `cat /var/lib/unheaded/warden/status.json | jq '.rows[] | select(.state == "missing" or .state == "unknown")'` (as root, or in the account's group).
2. The row's own section of [[Expectations]] has the steps for its kind.
3. `journalctl -u unheaded-warden -b`: when the finding opened, and whether the state file was refused.
4. A row that is wrong for this host is changed in the repository and installed again; nothing is tuned on the host.

## Limits

- A warden cannot say that it is dead itself. The rule on `unheaded_warden_last_cycle_timestamp_seconds` does while the stack is up, and each mailer that takes its beats does by their silence.
- A host that is shut down before its warden has finished a first cycle says no goodbye, and reads as silent.
- The goodbye asks systemd over the bus. Where the bus is gone before the warden stops, there is none.
- A clock that jumps forward makes every age longer at once: findings open that a correct clock would not have opened. They close two cycles after the clock is right.
- A user unit's enabled state, and the reason a container stopped, are not in the files it reads. A container's health check is not read either: `unheaded_container_healthy` has its own rule (`ContainerUnhealthy`).
- A timer whose service is meant to stay up (`active`) after it is started is not asked whether that service still does its work; a service that is `activating` is given the row's window before it counts as hung.
- A static unit is held to "something pulls it in", not to "what pulls it in is itself enabled".
- A `/ready` that answers 200 is ready, whatever its body says; a page that redirects is a page, wherever it leads.
- The warden reads no readiness gauge: it asks `/ready` itself. The gauge and its checked-at time (`unheaded_service_ready_checked_timestamp_seconds`) are the rule's to read.
- Before `host-state-textfile.sh` writes `unheaded_container_state` on a host, every container row there is unknown, and missing after its window: install the script with the warden.
- The daily report proves that the host was up at one minute of a day, and nothing about its warden: only with the counts on does the report know whether that looked. It is seen missing hours later, and "the host is off on purpose" looks the same as "the house is dark".
- Whoever is root on the host can sign any report. It is evidence that the host is alive, not that it is honest.
- What the warden writes into the textfile directory any writer of that directory could replace. huginn forwards `unheaded_expectation_*` and `unheaded_warden_*` only from a file the warden's account owns (`textfile_warden_uid`), so a line under those names in another account's file is dropped; a file put in `warden.prom`'s place by another account is dropped with it, which the rule on the last-cycle time then sees.
- Before `user-units-textfile.sh` writes `unheaded_user_unit_active` and `unheaded_user_timer_last_trigger_timestamp_seconds` on a host, that host's user timers are unknown, and missing once their window has passed.

---

> **Source:** [ADR-116](../docs/adr/ADR-116-monitor-the-monitors.md) · [`cmd/warden`](../cmd/warden) · [`scripts/monitoring/daily-report.sh`](../scripts/monitoring/daily-report.sh) · [`deploy/ci/daily-report`](../deploy/ci/daily-report/expect-report.yml) · [`deploy/systemd/unheaded-warden.service`](../deploy/systemd/unheaded-warden.service) · [`pkg/expectations`](../pkg/expectations)
