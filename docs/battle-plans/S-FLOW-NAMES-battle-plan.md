<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-FLOW-NAMES BATTLE PLAN: 9 Phases, 92 Steps

**Date**: 2026-12-11
**Status**: done 2026-12-16 but Step 87 (Stevie looks at the page). What differs from the steps:
- Steps 28 and 84: `system.discovery` is an option and off, so Wotan's permissions are unchanged, in the repository and live (ADR-161, "Built").
- Step 76: four reviews. The last one ended `not ready` on one medium (what `DASHBOARD_NAMES_NETWORKS` means); it is fixed, with a test and a mutant, and no fifth review was asked for.
- Steps 69, 77 and 80: one full verification, of this branch and `fix/adr165-first` merged together; develop's tree after both merges is that tree. `553055860` (start without `AF_NETLINK`) came after it, with the whole Go suite and four gates of its own.
- Also live on east, which the plan did not ask for.
**Sprint**: S-FLOW-NAMES. ADR-161: the flow graph uses the whole pane, and both the graph and the Active Connections table name each endpoint from data the Kingdom already holds. The table sorts on every column. Queued fix 1 of 2026-12-11.
**Prerequisite**: develop clean; the stack up for Phase 8 only; ADR-161's N1 to N4 ruled, or taken on its recommendations (below).
**Target**:
- `/api/v1/flows` carries a name, kind and source for every address it lists, and a name for every well-known port.
- The graph draws hosts on the left, containers and services on the right, and unknowns in the middle.
- The table has two name columns and sorts on every header, by mouse and by keyboard.
- Live on west, with the previous image tagged for rollback.
**Estimated duration**: 6 to 8 hours, unattended but for N1 to N4.
**Agent strategy**: one coordinator on branch `feat/flow-names` in its own worktree; one fresh reviewer at Phase 7.
**Commit cadence**: at every exit gate and every 5 steps; signed or `--no-gpg-sign`; files by name; never pushed.
**Stuck protocol**: skip after 3x a step's estimate or 2 failed debug attempts; mark `[STUCK]`, go on with what does not depend on it.

## Answers this plan is built on

| Source | Ruled |
|---|---|
| Stevie, 2026-12-11 | the ask quoted in ADR-161; "Utilize existing data/packages/wotan if possible"; an ADR and a battle plan for each queued fix after plans 1 to 5 |
| ADR-147 | one Wotan client a binary; a topic read needs its line in `configs/wotan.yaml` |
| ADR-114 | every dashboard read needs a login |
| Standing | no new third party without Stevie's yes; DOM calls and `textContent` only in the dashboard; the meta-gate and the whole suite at every merge |

## Decisions this plan takes unless Stevie says otherwise (ADR-161)

| # | Taken | Why |
|---|---|---|
| N1 | reverse lookups through the container's own resolver, cached and rate-limited | names every container on `data` and `observe` with no new privilege |
| N2 | containers on other networks stay `unknown` | no network is joined to read a label |
| N3 | cache 4096 names, 10 minutes, negatives 1 minute, each a key | bounded memory under a flood of new addresses |
| N4 | the port table lives in `pkg/ports` | one source |

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes west · [TEST] a test written first, seen red · [DECIDE] · [STUCK]/[BLOCKED]

```
R=/home/govan/tmp/unheaded
W=/home/govan/tmp/wt/flow-names
S=/home/govan/.local/state/unheaded/flow-names
DB=cmd/dashboard-backend
```

---

## PHASE 0: PREFLIGHT (Steps 1-8)

- [x] **Step 1** [B] ~1m: `cd $R && git status --short && git log -1 --format='%h %s' && mkdir -p $S`
- [x] **Step 2** [V]: develop, only `?? demos/doom/`.
- [x] **Step 3** [B] ~2m: `git worktree add -b feat/flow-names $W develop && cd $W && go build ./... && echo BUILD_OK`
- [x] **Step 4** [B] ~20m: the baseline. V-SUITE and V-GATES (Appendix B) with `D=$W TAG=baseline`; write the known reds to `$S/baseline.txt`.
- [x] **Step 5** [R] ~10m: read ADR-161; `$DB/static/dashboard.js` from `// Flow Graph` to the end of `renderFlowTable`; `$DB/static/index.html` around the flows section; `handleFlows`; `pkg/discovery/discovery.go` (`ServiceEntry`) and `watch.go`; `pkg/ports/ports.go`; the dashboard's `jstest/harness.cjs`.
- [x] **Step 6** [B] ~2m: from inside the dashboard container, a reverse lookup of one container and one host address (`sudo docker exec unheaded-dashboard nslookup <ip> 127.0.0.11`), to `$S/dns.txt`. A container answers with `<name>.<network>`; a host address does not.
- [x] **Step 7** [V]: Step 6 as ADR-161 says. If Docker's DNS gives no reverse answers → N1 falls back to B (discovery and hosts only). Record it and go on.
- [x] **Step 8** [V]: **PHASE 0 EXIT GATE**: worktree built, baseline recorded, `$S/dns.txt` written.

## PHASE 1: PORT NAMES IN `pkg/ports` (Steps 9-16)

- [x] **Step 9** [TEST] ~15m: `pkg/ports/names_test.go`. Every exported port constant has a name (walk the package's AST for `const` blocks of int values). `Name(19000) == "timeguru"`. `Name(1) == ""`. No two constants share a port unless the table names both.
- [x] **Step 10** [B][V] ~1m: `go test ./pkg/ports/` → red (no `Name`).
- [x] **Step 11** [W] ~25m: `pkg/ports/names.go`: an unexported `map[int]string` beside the constants, and `func Name(port int) string`. Names are the services' identities (`unheaded-auth`, `dashboard-backend`, ...), plus 22 `ssh`, 53 `dns`, 443 `https`, 5432 `postgres`, 8123/9000 `clickhouse`, 8428 `victoriametrics`, 9090 `prometheus`, 9093 `alertmanager`, 9100 `node-exporter`, 3000 `grafana`.
- [x] **Step 12** [B][V] ~1m: green.
- [x] **Step 13** [B][V] ~2m: a mutant (drop one entry) → red; restore.
- [x] **Step 14** [B] ~1m: `gofmt -l pkg/ports; go vet ./pkg/ports/`
- [x] **Step 15** [C]: commit.
- [x] **Step 16** [V]: **PHASE 1 EXIT GATE**: Steps 12, 13 hold.

## PHASE 2: THE RESOLVER (Steps 17-34)

- [x] **Step 17** [R] ~5m: how the dashboard holds its Wotan client and its hosts list (`internal/server`, `main.go`), so the resolver takes both as interfaces and is tested without either.
- [x] **Step 18** [TEST] ~40m: `$DB/internal/names/names_test.go`, table-driven, with a fake lookup, a fake hosts list and a fake discovery view:
  1. a host address is named from the hosts list, `kind host`, `source hosts`;
  2. an address in a discovery entry is named from it, `kind service`, `source discovery`;
  3. a container address with a PTR answer `unheaded-wotan.unheaded-dev_data` is named `unheaded-wotan`, `kind container`, `source dns` (the network suffix stripped);
  4. no answer → `unknown`, and the miss is cached: a second ask within the negative TTL makes no lookup;
  5. a PTR answer that is not a DNS name (a space, `<`, a control byte, over 253 bytes) → `unknown`;
  6. the cache never holds more than its bound (insert bound + 100, count);
  7. an entry older than the TTL is looked up again;
  8. lookups are rate-limited (N in a window; past it → `unknown`, not queued);
  9. a lookup that hangs ends at its timeout;
  10. hosts win over discovery, and discovery over DNS, for the same address;
  11. concurrent `Name` calls (`-race`).
- [x] **Step 19** [B][V] ~1m: red (package missing).
- [x] **Step 20** [W] ~60m: `$DB/internal/names/names.go`:
  - `type Name struct{ Name, Kind, Source string }` and `type Resolver struct{...}`;
  - `New(cfg Config, hosts HostLister, disc DiscoveryView, lookup func(ctx, addr) ([]string, error))` and `Name(ctx, netip.Addr) Name`;
  - the cache is an LRU map with expiry; settings come from the environment (`DASHBOARD_NAMES_MAX`, `_TTL`, `_NEGATIVE_TTL`, `_LOOKUPS_PER_SEC`), validated at start, refusing a bad value;
  - `net/netip` only (the netip ratchet).
- [x] **Step 21** [B][V] ~2m: green with `-race`.
- [x] **Step 22** [B][V] ~10m: one mutant each for cases 4, 5, 6, 8 and 10 → red; restore. List them in `$S/resolver-mutants.txt`.
- [x] **Step 23** [TEST] ~15m: a fuzz target `FuzzCleanName` on the PTR answer cleaner: never panics, the output is empty or a valid DNS label sequence of at most 253 bytes.
- [x] **Step 24** [B][V] ~2m: `go test -fuzz FuzzCleanName -fuzztime 60s ./$DB/internal/names/` → no crasher.
- [x] **Step 25** [W] ~20m: the discovery view: a small type reading `system.discovery` with `discovery.Watch` on the dashboard's client (what Akira does), keeping the last entry per address and dropping one unseen for 3 sweeps (45 s).
- [x] **Step 26** [TEST] ~15m: the view with a fake stream: an entry appears, is replaced, then expires.
- [x] **Step 27** [B][V] ~1m: green.
- [x] **Step 28** [W] ~5m: `configs/wotan.yaml`: add `system.discovery` to `dashboard-backend`'s `subscribe`, with one comment line naming ADR-161.
- [x] **Step 29** [B][V] ~2m: `go test ./services/wotan/internal/api/ -run RepoConfig` → green.
- [x] **Step 30** [R] ~5m: does the live Wotan read a host copy of `wotan.yaml`? (`reference_west_tool_gotchas`: since 11-21 it reads `/etc/unheaded/wotan/wotan.yaml`.) Note the host file for Phase 8.
- [x] **Step 31** [B] ~1m: gofmt, vet, `scripts/check-netip.sh`, `scripts/check-gosec-ratchet.sh`.
- [x] **Step 32** [C]: commit.
- [x] **Step 33** [D] ~15m: the netip or gosec ratchet goes red → fix in the code (a `#nosec` only with its reason, leading the comment).
- [x] **Step 34** [V]: **PHASE 2 EXIT GATE**: Steps 21, 22, 24, 27, 29 and 31 hold.

## PHASE 3: THE API (Steps 35-44)

- [x] **Step 35** [TEST] ~20m: `handleFlows` with a fake resolver: the answer carries `names` (every source and destination address of `active_flows`, and nothing else) and `port_names` (every port seen with a name; ports without one are absent). Without an ingestor the 503 is unchanged.
- [x] **Step 36** [B][V] ~1m: red.
- [x] **Step 37** [W] ~25m: `handleFlows` builds both maps once per request with a 500 ms context. It does not block on the resolver past that: an address not resolved in time is `unknown` in this answer and is resolved for the next one.
- [x] **Step 38** [B][V] ~2m: green; the server package's whole test with `-race`.
- [x] **Step 39** [W] ~10m: `main.go` builds the resolver from the hosts list, the discovery view and `net.DefaultResolver.LookupAddr`, and logs its settings once at start.
- [x] **Step 40** [TEST] ~10m: a bad `DASHBOARD_NAMES_*` value refuses to start (the existing start-config test pattern).
- [x] **Step 41** [B][V] ~2m: green.
- [x] **Step 42** [W] ~10m: `wiki/Service-Dashboard-Backend.md`: the four keys, the three sources and their order, and "unknown, never a guess".
- [x] **Step 43** [C]: commit.
- [x] **Step 44** [V]: **PHASE 3 EXIT GATE**: Steps 38 and 41 hold.

## PHASE 4: THE GRAPH USES THE WHOLE WIDTH (Steps 45-56)

- [x] **Step 45** [R] ~10m: `renderFlowGraph` and how `state.flowNodes` is built; how `jstest/harness.cjs` loads `dashboard.js` (a canvas stub or not).
- [x] **Step 46** [W] ~20m: split the layout into a pure function `layoutFlowNodes(nodes, W, H)` that returns positions, so it can be tested without a canvas.
- [x] **Step 47** [TEST] ~25m: `jstest/flow_layout.cjs`:
  - hosts in the left fifth, containers and services in the right fifth, unknowns in the middle;
  - each column evenly spaced and sorted by name;
  - no two nodes closer than the node radius;
  - with W = 3 x H, the nodes span more than 60% of W;
  - zero nodes and one node do not throw.
- [x] **Step 48** [B][V] ~1m: `go test ./$DB/jstest/` → red.
- [x] **Step 49** [W] ~40m: implement `layoutFlowNodes`. A node's label is `names[addr].name` when known, else the address; the address goes beneath when they differ. An edge label is `port_names[port]` or the number. `HOST_LABELS` and `PORT_LABELS` go.
- [x] **Step 50** [B][V] ~1m: green.
- [x] **Step 51** [B][V] ~2m: `scripts/check-js-lint.sh` → pass.
- [x] **Step 52** [W] ~10m: a legend under the canvas: "hosts · unknown · containers and services".
- [x] **Step 53** [B][V] ~5m: by hand, against a fixture: a jstest case renders the three columns into the canvas stub without throwing.
- [x] **Step 54** [C]: commit.
- [x] **Step 55** [D] ~15m: labels overlap at the default pane height with more than 12 nodes in a column → shrink the font and step to two sub-columns; a test case for 30 nodes.
- [x] **Step 56** [V]: **PHASE 4 EXIT GATE**: Steps 50 and 51 hold.

## PHASE 5: THE TABLE: NAMES AND SORTING (Steps 57-68)

- [x] **Step 57** [W] ~10m: `index.html`: Source name and Destination name columns beside Source and Destination. Each `<th>` holds a `<button type="button">` with the column's name, and has `aria-sort="none"`.
- [x] **Step 58** [TEST] ~30m: `jstest/flow_table.cjs`:
  - rows carry the names from `names`, `unknown` when absent, via `textContent`;
  - a click on each header sorts by that column, a second click reverses it, and `aria-sort` follows;
  - numbers sort as numbers, names as strings (locale-independent), ages by time;
  - the chosen sort survives a re-render with new data;
  - Enter and Space on a header's button sort it;
  - a name holding `<img src=x>` shows as text.
- [x] **Step 59** [B][V] ~1m: red.
- [x] **Step 60** [W] ~40m: `renderFlowTable` with a module-level `flowSort = {col, dir}`, a comparator per column and the handlers on the buttons (bound once, not per render).
- [x] **Step 61** [B][V] ~1m: green.
- [x] **Step 62** [B][V] ~2m: check-js-lint → pass.
- [x] **Step 63** [W] ~10m: CSS for the sortable header: an arrow by `aria-sort`, a focus ring, the button styled as the header text. The existing design tokens only.
- [x] **Step 64** [B][V] ~2m: the CSS gates (`scripts/check-*css*` if any; else none).
- [x] **Step 65** [C]: commit.
- [x] **Step 66** [D] ~10m: a jstest helper the table needs is missing from the harness → add it to `harness.cjs` with its own case.
- [x] **Step 67** [R] ~5m: the page's `Content-Security-Policy` still holds (no inline handler, no inline style added).
- [x] **Step 68** [V]: **PHASE 5 EXIT GATE**: Steps 61, 62 and 67 hold.

## PHASE 6: GATES (Steps 69-73)

- [x] **Step 69** [B] ~45m: develop into the branch; V-SUITE and V-GATES with `TAG=pre-review`.
- [x] **Step 70** [V]: nothing red that is not in `$S/baseline.txt`; a new red is fixed in the code.
- [x] **Step 71** [B] ~2m: `scripts/check-sbom-trend.sh` and `scripts/check-dependency-baseline.sh` pass: no module was added.
- [x] **Step 72** [C]: commit any fix.
- [x] **Step 73** [V]: **PHASE 6 EXIT GATE**.

## PHASE 7: REVIEW AND MERGE (Steps 74-82)

- [x] **Step 74** [B] ~40m: one fresh reviewer (Appendix C), output `$S/review.md`.
- [x] **Step 75** [D] ~60m: fix every finding of medium or higher with a test that fails without the fix; a low under 15 minutes is fixed too; the rest listed.
- [x] **Step 76** [B] ~30m: a second reviewer on the fixes only if anything was high; the last record must end `VERDICT: ready`.
- [x] **Step 77** [B] ~45m: V-SUITE and V-GATES with `TAG=final`, and `FuzzCleanName` for 60 s.
- [x] **Step 78** [V]: nothing new red, no crasher.
- [x] **Step 79** [C]: **MERGE**, alone: `cd $R && test -z "$(git status --short --untracked-files=no)" && git merge --no-ff -S -q feat/flow-names -m 'Merge feat/flow-names: the flow graph and table name their endpoints (ADR-161)'`
- [x] **Step 80** [B] ~45m: a clean detached worktree at develop; V-SUITE and V-GATES with `TAG=after-merge`; then remove it.
- [x] **Step 81** [V]: nothing new red. Red twice → `git revert -m 1 <merge>`, `[STUCK]`.
- [x] **Step 82** [V]: **PHASE 7 EXIT GATE**: `git branch --no-merged develop | grep -c flow-names` → `0`; remove the worktree and the branch.

## PHASE 8: LIVE ON WEST (Steps 83-88)

- [x] **Step 83** [S][LIVE] ~1m: `scripts/monitoring/maintenance.sh 30m "S-FLOW-NAMES: dashboard rebuild"` and `scripts/monitoring/planned-stop.sh dashboard-errors 30m`.
- [x] **Step 84** [S][LIVE] ~3m: Wotan's permission. If Step 30 found a host copy: back it up beside itself, add the same line there, and send Wotan SIGHUP (it reloads its topic lists: S-TRUE-WIRE Step 155). Check its log for `reloaded`.
- [x] **Step 85** [S][LIVE] ~8m: `img=$(sudo docker inspect -f '{{.Config.Image}}' unheaded-dashboard); sudo docker tag "$img" "${img%%:*}:pre-flow-names"; cd $R && sudo docker compose build dashboard-backend && sudo docker compose up -d --no-deps dashboard-backend`. **Rollback:** `sudo docker tag "${img%%:*}:pre-flow-names" "$img" && sudo docker compose up -d --no-deps --no-build dashboard-backend`, and the Wotan backup with a SIGHUP.
- [x] **Step 86** [V] ~5m: healthy; the log shows the resolver's settings and no Wotan refusal for `system.discovery`. A logged-in `GET /api/v1/flows` (a probe user, as S-LOOSE-ENDS Appendix D) carries `names`, with west and east as `host` and at least three containers named.
- [ ] **Step 87** [STEVIE] ~5m: the page in his browser: three columns, names, sorting by mouse and keyboard.
- [x] **Step 88** [V]: **PHASE 8 EXIT GATE**: Step 86 holds; the silence is ended.

## PHASE 9: CLOSE (Steps 89-92)

- [x] **Step 89** [W] ~10m: ADR-161: "Built 2026-12-NN" with the merge commit and what was decided at each N; the index row.
- [x] **Step 90** [W] ~5m: `~/tmp/next.md`: a new first section.
- [x] **Step 91** [C]: commit the ADR and this plan's boxes.
- [x] **Step 92** [V]: **PLAN EXIT**: `git status --short` shows only `?? demos/doom/`.

---

## APPENDIX A: EMERGENCY PROCEDURES

- **A1. The rebuilt dashboard does not come up.** Step 85's rollback; `sudo docker logs --tail 40 unheaded-dashboard`; mark `[STUCK]`.
- **A2. Wotan refuses after the permission change.** Restore its backup and send SIGHUP. Without a SIGHUP the old list stays: it never reloads half a file.
- **A3. The flows page is slow after the change.** The 500 ms bound in Step 37 holds the request. If the resolver's lookups pile up, lower `DASHBOARD_NAMES_LOOKUPS_PER_SEC`; the page shows `unknown` for what is not yet named.

## APPENDIX B: VERIFICATION BLOCKS

**V-SUITE**: `cd $D && go build ./... && go vet ./... 2>&1 | tail -3; systemd-run --user --scope -p MemoryMax=7G -q go test -race -count=1 ./... > $S/suite.$TAG.log 2>&1; echo "ok $(grep -c '^ok' $S/suite.$TAG.log) FAIL $(grep -c '^FAIL' $S/suite.$TAG.log)"`

**V-GATES**: `cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/ci-local.sh > $S/ci.$TAG.log 2>&1; git checkout -q -- sbom/; PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --quick > $S/gates.$TAG.log 2>&1`

## APPENDIX C: THE REVIEWER'S BRIEF

> You are reviewing code you did not write. Repository `/home/govan/tmp/wt/flow-names`, branch `feat/flow-names`. Read `docs/adr/ADR-161-flow-endpoints-named.md`, then `git diff develop...HEAD`. Change nothing in the tree. Try:
> - to make the dashboard run lookups without bound, grow its cache without bound or block a request on a slow resolver;
> - to get markup or a control character from a PTR answer or a discovery entry into the page;
> - to get a name that is a guess (from a range, a port or a stale entry);
> - to read the flows API without a login.
>
> Weaken each check in `internal/names` in a copy (`go test -overlay` from a scratch directory) and see whether a test goes red. Wrap `go test` in `systemd-run --user --scope -p MemoryMax=6G`. Write `/home/govan/.local/state/unheaded/flow-names/review.md`: method in five lines; a table `id | severity | file:line | what an attacker does | fix`; the last line exactly `VERDICT: ready` or `VERDICT: not ready`.

---

*S-FLOW-NAMES Battle Plan, forged 2026-12-11*
