# Post-Quantum Key Exchange

Every TLS link we own negotiates a hybrid ML-KEM group (`X25519MLKEM768`), so traffic recorded today stays confidential against a future quantum computer ("harvest now, decrypt later"). This page says where that holds, how to keep it holding when you add a TLS site, and what is still classical. Decisions: ADR-105.

## Profiles (`pkg/tls/pq.go`)

*The profiles are moving to the CNSA 2.0 policy of [[Crypto policy|Crypto-Policy]] (S-CNSA-NOW, ADR-159): the policy file exists; this section describes the profiles as they run today.*

| Profile | Call | Groups | Use when | Classical-only peer |
|---|---|---|---|---|
| Strict | `pqtls.ApplyStrict(&tls.Config{...})` | `X25519MLKEM768`, `SecP256r1MLKEM768`, `SecP384r1MLKEM1024`, TLS 1.3 | both ends are Unheaded Go binaries | refused |
| Preferred | `pqtls.ApplyPreferred(&tls.Config{...})` | Go default (hybrids first), TLS 1.3 | third-party clients connect (browsers, curl, VictoriaMetrics) | falls back to X25519 |

A Preferred listener guarantees a hybrid only to a client that offers one. Rust: no first-party Rust code serves TLS today. A new Rust TLS site uses rustls on `aws_lc_rs::default_provider()` (hybrid first), never the `ring` provider; aws-lc-rs left the build with zhend's QUIC server and comes back only with Stevie's yes (ADR-004, ADR-152).

| Surface | Profile |
|---|---|
| Wotan gRPC, wotan-client | Strict |
| `pkg/transport/mtls` | Strict |
| Wotan HTTP and `/metrics`, dashboard | Preferred |
| SMTP relays, CISA KEV, Splunk HEC, LB health checks to user backends | TLS 1.2 floor: the far end chooses |

## Adding a TLS site

1. Build the config through `ApplyStrict` or `ApplyPreferred`. Never set `CurvePreferences` yourself, never a `MinVersion` below 1.3 for a first-party server.
2. Add a handshake test that asserts the negotiated group (`pkg/tls/pqtest`; Strict sites also assert an X25519-only peer is refused).
3. Regenerate the inventory: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json`.
4. Run `./scripts/check-pq-kex.sh` and `./scripts/check-crypto-inventory.sh`.

## Gates

| Gate | Fails when | Baseline |
|---|---|---|
| `scripts/check-pq-kex.sh` | a classical-only key-exchange config appears: `CurvePreferences` without a hybrid, a first-party TLS floor below 1.3, `tlsmlkem=0`, a `go` directive below 1.24, the rustls `ring` provider, Postgres below 18 serving TLS, an sshd `KexAlgorithms` with no hybrid. Also when the SHA-256 round constants appear in a shipped source file the own-primitive table does not list (`own-primitive-unlisted`, never baselined) | `docs/policy/pq-kex-baseline.txt`, shrink-only; a fixed line must be removed (`--update`) |
| `scripts/check-crypto-inventory.sh` | `compliance/crypto/cbom.cdx.json` differs from a regeneration (`--schema` also validates CycloneDX 1.6) | none |

There are no runtime PQ counters. The eight `unheaded_pqc_*` metrics in `pkg/metrics/pqc_metrics.go` were never set by any code path and were deleted 2026-10-27 (M-086): PQ key exchange is measured by these two gates, the CBOM and the probes below. A counter comes back the day code that does PQC work sets it.

Both run in CI and the meta-gate proves each can fail. Explain one file: `go run ./cmd/crypto-inventory lint --explain <path>`. Paths given to the tool are repository-relative; it reads and writes nothing outside the repository.

## The inventory (CBOM)

`compliance/crypto/cbom.cdx.json`: CycloneDX 1.6, one component per TLS, SSH, WireGuard, Postgres or signature site, with `unheaded:pq-status` (`hybrid-strict`, `hybrid`, `hybrid-opportunistic`, `classical`, `pq-psk-static`, `pq-signature`, ...). Count by status: `go run ./cmd/crypto-inventory summary`. Host facts come from read-only snapshots in `compliance/crypto/hosts/<host>.json` (`collect-host --host east --ssh govan@east --out compliance/crypto/hosts/east.json`); `scan` never connects anywhere.

Since 2026-11-15 the inventory also lists symmetric encryption, key derivation and hashes that feed a construction. These carry `pq-status: n/a`: the row says the primitive is in the tree and where.

| Kind (last part of the `bom-ref`) | What gives a row | CycloneDX primitive |
|---|---|---|
| `aead-import` | a Go import of `x/crypto/chacha20poly1305` or `x/crypto/nacl/{secretbox,box}`; `crypto/aes` in a file that calls one of `crypto/cipher`'s `NewGCM` constructors | `ae` |
| `cipher-import` | `crypto/aes` in a file with no `NewGCM` (the mode is not visible there) | `block-cipher` |
| `kdf-import` | a Go import of HKDF (`crypto/hkdf`, `x/crypto/hkdf`), Argon2, scrypt, bcrypt or PBKDF2 | `kdf` |
| `hash-import` | a Go import of SHA-3 (`crypto/sha3`, `x/crypto/sha3`) | `hash` |
| `rust-crypto-dep` | a `[dependencies]` line in a `Cargo.toml` naming `x25519-dalek`, `aes-gcm`, `chacha20poly1305`, `hkdf`, `sha2`, `sha3` or `blake3` | per crate |
| `own-primitive` | a primitive written in this repository, from a fixed table in `cmd/crypto-inventory/scan_own.go`: the SHA-256 in `crates/upc-api/src/surface_hash.rs` (the HKDF in `services/sophia/hkdf_derive.go` left with the service, ADR-147) | `hash`, `kdf` |

Not listed, on purpose: Go's `crypto/sha256` and `crypto/sha512`. They are digests everywhere they appear here (content ids, cache keys, signature pre-hashes), and a row per import would bury the constructions. A test pins the choice. `crypto/hmac` is not listed either.

Adding a hand-written primitive means adding its file to the table with the reason no library fits, and telling whoever keeps the export record.

## Probes

```bash
scripts/probe-tls-groups.sh 127.0.0.1:18001              # hybrid offer, then classical offer
scripts/probe-tls-groups.sh 127.0.0.1:5432 --starttls postgres
ssh -vv east true 2>&1 | grep 'kex: algorithm'           # mlkem768x25519-sha256
```

## Still classical

| What | Why | Tracked |
|---|---|---|
| The Well (PostgreSQL 16, P-256 only) | PG 16 takes one curve; PG 18 `ssl_groups` is needed | E1, FND-015, [[The Well|The-Well]] |
| Host sshd accepts classical KEX | east hybrid-only since 2026-10-27 (`/etc/ssh/sshd_config.d/00-unheaded-kex.conf`; classical clients refused); west waits until its LAN clients are checked | E2, UH-PQC-03 |
| WireGuard PSK | rotated live 2026-10-27 12:23Z (`scripts/wireguard/rotate-psk.sh --apply`); units installed on west, weekly timer not enabled: it runs as root and needs a root SSH key on east | E3, FND-016, [[Overlay Network|Overlay-Network]] |
| Internal links (Wotan and the 8 other first-party compose services) | compose: TLS 1.3 Strict hybrid with the dev CA (`scripts/gen-dev-certs.sh`; S-IRON-GATE Phase 8; live on west, checked 2026-12-11: Wotan's 18001 refuses an X25519-only client, 18000 and the dashboard's 20000 negotiate `X25519MLKEM768`); hosts: units ready, certificates wait on a host window (E3). The dev edge (Traefik `web`) is still plaintext | FND-017 |
| Certificates, handshake signatures | not exposed to harvest-now-decrypt-later | ADR-105 |

ADR-159 (Proposed) raises the target to the CNSA 2.0 sizes; S-CNSA-NOW builds what tools allow today.

CNSA 2.0 is not claimed (ML-KEM-768 / ML-DSA-65, not 1024 / 87).

## Compliance

Controls `UH-PQC-01` (inventory current), `UH-PQC-02` (first-party KEX hybrid), `UH-PQC-03` (host SSH hybrid-only; fails until E2) and `UH-EVID-01` (signed build evidence) in `compliance/catalog/controls.yaml`.

---

> **Source:** [ADR-105](../docs/adr/ADR-105-pq-hybrid-key-exchange-and-crypto-inventory.md) · [SECURITY.md](../SECURITY.md) · [S-QUANTUM-ARMOR plan](../docs/battle-plans/S-QUANTUM-ARMOR-battle-plan.md)

## The bar

Where this stands against iMessage PQ3, Signal PQXDH and SPQR and the Microsoft and HKMA roadmaps, with every gap: [ADR-105](https://github.com/unheaded/unheaded/blob/develop/docs/adr/ADR-105-pq-hybrid-key-exchange-and-crypto-inventory.md), "The bar and the gap".
