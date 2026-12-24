# ADR-065 — aya 0.1.x → 0.13.x Major-Version Migration Plan

**Status:** Superseded by Phase-A finding 2026-05-08 — see addendum below. No migration needed.
**Date:** 2026-05-07 (original); 2026-05-08 (superseded)
**Deciders:** unheaded-architect (BPF target / verifier impact) + unheaded-developer (impl + smoke recipe) + unheaded-marshal (gate enforcement)
**Aligns with:** ADR-003 (eBPF Rust + Aya framework choice), ADR-012 (BPF verifier risk mitigation), ADR-052 (timeline + battle-plan source-of-truth policy)

**Triggered by:** Marshal-shift-2026-05-07 Phase 3 + parking lot. The patch-level upgrade path within `^0.1` semver is exhausted (`cargo update -p aya-ebpf -p aya-log-ebpf` on 2026-05-07 returned "Locking 0 packages"). Upstream current is **aya 0.13.x**. The kanban-tracked goal `ebpf-aya-upgrade-mn05` cannot be closed by a patch update — it requires a major-version bump, which requires a Cargo.toml edit, which requires this ADR per ADR-052.

---

## Context

### What we have today

- **`ebpf/Cargo.toml`** — `aya-ebpf = "0.1"` (resolves to 0.1.1), `aya-log-ebpf = "0.1"` (resolves to 0.1.0), plus `aya-ebpf-bindings 0.1.2`, `aya-ebpf-macros 0.1.2`, `aya-ebpf-cty 0.2.3`.
- **`cmd/ebpf-loader/Cargo.toml`** — userspace `aya = "0.13"` (already on the current major release on the userspace side).
- **`scripts/bpf-verifier-check.sh`** — gate at 7 % budget today (~69,793 / 900,000 instructions per program).
- **23 eBPF programs** in the `ebpf/` workspace covering the protocol foundation (monad-cpu, packet-marker, flow-tracker, latency-probe), the application tier (firewall, maglev, canary, qos), and Doom-on-Monad (monad-cpu-ebpf, hop-ebpf, etc.).

### The asymmetry that triggered this

The userspace half of the toolchain (`aya = "0.13"`) is on the current major. The kernel half (`aya-ebpf = "0.1"`) is two majors behind. Every BPF map shape, every helper signature, every program-type macro that crosses the userspace ↔ kernel boundary depends on the two halves agreeing. Today they nominally do (the verifier check passes at 7 % budget), but the further the kernel half drifts behind, the more likely a future userspace `aya` update introduces an incompatibility that we cannot unwind without first doing this migration.

### What "0.1 → 0.13" actually changes

Material changes upstream between 0.1.1 and 0.13.x (drawn from the public aya CHANGELOG; verify before code lands):

1. **Map types as proper generics** — `BPF_MAP_TYPE_HASH` etc. are now `HashMap<K, V>` with associated-type-bound constructors instead of the older `Array`/`HashMap` raw helpers. Affects every `.rs` file that declares a map.
2. **Program-type attribute macros refactored** — `#[xdp]`, `#[tracepoint]`, `#[kprobe]` had their internals reworked; signature changes possible for some attach types.
3. **Helper function module reshuffled** — many `aya_bpf::*` paths moved under `aya_ebpf::helpers::*`. Mass `use` rewrites.
4. **`aya-log-ebpf` string formatting** — output format compatible with the new userspace `aya-log` crate; older format may need adaptation.
5. **MSRV** — 0.13 likely raises minimum supported Rust to whatever the toolchain matrix needs. Our nightly cargo (1.95-nightly per Phase 3 verification) is well past any plausible MSRV.

This is a non-trivial migration. The kanban issue's "ELF-loader compatibility" framing is one symptom; the real shape is "all 23 BPF programs need their map declarations + helper imports rewritten."

---

## Decision

**Adopt a phased migration plan, executed in a feature branch, gated on a Linux verification host with `bpftool ≥ 7.7` and `libbpf ≥ 1.7`. Land the migration as one merge to `main` only after the full BPF verifier gate is green at the new major.**

The plan is exhaustively pre-flighted on this branch; main stays on 0.1.x until the merge.

---

## Migration phases

### Phase A — Pre-flight (no code changes)
- A1. Inventory all `aya_bpf::*` and `aya_ebpf::*` imports across `ebpf/` (grep + count).
- A2. Inventory all `BPF_MAP_TYPE_*` declarations and their `<K, V>` shapes.
- A3. Inventory all program-type attribute macros (`#[xdp]`, `#[tracepoint]`, `#[kprobe]`, `#[uprobe]`, `#[fexit]`, `#[fentry]`, `#[lsm]`, etc.).
- A4. Snapshot current `scripts/bpf-verifier-check.sh` output as the regression baseline (instruction count per program). Save to `tmp/bpf-baseline-pre-aya13.txt`.
- A5. Confirm Linux verification host has `bpftool ≥ 7.7`, `libbpf ≥ 1.7`, `bpf-linker` (Rust nightly + matching LLVM), and a kernel ≥ 6.0.

### Phase B — Feature branch
- B1. Branch `feat/aya-0.13-migration` off current `main`.
- B2. Bump `ebpf/Cargo.toml`: `aya-ebpf = "0.13"`, `aya-log-ebpf = "0.13"`.
- B3. `cargo update --workspace`. Capture lockfile diff.
- B4. `cargo build --release`. Catch the first wave of errors. Expect: `unresolved import` from path moves, `incompatible` for old map declarations, `attribute macro` errors for changed program types.

### Phase C — Mechanical fixes
- C1. Apply path rewrites: `aya_bpf::*` → `aya_ebpf::*`, helpers from `aya_bpf::helpers` → `aya_ebpf::helpers` (or wherever they actually moved — check upstream module layout).
- C2. Rewrite map declarations to the new generic shape. One PR-stack commit per category (HashMap, Array, RingBuf, etc.) for reviewability.
- C3. Fix program-type macros where signatures changed.
- C4. After each commit: `cargo build --release` must be green.

### Phase D — Verifier gate
- D1. `bash scripts/bpf-verifier-check.sh`. Compare instruction count per program against Phase A4 baseline.
- D2. Any program that crosses the budget ceiling (currently 900K) gets a focused fix; do NOT raise the budget unless every other option is exhausted.
- D3. `bpftool prog load` smoke against a running kernel for at least: monad-cpu-ebpf, packet-marker, flow-tracker, latency-probe, plus one application-tier program.

### Phase E — Integration smoke
- E1. `make test` from repo root (catches userspace consumers of the BPF maps).
- E2. Run the doom-runner end-to-end to confirm monad-cpu still executes (per `docs/doom/RUNBOOK.md`).
- E3. If WEST + EAST cross-host BPF flow graph is in a known-good state, smoke that too.

### Phase F — Merge
- F1. Round Table sign-off (Architect + Developer + BlackMage minimum).
- F2. Single merge commit to `main`. No squashing — preserve the per-category C2 commits for future archaeology.
- F3. Update `CLAUDE.md` Tech Stack table: aya version note.
- F4. Close kanban `ebpf-aya-upgrade-mn05`.
- F5. Park the next-recurring concern: `aya 0.14`, `0.15`, etc. drift policy.

---

## Smoke-test recipe (for daytime resumption)

```bash
# Phase A pre-flight
cd ~/tmp/unheaded
grep -r 'aya_bpf::' ebpf/ | wc -l                                    # path-rewrite count
grep -r 'BPF_MAP_TYPE_' ebpf/ | wc -l                                # map-decl count
bash scripts/bpf-verifier-check.sh > tmp/bpf-baseline-pre-aya13.txt  # instruction baseline

# Phase B branch
git switch -c feat/aya-0.13-migration
sed -i 's/aya-ebpf = "0.1"/aya-ebpf = "0.13"/' ebpf/Cargo.toml
sed -i 's/aya-log-ebpf = "0.1"/aya-log-ebpf = "0.13"/' ebpf/Cargo.toml
cd ebpf && cargo update --workspace && cd ..
cd ebpf && cargo build --release 2>&1 | tee /tmp/aya-build-1.log

# Phases C / D / E follow from the build errors per the spec above.
```

---

## Consequences

### Positive
- Userspace ↔ kernel `aya` versions in lockstep at 0.13.
- ELF map format aligned with `bpftool 7.7+` / `libbpf 1.7+`, closing `ebpf-aya-upgrade-mn05`.
- Removes a dependency-drift carry-cost that compounds with every userspace `aya` update.
- Establishes a BPF verifier-budget regression baseline for future major bumps.

### Negative
- Non-trivial migration — estimate **1-2 days of focused Developer time on a Linux host**, not unattended-safe.
- 23 BPF programs to touch; some may exceed verifier budget at the new major (Phase D2 risk).
- Until merged, the feature branch and `main` diverge — keep the branch short-lived.

### Open questions (resolve during migration)
- Does `aya-log-ebpf` 0.13 require userspace `aya-log` updates we haven't tracked?
- Does any of our 23 programs use a helper that was deprecated/removed between 0.1 and 0.13?
- Does the new map-type generic shape compose correctly with our existing `monad-common` / `pqc-common` shared types?

---

## Compliance

This ADR satisfies ADR-052 Rule 3: *no Cargo.toml edit without an in-tree ADR or battle-plan of record.* The migration itself, when it lands, will be cross-referenced from this ADR and from `references/timeline.md` per Rule 5.

---

## Phase-A Finding Addendum (2026-05-08) — Migration NOT needed

**Author:** Marshal drain shift 2026-05-08, executing Phase A pre-flight per the procedure above.
**Outcome:** ADR-065 is **superseded — no migration is required**.

### Empirical evidence

```bash
$ cargo search aya-ebpf
aya-ebpf = "0.1.1"             # A library for writing eBPF programs       ← latest published
aya-ebpf-macros = "0.1.2"
aya-ebpf-bindings = "0.1.2"
aya-ebpf-cty = "0.2.3"

$ cargo search aya-log-ebpf
aya-log-ebpf = "0.1.0"         # Logging for eBPF programs                  ← latest published
```

There is **no `aya-ebpf 0.13`** on crates.io. The 0.13.x major-version line exists only for the **userspace** `aya` crate (`cmd/ebpf-loader/Cargo.toml`). The kernel-side `aya-ebpf` crate is on its own version trajectory and `0.1.1` IS the current major.

### Why this happened

The upstream aya project versions its userspace and kernel-side crates **independently**. This is a deliberate split:
- `aya` (userspace) hit 0.13 because the loader API has churned heavily as kernel features expand.
- `aya-ebpf` (kernel programs) stays at 0.1.x because the BPF helper surface and program-type macros have been stable.

The original ADR-065 assumed the two would migrate in lockstep at the same major version. They do not.

### Phase-A inventory results (collected 2026-05-08)

| Metric | Count | Status |
|--------|-------|--------|
| `aya_bpf::` import paths | 0 | Already migrated (was the legacy module path) |
| `aya_ebpf::` import paths | 32 | Current; no rewrite needed |
| `BPF_MAP_TYPE_*` declarations | 14 (8 HASH, 4 XSKMAP, 1 ARRAY) | Current generic shape |
| Program-type macros | ~25 across 14 programs (#[xdp]×17, #[kprobe]×3, #[raw_tracepoint]×2, others) | Current attribute syntax |
| `cargo update -p aya-ebpf -p aya-log-ebpf` | NO-OP | Already at latest within `^0.1` |

### Resolution

Close the kanban item `ebpf-aya-upgrade-mn05` as **NOT REQUIRED**. The userspace `aya = "0.13"` and kernel-side `aya-ebpf = "0.1"` are both at their respective latest majors. The asymmetry is by design.

### What to watch for

- A future upstream release of `aya-ebpf 0.2` (or 1.0) WOULD trigger a real migration; if it ships, re-open this ADR or author ADR-068.
- The userspace `aya 0.14+` may carry compatibility expectations for the kernel-side; track via the aya release cadence in `references/timeline.md`.
- `bpftool` and `libbpf` versions are independent of the aya crate and continue to be tracked separately (currently `bpftool ≥ 7.7`, `libbpf ≥ 1.7` confirmed on WEST).

### What we keep from this ADR

- The Phase A → F migration recipe stays useful as a **template** for any future major-version aya upgrade. Don't delete it.
- The verifier-budget regression baseline procedure (Phase A4) is the canonical recipe for any BPF-touching dep change.

### Cross-reference

- Phase A inventory commands: see "Smoke-test recipe" section above.
- Marshal drain shift `references/battle-plan-marshal-drain-2026-05-08.md` Wave aya-0.13.x.
- Closes parking-lot entry `[STUCK-RENEW] aya 0.13.x major-version migration` from `references/marshal-parked-2026-05-07.md`.

---

## Addendum 2026-12-24: upstream moved; the upgrade waits on two new crates

Round 5 (`feat/r5-aya`), crates.io read on 2026-12-24. The watch item above ("a future `aya-ebpf 0.2`") has happened. The status line stands until Stevie decides.

| crate | in the lock files | newest published | note |
|---|---|---|---|
| `aya-ebpf` | 0.1.1 (2024-10-09) | 0.3.0 (2026-10-31) | 0.2.0 2026-06-24, 0.2.1 2026-06-30; 0.1.2 is yanked |
| `aya-ebpf-macros` | 0.1.2 (2025-11-17) | 0.4.0 (2026-10-27) | |
| `aya-ebpf-bindings` | 0.1.2 (2025-11-17) | 0.3.0 (2026-10-29) | |
| `aya-ebpf-cty` | 0.2.3 (2025-11-17) | 0.4.0 (2026-10-27) | |
| `aya-build` | 0.1.3 (2025-11-17) | 0.2.1 (2026-10-16) | build script helper of the four above |
| `aya` (userspace) | 0.13.1 (2024-11-01) | 0.16.0 (2026-10-28) | 0.14.0 2026-06-24, 0.15.0 2026-10-27; 0.13.2 is yanked |
| `aya-obj` | 0.2.1 (2024-11-01) | 0.6.0 (2026-10-27) | |
| `bpf-linker` (tool) | 0.10.2 (2026-02-27) | 0.13.0 (2026-11-02) | pinned on purpose: 0.11 dropped the rustc LLVM proxy (`static-analysis.yml`) |

There is still no `aya-ebpf 0.13`. Every lock file holds the newest version that is not yanked of the release line its manifest names, so `cargo update` moves no aya crate.

**Why nothing was bumped.** Measured with `cargo update -p` on a copy of the tree:

- `aya-ebpf` 0.2.1 or 0.3.0, in `ebpf/`, `cmd/ebpf-collector/ebpf-programs` and `crates/heimdall-bpf`: `aya-build` 0.2 brings `rustc_version` 0.4.1 and `which` 8.0.7 (with `libc`). `rustc_version` and `which` are in no lock file of this repository and not in `docs/policy/dependency-baseline.txt`. They run on the build host only (the build script looks for `rustup` and reads the `rustc` channel); nothing of them reaches a BPF object.
- `aya` 0.14.0, 0.15.0 or 0.16.0: `scopeguard` 1.2.0 enters the lock files of `cmd/ebpf-loader`, `cmd/ebpf-load-check` and `cmd/upc-bootctl`. It is already in the baseline (through `cmd/ebpf-collector` and `crates/zhend`). `cmd/ebpf-collector` alone takes 0.16.0 with no new name; it was left at 0.13.1 so the four loaders keep one version.

A new name needs an admission (ADR-096 §2). None was made.

**The card's blocker is the map-definition style, not the version.** `bpftool gen skeleton` (bpftool 7.7.0, libbpf 1.7; opens the object, loads nothing) on today's objects: `libbpf: elf: legacy map definitions in 'maps' section are not supported by libbpf v1.0+`. So `scripts/load-ebpf.sh` (`bpftool prog load`; `make pin-ebpf`, `make load-ebpf`) cannot load them. In `aya-ebpf` 0.3.0 `#[map]` still writes the legacy `maps` section; BTF maps are a separate opt-in (`#[btf_map]`, `aya_ebpf::btf_maps`, section `.maps`, since 0.2.0). A version bump leaves all 149 map definitions legacy. Moving them means BTF in every object (see the `--btf` note in `ebpf/.cargo/config.toml`) and BTF map decoding in `pkg/ebpf`, which reads 20- and 28-byte definitions only. The loaders in use (aya 0.13.1, `pkg/ebpf`, cilium/ebpf) read the legacy section, which is why nothing is broken.

**What the bump will change in the sources** (read from the 0.3.0 source, not compiled): map methods return `i32` errors where they returned `c_long`/`i64` (`insert`, `remove`, `push`, `output`); `Queue::pop` returns `Result<Option<T>, i32>`; `ProgramArray::tail_call` returns `()` (three call sites, in `nfv-ebpf` and `monad-cpu-ebpf`); `RetProbeContext::ret` returns `T`, not `Option<T>`; `FromPtRegs` bounds became `Argument`; MSRV 1.98. Phases A to F above remain the recipe.
