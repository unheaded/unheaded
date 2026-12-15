# PQC Authentication

Post-Quantum Cryptography (PQC) authentication for the Unheaded Protocol, ensuring resistance to quantum computing attacks on the control plane and service mesh.

## Internet-Draft

**draft-bellis-unheaded-pqc-authentication-01** (IETF Experimental). The authoritative copy is `ietf-submission/draft-bellis-unheaded-pqc-authentication-01.xml`; the `.md` twin beside it is not kept in step.

## Algorithms

| Algorithm | Standard | Purpose |
|-----------|----------|---------|
| **ML-DSA** (FIPS 204) | Module-Lattice Digital Signature | Monad signature validation, service identity |
| **ML-KEM** (FIPS 203) | Module-Lattice Key Encapsulation | Key exchange for encrypted control channels |
| **SLH-DSA** (FIPS 205) | Stateless Hash-Based Digital Signature | Long-term identity keys, firmware signing |

## In the code

| Piece | What it does |
|-------|--------------|
| `pkg/crypto/pqc/` | ML-DSA, ML-KEM, SLH-DSA, HQC (reserved) and a KEM tunnel on `github.com/cloudflare/circl` |
| `pkg/crypto/mlsig/` | What the Kingdom signs its own state with: ML-DSA-87 for new keys, ML-DSA-65 verified until the crypto policy's date, on Go's `crypto/mldsa` ([[Crypto Policy|Crypto-Policy]], "Signed state") |
| `services/wotan/internal/signing/` | ML-DSA required on `config.*` topics, trusted keys only, replay window ([[Wotan Topic Signing|Wotan-Topic-Signing]]) |
| `ebpf/shield-ebpf` | Nothing. Layer-1 (XDP) verification is design only: the `PQC_SIG_STATUS` map and its fast-path check had no caller and no writer and were removed (S-TRUE-WIRE Step 233). The draft's Phases 1-3 carry an implementation-status note |
| `pkg/pqc_policy/` | NIST-level policy (the KEM registry in `services/sophia` went with the service, ADR-147; archived in `unheaded-role-services`) |

SLH-DSA signing is hedged (since 2026-11-21): `SLHDSASigner.Sign` uses FIPS 205's randomized variant, with fresh bytes from `crypto/rand` in every signature, so two signatures over one message differ and both verify. If the random source fails, signing fails; it does not fall back to the deterministic variant, which only the package's tests can call. No production code signs with SLH-DSA yet, and nothing stores a signature, so no verifier or stored value was affected.

## Built

- Service mTLS (`pkg/transport/mtls`) is ADR-105 Strict: TLS 1.3 only, hybrid ML-KEM key exchange only, no classical fallback (`pqtls.ApplyStrict`). See [[Post-Quantum Key Exchange|Post-Quantum-Key-Exchange]].

## Specified, not built

- No PQ service certificates, firmware attestation or container image signing. Release files are signed with keyless cosign (`.github/workflows/release.yml`: each file gets a Sigstore bundle, and the SBOM is attested against `checksums.txt`); that signature is classical (ECDSA through Fulcio), not post-quantum. Verify a release with `scripts/verify-release.sh` ([[Releases]]).

## Tests

`go test ./pkg/crypto/pqc/` covers the algorithm registry, parameter sets, signature binding (pass, fail, ML-DSA), constant-time hash-prefix checks, KEM tunnel key derivation, and benchmarks (`pqc_bench_test.go`). Wotan's signing tests cover tamper, untrusted-key and replay rejection.

## Migration Path

PQC authentication runs in hybrid mode alongside classical cryptography:

1. **Phase 1** — PQC signatures alongside classical ones (today: ML-DSA on signed topics, seals and evidence)
2. **Phase 2** — PQC-primary with classical fallback
3. **Phase 3** — PQC-only for all authentication

---

