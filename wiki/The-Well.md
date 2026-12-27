# The Well

The Well is Unheaded's PostgreSQL: one Postgres 16 cluster with three databases, one per kind of state. It runs as the `unheaded-postgres` container on west. Backups, restore and offsite copies are on [[Well Backups|Well-Backups]].

## Where things live (west)

| What | Where |
|---|---|
| Server | container `unheaded-postgres`, image `postgres:16.15-alpine` (pinned, ADR-102) |
| Data | Docker volume `unheaded-dev_postgres-data`, `/var/lib/docker/volumes/...` on disk **sdb** (`/var`); data checksums on |
| Config | `db/postgresql.conf`, `db/pg_hba.conf` (repo, mounted read-only) |
| Budget | 2G memory, 1.0 CPU in compose; `shared_buffers` 512MB, `effective_cache_size` 1536MB (ADR-147 D8, on west since 2026-11-21 19:24Z; it was 256M and 64MB, and the limit had been hit 52,740 times) |
| TLS | private CA + server cert in `/etc/unheaded/well-tls` (outside the repo), made by `scripts/well/make-tls.sh`; cert valid to 2029-01-17 |
| Passwords | the compose secrets file: on west `/etc/unheaded/compose.env` (root 0600; the repo-root `.env` is a symlink to it since 2026-11-12), elsewhere a repo-root `.env` (0600, gitignored); never in the repo. Names in `db/.env.example`. Copies on west: `/etc/unheaded/huginn.env` (`PGPASSWORD`, huginn_reader; `/etc/huginn.env` is a symlink) and the DSNs in `/etc/zhen-agentd.env` (app_zhen, app_kanban). Rotate with `scripts/well/set-role-passwords.sh` (value passed by env name, never argv), update every copy, restart `huginn.service` and `zhen-agentd.service`; last rotation 2026-11-12 (the superuser and all twelve login roles in one pass, with ClickHouse, Grafana's admin, the log store's ingest token and the issuer's `dev` login; before that 2026-10-27, nine roles). The superuser cannot log in with a password from the network at all (`pg_hba` rejects it), so its new password is set but not testable. Most roles may not connect to the database `postgres`: test a role's login against its own database. The host has no `psql`: check a login with a `postgres:16.15-alpine` client container on `--network host` |
| Role connection limits | Defaults come from the ledger: `app_zhen` 20, `app_auth` 40, `log_writer` 4, `retention_runner` 4, `audit_verifier` 3, `audit_writer` 4, `audit_writer_claude` 6, `well_backup` 3, `huginn_reader` 3, `expectation_recorder` 2; the other roles have none. To change one on a deployment, set `<ROLE>_CONNECTION_LIMIT` (for example `APP_ZHEN_CONNECTION_LIMIT=30`; `-1` is no limit) in the same secrets file and run `scripts/well/set-role-limits.sh`; `--print` shows the change and applies none. A limit counts the role's connections in every database, holds for new connections only, and the pools must still fit `max_connections` (the budget table in `docs/architecture/THE_WELL_OPERATIONS.md`). Read the live values: `SELECT rolname, rolconnlimit FROM pg_roles WHERE rolconnlimit <> -1` |
| Migrations | `db/migrations/` routed by `db/migrations/MANIFEST`; applied by `cmd/well-migrate` (ADR-101) |
| Backups | `/srv/backups/unheaded-well` on the NVMe, plus east. See [[Well-Backups]] |
| Backup/drill scripts | `/usr/local/lib/unheaded/well/` (root-owned copies of `scripts/`) |
| Metrics | Huginn (`pg_stat_database`); backup/drill/offsite in `/var/lib/unheaded/textfile` |
| Alerts | `monitoring/prometheus/rules/well.yml` |

## Databases

| Database | Holds | Owner (NOLOGIN) |
|---|---|---|
| `unheaded_app` | kanban tasks, timeline milestones, API keys (`api_keys`: SHA-256 of each `uhk_` key, owner, role, expiry, revocation; migration 036), browser sessions (`bff_sessions`: SHA-256 of each session cookie, front, subject, roles, created, last used, expiry, maximum age, revocation and what did it; migration 056; empty unless a front runs with `AUTH_SESSION_STORE=well`) | `well_app_owner` |
| `unheaded_zhen` | Zhen's eight tables (conversations, memories, actions and their snapshots, pending confirmations, agent runs, captures and their labels), moved out of `unheaded_app` 2026-11-22 (ADR-149, migrations 051-053). `app_zhen` (limit 20) reads it through `WELL_ZHEN_DSN`, and reads the board in `unheaded_app` through `WELL_APP_ZHEN_DSN`; kanban-app reads agent runs here (`WELL_ZHEN_DB`) | `well_zhen_owner` |
| `unheaded_ops` | service health, audit events, compliance evidence and findings, LLM request telemetry (`llm_requests`), retention records (`retention_runs`, `retention_archive`; 043), Sword's deployment history and the chaos journals (`deploy_history`, `deploy_history_transitions`, `chaos_journal`, `chaos_journal_transitions`; 039, append-only, written by `ops_writer`), SLO definitions with history (`slo_definitions`; 040, synced from `observability/alerting/policy.yaml` by `go run ./cmd/alert-policy -sync-well`), the record of expected signals that stayed missing (`expectation_findings`; 077, append-only by trigger, written by `expectation_recorder` from the compliance collector: [[Expectations]], "The record") | `well_ops_owner` |
| `unheaded_config` | kingdom_config (+ history), service registry, compliance catalogue | `well_config_owner` |
| `postgres` | `pg_stat_statements` only | `unheaded` |

`unheaded_ops.llm_requests` (030) holds one append-only row per model request from either Zhen brain: counts, cost and timing, never text; written by `ops_writer` when `zhen-claude`/`zhen-agentd` run with `-audit-well`; rows are never deleted; the retention job measures when it needs time partitions (see Retention below). The view `llm_energy_daily` (074) reports its estimated joules per UTC day, backend, model and task family to `ops_reader` (ADR-120). See [[Zhen Audit|Zhen-Audit]].

Each database has its own `well_schema_migrations` ledger. Applied on west through 078 (2026-12-26) except 063, which is skipped in a scratch copy of the MANIFEST; 079 (`bff_revoke_subject` again: a login front's clock ahead of the Well's no longer keeps a disabled person's sessions open) is not applied yet. A batch is `scripts/well/batch-apply.sh --dry-run --from NNN`, then without `--dry-run` (rollback: `scripts/well/batch-rollback.sh <backup dir>`; proof: `scripts/well/test-batch-apply.sh`). The legacy `unheaded` database was dropped on 2026-10-15; its final dump is archived in `~/backups/well/2026-10-15/`.

## Roles

| Role | Reaches | Used by |
|---|---|---|
| `app_kanban`, `app_timeguru`, `app_zhen` | `unheaded_app` (+ read `unheaded_config`); `app_timeguru` writes `timeline_milestones` (migration 050, one row per milestone of `references/timeline.md`, 2 connections) | kanban-app, timeguru, Zhen |
| `app_zhen_exec` | `unheaded_zhen`: reads `zhen_pending_confirmations`, updates its `status` and `exec_claimed_at` only (migration 064, limit 2). The only login that claims a signed approval and ends it; refused everything else (062's trigger) | zhen-agentd's executor (`WELL_ZHEN_EXEC_DSN`), off until switched on |
| `app_auth` | `unheaded_app` `api_keys`: SELECT, INSERT, UPDATE of `revoked_at`/`last_used_at` (no DELETE), 40 conns; password `APP_AUTH_PASSWORD` (migration 035). Also `bff_sessions`: SELECT and UPDATE of `revoked_at` and `revoked_by` only (migration 056) | `unheaded apikey`, services with `AUTH_APIKEY_STORE=well` (login `AUTH_WELL_USER`/`AUTH_WELL_PASSWORD`); `unheaded session` |
| `bff_dashboard_backend`, `bff_kanban_app`, `bff_wiki_server`, `bff_tyrin`, `bff_zhen_ui_front` | `unheaded_app`, the view `bff_sessions_own` only: the rows of the front the role is named after (SELECT, INSERT, UPDATE of `last_used_at`/`expires_at`/`revoked_at`/`revoked_by`, DELETE); nothing on the table itself; 3 conns each; passwords `BFF_DASHBOARD_BACKEND_PASSWORD`, `BFF_KANBAN_APP_PASSWORD`, `BFF_WIKI_SERVER_PASSWORD` (migrations 055/056), `BFF_TYRIN_PASSWORD`, `BFF_ZHEN_UI_FRONT_PASSWORD` (migration 076; proof `scripts/well/test-bff-front-roles.sh`). `bff_tyrin` is not `tyrin_svc` and sees nothing of schema `tyrin`; `bff_zhen_ui_front` is not `app_zhen`. No password is set and nothing logs in as them until a front runs with `AUTH_SESSION_STORE=well` ([[Service-Auth]], "Server-side sessions") | a login front's session store (login `AUTH_SESSION_WELL_PASSWORD`) |
| `ops_writer`, `ops_reader` | `unheaded_ops`; no INSERT on `audit_events` since 078 | dashboard-backend, zhen-claude / zhen-agentd request rows (`llm_requests`), read views |
| `expectation_recorder` | `unheaded_ops`: INSERT on eight columns of `expectation_findings` and SELECT on the view `expectation_findings_open`, nothing else (migration 077), 2 conns; password `EXPECTATION_RECORDER_PASSWORD` | the compliance collector ([[Expectations]], "The record") |
| `config_admin`, `config_reader` | `unheaded_config` | unheaded-daemon, services |
| `huginn_reader` | all three, `pg_monitor`, 3 conns | Huginn |
| `well_backup` | all, `pg_read_all_data`, 3 conns | backups, restore drill |
| `retention_runner` | `unheaded_app`, `unheaded_zhen` (since 2026-11-22, migration 052) and `unheaded_ops`, 4 conns: DELETE on `zhen_conversations` (in `unheaded_zhen`), `kanban_tasks`, `retention_archive` only; `zhen_captures_purge()`; `zhen_confirm_blank()` and three state columns of `zhen_pending_confirmations` (057); age columns of the append-only tables; INSERT on `retention_runs`; password `RETENTION_RUNNER_PASSWORD` (migrations 042/043) | `well-retention` (`unheaded-well-retention.timer`) |
| `audit_writer` | `unheaded_ops`: EXECUTE on `audit_chain_head()` and `audit_chain_append()` and nothing else, so it adds to the end of `audit_events` and reads nothing; 4 conns; password `AUDIT_WRITER_PASSWORD` (migration 078) | `zhen-agentd -audit-well` (`WELL_AUDIT_DSN`; [[Zhen-Audit]]) |
| `audit_writer_claude` | the same for `zhen-claude`; 6 conns; password `AUDIT_WRITER_CLAUDE_PASSWORD` (migration 078) | `zhen-claude -audit-well` and `review` (its `WELL_AUDIT_DSN`) |
| `audit_verifier` | `unheaded_ops`: SELECT on `audit_events` and nothing else, 3 conns; password `AUDIT_VERIFIER_PASSWORD` (migration 078) | `unheaded-cli audit verify` (`unheaded-audit-chain.timer`), the check of the audit chain ([[Zhen-Audit]]) |
| `unheaded` | superuser, TLS from the host only | well-migrate, operators |

PUBLIC has no CONNECT or TEMP anywhere: a role reaches only the databases it is granted.

## Retention

One job, `well-retention` (`cmd/well-retention`, package `unheaded-well-retention`, unit + weekly timer Sunday 04:10 as account `unheaded-well-retention`), logs in as `retention_runner` and applies `compliance/retention/classes.yaml` (installed as the conffile `/etc/unheaded/well/retention-classes.yaml`). The ages are in the policy table in `docs/policy/retention-policy-v1-2026-05-06.md` §11. The file ships with `ratified: false`: a live run then exits 2, and the timer is not enabled until a deployment ratifies its ages (on west: 2026-11-24). `service_health_transitions` is partitioned by month (061): the job names a month that is past its age, and a person moves it to the schema `archive` (063, not applied on west yet): `SELECT service_health_transitions_archive('service_health_transitions_pYYYYMM')` in `unheaded_ops`, as the superuser. It refuses a month the newest run (at most 8 days old, `-dry-run` will do) does not name, a class on hold, and a failed run. No row is copied or changed; the table's comment says when and by which run; no service role reads the schema; backups and the restore drill hold it. The way back is in the migration's header. Dropping an archived month after its year is not built (first due 2028).

| Class | Table | Age | What happens |
|---|---|---|---|
| zhen-conversations | `zhen_conversations` | 90 d | purged in batches; no archive (operator text) |
| zhen-captures | `zhen_captures` | 180 d (033's trigger) | `zhen_captures_purge()`; promoted ones stay, quarantined go at once |
| zhen-confirmations | `zhen_pending_confirmations`, decided | 7 d after the decision (ruled 2026-11-24) | the row stays; its `call` text becomes `{}` through `zhen_confirm_blank()` (migration 057), which also refuses a pending row and a decision under a day old |
| kanban-soft-deleted | `kanban_tasks`, `deleted_at` set | 90 d | redacted copy into `retention_archive`, then deleted; a card any `zhen_agent_runs` row names is kept (held) |
| retention-archive | `retention_archive` | 365 d | purged |
| llm-requests, service-health-transitions, audit-events, compliance-findings-history, deploy-history, chaos-journal, zhen-agent-runs, expectation-findings | append-only history | 90 d to 6 y (service-health-transitions 6 y since 2026-11-26; expectation-findings 455 d, the audit class) | **never deleted**: partition check only (ERDA 5.4: due at 1 M rows, 1 GB, or 90 days before the oldest row reaches its age); the partition migration is a reviewed change |

- **Audit rows are never deleted** by this job; `retention_runner` cannot (permission denied, proved by `scripts/well/test-retention.sh`).
- **Every run is recorded**: one `unheaded_ops.retention_runs` row per class (dry runs too): cutoff, eligible, deleted, archived, held, blanked (058), partition verdict in `detail`. Read: `SELECT class, action, dry_run, eligible, deleted, held, detail FROM retention_runs ORDER BY id DESC LIMIT 20` (as `ops_reader`).
- **Dry run**: `sudo systemd-run --wait --pipe --uid=unheaded-well-retention -p LoadCredential=well-password:/etc/unheaded/well/retention.password /opt/unheaded/bin/well-retention -classes /etc/unheaded/well/retention-classes.yaml -dry-run`. Counts only.
- **Password**: root's 0400 `/etc/unheaded/well/retention.password`, handed to the unit as the credential `well-password`; same value as `RETENTION_RUNNER_PASSWORD` in `.env`.
- **PII**: archived rows pass the shared redactor (`pkg/zhencapture/redact_patterns.json`, emails included) first; the Zhen web UI redacts conversation rows the same way before they are written. The job logs counts, never contents.
- **Legal hold**: `hold: true` on a class stops its deletes or blanks (recorded as `held`).
- **Metrics**: `/var/lib/unheaded/textfile/well_retention.prom` (`unheaded_well_retention_last_success_timestamp_seconds`, `_rows_deleted`, `_rows_blanked`, `_partition_due`, `_class_failed`). The time of the last success is written only by a whole live run: a run of one class (`-class`), or one that was stopped, leaves it out. The alert looks back 14 days.
- **Blanked is not erased at once**: the old text stays in the dead tuple until vacuum, and in backups until they age out. The job is weekly, so text can live up to 14 days after its decision. A pending confirmation nobody decides keeps its text: nothing moves it to expired.
- First live run (counted read-only 2026-10-27): 126 of 226 conversations are past 90 days; `service_health_transitions` is due for partitions under 90 d.

## Connecting

- **Key exchange is classical (P-256)** until E1: PostgreSQL 16's `ssl_ecdh_curve` takes one curve. PostgreSQL 18 with `ssl_groups=X25519MLKEM768:X25519:prime256v1` (`db/postgresql.pg18.conf.d/10-pq-groups.conf`) negotiates the hybrid with every client we run; proof suite `scripts/well/test-pq-groups.sh`, upgrade runbook `runbooks/data/well-pg18-upgrade.yaml` (dump and restore into a new volume, the PG 16 volume kept as the rollback; the set it restores is taken with `WELL_BACKUP_EXCLUDE` empty, so it holds every database, `unheaded_zhen` included, which the nightly platform set leaves out). FND-015; see [[Post-Quantum Key Exchange|Post-Quantum-Key-Exchange]].
- **TLS 1.3 only** for every network connection; anything else is rejected (`db/pg_hba.conf`). Clients use `sslmode=require` (Go clients: `WELL_SSLMODE`, default `require`; `pkg/database` refuses `allow` and `prefer`, and `disable` except to a loopback host or socket); `verify-full` with `WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt` also checks the server, and a client told to verify without a readable CA refuses to start.
- **A silent server.** Every program gives up a connection on which the server has not answered one request in full within a minute, and finds the Well again when it is back. The driver does not hold a context's time limit to a read, so without this a server that accepts and then says nothing held a program for ever. `WELL_IO_TIMEOUT` changes it for a program (a duration of a second or more, or `off`). Programs with a limit of their own: the login fronts' session store 5 s, zhen-app (`ZHEN_DB_TIMEOUT`), alert-policy and compliance-evidence 3 min, well-retention (its `-statement-timeout` and 30 s). `well-migrate` has none. New code opens the Well through `database.Connect` or `database.OpenDSN`; a test refuses `sql.Open`.
- **A Well that is not up yet.** `WELL_START_WAIT` (up to `168h`; unset or `0s`: no waiting) is how long Tyrin and zhen-agentd wait at their start for a Well that is not there: refused, closed by the port's proxy, silent, or starting. They say so once and every ten minutes, listen on nothing meanwhile, and go on within five seconds of its answer. A refused password, a certificate or a missing migration still ends the start at once. Their units set `24h`: west does not start the stack at boot, and both used to fail every ten seconds until somebody did, and to give up after fifteen minutes.
- From containers: host `postgres:5432` on the `data` network (`172.28.1.0/24`).
- From west itself: `127.0.0.1:5432` (published to localhost only).
- `docker exec` over the socket needs no password (root on the host already).
- Budget: `max_connections` 50, 40 of 47 allotted (46 with every login front's sessions on). A pool's size is `WELL_MAX_OPEN_CONNS` (10 when unset; 7 for kanban and the dashboard). A new pooled client gets a row in the operations guide first.

## Rules

- **No DB = read-only mode.** Mutable UI is never allowed without persistence.
- **Ledger only.** Schema changes are new migrations through `cmd/well-migrate`; no service creates tables at startup, no hand-run SQL files. Services check the ledger instead: `pkg/database.RequireMigrations` (kanban-app requires 003 and 007 and refuses to start against a Well that answers without them; timeguru requires 050; `app_kanban` reads `unheaded_app`'s ledger through migration 038 and `app_timeguru` through 054: a role that calls the check needs its own grant, and `TestLedgerReadersHaveGrant` in `pkg/database` fails a new caller without one). No service keeps a local SQLite copy of Well data (kanban-app and timeguru wait for the Well, read-only, ADR-147).
- **Batches go through `scripts/well/batch-apply.sh`.** `--dry-run [--from NNN]` lists what is pending (MANIFEST minus ledgers) and changes nothing; `--through NNN` limits the batch to the pending files numbered NNN or lower and leaves the rest pending (one tree may hold two sittings' files: 050, then 051 to 053 with the Zhen move); without `--dry-run` the script backs up the whole cluster (`scripts/db-backup.sh` layout) into `/srv/backups/unheaded-well/pre-batch-<UTC>/` with `pending.tsv`, applies, and prints the ledger rows added. A batch that fails part-way: do not re-run; `scripts/well/batch-rollback.sh --yes <pre-batch-dir>` drops and restores only the databases the batch touched and drops roles it created (writes since the backup are lost). Rehearsal: `scripts/well/test-batch-apply.sh` (CI). Pending live as of 2026-11-25: 055 and 056.
- **Gaps.** `well-migrate` refuses a file that is pending while a later file on the same database is applied. On west 063 (`unheaded_ops`) is held this way since 074 was applied on 2026-12-24 (read from the five ledgers that day: every other file through 076 is applied). To apply 063, look at the runner's refusal first; until then a batch uses a scratch copy of the MANIFEST without it.
- **Unused indexes** (ERDA 5.3): `scripts/well/index-drops-after-2026-11-15.sh` prints `DROP INDEX CONCURRENTLY` drafts for indexes still at `idx_scan = 0`; it refuses before 2026-11-15 or on statistics younger than 28 days and never drops anything. The reviewed list becomes a `notx` migration.
- **No credentials in the repo**, and every `kingdom_config` change states a reason (`well.change_reason`, 028).
- **Backup before change:** `sudo systemctl start unheaded-well-backup.service`.

One-shot repair scripts (each refuses to guess and says why):

| Script | What |
|---|---|
| `scripts/well-reconcile-kanban.sh [--dry-run]` | Moves `kanban_tasks` from the maintenance database `unheaded` into `unheaded_app` on a volume made before 2026-09-21 (the ADR-091 initdb bug); refuses if the destination already has rows; the source table stays until dropped by hand |
| `scripts/well/zhen-copy-rows.sh` | Copies Zhen's eight `zhen_*` tables from `unheaded_app` into `unheaded_zhen` (ADR-149, S-ZHEN-SWITCH Step 276); attended only, with Zhen stopped; refuses unless the source tables are exactly those eight and the target's are empty |
| `scripts/well/zhen_schema_diff.py A B [changes]` | Compares two outputs of `zhen-schema-fingerprint.sql` (`unheaded_app` before 053, `unheaded_zhen` after 052) against the deliberate differences in `zhen-schema-changes.txt`; exit 1 on any other difference |

---

> **Source:** [THE_WELL_OPERATIONS.md](../docs/architecture/THE_WELL_OPERATIONS.md) · [ADR-016](../docs/adr/ADR-016-postgres-the-well.md) · [ADR-101](../docs/adr/ADR-101-well-migration-ledger.md) · [ERDA audit](../docs/battle-plans/WELL-ERDA-AUDIT-2026-10-13.md)
