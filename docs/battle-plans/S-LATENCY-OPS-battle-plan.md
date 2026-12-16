<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-LATENCY-OPS BATTLE PLAN: 8 Phases, 74 Steps

**Date**: 2026-12-11
**Status**: done 2026-12-16 but Step 69 (Stevie looks at the panels). Step 62 was not run apart: the merge's tree is the one Step 59 verified.
**Sprint**: S-LATENCY-OPS. ADR-162: each latency operation the probe measures reaches the dashboard under its own name, and accept is measured. Queued fix 2 of 2026-12-11.
**Prerequisite**: develop clean; root on west for the eBPF gates (`scripts/test-go-root.sh`, `check-ebpf-loads.sh`, `check-ebpf-insns.sh`); ADR-162's L1 to L3 ruled or taken on its recommendations.
**Target**: the four latency panels each show their own operation's samples on west, or say plainly that there are none; the collector reads `LATENCY_EVENTS` within a per-second cap and counts what it drops; accept is measured for non-blocking calls; the verified-instruction baseline holds the two new programs.
**Estimated duration**: 8 to 10 hours, unattended but for L1 to L3.
**Agent strategy**: one coordinator on `feat/latency-ops` in its own worktree; one fresh reviewer at Phase 6. Opus: the change loads into the kernel.
**Commit cadence**: at every exit gate and every 5 steps; signed or `--no-gpg-sign`; files by name; never pushed.
**Stuck protocol**: 3x a step's estimate or 2 failed debug attempts → `[STUCK]`; the accept half (Phase 3) may be stuck alone and the rest still merges.

## Decisions taken unless Stevie says otherwise

| # | Taken | Why |
|---|---|---|
| L1 | read `LATENCY_EVENTS`; the map stays for its counters | the operation is already sent; no frozen layout changes |
| L2 | accept: enter to exit of `inet_csk_accept`, non-blocking calls only | a blocking call times the wait for a client |
| L3 | `TRACE_LATENCY_EVENTS_PER_SEC`, default 10,000, for each operation (changed in review: one budget for all let a flood of sends hide every connect) | a send-heavy host cannot flood Wotan and the dashboard |

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes west · [TEST] written first, seen red

```
R=/home/govan/tmp/unheaded
W=/home/govan/tmp/wt/latency-ops
S=/home/govan/.local/state/unheaded/latency-ops
```

---

## PHASE 0: PREFLIGHT AND THE QUESTION ADR-162 LEFT OPEN (Steps 1-10)

- [x] **Step 1** [B]: `cd $R && git status --short && mkdir -p $S && git worktree add -b feat/latency-ops $W develop`
- [x] **Step 2** [B] ~20m: the baseline: V-SUITE, V-GATES, and the root tests with fresh objects (`EBPF_LOAD_TARGET_DIR=$S/objs-baseline`; S-HOMECOMING's trap: stale objects under `ebpf/target/load-gate` are reused). Write `$S/baseline.txt`.
- [x] **Step 3** [S][R] ~10m: which latency object the running collector loads: `systemctl cat unheaded-trace-collector`, its flags and ELF paths; `sudo bpftool prog show | grep -E 'tcp_(send|recv)msg|tcp_v4_connect|tcp_connect'` (names and the object they came from).
- [x] **Step 4** [V]: write in `$S/which.txt` whether `latency-probe` or `tcp-latency` feeds `traces.latency` on west, or both. Both → the plan changes the one the collector loads; the other is listed for Stevie (two programs on one hook is ADR-012's business).
- [x] **Step 5** [R] ~10m: `ebpf/latency-probe/src/main.rs` whole; `ebpf/common/src/lib.rs` `LatencyEvent` and `LatencyOperation`; `cmd/trace-collector-go/latency_reader.go` and `latency_kprobe.go`; the dashboard's `internal/ebpf/types.go` (`LatencyOperation`) and how it builds per-operation windows; the panels in `dashboard.js`.
- [x] **Step 6** [S][B] ~5m: the live drop counter: `sudo bpftool map dump name <stats map>` for the latency object, to `$S/drops.before` (STAT_EVENTS_DROPPED: the ring nobody reads).
- [x] **Step 7** [S][B] ~5m: `inet_csk_accept`'s signature on this kernel: `sudo bpftool btf dump file /sys/kernel/btf/vmlinux format c | grep -n 'inet_csk_accept\|struct proto_accept_arg' | head` (since 6.10 the flags travel in `struct proto_accept_arg`).
- [x] **Step 8** [V]: Step 7 gives the signature. Write it to `$S/accept-sig.txt`; Phase 3 reads the flags from there.
- [x] **Step 9** [B] ~2m: `go test ./cmd/trace-collector-go/ ./cmd/dashboard-backend/...` green on the branch.
- [x] **Step 10** [V]: **PHASE 0 EXIT GATE**: `$S/which.txt`, `$S/accept-sig.txt`, baseline recorded.

## PHASE 1: THE COLLECTOR READS THE RING (Steps 11-26)

- [x] **Step 11** [TEST] ~30m: `cmd/trace-collector-go/latency_events_test.go`, with a fake ring:
  - one event of each operation becomes one sample under its own name (`tcp_send`, `tcp_recv`, `tcp_connect`, `tcp_accept`);
  - an unknown operation byte is counted and dropped, never named;
  - the window's aggregate per (operation, pid, trace id) matches the samples (min, max, count, latest);
  - the per-second cap holds: over it, events are counted in `unheaded_latency_events_dropped_total{operation}` and not queued;
  - a short record (truncated) is refused and counted.
- [x] **Step 12** [B][V]: red.
- [x] **Step 13** [W] ~60m: `latency_events.go`: a `ringbuf.Reader` on `LATENCY_EVENTS` (cilium/ebpf, already a dependency), the Go mirror of `LatencyEvent` (its size checked against `pkg/protocol/bpfschema`), the decoder, the window and the cap; the cap from `TRACE_LATENCY_EVENTS_PER_SEC`, validated at start.
- [x] **Step 14** [B][V]: green with `-race`.
- [x] **Step 15** [B][V] ~10m: one mutant each for the cap, the unknown-operation drop and the truncation guard → red; `$S/collector-mutants.txt`.
- [x] **Step 16** [TEST] ~15m: a fuzz target `FuzzLatencyEventDecode`: never panics; it accepts only records of the exact size.
- [x] **Step 17** [B][V]: 60 s fuzz, no crasher.
- [x] **Step 18** [W] ~20m: publishing: samples go to `traces.latency` with their true `operation`. `latencyMapEvent` stops naming an operation. It keeps the map's counters for `/metrics` only, or goes if nothing reads it (grep first).
- [x] **Step 19** [TEST] ~15m: the published message for each operation carries that operation, and no message says `tcp_send` for a recv sample (the old bug, as a regression test).
- [x] **Step 20** [B][V]: green.
- [x] **Step 21** [B] ~2m: `scripts/check-netip.sh`, `scripts/check-gosec-ratchet.sh`, `scripts/check-nosec-ratchet.sh`.
- [x] **Step 22** [W] ~10m: `wiki/` page of the trace collector: the ring, the cap and its key, the drop metric.
- [x] **Step 23** [W] ~10m: an alert rule only if the policy file asks for one (`observability/alerting/policy.yaml`). A drop rate is a ticket at most, and the digest carries it (one digest a day).
- [x] **Step 24** [B][V]: `go run ./cmd/alert-policy --check` and the rules' promtool cases if a rule was added.
- [x] **Step 25** [C]: commit.
- [x] **Step 26** [V]: **PHASE 1 EXIT GATE**: Steps 14, 15, 17, 20 and 21 hold.

## PHASE 2: THE DASHBOARD (Steps 27-36)

- [x] **Step 27** [TEST] ~20m: the dashboard's latency handler: each operation's window is its own, and an operation with no samples answers `{"samples": 0}`, not an error.
- [x] **Step 28** [B][V]: red where it errors today.
- [x] **Step 29** [W] ~25m: the handler and `types.go` as the test says.
- [x] **Step 30** [TEST] ~20m: `jstest/latency_panels.cjs`: a panel with zero samples reads "no samples in the last N minutes"; a panel for an operation the host does not measure reads "not measured on this host"; four operations render four series.
- [x] **Step 31** [B][V]: red, then [W] `dashboard.js`, then green.
- [x] **Step 32** [B][V]: `scripts/check-js-lint.sh`.
- [x] **Step 33** [W]: the drop rate beside the panels (from `/metrics` through the existing stats call).
- [x] **Step 34** [B][V]: `go test -race ./cmd/dashboard-backend/...`.
- [x] **Step 35** [C]: commit.
- [x] **Step 36** [V]: **PHASE 2 EXIT GATE**.

## PHASE 3: ACCEPT (Steps 37-50)

- [x] **Step 37** [R] ~10m: `$S/accept-sig.txt`; how the other kprobes stash their start time (a per-tid map) in `main.rs`.
- [x] **Step 38** [TEST] ~20m: off-target Rust tests in `ebpf/common` for the pure parts: the non-blocking flag check from the accept argument's flags (`O_NONBLOCK`), the latency arithmetic, the event fill.
- [x] **Step 39** [B][V]: `cargo test -p <common crate>` red.
- [x] **Step 40** [W] ~60m: `tcp_accept_enter` (kprobe on `inet_csk_accept`: read the flags per `$S/accept-sig.txt`, stash time and flags by tid) and `tcp_accept_exit` (kretprobe: a non-null return and a non-blocking flag → `send_latency_event(..., TcpAccept)`; else delete the stash and count it as skipped).
- [x] **Step 41** [B][V]: green; `cargo build --release` of the object.
- [x] **Step 42** [W] ~5m: two rows in `kprobeAttachments` (`latency_kprobe.go`).
- [x] **Step 43** [S][B] ~10m: `scripts/check-ebpf-loads.sh` with fresh objects → the two new programs load.
- [x] **Step 44** [S][B] ~10m: `scripts/check-ebpf-insns.sh --update` writes two new rows; read the diff: only the two new names and no other row moved more than 10%.
- [x] **Step 45** [S][TEST] ~30m: a root lab test (the pattern of `tests/hopchecks`, in a netns): a non-blocking accept server and a client; one `tcp_accept` event with a plausible latency, and none for a blocking accept.
- [x] **Step 46** [S][B][V]: green as root.
- [x] **Step 47** [B]: `scripts/check-objtrust*` or the object trust gate, if the object's hash is pinned.
- [x] **Step 48** [C]: commit (the baseline rows with it).
- [x] **Step 49** [D] ~30m: the verifier refuses the flags read → read the argument by BTF (`bpf_core_read`) as the other probes do; two tries, then `[STUCK]` on Phase 3 alone. The accept panel then says "not measured on this host".
- [x] **Step 50** [V]: **PHASE 3 EXIT GATE**: Steps 43, 44 and 46 hold, or `[STUCK]` recorded.

## PHASE 4: GATES (Steps 51-55)

- [x] **Step 51** [B] ~60m: develop in; V-SUITE, V-GATES, and the root tests with fresh objects (`TAG=pre-review`).
- [x] **Step 52** [V]: nothing new red.
- [x] **Step 53** [B]: `scripts/check-sbom-trend.sh`, `scripts/check-dependency-baseline.sh`: no module added.
- [x] **Step 54** [C]: commit fixes.
- [x] **Step 55** [V]: **PHASE 4 EXIT GATE**.

## PHASE 5: REVIEW (Steps 56-60)

- [x] **Step 56** [B] ~40m: one fresh reviewer (Appendix C) → `$S/review.md`.
- [x] **Step 57** [D]: fix medium and above with a test that fails without the fix; low under 15 minutes.
- [x] **Step 58** [B]: a second reviewer if anything was high; the last record ends `VERDICT: ready`.
- [x] **Step 59** [B] ~60m: `TAG=final` suite, gates, root tests, and both fuzz targets for 60 s.
- [x] **Step 60** [V]: **PHASE 5 EXIT GATE**: nothing new red, no crasher.

## PHASE 6: MERGE (Steps 61-64)

- [x] **Step 61** [C]: **MERGE** alone: `cd $R && test -z "$(git status --short --untracked-files=no)" && git merge --no-ff -S -q feat/latency-ops -m 'Merge feat/latency-ops: latency by operation, accept measured (ADR-162)'`
- [x] **Step 62** [B] ~60m: a clean detached worktree at develop: the suite, the gates and the root tests (`TAG=after-merge`).
- [x] **Step 63** [V]: nothing new red; red twice → `git revert -m 1`, `[STUCK]`.
- [x] **Step 64** [V]: **PHASE 6 EXIT GATE**: branch and worktrees removed.

## PHASE 7: LIVE ON WEST (Steps 65-70)

- [x] **Step 65** [S][LIVE]: `scripts/monitoring/maintenance.sh 30m "S-LATENCY-OPS"`.
- [x] **Step 66** [S][LIVE] ~10m: the collector and its objects: back up the installed binary and the ELF (`/var/backups/latency-ops/`), install the new ones the way the unit expects (its trust check pins the object directory), `systemctl restart unheaded-trace-collector`. **Rollback:** restore both and restart.
- [x] **Step 67** [S][LIVE] ~8m: the dashboard image, as S-FLOW-NAMES Step 85 (rollback tag `:pre-latency-ops`).
- [x] **Step 68** [V] ~10m: after 10 minutes, the logged-in latency API holds samples for `tcp_send`, `tcp_recv` and `tcp_connect`, and for `tcp_accept` once something accepts; the drop counter is under the cap; `$S/drops.after` against `$S/drops.before` (the ring is read now).
- [ ] **Step 69** [STEVIE]: the four panels in his browser.
- [x] **Step 70** [V]: **PHASE 7 EXIT GATE**: Step 68 holds; the silence is ended.

## PHASE 8: CLOSE (Steps 71-74)

- [x] **Step 71** [W]: ADR-162 "Built" with the merge commit; the index row.
- [x] **Step 72** [W]: `~/tmp/next.md`.
- [x] **Step 73** [C]: commit the ADR and this plan's boxes.
- [x] **Step 74** [V]: **PLAN EXIT**: `git status --short` shows only `?? demos/doom/`.

---

## APPENDIX A: EMERGENCY PROCEDURES

- **A1. The collector does not start with the new object.** Restore the `.before` binary and ELF, restart, `[STUCK]`. The verifier's message is in the journal.
- **A2. The ring reader takes too much CPU.** Lowering `TRACE_LATENCY_EVENTS_PER_SEC` helps a little (2 ns an event past it, 40 ns under it); the read itself stays. If that is too much, start the collector with `--enable-latency-probe=false` (check the flag with `--help`): the panels then say that nothing is measured.

## APPENDIX B: VERIFICATION BLOCKS

As S-FLOW-NAMES Appendix B. Root tests: `EBPF_LOAD_TARGET_DIR=$S/objs-$TAG sudo -E scripts/test-go-root.sh 2>&1 | tail -6` (never reuse objects from `ebpf/target/load-gate`).

## APPENDIX C: THE REVIEWER'S BRIEF

> You are reviewing code you did not write. Repository `/home/govan/tmp/wt/latency-ops`, branch `feat/latency-ops`. Read ADR-162, then `git diff develop...HEAD`. Change nothing in the tree. Try:
> - to flood the collector through the ring, or make it allocate without bound;
> - to get a sample published under the wrong operation;
> - to crash the decoder with a short or long record;
> - to make the accept probe read past its argument, or time a blocking accept.
>
> Weaken each check in a copy (`go test -overlay` from a scratch directory) and see whether a test goes red. Wrap `go test` in `systemd-run --user --scope -p MemoryMax=6G`; no sudo. Write `/home/govan/.local/state/unheaded/latency-ops/review.md`: method in five lines; a table `id | severity | file:line | what an attacker does | fix`; the last line exactly `VERDICT: ready` or `VERDICT: not ready`.

---

*S-LATENCY-OPS Battle Plan, forged 2026-12-11*
