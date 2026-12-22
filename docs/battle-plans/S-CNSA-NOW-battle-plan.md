<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-CNSA-NOW BATTLE PLAN: 13 Phases, 198 Steps

**Date**: 2026-12-10
**Sprint**: S-CNSA-NOW: the part of ADR-159 (CNSA 2.0 as the built-in crypto profile) and ADR-160 (crypto observability) that today's tools allow, built now; everything else listed with the best setting its tool has and a note saying what to move to. Plan 5 of `SPRINT-SERIES-2026-12-10.md`
**Prerequisite**: `develop` clean. Run after S-KEY-GATE and S-FEDERATE are merged, or before both, never beside them: all three change `cmd/unheaded-auth` and the users of `pkg/tls`
**Target**: on `feat/cnsa-now`, then `develop`: one policy file; Strict links negotiate `SecP384r1MLKEM1024` (or `MLKEM1024`) with `TLS_AES_256_GCM_SHA384`; browser-facing listeners prefer 1024, accept `X25519MLKEM768`, refuse classical-only; a P-384 CA for what browsers see and an ML-DSA-87 CA for links where both ends are ours; ML-DSA-87 on the standard library for signed state with ML-DSA-65 still verified for a stated window; SHA-384 and AES-256-GCM for new secrets and envelopes; every handshake, loaded certificate and signature counted and logged; huginn reports certificates, key ages, sshd, WireGuard and PostgreSQL; alert rules generated from the policy; an exception list with bump notes. Live on west and east: the rebuilt binaries, the collector and the rules. Reissuing certificates and rolling signing keys on the hosts is a sitting with Stevie (Phase 12 writes its checklist)
**Estimated Duration**: 30 to 38 hours over 5 to 7 sessions, unattended
**Agent Strategy**: one coordinator. After Phase 1: Phases 2 to 4 are a chain (TLS); Phase 5 (signatures), Phase 6 (hashes, secrets) and Phases 7 to 8 (telemetry) are independent of each other; Phase 9 needs 7 and 8; Phase 10 needs 2 to 6
**Commit Cadence**: every 5 steps, at every exit gate, before every skip; signed or `--no-gpg-sign`; files by name; never pushed
**Stuck Protocol**: skip after 3x a step's estimate or 2 failed debug attempts. Best effort is the rule of this plan: an item a tool cannot do becomes a row in the exception list with its reason, not a `[STUCK]`

## Answers this plan is built on (none are open)

| Source | Ruled |
|---|---|
| ADR-159 ruling 1 | Strict, both ends ours: `SecP384r1MLKEM1024` preferred, pure `MLKEM1024` also accepted, nothing else |
| Ruling 2 | browser-facing: the 1024 groups first, `X25519MLKEM768` allowed, a classical-only client refused |
| Ruling 3 | AES-256 on Go TLS 1.3 by reordering Go's suite list through `go:linkname`, guarded by a test and a runtime check |
| Ruling 4, ADR-160 | monitoring in two layers, A first. This plan builds layer A; layer B (the eBPF observer) is not in it |
| Ruling 5 | best effort: build what tools allow now; elsewhere the best the tool has, with a note to bump when a better alternative is vetted for that tool. No tool is replaced only to meet the profile |
| Stevie, 2026-12-10 | crypto monitoring belongs in monitoring, logging and alerting, "robust, resilient, permanent", not a script |
| ADR-105 | the inventory, its gates and the evidence seals stand; this plan changes decisions 1 and 11 only |
| Standing | one digest mail a day unless an intrusion detector pages; algorithm floors are fixed in code, thresholds are config keys in the wiki; never trade cryptographic strength for speed; no new third-party module; the wire format is frozen at 0x01 |

## Decisions this plan makes

| Step | Decision | Recommendation |
|---|---|---|
| 44 | Reorder Go's TLS 1.3 list, or cut it down to AES-256 only | Reorder (AES-256 first, the others kept) for the whole process, and make Strict links refuse any other suite in `VerifyConnection`. Outbound clients to other people's servers keep working; links we own fail loudly if the reorder is ever lost |
| 60 | One CA or two | Two: an ECDSA P-384 CA for anything a browser or a third-party tool verifies, an ML-DSA-87 CA for links where both ends are our Go binaries |
| 77 | How ML-DSA-65 leaves | Verify 65 and 87, sign with whatever parameter set the installed key has, refuse 65 after the date in the policy file (`accept_mldsa65_until`, default 2027-06-30). New keys are 87 |
| 97 | Old secrets and API-key hashes | Read both formats, write only the new one; nothing is rewritten in place |
| 137 | Privileged facts for huginn | A root-owned oneshot on a timer writes them to huginn's textfile directory; huginn itself gains no privilege |
| 150 | Which crypto alerts mail at once | None. All to the daily digest, `CryptoDowngradeRefused` included, until Stevie rules on ADR-160's first question |
| 176 | Whether the agent reissues certificates on the hosts | No. The agent deploys the binaries (which accept old and new), the collector and the rules. Reissuing changes the CA his browser trusts: a sitting |

## LEGEND

[B] Bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [CODE] · [TEST] written first, seen red · [PREFLIGHT] · [DECIDE] · [SECURITY] · [COMPLIANCE] · [LIVE] changes a host · [STEVIE] · [STUCK] / [BLOCKED]

```
R=/home/govan/tmp/unheaded
W=/home/govan/tmp/wt/cnsa-now                    # branch feat/cnsa-now
S=/home/govan/.local/state/unheaded/cnsa-now
CIV=/var/tmp/unheaded-sprint/civenv/bin
```
`go` commands run in `$W`. COMMIT, V-SUITE, V-GATES: Appendix C.

## SITUATION

Measured 2026-12-10 (`~/tmp/round-table-2026-12-10.md`): a Strict Go-to-Go handshake negotiates `X25519MLKEM768` with `TLS_AES_128_GCM_SHA256`; Go 1.27.4 ignores the order of `CurvePreferences` and fixes the TLS 1.3 suite order with AES-128 first; `crypto/mldsa`, `crypto/mlkem`, the TLS groups `SecP384r1MLKEM1024` and `MLKEM1024` and the ML-DSA signature schemes are in the standard library; `pkg/tls/ca.go` and `pkg/transport/mtls` make P-256 keys; ML-DSA-65 comes from `cloudflare/circl` in 20 non-test files; no alert rule mentions a certificate or a key's age; the WireGuard PSK is from 2026-10-27.

Callers of the two profiles today: `cmd/unheaded-auth`, `cmd/unheaded-daemon/lxd_rest.go`, `cmd/wiki-server`, `cmd/zhen-ui-front`, `pkg/tls/{server,setup}.go`, `pkg/transport/mtls`, `pkg/wotan-client`, `services/wotan/cmd/wotan/tls.go`.

## PREFLIGHT HYPOTHESES

| # | Hypothesis | Step | If false |
|---|---|---|---|
| H1 | Two Go peers restricted to `[SecP384r1MLKEM1024, MLKEM1024]` negotiate the hybrid | 6 | Strict lists the hybrid alone; the pure group goes to the exception list |
| H2 | A `go:linkname` to `crypto/tls.defaultCipherSuitesTLS13` builds with the repository's flags and reorders the negotiated suite | 7 | Step 44's override: no reorder; Strict links cannot meet AES-256 on Go; exception row with the bump note "when Go lets TLS 1.3 suites be ordered" |
| H3 | `x509.CreateCertificate` signs with an ML-DSA-87 key, and Go's TLS 1.3 completes a mutual handshake on such certificates | 8 | one P-384 CA for everything; exception row "ML-DSA certificates when Go's TLS takes them" |
| H4 | A circl ML-DSA-65 key and a `crypto/mldsa` key made from the same 32-byte seed have the same public key and verify each other's signatures | 9 | `pkg/crypto/mlsig` keeps circl for ML-DSA-65 verification only and uses the standard library for 87 |
| H5 | No stored size limit refuses a 4,627-byte signature or a 2,592-byte public key | 10 | each limit found is raised in Phase 5 with its test |
| H6 | Every client of a browser-facing listener offers a hybrid group (the Go health probe, Prometheus, VictoriaMetrics, Grafana's wget only to Grafana itself) | 11 | the client is named in `$S/classical-clients.txt` and handled in Phase 2 before the listener tightens |

## DEPENDENCY MAP

```
P0 ─► P1 policy file ─┬─► P2 key exchange ─► P3 AES-256 ─► P4 the two CAs ─┐
                      ├─► P5 ML-DSA-87 on the standard library ────────────┤
                      ├─► P6 SHA-384, AES-256-GCM for new secrets ─────────┼─► P10 inventory, exceptions, documents ─► P11 review, merge ─► P12 live, sitting checklist
                      └─► P7 handshake telemetry ─► P8 huginn's crypto facts ─► P9 rules from the policy ─┘
```

---

## PHASE 0: PREFLIGHT AND FOUR PROOFS (Steps 1-16)

**Goal**: each hypothesis is a throwaway program's output, not a belief.
**Time**: 1.5 h

- [x] **Step 1** [B] ~30s: `cd /home/govan/tmp/unheaded && git branch --show-current && git status --short && git log -1 --format='%h %s'`
- [x] **Step 2** [V] ~10s: `develop`, clean.
- [x] **Step 3** [B] ~30s: `git branch --no-merged develop --format='%(refname:short)' | grep -E 'key-gate|federate'` → nothing (neither is in flight). One listed → STOP: this plan waits for it.
- [x] **Step 4** [B] ~30s: `mkdir -p /home/govan/.local/state/unheaded/cnsa-now/proofs && git -C /home/govan/tmp/unheaded worktree add -b feat/cnsa-now /home/govan/tmp/wt/cnsa-now develop && cd /home/govan/tmp/wt/cnsa-now && go version && grep -n '^go \|^toolchain ' go.mod`
- [x] **Step 5** [W] ~5m: A scratch module in `$S/proofs` with the repository's `go` and `toolchain` lines, so the proofs build with the same compiler. Proof programs are never committed.
- [x] **Step 6** [PREFLIGHT] ~10m: H1: a program with a TLS 1.3 server and client on loopback, both with `CurvePreferences = [SecP384r1MLKEM1024, MLKEM1024]`, printing the negotiated group and suite; then the client with `[MLKEM1024]` alone; then with `[X25519MLKEM768]` alone (must fail). Output to `$S/proofs/h1.txt`.
- [x] **Step 7** [PREFLIGHT] ~15m: H2: the same program plus a file with `import _ "unsafe"` and `//go:linkname defaultCipherSuitesTLS13 crypto/tls.defaultCipherSuitesTLS13` (and the `NoAES` list) that puts `TLS_AES_256_GCM_SHA384` first in an `init`; build it with the flags `scripts/check-go-env.sh` requires (`GOFLAGS=-mod=readonly`) and print the negotiated suite. Output to `$S/proofs/h2.txt`. Also `go vet` on it.
- [x] **Step 8** [PREFLIGHT] ~20m: H3: a program that makes an ML-DSA-87 CA with `crypto/mldsa` and `x509.CreateCertificate`, a server and a client leaf under it, a mutual TLS 1.3 handshake, printing the peer certificate's signature algorithm and the handshake's signature scheme. Output to `$S/proofs/h3.txt`.
- [x] **Step 9** [PREFLIGHT] ~15m: H4: in `$W` (it needs circl, already in `go.mod`), a test file outside the tree run with `go test -overlay`: one seed, both libraries, compare public keys, sign with each and verify with the other, with the context string `unheaded/gungnir/seal/v2`. Output to `$S/proofs/h4.txt`.
- [x] **Step 10** [PREFLIGHT] ~10m: H5: `git grep -n -E '3309|1952|SignatureSize|MaxSig|maxSig' -- '*.go' '*.proto' '*.sql' | grep -v _test | cut -c1-140` → every constant that assumes ML-DSA-65's sizes, to `$S/size-limits.txt`.
- [x] **Step 11** [PREFLIGHT] ~15m: H6: every health check and scrape that reaches a first-party TLS listener: `grep -n -A3 'healthcheck' docker-compose.yml monitoring/docker-compose.yml | grep -E 'https|healthprobe|wget|curl'`, the scrape files under `monitoring/`, east's units. For each client, its TLS library and whether it offers a hybrid. To `$S/classical-clients.txt` (expected: none classical; Grafana's own wget talks to Grafana, not to us).
- [x] **Step 12** [V] ~2m: Write `$S/preflight.txt`: H1 to H6, each `holds` or `false` with the line that shows it.
- [x] **Step 13** [B] ~25m: V-SUITE with `D=$W TAG=baseline`; write `$S/baseline.txt`.
- [x] **Step 14** [B] ~2m: `go test ./pkg/tls/... ./pkg/transport/... ./pkg/gungnir/... ./pkg/wotansig/... 2>&1 | tail -6; scripts/check-pq-kex.sh && scripts/check-crypto-inventory.sh && echo GATES_OK`
- [x] **Step 15** [V] ~10s: all ok, `GATES_OK`.
- [x] **Step 16** [V]: **PHASE 0 EXIT GATE**: `$S/preflight.txt` complete. A false hypothesis changes the plan only as its row says.

## PHASE 1: ONE POLICY FILE (Steps 17-30)

**Goal**: `config/crypto-policy.yaml` and `pkg/cryptopolicy` state what is allowed per class of link and the thresholds; code floors cannot be loosened by the file.
**Prerequisite**: P0 · **Time**: 2.5 h

```yaml
# config/crypto-policy.yaml (shipped defaults; a host's copy is /etc/unheaded/crypto-policy.yaml)
version: 1
profile: cnsa2                     # the only profile; the floor is in code
links:
  strict:  {tls: ["1.3"], groups: [SecP384r1MLKEM1024, MLKEM1024], suites: [TLS_AES_256_GCM_SHA384], cert: [ML-DSA-87, ECDSA-P384]}
  browser: {tls: ["1.3"], groups: [SecP384r1MLKEM1024, MLKEM1024, X25519MLKEM768], suites: [TLS_AES_256_GCM_SHA384], cert: [ECDSA-P384]}
  outbound: {tls: ["1.3", "1.2"]}  # other people's servers: they choose; counted, never refused here
signatures: {sign: [ML-DSA-87], verify: [ML-DSA-87, ML-DSA-65], accept_mldsa65_until: 2027-06-30}
thresholds:
  cert_expiring_warn: 30d
  cert_expiring_urgent: 7d
  key_max_age: {wireguard_psk: 8d, service_token_key: 365d, signing_key: 730d}
exceptions: []                     # {what, link, until, reason}: a dated allowance, shown by every reader
```

- [x] **Step 17** [TEST] ~40m: `pkg/cryptopolicy/policy_test.go`, red first: the shipped file loads; strict YAML (unknown key refused); a file may remove an allowed value or shorten a threshold, and may not add a group, suite, version or algorithm outside the code's floor table (each such attempt is refused with the name); an exception needs all four fields and an `until` no more than 180 days ahead; an expired exception is ignored and reported; `accept_mldsa65_until` may be earlier than the default, never later than 2027-12-31.
- [x] **Step 18** [CODE] ~60m: `pkg/cryptopolicy/policy.go`: types, `Load(path)`, `Default()` (the embedded shipped file), `Floor` tables, `Allows(link, version, group, suite, certAlg) (ok bool, why string)`, `Exception(what, link, now)`.
- [x] **Step 19** [B][V] ~1m: `go test -race ./pkg/cryptopolicy/ 2>&1 | tail -3` → ok.
- [x] **Step 20** [TEST] ~10m: `FuzzPolicy`: never panics; never returns a policy that allows something outside the floor. 60 s, clean.
- [x] **Step 21** [W] ~10m: `config/crypto-policy.yaml` as above, embedded with `go:embed` from a copy the package owns (a test asserts the two files are identical).
- [x] **Step 22** [B][V] ~5m: Mutants: let a file add `X25519`; let `until` be a year ahead; accept an expired exception. Three red, to `$S/policy-mutants.txt`.
- [x] **Step 23** [CODE] ~20m: `UNHEADED_CRYPTO_POLICY` (default `/etc/unheaded/crypto-policy.yaml`; absent → the embedded default, logged once at start). A file that fails to load stops the binary: a policy that silently did not apply would be worse.
- [x] **Step 24** [B][V] ~1m: tests ok.
- [x] **Step 25** [W] ~25m: `wiki/Crypto-Policy.md` (new): the file key by key with defaults, what the floor is and why it cannot be lowered, how to write an exception, where it is read. Linked from `Home.md`, `_Sidebar.md`, `Post-Quantum-Key-Exchange.md`.
- [x] **Step 26** [B] ~2m: gosec on the package through its gate → zero.
- [x] **Step 27** [B][V] ~2m: `git diff develop --stat -- go.mod go.sum | wc -l` → `0`; doc gates pass.
- [x] **Step 28** [W] ~5m: ADR-159 and ADR-160: one dated sentence each: "2026-12-NN: S-CNSA-NOW builds the part tools allow now (ruling 5); status stays Proposed until Stevie accepts".
- [x] **Step 29** [C] ~2m: Commit.
- [x] **Step 30** [V]: **PHASE 1 EXIT GATE**: Steps 19, 22, 24 and 27 hold.

## PHASE 2: KEY EXCHANGE (Steps 31-42)

**Goal**: rulings 1 and 2 in `pkg/tls`, proven by the group each handshake actually negotiates.
**Prerequisite**: P1, H1 · **Time**: 3 h

- [x] **Step 31** [R] ~10m: Read `pkg/tls/pq.go`, `server.go`, `setup.go`, `pqtest/`, `pq_handshake_test.go`, `strict_server_test.go`.
- [x] **Step 32** [TEST] ~40m: In `pkg/tls`, red first: Strict to Strict negotiates `SecP384r1MLKEM1024`; a Strict server with a client offering only `MLKEM1024` negotiates that; a client offering only `X25519MLKEM768`, only `X25519`, or only `P-384` is refused by a Strict server. Browser profile (the new name for Preferred): a client offering a 1024 group gets it even when it also offers `X25519MLKEM768` first; a client offering only `X25519MLKEM768` gets that; a classical-only client is refused; the refusal calls the observer hook of Phase 7 (a no-op until then).
- [x] **Step 33** [CODE] ~60m: `StrictKEX()` returns the two 1024 groups (or one, if H1 failed); `IsHybrid` unchanged in meaning; `ApplyPreferred` is kept as a name that now applies the Browser profile, and `ApplyBrowser` is added as the name new code uses. Because Go ignores list order, the Browser profile sets `GetConfigForClient`: a hello whose `SupportedCurves` holds a 1024 group gets a clone with only the 1024 groups; else one with `X25519MLKEM768`; else the handshake fails with a clear alert. An existing `GetConfigForClient` on the caller's config is chained, not replaced.
- [x] **Step 34** [B][V] ~2m: `go test -race ./pkg/tls/... 2>&1 | tail -4` → ok.
- [x] **Step 35** [B][V] ~10m: Every caller still passes its own tests: `go test -race ./cmd/unheaded-auth/ ./cmd/wiki-server/... ./cmd/zhen-ui-front/... ./cmd/unheaded-daemon/... ./pkg/transport/... ./pkg/wotan-client/... ./services/wotan/... 2>&1 | tail -10`. A test that pinned `X25519MLKEM768` on a Strict link is corrected to the new group; one that relied on a classical client reaching a browser-facing listener is a finding: name the client (H6).
- [x] **Step 36** [D] ~30m: H6's file names a classical client of a browser-facing listener → that listener keeps today's behaviour through a dated entry in the policy's `exceptions` (180 days at most) with the client's name, and a row in the exception list (Phase 10). The profile itself is not weakened.
- [x] **Step 37** [CODE][TEST] ~40m: `cmd/crypto-inventory`: the scanner knows the new lists: a Strict site is `hybrid-strict` with `unheaded:cnsa2 = yes` when its groups are the 1024 set; a Browser site is `hybrid` with `cnsa2 = partial (client decides)`; `check-pq-kex.sh`'s rule `curve-pin-classical` still fires on a list with no hybrid. Test first with the scanner's `testdata`.
- [x] **Step 38** [B] ~2m: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json && go run ./cmd/crypto-inventory summary && scripts/check-pq-kex.sh && scripts/check-crypto-inventory.sh && echo GATES_OK`
- [x] **Step 39** [V] ~10s: `GATES_OK`.
- [x] **Step 40** [B][V] ~8m: Mutants on `pq.go`: Strict admits `X25519MLKEM768`; the Browser profile serves 768 to a client that offered 1024; the Browser profile admits `X25519`. Three red, to `$S/kex-mutants.txt`.
- [x] **Step 41** [C] ~2m: Commit.
- [x] **Step 42** [V]: **PHASE 2 EXIT GATE**: Steps 34, 35, 39 and 40 hold.

**Amendments at execution (2026-12-14, Phases 0 to 2).** Record: `~/.local/state/unheaded/cnsa-now/progress.txt`, `preflight.txt`.
- H5 is false in three places (migration 062 holds `approval_sig` to 3309 bytes; `scripts/wotan-host-config.py` holds a public key to 1952; a comment in `pkg/gungnir/evidence.go`): Phase 5 raises them. H6 names one classical client, Vector to logstore-writer. H7 (new): `go.mod` says `go 1.26.0` and both `tls.MLKEM1024` and `crypto/mldsa` are go1.27 names under vet; Phase 2 keeps `pkg/tls`'s literal with its `//go:build go1.27` test, and Phase 5 takes the same per-file tag unless Stevie raises the `go` line.
- Phase 1: thresholds may be loosened by a host's file (reported and logged); only algorithms are floored.
- Step 33: the per-client choice is not installed by `ApplyBrowser`. net/http and gRPC add ALPN names and certificates to a private copy of the config, so a hook that cloned the caller's config would drop `h2`; the profile is a static list (classical refused, browsers served) and the hook is set by `pkg/tls.NewListener`, which `Serve` and `ListenAndServe` use. The refusal is the standard library's `handshake_failure`, reported through `OnRefusal`.
- Step 35 and H6: every first-party HTTP listener was Strict, and browsers and the host's `curl` (OpenSSL 3.5: `X25519MLKEM768`, no 1024 group; measured) reach them, so **HTTP listeners are Browser by default** (ruling 2: "listeners that browsers and third-party tools reach") and `UNHEADED_TLS_PROFILE=strict` tightens one. Strict is gRPC, mTLS and every first-party client. No listener is weaker than before: the old Strict list held `X25519MLKEM768` too, and the old Preferred admitted classical clients.
- `ApplyOutbound` came forward from Phase 7 (LXD's API and `TransportTrustingDeploymentCA` were on the old Preferred as clients).
- Step 36: a key-exchange exception is honoured on `browser` links only, per process (the policy file that process reads); logstore-writer mounts its own.
- Step 37: a Browser site is `hybrid-strict` (no classical group can be negotiated) with `cnsa2 = partial (client decides)`, not `hybrid`.

## PHASE 3: AES-256 ON TLS 1.3 (Steps 43-56)

**Goal**: ruling 3, with a guard that does not depend on the trick it guards.
**Prerequisite**: P2, H2 · **Time**: 2.5 h

- [x] **Step 43** [R] ~5m: `$S/proofs/h2.txt`. H2 false → skip to Step 53 (the exception row) and leave the code alone.
- [x] **Step 44** [DECIDE] ~2m: Reorder or cut. RECOMMENDATION: reorder both of Go's lists to `[TLS_AES_256_GCM_SHA384, TLS_CHACHA20_POLY1305_SHA256, TLS_AES_128_GCM_SHA256]` for the process, and on Strict links refuse any suite but AES-256 in `VerifyConnection`. Rationale: a process also talks to mail relays and feeds whose servers choose; cutting the list could break them for nothing we own; the refusal on Strict links is ordinary public API, so a Go release that breaks the reorder turns tests and handshakes red instead of quietly negotiating AES-128. Override only if H2's proof shows the client's offer order, not the server's list, decides: then the client side is reordered too (it is the same variable) and the test covers both roles.
- [x] **Step 45** [TEST] ~30m: `pkg/tls/aes256/aes256_test.go`, red first: with the package imported, a default Go client and server negotiate `TLS_AES_256_GCM_SHA384`; `Active()` reports true; a client that offers only AES-128 still completes against a non-Strict server (nothing was removed). In `pkg/tls`: a Strict handshake's suite is AES-256, and a Strict server refuses a client that offers only AES-128.
- [x] **Step 46** [CODE] ~40m: `pkg/tls/aes256/aes256.go`: the two `go:linkname` variables, an `init` that reorders them in place (same slice type, same length), `Active() bool` that makes a loopback handshake once and caches the answer. `pkg/tls` imports it and adds the suite check to the Strict profile's `VerifyConnection` (chained with any the caller set).
- [x] **Step 47** [B][V] ~2m: `go test -race ./pkg/tls/... 2>&1 | tail -4 && go vet ./pkg/tls/... && go build ./... && echo BUILD_OK`
- [x] **Step 48** [TEST][CODE] ~30m: Every binary gets it: a policy test beside `pkg/cmdline/policy_test.go`'s pattern: for each main package under `cmd/` and `services/*/cmd/`, `go list -deps` contains `unheaded/pkg/tls/aes256` if it contains `crypto/tls`. Fix each binary it names with a blank import in its `main.go`.
- [x] **Step 49** [B][V] ~3m: that test passes; `go build ./...` ok.
- [x] **Step 50** [SECURITY] ~15m: gosec and the nosec ratchet: `unsafe` is imported only for the directive; if the gate flags it, the one allowed line goes in `docs/security/nosec-baseline.txt` with the reason "go:linkname to crypto/tls's TLS 1.3 preference list (ADR-159 ruling 3); guarded by pkg/tls's suite check", as the ratchet's header permits. No other suppression.
- [x] **Step 51** [B][V] ~5m: Mutants: the `init` does nothing (the Strict test must go red, proving the guard is independent); the Strict check accepts AES-128. Two red, to `$S/aes-mutants.txt`.
- [x] **Step 52** [W] ~10m: `wiki/Crypto-Policy.md`: "AES-256 on Go": what the reorder is, why it exists, what happens if a Go release changes the internal (Strict links refuse; `unheaded_tls_suite_reorder_active` is 0; the alert of Phase 9), and the bump note: remove it the day Go lets TLS 1.3 suites be ordered.
- [x] **Step 53** [W] ~5m: If H2 was false: the exception row for Phase 10 instead of Steps 45 to 52.
- [x] **Step 54** [B] ~2m: `scripts/check-go-env.sh && scripts/check-mod-integrity.sh && echo ENV_OK`
- [x] **Step 55** [C] ~2m: Commit.
- [x] **Step 56** [V]: **PHASE 3 EXIT GATE**: Steps 47, 49, 51 and 54 hold.

**Amendments at execution (2026-12-14, Phase 3).** H2 holds, so Step 53 did not apply. Step 45: Go gives a client no way to offer only AES-128 on TLS 1.3, so the "client that offers only AES-128" case is the test that puts crypto/tls's lists back in Go's own order (by the same `go:linkname`) and shows each end of a Strict link refusing what follows. Step 48: 19 binaries reached `crypto/tls` without `pkg/tls` and got the blank import. Added: a dated exception may admit a suite on strict links, for a rollout (the server chooses the suite, so a new client refuses a server built before the reorder).

## PHASE 4: THE TWO CERTIFICATE AUTHORITIES (Steps 57-72)

**Goal**: new certificates are P-384 where a browser looks and ML-DSA-87 where both ends are ours; old P-256 certificates still work until they are reissued.
**Prerequisite**: P3, H3 · **Time**: 3.5 h

- [x] **Step 57** [R] ~15m: Read `pkg/tls/ca.go`, `pkg/transport/mtls/mtls.go` lines 90-220, `cmd/cert-gen`, `scripts/gen-dev-certs.sh`, and how a service finds its CA (`UNHEADED_TLS_*` in `pkg/tls/setup.go`).
- [x] **Step 58** [TEST] ~40m: `pkg/tls/ca_test.go`, red first: `NewCA(kind)` with `kind` `browser` (ECDSA P-384, SHA-384) or `mesh` (ML-DSA-87); leaves signed by each; a Strict mutual handshake on `mesh` certificates reports an ML-DSA signature scheme; a browser-profile handshake on a `browser` certificate reports `ECDSAWithP384AndSHA384`; a pool holding an old P-256 CA and the new ones verifies both (the overlap); a new leaf is never P-256.
- [x] **Step 59** [CODE] ~70m: `pkg/tls/ca.go` and `mtls.go`: the two kinds; key files for ML-DSA written as PKCS #8 (`x509.MarshalPKCS8PrivateKey` takes `*mldsa.PrivateKey`), 0400; loading accepts ECDSA P-256 (old), P-384 and ML-DSA-87.
- [x] **Step 60** [DECIDE] ~1m: One CA or two. RECOMMENDATION: two, as the table at the top. Rationale: an ML-DSA root cannot be verified by a browser, and a P-384 root over ML-DSA leaves would leave the chain classical. Override: H3 false → one P-384 CA and an exception row.
- [x] **Step 61** [B][V] ~2m: `go test -race ./pkg/tls/... ./pkg/transport/... 2>&1 | tail -4` → ok.
- [x] **Step 62** [CODE][TEST] ~50m: `cmd/cert-gen` and `scripts/gen-dev-certs.sh`: make both CAs and, per service, the certificate its listener kind needs (a service with a Strict gRPC port and a browser-facing HTTP port gets one of each); the trust bundle a service loads holds both new roots and, during the overlap, the old one if present. Test first (`cmd/cert-gen` tests; `bash -n` and a dry run of the script into a temp directory).
- [x] **Step 63** [B][V] ~3m: tests ok; the script's output directory holds two CA certificates and no P-256 key (`openssl x509 -noout -text` on each leaf: `NIST CURVE: P-384` or `ML-DSA-87`).
- [x] **Step 64** [C] ~2m: Commit.
- [x] **Step 65** [TEST] ~30m: A compose-shaped test without compose: `tests/e2e/cnsa_test.go` starts Wotan's server config, a Wotan client, the issuer and one front in-process with certificates from the new generator and asserts, link by link: version 1.3, group, suite, certificate algorithm, against `cryptopolicy.Default()`.
- [x] **Step 66** [B][V] ~3m: `go test -race ./tests/e2e/ -run CNSA -v 2>&1 | tail -12` → every link inside policy.
- [x] **Step 67** [SECURITY] ~15m: Third parties that verify our certificates: PostgreSQL clients (the Well's own certificate is the Well's, not from this CA: unchanged), Prometheus and VictoriaMetrics scraping `/metrics` (browser kind, P-384: fine), Grafana (its own certificate from `configs/certs/dev/grafana`: regenerated as browser kind). Write the list with each one's kind to `$S/cert-consumers.txt`; anything that would be handed an ML-DSA certificate and is not our Go code is a bug in Step 62: fix.
- [x] **Step 68** [B][V] ~5m: Mutants: `NewCA(browser)` makes P-256; the mesh pool drops the old root during overlap; a browser listener is given the mesh certificate. Three red, to `$S/ca-mutants.txt`.
- [x] **Step 69** [B] ~2m: inventory regenerated; `scripts/check-crypto-inventory.sh` passes; the `classical-signature` rows for `pkg/tls/ca.go` and `mtls.go` now say P-384 and ML-DSA-87.
- [x] **Step 70** [W] ~15m: `wiki/Post-Quantum-Key-Exchange.md`: "Certificates" (new part): the two kinds, the overlap, how to reissue (`scripts/gen-dev-certs.sh`, `cert-gen`); "Still classical" loses "Certificates, handshake signatures" for mesh links and keeps it for browser-facing ones with the bump note "ML-DSA certificates when browsers verify them".
- [x] **Step 71** [C] ~2m: Commit.
- [x] **Step 72** [V]: **PHASE 4 EXIT GATE**: Steps 61, 63, 66 and 68 hold.

**Amendments at execution (2026-12-14, Phase 4).** H3 holds, and the standard loaders take ML-DSA-87 keys (`proofs/h3b.txt`: PKCS #8, `tls.X509KeyPair`).
- Step 58: `NewCA()` keeps its signature and is the browser kind; `NewCAOf(kind)` makes either. `crypto/mldsa` is named in one `//go:build go1.27` file (H7); everything else holds keys as `crypto.Signer`.
- Step 59: a CA from before loads as `KindLegacy` and issues nothing (stricter than "loading accepts P-256": it is accepted for verification only).
- Step 62: every service gets a browser-kind certificate, because every HTTP listener is Browser (Phase 2); a mesh certificate goes only to a service marked `Mesh` (Wotan, for its gRPC listener), under `<svc>-mesh.pem`. `ca.pem` is the bundle itself (browser root first), so nothing that reads `ca.pem` today changes. Wotan picks the mesh pair up when it lies beside its HTTP certificate.
- Step 65: the services are main packages; `tests/e2e/cnsa_test.go` drives the same `pkg/tls` entry points they use.
- Step 69: the scanner knows `crypto/mldsa`. The ECDSA rows stay `classical-signature` (P-384 is classical); the scanner reads imports, not curves.
- Nothing was reissued anywhere: west and east still run their P-256 certificates.

## PHASE 5: ML-DSA-87 ON THE STANDARD LIBRARY (Steps 73-94)

**Goal**: every place that signs or verifies state does it through one package on `crypto/mldsa`; new keys are ML-DSA-87; ML-DSA-65 signatures and keys keep verifying until the policy's date.
**Prerequisite**: P1, H4, H5 · **Time**: 6 h

Sites (from the inventory): `pkg/gungnir` (seals, evidence), `pkg/wotansig`, `pkg/sealedcask`, `pkg/champion/runbookseal.go`, `pkg/zhenapproval` (after S-HOMECOMING), `pkg/compliance/snapshot`, `pkg/protocol` (sophiasync), `cmd/cask-verify`, `cmd/heimdall-daemon`, `cmd/upc-cartridgectl`, `cmd/yggdrasil-evidence`, `cmd/unheaded-keygen`, and `pkg/crypto/pqc`'s ML-DSA wrapper.

- [x] **Step 73** [R] ~20m: Read `pkg/gungnir/{gungnir,evidence,keys}.go`, `pkg/wotansig/wotansig.go`, `cmd/unheaded-keygen/mldsa.go`, `$S/proofs/h4.txt`, `$S/size-limits.txt`. Note every on-disk and on-wire place a signature, a public key or the word `ml-dsa-65` is stored.
- [x] **Step 74** [TEST] ~50m: `pkg/crypto/mlsig/mlsig_test.go`, red first: `ParamSet` (`MLDSA65`, `MLDSA87`) with its name (`ml-dsa-65`, `ml-dsa-87`) and sizes; `NewPrivateKey(set, seed)`, `GenerateKey(set)`, `ParsePublicKey` that tells the set from the length; `Sign(priv, msg, ctx)` (hedged, as FIPS 204 recommends); `Verify(pub, msg, ctx, sig, policy, now)` that refuses a 65 key or signature after `accept_mldsa65_until`, refuses a signature whose length does not fit the key's set, and never accepts 44; known-answer vectors made with circl for 65 (H4) so the two libraries are proven to agree in the tree, not only in the proof.
- [x] **Step 75** [CODE] ~60m: `pkg/crypto/mlsig/mlsig.go` on `crypto/mldsa`. If H4 was false: 65 verification delegates to circl inside this package only.
- [x] **Step 76** [B][V] ~1m: `go test -race ./pkg/crypto/mlsig/ 2>&1 | tail -3` → ok; `FuzzVerify` 60 s clean (never panics, never accepts a mutated signature).
- [x] **Step 77** [DECIDE] ~1m: The way out for 65. RECOMMENDATION as the table at the top. Rationale: keys live on hosts and some wait for a ceremony (DP-06); code that verifies both lets each key roll when its owner is ready; a date in the policy makes "later" finite. Override: none.
- [x] **Step 78** [C] ~2m: Commit.
- [x] **Step 79** [TEST][CODE] ~60m: `pkg/gungnir`: test first: a seal made with a 65 key by today's code (a golden file written before the change from develop) still verifies; a signer with an 87 key writes `algorithm: "ml-dsa-87"` and verifies; a seal whose `algorithm` does not match its key's set is refused; an 87 seal never verifies as evidence and the reverse (the contexts are unchanged). The envelope's signature field: keep reading `mldsa65_sig`; new seals write `sig` and `algorithm`; `payload_sha256` stays for 65 seals and 87 seals carry `payload_sha384` (Phase 6 uses the same rule).
- [x] **Step 80** [B][V] ~2m: `go test -race ./pkg/gungnir/... 2>&1 | tail -3` → ok.
- [x] **Step 81** [TEST][CODE] ~50m: `pkg/wotansig` and `services/wotan/internal/signing`: test first: the golden vector of ADR-105 decision 8 (canonicalization byte-identical) still passes; a topic signed with 87 verifies in Wotan and in a subscriber; a trusted-keys list may hold 65 and 87 keys side by side; replay window unchanged. `TopicEvent`'s signature and key fields are `bytes`: confirm no length check refuses 4,627 (H5).
- [x] **Step 82** [B][V] ~3m: `go test -race ./pkg/wotansig/... ./services/wotan/... 2>&1 | tail -4` → ok.
- [x] **Step 83** [C] ~2m: Commit.
- [x] **Step 84** [CODE][TEST] ~90m: The remaining sites, one commit each, test first in each (an old 65 artefact still verifies; a new 87 one round-trips): `pkg/sealedcask` and `cmd/cask-verify`; `pkg/champion/runbookseal.go`; `pkg/compliance/snapshot`; `pkg/protocol` sophiasync; `cmd/heimdall-daemon`; `cmd/upc-cartridgectl`; `cmd/yggdrasil-evidence`; `pkg/zhenapproval` if present.
- [x] **Step 85** [B][V] ~5m: `go test -race ./pkg/sealedcask/... ./pkg/champion/... ./pkg/compliance/... ./pkg/protocol/... ./cmd/cask-verify/... ./cmd/heimdall-daemon/... ./cmd/upc-cartridgectl/... ./cmd/yggdrasil-evidence/... 2>&1 | tail -10` → ok.
- [x] **Step 86** [CODE][TEST] ~30m: `cmd/unheaded-keygen`: `-algo mldsa87` (the default for a new ML-DSA key); `-algo mldsa65` still works and prints one line saying 65 is accepted until the policy's date. Test first.
- [x] **Step 87** [B][V] ~2m: `git grep -ln 'cloudflare/circl/sign/mldsa' -- '*.go' | grep -v _test` → only `pkg/crypto/pqc/ml_dsa.go` (and `pkg/crypto/mlsig` if H4 was false). `scripts/check-gates-can-fail.sh --list | grep -i -E 'dep|sbom'` gates pass; circl stays in `go.mod` (SLH-DSA and the KEM wrappers still import it).
- [x] **Step 88** [SECURITY] ~15m: H5's list: each size constant is now derived from the parameter set; a test per site signs with 87 through the real path (Wotan publish, a cask, a cartridge header, an evidence pack) so a forgotten limit fails here.
- [x] **Step 89** [B][V] ~10m: Mutants in `mlsig.Verify`: ignore the policy date; accept a 65-length signature for an 87 key; accept 44. Three red, to `$S/sig-mutants.txt`.
- [x] **Step 90** [B] ~3m: The spec gate: no draft text changes (`git diff develop --stat -- ietf-submission | wc -l` → `0`): the PQC draft already registers ML-DSA-87 (0x12, 4,627 bytes); the Monad wire format is untouched. Write that sentence in the commit.
- [x] **Step 91** [B] ~3m: inventory regenerated; the summary shows the `pq-signature` rows on `crypto/mldsa`; gates pass.
- [x] **Step 92** [W] ~20m: `wiki/Wotan-Topic-Signing.md`, `wiki/PQC-Authentication.md`, CLAUDE.md's lines that say "ML-DSA-65": each gains "ML-DSA-87 for new keys; 65 verified until the policy's date". `wiki/Crypto-Policy.md`: "Rolling a signing key to 87" (make the key, enrol its public half beside the old one, switch the signer, remove the old public half after the last 65 artefact matters).
- [x] **Step 93** [C] ~2m: Commit.
- [x] **Step 94** [V]: **PHASE 5 EXIT GATE**: Steps 76, 80, 82, 85, 87 and 89 hold.

**Amendments at execution (2026-12-15, Phase 5).**
- Steps 79 to 86 are one commit, not one per site: the key type in `pkg/gungnir`'s API changes under every caller at once.
- Evidence seals get no exemption from `accept_mldsa65_until` (the plan did not say). A seal's issue time is the signer's claim and a detached signature makes none. No stored evidence pack exists; the runbook seal is remade at every change.
- Step 88: the two limits the types do not reach were migration 062 (now 071, applied on no host) and `scripts/wotan-host-config.py`.
- The runbooks still say `-algo mldsa65` (build-key-ceremony, heimdall-enrol-drift-key). Editing one voids the seal on `runbooks/MANIFEST.sha256`, which only Stevie can make: at the sitting (Step 198's checklist), with an 87 runbook key.

## PHASE 6: SHA-384 AND AES-256-GCM FOR WHAT IS NEW (Steps 95-108)

**Goal**: new secrets, new envelopes and new API-key hashes use the profile's primitives; everything already stored still reads.
**Prerequisite**: P1 · **Time**: 3.5 h

- [x] **Step 95** [R] ~20m: Read `pkg/secrets/secrets.go` and `pkg/secrets/encryption/` (the AEAD, the HKDF, the stored format and whether it has a version byte), `pkg/crypto`'s HKDF use, and how API keys are hashed and looked up (`git grep -n 'sha256' -- pkg/auth | grep -i -E 'key|hash' | head`).
- [x] **Step 96** [B] ~5m: `go run ./cmd/crypto-inventory summary; python3 -I -c "import json;d=json.load(open('compliance/crypto/cbom.cdx.json'));[print(c['bom-ref']) for c in d['components'] if any(p['name']=='unheaded:pq-status' and p['value']=='n/a' for p in c.get('properties',[]))]"` → the symmetric and hash rows, to `$S/symmetric-sites.txt`. For each: is it inside a security construction (it protects confidentiality or integrity against an adversary) or a content id or cache key?
- [x] **Step 97** [DECIDE] ~1m: Stored data. RECOMMENDATION: read old and new, write new, rewrite nothing in place. Rationale: a failed rewrite of secrets is data loss; a version tag costs one byte. Override: none.
- [x] **Step 98** [TEST][CODE] ~70m: `pkg/secrets/encryption`: test first: a value sealed by today's code (golden bytes captured from develop before the change) still opens; a new value is `version 2`: AES-256-GCM, a fresh 256-bit key per value derived with HKDF-SHA-384 from the master key and a random 32-byte salt stored beside it, so the 96-bit nonce is never reused under one key; tampering any byte fails; a version this code does not know is refused, not guessed.
- [x] **Step 99** [B][V] ~2m: `go test -race ./pkg/secrets/... 2>&1 | tail -3` → ok; `FuzzOpen` 60 s clean.
- [x] **Step 100** [C] ~2m: Commit.
- [x] **Step 101** [TEST][CODE] ~50m: API keys: test first: a key stored as SHA-256 today still authenticates; a key made now is stored as `sha384:<hex>`; lookup tries the form the stored row has; `unheaded-cli apikey list` shows which keys are on the old hash so an operator can reissue them. If the Well's `api_keys` column has a length or pattern CHECK that refuses the new form (read migration 036): a migration with the next free number widens it, with its `MANIFEST` line and a `scripts/well/` test.
- [x] **Step 102** [B][V] ~3m: `go test -race ./pkg/auth/... ./cmd/unheaded-cli/... 2>&1 | tail -4` → ok; Well lint and tests pass if a migration was added.
- [x] **Step 103** [CODE][TEST] ~30m: Envelopes: where Phase 5 introduced `payload_sha384` (evidence seals, cask manifests' pre-hash if they have one), the verifier checks the digest that matches the seal's algorithm and refuses a seal carrying the wrong one. Test first.
- [x] **Step 104** [W] ~15m: The rows of `$S/symmetric-sites.txt` that stay: each becomes a row of the exception list (Phase 10) with its reason: SHA-256 content ids and cache keys (not a security construction); container image digests, OSV and git object ids (fixed by outside formats); PostgreSQL SCRAM-SHA-256 (the server's only SCRAM); argon2id (outside CNSA's tables); Rust `sha2` in three crates and the hand-written SHA-256 in `crates/upc-api` (decide per crate from what the hash protects; a change there is its own item, not this plan's).
- [x] **Step 105** [B][V] ~5m: Mutants: the new seal reuses one key for all values; an unknown version is opened as version 1; an API key on the new form is compared against a SHA-256. Three red, to `$S/sym-mutants.txt`.
- [x] **Step 106** [B] ~3m: inventory regenerated; gates pass.
- [x] **Step 107** [C] ~2m: Commit.
- [x] **Step 108** [V]: **PHASE 6 EXIT GATE**: Steps 99, 102 and 105 hold.

**Amendments at execution (2026-12-15, Phase 6).**
- Step 98: no binary seals a value with `pkg/secrets/encryption`; its callers are tests. Version 1 has no version byte, so version 2 starts with an 8-byte magic.
- Step 99: `FuzzOpen` found that a version 1 envelope with a missing or short `data_nonce` panicked (on develop too). Fixed; the input is a regression seed.
- Step 101: migration 072. An older service that reads a key file holding a new record refuses the whole file: services first, then the migration, then new keys.
- Step 103 was done with Step 79 (a seal carrying the other algorithm's digest is `ErrMixedSeal`).
- Step 104: the rows are in `$S/symmetric-sites.txt`. One site the plan did not list: zhend's gossip signs with ML-DSA-65 in Rust; zhend runs nowhere.

## PHASE 7: EVERY HANDSHAKE, CERTIFICATE AND SIGNATURE IS COUNTED (Steps 109-128)

**Goal**: ADR-160 layer A inside the binaries: built into `pkg/tls` and the signing packages, so no service opts in and none can forget.
**Prerequisite**: P1 (and P2 for the refusal path) · **Time**: 4.5 h

Series (all through the repository's own metrics package; every label from a fixed list; a peer address is never a label):

| Series | Labels |
|---|---|
| `unheaded_tls_handshakes_total` | `role` (server, client), `profile` (strict, browser, outbound), `version`, `group`, `suite`, `cert_alg`, `verdict` (ok, below_policy, excepted) |
| `unheaded_tls_refused_total` | `profile`, `reason` (no_allowed_group, suite, version, cert) |
| `unheaded_tls_cert_not_after_seconds` | `role`, `kind` (leaf, ca), `cert_alg` |
| `unheaded_tls_suite_reorder_active` | none (1 or 0) |
| `unheaded_sig_operations_total` | `purpose`, `alg`, `op` (sign, verify), `result` |
| `unheaded_key_created_seconds` | `purpose`, `alg` |
| `unheaded_crypto_policy_info` | `profile`, `version`, `source` (embedded, file) |

- [x] **Step 109** [R] ~10m: Read how a service registers metrics today (`pkg/httputil/middleware.go`, the `auto` and `prom` names in `cmd/unheaded-auth/issuer.go`), and `pkg/logagg` for the structured log path.
- [x] **Step 110** [TEST] ~50m: `pkg/tls/observe_test.go`, red first: a handshake on each profile adds 1 to the right series with the right labels, in both roles; a handshake the policy does not allow on an `outbound` link is counted `below_policy` and completes (their server chose); a refused browser-profile offer adds 1 to `refused_total` and logs one line with the peer address and the offered groups; 1,000 refusals from one address in a second log at most 5 lines and count the rest in `unheaded_tls_refused_log_dropped_total`; an unknown group or suite id maps to the label `other`, so the series set stays bounded (assert the count of series after a fuzzed set of ids); the hook never changes a handshake's outcome (a test with the observer panicking inside a recover wrapper: the handshake still completes and `unheaded_tls_observer_errors_total` rises).
- [x] **Step 111** [CODE] ~90m: `pkg/tls/observe.go`: the observer; `ApplyStrict`, `ApplyBrowser` and a new `ApplyOutbound` (for clients to other people's servers: TLS 1.2 floor as ADR-105 decision 2, counted) install it by chaining `VerifyConnection`; the Browser profile's `GetConfigForClient` reports refusals; certificates given to `pkg/tls` set the expiry gauges at load and on reload.
- [x] **Step 112** [B][V] ~2m: `go test -race ./pkg/tls/... 2>&1 | tail -4` → ok.
- [x] **Step 113** [C] ~2m: Commit.
- [x] **Step 114** [CODE][TEST] ~40m: The outbound clients that build their own `tls.Config` go through `ApplyOutbound`: `cmd/alert-mailer/smtp.go`, `pkg/threatfeed/feedhttp`, and any other the inventory lists as `hybrid-opportunistic` in first-party code (`go run ./cmd/crypto-inventory summary` and the rows). Test first that each still talks to a TLS 1.2 test server and is counted.
- [x] **Step 115** [B][V] ~3m: their packages' tests ok.
- [x] **Step 116** [TEST][CODE] ~50m: `pkg/crypto/mlsig` (or `pkg/gungnir` and `pkg/wotansig` if Phase 5 has not run: then at those two): `sig_operations_total` on every sign and verify with the caller's `purpose` (a fixed list: seal, evidence, topic, cask, cartridge, runbook, approval, snapshot); `key_created_seconds` from the key file's time when a signer loads. Test first.
- [x] **Step 117** [B][V] ~2m: tests ok.
- [x] **Step 118** [CODE][TEST] ~20m: `unheaded_crypto_policy_info` and the reorder gauge, set once at start by `pkg/tls`.
- [x] **Step 119** [SECURITY] ~15m: Nothing secret and nothing unbounded: `TestObserverLabelsAreBounded` (the full set of label values is a compile-time table); the log line carries address, profile, reason and offered ids, never key material or a certificate's subject beyond its algorithm.
- [x] **Step 120** [B][V] ~10m: Mutants: the observer returns its own error to the handshake; a peer address becomes a label; the rate limit is off. Three red, to `$S/observe-mutants.txt`.
- [x] **Step 121** [B] ~3m: `go test -race ./tests/e2e/ -run CNSA -v 2>&1 | tail -6` extended: after the links come up, scraping each process's `/metrics` shows one `handshakes_total` series per link with `verdict="ok"`.
- [x] **Step 122** [V] ~10s: ok.
- [x] **Step 123** [B] ~2m: The metrics gates (`scripts/check-gates-can-fail.sh --list | grep -i -E 'metric|series|rule'`): any keep-list of series names is regenerated by the generator the gate names.
- [x] **Step 124** [B][V] ~5m: Cost: `go test ./pkg/tls/ -bench Handshake -benchtime 200x -run '^$' 2>&1 | tail -6` with and without the observer: the added time per handshake is under 5% (a handshake with ML-KEM-1024 and ML-DSA-87 is milliseconds; the observer is a map lookup and an add). Over 5% → find the allocation, fix; never drop a label to make the number.
- [x] **Step 125** [W] ~15m: `wiki/Crypto-Policy.md`: "What is measured": the table above with what each label can be.
- [x] **Step 126** [B] ~1m: `git diff develop --stat -- go.mod go.sum | wc -l` → `0`.
- [x] **Step 127** [C] ~2m: Commit.
- [x] **Step 128** [V]: **PHASE 7 EXIT GATE**: Steps 112, 115, 117, 120, 122 and 124 hold.

**Amendments at execution (2026-12-15, Phase 7).**
- `reason="cert"` does not exist: a certificate that fails verification never reaches the hook, and no certificate algorithm is refused yet (P-256 works until reissued, and reads `below_policy`).
- The role is read from the connection (`ClientAuth`, peer certificates); `crypto/tls` does not say it. One connection is counted once however many profiles were laid over each other.
- `purpose` gains `delta` and `other`; `seal` is config seals.
- `services/gateway` served TLS with net/http's own listener (classical clients welcome) and the inventory did not see it: no `tls.Config` literal. On the Browser profile now, and a policy test covers the pattern.

## PHASE 8: HUGINN REPORTS THE HOST'S CRYPTO (Steps 129-144)

**Goal**: certificates and keys on disk, sshd, WireGuard and PostgreSQL are series on every host, replacing `crypto-inventory collect-host` by hand.
**Prerequisite**: P1 · **Time**: 3.5 h

- [x] **Step 129** [R] ~15m: Read `cmd/huginn/{config,textfile,db,main}.go` and `huginn.yaml.example`; `cmd/crypto-inventory`'s `collect-host` (what it reads from a host and how).
- [x] **Step 130** [TEST] ~40m: `cmd/huginn/crypto_test.go`, red first: a collector given directories (config key `crypto.cert_dirs`, default `/etc/unheaded/tls`, `/etc/unheaded/well-tls`; `crypto.key_dirs`, default `/etc/unheaded/keys`): for each certificate file `huginn_crypto_cert_not_after_seconds{path_class, cert_alg}` and `..._info`; for each key file `huginn_crypto_key_age_seconds{path_class, kind}` and `huginn_crypto_key_file_mode_ok{path_class}` (0400 or 0600, owner not root-writable by others). `path_class` is the directory's configured name, never the file path, and at most 64 files a class are reported (the rest counted in `huginn_crypto_files_skipped`). A file that is not a certificate is skipped and counted. Key files are `stat`ed only: a test with an unreadable key (mode 0000) still reports its age. Symlinks are not followed.
- [x] **Step 131** [CODE] ~60m: `cmd/huginn/crypto.go`; config in `config.go` with the defaults; `huginn.yaml.example` gains the block.
- [x] **Step 132** [B][V] ~2m: `go test -race ./cmd/huginn/ 2>&1 | tail -3` → ok.
- [x] **Step 133** [TEST][CODE] ~40m: PostgreSQL, through the db collector huginn already has: `huginn_pg_ssl_connections{version, cipher}` from `pg_stat_ssl` joined to `pg_stat_activity` (counts only), and `huginn_pg_setting_info{name, value}` for `ssl_min_protocol_version`, `ssl_ciphers`, `ssl_ecdh_curve` or `ssl_groups`, `ssl_tls13_ciphers` when the server has them. Test first against the throwaway server the db collector's tests use.
- [x] **Step 134** [B][V] ~3m: tests ok.
- [x] **Step 135** [C] ~2m: Commit.
- [x] **Step 136** [R] ~5m: What needs privilege huginn lacks: `sshd -T` (root), `wg show wg0 latest-handshakes` (CAP_NET_ADMIN), the PSK file's time (root-only directory).
- [x] **Step 137** [DECIDE] ~1m: How those facts reach huginn. RECOMMENDATION: `unheaded-crypto-facts.service`, a root oneshot on a 15-minute timer, hardened like the host-state oneshot, running a small Go binary (`cmd/unheaded-crypto-facts`) that writes one file into huginn's textfile directory atomically. Rationale: huginn stays unprivileged (least privilege); the pattern exists (`scripts/monitoring/host-state-textfile.sh`); a Go binary instead of a shell script keeps the parsing tested and is not "a script like" the one Stevie did not want. Override: none.
- [x] **Step 138** [TEST][CODE] ~70m: `cmd/unheaded-crypto-facts` (through `pkg/cmdline`), test first with recorded outputs under `testdata/`: it runs `/usr/sbin/sshd -T` and `/usr/bin/wg show <if> latest-handshakes` by absolute path with fixed arguments, parses strictly, and writes: `unheaded_sshd_kex_info{algorithm, position}` and the same for ciphers, MACs and host key algorithms (bounded: at most 16 each); `unheaded_sshd_kex_classical_offered` (1 if any offered key exchange is not hybrid); `unheaded_wireguard_latest_handshake_seconds{interface}`; `unheaded_wireguard_psk_age_seconds{interface}` from the PSK file's time (stat only); and its own `unheaded_crypto_facts_last_run_seconds`. A command that is missing or fails writes its `..._collect_error 1` and the rest still appears.
- [x] **Step 139** [W] ~20m: `deploy/systemd/unheaded-crypto-facts.{service,timer}` (`NoNewPrivileges`, `ProtectSystem=strict`, `ReadWritePaths` the textfile directory only, `CapabilityBoundingSet=CAP_NET_ADMIN CAP_DAC_READ_SEARCH`, `MemoryMax`, `CPUQuota`); the unit gates (`check-unit-ceilings.sh` and its neighbours) pass; a man page (`scripts/gen-man.sh`).
- [x] **Step 140** [B][V] ~3m: `go test -race ./cmd/unheaded-crypto-facts/ 2>&1 | tail -3`; on west, read-only, without installing anything: `go build -o $S/crypto-facts ./cmd/unheaded-crypto-facts && sudo $S/crypto-facts --out $S/facts.prom --interface wg0 && grep -c '^unheaded_' $S/facts.prom && grep 'psk_age\|classical_offered' $S/facts.prom`
- [x] **Step 141** [V] ~10s: tests ok; the file shows west's truth (a PSK about 44 days old or more; `classical_offered 1`).
- [x] **Step 142** [CODE][TEST] ~30m: `cmd/crypto-inventory collect-host` reads these series from the host's huginn and textfile instead of its own ssh commands when they exist, and falls back otherwise; the host files under `compliance/crypto/hosts/` keep their shape. Test first.
- [x] **Step 143** [C] ~2m: Commit.
- [x] **Step 144** [V]: **PHASE 8 EXIT GATE**: Steps 132, 134, 140 and 141 hold; huginn's own privileges are unchanged (`git diff develop -- deploy/systemd/huginn.service | wc -l` → `0`).

**Amendments at execution (2026-12-15, Phase 8).**
- Steps 130-132: the files are scanned by `unheaded-crypto-facts` (the root oneshot of Step 137), not by huginn. West's `/etc/unheaded/keys` is `drwx--x--x`, so huginn cannot list it, and opening it would be the wrong fix. The series are `unheaded_crypto_*`, one per class, algorithm and kind: one per file would either name the file or collide.
- `unheaded_crypto_key_files_exposed` counts bad modes; a key root lends to a service's group (0640 root:service) is not one.
- Times are Unix times, not ages, so a stopped collector cannot freeze an age.
- Step 139: the unit was tried in its own sandbox with `systemd-run` on west, without installing it: both sources read, every class readable.

## PHASE 9: ALERT RULES FROM THE POLICY (Steps 145-158)

**Goal**: the policy's thresholds become alert rules by generation, so the two cannot drift; what is missing alerts too.
**Prerequisite**: P7, P8 · **Time**: 3 h

- [x] **Step 145** [R] ~10m: Read `monitoring/prometheus/rules/host-settings.yml` and `schedules.yml` (how a generated or expectation rule looks here), the rule tests under `rules/tests/`, `cmd/alert-policy`, and ADR-116.
- [x] **Step 146** [TEST] ~40m: `cmd/crypto-policy-rules` (or a subcommand of `cmd/crypto-inventory`: follow where generators live, `git grep -ln 'generated by' monitoring/prometheus/rules | head`), test first: from `config/crypto-policy.yaml` it writes `monitoring/prometheus/rules/crypto.yml` deterministically (same input, same bytes), with a header saying it is generated and from what; changing a threshold in the policy changes exactly that rule's expression.
- [x] **Step 147** [CODE] ~70m: The generator and the rules:

  | Alert | Expression, in words |
  |---|---|
  | `CryptoBelowPolicy` | any `unheaded_tls_handshakes_total{verdict="below_policy", profile!="outbound"}` rose in 15 minutes |
  | `CryptoDowngradeRefused` | `unheaded_tls_refused_total{profile="strict"}` rose in 15 minutes |
  | `CryptoSuiteReorderLost` | `unheaded_tls_suite_reorder_active == 0` for 10 minutes |
  | `CertExpiring`, `CertExpiringUrgent`, `CertExpired` | the smallest of the process and huginn expiry gauges is inside the two thresholds, or past |
  | `KeyOverAge` | a key or PSK age gauge is past its `key_max_age` |
  | `SSHClassicalOffered` | `unheaded_sshd_kex_classical_offered == 1` (informational where the host has a dated exception) |
  | `CryptoOutboundClassical` | informational: the share of outbound handshakes without a hybrid, daily |
  | `CryptoTelemetryAbsent` | for each job the policy lists as serving TLS: `absent` of its handshake series for 30 minutes after a start; and the crypto-facts last-run older than 45 minutes |
  | `CryptoInventoryDrift` | Step 152's gauge is above 0 |

- [x] **Step 148** [W] ~40m: promtool cases for each rule: fires on its series, stays quiet when inside policy, and (for the three expiry rules) at the exact thresholds of the shipped policy.
- [x] **Step 149** [B][V] ~3m: the rule gates (found in Step 123) → pass; the generator is registered as a gate "generated file is current" in `scripts/check-gates-can-fail.sh` and proven to bite (change a threshold without regenerating → red).
- [x] **Step 150** [DECIDE] ~1m: Routing. RECOMMENDATION: every rule to the digest in `observability/alerting/policy.yaml`; none in `immediate:`. Rationale: the standing rule is one digest a day unless an intrusion detector pages; whether a refused downgrade on a Strict link counts as one is ADR-160's first open question and is Stevie's. Override: none.
- [x] **Step 151** [W][C] ~10m: `policy.yaml`, regenerate the Alertmanager file, the alert-policy gate, commit.
- [x] **Step 152** [TEST][CODE] ~60m: Reconciliation, test first: `cmd/crypto-inventory reconcile --prom <url>` compares the links seen live (the handshake series' `profile`, `group`, `suite`, `cert_alg` per job) with the inventory's rows for that service and writes `unheaded_crypto_inventory_drift{service}` to a textfile: 0 when every live link matches a row, else the count; its report (which link, expected, seen) goes to stdout for the digest. A unit and timer run it daily after the scan; not installed in this phase.
- [x] **Step 153** [B][V] ~3m: tests ok; unit gates pass.
- [x] **Step 154** [COMPLIANCE] ~20m: `compliance/catalog/controls.yaml`: read how `UH-PQC-01` to `03` are written. Add `UH-PQC-04` (live key exchange matches policy), `UH-PKI-01` (no certificate inside its urgent window), `UH-PKI-02` (no key over age) with probes that read these series, in whatever state the catalog uses for a control that is new and not yet attested; if the catalog has no such state, add nothing and put the three in the hand-off for Stevie.
- [x] **Step 155** [B][V] ~3m: compliance gates (`scripts/check-gates-can-fail.sh --list | grep -i compl`) → pass.
- [x] **Step 156** [W] ~15m: `wiki/Crypto-Policy.md`: "Alerts": each rule, what it means, what to do. Nothing here builds a dashboard page (series rule 22); a Grafana board is a later, separate ask.
- [x] **Step 157** [C] ~2m: Commit.
- [x] **Step 158** [V]: **PHASE 9 EXIT GATE**: Steps 149, 153 and 155 hold.

**Amendments at execution (2026-12-15, Phase 9).**
- The generator is `cmd/crypto-inventory rules`. `CryptoTelemetryAbsent` watches the `https` jobs of `config/victoria/scrape.yml`, not a list in the policy: those are exactly our TLS services, and one list cannot drift from itself.
- Added: `KeyFileExposed` (Phase 8's count had no reader) and `CryptoFactsStale` (apart from `CryptoTelemetryAbsent`, since another thing is broken).
- Step 150: eleven rules reach the digest; `SSHClassicalOffered` and `CryptoOutboundClassical` are information and stay out of it, or west's sshd would be in every digest until Stevie changes it.
- Step 152 compares what runs with the inventory's claim per profile (groups, TLS version). The inventory has rows per source file, not per service, so certificates and suites are not in it; `CryptoBelowPolicy` covers those. Its unit has an account of its own (uid 16718).
- Step 154 not done: the three controls' evidence is live series that exist only after Phase 12. In the sitting's list.
- **Step 154, built 2026-12-22 (Stevie's ruling that day: three host probes carry the three controls).** Not as worded: the catalog has no state for a new, unattested control and no evidence kind that reads a metric series, so the probes read what the two timers write on a host, not the series in VictoriaMetrics. `UH-PKI-01` (`crypto-cert-not-urgent`) and `UH-PKI-02` (`crypto-key-age`) read `crypto_facts.prom` on west and east against that host's own policy file; `UH-PQC-04` (`crypto-links-reconciled`, west) reads the verdict of Step 152's daily comparison, which is live links against the inventory, not against the policy, and TLS version and group only. Not covered by any of the three: what a process loaded from elsewhere (`unheaded_tls_cert_not_after_seconds`, `unheaded_key_created_seconds`), `unheaded_tls_refused_total`, certificates and suites of a link. Central-only probes: the host baseline is unchanged. `UH-PKI-02` fails from the first run (the WireGuard pre-shared key, FND-016), which is true.
- **For Phase 12:** install the binaries before the rules, and give each host a dated exception for `ECDSA-P256` (`strict` and `browser`) in its policy file until its certificates are reissued, or `CryptoBelowPolicy` is in every digest from the first day.

## PHASE 10: THE INVENTORY, THE EXCEPTION LIST AND THE DOCUMENTS (Steps 159-170)

**Goal**: ruling 5 written down where a gate can read it: for everything that cannot meet the profile, the best setting its tool has today and what to move to.
**Prerequisite**: P2 to P6 · **Time**: 2.5 h

- [x] **Step 159** [W] ~50m: `compliance/crypto/exceptions.yaml` (new), one entry per row, fields `what`, `today` (the best setting the tool has), `why` (what the tool lacks), `bump_to`, `watch` (what must ship first: a release, an RFC, a browser), `checked` (date). Rows, each verified against the tree or the host before it is written:

  | What | Today | Bump to | Watch |
  |---|---|---|---|
  | WireGuard overlay | Curve25519, ChaCha20-Poly1305, a PSK; every link inside it is Strict TLS | a tunnel with an ML-KEM-1024 hybrid | WireGuard or a vetted successor with a PQ handshake |
  | OpenSSH | `mlkem768x25519-sha256` only, `aes256-gcm@openssh.com`, `hmac-sha2-512-etm@openssh.com`, `ecdsa-sha2-nistp384` keys | an ML-KEM-1024 hybrid key exchange; PQ host and user keys | an OpenSSH release that has them |
  | Browsers | `X25519MLKEM768`; ECDSA P-384 certificates | `SecP384r1MLKEM1024`; ML-DSA certificates | browser releases; a public CA that issues them |
  | Go TLS 1.3 suite order | reordered by `go:linkname`, guarded | a public setting | Go release notes |
  | Third-party Go services (Traefik, Prometheus, Alertmanager, Grafana, VictoriaMetrics, CoreDNS) | their Go's defaults: hybrid 768, AES-128 first | 1024 and AES-256 | each project's TLS options; Go |
  | The Well | PostgreSQL 16, P-256 (FND-015) | PostgreSQL 18 with the 1024 hybrid and AES-256 | the PG 18 window (attended) |
  | Security keys (ADR-157) | ES256 or Ed25519 | a PQ signature | FIDO authenticators with one |
  | Upstream identity providers (ADR-158) | what each provider signs with | PQ ID tokens | each provider |
  | Service tokens, OIDC tokens | Ed25519 | ML-DSA-87, or identity from the mesh certificate | ADR-159 open question 1 (Stevie) |
  | Commit and apt signing | OpenPGP: RSA 4096 for commits | PQ OpenPGP | GnuPG and apt releases |
  | SCRAM-SHA-256, argon2id, image digests, git object ids, OSV checksums | as their formats fix them | none planned | the formats |

- [x] **Step 160** [CODE][TEST] ~40m: `cmd/crypto-inventory`: reads the file, attaches `unheaded:bump-to` and `unheaded:watch` to the matching inventory rows, and `lint` fails on a classical or partial row that has neither a fix on develop nor an exception entry, and on an entry whose `checked` is older than 180 days. Test first. `scripts/check-crypto-inventory.sh` covers it; the meta-gate proves it bites.
- [ ] **Step 161** [W] ~30m: Repository configs brought to "today's best" (files only; no host): `runbooks/security/ssh-hardening.yaml` and the Yggdrasil sshd patch and provisioner: the lists of the OpenSSH row for OpenSSH 10 and later, keeping the older anchor's list where the anchor's OpenSSH lacks ML-KEM, with the bump comment; `db/postgresql.pg18.conf.d`: `ssl_groups` with the 1024 hybrid first and `X25519MLKEM768` second, TLS 1.3 only, `ssl_tls13_ciphers = 'TLS_AES_256_GCM_SHA384'`. `scripts/well/test-pq-groups.sh` on a throwaway PG 18 proves the group and suite negotiated.
- [ ] **Step 162** [B][V] ~8m: `scripts/well/test-pq-groups.sh 2>&1 | tail -4`; `scripts/check-runbooks.sh`; if a runbook changed: `scripts/runbook-manifest.sh --write` and the seal as S-LOOSE-ENDS Step 26. All pass.
- [x] **Step 163** [B] ~3m: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json && go run ./cmd/crypto-inventory summary | tee $S/summary.after && scripts/check-pq-kex.sh && scripts/check-crypto-inventory.sh && echo GATES_OK`; `docs/policy/pq-kex-baseline.txt` only shrinks.
- [x] **Step 164** [W] ~30m: `wiki/Post-Quantum-Key-Exchange.md`: the profiles table (Strict, Browser, Outbound) as built; "CNSA 2.0 is not claimed" becomes the wording of ADR-159's open question 8 as a proposal marked for Stevie: "uses the CNSA 2.0 algorithms and sizes on first-party links; the exceptions are listed in `compliance/crypto/exceptions.yaml`"; never "compliant" or "approved". `SECURITY.md` the same sentence if it speaks of key exchange.
- [x] **Step 165** [W] ~15m: ADR-159: a dated "Built" section: what is on develop per area, each hypothesis's result, this plan's seven decisions; its ten open questions unchanged except those this plan answered in code (none of Stevie's are answered for him). ADR-160: the same for layer A; layer B and its questions stay. ADR-105: one dated line that decisions 1 and 11 are amended by ADR-159's build. `ADR-INDEX.md` rows.
- [x] **Step 166** [W] ~10m: CLAUDE.md: the S-QUANTUM-ARMOR paragraph's last sentence becomes two: what this plan built, where the exception list is. `compliance/findings/register.yaml`: FND-015, FND-016, FND-017: a dated sentence each pointing at the exception rows; no status change.
- [x] **Step 167** [B][V] ~3m: doc, wiki and findings gates → pass.
- [x] **Step 168** [B][V] ~1m: `git diff develop --stat -- go.mod go.sum | wc -l` → `0`; `scripts/check-dependency-baseline.sh && scripts/check-sbom-trend.sh && echo DEP_OK`.
- [x] **Step 169** [C] ~2m: Commit.
- [x] **Step 170** [V]: **PHASE 10 EXIT GATE**: Steps 162, 163, 167 and 168 hold.

**Amendments at execution (2026-12-15, Phase 10).**
- Step 160: the check is its own command, `crypto-inventory exceptions`, run by `scripts/check-crypto-inventory.sh`. 15 entries: the table's, and links to other people's servers, SHA-256 inside signed forms, and zhend's gossip.
- Steps 161-162 wait for the sitting, on a branch of their own (`feat/cnsa-now-sealed-edits`): `ssh-hardening.yaml` is a runbook, and `well-pg18-upgrade.yaml` checks the exact `ssl_groups` value of `10-pq-groups.conf`, so both edits void the seal on `runbooks/MANIFEST.sha256` that only Stevie can renew. The Yggdrasil provisioner already has its list and bump note for OpenSSH 9.2.

## PHASE 11: REVIEW AND MERGE (Steps 171-182)

**Time**: 4 h

- [ ] **Step 171** [B] ~55m: V-SUITE and V-GATES with `D=$W TAG=pre-review`; `scripts/test-go-root.sh 2>&1 | tail -6` (the root tests still pass); every fuzz target of this plan 60 s.
- [ ] **Step 172** [V] ~1m: nothing new red.
- [x] **Step 173** [B] ~75m: One fresh reviewer with Appendix D's brief → `$S/cnsa-review.md`. None can be started → `[STUCK]` on the merge, the branch stays green, go to Step 183's hand-off.
- [x] **Step 174** [CODE] ~90m: Fix every finding of medium or higher with a test; lows under 15 minutes; the rest listed.
- [x] **Step 175** [B] ~40m: A second fresh reviewer on the fixes if any was high or critical; at most two rounds; `VERDICT: ready` with nothing medium or higher open, else `[STUCK]`.
- [x] **Step 176** [DECIDE] ~1m: (for Phase 12) what the agent does on the hosts. RECOMMENDATION as the table at the top. Rationale: the binaries accept old and new certificates and keys, so deploying them changes the key exchange and the suite at once and breaks nothing; reissuing certificates replaces the CA that Stevie's browser and Grafana bookmark trust and rolls keys some of which wait for a ceremony: his to schedule. Override: none.
- [x] **Step 177** [B] ~55m: V-SUITE and V-GATES with `TAG=final`.
- [x] **Step 178** [V] ~1m: nothing red.
- [x] **Step 179** [C] ~2m: **MERGE**, alone in its command: `cd /home/govan/tmp/unheaded && test -z "$(git status --short --untracked-files=no)" && { git merge --no-ff -S -q feat/cnsa-now -m 'Merge feat/cnsa-now: the CNSA 2.0 profile where tools allow it, and crypto telemetry (ADR-159, ADR-160)' || { git merge --abort 2>/dev/null; git merge --no-ff --no-gpg-sign -q feat/cnsa-now -m 'Merge feat/cnsa-now: the CNSA 2.0 profile where tools allow it, and crypto telemetry (ADR-159, ADR-160)'; }; }; git log -1 --format='%h %G? %s'`
- [x] **Step 180** [B] ~55m: Separately: a clean detached worktree at develop, V-SUITE and V-GATES, remove it.
- [x] **Step 181** [V] ~1m: nothing new red; else two fixes, then `git revert -m 1`, `[STUCK]`.
- [x] **Step 182** [V]: **PHASE 11 EXIT GATE**: merged; `git worktree remove /home/govan/tmp/wt/cnsa-now && git branch -d feat/cnsa-now`.

**Amendments at execution (2026-12-15, Phase 11).** First review (`$S/cnsa-review.md`): 1 high, 8 medium, 14 low. Fixed with tests: all but R-22 (an exception entry matches by path, so a new classical site in a listed file passes that gate; `check-pq-kex` is the gate for TLS sites). Two runbooks that still make P-256 certificates (`pki/ca-compromise-root-rotation`, `security/tls-cert-rotation`) are on the sealed branch. Found beside R-07 and fixed: `scripts/well/make-tls.sh` and `scripts/gen-haproxy-dev-cert.sh` made P-256 too. Second review (`$S/cnsa-review-2.md`): `VERDICT: not ready`, 2 medium, 10 low; fixed afterwards (`247b2c433`; S-08 and S-12 in part). Two more runbooks (`pki/generate-kingdom-certs`, `pki/rotate-service-cert`) joined the sealed branch. Both rounds were used without `VERDICT: ready`, so Step 175 was stuck; Stevie ruled a third look, then the merge. Third review (`$S/cnsa-review-3.md`, on `1c87285fc`): **`VERDICT: ready`**, 8 low (T-01 to T-08). Their texts are corrected here; their code (T-01 a private key with "public" in its name is not counted, T-02, T-03, T-04, T-06, T-07, T-08) follows on develop after the merge, so that what merges is what was reviewed. Not seen by a reviewer: `99004ab5a` (packages for the two new binaries, a fixture's entry names, LIVE-PATHS) and these texts.

## PHASE 12: LIVE ON THE HOSTS, AND THE SITTING'S CHECKLIST (Steps 183-198)

**Goal**: west and east run the new binaries, report their crypto, and alert on it. Certificates and signing keys are not touched (Step 176).
**Prerequisite**: P11; the stack up (restore it by S-HOMECOMING's Appendix B1 if it is down) · **Time**: 3 h · [LIVE]

- [x] **Step 183** [B] ~20m: A rehearsal first, touching nothing live: the new code must complete every link on the certificates west has today. Copy west's live certificate directories into a temp directory under `$S` (read with sudo, mode 0700, never printed, deleted after the step) and run Step 65's link test against them: `cd /home/govan/tmp/unheaded && CNSA_E2E_CERT_DIR=$S/live-certs go test -race ./tests/e2e/ -run CNSA -v 2>&1 | tail -14` (the test reads that variable; if Step 65 did not give it one, add it on develop first with its own test).
  **Amendment (2026-12-15):** Step 65 had not given the test that variable; `tests/e2e/cnsa_rehearsal_test.go` does, with its own test. West: 19 service certificates of the compose stack and 3 of the host units, each on a Strict and a Browser listener: all 44 links complete. Two of east's are rehearsed before Step 189.
- [x] **Step 184** [V] ~1m: every link completes; group `SecP384r1MLKEM1024`, suite AES-256, `cert_alg` ECDSA-P256 with `verdict="excepted"` once Step 185's exception is in, `below_policy` before.
- [x] **Step 185** [S][LIVE] ~10m: The rollout's exceptions (corrected 2026-12-15, review R-04: the first wording would not have loaded, and a policy file that does not load stops the binary). West's and east's `/etc/unheaded/crypto-policy.yaml` (0644 root), dates filled in:
  ```yaml
  version: 1
  profile: cnsa2
  exceptions:
    # A new client refuses a server built before the reorder: it settles on AES-128.
    - {what: TLS_AES_128_GCM_SHA256, link: strict, until: <today + 7 days>, reason: "rollout of S-CNSA-NOW, servers before clients"}
    # Certificates are from before ADR-159 until the sitting reissues them.
    - {what: ECDSA-P256, link: strict, until: <today + 90 days>, reason: "certificates reissued at the sitting (S-CNSA-NOW)"}
    - {what: ECDSA-P256, link: browser, until: <today + 90 days>, reason: "certificates reissued at the sitting (S-CNSA-NOW)"}
  ```
  **Containers do not see the host's file:** west's compose override mounts it read-only at `/etc/unheaded/crypto-policy.yaml` in every service that speaks TLS; logstore-writer has a file of its own in the repository (Vector), so its mount is a copy of that with the three entries added. Check before any restart that each file loads: `UNHEADED_CRYPTO_POLICY=<file> go run ./cmd/unheaded-keygen -algo mldsa65 -dir "$(mktemp -d)" probe` prints the date and not an error. When everything runs the new build, remove the AES-128 line.
- [x] **Step 186** [S][LIVE] ~1m: Silence and mark: `scripts/monitoring/maintenance.sh 60m && scripts/monitoring/planned-stop.sh all 60m`
- [x] **Step 187** [S][LIVE] ~25m: West's containers, one at a time, rollback tags first (`:pre-cnsa-2026-12`). Order: Wotan, then its clients. An old client's Strict list holds `SecP384r1MLKEM1024`, so a new server does not strand an old client. A new client reaches an old server only under Step 185's AES-128 exception (review R-04). For each: `sudo docker compose build <svc> && sudo docker compose up -d --no-deps <svc>` for `wotan`, `timeguru`, `akira`, `auth`, `dashboard-backend`, `kanban-app`, `cuirass` if it runs, `logstore-writer`, `sword` if it runs; then the monitoring stack's `alert-mailer`. After each: healthy, and `curl -s` its `/metrics` through the path Prometheus uses shows `unheaded_tls_handshakes_total`.
- [x] **Step 188** [S][LIVE] ~20m: West's host units, binaries backed up to `/var/backups/cnsa-2026-12/` first: huginn, wiki-server, tyrin, kev-poller, osv-poller, trace-collector, syslog-relay, chaos-controller, zhen-agentd, zhen-ui-front, vor is not ours to rebuild here (its own repository). Install `unheaded-crypto-facts` and `crypto-inventory` (with the inventory of this build) with their units and timers, the account and ACL as `unheaded-crypto-reconcile.service` says, and enable both timers, before Step 190's rules; run each once by hand.
- [x] **Step 189** [S][LIVE] ~20m: East over ssh (the pack's row 5 allows changes there; nothing touches a decoy: check with `ss` inside namespaces, never a connection): its Go units from the same build, binaries backed up on east; `unheaded-crypto-facts`. East's honeypot and watch are rebuilt only if they import `pkg/tls` (`go list -deps ./cmd/honeypot | grep -c unheaded/pkg/tls`): if 0, leave them.
- [x] **Step 190** [S][LIVE] ~10m: Rules and routing: Prometheus reloads the rule files from develop (SIGHUP, as on 2026-12-08), Alertmanager its generated config; VictoriaMetrics' scrape list regenerated if a job was added for the facts.
- [x] **Step 191** [B][V] ~15m: Fifteen minutes later:
  ```bash
  q(){ curl -s http://127.0.0.1:9090/api/v1/query --data-urlencode "query=$1" | jq -r '.data.result[] | (.metric|to_entries|map(.key+"="+.value)|join(",")) + " " + .value[1]'; }
  q 'sum by (profile,group,suite,verdict) (unheaded_tls_handshakes_total)'; q 'unheaded_tls_suite_reorder_active == 0'; q 'min(unheaded_tls_cert_not_after_seconds) - time()'; q '(time()-unheaded_crypto_key_oldest_seconds{kind="wireguard_psk"})/86400'; q 'unheaded_sshd_kex_classical_offered'; q 'up == 0'
  curl -s http://127.0.0.1:9090/api/v1/alerts | jq -r '.data.alerts[] | select(.state!="inactive") | .labels.alertname + " " + .state' | sort | uniq -c
  ```
  Expect: Strict links on `SecP384r1MLKEM1024` with `TLS_AES_256_GCM_SHA384`; no reorder gauge at 0; the PSK's true age (so `KeyOverAge` pending or firing to the digest: correct, it is FND-016); `classical_offered` 1 on west, 0 on east; no target down but the known one; no failed unit.
- [x] **Step 192** [D] ~30m: A link below policy that is ours → read that service's log line, fix on a branch by Phase 11's rule, redeploy that service. A service that will not start → its rollback tag or its `.before` binary, name it in the hand-off, go on with the others.
- [x] **Step 193** [W] ~20m: `$S/sitting.md` and, copied, a section of `next.md`: **the sitting with Stevie**, in order, each with its command and its undo: (1) reissue both CAs and every certificate (`scripts/gen-dev-certs.sh` into a new directory, services restarted onto it one at a time, the old root kept in the bundle for a week), and import the new browser CA into his browser; (2) roll each signing key to ML-DSA-87 (the list of keys and owners from Phase 5's wiki part; the build key waits for its ceremony); (3) west's sshd to hybrid-only with the OpenSSH row's lists, behind the self-reverting rehearsal, after his LAN clients are checked (E2); (4) the WireGuard PSK rotation and its weekly timer (FND-016: the root SSH key decision); (5) PostgreSQL 18 (FND-015, its own window, after a restore drill); (6) remove the policy exception of Step 185. And the questions only he can answer: ADR-159's ten and ADR-160's eight, with this plan's seven decisions for review.
- [x] **Step 194** [B] ~10m: `go run ./cmd/crypto-inventory collect-host` for west and east from the new series; commit the two host files if they changed.
- [x] **Step 195** [W] ~10m: `wiki/Crypto-Policy.md`: "On west and east since <date>"; the series file: plan 5's State; `next.md` first section (what is live, what is excepted until when, backups left, unsigned commits).
- [x] **Step 196** [W] ~5m: A Stuck Report at the end of this file if needed.
- [x] **Step 197** [C] ~2m: Commit.
- [ ] **Step 198** [V]: **PLAN EXIT**: Step 191's expectations hold; `git -C /home/govan/tmp/unheaded status --short` shows only `?? demos/doom/`.

**Amendments at execution (2026-12-15, Phase 12).** West and east run this since 2026-12-15 19:06-19:20Z.
- Prometheus reads its rules from the main checkout and reloads them every 30 s, so on west the merge itself rolled the rules out, before the binaries: about fifteen crypto alerts (urgency none, no mail) until the services followed. Binaries before rules means binaries before the merge.
- R-04 was seen live: Akira and dashboard-backend each made an AES-128 connection, under Step 185's exception, to a service not yet rolled.
- Step 188: syslog-relay and well-retention link no TLS of ours and were left. huginn was left too, wrongly: it has this plan's two PostgreSQL series (fourth review, U-02); it follows with the small queue of 2026-12-15.
- Step 190 was half done: Prometheus reloads by itself, Alertmanager does not, so the crypto alerts reached nobody's digest until its reload at 20:00:51Z (`curl -X POST localhost:9093/-/reload`). Step 189: the honeypot and watch neither.
- East's kev-poller was a build of October that listened on every interface; the new one listens on loopback unless told, and Prometheus lost it. `KEV_LISTEN` in east's env file names loopback and the overlay now, with `AUTH_ENABLED=true`. Compare `ss -ltn` before and after a swap: the unit being up does not show it.
- With a policy file on the host the test suite read it. Tests ignore the host's file now (`pkg/cryptopolicy`).
- `scripts/kingdom-startup.sh` did not load a monitoring override; it does (`bf95507b2`).
- Migrations 071 and 072 applied 19:20Z from a scratch manifest without 063 (backup `pre-batch-20261215T192024Z`); no rows were there to change.
- Step 191: 19 of 19 targets, strict links only `SecP384r1MLKEM1024` with `TLS_AES_256_GCM_SHA384`, none below policy, no reorder lost, `KeyOverAge` for the WireGuard PSK of both hosts and `SSHClassicalOffered` for west: expected, both in the sitting.
- Rollback: images `:pre-cnsa-2026-12`, binaries in `/var/backups/cnsa-2026-12/` on both hosts. An old build needs the AES-128 exception on its new clients while it runs (Appendix A1).
- Not done here: Step 154's three controls (their series exist now) and everything in the sitting's list.
- The third review's lows are closed: T-01, T-03, T-06, T-08 with tests, T-04 and T-07 with the last of theirs after the fourth review (`cnsa-review-4.md`, `VERDICT: ready`, 5 low, fixed on the small queue's branch), T-02 and T-05 in the texts.

### Post-execution Definition of Done
Every step checked, `[STUCK]` or `[STEVIE]`; `go.mod` unchanged; every mutant list red only; no certificate or key on a host was replaced; every exception has a date; nothing pushed.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A1. After Step 187 two services cannot talk.** Their logs name the alert. A `no_allowed_group` refusal between two of ours means one side is an old build: finish the restart of both. Not that → that service's rollback tag, `sudo docker compose up -d --no-deps <svc>`; the old build speaks to new Strict servers, and new clients speak to it only while Step 185's AES-128 exception runs: leave that in until the rollback is undone.
**A2. `unheaded_tls_suite_reorder_active` is 0 somewhere.** That binary was built without the import (Step 48's test should have caught it) or a Go release changed the internal. Strict links on it refuse: restore its previous build, then fix on a branch.
**A3. A browser cannot reach a front after Step 187.** It offered no hybrid group (an old browser). The front's log line says so. The fix is the browser; if Stevie needs that browser today, a dated exception for that front's listener in the policy file and a restart of the front.
**A4. A seal, a cask or a topic that verified yesterday is refused.** Phase 5's promise is broken. Restore the previous binary of the verifier, capture the artefact as a golden test, fix on a branch.
**A5. A flood of crypto alerts in the digest.** Expected once: the PSK's age, west's sshd, the P-256 certificates (excepted). Anything else is real. Never silence a rule by raising a threshold in the host's policy file without writing the reason beside it.
**A6. Context or usage runs out.** Commit verified work; write the step reached in `$S/progress.txt` and `next.md`. In Phase 12, never stop between a service's stop and its start.

## APPENDIX B: WHAT IS BUILT, WHAT IS EXCEPTED

| Area | Built here | Excepted, with a bump note |
|---|---|---|
| Key exchange, both ends ours | `SecP384r1MLKEM1024`, `MLKEM1024` | |
| Key exchange, browsers | 1024 first, `X25519MLKEM768` allowed, no classical | browsers stop at 768 |
| TLS 1.3 cipher | AES-256 first; Strict refuses anything else | third-party Go services keep Go's order |
| Certificates | P-384 and ML-DSA-87 from two CAs, in code and dev | hosts keep P-256 until the sitting; browsers cannot verify ML-DSA |
| Signed state | ML-DSA-87 on `crypto/mldsa`; 65 verified until the policy's date | keys on hosts roll at the sitting |
| Secrets, API keys, envelopes | AES-256-GCM, HKDF-SHA-384, SHA-384 for what is new | what is stored keeps its format until rewritten by use |
| SSH, WireGuard, the Well | repository configs at today's best | the tools' own limits; host changes at the sitting |
| Tokens | | Ed25519 until ADR-159's question 1 is ruled |
| Monitoring | layer A, huginn's facts, generated rules, reconciliation | layer B (eBPF) not in this plan |

## APPENDIX C: VERIFICATION BLOCKS

**COMMIT**: message in `$S/msg.txt` (file-writing tool), files by name: `git commit -q -S -F $S/msg.txt 2>/dev/null || git commit -q --no-gpg-sign -F $S/msg.txt; git log -1 --format='%h %G? %s'`

**V-SUITE**: `cd $D && go build ./... && go vet ./... 2>&1 | tail -3; go test -race -count=1 ./... > $S/suite.$TAG.log 2>&1; echo "ok $(grep -c '^ok' $S/suite.$TAG.log) FAIL $(grep -c '^FAIL' $S/suite.$TAG.log)"; grep -E '^(FAIL|--- FAIL|panic:)' $S/suite.$TAG.log | head -20`

**V-GATES**: `cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/ci-local.sh > $S/ci.$TAG.log 2>&1; tail -45 $S/ci.$TAG.log | grep -E 'PASS|FAIL|SKIP|passed|failed'; git checkout -q -- sbom/ 2>/dev/null; PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --quick > $S/gates.$TAG.log 2>&1; tail -12 $S/gates.$TAG.log`

## APPENDIX D: THE REVIEWER'S BRIEF (Step 173)

> You are reviewing code you did not write. Repository `/home/govan/tmp/wt/cnsa-now`, branch `feat/cnsa-now` at `<tip>`. Read `docs/adr/ADR-159-cnsa2-as-the-built-in-crypto-profile.md`, `docs/adr/ADR-160-crypto-observability.md` and Appendix B of `docs/battle-plans/S-CNSA-NOW-battle-plan.md`; then `git diff develop...HEAD`. Change nothing in the tree.
>
> Try to: complete a handshake with a Strict server using `X25519MLKEM768`, a classical group, or AES-128; complete one with a browser-facing listener using a classical group; make the policy file allow something the floor forbids; make a binary run without the AES-256 reorder and without anything noticing; get a new certificate on P-256; verify an ML-DSA-65 signature after the policy's date, or a signature of the wrong length for its key; open a stored secret of an unknown version; make the handshake observer change a handshake's outcome, grow the set of series without bound, or log key material; make `unheaded-crypto-facts` run a command it was not meant to, follow a symlink, or read a key's contents; find a place that still signs with ML-DSA-65 by default; find something that an old artefact or an old peer can no longer do that it could before (a seal, a cask, a topic, a client from last month). Weaken each check you find in a copy (`go test -overlay`) and see whether a test goes red.
>
> Write `/home/govan/.local/state/unheaded/cnsa-now/cnsa-review.md`: method in five lines; a table `id | severity | file:line | what goes wrong | fix`; a last line exactly `VERDICT: ready` or `VERDICT: not ready`. No praise, no summary of the code.

## APPENDIX E: QUICK REFERENCE

| Thing | Value |
|---|---|
| Go identifiers | `tls.SecP384r1MLKEM1024` (4589), `tls.MLKEM1024` (514), `tls.X25519MLKEM768` (4588), `tls.TLS_AES_256_GCM_SHA384` (0x1302), `tls.MLDSA87` (0x0906) |
| Sizes | ML-DSA-65: signature 3,309, public key 1,952. ML-DSA-87: signature 4,627, public key 2,592. Seeds are 32 bytes for both |
| Go facts (1.27.4) | `CurvePreferences` order is ignored; `defaultCipherSuitesTLS13` and `...NoAES` in `crypto/tls/defaults.go` are reachable by `go:linkname` and promised stable in type |
| Files | `config/crypto-policy.yaml`, host copy `/etc/unheaded/crypto-policy.yaml` (`UNHEADED_CRYPTO_POLICY`); `compliance/crypto/exceptions.yaml`; `monitoring/prometheus/rules/crypto.yml` (generated) |
| New packages and binaries | `pkg/cryptopolicy`, `pkg/tls/aes256`, `pkg/crypto/mlsig`, `cmd/unheaded-crypto-facts` |
| Gates | `scripts/check-pq-kex.sh`, `scripts/check-crypto-inventory.sh`, the generated-rules gate added in Step 149 |

---

*S-CNSA-NOW Battle Plan, forged 2026-12-10*
*13 Phases. 198 Steps. As strong as today's tools allow, with a dated note on every place that is not there yet.*
