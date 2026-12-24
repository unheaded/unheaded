# Zhen Audit

Both brains (Claude through `zhen-claude`, the local model through `zhen-agentd`) record what they do in the same two places. Records carry counts, cost, timing and hashes, **never prompt, response or tool input text**.

## Where records go

| What | Where | Writer |
|---|---|---|
| One row per model request (either brain) | `unheaded_ops.llm_requests` (migration 030, append-only) | `ops_writer` |
| One event per tool-gate decision | `unheaded_ops.audit_events` (migration 022, pkg/audit taxonomy, hash-chained) | `ops_writer` |
| Live view of both | Wotan topics `zhen.llm.requests`, `zhen.audit.toolcalls` (JSON, at most 4 KiB) | `zhen-claude`, `zhen-agentd`, `zhen-eval` (allowlisted in `configs/wotan.yaml`) |
| Champion's own action log | `unheaded_app.zhen_actions` (ADR-019), unchanged | `app_zhen` |

The Well is the record; Wotan is the live view (its store is memory only).

## Turning it on

| Binary | Flag | Environment (never a flag value) |
|---|---|---|
| `zhen-claude` | `-audit-well` | `WELL_OPS_DSN` (unheaded_ops as `ops_writer`) |
| `zhen-claude` | `-audit-wotan` | `WOTAN_ADDR` (Wotan HTTP `host:port`, e.g. `127.0.0.1:18000`) |
| `zhen-agentd` | `-audit-well`, `-audit-wotan` | same |

A flag without its variable stops at startup (exit 2 for `zhen-claude`).

**Well down = read-only.** If `zhen-claude -audit-well` cannot reach the Well (or its 022/030 tables), the run continues read-only: `write_file`, `patch_file` and the Kanban writes are not offered, and a `read_only` log line says why (ADR-019: no actions without an audit trail). `zhen-agentd` warns loudly and keeps its `zhen_actions` trail.

Writes are queued (1024 records per sink) and never block a model call. A full queue drops and counts (`zhen_audit_dropped_total{sink}`); a refused write is counted (`zhen_audit_errors_total{sink}`) and logged.

## Fields

`llm_requests`: `occurred_at`, `source_service` (zhen-claude, zhen-agentd, zhen-eval, zhen-mcp), `backend` (claude, local), `model_requested`, `model_served`, `conversation_id`, `iteration`, `task_family`, `route_reason` (local_first, escalated_check_fail, escalated_parse_fail, escalated_refusal, claude_direct, local_only, manual), `stop_reason`, token counts, `cost_nano_usd` (0 for local), `reserved_nano_usd`, `duration_ms`, `redactions`, `sent`, `error` (512 B max).

`audit_events` for a tool call: `event_type='authorization'`, `action='tool_call'` (Phase 2 adds `confirm_issue`, `confirm_approve`, `confirm_deny`, `confirm_expire`), `outcome` success / pending / failure, `actor_id` `claude-api/<model>` or `zhen-local/<model>`, `actor_type='model'`, `resource_type='tool'`, `resource_id` = tool name (or `invalid` if it is not `^[a-z0-9_.-]{1,64}$`), `source_service`, `request_id` = conversation. `details`: provider, decision, reason (512 B), `input_sha256`, input/output bytes, truncated, pending, redactions.

## Estimated energy

`llm_requests.energy_joules_est` and `energy_method` (migration 044, ADR-120). A local request samples the card's `power1_average` about every 250 ms, found at runtime under `/sys/class/drm` (`ZHEN_GPU_POWER_PATH` overrides it, `off` disables it), and integrates above one idle read at the start. The method is `gpu_sampled`. Claude rows stay NULL: this project relies on no published figure. On a Well without 044 the writers use 030's columns and estimates are dropped.

These are estimates. The figure covers the whole card, so concurrent work inflates it; a request right after another undercounts; sampling misses spikes; wall power is higher than the sensor; a CPU-served model reads near zero, and CPU energy is not sampled. Local and Claude cannot be compared until a defensible Claude figure exists.

### The reporting view and the figure

`unheaded_ops.llm_energy_daily` (migration 074) is the view over those rows: one row per UTC day, `backend`, `model` (`model_served`, or `model_requested` when the server named none) and `task_family`. Nothing is stored; `ops_reader` reads it and nobody writes through it.

| Column | Meaning | Unit |
|---|---|---|
| `requests` | requests sent that day (`sent`; one refused before it left is not counted) | count |
| `requests_with_estimate` | those that carry a usable estimate | count |
| `energy_joules_est` | their energy, summed; NULL when none has an estimate, never 0 | joules (watt-seconds) |
| `output_tokens_with_estimate` | output tokens of those requests | tokens |
| `joules_per_request` | `energy_joules_est / requests_with_estimate` | J per request |
| `joules_per_1k_output_tokens` | `1000 * energy_joules_est / output_tokens_with_estimate`; NULL when that is 0 | J per 1,000 output tokens |

Both ratios divide by the requests that have an estimate, so Claude rows and rows from before 044 lower no average. A stored figure that is not a number is read as no estimate: 044's `>= 0` lets NaN and Infinity in. Quality from the routing evals, which ADR-120 wants beside the joules, is not in the view: the evals are files.

The dashboard's Overview shows it as one card, "LLM energy today (estimated)": the joules of the UTC day, the number of requests they cover and joules per request; the card's title adds how many requests were sent, joules per 1,000 output tokens and the view's name. With no request today, or none with an estimate, the card says "no data" and why, never 0. The page asks `GET /api/v1/llm/energy` once a minute (any logged-in reader); dashboard-backend reads the view as `ops_reader` and keeps the answer for `--llm-energy-cache` (default 1m), so the view is read at most once per interval. See [[Service Dashboard Backend|Service-Dashboard-Backend]].

```sql
-- joules per request by model, last 7 days (ops_reader)
SELECT model, sum(energy_joules_est) / NULLIF(sum(requests_with_estimate), 0) AS joules_per_request
  FROM llm_energy_daily WHERE day > (now() AT TIME ZONE 'UTC')::date - 7 AND backend = 'local' GROUP BY 1;
```

## Queries

```sql
-- spend and volume per brain
SELECT backend, count(*), sum(cost_nano_usd)/1e9 AS usd FROM llm_requests GROUP BY 1;
-- why requests reached Claude, last week
SELECT route_reason, count(*) FROM llm_requests
 WHERE backend = 'claude' AND occurred_at > now() - interval '7 days' GROUP BY 1;
-- refused or pending tool calls
SELECT occurred_at, actor_id, resource_id, outcome, details->>'reason'
  FROM audit_events WHERE action = 'tool_call' AND outcome <> 'success' ORDER BY occurred_at DESC LIMIT 20;
```

## Claude Code sessions are outside the privacy tier

`zhen-claude` filters every tool result through [[Zhen Privacy Tiers|Zhen-Privacy-Tiers]]. A Claude Code session that calls Zhen's MCP server (`.mcp.json`, server `zhen`) does not go through `zhen-claude`: it runs under Stevie's own Claude Code consent and gets the MCP tools' output as is. These MCP tools return Kingdom-ops (T1) data there:

| MCP tool | Why it is T1 |
|---|---|
| `service_health` | service names, hosts, ports, states |
| `local_llm` | the local model's answer; anything the prompt asked about ops comes back unredacted |
| `file_read` of an untracked or ignored file | logs, `.env`-adjacent files, local notes |

`corpus_search`, `runbook_list`, `runbook_show` and `file_read` of tracked files return repository text (T0).

## Tests

`scripts/well/test-llm-requests.sh` (throwaway server, never the real Well): grants, append-only triggers (owner included), CHECKs, then one bridge turn against the fake Claude API writing through the real sinks; a `pg_dump` must hold no trace of the prompt marker. Registered in `scripts/check-gates-can-fail.sh`.

---

> **Source:** [ADR-104](../docs/adr/ADR-104-zhenai-claude-api-bridge.md) · [S-TWO-BRAINS plan](../docs/battle-plans/S-TWO-BRAINS-battle-plan.md) Phase 1 · `db/migrations/030_ops_llm_requests.sql` · `pkg/claudebridge/audit_sinks.go`
