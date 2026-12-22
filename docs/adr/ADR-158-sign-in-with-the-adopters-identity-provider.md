<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-158: Sign in with the adopter's own identity provider (OIDC), accounts on first login, and SCIM provisioning

**Status:** Accepted 2026-12-08: Stevie ruled Q1-Q7 and added public sign-in for a demo (see Rulings and section 2a). No plan, no branch, no code yet; it is built when Stevie schedules it. 2026-12-11: its plan is S-FEDERATE (plan 4 of `docs/battle-plans/SPRINT-SERIES-2026-12-10.md`). 2026-12-11 (later): built on `feat/federate`, every step proven against a fake provider that misbehaves on purpose; see "Built" at the end. Not yet tried against a real provider. 2026-12-22: merged into develop (`4dbdc1533`, `c357475db`), off as shipped.
**Date:** 2026-12-07

**Related:**
- ADR-103: the issuer, service tokens and verifying tokens by JWKS.
- ADR-114: user authentication for every web page, and sessions in the Well.
- ADR-139: RBAC behind the login.
- ADR-157: a security key for admins.
- `wiki/Service-Auth.md`: "Another OIDC provider would need an authorization-code flow in `pkg/bff`, which is not built".

## The ask (Stevie, 2026-12-07)

On how SCIM, SAML and OIDC compare, and which standard is easiest for adopters, Stevie said:

> "We can hold off on saml, but write up adr implementing 1,2, and 3. Note potential attacks and hardening like ensuring no one can spoof a provider and flood us with users or whatever"

The three items:
1. Log in with the adopter's own OIDC provider: Google Workspace, Microsoft Entra, Okta, Keycloak, Authentik and so on.
2. Create an account on its first login (just-in-time provisioning), with roles mapped from the provider's groups.
3. SCIM 2.0, so the provider can create, update and, above all, remove accounts.

SAML is out of scope. It would be a later ADR, and only if an adopter needs it.

## Where things stand

- **The issuer** is `cmd/unheaded-auth`, port 19020. It:
  - knows local users only, from a JSON file of argon2id hashes, with roles from a fixed set;
  - signs EdDSA tokens with a 15-minute lifetime and a `roles` claim;
  - serves discovery and JWKS;
  - locks out by failures per pair (10) and per source (25).
- **The fronts** are dashboard-backend, kanban-app, wiki-server and Tyrin, through `pkg/bff`. Each POSTs a username and password to the issuer's `/login` and keeps the token on the server. Their failure budgets sum under the issuer's lock (develop `788027f0`).
- **The services** verify user tokens by the issuer's JWKS (`pkg/auth`, `AUTH_OIDC_ISSUER_URL`). They trust exactly one issuer.

## Decision (proposed)

### Where federation happens: at the issuer, never in each front (Q1)

The issuer becomes a **relying party** of the adopter's provider and stays the **only issuer the Kingdom's services trust**.

Each front sends a browser that chooses "Sign in with <provider>" to the issuer. The issuer runs the upstream flow, maps the person to a Kingdom user, and issues its usual Kingdom token. Services, RBAC and token lifetimes do not change. Upstream trust, role mapping, account creation and SCIM sit in one audited place instead of four.

To make that work, the issuer also becomes an OIDC provider to the fronts:
- an **authorization-code flow with PKCE** from front to issuer (`/authorize`, `/token`);
- `pkg/bff` gains that flow;
- password login keeps working through the same page.

### 1. Login with the adopter's provider

- **Providers come from host configuration only:** `/etc/unheaded/auth/providers.yaml`, root 0600, one entry per provider. An entry holds:
  - `id`;
  - `issuer` (exact);
  - `client_id`;
  - client authentication: `private_key_jwt` preferred, or a secret read from a file, never inline;
  - `scopes`;
  - the admission policy (section 2);
  - the role mapping.

  Nothing a request carries can name, add or change a provider. A provider is added by an operator at the host, or not at all.
- **The flow** is authorization code with **PKCE (S256), always**, even for confidential clients, plus `state` and `nonce`:
  - `state` is random, single-use, expires in 10 minutes, and is bound to the browser: the issuer keeps its hash under an HttpOnly cookie.
  - `nonce` must come back in the ID token.
  - The `redirect_uri` is fixed in configuration and matched exactly.
- **The ID token is checked before anything is believed:**
  - signature, by a key from the provider's JWKS;
  - `alg` from an allowlist (RS256, PS256, ES256, EdDSA). `none` and every HS* algorithm are refused;
  - `iss` equal to the configured issuer, byte for byte;
  - `aud` containing our `client_id`, and `azp` equal to it when `aud` has several entries;
  - `exp`, `iat` and `nbf` within 2 minutes of skew;
  - `nonce`;
  - the token at most 8 KiB;
  - `at_hash`, if present.
- **The person is the pair (`iss`, `sub`), never an e-mail address or a username.**
  - A federated user's Kingdom name is namespaced (`<provider id>:<sub>`), so it can never become a local user's name.
  - A display name and e-mail are kept for display only.

### 2. An account on first login (just-in-time), roles from groups

**Off by default per provider:** `jit: false`. With it off, only an account an admin or SCIM created can log in.

When it is on, an account is created only if **every** condition of the provider's `admit` policy holds. These checks protect the Kingdom from a stranger who can merely log in somewhere:
- **For a multi-tenant provider**, an allowlist of tenants. Required for Google (`hd`, the Workspace domain) and for Entra (`tid`, the tenant ID; the `common` and `organizations` endpoints are refused unless `tid` is pinned). Without it, any Google or Microsoft account in the world could create an account.
- **Optionally**, an allowlist of group IDs the person must belong to.
- **E-mail is never a test of who someone is.** If a domain allowlist on e-mail is used at all, it requires `email_verified: true` from a provider that verifies e-mail, and it is never the only test.

**Roles:**
- They come from an explicit table of the provider's **group IDs** (not group names, which can be renamed in some providers) to Kingdom roles. An unknown group grants nothing.
- They are re-read at every login, so removing someone from a group upstream takes the role away at their next login.
- A new account with no mapped role gets **none** by default (Q2): it can log in and see that it is waiting, and nothing else, until an admin grants a role. A per-provider `default_role` changes that for an adopter who wants it; it can never be `admin`.
- **`admin` is never granted by a mapping alone:** the role is held by the mapping and also needs the security key of ADR-157.

### 2a. Public sign-in, for a sandboxed demo (off by default)

Stevie, 2026-12-08: a sandboxed public demo should let anyone sign in with an account they already have (Google, Facebook, Microsoft and others) and get read access. Section 2's tenant allowlist exists precisely to refuse that, so public sign-in is its own mode, opt-in twice, with a ceiling on what it can grant.

**Turning it on:**
- `public_signin: true` at the top of `providers.yaml`, and `admit.public: true` on each provider that may admit anyone. Either alone does nothing.
- The issuer logs a warning at start and every hour while it is on, and exports `unheaded_auth_public_signin 1`.
- It is meant for a Kingdom that holds demo data only. Code cannot tell a demo from a real Kingdom, so the wiki page and the start-up warning say it plainly: never on a Kingdom with real data.

**What it can grant:**
- Only `public.role`, at most `observer`. The issuer refuses to start if a public provider's `public.role`, `default_role` or any group mapping names `operator` or `admin`.
- Before the first public opening, the observer view of the demo Kingdom is reviewed for anything that should not be shown to strangers (addresses, hostnames, log lines). That review is a DPIA row, not a code check.

**What it keeps (data minimisation):**
- Scopes `openid` and, for a display name, `profile`. No e-mail is requested.
- Stored: (`iss`, `sub`), display name, created and last-login times. Nothing else.
- A public account idle for `public.expire_after` (default 30 days) is deleted with its sessions. The audit trail keeps a hash of `sub`, not the name.
- The demo's sign-in page links a privacy notice at `demo.unheaded.org` (the providers require one too).

**Floods:** the caps of section 2 apply per provider (20 new an hour, 500 in all), plus `public.max_users_total` across all public providers (default 1000). Past a cap, sign-in shows "the demo is full" instead of an error. Raising the caps for a larger demo is a config change, not a code change. Per-source rate limits on `/authorize` apply as on password login.

**Providers for public sign-in.** Each one's ID token goes through the checks of section 1 unchanged.

| Provider | Protocol | Notes |
|---|---|---|
| Google (personal accounts) | OIDC | `hd` absent for personal accounts; an unverified consent screen is capped at 100 users by Google, so public use needs Google's app verification |
| Microsoft (personal and work accounts) | OIDC (Entra `consumers` or `common`) | `common` is allowed only in public mode; identity stays (`iss`, `sub`) with `iss` built from the token's `tid` and checked against the template, never the `email` claim (nOAuth) |
| Facebook | OIDC code flow with PKCE (Meta's manual login flow) | No groups, so `public.role` only; Meta's app review needed beyond test users; issuer and JWKS verified at build time against Meta's current OIDC documents |
| Apple | OIDC | Client secret is an ES256 JWT signed with an Apple-issued key; name arrives on first sign-in only |
| LinkedIn | OIDC | |
| GitLab.com | OIDC | |
| GitHub, Discord, X | OAuth 2.0 only, no ID token | Through the OAuth-only adapter below, public mode only |

**OAuth-only providers (Stevie, 2026-12-08: "We may want GitHub, discord, and x if we can wire it in without too much extra work").** These three issue no signed ID token. One small adapter covers all three, because the flow is the same and only the URLs and field names differ:

- **The flow:** authorization code with PKCE (S256) and `state`, the same per-provider callback and cookie binding as section 1. GitHub has supported PKCE since 2025-07, and Discord and X document it too.
- **No signed token, so identity comes from one API call:**
  - After redeeming the code with the client secret (none of the three offers `private_key_jwt`), the issuer makes one GET to the provider's fixed user endpoint: GitHub `/user`, Discord `/users/@me`, X `/2/users/me`.
  - The endpoint comes from the provider file or a shipped preset, never from a response.
  - The reply is capped at 64 KiB and parsed strictly.
- **The person is the provider's numeric account ID**, which must be decimal digits: GitHub `id`, Discord `id`, X `data.id`. It is never the handle (`login`, `username`), which its owner can change and someone else can then take. The Kingdom name is `<provider id>:<number>`.
- **The access token is used once and dropped.** It is not stored, not logged and not refreshed (no `offline_access`). Scopes are the least that reads the ID: none on GitHub, `identify` on Discord, `users.read` (with what X requires beside it) on X.
- **A ceiling, because the evidence is weaker:** the claim rests on TLS to the provider's API, not on a signature anyone can check later.
  - An OAuth-only provider is allowed only with `admit.public: true`.
  - It grants at most `observer`, through `public.role` only: no groups, no `default_role` above observer, no SCIM.
  - The issuer refuses to start otherwise.
  - Audit events carry `assurance: oauth` (OIDC logins carry `assurance: oidc`), so the two kinds can be told apart.
- **Before X is switched on:** X needs a developer account and an approved app, and whether its free access covers `/2/users/me` was not confirmed. If it costs money, X stays off: Unheaded asks no adopter to pay for anything.

The extra work is one adapter (a user-endpoint client and three presets) on top of the flow that section 1 already builds. It gets the same misbehaving fake-provider tests: a handle in place of an ID, an oversized reply, a redirect off https, a replayed code.

### 3. SCIM 2.0 (RFC 7643, RFC 7644)

The issuer serves `/scim/v2/Users`, `/scim/v2/Groups`, `ServiceProviderConfig` and `Schemas`, **per provider** (`/scim/v2/<provider id>/...`). Each provider has its own SCIM credential and can touch only its own users.

**What it supports:**
- create, read, replace, `PATCH` of `active`, `displayName`, `emails` and group membership, and delete;
- `filter` with `eq` on `userName` and `externalId` only;
- pagination.

**What it does not support:** bulk operations, sorting, password change (federated users have no password here), and any attribute outside the schema.

**Removal disables, it does not erase.** `active: false` or a DELETE:
- disables the account;
- revokes its sessions at once (the ADR-114 session store in the Well);
- keeps its audit history.

**A group's membership maps to roles** through the same table as section 2, with the same `admin` rule.

## Storage

Federated users, their (`iss`, `sub`), status, roles and SCIM `externalId` are rows in the Well. That means a new schema `identity` in `unheaded_config`, with its own owner and login role (Q3). Writes need the Well: with the Well down, logins of existing federated users still work from a cache of the last hour, but no account is created or changed (no database, no writes).

Local users stay in the file. The break-glass admin stays local, so a Kingdom whose provider is down or hostile can still be administered (with a password and a security key).

## Attacks and how each is closed

### A spoofed or substituted provider

| Attack | Closed by |
|---|---|
| Someone adds a provider of their own | Providers only from root's file on the host; no API, no request field names one |
| A look-alike issuer in the token (`https://accounts.google.com.evil`) | `iss` compared byte for byte with the configured issuer; discovery's own `issuer` must equal it too |
| Mix-up: one provider's code or token replayed at another's callback | Per-provider callback and `state`; the authorization response's `iss` parameter (RFC 9207) checked when the provider sends it; the code is redeemed only at the provider that `state` names |
| Forged ID token (`alg: none`, HS256 with the public key as secret, key confusion) | `alg` allowlist, refused before key lookup; the key's type must match the `alg`; keys only from the provider's JWKS over https |
| A JWKS flood (random `kid`s force refetches) | JWKS cached; an unknown `kid` refetches at most once a minute per provider; at most 32 keys and 64 KiB per JWKS |
| DNS or TLS tampering on the way to the provider | https only, system roots plus an optional pinned CA per provider; no plain http, even on a LAN |
| SSRF through discovery | Discovery and JWKS URLs come from the provider file, never from a request; redirects off https are refused (`feedhttp`'s rules) |

### Floods

| Attack | Closed by |
|---|---|
| Strangers creating accounts (anyone with a Google account) | JIT off by default; on, it needs a tenant allowlist (`hd`/`tid`), optionally groups; e-mail never decides alone |
| An OAuth-only provider (no signed token) used for more than a demo read | Public mode only, `observer` at most, no SCIM, `assurance: oauth` in audit; identity by numeric account ID, never a handle |
| Public sign-in (section 2a) turned against a real Kingdom, or used to gain more than read | Opt-in twice, warned hourly; the issuer refuses to start if a public provider can grant more than `observer`; a total cap across public providers; idle accounts deleted |
| A flood of accounts through a real but compromised tenant, or a misconfigured policy | A cap on new accounts per provider per hour (default 20) and in total (default 500), refusing past either; an alert when a provider creates more than 5 in an hour; new accounts have no role until granted (Q2) |
| A flood of logins started (`/authorize` hit to fill state storage) | `state` lives only in the browser's cookie and a bounded server table (10,000, oldest evicted, 10 minutes); per-client rate limits as on password login |
| A SCIM flood | Per-provider SCIM token; requests 1 MiB at most; 10 requests a second per provider; the same creation caps as JIT; bulk not supported |

### Taking over an account

| Attack | Closed by |
|---|---|
| Account linking by e-mail ("nOAuth": an Entra user sets an `email` they do not own) | Identity is (`iss`, `sub`) only; e-mail is never a key, never a link between accounts |
| A federated name colliding with a local user (`admin`) | Federated names are namespaced; local names cannot contain `:` |
| Login CSRF (the victim is logged in as the attacker) | `state` bound to the browser by cookie, single use |
| A stolen code | PKCE S256: the code is useless without the verifier, which never leaves the issuer |
| An open redirect after login | The return path must be a relative path on the same front, checked against a pattern; anything else lands on `/` |
| Privilege through group renames | Mappings name group IDs, not names |
| `admin` through a group | Never by a mapping alone; ADR-157's key on top |
| Upstream removal not reaching us | Roles re-read at each login; SCIM `active: false` revokes sessions at once; tokens live 15 minutes |

### SCIM

| Attack | Closed by |
|---|---|
| A stolen SCIM token | Per provider, 256 bits, kept as a SHA-256 hash, rotated by a host command; optionally limited to the provider's addresses (Q4); every call audited |
| Filter injection | Filters parsed into a fixed small grammar (`eq` on two attributes), never concatenated into SQL; parameterized queries only |
| Reaching other providers' users or local users | Every query scoped to the token's provider; local users are not in SCIM at all |
| Mass deletion | Deletion disables and is reversible; more than 20 disables an hour from one provider pauses that provider's SCIM writes and raises an alert, until an admin resumes it |

### Everything else

- **Secrets:** client secrets live only in files under `/etc/unheaded/auth/` (0600), and `private_key_jwt` is preferred so no shared secret exists at all. No token, code, secret or SCIM credential is ever logged; logs carry the provider, `sub` and a hash.
- **Availability:** a provider being down costs only its own users; local break-glass login keeps working.
- **Audit:** every login, account creation, role change, SCIM call and refusal is an `audit.*` event with provider, `sub`, source and reason.

## Config keys (none hard-coded)

| Key | Default |
|---|---|
| per provider: `jit` | false |
| per provider: `default_role` | none (never `admin`) |
| `public_signin` (top of `providers.yaml`) | false |
| per provider: `admit.public` | false |
| per provider: `public.role` | none; at most `observer` |
| per provider: `public.expire_after` | 30d |
| `public.max_users_total` | 1000 |
| per provider: `admit.tenants` | required for Google and Entra |
| per provider: `admit.groups` | none |
| per provider: `roles` (group ID to role) | none |
| per provider: `max_new_per_hour`, `max_users` | 20, 500 |
| per provider: `scim.enabled` | false |
| per provider: `scim.allow_from` | none (Q4) |
| per provider: `scim.max_disables_per_hour` | 20 |
| `AUTH_FED_STATE_TTL` | 10m |

## Build order, after the rulings

1. The issuer as an OIDC provider to the fronts (`/authorize`, `/token`, PKCE), and `pkg/bff` on that flow, with password login unchanged.
2. Upstream login: providers file, discovery, ID-token checks, the `identity` schema. No JIT yet: users created by an admin command.
3. JIT with the admission policy, caps and role mapping.
4. SCIM.
5. Public sign-in (section 2a), then the OAuth-only adapter for GitHub, Discord and X.

Each step is tested against a local fake provider that misbehaves on purpose: wrong `iss`, `alg: none`, a replayed code, a flood of `kid`s. Each is then tried live against one real provider (Q5).

## Rulings (Stevie, 2026-12-08)

- **Q1:** federate at the issuer.
- **Q2:** no role by default, with config to change it (`default_role`, and public sign-in in section 2a). Stevie: a sandboxed public demo would let people sign in with Google or similar and get read access; "we are a long way from that kind of thing but it should be kept in mind".
- **Q3:** a new `identity` schema in the Well.
- **Q4:** a per-provider bearer token plus an optional source-address allowlist.
- **Q5:** test against several providers, not one:
  - Google;
  - Microsoft Entra (Azure);
  - a self-hosted provider on west;
  - Facebook, which Stevie added for the demo, with "any others we can think of" (section 2a's table).

  The self-hosted one is Authentik in an LXD container, not Keycloak: Keycloak runs on the JVM, and the Kingdom runs no Java. Authentik is outside software for the test only, and stays out of the dependency baseline.
- **Q6:** 20 new accounts an hour and 500 per provider, as config keys.
- **Q7:** back-channel logout after SCIM.

## Questions (as asked)

- **Q1. Where federation happens.** Recommended: at the issuer, as above. The alternative, each front talking to the provider itself, means four times the code and four places to keep in step.
- **Q2. What a new account with no mapped role gets.** Recommended: no role (it waits for an admin). The alternative is `observer` (read only).
- **Q3. Where federated users live.** Recommended: a new `identity` schema in the Well. The alternative is the users file, which cannot take writes safely from JIT or SCIM.
- **Q4. How SCIM calls are authenticated.** Recommended: a per-provider bearer token plus an optional source-address allowlist. The alternative is mutual TLS, which cloud providers often cannot do.
- **Q5. The first provider to test against.** Options: Google Workspace, Microsoft Entra, or a self-hosted one (Keycloak or Authentik in an LXD container on west). A self-hosted provider can be driven into every failure; a cloud provider is what adopters run.
- **Q6. The default creation caps.** 20 an hour and 500 per provider: right for the adopters we have in mind?
- **Q7. Back-channel logout (OIDC Back-Channel Logout 1.0).** Ending Kingdom sessions when the person logs out at the provider. Now, or after SCIM? Recommended: after.

## Built (2026-12-11, S-FEDERATE Phases 0-9, branch `feat/federate`)

All five steps of the build order, standard library only (no module added), off as shipped (no clients file, no providers file, `AUTH_BFF_FLOW` unset):

| Build order | Where | Commits |
|---|---|---|
| 1. The issuer as a provider to the fronts | `cmd/unheaded-auth` (`/authorize`, `/token`, the login page), `pkg/bff` (`AUTH_BFF_FLOW=code`) | `e9fa7bd7`, `f05d8d81`, `b0a15d80`, `9c02fbfb` |
| 2. Upstream login, the `identity` schema | `pkg/oidcrp` (+ `fakeidp`), `pkg/identity`, migrations 068-070, `/federation/<id>/{start,callback}`, `fed user` commands | `8b9d7f23`, `8fddf16c`, `ea1cf37c`, `ea2db869`, `a8eebd29`, `c9e1810e`, `0fd34c1a` |
| 3. Accounts on first login | admission, caps under a row lock, group-ID mapping re-read at login | `26b16041` |
| 4. SCIM | `pkg/scim`, `/scim/v2/<id>/`, migration 070's revoke function | `68126d50`, `05fc90b2`, `d3e583ef`, `5c437da2` |
| 5. Public sign-in, OAuth-only | `public.go`, `pkg/oidcrp/oauthonly.go` | `d92fce64`, `6a46bd9c`, `c41d888b`, `c1810aea` |
| Q7. Back-channel logout | `/federation/<id>/backchannel-logout` | `7978d086` |
| Alerts | six rules, all to the digest | `3d22de7c` |

Every row of "Attacks and how each is closed" has a named test (the plan's Appendix B); 45 mutants across the code are red; 12 fuzz targets ran clean (60 to 120 s each).

**Decisions the plan made (for Stevie's review):** the front proves itself at `/token` with its service token, no client secret (Step 20); no issuer-side browser session (22); `AUTH_BFF_FLOW` switches a front, password stays the default (38); the Well driver is lib/pq as its neighbours (55); Authentik in one LXD container for the live test (172, Phase 11).

**Decisions taken while building:**
- A federated admin's security keys live in the Well (`identity.user_keys`), and enrolment takes a host code instead of a password (`unheaded-auth fed user enrol-code`).
- The issuer ends a federated person's sessions through one `SECURITY DEFINER` function (migration 070), not `app_auth`'s rights; a provider ends only its own people's.
- Idle public accounts are deleted through one owner-run function; the issuer has no `DELETE` on users.
- An Entra issuer on `common`, `organizations` or `consumers` is refused even in public mode: its tokens carry the person's tenant as `iss`, so nothing would match byte for byte.
- `kind: x` is refused until X's free access is confirmed to cover `/2/users/me`.
- SCIM's `externalId` is the person (it must equal the ID token's `sub`); Entra's `oid` is not read, so Entra's SCIM needs an attribute mapping (the wiki says how).
- A back-channel logout naming only `sid` is refused (sessions here are the person's).
- `pkg/auth` now surfaces `extra.assurance` (`oidc` or `oauth` only).

**Independent review (2026-12-11):** 0 critical, 0 high, 4 medium, 9 low. All four mediums fixed with tests: a login flood from one source evicting everyone's sign-in (now capped per source, refused when full), strangers using up a provider's SCIM budget (token checked first), a disabled person served from the hour's cache (the cache follows this process's writes), and a mapped admin without a key when `AUTH_MFA_ROLES` left admin out (a federated admin always needs the key). Lows fixed but one: **F6, open**: accounts are keyed by (provider id, `sub`) and the issuer is not stored, so re-pointing a provider id to another issuer would hand its accounts to whoever holds the same `sub` there. Do not change a provider's `issuer` while it has users.

**2026-12-22: F6 closed** (Stevie: fix it, key accounts by issuer and subject). The account's row keeps the issuer that vouched for it: `identity.users.issuer`, migration 073, a nullable column. It is set when the account is made (the verified `iss` of the ID token at a first login; the provider's configured issuer for an OAuth-only kind and for an account made over SCIM). A login whose provider id and `sub` match an account bound to another issuer is refused before anything is written, with a `refused` event (reason `issuer`), the counter's `issuer` result and an error line `auth.fed_issuer_mismatch`. SCIM does not see such an account and does not adopt it; a back-channel logout for it ends nobody's sessions. Nothing re-binds an account. Rows from before 073 and accounts made by `fed user add` have no issuer and are bound by their next login, in the statement that records the login (`Store.RecordLogin`, which replaced `Touch`): SQL cannot fill them, because a provider id's issuer is in the host's providers file. So an adopter who already has people lets each sign in once before ever changing a provider's `issuer`; federation is on nowhere yet, so no such row exists today. The lookup stays (provider id, `sub`) and the Kingdom name `<provider id>:<sub>`: a new issuer gets a new provider id (`wiki/Identity-Providers.md`, "Changing a provider's issuer"). Not built: a database trigger that refuses a change of a set issuer (only the store's one UPDATE writes the column), and a host command to re-bind an account. Tests: `TestMemStoreIssuer`, `TestIssuerHolds`, `TestCacheKeepsTheIssuer`, `TestFederatedAccountKeepsItsIssuer` and its neighbours in `cmd/unheaded-auth/issuer_binding_test.go`; against PostgreSQL `TestWellIssuer`, `TestWellIssuerLegacyRow` and section 5b of `scripts/well/test-identity.sh`.

**Not tried live:** any real provider. Phase 11 tries Authentik on west; Google, Entra, Facebook, GitHub and Discord are Stevie's (Phase 12).
