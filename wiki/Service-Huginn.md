# Huginn — Host Metrics Agent

Huginn runs natively on each Kingdom host (west, east), not in a container. It reads the real `/proc` and every mounted filesystem, and serves and pushes host metrics. It's Odin's raven, "thought", and its pair Muninn ("memory", ADR-086) is planned.

## Running

| | |
|---|---|
| Binary | `/usr/local/bin/huginn` (built from `cmd/huginn`; ADR-084) |
| Unit | `huginn.service`, runs as its own nologin account `unheaded-huginn` (`deploy/sysusers.d/unheaded.conf`) |
| Config | `/etc/huginn.yaml` (template `cmd/huginn/huginn.yaml.example`); secrets in `/etc/huginn.env` (root 0600; on west a symlink to `/etc/unheaded/huginn.env`). A key huginn does not know, or a second YAML document, stops the start and is named |
| Listen | `127.0.0.1:9110` by default; huginn has no auth, so `HUGINN_LISTEN` in `/etc/huginn.env` lists each host's internal addresses (loopback, `192.168.13.x` for the dashboard, the overlay for Prometheus). A wildcard (`:9110`, `0.0.0.0`, `[::]`) stops the start, and with `Restart=always` that is a restart loop. `-listen` on `ExecStart` wins over `HUGINN_LISTEN`, and a unit in `/etc/systemd/system` shadows the packaged one, so read `systemctl cat huginn` before a new binary goes on a host: the unit, `/etc/huginn.env` and `/etc/huginn.yaml` must all name addresses first |
| Push | VictoriaMetrics every 10 s (`HUGINN_VM`: west `http://localhost:8428`, the main compose `victoria`; east pushes to west over the P2P link). While `victoria` is down each push fails (`vm push failed ... connection refused` in the journal); `/metrics` still serves everything |

## What it reports

- `host_*` series: CPU, memory, network, every filesystem/partition, process and connection counts (host/mount/device labels).
- `/var/log` free space and per-service log directory sizes (ADR-092), with alerts for filling within 6 h, a directory over 1 GB, or growth over 1 MiB/s.
- The Well: `pg_stat_database` per database as `huginn_reader` (pg_monitor, TLS, 3 connections).
- **Per-cgroup series** (ADR-147, `cmd/huginn/cgroups.go`): every top-level `*.slice`, and below a slice every `*.slice`, `*.service` and `docker-<id>.scope`, to depth 4, at most 512 groups; read only from cgroupfs (`-cgroup-root`, default `/sys/fs/cgroup`; empty turns it off). Session scopes and mounts are skipped. Labels `host`, `cgroup` (a docker scope is shortened to its 12-hex id) and `container_id` on docker scopes. Series: `huginn_cgroup_cpu_usage_seconds_total`, `_cpu_periods_total`, `_cpu_throttled_periods_total`, `_cpu_throttled_seconds_total`, `huginn_cgroup_memory_bytes`, `_memory_max_bytes` (only when a limit is set), `_memory_swap_bytes`, `_memory_events_total{event}` (low, high, max, oom, oom_kill), `huginn_cgroup_io_bytes_total{device,dir}`, `_io_ops_total{device,dir}`, `huginn_cgroup_pressure_seconds_total{resource,kind}`, `huginn_cgroup_pids`, `_pids_max` (only when a task cap, `TasksMax`, is set; SliceTasksNearMax reads the two), and `huginn_cgroups_seen`, `huginn_cgroups_truncated`. `memory.events` is hierarchical: a slice keeps the kill count of a container that died with its scope, so MemoryKill reads the slices. West, 2026-11-15: 74 groups, 23 docker scopes.
- **Textfile collector:** `*.prom` files in `textfile_dir` (`/var/lib/unheaded/textfile` on west). Root jobs Huginn cannot observe write there: The Well's backup, restore drill and offsite copy ([[Well Backups|Well-Backups]]). Only valid Prometheus text lines are forwarded; others are counted in `huginn_textfile_rejected_lines`; a label whose name begins with `__`, or one that stands twice on a line, is not valid. Of more than 64 files, 64 are forwarded and `huginn_textfile_ok` is 0. The warden's series (`unheaded_expectation_*`, `unheaded_warden_*`, [[Warden|Service-Warden]]) are forwarded only from a file owned by `textfile_warden_uid` (default 16766, `unheaded-warden`); from any other file they are dropped and counted in `huginn_textfile_rejected_lines`. The same holds for the marks of a planned stop (`unheaded_planned_stop_*`, `scripts/monitoring/planned-stop.sh`), which excuse a stopped container and a burnt SLO: only from a file owned by `textfile_planned_stop_uid` (default 0, root). A line with a `host` label that is not this host's own is dropped and counted, whatever its series. A `*.prom` that is no regular file (a link, a pipe, a directory) is not read and counts as one rejected line. **Not guarded:** every other series is forwarded from any file in the directory, so an account that writes there can forge it.

## The textfile directory

`/var/lib/unheaded/textfile` is root's; the service accounts that write there have an ACL entry each (on east `unheaded-watch` has the group). It is not guarded against a series forged under a new name, but nobody can harm another's file:

- **Sticky** (mode 1775, `deploy/tmpfiles.d/unheaded-textfile.conf`): an account can replace and delete its own files only. Never `install -d -m 0755` or `chmod 755` it: that clears the bit and cuts the ACL's mask, which stops every account.
- **Each file has one writer.** `scripts/monitoring/textfile-owners.sh` (reads only) names the files that are not their writer's. Run it before the sticky bit is set and whenever a writer fails with "Operation not permitted" on its move. A run by hand as root of a script that belongs to an account leaves such a file; so does a unit that is given an account, or another account that took the name first. Remove the file (`sudo rm`); the writer's next run makes its own.
- **A new writer** takes a random temporary name beside its file (`mktemp "$dir/.NAME.XXXXXXXX"`, in Go `statefile.WriteShared`), moves it with `mv -fT`, removes it when it fails, and removes its own account's leftovers older than an hour. It gets its line in `textfile-owners.sh`.
- **A reader** opens without waiting and without following a link, and reads a bounded length (`pkg/boundedfile`; in shell `timeout 10 dd iflag=nonblock,nofollow`): a planted pipe must not hold it.
- **Undo:** `sudo rm /etc/tmpfiles.d/unheaded-textfile.conf; sudo chmod -t /var/lib/unheaded/textfile`.

## Endpoints

| | |
|---|---|
| `GET /metrics` | Prometheus text. It ends with `unheaded_service_ready{service="huginn"}` and its checked-at time ([[Expectations]], "ready"): 1 while VictoriaMetrics took a push within three push periods (where huginn pushes; only a 2xx answer is a push that was taken; a sink that is switched on with `push_interval` 0 stops the start) and the textfile directory can be read (where it has one). Checked every `READY_CHECK_INTERVAL` (15s). The two lines are on the scrape only, not in the push: the scrape job names the host |
| `GET /host-summary` | JSON in the dashboard's per-host shape |
| `GET /health` | liveness |

---

> **Source:** [cmd/huginn/](../cmd/huginn/) · [ADR-084](../docs/adr/ADR-084-huginn-host-metrics-agent.md) · [deploy/systemd/](../deploy/systemd/)
