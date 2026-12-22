# Post-Quantum Key Exchange

Every TLS link we own negotiates a post-quantum group: ML-KEM-1024 (the P-384 hybrid `SecP384r1MLKEM1024`) between the Kingdom's own binaries, and at least the hybrid `X25519MLKEM768` for a browser. Traffic recorded today stays confidential against a future quantum computer ("harvest now, decrypt later"). This page says where that holds, how to keep it holding when you add a TLS site, and what is still classical. Decisions: ADR-105.

## Profiles (`pkg/tls/pq.go`)

The groups come from the crypto policy ([[Crypto policy|Crypto-Policy]], ADR-159): CNSA 2.0's ML-KEM-1024, in the P-384 hybrid or alone. No profile admits a classical-only peer.

| Profile | Call | Groups | Use when | A peer without them |
|---|---|---|---|---|
| Strict | `pqtls.ApplyStrict(&tls.Config{...})` | `SecP384r1MLKEM1024` (preferred), `MLKEM1024`; TLS 1.3 | both ends are the Kingdom's own Go binaries: gRPC, mTLS, every first-party client | refused |
| Browser | `pqtls.ApplyBrowser(&tls.Config{...})` (`ApplyPreferred` is its old name) | the two above and `X25519MLKEM768`; TLS 1.3 | a listener browsers or third-party tools reach: every HTTP listener, for its pages, `/health` and `/metrics` | refused |
| Outbound | `pqtls.ApplyOutbound(&tls.Config{...})` | Go's default offer, hybrids first; the config's own floor, TLS 1.2 at least | a client of somebody else's server (LXD's API, an identity provider, a mail relay) | their server chooses |

A Browser listener gives a client that can do an ML-KEM-1024 group one of those, even if the client would rather use `X25519MLKEM768`; a browser, which offers no 1024 group yet, gets `X25519MLKEM768`. Go ignores the order of `CurvePreferences`, so that choice is made per client hello where the listener is built: serve through `pqtls.Serve`, `pqtls.ListenAndServe` or `pqtls.NewListener`. Served any other way the profile still refuses a classical client; only the upgrade is missing.

`UNHEADED_TLS_PROFILE` on an HTTP listener: unset or `browser` (its old name `preferred` too), or `strict` for a listener nothing but the Kingdom's own binaries reaches. A tool on OpenSSL 3.5 (the host's `curl`) offers `X25519MLKEM768` by default and no 1024 group: it reaches a Browser listener as it is, and a Strict one only with `--curves SecP384r1MLKEM1024`.

Old and new binaries meet during an upgrade: the Strict list before ADR-159 also held `SecP384r1MLKEM1024`.

Rust: no first-party Rust code serves TLS today. A new Rust TLS site uses rustls on `aws_lc_rs::default_provider()` (hybrid first), never the `ring` provider; aws-lc-rs left the build with zhend's QUIC server and comes back only with Stevie's yes (ADR-004, ADR-152).

| Surface | Profile |
|---|---|
| Wotan gRPC, wotan-client | Strict |
| `pkg/transport/mtls` | Strict |
| First-party HTTP clients (`ClientTLSConfigFromEnv`) | Strict |
| Every first-party HTTP listener (`ConfigureServer`): dashboard, board, wiki, issuer, Wotan HTTP, the services' APIs and `/metrics` | Browser |
| logstore-writer | Browser, with a dated exception for Vector (OpenSSL 3.0, no ML-KEM): `config/logstore-writer/crypto-policy.yaml` |
| LXD's API, identity providers, SMTP relays, CISA KEV, Splunk HEC, LB health checks to user backends | Outbound: the far end chooses |

## Certificates

Two certificate authorities (ADR-159), because no browser verifies an ML-DSA chain yet and a P-384 root over ML-DSA leaves would leave the chain classical:

| Kind | Key and signature | For | Made by |
|---|---|---|---|
| browser | ECDSA P-384, SHA-384 | every certificate a browser or a third-party tool verifies: each service's HTTP listener (pages, `/health`, `/metrics`), Grafana, a service's client certificate | `pqtls.NewCA()` / `NewCAOf(KindBrowser)`; `cert-gen`: `<svc>.pem` |
| mesh | ML-DSA-87 (FIPS 204, Go's standard library) | links whose two ends are the Kingdom's own Go binaries: Wotan's gRPC listener, `pkg/transport/mtls` | `NewCAOf(KindMesh)`; `cert-gen`: `<svc>-mesh.pem` for a service marked as having such a server |

| | |
|---|---|
| What a service trusts | one bundle, `ca.pem`: the browser root first, then the mesh root, then a root from before ADR-159 if the deployment had one |
| The overlap | a CA made before (ECDSA P-256) still loads and still verifies what it signed; `cert-gen` and `pkg/transport/mtls` issue nothing new under it. (`scripts/well/make-tls.sh --renew` still renews the Well's certificate under its old CA, and says so.) `cert-gen -reuse-ca` moves it to `legacy-ca.pem` and keeps it in the bundle until the certificates it signed are reissued; then delete it from the bundle |
| Keys | PKCS #8 PEM (`PRIVATE KEY`) for both kinds; the SEC1 form of older keys is still read |
| Wotan | its gRPC listener uses `wotan-mesh.pem` when that pair lies beside `wotan.pem` (or `--grpc-tls-cert` / `--grpc-tls-key`), else the HTTP listener's certificate: no command line changes on the day certificates are reissued |
| Reissuing | development: `scripts/gen-dev-certs.sh && sudo scripts/gen-dev-certs.sh` (the first run after ADR-159 makes both CAs and every certificate). **A browser that trusted the old `ca.pem` must be given the new one**, the first certificate of the new `ca.pem`: do the run when you can do that. Hosts: `cert-gen` with the Kingdom CA runbook |
| Never | a mesh certificate on anything a browser or a third-party tool reaches: it could not verify it |

## Adding a TLS site

1. Build the config through `ApplyStrict`, `ApplyBrowser` or `ApplyOutbound`. Never set `CurvePreferences` yourself, never a `MinVersion` below 1.3 for a first-party server.
2. Serve an HTTP listener through `pqtls.Serve` or `pqtls.ListenAndServe` (a raw one through `pqtls.NewListener`), with the certificate in the config.
3. Add a handshake test that asserts the negotiated group (`pkg/tls/pqtest`), and that an X25519-only peer is refused.
4. Regenerate the inventory: `go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json`.
5. Run `./scripts/check-pq-kex.sh` and `./scripts/check-crypto-inventory.sh`.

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
| Certificates and handshake signatures on browser-facing listeners (ECDSA P-384) | not exposed to harvest-now-decrypt-later; links between the Kingdom's own binaries can use ML-DSA-87 certificates since S-CNSA-NOW Phase 4 (built; hosts still run P-256 until reissued). Bump: ML-DSA certificates when browsers verify them | ADR-105, ADR-159 |

ADR-159 (Proposed) raises the target to the CNSA 2.0 sizes; S-CNSA-NOW built what tools allow today. What cannot meet it, the best it can do, and what it waits for: `compliance/crypto/exceptions.yaml`.

First-party links use the CNSA 2.0 algorithms and sizes; the exceptions are listed in `compliance/crypto/exceptions.yaml`. (Proposed wording, ADR-159 question 8, Stevie's to settle. It is a statement about the code: never "compliant" or "approved", and no module here is FIPS 140-3 validated. A host has it once it runs these builds and its certificates are reissued.)

## Compliance

Controls `UH-PQC-01` (inventory current), `UH-PQC-02` (first-party KEX hybrid), `UH-PQC-03` (host SSH hybrid-only; fails until E2), `UH-PQC-04` (the last day's TLS links are the inventory's; west's daily comparison) and `UH-EVID-01` (signed build evidence) in `compliance/catalog/controls.yaml`. Certificates and key ages on a host's disk: `UH-PKI-01`, `UH-PKI-02` ([[Crypto Policy|Crypto-Policy]], Controls).

---

> **Source:** [ADR-105](../docs/adr/ADR-105-pq-hybrid-key-exchange-and-crypto-inventory.md) · [SECURITY.md](../SECURITY.md) · [S-QUANTUM-ARMOR plan](../docs/battle-plans/S-QUANTUM-ARMOR-battle-plan.md)

## The bar

Where this stands against iMessage PQ3, Signal PQXDH and SPQR and the Microsoft and HKMA roadmaps, with every gap: [ADR-105](https://github.com/unheaded/unheaded/blob/develop/docs/adr/ADR-105-pq-hybrid-key-exchange-and-crypto-inventory.md), "The bar and the gap".
