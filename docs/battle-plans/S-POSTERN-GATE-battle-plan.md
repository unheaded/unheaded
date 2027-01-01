# S-POSTERN-GATE BATTLE PLAN: 12 Phases, 214 Steps

**Date**: 2026-12-29
**Status**: started 2026-12-29 on Stevie's word. ADR-112's freeze is lifted for this plan only.
**Sprint**: S-POSTERN-GATE. A page reached through a proxy nobody declared is outside; every line names the real client; the host names software it did not expect.
**Prerequisite**: Q1 answered yes (12-29); Stevie's word to start; develop `51fe2a7fd` or later, clean but for `?? demos/doom/`; west's hold on; the Kingdom up.
**Target**:
- The request of 12-25 (a forwarding header from the Docker gateway) gets 401 on the board's data, 403 on sign-in, a log line that says so, and one mail.
- A program reads another service's API or metrics only with a cert the deployment CA signed, whose name the called side allows, from a stated network. A person signs in. A network alone opens nothing.
- Certs are required by default on every link between our own services; the allowed names are a setting, from a pattern to one name; switching it off is a setting and is loud.
- With a proxy declared in `HTTP_TRUSTED_PROXIES`, logs, limits and login budgets count the real client.
- Dashboard and wiki write an access line. Kanban writes one for a refusal too.
- Every service takes the same four log levels from one setting, `LOG_LEVEL`, and spells the level the same way in every line.
- An unexpected unit, listener, package change or tunnel program on a host raises an alert. A tunnel mails at once, and no declaration quiets it.
- `kingdom-startup.sh` starts nothing the registry waives, and nothing outside a container or a unit with its own user.
**Estimated duration**: 4 unattended nights (3 of building with at most two agents at a time, 1 for the whole run, review and merge), then about 2 hours on west with you awake for the mail proofs, one day in `ask`, and 1 hour for the switch to require.
**Agent strategy**: one coordinator; lanes A (Phases 3 to 6, sequential) and C (Phase 7) in their own worktrees, never two heavy runs at once; one fresh reviewer per lane, never beside a run; the coordinator alone merges and touches a host.
**Commit cadence**: at every exit gate and every 5 steps; signed, or `--no-gpg-sign` when gpg is locked (listed for a re-sign); files by name; never pushed.
**Stuck protocol**: skip after three times a step's estimate or two failed debug attempts; mark `[STUCK]`, commit, go on with the next independent phase. On a host, stuck means the step's undo first, then the mark.

## STEVIE'S ANSWERS (2026-12-29)

- **Q1** The freeze: **lifted for this plan only** (ADR-168, ADR-165's client-address piece, the narrow slice of ADR-166 in Phase 7).
- **Q2** Kanban reads: first **B, a sign-in for every read**, then changed the same day: **local API reads need no sign-in, they need a cert.** So:
  - a program reads the board's API, the stream and `/ws` with a client cert; a person in a browser signs in, since a browser holds no cert;
  - the page shell stays open as today: it holds no data.
- **Q10** Which reads need a cert: **everything the source gate opens**: the board's API and `/metrics` on kanban, dashboard, wiki and tyrin. Prometheus, the warden and the probes get certs.
- **Q11** Cert alone or cert and network: **both.** A cert the deployment CA signed and a client address inside `AUTH_ANONYMOUS_FROM`. The setting stays as the network condition and opens nothing by itself. (My option text said it would be retired; with this answer it is not.)
- **Q12** Which certs: **a setting, as strict as the host wants.** `UNHEADED_TLS_CLIENT_NAMES` takes patterns such as `*.example.com` or one name such as `web-01.example.com`; unset, every cert the CA signed is allowed. **Certs are required by default for every call from one service or program to another, and a setting can switch that off.** What follows:
  - the code's default is already "require"; nine services in `docker-compose.yml` and ten units switch it off today. Those lines go (new Phase 6);
  - a third value, `ask`, checks a cert when one is shown and refuses nobody. It is how west is moved without going blind: a day in `ask`, the numbers read, then require (new Phase 10);
  - software that is not ours on the called side (Postgres, ClickHouse, VictoriaMetrics and others) is listed as an exception with a reason in this plan, and each gets a rollout of its own afterwards (Step 109). This is the one place the plan stops short of "any and all"; say so if you want a store inside this plan.
- **Q3** A forwarding header from a peer nobody declared: **outside every network, sign-in refused** with a plain message.
- **Q4** Mail: **`UnknownProxySeen` and `HostTunnelSeen` at once**; unexpected unit, listener and a stale inventory in the digest.
- **Q5** A declared exposure: **no. Every tunnel is a security event and mails at once, your own too.** The council had recommended a declaration. What follows:
  - no `planned-exposure.sh`, no `HostTunnelPlanned`, no `PLANNED_EXPOSURE_MAX`;
  - the standing reverse tunnel to orion is not a declaration: it is stated by its unit name in west's list file (Step 144) and raises nothing. A second `ssh -R` beside it mails;
  - Step 160 asks one thing this opens: whether a maintenance window may quiet the two at-once alerts. Recommended: no.
- **Q6** cloudflared on west: **removed after the new check has seen it once** (Step 188).
- **Q7** `kingdom-startup.sh`: **the fallback goes.** The script starts only containers and units, each under its own nologin user, and only what the registry expects on the host. No `go run`, no bare binary, nothing as root. It re-runs units that failed while the stack was down.
- **Q8** IPv6: **one /64 is one client** (ADR-165 H5). The prefix length is a setting.
- **Q9** Access lines on dashboard and wiki: **no rule per service. Logging has the same levels in every service: `debug`, `info`, `warn`, `error`, approved 12-29. The answer's code is written in the line.** What follows:
  - one set of names with one meaning each: `debug` (detail for finding a fault, off by default), `info` (a normal event worth a line), `warn` (refused or unusual, the service carries on), `error` (the service could not do what it was asked);
  - one setting, `LOG_LEVEL`, with those four values and `info` as the default, read by every service. Today two programs read `LOG_LEVEL`, tyrin reads `TYRIN_LOG_LEVEL`, a few take a `--log-level` flag and the rest have no level setting;
  - one spelling of the level in every line, so the log store can filter all services alike. Today four logging libraries are in use and they do not spell it alike;
  - the access line follows one rule in every service: a probe or a static file is `debug`, a served page or API call `info`, a 4xx `warn`, a 5xx `error`;
  - every line that reports the answer to a request carries `status`, the exact code (200, 401, 503), and `status_class` (`2xx`, `3xx`, `4xx`, `5xx`), so level and code can be read side by side. The shared access line writes `status` already; dashboard and wiki write no line today, and a service that builds its own line may leave it out. `status_class` is my addition to make the class a field one can filter on; strike it if the exact code is enough;
  - what this plan does not do: read every existing message and judge whether its level is right. Each line gets a level and the setting works everywhere; the review of single messages is a follow-up, kept from growing by a gate (Step 100).

## LEGEND

`[B]` bash, `[V]` verify, `[D]` debug only if the step before failed, `[W]` write a file, `[R]` read, `[S]` sudo, `[P]` parallel inside its phase, `[SEQ]` strictly in order, `[C]` commit, `[ENV]` environment, `[TEST]` test run, `[CODE]` code, `[DECIDE]` proceed on the recommendation, `[ESCALATE]` stop for Stevie, `[PREFLIGHT]` assumption check, `[DOC-UPDATE]` documents, `[SECURITY]` security review, `[STUCK]`, `[BLOCKED]`.

## VARIABLES

```bash
R=$(git -C ~/tmp/unheaded rev-parse --show-toplevel)
LIM=$HOME/.local/state/unheaded/round5/live/lim.sh      # every build and test goes through it
S=$HOME/.local/state/unheaded/postern                   # records of this sprint
WT=$HOME/tmp/wt                                         # worktrees: postern-a, postern-c
```

## PHASE 0: PREFLIGHT (Steps 1 to 12)

**Goal**: every assumption of this plan is checked against today's tree and host.
**Prerequisite**: none. **Time**: 20 min. **Agent**: coordinator.

- [x] **Step 1** [ENV] ~1m: `mkdir -p "$S" && cd "$R" && git status -sb | head -3 && git log --oneline -1`
- [x] **Step 2** [PREFLIGHT] ~1m: H1, the live gate lets the Docker gateway in: `docker exec unheaded-kanban printenv AUTH_ANONYMOUS_FROM` holds `172.16.0.0/12`.
- [x] **Step 3** [PREFLIGHT] ~1m: H2, `/ws` is not gated: `grep -n 'SourceGated' "$R"/cmd/kanban-app/auth_bff.go` shows `/api` and `/metrics` only.
- [x] **Step 4** [PREFLIGHT] ~1m: H3, no service reads a forwarded address: `grep -rnE 'X-Forwarded-For|X-Real-IP|CF-Connecting-IP' --include=*.go "$R"/pkg "$R"/cmd | grep -v _test | grep -v zhen-ui-front` is empty.
- [x] **Step 5** [PREFLIGHT] ~1m: H4, the resolver to lift exists: `grep -n 'TrustedProxySet\|func ClientIP' "$R"/services/gateway/middleware/ratelimit.go`.
- [x] **Step 6** [PREFLIGHT] ~1m: H5, dashboard and wiki have no access log: `grep -rn 'AccessLog' "$R"/cmd/dashboard-backend "$R"/cmd/wiki-server | grep -v _test` is empty.
- [x] **Step 7** [PREFLIGHT] ~1m: H6, the at-once list is by alert name: `grep -n -A12 '^immediate:' "$R"/observability/alerting/policy.yaml`.
- [x] **Step 8** [PREFLIGHT] ~1m: H7, ADR-168 is free: `ls "$R"/docs/adr | grep -c 'ADR-168'` prints 0.
- [x] **Step 9** [B] ~2m: known failures baseline: `tail -8 ~/.local/state/unheaded/round5/batch26.out > "$S/baseline.txt"`; the one red check there is `check-tool-freshness` (oxlint).
- [x] **Step 10** [W] ~5m: `$S/answers.md`: the answers of 12-29 copied from the section above, Q1 to Q12, in Stevie's choices.
- [x] **Step 11** [PREFLIGHT] ~2m: H8, levels are not uniform today: `grep -rn 'LOG_LEVEL' --include=*.go "$R"/cmd "$R"/services | grep -v _test` names three programs (unheaded-daemon, the gateway, tyrin under its own name), and `grep -rl --include=*.go '"log"' "$R"/cmd "$R"/services "$R"/pkg | grep -v _test | wc -l` is above 0 (lines without a level).
- [x] **Step 12** [V]: **PHASE 0 EXIT GATE**: H1 to H8 hold or the plan's affected steps are amended in a commit of their own; `$S/answers.md` exists.

## PHASE 1: THE HOUSE IN ORDER AFTER THE BOOT (Steps 13 to 30)

**Goal**: the boot is verified and written down, the red gate is green, the startup script starts only what belongs, batch26 is live.
**Prerequisite**: the Kingdom up. **Time**: 2 h. **Agent**: coordinator, on west. Needs no answer but Q7 (Steps 22 to 24).

- [x] **Step 13** [V] ~1m: `docker ps --format '{{.Names}} {{.Status}}' | grep -c healthy` is 14 or more of 16 (vector and coredns carry no health check) and none is `Restarting`.
- [x] **Step 14** [V] ~1m: `systemctl --failed --no-legend | wc -l` and `systemctl --user --failed --no-legend | wc -l` both print 0.
- [x] **Step 15** [V] ~1m: the warden misses nothing: `grep -E 'missing|present' /var/lib/unheaded/textfile/warden.prom | grep -v '^#'`.
- [x] **Step 16** [R] ~3m: the goodbye mail and the boot mail left: `journalctl -u unheaded-alert-mailer -b -1 --no-pager | tail -20` and the same with `-b`.
- [x] **Step 17** [W] ~10m: `~/.local/state/unheaded/mon-mon/first-shutdown-2026-12-28.md`: what `journalctl -b -1 -u kingdom-shutdown` shows the new shutdown script did, in order, with times; what the boot of 12-29 needed by hand (the start command, five units re-run).
- [x] **Step 18** [W] ~2m: one dated line in `mon-mon/soak.md`: the stop of 12-28 22:25Z to 12-29 04:52Z disturbed the quiet week.
- [x] **Step 19** [CODE] ~10m: `scripts/lib/tool-pins.sh`: `OXLINT_VERSION` 1.99.0 and its sha256, taken the way the file's own comment says.
- [x] **Step 20** [TEST] ~5m: `"$LIM" bash "$R"/scripts/check-tool-freshness.sh` passes; so does the oxlint check named beside the pin.
- [x] **Step 21** [C]: commit `chore(tools): oxlint 1.99.0`.
- [x] **Step 22** [R][TEST][CODE] ~50m (Q7): first `grep -rn 'BIN_DIR\|go-run:' "$R"/scripts` and east's start record, to see that no host starts a service through the bare-binary branch today; a host that does gets a unit in a step of its own before the branch goes. Then a script test (beside the other script tests under `tests/scripts/`): a dry run prints no `go run` and no start of a bare binary; a registry in which `protocol-api` is `waived` lists no start of it. Then `scripts/kingdom-startup.sh`: both fallback branches (`:240-258`) are removed; a service starts as its container or as its unit under its own nologin user, or not at all, with a line that says which is missing; the list is filtered by the registry's `kind: ready` rows that are `expected` on this host; after the health phase it starts again each `unheaded-*` unit that is failed. The same list in `scripts/kingdom-shutdown.sh:124`.
- [x] **Step 23** [V] ~2m: `bash "$R"/scripts/kingdom-startup.sh --dry-run --force | grep -c -E 'protocol-api|cuirass|go run'` prints 0.
- [x] **Step 24** [C]: commit `fix(startup): only containers and units, only what the registry expects`.
- [x] **Step 25** [S][SEQ] ~30m: install batch26 on west in the order of `~/.local/state/unheaded/mon-mon/textfile-writers.md`, which stays the authority for each command and its undo.
- [x] **Step 26** [V] ~5m: that file's own checks: the new warden dry-run with the unit's settings, `promtool` on `slo.yml`, Prometheus reloaded, `alert-policy -sync-well` done.
- [x] **Step 27** [V] ~10m: ten minutes later Steps 13 to 15 hold again.
- [ ] **Step 28** [D]: a unit failed or a signal is missing: undo by the same file, in reverse order; mark Step 25 `[STUCK]`.
- [x] **Step 29** [W][C] ~5m: a dated entry in `mon-mon/west-rollout.md`; commit what the install changed in the tree, if anything.
- [x] **Step 30** [V]: **PHASE 1 EXIT GATE**: Steps 13 to 15 hold; the freshness gate is green; the dry run starts nothing waived.

## PHASE 2: THE RULING ON PAPER (Steps 31 to 40)

**Goal**: ADR-168 and the incident record exist, so every later step cites a decision.
**Prerequisite**: Q1 yes. **Time**: 1.5 h. **Agent**: coordinator.

- [x] **Step 31** [R] ~15m: `docs/adr/ADR-165-*.md:55-70`, ADR-147 decision 16, `ADR-114:380-386`, `ADR-138:58-62`, `ADR-166:95-125`, `wiki/Service-Auth.md:255-262`, `wiki/Service-Kanban-App.md:89-92`.
- [x] **Step 32** [W] ~40m: `docs/adr/ADR-168-a-page-behind-a-proxy.md`, status Proposed, in the form of its neighbours. Decisions:
  - D1: `HTTP_TRUSTED_PROXIES`, a list of networks, empty by default; a bad value stops the start.
  - D2: the client is the nearest hop of `X-Forwarded-For` that is not a trusted proxy, read only when the peer is one. `HTTP_CLIENT_ADDR_HEADER` may name one single-value header (such as `CF-Connecting-IP`) to read instead.
  - D3: limits count an IPv4 address or an IPv6 /64 (Q8).
  - D4: a forwarding header from an undeclared peer makes the request "outside": never anonymous, no sign-in, counted, logged (Q3).
  - D5: the source gate judges the client and covers every path a program reads: kanban `/api`, the stream, `/ws`; `/metrics` on kanban, dashboard, wiki and tyrin. It opens for a verified client cert whose name is allowed and whose client is inside the stated networks, or for an operator session (Q2, Q10, Q11).
  - D6: every service writes an access line with peer, client and how it came, at a level set by one rule: probe or static file `debug`, served page or API call `info`, 4xx `warn`, 5xx `error`. The line carries the exact `status` and its `status_class`. Every service takes `LOG_LEVEL` with `debug`, `info`, `warn`, `error` (default `info`) and spells the level alike in every line (Q9).
  - D7: a host names an unexpected unit, listener, package change and tunnel program. A tunnel is a security event and mails at once; there is no declared exposure (Q4, Q5). The slice of ADR-166 this takes is named.
  - D8: a cert is required by default on every link between two of our services or programs. `UNHEADED_TLS_MTLS_ENABLED` is `true` (default), `ask` or `false`; anything but `true` is logged at start, counted and shown in the digest. A front, which people reach in a browser, asks at the handshake and requires in the handler.
  - D9: `UNHEADED_TLS_CLIENT_NAMES`, per service: patterns matched on the cert's DNS names; `*` stands for one whole first label; unset allows every cert the CA signed; a bad pattern stops the start (Q12).
  - D10: no header ever stands for a cert. Through any proxy, declared or not, a program has no cert at the service and needs a session.
  - D11: links to software that is not ours are listed with a reason, and the list can only shrink.
  - Stays as it is: the issuer takes no forwarded address.
- [x] **Step 33** [W] ~20m: `docs/incidents/2026-12-25-board-readable-through-a-tunnel.md` from `TEMPLATE.md`: times, what was reachable, what the logs show and cannot show, why decision 16 did not hold, the nine pieces this plan builds.
- [x] **Step 34** [W] ~5m: the ADR index row and its count, where the other ADRs are listed.
- [x] **Step 35** [TEST] ~3m: `"$LIM" python3 "$R"/tests/scripts/test_doc_links.py`
- [ ] **Step 36** [D]: a link fails: mend the path, never the test.
- [x] **Step 37** [V] ~1m: no MAC address, no token, no employer in either file: `grep -nE '([0-9a-f]{2}:){5}[0-9a-f]{2}|eyJ' docs/adr/ADR-168-*.md docs/incidents/2026-12-25-*.md` is empty.
- [x] **Step 38** [C]: commit `docs(adr): ADR-168, a page behind a proxy; the incident of 2026-12-25`.
- [x] **Step 39** [B] ~2m: branch and worktrees: `git -C "$R" branch feat/postern-gate develop && git -C "$R" worktree add "$WT/postern-a" -b feat/postern-a feat/postern-gate && git -C "$R" worktree add "$WT/postern-c" -b feat/postern-c feat/postern-gate`
- [x] **Step 40** [V]: **PHASE 2 EXIT GATE**: both documents committed on `feat/postern-gate`; doc links pass; two worktrees exist.

## PHASE 3: ONE CLIENT ADDRESS (Steps 41 to 60)

**Goal**: one function in `pkg/httputil` answers who the client is and how the request came; nothing else reads a forwarding header.
**Prerequisite**: Phase 2. **Time**: 5 h. **Agent**: lane A in `$WT/postern-a`.

- [x] **Step 41** [R] ~15m: `services/gateway/middleware/ratelimit.go:255-300` and its tests; `pkg/auth/setup.go:143-190` (how `AUTH_ANONYMOUS_FROM` is parsed and how a bad value stops the start); `pkg/httputil/accesslog.go`.
- [x] **Step 42** [TEST] ~40m: `pkg/httputil/clientaddr_test.go`, a table, written first and red:
  - no trusted list, no header: client is the peer, came `direct`;
  - no trusted list, any of `X-Forwarded-For`, `Forwarded`, `X-Real-IP`, `CF-Connecting-IP`, `True-Client-IP`: client is the peer, came `unknown`;
  - trusted peer, chain `a, b, trusted`: client is `b`, came `trusted`;
  - trusted peer, a spoofed leftmost hop: still the nearest untrusted hop;
  - trusted peer, no header: client is the peer;
  - two `X-Forwarded-For` header lines are read as one chain;
  - a hop that does not parse ends the walk at the last good hop and the request came `unknown`;
  - more than 32 hops or a header over 4 KiB: `unknown`;
  - an IPv4-mapped IPv6 peer matches an IPv4 network;
  - the unit of an IPv6 client is its /64, of an IPv4 client the address;
  - `HTTP_CLIENT_ADDR_HEADER` set: read from a trusted peer only, one value only.
- [x] **Step 43** [V] ~2m: red for the right reason: `"$LIM" go test ./pkg/httputil -run ClientAddr 2>&1 | tail -5` says undefined, not a typo.
- [x] **Step 44** [CODE] ~60m: `pkg/httputil/clientaddr.go`: `ParseTrustedProxies(string) (Proxies, error)`; `ClientAddr(r, Proxies) Addr` with `Peer`, `Client`, `Unit`, `Via` (`direct`, `trusted`, `unknown`). `Forwarded` is recognised for `unknown` and never parsed for an address.
- [x] **Step 45** [DECIDE]: `Forwarded` (RFC 7239) is not parsed. RECOMMENDATION: recognise only. Rationale: one grammar less to get wrong; every proxy we name sends `X-Forwarded-For`. Override ONLY if a declared proxy sends `Forwarded` alone.
- [x] **Step 46** [TEST] ~5m: `"$LIM" go test -race -count=1 ./pkg/httputil` green.
- [x] **Step 47** [TEST] ~10m: `FuzzClientAddr` in the same test file: for any header bytes and an empty trusted list, `Client == Peer`; for any header bytes, `Client` is never inside a trusted network unless it is the peer. Run `"$LIM" go test ./pkg/httputil -run xxx -fuzz FuzzClientAddr -fuzztime 60s`.
- [x] **Step 48** [D]: the fuzzer finds a case: add it to the table, mend, run Step 46 again.
- [x] **Step 49** [C]: commit `feat(httputil): one client address, trusted proxies by name`.
- [x] **Step 50** [CODE] ~30m: the settings: `HTTP_TRUSTED_PROXIES` and `HTTP_CLIENT_ADDR_HEADER` are read once at start beside `AUTH_ANONYMOUS_FROM`; a bad network or a header name outside `[A-Za-z0-9-]` stops the start with the key's name in the message.
- [x] **Step 51** [TEST] ~10m: a test per bad value; a test that an empty value is today's behaviour.
- [x] **Step 52** [CODE] ~30m: the counter `unheaded_http_unknown_proxy_requests_total{service}` in the shared metrics middleware; one test that it rises by one for an `unknown` request and not for a `direct` one.
- [x] **Step 53** [CODE] ~40m: `services/gateway/middleware/ratelimit.go` calls the shared function; its JSON key `rate_limit.trusted_proxies` now also takes networks; its tests stay green unchanged, plus one with a network.
- [x] **Step 54** [C]: commit `refactor(gateway): the shared client address`.
- [x] **Step 55** [CODE] ~40m: a gate, `scripts/check-forwarded-headers.sh`: a Go file outside `pkg/httputil/clientaddr.go` that names a forwarding header fails, but for a shrink-only list (`cmd/zhen-ui-front/main.go` strips them; `cmd/kanban-app/basepath.go` reads `X-Forwarded-Prefix`). A case for it in `scripts/check-gates-can-fail.sh`, and a line in `scripts/ci-local.sh` where its neighbours stand.
- [x] **Step 56** [TEST] ~5m: the gate passes on the tree and fails on a planted `r.Header.Get("X-Real-IP")`.
- [x] **Step 57** [TEST] ~10m: `"$LIM" go build ./... && "$LIM" go vet ./pkg/httputil/... ./services/gateway/...`
- [x] **Step 58** [C]: commit `test(gates): no second reader of a forwarding header`.
- [x] **Step 59** [W] ~5m: `$S/report-a.md`: what Phase 3 built, each decision taken on the way.
- [x] **Step 60** [V]: **PHASE 3 EXIT GATE**: Steps 46, 47, 51, 56 green; `git -C "$WT/postern-a" status --short` empty.

## PHASE 4: THE GATE JUDGES THE CLIENT (Steps 61 to 80)

**Goal**: the source gate, the three services' open paths and the audit line use the client; the request of 12-25 is refused.
**Prerequisite**: Phase 3. **Time**: 5 h. **Agent**: lane A.

- [x] **Step 61** [R] ~10m: `pkg/auth/service_handler.go:30-100` and `:241-255`; `pkg/auth/audit.go:400-420`; `cmd/kanban-app/auth_bff.go`; `cmd/dashboard-backend/internal/server/auth_bff.go:90-140`; `cmd/wiki-server/main.go:393-430`.
- [x] **Step 62** [TEST] ~30m: in `pkg/auth/service_handler_test.go`, red first:
  - `TestSourceGate_UnknownProxyIsOutside`: peer 172.28.1.1 inside the anonymous networks, header `CF-Connecting-IP`, no trusted list: a gated path answers 401;
  - trusted peer, client inside the networks: open;
  - trusted peer, client outside: 401;
  - no header: as today.
- [x] **Step 63** [CODE] ~40m: `remoteIn` (`service_handler.go:74`) asks `ClientAddr`; `unknown` is never inside.
- [x] **Step 64** [TEST] ~5m: `"$LIM" go test -race -count=1 ./pkg/auth` green; `service_handler_test.go:381` (headers ignored from an undeclared peer) still passes, with its name made exact.
- [x] **Step 65** [C]: commit `fix(auth): the source gate judges the client, an undeclared proxy is outside`.
- [x] **Step 66** [TEST][CODE] ~40m: kanban. Extend `TestTaskListNeedsCredentialFromOutside` (`auth_bff_test.go:104`) to `/ws` and `/api/v1/stream`, red; then `SourceGated` gains `/ws` (`auth_bff.go:32`). `OpenReads` stays for the page shell and its static files. The cert joins the gate in Phase 6.
- [x] **Step 67** [R] ~30m: who reads a source-gated path today: `grep -rn '20001\|api/v1/tasks\|api/v1/stream\|/metrics' "$R"/scripts "$R"/runbooks "$R"/config "$R"/tests "$R"/monitoring/prometheus/prometheus.yml`, the registry's `url:` rows and the two-hourly probes of the roll. Each reader is listed in `$S/readers.md` with the user it runs as. Phase 6 gives each one its cert. No code here.
- [x] **Step 68** [TEST] ~10m: `"$LIM" go test -race -count=1 ./cmd/kanban-app` green.
- [x] **Step 69** [TEST][CODE] ~30m: dashboard. A test that `/metrics` through an undeclared proxy answers 401 (beside `TestMetricsNeedsCredentialFromOutside`); no code change expected beyond Step 63.
- [x] **Step 70** [TEST][CODE] ~40m: wiki. `SourceGated` gains `/metrics`; test first.
- [x] **Step 71** [DECIDE]: the wiki with auth on and no `AUTH_ISSUER_URL` opens every read with a warning (`main.go:401-403`). RECOMMENDATION: it refuses to start, unless `WIKI_OPEN_READS=true` says the host means it. Rationale: a lost env file must not publish the wiki. Override ONLY if a unit on west or east runs it that way today (`grep -n AUTH_ISSUER_URL` in the units and `/etc/unheaded/wiki-server.env` by `sudo test`, never printed).
- [x] **Step 72** [C]: commit `fix(kanban,wiki): /ws and /metrics behind the source gate`.
- [x] **Step 73** [CODE] ~30m: sign-in from `unknown` (Q3): `pkg/bff` answers 403 on `POST /auth/login` with the text "this page is reached through a proxy the host does not know: ask the operator to declare it", and the sign-in page shows the same line. Test first.
- [x] **Step 74** [CODE] ~30m: the audit line (`pkg/auth/audit.go:409`): `ip` stays the peer, `client` and `via` are added. Test that an old reader of `ip` sees no change.
- [x] **Step 75** [TEST] ~10m: `tests/e2e/live/stack_test.go:337` relies on open reads from the test's own address: it still passes without a header and gains one case with a header that expects 401. Compile only here: `"$LIM" go vet ./tests/e2e/...`
- [x] **Step 76** [TEST] ~15m: `"$LIM" go test -race -count=1 ./pkg/auth ./pkg/bff ./cmd/kanban-app ./cmd/dashboard-backend/... ./cmd/wiki-server`
- [x] **Step 77** [D]: a test that pinned the old behaviour fails: read it; change it only where ADR-168 names the change, and say so in the commit body.
- [x] **Step 78** [C]: commit `feat(bff,auth): no sign-in through an undeclared proxy; the audit line names the client`.
- [x] **Step 79** [W] ~5m: `$S/report-a.md` gains Phase 4.
- [x] **Step 80** [V]: **PHASE 4 EXIT GATE**: Step 76 green; the four cases of Step 62 pass; `$S/readers.md` exists; worktree clean.

## PHASE 5: LIMITS AND LOGS COUNT THE CLIENT (Steps 81 to 106)

**Goal**: every limit and budget counts the client's unit; every service writes an access line that names peer, client and road; every service has the same log levels from one setting.
**Prerequisite**: Phase 4. **Time**: 5 h. **Agent**: lane A.

- [x] **Step 81** [TEST][CODE] ~40m: `pkg/bff`: `clientAddr` (`bff.go:485`) becomes the shared function. Test first: two clients behind one trusted proxy have separate failure budgets (`failures.go:35-41`); behind an undeclared proxy nobody reaches the budget at all (Step 73).
- [x] **Step 82** [CODE] ~15m: the login line (`bff.go:662`) keeps `source` as the peer and gains `client` and `via`.
- [x] **Step 83** [TEST][CODE] ~30m: kanban `getClientIP` (`middleware.go:230`) becomes the shared function; `TestGetClientIP_IgnoresForwardedHeaders` stays true for an undeclared peer and gains the trusted case.
- [x] **Step 84** [TEST][CODE] ~30m: `cmd/zhen-agentd/ratelimit.go:102` and `uifronts.go:143`; the dashboard's WebSocket client id (`internal/websocket/server.go:382`). `ratelimit_peer_test.go` stays green.
- [x] **Step 85** [R][V] ~5m: the issuer is untouched: `git diff feat/postern-gate -- cmd/unheaded-auth | wc -l` prints 0. **Not so (2026-12-30):** the first review (F3) had the issuer refuse a sign-in through an undeclared proxy, and the second (T1) put its `/metrics` behind the certificate gate. It is changed, on purpose.
- [x] **Step 86** [C]: commit `fix(limits): every limit counts the client's unit`.
- [x] **Step 87** [TEST][CODE] ~50m: `pkg/httputil/accesslog.go`: the line gains `client` and `via`; a stream writes one line when it opens (`event=open`) and one when it ends. The level rule (`accesslog.go:35-45`) becomes the one of Q9 for every service: a probe or a static file answered below 400 is `debug`, a served page or API call `info`, 400 to 499 `warn`, 500 and above `error`. Tests first, one per row. The fields of the line are written by one function, `status` and `status_class` among them, and `AccessLogFunc`'s users call it: no service builds the line itself. A test that a level and a code can never disagree: `info` with a 500 does not exist.
- [x] **Step 88** [CODE] ~30m: kanban mounts the access log outside auth and the rate limit (`main.go:326-345`), so a 401 and a 429 get a line. Test: one refused request, one line. The refusal lines of `pkg/auth` and `pkg/bff` (a denial, a failed sign-in) gain `status` and `status_class` too.
- [x] **Step 89** [CODE] ~40m: dashboard: `AccessLogFunc` in the chain at `internal/server/server.go:560-576`, with the shared rule and no rule of its own; its static prefix is handed to the shared function as a static path.
- [x] **Step 90** [CODE] ~30m: wiki: the same in `buildHandler` (`cmd/wiki-server/main.go:484-501`).
- [x] **Step 91** [TEST] ~10m: for each of the two: a page request gives one `info` line with `client`, `status` 200 and `status_class` `2xx`; a probe gives none at `info`; a refused request gives one `warn` line with its 401 or 403 and `4xx`.
- [x] **Step 92** [C]: commit `feat(logs): dashboard and wiki write an access line; refusals too`.
- [x] **Step 93** [SECURITY] ~15m: no line can carry a secret: the access line holds the path without its query string. Test: a request with `?token=x` logs no `x`.
- [x] **Step 94** [R] ~10m: `config/logging/sources.yaml` and the Vector config: the new fields are parsed or passed whole; add `client` and `via` where `remote_addr` is named. `"$LIM" bash scripts/check-expectations.sh` if a source row changed.
- [x] **Step 95** [TEST] ~10m: the Vector tests beside `config/vector/tests/` pass with one new case for a dashboard access line.
- [x] **Step 96** [C]: commit `feat(logging): client and road in the shipped line`.
- [x] **Step 97** [R] ~20m: the state, in `$S/log-levels.md`: for every `main` under `cmd/` and `services/`, which logging library it uses (zerolog, `pkg/logger`, `log/slog`, the plain `log`) and how its level is set today (`LOG_LEVEL`, `TYRIN_LOG_LEVEL`, a `--log-level` flag, or nothing).
- [x] **Step 98** [TEST][CODE] ~40m: `pkg/logger`: one function reads `LOG_LEVEL`: `debug`, `info`, `warn`, `error`; unset is `info`; any other value stops the start with the key's name. It returns the level for each of the three libraries. Tests first. An exit path may still log and stop; it is written at `error`.
- [x] **Step 99** [CODE] ~60m: every `main` of `$S/log-levels.md` sets its level through that function. `TYRIN_LOG_LEVEL` and the `--log-level` flags stay as older names for the same four values, and say so once at start when used. A program on the plain `log` sends it through its levelled logger at `info`, so no line is without a level.
- [x] **Step 100** [TEST][CODE] ~30m: gate `scripts/check-log-levels.sh`: fails when a `main` under `cmd/` or `services/` does not call the function, and when the count of plain `log.Print` calls outside tests is above the number written beside it. Added to the list of `check-gates-can-fail.sh`.
- [x] **Step 101** [TEST] ~30m: one spelling: for each of the three libraries a test that at `LOG_LEVEL=warn` an `info` line is not written and a `warn` line is, and that the line's `level` field reads `debug`, `info`, `warn` or `error` in lower case (`log/slog` writes upper case unless told otherwise).
- [x] **Step 102** [C]: commit `feat(logging): one level setting and one spelling in every service`.
- [x] **Step 103** [TEST] ~20m: `"$LIM" go test -race -count=1 ./pkg/... ./cmd/kanban-app ./cmd/dashboard-backend/... ./cmd/wiki-server ./cmd/zhen-agentd ./services/gateway/...`
- [ ] **Step 104** [D]: a failure outside what this lane touched: check it against `$S/baseline.txt` before calling it new.
- [x] **Step 105** [W] ~5m: `$S/report-a.md` gains Phase 5, with the list of every log field added and the count of plain `log.Print` calls the gate starts from.
- [x] **Step 106** [V]: **PHASE 5 EXIT GATE**: Step 103 green; Step 85 prints 0; `check-log-levels.sh` green and able to fail; worktree clean. The part about Step 85 does not hold, see there.

## PHASE 6: A CERT BETWEEN EVERY TWO SERVICES (Steps 107 to 142)

**Goal**: every call from one of our services or programs to another shows a cert the deployment CA signed and whose name the called side allows; a network alone opens nothing; switching it off is a setting and is loud.
**Prerequisite**: Phase 5. **Time**: 8 h. **Agent**: lane A.

- [x] **Step 107** [R] ~20m: `pkg/tls/setup.go:60-165` and `:296-340`, `server.go`, `observe.go:170-250`, `pq.go:140-165`; `scripts/gen-dev-certs.sh`; the nine `UNHEADED_TLS_MTLS_ENABLED: "false"` lines of `docker-compose.yml`; the ten units under `deploy/systemd/` that carry the key; `monitoring/prometheus/prometheus.yml:160-220`.
- [x] **Step 108** [W] ~40m: the inventory `config/tls/links.yaml`: one row per link: caller, called, port, whether the called side is a `service` or a `front`, whether the caller holds a cert today. Built from compose, the units, the registry's `url:` rows, Prometheus's jobs and `$S/readers.md`. A front is a listener people reach in a browser: kanban, dashboard, wiki, zhen-ui-front.
- [x] **Step 109** [DECIDE]: links whose called side is not ours (Postgres, ClickHouse, VictoriaMetrics, Vector, Alertmanager, Grafana, Traefik). RECOMMENDATION: each is a row with `state: exception` and a reason; switching client certs on in each is a rollout of its own with its own undo, the Well first, written as follow-up rows in `$S/lows.md`. Rationale: a wrong step on the Well's listener stops every write. Override ONLY if Stevie wants a store inside this plan: then it gets a phase of its own before Phase 8.
- [x] **Step 110** [TEST][CODE] ~30m: gate `scripts/check-mtls-links.sh`: fails when compose or a unit has a listener or a caller that `links.yaml` does not name, when an exception has no reason, and when the count of exceptions is above the number written beside it. Added to the list of `check-gates-can-fail.sh`.
- [x] **Step 111** [C]: commit `feat(tls): the inventory of every link, and its gate`.
- [x] **Step 112** [TEST] ~30m: `pkg/tls`, red first, the three values of `UNHEADED_TLS_MTLS_ENABLED`: unset or `true` requires; `ask` verifies a cert when one is shown and refuses nobody; `false` asks for none; any other value stops the start with the key's name in the message.
- [x] **Step 113** [CODE] ~40m: `setup.go:79` and `server.go:50-62`: the three values. A front always asks and never requires at the handshake; a service says it is a front in its code (`ServerConfig.Front`), never by a setting.
- [x] **Step 114** [TEST] ~30m: names, red first, as a table. `UNHEADED_TLS_CLIENT_NAMES` unset allows every cert the CA signed; `web-01.example.com` allows that name only; `*.example.com` allows `web-01.example.com` and neither `a.b.example.com` nor `example.com`; several patterns are separated by commas; a `*` anywhere but as the whole first label stops the start; an empty item stops the start; case is ignored.
- [x] **Step 115** [CODE] ~40m: `pkg/tls/names.go`: the patterns are parsed once at start; a verified cert is allowed when one of its DNS names matches one pattern. Hooked where `observe.go` already chains `VerifyConnection`, so a refusal happens in the handshake.
- [x] **Step 116** [DECIDE]: which field of the cert is matched. RECOMMENDATION: the DNS names only; a cert without one is refused with a line that says so, and `gen-dev-certs.sh` gives each cert its service name as a DNS name where it has none. Rationale: it is the field name checks already use. Override ONLY if the certs live on west or east cannot be issued again without a sitting: then the common name is read as a fallback and the wiki says so.
- [x] **Step 117** [TEST] ~10m: `"$LIM" go test -race -count=1 ./pkg/tls/...` green; a fuzz target for the pattern parser, 60 seconds, no crash.
- [x] **Step 118** [C]: commit `feat(tls): require, ask or off; allowed client names by pattern`.
- [x] **Step 119** [CODE] ~30m: numbers: `unheaded_tls_client_cert_total{service,result}` with `shown`, `none`, `refused_name`, `refused_chain`, and `unheaded_tls_mtls_mode{service,mode}`. One line per refusal with the cert's DNS names and the peer, never the cert. Read `observe.go:176` first: if a counter there already tells shown from none, extend it and add no second one.
- [x] **Step 120** [TEST] ~10m: one case per result; the refusal line holds no PEM.
- [x] **Step 121** [TEST] ~30m: `pkg/auth`, red first. A source-gated path:
  - opens for a verified, allowed cert from inside the networks;
  - answers 401 for a cert from outside them;
  - answers 401 from inside without a cert;
  - answers 401 for a cert with a forwarding header from an undeclared peer;
  - opens for an operator session in each of those cases;
  - with the key at `ask` or `false`, follows the network alone as Phase 4 left it.
- [x] **Step 122** [CODE] ~40m: `service_handler.go:90-96`: the rule. The proof is the request's own verified chain (`r.TLS.VerifiedChains`).
- [x] **Step 123** [SECURITY] ~15m: a test that `X-Client-Cert`, `X-Forwarded-Client-Cert` and `X-SSL-Client-Verify` from any peer change nothing; `scripts/check-forwarded-headers.sh` of Phase 3 gains the three names.
- [x] **Step 124** [TEST] ~10m: `"$LIM" go test -race -count=1 ./pkg/auth ./cmd/kanban-app ./cmd/dashboard-backend/... ./cmd/wiki-server ./cmd/tyrin/...`
- [x] **Step 125** [C]: commit `feat(auth): a program shows a cert, a network alone opens nothing`.
- [x] **Step 126** [R][CODE] ~40m: our own callers: `grep -rn 'http.Client{\|tls.Config{' "$R"/cmd "$R"/services "$R"/pkg | grep -v _test` read against the inventory. A caller that builds its own client moves to `utls.ClientFromEnv`, which shows the service's cert.
- [x] **Step 127** [CODE] ~30m: certs for the programs that hold none: `scripts/gen-dev-certs.sh` gains each caller of `$S/readers.md` that has no directory under `configs/certs/dev/` (Prometheus, the warden and the probes at least), with client use, the key readable by its own user only.
- [x] **Step 128** [CODE] ~30m: Prometheus: `cert_file` and `key_file` in the `tls_config` of every https job, the mount for them in compose; `promtool check config` passes.
- [x] **Step 129** [TEST][CODE] ~30m: the warden's scrape and `url:` probes show the warden's cert. Test first, against a test server that requires one.
- [x] **Step 130** [CODE] ~40m: the scripts and runbooks of `$S/readers.md` (`qa-smoke.sh`, the roll's probes, the health phase of `kingdom-startup.sh`): `--cert` and `--key` from a path in a setting, never inline. The `healthcheck:` of a service listener in compose uses the service's own cert.
- [x] **Step 131** [TEST] ~10m: shellcheck on what Step 130 touched; the script tests under `tests/scripts/` pass.
- [x] **Step 132** [C]: commit `feat(tls): every caller holds a cert`.
- [x] **Step 133** [CODE] ~20m: the nine `"false"` lines leave `docker-compose.yml`, so the default holds; `UNHEADED_TLS_CLIENT_NAMES` stands beside each service as a comment with both examples. The same in the units under `deploy/systemd/` and in `db/.env.example`.
- [x] **Step 134** [TEST] ~10m: `check-mtls-links.sh` also fails when a tracked file sets the key to `false` or `ask` for a link that is no exception.
- [x] **Step 135** [CODE] ~20m: off is loud: a rule `MTLSNotRequired` (digest) fires while a service's mode is not `require`, with its promtool cases, in the rule file that holds the TLS rules, not in `host.yml`, which lane C holds.
- [x] **Step 136** [TEST] ~30m: one test in `pkg/tls` that starts a service listener and a front and walks the table: caller with a cert, without one, from another CA, with a name that is not allowed; for each of the three values of the key.
- [x] **Step 137** [TEST] ~10m: `tests/e2e/live/stack_test.go`: the test's client shows a cert, and two cases without one expect 401 on the board's API and on `/metrics`. Compile only: `"$LIM" go vet ./tests/e2e/...`
- [x] **Step 138** [TEST] ~20m: `"$LIM" go test -race -count=1 ./pkg/tls/... ./pkg/auth ./pkg/bff ./pkg/expectations ./cmd/kanban-app ./cmd/dashboard-backend/... ./cmd/wiki-server ./cmd/tyrin/... ./cmd/zhen-agentd`
- [ ] **Step 139** [D]: a service does not start in a test for want of a CA: `setup.go:151` names the key; give the test its CA file. The check is never weakened.
- [x] **Step 140** [W] ~10m: `$S/report-a.md` gains Phase 6: every setting with its default, the inventory's counts, each exception with its reason.
- [x] **Step 141** [C]: commit `feat(tls): require is the default in every shipped file; off is loud`.
- [x] **Step 142** [V]: **PHASE 6 EXIT GATE**: Steps 117, 124, 136 and 138 green; `check-mtls-links.sh` green and able to fail; no tracked file switches the key off outside the exceptions; worktree clean. Second review of Phases 3 to 6 (2026-12-30): T1 to T7 and T10 mended, T8 stated, T9 in `$S/lows.md`.

## PHASE 7: THE HOST NAMES WHAT IT DID NOT EXPECT (Steps 143 to 166)

**Goal**: a unit, a listener, a package change or a tunnel program that nobody stated raises an alert; a tunnel mails at once and nothing but its end quiets it.
**Prerequisite**: Phase 2. **Time**: 7 h. **Agent**: lane C in `$WT/postern-c`, beside lane A but never two heavy runs at once.

- [x] **Step 143** [R] ~20m: `scripts/monitoring/host-state-textfile.sh`, `module-listener-guard.sh`, `planned-stop.sh`; `monitoring/prometheus/rules/host.yml` and `modules.yml` with their tests; `observability/alerting/policy.yaml:41-110`; `runbooks/security/ioc-audit.yaml:45-136`; `config/logging/sources.yaml:330-350`; `pkg/expectations/expectations.go:47-63`.
- [x] **Step 144** [W] ~20m: `deploy/host-settings/west-units.txt` and `west-listeners.tsv`: every unit file under `/etc/systemd/system` and every listener west has today that belongs, one per line with its reason, taken from the registry where a row exists. The standing reverse tunnel to orion gets a row by name with ADR-167:70 as its reason. cloudflared gets none.
- [x] **Step 145** [TEST] ~30m: script tests first, on fixture directories (each script takes `ROOT=` for tests): a unit file not on the list is named; a listed one is not; a listener on 127.0.0.1 not on the list is named (the tunnel client's own metrics port was one); a missing list file fails loudly, never silently.
- [x] **Step 146** [CODE] ~50m: `scripts/monitoring/host-inventory.sh`: writes `unheaded_host_unit_unexpected{unit}`, `unheaded_host_listener_unexpected{proto,port}` and `unheaded_host_inventory_last_run_timestamp_seconds` to the textfile directory, under the ownership rules batch26 set. TCP and UDP, loopback included.
- [x] **Step 147** [CODE] ~40m: tunnel programs, in the same script: `HOST_TUNNEL_NAMES` (default `cloudflared ngrok tailscaled zerotier-one frpc chisel bore`, a setting) matched on the program name only, and `ssh` with `-R`, `-D` or `-w` among its flags. Writes `unheaded_host_tunnel_seen{name}`. No argument ever becomes a label: a token may sit in one. A process that runs inside a unit on the host's list (read from its cgroup, never from its arguments) is stated and is not written: that is how the standing tunnel to orion stays quiet, and it is the only way.
- [x] **Step 148** [TEST] ~10m: a fixture `/proc` with `ssh -NT -R ...` outside any listed unit gives `name="ssh-reverse"`; the same inside a listed unit gives nothing; one with a long token as an argument gives a label without it.
- [x] **Step 149** [C]: commit `feat(monitoring): the host inventory names what nobody stated`.
- [x] **Step 150** [CODE] ~30m: `deploy/systemd/unheaded-host-inventory.service` and `.timer` (every 5 minutes), hardened as `unheaded-module-guard` is; `scripts/check-unit-start-limits.sh` passes.
- [x] **Step 151** [CODE] ~40m: packages: `/var/log/dpkg.log` becomes a shipped source (`sources.yaml:335` leaves `gap`), with a counter `host_package_events_total{action}` and its Vector test. `apt/history.log` stays a gap: it carries command lines.
- [x] **Step 152** [DECIDE]: a package change in the IOC audit. RECOMMENDATION: a NOTE with the package names in the daily report, never exit 1. Rationale: his own upgrades are daily life; the tunnel programs are caught by name in Step 147. Override ONLY if Stevie asks for an indicator.
- [x] **Step 153** [CODE][TEST] ~30m: that NOTE in `runbooks/security/ioc-audit.yaml` with a case in `tests/runbooks/test_ioc_audit.py`.
- [x] **Step 154** [C]: commit `feat(logging): package changes are shipped and noted`.
- [x] **Step 155** [CODE] ~40m: rules in `monitoring/prometheus/rules/host.yml`, each `urgency: none` as its neighbours: `HostUnitUnexpected`, `HostListenerUnexpected`, `HostTunnelSeen`, `HostInventoryStale` (no run in 15 minutes), and `UnknownProxySeen` on a rise of Phase 3's counter. No rule and no label turns a seen tunnel into a planned one (Q5).
- [x] **Step 156** [TEST] ~20m: promtool cases beside the rule file: each fires, each clears, the scrape-gap case does not fire (the fault of 12-15).
- [x] **Step 157** [CODE] ~30m: `observability/alerting/policy.yaml`: all five under `promote:` as `page`; `UnknownProxySeen` and `HostTunnelSeen` under `immediate:` (Q4); `name` joins the mail key labels so two programs give two mails. Then `"$LIM" go run ./cmd/alert-policy` and commit the regenerated `monitoring/alertmanager/alertmanager.yml`.
- [x] **Step 158** [TEST] ~10m: `"$LIM" go test -race -count=1 ./cmd/alert-policy ./cmd/alert-mailer` green; the daily caps still hold with two more at-once names (a test that says so).
- [x] **Step 159** [C]: commit `feat(alerting): an undeclared proxy and a tunnel mail at once`.
- [x] **Step 160** [DECIDE][TEST] ~40m: may a maintenance window or a planned stop quiet `HostTunnelSeen` and `UnknownProxySeen`? RECOMMENDATION: no, both pass through every window; a test beside the policy's tests says so for `scripts/monitoring/maintenance.sh` and `planned-stop.sh`. Rationale: Q5 says no declaration quiets a tunnel, and a window is a declaration by another name. Override ONLY if Stevie says a window may quiet them.
- [x] **Step 161** [CODE] ~30m: registry rows in `config/monitoring/expectations.yaml` for the timer and the four series; `"$LIM" bash scripts/check-expectations.sh` green.
- [x] **Step 162** [CODE] ~20m: `deploy/host-settings/east-units.txt` and `east-listeners.tsv` as empty templates with a comment; nothing is installed on east by this plan.
- [x] **Step 163** [TEST] ~15m: `"$LIM" bash scripts/check-gates-can-fail.sh --quick` for the gates this lane touched; shellcheck on the three scripts.
- [x] **Step 164** [C]: commit `feat(monitoring): registry rows for the host inventory; no window quiets a tunnel`.
- [x] **Step 165** [W] ~5m: `$S/report-c.md`: what was built, every decision, every setting with its default.
- [x] **Step 166** [V]: **PHASE 7 EXIT GATE**: Steps 145, 148, 156, 158, 161, 163 green; worktree clean.

## PHASE 8: REVIEW, THE WHOLE RUN, THE MERGE (Steps 167 to 178)

**Goal**: both lanes reviewed by fresh eyes, one whole run clean, the work in develop.
**Prerequisite**: Phases 5 and 6. **Time**: 6 h, mostly waiting. **Agent**: coordinator; reviewers one at a time.

- [x] **Step 167** [SECURITY] ~60m: a fresh reviewer for lane A, given the diff and ADR-168, not this plan's conclusions. It tries: a spoofed leftmost hop; a header sent by a LAN client straight at the port; 10 000 hops; a CR or LF in a header; a duplicate header; an IPv4-mapped peer; a trusted list of `0.0.0.0/0`. Verdict into `$S/review-a.md`. *Done: review-a, review-at, then review-m and review-n of the mends.*
- [x] **Step 168** [DECIDE]: a trusted list that holds `0.0.0.0/0` or `::/0`. RECOMMENDATION: the start is refused. Rationale: it makes every client's header true. Override: none. *Done: refused.*
- [x] **Step 169** [CODE] ~varies: every finding of medium or higher is mended with its own test and commit; lower ones go to `$S/lows.md`.
- [x] **Step 170** [SECURITY] ~45m: a fresh reviewer for lane C: can a label carry an argument; can a user without root clear or plant a mark; does a missing list fail closed. Verdict into `$S/review-c.md`; mend as in Step 169. *Done: review-c, review-c2.*
- [x] **Step 171** [B] ~5m: merge both lanes into `feat/postern-gate`, lane A first; conflicts by hand, never `-X theirs`.
- [x] **Step 172** [B][SEQ] ~120m: the whole run on two clones of that head, not between 07:00 and 13:00Z: `bash ~/.local/state/unheaded/round5/verify-split.sh /var/tmp/postern-a /var/tmp/postern-b postern1` *Done: `postern1`, 2026-12-30 13:00Z.*
- [x] **Step 173** [V] ~2m: `tail -3 ~/.local/state/unheaded/round5/postern1.out` reads `VERDICT` clean, or names only what `$S/baseline.txt` names. *Done: `postern2` at `c409d311b` clean but for the known test that needs root.*
- [x] **Step 174** [D]: not clean: mend on `feat/postern-gate`, run again as `postern2`. Two failed runs: `[STUCK]`, report. *Done: `postern1` failed on a race in a test of pkg/tls and on the alert path test, which gave the mailer no CA; both mended, `postern2` clean.*
- [x] **Step 175** [B] ~5m: `git -C "$R" checkout develop && git -C "$R" merge --no-ff feat/postern-gate` (a command of its own, never inside a gate's command). *Done: `de41ebb81`, 2026-12-30.*
- [x] **Step 176** [TEST] ~60m: after the merge, on develop: the whole Go suite with `-race` and every gate, through `verify-split.sh` as `postern-develop`. *Done: clean but for the known test that needs root, at `baea9a806` (develop and this file and the ledger).*
- [x] **Step 177** [C]: the ledger rows of the sweep for every file touched, as batch26 did; nothing is pushed.
- [x] **Step 178** [V]: **PHASE 8 EXIT GATE**: both reviews read "ready"; `postern-develop` clean; `git -C "$R" status -sb` shows develop ahead and clean. *Done: the last review, review-o, reads READY; it came after the merge. Its three lows are in lows.md.*

## PHASE 9: WEST, WITH THE REQUEST OF 12-25 (Steps 179 to 192)

**Goal**: the new behaviour is live on west and each promise is proven by doing it.
**Prerequisite**: Phase 8; Stevie awake for Steps 185 and 189 (mails). **Time**: 2 h. **Agent**: coordinator, `[SEQ]` throughout.

- [x] **Step 179** [S][B] ~10m: before: images tagged `:pre-postern`, the files to be replaced copied to `/var/backups/postern-$(date -u +%F)/`, `planned-stop.sh` for the two containers for 30 minutes.
- [x] **Step 180** [S][B] ~20m: build and roll kanban, then dashboard, one at a time, `/ready` after each; then the wiki unit and `zhen-agentd`. In west's env files the key `UNHEADED_TLS_MTLS_ENABLED` goes from `false` to `ask` for every service: nothing is refused for want of a cert yet. Rebuilt programs as the last rollout record in `mon-mon/west-rollout.md` did it. *Done: off 17:05Z, `ask` 17:08Z, every service.*
- [x] **Step 181** [V] ~2m: direct, as today (the mode is `ask`): `curl -sk -o /dev/null -w '%{http_code}\n' https://127.0.0.1:20001/api/v1/tasks` prints 200. *Done: 200.*
- [x] **Step 182** [V] ~3m: the request of 12-25: with `-H 'CF-Connecting-IP: 203.0.113.9' -H 'X-Forwarded-For: 203.0.113.9'` the same URL prints 401; so do `/ws` and `/api/v1/stream`; the dashboard's `/metrics` prints 401; `POST /auth/login` on each front prints 403. *Done: 401 and 403 as written.*
- [x] **Step 183** [V] ~3m: the lines exist: `journalctl CONTAINER_NAME=unheaded-kanban --since -5min -o cat | grep -c 'via=unknown'` is 3 or more; the dashboard and the wiki each wrote an access line for a page. *Done: 8 lines.*
- [x] **Step 184** [D]: Step 181 prints 401: the gate judges something else than the peer for a direct request, or the mode is not `ask`; roll back to `:pre-postern` first, then read. *Not needed.*
- [x] **Step 185** [V] ~10m: `UnknownProxySeen` fires and one mail arrives; Stevie says so, and the mailer's receipt is in its journal. *Done 2026-12-30: fired and sent 21:07Z, Stevie saw the mail.*
- [x] **Step 186** [S][B] ~20m: install lane C: the three scripts, the unit and timer, the two list files, the Vector source, the rules; Prometheus reloaded; `alert-policy -sync-well`; the warden restarted with the new registry. *Done, before the merge where the rules need it.*
- [x] **Step 187** [V] ~10m: the real leftover is seen: `HostUnitUnexpected{unit="cloudflared.service"}` and its timer show within two runs. This is the proof on the thing itself. *Done: fired for the three units, and for ollama.service.*
- [x] **Step 188** [S][B] ~10m (Q6): only after Step 187: `sudo systemctl disable --now cloudflared-update.timer`, `sudo apt-get purge -y cloudflared`, remove `/etc/systemd/system/cloudflared*.service` and `.timer`, `/etc/apt/sources.list.d/cloudflared.list`, `/usr/share/keyrings/cloudflare-main.gpg`, `/etc/cloudflared`; `sudo systemctl daemon-reload`. The alert clears within two runs. *Done 17:09Z; `/etc/cloudflared` holds a token and was moved to the backup directory, not deleted.*
- [x] **Step 189** [V] ~10m: a tunnel by name: `cp /bin/sleep /var/tmp/cloudflared && /var/tmp/cloudflared 900 &` gives `HostTunnelSeen` and one mail; kill it, remove the file, the alert clears. *Done 2026-12-30: sent 21:08Z, Stevie saw the mail; stand-in removed, series gone 21:09Z.*
- [ ] **Step 190** [V] ~5m: the standing tunnel to orion runs and raises nothing: `unheaded_host_tunnel_seen` has no series for it, its unit is on the list with its reason. It is never stopped for this proof.
- [x] **Step 191** [V] ~30m: thirty minutes later: no failed unit, the warden misses nothing, the caps of the mailer were not hit. A dated entry in `mon-mon/west-rollout.md` with every undo. *Done 17:42Z.*
- [ ] **Step 192** [V]: **PHASE 9 EXIT GATE**: Steps 181 to 183, 185, 187, 189, 190 each have their evidence line in `$S/west-proof.md`.

## PHASE 10: WEST ASKS FOR CERTS, THEN REQUIRES THEM (Steps 193 to 204)

**Goal**: on west every link between our services shows a cert, seen in numbers for a day, then required.
**Prerequisite**: Phase 9 (every service runs in `ask`). **Time**: 1 h of work across at least 24 h. **Agent**: coordinator, `[SEQ]` throughout.

- [x] **Step 193** [S][B] ~20m: certs for Prometheus, the warden, the probes and the CLI, issued from west's CA as the certs under `/etc/unheaded/tls` were, each key owned by its user, mode 0600. No key on a command line, none printed. *Done with Phase 9.*
- [x] **Step 194** [S][B] ~10m: Prometheus's config with the cert lines and its mount; reload; `up` stays 1 for every https job. *Done with Phase 9.*
- [x] **Step 195** [V] ~5m: `sum by (service) (unheaded_tls_client_cert_total{result="shown"})` rises for every service in `links.yaml`. *Done 18:05Z: shown on all ten services that ask, Wotan, logstore-writer and Tyrin among them; `none` only from the checks by hand.*
- [x] **Step 196** [V] 24 h: one day in `ask`, then `sum by (service) (increase(unheaded_tls_client_cert_total{result="none"}[24h]))`. On a front `none` is the browsers and is expected; on a service listener it must be 0. *Done 2027-01-01 13:01Z: 0 on all five service listeners over 24 h; the fronts counted pages opened without one.*
- [x] **Step 197** [D]: a service listener counts `none`: Phase 5's access line names the peer; that caller is missing from `links.yaml`. Add it, give it its cert, wait a day again. Never switch with a count above 0. *Happened 2026-12-30: the compliance collector, a user unit, was in `links.yaml` but had no pair on west and an older unit file. Mended 21:03Z; the day counts again from 21:05Z.* *Again 2026-12-31 07:00Z: Zhen's overnight worker, a user unit too, had no row, no pair and a binary older than client certificates. Pair, settings and binary are in place; its next start, 2027-01-01 07:00Z, has to show it.* *Shown 2027-01-01: the worker opened its connections with a certificate at 07:00Z and 13:00Z.*
- [x] **Step 198** [S][B] ~20m: a planned stop, then the key leaves west's env files, one service at a time, `/ready` after each, Wotan last. The default, require, holds. *Done 2027-01-01 13:01 to 13:03Z: nine services read `require`.*
- [x] **Step 199** [V] ~5m: the board's API from loopback: without a cert 401; with the probe's cert and key 200; with the cert and `-H 'CF-Connecting-IP: 203.0.113.9'` 401. The same three on `/metrics` of kanban, dashboard and wiki. *Done 13:03Z: 200, 401, 401 on all four.*
- [x] **Step 200** [V] ~5m: a service listener refuses the handshake itself: `curl -sk` to Wotan's `/ready` without a cert ends in a TLS error, and answers with one. *Done 13:03Z: the handshake ends without one, 200 with one.*
- [x] **Step 201** [V] ~10m: names: with `UNHEADED_TLS_CLIENT_NAMES` on kanban set to the probe's name only, the dashboard's cert is refused, `refused_name` counts one and the line names it; with a pattern that covers both, both read. Then the setting is removed again. *Done 13:05Z. The list also named the board itself and its scrapers, so that only the dashboard was refused.*
- [x] **Step 202** [D]: something goes blind after the switch (the warden misses a signal, a scrape is down): set the key to `ask` on that one service, restart it, read its `none` line, fix the caller. `MTLSNotRequired` stays in the digest until it is back. *Not needed.*
- [ ] **Step 203** [V] ~30m: thirty minutes later: no failed unit, the warden misses nothing, every https job is up, a browser signs in to the board and its stream runs. A dated entry in `mon-mon/west-rollout.md` with every undo. *13:34Z: no failed unit, no signal missing, every https job up. Left: a person signs in to the board in a browser.*
- [x] **Step 204** [V]: **PHASE 10 EXIT GATE**: Step 196 is 0 on every service listener; Steps 199 to 201 have their evidence lines in `$S/west-proof.md`; no service on west runs in `ask` or `false` but the exceptions. *Done 2027-01-01; the only `off` is the mailer's 19130, an exception in `links.yaml`.*

## PHASE 11: THE BOOKS (Steps 205 to 214)

**Goal**: every page that described the old behaviour describes the new one; the open ends are handed over.
**Prerequisite**: Phase 10, or Phase 8 if west waits for him. **Time**: 3 h. **Agent**: coordinator or one agent.

- [x] **Step 205** [DOC-UPDATE] ~40m: a new `wiki/Behind-A-Proxy.md`: what an undeclared proxy gets, how to declare one, worked settings for a tunnel client, nginx and Caddy, and that a tunnel on a host mails at once with no way to declare it; linked from `_Sidebar.md` and `Home.md`.
- [x] **Step 206** [DOC-UPDATE] ~40m: `wiki/Host-Settings.md` (the new keys with defaults), `Service-Auth.md:260`, `Load-Balancers.md:67`, `Service-Kanban-App.md:89-92`, `Security.md:33`, `Alerting.md` (the two at-once names, and that no window quiets them), a new `wiki/Log-Levels.md` (the four levels, what each means, `LOG_LEVEL`, the access line's rule), the wiki pages that name `UNHEADED_TLS_MTLS_ENABLED` (the three values, the names setting with a pattern and a single name, the list of exceptions), `Expectations.md`, `Systemd-Units.md`, `Service-Dashboard-Backend.md`, `db/.env.example:105-109`. *Done: `Expectations.md` describes kinds, not rows: nothing to change.*
- [x] **Step 207** [DOC-UPDATE] ~15m: vor, the sysadmin page on secrets: a token goes in a file a program reads, never on a command line; what the sudo log keeps. No token text anywhere. *Done: vor, branch `docs/secrets-command-line`, `sheets/secrets/command-line-secrets.md`.*
- [x] **Step 208** [DOC-UPDATE] ~20m: the controls this closes, in the compliance mapping where its neighbours are recorded, then `well sync` and `well findings` as batch 2 did. *UH-AUTHN-02 and UH-AC-02 are in the catalogue; `well sync` after the merge.* *Done: `well sync` and `well findings` 2026-12-30.*
- [x] **Step 209** [TEST] ~5m: `"$LIM" python3 "$R"/tests/scripts/test_doc_links.py` and the man page check.
- [x] **Step 210** [C]: commit `docs(wiki): a page behind a proxy`. *Done.*
- [x] **Step 211** [W] ~10m: east, for a sitting: `$S/east-sitting.md` with the drop-in lines for the new keys, the certs east's callers need, the day in `ask`, the two list files filled from east's own state, and the order to install. Nothing on east is touched.
- [x] **Step 212** [W] ~10m: ADR-168's status line says what is built and live; it stays Proposed until Stevie's word. The incident record gets its "what changed" section. *Done 2026-12-30.*
- [x] **Step 213** [W] ~10m: `~/tmp/next.md`: state, what waits for him, `$S/lows.md`; tick this plan's boxes from the records. *Done 2027-01-01.*
- [x] **Step 214** [V]: **FINAL EXIT GATE**: doc links pass; develop clean and ahead, not pushed; every `[STUCK]` has its report; `$S/west-proof.md` or the reason west waited is on file. *Met 2027-01-01 at `c3dac2868`: links pass, develop ahead and not pushed, nothing `[STUCK]`. Open outside this gate: 190 and 192 (no tunnel to orion runs on west) and the browser sign-in of 203.*

## APPENDIX A: EMERGENCY PROCEDURES

- **Nobody can sign in after the roll**: a proxy is in front that the host does not know, or the trusted list is wrong. Undo: unset `HTTP_TRUSTED_PROXIES` in the service's env file, `docker compose up -d` that one service; if it persists, the `:pre-postern` image.
- **A script gets 401 on the board or on `/metrics`**: it shows no cert, its cert's name is not allowed, or it comes from outside the stated networks; the service's refusal line says which. Give it its cert. Never an open path.
- **A service cannot reach another after the switch**: Step 202: `ask` on the called service, read who came without a cert, fix the caller, back to require.
- **Your own tunnel mails you**: that is Q5's answer. The mail ends when the tunnel does.
- **A storm of at-once mails**: `scripts/monitoring/maintenance.sh` with a reason, then read which name fired; the mailer's caps (6 a day, 3 an hour) hold in any case.
- **The inventory names half the host**: the list files are short. Stop the timer, complete `west-units.txt` and `west-listeners.tsv` with reasons, start it again. Never empty the check.
- **West short of memory**: stop the run (`systemctl --user stop 'run-*.scope'`), wait for the load to fall, one heavy job at a time, always through `$LIM`.
- **gpg locked**: `--no-gpg-sign`, list the commit in `$S/unsigned.txt` for the re-sign.

## APPENDIX B: WHO RUNS WHAT

- Phase 0, 1, 2: coordinator, in order. Phase 1 needs no answer but Q7.
- Phase 3, 4, 5, 6: lane A, strictly in order (each builds on the one before).
- Phase 7: lane C, beside lane A after Phase 2.
- Phase 8: coordinator; two reviewers, one at a time.
- Phase 9: coordinator on west, Stevie awake for two steps.
- Phase 10: coordinator on west, a day after Phase 9.
- Phase 11: coordinator or one agent.
- **Critical path**: 0, 2, 3, 4, 5, 6, 8, 9, 10. Phase 7 is off it as long as it ends before Step 171.

## APPENDIX C: QUICK REFERENCE

- New settings: `HTTP_TRUSTED_PROXIES` (networks, default empty), `HTTP_CLIENT_ADDR_HEADER` (one header name, default unset), `WIKI_OPEN_READS` (default false), `HOST_TUNNEL_NAMES`, the IPv6 client prefix length (default 64), `UNHEADED_TLS_CLIENT_NAMES` (patterns, default unset: every cert of the CA). Changed: `UNHEADED_TLS_MTLS_ENABLED` takes `true` (default), `ask`, `false`; `LOG_LEVEL` (`debug`, `info`, `warn`, `error`, default `info`) is read by every service.
- New series: `unheaded_http_unknown_proxy_requests_total{service}`, `unheaded_host_unit_unexpected{unit}`, `unheaded_host_listener_unexpected{proto,port}`, `unheaded_host_tunnel_seen{name}`, `unheaded_host_inventory_last_run_timestamp_seconds`, `unheaded_tls_client_cert_total{service,result}`, `unheaded_tls_mtls_mode{service,mode}`.
- New alerts: `UnknownProxySeen` and `HostTunnelSeen` (at once, through every window), `HostUnitUnexpected`, `HostListenerUnexpected`, `HostInventoryStale`, `MTLSNotRequired` (digest).
- Log fields added: `client`, `via` (`direct`, `trusted`, `unknown`); `ip`, `source` and `remote_addr` keep meaning the socket peer. Also `status_class` (`2xx`, `3xx`, `4xx`, `5xx`) beside the exact `status`, in every line that reports an answer.
- The requests that must fail, after Phase 10: `curl -sk https://127.0.0.1:20001/api/v1/tasks` gives 401 without a cert; with a cert and `-H 'CF-Connecting-IP: 203.0.113.9'` it gives 401; with a cert alone, 200.

---

*S-POSTERN-GATE battle plan, drafted 2026-12-29 after the Round Table.*
*12 phases. 214 steps. The back gate gets a lock, a ledger and a bell.*
