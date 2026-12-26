<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-113: Third-party verdicts as a Kingdom service ("_____", name TBD)

**Status:** Accepted 2026-12-26, as built (Tyrin). The watchlist stays parked, the CI gate stays warn-only. (Accepted 2026-12-26: Stevie, asked whether records that are built and in use may be marked so after a check, said yes; the check is `triage-2026-12-26.md` of the operator's state directory.) Before: Proposed (pitch, parked under ADR-112). Brainstorm before acceptance; nothing is built. Addenda 2026-10-30: accuracy check, SBOM documentation, daily project + environment checks. Update 2026-11-15: a second draft merged and checked against the repository; wanted in alpha, low priority. 2026-12-11: merged into develop (`1b3ac20e`) and live on west since 2026-12-07 (`unheaded-tyrin`, with the daily enrichment timer). 2026-12-22: the gate's sources, the signed export, the audit table and the VEX output are built on `rc3-tyrin` (status note at the end), not live. Acceptance is Stevie's.
**Date:** 2026-10-30
**Grounded on:** `churn/2026-10-30` at `efa90e18`
**Related:**
- ADR-096 (dependency gate)
- ADR-101 (Well migration ledger)
- ADR-103 (service auth)
- ADR-092 (log pipeline, retention classes)
- ADR-006 (vanilla JS)
- ADR-112 (plan freeze)
- `docs/policy/third-party-inventory-2026-10-29.md`
- `docs/policy/dependency-watch.md`

## The pitch (Stevie, 2026-10-30, verbatim)

> make ADR to port "Unheaded Third-Party Verdicts" artifact to a integrated unheaded service/api/web page - the unheaded repo version should interact with the database/well to mirror these - this means service account and schema scoped to the application.... if other services want that information they must interact with the "_____(NEED TO PICK A NAME WILL DO WHEN WE START ADR)" to retrive info or interact with it - interaction should require API key or authenticated user.....all this should be verbosly logged and auditable if logging level is set to debug. note in ADR to brain storm further - include some claude created recs at this time as a spring board for that discussion using todays session context

## Context

**The policy.** Since 2026-10-29, no new third-party library, tool, application, action or code enters without discussion and Stevie's confirmation. Native first.

**The inventory.** `docs/policy/third-party-inventory-2026-10-29.md` (`f41eaff9`, corrections `648a2501`) lists:
- 216 direct items in nine sections: Go 18, Rust 67, Python 45, CDN browser assets 4, GitHub Actions 23, container images 25, external tools 34, foreign code 5, outside services 9.
- For each item: version, where it is used, the first commit that added it, and whether that commit was assistant co-authored (156 were).

The **Verdict** column (keep / replace with our own / cut) is empty. The generator that built it lives only in scratch (`/tmp/claude-1000/inv.py.keep`).

**The artifact.** "Unheaded Third-Party Verdicts" is a private claude.ai page (`https://claude.ai/artifact/RBRbskJtxgeEvF3UX7XjWx`). It was published 2026-10-29 to collect verdicts.
- Its `verdicts` collection is empty.
- It lives on Anthropic's servers, not in the Kingdom.
- Stevie put it, the inventory and the generator on hold the next day ("why are you publishing artifacts"; transparency is paramount). Deleting it is his call.

This ADR is the on-box replacement.

**What already exists to build on.** Nothing below is new third-party:
- **The Well.** PostgreSQL 16, TLS 1.3 only, loopback. Three databases (`unheaded_app`, `unheaded_ops`, `unheaded_config`), each with a NOLOGIN owner and least-privilege login roles.
  - Migrations go through `cmd/well-migrate` and the ledger (ADR-101); the latest is `043`.
  - Driver: `github.com/lib/pq`, already direct.
  - Today, tables live in `public`, and access is scoped per role, not per schema.
- **Append-only history.** Migration `015` shows the pattern: `audit_events` with a trigger, and UPDATE/DELETE revoked.
- **Auth (ADR-103).**
  - Per-service Ed25519 identities; callers must be in `trust.d` and `AUTH_ALLOW_CALLERS`.
  - Humans use `uhk_` API keys (hashed, Well store, `unheaded-cli apikey`) or OIDC tokens from `unheaded-auth` (19020).
  - RBAC: observer reads; admin, operator or service writes.
  - Browser pages go through a BFF (`pkg/bff`) with an HttpOnly session cookie.
- **Service plumbing.**
  - `pkg/httputil` (`unheaded_http_*` metrics), `pkg/cmdline` (ADR-111), `pkg/ports`, `pkg/uids`.
  - sysusers accounts, unit ceilings (`check-unit-ceilings.sh`).
  - Wotan's signed `audit.` prefix, which has no first-party producer yet.
- **Logs.** zerolog JSON goes to journald, then Vector, then ClickHouse. The `audit` retention class is 455 days (ADR-092).
- **Adjacent gates.**
  - `check-dependency-baseline.sh` refuses additions.
  - `check-sbom-trend.sh` fails on growth.
  - `cmd/depaudit` flags stale modules.
  - `docs/policy/dependency-watch.md` holds keep-decisions for stale modules.

## Requirements taken from the pitch

1. **Port the artifact** to a first-party service with an API and a web page. Its data is mirrored in the Well.
2. **A service account and a schema scoped to this application.** No other role reads or writes the schema directly.
3. **Every other consumer goes through the service.** That covers services, CI, CLI and Zhen.
4. **Every interaction needs an API key or an authenticated user.** Service-to-service calls carry an ADR-103 service token.
5. **Verbose, auditable logging at debug level.**

## Brainstorm (springboard; Claude's recommendations from the 2026-10-30 session; nothing decided)

### R1. Name

The blank stays blank until we start. Candidates, in the Kingdom's Norse register:
- **Forseti**, god of justice and settled disputes: verdicts.
- **Vár**, goddess of oaths and agreements: licences are agreements. Too close to `vor`, the existing search index.
- **Syn**, goddess who refuses entry and denies at trials: it fits the gate role, but collides with TCP SYN in every packet discussion.
- A Gnostic name for "the one who judges what may enter the Pleroma".

Lore decides. Whatever name is chosen also names the uid, the unit, the schema and the binary.

### R2. Where the data lives

- **A schema `<name>` in `unheaded_config`.** Verdicts are desired state (what may be in the tree), not history.
- **Ownership.** The schema is owned by NOLOGIN `<name>_owner`. The only login role is `<name>_svc`, which the service uses. `REVOKE ALL ON SCHEMA <name> FROM PUBLIC`; no grants to `ops_reader`, the retention runner or anyone else.
- **This is the Well's first per-application schema.** It sets a pattern other services could follow later. Decide whether that is wanted (Erda).
- **The alternative** is a separate database `unheaded_<name>`: stronger isolation, but one more backup set and connection pool. Recommend the schema unless isolation needs a separate database.

### R3. Data model (first sketch)

- **`items`**: ecosystem (go, rust, python, cdn, action, image, tool, foreign-code, service), name, where used, first-seen commit, assistant-added flag, first and last seen.
- **`item_versions`**: item, version or pin, commit observed.
- **`verdicts`**: append-only, enforced by trigger as in `015`. Columns:
  - item, verdict (`keep` | `replace-native` | `cut` | `undecided`), rationale;
  - decided_by (the authenticated subject), decided_at;
  - supersedes (the previous verdict id).

  The current verdict is a view over the latest row. A change of mind is a new row, never an edit.
- **`inventory_runs`**: when the inventory was scanned, at which commit, by which generator version, and the row count.

### R4. Feeding the inventory

- Port the scratch generator to Go as a subcommand of the new binary, e.g. `<name> scan --repo .`.
- It reads `go.mod`, the Cargo locks, the requirements files, the workflows, the compose images, the tool list and the CDN references. It uses stdlib only, so it adds no new third party.
- Runs on demand and from CI.
- New items arrive as `undecided`.

### R5. Making verdicts bite

- **CI gate:** fail when a direct item has no `keep` verdict, or has `cut`. This turns the 2026-10-29 policy into a check instead of a promise.
- **CI cannot reach the Well, so it reads a signed export.**
  - The service writes `docs/policy/third-party-verdicts.json`, signed with ML-DSA-65 through `pkg/gungnir`, as heimdall and yggdrasil-evidence already do.
  - The gate verifies the signature, then the content.
- `check-dependency-baseline.sh` and `dependency-watch.md` decisions could fold into this, or reference it. Decide which is canonical.

### R6. API shape

- **Reads:**
  - `GET /api/v1/items` with filters: ecosystem, verdict, assistant-added, undecided;
  - `GET /api/v1/items/{id}` and `/{id}/verdicts` (the history);
  - `GET /api/v1/export` (the signed JSON).
- **Writes:**
  - `POST /api/v1/items/{id}/verdicts`;
  - `POST /api/v1/runs` (the scanner's ingest).
- **Auth:**
  - **No `OpenReads`:** the pitch requires a key or user for every interaction. Only `/health`, `/ready` and `/metrics` stay open, per house convention. Confirm whether `/metrics` should stay open.
  - **RBAC:** verdict writes need **admin**, and only Stevie holds admin. Scanner ingest needs the scanner's service identity. Reads need observer or a listed service.
- **Events:** each verdict publishes a signed `audit.<name>.verdict` event on Wotan. Other services learn without polling, and this is the first producer on the `audit.` prefix.
- **Transport:** CLAUDE.md asks for gRPC-first. Recent services are HTTP with a Wotan publish. Decide.
- **Port and account:**
  - Port **19021** is free next to `unheaded-auth`.
  - Account: the next free uid in `pkg/uids`, as a nologin sysusers account with `MemoryMax` + `GOMEMLIMIT`.

### R7. Web page

- **A dashboard page.** Vanilla JS (ADR-006) behind the existing BFF: the browser never holds a token, and the BFF calls the service with its service token plus the user's identity.
- **No CDN assets.** The inventory itself lists four CDN assets as a problem.
- **The page** is a table with filters, a verdict control per row, a rationale field and the history drawer. Same rows the artifact had.

### R8. Logging and audit

The pitch says "verbose and auditable at debug". Recommendation: split it.
- **Writes are always audited, at every log level.** Each verdict and each ingest goes to a `verdict_audit` table in the schema (append-only), plus an `info` log line and the Wotan `audit.` event.
  - Rationale: compliance controls AU-2 and AU-12 expect a security-relevant change to be recorded whatever the verbosity.
- **Debug adds the read trail:** every request's subject (key id or user `sub`, never the key), route, item ids, result, row count, latency and trace_id.
- **Redaction:** Vector's existing rules already apply, and no secrets ever enter the log.
- **Retention:** audit rows and audit-class logs keep 455 days (ADR-092).
- **Question:** should debug read logging be switchable at runtime (SIGHUP, like Wotan's allowlists) without a restart?

### R9. Threats (BlackMage / MoatGhost first pass)

| Threat | Mitigation |
|---|---|
| Verdict tampering in the DB | Append-only trigger; the service role cannot ALTER or DROP; owner is NOLOGIN |
| Tampering on the way to CI | Signed export, verified in the gate |
| A service quietly reading the table | Schema revoked from PUBLIC; only `<name>_svc` |
| Forged verdicts | Admin-only writes, bound to the OIDC subject, and audited |
| Scanner as a supply-chain input | Stdlib parsers, fuzzed. Lich campaign candidate: hostile `go.mod`, `Cargo.lock`, YAML |
| The web page | BFF cookie, SameSite=Strict, CSP without inline script |

### R10. Migration and cut-over

- The artifact's `verdicts` are empty, so nothing moves from it.
- Seed `items` from the 2026-10-29 inventory doc, then rescan to catch the drift since.
- Once the service is live and Stevie agrees, delete the claude.ai artifact. That closes the transparency concern that put it on hold.

### R11. Compliance mapping (MoatGhost to confirm)

- NIST 800-53 CM-8 (component inventory), SR-3 and SR-5 (supply-chain controls), SA-4 (acquisition), AU-2 and AU-12 (audit).
- CIS Controls 2.1–2.3 (software inventory, authorized software).
- Wire the controls into `compliance/catalog/controls.yaml` when built.

### R12. Scope guard

- This ADR adds **no** third party.
- Under ADR-112 it stays parked. No plan, branch or code until the freeze lifts and the open questions below are answered.

## Addendum (Stevie, 2026-10-30): it is an SBOM, so it must be accurate and thoroughly documented

> Unheaded Third-Party Verdicts is a super cool sbom but we should ensure it is accurate and document it throughly

### Accuracy check, 2026-10-30 (read-only, against `churn/2026-10-30`)

**Reproducible, but incomplete.** Re-running the scratch generator (`/tmp/claude-1000/inv.py.keep`) on today's tree gives the same rows in every section as the 2026-10-29 doc (Rust transitive 428 → 423). That proves the generator agrees with itself. Independent cross-checks show what it misses:

| Section | Doc | Independent check | Gap |
|---|---|---|---|
| Container images | 25 | `image:` in every YAML + `FROM` in every Dockerfile | **4 third-party images missing:** `busybox` (k8s init containers), `haproxytech/kubernetes-ingress`, `ipfire-2.29-core199` and `opnsense-26.1.2` (LXD VM images). First-party images sit in **two registries**: `ghcr.io/stevenrbellis/unheaded/*` (12 refs) and `ghcr.io/unheaded/*` (13). |
| External tools | 34 | install/run patterns (`go run …@`, `cargo install`, `pip install`, `curl … \| sh`) | **At least 8 missing,** because the tool list is curated, so anything not on it is invisible: `bpf-linker`, `cargo-generate`, the rustup installer, `go-licenses` (`go run` in the Makefile), `cargo-license` (Makefile), `git-filter-repo`, the Nix installer, the Pi-hole installer. Several are `curl \| sh`, the riskiest kind of pull. |
| Outside services | 9 | `https://` hosts in non-test code and scripts | **At least 10 package sources missing:** `download.pytorch.org`, `download.docker.com`, `repo.radeon.com`, `deb.frrouting.org` (FRR on west), `apt.vector.dev` / `repositories.timber.io` / `sh.vector.dev`, `get.helm.sh`, `dl.smallstep.com`, `ollama.com`, `nixos.org`, `sh.rustup.rs`, `pypi.org`. |
| Python (direct) | header 45 | unique names | **45 rows, 39 unique packages.** The same package in several requirements files is counted once per file. |
| Go, Rust, GitHub Actions, CDN | 18 / 67 / 23 / 4 | `go.mod`, the Cargo manifests, `uses:` in workflows, script/link URLs | Match. |

**A second, older inventory disagrees with it.** `sbom/SBOM.md` (from `scripts/generate-sbom.sh`) was last generated **2026-03-15**. Every one of its headline numbers is stale or wrong:
- Go: 99 modules / 21 direct (today 149 / 18).
- Rust: 346 (today 423).
- "JavaScript 0", yet four CDN browser assets exist.
- Python 108, which is a `pip freeze` of the whole Zhen venv, not a manifest.

Its JSON files say "SPDX-2.3 compatible", but they are a custom shape, not a validated SPDX document. **Two inventories that disagree is the main accuracy risk.** Fixing one leaves the other wrong.

### Scope: broader than a classic SBOM

A software BOM lists the libraries a build links. This inventory also covers CI actions, container images, build and ops tools, installers, CDN assets, foreign code and outside services. In CycloneDX terms:
- **components** cover libraries, images and foreign code;
- **services** (the SaaSBOM profile) cover outside services and package sources;
- **formulation** (since 1.5) covers how it was built: tools, actions, installers;
- the existing CBOM (`compliance/crypto/cbom.cdx.json`, ADR-105) is the crypto slice of the same model.

That is a strength. Say so in the docs, and do not let the "SBOM" label shrink the scope.

### Accuracy requirements (recommendations, springboard)

1. **One source of truth, many renderings.** The verdicts service's Well schema (R2/R3) holds the inventory. From it, generate:
   - the signed CycloneDX document (components + services + formulation, plus VEX for vulnerability status);
   - an SPDX rendering if wanted;
   - the human doc (`docs/policy/third-party-inventory.md`);
   - the CI export (R5).

   `generate-sbom.sh` and `sbom/SBOM.md` are retired in favour of that, or rebuilt on it. No second hand-run inventory.
2. **Read manifests, not text, wherever one exists:**
   - `go list -m -json all` / `go mod graph`;
   - `cargo metadata` per workspace and `Cargo.lock`;
   - the Python lock files (the CI lock is hash-pinned);
   - parsed compose / k8s / LXD YAML and Dockerfiles;
   - parsed workflow `uses:`.

   Grep stays only for what has no manifest (tools, installers, URLs). There it is a *detector* that fails the gate on anything unknown, never a curated allowlist that silently misses what is not on it.
3. **A completeness gate.** Any new install or run pattern (`go run …@`, `go install`, `cargo install`, `pip install`, `npx`, `curl|sh`, an apt source, an image reference, an outside URL) not in the inventory fails CI. That turns the gaps above into errors instead of surprises.
4. **Identity per item:**
   - a Package URL (purl);
   - the exact version or digest (image `@sha256`, action commit SHA as the trivy-action pin already does);
   - a content hash where one exists;
   - the SPDX license expression (`go-licenses` / cargo metadata already produce them).
5. **Minimum elements met and stated.** NTIA 2021 asks for:
   - supplier, component name, version, other unique identifiers;
   - dependency relationship, SBOM author, timestamp.

   CISA's 2025 update (a draft for comment; comments closed 2025-10-03, final not confirmed) adds component hash, license, tool name and generation context. Meet the draft's set, and record which version of the guidance was met.
6. **Provenance stays.** "First added", by which commit, and whether it was assistant co-authored remain the inventory's distinctive columns. Document the method's limits: pickaxe finds the first diff that adds the name; trailers do not exist before the trailer era.
7. **Drift is explained, not absorbed.** Each regeneration diffs against the last signed inventory. Added, removed or changed rows show in the PR and need a verdict (new → `undecided`, and the third-party gate holds it).
8. **Periodic independent audit.** Repeat checks like the one above (manifest counts versus inventory, an install-pattern sweep, a host sweep) on a schedule. Record each audit in the doc's change log with its result.
9. **Signed and timestamped.** The inventory and its renderings are signed ML-DSA-65 through `pkg/gungnir` and verified in CI (R5), so the published inventory is the one the service produced.

### Documentation requirements ("document it thoroughly")

- **Method:** `docs/policy/third-party-inventory-METHOD.md`:
  - what counts as third party;
  - every section and its source of truth (manifest, parser or detector);
  - field definitions;
  - how first-added and assistant-added are computed, and their limits;
  - how verdicts work;
  - how to regenerate and how to verify the signature;
  - which standards and minimum elements are met;
  - known gaps.
- **Wiki:** a "Third-Party Inventory" page (plain language: what it is, why it exists, how to read a verdict), linked from Home and the sidebar. The existing SBOM wiki page points to it, not to the stale `SBOM.md`.
- **The inventory doc itself:** generated. Header with generation time, commit, tool version, signature reference and coverage statement. A change log at the bottom recording each regeneration and each audit.
- **Adopter-facing** (ties to VISION "Who It Is For"): a short "what your Unheaded install pulls from the internet, and why" page that a shop owner can read. This is the transparency Stevie asked for when the artifact went on hold.

### Daily checks, covering the project *and* the environment (Stevie, 2026-10-30)

> we need to be doing daily SBOM checks as part of this application
>
> we need to know our environment and project

The inventory has two scopes, and the service owns both.

**1. Project:** what the repo declares and pulls (everything above).

**2. Environment:** what is actually installed and running on every host. Today's session alone found five places where the two differ, none of which a repo SBOM would show:
- **apt repo on west:** nginx serves 18888 on all addresses from an old `sites-available/apt-repo`; the repo's hardened `deploy/nginx/unheaded-apt.conf` was never installed.
- **Pi-hole:** Core 6.4.1 / FTL 6.6, behind on published advisories (IOC sweep).
- **east snaps:** `core22` and `snapd` are sideloaded (revision `x1`, 2026-03-19).
- **`lxd-installer` on east:** it installs software when an operator merely types `lxc`.
- **steel-echo containers:** three running in LXD project `unheaded` that plain `lxc list` does not show.

Environment collectors, read-only and first-party, run on each host by the same pattern as `unheaded-compliance-evidence` and Huginn:

| What | Source |
|---|---|
| OS packages | `dpkg-query` (name, version, arch, source), apt sources and their signing keys |
| Snaps | `snap list --all` (revision, publisher, `x` = sideloaded) |
| Python environments | each venv's `pip list --format=json` (the Zhen venv, raft) |
| Containers | running and stopped containers with **image digests** (Docker), LXD instances in **every** project (`/snap/bin/lxc list --all-projects`), with image fingerprints |
| Inside important containers | packages in Pi-hole and similar (`dpkg-query` via `lxc exec`), and app-reported versions (`pihole -v`) |
| Our own binaries | every installed Unheaded binary and unit: path, `--version`, sha256, compared with the signed release / apt repo |
| Third-party binaries outside packages | `/usr/local/bin`, `~/go/bin`, `~/.cargo/bin`, `~/.local/bin`, with hash and version (the stale `gosec` and `golangci-lint` builds found earlier are this kind) |
| Running config vs repo config | the deploy files the repo ships (nginx, nftables, units, haproxy) diffed against what is installed |
| Kernel and firmware | `uname -r`, microcode, and firmware where readable |

**The daily run (recommendation):**
1. **Collect.** Each host collects, signs its snapshot (host key, ML-DSA-65) and ships it to the service. The service rescans the project at the current `develop` head.
2. **Diff.** Against yesterday's signed snapshot, and environment against project:
   - new or removed items;
   - version changes;
   - unknown items, i.e. installed but declared nowhere (each becomes `undecided` and goes to the verdict queue);
   - deployed config that differs from the repo.
3. **Match vulnerabilities.** Every item by purl or version against OSV data and the CISA KEV feed `kev-poller` already pulls. Status is recorded as VEX ("affected / not affected / fixed / under investigation") with a reason, so the same finding is not rediscovered daily.
4. **Report.**
   - Signed daily record into the schema, audited per R8.
   - Wotan `audit.<name>.inventory` event.
   - Alerts only on change: a new unknown item, a KEV match, an unexplained config drift, a sideloaded package. That goes to alert-mailer and a findings-register entry (ADR-098).
   - A plain-language daily line: "nothing changed", or what changed and why it matters.
5. **Gate.** Stays as R5. CI blocks on the project. The environment produces findings, not blocks, so a host is never broken by its own inventory.

**Fit:**
- **Schedule:** the Sentinel daily loop (03:00 UTC) or its own timer.
- **Retention:** daily snapshots in the audit class (455 days, ADR-092).
- **Third party:** collectors are stdlib Go reading the tools already on the hosts (`dpkg-query`, `snap`, `lxc`, `docker`), so none is new.
- **Vulnerability data:** OSV and KEV are outside *data* services. They belong in the "outside services" section of the inventory itself, and the third-party sitting should confirm them.

### Sources (addendum, retrieved 2026-10-30)

- [CISA: 2025 Minimum Elements for an SBOM (draft resource page)](https://www.cisa.gov/resources-tools/resources/2025-minimum-elements-software-bill-materials-sbom) and [the PDF](https://www.cisa.gov/sites/default/files/2025-08/2025_CISA_SBOM_Minimum_Elements.pdf)
- [CMS summary of the CISA draft](https://security.cms.gov/posts/new-cybersecurity-guidance-cisa-software-bill-materials-sbom)
- [CycloneDX specification (releases: 1.6 April 2024, 1.7 October 2025)](https://github.com/CycloneDX/specification/)

## Open questions for the brainstorm

1. Name (R1).
2. Schema in `unheaded_config`, or its own database (R2)? Is per-application schema the new Well pattern?
3. Verdict vocabulary: are `keep` / `replace-native` / `cut` / `undecided` enough? Should a verdict carry a deadline, e.g. "replace by"?
4. Does the CI gate block, or only report, at first (R5)? Which file is canonical: the export, `dependency-watch.md`, or the dependency baseline?
5. gRPC-first or HTTP + Wotan (R6)? Is `/metrics` open or authenticated?
6. Are writes always audited, with debug adding the read trail (R8)? Or everything gated on debug, as the pitch reads literally?
7. Who besides Stevie may write? An operator role for "undecided → proposed" suggestions, with only admin able to decide?
8. Should Zhen and Claude sessions query it through the MCP server (read-only), so agents check verdicts before suggesting a dependency?
9. One source of truth: retire `generate-sbom.sh` / `sbom/SBOM.md`, or rebuild them on the service? CycloneDX as the primary format, SPDX as a rendering, or both first-class?
10. Completeness gate (accuracy R3): block CI on any unknown install pattern, URL or image, from day one or after a report-only period?
11. Environment scope: which hosts and containers first (west, east, Pi-hole, steel-echo)? Is an unknown package on a host a finding (recommended), or only a report line?
12. Vulnerability data: OSV + CISA KEV as the daily match sources (both outside data services, for the third-party sitting)? VEX statements written by whom, Stevie only or operator too?
13. Daily schedule: inside the Sentinel 03:00 loop, or its own timer? And who reads the daily line: email, the dashboard, or both?

## Decision

None yet. Parked under ADR-112.

## Status 2026-11-12: a read-only page, nothing else

Stevie, 2026-11-11: "the 3rd party artifact page was sick - do we have that as a real service/application/site yet?" His answer on 2026-11-12: a dashboard page, `/verdicts`, from the repository's verdict data, behind the dashboard login, in the menu; writes later and admin-only.

Built that day, and only that:

- `GET /api/v1/verdicts` on dashboard-backend and the page `/verdicts` (`cmd/dashboard-backend/static/verdicts.html`, `static/js/verdicts.js`): counts by verdict, one table per section of the inventory, a verdict filter and a text filter. The data needs a login like every other `/api/` read.
- The data is `docs/policy/third-party-inventory-2026-10-29.md`, parsed into `cmd/dashboard-backend/internal/verdicts/inventory.json` and embedded in the binary. A test fails when the two differ (`-update` rewrites the JSON). The Verdict column of that record is empty today, so the page shows 235 rows, all undecided.
- No table in the Well, no service account, no audit trail, no write path: the page cannot change anything, so the rule "no mutable page without the database" is not in play yet. A verdict is given by editing the record in git, as before.

Everything this ADR asks for is still open: the service and its name, the schema and role, who may write, the audit trail, the generator that rebuilds the inventory from the tree (the 2026-10-29 one lived in scratch and is gone), the daily check. The questions above stand.

## Update 2026-11-15: a second draft, checked against the repository

Stevie brought a draft from another session ("Third-Party Ledger", then "Mímir, the Kingdom's dependency ledger"). It is the same service as this ADR, so it is merged here and no new ADR is made. His words, verbatim:

> note i'd like it to be a living intergal part of unheaded just like kanban, wotan, and others

> incoming future far off ADR's - would like them to be rolled into alpha but they are far off low priority post unfreeze

**Standing:** still parked under ADR-112. Wanted in alpha; low priority; nothing is planned or built beyond the read-only page of 2026-11-12.

### What the draft adds

**A trust rubric, stored and versioned.** Every gate must pass for `keep`. A change of rubric scores every item again and shows what moved.

| Gate | Rule |
|---|---|
| G1 Steward | The language or platform team, or two or more independent institutions, or a named team with a record |
| G2 Alive | A release by a person within 24 months |
| G3 Verifiable | Fetched through a checksum log: `sum.golang.org`, `Cargo.lock` hashes, pip `--require-hashes`, images by digest, Actions by commit |
| G4 Native first | Not replaceable by the standard library and our own code in one short ADR |
| G5 Crypto | Never written by us; specialist teams only (G4 waived) |

| Tier | Meaning | Default |
|---|---|---|
| T1 Platform | language, kernel, distribution, database project | keep |
| T2 Consortium or crypto team | a foundation of several organisations, or a specialist team | keep after the gates |
| T3 A team, widely used | named maintainers, many dependents | keep, checked again each year |
| T4 Out | one author, redundant, or one short ADR away | cut or replace |

**What the gate does with each state.** `cut` fails the build. A new item with no verdict fails until it is ruled on. A `keep` that falls below the rubric (older than 24 months, an open KEV entry) raises an alert, not a failure. An enricher that cannot be reached never fails a build; the `cut` check is local and still does.

**Enrichers beyond this ADR's daily match:** the last release date from each registry (`proxy.golang.org`, the crates.io index, PyPI), RUSTSEC, and `govulncheck`; KEV joined from `cmd/kev-poller`, with no second fetcher. Each outbound call has a timeout, a breaker and a cache. First pass: direct dependencies only.

**Roles:** `view`, `decide`, `admin` (this ADR's R6 has observer and admin; question 7 below is the same question).

**A data model in SQL** (a draft for Erda's review; the schema takes the service's name; indexes, retention of `occurrence` and partitioning are not designed). The draft declared `occurrence` before `scan`; the order is corrected here.

```sql
CREATE TABLE <name>.component (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  ecosystem  text NOT NULL CHECK (ecosystem IN
             ('go','rust','python','container','action','tool','browser','foreign','service')),
  name       text NOT NULL,
  UNIQUE (ecosystem, name)
);
CREATE TABLE <name>.scan (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  commit_sha  text NOT NULL,
  started_at  timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz
);
CREATE TABLE <name>.occurrence (           -- where it is used, per scan
  component_id bigint NOT NULL REFERENCES <name>.component(id),
  scan_id      bigint NOT NULL REFERENCES <name>.scan(id),
  version      text,
  path         text NOT NULL,
  first_commit text,
  PRIMARY KEY (component_id, scan_id, path)
);
CREATE TABLE <name>.verdict (              -- append-only; the latest row wins
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  component_id bigint NOT NULL REFERENCES <name>.component(id),
  verdict      text NOT NULL CHECK (verdict IN ('keep','replace','cut')),
  tier         text CHECK (tier IN ('T1','T2','T3','T4')),
  note         text,
  decided_by   text NOT NULL,              -- the authenticated subject
  decided_at   timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE <name>.finding (              -- what the enrichers found
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  component_id bigint NOT NULL REFERENCES <name>.component(id),
  kind         text NOT NULL CHECK (kind IN ('advisory','kev','stale','archived','rubric')),
  ref          text,
  detail       jsonb,
  seen_at      timestamptz NOT NULL DEFAULT now(),
  resolved_at  timestamptz
);
```

**Phases, unscheduled:** 0, seed from the 2026-10-29 record; 1, the collector for direct dependencies and the read-only page (the page exists since 2026-11-12); 1.5, cards and events, so a verdict is tracked work from the start; 2, verdict writes behind the login, with history; 3, the enrichers; 4, the gate; 5, transitive dependencies and our own generator in place of syft and grype.

**Rejected in the draft:** keeping the hosted page; a spreadsheet or markdown inventory; an outside dependency platform; a gate with no page or database (it becomes phase 4); a service outside the Kingdom that does not share the Well, the login and the dashboard.

### "A living, integral part": each tie checked against what exists

The draft asked for its ties to be checked before anything is accepted.

| Tie in the draft | What the repository has today |
|---|---|
| The name "Mímir" | **Taken.** `cmd/tools/mimir` is the config drift sentry, and ADR-043 is "Mímir's Law". The name stays open (R1; Lore decides) |
| The Well as the record, its own schema | Agrees with R2. The draft's other option, SQLite, would be a second store for one service |
| Kanban: a `replace` or `cut` opens a card; the card closes only when the next scan no longer finds the item | kanban-app takes `POST /api/v1/tasks` and `/api/v1/tasks/from-runbook`, and its cards live in the Well. A service can open a card. Closing on a scan result is new logic |
| Wotan: "is X allowed?" readable like other component state | Wotan carries topics; it has no query for a component's state (ADR-142, parked, is where that would come from). Today the answer is a subscription to the signed `audit.<name>.verdict` topic (R6) or a call to the service |
| Anamnesis: every scan, verdict and finding emits an event | No package, command or service is named for Anamnesis; it is protocol vocabulary. The existing trails are Wotan's signed `audit.` prefix and the Well's append-only `audit_events` (R8) |
| Dashboard page next to Compliance, behind the login | `/verdicts` (read only) and `/compliance` exist on dashboard-backend; the login is `unheaded-auth` |
| The gate reads the service | CI cannot reach the Well: it reads the signed export (R5). `scripts/check-dependency-baseline.sh` already fails a new package identity |
| Starts, stops and reports health with the Kingdom | Yes, as a once-per-environment service. ADR-147 then applies: it must have a caller from its first day (the gate), a stated cost, an alert that can fire, and a known limit. ADR-147 decided to remove five services that had none of these |
| The 2026-10-29 record becomes the seed | Agrees with R10 |

### Questions the draft adds

14. Who holds `decide`: Stevie only, or one holder per ecosystem? (With 7.)
15. Must a `keep` at tier T3 carry a written reason?
16. How long are `occurrence` rows kept?
17. Wotan: a subscription now, or wait for a query (ADR-142)?
18. The page: ADR-147 says the interface is not the goal. Does the read-only page of 2026-11-12 stay as it is until writes exist?


## Addendum 2026-12-07: built as Tyrin

Stevie, 2026-12-07: a draft service written with Cowork (his zip, "NEEDS_NAME", working name `ledger`) goes into the Kingdom, reusing what exists; it runs on west behind the login; KEV only through kev-poller, other outside sources off. Lore proposed Forseti (R1's first candidate); Stevie declined it and named it **tyrin**. Branch `feat/tyrin`.

What the draft brought and what changed on the way in:

- **Kept:** the inventory (235 items), the rubric's 235 recommendations, the 39 seed events of the 2026-11-15 audit, the append-only JSONL store, the export, the page, the repo scanner and the CI check (`cmd/tyrin/internal/{verdict,collect}`), the Well store (`wellstore`, one advisory lock so insert order is commit order).
- **Replaced by Kingdom packages:** the draft's own OIDC client, JWT verifier and cookie sessions (about 2,400 lines with tests) by `pkg/auth` and `pkg/bff`; its bearer-token and loopback modes are gone (R2/requirement 4: every call needs an API key or a user); its slog by zerolog; its DSN file by `pkg/database` (`TyrinConfig`, verify-full by default); its flags by `pkg/cmdline` and environment keys; the port 8740 by 20003 (`pkg/ports`).
- **The data (R2 as written):** migrations 065 (roles, in `postgres`) and 066 (schema, in `unheaded_config`, run as the superuser), schema `tyrin` owned by NOLOGIN `tyrin_owner`, the only login `tyrin_svc`, nothing for PUBLIC or any other role. The draft's three SQL files and its own version table fold into these two; its `scan`, `occurrence` and `finding` tables wait for what writes them.
- **Who may write:** a verdict needs a person with admin or operator; a service token is refused even with those roles (a verdict is a decision, not a program's).
- **Not taken:** the enrichers (release age, archived upstreams, OSV, KEV; about 2,200 lines). KEV entries name vendors and products, not packages: joining them to our dependencies needs an advisory source such as OSV, which is off by the same ruling. Open question for Stevie.

Status: built and tested on `feat/tyrin` (the store against a throwaway PostgreSQL 16, including a test that `tyrin_svc` cannot update, delete, truncate, unprotect or create). `tyrin check -root .` on develop fails on three dependencies whose verdict is cut (BurntSushi/toml, goldmark, tokio-stream), so it is not in CI yet.

## Addendum 2026-12-08: a watchlist for packages the Kingdom does not use (parked, off by default)

Stevie, 2026-12-08: "add to tyrin adr/work ability to list and watch other packages too", "if desired", "not default but a potential future add". Nothing here is built. It is written down so the shape is settled when it is wanted.

**What it is.** A list of packages Tyrin watches even though nothing in the repository pins them: a dependency still under review (before Stevie's yes), a tool on a host, a package an adopter cares about. Tyrin shows their advisories beside the catalog's.

**Off by default.** With `TYRIN_WATCHLIST=false` (the default) the routes, the page tab and the enrich step for it do not exist. An empty list costs nothing.

**Shape, when it is built:**
- **An entry** holds:
  - the ecosystem, by OSV's names: Go, crates.io, PyPI, npm, Debian, Ubuntu and so on;
  - the package name, checked against that ecosystem's naming rules;
  - optionally a version or a range (none means every advisory);
  - a reason;
  - who added it and when.
- **Where it lives:** watch and unwatch are append-only events in Tyrin's store (JSONL or the Well), like verdicts. Only a person with admin or operator writes them; a service token is refused. At most 500 entries.
- **Interfaces** (CLI and API, the Gauntlets Law):
  - `tyrin watch add|list|remove`;
  - `GET`, `POST` and `DELETE /api/v1/watch`;
  - a "Watched" tab on the page.
- **Matching:** `tyrin enrich` matches entries against the local OSV copy and KEV (through OSV aliases), as it does for pins. The watchlist never leaves west.
  - An ecosystem the copy lacks is a config change to osv-poller (`OSV_ECOSYSTEMS`; today Go, crates.io and PyPI). Its dumps are larger, so add only what an entry needs.
  - An entry in an ecosystem that isn't fetched shows "not fetched", not "no advisories".
- **Watching:** an advisory new since the last run goes into the daily digest (one digest mail a day), never a mail of its own. Metric `unheaded_tyrin_watched_advisories`.
- **When a watched package becomes a dependency,** the scanner finds its pin and the entry shows "now pinned", so the two views never disagree.

## Status 2026-12-22: the gate's sources, the signed export, the audit table, VEX

Stevie, 2026-12-22: build the half of this ADR that was decided and never built. A comb of the ADR against the code found four things. They are built on branch `rc3-tyrin`; nothing is on a host. The gate still warns only: no enforce switch was added or changed.

| Decided here | Built as | Where |
|---|---|---|
| R5: the gate reads the service's verdicts; CI, which cannot reach the Well, reads a signed export | `tyrin check` reads, in order: `-log`, a signed export (`-export`, signature first, then content), the Well with the service's own login, the seed in the binary. It names the source on stderr, and the reason when it fell back to the seed. An export that is there and does not verify fails the gate | `cmd/tyrin/source.go`, `wellstore.ReadCurrent` |
| R5, R6: `GET /api/v1/export`, the signed JSON; accuracy requirement 9 | The verdict set in an envelope, sealed by `pkg/gungnir` (an evidence seal, purpose `tyrin-verdicts-v1`); `tyrin verify` checks one. The key is a file on the host (`TYRIN_EXPORT_KEY_FILE`); no route serves a key | `cmd/tyrin/internal/signed`, `internal/verdict/export.go`, `server.go` |
| R8: writes are always audited, in a `verdict_audit` table in the schema, append-only | Migration 075: one row per verdict row, written by a trigger in the verdict's transaction, with the Well's clock, the authenticated subject, how the login was proved and its roles, and the database login. `GET /api/v1/audit` for a person with admin or operator | `db/migrations/075_config_tyrin_verdict_audit.sql`, `scripts/well/test-tyrin-audit.sh`, `internal/wellstore` |
| Accuracy requirement 1 and the daily run's step 3: VEX for vulnerability status | `GET /api/v1/vex`, `/api/v1/vex.signed` and `tyrin vex`: the advisories report as CycloneDX 1.6 VEX, components named as `sbom/*.json` names them | `cmd/tyrin/internal/vex` |

Where the build departs from the wording above, and why:

- **ML-DSA-87, not ML-DSA-65.** R5 and requirement 9 say ML-DSA-65 through `pkg/gungnir`. Since ADR-159 a key made now is ML-DSA-87, and `pkg/gungnir` signs with whichever the key is. An ML-DSA-65 key still works until the crypto policy's `accept_mldsa65_until`.
- **The audit row is the database's, not the service's.** R8 has the service write it. A trigger writes it instead: a binary from before 075, or `psql` by hand, is audited too, and `tyrin_svc` needs no right to write the table: it cannot add a row without a verdict, change one or remove one. It can record a verdict under any name: the actor, the method and the roles are the service's word, so whoever holds its login can put another's name there. The time, the database login and the verdict before are the database's. The settings that carry the login's method and roles follow 019's `well.change_reason`.
- **The export carries no author and no note.** R5 puts the file in the repository, which is public. The gate needs the item and its verdict; who and why stay in the store and the audit table.
- **The gate may read the Well directly.** Requirement 3 sends every other consumer through the service. `tyrin check` is the service's own binary with the service's own login (`tyrin_svc`), reading one view; no other role gained a grant. Everything else, CI included, reads the signed export.
- **Every VEX entry is `in_triage`.** The daily run's step 3 wants affected, not affected, fixed or under investigation, with a reason. A version match gives only the last. Recording a person's assessment needs a write path and a table, and question 12 (who writes VEX statements) is open.

Still open from this ADR, unchanged by this note: the signed `audit.tyrin.verdict` event on Wotan (R6, R8); `GET /api/v1/items` and `POST /api/v1/runs` (R6) with the `scan`, `occurrence` and `finding` tables; the CycloneDX component inventory, SPDX and the generated inventory document (accuracy requirement 1); the completeness gate (3); the environment collectors and the daily diff; the method document; the watchlist (2026-12-08). New questions:

19. Where does CI take the export's public key from? A key committed beside the export can be changed by the same pull request that changes the export.
20. An older export still verifies. Should the gate refuse one older than some age, or one whose sequence number went backwards?
21. Audit rows are never removed. Is 455 days (ADR-092) a floor, as built, or should rows past it go?
