# Security keys

An administrator logs in with a password and then a security key (ADR-157). The built-in issuer (`cmd/unheaded-auth`, [Service-Auth](Service-Auth)) checks the key with its own WebAuthn verifier (`pkg/webauthn`, standard library only); the fronts (dashboard, kanban, the wiki, Tyrin, anything on `pkg/bff`) only relay. West's issuer and fronts run builds that have it, with the defaults below. Whether a person has a key enrolled is in the users file: `user key list` (below).

| | |
|---|---|
| Who needs a key | Users holding a role in `AUTH_MFA_ROLES` (default `admin`). Everyone else logs in as before. |
| Keys per login | `AUTH_MFA_MIN_KEYS` (default 1, at most the number of keys one user may hold, `maxKeysPerUser` in `cmd/unheaded-auth/users.go`): one assertion from that many different enrolled keys. |
| Algorithms | ES256 (P-256) and EdDSA (Ed25519). No attestation is asked for or kept. |
| Relying party | `AUTH_WEBAUTHN_RP_ID` (default `demo.unheaded.org`); changing it means enrolling every key again. |
| Origins | `AUTH_WEBAUTHN_ORIGINS`, exact `https://` origins, each under the RP ID (default `https://<rp id>`). |
| State | `AUTH_STATE_DIR` (default `/var/lib/unheaded/auth`, 0700, the issuer's): `mfa-state.json` (each key's signature counter and last use), `enrol-codes.json` (hashes only), `mfa-resets.json` and `users-seen.json` (what the issuer has already told in its log). Compose: volume `auth-state`. |
| Keys themselves | In the users file, beside the password hash: credential id, public key, algorithm, whether the key verified its user, name, date. |

To switch the second step off: `AUTH_MFA_ROLES=none` and recreate the issuer. Empty or unset is the default (`admin`), never off.

## Logging in

1. The password, as before. For a user who needs a key the issuer answers with a ticket (two minutes, one use) and the options for `navigator.credentials.get`; the front keeps the ticket under a cookie of its own (HttpOnly, Secure, SameSite=Strict) and gives the browser only the options.
2. The browser asks for the key (`auth.js`), and the front posts the assertions to the issuer's `/login/mfa`.
3. The token carries `amr` (`pwd`, then `hwk`) and `auth_time`. `/auth/me` shows `amr`.

A failed key step costs what a wrong password costs: the password step's charge stays until the key step succeeds (front budgets and the issuer's lockout, [Service-Auth](Service-Auth)). If the issuer does not answer the key step, or answers with an error of its own (5xx), the front gives its charge back and answers 502 `issuer_unavailable`, as at the password step; the page says that login is unavailable, not that the key failed.

A user who needs a key and has fewer than `AUTH_MFA_MIN_KEYS` gets a token with no role and `extra.mfa: enrol`: good for enrolling a key and nothing else.

## Enrolling

In the browser: the badge's **Security keys** button opens the "Add a security key" window. It says the steps, the host command that gives the one-time code (with the user's name; the users file is left as "the deployment's users file", since it differs per deployment), and that a second key needs a touch of the first. The user types the password again, then touches the new key.

The window names the keys already enrolled only after the password is typed: the issuer's `/login` answers a right password of a user who needs a key with `key_names`, and the front passes them on from `/auth/keys/begin` (a session and the password), never from the login itself. Someone who knows only a user name learns nothing; someone who has the password already gets each key's credential id in the key step's options. The page shows the names as text.

- **A key below the floor** (the first, and each one up to `AUTH_MFA_MIN_KEYS`): also a one-time code read on the host. Until the account has enough keys no key step can be passed, so nothing else proves the host's consent.
  ```bash
  sudo unheaded-auth user key enrol-code <user> --users-file /etc/unheaded/auth/users.json
  ```
  The code is good for 10 minutes and once; a new one replaces it. It dies with the factors it was made under: after a password change, a key added or removed, a reset or `user del`, make a new one. In the compose stack the command runs inside the issuer's container, where the binary is `/app/unheaded-auth` and the users file is `dev-users.json`:
  ```bash
  sudo docker exec unheaded-auth /app/unheaded-auth user key enrol-code <user> --users-file /etc/unheaded/auth/dev-users.json
  ```
- **A later key**: a touch of a key already enrolled, within the last five minutes (the token's `auth_time`).

The person must stay logged in on that page until the key is enrolled. If they log out, or their session ends or is revoked, on the way, the window says that the key was not enrolled: log in again and start over. The same holds while the session store cannot be asked.

Either way the login must be later than the last change of the person's password or keys. The window logs in again for each key, so a person adding two keys notices nothing.

Whether a key must give its PIN is fixed when it is enrolled: a key that verifies its user then is asked for its PIN at every login after. Set a key's PIN before enrolling it (a browser's security-key settings can set one); a key enrolled without one is never asked, and the fix is to remove it and enrol it again. A user has at most eight keys. The issuer must be able to write the users file's directory (the unit's `ReadWritePaths=/etc/unheaded/auth`; in compose, `configs/auth` owned by 16735, which `sudo scripts/gen-dev-keys.sh` sets). If it cannot, logins work and enrolment answers 500.

## Listing and removing

On the host only; there is no route for it.

```bash
sudo unheaded-auth user key list <user> --users-file /etc/unheaded/auth/users.json
sudo unheaded-auth user key del <user> <key-name> --users-file /etc/unheaded/auth/users.json
```

`key del` says which key it removed and which remain, and the running issuer writes the audit event `auth.key_removed`. A new password (`user passwd`, [Service-Auth](Service-Auth#changing-a-password)) removes no key; its output says how many remain.

A removed key stops working at the next login: the running issuer reads the users file again when it changes, and no signal or restart is needed as long as the file loads. A file the issuer refuses (unreadable to it, open to group or others, malformed) keeps the users already loaded, the removed key among them, until it loads: `unheaded_auth_users_file_refused` is 1 and the log has one `auth.users_file_refused` line; the issuer reads a refused file again every ten seconds and at every login, so a repair (a `chown`, for example) needs no signal either ([Service-Auth](Service-Auth), Users). A token already issued with that key lasts until it expires (15 minutes).

## Breakglass

A lost key, or every key: `sudo unheaded-auth user mfa reset <user>` removes all of the user's keys and names them (it asks for the word `reset`, or `--yes`). A login or an enrolment begun before `key del` or `mfa reset` is refused after it. The next login gives the enrol-only token, and the user enrols again with a host code. The running issuer sees the reset within 10 s, or at its next start if it was down or was restarted: it writes the audit event `auth.mfa_reset`, counts it (`unheaded_auth_mfa_resets_total`), and alert **AuthMFAReset** fires. What it has counted is kept in `AUTH_STATE_DIR/mfa-resets.json`. The first start with no such file (the first start of a version that keeps it, or a lost state directory) takes the resets already in the users file as its baseline and counts none of them.

## Alerts

Rules in `monitoring/prometheus/rules/detection.yml`, group `security-keys`; VictoriaMetrics scrapes the issuer (job `unheaded-auth`) and Prometheus federates it.

| Alert | Means | Do |
|---|---|---|
| AuthMFAReset | A user's keys were all removed on the host. | If nobody meant to, treat it as an incident (`runbooks/security/incident-response.yaml`). |
| AuthKeyCounterRegressed | A key's signature counter did not go up: a cloned key, or a replayed assertion. The login was refused. | Remove that credential (`user key del`), enrol the key again or a new one, and read the issuer's log lines for the user and source around the alert. |
| AuthMFAFailures | More than 10 failed key steps in 10 minutes. | Someone holds a password without the key: the issuer's log names the users; change the password (`user passwd`, which keeps the keys). |
| AuthUsersFileRefused | The issuer has refused its users file for 5 minutes and runs on the last one that loaded: a key removed in the refused file still logs in. A ticket in the daily digest. | Read `auth.users_file_refused` in the issuer's log and repair the file ([Service-Auth](Service-Auth#alert-authusersfilerefused)). |
| AuthMFAStateReset | The issuer started with keys enrolled and no `mfa-state.json`. Every counter starts again from 0, so a cloned key would pass once. | Restore the file from backup if it was lost; otherwise note it and let the next logins set the counters. |

## Reverting an executor write

The API revert (`POST /api/v1/executor/actions/{id}/revert`) needs an admin whose session holds `hwk` and a touch for that one revert (S-KEY-GATE Phase 8; `cmd/zhen-agentd/revert_api.go`, relayed by the dashboard). It answers 403 to everyone until the daemon's `ZHEN_REVERT_FRONTS` names a front. The host command `zhen-claude confirm revert <action-id>` ([Zhen-Agents](Zhen-Agents)) works without it.

## What is not built

- Attestation: any authenticator is accepted; none is checked against a vendor list.
- Keys for roles other than those in `AUTH_MFA_ROLES`.
- Passkeys without a password (the password always comes first).

## Post-quantum

Security keys sign with P-256 or Ed25519 today; no shipping authenticator signs with a post-quantum algorithm. When vetted post-quantum authenticators exist, add their COSE algorithm to `pkg/webauthn` (`cose.go`) and enrol them (ADR-159).
