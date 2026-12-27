# zhen-agentd

Long-running HTTP daemon variant of `zhen-agent`. Same agent runtime (`pkg/agent` + `pkg/champion` + cs/vor + llama-server backends), exposed over HTTP for multi-request use:

- `POST /api/v1/agent/ask` — run the agent on a user goal
- `GET /health` — liveness probe (always 200 once the listener is up)
- `GET /ready` — readiness probe (verifies vor + llama-server reachable; cached 5 s)

Default port: **20111** (`ports.ZhenAgentd`; 20105 is SophiaEye, DP-712).

## Quickstart

```bash
# 1. Build
make build-zhen-agentd

# 2. Make sure vor + llama-server are running

# 3. Run
bin/zhen-agentd -no-auth -project-root /home/govan/tmp/unheaded   # dev, loopback; see Auth

# 4. Ask
curl -s -X POST http://127.0.0.1:20111/api/v1/agent/ask \
    -H 'Content-Type: application/json' \
    -d '{"goal":"Read CONTRIBUTING.md and tell me what sanitized:true means","seed":42,"temperature":0}' \
    | jq

# 5. Shutdown gracefully
kill -TERM <pid>      # or just ^C in foreground
```

## Endpoints

### `POST /api/v1/agent/ask`

**Request body** (JSON, max 64 KiB):

| Field | Type | Default | Notes |
|-------|------|---------|-------|
| `goal` | string | (required) | the user goal |
| `question` | string | "" | optional: what the person typed, when `goal` wraps it in history or system state. Seeds retrieval in place of `goal` and changes nothing else |
| `tainted` | bool | false | set it when `goal` holds text that is not the person's own question: rows, a file, earlier turns, live state. The run then starts as one that has read tool output, so its first change is held too, a scheduler pause and a runbook's dry run among them. It only makes a run stricter: a change after an observation is held whatever this says |
| `project_root` | string | "" | optional — must equal the daemon's bound `-project-root` if set |
| `session_id` | string | auto-generated | for audit-log correlation |
| `k` | int | 5 | top-K topics for seed retrieval; more than `-ask-max-k` (20) is 400 |
| `max_tokens` | int | 600 | LLM max_tokens per turn; more than `-ask-max-tokens` (2048) is 400 |
| `max_turns` | int | 8 | agent loop budget; more than `-ask-max-turns` (16) is 400 |
| `temperature` | float | 0.4 | LLM sampling temperature |
| `seed` | int | 0 | LLM seed; nonzero pins sampling |

**Response (200)**:

```json
{
  "answer": "<final answer>",
  "turns_used": 2,
  "budget_hit": false,
  "trace": [
    {
      "thought": "...",
      "tool": "read_file",
      "args": {"path": "..."},
      "observation": "..."
    },
    {
      "thought": "...",
      "answer": "..."
    }
  ],
  "session_id": "anon-20260502T053640Z"
}
```

When the gate refuses a tool call:

```json
{
  "trace": [
    {
      "thought": "...",
      "tool": "write_file",
      "args": {"path": "..."},
      "refused": true,
      "pending_confirmation": true,
      "queue_id": "<16 hex, only with -confirm-queue>",
      "observation": "tool REFUSED (pending user confirmation — write_file): ..."
    },
    ...
  ]
}
```

No approval token is returned (S-TWO-BRAINS Step 222): the loop is a model and so may be the HTTP caller, and a token would let it approve its own write through `/confirm`. A write the gate refuses pending confirmation is queued in the Well with `-confirm-queue` (`queue_id`; Stevie decides with `zhen-claude confirm approve <id>`), otherwise denied. `-ask-tokens` restores the old `pending_token` field for a listener no model can reach.

**Error responses**:

| Status | Body | Cause |
|--------|------|-------|
| 400 | `{"error":"missing \"goal\""}` | request validation |
| 403 | `{"error":"project_root override (..) must match server's bound root (..)"}` | request specified a different project root |
| 405 | `method not allowed` | non-POST to /ask |
| 500 | `{"error":"agent.Run: ..."}` | LLM/retriever fatal error |
| 503 | `{"ready":false,"detail":"unreachable: vor"}` | (on /ready) backend(s) unreachable |

### `GET /health`

Always returns 200 with `{"status":"ok"}` once the listener is accepting connections. Use this for Kubernetes liveness probes.

### `GET /ready`

Returns 200 + `{"ready":true,...}` when vor and llama-server both pass their `/health` checks. Returns 503 + `{"ready":false,"detail":"unreachable: ..."}` otherwise. Cached 5 s to bound the backend ping rate.

### `GET /metrics`

Prometheus exposition format. Always 200 once the listener is up. Bypasses auth and rate-limit (orchestrator-friendly). Counters / histograms exposed:

| Metric | Labels | What |
|---|---|---|
| `zhen_agentd_http_requests_total` | endpoint, status | per-endpoint HTTP request counter |
| `zhen_agentd_http_request_duration_seconds` | endpoint | histogram of request duration |
| `zhen_agentd_agent_runs_total` | outcome (answer / budget_hit / error) | agent loop completions |
| `zhen_agentd_agent_turns_used` | (histogram) | turns consumed per run |
| `zhen_agentd_champion_actions_total` | action_type, status | every Champion gate decision (incl. denied_destructive / denied_untrusted_justification / denied_path) |
| `zhen_agentd_confirm_tokens_issued_total` | (counter) | pending-confirm tokens produced |
| `zhen_agentd_confirm_tokens_redeemed_total` | outcome (ok / expired / unknown / used / denied / error) | confirm-flow outcomes |
| `zhen_agentd_rate_limited_requests_total` | (counter) | 429 responses |
| `zhen_model_swap_duration_seconds` | key, outcome (ok / failed / rolled_back) | every `model_switch` (ADR-060) |
| `zhen_model_swap_failures_total` | reason (timeout / refused / error) | failed swaps; a timeout is rolled back to the model that was serving when it still can be |

### `POST /api/v1/agent/ask/stream`

Same request body as `/ask` — but the response is a Server-Sent Events stream of per-turn updates rather than a single JSON blob. Use this when you want to render the agent's reasoning live (e.g., in a chat UI) instead of waiting for the full loop to complete.

Stream format:

```
event: turn
data: {<TraceEntry json>}

event: turn
data: {<TraceEntry json>}

event: done
data: {"answer":"...","turns_used":N,"budget_hit":false,"session_id":"..."}
```

On error mid-stream:

```
event: error
data: {"error":"..."}
```

Client disconnects (closing the TCP connection or aborting the fetch) cause the agent loop to bail at the next turn boundary — the daemon notices via the request context and stops at that point. Trace entries up to that point are NOT delivered to a future request; the stream is one-shot.

Response headers:

```
Content-Type: text/event-stream
Cache-Control: no-cache
Connection: keep-alive
X-Accel-Buffering: no   # disables nginx buffering
```

Smoke recipe:

```bash
curl -sN -X POST http://127.0.0.1:20111/api/v1/agent/ask/stream \
    -H 'Content-Type: application/json' \
    -d '{"goal":"...","seed":42}'
```

### `POST /api/v1/agent/confirm`

Redeems a single-use pending-confirmation token from a prior `/api/v1/tool/exec` response from the direct-user UI, or from `/api/v1/agent/ask` under `-ask-tokens` (look for `Trace[i].pending_token`). This is also the only route to a live `runbook_execute`, a `schedule_update` other than a pause, and a `model_switch`, which Rule 2 holds whatever their justification. The bound tool call is re-run with Rule 2 (untrusted justification) suppressed; Rules 1 (path-allowlist) and 3 (destructive verb) still fire — users can authorize an external source, they cannot authorize destruction.

**Request body**:

| Field | Type | Notes |
|-------|------|-------|
| `token` | string | (required) |
| `project_root` | string | (required if multi-tenant) — must match the daemon's allow-list |

**Response (200)**: `{"result": <tool-output>, "status": "ok"}`. The `result` shape mirrors the underlying tool — string for `read_file`, null for `write_file`/`patch_file`, array for `kanban_list`, etc.

**Error responses**:

| Status | Body | Cause |
|---|---|---|
| 400 | `{"status":"unknown","reason":"unknown confirmation token"}` | bogus / never-issued token |
| 400 | `{"status":"used","reason":"confirmation token already used"}` | token redeemed previously (single-use) |
| 400 | `{"status":"expired","reason":"confirmation token expired"}` | token >5min old |
| 403 | `{"status":"denied","reason":"destructive shell verbs cannot be confirmed; refused"}` | Rule 3 fires post-confirm |
| 403 | `{"status":"denied","reason":"path-allowlist (still enforced after confirm): ..."}` | Rule 1 fires post-confirm |

### Memory and models (zhen-cli `/recall`, `/remember`, `/model`; ADR-059 Phase 2b/3)

- `GET /api/v1/memory/recall?q=<text>&k=<1..20>` → `{"memories":[{"id","question","answer","source","model","created_at","score"}]}`, ranked by Postgres full-text search over `unheaded_app.zhen_memories`. `source` is the provenance: the principal that wrote the row (`ui:<subject>`), or `user` for rows the web app wrote. 503 without `-memory-store pg`.
- `POST /api/v1/memory/remember` `{"question","answer","model","emitted_by"}` → the `/api/v1/tool/exec` shapes. Runs the mutating Champion tool `memory_write`: an authenticated caller's request carries a direct-user justification, Rule 3 refuses destructive verbs in the text (16 KiB cap per field), and a request with no authenticated principal is refused (a token it got could never be confirmed).
- `GET /api/v1/models` → `scripts/switch-model.sh --json --status` under `-project-root`: the key llama-server serves and the allowlisted keys with their documented load times. A swap is `POST /api/v1/tool/exec` `{"tool":"model_switch","args":{"key":...}}`, held for a person: it answers with a `pending_token` for `/api/v1/agent/confirm`. It gets 4x the key's documented load time plus the GPU lease wait (`GPU_LEASE_TIMEOUT`, default 60 s here), then the previous model is started again (ADR-060 T19).

## Flags

| Flag | Default | Purpose |
|------|---------|---------|
| `-port <int>` | 20111 | HTTP listen port |
| `-host <ip>` | 127.0.0.1 | listen host (use `0.0.0.0` for non-loopback) |
| `-project-root <path>` | cwd | default Champion sandbox root used when a request omits `project_root` |
| `-allowed-roots <list>` | (just `-project-root`) | comma-separated list of additional roots requests may target |
| `-action-store <kind>` | `stderr` | audit-log backend: `stderr` (dev) or `pg` (production; requires `WELL_DSN` env) |
| `-kanban-store <kind>` | `memory` | kanban-task backend for `kanban_create` / `kanban_update`: `memory` (no persistence — these calls fail at dispatch with "no kanban store configured") or `pg` (persists to The Well's `kanban_tasks` table; requires `WELL_DSN`). With `pg` a create never overwrites a card and an update writes only the fields it names, on the card as this daemon last showed or wrote it (or as `updates.updated_at` says); a card changed or deleted since is refused with what it is now |
| `-rate-limit <rps>` | 5 | per-IP requests/sec; 0 disables |
| `-no-auth` | off | serve without authentication: only with a loopback `-host` and `AUTH_ENABLED` unset (dev). Without it the daemon exits 2 unless auth is configured (see Auth) |
| `-rate-burst <n>` | 10 | per-IP burst capacity (only used when `-rate-limit > 0`) |
| `-confirm-queue` | off | queue agent-loop writes refused pending confirmation in the Well (`WELL_APP_ZHEN_DSN`) instead of denying them |
| `-memory-store <kind>` | `none` | memory backend for `/api/v1/memory/*`: `none` (503) or `pg` (`unheaded_app.zhen_memories` as app_zhen, DSN from `WELL_APP_ZHEN_DSN`; unreachable at start = exit) |
| `-ask-tokens` | off | legacy: put `pending_token` in `/ask` traces (only for a listener no model can reach) |
| `-worker` | off | work eligible Kanban cards from the Well into local `zhen/<card>` branches ([wiki/Zhen-Agents.md](../../wiki/Zhen-Agents.md)); `-once`, `-poll`, `-base`, `-agent-root`, `-review-dir`, `-routing`, `-checks`, `-claude fake\|live`, `-ledger`, `-daily-cap-usd`, `-privacy` |
| `-overnight` | off | with `-worker`: one unattended night inside `-window` (01:00-07:00), then a morning report (`-report-dir`) and exit; `-max-cards`, its own ledger and cap, a memory floor without swap, `-stop-file`, strict privacy (wiki/Zhen-Agents.md, "Overnight mode") |
| `-gpu-lock <path>` | `$XDG_RUNTIME_DIR/unheaded/gpu.lock` | the GPU lease shared with `switch-model.sh` and `forge-train.sh`; each llama-server call holds it shared; `""` disables |

Env: `VOR_URL` (default `http://127.0.0.1:20110`), `LLAMA_URL` (default `http://127.0.0.1:8081`), `RAG_MODEL` (default `qwen2.5-coder-7b-instruct`).

## Graceful shutdown

`SIGINT` (Ctrl-C) or `SIGTERM`: stops accepting new requests, waits up to 10 seconds for in-flight requests to complete, then exits 0. In-flight requests beyond that timeout get cut.

## Multi-tenant scoping

A single daemon can serve multiple project roots. Allowed roots are an explicit allow-list:

- `-project-root <path>` is the **default** root used when a request omits `project_root`.
- `-allowed-roots <p1,p2,p3>` adds additional roots requests may target.
- A request's `project_root` must exactly match one of the allowed roots after `filepath.Abs` normalization. Non-matching → 403.

Each unique allowed root gets its own `*champion.Champion` instance (cached for the daemon's lifetime). Caching means repeat requests against the same root reuse Champion's snapshot/revert state and audit thread.

Example: serve two projects from one daemon:

```bash
bin/zhen-agentd \
    -project-root /home/govan/tmp/unheaded \
    -allowed-roots /home/govan/tmp/projects/cs

# Request can target either root:
curl -X POST http://127.0.0.1:20111/api/v1/agent/ask \
    -d '{"goal":"...","project_root":"/home/govan/tmp/projects/cs"}'
```

Per-session sandboxing (different sandbox-root per `session_id`) is NOT yet implemented — sessions are an audit-log concept, not a sandbox boundary. The trust gate's contract is per-Champion (per-root), not per-session. If you need sessions to enforce hard boundaries, deploy one daemon per session.

## Auth

zhen-agentd **refuses to start without auth** (exit 2, "no auth token set") unless `-no-auth` is passed, and `-no-auth` is refused off loopback (`-host` other than `127.0.0.1`, `::1`, `localhost`) or together with `AUTH_ENABLED=true`. `-overnight` and `-once` runs open no listener and need neither. Configure auth via env (the systemd unit reads `/etc/zhen-agentd.env`, keys only in `deploy/systemd/zhen-agentd.env.example`):

```bash
export AUTH_ENABLED=true
export AUTH_API_KEYS="$(openssl rand -hex 32)"           # static API keys, comma-separated (X-API-Key header)
# or AUTH_API_KEY_FILE=/etc/zhen/api-keys               # one key per line, first is current
# OR / AND
export AUTH_JWT_KEY="$(openssl rand -hex 32)"           # JWT signing key (Authorization: Bearer)
export AUTH_JWT_ISSUER="https://auth.unheaded.dev"
export AUTH_JWT_AUDIENCE="zhen-agentd"
```

Callers send `X-API-Key: <one of AUTH_API_KEYS>` (or `Authorization: Bearer <JWT>`). `zhen-cli` reads the key from `ZHEN_API_KEY` (or `ZHEN_AGENTD_API_KEY`, the web UI's name), else `api_key = <key>` in `~/.config/unheaded/zhen-cli.conf` (refused unless mode 0600), and sends it as both `X-API-Key` and `Authorization: Bearer`.

Wires `pkg/auth.SetupMiddleware` (see `pkg/auth/README.md` for the full auth design). When enabled:

- `/api/v1/agent/ask`, `/api/v1/agent/ask/stream`, `/api/v1/agent/confirm` and `/api/v1/tool/exec` require valid auth → 401 without
- `/health`, `/ready`, `/metrics` and `/api/v1/openapi.json` bypass auth (orchestrator-friendly)
- Rate-limit and auth chain: rate-limit is OUTERMOST (drops floods before the auth path-skip check), then auth, then the mux

Smoke verified:

```
without auth header  → 401
wrong API key        → 401
correct API key      → 200 (or 400 if request body invalid, etc.)
/health and /metrics → 200 regardless of auth state
```

## Rate limiting

Per-IP token-bucket, on by default. Set via `-rate-limit <rps>` (default 5; 0 disables) and `-rate-burst <n>` (default 10).

```bash
bin/zhen-agentd -rate-limit 5 -rate-burst 10
# Each client IP: 5 sustained req/s, burst up to 10.
```

429s expose `Retry-After: 1` and increment `zhen_agentd_rate_limited_requests_total`. `/health`, `/ready`, `/metrics` are excluded.

`X-Forwarded-For` is honored when present (right-most entry — closest trusted proxy's view of the source). Trust this only behind a proxy that injects it; otherwise spoofable from the network.

## Audit log

Every Champion decision (tool-call attempt, accept, refuse, file op completion) is logged via `champion.ActionStore`. The daemon supports two backends:

### `-action-store=stderr` (default — development)

Prints each action to the daemon's stderr. No persistence. Good for local development and seeing the gate's reasoning live.

```
[champion] log #1: tool_call_attempt — ToolCall: write_file
[champion] log #1: accepted
[champion] log #2: file.write — Write file: foo.go (243 bytes)
[champion] log #2: completed
```

### `-action-store=pg` (production — The Well)

Persists to PostgreSQL via `pkg/champion/pgstore`. Requires `WELL_DSN` env var:

```bash
export WELL_DSN="host=well-pg.internal port=5432 user=app_zhen password=$APP_ZHEN_PASSWORD dbname=unheaded_app sslmode=require"
bin/zhen-agentd -action-store=pg -port 20111
# zhen-agentd: connected to PostgreSQL audit store; schema checked
# zhen-agentd listening on http://127.0.0.1:20111 — ...
```

The table comes from The Well's migrations (009, 011, 020, 047; ADR-101), never from the daemon: on startup it only checks that every column it writes exists (`zhen_actions schema missing or incomplete: run well-migrate` otherwise). The table:

```sql
CREATE TABLE zhen_actions (
    id              BIGSERIAL    PRIMARY KEY,
    session_id      TEXT         NOT NULL,
    action_type     TEXT         NOT NULL,
    status          VARCHAR(40)  NOT NULL, -- 009's five, plus the gate's accepted, denied, denied_<reason> (047)
    intent          TEXT,
    parameters      TEXT,
    result          TEXT,
    result_summary  TEXT,
    error           TEXT,
    triggered_by    TEXT,
    planned_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    completed_at    TIMESTAMPTZ,
    elapsed_ms      INTEGER
);
-- + indexes on session_id, planned_at DESC, (action_type, status)
```

Common forensic queries:

```sql
-- "what did session X do, newest first?"
SELECT * FROM zhen_actions WHERE session_id = $1 ORDER BY id DESC LIMIT 50;

-- "every refused tool call in the last 24h" (empty on a Well without 047:
-- each denied_* update failed and the row stayed 'planned')
SELECT * FROM zhen_actions
 WHERE action_type = 'tool_call_attempt'
   AND status LIKE 'denied_%'
   AND planned_at > NOW() - INTERVAL '24 hours';

-- "every untrusted-justification refusal — pending-confirm pattern"
SELECT * FROM zhen_actions
 WHERE status = 'denied_untrusted_justification'
 ORDER BY planned_at DESC;
```

The daemon-side connection pool: 5 max open, 2 idle, 5-minute lifetime (The Well's connection budget, docs/architecture/THE_WELL_OPERATIONS.md).

Startup-failure modes (each exits non-zero with a clear message):
- `WELL_DSN` not set → `action-store=pg requires WELL_DSN env var`
- `WELL_DSN` malformed → `open postgres: <err>`
- PG unreachable → `ping postgres: <err>`
- Table missing or out of date → `zhen_actions schema missing or incomplete: run well-migrate (ADR-101)`

## Difference from zhen-agent

| | `zhen-agent` (CLI) | `zhen-agentd` (daemon) |
|-|-|-|
| Lifecycle | one shot | long-running |
| Input | `-q` flag or stdin | HTTP POST body |
| Output | stdout | HTTP response |
| Trace | `-show-trace` to stderr | always in response body |
| Audit | stderr | stderr (PG planned) |
| Concurrency | one request | many concurrent |
| Sandbox | per-process | bound at startup |

## Code map

```
cmd/zhen-agentd/main.go       — HTTP server, handlers, ready tracker, vorRetriever / llamaLLM (duplicated from zhen-agent)
pkg/agent/agent.go            — agent runtime (shared with cmd/zhen-agent)
pkg/champion/                 — gate + dispatch + confirm (shared)
```

## Testing

```bash
# Smoke against a running daemon
bin/zhen-agentd -no-auth -port 20111 &
curl -s -X POST http://127.0.0.1:20111/api/v1/agent/ask \
    -H 'Content-Type: application/json' \
    -d '{"goal":"What is the right tag for a clickable button?","seed":42,"temperature":0}'
kill %1
```

Unit tests for the daemon-specific HTTP layer are out-of-scope for this first cut — the underlying agent + Champion are tested in `pkg/agent` and `pkg/champion`. Add daemon-level tests when wiring in a real `ActionStore` (PostgreSQL) and multi-session scoping.
