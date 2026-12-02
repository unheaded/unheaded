<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-DECOY-HOSTS BATTLE PLAN: 12 Phases, 140 Steps (plus two plan-only sections)

**Date**: 2026-12-01
**Sprint**: S-DECOY-HOSTS: ADR-154's decoy hosts, several addresses, each a believable machine; built on a branch and left off
**Prerequisite**: the tripwire review's R7 done (alert mode on east, the drill run) or explicitly waived; `develop` clean apart from `?? demos/doom/`; the answers below
**Target**: `cmd/honeypot` serves three personas (router, bastion, web) from a `personas:` list, each in its own network namespace under its own account with no capability and no egress; a canary `uhk_` key that every Unheaded service refuses and reports; all of it proven in throwaway namespaces, nothing installed on any host
**Estimated Duration**: 8 to 11 hours of work over 2 or 3 sessions, unattended
**Agent Strategy**: one coordinator (Claude). Phases 2, 3, 4 and 5 are independent once Phase 1 is in and may run in any order; 6 needs 1; 8 needs 2 to 7
**Commit Cadence**: every 5 steps, at every exit gate, before every skip; signed (`--no-gpg-sign` when gpg times out with Stevie away, re-signed later with `scripts/resign-unpushed.py`); stage named files only
**Stuck Protocol**: skip after 3x the step's estimate or 2 failed debug attempts; write `[STUCK]`, commit, go on with the next independent step. Stevie's rule for this run: "Revert, note, go on": nothing here is live, so a revert is a `git revert` on the branch

## Answers this plan is built on (asked ahead; none are open)

| Source | Ruled |
|---|---|
| ADR-154 D1 | goes ahead after the tripwire review |
| D2 | option A: a small routed network behind west first |
| D3 | the eight decoys on east's own address stay until the personas are live, then go (not in this plan: nothing goes live) |
| D4 | the fake shell keeps typed commands escaped, 256 octets each, 200 a session, 90 days (its own retention class) |
| D5 | `root`/`root` is taken on the third try |
| D6 | no real maker's name, page or artwork in the repository; a host's own file may name what it likes |
| D7 | the web persona announces Apache 2.4.49 |
| D8 | a touch, a taken bait or a read: one page per source and hour; the canary key used: at once |
| D9 | the same `cmd/honeypot`, a `personas:` list beside `decoys:`, every key optional, all off as shipped |
| Addresses (2026-11-28) | default `10.99.13.0/29` and `fd00:dead:beef:13::/64`, "but allow it to also be configurable sort of like a dhcp range where you could allocate it on the same subnet as the host if desired" |
| Build (2026-11-28) | "Plan, then build, off": on a branch; nothing installed on east, no network made until Stevie looks |
| If stuck (2026-11-28) | revert what was changed, write it down, go on with the next independent step; nothing pushed |
| Standing | least privilege and resilience (`feedback_least_privilege_design`, `feedback_design_for_resilience`); no new third-party module; credentials never in the repository; the canary key is made on a host, never committed |

## LEGEND

[B] Bash · [V] verification, must pass · [D] debug, only if the step before failed · [W] write a file · [R] read · [S] sudo · [P] parallel with other [P] steps · [C] commit · [STUCK] skipped by the Skip Protocol · [BLOCKED] waits on a [STUCK] step

Paths: `R=/home/govan/tmp/unheaded` (main checkout, never switched), `W=/home/govan/tmp/wt/decoys` (this plan's worktree), `T=$CLAUDE_JOB_DIR/tmp` (scratch).

## DEPENDENCY MAP

```
P0 preflight ─► P1 config + address pool ─┬─► P2 router ──┐
                                           ├─► P3 bastion ─┤
                                           ├─► P4 web ─────┼─► P8 kernel proof ─► P9 alerts ─► P10 docs ─► P11 hand-off
                                           └─► P6 netplan ─┤
                    P5 canary (pkg/auth) ─────────────────┤
                    P7 units + accounts ───────────────────┘
```
Critical path: P0 → P1 → P4 → P8 → P9 → P10 → P11.

---

## PHASE 0: PREFLIGHT (Steps 1-8)

**Goal**: a worktree on a new branch, the tools present, the honeypot's tests green before anything changes.
**Prerequisite**: none · **Time**: 10 min · **Agent**: Coordinator

- [ ] **Step 1** [B] ~30s: State of the main checkout
  ```bash
  cd /home/govan/tmp/unheaded && git status --short && git log -1 --format='%h %s'
  ```
- [ ] **Step 2** [V] ~10s: only `?? demos/doom/` untracked, nothing modified. If not → STOP: never stash Stevie's work.
- [ ] **Step 3** [B] ~30s: Worktree and branch
  ```bash
  git -C /home/govan/tmp/unheaded worktree add -b feat/decoy-hosts /home/govan/tmp/wt/decoys develop
  ```
- [ ] **Step 4** [B] ~30s: Tools
  ```bash
  for t in go ip nft python3 ssh setpriv unshare curl; do command -v $t >/dev/null && echo "$t ok" || echo "$t MISSING"; done; sudo -n true && echo "sudo ok"
  ```
- [ ] **Step 5** [V] ~10s: all ok. A missing tool → STOP (nothing new is installed without Stevie).
- [ ] **Step 6** [B] ~1m: Baseline
  ```bash
  cd /home/govan/tmp/wt/decoys && go test ./cmd/honeypot/ ./pkg/auth/ 2>&1 | tail -3
  ```
- [ ] **Step 7** [V] ~10s: both `ok`. If not → the failure is not this plan's: note it, STOP.
- [ ] **Step 8** [V]: **PHASE 0 EXIT GATE**: worktree on `feat/decoy-hosts`, tools present, tests green.

## PHASE 1: CONFIG AND THE ADDRESS POOL, TEST FIRST (Steps 9-24)

**Goal**: `personas:` in `/etc/unheaded/honeypot.yaml`, strict like the rest, and an address pool that hands each persona one address the way a DHCP range does.
**Prerequisite**: P0 · **Time**: 75 min · **Agent**: Coordinator

Shape (every key optional; `personas: []` as shipped, D9):
```yaml
persona_net:
  mode: routed              # routed: a block of its own, behind this host (D2 A); host_subnet: addresses on the host's own LAN
  v4: 10.99.13.0/29         # pool, like a DHCP range: a prefix, or first-last ("10.10.20.200-10.10.20.207" in host_subnet mode)
  v6: fd00:dead:beef:13::/64
  parent: ""                # host_subnet only: the interface the addresses live on (macvlan on wired, ipvlan on Wi-Fi)
personas:
  - {name: router,  kind: router,  enabled: false}   # address: optional, else the next free one in the pool
  - {name: bastion, kind: bastion, enabled: false}
  - {name: web,     kind: web,     enabled: false}
```

- [ ] **Step 9** [W] ~10m: `cmd/honeypot/persona_config_test.go`, red first. Cases: the shipped file has `personas: []`; an empty file gives the defaults; unknown key refused; kind outside `router|bastion|web` refused; two personas with one name, or one address, refused; an address outside the pool refused; a pool of a /31 or larger than a /24 (v4) refused; `first-last` with first after last refused; `host_subnet` without `parent` refused, `routed` with `parent` refused; a pool overlapping the host's own addresses in `routed` mode refused (checked at `check`, not at parse); more than 16 personas refused; a persona name that is not `^[a-z][a-z0-9-]{0,15}$` refused (it becomes an account and a netns name).
- [ ] **Step 10** [B] ~30s: `go test ./cmd/honeypot/ -run Persona` → fails to build.
- [ ] **Step 11** [W] ~20m: `cmd/honeypot/persona_config.go`: types `PersonaNet`, `Persona`, `Pool` (`ParsePool(string) (Pool, error)`: a prefix or `first-last`, `netip` only), validation in `Config.validate`.
- [ ] **Step 12** [B] ~30s: `go test ./cmd/honeypot/ -run Persona -v 2>&1 | tail -20`
- [ ] **Step 13** [V]: all pass. If not → Step 14.
- [ ] **Step 14** [D] ~5m: read the first failure; fix the code, never the case (a case is changed only if it contradicts the answers above).
- [ ] **Step 15** [C]: commit `[PLAN S-DECOY-HOSTS] Steps 9-15: personas config, red then green`.
- [ ] **Step 16** [W] ~10m: `persona_pool_test.go`: allocation. The pool hands out addresses in order, skips the network and broadcast in v4, skips any address named explicitly, never hands one out twice, is stable (the same config gives the same addresses across restarts: allocation is by list position, not by time), and says "pool exhausted" with the persona's name.
- [ ] **Step 17** [W] ~10m: `func (n PersonaNet) Assign([]Persona) (map[string]Addrs, error)`.
- [ ] **Step 18** [B] ~30s: `go test ./cmd/honeypot/ -run 'Persona|Pool' 2>&1 | tail -5`
- [ ] **Step 19** [V]: pass.
- [ ] **Step 20** [W] ~5m: `deploy/honeypot/honeypot.yaml`: the `persona_net` block and `personas: []`, one comment line per key; `TestConfigShippedFileIsTheDefaults` stays green.
- [ ] **Step 21** [W] ~5m: `honeypot check` prints each persona with its address, kind and account (`unheaded-hp-<name>`), and refuses an overlap with the host's addresses in `routed` mode (reads `net.InterfaceAddrs`).
- [ ] **Step 22** [B] ~1m: `go vet ./cmd/honeypot/ && go test ./cmd/honeypot/ 2>&1 | tail -2`
- [ ] **Step 23** [C]: commit.
- [ ] **Step 24** [V]: **PHASE 1 EXIT GATE**: config and pool tested; the shipped file is the defaults; `personas: []` changes nothing the honeypot does today (its existing tests pass unchanged).

## PHASE 2: THE ROUTER PERSONA (Steps 25-38) [P]

**Goal**: ports 80 and 23 that look like a small home router; default credentials (`admin`/`admin`, `admin`/`password`) are taken, then a status page whose DHCP table names the other personas.
**Prerequisite**: P1 · **Time**: 60 min · **Agent**: Coordinator

- [ ] **Step 25** [W] ~10m: `persona_router_test.go`: the login page is served at `/`; a wrong password gives the page again with "Login failed" and counts `unheaded_honeypot_auth_attempts_total{decoy="router",method="http-form"}`; a default pair gives a session page with uptime, firmware, and a DHCP table listing the other enabled personas by their names and addresses; nothing is read from or written to disk; a body over `read_bytes` ends the connection; the password typed is logged only as an HMAC and a length (H3); no maker's name or artwork (D6): a test greps the served pages for a list of real vendor names and fails on any.
- [ ] **Step 26** [B] ~30s: `go test ./cmd/honeypot/ -run Router` → red.
- [ ] **Step 27** [W] ~25m: `persona_router.go`: `net/http` handlers on the persona's listener (one `http.Server` per persona, `ReadHeaderTimeout`, `MaxHeaderBytes`, the honeypot's limits), templates as Go constants, no file served; telnet on 23 prints a generic `login:` and refuses after three tries.
- [ ] **Step 28** [B] ~30s: `go test ./cmd/honeypot/ -run Router -v 2>&1 | tail -15`
- [ ] **Step 29** [V]: pass. If not → Step 30.
- [ ] **Step 30** [D] ~5m: one fix per failure; twice and still red → Skip Protocol.
- [ ] **Step 31** [B] ~5m: `go test -race ./cmd/honeypot/ -run Router` (concurrent logins)
- [ ] **Step 32** [V]: no race.
- [ ] **Step 33** [C]: commit.
- [ ] **Step 34** [W] ~10m: `FuzzRouterForm`: any form body, any header; never panics, never echoes an input byte that is not printable ASCII, response under 16 KiB.
- [ ] **Step 35** [B] ~1m: `go test ./cmd/honeypot/ -run '^$' -fuzz FuzzRouterForm -fuzztime 60s 2>&1 | tail -3`
- [ ] **Step 36** [V]: PASS. A crasher → fix, keep the corpus file, rerun.
- [ ] **Step 37** [C]: commit.
- [ ] **Step 38** [V]: **PHASE 2 EXIT GATE**: router tests, race and fuzz green.

## PHASE 3: THE BASTION PERSONA (Steps 39-56) [P]

**Goal**: SSH on 22 with an OpenSSH-like banner; `root`/`root` taken on the third try (D5); then a fake shell that is a table of answers: no exec, no file, no forwarding.
**Prerequisite**: P1 · **Time**: 90 min · **Agent**: Coordinator

- [ ] **Step 39** [W] ~15m: `persona_bastion_test.go` (uses `golang.org/x/crypto/ssh`, already in `go.mod`, as client): the first two `root`/`root` attempts fail, the third succeeds; another pair never succeeds; any password other than the bait is logged as HMAC and length only; the session's commands are logged escaped, each cut at 256 octets, at most 200 a session (D4); `direct-tcpip`, `tcpip-forward`, `auth-agent`, `x11`, `subsystem sftp` and `exec scp ...` are refused; an unknown command answers `bash: <cmd>: command not found` with the name escaped; `exit` ends it; the session ends after 5 minutes or 64 KiB in.
- [ ] **Step 40** [B] ~30s: `go test ./cmd/honeypot/ -run Bastion` → red.
- [ ] **Step 41** [W] ~30m: `persona_bastion.go` on the existing SSH decoy code (`ssh.go`): the `PasswordCallback` counts per source and connection; a `shell` channel served by `fakeshell.go`.
- [ ] **Step 42** [W] ~20m: `fakeshell.go`: a line editor (printable ASCII, backspace, Ctrl-C, Ctrl-D), a prompt `root@bastion:~# `, and the answers: `id`, `whoami`, `uname -a`, `hostname`, `pwd`, `ls`/`ls -la` (a fixed home with `.bash_history`, `.ssh/config` naming `web`), `cat` of those files only, `ps`, `w`, `uptime`, `ip a` (its own address), `history`. **No call to `os/exec`, `os.Open`, or `syscall` in this file**: a test parses `fakeshell.go` with `go/parser` and fails if any of those packages is imported (P1 of ADR-154).
- [ ] **Step 43** [B] ~30s: `go test ./cmd/honeypot/ -run 'Bastion|FakeShell' -v 2>&1 | tail -20`
- [ ] **Step 44** [V]: pass. If not → Step 45.
- [ ] **Step 45** [D] ~5m: fix; twice → Skip Protocol.
- [ ] **Step 46** [C]: commit.
- [ ] **Step 47** [W] ~10m: `FuzzFakeShell`: any byte stream in; never panics, output printable ASCII plus CR/LF only, never more than 4 KiB per line typed.
- [ ] **Step 48** [B] ~1m: `go test ./cmd/honeypot/ -run '^$' -fuzz FuzzFakeShell -fuzztime 90s 2>&1 | tail -3`
- [ ] **Step 49** [V]: PASS.
- [ ] **Step 50** [B] ~1m: `go test -race ./cmd/honeypot/ -run Bastion`
- [ ] **Step 51** [V]: no race.
- [ ] **Step 52** [C]: commit.
- [ ] **Step 53** [W] ~10m: `TestSessionLogBounds` holds D4's numbers (256 octets, 200 lines). The session lines live in the host's journal, not the Well: D4's 90 days is a journald note in `wiki/Tripwire.md` (P10), not a `classes.yaml` row.
- [ ] **Step 54** [B] ~30s: `go test ./cmd/honeypot/ -run SessionLogBounds`
- [ ] **Step 55** [V]: pass.
- [ ] **Step 56** [V]: **PHASE 3 EXIT GATE**: bastion, fake shell, race and fuzz green; the no-exec test green.

## PHASE 4: THE WEB PERSONA AND THE CANARY KEY (Steps 57-74) [P]

**Goal**: an "Apache/2.4.49" server whose path traversal (`/cgi-bin/.%2e/.%2e/...`) reaches an in-memory home with `.bash_history`, `.ssh/config` naming `bastion`, and `.env` holding the canary key; no file system behind it.
**Prerequisite**: P1 · **Time**: 75 min · **Agent**: Coordinator

- [ ] **Step 57** [W] ~15m: `persona_web_test.go`: `Server: Apache/2.4.49 (Unix)` on every reply; `/` an "It works!" page; the traversal of CVE-2021-41773 in its known encodings (`.%2e/`, `%2e%2e/`, `.%%32%65/`) reaches `/home/deploy/{.bash_history,.ssh/config,.env}` and `/etc/passwd` (a fixed fake); any other path 404 in Apache's own wording; every read of `.env` counts `unheaded_honeypot_bait_read_total{decoy="web",bait="env"}`; the canary key in `.env` is the one in the state directory (`canary.key`), never a constant; HEAD and OPTIONS behave like Apache; no `os.Open` or `http.FileServer` anywhere in `persona_web.go` (a `go/parser` test, as Step 42).
- [ ] **Step 58** [B] ~30s: `go test ./cmd/honeypot/ -run Web` → red.
- [ ] **Step 59** [W] ~25m: `persona_web.go`: a fixed `map[string]string` of files; a path normaliser that undoes the encodings the bug undid, then looks the result up in the map.
- [ ] **Step 60** [W] ~10m: `canary.go`: at first start, in `state_dir` (0700, the persona's account): `canary.key` (0600) = `uhk_` + 32 random bytes in the key format `pkg/auth` parses, and `canary.sha256` (0644): the hash the auth layer reads (P5). Never logged, never sent anywhere.
- [ ] **Step 61** [B] ~30s: `go test ./cmd/honeypot/ -run 'Web|Canary' -v 2>&1 | tail -20`
- [ ] **Step 62** [V]: pass. If not → Step 63.
- [ ] **Step 63** [D] ~5m: fix; twice → Skip Protocol.
- [ ] **Step 64** [C]: commit.
- [ ] **Step 65** [W] ~10m: `FuzzWebPath`: any request line; never panics; never answers 200 for a path outside the map; never reads a file (`testing` with a `fs` hook that fails the test if called).
- [ ] **Step 66** [B] ~1m: `go test ./cmd/honeypot/ -run '^$' -fuzz FuzzWebPath -fuzztime 90s 2>&1 | tail -3`
- [ ] **Step 67** [V]: PASS.
- [ ] **Step 68** [B] ~1m: secrets gates on the tree (the canary must never be in it)
  ```bash
  cd /home/govan/tmp/wt/decoys && PATH=/var/tmp/unheaded-sprint/civenv/bin:$HOME/.local/bin:$PATH bash scripts/check-secrets-baseline.sh | tail -2 && gitleaks detect --no-banner --source . 2>&1 | tail -2
  ```
- [ ] **Step 69** [V]: no finding. A finding → the fixture holds a key-shaped string: make it `uhk_TEST...` of the wrong length, as `pkg/auth`'s tests do.
- [ ] **Step 70** [C]: commit.
- [ ] **Step 71** [W] ~5m: the `.ssh/config` and `.bash_history` name the other personas by the names in the config (D6: no real host names).
- [ ] **Step 72** [B] ~30s: `go test ./cmd/honeypot/ 2>&1 | tail -2`
- [ ] **Step 73** [V]: pass.
- [ ] **Step 74** [V]: **PHASE 4 EXIT GATE**: web persona, canary files, fuzz green, no secret in the tree.

## PHASE 5: THE CANARY IN THE AUTH LAYER (Steps 75-88) [P]

**Goal**: every Unheaded service refuses the canary key like any bad key and, unlike any other, reports its use at once: who used it, where, from which address.
**Prerequisite**: P0 · **Time**: 60 min · **Agent**: Coordinator

Design (no migration, no new store): `pkg/auth` reads canary hashes from `AUTH_CANARY_FILE` (default `/etc/unheaded/auth/canary.sha256`, one hex SHA-256 a line, root-owned 0644; a host copies each persona's `canary.sha256` there). A presented `uhk_` key whose SHA-256 is listed: 401 as for an unknown key (the user learns nothing), plus an `audit.*` event `auth.canary_used` and `unheaded_auth_canary_used_total{service}`. Checked before the store, so it works with every store and with none.

- [ ] **Step 75** [W] ~15m: `pkg/auth/canary_test.go`: a listed key is refused with the same status and body as an unknown key (a test compares them byte for byte); the counter rises; the audit event carries service, path, source address, and no key; an unlisted key goes on to the store as before; a missing file means no canaries, logged once at start; a file that is not 64-hex lines is refused at start (fail closed: the service does not start); the file is re-read when its mtime changes (no restart to add a canary).
- [ ] **Step 76** [B] ~30s: `go test ./pkg/auth/ -run Canary` → red.
- [ ] **Step 77** [W] ~25m: `pkg/auth/canary.go` and the call in the API key authenticator before the store lookup.
- [ ] **Step 78** [B] ~1m: `go test -race ./pkg/auth/ 2>&1 | tail -3`
- [ ] **Step 79** [V]: pass, no race. If not → Step 80.
- [ ] **Step 80** [D] ~5m: fix; twice → Skip Protocol.
- [ ] **Step 81** [C]: commit.
- [ ] **Step 82** [B] ~5m: every service still builds and its auth tests pass
  ```bash
  cd /home/govan/tmp/wt/decoys && go build ./... && go test ./pkg/auth/... ./pkg/bff/... ./cmd/kanban-app/ ./cmd/dashboard-backend/ 2>&1 | grep -v '^ok' | head
  ```
- [ ] **Step 83** [V]: nothing printed but `?` lines.
- [ ] **Step 84** [W] ~5m: `wiki/Service-Auth.md`: "Canary keys": what it is, the file, what a hit does, how to add one.
- [ ] **Step 85** [B] ~1m: `PATH=/var/tmp/unheaded-sprint/civenv/bin:$HOME/go/bin:$PATH bash scripts/check-http-auth.sh | tail -1`
- [ ] **Step 86** [V]: PASS.
- [ ] **Step 87** [C]: commit.
- [ ] **Step 88** [V]: **PHASE 5 EXIT GATE**: canary refused and reported in every store mode; all services build.

## PHASE 6: THE NETWORK PLAN, RENDERED NOT APPLIED (Steps 89-100) [P]

**Goal**: `honeypot persona-net render` prints the exact `ip` and `nft` commands that make each persona's namespace, address and egress block; `honeypot persona-net check` says what it would do. Nothing runs them in this plan except the throwaway test (P8).
**Prerequisite**: P1 · **Time**: 60 min · **Agent**: Coordinator

Per persona `p`: netns `hp-p`; `routed`: a veth pair `hp-p-h`/`hp-p-n`, the persona's address on `hp-p-n`, a /32 (/128) route on the host to it, the host's forwarding for the block only; `host_subnet`: a macvlan (wired) or ipvlan L2 (Wi-Fi: one MAC, ADR-154's limit) on `parent` moved into the netns. Inside each netns: `net.ipv4.ip_unprivileged_port_start=0` (no capability needed for 22, 23, 80), and an nft table that accepts established and drops every new outbound flow (P3 of ADR-154).

- [ ] **Step 89** [W] ~15m: `persona_net_test.go`: golden output for both modes; every name and address in the output passed through `netip`/the name regex (no shell metacharacter can appear); `down` undoes `up` exactly; the egress table has `ct state new drop` on output and nothing that accepts new outbound.
- [ ] **Step 90** [B] ~30s: red.
- [ ] **Step 91** [W] ~25m: `persona_net.go`: `render(cfg, mode) []string` and the `persona-net render|check` subcommands (`pkg/cmdline`).
- [ ] **Step 92** [B] ~30s: `go test ./cmd/honeypot/ -run PersonaNet -v 2>&1 | tail -10`
- [ ] **Step 93** [V]: pass.
- [ ] **Step 94** [C]: commit.
- [ ] **Step 95** [B] ~1m: `nft -c` on the rendered egress table, in a throwaway netns only
  ```bash
  cd /home/govan/tmp/wt/decoys && go build -o $CLAUDE_JOB_DIR/tmp/honeypot ./cmd/honeypot && $CLAUDE_JOB_DIR/tmp/honeypot persona-net render -config deploy/honeypot/honeypot.yaml -egress-only > $CLAUDE_JOB_DIR/tmp/egress.nft; sudo -n unshare --net nft -c -f $CLAUDE_JOB_DIR/tmp/egress.nft && echo "nft -c ok"
  ```
- [ ] **Step 96** [V]: `nft -c ok`.
- [ ] **Step 97** [W] ~5m: the man page (`scripts/gen-man.sh --write`).
- [ ] **Step 98** [B] ~30s: `bash scripts/gen-man.sh | tail -1`
- [ ] **Step 99** [C]: commit.
- [ ] **Step 100** [V]: **PHASE 6 EXIT GATE**: rendering tested in both modes; nothing applied to a host.

## PHASE 7: ACCOUNTS AND UNITS, WRITTEN NOT INSTALLED (Steps 101-110) [P]

**Goal**: one account per persona, a root oneshot that makes a persona's network and a template unit that serves it with nothing.
**Prerequisite**: P1 · **Time**: 40 min · **Agent**: Coordinator

- [ ] **Step 101** [W] ~5m: `deploy/sysusers.d/unheaded.conf`: `unheaded-hp-router`, `unheaded-hp-bastion`, `unheaded-hp-web` (nologin, no home).
- [ ] **Step 102** [W] ~10m: `deploy/systemd/unheaded-honeypot-net@.service`: oneshot, root, `ExecStart=/usr/local/sbin/honeypot persona-net up %i`, `ExecStop=... down %i`, `RemainAfterExit=yes`, the hardening the unit gates want.
- [ ] **Step 103** [W] ~10m: `deploy/systemd/unheaded-honeypot@.service`: `User=unheaded-hp-%i`, `NetworkNamespacePath=/run/netns/hp-%i`, `Requires=` and `After=` the net unit, `CapabilityBoundingSet=` empty, `NoNewPrivileges=yes`, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`, `StateDirectory=unheaded/honeypot/%i` 0700, `MemoryMax`, `GOMEMLIMIT`, `ExecStart=/usr/local/sbin/honeypot persona serve %i`.
- [ ] **Step 104** [B] ~2m: the unit gates
  ```bash
  cd /home/govan/tmp/wt/decoys && export PATH=/var/tmp/unheaded-sprint/civenv/bin:$HOME/go/bin:$PATH; for g in check-unit-flags check-unit-ceilings check-unit-start-limits; do bash scripts/$g.sh >/dev/null 2>&1; echo "$? $g"; done
  ```
- [ ] **Step 105** [V]: three `0`. If not → Step 106.
- [ ] **Step 106** [D] ~5m: add what the gate names; never a baseline row without Stevie.
- [ ] **Step 107** [B] ~1m: `systemd-analyze verify` on copies in a scratch directory (`SYSTEMD_UNIT_PATH=$CLAUDE_JOB_DIR/tmp/units`)
- [ ] **Step 108** [V]: no error naming these units.
- [ ] **Step 109** [C]: commit.
- [ ] **Step 110** [V]: **PHASE 7 EXIT GATE**: accounts and units written, gates green, nothing installed.

## PHASE 8: PROOF IN A REAL KERNEL, THROWAWAY ONLY (Steps 111-124)

**Goal**: `scripts/test-honeypot-personas.sh` (sudo) builds "west" and three personas in throwaway namespaces, as `test-tripwire-nft.sh` does, and proves every claim; nothing on the host is touched.
**Prerequisite**: P2-P7 · **Time**: 90 min · **Agent**: Coordinator

- [ ] **Step 111** [W] ~40m: the script. Namespaces `tw-w` (west, the attacker's seat) and the personas' own via `persona-net up` with a temporary config; accounts played by `setpriv --reuid` to unused uids (the real accounts are not created). Checks, each `[PASS]`/`[FAIL]`:
  1. from `tw-w`: router 80 answers its login, a default pair gets the DHCP table naming bastion and web; 23 says `login:`;
  2. bastion: `root`/`root` refused twice, taken the third time; `id` answers; `ssh -L` refused; `scp` refused; a command typed is in the journal capture escaped;
  3. web: the traversal reads `.env`; the key in it equals `canary.key`; `bait_read_total` rose;
  4. the canary: a test HTTP service built with `pkg/auth` and `AUTH_CANARY_FILE` pointing at the persona's `canary.sha256` refuses the key with 401 and counts `canary_used_total` once;
  5. egress: from inside each persona's netns, a new outbound TCP and UDP flow fails; established replies work;
  6. privilege: each persona's process has `CapEff 0`, `NoNewPrivs 1`, its own uid; it cannot open a file outside its state directory;
  7. `persona-net down` leaves no namespace, link, route or table.
- [ ] **Step 112** [B] ~5m: `sudo -n env SUDO_USER=govan bash scripts/test-honeypot-personas.sh 2>&1 | tail -40`
- [ ] **Step 113** [V]: `all checks pass`. If not → Step 114.
- [ ] **Step 114** [D] ~10m: the first `[FAIL]`: fix code, not the check; rerun; twice → Skip Protocol for that check only (the others still prove what they prove).
- [ ] **Step 115** [B] ~1m: nothing left behind
  ```bash
  ip netns list | grep -E '^(hp-|tw-)' ; ip -o link | grep -E 'hp-[a-z]+-(h|n)' ; sudo -n nft list tables | grep -i persona ; echo "residue check done"
  ```
- [ ] **Step 116** [V]: only `residue check done`.
- [ ] **Step 117** [C]: commit.
- [ ] **Step 118** [W] ~10m: register the script in `scripts/check-gates-can-fail.sh` with a provocation (the fake shell's `os/exec` ban removed, or the egress drop rendered as accept) and in `scripts/ci-local.sh` (sudo-gated, like the tripwire's).
- [ ] **Step 119** [B] ~5m: `./scripts/check-gates-can-fail.sh --only test-honeypot-personas 2>&1 | tail -3`
- [ ] **Step 120** [V]: `PASS: 1 gate(s) proven to fail`.
- [ ] **Step 121** [C]: commit.
- [ ] **Step 122** [B] ~3m: the honeypot's own existing test still passes: `sudo -n env SUDO_USER=govan bash scripts/test-tripwire-nft.sh 2>&1 | tail -1`
- [ ] **Step 123** [V]: `all checks pass`.
- [ ] **Step 124** [V]: **PHASE 8 EXIT GATE**: every claim of ADR-154 proven in throwaway namespaces; nothing on the host changed.

## PHASE 9: ALERTS, WRITTEN NOT LOADED (Steps 125-131)

**Goal**: D8's pages as rules with tests, held like the tripwire's were until Stevie looks.
**Prerequisite**: P8 · **Time**: 40 min · **Agent**: Coordinator

- [ ] **Step 125** [W] ~15m: `monitoring/prometheus/rules/decoys.yml`: `DecoyTouched`, `DecoyBaitTaken` (a default or `root` login taken), `DecoyBaitRead` (`.env` read): one alert per source and hour via `group_by` in Alertmanager (not by source label: no attacker text in labels); `CanaryKeyUsed`: at once, from `unheaded_auth_canary_used_total` on any service.
- [ ] **Step 126** [W] ~10m: `rules/tests/decoys_test.yml`: each fires on a rise and on a series that first appears above 0, and not otherwise.
- [ ] **Step 127** [W] ~5m: `observability/alerting/policy.yaml`: the four as `urgency: page`, `CanaryKeyUsed` on `immediate`. **The rule file is not added to `prometheus.yml`'s `rule_files` in this plan**: it is loaded when Stevie says.
- [ ] **Step 128** [B] ~8m: `PATH=/var/tmp/unheaded-sprint/civenv/bin:$HOME/go/bin:$PATH timeout 700 bash scripts/check-prometheus-rules.sh 2>&1 | tail -3; go test ./cmd/alert-policy/`
- [ ] **Step 129** [V]: rc 0, tests ok. If the keep list complains → `python3 scripts/gen-prom-keep-list.py` and rerun.
- [ ] **Step 130** [C]: commit.
- [ ] **Step 131** [V]: **PHASE 9 EXIT GATE**: rules and tests green; nothing loaded.

## PHASE 10: DOCUMENTS (Steps 132-136)

**Goal**: the wiki says how to turn it on, and ADR-154 says what was built.
**Prerequisite**: P9 · **Time**: 30 min · **Agent**: Coordinator

- [ ] **Step 132** [W] ~15m: `wiki/Tripwire.md` "Decoy hosts": the keys, the two address modes, the accounts, the units, the canary file, how to enable one persona, how to see a session, the D4 numbers and journald's retention, the switch-off.
- [ ] **Step 133** [W] ~5m: ADR-154: a "Built, off (date)" section: what exists, on which branch, what is not installed, what the next step is.
- [ ] **Step 134** [W] ~5m: `docs/adr/ADR-INDEX.md` row status; `CLAUDE.md` only if a convention changed.
- [ ] **Step 135** [C]: commit.
- [ ] **Step 136** [V]: **PHASE 10 EXIT GATE**: docs written; no host name, MAC or real address in them.

## PHASE 11: HAND-OFF (Steps 137-140)

**Goal**: the branch ready for Stevie's look, the whole suite green on it.
**Prerequisite**: P10 · **Time**: 2 h wall (mostly the gates) · **Agent**: Coordinator

- [ ] **Step 137** [B] ~90m (background): the whole suite, every gate, the full meta-gate, on the branch
  ```bash
  bash $CLAUDE_JOB_DIR/tmp/all.sh /home/govan/tmp/wt/decoys
  ```
- [ ] **Step 138** [V]: Go suite and gates green but the known ones (`check-tool-freshness` while oxlint and pyyaml wait for Stevie); meta-gate PASS. Any other red → fix on the branch, rerun that gate.
- [ ] **Step 139** [W] ~10m: `~/tmp/next.md` and the review sheet: branch, head, what was proven, what is not installed, the three things Stevie decides next (merge; enable on east and with which persona first; D3's removal of east's own-address decoys).
- [ ] **Step 140** [V]: **PLAN EXIT GATE**: `feat/decoy-hosts` committed, unmerged, nothing installed; STUCK report written if any step was skipped.

---

## PLAN ONLY: ADR-155, TRACING ON A SIGNED GRANT

Not built in this run (Stevie, 2026-11-28: "Plan both, build neither"). For the session that builds it:

**First, ask** (open in ADR-155): (a) the longest grant the settings page may set; (b) the key the dashboard signs grants with: its own ML-DSA-65 key held by `dashboard-backend`, enrolled in Wotan's `topics.signing_keys` for `config.trace.` only (recommended).

**Then, in this order:**
1. `cmd/trace-collector-go`: an idle mode (no BPF loaded, no kprobe; metrics and the Wotan subscription only) as the default; `always_on: true` in its env file for the old behaviour, logged at start. Tests: idle loads nothing (a fake loader records calls).
2. The grant: `config.trace.grant` `{host, scope[], until, reason, id}` and revoke; the collector checks the signature itself (Wotan already delivers it), its host, `until` within the maximum, `id` unseen; loads only `scope`; unloads at `until` with no message; fails closed on any error. Fuzz the grant decoder.
3. The dashboard: a viewer's page asks `dashboard-backend` for a live view; it holds one lease per host (one stream for every viewer, Stevie's T2), renews while a viewer is there, lets it lapse after the last; signed with its own key on behalf of a person whose role allows it (RBAC, ADR-139 Addendum 4).
4. The settings page (ADR-139 Addendum 4): on, off, an end time, the parts, data to disk; its grant lasts until the time set.
5. East's collector gets its own identity, `trace-collector-east`, its own key and permissions (T5); its scrape target comes back.
6. Kernel proof in throwaway namespaces: idle loads nothing; a grant loads the named programs; expiry and revoke unload them; a forged grant is refused.

## PLAN ONLY: ADR-156, ZHEN STARTS ON A KEY QUORUM

Not built in this run. For the session that builds it:

**First, ask**: `max_start` (the ADR leaves it open; 12 h proposed). And whether the per-action device signature setting (default off in this lab) should be built in the same branch as the executor (`feat/zhen-executor`) or after its review.

**Then, in this order:**
1. `/etc/unheaded/zhen/start.yaml`: `min_keys` (2), `keys[]` with `pin` each, `max_start`, `require`; strict loader, tests.
2. `zhen start`: draws the challenge, has each plugged-in enrolled key sign it (`/usr/bin/ssh-keygen -Y sign -n zhen-start-v1`), posts `config.zhen.start`; first prove on the YubiKey 4 that `ecdsa-sk` over U2F works (ADR-156 "Not established" 1), with Stevie present.
3. Zhen's services: refuse to start without a valid grant; stop cleanly at `until` or on a revoke (S3); every start, stop and refusal to `audit.*`.
4. The executor branch: `per_action_device_signature` setting, default false here (S1).
5. Enrolment with Stevie: set the YubiKey 5's PIN, make both `sk` keys, write `keys[]`; one throwaway start.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A1. A throwaway namespace or link is left behind** (Step 116 fails)
1. `ip netns list | grep -E '^(hp-|tw-)' | xargs -r -n1 sudo -n ip netns del`
2. `ip -o link | awk -F': ' '/hp-[a-z]+-(h|n)/{print $2}' | cut -d@ -f1 | xargs -r -n1 sudo -n ip link del`
3. Rerun Step 115. Still there → note it in next.md; do not touch anything not named `hp-*`/`tw-*`.

**A2. A gate other than the known ones turns red on the branch**: fix on the branch; a gate that wants a baseline row → Skip Protocol, Stevie rules rows.

**A3. gpg times out**: commit with `--no-gpg-sign`; list the commits for `scripts/resign-unpushed.py` in next.md.

**A4. Anything would touch east, west's network, or a live unit**: STOP that step. This plan changes no host.

**A5. A canary-shaped string trips gitleaks**: it is a fixture; make it the wrong length; never add a `.gitleaksignore` line.

## APPENDIX B: AGENT ASSIGNMENT MATRIX

| Phase | Agent | Parallel | Needs | Time |
|---|---|---|---|---|
| 0 Preflight | Coordinator | no | - | 10m |
| 1 Config, pool | Coordinator | no | 0 | 75m |
| 2 Router | Coordinator | [P] | 1 | 60m |
| 3 Bastion | Coordinator | [P] | 1 | 90m |
| 4 Web, canary | Coordinator | [P] | 1 | 75m |
| 5 Auth canary | Coordinator | [P] | 0 | 60m |
| 6 Net plan | Coordinator | [P] | 1 | 60m |
| 7 Units | Coordinator | [P] | 1 | 40m |
| 8 Kernel proof | Coordinator, sudo | no | 2-7 | 90m |
| 9 Alerts | Coordinator | no | 8 | 40m |
| 10 Docs | Coordinator | no | 9 | 30m |
| 11 Hand-off | Coordinator | no | 10 | 2h wall |

Critical path: 0 → 1 → 3 → 8 → 9 → 10 → 11 (about 6.5 h of work plus the gates).

## APPENDIX C: QUICK REFERENCE

- Honeypot: `cmd/honeypot` (`config.go`, `server.go`, `ssh.go`, `metrics.go`, `nft.go`), shipped file `deploy/honeypot/honeypot.yaml`, wiki `wiki/Tripwire.md`, ADR-153 and ADR-154.
- Metrics: `unheaded_honeypot_connections_total{decoy}`, `..._auth_attempts_total{decoy,method}`, new `..._bait_read_total{decoy,bait}`, `unheaded_auth_canary_used_total{service}`. No address and no attacker text in any label.
- Kernel test pattern: `scripts/test-tripwire-nft.sh` (namespaces `e`/`w`, `as ACCOUNT CMD`, `delta COUNTER CMD`).
- Accounts: `unheaded-hp-<persona>`; netns `hp-<persona>`; veth `hp-<persona>-h` (host) / `-n` (netns).
- Defaults: pool `10.99.13.0/29`, `fd00:dead:beef:13::/64`; personas off.

---

*S-DECOY-HOSTS Battle Plan, forged 2026-12-01*
*12 phases. 140 steps. Three machines that are not there, a key that opens nothing, and a page the moment someone tries it.*
