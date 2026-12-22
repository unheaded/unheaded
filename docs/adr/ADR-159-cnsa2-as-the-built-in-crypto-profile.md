<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-159: CNSA 2.0 is the built-in crypto profile; what cannot meet it is listed, isolated and watched

**Status:** Proposed (pitch, parked under ADR-112). Four rulings recorded 2026-12-10; the part tools allow is built (2026-12-15, "Built"). 2026-12-22: that part is live on west and east since 2026-12-15 (S-CNSA-NOW Phase 12).

*2026-12-14: S-CNSA-NOW builds the part tools allow now (ruling 5); status stays Proposed until Stevie accepts.*

**Date:** 2026-12-10
**Grounded on:** `develop` at `a4f06a72`; Go 1.27.4 source read in the module cache; OpenSSH 10.2, OpenSSL 3.5.5 and GnuPG 2.4.8 as installed on west; the Round Table record of 2026-12-10.
**Related:**
- ADR-105 (hybrid ML-KEM, crypto inventory). This ADR fires decision 11's override: "Stevie wants a CNSA 2.0 track".
- ADR-004 (no new external dependencies), ADR-097 (honesty rules), ADR-098 (findings register)
- ADR-119 (Shield XDP PQC fast path, parked), ADR-157 (security keys), ADR-158 (the adopter's identity provider)
- ADR-160 (crypto observability), which this ADR depends on for proof

## The pitch (Stevie, 2026-12-10, verbatim)

> I say we update all crypto related stuff to meet or exceed this recent NSA order, bake it in and have it working from the begining.

"This recent NSA order" is the Cybersecurity Advisory PP-26-4956, "Immediate Actions to Push Toward Post-Quantum" (December 2026, version 1.0), as Stevie pasted it. Its appendix gives CNSA 2.0: AES-256, ML-KEM-1024, ML-DSA-87, SHA-384 or SHA-512, and LMS or XMSS for firmware and software signing. Its interim, CNSA 1.0, is P-384 for ECDH and ECDSA, RSA and DH at 3072 bits or more, SHA-384. It names EdDSA and curves other than P-384 and P-521 as not approved. The advisory was not fetched from its publisher, and its "RFC 10024" was not confirmed.

## Context

### Where the tree stands

ADR-105 chose NIST category 3 (ML-KEM-768, ML-DSA-65) and recorded `unheaded:cnsa2 = no` on every inventory row. Measured 2026-12-10:

| Area | Today | Against CNSA 2.0 |
|---|---|---|
| Key exchange, both ends ours | `X25519MLKEM768` negotiated; `SecP384r1MLKEM1024` allowed and never chosen | Below (768; X25519 is not approved) |
| TLS 1.3 cipher | `TLS_AES_128_GCM_SHA256` on a Go-to-Go handshake | Below (AES-128, SHA-256) |
| Certificates | Own CA and service certificates are ECDSA P-256 (`pkg/tls/ca.go`, `pkg/transport/mtls`) | Below CNSA 1.0 too |
| Signed state | ML-DSA-65 through `cloudflare/circl` in about twenty places (Gungnir, wotansig, evidence, sealed casks, cartridges, Heimdall, Champion) | Below (65) |
| Service tokens, OIDC | Ed25519 | Named as not approved |
| Secrets at rest | `pkg/secrets`: XChaCha20-Poly1305, HKDF | Not AES-256 |
| Hashes in constructions | SHA-256 in envelopes, HKDF, API key storage | Below (SHA-384) |
| The Well | PostgreSQL 16.15, P-256 only | Below; FND-015 |
| SSH | `mlkem768x25519-sha256` first; west still accepts classical; Ed25519 host keys | Below |
| WireGuard | Curve25519, ChaCha20-Poly1305, BLAKE2s, plus a PSK from 2026-10-27 | Cannot meet |
| Commits | GnuPG 2.4.8; Stevie holds an RSA 4096 key and Ed25519 keys | RSA 4096 meets CNSA 1.0; no PQ signatures in 2.4 |

### What the software allows today

- **Go 1.27.4** has `crypto/mlkem` and `crypto/mldsa` (44, 65, 87) in the standard library. `crypto/tls` has the groups `SecP384r1MLKEM1024` and `MLKEM1024` and the signature schemes `MLDSA44`, `MLDSA65`, `MLDSA87`. `crypto/x509` parses ML-DSA keys and lists ML-DSA signature algorithms. So a first-party link can have a post-quantum key exchange and a post-quantum certificate with no dependency outside the standard library.
- **Go ignores the order of `CurvePreferences`** ("chosen from this list using an internal preference order"). Given all three hybrids it picks `X25519MLKEM768`. Preference has to be expressed by what the list contains.
- **Go fixes the TLS 1.3 suite order**, AES-128 first, in the unexported `defaultCipherSuitesTLS13`. `Config.CipherSuites` does not apply to TLS 1.3. FIPS mode keeps the same order. The variable is kept reachable by `go:linkname` for existing users, with "Do not remove or change the type signature".
- **OpenSSL 3.5.5** lists ML-KEM-1024, `SecP384r1MLKEM1024` and ML-DSA-87, so PostgreSQL 18 and HAProxy can be configured to them.
- **OpenSSH 10.2** has one post-quantum key exchange, `mlkem768x25519-sha256`, and no post-quantum host or user keys.
- **WireGuard's** primitives are fixed by its protocol.

## Rulings (Stevie, 2026-12-10)

1. **Strict profile, both ends ours:** `SecP384r1MLKEM1024` preferred, pure `MLKEM1024` also accepted. Nothing else.
2. **Listeners that browsers and third-party tools reach:** the 1024 groups first; `X25519MLKEM768` allowed so current browsers connect; a classical-only client is refused.
3. **AES-256 on Go links:** reorder Go's TLS 1.3 suite list through `go:linkname`, guarded by a test and by ADR-160's runtime check.
4. **Monitoring:** both layers of ADR-160, layer A first.
5. **Best effort (later the same day).** Stevie: "pqc stuff is best effort - we'll adopt as industry and community release stuff, implement what we can now but otherwise do what we can where we can with note to bump to a more secure alternative as soon as it's vetted and approved for that tool/product". So: what a tool allows today is built now (S-CNSA-NOW in `docs/battle-plans/SPRINT-SERIES-2026-12-10.md`); where a tool cannot meet the profile, its row in "What cannot meet it" carries the best setting that tool has and a bump note naming what to move to and what must ship first. No tool is replaced only to meet the profile.

## Proposed shape

### One policy, built in

The profile is a floor, not a tunable: adopters get it by default and there is no switch to a weaker one. A link that cannot meet it is an entry in a listed, dated exception (the pattern of the findings register's acceptances), never a quiet fallback. The policy is one file that the TLS code, the inventory, the alert rules and the host agent all read (ADR-160).

### By area

| Area | Target | Notes |
|---|---|---|
| Strict key exchange | `[SecP384r1MLKEM1024, MLKEM1024]` | Ruling 1. Because Go ignores list order, a test asserts the negotiated group. |
| Browser-facing key exchange | 1024 groups, else `X25519MLKEM768`; no classical | Ruling 2. Needs `GetConfigForClient`: a client that offers a 1024 group gets a config with only those; otherwise one with `X25519MLKEM768`. Sessions on 768 are recorded as below CNSA 2.0 because of the client. |
| TLS 1.3 cipher | `TLS_AES_256_GCM_SHA384` | Ruling 3. One file in `pkg/tls`; a handshake test fails if the suite is not AES-256; ADR-160 alerts if AES-128 is ever seen on a first-party link. |
| Certificates, both ends ours | ML-DSA-87 from our own CA | To prove first: `x509.CreateCertificate` with an ML-DSA-87 signer and a TLS 1.3 handshake on it. |
| Certificates browsers see | ECDSA P-384 with SHA-384 | CNSA 1.0 interim; browsers cannot verify ML-DSA. P-256 goes. |
| Signed state | ML-DSA-87 on `crypto/mldsa` | Envelopes already carry `algorithm`. Verify 65 and 87 for a stated window, sign only 87, then refuse 65. Signature 3,309 to 4,627 bytes; public key 1,952 to 2,592. |
| `cloudflare/circl` | Leaves for ML-DSA and ML-KEM | It remains only for SLH-DSA, which CNSA 2.0 does not list and no production code calls. Remove or keep: open. |
| Hashes | SHA-384 inside any security construction | Envelope digests, HKDF, HMAC, API key storage, manifest pins. SHA-256 stays where an outside format fixes it (image digests, OSV, SCRAM) and each such row is listed. |
| Secrets at rest | AES-256-GCM | A 96-bit random nonce limits messages per key; the design must bound that or derive per-message keys. |
| Password hashing | argon2id stays | Outside CNSA's tables; recorded as such. |
| The Well | PostgreSQL 18, TLS 1.3 only, `ssl_groups` the 1024 hybrid, `TLS_AES_256_GCM_SHA384` | Still its own window after a restore drill (FND-015). |
| SSH | `mlkem768x25519-sha256` only; `ecdsa-sha2-nistp384` host and user keys; `aes256-gcm@openssh.com`; `hmac-sha2-512-etm@openssh.com` | The best OpenSSH 10.2 offers; below CNSA 2.0. Attended (lockout). |
| Releases | Keyless cosign stays; add our own ML-DSA-87 evidence seal over the artifacts | The advisory's "re-sign software". |

### What cannot meet it (the advisory's action 6)

| What | Why | Treatment |
|---|---|---|
| WireGuard overlay | Fixed classical primitives | Not relied on for confidentiality: every link inside it is Strict TLS. PSK rotation stays. A replacement is an open question. |
| SSH | No ML-KEM-1024, no PQ keys in OpenSSH 10.2 | Hardened as above; re-checked at each OpenSSH release. |
| Browser sessions | Browsers stop at ML-KEM-768 and classical certificates | Allowed by ruling 2; counted and visible. |
| Third-party Go services (Traefik, Prometheus, Alertmanager, Grafana, VictoriaMetrics, CoreDNS) | Their binaries carry Go's AES-128 order | Groups configured where they allow it; ADR-160 shows what they negotiate. |
| Security keys (ADR-157) | Devices sign ES256 or Ed25519 | Listed. |
| External identity providers (ADR-158) | The provider chooses | Listed; the issuer's own tokens are what services trust. |
| Commit and apt signing | OpenPGP without PQ signatures | RSA 4096 for commits meets CNSA 1.0. Listed. |
| Git object ids, image digests | SHA-1 and SHA-256 by format | Listed. |

### Order of work (a sketch, not a plan)

1. The policy file and ADR-160 layer A, so each later change is seen live.
2. TLS groups and the suite reorder.
3. The CA and certificates.
4. Signed state, with the verify-both window.
5. Hashes and `pkg/secrets`.
6. Hosts: SSH and PostgreSQL 18, attended.
7. Service tokens.

## Built (S-CNSA-NOW, 2026-12-14 and 15)

On `develop` once the sprint's branch is merged; on a host only after its
Phase 12. Record: `docs/battle-plans/S-CNSA-NOW-battle-plan.md`, the amendments
under each phase.

| Area | Built |
|---|---|
| Policy | `pkg/cryptopolicy`, `config/crypto-policy.yaml`: one file, the floor in code |
| Strict and browser key exchange | as rulings 1 and 2; the per-client choice is in `pkg/tls`'s own listener, since a hook that copies the caller's config loses HTTP/2 |
| AES-256 | as ruling 3 (`pkg/tls/aes256`), with a self-check, a gauge and a refusal on strict links that does not depend on it |
| Certificates | two CAs: ML-DSA-87 for links between our binaries, ECDSA P-384 for what browsers verify. Proved first, as asked: the chain and a mutual handshake. No host's certificate was reissued |
| Signed state | `pkg/crypto/mlsig` on `crypto/mldsa`; new keys are ML-DSA-87; ML-DSA-65 verifies until 2027-06-30 (`accept_mldsa65_until`), evidence seals included, because a seal's date is its signer's own claim |
| Hashes and secrets | SHA-384 for new seals, key derivation and API keys; AES-256-GCM with a key per value |
| What cannot meet it | `compliance/crypto/exceptions.yaml`, held to the inventory by a gate |

Not built: the Well and SSH (attended), service tokens (question 1), releases'
own seal, circl's removal (question 10).

The ten questions stay open. For question 3 the code has a default, not an
answer: the window's end is one date in the policy, and nothing stored was
re-signed.

## Open questions

1. **Service tokens.** An ML-DSA-87 signature is about 6.2 KB in base64, close to common 8 KB header limits before any claims. Options: ML-DSA-87 tokens carried outside headers; identity from the ML-DSA client certificate on service links, with tokens only for users; ES384 as a CNSA 1.0 interim.
2. **WireGuard.** Keep it as an untrusted outer layer, replace it with our own tunnel on `pkg/tls`, or use IPsec with ML-KEM (third-party, needs a yes)?
3. **The verify-both window** for ML-DSA-65: how long, and who re-signs stored evidence and seals?
4. **Key custody.** Hardware keys cannot hold ML-DSA keys. Does the build key ceremony (DP-06) change?
5. **The Go FIPS 140-3 module.** CNSA presumes validated implementations. Build with it and run `fips140=on`?
6. **The wire layer and the drafts.** `draft-bellis-unheaded-pqc-authentication-01` lists ML-DSA-44, 65 and 87 and ML-KEM-512 and 768. Does the draft make 87 and 1024 mandatory to implement? The RFC Editor's review is needed before any text changes.
7. **Rust.** `sha2` in three crates and the hand-written SHA-256 in `crates/upc-api`: which are inside a security construction?
8. **Wording.** What may the README and wiki say? Proposed: "uses the CNSA 2.0 algorithms and sizes on first-party links" with the exception list beside it; never "compliant" or "approved".
9. **The Well's passwords** use SCRAM-SHA-256. Move services to client certificates?
10. **SLH-DSA** in `pkg/crypto/pqc`: remove, since CNSA 2.0 names LMS and XMSS instead?

## Depends on, unblocks

- Depends on ADR-160 for evidence that the profile holds on live links.
- Supersedes ADR-105 decisions 1 and 11 and roadmap items PQ-8 and PQ-10 if accepted. ADR-105's inventory, gates and evidence seals stand.
- Unblocks an honest answer to "are you in line with PP-26-4956", action by action.
