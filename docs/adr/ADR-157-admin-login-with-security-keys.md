<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-157: An admin's login needs a security key; reverting an executor write needs one too

**Status:** Accepted 2026-12-08: Stevie ruled Q1-Q5 (see Rulings). No plan, no branch, no code yet; it gets its own plan and review. 2026-12-11: built under its plan S-KEY-GATE and merged into develop (`7feab821`) after two independent reviews (the second: ready, nothing medium or higher open); installed nowhere until Stevie's drill (the plan's Steps 186 to 192). See "Built" below.
**Date:** 2026-12-07
**Related:**
- ADR-156, Zhen starts on a quorum of hardware keys: the same keys, and the same "n of m" idea.
- ADR-103, the issuer and the service tokens.
- ADR-114, sessions in the Well.
- `feat/zhen-executor` review finding F1: `RevertAction` reverts nothing yet.
- `pkg/zhenapproval/device.go`: approvals already carry a FIDO2 signature made by `ssh-keygen -Y sign`.

## The ask (Stevie, 2026-12-07, ask 36)

The question was who may revert an executor write, and through what. Stevie answered:

> "Both if access is strict and enforced - utilizing admin unheaded or zhen require at least mfa, supporting n+1 hardware keys (we will be using 2 and a password as the test case)"

On how many keys:

> "Option 1 with ability to require multiple keys if desired"

Option 1 was a password plus any one enrolled key. On how the browser gets that second factor, he chose WebAuthn with our own verifier: no new dependency.

## Where things stand

- **zhen-claude already needs a key.** An approval carries a signature from a FIDO2 key. Any one of up to four enrolled keys signs, with touch, and with a PIN where the key has one. The keys are the YubiKey 5 (PIN and touch) and the YubiKey 4 (touch only).
- **The browser login has a password and nothing else.** `cmd/unheaded-auth` issues the token, and the BFFs (`pkg/bff`) keep it server-side. Nothing in the Kingdom asks a browser for a key.
- **2026-12-11:** the shared revert gate (`pkg/champion` `RevertAction` with a signed `RevertSpec`) and the zhen-claude path (`zhen-claude confirm revert <action-id>`, approved with the device signature) are on develop (merge 3810c18f, S-HOMECOMING Phase 4); the executor stays off. The API path waits for S-KEY-GATE.

## Proposal

### 1. A second factor at the issuer: WebAuthn, verified by our own code

The login takes the password first, then a security key. That second step is required for a user whose roles are in `AUTH_MFA_ROLES` (default `admin`; Q1). For such a user, the issuer:

1. Draws a random 32-byte challenge. It is good for two minutes and only once, and it is bound to the login attempt.
2. Sends `navigator.credentials.get` options naming that user's enrolled credentials.
3. Takes one assertion from each of `AUTH_MFA_MIN_KEYS` *different* credentials. The default is 1 (Stevie's option 1); 2 makes both keys necessary.

The token's `amr` lists the factors: `pwd` and `hwk`. Its `auth_time` says when the keys were used.

The verifier is a new package, `pkg/webauthn`, built only on the standard library:

- **A bounded CBOR reader.** It handles maps, arrays, byte and text strings, integers and booleans. It refuses anything else, nesting deeper than 4, and more than 4 KiB. It is fuzzed, like every parser of untrusted input here.
- **COSE keys.** ES256 (P-256, `crypto/ecdsa`) and EdDSA (Ed25519). Every other algorithm is refused.
- **Assertion checks:**
  - `clientDataJSON` has type `webauthn.get`, our challenge and our origin exactly;
  - `rpIdHash` is SHA-256 of the RP ID;
  - user presence is set, and user verification too where that credential's entry asks for it (the YubiKey 5 yes, the YubiKey 4 no: it is a U2F key and cannot);
  - the signature checks over `authData ‖ SHA-256(clientDataJSON)`;
  - the signature counter moves forward. A counter that goes back refuses the login and raises an audit event: a cloned key.
- **No attestation.** Registration asks for `attestation: "none"`, and trust in a key comes from how it was enrolled (section 2), not from the vendor's certificate chain.

Credentials live with the user: in the users file today, and in the Well once ADR-114's store holds users. Each entry holds the credential ID, the COSE public key, the counter, whether UV is required, a name ("YubiKey 5"), and when it was added and last used.

### 2. Enrolling a key

Registration is a WebAuthn ceremony at the RP origin, so it happens in the browser. It needs two things:

- the user's login (password; plus a key if they already have one);
- a one-time enrolment code, which only someone at the host can produce: `unheaded-auth user key enrol-code <user>`. It is valid for ten minutes and good for one key. Having the code proves access to the host; the login proves who the user is.

Removing a key and listing keys are host commands too.

Losing every key is recovered at the host: `unheaded-auth user mfa reset <user>` is the breakglass. It writes an audit event and sends an immediate mail.

### 3. Reverting an executor write, two ways, one gate

Both paths end in the same function. That function refuses unless all of these hold:

- the file still hashes to the write's result;
- the revert passes the same path and size gates as a write;
- a snapshot is taken first;
- every step is audited.

**zhen-claude.** The revert is an approval like a write. It carries the ML-DSA signature and a device signature from an enrolled key, and nothing about that changes.

**The API** (`POST /api/v1/executor/actions/{id}/revert`, behind the login). Three conditions:

- the caller is a person with the admin role, never a service token;
- the session's login carried `hwk`;
- the request carries a **fresh assertion bound to this revert**: the challenge is SHA-256 of the action ID, the hash the file must have, and a nonce from `GET .../revert-challenge`.

A stolen session cookie alone cannot revert; the key must be touched for each revert (Q3).

### 4. What this does not change

- Service tokens and API keys stay as they are; ADR-139's RBAC still applies behind the login.
- An observer or operator without an enrolled key logs in as today, unless Q1 widens `AUTH_MFA_ROLES`.

## Test case (Stevie's)

One admin user, with a password and two keys: the YubiKey 5 with PIN, and the YubiKey 4 touch only.

| `AUTH_MFA_MIN_KEYS` | Logs in with | Refused with |
|---|---|---|
| 1 | password + either key | password alone; password + an unenrolled key |
| 2 | password + both keys | password + one key |

In every case, a replayed assertion is refused, and so is a counter that goes backwards. The tests drive the verifier with recorded and synthetic assertions. The live drill is Stevie's, attended.

## Rulings (Stevie, 2026-12-08)

- **Q1:** `admin` only. `AUTH_MFA_ROLES` defaults to `admin`.
- **Q2:** enrolment in the browser, the way public sites do it: the person logs in, gives the password again, and touches the key. For the first key, a one-time code read on the host stands in for the e-mail confirmation a public site would send. A later key needs a touch of a key already enrolled.
- **Q3:** a fresh touch for every revert, through zhen-claude or the API.
- **Q4:** the YubiKey 4 counts as one key. UV is not required of every key; with `AUTH_MFA_MIN_KEYS=2` the YubiKey 5's PIN is still asked.
- **Q5:** the RP ID is `demo.unheaded.org` (a domain Stevie holds, `docs/legal/TRADEMARK-REVIEW.md`). The login page is reached at that name or a name under it, over https, so before enrolment:
  - LAN DNS points the name at the issuer's front;
  - its certificate chains to a CA the browser trusts.

  The RP ID is a config key (`AUTH_WEBAUTHN_RP_ID`), so another adopter sets their own. Changing it means enrolling every key again.

## Built (2026-12-11, S-KEY-GATE, branch feat/key-gate; installed nowhere)

Everything in the proposal is built and tested; switching it on is Stevie's drill (plan Phase 11). Pages: `wiki/Security-Keys.md`, `wiki/Service-Auth.md`.

- **The verifier** (`pkg/webauthn`, standard library only): a bounded CBOR reader, COSE keys, client data, assertions and registrations, ES256 (canonical DER, high-S accepted) and EdDSA; fuzzed.
- **The issuer:** the key step after the password (`/login/mfa`), browser enrolment (`/mfa/enrol/begin|finish`), the host commands, counters in `AUTH_STATE_DIR`, `amr` and `auth_time` in every token, and a touch for one action asked by a named service (`/mfa/assert/begin|verify`, `AUTH_MFA_VERIFIERS`).
- **The fronts** (`pkg/bff`): the key step and enrolment relayed, the ticket kept server-side, `act.roles` and `act.amr` in their service tokens.
- **The API revert:** zhen-agentd's `/api/v1/executor/actions/{id}/revert-challenge|revert`, through dashboard-backend's `executor.html`; a touch for each revert, bound to the whole signed revert.
- **Watched:** four alerts (AuthMFAReset and AuthKeyCounterRegressed mail at once), the issuer scraped by VictoriaMetrics.

Decisions taken while building, each recorded in the plan:

1. Counters live in a state file beside the issuer, never in the users file (Step 62).
2. An admin with too few keys gets a token with no role, good only for enrolling one (Step 78).
3. The ceremony's origin comes from the signed client data and must be one of `AUTH_WEBAUTHN_ORIGINS` (Step 96).
4. Each key up to `AUTH_MFA_MIN_KEYS` needs a host code, as the first does: below the floor no key step can be passed (Step 128, a gap the test case found).
5. A server-side session's `amr` is held in the front's memory: the Well's session row has no column for it, and after a restart it reads as password-only (Step 111).
6. zhen-agentd trusts a person only through a front named in `ZHEN_REVERT_FRONTS`, by the front's signed `act` claim (Step 137); dashboard-backend carries the calls, and the list of executor writes is not built (Step 139).

Waits for Stevie: the RP name's DNS and certificate (Q5), enrolling the two keys, the settings of plan Step 187, and the drill.

2026-12-22: F6 closed (first review, low; accepted for fixing by Stevie the same day). Section 2's "removing a key" and "writes an audit event and sends an immediate mail" now hold without a SIGHUP and across a restart. The issuer reads the users file again when it changes on disk, before every login step and every 10 s, through the load SIGHUP uses; a changed file it cannot use keeps the users already loaded, as at SIGHUP (`unheaded_auth_users_file_refused`). The last reset counted for each user is kept in `AUTH_STATE_DIR/mfa-resets.json`; a start with no such file is the baseline and counts nothing. Not closed by this: a reset followed by the first start that has no record yet, and the alert's `increase()` when the counter before and after a restart are equal (the log event is written either way). `cmd/unheaded-auth/usersync.go`, `wiki/Service-Auth.md`.

2026-12-26: a password change keeps the keys (`unheaded-auth user passwd`; Stevie the same day, taken out of ADR-139's plan). Until then a password was reset by `user del` and `user add`, which made the row anew without them: a side effect from before keys were in the row, not a rule. Removing keys stays its own act (`user key del`, `user mfa reset`) and each key removed is an audit event (`auth.key_removed`). Any change of a person's factors (password, a key added or removed, a reset, the user removed) ends every key step, key check and enrolment begun before it, kills a one-time code made before it, and makes every login before it too old to begin another (`wiki/Service-Auth.md`, Changing a password).

## Questions (as asked)

- **Q1. Which roles need a key?** Recommended: `admin` only. Operators can write to the board but cannot revert or approve. The alternative is `admin,operator`.
- **Q2. How keys are enrolled.** Recommended: in the browser with a host code (section 2). The alternative is `fido2-cred` from libfido2-tools on the host, which is a new outside tool.
- **Q3. Does an API revert need a fresh touch per revert?** Recommended: yes (section 3). The alternative accepts any `hwk` session no older than 15 minutes.
- **Q4. The YubiKey 4.** It is U2F, so touch only with no PIN. Recommended: accept it as one of the keys; with `AUTH_MFA_MIN_KEYS=2` the PIN on the YubiKey 5 is still required. The alternative is to require UV on every key, which leaves the YubiKey 4 out.
- **Q5. The RP ID.** WebAuthn binds keys to a domain. A name the browser reaches the issuer by (`west.lan`?) must be fixed before enrolment, because changing it later means enrolling again. What name should it be?
