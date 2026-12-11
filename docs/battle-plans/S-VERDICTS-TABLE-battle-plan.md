<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-VERDICTS-TABLE BATTLE PLAN: 7 Phases, 66 Steps

**Date**: 2026-12-11
**Sprint**: S-VERDICTS-TABLE. ADR-163: the dashboard's `/verdicts` becomes one live table, read from Tyrin, that can be searched, sorted, filtered, linked and exported. Queued fix 3 of 2026-12-11; Erda consulted (ADR-163, E1 to E5).
**Prerequisite**: develop clean; Tyrin running on west; ADR-163's V1 to V3 ruled or taken on its recommendations.
**Target**:
- `/api/v1/verdicts` answers Tyrin's live data, one row per component, or a 503 when Tyrin is down. It never answers a stale file.
- The page is one table: every column sorts (mouse and keyboard); a search; five filters, held in the URL; counts that follow them; a CSV export of the filtered rows that cannot carry a formula.
- Each row links to the item on Tyrin's page.
- No Well change.
**Estimated duration**: 6 to 8 hours, unattended but for V1 to V3.
**Agent strategy**: one coordinator on `feat/verdicts-table` in its own worktree; one fresh reviewer.
**Commit cadence**: at every exit gate and every 5 steps; signed or `--no-gpg-sign`; files by name; never pushed.

## Decisions taken unless Stevie says otherwise

| # | Taken | Why |
|---|---|---|
| V1 | the dashboard links to Tyrin's page for giving a verdict; it does not write | one writer (ADR-113) |
| V2 | advisories stay in Tyrin's daily file | derived, 5 KB, no history asked for (Erda E2) |
| V3 | the table lives on the dashboard's `/verdicts` | he named that page |

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes west · [TEST] written first, seen red

```
R=/home/govan/tmp/unheaded
W=/home/govan/tmp/wt/verdicts-table
S=/home/govan/.local/state/unheaded/verdicts-table
DB=cmd/dashboard-backend
```

---

## PHASE 0: PREFLIGHT (Steps 1-9)

- [ ] **Step 1** [B]: `cd $R && git status --short && mkdir -p $S && git worktree add -b feat/verdicts-table $W develop`
- [ ] **Step 2** [B] ~20m: baseline V-SUITE and V-GATES (S-FLOW-NAMES Appendix B) with `TAG=baseline`.
- [ ] **Step 3** [R] ~15m: `cmd/tyrin/main.go` (routes, `ServiceRoutes`, how `/api/v1/state` and `/api/v1/advisories` are guarded); `cmd/tyrin/internal/verdict/server.go` (`stateResp`); `cmd/tyrin/internal/advisory`; the dashboard's `internal/verdicts`, `internal/server/verdicts.go`, `static/verdicts.html`, `static/js/verdicts.js`; how another dashboard proxy calls a host unit with a service token (the executor proxy of ADR-157, `ZHEN_AGENTD_URL`).
- [ ] **Step 4** [S][B] ~5m: from inside `unheaded-dashboard`, `wget -S --spider https://172.17.0.1:20003/health` with the dev CA. Does the dashboard reach Tyrin, and does the name in Tyrin's certificate match the address used? Write it to `$S/reach.txt`. Also read `unheaded-tyrin`'s `IPAddressAllow` (the containers' 172.28.0.0/16 must be in it).
- [ ] **Step 5** [V]: reached, with the right name. Not reached → Step 6.
- [ ] **Step 6** [D] ~20m: no route or no allow → the URL and the name as a configuration key (`TYRIN_URL`, `TYRIN_TLS_SERVER_NAME`, the pattern of `WOTAN_TLS_SERVER_NAME`). The unit's allow list changes only with Stevie's yes; write the question under "For Stevie" and go on with the code (Phases 1-4 are testable without it).
- [ ] **Step 7** [B] ~5m: one live state answer's size and row count, read by Tyrin's CLI or as root through its loopback, to `$S/state-size.txt`. Expect about 235 rows, under 200 KB.
- [ ] **Step 8** [R]: does Tyrin's page take a link to one item (an anchor or a query)? Write the answer to `$S/deeplink.txt`.
- [ ] **Step 9** [V]: **PHASE 0 EXIT GATE**: `$S/reach.txt`, `state-size.txt` and `deeplink.txt` written.

## PHASE 1: TYRIN (Steps 10-18)

- [ ] **Step 10** [TEST] ~20m: Tyrin's routes test: a service token from `dashboard-backend` (in `AUTH_ALLOW_CALLERS`) may `GET /api/v1/state` and `/api/v1/advisories`, and is refused `POST /api/v1/verdicts/{id}` (403). A caller not listed gets 403 on all three.
- [ ] **Step 11** [B][V]: red where it differs today.
- [ ] **Step 12** [W] ~20m: Tyrin's `ServiceRoutes`: the two GETs accept the listed callers; the POST stays for a logged-in person only. The unit's `AUTH_ALLOW_CALLERS` example (`deploy/systemd/` env example) names `dashboard-backend`.
- [ ] **Step 13** [B][V]: green with `-race`.
- [ ] **Step 14** [TEST][W] ~25m: only if Step 8 said no: Tyrin's page opens one item from `#item=<id>` (a `hashchange` handler, the id checked against the loaded items), with a jstest-style case or its Go test of the static page.
- [ ] **Step 15** [B][V]: green.
- [ ] **Step 16** [B]: gofmt, vet, the gosec and nosec ratchets.
- [ ] **Step 17** [C]: commit.
- [ ] **Step 18** [V]: **PHASE 1 EXIT GATE**.

## PHASE 2: THE DASHBOARD'S API (Steps 19-30)

- [ ] **Step 19** [TEST] ~40m: `$DB/internal/server/verdicts_test.go` against a fake Tyrin (an `httptest` TLS server that checks the service token):
  1. one row per component, joined: recommendation, current verdict (or "undecided"), note, who, when, the count of advisories naming it, audit note;
  2. `generated_at` set;
  3. Tyrin down or 5xx → 503 `{"error":"tyrin not answering"}`, and no row from anywhere else;
  4. a Tyrin answer over 4 MiB → refused (502), never read whole;
  5. a slow Tyrin → the call ends at its timeout (key `TYRIN_TIMEOUT`, default 5 s);
  6. an item Tyrin sends with an unknown verdict → shown as written, counted under "other";
  7. the route keeps its login (ADR-114): no cookie → 401.
- [ ] **Step 20** [B][V]: red.
- [ ] **Step 21** [W] ~60m: `$DB/internal/tyrin`: a client with the service token minter, a TLS config from the deployment CA and a body cap; and the join. The handler uses it. `TYRIN_URL`, `TYRIN_TIMEOUT`, `TYRIN_TLS_SERVER_NAME`, validated at start.
- [ ] **Step 22** [B][V]: green with `-race`.
- [ ] **Step 23** [B][V] ~10m: mutants: the body cap, the 503 path (a mutant that falls back to the old file must go red), the token. `$S/api-mutants.txt`.
- [ ] **Step 24** [W] ~10m: remove `internal/verdicts`'s embedded `inventory.json`, its parser's use at run time and its `-update` test. Keep the parser only if a test or a tool still needs it (grep first). The dated `docs/policy/third-party-inventory-2026-10-29.md` stays.
- [ ] **Step 25** [B][V]: `go build ./... && go test ./$DB/...`; `scripts/check-*` that named the embedded file (grep `inventory.json`) pass or are updated with the reason.
- [ ] **Step 26** [W] ~5m: compose: `TYRIN_URL` (and the name if Step 6 needed it) for `dashboard-backend`, empty by default. Empty means the page says "Tyrin is not configured" (a 503 with that text), not an error loop.
- [ ] **Step 27** [B][V]: the compose gates; `docker compose config` renders.
- [ ] **Step 28** [W] ~10m: `wiki/Service-Dashboard-Backend.md` and `wiki/` Tyrin's page: the read path, the keys, Erda's exit ramps (E2, E3).
- [ ] **Step 29** [C]: commit.
- [ ] **Step 30** [V]: **PHASE 2 EXIT GATE**: Steps 22, 23, 25 and 27 hold.

## PHASE 3: THE TABLE (Steps 31-46)

- [ ] **Step 31** [W] ~15m: `verdicts.html`: one `<table>`, a header per column with a `<button>` and `aria-sort`; a search `<input type="search">` with a `<label>`; five `<select>` filters (verdict, recommendation, tier, section, advisories) with labels; a counts line; an "Export CSV" button; the "Tyrin is not answering" and "not configured" states.
- [ ] **Step 32** [TEST] ~45m: `jstest/verdicts_table.cjs`:
  - every row of a fixture renders, through `textContent` only (a name holding `<img>` shows as text);
  - each header sorts, toggles and sets `aria-sort`; Enter and Space sort;
  - the search matches any text column, case-insensitively;
  - the filters combine; the counts follow them;
  - the filters and the sort round-trip through the URL's query string, and an unknown value in the URL is ignored, not applied;
  - the CSV holds only the filtered rows, quotes per RFC 4180, and prefixes a cell starting with `=`, `+`, `-` or `@` with `'`;
  - the 503 states render their text;
  - each row's link goes to Tyrin's page for that item (`$S/deeplink.txt`).
- [ ] **Step 33** [B][V]: `go test ./$DB/jstest/` red.
- [ ] **Step 34** [W] ~90m: `verdicts.js` rewritten to the test: state `{rows, sort, filters, query}`, one render function, handlers bound once; the CSV as a `Blob` and an object URL; no inline handler or style (the page's CSP).
- [ ] **Step 35** [B][V]: green.
- [ ] **Step 36** [B][V]: `scripts/check-js-lint.sh`.
- [ ] **Step 37** [W] ~15m: CSS with the design tokens: sticky header, the sort arrow by `aria-sort`, focus rings, verdict colours that keep 4.5:1 contrast.
- [ ] **Step 38** [TEST] ~15m: a 2,000-row fixture renders and sorts in under 200 ms in the jstest harness (the exit ramp of E3 is 5,000).
- [ ] **Step 39** [B][V]: green.
- [ ] **Step 40** [R] ~5m: the page's CSP and the dashboard's security headers still hold (`Blob` URLs for the download: does `download` need a `blob:` source? Read the header and test once).
- [ ] **Step 41** [D] ~20m: the CSP blocks the download → build the CSV on the server instead (`GET /api/v1/verdicts.csv` with the same filters, the same prefixing), with its test.
- [ ] **Step 42** [W] ~5m: the page's top line: "Live from Tyrin at <generated_at>. Give a verdict on Tyrin's page (each row's link)."
- [ ] **Step 43** [B][V]: jstest and lint again.
- [ ] **Step 44** [C]: commit.
- [ ] **Step 45** [R]: the nav links to `/verdicts` still work (`auth/nav.js`).
- [ ] **Step 46** [V]: **PHASE 3 EXIT GATE**: Steps 35, 36, 39 and 40 hold.

## PHASE 4: GATES AND REVIEW (Steps 47-54)

- [ ] **Step 47** [B] ~45m: develop in; V-SUITE and V-GATES (`TAG=pre-review`).
- [ ] **Step 48** [V]: nothing new red.
- [ ] **Step 49** [B] ~40m: one fresh reviewer (Appendix B) → `$S/review.md`.
- [ ] **Step 50** [D]: fix medium and above with tests; low under 15 minutes.
- [ ] **Step 51** [B]: a second reviewer if anything was high; the last record ends `VERDICT: ready`.
- [ ] **Step 52** [B] ~45m: `TAG=final` suite and gates.
- [ ] **Step 53** [C]: commit.
- [ ] **Step 54** [V]: **PHASE 4 EXIT GATE**.

## PHASE 5: MERGE (Steps 55-58)

- [ ] **Step 55** [C]: **MERGE** alone: `cd $R && test -z "$(git status --short --untracked-files=no)" && git merge --no-ff -S -q feat/verdicts-table -m 'Merge feat/verdicts-table: the verdicts page is one live table (ADR-163)'`
- [ ] **Step 56** [B] ~45m: a clean detached worktree at develop: suite and gates (`TAG=after-merge`).
- [ ] **Step 57** [V]: nothing new red; red twice → revert the merge, `[STUCK]`.
- [ ] **Step 58** [V]: **PHASE 5 EXIT GATE**: branch and worktrees removed.

## PHASE 6: LIVE (Steps 59-66)

- [ ] **Step 59** [S][LIVE]: `scripts/monitoring/maintenance.sh 30m "S-VERDICTS-TABLE"`.
- [ ] **Step 60** [S][LIVE] ~5m: Tyrin: back up the binary and `/etc/unheaded/tyrin.env`; install the new binary; add `dashboard-backend` to `AUTH_ALLOW_CALLERS` (without printing the file); restart. **Rollback:** both backups, restart.
- [ ] **Step 61** [S][LIVE] ~3m: `TYRIN_URL` (and the name) in `/etc/unheaded/compose.env`, appended unseen.
- [ ] **Step 62** [S][LIVE] ~8m: the dashboard image, as S-FLOW-NAMES Step 85 (rollback tag `:pre-verdicts-table`).
- [ ] **Step 63** [V] ~5m: logged-in `GET /api/v1/verdicts` (the probe user of S-LOOSE-ENDS Appendix D) answers about 235 rows with `generated_at` now. Stop Tyrin for 30 s inside the silence: the answer is the 503, then live again.
- [ ] **Step 64** [STEVIE]: the page: search, sort, filter, a linked view, an export.
- [ ] **Step 65** [W][C]: ADR-163 "Built", the index row, `~/tmp/next.md`, this plan's boxes; commit.
- [ ] **Step 66** [V]: **PLAN EXIT**: `git status --short` shows only `?? demos/doom/`.

---

## APPENDIX A: EMERGENCY PROCEDURES

- **A1. Tyrin refuses after the change.** Restore its binary and env, restart; the dashboard page shows the 503 meanwhile, which is the truth.
- **A2. The dashboard does not start (a bad `TYRIN_*` value).** Remove the line from `compose.env`, recreate; the page says "not configured".

## APPENDIX B: THE REVIEWER'S BRIEF

> You are reviewing code you did not write. Repository `/home/govan/tmp/wt/verdicts-table`, branch `feat/verdicts-table`. Read ADR-163, then `git diff develop...HEAD`. Change nothing in the tree. Try:
> - to read the verdicts without a login, or to write a verdict through the dashboard;
> - to get markup or a spreadsheet formula from Tyrin's data into the page or the CSV;
> - to make the dashboard read an unbounded answer, hang on a slow Tyrin, or fall back to stale data;
> - to apply a filter from the URL that the page does not offer.
>
> Weaken each check in a copy (`go test -overlay` from a scratch directory) and see whether a test goes red. Wrap `go test` in `systemd-run --user --scope -p MemoryMax=6G`; no sudo. Write `/home/govan/.local/state/unheaded/verdicts-table/review.md`: method in five lines; a table `id | severity | file:line | what an attacker does | fix`; the last line exactly `VERDICT: ready` or `VERDICT: not ready`.

---

*S-VERDICTS-TABLE Battle Plan, forged 2026-12-11*
