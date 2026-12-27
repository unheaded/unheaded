# The Well (PostgreSQL) -- Operational Guide

*SPDX-License-Identifier: GPL-3.0-or-later*

**Date:** 2026-03-15 (updated 2026-10-15)
**Status:** Operational, on west
**ADR:** ADR-016 (design, RPO), ADR-091 (initdb), ADR-101 (migrations)
**Wiki:** [The Well](../../wiki/The-Well.md), [Well Backups](../../wiki/Well-Backups.md)

---

## Quick Start

```bash
# Start PostgreSQL (requires sudo for Docker)
sudo docker compose up -d postgres

# Verify it's running
sudo docker compose ps postgres
sudo docker exec unheaded-postgres pg_isready -U unheaded

# Connect via psql
sudo docker exec -it unheaded-postgres psql -U unheaded -d unheaded_app
```

---

## Architecture

### 3 Databases

| Database | Purpose | Pattern (ADR-001) |
|----------|---------|-------------------|
| `unheaded_app` | Application data: kanban tasks, timeline milestones, Zhen conversations | Anamnesis (memory) |
| `unheaded_ops` | Operations: service health, state transitions, audit events, compliance evidence and findings | Kenoma (actual state) |
| `unheaded_config` | Configuration: kingdom key-value config, config history, service registry, compliance controls and profiles | Pleroma (desired state) |

`postgres` holds only `pg_stat_statements` and its own migration ledger.

### Roles (Principle of Least Privilege)

| Role | Database | Permissions | Used By |
|------|----------|-------------|---------|
| `app_kanban` | unheaded_app | CRUD on kanban_tasks; SELECT on others | kanban-app service |
| `app_timeguru` | unheaded_app | CRUD on timeline_milestones (migration 050: one row per milestone of `references/timeline.md`); SELECT on others | timeguru service |
| `app_zhen` | unheaded_app | CRUD on zhen_* tables; SELECT on others | Zhen AI champion |
| `ops_writer` | unheaded_ops | CRUD on the ops tables, but not `audit_events` (078: SELECT only) | dashboard-backend, health checkers |
| `ops_reader` | unheaded_ops | SELECT only | dashboard read-only views |
| `expectation_recorder` | unheaded_ops | INSERT on eight columns of expectation_findings, SELECT on expectation_findings_open; 2 connections (077) | compliance-evidence, the record of expected signals that stayed missing |
| `config_admin` | unheaded_config | CRUD on all config tables | unheaded-daemon, admin tools |
| `config_reader` | unheaded_config | SELECT only | all services (read config) |
| `huginn_reader` | all three | `pg_monitor`, 3 connections | Huginn's Postgres metrics |
| `well_backup` | all | `pg_read_all_data`, 3 connections | db-backup.sh, restore drill |
| `retention_runner` | unheaded_app, unheaded_ops | DELETE on zhen_conversations, kanban_tasks, retention_archive; `zhen_captures_purge()`; `zhen_confirm_blank()` (057); age columns of append-only tables; INSERT retention_runs; 4 connections (042/043) | well-retention (weekly timer) |
| `audit_writer` | unheaded_ops | EXECUTE on the two functions that add to audit_events; 4 connections (078) | zhen-agentd with `ZHEN_AUDIT_WELL=true` |
| `audit_writer_claude` | unheaded_ops | the same; 6 connections (078) | zhen-claude with `-audit-well`, `review` |
| `audit_verifier` | unheaded_ops | SELECT on audit_events only; 3 connections (078) | `unheaded-cli audit verify` (daily timer), audit-sender |
| `well_{app,ops,config}_owner` | its database | owns it; NOLOGIN | migrations `SET ROLE` to it |
| `unheaded` | all | superuser; TLS from the host only | well-migrate, operators |

**Cross-database access** is by CONNECT grant only (025; PUBLIC has none):
- All `app_*` users can CONNECT to `unheaded_config` and SELECT from `kingdom_config`, `service_registry`
- `ops_reader` can CONNECT to `unheaded_app` and SELECT from `kanban_tasks`, `timeline_milestones`, `zhen_conversations`

### Tables Summary

**unheaded_app:**
- `kanban_tasks` -- task board with status, priority, tags, assignee
- `timeline_milestones` -- timeguru's milestones, one row per milestone of `references/timeline.md` (migration 050; the 003 sprint shape was never written)
- `zhen_conversations` -- AI chat history with full-text search (tsvector)
- `zhen_memories`, `zhen_actions`, `zhen_action_snapshots` -- Zhen champion memory and action log

**unheaded_ops:**
- `service_health_current` -- latest health state per service+host (upsert target)
- `service_health_transitions` -- append-only state change log
- `audit_events` -- tamper-evident audit trail with hash chain (pkg/audit, 022; version 2 of the hash and one place per row, 078)
- `compliance_evidence`, `compliance_findings`, `compliance_findings_history`, `compliance_apply_journal` -- compliance-evidence results (ADR-097/098)

**unheaded_config:**
- `kingdom_config` -- key-value store with typed JSONB values and change tracking
- `kingdom_config_history` -- automatic change log (trigger-driven; every change needs `well.change_reason`, 028)
- `service_registry` -- service metadata, ports, dependencies, health endpoints
- `compliance_frameworks`, `compliance_controls`, `compliance_fixes`, `compliance_profiles`, `compliance_host_bindings` (+ `_history`) -- the compliance catalogue

Every database also has `well_schema_migrations`, the migration ledger.

---

## Initialization Flow

`db/init.sh` is the only file in `/docker-entrypoint-initdb.d/`; the
migrations are mounted at `/migrations`. On an empty volume it applies every
file `db/migrations/MANIFEST` routes, in order, to its database, and records
each in that database's `well_schema_migrations` ledger (mode `initdb`).
An existing Well is migrated with `cmd/well-migrate` (ADR-101), never by
piping files into psql. `POSTGRES_DB` is `postgres`: there is no database
outside the manifest (the legacy `unheaded` database was retired
2026-10-15). `001_initial_schema.sql` is `skip`ped (ADR-091).

## Connection Strings

**From the `data` network (services in containers):**

```
postgresql://app_kanban:<password>@postgres:5432/unheaded_app?sslmode=require
postgresql://app_timeguru:<password>@postgres:5432/unheaded_app?sslmode=require
postgresql://app_zhen:<password>@postgres:5432/unheaded_app?sslmode=require
postgresql://ops_writer:<password>@postgres:5432/unheaded_ops?sslmode=require
postgresql://ops_reader:<password>@postgres:5432/unheaded_ops?sslmode=require
postgresql://config_admin:<password>@postgres:5432/unheaded_config?sslmode=require
postgresql://config_reader:<password>@postgres:5432/unheaded_config?sslmode=require
```

**From the host:** `localhost` instead of `postgres` (compose publishes
`127.0.0.1:5432` only). For `sslmode=verify-full`, add
`sslrootcert=/etc/unheaded/well-tls/ca.crt`; the certificate names
`postgres`, `unheaded-postgres`, `localhost` and `127.0.0.1`.

Each `<password>` is that role's variable in `.env` (`APP_KANBAN_PASSWORD`,
..., `HUGINN_READER_PASSWORD`; see `db/.env.example`): db/init.sh sets them
on an empty volume, `scripts/well/set-role-passwords.sh` on an existing
Well (also the superuser's, from `POSTGRES_PASSWORD`). No password is in the
repo. Go clients (`pkg/database`, `pkg/compliance/well`, `cmd/well-migrate`,
`cmd/well-retention`) default to `WELL_SSLMODE=require`, which encrypts but
does not check who answered.

To check it, set `WELL_SSLMODE=verify-full` and
`WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt`. Compose passes both through
from `.env` and mounts the certificate (only `ca.crt`, never `ca.key`) in the
services that use the Well. A host unit takes them from its env file. A client
with `verify-ca` or `verify-full` and no readable CA stops with
`database.ErrMissingCA` before it connects, and so does any client with
`WELL_SSLROOTCERT` set to a file that is missing, whatever its sslmode. Clients
that take a whole DSN (`WELL_DSN`, huginn, Wotan's store) put `sslmode` and
`sslrootcert` in it. The Python clients in `raft/` take `ZHEN_DB_SSLMODE` and
`ZHEN_DB_SSLROOTCERT`.

---

## Authentication

`db/pg_hba.conf` (ERDA 4.2), TLS 1.3 and scram-sha-256 on every network
connection:

- Socket (`docker exec` only, already root on the host): trust. Backups,
  drills and set-role-passwords.sh use it.
- Superuser `unheaded`: TLS from `172.28.1.1` (the host) only.
- Every other role: TLS from the `data` network (`172.28.1.0/24`).
- Anything without TLS, or from elsewhere: **reject**.

Which database a role reaches is decided by CONNECT grants (025), not
pg_hba: PUBLIC has none. Each database is owned by a NOLOGIN role
(`well_app_owner`, `well_ops_owner`, `well_config_owner`); migrations run as
it (ADR-101 §7). TLS material: `scripts/well/make-tls.sh
/etc/unheaded/well-tls` (private CA; server certificate valid 825 days,
renew with `--renew`).

---

## Connection Budget (ERDA 4.5)

`max_connections = 50`, 3 reserved for the superuser: 47 for everyone else.

| Client | Role | Pool |
|---|---|---|
| kanban-app (`pkg/database`, `WELL_MAX_OPEN_CONNS`) | app_kanban | 7 |
| timeguru (`pkg/database`, capped in `connectWell`; migration 050) | app_timeguru | 2 |
| dashboard-backend (`pkg/database`, `WELL_MAX_OPEN_CONNS`) | ops_writer | 7 |
| zhen-agentd (kanban + action stores) | `WELL_DSN` | 2 x 5 |
| Huginn (one per database) | huginn_reader | 3 (role limit 3) |
| db-backup.sh / restore drill | well_backup | 3 (role limit 3) |
| well-migrate | superuser | 2 |
| well-retention (weekly; one per database) | retention_runner | 2 (role limit 4) |
| compliance-evidence (`expectation_recorder`, role limit 2, among its logins), zhen python, psql, `unheaded-cli audit verify` (daily, one for some seconds) | various | ~4 |
| tyrin (`WELL_MAX_OPEN_CONNS=2`, migrations 065, 066, 075); `tyrin check` run on the host reads with one more for a moment | tyrin_svc | 2 (role limit 3) |
| **Total** | | **42 of 47** |

A new pooled client means a new row here first; PgBouncer only when the
sum no longer fits.

zhen-agentd with `ZHEN_AUDIT_WELL=true` (west, since 2026-12-26) opens 2 more as audit_writer
(role limit 4), and 2 as ops_writer if it also has `WELL_OPS_DSN`. audit-sender
(ADR-167, on nowhere yet) holds 1 as audit_verifier (role limit 3).

**Not in the total, and with them the sum is over.** A login front
that runs with `AUTH_SESSION_STORE=well` (ADR-114 N5; nothing shipped sets
it) opens a pool of its own for sessions:

| Client | Role | Pool |
|---|---|---|
| dashboard-backend sessions (`pkg/bff/sessions`) | bff_dashboard_backend | 2 (role limit 3) |
| kanban-app sessions | bff_kanban_app | 2 (role limit 3) |
| wiki-server sessions | bff_wiki_server | 2 (role limit 3) |
| tyrin sessions (migration 076) | bff_tyrin | 2 (role limit 3) |
| zhen-ui-front sessions (migration 076; only when the front logs people in) | bff_zhen_ui_front | 2 (role limit 3) |

All three on make the sum 48 of 47: with Tyrin running, turn on at most two (2026-12-07). All three have been on on west since 2026-12-11, so the table is one over on paper already. Tyrin's and the Zhen front's pools (2026-12-24, on nowhere yet) would make it 52 of 47. The sum is of every pool full at once; a session pool holds its 2 connections open once it has used them. Measured on west on 2026-12-24 with the first three on (`huginn_pg_connections` in VictoriaMetrics; unheaded_app, unheaded_config and unheaded_ops, not unheaded_zhen, and a scrape misses short peaks): 10 connections, 16 at most in 14 days. So the overrun is on paper; if the limit were met, a front that gets no connection answers a login with 503, and a job that opens late, the nightly backup first, is the one refused. Make the room at the Well's next planned restart: raise `max_connections`, or lower a pool. Until 2026-11-24 kanban-app's and
dashboard-backend's pools were 10 each and the sum was 52; Stevie lowered
both to 7. `pkg/database` reads `WELL_MAX_OPEN_CONNS` (1 to 100, 10 when
unset; anything else stops the service at start). Compose sets 7 for these
two, as `KANBAN_WELL_MAX_OPEN_CONNS` and `DASHBOARD_WELL_MAX_OPEN_CONNS` in
the environment file. `max_connections` itself is in `db/postgresql.conf` (a
restart of the Well).

The role limits in this table are the ledger's defaults. A deployment
changes one with `<ROLE>_CONNECTION_LIMIT` and
`scripts/well/set-role-limits.sh` (for example `APP_ZHEN_CONNECTION_LIMIT`
for `app_zhen`, 20 by default since migration 051), not by editing a
migration; the sum must still fit `max_connections`.

---

## Monitoring

```bash
# Container health
sudo docker inspect --format='{{.State.Health.Status}}' unheaded-postgres

# Everything at once, read-only (ERDA skill: well_health.sql), per database
sudo docker exec -i -e PGOPTIONS='-c role=huginn_reader' unheaded-postgres \
  psql -X -U unheaded -d unheaded_app < well_health.sql

# Who is connected, and over TLS?
sudo docker exec unheaded-postgres psql -U unheaded -d postgres \
  -c "SELECT a.usename, a.datname, a.client_addr, s.ssl, s.version FROM pg_stat_activity a JOIN pg_stat_ssl s USING (pid) WHERE a.usename IS NOT NULL;"

# Slowest statements (pg_stat_statements lives in `postgres`, covers every database)
sudo docker exec unheaded-postgres psql -U unheaded -d postgres \
  -c "SELECT calls, round(mean_exec_time::numeric, 1) AS ms, left(query, 80) FROM pg_stat_statements ORDER BY mean_exec_time DESC LIMIT 10;"
```

Huginn exports `pg_stat_database` metrics for the three databases; slow
statements (> 500 ms), lock waits and DDL are in the container log.

---

## Backup

`unheaded-well-backup.timer` (nightly 03:30) runs `scripts/db-backup.sh` as
the read-only role `well_backup`: globals (no password hashes) and every
database, row counts from each dump's snapshot, SHA256SUMS, 14 sets kept in
`/srv/backups/unheaded-well` (`LATEST` names the newest). RPO 24 h (ADR-016).
West is not up every night: missed runs start at boot (`Persistent=`).
The sets sit on the NVMe root disk, the data volume on the /var disk (sdb);
`WELL_BACKUP_OTHER_DISK=1` makes the backup refuse if both ever share a disk.
Each good set is copied to east, which keeps the newest 14 and every set it has held for 30 days or less.
`unheaded-well-drill.timer` (Sundays) restores the newest set into a
throwaway server and compares every row count.

```bash
sudo systemctl start unheaded-well-backup.service     # a set now
sudo /usr/local/lib/unheaded/well/restore-drill.sh "/srv/backups/unheaded-well/$(cat /srv/backups/unheaded-well/LATEST)"
```

After restoring a set for real, set role passwords again
(`scripts/well/set-role-passwords.sh`): sets carry none.

**Volume:** Docker volume `unheaded-dev_postgres-data` under `/var/lib/docker` (disk sdb). Data checksums are on.

---

## Resource Limits

From `docker-compose.yml`:
- **Memory:** 2GB, 1.0 CPU (`shared_buffers` 512MB, `effective_cache_size` 1536MB, `work_mem` 2MB, see `db/postgresql.conf`; ADR-147 D8, 2026-11-21: the 256MB limit had been hit 52,740 times)
- **CPU:** 0.5 cores
- **Health check:** `pg_isready -U unheaded -d postgres`, every 10s, 5 retries

---

## Troubleshooting

| Symptom | Cause | Fix |
|---------|-------|-----|
| Connection refused on 5432 | Container not running | `sudo docker compose up -d postgres` |
| "password authentication failed" | Role password differs from `.env` | `scripts/well/set-role-passwords.sh` (passwords are never in the repo) |
| "no pg_hba.conf entry ... no encryption" | Client without TLS | `sslmode=require` (or `WELL_SSLMODE`); throwaway test Wells use `disable` |
| "permission denied for table X" | Role lacks grants | A new migration through `cmd/well-migrate` (ADR-101); never hand-run SQL files |
| Init scripts not running | Volume already initialized | Expected: initdb runs once. Migrate with `cmd/well-migrate`; to rebuild, restore a backup set |
| Disk full | Data volume (sdb, `/var`) or backup sets (NVMe, `/srv`) | `df -h /var /srv`; never delete inside the volume |

---

*See also: `docs/adr/ADR-016-postgres-the-well.md` (design rationale), `db/pg_hba.conf` (access control)*
