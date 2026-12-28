# Identity providers: sign in with your own accounts

*Draft, S-FEDERATE (ADR-158). Off as shipped: nothing changes until a host writes the providers file.*

People can sign in to the Kingdom with an account they already have at your identity provider (any OpenID Connect provider: Okta, Authentik, Keycloak, Google Workspace, Microsoft Entra, ...). The built-in issuer (`unheaded-auth`, [[Service-Auth|Service-Auth]]) stays the only issuer the Kingdom's services trust: it signs the person in with your provider, then issues its own short token, as for a password login. This follows NIST 800-207 Zero Trust: every request is authenticated, and the provider never decides on its own what a person may do here.

## What you need first

- The issuer as a provider to the fronts: `AUTH_CLIENTS_FILE` (the fronts in code mode, `AUTH_BFF_FLOW=code`). A provider login always happens inside a front's login. See [[Service-Auth|Service-Auth]].
- The schema `identity` in the Well (migrations 068 to 070 and 073) and the issuer's password for it, `IDENTITY_WELL_PASSWORD` (set with `scripts/well/set-role-passwords.sh`). In the compose stack the issuer takes it from `.env`, and the providers and clients files live beside the users file in `configs/auth/` (the issuer's `/etc/unheaded/auth`), owned by uid 16735, mode 0600.
- At your provider: an application (client) whose redirect URI is `https://<issuer>/federation/<id>/callback`, exactly.

## The providers file

`AUTH_PROVIDERS_FILE`, default `/etc/unheaded/auth/providers.yaml`, owned by root, mode 0600 (the issuer refuses to start when group or others can read it). Strict YAML: an unknown key refuses the start. Nothing a request carries can name, add or change a provider.

```yaml
providers:
  # A provider with private_key_jwt (preferred: no shared secret exists).
  - id: acme                      # lowercase, digits, - and _; never "local"
    label: Acme                   # the button: "Sign in with Acme"
    issuer: https://acme.okta.example
    client_id: 0oa1example
    private_key_file: /etc/unheaded/auth/acme-client.key   # PKCS#8, P-256 or Ed25519, 0600
    client_key_id: kingdom-1       # optional kid of that key
    scopes: [profile, email, groups]

  # A self-hosted provider on the LAN, with a client secret from a file.
  - id: authentik
    issuer: https://authentik.lan.example/application/o/kingdom/
    client_id: kingdom
    client_secret_file: /etc/unheaded/auth/authentik.secret   # 0600; never inline
    pinned_ca: /etc/unheaded/auth/lan-ca.pem                   # trusted beside the system roots
    allow_private: true                                        # the provider is at a private address
```

| Key | Meaning |
|---|---|
| `issuer` | https, compared byte for byte with the discovery document and every ID token |
| `client_secret_file` / `private_key_file` | exactly one; read at start |
| `redirect_uri` | optional; if given it must be the issuer's own `/federation/<id>/callback` |
| `pinned_ca` | PEM certificates trusted beside the system roots for this provider only |
| `allow_private` | admit a loopback, private or link-local address (refused otherwise, at connect time) |
| `scopes` | requested after `openid`; default `profile email` |

Microsoft Entra: the issuer names your tenant, `https://login.microsoftonline.com/<tenant id>/v2.0`. The `common`, `organizations` and `consumers` endpoints are refused: their tokens carry the person's own tenant as `iss`, so nothing could ever match.

At start the issuer fetches each provider's discovery document in the background. A provider that does not answer has no button on the page and is tried again each minute; the other providers and local login keep working (`unheaded_auth_fed_provider_up{provider}`).

## Accounts on first login (off by default)

With `jit: false` (the default) only a person an administrator added can sign in. With `jit: true` a person the Kingdom does not know yet gets an account at their first login, **only if every condition of the provider's `admit` block holds**:

| Key | The person must |
|---|---|
| `admit.tenants` | come from a listed tenant: Google's `hd` (the Workspace domain) or Entra's `tid` (the tenant ID). **Required for Google and Entra**: without it any Google or Microsoft account in the world would qualify, and the issuer refuses to start |
| `admit.groups` | be in at least one listed group, by group **ID** |
| `admit.email_domains` | have an e-mail at a listed domain **that the provider says it verified** (`email_verified: true`); exact domain, no subdomains. Never the only test: the issuer refuses a block with only this |

```yaml
providers:
  - id: corp
    label: Corp (Entra)
    issuer: https://login.microsoftonline.com/11111111-2222-3333-4444-555555555555/v2.0
    client_id: 9f8e7d6c-...
    private_key_file: /etc/unheaded/auth/corp-client.key
    jit: true
    admit:
      tenants: [11111111-2222-3333-4444-555555555555]
      groups: [aaaaaaaa-0000-0000-0000-000000000001]     # "Kingdom users"
    roles:
      aaaaaaaa-0000-0000-0000-000000000002: operator   # "Kingdom operators"
      aaaaaaaa-0000-0000-0000-000000000003: admin      # still needs a security key
    default_role: viewer         # when no group maps; never admin; omit for none
    max_new_per_hour: 20
    max_users: 500

  - id: google
    issuer: https://accounts.google.com
    client_id: 1234-example.apps.googleusercontent.com
    client_secret_file: /etc/unheaded/auth/google.secret
    jit: true
    admit:
      tenants: [example.org]     # the Workspace domain (hd); personal accounts have none
```

**Roles** come from the `roles` table: a group **ID** (never a name, which can be renamed) to a Kingdom role; an unknown group grants nothing. They are read again at every login, so taking someone out of a group upstream takes the role away at their next login. A person with no mapped group gets `default_role`, or no role at all: they can sign in and see that they are waiting, nothing else, until an administrator grants one (`fed user roles`). `admin` from a mapping still needs the security key. A provider without a `roles` table leaves roles to the administrator.

**Caps:** at most `max_new_per_hour` (default 20) new accounts per provider in any hour, and `max_users` (default 500) in all, counted in the Well under the provider's own lock, so two issuers behind one Well share them. An account stamped later than the Well's clock (made while that clock was ahead) counts against no hour. Past either cap the page says the sign-in is not accepting new accounts; people who already have an account keep signing in. Counters: `unheaded_auth_fed_accounts_created_total{provider}`, `unheaded_auth_fed_accounts_refused_total{provider,reason}` (tenant, groups, email, cap_hour, cap_total).

**E-mail never links two accounts.** The same e-mail at two providers is two people, and an e-mail equal to a local user's name is only an e-mail (nOAuth is closed by keying on the provider's `sub`).

## Who may sign in

A person is the pair (provider, subject), the provider's `sub` claim, at the issuer that vouched for them: never an e-mail address or a username. The account keeps that issuer (the verified `iss` of the ID token; the Well's `identity.users.issuer`, migration 073), and a login whose provider id and `sub` match an account but whose issuer is another is refused ([Changing a provider's issuer](#changing-a-providers-issuer)). Their Kingdom name is `<provider>:<subject>`, which no local name can be (local names never contain `:`). The display name and e-mail are kept for display only.

```sh
# On the host, as a user who can read IDENTITY_WELL_PASSWORD:
unheaded-auth fed user add acme 00u1a2b3c4 --roles operator --display "Jo Doe"
unheaded-auth fed user list [acme]
unheaded-auth fed user roles acme:00u1a2b3c4 viewer,operator     # or none
unheaded-auth fed user disable acme:00u1a2b3c4                  # enable to undo
unheaded-auth fed user enrol-code acme:00u1a2b3c4               # for an admin's security key
```

In the compose stack the same commands run inside the issuer's container, where the binary is `/app/unheaded-auth`: `sudo docker exec unheaded-auth /app/unheaded-auth fed user list`.

A person not in the table is shown "This account is not known here" and an event is recorded. A disabled person is refused. Removing a role or disabling someone takes effect at their next login; tokens already issued end within 15 minutes.

## Changing a provider's issuer

A provider id is only a name in the providers file. The same `sub` at another issuer is another person, so every account is bound to the issuer that vouched for it:

| The account was made by | It is bound |
|---|---|
| a first login (`jit`, public sign-in) | when it is made, to the `iss` of that login's ID token (an OAuth-only kind: to the provider's configured issuer, which is its `authorize_url` unless `issuer` is set) |
| SCIM | when it is made, to the `issuer` the provider's entry names then |
| `fed user add`, or anything before migration 073 | at its first login after 073, in the same statement that records the login |

`unheaded-auth fed user list` shows the issuer in its own column, and `-` for an account not bound yet.

**The rule: never point an existing provider id at another issuer. Give the new issuer its own id.** That means any change to `issuer` at all, a trailing `/` included: the value is compared as it is. If you do it anyway:

- A login is refused with "This account cannot be used with this sign-in provider as it is set up now" (403). Nobody is given the account, and it is never re-bound. The log has an error line with `event: auth.fed_issuer_mismatch`, the provider, a hash of the subject, `bound_issuer` and `issuer`; the Well has a `refused` event with reason `issuer`; `unheaded_auth_fed_logins_total{result="issuer"}` counts it.
- SCIM does not see the account (404 by id, left out of lists, 409 when a POST names its `externalId`), and changes nothing on it. A refused call's event has a reason ending in `issuer`.
- A back-channel logout for that `sub` is refused (400) and ends nobody's sessions.
- Setting `issuer` back to the old value makes all of it work again: nothing was changed on those accounts.

**Before migration 073 there was no such binding.** If you already have people, apply 073 and let each of them sign in once before you ever change a provider's `issuer`: an account nobody has signed in to since then is bound by whoever signs in to it first. Accounts that were never used are better disabled (`fed user disable`) before such a change. When you do move to another issuer, also rotate the old id's SCIM token (`unheaded-auth scim token rotate <id>`) or switch its `scim.enabled` off, so the old provider cannot go on making accounts.

Moving people to a new issuer is a new provider entry with a new id. They get new accounts there (first login, SCIM or `fed user add`) and new Kingdom names (`<new id>:<sub>`); disable the old ones. There is no command that re-binds an account, on purpose.

Apply migration 073 before the issuer that needs it starts: without the column every federated sign-in fails with an error, none is let through.

**Admins and security keys.** A federated user holding `admin` passes the same security key step as a local admin ([[Security-Keys|Security-Keys]]). Their keys are kept in the Well against their Kingdom name. Until they have one, they get a token with no role that can only enrol a key; the first key needs a one-time code from `fed user enrol-code` (there is no password to type), and each later key a fresh touch of an enrolled one.

## Public sign-in, for a demo Kingdom (off by default)

> **Never on a Kingdom with real data.** Public sign-in lets anyone the provider vouches for (any Google account, any GitHub account) see the observer view. Use it only on a sandboxed demo Kingdom, and review that view for addresses, host names and log lines before you open it (the DPIA's row R9).

It is asked for twice: `public_signin: true` at the top of the providers file, and `admit.public: true` in the provider's entry. Either alone refuses the start.

```yaml
public_signin: true
public:
  max_users_total: 1000          # across every public provider
providers:
  - id: google-public
    issuer: https://accounts.google.com
    client_id: 1234-demo.apps.googleusercontent.com
    client_secret_file: /etc/unheaded/auth/google-demo.secret
    admit:
      public: true
    public:
      role: observer             # observer or guest at most; omit for no role
      expire_after: 30d          # idle accounts are deleted
  - id: github
    kind: github                 # OAuth-only: no signed token, so public only
    client_id: Iv1.example
    client_secret_file: /etc/unheaded/auth/github.secret
    admit:
      public: true
    public:
      role: observer
```

| | |
|---|---|
| Role | `public.role`, at most `observer`; no groups, no `default_role` above observer, no SCIM. The issuer refuses to start otherwise, and the database refuses more than observer for a public or OAuth-only person whatever the code asks |
| What is kept | the provider, the person's id, a display name; no e-mail; only `openid profile` are asked for |
| Caps | the provider's `max_new_per_hour` and `max_users`, and `public.max_users_total` across every public provider; past any, the page says "The demo is full" |
| Expiry | an account unused for `public.expire_after` is deleted by an hourly sweep, its sessions ended; its events keep a hash, not the person |
| Signals | `unheaded_auth_public_signin` is 1 and a warning is logged at start and every hour while it is on |

**OAuth-only providers** (`kind: github`, `kind: discord`) have no signed ID token: the issuer asks their account endpoint, once, who the access token belongs to, and the person is the numeric account id, never the user name (which can be renamed and taken by someone else). Their accounts carry `assurance: oauth`, in the Well and in the token (`Extra["assurance"]`). X (`kind: x`) stays off until its free API access is confirmed to cover `/2/users/me`. The preset endpoints are checked against each provider's documentation before first use; `authorize_url`, `token_url`, `user_url` and `id_path` in the entry override them (https only).

## SCIM: your provider adds and removes people (off by default)

With `scim: {enabled: true}` in a provider's entry, the provider can create, update and above all **remove** its people through SCIM 2.0 at:

```
https://<issuer>/scim/v2/<provider id>/
```

| | |
|---|---|
| Token | `unheaded-auth scim token rotate <provider>` on the host makes a 256-bit token and shows it once; paste it into the provider's provisioning settings as the bearer token. The Well keeps only its SHA-256. Rotating makes the old one stop working at once |
| Source addresses | `scim.allow_from: [CIDR, ...]`: only those addresses may call (403 otherwise). Recommended when the provider publishes its addresses. It only means something where the issuer sees the callers' real addresses: in the compose stack every caller from outside the stack's networks arrives from Docker's gateway (172.28.1.1), so it cannot tell them apart there; filter in front of the stack instead |
| Supported | `Users`: create, read, list with `filter=userName eq "..."` or `externalId eq "..."`, replace (`PUT`), `PATCH` of `active`, `displayName`, `userName`, `emails` (and `emails[type eq "work"].value`, as Microsoft Entra writes it; one address is kept, and no other path with a filter is taken), `DELETE`. `Groups`: the group IDs of the provider's `roles` table; `PATCH` of `members` adds or removes that group's role; a `POST` whose `externalId` is one of those IDs answers with that group (below). `ServiceProviderConfig`, `Schemas`, `ResourceTypes` |
| Not supported | bulk, sort, ETags, passwords, creating groups that are not in the `roles` table, any other filter |
| Identity | `externalId` is required and is who the person is: it must be the same value the provider's ID tokens carry as `sub` (Okta: the user id; Authentik and Keycloak: the user's id; Microsoft Entra: see below) |
| A person who signed in first | An account made at first login has no `externalId` yet. The first SCIM call that names it by the subject its tokens carry (a `PUT` to its id, or a `POST`) takes it over as it is: no second account, no cap spent, roles and status untouched, and `active: false` in that same call disables it. Any other `externalId` is refused |
| Who is provisioned | SCIM creates whoever the provider sends, whatever the `admit` block says (`admit` gates first login only). Limit it at the provider: let it provision only the people who should have accounts |
| Removal | `DELETE`, or `active: false`, **disables** the person (never erases them), ends their browser sessions at once, and keeps every event. When the sessions could not be ended (the Well does not answer), the person is disabled all the same, the provider gets 503 with `Retry-After`, and the same request again ends them; `unheaded_auth_fed_sessions_not_ended_total{provider}` counts it. `active: true` enables them again; `active: null`, or `active` twice in one value, is refused and changes nothing |
| A new person who is not active | `active: false` in the `POST` that creates them makes the account disabled from the start. It is not a removal: it does not count toward `scim.max_disables_per_hour` and is recorded as `created`, reason `scim: arrived inactive` |
| Caps | creating people counts toward the same caps as first login (429 past them) |
| Limits | 1 MiB a request, 10 requests a second per provider (429 with `Retry-After`) |
| Mass removal | more than `scim.max_disables_per_hour` (default 20) disables in an hour **pause** that provider's SCIM writes: reads still work, writes answer 503, `unheaded_auth_scim_paused{provider}` is 1, and nothing more is disabled until someone checks and runs `unheaded-auth scim resume <provider>` |
| Audit | every call is an event (provider, a hash of the person, the source, what was asked and how it ended); the token is never logged. `unheaded_auth_scim_requests_total{provider,op,result}`. `unheaded-auth scim status <provider>` shows whether a token is set and whether writes are paused |

Microsoft Entra's ID tokens carry a per-application `sub`, not the object ID its SCIM sends by default. Until the Kingdom reads Entra's `oid` claim (a later change, not built), map an attribute equal to the token's `sub` to `externalId` in the provisioning settings, or do not combine SCIM with sign-in for Entra.

Ending sessions uses one database function (migration 070) that ends only the sessions of that provider's own people; the issuer has no other right on the session table.

Groups over SCIM are only the group IDs of the `roles` table, and none is ever made. A provider creates a group before it sends who is in it, so a `POST` whose `externalId` is in the table is answered with that group (201), with any `members` in it given the role, and the provider's `PATCH`es follow: members by path (or added in an object without one), up to 1,000 a call; one that runs out of its 10 seconds answers 503, and the same call again finishes the rest. A `replace` of the members gives the role to those named and takes it from nobody: a person leaves by a `remove`, or at their next login. An ID with slashes in it (Keycloak's group paths) is reached as the `Location` escapes it (`/Groups/%2Fops`). One member who is not there (404) and nobody's role changes. The group's name is the provider's own affair and ignored. Any other `externalId`, or none, is refused (403): list such a group in `roles` first, by the value the provider sends as `externalId` (its provisioning log shows it; the Kingdom's event says only that a group was refused). That has to be the same ID the ID token's `groups` carries, or the next login, which reads the roles from the token, takes the role away again; never list a name to bridge the two.

## Back-channel logout

When a person signs out at the provider (or an administrator ends their session there), the provider can tell the Kingdom at once (OpenID Connect Back-Channel Logout 1.0). Register this URL at the provider as the back-channel logout URI:

```
https://<issuer>/federation/<provider id>/backchannel-logout
```

The issuer checks the `logout_token` as it checks an ID token (the provider's signature, `iss`, `aud`, an `iat` under two minutes old, the back-channel logout event, a `sub`, a `jti` it has not seen in ten minutes, and no `nonce`), then ends every browser session of that person and records a `logout` event. A token naming only a `sid` is refused: the Kingdom's sessions belong to the person, not to the provider's session. If the sessions could not be ended (the Well does not answer) the answer is 400 and the same token may be sent again. OAuth-only providers have none. `unheaded_auth_fed_backchannel_logouts_total{provider,result}`.

## What the Kingdom keeps

In the Well, schema `identity` (database `unheaded_config`, owner `identity_owner`, login `identity_svc` only):

| Table | Holds |
|---|---|
| `users` | provider, subject, the issuer the account is bound to (empty until its first login when a host command made it), Kingdom name, display name, e-mail (display only), status, assurance, created and last-login times |
| `user_roles` | the person's Kingdom roles; a public or OAuth-only person can hold `observer` or `guest` at most, enforced by the database |
| `user_keys` | a federated admin's security keys (the counters stay in the issuer's state directory) |
| `events` | append-only: login, created, role, disabled, enabled, refused, with the provider, a SHA-256 of the person, the source and the reason |

No token, code, secret or verifier is ever logged or stored. Logs carry the provider, the Kingdom name or a hash of the subject, the source address and the reason.

**When the Well is down:** a person who signed in during the last hour can sign in again from the issuer's memory; nobody else, and nothing is changed.

## Every key

| Key | Default | Meaning |
|---|---|---|
| `AUTH_PROVIDERS_FILE` | `/etc/unheaded/auth/providers.yaml` | the providers; absent: none |
| `AUTH_FED_STATE_TTL` | `10m` | how long a sign-in at a provider may take (1m to 1h) |
| `IDENTITY_WELL_PASSWORD` | none | the issuer's login to the Well (`identity_svc`); required with a providers file |
| `IDENTITY_WELL_USER`, `IDENTITY_WELL_DB`, `IDENTITY_WELL_APP_DB`, `IDENTITY_WELL_SSLMODE` | `identity_svc`, `unheaded_config`, `unheaded_app`, `verify-full` | rarely changed |
| `public_signin` (top) | `false` | public sign-in at all |
| `public.max_users_total` (top) | 1000 | public accounts across every public provider |
| per provider: `id`, `label`, `kind` | -, the id, `oidc` | `kind`: `oidc`, `github`, `discord` |
| per provider: `issuer`, `client_id` | - | required (`issuer` not for OAuth-only kinds) |
| per provider: `private_key_file` / `client_secret_file`, `client_key_id` | - | exactly one of the two files |
| per provider: `redirect_uri` | the issuer's `/federation/<id>/callback` | must be exactly that if given |
| per provider: `scopes` | `profile email` | after `openid`; public: `profile` only |
| per provider: `pinned_ca`, `allow_private` | none, `false` | for a provider on your LAN |
| per provider: `authorize_url`, `token_url`, `user_url`, `id_path` | the kind's preset | OAuth-only kinds only |
| per provider: `jit` | `false` | accounts on first login |
| per provider: `admit.tenants`, `admit.groups`, `admit.email_domains` | none | required tenants for Google and Entra with `jit` |
| per provider: `admit.public` | `false` | public sign-in for this provider |
| per provider: `roles` | none | group ID to role |
| per provider: `default_role` | none | never `admin` |
| per provider: `max_new_per_hour`, `max_users` | 20, 500 | the caps |
| per provider: `scim.enabled`, `scim.allow_from`, `scim.max_disables_per_hour` | `false`, none, 20 | SCIM |
| per provider: `public.role`, `public.expire_after` | none, `30d` | public accounts |

## Attacks and how each is closed

Each row of ADR-158's tables has a test that fails if the defence is taken away (the plan's Appendix B; `cmd/unheaded-auth`, `pkg/oidcrp`, `pkg/scim`, `pkg/identity`).

| Attack | Closed by | Test |
|---|---|---|
| Someone adds a provider of their own | providers only from root's file | `TestProvidersRefused`, `TestProvidersFileModeWiderThan0600Refused` |
| A look-alike issuer, a forged token (`none`, HS256 with the public key, key confusion) | `iss` byte for byte; `alg` allowlist before any key; key type held to `alg` | `TestClaimsRefused`, `TestForgeriesRefusedBeforeKeyLookup`, `TestKeyMustMatchTheAlgorithm` |
| Mix-up between providers | per-provider callback and state; RFC 9207 `iss` | `TestFlowMixUp`, `TestCallbackAtWrongProvider` |
| JWKS flood | one refetch a minute; 32 keys, 64 KiB | `TestJWKSRefetchedAtMostOnceAMinute`, `TestParseJWKSRefusals` |
| DNS or TLS tampering, SSRF | https only, pinned CA, no private address unless `allow_private`, no redirect | `TestPrivateAddressNeedsAllowPrivate`, `TestCheckAddr` |
| Strangers creating accounts, account floods | `jit` off; tenants required; caps under a lock | `TestJITTenants`, `TestJITCaps`, the cap race on PostgreSQL |
| Linking by e-mail (nOAuth), a federated name equal to a local one | (`iss`, `sub`) only; names hold `:` | `TestEmailNeverLinks`, `TestFederatedNeverLocal` |
| A provider id pointed at another issuer, where someone holds an existing account's `sub` | the account keeps its issuer; another issuer's login, SCIM call or logout is refused, and nothing is re-bound | `TestFederatedAccountKeepsItsIssuer`, `TestFederatedIssuerRaceIsRefused`, `TestSCIMIssuer`, `TestBackChannelLogoutIssuer`, `TestMemStoreIssuer`, `TestWellIssuer` on PostgreSQL |
| Login CSRF, a stolen code, an open redirect | state bound to the browser; PKCE; return paths on the front's own origin | `TestAuthorizeLoginNeedsTheCSRFCookie`, `TestCodeWrongVerifierConsumesIt`, `FuzzReturnPath` |
| `admin` through a group | the security key on top | `TestJITDefaultRoleAndAdmin`, `TestFederatedAdminNeedsTheKey` |
| A stolen SCIM token, filter injection, other providers' users, mass deletion | per-provider hashed token, constant time, `allow_from`; a fixed grammar; scoped queries; the pause | `TestSCIMAuthentication`, `TestSCIMUsers`, `TestSCIMScope`, `TestSCIMPause` |
| Public sign-in used for more than reading | twice opted in, observer at most, enforced by the database too | `TestPublicNeedsBothSwitches`, `TestFederateE2EPublic` |

## Tried against Authentik 2026.11.0 on west, 2026-12-14

A test Authentik (server and worker 2026.11.0, PostgreSQL 16) ran in an LXD container on west beside the live compose stack; the board alone was in code mode. Each row was driven without a browser, the form posts through Authentik's flow executor (S-FEDERATE Phase 11; the scripts and the record are in the sprint's state directory, not the repository).

| Row | Seen |
|---|---|
| A person in the admitted group signs in for the first time | account created at first login with `operator`; the board accepts the session |
| A person in no admitted group | refused at the issuer ("This account cannot be given access here"), `accounts_refused{reason="groups"}` +1, no account |
| The providers file's `issuer` one character off (the trailing `/`) | `fed_provider_up` 0, no button on the page, nobody signs in; the right value again admits |
| SCIM creates a person | created by Authentik's first sync, before any login |
| `active: false` from Authentik | the person is disabled and their board session is gone within 2 s; they cannot sign in again |
| Authentik ends a person's sessions | its back-channel logout ends the board session within 2 s; one call that met a restarting issuer was retried by Authentik and accepted |
| `max_new_per_hour: 1` with accounts made that hour | Authentik's SCIM create answers 429 (and is retried by it later), first login shows "not accepting new accounts", people with an account keep signing in |
| A person made at first login, then removed by SCIM | **failed, fixed the same day:** Authentik's `PUT` was refused ("externalId never changes") and the account stayed active. With the fix the same call takes the account over and disables it, and the board session is gone within 2 s; see "A person who signed in first" above |

Settings that mattered:

- **Groups by ID.** Authentik's own `profile` scope sends group *names* in `groups`. The Kingdom admits and maps by ID, so the provider needs a scope mapping for `profile` that returns `[str(g.pk) for g in request.user.ak_groups.all()]`, used in place of the default one.
- **Grant types.** A provider made through Authentik's API has an empty `grant_types`; `authorization_code` must be listed or every sign-in comes back `invalid_request`.
- **Signing key.** Set one on the provider (RS256). Without it Authentik signs with the client secret (HS256), which the Kingdom refuses.
- **The issuer value** is `https://<host>/application/o/<slug>/`, with the trailing slash, and depends on the host name Authentik is reached by.
- **Subject mode** stays `hashed_user_id`: that value is also the `externalId` Authentik's SCIM sends, as the Kingdom requires.
- **TLS by name.** Authentik chooses its certificate by the name asked for. A connection to a bare IP address gets its self-signed default, so `issuer` needs a host name the issuer's host can resolve, `pinned_ca` and `allow_private: true`.
- **SCIM scope.** Authentik provisions every person who may use the application: bind the application to the groups that should have accounts. Without a binding it provisions everyone, its own administrator included. (The SCIM provider's own group filter only chooses which groups are pushed.)
- **Back-channel logout** is the provider's `logout_uri` with `logout_method: backchannel`. SCIM and logout calls need the Kingdom's CA in Authentik's containers (`REQUESTS_CA_BUNDLE`).

## Tokens

A federated login's token has `sub` = `<provider>:<subject>`, the roles from the table, `amr` `["fed"]` (or `["fed","hwk"]` after a key) and `assurance: oidc`. Fronts see the assurance as `Extra["assurance"]`.

## Metrics

`unheaded_auth_fed_logins_total{provider,result}` (ok, mfa_required, enrol_only, unknown, disabled, issuer, refused, unavailable, expired, mixup) and `unheaded_auth_fed_provider_up{provider}`. `issuer`: the account is bound to another issuer than the provider names now ([Changing a provider's issuer](#changing-a-providers-issuer)).

---

> **Source:** [cmd/unheaded-auth/](../cmd/unheaded-auth/) · [pkg/oidcrp/](../pkg/oidcrp/) · [pkg/identity/](../pkg/identity/) · [ADR-158](../docs/adr/ADR-158-sign-in-with-the-adopters-identity-provider.md) · [S-FEDERATE](../docs/battle-plans/S-FEDERATE-battle-plan.md)
