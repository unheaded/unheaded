<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-KEY-GATE BATTLE PLAN: 12 Phases, 196 Steps

**Date**: 2026-12-10
**Sprint**: S-KEY-GATE: ADR-157. An admin's login needs a security key, checked by our own WebAuthn verifier on the standard library; reverting an executor write through the API needs a fresh touch. Plan 2 of `SPRINT-SERIES-2026-12-10.md`
**Prerequisite**: `develop` clean; for Phase 8 only, S-HOMECOMING's Phase 4 merged (`RevertAction(ctx, id, expectSHA)` on develop). Phases 0 to 7 and 9 need nothing from it
**Target**: on branch `feat/key-gate`, then on `develop`: `pkg/webauthn` (bounded CBOR, ES256 and EdDSA, assertion and registration checks, fuzzed); the issuer asks an admin for a key after the password and puts `amr` and `auth_time` in the token; keys are enrolled in the browser behind a host code; a breakglass at the host; an API revert that needs an admin session with `hwk` and a fresh assertion bound to that revert. Stevie's test case passes against software keys. Nothing is installed on a host
**Estimated Duration**: 22 to 28 hours over 4 or 5 sessions, unattended; Phase 11 is Stevie's
**Agent Strategy**: one coordinator. Phases 1 and 2 are a chain; 3 needs 2; 4 needs 3; 5 needs 4; 6 needs 5; 7 needs 4; 8 needs 4 and S-HOMECOMING; 9 needs 6, 7 and 8 (or 8 marked `[BLOCKED]`)
**Commit Cadence**: every 5 steps, at every exit gate, before every skip; signed, `--no-gpg-sign` when gpg does not answer; files staged by name; never pushed
**Stuck Protocol**: skip after 3x a step's estimate or 2 failed debug attempts; `[STUCK]`, commit, next independent phase

## Answers this plan is built on (none are open)

| Source | Ruled |
|---|---|
| ADR-157 Q1 | `admin` only: `AUTH_MFA_ROLES` defaults to `admin` |
| Q2 | enrolment in the browser: log in, give the password again, touch the key. The first key needs a one-time code read on the host; a later key needs a touch of a key already enrolled |
| Q3 | a fresh touch for every revert |
| Q4 | the YubiKey 4 (U2F, touch only) counts as one key; user verification is per credential, not required of all |
| Q5 | RP ID `demo.unheaded.org`, a config key (`AUTH_WEBAUTHN_RP_ID`); changing it means enrolling again |
| ADR-157 section 1 | our own verifier, standard library only; a bounded CBOR reader (maps, arrays, byte and text strings, integers, booleans; depth 4; 4 KiB); ES256 and EdDSA only; no attestation; a counter that goes back refuses the login and raises an audit event |
| ADR-157 section 2 | key list, key removal and `mfa reset` are host commands; the reset writes an audit event and sends an immediate mail |
| Ask 36b | password plus any one enrolled key by default; `AUTH_MFA_MIN_KEYS` requires more. Test case: one admin, a password, two keys |
| Series rulings 2 and 3 | the stack may be restored when needed; a finished branch is merged by the agent after suite and gates |
| Standing | no new third-party module (`go.mod` and `go.sum` unchanged); every parser of untrusted input is fuzzed; limits and names are config keys documented in the wiki; no secret, code or assertion is ever logged |

## Decisions this plan makes (each is a `[DECIDE]` step; listed here so a reader sees them first)

| Step | Decision | Recommendation |
|---|---|---|
| 62 | Where a credential's moving parts live | The credential (id, key, UV flag, name, added) in the users file; its counter and last-used time in a state file the server owns. A login never rewrites the file that holds password hashes |
| 78 | What an admin with no key yet can do | Log in with the password alone and receive a token with no role and `mfa: enrol`: good only for enrolling the first key. No admin power without a key |
| 96 | How the browser reaches the ceremony | Through the fronts, as today: the front relays the options and the assertion to the issuer, and the issuer accepts only exact origins listed in `AUTH_WEBAUTHN_ORIGINS`, each on or under the RP ID. S-FEDERATE later moves the page to the issuer and reuses the same endpoints |
| 137 | How a service learns the user's roles and factors | The front's service token already names the user in `act`; `act` gains `roles` and `amr`, signed by the front. The revert accepts them only from fronts in `ZHEN_REVERT_FRONTS` |
| 139 | Which front carries the two revert routes | The one that already proxies to zhen-agentd, if any; otherwise dashboard-backend gains exactly those routes and one plain page |
| 158 | Which alerts mail at once | `AuthMFAReset` (ADR-157 says so) and `AuthKeyCounterRegressed` (a cloned key is an indicator of compromise). Everything else to the digest |

## LEGEND

[B] Bash · [V] verification, must pass · [D] debug · [W] write a file · [R] read · [S] sudo · [C] commit · [CODE] implementation · [TEST] a test written first and seen red · [DECIDE] proceed on the recommendation · [ESCALATE] stop this phase and ask · [SECURITY] a security check · [STUCK] / [BLOCKED]

Paths:

```
R=/home/govan/tmp/unheaded                       # main checkout, stays on develop
W=/home/govan/tmp/wt/key-gate                    # this plan's worktree, branch feat/key-gate
S=/home/govan/.local/state/unheaded/key-gate     # records, not in the repository
CIV=/var/tmp/unheaded-sprint/civenv/bin
```

Every `go` command runs in `$W` unless a step says otherwise. COMMIT, V-SUITE and V-GATES are in Appendix C.

## SITUATION

**Have:** `cmd/unheaded-auth` (password login at `POST /login`, EdDSA tokens of 15 minutes, lockout 12 and 30 from a root-owned file, users in a 0600 JSON file, `user add|list|del`); `pkg/bff` (each front posts the password to the issuer and keeps the token server-side; sessions in memory or in the Well); `pkg/zhenapproval/device.go` (zhen-claude approvals already carry a FIDO2 signature).

**Need:** everything in the Target. Nothing in the tree parses CBOR or COSE, no token carries `amr`, no browser is ever asked for a key.

**Not in this plan:** attestation; passkeys synced by a vendor; a key for operators or observers; SAML; the move of the login page to the issuer (S-FEDERATE).

## PREFLIGHT HYPOTHESES

| # | Hypothesis | Checked by | If false |
|---|---|---|---|
| H1 | `go.mod` has no CBOR, COSE or WebAuthn module | Step 5 | STOP: read why one is there |
| H2 | The issuer writes its users file only from `user` subcommands | Step 6 | Step 62's design must take the other writer into account |
| H3 | `auth.JWTClaims` has no `amr` or `auth_time` | Step 7 | reuse what exists |
| H4 | The token verifier in `pkg/auth` ignores unknown claims (old services keep working) | Step 8 | Phase 6 adds the fields to the verifier first, in its own commit |
| H5 | `RevertAction` with three arguments is on develop | Step 9 | Phase 8 is `[BLOCKED]` until S-HOMECOMING Phase 4 |
| H6 | `crypto/ecdsa`, `crypto/ed25519`, `crypto/sha256`, `encoding/asn1` suffice for the signature checks | Step 10 | none expected |

## KNOWN FAILURES BASELINE

Written by Step 12 to `$S/baseline.txt` from develop. A red item not on it is this plan's.

## DEPENDENCY MAP

```
P0 ─► P1 cbor ─► P2 webauthn ─► P3 credentials, host commands ─► P4 login step ─┬─► P5 enrolment ─► P6 fronts ─┐
                                                                                 ├─► P7 test case ◄────────────┤
                                                                                 └─► P8 revert API (needs S-HOMECOMING P4)
                                                                    P9 alerts, docs ─► P10 review, merge ─► P11 Stevie's drill
```
Critical path: P0 → P1 → P2 → P3 → P4 → P5 → P6 → P7 → P9 → P10.

---

## PHASE 0: PREFLIGHT (Steps 1-14)

**Goal**: a worktree, the hypotheses checked, a baseline.
**Prerequisite**: none · **Time**: 55 min · **Agent**: Coordinator

- [x] **Step 1** [B] ~30s: `cd /home/govan/tmp/unheaded && git branch --show-current && git status --short && git log -1 --format='%h %s'`
- [x] **Step 2** [V] ~10s: `develop`, nothing modified. If not → STOP.
- [x] **Step 3** [B] ~30s: `mkdir -p /home/govan/.local/state/unheaded/key-gate && git -C /home/govan/tmp/unheaded worktree add -b feat/key-gate /home/govan/tmp/wt/key-gate develop`
- [x] **Step 4** [B] ~30s: `for t in go jq curl; do command -v $t >/dev/null && echo "$t ok" || echo "$t MISSING"; done; go version`
- [x] **Step 5** [PREFLIGHT] ~30s: H1: `cd /home/govan/tmp/wt/key-gate && grep -niE 'cbor|cose|webauthn|fido' go.mod go.sum | head` → nothing.
- [x] **Step 6** [PREFLIGHT] ~1m: H2: `git grep -n 'writeUsersFile(' -- cmd/unheaded-auth | grep -v _test` → callers only in `usercmd.go`.
- [x] **Step 7** [PREFLIGHT] ~30s: H3: `git grep -n -i '"amr"\|auth_time' -- pkg/auth cmd/unheaded-auth pkg/bff | head` → nothing.
- [x] **Step 8** [PREFLIGHT] ~3m: H4: read `pkg/auth/jwt_eddsa.go` and the JWKS verifier: does decoding use `DisallowUnknownFields`? Write the answer in `$S/preflight.txt`.
- [x] **Step 9** [PREFLIGHT] ~30s: H5: `git grep -n 'func (c \*Champion) RevertAction' -- pkg/champion` → a signature with `expectSHA`. If not: write `P8 BLOCKED` in `$S/preflight.txt`.
- [x] **Step 10** [PREFLIGHT] ~1m: H6: `go doc crypto/ecdsa VerifyASN1 | head -5; go doc crypto/ed25519 Verify | head -3`
- [x] **Step 11** [B] ~25m: V-SUITE with `D=$W TAG=baseline`.
- [x] **Step 12** [W] ~2m: `$S/baseline.txt`: develop's commit, `ok` count, every `FAIL` line.
- [x] **Step 13** [B] ~1m: `go test ./cmd/unheaded-auth/ ./pkg/bff/... ./pkg/auth/... 2>&1 | tail -5` → all ok.
- [x] **Step 14** [V]: **PHASE 0 EXIT GATE**: worktree on `feat/key-gate`; H1 to H4 and H6 hold; H5 recorded.

## PHASE 1: A BOUNDED CBOR READER (Steps 15-32)

**Goal**: `pkg/webauthn/cbor.go` reads exactly what WebAuthn needs and refuses everything else, and a fuzzer cannot make it panic, loop or allocate past its cap.
**Prerequisite**: P0 · **Time**: 2.5 h · **Agent**: Coordinator

Contract (ADR-157 section 1): major types 0 and 1 (integers that fit `int64`), 2 (byte string), 3 (text string, valid UTF-8), 4 (array), 5 (map), and the simple values true and false. Refused: floats, tags, null, undefined, indefinite lengths, a length that is not the shortest form, duplicate map keys, a map key that is not an integer or a text string, nesting deeper than 4, input longer than 4096 bytes, a declared length past the input, trailing bytes unless the caller asks for the remainder (the authenticator data needs it once).

- [x] **Step 15** [W] ~10m: `pkg/webauthn/doc.go`: the package comment: what it verifies, what it refuses, that it uses the standard library only, ADR-157.
- [x] **Step 16** [TEST] ~30m: `pkg/webauthn/cbor_test.go`, red first: a table of accepted inputs with their decoded values (each type, the empty map, nesting of 4), and a table of refused inputs, one row per refusal in the contract above, each with the error it must return.
- [x] **Step 17** [B] ~30s: `go test ./pkg/webauthn/ 2>&1 | tail -3` → does not build (red).
- [x] **Step 18** [CODE] ~60m: `pkg/webauthn/cbor.go`: `type Value` (a small sum type: `Int`, `Bytes`, `Text`, `Array`, `Map`, `Bool`); `Decode(b []byte) (Value, error)`; `DecodeFirst(b []byte) (Value, rest []byte, err error)`. No recursion without the depth counter; no `make` sized from input without checking it against the remaining length first; no `reflect`, no `unsafe`.
- [x] **Step 19** [B][V] ~1m: `go test -race ./pkg/webauthn/ 2>&1 | tail -3` → ok.
- [x] **Step 20** [TEST] ~15m: `FuzzCBOR` in `pkg/webauthn/fuzz_test.go`: seeds from both tables; properties: never panics; an accepted input re-encodes (a test-only canonical encoder) to the same bytes; decoding allocates less than 64 KiB (`testing.AllocsPerRun` on a few large seeds in a plain test, not in the fuzz body).
- [x] **Step 21** [B] ~4m: `go test ./pkg/webauthn/ -run '^$' -fuzz '^FuzzCBOR$' -fuzztime 180s 2>&1 | tail -4`
- [x] **Step 22** [V] ~10s: no crasher. A crasher → it is a real bug: fix, keep the input under `testdata/fuzz/FuzzCBOR/`, rerun.
- [x] **Step 23** [C] ~2m: Commit.
- [x] **Step 24** [SECURITY] ~15m: Hostile shapes, each a test: 4 KiB of nested arrays; a map declaring 2^32 pairs; a byte string declaring 2^63 bytes; the same key twice with different values; a 1-byte integer written in 8 bytes. Each refused in under a millisecond.
- [x] **Step 25** [B][V] ~1m: `go test ./pkg/webauthn/ -run 'Hostile' -v 2>&1 | tail -8` → ok.
- [x] **Step 26** [B][V] ~10m: Mutants, each applied, seen red, undone with `git checkout -- pkg/webauthn/cbor.go`: (a) drop the depth check; (b) drop the duplicate-key check; (c) accept a non-shortest length; (d) accept trailing bytes in `Decode`. Results to `$S/cbor-mutants.txt`.
- [x] **Step 27** [V] ~10s: four red.
- [x] **Step 28** [B][V] ~1m: `go vet ./pkg/webauthn/ && gofmt -l pkg/webauthn | wc -l` → clean, `0`.
- [x] **Step 29** [B] ~2m: `PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --list | grep -iE 'gosec|nosec|fuzz' | head` then run the gosec gate it names on this package.
- [x] **Step 30** [V] ~10s: zero issues, no `#nosec` added.
- [x] **Step 31** [C] ~2m: Commit.
- [x] **Step 32** [V]: **PHASE 1 EXIT GATE**: Steps 19, 22, 25, 27 and 30 hold.

## PHASE 2: THE VERIFIER (Steps 33-58)

**Goal**: `pkg/webauthn` checks an assertion and reads a registration exactly as ADR-157 section 1 lists, with a software authenticator for tests.
**Prerequisite**: P1 · **Time**: 4 h · **Agent**: Coordinator

Types, all in `pkg/webauthn`:

| Name | What |
|---|---|
| `Credential{ID []byte; COSEKey []byte; Alg int; UVRequired bool}` | what the caller stores |
| `RelyingParty{ID string; Origins []string}` | the RP ID and the exact origins accepted |
| `VerifyAssertion(rp, cred, challenge, clientDataJSON, authData, sig) (signCount uint32, flags Flags, err error)` | the checks below |
| `ParseRegistration(rp, challenge, clientDataJSON, attestationObject) (Credential, signCount uint32, err error)` | `fmt` must be `none`; the credential is read from the attested credential data |
| `webauthntest.Authenticator` | a software key for tests: P-256 or Ed25519, a counter, UV on or off, `Register` and `Assert` |

Assertion checks, each with its own error and its own test: `clientDataJSON` is at most 1 KiB, strict JSON, `type` is `webauthn.get`, `challenge` equals ours (base64url, no padding, constant-time compare), `origin` is one of `rp.Origins` exactly, `crossOrigin` is absent or false; `authData` is at least 37 bytes; its `rpIdHash` equals SHA-256 of `rp.ID`; the user-present flag is set; the user-verified flag is set when `cred.UVRequired`; extensions and attested data flags are tolerated but their bytes must parse; the signature verifies over `authData ‖ SHA-256(clientDataJSON)` with the credential's key and its own algorithm only (ES256: ASN.1 DER, P-256, SHA-256; EdDSA: Ed25519). The counter comparison is the caller's (it needs the stored value); `VerifyAssertion` returns the new count.

- [x] **Step 33** [TEST] ~30m: `pkg/webauthn/webauthntest/authenticator.go` and its own test: `Register` returns a `clientDataJSON` and an attestation object with `fmt: "none"`; `Assert` returns `clientDataJSON`, `authData`, `sig`; options to set the origin, the flags, the counter and to corrupt any one field.
- [x] **Step 34** [TEST] ~20m: `pkg/webauthn/cose_test.go`, red first: an ES256 key (kty 2, alg -7, crv 1, 32-byte x and y on the curve) and an EdDSA key (kty 1, alg -8, crv 6, 32 bytes) parse; refused: RS256 (-257), P-384, a point not on the curve, a missing field, an extra unknown label, `alg` and `kty` that disagree.
- [x] **Step 35** [CODE] ~40m: `pkg/webauthn/cose.go`: `parseCOSEKey([]byte) (crypto.PublicKey, alg int, err error)` on Phase 1's reader.
- [x] **Step 36** [B][V] ~1m: `go test -race ./pkg/webauthn/... 2>&1 | tail -4` → ok.
- [x] **Step 37** [C] ~2m: Commit.
- [x] **Step 38** [TEST] ~40m: `pkg/webauthn/assertion_test.go`, red first: one accepted assertion per algorithm; then one refused case per check in the list above (17 cases: wrong type, wrong challenge, origin with a trailing slash, origin with another scheme, origin of a sibling host, `crossOrigin: true`, oversized client data, client data with a duplicate key, short `authData`, wrong `rpIdHash`, user presence off, UV required and off, bad signature, signature by another key, ES256 signature given for an EdDSA credential, a high-S or non-DER signature, trailing bytes after the extensions).
- [x] **Step 39** [CODE] ~70m: `pkg/webauthn/assertion.go` and `clientdata.go`. Client data is decoded with `encoding/json` into a struct with `DisallowUnknownFields` off (browsers add fields) but duplicate keys refused by a token walk first.
- [x] **Step 40** [B][V] ~1m: `go test -race ./pkg/webauthn/... 2>&1 | tail -4` → ok.
- [x] **Step 41** [C] ~2m: Commit.
- [x] **Step 42** [TEST] ~25m: `pkg/webauthn/registration_test.go`, red first: a registration from each kind of software key yields the credential that then verifies its own assertion; refused: `type` not `webauthn.create`, wrong challenge, wrong origin, `fmt` other than `none`, a non-empty `attStmt`, no attested credential data flag, a credential id longer than 1023 bytes, an unsupported algorithm, an attestation object over 4 KiB.
- [x] **Step 43** [CODE] ~50m: `pkg/webauthn/registration.go`.
- [x] **Step 44** [B][V] ~1m: `go test -race ./pkg/webauthn/... 2>&1 | tail -4` → ok.
- [x] **Step 45** [TEST] ~15m: `FuzzAuthData`, `FuzzClientData`, `FuzzAssertion`, `FuzzRegistration`: never panic; never accept an input the software key did not make (the fuzz body verifies against a fixed credential and challenge and fails on `err == nil` unless the input equals the seed).
- [x] **Step 46** [B] ~9m: each of the four for 120 s: `for f in FuzzAuthData FuzzClientData FuzzAssertion FuzzRegistration; do go test ./pkg/webauthn/ -run '^$' -fuzz "^$f\$" -fuzztime 120s 2>&1 | tail -2; done`
- [x] **Step 47** [V] ~10s: no crasher, no accepted forgery.
- [x] **Step 48** [C] ~2m: Commit.
- [x] **Step 49** [B][V] ~20m: Mutants on `assertion.go`, one at a time, each must turn a named test red: drop the origin check; compare the origin by prefix; drop the `rpIdHash` check; ignore the UP flag; ignore `UVRequired`; verify over `authData` alone; accept any algorithm for any key; compare the challenge after base64 decoding with padding allowed. Results to `$S/verifier-mutants.txt`.
- [x] **Step 50** [V] ~10s: eight red. A green mutant → the missing test is written, then repeat.
- [x] **Step 51** [SECURITY] ~15m: Constant-time and logging: `git grep -n 'bytes.Equal\|==' pkg/webauthn/*.go | grep -i 'challenge\|hash'` → challenge and hash comparisons use `subtle.ConstantTimeCompare`; `git grep -n 'log\.\|fmt.Print' pkg/webauthn/*.go | grep -v _test` → the package logs nothing.
- [x] **Step 52** [B][V] ~1m: `go test -race -count=1 ./pkg/webauthn/... -cover 2>&1 | tail -4` → ok, coverage of `pkg/webauthn` at least 90%.
- [x] **Step 53** [B] ~2m: The package's doc comment, one per package: `go vet ./pkg/webauthn/... && go doc ./pkg/webauthn | head -20`
- [x] **Step 54** [B] ~2m: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json && git diff --stat compliance/crypto/cbom.cdx.json | tail -1`
- [x] **Step 55** [V] ~1m: the inventory gains rows for the ECDSA P-256 and Ed25519 verification in `pkg/webauthn`, status `classical-signature`. They are what security keys can do today (ADR-159, "What cannot meet it").
- [x] **Step 56** [B][V] ~1m: `git diff develop --stat -- go.mod go.sum | wc -l` → `0`.
- [x] **Step 57** [C] ~2m: Commit.
- [x] **Step 58** [V]: **PHASE 2 EXIT GATE**: Steps 44, 47, 50, 52 and 56 hold.

### Phases 1-2 Definition of Done
One package, no dependency, five fuzz targets, twelve mutants red, coverage at least 90%, nothing logged.

## PHASE 3: CREDENTIALS AT THE ISSUER, AND THE HOST COMMANDS (Steps 59-76)

**Goal**: a user's keys are stored, listed and removed; a one-time enrolment code and the breakglass exist; nothing asks for a key yet.
**Prerequisite**: P2 · **Time**: 3 h · **Agent**: Coordinator

- [x] **Step 59** [R] ~10m: Read `cmd/unheaded-auth/users.go` (the `usersFile` type, `parseUsers`, `writeUsersFile`, `readPrivateFile`) and `usercmd.go`.
- [x] **Step 60** [TEST] ~25m: `cmd/unheaded-auth/keys_test.go`, red first: a users file with a `"webauthn"` list per user parses; unknown fields are still refused; at most 8 credentials a user; a credential id listed twice (any user) is refused; a bad COSE key is refused at load, naming the user; a file without the field parses as before (today's files keep working).
- [x] **Step 61** [CODE] ~40m: The users file's user entry gains `webauthn: [{id, cose_key, alg, uv_required, name, added}]` (base64url without padding for the two byte fields; `name` at most 32 printable characters; `added` RFC 3339). `user` gains `keys []webauthn.Credential` with names.
- [x] **Step 62** [DECIDE] ~2m: Counter and last-used time. RECOMMENDATION: a state file `mfa-state.json` under `AUTH_STATE_DIR` (default `/var/lib/unheaded/auth`, 0700, the issuer's account), written atomically (temp file, `fsync`, rename) after each accepted assertion: `{credential id: {sign_count, last_used}}`. Rationale: a login must not rewrite the file that holds the password hashes; that file stays the operator's. Losing the state file resets counters to zero once: the next assertion is accepted and the issuer logs a warning and counts `unheaded_auth_mfa_state_reset_total`. Override only if the issuer's unit cannot be given a writable state directory: then the counter is kept in memory only and the wiki says a restart forgets it.
- [x] **Step 63** [TEST][CODE] ~40m: `cmd/unheaded-auth/mfastate.go` with tests first: load (missing file is empty; a corrupt file refuses to start), `advance(id, newCount) error` (refuses `newCount <= stored` unless both are 0, which keys without a counter send), atomic save, a cap of 8000 entries, file mode 0600 checked on load.
- [x] **Step 64** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 65** [C] ~2m: Commit.
- [x] **Step 66** [TEST] ~25m: `cmd/unheaded-auth/keycmd_test.go`, red first: `user key list <user>` prints name, algorithm, UV, added, last used, never the key; `user key del <user> <name>` removes one and refuses an unknown name; `user key enrol-code <user>` prints one code of 10 groups of 4 characters once, stores only its SHA-256 with a 10-minute expiry in `enrol-codes.json` (0600) in the state directory, and replaces any earlier code for that user; `user mfa reset <user>` removes every key, writes `mfa_reset_at` into the user's entry and asks for the word `reset` on the terminal (or `--yes`).
- [x] **Step 67** [CODE] ~60m: `cmd/unheaded-auth/keycmd.go`, wired into `runUser`; every write of the users file takes an exclusive `flock` on a `.lock` file beside it and replaces the file atomically; the usage text and `--help` gain the four commands (`pkg/cmdline`).
- [x] **Step 68** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 69** [SECURITY] ~10m: The code is 160 bits from `crypto/rand`; compared in constant time; single use; a wrong code counts against the same lockout as a wrong password (wired in Phase 5); it appears in no log line: `git grep -n 'code' cmd/unheaded-auth/keycmd.go | grep -i 'log\.' | wc -l` → `0`.
- [x] **Step 70** [TEST][CODE] ~25m: Config keys, read in `main.go` beside the existing ones, each validated at start with a test per refusal: `AUTH_MFA_ROLES` (default `admin`; empty turns the second factor off), `AUTH_MFA_MIN_KEYS` (default 1, 1 to 4), `AUTH_WEBAUTHN_RP_ID` (a host name; required when any user holds a key), `AUTH_WEBAUTHN_ORIGINS` (exact `https://` origins, each host equal to the RP ID or under it; `http://localhost` only with the dev flag), `AUTH_STATE_DIR`.
- [x] **Step 71** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 72** [B] ~2m: `scripts/gen-man.sh 2>&1 | tail -2; scripts/check-version-flag.sh 2>&1 | tail -2`
- [x] **Step 73** [V] ~10s: the man page lists the new commands; the version gate passes.
- [x] **Step 74** [B] ~2m: The unit gets its state directory: add `StateDirectory=unheaded/auth` (mode 0700) to the issuer's unit under `deploy/systemd/`, if the issuer has one (`ls deploy/systemd | grep -i auth`); the compose service gets a named volume for `AUTH_STATE_DIR` and the variable, defaulting as above. `scripts/check-unit-ceilings.sh && scripts/check-compose-secrets.sh` pass.
- [x] **Step 75** [C] ~2m: Commit.
- [x] **Step 76** [V]: **PHASE 3 EXIT GATE**: Steps 64, 68, 71 and 73 hold; a users file from develop still loads (`go test ./cmd/unheaded-auth/ -run 'TestParseUsers|TestLoadUsers'`).

## PHASE 4: THE SECOND STEP OF THE LOGIN (Steps 77-94)

**Goal**: a user whose role needs a key gets no token from the password alone; the token that follows the key carries `amr` and `auth_time`.
**Prerequisite**: P3 · **Time**: 3.5 h · **Agent**: Coordinator

Wire shape (the issuer speaks JSON to fronts; a browser never reaches it in this plan):

| Call | Answer |
|---|---|
| `POST /login` with a good password, user needs no key | as today, plus `"amr":["pwd"]` in the token |
| same, user needs a key and has at least `AUTH_MFA_MIN_KEYS` | `200 {"mfa_required":true,"ticket":"...","public_key":{"challenge","rpId","allowCredentials":[{"type":"public-key","id"}],"userVerification":"discouraged","timeout":120000},"keys_needed":N}`, no token |
| same, user needs a key and has fewer than needed | Step 78 |
| `POST /login/mfa {"ticket","assertions":[{"id","client_data_json","authenticator_data","signature"}]}` | the token, `amr: ["pwd","hwk"]`, `auth_time` now; or `401 mfa_failed` |

A ticket is 256 random bits, kept only as its SHA-256 in a table of at most 10,000 (oldest evicted), good for 2 minutes and one use, bound to the user, the audience and the challenge. `userVerification` is `discouraged` in the options because the YubiKey 4 cannot verify; each assertion is still checked against its own credential's `uv_required`.

- [x] **Step 77** [TEST] ~40m: `cmd/unheaded-auth/mfa_login_test.go`, red first, with `webauthntest` keys: every row of the table above; with `AUTH_MFA_MIN_KEYS=2`, two assertions by two different credentials pass and two by the same credential fail; a ticket used twice; a ticket after 2 minutes (the test clock); a ticket for user A with user B's assertion; an assertion for another challenge; a counter that went back (refused, audit event, `unheaded_auth_mfa_counter_regressed_total` up); an unknown ticket costs no argon2 work; each failure counts against the pair and source lockout exactly once; `amr` and `auth_time` in the token.
- [x] **Step 78** [DECIDE] ~2m: A user who needs a key and has none (or too few). RECOMMENDATION: the password login succeeds with a token that has no roles and `extra.mfa = "enrol"`, 15 minutes, good only for Phase 5's enrolment calls; `amr: ["pwd"]`. Rationale: Q2 rules browser enrolment, which needs a login; without a key there must be no admin power. Override: none.
- [x] **Step 79** [CODE] ~30m: `pkg/auth/jwt.go`: `JWTClaims` gains `Amr []string` (`amr`) and `AuthTime int64` (`auth_time`); the verifier copies them into the identity (`Extra["amr"]` as a comma list, `Extra["auth_time"]`). Tests in `pkg/auth` first: a token without them verifies as before; with them, they arrive; an `amr` longer than 8 entries is refused.
- [x] **Step 80** [B][V] ~1m: `go test -race ./pkg/auth/... 2>&1 | tail -3` → ok.
- [x] **Step 81** [C] ~2m: Commit.
- [x] **Step 82** [CODE] ~90m: `cmd/unheaded-auth/mfa_login.go`: the ticket table (its own mutex, eviction like `lockout`), the branch in `login`, the handler for `POST /login/mfa` behind the same `requireTLS` and body cap, the counter advance through `mfastate`, metrics `unheaded_auth_mfa_total{result}` (ok, failed, expired, replayed, counter) and the audit log lines (user, credential name, source; never the assertion).
- [x] **Step 83** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 84** [C] ~2m: Commit.
- [x] **Step 85** [TEST] ~15m: `FuzzLoginMFA` beside the existing `fuzz_test.go`: arbitrary bodies to `/login/mfa` never panic and never return a token.
- [x] **Step 86** [B][V] ~3m: `go test ./cmd/unheaded-auth/ -run '^$' -fuzz '^FuzzLoginMFA$' -fuzztime 120s 2>&1 | tail -2` → no crasher.
- [x] **Step 87** [SECURITY] ~15m: Does the first step leak who has a key? An unknown user and a wrong password must look the same as today; only a correct password reveals `mfa_required`. Test `TestMFANoOracle`: status, body shape and (within the existing dummy-hash design) work done are equal for unknown user and wrong password.
- [x] **Step 88** [B][V] ~10m: Mutants on `mfa_login.go`: accept a reused ticket; skip the user binding; skip the counter check; count two assertions by one credential as two keys; issue a token with roles on Step 78's path. Each red. Results to `$S/login-mutants.txt`.
- [x] **Step 89** [V] ~10s: five red.
- [x] **Step 90** [B] ~2m: `go test ./cmd/unheaded-auth/ -run 'Lockout|Fronts' -v 2>&1 | tail -6` (the login budget tests of 2026-12-07 still hold: the fronts' budgets sum under the issuer's lock).
- [x] **Step 91** [V] ~10s: ok.
- [x] **Step 92** [W] ~10m: The discovery document gains nothing false: it still advertises no `authorization_endpoint`; add `"acr_values_supported"` nowhere. Note in `wiki/Service-Auth.md` (draft, finished in Phase 9): the two calls and the config keys.
- [x] **Step 93** [C] ~2m: Commit.
- [x] **Step 94** [V]: **PHASE 4 EXIT GATE**: Steps 80, 83, 86, 89 and 91 hold.

## PHASE 5: ENROLMENT (Steps 95-108)

**Goal**: a logged-in user adds a key in the browser: password again, then a host code for the first key or a touch of an enrolled key for a later one.
**Prerequisite**: P4 · **Time**: 2.5 h · **Agent**: Coordinator

- [x] **Step 95** [TEST] ~35m: `cmd/unheaded-auth/enrol_test.go`, red first. `POST /mfa/enrol/begin` (bearer: the user's own token, full or Step 78's) with `{password, code}` or `{password, assertion_ticket}`: creation options (`rp{id,name}`, `user{id: SHA-256 of the name, name}`, `challenge`, `pubKeyCredParams` ES256 then EdDSA, `attestation: "none"`, `excludeCredentials`, `authenticatorSelection.userVerification: "discouraged"`). `POST /mfa/enrol/finish` with the registration and a name: the credential is in the users file and usable at the next login. Refused: wrong password; first key without a code, with a wrong, used or expired code; a later key without an assertion from an enrolled key; a ninth key; a credential id already enrolled (by anyone); a name already used by that user; a begin that is finished twice. Each wrong password or code counts against the lockout.
- [x] **Step 96** [DECIDE] ~2m: Where the ceremony's origin comes from. RECOMMENDATION: the fronts relay (Phase 6); the issuer trusts no header about the origin and accepts only what the signed `clientDataJSON` states, against `AUTH_WEBAUTHN_ORIGINS`. Rationale: nothing a front sends can widen the set; when S-FEDERATE moves the page to the issuer the same check holds. Override: none.
- [x] **Step 97** [CODE] ~80m: `cmd/unheaded-auth/enrol.go`; the users file is rewritten under Phase 3's lock and the running issuer reloads it in place (`ReloadUsers`).
- [x] **Step 98** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 99** [TEST][CODE] ~20m: A reset is noticed by the running issuer: on `ReloadUsers`, a user whose `mfa_reset_at` is newer than the last one seen adds 1 to `unheaded_auth_mfa_resets_total` and logs an audit line. Test first.
- [x] **Step 100** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ -run 'Reset|Enrol' 2>&1 | tail -3` → ok.
- [x] **Step 101** [TEST] ~10m: `FuzzEnrolFinish`: arbitrary bodies never panic and never add a credential.
- [x] **Step 102** [B][V] ~3m: 120 s of it, no crasher.
- [x] **Step 103** [B][V] ~10m: Mutants: accept a first key without a code; accept a later key without an assertion; skip the password; allow a duplicate credential id. Each red, to `$S/enrol-mutants.txt`.
- [x] **Step 104** [V] ~10s: four red.
- [x] **Step 105** [SECURITY] ~10m: Two enrolments racing for the same user keep the file whole (a test with 8 goroutines; the file parses and holds no duplicate).
- [x] **Step 106** [B][V] ~1m: `go test -race -count=3 ./cmd/unheaded-auth/ -run 'Race|Enrol' 2>&1 | tail -3` → ok.
- [x] **Step 107** [C] ~2m: Commit.
- [x] **Step 108** [V]: **PHASE 5 EXIT GATE**: Steps 98, 100, 102, 104 and 106 hold.

## PHASE 6: THE FRONTS (Steps 109-124)

**Goal**: dashboard, board, wiki and Tyrin ask for the key through `pkg/bff` with no change to their own code beyond a rebuild, and a session knows which factors it has.
**Prerequisite**: P5 · **Time**: 3 h · **Agent**: Coordinator

- [x] **Step 109** [R] ~10m: Read `pkg/bff/bff.go` (`login`, `issuerLogin`, `me`, the failure budgets), `pkg/bff/static/auth.js`, `pkg/bff/sessions/sessions.go`.
- [x] **Step 110** [TEST] ~40m: `pkg/bff/mfa_test.go`, red first, against `bfftest`'s issuer extended with Phase 4's calls: a login that needs a key answers the browser `{"mfa_required":true,"public_key":{...}}` and sets a pending cookie (HttpOnly, Secure, SameSite=Strict, 2 minutes) while the issuer's ticket stays on the server; `POST <base>/auth/mfa` with the assertions and the pending cookie creates the session; without the cookie, with another browser's cookie, or twice → 401; a failure here spends the same per-client and per-user budget as a wrong password; `GET <base>/auth/me` reports `amr`; the enrolment routes (`/auth/keys` list, `/auth/keys/begin`, `/auth/keys/finish`) need a session and `X-Requested-With` like every other write.
- [x] **Step 111** [CODE] ~80m: `pkg/bff/mfa.go`: the pending table (bounded like the failure windows), the three handlers, the relay to the issuer. `Session` gains the factors. The Well session store keeps them: check `pkg/bff/sessions/well.go` and migrations 055/056 for a free column; if none, the factors are read back from the stored token at each use (no migration in this plan).
- [x] **Step 112** [B][V] ~1m: `go test -race ./pkg/bff/... 2>&1 | tail -4` → ok.
- [x] **Step 113** [C] ~2m: Commit.
- [x] **Step 114** [CODE] ~60m: `pkg/bff/static/auth.js`: when the login answers `mfa_required`, call `navigator.credentials.get` with the options (base64url to `ArrayBuffer` and back in two small functions, no library), once per key needed, and post the result; show one line of text for each state (touch your key; key not recognised; this browser has no security key support). A small "Security keys" block in the existing account menu: list, add (password again, the code field shown only when the account has no key), name the key. No new stylesheet: existing design-system classes only.
- [x] **Step 115** [TEST] ~20m: `pkg/bff/authjs_test.go` already checks the script's shape: extend it: no `eval`, no inline event handlers, no `innerHTML` with server text, the two codec functions round-trip (run under the JS test runner the repository already uses for `auth.js`; if it has none, a Go test that checks the functions' text against a golden file).
- [x] **Step 116** [B][V] ~2m: `go test -race ./pkg/bff/... 2>&1 | tail -4`; `PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --list | grep -i -E 'oxlint|js|csp'` and run the JS lint gate it names → clean.
- [x] **Step 117** [SECURITY] ~10m: The fronts' Content-Security-Policy still holds with the new script (no new source, no inline): `go test ./pkg/bff/ -run 'CSP|Header' -v 2>&1 | tail -5`.
- [x] **Step 118** [B][V] ~2m: `go build ./cmd/dashboard-backend ./cmd/kanban-app ./cmd/wiki-server ./cmd/tyrin ./cmd/zhen-ui-front && go test -race ./cmd/dashboard-backend/... ./cmd/kanban-app/... ./cmd/wiki-server/... ./cmd/tyrin/... 2>&1 | tail -6` → ok.
- [x] **Step 119** [TEST][CODE] ~25m: `AuthorizeOutgoing`: the `act` claim gains the user's `roles` and `amr` (Step 137 uses them). `pkg/auth` `Actor` gains both fields, optional; test first that a receiver sees them and that a token without them verifies as before.
- [x] **Step 120** [B][V] ~1m: `go test -race ./pkg/auth/... ./pkg/bff/... 2>&1 | tail -4` → ok.
- [x] **Step 121** [B] ~2m: `go test ./cmd/unheaded-auth/ -run 'Fronts|Budget' -v 2>&1 | tail -4` (budgets still sum under the lock with the second step counted).
- [x] **Step 122** [V] ~10s: ok.
- [x] **Step 123** [C] ~2m: Commit.
- [x] **Step 124** [V]: **PHASE 6 EXIT GATE**: Steps 112, 116, 118, 120 and 122 hold.

## PHASE 7: STEVIE'S TEST CASE, END TO END (Steps 125-134)

**Goal**: ADR-157's table passes through a real issuer and a real front in one process tree, with two software keys standing in for the YubiKey 5 (UV) and the YubiKey 4 (touch only).
**Prerequisite**: P6 · **Time**: 1.5 h · **Agent**: Coordinator

- [x] **Step 125** [TEST] ~50m: `tests/e2e/keygate_test.go` (no build tag, like its neighbours; it starts everything it needs in-process and skips nothing): start the issuer on loopback with TLS from `pkg/tls` test certificates and RP ID `demo.unheaded.test`, one front through `pkg/bff`, one admin with a password. Enrol key A (UV required) with a host code produced by calling the `user key enrol-code` function, then key B (no UV) with a touch of A. Then the table:

  | `AUTH_MFA_MIN_KEYS` | Must log in | Must be refused |
  |---|---|---|
  | 1 | password + A; password + B | password alone (no admin role in the token); password + an unenrolled key |
  | 2 | password + A + B | password + A; password + A twice |

  And in both: a replayed assertion; a counter that went back; an observer with no key logs in as before; `mfa reset` then a login gives Step 78's token and the reset counter is 1.
- [x] **Step 126** [B] ~3m: `go test -race ./tests/e2e/ -run KeyGate -v 2>&1 | tail -25`
- [x] **Step 127** [V] ~10s: every row passes.
- [x] **Step 128** [D] ~30m: A row fails → the unit test that should have caught it is missing: write it in its package first, then fix. Two tries per row.
- [x] **Step 129** [B] ~1m: `go test -race ./tests/e2e/ 2>&1 | tail -4` (the other e2e tests still pass).
- [x] **Step 130** [V] ~10s: ok.
- [x] **Step 131** [B] ~25m: V-SUITE with `D=$W TAG=after-p7`.
- [x] **Step 132** [V] ~1m: nothing new red.
- [x] **Step 133** [C] ~2m: Commit.
- [x] **Step 134** [V]: **PHASE 7 EXIT GATE**: Steps 127, 130 and 132 hold.

## PHASE 8: THE API REVERT (Steps 135-152)

**Goal**: `POST /api/v1/executor/actions/{id}/revert` restores a write only for an admin whose session has `hwk` and who touches a key for this one revert.
**Prerequisite**: P4, P6 Step 119, and S-HOMECOMING Phase 4 on develop (H5). If H5 is false → every step here is `[BLOCKED]`; go to Phase 9 and say so in the hand-off · **Time**: 3.5 h · **Agent**: Coordinator

- [x] **Step 135** [B] ~1m: `cd /home/govan/tmp/wt/key-gate && git merge --no-ff -q develop -m 'Merge develop into feat/key-gate' 2>&1 | tail -2; git grep -n 'func (c \*Champion) RevertAction' -- pkg/champion`
- [x] **Step 136** [V] ~10s: merged without conflict; the three-argument `RevertAction` is there.
- [x] **Step 137** [DECIDE] ~2m: How zhen-agentd knows the caller is an admin with `hwk`. RECOMMENDATION: from the front's service token: `act.sub`, `act.roles`, `act.amr` (Step 119), accepted only when the token's subject is in `ZHEN_REVERT_FRONTS` (default empty: the route answers 403 until an operator names a front). Rationale: the user's own token never leaves the front (ADR-103 section 4), and a service that is not a front cannot claim a person. Override: none.
- [x] **Step 138** [TEST] ~30m: At the issuer, red first: `POST /mfa/assert/begin {user, challenge}` and `POST /mfa/assert/verify {user, challenge, assertion}` for service callers listed in `AUTH_MFA_VERIFIERS` (default empty): begin returns the user's `allowCredentials`; verify checks the assertion over exactly the given 32-byte challenge, advances the counter and answers which credential; refused: a caller not listed, a user token, a challenge that is not 32 bytes, a second verify of the same challenge.
- [x] **Step 139** [DECIDE] ~5m: Which front carries the routes. `git grep -n '20111\|ZHEN_AGENTD\|zhen-agentd' -- cmd/dashboard-backend cmd/kanban-app cmd/zhen-ui-front pkg/bff | head`. RECOMMENDATION: a front that already proxies to zhen-agentd gets the two routes; if none does, dashboard-backend gets a proxy for exactly `GET /api/v1/executor/actions`, `GET .../{id}/revert-challenge` and `POST .../{id}/revert`, admin only, and one page `executor.html` (a table of the last 50 executor writes and a Revert button; existing classes only). With the Zhen module off the three answer 503.
- [x] **Step 140** [CODE] ~50m: The issuer's two calls (Step 138) in `cmd/unheaded-auth/mfa_assert.go`.
- [x] **Step 141** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 142** [C] ~2m: Commit.
- [x] **Step 143** [TEST] ~40m: `cmd/zhen-agentd/revert_api_test.go`, red first, with a fake issuer: `GET .../revert-challenge` returns `{nonce, expect_sha256, challenge}` where `challenge = SHA-256(action id as 8 big-endian bytes ‖ expect_sha256 as 32 bytes ‖ nonce 32 bytes)`, the nonce good for 2 minutes and one use; `POST .../revert {nonce, assertion}` calls the issuer's verify and then `RevertAction(id, expect)`. Refused, each with its status and an audit line: a plain service token (no `act`); a front not in `ZHEN_REVERT_FRONTS`; `act.roles` without `admin`; `act.amr` without `hwk`; a nonce of another action; a used or expired nonce; an assertion the issuer rejects; a file changed since the challenge (`ErrRevertStale` → 409); the executor's Champion not configured → 503. Accepted: the file is restored, one audit row names the person and the credential.
- [x] **Step 144** [CODE] ~70m: `cmd/zhen-agentd/revert_api.go`; routes registered only when the executor's root is configured; the nonce table bounded at 1000.
- [x] **Step 145** [B][V] ~2m: `go test -race ./cmd/zhen-agentd/... 2>&1 | tail -4` → ok.
- [x] **Step 146** [CODE][TEST] ~40m: The front's side per Step 139, test first (a non-admin gets 403 before anything is proxied; the page's script asks the key with the challenge and posts the assertion).
- [x] **Step 147** [B][V] ~2m: `go test -race ./cmd/dashboard-backend/... ./pkg/bff/... 2>&1 | tail -4` (or the front Step 139 chose) → ok.
- [x] **Step 148** [B][V] ~10m: Mutants: skip the `hwk` check; skip the role check; accept any front; reuse a nonce; build the challenge without `expect_sha256`. Each red, to `$S/revert-api-mutants.txt`.
- [x] **Step 149** [V] ~10s: five red.
- [x] **Step 150** [TEST] ~20m: Add to `tests/e2e/keygate_test.go`: an admin with `hwk` reverts a write with a touch; the same session without a fresh touch (a replayed assertion) is refused; an admin session that logged in before a key existed (no `hwk`) is refused.
- [x] **Step 151** [B][V][C] ~4m: `go test -race ./tests/e2e/ -run KeyGate 2>&1 | tail -4` → ok. Commit.
- [x] **Step 152** [V]: **PHASE 8 EXIT GATE**: Steps 141, 145, 147, 149 and 151 hold, or the phase is `[BLOCKED]` on H5 with nothing half-built.

## PHASE 9: ALERTS, DOCUMENTS, INVENTORIES (Steps 153-170)

**Goal**: what was built is watched, written down and counted.
**Prerequisite**: P7 (and P8 or its `[BLOCKED]` mark) · **Time**: 2.5 h · **Agent**: Coordinator

- [x] **Step 153** [R] ~5m: Where the issuer's rules live: `git grep -ln 'unheaded_auth_' monitoring/prometheus/rules modules 2>/dev/null`; read that file and `observability/alerting/policy.yaml`.
- [x] **Step 154** [W] ~30m: Rules, in that file: `AuthMFAReset` (`increase(unheaded_auth_mfa_resets_total[10m]) > 0`), `AuthKeyCounterRegressed` (`increase(unheaded_auth_mfa_counter_regressed_total[10m]) > 0`), `AuthMFAFailures` (more than 10 failed second steps in 10 minutes), `AuthMFAStateReset` (the state file was lost). Each with the summary, the runbook line and the labels its neighbours carry.
- [x] **Step 155** [W] ~20m: promtool cases beside the existing ones (`monitoring/prometheus/rules/tests/`): each rule fires on its series and stays quiet on a flat one.
- [x] **Step 156** [B][V] ~2m: Run the rule tests the way the repository's gate does (`scripts/check-gates-can-fail.sh --list | grep -i -E 'rule|promtool|alert'`, then that gate) → pass.
- [x] **Step 157** [B] ~2m: The rule keep-list and any generated Alertmanager file: the same gate names its generator when it fails; run it; `git status --short`.
- [x] **Step 158** [DECIDE] ~2m: Routing in `policy.yaml`. RECOMMENDATION: `AuthMFAReset` and `AuthKeyCounterRegressed` join `immediate:`; the other two go to the digest. Rationale: ADR-157 section 2 says the reset mails at once; a counter that goes back means a cloned key, an indicator of compromise, which the standing mail rule lets through. Override: none.
- [x] **Step 159** [W][C] ~10m: Edit `policy.yaml`, regenerate, run the alert-policy gate, commit.
- [x] **Step 160** [W] ~40m: `wiki/Security-Keys.md` (new): what it is; who needs a key; the config keys of Step 70 with defaults; enrolling the first and a later key; listing and removing; the breakglass and what it sends; what a counter alert means and what to do (remove the credential, enrol again, look at the audit lines); the revert through the API; what is not built (attestation, keys for other roles); the bump note: security keys sign with P-256 or Ed25519 today, and the page says to move when vetted post-quantum authenticators exist (ADR-159). Linked from `wiki/Service-Auth.md`, `wiki/Home.md` and `wiki/_Sidebar.md`.
- [x] **Step 161** [W] ~15m: `wiki/Service-Auth.md`: the login's second step, `amr`, `auth_time`, `act.roles` and `act.amr`; `wiki/Zhen-Agents.md`: the API revert (if Phase 8 ran).
- [x] **Step 162** [W] ~10m: `docs/adr/ADR-157-admin-login-with-security-keys.md`: a dated section "Built" naming the commit, the six decisions of this plan, and what waits for Stevie (Phase 11). `docs/adr/ADR-INDEX.md` row 157: "built on develop, installed nowhere".
- [x] **Step 163** [B] ~3m: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json; scripts/gen-man.sh 2>&1 | tail -1; scripts/check-crypto-inventory.sh && scripts/check-pq-kex.sh && echo INV_OK`
- [x] **Step 164** [V] ~10s: `INV_OK`.
- [x] **Step 165** [COMPLIANCE] ~10m: `compliance/catalog/controls.yaml`: if a control covers multi-factor authentication for administrators (`grep -n -i 'mfa\|multi-factor\|two-factor' compliance/catalog/controls.yaml`), point its evidence at `tests/e2e/keygate_test.go`; if none exists, add nothing and write the gap in the hand-off (a new control is Stevie's).
- [x] **Step 166** [B][V] ~2m: `git diff develop --stat -- go.mod go.sum | wc -l` → `0`; `scripts/check-dependency-baseline.sh 2>&1 | tail -1` passes.
- [x] **Step 167** [B] ~2m: Doc gates: `scripts/check-gates-can-fail.sh --list | grep -i -E 'wiki|doc'` and run each named → pass (a new wiki page usually needs its row in a coverage list: the gate says which).
- [x] **Step 168** [V] ~10s: pass.
- [x] **Step 169** [C] ~2m: Commit.
- [x] **Step 170** [V]: **PHASE 9 EXIT GATE**: Steps 156, 164, 166 and 168 hold.

## PHASE 10: REVIEW AND MERGE (Steps 171-184)

**Goal**: someone who did not write it tries to break it; then it is on develop.
**Prerequisite**: P9 · **Time**: 3 h · **Agent**: Coordinator, plus one fresh reviewer

- [x] **Step 171** [B] ~45m: V-SUITE and V-GATES with `D=$W TAG=pre-review`.
- [x] **Step 172** [V] ~1m: nothing new red; a red gate is fixed in the code.
- [x] **Step 173** [W] ~5m: `$S/review-prompt.txt` from Appendix D with the branch tip.
- [x] **Step 174** [B] ~60m: One fresh reviewer (no context from this session; read-only tools and `go test`), output `$S/key-gate-review.md`.
- [x] **Step 175** [D][ESCALATE] ~1m: No fresh reviewer can be started → the merge waits; `[STUCK]` on Steps 174 to 181; the branch stays green; go to Step 185's hand-off.
- [x] **Step 176** [CODE] ~60m: Fix every finding of medium or higher with a test that fails without the fix; low findings under 15 minutes each; the rest listed in the hand-off.
- [x] **Step 177** [B] ~30m: A second fresh reviewer on the fixes only if any finding was high or critical.
- [x] **Step 178** [V] ~1m: the last record ends `VERDICT: ready`, nothing medium or higher open. Not so after two rounds → `[STUCK]`.
- [x] **Step 179** [B] ~45m: V-SUITE and V-GATES with `D=$W TAG=final`; the fuzz targets once more, 60 s each.
- [x] **Step 180** [V] ~1m: nothing red, no crasher.
- [x] **Step 181** [C] ~2m: **MERGE**, alone in its command: `cd /home/govan/tmp/unheaded && test -z "$(git status --short --untracked-files=no)" && { git merge --no-ff -S -q feat/key-gate -m 'Merge feat/key-gate: a security key for admins, our own WebAuthn verifier (ADR-157)' || { git merge --abort 2>/dev/null; git merge --no-ff --no-gpg-sign -q feat/key-gate -m 'Merge feat/key-gate: a security key for admins, our own WebAuthn verifier (ADR-157)'; }; }; git log -1 --format='%h %G? %s'`
- [x] **Step 182** [B] ~45m: In a separate command, a clean detached worktree at develop (`git worktree add --detach /home/govan/tmp/wt/key-gate-clean develop`), V-SUITE and V-GATES there with `TAG=after-merge`, then remove it.
- [x] **Step 183** [V] ~1m: nothing new red. Red and not fixed in two tries → `git revert -m 1 <merge>`, `[STUCK]`.
- [x] **Step 184** [V]: **PHASE 10 EXIT GATE**: `git -C /home/govan/tmp/unheaded branch --no-merged develop | grep -c key-gate` → `0`; then `git worktree remove /home/govan/tmp/wt/key-gate && git branch -d feat/key-gate`.

## PHASE 11: STEVIE'S DRILL AND THE HAND-OFF (Steps 185-196)

**Goal**: the next session, and Stevie, know exactly what is built and what only he can do. Steps 186 to 192 are his and are not run by an agent: they need his keys, his DNS and a certificate his browser trusts.
**Prerequisite**: P10, or its `[STUCK]` mark · **Time**: 30 min for the agent · **Agent**: Coordinator, then Stevie

- [x] **Step 185** [W] ~15m: `/home/govan/tmp/next.md`, a new first section: merged or not, the review's verdict, what is `[BLOCKED]`, the decisions of the table at the top for his review, how many commits are unsigned, and the checklist below copied in.
- [ ] **Step 186** [STEVIE]: A name under the RP ID that reaches a front on the LAN (for example `kingdom.demo.unheaded.org` in Pi-hole's local DNS pointing at west), and a certificate for it that the browser trusts (the deployment CA imported into the browser, or a public certificate by DNS challenge for the name).
- [ ] **Step 187** [STEVIE]: In the issuer's environment (`/etc/unheaded/compose.env`): `AUTH_WEBAUTHN_RP_ID=demo.unheaded.org`, `AUTH_WEBAUTHN_ORIGINS=https://<that name>:<port>` for each front, and leave `AUTH_MFA_ROLES` unset (default `admin`). To switch the second factor off again: `AUTH_MFA_ROLES=` (empty) and restart the issuer. (amended 2026-12-11, review F5: the off switch is `AUTH_MFA_ROLES=none`; empty is the default, admin. Compose passes the five ADR-157 keys from `.env` since the same day; recreate the issuer, a restart does not reread `.env`)
- [ ] **Step 188** [STEVIE]: Rebuild and recreate the issuer and the fronts from develop (rollback tags first, as on 2026-12-07): `cd ~/tmp/unheaded && sudo docker compose build auth dashboard-backend kanban-app && sudo docker compose up -d --no-deps auth dashboard-backend kanban-app`; reinstall wiki-server and Tyrin (host units).
- [ ] **Step 189** [STEVIE]: First key: `sudo docker exec unheaded-auth /app/unheaded-auth user key enrol-code <you> --users-file /etc/unheaded/auth/dev-users.json` (corrected 2026-12-14: the binary is not on the container's PATH, and compose's users file is not the default), log in at the front (password only: the page says a key is needed), open Security keys, add the YubiKey 5 with the code and its PIN. Second key: add the YubiKey 4 with a touch of the first. (amended 2026-12-11, second review N4: set the YubiKey 5's PIN before enrolling it; a key enrolled without one is never asked for it after)
- [ ] **Step 190** [STEVIE]: The table of Phase 7 by hand with `AUTH_MFA_MIN_KEYS` 1 and then 2.
- [ ] **Step 191** [STEVIE]: `unheaded-auth user mfa reset <you>` once, on purpose: one mail must arrive at once. Enrol both keys again.
- [ ] **Step 192** [STEVIE]: If Phase 8 ran and the executor is ever switched on: `ZHEN_REVERT_FRONTS` and `AUTH_MFA_VERIFIERS=zhen-agentd`, then one revert with a touch.
- [x] **Step 193** [W] ~5m: `docs/battle-plans/SPRINT-SERIES-2026-12-10.md`, plan 2's State: closed (code) with the merge commit; live part waits on Steps 186 to 192.
- [x] **Step 194** [W] ~5m: A Stuck Report at the end of this file if any step is `[STUCK]` or `[BLOCKED]`.
- [x] **Step 195** [C] ~2m: Commit the series file and this plan's checked boxes on develop.
- [x] **Step 196** [V]: **PLAN EXIT**: `git -C /home/govan/tmp/unheaded status --short` shows only `?? demos/doom/`; `next.md` is written.

### Post-execution Definition of Done
Every step checked, `[STUCK]`, `[BLOCKED]` or `[STEVIE]`; no dependency added; no host changed; nothing pushed; every mutant list in `$S` shows red only.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A1. A fuzzer finds a crasher.** It is a real bug in a parser of hostile input. Keep the input (Go writes it under `testdata/fuzz/<Target>/`), write the smallest unit test that shows it, fix, commit both. Never delete a crasher to get a green run.

**A2. A mutant stays green.** The code has a check no test needs. Write the test that needs it. If no test can need it, the check is dead: remove it and say so in the commit.

**A3. The software key and a real browser disagree.** This plan cannot see a real browser. If Stevie's drill fails where the tests pass, capture the three base64url fields from the browser's console, add them as a recorded vector under `pkg/webauthn/testdata/recorded/`, and make the verifier and the test agree with the bytes a real key made. The recorded vector holds a public key and a signature only: nothing secret.

**A4. A users file from before this plan fails to load.** That is a regression: Step 60's last case. Fix the parser; never ask an operator to edit the file by hand.

**A5. Locked out of admin after deploying.** `AUTH_MFA_ROLES=` (empty) in the issuer's environment and a restart restores password-only login (amended 2026-12-11, review F5: `AUTH_MFA_ROLES=none` and a recreate); or `unheaded-auth user mfa reset <user>` then enrol again. Both are host actions and both leave an audit line.

**A6. Context or usage runs out.** Commit verified work, write the step reached in `$S/progress.txt` and `next.md`. Resume at the first unchecked step after rerunning Step 13.

## APPENDIX B: ATTACKS AND THE TEST THAT CLOSES EACH

| Attack | Closed by | Test |
|---|---|---|
| A page on another origin asks the user's key for our challenge | exact origin allowlist in signed client data | Step 38, origin cases |
| Phishing site under a look-alike name | `rpIdHash` and origin | Step 38 |
| Replay of a captured assertion | single-use challenge and ticket | Steps 77, 125 |
| A cloned key | counter must move forward; alert at once | Steps 63, 77, 154 |
| Stolen session cookie used to revert | fresh assertion bound to the action and the file's hash | Steps 143, 150 |
| A service claims to be a person | `act` accepted only from listed fronts | Step 143 |
| Password known, no key | no role without the key | Steps 77, 78 |
| Enrolling an attacker's key with a stolen password | host code for the first key, a touch of an old key for the next | Step 95 |
| Guessing the host code | 160 bits, 10 minutes, one use, counted by the lockout | Steps 66, 69 |
| A hostile CBOR or JSON body | bounded reader, fuzzed | Phases 1, 2 |
| Algorithm confusion | each credential verifies only with its own algorithm; only ES256 and EdDSA | Steps 34, 38 |
| Flooding the ticket or nonce tables | bounded tables, oldest evicted | Steps 77, 143 |
| Learning who has a key | no difference before the password is right | Step 87 |
| Losing every key | host breakglass, audited, mailed | Steps 66, 99, 154 |

## APPENDIX C: VERIFICATION BLOCKS

**COMMIT** (message in `$S/msg.txt` written with the file-writing tool; files added by name):
```bash
git commit -q -S -F $S/msg.txt 2>/dev/null || git commit -q --no-gpg-sign -F $S/msg.txt; git log -1 --format='%h %G? %s'
```
**V-SUITE**:
```bash
cd $D && go build ./... && go vet ./... 2>&1 | tail -3; go test -race -count=1 ./... > $S/suite.$TAG.log 2>&1; echo "ok $(grep -c '^ok' $S/suite.$TAG.log) FAIL $(grep -c '^FAIL' $S/suite.$TAG.log)"; grep -E '^(FAIL|--- FAIL|panic:)' $S/suite.$TAG.log | head -20
```
**V-GATES** (clean tree; `ci-local.sh` rewrites `sbom/` on west: restored, never committed):
```bash
cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/ci-local.sh > $S/ci.$TAG.log 2>&1; tail -45 $S/ci.$TAG.log | grep -E 'PASS|FAIL|SKIP|passed|failed'; git checkout -q -- sbom/ 2>/dev/null
cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --quick > $S/gates.$TAG.log 2>&1; tail -12 $S/gates.$TAG.log
```

## APPENDIX D: THE REVIEWER'S BRIEF (Step 173)

> You are reviewing code you did not write. Repository `/home/govan/tmp/wt/key-gate`, branch `feat/key-gate` at `<tip>`. Read `docs/adr/ADR-157-admin-login-with-security-keys.md` and Appendix B of `docs/battle-plans/S-KEY-GATE-battle-plan.md`, then `git diff develop...HEAD`. Change nothing in the tree.
>
> Try to do each of these, and report whether you could: get a token with the admin role using a password and no key; pass the second step with an assertion made for another origin, another challenge, another user or by an unenrolled key; reuse a ticket, an enrolment code or a revert nonce; enrol a key without the host code or without a touch of an old key; make the CBOR reader or the client-data parser panic, loop or allocate without bound; make the issuer log a code, a ticket or an assertion; revert a write through the API without a fresh touch, as a non-admin, or as a service. For each check in `pkg/webauthn/assertion.go`, weaken it in a copy (`go test -overlay` from a scratch directory) and see whether a test goes red.
>
> Write `/home/govan/.local/state/unheaded/key-gate/key-gate-review.md`: method in five lines; a table `id | severity (critical, high, medium, low) | file:line | what an attacker does | fix`; and a last line that is exactly `VERDICT: ready` or `VERDICT: not ready`. No praise, no summary of the code.

## APPENDIX E: QUICK REFERENCE

| Thing | Value |
|---|---|
| COSE ES256 | `kty` 2, `alg` -7, `crv` 1 (P-256), labels -2 (x), -3 (y) |
| COSE EdDSA | `kty` 1, `alg` -8, `crv` 6 (Ed25519), label -2 (x) |
| Authenticator data | `rpIdHash` 32 ‖ flags 1 ‖ signCount 4 (big-endian) ‖ attested credential data (if flag 0x40) ‖ extensions (if flag 0x80) |
| Flags | 0x01 user present, 0x04 user verified, 0x40 attested data, 0x80 extensions |
| Signature input | `authData ‖ SHA-256(clientDataJSON)` |
| Config keys | `AUTH_MFA_ROLES`, `AUTH_MFA_MIN_KEYS`, `AUTH_WEBAUTHN_RP_ID`, `AUTH_WEBAUTHN_ORIGINS`, `AUTH_STATE_DIR`, `AUTH_MFA_VERIFIERS`, `ZHEN_REVERT_FRONTS` |
| Metrics | `unheaded_auth_mfa_total{result}`, `unheaded_auth_mfa_resets_total`, `unheaded_auth_mfa_counter_regressed_total`, `unheaded_auth_mfa_state_reset_total` |
| Issuer code | `cmd/unheaded-auth/{issuer,users,usercmd,lockout}.go`; fronts `pkg/bff/{bff,failures}.go`, `pkg/bff/static/auth.js` |

---

*S-KEY-GATE Battle Plan, forged 2026-12-10*
*12 Phases. 196 Steps. A password is no longer enough to be an admin, and the code that says so is our own.*
