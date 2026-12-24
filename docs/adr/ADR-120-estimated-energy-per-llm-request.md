<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-120: Estimated energy per LLM request, recorded in the Well

**Status:** Accepted (Stevie Bellis, 2026-11-18; `docs/battle-plans/DECISION-PACK-2026-11-18.md` round 5). Previously: Proposed (Stevie, 2026-11-04: "let's record to the well", "estimated power consumption"). Carried by S-ZHEN-POLISH.
**Date:** 2026-11-04
**Related:** ADR-104 (Claude bridge), ADR-106 (two brains), migration 030 (`unheaded_ops.llm_requests`), `pkg/claudebridge/audit_sinks.go`.

## Why

The local-first design exists partly to reduce dependence on commercial models and to burn less water and electricity. That second claim should be measured, not assumed. A small model on a consumer GPU avoids a data-centre round trip, but large inference clusters are efficient per token, so local is not automatically the lower-energy choice.

## What exists

- `llm_requests` already records every call: backend (`claude` or `local`), model, task family, route reason, tokens, cost and `duration_ms`.
- West's RX 7700 XT exposes `power1_average` in microwatts under `/sys/class/drm/card1/device/hwmon/hwmon4`; it has no `energy1_input` counter, so energy must be integrated from samples.
- The CPU package exposes `/sys/class/powercap/intel-rapl:0/energy_uj`, readable by root only.

## Decision direction

Add to `llm_requests`, in a new migration 044 (030 stays as it is):

- `energy_joules_est DOUBLE PRECISION` (NULL means no estimate; never 0 for "unknown");
- `energy_method TEXT` with a CHECK: `''`, `gpu_sampled`, `gpu_cpu_sampled`, `published_figure`.

**Local requests.** A sampler reads GPU power about every 250 ms while the request runs and integrates it, subtracting the idle baseline measured just before. The row records the estimate and its method. When the GPU lease is shared, the figure covers the whole card, so concurrent work inflates it; the sampler notes that in `energy_method` by not claiming a per-request exact value. CPU energy joins only through a small root-owned helper or a unit credential, never by widening `energy_uj` permissions.

**Claude requests.** Anthropic publishes no per-request energy figure that this ADR relies on, so the value stays NULL. If a defensible public joules-per-token figure appears, it goes in configuration with its source, and rows carry `published_figure`. No invented number enters the table.

**Water.** Derived later from energy with a stated factor at query time, never stored as a measurement.

Reporting: a view by backend, model and task family giving joules per answer beside quality from the routing evals, so a family moves local on evidence.

## Honest limits

These are estimates: sampling misses short spikes, wall power is higher than the sensor reports, and the local and Claude columns will not be comparable until a real Claude figure exists. The dashboard labels them "estimated".

## Open questions

1. The idle baseline: per request, or a rolling figure.
2. Whether embeddings calls are recorded the same way.
3. Stevie, 2026-11-04: energy may become a routing input, offloading to Claude when that is better for the environment. It cannot decide anything until a defensible Claude figure exists; until then routing stays on quality.

## Decision

Build as above in S-ZHEN-POLISH; the migration applies live at E1 with the rest of the batch.

## Built, S-ZHEN-POLISH 2026-11-04

Migration 044, `pkg/energy`, three local request sites; writers fall back to 030's columns on a Well without 044. Q1: the idle baseline is one read at request start: no added latency, but a request straight after another inherits its tail and undercounts. Q2: embeddings are not recorded; the Python embedder writes no row. A model served on CPU reads near zero under `gpu_sampled`. `llm_requests_energy_shape` ties a figure to a method, so unknown cannot be stored as 0. The reporting view is not built: it needs the routing evals beside it.

## Decisions 2026-11-18 (decision pack, round 5)

From `docs/battle-plans/DECISION-PACK-2026-11-18.md`.

- Accepted as built (Stevie Bellis: "Accept all eight"): what the "Built" section above lists. The reporting view is still not built, and open question 3 (energy as a routing input) stays open until a defensible Claude figure exists.

## Built 2026-12-22: the reporting view and one figure

Stevie, 2026-12-22: build the smallest honest version of "one reporting view and one figure".

- **The view.** Migration 074, `unheaded_ops.llm_energy_daily`: per UTC day, backend, model and task family, the requests sent, those with an estimate, their joules, joules per request and joules per 1,000 output tokens. The grouping is this ADR's (backend, model, task family) with the day added. Ratios divide by the requests that carry an estimate; no estimate is NULL, never 0. Read by `ops_reader`. Proof: `scripts/well/test-llm-requests.sh` step 5c.
- **The figure.** On the dashboard, as "Honest limits" above says ("The dashboard labels them estimated"): a card on the Overview, "LLM energy today (estimated)", fed by `GET /api/v1/llm/energy` on dashboard-backend, behind its login. The Zhen web UI was considered and not used: it runs on no host since 2026-12-07, and its role `app_zhen` has no way into `unheaded_ops`, so a figure there would have meant a new grant or a new hop. dashboard-backend already reads `unheaded_ops` as `ops_reader`.
- **Still not built.** Quality from the routing evals beside the joules: the evals are files (`eval/two-brains`), not rows in the Well, so the view cannot join them. Water. Energy as a routing input (open question 3).
- **Found on the way.** 044's `energy_joules_est >= 0` admits NaN and Infinity (in PostgreSQL both compare greater than any number). The view and the route read such a figure as no estimate. Refusing them at the table is a new CHECK in a later migration.

Detail: `wiki/Zhen-Audit.md`, "The reporting view and the figure".
