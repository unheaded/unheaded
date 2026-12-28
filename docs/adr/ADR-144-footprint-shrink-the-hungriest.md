<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-144: Footprint: measure the stack, then shrink the hungriest parts

**Status:** Proposed (parked). The measurement is done. Item 1, the trace collector, is fixed and live on west since 2026-11-15 (S-WATCH-TRUE), on east not. Missing: the target for a small host and the budget gate; the other items are as "Update 2026-11-21" says.
**Date:** 2026-11-12
**Related:** ADR-012 (eBPF instruction budget), ADR-092 (log pipeline), ADR-117 (one Grafana), ADR-100 (SLOs), ADR-116 (monitor the monitors), ADR-142 (Wotan speed), ADR-112 (plan freeze), `wiki/Profiling.md`, `scripts/check-unit-ceilings.sh`, S-E1-LIVE Evening 16 (the log store week).

## The pitch (Stevie, 2026-11-12, verbatim)

> look into highest cpu usage and highest mem usage items in our stack - we're currently at 5.9GB consumed memory and 10% cpu with trace-collector pinning a core around 90% ---- would like to assess then write up a future ADR for optimizing the hungriest of our application to shrink system footprint (unheaded is meant to be something other applications and services run on for easy monitoring and compliance out of the box)

## How it was measured

On west, 2026-11-12 about 07:10 UTC, three and a half hours after a boot, the whole stack up, Zhen and its model server down (as left), one Claude Code session running. CPU is each cgroup's `cpu.stat` over a 120 s window, as a share of one core. Memory is the cgroup's `memory.current` (which counts page cache the kernel will give back) and, beside it, the anonymous part from `memory.stat` (what the process really holds). The trace collector was then profiled for 10 s with `strace -c` and `perf`. West has 12 cores and 14.3 GiB.

## What it costs today

**The host:** 6.8% busy across 12 cores. `free` says 5.3 GiB used, but anonymous memory is 2.0 GiB for the whole host (0.4 GiB of that was the measuring session itself) and 7.8 GiB is page cache. The 5.9 GiB that was seen is mostly cache: under pressure the kernel returns it. The stack's own anonymous memory is about 1.5 GiB.

**CPU, top of the list (share of one core):**

| Component | CPU | Ours? |
|---|---:|---|
| `unheaded-trace-collector` | 49.9% | ours |
| ClickHouse | 3.8% | third party |
| Wotan | 3.0% | ours |
| dashboard-backend | 2.8% | ours |
| containerd | 1.8% | third party |
| Akira | 1.4% | ours |
| node-exporter | 1.4% | third party |
| everything else, each | under 1% | |

The trace collector is 70% of all the CPU the stack uses.

**Memory, top of the list (MiB):**

| Component | cgroup total | anonymous | Ours? | Note |
|---|---:|---:|---|---|
| docker daemon | 1306 | 145 | third party | the rest is cache from that night's image builds |
| ClickHouse | 1120 | 204 | third party | limit 2 GiB; mostly its own data files in cache |
| Prometheus | 272 | 113 | third party | rule evaluator only since ADR-117 |
| Grafana | 253 | 80 | third party | |
| vor | 238 | 229 | ours | 2271 topics held in memory |
| Pi-hole (LXD) | 169 | 12 | third party | not part of Unheaded |
| containerd | 160 | 111 | third party | |
| dashboard-backend | 157 | 153 | ours | the largest of our Go services |
| Traefik | 111 | 17 | third party | |
| VictoriaMetrics | 100 | 61 | third party | |
| Wotan | 95 | 77 | ours | |
| trace collector | 70 | 14 | ours | |

Not running and so not counted: Zhen's web app and llama-server (the model is a 4.7 GB file loaded onto the GPU; test only).

## The trace collector: found, and it is a bug, not a tuning question

Ten seconds of `strace -c`: **713,032 `bpf()` system calls, about 71,000 a second**, plus 70,000 `nanosleep`. `perf` puts the kernel time in `map_get_next_key`. The collector is walking a BPF hash map one key at a time, without pause.

Which map and why:

- `LATENCY_MAP` (`ebpf/latency-probe`, a plain hash, 65,536 entries at most) held **43,863 entries** on west at the time; `FLOWS` held 6,227.
- **Two readers walk it, each every 200 ms** (both log their start on west): the direct reader in `cmd/trace-collector-go/main.go` and `LatencyReader` in `latency_reader.go`. Each uses `Iterate()`, which is two system calls per entry. 43,863 entries, twice, five times a second is over 800,000 calls a second asked for; the loops cannot keep up, so the process never rests.
- **The map only grows.** The probe only inserts, and the direct reader only reads. `LatencyReader` can delete what it has read, but `DeleteAfterRead` is off by default and the unit does not turn it on; the map grew by about 12,000 entries an hour on west. The CPU grows with the map. VictoriaMetrics shows it: west's collector used 0.08, 0.16, 0.25, 0.33, 0.41, 0.48 of a core at half-hour steps after the 03:40 boot, a straight line; its seven-day peak is 0.94.
- **East is worse:** its collector has averaged **1.56 cores for 20 days** on a 4-core host (25,531 entries at the time, so more than the map walk is in play there, or the map has been through a cycle; not examined further).
- **A second fault rides on it.** The probe's insert ignores failure (`let _ = LATENCY_MAP.insert(...)`). Once the map is full, a new flow gets no entry: latency is then measured only for flows that existed before it filled.

## To settle in this ADR before any plan

1. **Fix the latency path** (the only item here that is a defect). Options, cheapest first, each to be measured before and after:
   - batch reads (`BatchLookup`, one system call per thousands of entries) and a longer sweep (1 s or more): expected to take the collector from about half a core to a few percent;
   - bound the map: an LRU hash, or delete entries that are stale, so it cannot fill and cannot grow without limit;
   - the better shape: the probe pushes one event per completed measurement through a ring buffer and the collector reads only what happened, instead of sweeping everything that exists.
   Whichever is chosen, the probe must count a failed insert instead of dropping it silently.
2. **Look at east before anything else there:** 1.5 cores of 4 for three weeks is the largest single cost in the kingdom.
3. **A target footprint for a small adopter host.** A number to design against, for example: the whole stack idle under 10% of one core and under 1 GiB of anonymous memory on a 2-core, 4 GiB machine. Stevie sets it.
4. **The third-party half of the memory.** ClickHouse, Prometheus, Grafana, VictoriaMetrics, Traefik and the two container daemons hold about 730 MiB anonymous between them and most of the cache. What is optional for a small host, and what the log store week (Step 284) decides about ClickHouse, belongs here; ADR-117 already removed a second Grafana, Loki and a second VictoriaMetrics.
5. **Our own services, in order of size:** vor (229 MiB: does it need every sheet in memory?), dashboard-backend (153 MiB: what the scraper keeps), Wotan (77 MiB; ADR-142 measures it).
6. **A gate, so it stays shrunk.** A per-component CPU and memory budget checked on west after a soak (`check-unit-ceilings.sh` only checks that a ceiling is set, not that it is met), and an alert on a unit that holds more than a set share of a core for an hour: this fault ran for weeks and no alert named it.
7. **How to measure.** The script used here reads cgroup counters and is not in the repository; whether it becomes a tool (`scripts/`), a dashboard panel from the metrics already collected, or both.

## Decision

None. Parked under ADR-112. Item 1 is a defect in running code and can be taken on its own, ahead of the rest, on Stevie's word.

## Update 2026-11-12 (S-WATCH-TRUE)

Stevie, 2026-11-12: fix item 1 (the freeze is lifted for that item only) and record the defect in the findings register. It is **FND-044**. The text above is the record of that morning and is left as written; what follows corrects it and records the decision. Plan: `docs/battle-plans/S-WATCH-TRUE-battle-plan.md`, numbers in `docs/battle-plans/progress/S-WATCH-TRUE-progress.md`.

**Corrections, found while grounding the fix against the code and the live west:**

- **One reader, not two.** `cmd/trace-collector-go/main.go` ran the direct cilium/ebpf sweep **or** the `LatencyReader` fallback, never both. The two start-up lines read above as two readers were both logged by the direct branch. `latency_reader_polls_total` is 0 on west. The cost was one `Iterate()` walk every 200 ms, two `bpf()` calls per entry, with no delete and no metrics of its own.
- **West published no latency events at all.** The installed object `/usr/local/lib/unheaded/ebpf/latency-probe` (2026-10-18) has a 40-byte `LATENCY_MAP` key, the old 5-tuple. The binary (2026-11-10) decodes the 24-byte `LatencyTraceKey` of S-WIRE-HONEST. Every entry failed to decode and was skipped by a bare `continue`; nothing counted it. The S-WIRE-HONEST rule "probe and collector ship together" was broken at deploy. So the latency panels on west were not stale some hours after boot: they were empty.
- **`LATENCY_EVENTS` is written and never read.** The probe reserves a ring buffer record for every sample, and no userspace code opens that ring. It is full, so every reserve fails and `STAT_EVENTS_DROPPED` rises. `LATENCY_STATS` was not exported either, so that was invisible too.
- **`INFLIGHT` and `SOCK_TRACE` also drop on full.** Both are plain hashes whose inserts ignore failure, the same shape as the fault above. Noted, not fixed: parked with the ring buffer reader below.
- **East and west, three days on (2026-11-15 01:22 UTC):** west 0.93 core at 2 d 21 h up, about 108,000 `bpf()` calls a second, the map full at 65,536 entries; east 1.99 cores. East runs a 2026-10-22 binary with a 2026-10-20 object, both from before S-WIRE-HONEST.

**Decision for item 1** (the first two options together, plus the counters; the third stays open):

- `LATENCY_MAP` is an **LRU hash**: a full map evicts the least recently used entry instead of refusing new threads. A refused insert is **counted** (`LATENCY_STATS` key 9, `map_insert_failed`).
- The collector reads the map with **batch lookups** (4,096 entries a call) on `--latency-sweep-interval`, default **2 s**, refused under 500 ms. A kernel without batch lookups is walked as before and says so once.
- The collector **refuses to load** an object whose `LATENCY_MAP` is not the LRU 24-byte-key, 40-byte-value layout: one error at start instead of silence.
- On `/metrics`: `trace_collector_latency_sweep_seconds`, `trace_collector_latency_map_entries`, `trace_collector_latency_decode_errors_total`, and the probe's own counters as `trace_collector_latency_probe_events_total{stat}`.
- The pass bar is live, on west and then east (attended): CPU, `bpf()` rate, decode errors and latency events before and after, in the progress file. FND-044 closes when both hosts meet its `verify` line.

**Parked, with this ADR:** the ring buffer reader (the "better shape": the collector reads `LATENCY_EVENTS` and stops sweeping), which also ends the `events_dropped` count, and bounding `INFLIGHT` and `SOCK_TRACE`. They are the next change to the trace collector, not part of this fix.

**Status:** unchanged, Proposed (parked), for items 2 to 7. Only item 1 moved.

## Update 2026-11-15 (S-WATCH-TRUE, one hour after the deploy on west)

- **The flow reader had the same shape and is batched too.** With the new pair running on west (restart 01:37:39 UTC), the latency sweep was 15 batch lookups in 5 s and the collector 0.039 core over the hour, but `bpf()` was still 6,583 a second against a bar of 2,000: `FlowReader` walked `FLOWS` (an LRU hash of 65,536, about 3,300 entries then) with get-next-key and lookup, two calls per entry, every second. Full, that is 131,000 calls a second, the same growth with uptime as before. Both readers now share one batched pass (`cmd/trace-collector-go/map_walk.go`), the per-entry walk is kept for a map with no batch lookup and counted in `trace_collector_map_unbatched_sweeps_total{map}`, and `trace_collector_flow_map_entries` shows the map's size. What the flow reader publishes, and when, is unchanged. The eBPF objects do not change: this deploy is the binary alone.
- **The flow reader announced every dead flow as new and expired on every poll; that was the growth (06:30 UTC).** With `bpf()` down to 5 a second the CPU still climbed with the maps: 0.023 core at 1 h, 0.052 at 3 h 40 min. Nothing deletes a flow from `FLOWS`, so an entry stays with its last stamp until the LRU needs the room: 7,337 entries on west, 54 of them live. The reader expired each dead one (older than its 60 s stale TTL) and forgot it, met the same entry again on the next poll, called it new, and expired it again: **7,281 new and 7,281 expired events a second, 48.2 million of each in 3 h 40 min**, about 25 allocations per dead flow per second, and a 1,024-slot channel that let about 1,025 of those through to Wotan a second and dropped the rest, real events among them. It grew by about 2,000 flows an hour and would have been 131,000 events a second with the map full. Fixed in userspace only: an entry that went stale and has not changed since the last complete poll is passed over on its kernel stamp before any decode or allocation, and a flow that was already dead when first seen is not announced. A flow the reader knows still expires once; one that takes a packet again is new again, with the entry's running totals, as before. The latency sweep uses the same rule (an entry stamped before the last complete sweep took no sample since), so its tracker holds only the threads measuring now. Nothing is deleted from either map. On a full map of 65,536 (benchmark, userspace half): flow poll 130 ms and 1.64 million allocations before, 0.21 ms and 212 after; latency sweep 5.7 ms and 65,538 allocations before, 0.17 ms and 2 after. The kernel's half of a pass over a full map is 8.4 ms on west, so the collector's cost is now bounded by the map sizes, not by how long it has been up. The eBPF objects do not change. Left open: deleting expired flows from `FLOWS` would keep the map near the live set and save that pass, but a flow that came back would restart its counters; not done.

## Update 2026-11-15 (continued in ADR-147)

Stevie's pitch of 2026-11-15 asks which services earn their cost, and that the stack be reliable and scalable. The second measurement of west and east and the questions it raises are in ADR-147. Items 2 to 7 above stand, still parked.

**2026-11-18:** stays parked, the ring buffer reader with it; S-WATCH-TRUE's growth row accepted as bounded 2026-11-18 (Stevie Bellis, `docs/battle-plans/DECISION-PACK-2026-11-18.md` round 7, row 26: 0.026 core at 41.9 h against a bar of 0.05; 3.4 times its first hour against 1.5). The same binary goes to east. Status unchanged.

## Update 2026-11-21 (the rows plan 2 parked; decision pack row 41, M-178.1 and M-178.2)

Settled by Claude under `docs/battle-plans/DECISION-PACK-2026-11-18.md` row 41, reviewable there. Status unchanged: Proposed (parked). Nothing is built and no plan is written.

**Where the parked rows are kept.** Plan 2's scope ruling (`docs/battle-plans/S-WASTE-OUT-battle-plan.md`, "Marshal (scope)") parked a list of tuning ideas, "each to a `Proposed` ADR if Stevie wants it". They are kept here, in one place, instead of an ADR each: this ADR is already parked and already holds the first of them. The inventory counted six; the plan's sentence holds eight. Read against develop at `08f4f961`:

| Parked row (the plan's words) | Today | Kept as |
|---|---|---|
| reading `FLOW_EVENTS` and `LATENCY_EVENTS` instead of sweeping maps (ADR-144, third option) | not built; parked with this ADR on 2026-11-18 (row 26) | candidate, item 1's third option above |
| Wotan's 1 s room re-list per pattern stream | still in the tree (`services/wotan/internal/grpc/topic_service.go:507`, a one-second ticker) | candidate |
| the trace collector's 50 ms flush tickers | still in the tree (`cmd/trace-collector-go/publisher.go`, `FlushInterval` default 50 ms) | candidate |
| the dashboard's snapshots pushed on `/ws` | not re-read here | candidate, as the plan wrote it |
| the ten unrun packages under `services/` that still carry their own alert listener | still ten packages that stream `alerts.critical` themselves: anomaly, compliance, firewall, gateway, keymgmt, loadbalancer, nfv, qos, selfheal, version. Seven are imported by no binary; `services/anomaly` (`cmd/anomaly`), `services/compliance` (`cmd/compliance-evidence wire`) and `services/gateway` are, so "unrun" is no longer true of all ten | candidate; a package costs nothing while nothing runs it, and whether the three reached ones open the stream when run was not measured |
| ClickHouse's cache and pool settings against its container | the plan already sent it "to plan 9" | plan 9, unchanged |
| `node_systemd_unit_state` | covered: plan 1's `unheaded_unit_active`, `unheaded_unit_failed` and `unheaded_unit_restarts` (`scripts/monitoring/host-state-textfile.sh`) | closed as covered |
| the connection budget per role | now an open question of Stevie's about the Well (46 of 47 connections allotted, `max_connections` 50) | his; not a candidate here |

**What happens to the candidates.** Plan 9 of the ADR-147 series (S-FINE-TUNE) reads the five candidates and the ClickHouse row against plan 8's baseline and keeps a change only if it clears that plan's bar. None of them gets a plan or an ADR of its own (ADR-112), and none is dropped: each is a seat's finding that costs nothing to keep.

**Items 3 and 6 above** (the target footprint for a small adopter host; the per-component budget gate) are outputs of plan 8's baseline: `docs/battle-plans/SPRINT-SERIES-2026-11-15-ADR-147.md`, "Gates that stay open". The target number is still Stevie's to set.

Undo: strike this section and the two lines in the series index.
