# SBOM — Software Bill of Materials

Dependency tracking, license compliance and supply-chain scanning for Unheaded. Unheaded is GPL-3.0-or-later; the protocol specs are dual GPL-3.0 / Apache-2.0 (`LICENSE-PROTOCOLS`); the eBPF workspace is GPL-2.0-only, as the kernel requires.

## Dependency Breakdown

| Ecosystem | Manifest | Primary licenses |
|-----------|----------|------------------|
| Go modules | `go.mod`, `tools/gosec/go.mod` (list: `sbom/go-dependencies.json`, `LICENSES/sbom-go-modules.txt`) | MIT, Apache-2.0, BSD-3-Clause |
| Rust crates | `ebpf/`, `crates/*/Cargo.toml` (`sbom/rust-dependencies.json`) | MIT, Apache-2.0 |
| Python | every tracked `requirements*.txt` (and `sbom/python-pip-freeze.txt` when `PYTHON_VENV` names a venv), in `sbom/python-dependencies.json` | mixed: `sbom/SBOM.md` names the GPL family and the proprietary ones |
| System (libbpf, etc.) | — | LGPL-2.1, GPL-2.0 |

There is no npm in the repo: the front ends are vanilla JS (ADR-006) and JS lint is oxlint. CDN-loaded files are in `sbom/javascript-dependencies.json`.

`scripts/generate-sbom.sh` reads licenses from what is on the host. No venv by default: the Zhen venv (`~/.venv/zhen`) was retired on 2026-12-07 (Stevie, ask 38) after the 26.04 upgrade removed the Python 3.13 it was built on; it is moved aside on west as `~/.venv/zhen.retired-2026-12-07`. `PYTHON_VENV` names a venv to freeze and read. A package no venv holds keeps the license the last run read for that very version, and the report counts those as carried. Set `PYTHON_EXTRA_VENVS` to the CI tools' venv too, or the CI manifest's packages list as not read. On west that is `/var/tmp/s-clean-cut-civenv`, a scratch venv, rebuilt from `.github/ci-python/requirements.txt` when it goes.

ScanCode is not in `~/.venv/zhen`: it was removed on 2026-11-18 with the 52 packages only it needed, which took `soupsieve` and its three advisories out of the freeze. A full licence scan, when one is wanted, runs from a throwaway venv of its own, made for the scan and deleted after. The last scan's output is `docs/legal/scancode-full.json` (2026-04-04).

The notebooks under `notebooks/` carry no requirements file since 2026-11-21 (FND-040, decision pack 2026-11-18 row 41): nothing in the stack or CI runs them, and a lock would have put 114 packages into the dependency baseline. They run from a throwaway environment of the reader's own (`notebooks/README.md`); the tracked requirements files are `.github/ci-python/requirements.txt` and `raft/requirements.txt`, both fully pinned and audited by `scripts/check-python-audit.sh`.

The March 2026 audit counted 553 dependencies; that number included npm packages since removed and is not regenerated.

## GPL Boundary

`scripts/verify-gpl-boundary.sh` (workflow `gpl-boundary.yml`) classifies every third-party Go module and Rust crate license as permissive, LGPL, GPL, GPL-2.0-only or AGPL:

- First-party manifests are skipped: they are GPL by project license.
- **GPL-2.0-only dependencies are flagged**: they cannot be combined with GPL-3.0-or-later code. GPL-2.0-or-later is fine (3.0 is elected). A bare `GPL-2.0` counts as -only.
- The classifier has its own test, `scripts/test-gpl-boundary-classifier.sh`.

`sbom-audit.yml` also runs `go-licenses check ./...` with an allow-list of MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause and ISC, ignoring this module and `modernc.org/mathutil` (BSD-3-Clause the classifier misses).

## SPDX Headers

Source files carry `SPDX-License-Identifier` headers. `scripts/check-spdx.sh --langs go,rs --forbid MIT` (CI job `spdx-check`) fails if a tracked Go or Rust file lacks one or declares MIT; `scripts/spdx-backfill.sh --apply` adds the two-line header (scope and identifier rule in `scripts/lib/spdx.sh`; vendored `llama.cpp/`, `doom/`, `crates/xv6-mbc/upstream/` are out of scope). Python and shell are reported (`--langs py,sh`) but not gated: 6 fixtures still lack a header. What remains MIT and why: `docs/legal/LICENSE-MIT.md`.

## Audit Process

1. **SBOM** — `sbom.yml` (Anchore SBOM action, SPDX JSON) and `sbom-audit.yml` (`syft dir:.` → `sbom-results/sbom-cyclonedx.json` + `sbom-spdx.json`; syft and grype pinned through `scripts/ci-install-tools.sh`).
2. **Vulnerabilities** — grype on the SBOM (SARIF upload), `govulncheck ./...` and `cargo audit` per Rust workspace (`security.yml`), `scripts/check-python-audit.sh` for Python.
3. **Licenses** — the GPL boundary check and `go-licenses` above.
4. **Manual review** — new dependencies need explicit approval (ADR-004).

## Native CVE matcher

`cmd/vulnmatch` reads the components a tree pins (`go.mod`, `Cargo.lock`, `requirements*.txt`, `sbom/python-pip-freeze.txt`, optionally `sbom/go-dependencies.json` or `sbom/rust-dependencies.json`), matches them against OSV records in a local directory, and marks any CVE in kev-poller's catalog. It is stage 1a of DP-721: lock data only, replacing no trivy use yet. Trivy stays pinned until each stage replaces its use.

Today it runs on synthetic fixtures only (`scripts/vulnmatch-fixture.sh`). OSV is an outside data source the third-party sitting has not confirmed, so the tool has no network code: it reads records from a directory and nothing else. Requirement lines that are not exact pins are reported as not checked, never as clean. A directory under the root it cannot read (the root-only `configs/keys` and `configs/certs/dev/*` in a dev checkout) is skipped and named on stderr as not checked, and counted in the summary line; an unreadable root is an error. Tyrin's enrichment refuses a scan that skipped a directory.

## Output Formats

- **SPDX JSON** and **CycloneDX JSON** from syft (`sbom-results/`)
- **Human-readable** — `LICENSES/THIRD_PARTY.md`

---

> **Source:** `.github/workflows/sbom.yml`, `sbom-audit.yml`, `gpl-boundary.yml`, `security.yml` · `scripts/verify-gpl-boundary.sh`
