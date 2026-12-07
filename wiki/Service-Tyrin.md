# Tyrin: third-party verdicts

Tyrin keeps the verdict on every outside thing the Kingdom uses: Go modules, Rust crates, Python packages, browser assets from a CDN, GitHub Actions, container images, external tools, foreign code in the tree and outside services. Each item has the rubric's recommendation (keep, replace with our own, cut; tier T1 to T4) and the verdict a person gave it. Verdicts are never overwritten: each change is a new row, and the latest wins. ADR-113; the name is Stevie's (2026-12-07).

## What it does

| Command | Does |
|---|---|
| `tyrin serve` | the page and the API, behind the Kingdom's login |
| `tyrin export [-log FILE]` | the decisions as markdown |
| `tyrin scan -root DIR` | the direct dependencies of a checkout and their drift from the inventory, as JSON |
| `tyrin check -root DIR [-log FILE] [-require-verdict] [-json]` | exit 1 when the checkout uses something whose verdict is cut; warns on unpinned actions and images without a digest |

`scan` and `check` read the checkout through `os.Root`: symlinks are skipped, file and line sizes are bounded, nothing is run. Without `-log` they use the 32 verdicts of the 2026-11-15 audit that ship in the binary.

## Who may do what

- Every call needs a login (the browser, through `pkg/bff`), an API key or a service token. There is no open mode: `serve` refuses to start without `AUTH_ENABLED=true`.
- The page shell (`/`, `/app.js`, `/app.css`) holds no data and loads without a login, so it can show the login panel.
- Recording a verdict needs a person with the admin or operator role. A service token is refused even with those roles, and an observer can only read. The recorded author is the authenticated subject.
- `/metrics` is open only to `AUTH_ANONYMOUS_FROM`, when that is set.

## Data

In the Well, database `unheaded_config`, schema `tyrin` (migrations 065 for the roles, 066 for the schema): `component`, `recommendation`, `verdict` (append-only, a trigger refuses UPDATE, DELETE and TRUNCATE) and the view `current_verdict`. The schema and tables belong to the NOLOGIN role `tyrin_owner`; the only login is `tyrin_svc`, which may upsert the catalog it ships with and append verdicts, nothing else. No other role is granted anything in the schema: everything else goes through the service. At start the service upserts the catalog and, into an empty table only, the seed verdicts.

`TYRIN_STORE=jsonl` keeps the verdicts in an append-only JSON-lines file (`TYRIN_LOG`) instead, for a host without the Well.

## Configuration

| Key | Default | Meaning |
|---|---|---|
| `TYRIN_LISTEN` | `:20003` (the unit: `127.0.0.1:20003`) | listen addresses, comma-separated; every one binds or the service does not start |
| `TYRIN_STORE` | `well` | `well` or `jsonl` |
| `TYRIN_LOG` | `/var/lib/unheaded/tyrin/verdicts.jsonl` | the file for `jsonl` |
| `TYRIN_READ_ONLY` | `false` | `true` refuses every verdict |
| `TYRIN_LOG_LEVEL` | `info` | `debug` logs every request and every refused verdict (ADR-113 R8) |
| `TYRIN_WELL_PASSWORD` | none | `tyrin_svc`'s password; set in the Well by `scripts/well/set-role-passwords.sh` |
| `TYRIN_WELL_USER`, `TYRIN_WELL_DB` | `tyrin_svc`, `unheaded_config` | |
| `TYRIN_WELL_SSLMODE` | `verify-full` | the verdicts gate CI, so the Well's certificate is checked |
| `WELL_HOST`, `WELL_PORT`, `WELL_SSLROOTCERT` | | the Well, as for every service |
| `WELL_MAX_OPEN_CONNS` | 10 (the unit: 2) | its pool; the Well's budget is in `docs/architecture/THE_WELL_OPERATIONS.md` |
| `AUTH_*`, `UNHEADED_TLS_*` | | as for every service ([[Service Auth|Service-Auth]]) |

Host unit `deploy/systemd/unheaded-tyrin.service` (west's drop-in `unheaded-tyrin.service.d/west.conf` adds the docker gateway listener and `AUTH_ANONYMOUS_FROM` for the two scrape networks), account `unheaded-tyrin` (uid 16793), port 20003, host settings in `/etc/unheaded/tyrin.env`.

**On west since 2026-12-07 05:25Z** (from `feat/tyrin`, not merged): migrations 065 and 066 applied (pre-batch backup `/srv/backups/unheaded-well/pre-batch-20261207T052410Z`), account from `/etc/sysusers.d/unheaded-tyrin.conf`, certificate from the deployment CA in `/etc/unheaded/tls/tyrin/`, key `/etc/unheaded/keys/tyrin.key`, the issuer serves the audience `tyrin`. **On the LAN since 2026-12-07 17:47Z** (Stevie, ask 32): `TYRIN_LISTEN` in `tyrin.env` names loopback, the docker gateway and the LAN address; 20003 is in `west.nft`'s `LAN_TCP` (that ruleset is not loaded on west yet: the inbound default-deny is an open finding, applied attended only). From the LAN the page shell answers 200 and the API and `/metrics` 401. Prometheus and VictoriaMetrics scrape `host.docker.internal:20003` once the branch is merged (both read the develop checkout's configs); VictoriaMetrics' network was checked to get `/metrics` anonymously. The certificate names `tyrin`, `west` and `localhost`, not the LAN address, as the wiki's and the dashboard's do. Backup of the binary and env before the change: `/var/backups/tyrin-2026-12-07/`. Rollback: `systemctl disable --now unheaded-tyrin`; the schema stays until `DROP SCHEMA tyrin CASCADE` and 065's rollback.

## In CI

`ci.yml`'s license-check job runs `tyrin check -root .` against the verdicts built into the binary, warning only (Stevie 2026-12-07, ask 33). Since 2026-12-07 it passes: the three cut dependencies it found are gone (BurntSushi/toml: `pkg/cargotoml` and timeguru without TOML; goldmark: `pkg/markdown`; tokio-stream: no longer a direct dependency of zhend, though tonic still pulls it in). Making it gate is one line: drop the `||`.

## Not built yet

- Enrichment (release age, advisories, KEV hits). The draft had it; it needs an advisory source (OSV) to join KEV entries to packages, and outside sources are off until Stevie rules.
- Wotan, Kanban cards and Anamnesis events (ADR-113 phase 3).
