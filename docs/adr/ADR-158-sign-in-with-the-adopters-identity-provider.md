<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-158: Sign in with the adopter's own identity provider (OIDC), accounts on first login, and SCIM provisioning

**Status:** Proposed. No plan, no branch, no code. Questions Q1-Q7 are Stevie's.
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
- A new account with no mapped role gets **none** (Q2): it can log in and see that it is waiting, and nothing else, until an admin grants a role.
- **`admin` is never granted by a mapping alone:** the role is held by the mapping and also needs the security key of ADR-157.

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

Each step is tested against a local fake provider that misbehaves on purpose: wrong `iss`, `alg: none`, a replayed code, a flood of `kid`s. Each is then tried live against one real provider (Q5).

## Questions (Stevie)

- **Q1. Where federation happens.** Recommended: at the issuer, as above. The alternative, each front talking to the provider itself, means four times the code and four places to keep in step.
- **Q2. What a new account with no mapped role gets.** Recommended: no role (it waits for an admin). The alternative is `observer` (read only).
- **Q3. Where federated users live.** Recommended: a new `identity` schema in the Well. The alternative is the users file, which cannot take writes safely from JIT or SCIM.
- **Q4. How SCIM calls are authenticated.** Recommended: a per-provider bearer token plus an optional source-address allowlist. The alternative is mutual TLS, which cloud providers often cannot do.
- **Q5. The first provider to test against.** Options: Google Workspace, Microsoft Entra, or a self-hosted one (Keycloak or Authentik in an LXD container on west). A self-hosted provider can be driven into every failure; a cloud provider is what adopters run.
- **Q6. The default creation caps.** 20 an hour and 500 per provider: right for the adopters we have in mind?
- **Q7. Back-channel logout (OIDC Back-Channel Logout 1.0).** Ending Kingdom sessions when the person logs out at the provider. Now, or after SCIM? Recommended: after.
