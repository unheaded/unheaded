# unheaded-auth — Built-in OIDC Issuer

`unheaded-auth` is the small issuer people log in to when no other identity provider is configured ([ADR-103](../docs/adr/ADR-103-service-auth-token-distribution.md) §3). It checks a password, mints a short-lived EdDSA access token with a `roles` claim, and publishes the public key services verify it with. It is off the service-to-service path: services authenticate each other with their own keys (`unheaded-keygen`, trust.d), so if the issuer is down, logins fail and running services keep talking.

## Running

| | |
|---|---|
| Binary | `cmd/unheaded-auth` (`scripts/build-binaries.sh`, deb `unheaded-unheaded-auth`) |
| Port | 19020 (`pkg/ports.Auth`) |
| Account | `unheaded-auth`, uid 16735 (`pkg/uids.Auth`), nologin |
| Host unit | `deploy/systemd/unheaded-auth.service` (not installed anywhere yet) |
| Compose | service `auth` on the `data` network, `https://auth:19020` with a dev certificate (`scripts/gen-dev-certs.sh`); published on the host's loopback only (`127.0.0.1:19020`) for host units and host processes that log people in (wiki server, Zhen web UI, zhen-agentd). Such a host carries `127.0.0.1 auth` in `/etc/hosts`: the name is the issuer string in every token and on the certificate |
| Signing key | `/etc/unheaded/keys/unheaded-auth.key` (0400, `unheaded-keygen -owner unheaded-auth unheaded-auth`); compose: secret `svc_key_unheaded-auth` |
| Users file | `/etc/unheaded/auth/users.json` (0600, owned by `unheaded-auth`); compose: `configs/auth/dev-users.json`, its directory bound read-write and owned by 16735 (enrolling a security key rewrites the file; `sudo scripts/gen-dev-keys.sh` sets the owner) |

## Endpoints

| Endpoint | Purpose |
|---|---|
| `POST /login` | `{"username","password"[,"audience"]}` (JSON, at most 4 KiB) → `{"access_token","token_type":"Bearer","expires_in":900}`; for a user who needs a security key, `{"mfa_required":true,"ticket","public_key":{...},"keys_needed"}` and no token |
| `POST /login/mfa` | `{"ticket","assertions":[{"id","client_data_json","authenticator_data","signature"}]}` (base64url, at most 16 KiB) → the token, with `amr` `["pwd","hwk"]`; `401 mfa_failed` otherwise |
| `GET /jwks.json` | One `OKP`/`Ed25519` key, `kid` = first 16 hex of SHA-256 over the key (the same kid as trust.d) |
| `GET /.well-known/openid-configuration` | `issuer`, `jwks_uri`, `token_endpoint`, `response_types_supported: ["token"]` |
| `GET /health`, `GET /ready`, `GET /metrics` | No login; the only paths answered over plain HTTP without `-dev-plaintext`. `/metrics` over TLS wants a client certificate ([Client certificates](#client-certificates)). `/ready` is 503 while nobody could sign in: no user is loaded and no identity provider is set, or the last security key's touch could not be saved in `AUTH_STATE_DIR` |

Token: header `{"alg":"EdDSA","typ":"JWT","kid":...}`; claims `sub` (user), `iss` (the `-issuer-url`), `aud` (`unheaded`, or another value listed in `-audiences` when the login asks for it), `iat`, `nbf`, `exp` = `iat` + 900 s, `roles`.

## Behaviour worth knowing

- **Passwords** are argon2id (64 MiB, 3 passes, 2 lanes, 16-byte salt). Parameters read back from the users file are bounded, so a bad file cannot make one login allocate gigabytes. At most two hashes run at once. An unknown user costs the same as a wrong password and gets the same answer.
- **Lockout:** too many failures for one user from one address, or from one address across users, within the window answer 429 (the limits: [Login budgets](#login-budgets); an attempt counts from the moment it arrives, so a burst gets no more guesses) with `Retry-After` without hashing anything. There is no per-user lock across addresses, so a caller at one address cannot lock out a user at another. Behind a backend the address is the backend's, so these locks fall on everyone logging in through it: see the login budget below. The address is the TCP peer, never `X-Forwarded-For`.
- **Refuses to start** when its key or users file is readable by group or others, the users file is malformed, or the issuer URL is not https (plain http only to loopback, or anywhere with `-dev-plaintext`).
- **TLS** comes from `pkg/tls` (`UNHEADED_TLS_*`, set in the unit; material under `/etc/unheaded/tls/unheaded-auth/`) with the hybrid ML-KEM Strict profile ([[Post-Quantum Key Exchange|Post-Quantum-Key-Exchange]]). Without TLS and without `-dev-plaintext` only the probes answer.
- **Users:** `unheaded-auth user add <name> --roles operator` (prompts twice, at least 15 characters; `--password-stdin` for scripts), `user passwd <name>` (a new password, same prompts and floor; [below](#changing-a-password)), `user list`, `user del <name>` (the person's security keys go with the row, and the command names them). Roles: `admin`, `operator`, `viewer`, `observer`, `guest` (`service` is refused: it is what service tokens carry). The file is replaced atomically and keeps its owner. A command run as root gives the file, `enrol-codes.json` and the lock beside each to the issuer's account: the owner of the file or, when that is root or there is none, of its directory. Where the directory is root's too, the command changes nothing and says which `chown` to run (since 2026-12-26; before, a first command run as root left the lock and the codes root's, and browser enrolment was refused). A lock another account made is refused with the command that mends it, in the issuer's log too: `sudo unheaded-auth user fix-owner --users-file <file>` (and `--state-dir <dir>` for the enrolment codes; that flag alone leaves the users file). It gives the file and its lock to the directory's owner. Use it, not `chown`: the directory is the issuer's, so a name in it may be a link the issuer made, and `chown` as root would give away what it points to. Root follows no link there, gives away only files it has just made, and puts a lock of its own in the place of one it did not make. A command, and an enrolment in the browser, waits for a lock at most `AUTH_LOCK_WAIT` (default `10s`; the issuer does not start with a value it cannot read), then changes nothing and says which process holds it: the issuer can hold the lock for as long as it likes, so after a theft stop it first if `user mfa reset` says so. A running issuer reads the file again when it changes (since 2026-12-22, S-KEY-GATE review F6): it looks at the file's inode, times, size, mode and owner before every password step, key step, enrolment and key check for a service, and every 10 s besides, so a user or a key removed on the host is gone at the next login with no signal. `SIGHUP` (`systemctl kill -s HUP unheaded-auth`, `docker compose kill -s HUP auth`) still reads it at once. A changed file the issuer cannot use (unreadable, open to group or others, malformed, gone) keeps the users already loaded, by either road: it is logged once for each refused version (`auth.users_file_refused`), `unheaded_auth_users_file_refused` is 1 until a good load, and the issuer reads a refused file again at every look, changed or not, so a repair such as a `chown` needs no signal. A hand edit that removes a key and breaks the file removes nothing until it is repaired. The host commands check what they write and cannot leave such a file. The alert is `AuthUsersFileRefused` ([below](#alert-authusersfilerefused)). Removing a user or changing a password does not revoke tokens already issued (they expire within 15 minutes) nor server-side sessions ([Server-side sessions](#server-side-sessions)).
- **Dev stack:** `scripts/gen-dev-keys.sh` makes the key and one operator `dev` with a random password printed once; `--reset-users` gives `dev` a new one and leaves every other user, and every security key, as they are (until 2026-12-26 it replaced the whole file). It stops at a users file the issuer would refuse. Run it once with `sudo` (after `make binaries`) so uid 16735 can read both files.
- **Security keys (ADR-157, [Security-Keys](Security-Keys)).** A user holding a role in `AUTH_MFA_ROLES` (default `admin`) needs a key after the password: `/login` answers `{"mfa_required":true,"ticket","public_key","keys_needed","key_names"}` (the ticket lasts 2 minutes, one use; `key_names` are the names of that user's enrolled keys, said only after a right password and only to a user who needs a key, also with the enrol-only token) and `/login/mfa` takes one assertion from each of `AUTH_MFA_MIN_KEYS` (default 1) different enrolled keys. The verifier is our own (`pkg/webauthn`, standard library only): ES256 and EdDSA, no attestation, the RP ID `AUTH_WEBAUTHN_RP_ID` (default `demo.unheaded.org`) and the exact origins `AUTH_WEBAUTHN_ORIGINS`. A key's counter that goes back refuses the login. Counters live in `AUTH_STATE_DIR/mfa-state.json`, never in the users file; `mfa-resets.json` beside it holds each user's last `user mfa reset` the issuer has counted, so a reset followed by a restart is still counted (a start with no such file takes the users file as the baseline and counts nothing); `users-seen.json` holds each user's key names and a digest that changes with the password (never the hash), for the audit lines [below](#changing-a-password). A user who needs a key and has too few gets a token with no role and `extra.mfa: enrol`, good only for enrolling one. Tokens carry `amr` (RFC 8176: `pwd`, `hwk` after a key) and `auth_time`. Through a front the ticket stays server-side: `POST /auth/mfa` relays the assertions, `POST /auth/keys/begin|touch|finish` relays enrolment (`begin` answers with `keys`, the issuer's `key_names`, for the page's "Add a security key" window), `/auth/me` reports `amr`. A front's service token to another service carries the user in `act.sub` and, since ADR-157, the user's `act.roles`, `act.amr` and (2026-12-26) `act.auth_time`; the receiver sees them as `Extra["act_roles"]` and `Extra["act_amr"]`, and they grant nothing unless the receiver names that front.

### Changing a password

`sudo unheaded-auth user passwd <name> --users-file <file>` (since 2026-12-26). It replaces the password hash and nothing else: roles and security keys stay. `user del` then `user add`, the only way before, drops the keys. There is no self-service change and no forced change at first login; SCIM offers no password change, and a federated person has no password here.

| | |
|---|---|
| The output | How many security keys remain, with their names, and the commands that remove one or all. A key that remains still works: after a theft, look at the names |
| Ends at once | The old password, and every key step, key check for a service and enrolment begun before the change. The same holds for `user key del`, `user mfa reset` and `user del`: any change of a person's factors ends what was begun before it, whichever key it uses. So does a key enrolled meanwhile: the other login starts again |
| Begins nothing more | A login made before the change: with its token or session no enrolment is begun and no key check for a service (an executor revert). The person logs in again. The issuer goes by the token's `auth_time`, which a front passes on in its service token (`act.auth_time`); a session whose front has restarted has none and is refused. A login in the very second of the change counts as before it. A federated person is not held to this: no host command changes their keys |
| Dies | A one-time enrolment code made before the change |
| Ends by itself | Tokens already issued, within 15 minutes; an authorization code already issued can still be redeemed for its 60 s |
| Does not end | A server-side session: `unheaded session revoke-all --subject <name>`, which the output repeats. Until then it keeps the roles it had |
| Removing keys | A separate act: `user key del <name> <key-name>` or `user mfa reset <name>`; each names what it removed ([Security-Keys](Security-Keys#listing-and-removing)) |

The running issuer writes one log line for each change it finds in the users file, whether a command, a hand edit or an enrolment made it: `auth.password_changed` (with `keys_left` and the names), `auth.key_removed` (`key`, `keys_left`), `auth.key_added` (`key`), `auth.roles_changed` (`roles`, `before`), `auth.user_added` (`roles`, `keys`) and `auth.user_removed` (`keys`), beside `auth.mfa_reset`. It compares the file with `AUTH_STATE_DIR/users-seen.json`, so a change followed by a restart is told at the next start. That file also keeps when each person's factors last changed, by the users file's change time. A first start with no such file takes the users file as it stands, tells nothing and counts every login from before the file was last written as old; a corrupt one refuses the start, as `mfa-resets.json` does (remove it to take the baseline again).

### Alert: AuthUsersFileRefused

`monitoring/prometheus/rules/detection.yml`, group `security-keys`: `unheaded_auth_users_file_refused` has been 1 for 5 minutes (the rule's `for:`; shorter and an edit repaired at once says nothing). Urgency `none` in the rule file, promoted to a ticket in `observability/alerting/policy.yaml`: one line in the daily digest, no mail at once ([[Alerting]]). VictoriaMetrics scrapes the issuer (job `unheaded-auth`); Prometheus sees the series through the `victoria-federate` job.

- **What happened:** the users file on disk is one the issuer will not load: unreadable to it, accessible to group or others, malformed, or gone.
- **What still works:** logins, with the users loaded before the refusal.
- **What does not:** any edit made since. A user or a security key removed in the refused file still logs in.
- **Do:** read the error in the issuer's log (`event=auth.users_file_refused`, logged once for each refused version: `journalctl -u unheaded-auth`, or `docker compose logs auth`), then repair the file (`sudo unheaded-auth user fix-owner --users-file <file>` for its owner, `chmod 0600`, or fix the JSON). The issuer reads it again within 10 s with no signal, the gauge goes to 0 and the alert resolves.

## How a service verifies

Set `AUTH_OIDC_ISSUER_URL` to the issuer URL. `pkg/auth.JWKSVerifier` fetches discovery and the JWKS, caches the keys for 10 minutes, refetches once for an unknown kid, and checks `alg` = `EdDSA`, `iss`, `exp` and `aud` = the service's own name. A token for a service therefore needs that service in `-audiences` and the login's `audience` field; the browser-facing backends log users in with their own name as `audience` (below) and call other services with their own service tokens.

A process reads an issuer once: every part of a service that verifies user tokens (HTTP and gRPC) shares the issuer's keys and their fetch, and each keeps its own audience and its own budget of one refetch every 30 s for an unknown kid, so unknown kids sent to one listener do not hold back a new issuer key on another. A process makes at most 8 such refetches at one issuer in 30 s. The same holds for the trust directory, the canary file, the API-key store (one pool of two connections to the Well for a process, or one read of the store file) and the service's own key, which is read once and gives one token for each target; a key replaced on disk is read at the next use by a caller that loads its key at each use, and at restart by the others, as before (`pkg/auth/README.md`, "One of each for a process"). Each of these is one for its path as it is written in the setting: a path through a link is read through the link, and follows it when it is pointed elsewhere. A program that asks for one of these twice with different settings is refused at start.

The verifier fetches over https, or plain http to loopback only. With `UNHEADED_TLS_ENABLED=true` it trusts the system roots plus the deployment CA (`UNHEADED_TLS_CA_CERT`), so the compose issuer at `https://auth:19020` verifies with the dev CA (S-IRON-GATE Phase 8).

## Wotan

Wotan is the last service behind auth (S-IRON-GATE Phase 7, ADR-103 §6). With `AUTH_ENABLED=true` every HTTP route and every gRPC call needs a service token for `aud=wotan` from a caller in its `AUTH_ALLOW_CALLERS`; `/health`, `/ready`, `/metrics` and `grpc.health.v1` stay open. Topic reads need a token too: topics carry every service's logs and health reports.

| | |
|---|---|
| Client side | `pkg/wotan-client` sends the token on every HTTP request and, as per-RPC credentials, every gRPC call. Each binary names its identity once in `main()`: `wotanClient.InitServiceIdentity("<name>")` (key from `AUTH_KEY_FILE`, else `/etc/unheaded/keys/<name>.key`); every client in the process then presents it, including the ones `pkg/healthreport`, `pkg/discovery` and `pkg/logagg` build. `WithServiceToken` / `WithStreamServiceToken` give one client another identity; `AuthorizeRequest` covers hand-built requests. No key: a warning, and calls carry no token |
| Approval | `configs/wotan.yaml` `topics.auto_approve` lists service identities. With auth on, only a verified EdDSA service token's `sub` is matched; the `display_name` a client sends is a label. Members are named by the `sub`, and a publish through a `subscriber_id`/`sender_id` is refused when that member belongs to another identity |
| Topic permissions | `configs/wotan.yaml` `topics.permissions` (FND-043, 2026-11-11) bounds each approved identity: `subscribe` patterns it may stream, subscribe to and read over `GET .../messages`, and `publish` topics (a service may always read what it may publish). The room routes (`/api/v1/messages`, `/send`, `/delete`, gRPC `ChatStream`) answer to the same lists, a topic's room being its name. A subscription pattern passes only when an entry covers every topic it could match (`tasks.#` is not covered by `tasks.*`); `#` is granted to the dashboard alone. `unlisted: deny` refuses an approved identity the section does not name; `mode: audit` lets calls through and logs `topic_permission_refused_audit_only` with the counter `unheaded_wotan_topic_permission_refusals_total{action,outcome,caller}`, `mode: enforce` refuses with `TopicAccessDenied` (HTTP 403) or `UnauthorizedPublish` (gRPC PermissionDenied). `caller` is the refused identity as the section spells it, or `other` for anything it does not name; every listed caller's series starts at zero when the config loads. Any refusal raises the ticket `WotanTopicPermissionRefused` (`monitoring/prometheus/rules/wotan.yml`, runbook `runbooks/observe/wotan-topic-refused.yaml`). Only EdDSA service identities are judged; without the section Wotan behaves as before it. A `permissions:` key with nothing under it is refused, at start and on reload. Reloaded on SIGHUP |
| Auth off | The display name is matched against `auto_approve` and `legacy_display_names` (the names clients sent before Phase 7), with a warning. This keeps the Appendix A3 rollback (`AUTH_ENABLED` unset on Wotan only) working |
| Allowlist | compose `wotan` and `unheaded-wotan.service` allow every identity a binary presents; `services/wotan/cmd/wotan/allowlist_test.go` fails when a new `InitServiceIdentity` name (or a Rust client's `pub const IDENTITY`) is missing from either, or from `auto_approve` |
| Transport | With `UNHEADED_TLS_ENABLED=true` every Go client dials Wotan gRPC and HTTP over TLS 1.3 (Strict hybrid ML-KEM, the deployment CA, server name verified; no plaintext fallback). A token travels over TLS only: on a plaintext link it is withheld (a WARN once) unless the peer is loopback or the client was built `WithInsecureTransport()`, which is refused under TLS (S-IRON-GATE Phase 8). A client that dials Wotan at an address its certificate does not name sets `WOTAN_TLS_SERVER_NAME` to a name it does carry ([[Transport Cascade|Transport-Cascade]]). `scripts/run-runbook.py` can use an https Wotan (`UNHEADED_TLS_CA_CERT`); the Rust ebpf-collector has no TLS yet, so it cannot reach a TLS Wotan |
| Admin API | Still off unless Wotan runs with `--admin`; with auth on it needs an `admin` identity as well as the admin key |

A signed publish (`drift.*`, `config.*`) covers the sender Wotan authorized: with auth on, the caller's `sub`, so a signing publisher uses its identity as its display name (Heimdall: `heimdall`).

### Clients that are not Go

They mint the same tokens, byte for byte (Ed25519 is deterministic), and `tests/svctoken` holds them to it: Go makes a key pair at run time, the foreign minter signs, and the token must equal `auth.SignEdDSA`'s for the same claims and pass `auth.EdDSAVerifier`.

| Client | Minter | Identity and key |
|---|---|---|
| Rust `cmd/ebpf-collector` | `crates/svc-token` (ring) | `ebpf-collector`, on Wotan's allowlist and `auto_approve`; `AUTH_KEY_FILE`, else `/etc/unheaded/keys/ebpf-collector.key` (made by hand: no unit or compose service runs it). Token on every gRPC call (tonic interceptor) and HTTP request |
| `scripts/run-runbook.py` | `scripts/svc_token.py` (Python `cryptography`) | the key it is given: `AUTH_KEY_FILE` as the name it is filed under (a Champion run is `zhen-agentd`), else the operator's CLI key as `unheaded-cli`; `RUNBOOK_PROGRESS_IDENTITY` overrides the name. An `https://` `RUNBOOK_PROGRESS_WOTAN` is TLS 1.3 only, checked against `UNHEADED_TLS_CA_CERT` (else the system roots) |
| `cmd/demo-trace-injector` | `pkg/wotan-client` | `unheaded-cli` (an operator's demo tool) |
| `curl` | `unheaded token --aud wotan` prints one 5-minute token from the CLI's key | `unheaded-cli`: `curl -H "Authorization: Bearer $(unheaded token --aud wotan)" ...` |

A missing key is one warning and calls without a token, as for the Go clients. Still anonymous: the `curl`s in `scripts/bare-metal/validate-cross-host.sh` and `runbooks/wotan/cluster-*` (their publishes send a `sender_id` body Wotan does not read, and `cluster/promote` is the admin API); `scripts/demo-start.sh` only reads the open `/health`. None of the Rust clients speaks TLS yet (Phase 8).

## Client certificates

A listener of ours takes a program's word with two proofs (ADR-168 D5, D8): a certificate the deployment CA signed, and, for what needs an identity, the service token. `config/tls/links.yaml` lists every link and whether its caller shows one; `scripts/check-mtls-links.sh` holds it to the configuration.

| Setting | Values | Default |
|---|---|---|
| `UNHEADED_TLS_MTLS_ENABLED` | `true`: a service refuses the connection of a caller without a certificate; a front (dashboard, board, wiki, Tyrin, the issuer) serves its pages to anyone and wants one for its gated routes. `ask`: the certificate is asked for, counted and logged, and nothing depends on it. `false`: not asked for. Any other value stops the start | `true` |
| `UNHEADED_TLS_CLIENT_NAMES` | DNS names of the certificates that may call, separated by commas: `web-01.example.com` is that name, `*.example.com` any one label before it. Only DNS names count, never the subject. `localhost` is refused: every certificate of `cert-gen` carries it | unset: every certificate of the CA |
| `UNHEADED_TLS_CA_CERT` | the CA file both sides trust | none: with TLS on it must be set |
| `UNHEADED_TLS_CLIENT_CERT`, `UNHEADED_TLS_CLIENT_KEY_FILE` | the pair this program shows as a client | its listener's pair, if it has one |

- **A gated route** (the board's `/api`, `/metrics` of the four pages) opens without a login to a client that shows a certificate, is inside `AUTH_ANONYMOUS_FROM` and came directly. A certificate on a proxy's connection is the proxy's: it opens nothing for the proxy's clients, and Traefik has none. With no network named, no certificate opens these routes. `/metrics` of the other services and of the issuer opens the same way, and there an unset list means any network but a declared proxy's address. The compose services with this gate ship the list (logstore-writer has none: any certificate of the CA reads its `/metrics`); the host units of the services and of the issuer do not: name the networks in the service's env file to close it to the rest.
- **Without TLS on the listener** nobody can show a certificate: a service's `/metrics` then opens by network alone, to everybody where `AUTH_ANONYMOUS_FROM` is unset, and the service says so at start. A list that cannot be read opens `/metrics` to nobody.
- **`ask` and `false`** open the gated routes by network alone. The service warns at start, `unheaded_tls_mtls_mode{mode}` says which, `unheaded_auth_source_gate_opened_total{by="network"}` counts each request, and `MTLSNotRequired` is in the daily digest.
- **A board or a `/metrics` for everybody** needs `UNHEADED_TLS_MTLS_ENABLED=ask` or `false` on that service.
- **A browser** may offer a personal certificate of another CA. The page loads: it counts as no certificate. A browser offers only certificates of the CAs the server names, so most ask the person nothing.
- **A name list holds the service's own name too**, or its health check is refused: that shows the listener's own certificate.
- **A changed CA file or name list** is read at the next start. The names are checked on every connection, resumed ones too.
- **Who called without one**: `unheaded_tls_client_cert_total{service,result}` and the log line `TLS client certificate`, with the caller's address and the certificate's DNS names.
- **Rolling it out**: first the new binaries, then the settings. A binary from before 2026-12-29 reads every value but `false` as `true`, so `ask` there REQUIRES a certificate. Then `ask`, certificates for the callers, a look at `result!="shown"` and at the log, and `true` last.
- **A scrape by hand**: `curl --cacert ca.pem --cert unheaded-cli.pem --key unheaded-cli-key.pem https://127.0.0.1:19000/metrics`.
- **Not covered**: the Well, ClickHouse, VictoriaMetrics, Alertmanager and the other software that is not ours, and our plain HTTP listeners. Each has its reason in `config/tls/links.yaml`.

## Browser login: the backend-for-frontend

Browsers never hold a bearer token ([ADR-103](../docs/adr/ADR-103-service-auth-token-distribution.md) §4). dashboard-backend (20000), kanban-app (20001) and, when its env file names an issuer, wiki-server (20002) each run `pkg/bff` (each page's own backend logs its users in, under its own cookie name). What follows is the default, where a session ends with the issuer's token; [Server-side sessions](#server-side-sessions) is the other mode, where it does not:

| | |
|---|---|
| Config | `AUTH_ENABLED=true` and `AUTH_ISSUER_URL` (compose: `http://auth:19020`; units: `https://%H:19020`). The issuer must list the service in `-audiences` (the compose service and `unheaded-auth.service` offer the same list, every login front in the tree; a test in `cmd/unheaded-auth` holds both to it) |
| `POST /auth/login` | `{"username","password"}` with `X-Requested-With: unheaded`. The backend posts it to the issuer's `/login` with `audience` = its own name, verifies the token against the JWKS, keeps it server-side, and sets the session cookie (per app: `__Host-unheaded_session_<service>`, `unheaded_session_<service>` under `AUTH_BFF_DEV_PLAINTEXT`; 32 random bytes): `HttpOnly; Secure; SameSite=Strict; Path=/`, `Max-Age` = the token's life (15 min). The response is `{sub, roles, expires_at}`, never the token |
| `GET /auth/me` | `{sub, roles, expires_at}` from the session, else 401 |
| `POST /auth/logout` | With `X-Requested-With`; deletes the session and clears the cookie |
| `GET /auth/auth.js` | The page script: login panel on a 401, who-am-I badge, `X-Requested-With` on every same-origin `fetch`. Served even with auth off (then `/auth/me` is 404 and nothing shows) |

- **Every cookie request re-verifies** the stored token against the cached JWKS, so a session ends with its token (15 minutes: every page then asks for the login again), at logout, and when the issuer stops publishing the key that signed it. Expired sessions are evicted every minute. The store is in memory (sessions do not survive a restart) and keyed by SHA-256 of the cookie value. This is the mode a front runs in while `AUTH_SESSION_STORE` is unset.
- **CSRF:** `SameSite=Strict`, plus a second guard: login, logout and every state-changing request that a session cookie authenticates need `X-Requested-With: unheaded` (403 without). Bearer-token callers are not affected.
- **Login rate limit** in front of the issuer's lockout (which only sees the backend's address): 10 attempts a minute per client address and username, 60 per client address. Then the failure budget: see [Login budgets](#login-budgets). A login always issues a new session id and drops a presented one.
- **Roles:** reads take `admin`, `operator`, `observer`, `viewer` or `service`; writes take `admin`, `operator` or `service`; `guest` gets nothing. The dashboard needs a login for every `/api/` call and WebSocket (its pages, scripts and styles stay open); the board stays publicly readable and needs an operator login to write. The compliance profile switch (`POST /api/v1/compliance/profile`) takes `admin` or `operator` only and records the login's `sub` as the change's actor.
- **WebSockets** authenticate by the cookie; on the dashboard a handshake from a foreign `Origin` is refused (403) before authentication.
- **Calling other services for a user:** the backend uses its own service token and signs the user into it as the RFC 8693 `act` claim (`auth.WithActor`; `bff.AuthorizeOutgoing` also sets `X-Unheaded-On-Behalf-Of`). The receiver sees `Identity.Extra["act"]`; it grants nothing and is for audit records, except at zhen-agentd, which takes it as the person from the fronts it names and refuses it from any other caller ([the Zhen web UI's front](#the-zhen-web-uis-front)).
- **Decision trail:** refusals reach the service's journal. `AUTH_AUDIT_LOG=/var/log/unheaded/<name>/auth-audit.log` in the unit's env file keeps every decision there instead (each packaged unit declares that directory); the file rotates at 64 MiB and keeps 7 generations, 512 MiB at most, oldest dropped. `AUTH_AUDIT_LOG=/dev/stdout`, `/dev/stderr` or `/dev/fd/N` is the service's own stream instead (a container with a read-only filesystem logs that way): written as it is, never rotated, no directory opened. For a file, the last part of the path must be the file itself: a symbolic link there is refused at start with a line that names the path and the link's target (the directory may be a link), and so is anything but a regular file (`/dev/null` too, by name or as the stream's descriptor; a stream that is a directory or not open for writing likewise). The refusal ends "or leave AUTH_AUDIT_LOG unset to write to the journal". The service must be able to read, search and write the directory. One process has one audit trail per destination, and a file is one destination under every name (a linked directory, a hard link): every part of a service that records a decision (the HTTP chain, the gRPC path, the service's own checks) gets the same logger from `auth.NewServiceAudit`, with one file and one lock behind it, and no program opens the file for itself (a test over the tree holds that). Two processes on one path are not supported and lose events at a rotation; nothing refuses it. A directory replaced under a running service is followed at the next rotation, said in the journal once the trail has moved, and counted in `unheaded_auth_audit_directory_replaced_total` (no alert rule yet). On `/metrics`: `unheaded_auth_audit_lines_total` (lines written whole, to a file, a stream or stderr), `unheaded_auth_audit_write_failures_total` (lines that could not be written; `AuditWriteFailing` mails), `unheaded_auth_audit_files_open` (rotating audit files the process holds open: 1 where the setting names a file, 0 for a stream or unset). Each event is one `write` of one line, made before the request goes on; nothing is buffered. Details: `pkg/auth/README.md`.
- **Issuer over TLS:** the BFF reaches the issuer with the system roots plus the deployment CA when `UNHEADED_TLS_ENABLED=true` (compose: `https://auth:19020`, Secure cookie). `AUTH_BFF_DEV_PLAINTEXT=true` (or dashboard-backend `-dev-plaintext`) remains for a stack without TLS: it drops `Secure` and allows a plain-http issuer; without it a plain-http issuer off loopback refuses to start.
- The login speaks this issuer's `POST /login`. Another OIDC provider would need an authorization-code flow in `pkg/bff`, which is not built.

## Server-side sessions

Off unless a front's environment sets `AUTH_SESSION_STORE` ([ADR-114](../docs/adr/ADR-114-user-authentication-for-every-web-page.md) N5, amendment 2026-11-21; decision pack 2026-11-18, row 44). The compose file passes it to dashboard-backend and kanban-app (empty: off), with each front's own role password (`BFF_DASHBOARD_BACKEND_PASSWORD`, `BFF_KANBAN_APP_PASSWORD`) and `AUTH_SESSION_WELL_SSLMODE` defaulting to `verify-full`; wiki-server reads it from `/etc/unheaded/wiki-server.env` (keep that file 0600: it then holds a password). **On west since 2026-12-11** for all three (`AUTH_SESSION_STORE=well` in `/etc/unheaded/compose.env` and in the wiki's env file); undo: remove the line and recreate or restart the front. It applies to every `pkg/bff` front. Two more can be given it since 2026-12-24 and are on nowhere yet: Tyrin, which always was a `pkg/bff` front and lacked only a Well role (migration 076), and the Zhen web UI, whose front (`cmd/zhen-ui-front`) now logs people in when its env file names an issuer ([the Zhen web UI's front](#the-zhen-web-uis-front)). Without that the Zhen app has its own login and still asks again after 15 minutes. On west it is on for all five fronts since 2026-12-24 (Tyrin and the Zhen web UI that day).

With it on, a login is a row in the Well instead of a token held in memory. The front checks the issuer's token once, at login, and drops it. The browser's cookie is 32 random bytes; the row is found by the SHA-256 of that value, and neither the value nor a token is stored. A session then ends when unused for the idle time, at its maximum age whatever its use, or when revoked. Restarting a front no longer logs anyone out.

### Keys (a front's environment)

| Key | Default | Meaning |
|---|---|---|
| `AUTH_SESSION_STORE` | unset | unset: in memory, ending with the token (the section above). `well`: rows in the Well. `dev-memory`: the same lifetimes in the front's own memory, for a development stack without a Well; it must be named, logs a warning at start, and nothing outside the process can list or revoke such a session. Anything else: the front does not start. There is no value that tries the Well and settles for memory |
| `AUTH_SESSION_IDLE` | `30m` | A session unused this long ends. Each use moves the end forward, never past the maximum age. At least `1m`, at most the maximum age |
| `AUTH_SESSION_MAX_AGE` | `12h` | A session ends this long after login whatever its use. At most `744h` (31 days; the table refuses more) |
| `AUTH_SESSION_RETENTION` | `24h` | How long an ended session stays on record (`unheaded session list --all`) before its front deletes it. At most `2160h` (90 days); `0` is the default, like unset |
| `AUTH_SESSION_MAX_PER_USER` | `10` | One user's live sessions on this front. A login past it is not refused: that user's oldest session is ended (recorded as `limit`). So one account cannot fill the front, and a user can always log in. `1` to `1000`, and no more than the front's own cap |
| `AUTH_SESSION_MAX_CLOCK_SKEW` | `2m` | How far this host's clock may be from the Well's when a session starts. Past it every login answers 503 and the log says `clock skew`: the front's clock is what later decides when the session ends, so a front with a wrong clock starts none. `1s` to `1h` |
| `AUTH_SESSION_MISS_BUDGET` | `30` | How many unknown or ended session ids one client address may present in a minute. Past it, an id this front has not lately seen live is answered 401 without asking the Well (see "Floods" below). `1` to `100000` |
| `AUTH_SESSION_WELL_PASSWORD` | none | The password of the front's own Well role. Required with `well`; there is no default |
| `AUTH_SESSION_WELL_DB` | `unheaded_app` | The database holding `bff_sessions` |
| `AUTH_SESSION_WELL_SSLMODE` | `verify-full` | How the Well's certificate is checked for this store. `verify-full` or `verify-ca`, with the CA in `WELL_SSLROOTCERT`. `require` and `disable` are taken only for a Well on this host (a loopback address, `localhost`, a socket directory). This is not the front's `WELL_SSLMODE`, which the compose file gives every service as `require`: what the Well answers here decides who is logged in, so a server that merely answers is not enough |
| `AUTH_SESSION_WELL_DEV_UNVERIFIED` | unset | `true` admits `AUTH_SESSION_WELL_SSLMODE=require` to a Well on another host, for a development stack with no CA. It logs a warning at every start. It never admits `disable` |
| `WELL_HOST`, `WELL_PORT`, `WELL_SSLROOTCERT` | as for the front's other Well use | Which Well, and the CA that signed its certificate (on west `/etc/unheaded/well-tls/ca.crt`) |

Durations are Go's (`45m`, `8h`). A value that cannot be read, or any of these limits set while `AUTH_SESSION_STORE` is unset, stops the front from starting: a limit that silently did not apply would be worse.

Two combinations are refused at start, where they used to be a warning or nothing:

- `AUTH_BFF_DEV_PLAINTEXT=true` (or dashboard-backend's `-dev-plaintext`) with `UNHEADED_TLS_ENABLED=true`, in any session mode. The switch drops `Secure` and the `__Host-` prefix from the cookie; beside TLS it is a mistake.
- `AUTH_BFF_DEV_PLAINTEXT=true` with `AUTH_SESSION_STORE=well`: a cookie that lasts hours is not sent without `Secure`. A stack without TLS uses `dev-memory`.

- **The Well role is not a key.** A front logs in as `bff_` plus its own name with `-` as `_`: `bff_dashboard_backend`, `bff_kanban_app`, `bff_wiki_server` (migration 055), `bff_tyrin`, `bff_zhen_ui_front` (migration 076). Each role is granted one view, `bff_sessions_own`, which shows and accepts only the rows of the front the role is named after (migration 056). One front's password therefore cannot read, forge or end another front's sessions, and no front can touch the table itself. Set the passwords with `scripts/well/set-role-passwords.sh` (`BFF_DASHBOARD_BACKEND_PASSWORD`, `BFF_KANBAN_APP_PASSWORD`, `BFF_WIKI_SERVER_PASSWORD`, `BFF_TYRIN_PASSWORD`, `BFF_ZHEN_UI_FRONT_PASSWORD`), then give each front its own as `AUTH_SESSION_WELL_PASSWORD`. For the two host units of 076, `scripts/write-front-session-env.sh tyrin|zhen-ui-front` copies it from `/etc/unheaded/compose.env` into the unit's env file without showing it. The file ends 0600 root whatever its mode was (only systemd reads it, as root); the one it replaces is kept in `/var/backups/unheaded-env` (0700; `--backup-dir` for another), passwords included. `--off` takes out every `AUTH_SESSION_*` line, the limits too, and at the Zhen front the issuer, its CA and the Well's address with them. A password with a character that systemd, compose or a shell alters (a quote, `$`, a newline, white space and the like) is refused.
- **The cookie** keeps its name and stays `HttpOnly; Secure; SameSite=Strict; Path=/` with the `__Host-` prefix. It has no `Max-Age` any more: the server ends the session, and the browser drops the cookie when it closes.
- **Every request with a session cookie reads the row**, so an expiry or a revocation holds on the next request. Nothing is cached. A use is written at most once a minute per session, so the idle time is exact to within a minute. A client that hangs up mid-request does not cancel the read (it has its own 5 s deadline).
- **A page that polls never idles out.** The dashboard polls its API, and each call is a use: an open tab keeps its session until the maximum age (12 h), not the idle time. The idle time ends a session whose tab was closed or whose machine slept.
- **A session of one front is not a session anywhere else**: by the view in the Well, and again in the front, which believes a row only if it names this front and sits under the key it asked for.
- **Roles** are read from the issuer's token at login and fixed in the row. A role name the row cannot hold (anything but a lower-case letter followed by up to 31 of `a-z 0-9 _ -`) is dropped at login, with a warning in the front's log: a role not held grants nothing. More than 16 roles refuses the login (502).
- **`/auth/me`** also answers `absolute_expires_at`.
- **Bounds:** at most 10,000 live sessions per front (a login past that answers 503) and `AUTH_SESSION_MAX_PER_USER` per user on it; ended rows are deleted after the retention time, at most 1,000 a minute per front.
- **Floods.** A request with a well-formed session id nobody holds costs the Well one read. Each client address may present `AUTH_SESSION_MISS_BUDGET` such ids a minute (unknown, expired or revoked). Past that, an id this front has not seen live within the idle time is answered 401 unread, and one line a minute says so in the log. Ids the front has seen live, and the id of a login just made, are still read on every request as always: that memory admits a request to the read, it never stands in for it. After a front restarts it has seen nothing, so during a flood from a shared address people there log in once more.
- **Logs** name a session by its ID (the first 16 characters of its hash). The cookie value, the issuer's token and passwords are never logged; a test drives every path with the log captured to hold that.

### Listing and revoking

`unheaded session` on a host that can reach the Well, logged in as `app_auth` (`AUTH_WELL_PASSWORD`, with `WELL_HOST` and the rest as for `unheaded apikey`). That role can read sessions and set `revoked_at`; it cannot create one.

```bash
unheaded session list                          # every session not revoked: ID, subject, front, state, last used, expires
unheaded session list --subject dev --all      # one user's, revoked ones included; -o wide|json|yaml
unheaded session revoke 3f9c2a1b7d4e6f80       # one session, by the ID the list shows
unheaded session revoke-all --subject dev      # every session of one user, on every front
unheaded session revoke-all --subject dev --front kanban-app
```

The ID is the first 16 characters of the hash the row is stored under. It is not the cookie and cannot be turned into it. A revoked session is refused on its next request and the browser is shown the login.

- **STATE is by the clock of the host the command runs on.** The clock that decides is the front's. So `list` shows every session not revoked, marking as `expired` the ones past their expiry by this host's clock and showing the expiry itself; it hides none of them, and `revoke` and `revoke-all` act on every session not yet revoked, expired-looking or not. `--all` adds the revoked ones.
- **What ended a session is on its row** (`-o wide`, `-o json`: `revoked_by`): `logout`, `login` (a new login in the same browser replaced it), `limit` (the per-user cap), or `cli:` and the operating-system user and host the command ran as. That last is a note, not a proof: anyone holding `app_auth`'s password can write any name. The Well does refuse a front that writes a `cli:` actor.
- **There is no command that revokes everyone's sessions.** `revoke-all` takes one user. To end every session of a front at once, the table's owner can: `UPDATE bff_sessions SET revoked_at = now(), revoked_by = 'cli:<you>' WHERE front = '<front>' AND revoked_at IS NULL` as `well_app_owner`, or unset `AUTH_SESSION_STORE` and restart.

**What a revocation does not reach:** a WebSocket that is already open. The dashboard checks the session when the stream is opened and not again, so a stream opened before the revocation (or before the session ran out) keeps delivering until it closes; reopening it needs a live session. This was already so with token-bound sessions. Restart the front to cut open streams at once. The board's stream asks every 5 minutes whether its login, session or certificate still holds, which does not count as use of the session, and ends when it does not; the dashboard's log stream ends after 5 minutes and is asked for again.

**A session no longer ends with the issuer's token, so two things that used to happen by themselves within 15 minutes are now yours:**

- After `unheaded-auth user del <name>` or `user passwd <name>`: `unheaded session revoke-all --subject <name>`.
- After changing a user's roles: the same. Roles are read at login and fixed in the row; the user logs in again with the new ones.

### When the Well is down

- **Nobody can log in:** `POST /auth/login` answers 503 `sessions_unavailable` (the panel says "Login is unavailable (HTTP 503)").
- **A logout cannot end the session:** `POST /auth/logout` clears the browser's cookie and answers 503 `logout_incomplete` instead of 204, and the page says so. The row is still live until it runs out idle, for anyone who copied the id; revoke it when the Well is back if that matters.
- **Nobody stays logged in on faith:** a request with a session cookie is treated as having no session, reads included, until the Well answers again. The dashboard, where every read needs a login, cannot be read by a browser meanwhile. The board's public reads go on. Service tokens are not affected; API keys are if their store is the Well too.
- **No session is lost:** when the Well is back, a session that is still inside both its limits works again. The clock did not stop: one that ran out during the outage is gone.
- **Nothing can be revoked** during the outage (`unheaded session` needs the Well), which is why nothing is accepted during it.
- **At start:** a front whose Well does not answer starts anyway, accepts no session and no login, and retries every second, then less often, up to every 30 seconds. A front whose Well answers and refuses (wrong password, missing role, migrations 055 and 056 not applied, a weak `sslmode`) does not start, and its log says which.

### Switching it on

1. Apply migrations 055 and 056, and 076 for Tyrin or the Zhen front (`scripts/well/batch-apply.sh`; `--dry-run` first).
2. Set the role passwords (`scripts/well/set-role-passwords.sh`) and make room in the Well's connection budget: each front opens at most 2 connections ([[The Well|The-Well]]; the budget table in `docs/architecture/THE_WELL_OPERATIONS.md`).
3. Give each front `AUTH_SESSION_STORE=well`, its `AUTH_SESSION_WELL_PASSWORD`, and the Well's CA as `WELL_SSLROOTCERT` (unit: the env file; compose: `environment:`, with the CA file mounted), with `WELL_HOST` and `WELL_PORT` if it has none yet (wiki-server), and restart it. The default `verify-full` needs the Well's certificate to name the host the front dials (`postgres` in compose); where it does not, `AUTH_SESSION_WELL_SSLMODE=verify-ca` still checks the CA. Remove `AUTH_BFF_DEV_PLAINTEXT` if it is set. Everyone logs in once more.
4. Check: `unheaded session list` shows the login; `unheaded session revoke <id>` and the next click asks for the login.

To switch it off, unset `AUTH_SESSION_STORE` and restart the front: sessions are in memory again and end with the token. The rows stay until a front with the key set sweeps them.

Proof: `pkg/bff` and `pkg/bff/sessions` tests (on memory, held to one contract with the Well's store); `scripts/well/test-bff-sessions.sh --with-go` for the table, the view, the grants and the Well's store on a throwaway server; `scripts/well/test-bff-front-roles.sh --with-go` for migration 076 and for Tyrin's and the Zhen front's own logins against such a server (a session outlives a restart of the binary, ends on a revocation and on logout).

### The Zhen web UI's front

`cmd/zhen-ui-front` ends TLS in front of the Zhen app's Unix socket. With `AUTH_ISSUER_URL` in `/etc/unheaded/zhen-ui-front.env` it also logs people in with `pkg/bff`, exactly as the fronts above: the same routes under `/auth/`, the cookie `__Host-unheaded_session_zhen_ui_front`, the same session keys and limits, the same answers when the Well is down. Without the key the front logs nobody in: `cmd/zhen-app` behind it has no login and answers 401, and the Python app it replaces does its own (`raft/zhen_login.py`: 15 minutes, in the app's memory). Keys: `deploy/systemd/zhen-ui-front.env.example`.

- **Nothing under `/auth/` reaches the app**, however the path is spelled (a spelling that is not the plain one is 404). There is one login on the origin, so the two are one front for the login budgets.
- **The app keeps no session. The front names the person on every request it proxies** (`bff.ForwardIdentity`): `X-Unheaded-User` (the subject, percent-encoded), `X-Unheaded-Roles`, `X-Unheaded-Amr`, and `X-Unheaded-Act-Token`. The front deletes every `X-Unheaded-` header a client sends first, and the app believes these only of a peer the kernel names as the front's account (`SO_PEERCRED`: the group of the socket's setgid directory, and not the app's own account); the front's own cookies are not passed on. Nobody logged in: no header, and the app's own guard answers (401 on what needs a login).
- **`X-Unheaded-Act-Token` is the front's own service token** for zhen-agentd (audience `zhen-agentd`, five minutes, minted for each request), with the person as its signed `act` claim, roles and amr with it. The app presents it as its bearer. It replaces the person's own issuer token, which is why a login no longer lasts 15 minutes.
- **zhen-agentd takes that token as the person's only from a front it names**: `ZHEN_UI_FRONTS=zhen-ui-front` in `/etc/zhen-agentd.env`, with the front in `AUTH_ALLOW_CALLERS` and its `.pub` in the trust directory. The handlers then see the person (a held call binds to `ui:<person>`, as before), and the person's roles are held to the rules of every other caller: a reader does not write, a guest gets nothing, a claimed `service` role is dropped, and the front's token with no person in it is refused. Set the two together: a caller that is let in, names a person and is not on the list is refused (403, an audit record, and one line a minute in the journal naming the key to set), never served as itself. A front is in `ZHEN_UI_FRONTS` or in `ZHEN_REVERT_FRONTS`, not both; a list that cannot work stops the daemon at start.
- **The front asks before it logs anyone in.** `GET /api/v1/whoami` at zhen-agentd (`ZHEN_AGENTD_URL`, default `http://127.0.0.1:20111`) with a token that names a probe person, `zhen-ui-front-probe`: only the answer "that person" counts. Another answer at start (the front not named, not let in, or a daemon from before `ZHEN_UI_FRONTS`, which would serve every person as the front) stops the front with a line that says what to set. No answer does not stop it. While it runs, a yes is asked for again after a minute and a no after five seconds; without a yes a login answers 503 and nobody is named to the app. A daemon that is busy (429), not ready (5xx) or silent has not taken its yes back: the last one holds for 15 minutes from when it was given, the question is put every five seconds, and the journal says so. After that nobody is logged in until it answers. Any other answer (401, 403, somebody else's name) ends the old yes at once. The daemon limits by address and before it knows who asks, so any program on the host can make it busy. Sessions are not lost by any of this.
- **What is on record.** zhen-agentd writes each decision about a person under the person's name, with the front in the reason (`via zhen-ui-front`), to its auth audit trail (`AUTH_AUDIT_LOG`; unset, refusals only, in the journal). The same request has a record of the front too, as the caller.
- **Up to five minutes, and roles until the session ends.** A logout or a revocation ends the session on the next request at the front; a token the front minted just before is still good at zhen-agentd until it runs out, five minutes at most, and may be used more than once until then. The roles zhen-agentd judges by are the session's, read at login: after changing a user's roles or removing an account, `unheaded session revoke-all --subject <name>`, or the old roles hold until the session ends (12 hours at most).
- **What this trusts is the front's key** (`/etc/unheaded/keys/zhen-ui-front.key`): whoever holds it can speak to zhen-agentd for any person with any role. The front already ended TLS and saw every password typed at it.
- **A write on the session cookie needs `X-Requested-With: unheaded`** (403 from the front without), as on every front; the page sends it. A script that logs in (`scripts/run-coding-gate-via-webui.sh`, `eval/memory-ablation/run.sh`) must send it too once the front does the login; they do not yet.
- **The password login only.** `AUTH_BFF_FLOW=code` and `AUTH_BFF_DEV_PLAINTEXT` are refused at start. An account whose login needs a security key cannot log in at this page (the page says so): it has no key step.
- **Failure budgets** are 3 and 5, the Zhen login's, not `pkg/bff`'s 2 and 6 (below).

## Login budgets

The issuer locks an address out after 12 failed logins for one username, or 30 across usernames, within 10 minutes (`cmd/unheaded-auth/lockout.go`; 10 and 25 until 2026-12-07). A host may change the three numbers in `/etc/unheaded/auth/lockout.conf` (below). Behind a login front the address the issuer sees is the front's, and every front on a host shares it, so those locks would fall on everyone at once. Each front therefore holds each *client* address to a budget of its own, charged before the issuer answers, and the budgets are sized so that their sum over all the fronts stays under the issuer's two limits: one client address runs out of tries on every front before it can lock anyone else out. Several client addresses together can still reach the issuer's lock.

| Front | Failures per client address and username | Failures per client address | Where the default lives |
|---|---|---|---|
| dashboard-backend (`pkg/bff`) | 2 | 6 | `pkg/bff/failures.go` |
| kanban-app (`pkg/bff`) | 2 | 6 | `pkg/bff/failures.go` |
| wiki-server (`pkg/bff`, when `/etc/unheaded/wiki-server.env` names an issuer) | 2 | 6 | `pkg/bff/failures.go` |
| tyrin (`pkg/bff`) | 2 | 6 | `pkg/bff/failures.go` |
| Zhen web UI: its front (`cmd/zhen-ui-front`, when `/etc/unheaded/zhen-ui-front.env` names an issuer). The app behind it (`cmd/zhen-app`) has no login. The Python app, on a host that still runs it behind a front without a login, does its own; one login, never both | 3 | 5 | `cmd/zhen-ui-front/login.go`; `raft/zhen_login.py` is held equal by `raft/tests/test_zhen_login.py` |
| **Sum** | **11** (issuer: 12) | **29** (issuer: 30) | |

All of them count a failure for 10 minutes. The numbers were 2 and 9 for the two `pkg/bff` fronts and 5 and 5 for Zhen until the wiki became a fourth front and the sums reached 11 and 32; each front was shrunk to fit (decision pack 2026-11-18, row 28). Tyrin made a fifth front on 2026-12-07 (sums 11 and 29). For a few hours the `pkg/bff` fronts went to 1 and 4; then Stevie ruled (ask 42) to raise the issuer's limits instead and let the host set them: the issuer is at 12 and 30, and the fronts are back at 2 and 6.

The issuer keeps at most 10,000 such counts. When the table is full it makes room for 100: expired counts go first, then counts still under their limit, the oldest first, and only when there are none left the lockouts that end soonest. A flood of addresses therefore does not lift a lockout.

### The host's lockout file

`/etc/unheaded/auth/lockout.conf` (the compose stack mounts `/etc/unheaded/auth` read-only and sets `AUTH_LOCKOUT_FILE`; the host unit reads the default path):

```
# key = value; all three optional. A remark needs a line of its own.
# Failed logins per username and address, 3..1000:
pair_failures = 12
# Per address across usernames, pair_failures..1000:
source_failures = 30
# How long a failure counts, 1m..24h:
window = 10m
```

The issuer **refuses to start** if the file is not a regular file owned by root, if group or others can write it, if it is over 4 KiB, or if any key is unknown, repeated or out of bounds: limits nobody but root could have set. It checks owner and mode on the file it opened, so there is no gap between the check and the read. No file means the defaults. Values under the defaults are taken, with a warning: the fronts' budgets above are sized to the defaults, and under them one client spending every front's budget can lock others out again. The issuer logs the limits it runs with at start.

- **Keys.** `AUTH_BFF_USER_LOGIN_FAILURES` and `AUTH_BFF_CLIENT_LOGIN_FAILURES` in a front's environment (unit env file, compose `environment:`) set that front's two budgets; unset, the defaults above apply. The Python Zhen app reads the same two keys; `cmd/zhen-app` reads neither. A value that is not a positive integer, or a username budget above the client budget, is refused: a `pkg/bff` front does not start, and the Python Zhen app answers every login 503 with the reason. No shipped unit or compose service sets them.
- **If you change one,** keep both sums under the issuer's limits yourself: nothing at run time can see the other fronts' settings. A host with fewer fronts has room to raise them (two `pkg/bff` fronts alone: 4 and 12). One thing is refused whatever the file: a front whose own budget alone reaches the issuer's default limit (`IssuerPairLockout`, `IssuerSourceLockout` in `pkg/bff/failures.go`) does not start (the Python Zhen app answers logins 503).
- **Behind a declared proxy each client has its own budget.** `pkg/bff` counts the client a proxy in `HTTP_TRUSTED_PROXIES` names, an IPv6 network of `HTTP_CLIENT_IPV6_PREFIX` as one ([[Behind a proxy|Behind-A-Proxy]]). Through a proxy nobody declared no sign-in is taken (403), so it spends no budget. A proxy that adds no forwarding header cannot be told from a local client: its users share one budget, and six wrong logins in ten minutes lock that front's login for all of them until they age out. The Zhen web UI's front (`zhen-ui-front`) hands the app the client's address in a header only it can set.
- **A new front is counted without a list.** `cmd/unheaded-auth` `TestLoginFronts_BudgetsFitTheIssuerLockout` reads every binary that builds a BFF from the Go source (`pkg/bff/bfftest.GoFronts`), with zhen-ui-front at its own two numbers, and fails with the fronts and both sums in the message when they reach the issuer's limits. A front that is not Go is caught by the key it reads: a source file outside Go that names `AUTH_ISSUER_URL`, or a shipped unit or compose service that sets it, must be accounted for in that test file or it fails. `raft/tests/test_zhen_login.py` holds the same sum from the Python side.
- **What that test cannot see.** It reads the repository. A budget set in a host's env file (`/etc/unheaded/*.env`), a drop-in or a compose override is not counted: the sums are then the operator's to keep. It refuses an override in any shipped unit (`Environment=` in either spelling) or compose file. And it counts a binary once: two instances of one front on a host each spend the budget.
- **The issuer's own limits** have no environment variable: the defaults are constants in `cmd/unheaded-auth/lockout.go`, and a host changes them in `lockout.conf` (above).

## Canary keys

A canary is a `uhk_` key nobody is ever given: a decoy plants it where an intruder looks (the web persona's `.env`, ADR-154, [[Tripwire]]). Every service refuses it exactly as it refuses a key nobody has (the same 401, the same body), so whoever holds it learns nothing; and it reports the use at once.

| | |
|---|---|
| File | `AUTH_CANARY_FILE`, default `/etc/unheaded/auth/canary.sha256`: one lower-case hex SHA-256 a line, `#` comments; root-owned, 0644 |
| Where it is checked | before every authenticator in `NewServiceChain`, so with any key store and with none; in any header, and in the query |
| What a hit does | 401 as for an unknown key; `unheaded_auth_canary_used_total{service}` +1; an audit event `auth.canary_used` with the service, path, method and source address, never the key |
| Missing file | no canaries; the service logs it once and starts |
| Malformed file at start | the service refuses to start |
| Changed file | picked up within 10 s, no restart; a rewrite that is malformed is logged and the last good set kept |

Adding one: the decoy writes its key's hash beside the key (`/var/lib/unheaded/honeypot-persona/<name>/canary.sha256`); append that line to the host's file:

```bash
sudo install -d -m 755 /etc/unheaded/auth
sudo sh -c 'cat /var/lib/unheaded/honeypot-persona/web/canary.sha256 >> /etc/unheaded/auth/canary.sha256'
```

A service whose own config is in a container needs the file mounted at the same path, or `AUTH_CANARY_FILE` pointing at it. The alert is `CanaryKeyUsed` (`monitoring/prometheus/rules/decoys.yml`), mailed at once.

## The issuer as a provider to the fronts (S-FEDERATE, built 2026-12-11, off as shipped)

ADR-158 build order 1: the issuer serves the authorization code flow with PKCE to the Kingdom's own fronts, so a browser types its password at the issuer's page and never at a front. Nothing changes until a host writes the clients file; without it `/authorize` and `/token` answer 404 and `POST /login` works as before.

| | |
|---|---|
| Clients file | `AUTH_CLIENTS_FILE`, default `/etc/unheaded/auth/clients.yaml`, mode 0600 (refused when group or others can read it), strict YAML: `clients:` a list of `id` (the front's service identity) and `redirect_uris` (1 to 8 exact `https://host[:port]/path`; `http` only with `-dev-plaintext`; no fragment, wildcard or credentials). A missing file is no clients. No request ever adds a client |
| Start-up checks | each client id must be one of `-audiences` (its tokens name it), and the fronts' public keys must be in `AUTH_TRUST_DIR` (default `/etc/unheaded/trust.d`) |
| `GET /authorize` | `response_type=code`, `client_id`, `redirect_uri` (byte-for-byte equal to a registered one), `state` (required, 1 to 512 visible ASCII bytes), `code_challenge` (43 characters) with `code_challenge_method=S256` (`plain` refused); each parameter once. Every refusal is a page at the issuer: it never redirects with an error |
| Login page | the issuer's own (`html/template`, no inline script; CSP `default-src 'none'`, `script-src 'self'`, `form-action` the issuer and the client's registered origin, `frame-ancestors 'none'`). A login-CSRF cookie (`__Host-unheaded_authz`, HttpOnly, Secure, SameSite=Lax) lives with the request (10 minutes, one use). The password, then the security key when the user's roles ask for one (the same rules and lockout windows as `/login`; the source is the browser's address) |
| Code | 256 random bits, kept only as its SHA-256, 60 seconds, one use, bound to the client, the redirect URI, the challenge, the user, the roles, `amr` and `auth_time`; at most 10,000 open |
| `POST /token` | form body: `grant_type=authorization_code`, `code`, `redirect_uri`, `code_verifier`. The front proves itself with its own service token (`Authorization: Bearer`, audience `unheaded-auth`); there is no client secret. A token that is not the code's own front's is refused (401) without spending the code. A code presented twice is refused, logged as `auth.code_replayed` and counted: the first token stands until it expires (15 minutes) |
| Discovery | with clients: `authorization_endpoint`, `token_endpoint` (`/token`), `response_types_supported: ["code"]`, `grant_types_supported: ["authorization_code"]`, `code_challenge_methods_supported: ["S256"]` |
| Metrics | `unheaded_auth_authorize_total{result}`, `unheaded_auth_codes_total{result}` |

No issuer-side browser session: going from one front to another asks for the login again, as today (S-FEDERATE Step 22). No code, verifier, CSRF token, ticket or token is ever logged.

**A front in code mode** (`pkg/bff`, the dashboard, the board, the wiki server, Tyrin): `AUTH_BFF_FLOW=code` (unset, empty or `password` is today's password login; anything else stops the front) and `AUTH_BFF_REDIRECT_URI`, its own `/auth/callback` exactly as the clients file registers it (absolute https). At start the front reads the issuer's discovery once and refuses to start unless both endpoints are on the issuer's own origin; it needs its service key (`AUTH_KEY_FILE`) to prove itself at `/token`. `GET /auth/start?return=/path` keeps the state and the PKCE verifier on the front behind a random handle in a cookie (`__Host-unheaded_login_<front>`, HttpOnly, Secure, SameSite=Lax so it comes back with the issuer's redirect, 10 minutes, one use) and sends the browser to `/authorize`; `GET /auth/callback` checks the state, redeems the code and makes the same session a password login makes, then returns to the path, kept on the front's own origin (anything else is `/`). `POST /auth/login` and `/auth/mfa` answer 404 in code mode, and `auth.js` turns **Log in** into a link to `/auth/start` (`/auth/me` says `"login":"code"`). Compose passes `AUTH_BFF_FLOW` and, per front, `DASHBOARD_BFF_REDIRECT_URI` / `KANBAN_BFF_REDIRECT_URI`.

**Security keys with the page at the issuer:** the assertion is made on the issuer's page, so its origin is the issuer's. `AUTH_WEBAUTHN_ORIGINS` lists the issuer's origin (and the fronts' own while any front stays in password mode, which relays assertions made on its page); every origin must be on or under `AUTH_WEBAUTHN_RP_ID`.

## Replacing it with another IdP

Any OIDC provider that signs with Ed25519 (EdDSA) and publishes discovery and a JWKS plugs in the same way: point `AUTH_OIDC_ISSUER_URL` at it and put the role names in a `roles` claim. Authentik or Keycloak would be new third-party services (own nologin account, pinned image, ADR-004 review).

---

> **Source:** [cmd/unheaded-auth/](../cmd/unheaded-auth/) · [ADR-103](../docs/adr/ADR-103-service-auth-token-distribution.md) · [S-IRON-GATE Phase 4](../docs/battle-plans/S-IRON-GATE-battle-plan.md)

## East (S-EAST-AUTH, 2026-12-07)

East's dashboard-backend and kanban-app run the repository's units with `AUTH_ENABLED=true` and TLS (Kingdom audit KA-06). West's issuer listens on loopback, so east sets `AUTH_ISSUER_URL` empty: no browser login there, service tokens and API keys only. `AUTH_ANONYMOUS_FROM=192.168.13.2/32,fd00:dead:beef::1/128` lets west's scrapes and reads in without a credential; any other caller needs one, and every write does. Their keys were made on east (`/etc/unheaded/keys`), and `trust.d` is empty: no service may call them yet. East's 1.0.0 Cuirass, which had no auth and no LXD to manage, was disabled 2026-12-07 (Stevie, ask 30; unit kept, its text in `/var/backups/east-auth-2026-12-07/`, scrapes removed): plan 6 brings a Cuirass back. Rollback: `systemctl disable --now unheaded-{dashboard,kanban}; systemctl enable --now unheaded-{dashboard-backend,kanban-app}` (the 1.0.0 units and binaries are kept), and the dashboard's scrape back to http.
