<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-160: Crypto observability: every handshake, certificate and key is measured, logged and alerted on against one policy

**Status:** Accepted 2026-12-26, layer A. Layer B is not built and stays parked. (Accepted 2026-12-26: Stevie, asked whether records that are built and in use may be marked so after a check, said yes; the check is `triage-2026-12-26.md` of the operator's state directory.) Before: Proposed (pitch, parked under ADR-112). One ruling recorded 2026-12-10; layer A is built (2026-12-15, "Built"), its views too (2026-12-22), layer B is not. 2026-12-22: layer A is live on west and east since 2026-12-15 (S-CNSA-NOW Phase 12).

*2026-12-14: S-CNSA-NOW builds the part tools allow now (ADR-159 ruling 5: layer A); status stays Proposed until Stevie accepts.*

**Date:** 2026-12-10
**Grounded on:** `develop` at `a4f06a72`; live checks on west 2026-12-10; the Round Table record of 2026-12-10.
**Related:**
- ADR-159 (CNSA 2.0 as the built-in profile): the policy this ADR measures against
- ADR-105 (crypto inventory, gates, probes)
- ADR-116 (monitor the monitors), ADR-100 (alerting), ADR-092 (log pipeline)
- ADR-155 (tracing off until a signed grant), ADR-108 (verifier budget per kernel)

## The pitch (Stevie, 2026-12-10, verbatim)

> wee should have some cert/key/pki/crypto monitioring but maybe we do that in a more robust, resiliant, permant, and long term way rather than a script like include it in our monitoring, logging, and alerting

It answers a Round Table suggestion to close the advisory's action 6 ("deploy live traffic detection tuned to identify weak, legacy cryptography still in use") with a timer around `scripts/probe-tls-groups.sh`.

## Context: what is seen today

| Question | How it is answered today |
|---|---|
| Does the source configure a hybrid? | `check-pq-kex.sh`, in CI |
| Is the inventory current? | `check-crypto-inventory.sh`, in CI |
| What does a live port negotiate? | `probe-tls-groups.sh`, by hand |
| What do the hosts run (sshd, WireGuard)? | `crypto-inventory collect-host` over SSH, by hand |
| When does a certificate expire? | Nothing. No alert rule in `monitoring/prometheus/rules/` mentions a certificate |
| How old is a key? | Nothing. The WireGuard PSK is 44 days old against FND-016's 8; no alert said so |
| Did a link fall back to something weaker? | Nothing |

The eight `unheaded_pqc_*` counters were deleted on 2026-10-27 because no code set them, with the note that a counter comes back the day code that does the work sets it. This is that day's design.

## Ruling (Stevie, 2026-12-10)

Both layers below, A first.

## Proposed shape

### The policy file

One file (working name `config/crypto-policy.yaml`) states, per class of link, the allowed TLS versions, groups, suites and certificate algorithms, and the limits for certificate lifetime and key age. Four readers:

1. `pkg/tls`, which refuses to build a config the policy does not allow.
2. `cmd/crypto-inventory`, which marks each inventory row as inside or outside policy.
3. A generator for the alert rules, checked by a gate like the rule keep-list is.
4. huginn's crypto collector.

Algorithm floors are fixed by ADR-159. Thresholds (days before expiry, key ages, alert windows) are keys in this file with defaults, and a wiki page documents each.

### Layer A: what we own reports on itself

**In every first-party binary.** `pkg/tls` already builds every TLS config. It adds a `VerifyConnection` hook that only observes:

- `unheaded_tls_handshakes_total{role, profile, version, group, suite, cert_alg, verdict}`. Every label takes values from a fixed list, so the series count is bounded. Peer addresses are never labels.
- A structured log line for each handshake outside policy and each refused handshake, with the peer address and what it offered. It goes down the existing path to ClickHouse.
- `unheaded_tls_cert_not_after_seconds{role, cert_alg}` for each certificate the process has loaded, and the same for the CA.
- `unheaded_sig_operations_total{purpose, alg, op, result}` in Gungnir and wotansig, and `unheaded_key_created_seconds{purpose, alg}` for signing keys.

The hook never changes the outcome of a handshake: the config enforces, the hook counts. If metrics are unavailable the handshake proceeds and the gap is an alert (below).

**On each host, in huginn.** A `crypto` collector reports:

- Certificates and keys under configured directories: algorithm, size, expiry, file age, owner and mode. Never contents.
- The effective sshd key exchange, cipher, MAC and host key lists.
- WireGuard: PSK file age and the latest handshake time.
- PostgreSQL: `ssl_groups` and its neighbours, and `pg_stat_ssl`, which gives the TLS version and cipher of each live connection.

This replaces `collect-host` as the source of host facts; the inventory's host files become a snapshot of what huginn reports.

**Reconciliation.** A job compares what is seen live with the inventory. A link seen live that the inventory does not list, or listed as one status and seen as another, is a finding. This is the advisory's "use the detection results to verify that changes are having the intended effect".

### Layer B: the wire reports on everything else

An eBPF program reads only handshake packets and no payload:

- TLS: the ServerHello is clear text in 1.3 and carries the version, the suite and the chosen group. TLS 1.2 adds the ServerKeyExchange curve.
- SSH: both KEXINIT lists are clear text; the negotiated algorithms are computed from them in userspace.
- WireGuard and IKE: that a handshake happened, between which addresses.

Events go through the existing ring buffer path to `unheaded_wire_handshakes_total{proto, version, group, suite, port_class}` and to logs with the addresses. This is the only layer that sees software we did not write or do not know is running: PostgreSQL, Traefik, Grafana, a container someone added.

QUIC is out of the first cut (its handshake is encrypted with keys derived from the packet).

### Alerts

All go to the daily digest unless ruled otherwise (open question 1).

| Alert | Fires when |
|---|---|
| `CryptoBelowPolicy` | A handshake outside policy completed, from layer A or B |
| `CryptoDowngradeRefused` | A Strict link refused a peer that offered nothing allowed |
| `CryptoSuiteReorderLost` | AES-128 seen on a first-party TLS 1.3 link (ADR-159 ruling 3's guard at run time) |
| `CertExpiring`, `CertExpired` | A loaded or on-disk certificate is inside the policy's window, or past it |
| `KeyOverAge` | A key or PSK is older than the policy allows |
| `CryptoInventoryDrift` | Live and inventory disagree |
| `CryptoTelemetryAbsent` | A series the policy says must exist is missing (ADR-116) |

### Evidence

`compliance-evidence` takes a daily snapshot of the posture series and seals it. Proposed controls: `UH-PQC-04` (live key exchange matches policy), `UH-PKI-01` (no certificate inside its expiry window), `UH-PKI-02` (no key over age). `UH-PQC-01` to `03` stand.

### Views

One Grafana board, and one tile on the dashboard: links inside policy, links outside, nearest expiry, oldest key.

### Order of work (a sketch, not a plan)

1. The policy file and its readers in `pkg/tls` and the inventory.
2. Layer A in the binaries, then in huginn.
3. Generated alert rules, the board, the controls.
4. Reconciliation.
5. Layer B.

## Built (S-CNSA-NOW, 2026-12-15): layer A

On `develop` once the sprint's branch is merged; on a host only after its
Phase 12. The series, labels and alerts: `wiki/Crypto-Policy.md`.

- `pkg/tls` counts every handshake with the policy's verdict, every refusal, and
  when each loaded certificate ends; `pkg/crypto/mlsig` counts every signature by
  purpose, and the age of signing keys. Profiles install it, so no service opts in.
- `unheaded-crypto-facts`, a root oneshot every 15 minutes, reports certificates
  and keys on disk, sshd and WireGuard; huginn reports PostgreSQL's.
- The alert rules are generated from the policy's thresholds. All go to the daily
  digest; none is mailed at once (question 1 is open).
- `crypto-inventory reconcile` compares what ran in the last day with the
  inventory.

Layer B and its questions stay as they are. Nothing of it is built.

## Built (2026-12-22): the views

- The Grafana board `config/grafana/provisioning/dashboards/kingdom/10_crypto.json`
  (uid `unheaded-crypto`): certificate ends, key ages against their limits,
  links against the inventory, classical key exchange offered and used,
  handshakes by the policy's verdict.
- The dashboard's front-page tile, from `GET /api/v1/crypto/summary`: the same
  expressions, in four lines. It judges by the process's crypto policy.
- A test holds the board to the tile's expressions, to the shipped policy's
  thresholds and to series a program writes
  (`cmd/dashboard-backend/internal/server/crypto_board_test.go`).

Where the views are described: `wiki/Crypto-Policy.md`, "Views". The board is
a file, not generated: a threshold changed in the policy fails that test until
the board follows. Layer B is still not built.

## Open questions

1. **Does any crypto alert mail at once?** `CryptoDowngradeRefused` on a Strict link means something that is not ours tried to connect, which may be an indicator of compromise. The standing rule is one digest a day, with only intrusion detection mailing at once.
2. **Layer B and ADR-155.** ADR-155 (Proposed) starts the trace collector idle until a signed grant. Is a handshake-only observer "tracing" under that rule, or a standing detector with its own program and its own switch?
3. **Layer B and kernel 7.0.** The verifier keeps about six times the states on 7.0 (ADR-108 addendum). The observer's budget has to be measured on both kernels before it is promised.
4. **Privilege for huginn.** Reading `wg show` and the effective sshd config needs more than huginn has. A root-owned oneshot that writes huginn's textfile directory keeps huginn unprivileged; is that the pattern?
5. **Names outside the Kingdom.** Should the policy take an optional list of external names an adopter owns (a public site, a mail host) and probe them from outside in? Default empty.
6. **Log volume.** Logging every refused handshake invites a flood from a scanner. Rate limit per peer, with a counter for what was dropped.
7. **Retention** of handshake logs with peer addresses: the same as other security logs, or shorter?
8. **East.** East has no LXD and a smaller stack. Layer A applies as is; layer B there is a separate decision.

## Depends on, unblocks

- Depends on ADR-159 for the policy's contents. Layer A can be built against today's ADR-105 profile and tightened after.
- Unblocks the advisory's action 6, closes the Round Table's gap G4, and gives FND-016 and the certificate lifetimes an alert instead of a reader.
