<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->

# ADR-092 — Every service logs to `/var/log/unheaded/<service>/`, with its own rotation budget

**Status:** Accepted (Stevie, 2026-11-03, decision pack DP-603). Previously: Proposed
**Date:** 2026-09-22
**Supersedes:** nothing.
**Related:** ADR-084 (Huginn host metrics), ADR-086 (Muninn observability fan-out),
ADR-091 (The Well initdb ordering — same failure shape: a path nothing audits),
`docs/policy/retention-policy-v1-2026-05-06.md` (retention classes),
`runbooks/observe/log-rotation.yaml` (the runbook this ADR replaces).

## Context

There is no single answer today to "where does service X log, and what stops it
filling the disk?" There are four answers, and none of them is `/var/log`.

**1. Container log caps came from the host default, not the repository.**
`docker-compose.yml` declares no `logging:` block for any of the 17 services, so
each inherits the daemon default. On this machine that default is set in
`/etc/docker/daemon.json` to `max-size: 100m, max-file: 5` — a 500 MB ceiling
per container, 8.5 GB across the fleet.

> **Corrected 2026-09-23.** This ADR originally said that file "is not in the
> repository". It was: `scripts/bootstrap-llm-lab.sh` wrote it as a heredoc.
> Tracked, but misfiled — nobody provisioning a host would look for the Docker
> daemon config inside a script named for the LLM lab — and drifted from the
> running hosts. It is now `deploy/docker/daemon.json`, installed by that
> script rather than embedded in it. The substance of the point survives: a
> CI runner or a contributor who does not run that script still gets Docker's
> own default, which is `json-file` with no `max-size` and no `max-file`, and
> the log grows until the filesystem is full.

This is the ADR-091 shape exactly — a protection that holds only because of
state on one long-lived box, where the broken path is reachable only by the
people and situations that can least afford it. It is also not hypothetical
that a service can produce that volume: `c15c0e9d` (B8) fixed a
dashboard-backend log storm of **1.6M "broadcast channel full" lines** in under
an hour. The container was OOM-killed before the disk noticed, which is the only
reason it did not become a disk-full incident on a host that happened to be
capped anyway.

**2. Bare-metal and helper processes log to `/tmp`.** 31 distinct `/tmp/*.log`
paths appear across `scripts/`, `runbooks/`, `raft/` and `deploy/` — `zhen.log`,
`llama-server.log`, `akira.log`, `dashboard.log`, the doom harness set, the
injectors. `/tmp` is the wrong place on every axis: it is world-writable (any
local user can pre-create or truncate a log a privileged process later opens),
it is cleared on reboot so post-mortem evidence is destroyed exactly when it is
wanted, it is `tmpfs` on some hosts so logs consume RAM, and it is not covered
by any default rotation.

**3. Vector ships container stdout to ClickHouse** (`config/vector/vector.yaml`,
`docker_logs` source). Good for querying, but it is a *copy*. It does not bound
what the json-file driver keeps on disk, and it does not exist on a host where
Vector is not running.

*Correction (2026-10-19):* it never shipped anything. `docker_logs` needs the
Docker socket, and the compose service never mounted it; nothing created the
`unheaded_logs.logs` table it wrote to. See step 8 in Progress.

**4. `logagg` publishes structured logs to Wotan** (`918808fd`). Also a copy,
also in-memory at the far end, and deliberately lossy — it drops on a full queue.

So: the durable, local, on-disk copy — the one you read when the network is
down, the message bus is the thing that is broken, or you are doing forensics on
a box that has already rebooted — is either uncapped in
`/var/lib/docker/containers/` or in a directory that gets erased.

The existing `runbooks/observe/log-rotation.yaml` acknowledges the problem and
then encodes the mistake: it installs a logrotate stanza **for `/tmp/*.log`**. It
also uses `copytruncate`, which races any writer that holds an offset and
silently loses the lines written between the copy and the truncate.

Separately, `feedback: service-nologin-users` requires every third-party service
to run as its own dedicated `nologin` system user. Those users need somewhere to
write that is not `/tmp` and not world-writable.

## Decision

**1. One canonical location.** Every Unheaded-authored service writes its durable
local log to `/var/log/unheaded/<service>/<service>.log`. One directory per
service, owned by that service's dedicated user, mode `0750`, group-readable by a
`unheaded-logreaders` group so an operator (and Huginn) can read without being
root and without any service being able to read another's log.

**2. Journald stays the front door for systemd units.** Units that already log to
stdout keep doing so; journald is the collector and `/var/log/unheaded/` is where
a unit puts anything it must own the file handle for (large structured dumps,
per-run artefacts, crash context). This ADR does not ask every service to stop
using stdout — it asks that wherever a service *does* open a file, the file is in
one predictable, owned, rotated place.

**3. Containers get an explicit, capped logging driver — in the repository.**
The cap must not depend on an untracked host file. Every service in
`docker-compose.yml` declares:

```yaml
logging:
  driver: json-file
  options:
    max-size: "10m"
    max-file: "3"
```

30 MB ceiling per container, enforced by the daemon, with no cron and no
logrotate involvement. A per-service override is allowed where justified, in the
compose file, with a comment saying why. This is deliberately far tighter than
the 500 MB this host currently allows: compose is read by everyone who runs the
stack, so the number in the tree is the one that should be defensible. Vector
already ships container stdout to ClickHouse, so the on-disk json file is a
local buffer, not the archive.

The host-level `daemon.json` should still set a sane default — it is the
backstop for anything started outside compose — but it belongs in the
provisioning tree rather than only in `/etc` on one machine.

**4. Per-service logrotate configs, not one shared stanza.** Each service ships
`/etc/logrotate.d/unheaded-<service>`. One file per service so a service can be
added or removed without editing a shared file, and so a malformed stanza takes
out one service's rotation rather than all of them. House style:

```
/var/log/unheaded/<service>/*.log {
    daily
    rotate 7
    maxsize 100M          # rotate early if it blows up before the daily tick
    compress
    delaycompress
    missingok
    notifempty
    create 0640 <service> unheaded-logreaders
    su <service> unheaded-logreaders
    sharedscripts
    postrotate
        # signal the writer to reopen; NEVER copytruncate
        systemctl kill -s HUP --kind=main unheaded-<service>.service 2>/dev/null || true
    endscript
}
```

**`copytruncate` is banned.** It loses whatever is written between the copy and
the truncate, and it is the reason a rotation "works" in testing and drops lines
under load. Services reopen on `SIGHUP` instead; a service that cannot reopen
gets `create` plus a restart, documented in its unit.

**5. A catastrophic-failure ceiling that does not depend on the daily tick.**
`maxsize 100M` makes logrotate act within its hourly run rather than waiting for
midnight. That still leaves a gap: a service panicking in a tight loop can write
gigabytes between hourly runs. So, in addition:

- `/var/log` is a **separate filesystem** (or a quota'd dataset) on any host the
  Kingdom provisions, so filling it cannot take down the root filesystem, the
  container runtime, or Postgres.
- `journald` gets `SystemMaxUse=` and `RuntimeMaxUse=` set explicitly rather than
  left at "10% of the filesystem", which on a large disk is a very large number.
- Huginn (ADR-084) exports `/var/log` free space and per-service log directory
  size as metrics, with an alert **before** the filesystem is full, not after.

**6. The panic case is a bug, not a capacity problem.** A service emitting
enough log volume to hit these ceilings is malfunctioning. The ceilings exist to
keep one malfunctioning service from taking the host down — not to make
unbounded logging survivable. Rate limiting belongs in the service (the
warn-once-per-5s pattern from `c15c0e9d` is the reference), and a service that
trips its `maxsize` should be treated as a defect to fix, with the alert routed
accordingly.

## Consequences

**Good.** One place to look. A service's logs survive reboot. No service can
read another's. Disk-full from logging requires simultaneously defeating a
per-container cap, a per-service rotation budget, a separate filesystem and an
alert. The `/tmp` class of bug (world-writable, cleared on reboot, RAM-backed)
is gone. Each `nologin` service user has a writable directory it owns, which the
least-privilege model needs anyway.

**Costs.** 31 `/tmp/*.log` call sites to migrate, each one a place a script or
unit hardcodes a path. Per-service logrotate files are more files to keep in sync
with the service list — a drift risk, and the mitigation is generation from the
same source of truth that generates the compose services, plus a CI check that
every service has exactly one stanza. Making `/var/log` a separate filesystem is
a provisioning change, so it lands with the NixOS/host work, not with the
application change.

**Migration is mechanical but not free.** Doing the `logrotate` configs before
the `/tmp` migration would produce configs pointing at paths nothing writes — the
ADR-091 shape, a mechanism that "works" because nothing exercises it. Order
matters:

1. compose `logging:` caps (independent, immediately useful, no code change)
2. `/var/log/unheaded/<service>/` directories + ownership in provisioning
3. migrate call sites off `/tmp`, service by service
4. per-service logrotate stanzas, each landing *after* its service's paths move
5. CI check: every service has a directory, a stanza, and a compose cap
6. retire `runbooks/observe/log-rotation.yaml`, or rewrite it to verify rather
   than to install
7. `/var/log` as its own filesystem + journald caps + Huginn alerting

**Explicitly deferred.** Whether ClickHouse retention (Vector's sink) changes at
all — that is a retention-policy question, covered by
`docs/policy/retention-policy-v1-2026-05-06.md`, not a disk-safety question.
Central syslog/rsyslog forwarding is Muninn's problem (ADR-086), not this one.

## Verification

A gate that cannot fail is not a gate (`check-timeline-freshness.sh`, three
batches). This one is checkable:

- every service in `docker-compose.yml` has a `logging:` block with `max-size` —
  a shell check over the compose file, failing loudly. Checking the *running*
  containers instead would pass on this host for the wrong reason, by reading
  the untracked daemon default rather than what the repository guarantees
- every service has exactly one `/etc/logrotate.d/unheaded-*` stanza, and
  `logrotate -d` parses all of them clean
- `scripts/check-tmp-log-baseline.sh` holds the `/tmp` log path set at 31 and
  refuses any addition — the migration's progress metric, and a ratchet rather
  than a report. It compares the SET, not a count, because swapping one path
  for another leaves the count unchanged (the lesson already recorded in
  `scripts/check-secrets-baseline.sh`). Provoked three ways: a new path fails,
  a swap that keeps the total at 31 fails, and a migration reports the
  remaining count going down. Docs are out of scope — battle plans record what
  was actually run, and rewriting them would falsify a record rather than
  migrate a call site
- a provoked rotation loses no lines: write a known sequence, force
  `logrotate -f`, keep writing, verify the concatenation of the rotated set is
  gap-free. This is the check that would catch a `copytruncate` regression, and
  it must be provoked to red before it is trusted

## Progress

| step | state | where |
|---|---|---|
| 1. compose `logging:` caps | done; **amended 2026-10-27**: first-party services use the journald driver, capped by journald (`journald-caps`) | `0e956af8`, `e9ed9783` |
| 3. call sites off `/tmp` | **done 2026-10-13**: 31 → 0 | `scripts/lib/logpath.sh`; ratchet at 0 in `docs/policy/tmp-log-baseline.txt`; three more found 2026-12-27, when the gate learned to read a path with a variable in its name (`switch-model.sh`, `three-crowns/phase3b-nixos-lxd.sh`, the retired `full-stack-deploy` runbook) |
| 6. `log-rotation.yaml` | **rewritten to verify** (2026-10-13): reads sizes, parses `unheaded-*` stanzas, fails on `copytruncate`, reports journald caps; installs nothing | `runbooks/observe/log-rotation.yaml` |
| 2, 4 | **no subject yet** (checked 2026-10-13) | every deploy/systemd unit logs to journald (stdout); no deployed service opens its own log file. `unheaded-daemon`'s `AuditPath: /var/log/unheaded/audit.log` is a config field nothing reads, and `pkg/audit/storage`'s file backend (its own daily rotation) has no caller. Directories and stanzas land with the first service that owns a file handle, per the order above: a stanza for a path nothing writes is the ADR-091 shape |
| 5 | open | CI check; today only the compose half exists (`check-compose-log-caps.sh`) |
| 7 | partial; the `journald-caps` fix is now also the cap for first-party container stdout (2026-10-27) | Huginn exports `/var/log` free space and per-directory sizes with alerts (`monitoring/prometheus/rules/host.yml`, 2026-10-13); journald capped at 1G/200M on both hosts 2026-10-13 (`journald-caps` fix; east 4.0G -> 973M, west 3.4G -> 971M, old journals archived first); separate `/var/log` filesystem open (west's `/var/log` shares `/dev/sdb` with `/var`) |
| 8 | **west's journal shipping deployed** (4272fb6a; ClickHouse); container stdout and east pending (M-082) | see "Step 8, 2026-10-19" below |

**Amendment (2026-10-13): processes an operator starts by hand.** Every
remaining call site was a dev script or runbook run as the operator, not a
systemd service with its own user. Those cannot write `/var/log/unheaded/`
(owned by `unheaded`, 0755) and must not fall back to `/tmp`. One helper decides
the path for all of them, shell, YAML and Python alike:

    "$(scripts/lib/logpath.sh <service> [file.log])"

first match wins: `$UNHEADED_LOG_DIR/<service>/`, then
`/var/log/unheaded/<service>/` when the caller can write it (root, or a
provisioned host), then `${XDG_STATE_HOME:-~/.local/state}/unheaded/log/<service>/`.
All three survive reboot and are writable only by their owner. The directory is
created 0750; a symlinked directory or log file is refused. Tested in
`scripts/lib/logpath_test.go` (provoked red twice: symlink check removed,
umask dropped).

Found while migrating: three paths were read but never written
(`/tmp/forge-production.log` in `zhen_app.py`'s training status,
`/tmp/forge-v3.log` in `auto-distill.sh`, `/tmp/trace-collector*.log` and
`/tmp/wotan_events.log` deleted by `demo-reset.sh`), and two runbook hints named
logs their step never wrote (`raft-qa-gen.log`, `embed.log`). The forge readers
now share `forge/forge-train.log` with `scripts/forge-train.sh`; the dead
deletions are gone; the two steps now `tee` into the log their hint names.

West, 2026-10-13: journald holds 3.4 GB with no `SystemMaxUse` set (step 7,
host change, not made).

**Amendment (Stevie, 2026-10-13): local logs are a buffer; all logs ship to
long-term storage.** Capping journald (and rotating `/var/log/unheaded/`)
bounds the *local* copy. It is not retention. Every host log, journald
(including auth, sudo and PAM), `/var/log/unheaded/<service>/`, and container
stdout, ships to a long-term store, and retention is set there by
`docs/policy/retention-policy-v1-2026-05-06.md` (audit logs: 90 days online
plus 1 year archive, FedRAMP AU-11; at least 90 days, CIS 8.10).

Where it stands: only container stdout ships (Vector `docker_logs` ->
ClickHouse, and only while the compose stack runs). Journald ships nowhere;
ADR-086 (Muninn) is still Planned and its Phase 1 targets PostgreSQL. Logs
are a firehose, so the vessel should be the one already running for them:
Vector gains a `journald` source (and a file source for
`/var/log/unheaded/`) into ClickHouse, with a TTL per retention class;
revisit ADR-086 Phase 1's PostgreSQL sink accordingly.

Until shipping exists, nothing a cap vacuums survives unless it is archived
first. On 2026-10-13 each host's full journal was archived to
`/var/backups/unheaded-journal-20261013/journal.tar.zst` (root-only, 0600)
before the caps were applied. Verification for step 8: a test log line
written with `logger` on each host is queryable in the long-term store
within a minute, and an alert fires when a host stops shipping.

**Step 8, 2026-10-19: the journal ships; container stdout does not yet.**
Found first: the Vector pipeline had never shipped a line. Its only source,
`docker_logs`, needs the Docker socket, which compose never mounted (and
1e9b9eeb rightly refuses: the socket is root on the host), and no
`unheaded_logs.logs` table existed. Every "Vector ships stdout" comment in
`docker-compose.yml` was false; they now say the json-file caps are the only
copy.

Built (`config/vector/vector.yaml`, `config/clickhouse/schema/001-logs.sql`,
compose `clickhouse-schema` + `vector`):

- Vector's `journald` source reads the host's `/var/log/journal` read-only
  through the journal's `adm` ACL (gid 4 on both hosts), as its own uid,
  cap-drop ALL, read-only root. Every unit, kernel, auth/authpriv (sshd,
  sudo, PAM) and kernel audit records.
- Rows: timestamp, host, unit, level, retention class, message, every other
  journal field as JSON. `retention = audit` for auth/authpriv and audit
  records (kept 455 days: 90 online + the 1-year archive, held here until an
  archive tier exists), `operational` for the rest (90 days), as table TTLs.
- The cursor lives on the `vector-data` volume. `journalctl --follow`
  restarts at the current boot even when resuming from a cursor in an
  earlier one (systemd 252 in the image and 257 on the hosts), which would
  drop the shutdown sequence logged after Vector stopped; `--merge` makes it
  resume at the cursor. Vector is at-least-once, so the table is a
  ReplacingMergeTree keyed on boot id + monotonic time + message hash.
- `clickhouse-schema` applies `config/clickhouse/schema/*.sql` on every
  `up`, so west's existing `clickhouse-data` volume gets the table (an
  initdb script runs only on an empty volume).

Verified on west against a throwaway ClickHouse 24.12.6.70 with the real
journal: a `logger` line and an `authpriv` line were queryable within
seconds (the second classed `audit`); a cursor planted in the previous boot
shipped that boot's last two entries; a replay from a rewound cursor merged
back to one row per entry (2151 rows for 2150 journal entries in the
window); Vector held 12-20 MiB.

To deploy (Stevie): `docker compose up -d volume-init clickhouse
clickhouse-schema vector`. The first start has no cursor and backfills the
whole journal (2.2M entries on west, ~190k rows per 30 s).

Note: the table is as sensitive as the journal. sudo logs full command
lines, so a secret passed on one (`sudo docker run -e PASSWORD=...`) lands
in ClickHouse too. ClickHouse listens on loopback only and has one user.

Still open: container stdout (needs a socket proxy limited to reading logs,
or the journald logging driver so stdout reaches the journal; either is a
host decision); east's journal (no stack runs there: needs its own shipper
or `systemd-journal-remote`).

**2026-10-20: the "stopped shipping" alert.** Vector exports its own
counters (`internal_metrics` -> `prometheus_exporter` :9598), published on
docker0's gateway only (`host.docker.internal`, not the LAN), scraped by
monitoring/prometheus as job `vector`. `rules/logs.yml`: JournalNotShipping
(critical: the ClickHouse sink sent nothing for 30m, held 15m; a running
host's journal is never that quiet), JournalShipErrors, VectorDown;
promtool-tested. Verified on west with a throwaway ClickHouse and Vector
run as compose runs it: a `logger` line landed in the table and the sink's
`vector_component_sent_events_total` counted it, read through host-gateway
from a container; the port is not reachable on the LAN address. Fires only
once the monitoring stack runs (FND-001).

**Amendment (2026-10-27, S-WELL-SPRING Phase 9, decision 24): container stdout
goes through the journal.** The twelve first-party services in
`docker-compose.yml` log with `driver: journald` (`x-logging-journald`, tag
`{{.Name}}`). Their lines reach the host journal, and Vector's existing
`journald` source ships them with everything else; `unit` is the container
name (`CONTAINER_NAME`), so `unheaded_log_lines_total{unit="unheaded-wotan"}`
counts one service. No Docker socket and no socket proxy: the proxy would
still hand Vector every container's environment. Step 1's cap for those
services is now journald's `SystemMaxUse=1G` / `RuntimeMaxUse=200M`
(step 7, the `journald-caps` fix, applied by every host profile in
use); `scripts/check-compose-log-caps.sh` accepts journald only when the
profile of every host in `compliance/hosts/` applies it, and still requires
`max-size` for json-file. Third-party images (traefik, postgres, clickhouse,
victoria, grafana, coredns, volume-init) and Vector itself keep json-file
3x10MB; Vector must not ingest its own output. East: Vector as a host unit
(`deploy/systemd/vector-east.service`, `config/vector/vector-east.yaml`),
prepared, installed in a host window (E-D).

**Amendment (2026-12-26): where the durable log is, as carried out.** Decision 1
says every service writes `/var/log/unheaded/<service>/<service>.log`. None does.
Services log to stdout; the journal is the local buffer, capped by journald, and
Vector ships it to ClickHouse, which the dashboard's log page reads (ADR-164).
What is under `/var/log/unheaded` on west are the directories the units declare
(`LogsDirectory=`, 0750, each its service's own); the only program that opens a
file there is one whose environment sets `AUTH_AUDIT_LOG`, and it rotates that
file itself (`wiki/Service-Auth.md`). So decision 4 still has no subject: no
`/etc/logrotate.d/unheaded-*` is shipped or installed. Decision 2 is what holds:
a service that does open a file opens it in its own directory there. Still open:
step 5's check outside compose, and `/var/log` on its own filesystem (step 7).
