<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-162: Latency by operation: every operation the probe measures reaches the dashboard under its own name

**Status:** Accepted 2026-12-15 (Stevie: go, on the recommendations, L1 A, L2 A, L3). Built under `docs/battle-plans/S-LATENCY-OPS-battle-plan.md`, merged (`77943c6da`) and live on west 2026-12-16; see "Built".
**Date:** 2026-12-11
**Grounded on:** `develop` at `053597ca`; west's trace collector journal, read only, 2026-12-11.
**Related:** ADR-012 (the verified-instruction ratchet), ADR-161 (the dashboard's flows page).

## The ask (Stevie, 2026-12-11)

> Latency by operation: the dashboard shows only the `tcp_send` graph; `connect`, `recv` and `accept` show a "no data" error.

## Context: why only `tcp_send` shows

- **The probe measures three of the four.** `ebpf/latency-probe` has kprobe and kretprobe pairs on `tcp_sendmsg`, `tcp_recvmsg` and `tcp_v4_connect`; the trace collector attaches all six (`cmd/trace-collector-go/latency_kprobe.go`). Nothing measures accept. `LatencyOperation::TcpAccept` (3) exists in `ebpf/common` and is never sent.
- **The operation is lost on the way.** Each exit program writes a `LatencyEvent` with its `operation` to the ring `LATENCY_EVENTS` (256 KiB). It also updates `LATENCY_MAP`, keyed by trace id, pid and tid, with no operation. The collector reads only the map (`latency_reader.go`), and `latencyMapEvent` stamps every entry `"operation": "tcp_send"` (line 93). So the send, recv and connect samples of one thread merge into one series called `tcp_send`, and the other panels never get a series.
- **Nothing in Go reads `LATENCY_EVENTS`.** The ring fills and the probe counts drops (`STAT_EVENTS_DROPPED`).
- The panels (`dashboard.js` `LAT_SLO`, `OP_COLORS`, `index.html`) expect `tcp_connect`, `tcp_accept`, `tcp_send` and `tcp_recv`.
- A second object, `tcp-latency`, also has send and recv programs (`docs/policy/ebpf-insns-baseline.tsv`). Which of the two feeds the dashboard on west is read at the plan's Phase 0, not assumed.

## Proposed shape

1. **The operation travels with every sample.** Recommended (L1 A): the collector reads `LATENCY_EVENTS`, which already carries the operation, and aggregates per (operation, pid, trace id) in user space over the same window the map gives today. The map stays for its counters. No change to the BPF objects for send, recv and connect.
2. **Accept is measured** (L2 A): a kprobe on `inet_csk_accept` stamps the time and the call's flags, and the kretprobe sends `TcpAccept` only for a non-blocking call (a blocking one would time the wait for a client). This adds two programs to the object, and their verified counts enter the ADR-012 baseline.
3. **No panel asks for a series that cannot exist.** An operation with no samples in the window shows "no samples in the last N minutes", not an error. A panel for an operation the loaded object does not measure shows "not measured on this host".
4. **The ring is bounded.** At a high send rate the ring is read in a loop with a per-second cap. Events past the cap are counted, not queued (`unheaded_latency_events_dropped_total{operation}`), and the dashboard shows the drop rate beside the panel.

## Decisions for Stevie

| # | Question | Options | Recommendation |
|---|---|---|---|
| L1 | Where the operation comes from | (A) read `LATENCY_EVENTS`; (B) add the operation to `LATENCY_MAP`'s key (a map layout change, mirrored in `pkg/protocol/bpfschema`) | **A.** The data is already sent and only dropped; B changes a frozen layout and every reader |
| L2 | Accept | (A) enter to exit of `inet_csk_accept`, counted only when the socket is non-blocking (the Go servers, epoll); (B) drop the accept panel; (C) the time a connection waited in the accept queue, from the request's creation, which needs the request socket's timestamp and more verifier work | **A.** On a blocking socket enter to exit includes waiting for a client and means nothing, so those calls are not counted (the flags are read at entry); on the Go servers every accept is non-blocking. C is the better measure and can follow |
| L3 | The per-second cap on ring events | a key with a default (10,000 a second) | as listed, `TRACE_LATENCY_EVENTS_PER_SEC` |

## Security

- The probe already reads these functions. An accept kretprobe reads only the return value and the thread's ids.
- No payload is read (the zero user data access rule).
- The new programs go through the loader's object trust check and the verifier ratchet like the rest.

## Depends on, unblocks

Depends on nothing open. It touches the eBPF object: a root test run on west at the plan's gates.

## Built (S-LATENCY-OPS, 2026-12-15 and 16)

As proposed, with these differences from two reviews (15 findings, none high):

- **The cap is each operation's own** (L3). One budget for all let a flood of sends hide every connect.
- **Percentiles are over calls.** A message carries how many calls took about how long (at most 1/16 off) and the exact ends. The last call of each process and window, as first built, missed a slow tail of 3% of the calls in 93 of 200 runs.
- **The page says what is missing:** calls past the cap, calls the probe could not hand over, an operation the host cannot measure (`unheaded_latency_operation_measured`).
- **Accept needs Linux 6.10.** Before it the flags travel in another way, and the collector does not attach the two programs.
- **The probe's in-flight map is an LRU**, and a blocking accept forgets a start time that a missed return left behind.

**Live on west, 2026-12-16 19:08Z:** since the collector's start that day the probe had measured 11.25 million calls and handed over 4,681; in the first minutes after, 41,974 of 41,974. P50 in a 60 s window: accept 2 µs, connect 35 µs, recv 1 µs, send 12 µs. East's collector is of an older build, switched off since before this.
