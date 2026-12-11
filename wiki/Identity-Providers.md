# Identity providers: sign in with your own accounts

*Draft, S-FEDERATE (ADR-158). Off as shipped: nothing changes until a host writes the providers file.*

People can sign in to the Kingdom with an account they already have at your identity provider (any OpenID Connect provider: Okta, Authentik, Keycloak, Google Workspace, Microsoft Entra, ...). The built-in issuer (`unheaded-auth`, [[Service-Auth|Service-Auth]]) stays the only issuer the Kingdom's services trust: it signs the person in with your provider, then issues its own short token, as for a password login. This follows NIST 800-207 Zero Trust: every request is authenticated, and the provider never decides on its own what a person may do here.

## What you need first

- The issuer as a provider to the fronts: `AUTH_CLIENTS_FILE` (the fronts in code mode, `AUTH_BFF_FLOW=code`). A provider login always happens inside a front's login. See [[Service-Auth|Service-Auth]].
- The schema `identity` in the Well (migrations 068 and 069) and the issuer's password for it, `IDENTITY_WELL_PASSWORD` (set with `scripts/well/set-role-passwords.sh`).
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

## Who may sign in

In this release, only a person an administrator added (accounts on first login come with S-FEDERATE Phase 5). A person is the pair (provider, subject), the provider's `sub` claim: never an e-mail address or a username. Their Kingdom name is `<provider>:<subject>`, which no local name can be (local names never contain `:`). The display name and e-mail are kept for display only.

```sh
# On the host, as a user who can read IDENTITY_WELL_PASSWORD:
unheaded-auth fed user add acme 00u1a2b3c4 --roles operator --display "Jo Doe"
unheaded-auth fed user list [acme]
unheaded-auth fed user roles acme:00u1a2b3c4 viewer,operator     # or none
unheaded-auth fed user disable acme:00u1a2b3c4                  # enable to undo
unheaded-auth fed user enrol-code acme:00u1a2b3c4               # for an admin's security key
```

A person not in the table is shown "This account is not known here" and an event is recorded. A disabled person is refused. Removing a role or disabling someone takes effect at their next login; tokens already issued end within 15 minutes.

**Admins and security keys.** A federated user holding `admin` passes the same security key step as a local admin ([[Security-Keys|Security-Keys]]). Their keys are kept in the Well against their Kingdom name. Until they have one, they get a token with no role that can only enrol a key; the first key needs a one-time code from `fed user enrol-code` (there is no password to type), and each later key a fresh touch of an enrolled one.

## What the Kingdom keeps

In the Well, schema `identity` (database `unheaded_config`, owner `identity_owner`, login `identity_svc` only):

| Table | Holds |
|---|---|
| `users` | provider, subject, Kingdom name, display name, e-mail (display only), status, assurance, created and last-login times |
| `user_roles` | the person's Kingdom roles; a public or OAuth-only person can hold `observer` or `guest` at most, enforced by the database |
| `user_keys` | a federated admin's security keys (the counters stay in the issuer's state directory) |
| `events` | append-only: login, created, role, disabled, enabled, refused, with the provider, a SHA-256 of the person, the source and the reason |

No token, code, secret or verifier is ever logged or stored. Logs carry the provider, the Kingdom name or a hash of the subject, the source address and the reason.

**When the Well is down:** a person who signed in during the last hour can sign in again from the issuer's memory; nobody else, and nothing is changed.

## Tokens

A federated login's token has `sub` = `<provider>:<subject>`, the roles from the table, `amr` `["fed"]` (or `["fed","hwk"]` after a key) and `assurance: oidc`. Fronts see the assurance as `Extra["assurance"]`.

## Metrics

`unheaded_auth_fed_logins_total{provider,result}` (ok, mfa_required, enrol_only, unknown, disabled, refused, unavailable, expired, mixup) and `unheaded_auth_fed_provider_up{provider}`.

---

> **Source:** [cmd/unheaded-auth/](../cmd/unheaded-auth/) · [pkg/oidcrp/](../pkg/oidcrp/) · [pkg/identity/](../pkg/identity/) · [ADR-158](../docs/adr/ADR-158-sign-in-with-the-adopters-identity-provider.md) · [S-FEDERATE](../docs/battle-plans/S-FEDERATE-battle-plan.md)
