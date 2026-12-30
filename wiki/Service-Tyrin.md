# Tyrin: third-party verdicts

Tyrin keeps the verdict on every outside thing the Kingdom uses: Go modules, Rust crates, Python packages, browser assets from a CDN, GitHub Actions, container images, external tools, foreign code in the tree and outside services. Each item has the rubric's recommendation (keep, replace with our own, cut; tier T1 to T4) and the verdict a person gave it. Verdicts are never overwritten: each change is a new row, and the latest wins. ADR-113; the name is Stevie's (2026-12-07).

## What it does

| Command | Does |
|---|---|
| `tyrin serve` | the page and the API, behind the Kingdom's login |
| `tyrin export [-log FILE]` | the decisions as markdown |
| `tyrin scan -root DIR` | the direct dependencies of a checkout and their drift from the inventory, as JSON |
| `tyrin check -root DIR [-export FILE [-export-key FILE]] [-log FILE] [-well-timeout D] [-require-verdict] [-json]` | exit 1 when the checkout uses something whose verdict is cut; warns on unpinned actions and images without a digest. Where its verdicts come from: [What the gate reads](#what-the-gate-reads) |
| `tyrin verify [-key FILE] [-print] FILE` | check a signed export or a signed VEX against a public key |
| `tyrin vex [-advisories FILE] [-out FILE]` | the advisories report as a CycloneDX 1.6 VEX document |
| `tyrin enrich` | the advisories that touch develop's pins ([Advisories](#advisories-enrichment)) |

`scan` and `check` read the checkout through `os.Root`: symlinks are skipped, file and line sizes are bounded, nothing is run.

What they read: `go.mod`, `Cargo.toml`, `requirements*.txt|.in`, Dockerfiles (`FROM`, `COPY --from`, `RUN --mount=...,from=`, `# syntax=`), compose files (`docker-compose*`, `compose.*`: `image`, image volumes, `docker-image://` build contexts) and the files in `.github/workflows` (`uses`, a job's `container` and `services`). Something that names a dependency and cannot be read (an image from a variable with no default, a list or compose file under a name the scan does not know, a build context from a URL, YAML that does not parse) is printed on stderr with its file and line, and `check` then exits 1: what was not read was not judged. The steps of a local action (`uses: ./dir`) are not read, and nothing says so.

## What the gate reads

`tyrin check` takes its verdicts from the first of these that applies, and says which on stderr (`tyrin check: verdicts from ...`); stdout stays the violations.

| Order | Source | When | If it fails |
|---|---|---|---|
| 1 | `-log FILE`, a JSONL verdict log | the flag is given | no file there: the seed, said so |
| 2 | `-export FILE`, a signed export of the Well's verdicts | the flag is given | no file there: the seed, said so. A file that is there and does not verify, or verifies and does not read: exit 1. It is never a reason to use the seed |
| 3 | the Well, schema `tyrin`, view `current_verdict` | the process has the service's login (`TYRIN_WELL_PASSWORD`, with `WELL_HOST` and the rest as for `serve`) | no answer within `-well-timeout` (default 5s), a refused login, a certificate that is not checked: the seed, said so with the reason |
| 4 | the seed: the 32 verdicts of the 2026-11-15 audit built into the binary | nothing above applies | |

- The Well is read with one connection as `tyrin_svc` (its limit is 3, the service holds 2), `verify-full` by default, and nothing is written. On a host this is `sudo systemd-run --pipe --wait -p User=unheaded-tyrin -p EnvironmentFile=/etc/unheaded/tyrin.env /usr/local/bin/tyrin check -root DIR`.
- Where the Well cannot be reached (CI, a laptop) the Well's verdicts arrive as the signed export: see the next section. The public key is `-export-key FILE`, else `TYRIN_EXPORT_PUBKEY`, else `/etc/unheaded/keys/tyrin-export.pub`.
- The fallback is the older verdict set, not an empty one: a dependency cut in the seed still fails. A verdict given since the seed is not seen, which is why the line names the source.
- The gate warns only (CI). Nothing here changes that.

## The signed export

`GET /api/v1/export` (any login that may read the state) answers the verdict set in a signed envelope: every item's current verdict that is not cleared (`id`, `v`, `at`), the store it was read from, its sequence number and the time. No author and no note are in it: a gate needs neither, and the file is meant for a public repository.

- **Signature:** ML-DSA-87 (ML-DSA-65 for a key made before ADR-159, until the crypto policy's `accept_mldsa65_until`), a `pkg/gungnir` evidence seal with the purpose `tyrin-verdicts-v1` inside the signature. It does not expire: the file's age is its `generated_at`.
- **The key** is made on the host and stays there: `sudo unheaded-keygen -algo mldsa87 -owner unheaded-tyrin tyrin-export` writes `/etc/unheaded/keys/tyrin-export.key` (0400) and `tyrin-export.pub`. `TYRIN_EXPORT_KEY_FILE` names the private half. With no file there the service starts and the two signed routes answer 503; a file that others can read, or that is no key, stops the start. No route serves a key, to any role.
- **Signed once per verdict set:** asking again returns the same bytes (ETag `"export-<seq>"`), so a reader cannot make the service sign in a loop.
- **To publish it** (ADR-113 R5 names `docs/policy/third-party-verdicts.json`):

  ```bash
  curl -sS --cacert /etc/unheaded/tls/tyrin/ca.pem -H "X-API-Key: $UNHEADED_API_KEY" \
    https://tyrin:20003/api/v1/export -o third-party-verdicts.json
  tyrin verify -key /etc/unheaded/keys/tyrin-export.pub third-party-verdicts.json
  ```

- **To verify one:** `tyrin verify -key tyrin-export.pub FILE` prints what it is, its sequence number, when and by which key it was signed, and exits 1 when anything is off; `-print` writes the document itself. The file must be the bytes the service wrote: one changed byte, in the document, the signature or the white space, and it is refused. Take the public key from the host, not from the place the export came from.
- **What it does not stop:** an older export still verifies. Whoever can replace the file can put back last month's; `generated_at` and `seq` are in the gate's line for that reason.

## The audit rows

Who changed which verdict, and when: table `tyrin.verdict_audit` in `unheaded_config` (migration 075), one row per row of `tyrin.verdict`.

| Column | Holds |
|---|---|
| `at` | the Well's clock, not the service's |
| `verdict_id`, `component_id` | the verdict row and the item |
| `old_verdict`, `new_verdict`, `note_changed` | the verdict before (NULL: none) and after; whether the note changed. The note stays in `tyrin.verdict` |
| `actor` | the authenticated subject (the verdict's `decided_by`), from the token, never from the request body |
| `auth_method`, `actor_roles` | how that login was proved (`session`, `apikey`, `jwks`) and the roles it carried; `seed` for the seed, `backfill` for verdicts from before 075, `unknown` for a writer that says nothing (an older binary, `psql` by hand) |
| `db_role` | the database login that wrote the verdict |

- The row is written by a trigger in the verdict's own transaction: no verdict without its audit row, and none the other way. `tyrin_svc` can read the table and cannot write, change or remove a row; UPDATE, DELETE and TRUNCATE are refused to everyone, the owner included. `actor`, `auth_method` and `actor_roles` are what the service said: whoever holds `tyrin_svc`'s login can record a verdict under any name, so the table proves who changed what only as far as that login is kept. `at`, `db_role` and `old_verdict` are the database's own. Rows are never removed (the audit class keeps 455 days at least, ADR-092).
- **To read them:** `GET /api/v1/audit?limit=N&before=ID` (default 100, at most 1000, newest first; `next_before` is the cursor). It names people, so it needs a person with admin or operator; an observer and every service are refused. Or, as a superuser on the Well: `SELECT * FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 20`.
- With `TYRIN_STORE=jsonl` there is no table: the log's lines (id, verdict, note, by, at) are the record, and the route answers 404.
- Each recorded verdict is also one info line in the journal (`event=tyrin.verdict`, with `by` and `auth_method`).

## VEX

`GET /api/v1/vex` answers the advisories report ([Advisories](#advisories-enrichment)) as a CycloneDX 1.6 VEX document; `GET /api/v1/vex.signed` the same bytes in a signed envelope (purpose `tyrin-vex-v1`, the export key); `tyrin vex -advisories FILE [-out FILE]` writes it from a report on disk. All need the report `tyrin enrich` writes; without one the routes answer 404.

- One `vulnerabilities` entry per advisory (OSV's id, aliases as `references`, the summary, `unheaded:kev`), with every pinned component it touches under `affects` and the first fixed version, or "no fix released", in `recommendation`.
- **Every entry is `in_triage`.** The enrichment knows that a pinned version is inside an advisory's affected range. Whether the Kingdom's use is exploitable is a person's assessment, and nowhere to record one exists yet (ADR-113's question 12 is open). A version match alone never becomes "not affected" or "fixed".
- **Component names follow the SBOM** (`sbom/*.json`, `scripts/generate-sbom.sh`): the Go module path with the version's leading `v`, the crate name, the Python package in PyPI's normal form (the SBOM spells `Flask` and `PyYAML` as the requirements file does; normalize to compare). The SBOM writes no Package URL; the VEX adds the standard one (`pkg:golang/...`, `pkg:cargo/...`, `pkg:pypi/...`) as `purl` and `bom-ref`. `unheaded:tyrin-item` is the catalog item.
- The same report gives the same bytes: the serial number is derived from the content. At most 20,000 advisories a document.
- `tyrin verify -key tyrin-export.pub -print vex.signed > vex.cdx.json` checks a signed one and writes the document.

## Who may do what

- Every call needs a login (the browser, through `pkg/bff`), an API key or a service token. There is no open mode: `serve` refuses to start without `AUTH_ENABLED=true`.
- The page shell (`/`, `/app.js`, `/app.css`) holds no data and loads without a login, so it can show the login panel.
- Recording a verdict needs a person with the admin or operator role. A service token is refused even with those roles, and an observer can only read. The recorded author is the authenticated subject.
- `/metrics` is open to a direct caller inside `AUTH_ANONYMOUS_FROM` (the unit ships loopback) that shows a certificate of the deployment CA ([[Service Auth|Service-Auth]], "Client certificates").

## Data

In the Well, database `unheaded_config`, schema `tyrin` (migrations 065 for the roles, 066 for the schema, 075 for the audit table): `component`, `recommendation`, `verdict` (append-only, a trigger refuses UPDATE, DELETE and TRUNCATE), `verdict_audit` ([The audit rows](#the-audit-rows)) and the view `current_verdict`. The schema and tables belong to the NOLOGIN role `tyrin_owner`; the only login is `tyrin_svc`, which may upsert the catalog it ships with and append verdicts, nothing else. No other role is granted anything in the schema: everything else goes through the service. At start the service upserts the catalog and, into an empty table only, the seed verdicts. It does not start on a Well without 075: apply the migration first, then install the binary. A binary from before 075 keeps working after the migration (its verdicts are audited with `auth_method` `unknown`).

`TYRIN_STORE=jsonl` keeps the verdicts in an append-only JSON-lines file (`TYRIN_LOG`) instead, for a host without the Well.

- **A write that failed half-way** (a full disk, a power cut) leaves part of a line at the end of that file. The next write, or the next start, cuts it off; the start says so in the journal with the number of bytes. No verdict that was answered with "saved" ends that way. A line that does not read anywhere else is damage, and the service does not start on it.
- **"It is not known whether the verdict was kept"** is the answer when the disk did not confirm the line, or the Well's answer to the commit was lost. Give the verdict again: one that is there already is not written twice.
- **While the Well is down** Tyrin shows the verdicts it read last. The page says how old they are; `GET /api/v1/state` has `stale`, `verdicts_read_at` and `age_seconds`, the markdown export begins with a line about it, and every such answer has the header `Tyrin-Verdicts-Read-At`. A signed export made then has that time as its `generated_at`.

## Configuration

| Key | Default | Meaning |
|---|---|---|
| `TYRIN_LISTEN` | `:20003` (the unit: `127.0.0.1:20003`) | listen addresses, comma-separated; every one binds or the service does not start |
| `TYRIN_STORE` | `well` | `well` or `jsonl` |
| `TYRIN_LOG` | `/var/lib/unheaded/tyrin/verdicts.jsonl` | the file for `jsonl` |
| `TYRIN_READ_ONLY` | `false` | `true` refuses every verdict |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`; `debug` adds probes, files and every refused verdict (ADR-113 R8). `TYRIN_LOG_LEVEL` is its older name and still read |
| `TYRIN_ADVISORIES` | `/var/lib/unheaded/tyrin/advisories.json` | the enrichment report `serve` shows (written by `tyrin enrich`), also the source of the VEX |
| `TYRIN_EXPORT_KEY_FILE` | `/etc/unheaded/keys/tyrin-export.key` | the ML-DSA private key that signs `/api/v1/export` and `/api/v1/vex.signed`; no file: those two answer 503 |
| `TYRIN_EXPORT_PUBKEY` | `/etc/unheaded/keys/tyrin-export.pub` | for `tyrin check -export` and `tyrin verify`: the public key, when `-export-key` / `-key` is not given |
| `TYRIN_WELL_PASSWORD` | none | `tyrin_svc`'s password; set in the Well by `scripts/well/set-role-passwords.sh` |
| `TYRIN_WELL_USER`, `TYRIN_WELL_DB` | `tyrin_svc`, `unheaded_config` | |
| `TYRIN_WELL_SSLMODE` | `verify-full` | the verdicts gate CI, so the Well's certificate is checked |
| `WELL_HOST`, `WELL_PORT`, `WELL_SSLROOTCERT` | | the Well, as for every service |
| `WELL_MAX_OPEN_CONNS` | 10 (the unit: 2) | its pool; the Well's budget is in `docs/architecture/THE_WELL_OPERATIONS.md` |
| `AUTH_*`, `UNHEADED_TLS_*` | | as for every service ([[Service Auth|Service-Auth]]) |

Host unit `deploy/systemd/unheaded-tyrin.service` (west's drop-in `unheaded-tyrin.service.d/west.conf` adds the docker gateway listener and `AUTH_ANONYMOUS_FROM` for the two scrape networks), account `unheaded-tyrin` (uid 16793), port 20003, host settings in `/etc/unheaded/tyrin.env`.

**Browser sessions.** Tyrin's login is `pkg/bff`. With nothing more in `tyrin.env` a login lasts as long as the issuer's token (15 minutes) and is lost when Tyrin restarts. With `AUTH_SESSION_STORE=well` and `AUTH_SESSION_WELL_PASSWORD` there, a login is a row in the Well's `unheaded_app.bff_sessions` under Tyrin's own session role `bff_tyrin` (migration 076; not `tyrin_svc`, which keeps the verdicts in `unheaded_config` and sees no session): it outlives a restart, ends when idle 30 minutes or 12 hours after the login (`AUTH_SESSION_IDLE`, `AUTH_SESSION_MAX_AGE`), and `unheaded session list|revoke|revoke-all` sees and ends it. While the Well is down nobody logs in and no session is accepted; API keys and service tokens are not affected. `sudo scripts/write-front-session-env.sh tyrin` writes the two keys from `BFF_TYRIN_PASSWORD` in `/etc/unheaded/compose.env` without showing the value; `--off` takes them out with every other `AUTH_SESSION_*` line (Tyrin does not start on a limit without a store) and leaves `WELL_*`, which the verdicts use. The session store is a second pool of 2 connections to the Well beside the service's 2. Every key: [[Service-Auth]], "Server-side sessions". Not on anywhere yet (2026-12-24).

**On west since 2026-12-07 05:25Z** (from `feat/tyrin`, not merged): migrations 065 and 066 applied (pre-batch backup `/srv/backups/unheaded-well/pre-batch-20261207T052410Z`), account from `/etc/sysusers.d/unheaded-tyrin.conf`, certificate from the deployment CA in `/etc/unheaded/tls/tyrin/`, key `/etc/unheaded/keys/tyrin.key`, the issuer serves the audience `tyrin`. **On the LAN since 2026-12-07 17:47Z** (Stevie, ask 32): `TYRIN_LISTEN` in `tyrin.env` names loopback, the docker gateway and the LAN address; 20003 is in `west.nft`'s `LAN_TCP` (that ruleset is not loaded on west yet: the inbound default-deny is an open finding, applied attended only). From the LAN the page shell answers 200 and the API and `/metrics` 401. Prometheus and VictoriaMetrics scrape `host.docker.internal:20003` once the branch is merged (both read the develop checkout's configs); VictoriaMetrics' network was checked to get `/metrics` anonymously. The certificate names `tyrin`, `west` and `localhost`, not the LAN address, as the wiki's and the dashboard's do. Backup of the binary and env before the change: `/var/backups/tyrin-2026-12-07/`. Rollback: `systemctl disable --now unheaded-tyrin`; the schema stays until `DROP SCHEMA tyrin CASCADE` and 065's rollback.

## The dashboard's table

The dashboard's `/verdicts` page reads the register from here with the dashboard's own service token (ADR-163). It can only read: recording a verdict is refused to every service. To switch it on:

1. Tyrin listens on Docker's bridge address too (`TYRIN_LISTEN`), holds `dashboard-backend.pub` in its trust directory, and names the caller: `AUTH_ALLOW_CALLERS=dashboard-backend` in `/etc/unheaded/tyrin.env`. Restart it.
2. In the compose environment: `DASHBOARD_TYRIN_URL=https://tyrin:20003`. The container finds the name `tyrin`, which is the one in the certificate, at the host (`extra_hosts`).
3. Recreate the dashboard.

| Dashboard key | Default | Meaning |
|---|---|---|
| `TYRIN_URL` (compose: `DASHBOARD_TYRIN_URL`) | empty: the page says that Tyrin is not configured | Tyrin's address for the dashboard |
| `TYRIN_TIMEOUT` (compose: `DASHBOARD_TYRIN_TIMEOUT`) | `5s` | for both of its questions together, 100ms to 25s |
| `TYRIN_PAGE_URL` (compose: `DASHBOARD_TYRIN_PAGE_URL`) | port 20003 of the host the browser is on | where each row's link leads |

The dashboard reads at most 4 MiB, 5,000 components and 20,000 findings an answer, and asks for the state without each verdict's history (`GET /api/v1/state?history=none`). When Tyrin refuses the dashboard, the page says so and names the two settings of step 1.

`/#item=<id>` on Tyrin's page opens one component; the table's rows link there.

## Advisories (enrichment)

Each item shows the advisories that touch the version develop pins (Stevie, 2026-12-07, ask 41).

1. **The daily run.** `unheaded-tyrin-enrich.timer` (07:15 +15m, after osv-poller) runs `tyrin enrich` as `unheaded-tyrin`:
   - it refreshes a shallow clone of develop as pushed to GitHub (`/var/lib/unheaded/tyrin/develop`; `TYRIN_ENRICH_REPO` and `TYRIN_ENRICH_BRANCH` in `/etc/unheaded/tyrin-enrich.env`);
   - it reads the clone's exact pins (go.mod, Cargo.lock, requirements files) with `pkg/threatfeed/inventory`;
   - it matches them against osv-poller's copy of OSV and kev-poller's catalog with `pkg/threatfeed/match`, the same code as `vulnmatch`;
   - it writes `/var/lib/unheaded/tyrin/advisories.json`. Each finding carries the catalog item it belongs to; a transitive dependency the catalog does not list is counted but not shown on an item.
   - The unit's only extra access is the groups `unheaded-osv-poller` and `unheaded-kev-poller`, to read those two copies. Nothing in the clone is run.
2. **The page.** `GET /api/v1/advisories` (behind the login, like the rest) serves the report; it is read again only when the file changes. An item with advisories shows each one with its OSV link, the version pinned and the first fixed version (or "no fix released"), and **KEV** when the CVE is in CISA's catalog. There is a "Has advisories" filter and a count in the summary. The line under the title says which commit of develop was scanned and when.
3. **By hand:** `sudo systemctl start unheaded-tyrin-enrich`, or `tyrin enrich -root DIR [-osv-dir DIR] [-kev FILE] [-out FILE] [-commit HASH]`.

What it cannot show: unpushed commits (the clone is GitHub's develop), and ranges it cannot compare (counted as `unchecked`, as `vulnmatch` reports them). A first fixed version can be earlier than the version pinned when an advisory was reintroduced (gorilla/websocket's GO-2026-6278); the OSV link has the ranges.

## In CI

`ci.yml`'s license-check job runs `tyrin check -root .`, warning only (Stevie 2026-12-07, ask 33). CI has no Well and no export yet, so it reads the seed and its log says so. For CI to read the Well's verdicts: commit a signed export and add `-export docs/policy/third-party-verdicts.json -export-key <public key>` to that line. Where CI takes the public key from is not decided: a key committed beside the export can be changed by the same pull request that changes the export. Since 2026-12-07 it passes: the three cut dependencies it found are gone (BurntSushi/toml: `pkg/cargotoml` and timeguru without TOML; goldmark: `pkg/markdown`; tokio-stream: no longer a direct dependency of zhend, though tonic still pulls it in). Making it gate is one line: drop the `||`.

## Not built yet

- Release age in the enrichment (the draft had it; it would need each registry's release dates, another outside source).
- Wotan, Kanban cards and Anamnesis events (ADR-113 phase 3); the signed `audit.tyrin.verdict` event of R8 is one of them.
- A place to record a person's VEX assessment (not affected, with a reason): every VEX entry is `in_triage` until then.
- The other renderings ADR-113 lists from the same source: the CycloneDX component inventory, SPDX, the generated inventory document.
- A gate that blocks: `tyrin check` warns only in CI.
