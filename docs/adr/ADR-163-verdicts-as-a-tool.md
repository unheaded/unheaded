<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-163: Third-party verdicts as a tool: one live table, searched, sorted and filtered

**Status:** Accepted 2026-12-15 (Stevie: go, on the recommendations). Built under `docs/battle-plans/S-VERDICTS-TABLE-battle-plan.md`, merged (`bdaada396`) and live on west 2026-12-16; see "Built".
**Date:** 2026-12-11
**Grounded on:** `develop` at `444cc28b`; the Well's `tyrin` schema and Tyrin's files on west, read only, 2026-12-11; Erda's consultation of the same day (below).
**Related:** ADR-113 (Tyrin, the verdicts register), ADR-114 (logins), ADR-103 (service tokens), ADR-161 (the sortable table pattern).

## The ask (Stevie, 2026-12-11)

> Third-party verdicts: it should be an interactive tool, not a display. All of the data should populate a table that can be searched, sorted and filtered. Consult the DBA skill (`unheaded-erda`) when writing this battle plan, for where the inventory lives and how it is queried.

## Context: what is true today

- **The dashboard's `/verdicts`** (`static/verdicts.html`, `static/js/verdicts.js`, `internal/verdicts`) shows an **embedded JSON snapshot** of `docs/policy/third-party-inventory-2026-10-29.md`. It renders one table per section, with a verdict filter and a text filter, and no sorting. It never writes; its header says "a verdict is given in the record, in git".
- **The live register is Tyrin's** (ADR-113, host unit, `unheaded-tyrin`, merged `1b3ac20e`, live since 2026-12-07). It lives in the Well, `unheaded_config`, schema `tyrin`:
  - `component`: 235 rows;
  - `recommendation`: 235 rows;
  - `verdict`: append-only, 39 rows, with the view `current_verdict`;
  - 256 kB in all.
- Tyrin's own page (port 20003) shows them and takes verdicts from a logged-in admin or operator (`POST /api/v1/verdicts/{id}`). Its `GET /api/v1/state` returns the items, recommendations, current verdicts and counts.
- **Advisories** come from the daily `tyrin-enrich` oneshot into `/var/lib/unheaded/tyrin/advisories.json` (5 KB: scan time, commit, OSV, components, unchecked), served at `GET /api/v1/advisories`.
- So the dashboard shows a six-week-old snapshot of what Tyrin holds live.

## Erda's consultation (2026-12-11)

| # | Question | Recommendation | Why |
|---|---|---|---|
| E1 | Where the table reads from | Tyrin's `/api/v1/state` and `/api/v1/advisories`, called by dashboard-backend with its service token (ADR-103). No new Well role. The embedded snapshot retires | One owner per schema (Law 7): `tyrin_svc` is the schema's one reader and writer, and Tyrin already does the join. A second reader adds a role and grants to own, for no gain |
| E2 | Advisories into the Well | No: the file stays | Derived and rebuildable each day; 5 KB; no history asked for. Exit ramp: if history is wanted, one append-only `tyrin.advisory_scan` row a day (JSONB), dropped after 400 days |
| E3 | Search, sort and filter | In the browser, over the whole set | About 235 rows in one answer of under 200 KB; nothing to index. Exit ramp: over 5,000 rows or a 1 MB answer, move to the server with `pg_trgm` on `name` |
| E4 | Indexes | None new | `verdict_component_id (component_id, id)` serves `current_verdict` |
| E5 | Migration | None | No schema change |

## Proposed shape

1. **`GET /api/v1/verdicts`** on the dashboard becomes a proxy. It calls Tyrin's state and advisories with its service token, joins them per component into one row (`id`, section, name, tier, recommendation, current verdict, note, who, when, advisories count, audit note), and answers with a `generated_at`.
   - Tyrin down → a 503 that the page shows as "Tyrin is not answering". The dashboard never falls back to a stale file.
   - Tyrin lists `dashboard-backend` in its `AUTH_ALLOW_CALLERS`, for GET only.
2. **The page is one table.**
   - Every column sorts by mouse and keyboard (the pattern of ADR-161).
   - A search box matches every text column, case-insensitive.
   - Filters by verdict (with "undecided"), recommendation, tier, section and "has advisories". They combine, and the URL's query string holds them, so a filtered view can be linked.
   - The counts follow the filters.
   - "Export CSV" downloads the filtered rows, built in the browser.
   - `textContent` only.
3. **Verdicts are given where they are kept** (V1 A): each row links to the item on Tyrin's page, and the dashboard page states it. The dashboard does not write.
4. **`internal/verdicts`'s embedded snapshot** and its `-update` test go. The dated inventory file under `docs/policy/` stays as written: a dated record.

## Decisions for Stevie

| # | Question | Options | Recommendation |
|---|---|---|---|
| V1 | Giving a verdict from the dashboard's table | (A) a link to Tyrin's page, which already takes verdicts with a login; (B) the dashboard proxies the POST too | **A.** One writer (ADR-113). B adds a second write path to secure, for one click saved |
| V2 | Advisories history | (A) no, the daily file (E2); (B) a dated row a day in the Well | **A**, until he wants to see how advisories changed over time |
| V3 | Where the table lives | (A) the dashboard's `/verdicts`, live; (B) only Tyrin's page, and `/verdicts` redirects there | **A.** He named the dashboard page; Tyrin's page keeps its own view |

## Security

- No new Well role, grant or table (Law 7 holds).
- One new service-to-service read (dashboard-backend → Tyrin, GET only), behind both sides' auth.
- The page stays behind its login (ADR-114).
- Everything from Tyrin is rendered as text. The CSV is built from text values; a cell that starts with `=`, `+`, `-` or `@` is prefixed with `'`, so a spreadsheet does not run it as a formula.

## Depends on, unblocks

Depends on Tyrin running (it is, since 2026-12-07).

## Built (S-VERDICTS-TABLE, 2026-12-15 and 16)

As proposed, with these additions from two reviews (19 findings, none high):

- **What is built from Tyrin's answer is bounded**, not its size alone: 5,000 components, each id once, 20,000 findings. A small answer with one id 4,000 times became 103 MiB before.
- **No report is not "nothing found":** until the first advisory report neither the filter nor the CSV says that a component has none.
- **Tyrin refusing the dashboard has its own sentence**, which names the settings to look at.
- **The state is read without each verdict's history** (`?history=none`), which only grows.
- **The frozen `inventory.json` and its package are gone** from the dashboard.

**Live on west, 2026-12-16 20:11Z:** 235 components, 32 with a verdict, 5 with advisories, in 58 ms; 401 without a login.

**Open:** a row's link loses its `#item=` over the redirect (code) login, which is not switched on; the fix belongs in the login script that every front shares (`pkg/bff/static/auth.js`).

**Closed 2026-12-22 (S-ROLL-CALL):** in code mode `auth.js` adds the page's fragment to the return path it asks the front for, when the fragment is a plain item link (`#` and up to 200 of `A-Z a-z 0-9 . _ ~ : @ = % / -`); the front's `safeReturn` already kept one. Not rolled out by itself: it goes with each front's next image.
