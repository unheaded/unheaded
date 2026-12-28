# LICH Campaigns

The LICH is the automated adversary: fuzz harnesses, offensive campaign modules, and red-team scenarios run against the Kingdom's own code. Attack taxonomy: [[Dark Grimoire|Dark-Grimoire]]. Framework decisions: ADR-062 (fuzz / red team / pentest), ADR-063 (Akira summons the LICH).

## Three parts

| Part | Where | Run |
|------|-------|-----|
| Go fuzz harnesses | `tomb/lich/harnesses/lich_NNN_*_test.go` | `tomb/lich/lich-runner.sh [--harness 001] [--time 300s] [--parallel 4]` (exit 1 when a target fails, no longer exists or none ran); crashes triaged by `crash-triage.sh`, reports in `tomb/lich/results/` |
| Rust fuzz targets | `crates/lich-fuzz/` (LICH-007 to 010) | cargo-fuzz |
| Campaign modules | `cmd/lich-security/campaigns/` D1–D6 | `lich-security` against the running stack |

## Harnesses

A file marked "model" fuzzes code written in the test file itself, so it says nothing about the product. Each such file says so at its top.

| ID | Target | Runs the product's code |
|----|--------|-------------------------|
| 001 | Monad wire format parser | model; only the checksum and the exponent decoder are real |
| 002 | Monad codec | yes (`pkg/protocol/encoding`) |
| 003 | CRC-16 collisions | yes (`pkg/protocol/encoding`) |
| 004 | MBC parser | model |
| 005 | Kernel interface (eBPF loader) | model; the loader itself is fuzzed in its own package |
| 006 | Lifecycle state machine | model; the package was deleted 2026-11-04 |
| 007 | MBC in eBPF | model |
| 008 | Ring buffer | `lich_008_real_ringbuffer_test.go` yes (`pkg/logagg`); `lich_008_wotan_cache_test.go` model |
| 009 | Cross-flow composite key collisions | model |
| 010 | WAL integrity | `lich_010_real_storage_wal_test.go` yes (`pkg/storage/wal`); `lich_010_wal_integrity_test.go` model |
| 011 | Sophia dictionary sync | `lich_011_real_sophiasync_test.go` yes (`pkg/protocol/sophiasync`); `lich_011_sophia_hotswap_test.go` model |
| 012 | PQC signature fuzzing | yes (`pkg/crypto/pqc`) |
| 013 | HTTP APIs | model |
| 014 | Cross-service flows | model; only the exponent codec and the checksum are real |

`tomb/lich/LICH-012-config-convergence/` is a separate red-team scenario for Mímir's Law (ADR-043) that reuses the 012 number; older docs also use LICH-001/005 for "network recon" and "credential brute-force" scenarios. The harness file names above are authoritative.

Through the MCP server (`cmd/lich-mcp`) a harness runs in a sandbox, whose limits are `limits:` in `configs/lich-mcp.yaml`. `pids` (default 1024) is how many processes and threads one sandbox may have: a cold Go build needs more than 256. The rest: `tomb/lich/LICH-MCP-README.md`.

## Campaign modules (lich-security)

| Module | Tests |
|--------|-------|
| D1 | Auth bypass |
| D2 | Injection |
| D3 | Transport security (TLS posture; skips verification on purpose) |
| D4 | Secrets exposure |
| D5 | Privilege escalation |
| D6 | Denial of service |

A campaign that could not run (an unknown name; D1, D2, D5 and D6 when the gateway does not answer) is `[ERROR]`, not a pass. A test that had nothing to look at is named and its campaign is `[INCOMPLETE]`: D3 when Wotan does not answer or the gateway speaks no TLS, D4 without a source tree or a gateway. The exit code is 1 for an error, an incomplete campaign or a finding.

D1's token tests need to sign tokens: `-token-key` is the private key of a service that the tested one trusts and lets call it, `-token-caller` its name, `-token-audience` the tested service's name, `-token-url` a guarded URL of it. A good token, valid for one minute, must be accepted first; then the same token expired, altered, signed by another key, for another audience, from another issuer and unsigned must each be refused. Without a key, or when the good token is refused, they are named as not tested. A replayed token is not tested: a token is good until it expires (5 minutes for a service, 15 for a user), by design, and its audience stops its use at another service. Tokens of users are not tested: only their issuer can sign them.

No module tests these; until 2026-12-28 they were counted as passed: a missing service token (D1); log and header injection (D2); a missing client certificate, the redirect to HTTPS (D3); altered role claims, one user reaching another's data (D5); a slow client, rate limits (D6).

## Workflow

Pick a grimoire class → write or extend a harness with seeds (`tomb/lich/seeds/`) → run → triage crashes → file a finding in `compliance/findings/register.yaml` → fix with a regression test → harness stays in the suite.

## CI

| Targets | Where | When |
|---|---|---|
| Go `Fuzz*` (every package) | `security.yml` job `lich-fuzz` | every push, 10 s each; nightly |
| Rust libFuzzer (`crates/monad-mbc/fuzz`, `crates/lich-fuzz`) | `lich.yml` via `scripts/lich-cargo-fuzz.sh` | push touching a fuzzed crate, 60 s each; nightly, 1 h each with a cached corpus |

Locally: `scripts/lich-cargo-fuzz.sh --list`, then `scripts/lich-cargo-fuzz.sh --time 60 [target...]` (nightly Rust, no cargo-fuzz needed). A crash fails the run and keeps the input under `<out>/artifacts/<target>/`.

Without a fuzzer: `cargo test --test seeded_execute` in `crates/monad-mbc` runs the body of `fuzz_mbc_execute` (`execute::run_fuzz_input`) on the committed seeds and on 50,000 inputs from a seeded generator, with no coverage guidance. A failure prints the seed and the case; `MBC_SEEDED_SEED` and `MBC_SEEDED_CASES` replay or widen the run.

---

> **Sources:** [docs/security/lich-campaigns.md](../docs/security/lich-campaigns.md) · [docs/security/lich-execution.md](../docs/security/lich-execution.md) · `tomb/lich/`
