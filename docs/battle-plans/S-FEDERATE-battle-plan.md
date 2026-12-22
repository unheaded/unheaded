<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-FEDERATE BATTLE PLAN: 13 Phases, 214 Steps

**Date**: 2026-12-10
**Sprint**: S-FEDERATE: ADR-158. People sign in with the adopter's own identity provider, federated at the issuer, which stays the only issuer the Kingdom's services trust. Plan 4 of `SPRINT-SERIES-2026-12-10.md`
**Prerequisite**: S-KEY-GATE merged into `develop` (the issuer's second step, `amr`, and the key an admin needs). `develop` clean. For Phase 11's live part: the Kingdom stack up
**Target**: on `feat/federate`, then on `develop`, in ADR-158's build order: (1) the issuer is an OIDC provider to the fronts (authorization code with PKCE) and hosts the login page; (2) upstream OIDC login from a root-owned providers file, users in a new `identity` schema in the Well; (3) accounts on first login behind an admission policy, caps and group-to-role mapping; (4) SCIM 2.0 per provider; (5) public sign-in for a demo and the OAuth-only adapter (GitHub, Discord, X); (6) back-channel logout. Every step proven against a fake provider that misbehaves on purpose. One self-hosted provider (Authentik) tried live on west. Nothing else installed
**Estimated Duration**: 34 to 44 hours over 6 to 8 sessions, unattended; Phase 12's cloud providers are Stevie's
**Agent Strategy**: one coordinator; the phases are a chain (each builds on the one before) except Phase 9, which may run any time after Phase 3
**Commit Cadence**: every 5 steps, at every exit gate, before every skip; signed or `--no-gpg-sign`; files by name; never pushed
**Stuck Protocol**: skip after 3x a step's estimate or 2 failed debug attempts. Because the phases are a chain, a `[STUCK]` exit gate ends the build at that phase: what is finished before it is still reviewed and merged (Phase 10), behind config that is off by default

## Answers this plan is built on (none are open)

| Source | Ruled |
|---|---|
| ADR-158 Q1 | federate at the issuer; fronts gain the authorization-code flow |
| Q2 | a new account with no mapped role gets none; `default_role` per provider can change that, never to `admin` |
| Q3 | federated users in a new Well schema `identity` (in `unheaded_config`, its own owner and login role) |
| Q4 | SCIM: a per-provider bearer token plus an optional source-address allowlist |
| Q5 | test against Google, Microsoft Entra, Facebook, and a self-hosted provider on west: Authentik in an LXD container (not Keycloak: no Java). Authentik is outside software for the test only and stays out of the dependency baseline |
| Q6 | 20 new accounts an hour and 500 per provider, as config keys |
| Q7 | back-channel logout after SCIM |
| Section 2a | public sign-in: opt-in twice, `observer` at most (the issuer refuses to start otherwise), `openid` and `profile` only, idle accounts deleted after 30 days, 1000 in all |
| 2a, OAuth-only | GitHub, Discord and X through one adapter, public mode only, identity by numeric account id; X stays off until its free access is confirmed to cover `/2/users/me` |
| ADR-158 "Attacks" | every row of the four attack tables is closed by a named test (Appendix B) |
| Series rulings | the stack may be restored when needed; a finished branch is merged after suite and gates; nothing pushed |
| Standing | no new third-party Go module; a provider is never named, added or changed by a request; no token, code, secret or SCIM credential is logged; every limit is a config key in the wiki; no traffic leaves for a host Stevie does not own unless a step says so and it is one of the four named providers |

## Decisions this plan makes

| Step | Decision | Recommendation |
|---|---|---|
| 20 | How a front proves itself at `/token` | With the service token it already has (its own Ed25519 key, audience `unheaded-auth`). No client secret exists anywhere |
| 22 | Whether the issuer keeps its own browser session | No. Each front's first visit goes through the login page. One login for all fronts is a later, separate idea (ADR-114) |
| 38 | When fronts switch from posting the password to the code flow | A key, `AUTH_BFF_FLOW` (`password` as shipped, `code` to switch). Both work until a deployment switches |
| 55 | The Well driver and store shape | Whatever `pkg/champion/pgstore` uses today; parameterized queries only |
| 172 | How Authentik runs for the test | In one LXD container in project `unheaded`, from Authentik's published container images pinned by digest, reachable only from west; removed at the end unless Stevie keeps it |

## LEGEND

[B] Bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [CODE] · [TEST] written first, seen red · [DECIDE] · [ESCALATE] · [SECURITY] · [LIVE] changes west · [STEVIE] his hands · [STUCK] / [BLOCKED]

```
R=/home/govan/tmp/unheaded
W=/home/govan/tmp/wt/federate                    # branch feat/federate
S=/home/govan/.local/state/unheaded/federate
CIV=/var/tmp/unheaded-sprint/civenv/bin
```
`go` commands run in `$W`. COMMIT, V-SUITE, V-GATES: Appendix C.

## SITUATION

**Have (after S-KEY-GATE):** `cmd/unheaded-auth` with password and key login over JSON to fronts; `pkg/bff` posting the password; `pkg/webauthn`; sessions in the Well for three fronts (S-LOOSE-ENDS); `pkg/threatfeed/feedhttp` (https-only fetching with size caps, refusing redirects off https).

**Need:** everything in the Target. Today nothing in the tree is an OIDC relying party, nothing serves `/authorize`, no user lives in the Well.

**New packages (standard library only):**

| Package | Holds |
|---|---|
| `pkg/oidcrp` | discovery, JWKS cache, ID-token checks (RS256, PS256, ES256, EdDSA), the code exchange, the OAuth-only user fetch |
| `pkg/oidcrp/fakeidp` | the fake provider for tests, with a switch for each way to misbehave |
| `pkg/identity` | the Well store: users, roles, caps, SCIM tokens, the one-hour login cache |
| `pkg/scim` | the SCIM 2.0 resource types, the filter grammar, PATCH |

## PREFLIGHT HYPOTHESES

| # | Hypothesis | Checked by | If false |
|---|---|---|---|
| H1 | S-KEY-GATE is on develop (`pkg/webauthn`, `/login/mfa`) | Step 4 | STOP: this plan waits; it is not stuck |
| H2 | No OIDC, OAuth, JOSE or SCIM module in `go.mod` | Step 5 | read why |
| H3 | `crypto/rsa` `VerifyPKCS1v15` and `VerifyPSS` cover RS256 and PS256 | Step 6 | none expected |
| H4 | The next free migration numbers are known | Step 7 | take the next two free; never reuse |
| H5 | `pkg/bff` has one login path all four fronts use | Step 8 | each differing front is listed and handled in Phase 2 |
| H6 | `feedhttp` can be reused for discovery and JWKS (https only, caps, no off-https redirect) | Step 9 | `pkg/oidcrp` carries its own fetcher with the same rules |

## DEPENDENCY MAP

```
P0 ─► P1 issuer as provider ─► P2 fronts on the code flow ─► P3 relying party + fake provider ─► P4 identity schema, upstream login
   ─► P5 accounts on first login ─► P6 SCIM ─► P7 public sign-in, OAuth-only ─► P8 back-channel logout
   P9 alerts, documents (after P3, finished after P8) ─► P10 review, merge ─► P11 Authentik on west ─► P12 Stevie's providers, hand-off
```

---

## PHASE 0: PREFLIGHT (Steps 1-12)

**Time**: 50 min

- [x] **Step 1** [B] ~30s: `cd /home/govan/tmp/unheaded && git branch --show-current && git status --short && git log -1 --format='%h %s'`
- [x] **Step 2** [V] ~10s: `develop`, clean.
- [x] **Step 3** [B] ~30s: `mkdir -p /home/govan/.local/state/unheaded/federate && git -C /home/govan/tmp/unheaded worktree add -b feat/federate /home/govan/tmp/wt/federate develop`
- [x] **Step 4** [PREFLIGHT] ~30s: H1: `cd /home/govan/tmp/wt/federate && ls pkg/webauthn/assertion.go && git grep -n '/login/mfa' -- cmd/unheaded-auth | head -2` → both. Not there → remove the worktree and branch, write "waits for S-KEY-GATE" in `next.md`, STOP.
- [x] **Step 5** [PREFLIGHT] ~30s: H2: `grep -niE 'oidc|oauth|jose|jwt|scim' go.mod | head` → nothing third-party.
- [x] **Step 6** [PREFLIGHT] ~30s: H3: `go doc crypto/rsa VerifyPSS | head -4; go doc crypto/rsa VerifyPKCS1v15 | head -4`
- [x] **Step 7** [PREFLIGHT] ~30s: H4: `ls db/migrations/*.sql | sed 's/.*\/\([0-9]*\)_.*/\1/' | sort -n | tail -3` → write the next two free numbers to `$S/migrations.txt` as `ROLES=NNN` and `SCHEMA=NNN`.
- [x] **Step 8** [PREFLIGHT] ~3m: H5: `git grep -n 'bff.New(\|bff.ConfigFromEnv(' -- cmd | cut -c1-120` → the four fronts; note any front with its own login code.
- [x] **Step 9** [PREFLIGHT] ~5m: H6: read `pkg/threatfeed/feedhttp/feedhttp.go`; write in `$S/preflight.txt` whether its client can be given a per-call size cap and a pinned CA.
- [x] **Step 10** [B] ~25m: V-SUITE with `D=$W TAG=baseline`; write `$S/baseline.txt`.
- [x] **Step 11** [B] ~1m: `go test ./cmd/unheaded-auth/ ./pkg/bff/... ./pkg/auth/... ./pkg/webauthn/... 2>&1 | tail -5` → ok.
- [x] **Step 12** [V]: **PHASE 0 EXIT GATE**: H1 to H6 recorded; baseline written.

## PHASE 1: THE ISSUER BECOMES A PROVIDER TO THE FRONTS (Steps 13-36)

**Goal**: `/authorize` and `/token` with PKCE, and a login page at the issuer that does what the fronts' login does today (password, then the key). ADR-158 build order 1.
**Prerequisite**: P0 · **Time**: 5 h

Shape:

| Piece | Rule |
|---|---|
| Clients | `/etc/unheaded/auth/clients.yaml`, root 0600, strict: `id` (a front's service identity), `redirect_uris` (exact, https). No client is ever added by a request |
| `GET /authorize` | `response_type=code`, `client_id`, `redirect_uri` (exact match or a plain error page, never a redirect), `state` (required, at most 512 bytes), `code_challenge` with `code_challenge_method=S256` (required), `scope` ignored beyond `openid`, optional `return` handled by the front, not here |
| Login page | served by the issuer at its own origin: the password form, then the key step with `pkg/bff/static/auth.js`'s WebAuthn functions moved to a shared static file; a list of "Sign in with ..." links appears in Phase 4 |
| Code | 256 random bits kept as SHA-256, 60 seconds, one use, bound to client, redirect URI, challenge, user, roles, `amr`, `auth_time`; table capped at 10,000 |
| `POST /token` | `grant_type=authorization_code`, `code`, `redirect_uri`, `code_verifier`; the caller authenticates with its service token (Step 20). Answer: the Kingdom access token as today |
| Discovery | gains `authorization_endpoint`, `token_endpoint`, `code_challenge_methods_supported: ["S256"]`, `response_types_supported: ["code"]`, `grant_types_supported: ["authorization_code"]` |
| Login CSRF | the page's form carries a token bound to an HttpOnly, Secure, SameSite=Lax cookie that lives for the authorization request only |

- [x] **Step 13** [R] ~15m: Read `cmd/unheaded-auth/issuer.go` (`Handler`, `requireTLS`, `securityHeaders`, `discovery`), S-KEY-GATE's `mfa_login.go`, `pkg/bff/static/auth.js`.
- [x] **Step 14** [TEST] ~25m: `cmd/unheaded-auth/clients_test.go`, red first: a strict loader (unknown key, http URI, duplicate id, a URI with a fragment or a wildcard, file mode wider than 0600 → refused); an absent file means no clients and `/authorize` answers 404.
- [x] **Step 15** [CODE] ~30m: `cmd/unheaded-auth/clients.go`; `AUTH_CLIENTS_FILE` (default `/etc/unheaded/auth/clients.yaml`). YAML through the decoder the repository already uses (`yaml.v3`, `KnownFields(true)`).
- [x] **Step 16** [B][V][C] ~2m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok. Commit.
- [x] **Step 17** [TEST] ~45m: `cmd/unheaded-auth/authorize_test.go`, red first: the happy path (authorize → page → password → code → token) with a test client; refused, each with its own case: unknown client; a redirect URI that differs by one character, by a trailing slash, by case, by an added query; no `state`; no challenge; method `plain`; `response_type=token`; a code used twice (and the token it first produced is not revoked silently: the second use is logged and counted); a code after 60 s; a code redeemed by another client; a wrong verifier; a verifier shorter than 43 characters; the page posted without its CSRF cookie; an error never redirects to an unregistered URI.
- [x] **Step 18** [CODE] ~90m: `cmd/unheaded-auth/authorize.go`, `token.go`, the page templates under `cmd/unheaded-auth/static/` (`html/template`, no inline script, the same Content-Security-Policy headers the fronts send), the shared WebAuthn script.
- [x] **Step 19** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 20** [DECIDE] ~2m: Client authentication at `/token`. RECOMMENDATION: the front's service token (`Authorization: Bearer`, audience `unheaded-auth`), verified against `trust.d` as every service call is; the token's subject must equal the code's client. Rationale: every front already holds a key from `unheaded-keygen`; nothing new to store, rotate or leak. Override: none.
- [x] **Step 21** [TEST][CODE] ~40m: Step 20, test first: no token, a user token, another front's token, an expired token → 401 and the code is not consumed.
- [x] **Step 22** [DECIDE] ~1m: An issuer-side browser session. RECOMMENDATION: none in this plan. Rationale: ADR-158 does not ask for one; it would be a second long-lived cookie to protect. Consequence: moving from one front to another asks for the login again, as today. Override: none.
- [x] **Step 23** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 24** [C] ~2m: Commit.
- [x] **Step 25** [TEST] ~15m: `FuzzAuthorize` and `FuzzToken`: arbitrary queries and bodies never panic, never produce a code or a token.
- [x] **Step 26** [B][V] ~5m: 120 s each → no crasher.
- [x] **Step 27** [SECURITY] ~15m: The page: `X-Frame-Options: DENY` or `frame-ancestors 'none'`; `Cache-Control: no-store` on `/authorize`, `/token` and the page; `Referrer-Policy: no-referrer`; a test per header.
- [x] **Step 28** [SECURITY] ~10m: Lockout holds on the page as on `/login`: `go test ./cmd/unheaded-auth/ -run 'Lockout|Fronts' -v 2>&1 | tail -5`; add `TestAuthorizeCountsFailures` (a wrong password on the page charges the same pair and source windows; the source is the browser's address now, not a front's).
- [x] **Step 29** [B][V] ~10m: Mutants on `authorize.go` and `token.go`: compare the redirect URI by prefix; accept a reused code; skip the verifier; accept `plain`; skip the client binding; skip the CSRF cookie. Six red, to `$S/provider-mutants.txt`.
- [x] **Step 30** [V] ~10s: six red.
- [x] **Step 31** [CODE][TEST] ~20m: Metrics and audit lines: `unheaded_auth_authorize_total{result}`, `unheaded_auth_codes_total{result}`; no code or verifier in any log (`TestNoSecretsLogged` captures the logger and searches it).
- [x] **Step 32** [B][V] ~1m: tests ok.
- [x] **Step 33** [W] ~10m: `wiki/Service-Auth.md` draft section: the two endpoints, the clients file, the keys.
- [x] **Step 34** [B] ~2m: `scripts/gen-man.sh 2>&1 | tail -1`; `git diff develop --stat -- go.mod go.sum | wc -l` → `0`.
- [x] **Step 35** [C] ~2m: Commit.
- [x] **Step 36** [V]: **PHASE 1 EXIT GATE**: Steps 19, 23, 26, 30 and 32 hold; `POST /login` (the JSON path) behaves exactly as before (`go test ./cmd/unheaded-auth/ -run 'TestLogin' 2>&1 | tail -2`).

## PHASE 2: THE FRONTS LEARN THE CODE FLOW (Steps 37-52)

**Goal**: a front can send the browser to the issuer and come back with a session; the password path stays until a deployment switches.
**Prerequisite**: P1 · **Time**: 3.5 h

- [x] **Step 37** [R] ~10m: Read `pkg/bff/bff.go` (`Handler`, `login`, `issuerLogin`), S-KEY-GATE's `pkg/bff/mfa.go`, `pkg/bff/bfftest`.
- [x] **Step 38** [DECIDE] ~1m: The switch. RECOMMENDATION: `AUTH_BFF_FLOW`: `password` (default, today's behaviour) or `code`; anything else and the front does not start. Rationale: an adopter upgrades without a flag day; a later release can change the default. Override: none.
- [x] **Step 39** [TEST] ~40m: `pkg/bff/codeflow_test.go`, red first, against `bfftest`'s issuer extended with Phase 1: `GET <base>/auth/start?return=/path` sets a state cookie (HttpOnly, Secure, SameSite=Lax, 10 minutes, holding only a random handle) and redirects to the issuer's `/authorize` with `state`, the S256 challenge and the configured redirect URI; `GET <base>/auth/callback?code&state` checks the state against the cookie (single use), redeems the code with the verifier and the service token, makes the session, redirects to the return path; refused: a state that is not this browser's, reused, or expired; a callback with `error=`; a return path that is absolute, protocol-relative (`//`), or has a backslash → `/`; the verifier never appears in a URL or a log.
- [x] **Step 40** [CODE] ~80m: `pkg/bff/codeflow.go`; `Config` gains `Flow`, `AuthorizeURL`, `TokenURL` (from the issuer's discovery at start, fetched once over the deployment CA, failing loudly), `RedirectURI`. In `code` mode `POST <base>/auth/login` answers 404 and the login button in `auth.js` becomes a link to `/auth/start`.
- [x] **Step 41** [B][V] ~1m: `go test -race ./pkg/bff/... 2>&1 | tail -4` → ok.
- [x] **Step 42** [C] ~2m: Commit.
- [x] **Step 43** [SECURITY] ~15m: Open redirect: `FuzzReturnPath` (never yields a redirect off the front's own origin); 120 s, no crasher.
- [x] **Step 44** [B][V] ~10m: Mutants: skip the state check; do not delete the state after use; accept an absolute return path; send the verifier in the redirect. Four red, to `$S/bff-mutants.txt`.
- [x] **Step 45** [B][V] ~3m: The four fronts build and their tests pass in both modes: `go build ./cmd/dashboard-backend ./cmd/kanban-app ./cmd/wiki-server ./cmd/tyrin && go test -race ./cmd/dashboard-backend/... ./cmd/kanban-app/... ./cmd/wiki-server/... ./cmd/tyrin/... 2>&1 | tail -6`
- [x] **Step 46** [TEST] ~30m: `tests/e2e/federate_test.go`: the issuer and one front in `code` mode: a browser stand-in (a cookie jar and a client that follows redirects by hand) logs in with a password and, for an admin, a software key at the issuer's page; the front's session carries `amr`.
- [x] **Step 47** [B][V] ~3m: `go test -race ./tests/e2e/ -run Federate -v 2>&1 | tail -10` → ok.
- [x] **Step 48** [CODE] ~15m: With the page at the issuer, the WebAuthn origin is the issuer's: the start-up check of S-KEY-GATE (`AUTH_WEBAUTHN_ORIGINS` on or under the RP ID) must name it; a front in `code` mode no longer relays assertions. Test that a deployment with fronts in both modes works (both origins listed).
- [x] **Step 49** [W] ~10m: `docker-compose.yml`: `AUTH_BFF_FLOW` and `AUTH_BFF_REDIRECT_URI` passed to the two compose fronts only when set (the same form S-LOOSE-ENDS used); `db/.env.example` lines.
- [x] **Step 50** [B][V] ~2m: `sudo docker compose config -q && echo CONFIG_OK; scripts/check-compose-secrets.sh`
- [x] **Step 51** [C] ~2m: Commit.
- [x] **Step 52** [V]: **PHASE 2 EXIT GATE**: Steps 41, 44, 45 and 47 hold; with `AUTH_BFF_FLOW` unset nothing changed (`go test ./pkg/bff/ -run 'TestLogin' 2>&1 | tail -2`).

## PHASE 3: THE RELYING PARTY AND A PROVIDER THAT LIES (Steps 53-74)

**Goal**: `pkg/oidcrp` believes an ID token only after every check of ADR-158 section 1, and `fakeidp` can break each one.
**Prerequisite**: P0 (code); P2 for the wiring in Phase 4 · **Time**: 5 h

- [x] **Step 53** [TEST] ~60m: `pkg/oidcrp/fakeidp/fakeidp.go` with its own test: an `httptest` TLS server serving discovery, JWKS, `/authorize` (auto-consent as a configured person), `/token`, with switches: wrong `issuer` in discovery; an ID token with wrong `iss` (including `https://host.evil` look-alikes), wrong `aud`, several `aud` without `azp`, wrong `azp`, expired, not yet valid, `iat` in the future, missing or wrong `nonce`, `alg: none`, HS256 signed with the public key, a key of another type than `alg`, an unknown `kid`, a new random `kid` on every call, a token of 9 KiB, a wrong `at_hash`; a replayed code; a redirect to http; a JWKS of 100 keys or 100 KiB; a 30-second stall; the RFC 9207 `iss` response parameter absent, right or wrong.
- [x] **Step 54** [TEST] ~40m: `pkg/oidcrp/jwt_test.go`, red first: RS256, PS256, ES256 and EdDSA tokens verify with the right key; one refused case per switch above that concerns the token; RSA keys under 2048 bits refused; `alg` is checked against the allowlist before any key is looked up.
- [x] **Step 55** [DECIDE] ~1m: (for Phase 4) the Well driver. RECOMMENDATION: the one `pkg/champion/pgstore` imports; no new module. Override: none.
- [x] **Step 56** [CODE] ~90m: `pkg/oidcrp/jwt.go` (compact JWS parse with size cap 8 KiB, header and claims decoded strictly for the fields we read, duplicate keys refused), `jwks.go` (cache per provider; an unknown `kid` refetches at most once a minute; at most 32 keys and 64 KiB; RSA, EC P-256 and OKP Ed25519 keys only), `discovery.go` (the document's `issuer` must equal the configured one byte for byte; endpoints must be https and are otherwise taken from the document), a fetcher per Step 9's finding (https only, system roots plus an optional pinned CA, 10 s timeout, no redirect off https, body caps).
- [x] **Step 57** [B][V] ~1m: `go test -race ./pkg/oidcrp/... 2>&1 | tail -4` → ok.
- [x] **Step 58** [C] ~2m: Commit.
- [x] **Step 59** [TEST] ~30m: `pkg/oidcrp/flow_test.go`, red first: `Begin(provider) (redirectURL, state)` and `Finish(provider, query, cookieState) (Identity, error)` against `fakeidp`: the happy path yields (`iss`, `sub`), display name, e-mail and its verified flag, groups, tenant claims; refused: a state for another provider (mix-up), a code redeemed at another provider's token endpoint is impossible by construction (a test shows the endpoint used comes from the provider the state names), the RFC 9207 `iss` wrong, every token switch, the stall (a timeout, not a hang).
- [x] **Step 60** [CODE] ~70m: `pkg/oidcrp/flow.go`: PKCE S256 always; `nonce`; client authentication `private_key_jwt` (ES256 or EdDSA with a key file) or a secret read from a file at start; a bounded state table (10,000, oldest evicted, `AUTH_FED_STATE_TTL` default 10 minutes).
- [x] **Step 61** [B][V] ~1m: `go test -race ./pkg/oidcrp/... 2>&1 | tail -4` → ok.
- [x] **Step 62** [TEST] ~15m: `FuzzJWS`, `FuzzJWKS`, `FuzzDiscovery`, `FuzzCallbackQuery`: never panic; never return an identity for input the fake did not sign.
- [x] **Step 63** [B][V] ~9m: 120 s each → no crasher, no forgery accepted.
- [x] **Step 64** [C] ~2m: Commit.
- [x] **Step 65** [B][V] ~20m: Mutants on `jwt.go` and `flow.go`: accept `none`; look the key up before checking `alg`; compare `iss` case-insensitively; compare `iss` by prefix; skip `aud`; skip `azp`; skip `nonce`; skip `exp`; allow 10 minutes of skew; skip the discovery `issuer` equality; refetch JWKS on every unknown `kid`. Eleven red, to `$S/rp-mutants.txt`.
- [x] **Step 66** [V] ~10s: eleven red.
- [x] **Step 67** [SECURITY] ~15m: SSRF: no function in `pkg/oidcrp` takes a URL from a request; `git grep -n 'r\.URL\|r\.Form\|FormValue' pkg/oidcrp/*.go | grep -v _test` shows only `code`, `state`, `iss` and `error` being read. A test asserts a discovery document pointing its endpoints at `http://` or at a loopback or link-local address is refused unless the provider entry says `allow_private: true` (for a self-hosted provider on the LAN).
- [x] **Step 68** [SECURITY] ~10m: Nothing secret is logged: `TestNoSecretsLogged` for the package (codes, tokens, client secret, the verifier).
- [x] **Step 69** [B][V] ~1m: `go test -race -cover ./pkg/oidcrp/ 2>&1 | tail -2` → coverage at least 85%.
- [x] **Step 70** [B] ~2m: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json` (RSA and ECDSA verification of provider tokens appear as classical-signature rows: the provider chooses; ADR-159 lists them).
- [x] **Step 71** [B][V] ~1m: `git diff develop --stat -- go.mod go.sum | wc -l` → `0`.
- [x] **Step 72** [B] ~2m: gosec on the new package through the gate (`scripts/check-gates-can-fail.sh --list | grep -i gosec`) → zero issues, no `#nosec`.
- [x] **Step 73** [C] ~2m: Commit.
- [x] **Step 74** [V]: **PHASE 3 EXIT GATE**: Steps 57, 61, 63, 66 and 69 hold.

## PHASE 4: THE IDENTITY SCHEMA AND UPSTREAM LOGIN (Steps 75-100)

**Goal**: a person an admin created signs in with a configured provider and receives a Kingdom token; nobody is created by logging in. ADR-158 build order 2.
**Prerequisite**: P2, P3 · **Time**: 5.5 h

Schema `identity` in `unheaded_config`, owner `identity_owner` (NOLOGIN), login role `identity_svc` (connection limit 3), in two migrations shaped like 065 and 066:

| Table | Columns |
|---|---|
| `users` | `id` bigint identity; `provider` text; `subject` text (the upstream `sub` or numeric id); `name` text unique (`<provider>:<subject>`); `display_name`, `email` (display only); `status` (`active`, `disabled`); `assurance` (`oidc`, `oauth`); `public` boolean; `external_id` (SCIM); `created_at`, `last_login_at`, `disabled_at`; unique (`provider`, `subject`) |
| `user_roles` | `user_id`, `role` (the issuer's allowed roles; never `service`); a CHECK refuses `admin` on a row whose user is `public` or `oauth` |
| `provider_state` | `provider`, `scim_token_sha256`, `scim_paused_at`, counters' anchor times |
| `events` | append-only: time, provider, a SHA-256 of subject, kind (`login`, `created`, `role`, `scim`, `refused`), reason, source |

- [x] **Step 75** [R] ~15m: Read `db/migrations/065_tyrin_roles.sql`, `066_config_tyrin.sql`, their `MANIFEST` lines, `scripts/well/set-role-passwords.sh`, `scripts/check-well-lint.sh`'s rules, and one `scripts/well/test-*.sh` as a pattern.
- [x] **Step 76** [W] ~40m: The two migrations with the numbers from `$S/migrations.txt`, each with its lock plan and rollback in the header as 065 has; `MANIFEST` lines; `set-role-passwords.sh` line for `identity_svc` reading `IDENTITY_WELL_PASSWORD`; `db/.env.example`.
- [x] **Step 77** [W] ~40m: `scripts/well/test-identity.sh`, on a throwaway server like its neighbours: the bootstrap records both files; `identity_svc` can insert and read users and roles and append events, cannot update or delete an event, cannot create a role `admin` for a public or oauth user, cannot read any other schema; the unique constraints hold; a name without `:` is refused (local names live in the users file and never contain one).
- [x] **Step 78** [B][V] ~5m: `scripts/well/test-identity.sh 2>&1 | tail -4`; `scripts/check-well-lint.sh 2>&1 | tail -2`; `scripts/check-well-migrations.sh 2>&1 | tail -2` → pass. Register the new test where its neighbours are registered (`git grep -n 'test-zhen-confirm.sh' -- scripts .github | head`).
- [x] **Step 79** [C] ~2m: Commit.
- [x] **Step 80** [TEST] ~40m: `pkg/identity/store_test.go`, red first, with an in-memory store for unit tests and the Well store behind the integration tag its neighbours use: `Lookup(provider, subject)`, `Create`, `SetRoles`, `Disable`, `Touch`, `CountCreatedSince`, `CountUsers`, `AppendEvent`; a cache: a successful lookup is remembered for an hour and served when the Well does not answer, and no write is ever served from it (`ErrWellDown`).
- [x] **Step 81** [CODE] ~80m: `pkg/identity/store.go`, `pgstore.go`, `cache.go`.
- [x] **Step 82** [B][V] ~2m: `go test -race ./pkg/identity/... 2>&1 | tail -3` → ok.
- [x] **Step 83** [C] ~2m: Commit.
- [x] **Step 84** [TEST] ~30m: `cmd/unheaded-auth/providers_test.go`, red first: `/etc/unheaded/auth/providers.yaml` strict loader: per provider `id` (lowercase, no `:`), `issuer`, `client_id`, exactly one of `private_key_file` or `client_secret_file` (never an inline secret: a key named `client_secret` is refused), `scopes`, `redirect_uri`, optional `pinned_ca`, `allow_private`, and the policy blocks of later phases parsed and validated now (`jit`, `admit`, `roles`, `default_role`, caps, `scim`, `public`); refused: mode wider than 0600, a duplicate id, an id equal to a reserved word (`local`), `default_role: admin`, Google or Entra with `jit: true` and no tenant allowlist, an Entra issuer on `common` or `organizations` without a pinned `tid` (outside public mode).
- [x] **Step 85** [CODE] ~50m: `cmd/unheaded-auth/providers.go`; `AUTH_PROVIDERS_FILE`; the issuer fetches each provider's discovery at start in the background and marks a provider that fails as unavailable (its button is not shown; the others and local login work).
- [x] **Step 86** [B][V][C] ~2m: tests ok; commit.
- [x] **Step 87** [TEST] ~40m: `cmd/unheaded-auth/federation_test.go`, red first, with `fakeidp`: from the login page (inside an authorization request from a front) "Sign in with fake" → the provider → `/federation/fake/callback` → a code for the front → a Kingdom token whose `sub` is `fake:<sub>`, roles from `user_roles`, `amr: ["fed"]`, `extra.assurance: oidc`; a person with no row in `identity.users` gets the plain "this account is not known here" page and an event `refused`; a disabled user is refused; a user with role `admin` in the table gets a token without `admin` until a key is used (S-KEY-GATE's second step runs for federated admins too, with credentials stored against their Kingdom name); the Well down: a known user still logs in from the cache, an unknown one is refused.
- [x] **Step 88** [CODE] ~90m: `cmd/unheaded-auth/federation.go`: the two routes per provider (`/federation/<id>/start`, `/federation/<id>/callback`), the state cookie binding, the hand-over into Phase 1's code issue.
- [x] **Step 89** [B][V] ~1m: `go test -race ./cmd/unheaded-auth/ 2>&1 | tail -3` → ok.
- [x] **Step 90** [TEST][CODE] ~40m: Host commands, test first: `unheaded-auth fed user add <provider> <subject> [--roles ...] [--display ...]`, `fed user list [<provider>]`, `fed user disable|enable <name>`, `fed user roles <name> <roles>`; they speak to the Well as `identity_svc`.
- [x] **Step 91** [B][V] ~1m: tests ok; `scripts/gen-man.sh`.
- [x] **Step 92** [SECURITY] ~15m: Name collision: `TestFederatedNeverLocal`: no federated name can equal a local user's; `validUsername` still refuses `:`; a users file with a `:` in a name refuses to load.
- [x] **Step 93** [SECURITY] ~10m: Mix-up: `TestCallbackAtWrongProvider`: provider A's code and state at provider B's callback → refused; with two fakes running.
- [x] **Step 94** [B][V] ~10m: Mutants on `federation.go`: key the user by e-mail; skip the status check; grant `admin` without the key; accept a state from another provider. Four red, to `$S/fed-mutants.txt`.
- [x] **Step 95** [TEST] ~20m: Extend `tests/e2e/federate_test.go`: front (code mode) → issuer → fake provider → back, for an operator and for an admin with a software key.
- [x] **Step 96** [B][V] ~3m: e2e ok.
- [x] **Step 97** [CODE] ~15m: Metrics: `unheaded_auth_fed_logins_total{provider,result}`, `unheaded_auth_fed_provider_up{provider}`; audit lines carry provider, a hash of `sub`, source and reason.
- [x] **Step 98** [W] ~15m: `wiki/Identity-Providers.md` (new, draft): the providers file with one worked entry per kind, the host commands, what is stored.
- [x] **Step 99** [C] ~2m: Commit.
- [x] **Step 100** [V]: **PHASE 4 EXIT GATE**: Steps 78, 82, 89, 94 and 96 hold.

## PHASE 5: AN ACCOUNT ON FIRST LOGIN (Steps 101-116)

**Goal**: with `jit: true` a provider's person gets an account only if the admission policy holds, within the caps, with roles from group IDs. ADR-158 build order 3.
**Prerequisite**: P4 · **Time**: 3 h

- [x] **Step 101** [TEST] ~50m: `cmd/unheaded-auth/jit_test.go`, red first: `jit: false` → unknown person refused (as Phase 4); `jit: true` with `admit.tenants` → created only when the token's `hd` (Google) or `tid` (Entra) is listed; `admit.groups` → created only when a listed group ID is in the token's groups; an e-mail domain rule alone is refused at load, and with others it needs `email_verified: true`; roles = the mapped roles of the token's group IDs, unknown groups grant nothing, re-read at every login (a removed group removes the role at the next login); no mapped role → none, or `default_role`; `admin` from a mapping still needs the key; the 21st account in an hour and the 501st in all are refused with the "not accepting new accounts now" page and an event; group names are never matched, only IDs.
- [x] **Step 102** [CODE] ~80m: `cmd/unheaded-auth/jit.go`; caps counted in the Well (`events` and `users`), so two issuers behind one Well share them; the creation is one transaction that re-counts under a lock on the provider's `provider_state` row.
- [x] **Step 103** [B][V] ~1m: tests ok.
- [x] **Step 104** [TEST][CODE] ~20m: The race: 50 first logins at once with a cap of 20 → exactly 20 accounts (run with `-race -count=3` against the integration store).
- [x] **Step 105** [B][V] ~3m: ok.
- [x] **Step 106** [CODE] ~10m: `unheaded_auth_fed_accounts_created_total{provider}` and `unheaded_auth_fed_accounts_refused_total{provider,reason}`.
- [x] **Step 107** [B][V] ~10m: Mutants: admit without the tenant check; match a group by name; skip the hourly cap; skip the total cap; keep a role after its group is gone; let `default_role` be `admin`. Six red, to `$S/jit-mutants.txt`.
- [x] **Step 108** [V] ~10s: six red.
- [x] **Step 109** [SECURITY] ~10m: nOAuth: `TestEmailNeverLinks`: two providers, the same e-mail, two different accounts; an Entra token with an `email` claim equal to a local user's name gains nothing.
- [x] **Step 110** [TEST] ~15m: e2e: a new person through the fake with a listed tenant is created with the mapped role and can use a front.
- [x] **Step 111** [B][V] ~3m: ok.
- [x] **Step 112** [W] ~15m: `wiki/Identity-Providers.md`: admission, mapping, caps, with the Google and Entra examples and the warning that without a tenant list any account in the world qualifies.
- [x] **Step 113** [B] ~1m: `go test -race ./cmd/unheaded-auth/ ./pkg/identity/... 2>&1 | tail -3`
- [x] **Step 114** [V] ~10s: ok.
- [x] **Step 115** [C] ~2m: Commit.
- [x] **Step 116** [V]: **PHASE 5 EXIT GATE**: Steps 103, 105, 108 and 111 hold.

## PHASE 6: SCIM 2.0 (Steps 117-138)

**Goal**: a provider creates, updates and above all removes its own people through `/scim/v2/<provider>/`. ADR-158 build order 4.
**Prerequisite**: P5; sessions in the Well for the revoke (S-LOOSE-ENDS Phase 3; if not live, the revoke is tested against the store only) · **Time**: 5 h

- [x] **Step 117** [R] ~15m: RFC 7643 sections 4.1 and 4.2 and RFC 7644 sections 3.3 to 3.6 and 3.4.2.2 as the tests' source of truth (they are public standards; read them from the IETF if the machine may fetch them, else from the summaries in ADR-158).
- [x] **Step 118** [TEST] ~40m: `pkg/scim/filter_test.go`, red first: accepted: `userName eq "x"`, `externalId eq "x"` (attribute names case-insensitive, one space-separated comparison); refused with `invalidFilter`: every other operator, `and`/`or`/`not`, brackets, another attribute, an unterminated string, a value over 256 bytes, an escape other than `\"` and `\\`. The parser returns a struct; nothing is ever built into SQL text.
- [x] **Step 119** [CODE] ~40m: `pkg/scim/filter.go`, `types.go` (User, Group, ListResponse, Error, PatchOp with the standard schema URNs), `patch.go` (`replace` and `add` on `active`, `displayName`, `emails`, and `members` for groups; `remove` on `members`; anything else `invalidPath` or `mutability`).
- [x] **Step 120** [TEST] ~10m: `FuzzFilter`, `FuzzPatch`, `FuzzUserJSON`; 120 s each, no crasher.
- [x] **Step 121** [B][V][C] ~8m: `go test -race ./pkg/scim/... 2>&1 | tail -3` → ok; fuzz clean; commit.
- [x] **Step 122** [TEST] ~60m: `cmd/unheaded-auth/scim_test.go`, red first: `ServiceProviderConfig` and `Schemas` say what is and is not supported (no bulk, no sort, no password change, filter yes, patch yes); `POST Users` creates within the same caps as first login; `GET Users/{id}`, `GET Users?filter=...&startIndex&count` (count capped at 100); `PUT` replaces the mutable fields; `PATCH active:false` and `DELETE` disable (never erase), revoke that person's sessions and keep the events; `Groups` membership maps to roles through the provider's `roles` table with the `admin` rule; a provider's token reaches only its own users (an id of another provider's user → 404); local users are not there at all. Authentication: a missing, wrong or another provider's token → 401; with `scim.allow_from` set, another source → 403; `scim.enabled: false` → 404. Limits: a body over 1 MiB → 413; more than 10 requests a second → 429 with `Retry-After`; more than `scim.max_disables_per_hour` disables → that provider's SCIM writes pause, an alert metric rises, and only `unheaded-auth scim resume <provider>` lifts it.
- [x] **Step 123** [CODE] ~120m: `cmd/unheaded-auth/scim.go`; the token is 256 bits, shown once by `unheaded-auth scim token rotate <provider>`, stored as SHA-256 in `provider_state`, compared in constant time.
- [x] **Step 124** [B][V] ~1m: tests ok.
- [x] **Step 125** [CODE][TEST] ~40m: Revoking sessions from the issuer: through the session store's own interface (`pkg/bff/sessions`) with a role that may do only that: check which role 056 lets end another's session (`app_auth`, used by the CLI) and whether the issuer may use it; if a narrower grant is needed, it goes in this plan's schema migration as a function `SECURITY DEFINER` that revokes by subject and nothing else. Test first.
- [x] **Step 126** [B][V] ~3m: `scripts/well/test-identity.sh` extended for that grant → pass.
- [x] **Step 127** [C] ~2m: Commit.
- [x] **Step 128** [B][V] ~10m: Mutants: skip the provider scope on a read; erase on DELETE; skip the pause; compare the token with `==`; accept `filter` text into a query string (a test with `userName eq "x' OR '1'='1"` must find nobody). Five red, to `$S/scim-mutants.txt`.
- [x] **Step 129** [V] ~10s: five red.
- [x] **Step 130** [SECURITY] ~15m: `TestSCIMNeverLogsToken`; `TestSCIMAuditsEveryCall` (one event per call with provider, kind, a hash of the subject, source).
- [x] **Step 131** [TEST] ~20m: A conformance pass with the fake as a SCIM client doing what Entra and Okta do at provisioning: probe `ServiceProviderConfig`, query by `userName`, create, patch `active`, patch a group's members, delete.
- [x] **Step 132** [B][V] ~2m: ok.
- [x] **Step 133** [CODE] ~15m: Metrics `unheaded_auth_scim_requests_total{provider,op,result}`, `unheaded_auth_scim_paused{provider}`; host commands `scim token rotate`, `scim resume`, `scim status`.
- [x] **Step 134** [W] ~20m: `wiki/Identity-Providers.md`: SCIM: the base URL per provider, making a token, what is supported, what removal does, the pause.
- [x] **Step 135** [B] ~2m: man pages; `go test -race ./cmd/unheaded-auth/ ./pkg/scim/... 2>&1 | tail -3`.
- [x] **Step 136** [V] ~10s: ok.
- [x] **Step 137** [C] ~2m: Commit.
- [x] **Step 138** [V]: **PHASE 6 EXIT GATE**: Steps 121, 124, 126, 129 and 132 hold.

## PHASE 7: PUBLIC SIGN-IN AND THE OAUTH-ONLY ADAPTER (Steps 139-158)

**Goal**: ADR-158 section 2a, off unless asked for twice, never more than `observer`. Build order 5.
**Prerequisite**: P5 · **Time**: 4.5 h

- [x] **Step 139** [TEST] ~50m: `cmd/unheaded-auth/public_test.go`, red first: neither switch, or either alone → no public admission; both (`public_signin: true` and the provider's `admit.public: true`) → anyone the provider vouches for gets an account marked `public` with `public.role`; the issuer refuses to start if a public provider's `public.role`, `default_role` or any mapping names `operator` or `admin`, or if `public.role` is above `observer`; scopes sent are `openid profile` only and no e-mail is stored even if the token has one; `public.max_users_total` across all public providers and the per-provider caps → past either, the "the demo is full" page (HTTP 200, no error text); a public account idle past `public.expire_after` is deleted with its sessions by an hourly sweep, and the event keeps a hash of its subject; a warning is logged at start and hourly and `unheaded_auth_public_signin` is 1 while on.
- [x] **Step 140** [CODE] ~80m: `cmd/unheaded-auth/public.go`; the sweep is a goroutine with the issuer's clock (tests drive it).
- [x] **Step 141** [B][V] ~1m: tests ok.
- [x] **Step 142** [C] ~2m: Commit.
- [x] **Step 143** [TEST] ~45m: `pkg/oidcrp/oauthonly_test.go`, red first, with `fakeidp` in an OAuth-only mode: code flow with PKCE and state, then one GET to the fixed user endpoint with the access token; identity is the numeric id as decimal digits (`id` for the GitHub and Discord shapes, `data.id` for X's); refused: an id that is not all digits, a handle offered in its place, a reply over 64 KiB, a reply that is not strict JSON, a redirect off https, a replayed code, an endpoint taken from anywhere but the preset or the providers file. The access token is used once and is not stored or logged.
- [x] **Step 144** [CODE] ~70m: `pkg/oidcrp/oauthonly.go` with three presets (authorize URL, token URL, user URL, id field, scopes: none for GitHub, `identify` for Discord, `users.read` and what X requires beside it for X). The preset URLs are checked against each provider's current documentation in Phase 12, not here: this plan sends nothing to them.
- [x] **Step 145** [B][V] ~1m: tests ok.
- [x] **Step 146** [TEST][CODE] ~40m: At the issuer, test first: a provider of `kind: oauth` loads only with `admit.public: true`; it grants `public.role` only (no groups, no `default_role` above observer, no SCIM) or the issuer does not start; its users are `assurance: oauth`; events and tokens carry it; the schema's CHECK (Phase 4) refuses `admin` or `operator` for such a user even if code tried.
- [x] **Step 147** [B][V] ~1m: tests ok.
- [x] **Step 148** [C] ~2m: Commit.
- [x] **Step 149** [B][V] ~10m: Mutants: admit with one switch only; let a public role be `operator`; identify by handle; store the e-mail of a public user; skip the total cap; keep the access token. Six red, to `$S/public-mutants.txt`.
- [x] **Step 150** [V] ~10s: six red.
- [x] **Step 151** [TEST] ~15m: `FuzzUserReply`; 120 s; no crasher.
- [x] **Step 152** [TEST] ~20m: e2e: a stranger through a public fake becomes an observer, can read a front's observer view, cannot write, and is gone after the expiry (test clock).
- [x] **Step 153** [B][V] ~3m: ok.
- [x] **Step 154** [COMPLIANCE] ~20m: The DPIA row ADR-158 asks for: find the DPIA (`git grep -ln 'DPIA' docs compliance | head`), add a risk row "public sign-in shows the observer view to strangers" with the controls built here and the open action: "before the first public opening, review the observer view of the demo Kingdom for addresses, host names and log lines (Stevie)". No code depends on it.
- [x] **Step 155** [W] ~20m: `wiki/Identity-Providers.md`: public sign-in, in a box at the top of its section: never on a Kingdom with real data; the table of providers from ADR-158; the privacy notice link key.
- [x] **Step 156** [B] ~1m: `go test -race ./cmd/unheaded-auth/ ./pkg/oidcrp/... 2>&1 | tail -3` → ok.
- [x] **Step 157** [C] ~2m: Commit.
- [x] **Step 158** [V]: **PHASE 7 EXIT GATE**: Steps 141, 145, 147, 150 and 153 hold.

## PHASE 8: BACK-CHANNEL LOGOUT (Steps 159-166)

**Goal**: when a person logs out at the provider, their Kingdom sessions end (OIDC Back-Channel Logout 1.0). Ruling Q7.
**Prerequisite**: P6 · **Time**: 1.5 h

- [x] **Step 159** [TEST] ~30m: `cmd/unheaded-auth/backchannel_test.go`, red first: `POST /federation/<id>/backchannel-logout` with `logout_token`: verified like an ID token (signature, `iss`, `aud`, `iat`), must carry the `events` claim with the back-channel logout member, a `sub` or `sid`, a `jti` not seen in the last 10 minutes, and no `nonce`; then that person's sessions are revoked; refused: any failed check (400, nothing revoked); a body over 16 KiB; more than 10 a second per provider.
- [x] **Step 160** [CODE] ~40m: `cmd/unheaded-auth/backchannel.go`, reusing `pkg/oidcrp`'s verifier and Phase 6's revoke.
- [x] **Step 161** [B][V] ~1m: tests ok.
- [x] **Step 162** [B][V] ~5m: Mutants: accept a token with a `nonce`; skip the `events` check; skip the replay check. Three red.
- [x] **Step 163** [TEST] ~5m: `FuzzLogoutToken`, 60 s, clean.
- [x] **Step 164** [W] ~5m: The wiki: the URL to register at the provider.
- [x] **Step 165** [C] ~2m: Commit.
- [x] **Step 166** [V]: **PHASE 8 EXIT GATE**: Steps 161 and 162 hold.

## PHASE 9: ALERTS, DOCUMENTS, INVENTORIES (Steps 167-178)

**Time**: 2 h

- [x] **Step 167** [W] ~30m: Rules beside the issuer's (S-KEY-GATE Step 153 found the file): `AuthFedAccountsBurst` (a provider created more than 5 accounts in an hour), `AuthFedCapReached`, `AuthSCIMPaused`, `AuthFedProviderDown` (15 minutes), `AuthPublicSigninOn` (informational, digest, so it is never on unnoticed), `AuthCodeReuse` (a code presented twice). promtool cases for each.
- [x] **Step 168** [W] ~5m: `observability/alerting/policy.yaml`: all to the digest (none is an intrusion detector's page); regenerate.
- [x] **Step 169** [B][V] ~3m: the rule and policy gates → pass.
- [x] **Step 170** [W] ~40m: Finish `wiki/Identity-Providers.md` (every config key of ADR-158's table with default and meaning; "Attacks and how each is closed" as a short table pointing at tests) and `wiki/Service-Auth.md` (the provider endpoints, `AUTH_BFF_FLOW`); link both from `wiki/Home.md` and `_Sidebar.md`. `docs/adr/ADR-158-...md`: a dated "Built" section with the commit, this plan's five decisions, what was not tried live; `ADR-INDEX.md` row.
- [x] **Step 171** [B] ~3m: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json; scripts/gen-man.sh; scripts/check-crypto-inventory.sh && scripts/check-pq-kex.sh && scripts/check-dependency-baseline.sh && echo INV_OK`
- [x] **Step 172** [DECIDE] ~1m: (for Phase 11) how Authentik runs. RECOMMENDATION as in the table at the top. Rationale: ADR-158 names LXD; project `unheaded` keeps it away from Pi-hole's project; digests make the test repeatable; west has the memory only if Zhen's model is not loaded (check before starting: `free -g`, at least 6 GiB free). Override only if LXD cannot run its images: then the test is `[STUCK]` and the fake provider stands as the proof.
- [x] **Step 173** [B][V] ~2m: `INV_OK`; doc gates (`scripts/check-gates-can-fail.sh --list | grep -i -E 'wiki|doc'`) → pass.
- [x] **Step 174** [B] ~2m: `git diff develop --stat -- go.mod go.sum | wc -l` → `0`.
- [x] **Step 175** [COMPLIANCE] ~10m: `THIRD_PARTY.md` and the dependency baseline are unchanged (Authentik is not a dependency: it is named only in the wiki's test notes).
- [x] **Step 176** [B][V] ~1m: `git status --short | head`
- [x] **Step 177** [C] ~2m: Commit.
- [x] **Step 178** [V]: **PHASE 9 EXIT GATE**: Steps 169, 173 and 174 hold.

## PHASE 10: REVIEW AND MERGE (Steps 179-192)

**Time**: 4 h

- [x] **Step 179** [B] ~50m: V-SUITE and V-GATES with `D=$W TAG=pre-review`; every fuzz target of this plan 60 s.
- [x] **Step 180** [V] ~1m: nothing new red; no crasher.
- [x] **Step 181** [W] ~5m: `$S/review-prompt.txt` from Appendix D.
- [x] **Step 182** [B] ~75m: One fresh reviewer (no context of this session; read-only tools and `go test`) → `$S/federate-review.md`.
- [x] **Step 183** [D][ESCALATE] ~1m: None can be started → `[STUCK]` on the merge; the branch stays green; go to Phase 12's hand-off.
- [x] **Step 184** [CODE] ~90m: Fix every finding of medium or higher with a test; lows under 15 minutes; list the rest.
- [x] **Step 185** [B] ~40m: A second fresh reviewer on the fixes if any was high or critical. At most two rounds.
- [x] **Step 186** [V] ~1m: `VERDICT: ready`, nothing medium or higher open; else `[STUCK]`.
- [x] **Step 187** [B] ~50m: V-SUITE and V-GATES with `TAG=final`.
- [x] **Step 188** [V] ~1m: nothing red.
- [x] **Step 189** [C] ~2m: **MERGE**, alone in its command: `cd /home/govan/tmp/unheaded && test -z "$(git status --short --untracked-files=no)" && { git merge --no-ff -S -q feat/federate -m 'Merge feat/federate: sign in with the adopter'"'"'s identity provider (ADR-158)' || { git merge --abort 2>/dev/null; git merge --no-ff --no-gpg-sign -q feat/federate -m 'Merge feat/federate: sign in with the adopter'"'"'s identity provider (ADR-158)'; }; }; git log -1 --format='%h %G? %s'`
- [x] **Step 190** [B] ~50m: Separately: a clean detached worktree at develop, V-SUITE and V-GATES there, remove it.
- [x] **Step 191** [V] ~1m: nothing new red; else two fixes, then `git revert -m 1`, `[STUCK]`.
- [x] **Step 192** [V]: **PHASE 10 EXIT GATE**: merged; `git worktree remove /home/govan/tmp/wt/federate && git branch -d feat/federate`.

## PHASE 11: A REAL PROVIDER ON WEST: AUTHENTIK (Steps 193-206)

**Goal**: the code meets software nobody here wrote. Everything made in this phase is removed at its end unless Stevie says keep it.
**Prerequisite**: P10; the stack up; Step 172's memory check passes · **Time**: 3 h · all [LIVE]

- [x] **Step 193** [B] ~2m: `free -g | sed -n 2p; lxc project list --format csv | cut -d, -f1; lxc list --project unheaded --format csv -c ns | head`
- [x] **Step 194** [V] ~10s: at least 6 GiB free; project `unheaded` exists. Else `[STUCK]` for this phase (the fake provider stands as the proof).
- [x] **Step 195** [R] ~15m: Authentik's install documentation for its container images (the one outside read this plan makes besides the images themselves): the current release, its images' digests, its required settings. Write the release and digests to `$S/authentik.txt`.
- [x] **Step 196** [S][LIVE] ~30m: One container `authentik-test` in project `unheaded` (a 26.04 image, 4 GiB memory limit, 2 CPUs, no proxy device to the LAN, reachable from west on lxdbr0 only); inside it Authentik's server, worker, PostgreSQL and Redis from the pinned digests, with a generated secret key and admin password kept in `$S/authentik.env` (0600, never printed). TLS: a certificate for its lxdbr0 name from the deployment CA (`scripts/gen-dev-certs.sh` pattern), so `pinned_ca` and `allow_private: true` are exercised.
- [x] **Step 197** [V] ~5m: its discovery document answers from west over https with the CA; nothing listens on west's LAN address for it (`ss -ltnp | grep -c <its port>` on the LAN address → 0).
- [x] **Step 198** [LIVE] ~30m: Through Authentik's own API (with the admin token from `$S/authentik.env`): an OIDC application for the issuer (redirect URI = the issuer's `/federation/authentik/callback`), two groups, three people (one in an admitted group mapped to `operator`, one in none, one to be removed), and a SCIM provider pointing at `/scim/v2/authentik/`.
- [x] **Step 199** [S][LIVE] ~20m: The Kingdom's side, behind a silence and with backups: apply this plan's two migrations with `batch-apply.sh` (scratch manifest without 063, dry run first, exactly the two files); `IDENTITY_WELL_PASSWORD` made unseen and set; `/etc/unheaded/auth/providers.yaml` with the one entry (0600 root; `jit: true`, the admitted group, the mapping, `scim.enabled: true`); `clients.yaml` for one front; the issuer and that one front rebuilt from develop with rollback tags and `AUTH_BFF_FLOW=code` for that front only. Each change names its undo in `$S/authentik-undo.txt` as it is made.
- [x] **Step 200** [B][V] ~20m: The table, driven with curl and a cookie jar (Authentik's login form is posted by the script; no browser): the admitted person signs in and is created with `operator`; the person in no group is refused; a wrong `issuer` in our providers file (one character) refuses everyone; SCIM creates the third person, a PATCH `active:false` from Authentik ends their session at the front within a minute; Authentik's back-channel logout ends a session; the caps hold with `max_new_per_hour: 1`. Results to `$S/authentik-results.txt`.
- [x] **Step 201** [D] ~40m: A row fails → capture the exchange (status codes and our audit lines; never a token), write a recorded test from it in the package that should have caught it, fix on a branch `fix/federate-authentik`, suite and gates, merge by Phase 10's rule. Two rounds.
- [x] **Step 202** [S][LIVE] ~15m: Put the Kingdom back: that front to `password` mode (or keep `code` if Step 200 passed whole and nothing else changed for users: [DECIDE] RECOMMENDATION: back to `password`; switching fronts for real is Stevie's with S-KEY-GATE's drill), the providers file emptied of the test entry, the issuer restarted. The migrations stay (an empty schema).
- [x] **Step 203** [S][LIVE] ~5m: `lxc stop authentik-test --project unheaded && lxc delete authentik-test --project unheaded`, unless a file `$S/KEEP_AUTHENTIK` exists (Stevie's word).
- [x] **Step 204** [B][V] ~3m: Ten minutes later: no failed unit, containers healthy, only the standing alerts; `well-migrate status` pending as before plus nothing.
- [x] **Step 205** [W][C] ~15m: `wiki/Identity-Providers.md`: "Tried against Authentik <release> on west, <date>" with the results table and the settings that mattered. Commit.
- [x] **Step 206** [V]: **PHASE 11 EXIT GATE**: Step 204 holds; `$S/authentik-undo.txt` has no undone line left.

## PHASE 12: STEVIE'S PROVIDERS AND THE HAND-OFF (Steps 207-214)

Steps 208 to 211 are Stevie's: each needs an account and an app registration in his name, and sends traffic to a company's servers.

- [x] **Step 207** [W] ~20m: `/home/govan/tmp/next.md`, a new first section: what is merged, the review's verdict, Authentik's results, what is `[STUCK]`, the five decisions for his review, unsigned commits, and the checklist below.
- [ ] **Step 208** [STEVIE]: Google: a project and an OAuth client (Web), redirect URI `https://<issuer name>/federation/google/callback`; the Workspace domain for `admit.tenants` (`hd`), or public mode for personal accounts (Google caps an unverified consent screen at 100 users).
- [ ] **Step 209** [STEVIE]: Microsoft Entra: an app registration, the tenant ID for the issuer URL and `admit.tenants` (`tid`); for SCIM, an enterprise application with provisioning pointed at `/scim/v2/entra/` and a token from `unheaded-auth scim token rotate entra`.
- [ ] **Step 210** [STEVIE]: Facebook: a Meta app with Facebook Login, test users first; confirm Meta's current issuer and JWKS addresses against the preset before the first login.
- [ ] **Step 211** [STEVIE]: GitHub, Discord: an OAuth app each; X only if its free access covers `/2/users/me`. All three: public mode only.
- [x] **Step 212** [W] ~5m: The series file: plan 4's State. A Stuck Report at the end of this file if needed.
- [x] **Step 213** [C] ~2m: Commit.
- [x] **Step 214** [V]: **PLAN EXIT**: `git -C /home/govan/tmp/unheaded status --short` shows only `?? demos/doom/`.

### Post-execution Definition of Done
Every step checked, `[STUCK]`, `[BLOCKED]` or `[STEVIE]`; `go.mod` unchanged; every mutant list red only; no secret printed; federation off as shipped (no providers file, no clients file, `AUTH_BFF_FLOW` unset); nothing pushed.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A1. A crasher or an accepted forgery from a fuzzer.** A real bug. Keep the input, write the unit test, fix, commit both.
**A2. A green mutant.** Write the test that needs the check; if none can, the check is dead: remove it.
**A3. The fake and a real provider disagree (Phase 11 or 12).** The real one wins. Record the exchange without secrets as a test vector, fix the code and the fake.
**A4. Nobody can log in after a live step.** Local password login at the issuer's JSON path is untouched by this plan; `AUTH_BFF_FLOW=password` (or unset) on the fronts and an empty providers file restore yesterday. The break-glass admin is local, with a password and a key.
**A5. The Well is down.** Known federated users log in from the one-hour cache; nothing is created or changed; SCIM answers 503.
**A6. Context or usage runs out.** Commit verified work, write the step reached in `$S/progress.txt` and `next.md`.

## APPENDIX B: ADR-158's ATTACKS AND THE TEST THAT CLOSES EACH

| Attack | Test (step) |
|---|---|
| Someone adds a provider of their own | providers only from the file: 84; no request field names one: 67 |
| A look-alike issuer | 54, 65 (`iss` byte for byte) |
| Mix-up between providers | 59, 93 |
| Forged ID token (`none`, HS256 with the public key, key confusion) | 54, 65 |
| JWKS flood | 53 (random `kid`), 65 |
| DNS or TLS tampering | 56 (https only, pinned CA), 67 |
| SSRF through discovery | 67 |
| Strangers creating accounts | 101, 107 |
| OAuth-only used for more than a demo read | 146, 149 |
| Public sign-in against a real Kingdom or for more than read | 139, 149 |
| Account flood through a real tenant | 101, 104 |
| `/authorize` flood | 17 (bounded code table), 60 (bounded state table), 28 |
| SCIM flood | 122 |
| Linking by e-mail (nOAuth) | 109 |
| A federated name equal to a local one | 92 |
| Login CSRF | 17, 39, 44 |
| A stolen code | 17, 29 (PKCE) |
| Open redirect after login | 39, 43 |
| Privilege through group renames | 101 (IDs only), 107 |
| `admin` through a group | 87, 94 |
| Upstream removal not reaching us | 101 (roles re-read), 122 (SCIM revoke), 159 |
| A stolen SCIM token | 122 (per provider, hashed, allowlist), 130 |
| Filter injection | 118, 128 |
| Reaching other providers' users | 122, 128 |
| Mass deletion | 122 (disable, pause) |

## APPENDIX C: VERIFICATION BLOCKS

**COMMIT**: message in `$S/msg.txt` (file-writing tool), files added by name: `git commit -q -S -F $S/msg.txt 2>/dev/null || git commit -q --no-gpg-sign -F $S/msg.txt; git log -1 --format='%h %G? %s'`

**V-SUITE**: `cd $D && go build ./... && go vet ./... 2>&1 | tail -3; go test -race -count=1 ./... > $S/suite.$TAG.log 2>&1; echo "ok $(grep -c '^ok' $S/suite.$TAG.log) FAIL $(grep -c '^FAIL' $S/suite.$TAG.log)"; grep -E '^(FAIL|--- FAIL|panic:)' $S/suite.$TAG.log | head -20`

**V-GATES**: `cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/ci-local.sh > $S/ci.$TAG.log 2>&1; tail -45 $S/ci.$TAG.log | grep -E 'PASS|FAIL|SKIP|passed|failed'; git checkout -q -- sbom/ 2>/dev/null; PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --quick > $S/gates.$TAG.log 2>&1; tail -12 $S/gates.$TAG.log`

## APPENDIX D: THE REVIEWER'S BRIEF (Step 181)

> You are reviewing code you did not write. Repository `/home/govan/tmp/wt/federate`, branch `feat/federate` at `<tip>`. Read `docs/adr/ADR-158-sign-in-with-the-adopters-identity-provider.md`, above all "Attacks and how each is closed", and Appendix B of `docs/battle-plans/S-FEDERATE-battle-plan.md`; then `git diff develop...HEAD`. Change nothing in the tree.
>
> For every row of the ADR's four attack tables, try the attack against the code using `pkg/oidcrp/fakeidp` and say whether it worked. Then try what the tables do not list: become `admin` or `operator` as a federated, public or OAuth-only user by any path; create an account past a cap by racing; make the issuer fetch a URL you chose; read or disable another provider's users through SCIM; get a code, token, secret or SCIM token into a log line; redirect a browser off a front after login; redeem a code without the verifier or as another client; make any parser here panic or allocate without bound. Weaken each check in `pkg/oidcrp/jwt.go` in a copy (`go test -overlay`) and see whether a test goes red.
>
> Write `/home/govan/.local/state/unheaded/federate/federate-review.md`: method in five lines; a table `id | severity | file:line | what an attacker does | fix`; which attack rows hold; a last line exactly `VERDICT: ready` or `VERDICT: not ready`. No praise, no summary of the code.

## APPENDIX E: QUICK REFERENCE

| Thing | Value |
|---|---|
| Host files | `/etc/unheaded/auth/providers.yaml`, `/etc/unheaded/auth/clients.yaml` (root 0600) |
| Keys | `AUTH_PROVIDERS_FILE`, `AUTH_CLIENTS_FILE`, `AUTH_FED_STATE_TTL`, `AUTH_BFF_FLOW`, `AUTH_BFF_REDIRECT_URI`, `IDENTITY_WELL_PASSWORD` |
| Issuer routes added | `/authorize`, `/token`, `/federation/<id>/{start,callback,backchannel-logout}`, `/scim/v2/<id>/{Users,Groups,ServiceProviderConfig,Schemas}` |
| Allowed ID-token algorithms | RS256, PS256, ES256, EdDSA; never `none` or HS* |
| Identity | (`iss`, `sub`) for OIDC; (provider, numeric id) for OAuth-only; Kingdom name `<provider>:<subject>` |
| Caps (defaults) | 20 new an hour and 500 per provider; 1000 public in all; SCIM 10 requests a second, 1 MiB, 20 disables an hour |

---

*S-FEDERATE Battle Plan, forged 2026-12-10*
*13 Phases. 214 Steps. People bring the account they already have; the Kingdom still trusts one issuer.*

## Amendments at execution (2026-12-11)

Phases 0 to 10 ran; merged `4dbdc153`. Record: `~/.local/state/unheaded/federate/progress.txt`. What differed from the steps above:
- Step 10: the baseline was the morning's whole-suite run (238 ok, 0 FAIL), as no Go file had changed since.
- Step 18: the WebAuthn helpers were copied into `cmd/unheaded-auth/static/login.js`, with a test holding the copy equal to `pkg/bff/static/auth.js`, instead of moved (moving would have changed every front's pages).
- Steps 46, 95, 110 and 152: the end-to-end tests live in `cmd/unheaded-auth/federate_e2e_test.go`; `tests/e2e` cannot import the issuer, a main package.
- Phase 3: the code was written before its tests; 11 mutants (and the review's 41) show the tests bite.
- Phase 4: a federated admin's keys are in `identity.user_keys` (added to 069), enrolled with a host code (`fed user enrol-code`). The callback's own provider comparison was dead (pkg/oidcrp's mix-up check covers it) and was removed (A2).
- Phase 6: sessions end through migration 070's function, not `app_auth`. SCIM's `externalId` is the person; Entra's `oid` is not read. The constant-time mutant and the SQL-injection mutant were run by hand: an overlay reaches neither a source test nor the Well.
- Phase 7: `kind: x` is refused until X's access is confirmed; OAuth-only kinds load only as public providers. The DPIA got a dated section 3 (R9, R10), its earlier text untouched.
- Phase 10: the review (0 critical, 0 high, 4 medium, 9 low) and its fixes are in `~/.local/state/unheaded/federate/federate-review.md` and `federate-review-fixes.md`; F6 is open (accounts keyed by provider id, not `iss`). *2026-12-22: F6 closed on `chore/rc2-federate` (Stevie: fix it, key accounts by issuer and subject): the row keeps its issuer (migration 073), another issuer's login, SCIM call or back-channel logout is refused, rows without one are bound at their next login; ADR-158's note of the same date has the rule.* A flaky test outside this plan (`pkg/hoprules` TestKeyBytesAreInNoDump, 3 in 500) was fixed on the way.

## Amendments at execution (2026-12-14, Phase 11)

Phase 11 ran against Authentik 2026.11.0; the fix it led to merged `c357475db`. Record: `~/.local/state/unheaded/federate/progress.txt`, results `authentik-results.txt`. What differed from the steps above:
- Step 196: the container is in LXD project `default` (project `unheaded` is restricted and refuses the nesting Docker needs). Authentik 2026.11 has no Redis. Its issuer proxy device cannot start with the container (it listens on `docker0`): it is added after Docker is up.
- Step 197: Authentik serves the deployment CA's certificate only when asked by name, so the provider is `https://authentik-test:9443/...`, resolved by `extra_hosts` in the issuer, not a bare address.
- Step 198: a scope mapping that sends group IDs replaces Authentik's `profile` mapping (it sends names); the provider needs `grant_types` listed when made through the API. People are limited for SCIM by binding the application to a group.
- Step 199: three migrations, not two (068, 069 and 070, the last added in Phase 6). Compose had no wiring for the issuer's login to the Well: the test used an override file outside the repository, and the wiring is now in `docker-compose.yml`. In compose the providers and clients files live in `configs/auth` (the issuer's `/etc/unheaded/auth`), owned by uid 16735.
- Step 200: every row of the table passed. One row outside it failed: a person made at first login could not be removed by SCIM.
- Step 201: that row, fixed on `fix/federate-authentik` (`Store.Adopt`; a recorded test from Authentik's body; six mutants; the Well store on PostgreSQL), rebuilt from the branch and retested live before the merge. One round.
- Step 202: [DECIDE] taken further than the recommendation: the issuer and the board went back to the images they ran before the test, not develop's. Develop's issuer has ADR-157's key gate on by default, and an admin with no key would get a token with no role before Stevie's drill. The test people and the provider's SCIM state were deleted from `identity` as superuser (accounts are keyed by provider id, review F6, so a later provider named `authentik` must not inherit them); events stay.
- Step 203: the container, its certificate and its secrets are deleted.
- Open for Stevie (next.md, 2026-12-14): SCIM groups cannot be adopted by a provider that creates them (A1); SCIM creates ignore `admit` (A2).
