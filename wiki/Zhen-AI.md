# Zhen AI

Zhen is Unheaded's AI-assisted development system. It combines retrieval-augmented generation (RAG) with fine-tuned language models to provide codebase-aware assistance for development, documentation, and operations.

## Architecture

```
┌─────────────────────────────────────────┐
│              Zhen Pipeline              │
├─────────────┬───────────┬───────────────┤
│  Question   │   vor     │  llama.cpp    │
│  shaping    │  :20110    │  :8081        │
├─────────────┼───────────┼───────────────┤
│ pkg/vorquery│ ~2.3k md  │  model from   │
│ zhen_rag.py │  topics   │  the selector │
└─────────────┴───────────┴───────────────┘
```

## RAG Pipeline

Since WAVE15 (2026-05) retrieval is `vor` (`vor serve`, :20110), not the old FAISS index: Unheaded's markdown (docs, ADRs, wiki) plus vor's own cheatsheets, each labelled with a source trust.

- **Question shaping** (`raft/scripts/zhen_rag.py` for the web UI; `pkg/vorquery` for zhen-rag, zhen-agent, zhen-agentd, zhen-cli; a test keeps them identical): question words are dropped before the search, and topics whose *name* carries every query term (`Service-Wotan` for "what is wotan") are interleaved with vor's hits. Agent-worktree copies (`.claude/worktrees/`) are skipped.
- **Fetch:** the top 5 unique topics, by exact name (`/api/topics/<name>`; vor 2044c0f fixed mixed-case names resolving to a different topic), in the hit's category (`?category=`, `pkg/vorclient` `TopicFor`). A repository file's category is its directory, and since vor f8eebff (2026-11-22) `?category=` takes one: segments joined by `/`, each not empty, not `.`, without `..`, `\` or NUL, no leading or trailing `/`, at most 256 bytes in all, else 400. So `docs/adr/README` and `wiki/README` are two topics. The top of an export (`.`) is still read by name alone, and a vor from before f8eebff answers a directory with 400, on which `TopicFor` reads the bare name as before.
- **Liveness:** vor answers `GET /health` (since vor 6108b1b, 2026-11-22; before that only `/api/health`, and `/health` was 404). `configs/health-sweep-west.targets` lists it as `vor 20110 http` for the service health sweep; a vor older than 6108b1b fails that probe until the new binary is installed (S-WIKI-VOR Phase 8).- **Run vor with swap off.** A search scans every topic; when west swaps, a paged-out index turns 0.1 s into 20 s. Start it as `systemd-run --user --scope --collect -p MemorySwapMax=0 --unit=unheaded-vor vor serve &`. The web UI waits up to 60 s for vor.
- **Memory recall:** display only. A question is matched against `zhen_memories` (database `unheaded_zhen`) with Postgres full-text search, configuration `english`: every word of the question, stemmed and without stop words, must be in a stored question or its answer; the best `ts_rank` wins, the newest on a tie. The web UI (`raft/zhen_app.py` `MEMORY_RECALL_SQL`) and `zhen-agentd`'s `/api/v1/memory/recall` (`cmd/zhen-agentd/memory.go`) run the same statement, and `raft/tests/test_zhen_memory_recall.py` fails when they differ. The UI shows one match beside the live answer (`matched_memory`: id, question, answer, source, model, score, date) and never instead of it. A question over 512 bytes gets no match (the daemon's `maxRecallQueryBytes`). The match is narrower than the embedder's was: a rewording that uses other words finds nothing. `recall <topic>` and `what did we decide about <topic>` search `zhen_conversations` for the phrase or every word, then for any word, closest first.
- **No embedder (2026-12-22):** the web UI loaded `all-MiniLM-L6-v2` through sentence-transformers for that match until then. It and transformers, huggingface-hub, torch and numpy are out of `raft/runtime/requirements.in` and its lock (15 packages). New memories are stored without an embedding; the column `zhen_memories.embedding` and the bytes older rows hold are left in place.

## Models and training

- **Inference:** llama.cpp `llama-server` with a model chosen from the UI's selector (ADR-060). Keys come from `scripts/switch-model.sh`: `qwen-7b`, `deepseek`, `deepseek-cpu`, `qwen-coder-14b`. A swap goes through a Champion-gated `model_switch`.
- **Model pins:** every GGUF's sha256 is pinned in `scripts/lib/model-pins.sh` (`MODEL_SHA256[<key>]`). A swap, and `switch-model.sh --dry-run <key>`, hashes the file and refuses with exit 4 when it differs or the key has no pin; `--check` stays a fast fit-only answer and hashes nothing. Adding a model = put the file in `/var/zhen/models`, add its `MODEL_FILE`/`MODEL_FLAGS`/`MODEL_NAME` in `switch-model.sh` and its hash in `model-pins.sh`. `--no-verify` is for local experiments only; it is logged (stderr and syslog tag `switch-model`). The web UI's memory embedder had a pin here until 2026-12-22; the app loads no model now and `ZHEN_EMBEDDER_SHA256`/`ZHEN_EMBEDDER_REVISION` are read by nothing.
- **System prompt:** one copy, `pkg/zhenrag` (`SystemPrompt(Chat|Web|Agent)`), used by `cmd/zhen-rag`, `cmd/zhen-cli`, `pkg/agent` and, through the generated `raft/scripts/zhen_prompt_generated.py`, the web UI. The destructive-verb list the prompts name and the Champion's Rule 3 pattern come from the same table (`zhenrag.Verbs`); Rule 3 then reads the text as commands (`zhenrag.FindDestructive`: quotes, wrappers, options), so another spelling is refused too. After editing either, run `go generate ./pkg/zhenrag/...` and `make coding-gate-ci`; `go run ./pkg/zhenrag/gen -dump chat|web|agent` prints a rendered prompt.
- **Runbooks before execute:** a live `runbook_execute` runs only a runbook whose sha256 is in `runbooks/MANIFEST.sha256` (`scripts/runbook-manifest.sh --write` after editing a runbook; `scripts/check-runbooks.sh` fails CI when it is stale), needs that manifest sealed by a person (`scripts/runbook-manifest.sh --seal`, verified with `/etc/unheaded/zhen/runbook-manifest.pub` or `ZHEN_RUNBOOK_MANIFEST_KEY`: absolute, outside every sandbox root, in a directory others cannot write), refuses a runbook that is not approved (`metadata.status: approved` with `approved_by` and a quoted `approved_at` not after today, each written once: `champion.RunbookApproval`, [[Runbooks]] "Who may run what"; when the refused runbook would also execute a command matching the destructive-verb pattern, the refusal names it), and runs a private copy of the bytes it checked. Dry runs skip all four.
- **Training (back burner):** the Rust LoRA trainer moved to `unheaded-forge` 2026-11-04: training is unworkable on west. Mistral-7B was the original target; on the 14 GB APU it never learned (Wave 10D).
- **Results so far:** WAVE12 Kingdom RAFT LoRA cut held-out eval loss from 21.10 to 6.78 (ADR-050). WAVE13 Phase 2's quality verdict was **RETRAIN**: 0 of 8 prompts better than base (ADR-051). The WAVE14 retrain (≥ 3 epochs) is still pending.

## Components

| Piece | Where |
|---|---|
| Web UI + RAG (Flask; replaced by the next row, kept until the rollback window ends 2026-12-31) | `raft/zhen_app.py`, on a Unix socket only (`ZHEN_UI_SOCKET`, default `/run/unheaded-zhen-ui/app.sock`). Its two pages (`raft/pages/chat.html` at `/`, `raft/pages/source-view.html` at `/view/source`) are constant files with no inline script, style or handler; scripts and styles are in `raft/static/`. Both are sent with one Content-Security-Policy (`default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`), and every other response with `default-src 'none'`. No page loads anything from another host: fonts are the system's, and no font file is in the repository (bringing the typefaces back means font files with a licence row, which is Stevie's call, and `font-src 'self'` in `_PAGE_CSP`). `raft/tests/test_zhen_page_policy.py` fails on an external font, script or style, on an inline handler, or on a page without the policy |
| Web UI in Go (S-ZHEN-GO, on west since 2026-12-24) | `cmd/zhen-app`, on the same socket, with the same two pages and policy: [the web app](#the-web-app-zhen-app). The shipped unit starts it |
| Web UI TLS front | `cmd/zhen-ui-front` (port 20103, ADR-138): TLS 1.3 with hybrid ML-KEM key exchange only, no plaintext mode; `/metrics`, `/health`, `/ready` on `127.0.0.1:20112`, and there the app's own `/app/metrics` and `/app/ready`, which TLS does not serve. A client needs `X25519MLKEM768`: a current browser, curl on OpenSSL 3.5 or later. With `AUTH_ISSUER_URL` in `/etc/unheaded/zhen-ui-front.env` the front also logs people in (`pkg/bff`) and, with `AUTH_SESSION_STORE=well`, keeps the session in the Well: a login then lasts until idle 30 minutes or 12 hours, outlives a restart of the front and of the app, and can be revoked. The front names the person to the app on each request, and zhen-agentd takes the front's token as that person's only with `ZHEN_UI_FRONTS=zhen-ui-front` ([[Service-Auth]], "The Zhen web UI's front"). Without the key the app logs people in, 15 minutes a login |
| Champion (gated actions: kanban, files, runbooks, model switch) | `pkg/champion/` (ADR-019) |
| Agent daemon | `cmd/zhen-agentd` (actions + kanban in The Well as `app_zhen`). The web UI's chat goes through it (`/api/v1/agent/ask`): with the daemon down the UI answers 503 "the gate is required", never falling back to llama-server. The daemon refuses to start without auth (`AUTH_API_KEYS`, or `-no-auth` on loopback only); a logged-in person's calls carry their token from the issuer, so the daemon needs `AUTH_OIDC_ISSUER_URL` and `unheaded-auth -audiences` must list `zhen-agentd` (`raft/start-zhen.sh -gated` sets the first from `AUTH_ISSUER_URL`). Everything but the page, `/health`, the highlighter and `/auth/*` takes a login; writes take an operator or admin role; a held runbook or model switch is redeemed at the UI's `/api/v1/agent/confirm`. The UI holds no key into the daemon. Every login crosses `zhen-ui-front`'s TLS; the app has no TLS or TCP listener of its own and takes from the front only the client address (`X-Unheaded-Client-Addr`, which the front overwrites) and, when the front does the login, who is logged in; no other forwarding header. A run that has read tool output is held for a person before any change outside a `zhen/*` worktree, and a live runbook needs `runbooks/MANIFEST.sha256` sealed by a person (`scripts/runbook-manifest.sh --seal`). Browser POSTs carry a CSRF token; the UI sets no CORS headers |
| CLI | `cmd/zhen-cli` (ADR-059) |
| Claude API bridge (`-route auto`: local model first, Claude on failure) | `cmd/zhen-claude`, `pkg/claudebridge` (ADR-104) |
| Training capture (opt-in, redacted JSONL) | `pkg/zhencapture` ([format](../docs/architecture/zhen-capture.md)) |
| MCP server for Claude Code | `cmd/zhen-mcp` (every call through the Champion; stdio transport `pkg/mcpserver`, shared with `cmd/lich-mcp`), registered in `.mcp.json` (server `zhen`, launched by `scripts/zhen-mcp.sh`) |
| Forge (training) | `unheaded-forge` repository (ADR-048 backend trait) |

**On west today (2026-10-15):** none of these is running. Zhen is started on demand.

### Using the MCP server from Claude Code

The repo's `.mcp.json` registers the server as `zhen`. Claude Code asks once
whether to trust project servers; after that the tools appear as
`mcp__zhen__<tool>`. It runs read-only: `file_write`, `file_patch` and
`runbook_execute` stay hidden unless the server's environment sets
`ZHEN_MCP_ALLOW_WRITE=1` / `ZHEN_MCP_ALLOW_EXEC=1`, which `.mcp.json` does not.

Every tool runs through the Champion (`pkg/champion`): file and runbook tools
through `Dispatch`, `corpus_search` (vor, `VOR_URL`, default
`http://127.0.0.1:20110`), `service_health` and `local_llm` after
`AcceptToolCall`. So the path allowlist (symlinks resolved, `.env`,
`secrets`, `credentials`, keys denied) and the destructive-verb rule apply to
every call, including a `local_llm` prompt. A flag is the operator's grant for
that one server process: an enabled write carries a `direct-user` reference
naming the flag, and still meets the write cap, `openat2` writes and, for a
live `runbook_execute`, `runbooks/MANIFEST.sha256`. A refused or failed call is
an `isError` result (`ACCESS DENIED: ...` for a gate refusal). The Champion's
action rows and one line per call go to the server's stderr as JSON.

`local_llm` lets Claude ask the local model directly: one chat completion from
llama-server's OpenAI-compatible API (`ZHEN_LOCAL_LLM_URL`, default
`http://127.0.0.1:8081`). It never starts or swaps a model; if nothing is
listening the call fails with a message saying so. Start the model yourself
with `scripts/switch-model.sh <key>` (it runs the memory fit check). Set
`ZHEN_CAPTURE_DIR` in the server's environment to record each call, redacted,
for training ([format](../docs/architecture/zhen-capture.md)).

`scripts/zhen-mcp.sh` runs `bin/zhen-mcp`; build it with
`make build-zhen-mcp` (and again after pulling changes to it). Without the
binary the script exits non-zero naming that target (`/mcp` in Claude Code
shows the server as failed). `scripts/check-zhen-mcp.sh` runs the handshake
Claude Code performs against a fresh build; CI runs it. The Python server
(`raft/zhen_mcp_server.py`) was retired 2026-10-27 (S-CHAMPION-HARDENING
Phase 10).

## The web app (`zhen-app`)

`cmd/zhen-app` is the web UI's app: one static binary with the pages and scripts in it, on one Unix socket, as `unheaded-zhen-app` (`deploy/systemd/unheaded-zhen-app.service`). It binds no TCP port and holds no key. `zhen-ui-front` must do the login: the app believes the front's word for who is logged in, from the front's account and no other ([[Service-Auth]], "The Zhen web UI's front"), and behind a front with no login every route but the page and `/health` answers 401.

Every setting is read from the environment once, at start; a bad one stops the program with one line that names the key. The unit sets some, `/etc/unheaded/zhen-app.env` the rest and wins (`scripts/write-zhen-app-env.sh`, `deploy/systemd/zhen-app.env.example`). `AUTH_*` keys are not read. The Python app reads the same file, so going back to it changes no setting.

| Setting | Default | What |
|---|---|---|
| `ZHEN_UI_SOCKET` | `/run/unheaded-zhen-ui/app.sock` | The one listener; `--socket` wins over it. The host makes the directory |
| `ZHEN_ALLOWED_HOSTS` | empty | Names and addresses browsers use past loopback, comma separated, no port. Any other Host gets 403 |
| `ZHEN_PROJECT_ROOT` | unset | The directory that holds `runbooks/`. Unset: no runbook routes. Set without one: not ready |
| `UNHEADED_TLS_ENABLED` | unset | `true`: services reached over `https://` are checked against the next setting |
| `UNHEADED_TLS_CA_CERT` | unset | The deployment CA's file. Not there at start: the health targets over `https://` count as down, and a `VOR_URL` or `ZHEN_AGENTD_URL` over `https://` stops the program |
| **What it calls** | | `http://` or `https://`, no user in the URL. A person's token crosses plain http to this host only |
| `VOR_URL` | `http://localhost:20110` | Retrieval |
| `ZHEN_INFERENCE_URL` | `http://localhost:8081` | llama-server: which model is loaded and whether it is up. The app never asks it for an answer |
| `ZHEN_AGENTD_URL` | `http://localhost:20111` | zhen-agentd: every question and everything a person changes |
| `ZHEN_HEALTH_TARGETS` | kanban, wiki, dashboard and wotan on this host, over https where `UNHEADED_TLS_ENABLED` is `true` | `name=url` pairs, comma separated, that the status views probe |
| **The Well** | | |
| `ZHEN_DB_PASSWORD` | unset | For `app_zhen`. Unset: read-only, questions are answered and nothing is saved |
| `ZHEN_DB_HOST` | `localhost` | |
| `ZHEN_DB_PORT` | 5432 | |
| `ZHEN_DB_USER` | `app_zhen` | |
| `ZHEN_DB_NAME` | `unheaded_zhen` | Conversations, memories, actions: one connection |
| `ZHEN_BOARD_DB_NAME` | `unheaded_app` | The board's cards: one connection, read-only |
| `ZHEN_DB_SSLMODE` | `verify-full` | Or `verify-ca`, or `require`, which connects to whatever server answers |
| `ZHEN_DB_SSLROOTCERT` | unset | The Well's CA. With a password and either `verify-` mode, the program does not start without it |
| `ZHEN_DB_TIMEOUT` | 5s | A statement's longest, and a dial's. A server that goes silent costs one caller a second more, and is then away for ten seconds |
| **Labels** | | |
| `ZHEN_MODEL` | `qwen2.5-coder-7b-instruct` | The name on an answer; `@agentd` is added |
| `ZHEN_SERVED_BY` | `local llama-server` | What the model is told it is served by |
| `ZHEN_LOCAL_MAX_TOKENS` | 2048 | Shown in the statistics |
| `ZHENAI_TRUST_LEVEL` | 2 | 1 to 3: what the app offers. The Champion decides |
| **Longest waits** | | |
| `ZHEN_VOR_TIMEOUT` | 60s | A question's whole retrieval |
| `ZHEN_SOURCE_TIMEOUT` | 5s | One sheet for the source viewer |
| `ZHEN_ASK_TIMEOUT` | 300s | An answer |
| `ZHEN_RUNBOOK_TIMEOUT` | 620s | A runbook, and a held call once it is confirmed |
| `ZHEN_MODEL_SWITCH_TIMEOUT` | 420s | |
| `ZHEN_KANBAN_TIMEOUT` | 60s | A new card |
| `ZHEN_SCHEDULER_TIMEOUT` | 30s | A change to the schedule, the emergency stop too. A stop that the daemon's rate limit refuses is sent again for 5 s and then said to have failed |
| `ZHEN_PROBE_TIMEOUT` | 2s | Is a service up, which models are there. `/ready` waits 1 s at most |
| `ZHEN_STOP_GRACE` | 18s | At a stop, for what is still running. Keep it under the unit's `TimeoutStopSec` (20s) |
| **Sizes** | | Over one is a 413 that names it |
| `ZHEN_MAX_BODY_BYTES` | 1 MiB | A request |
| `ZHEN_MAX_QUESTION_BYTES` | 8 KiB | |
| `ZHEN_MAX_FILE_BYTES` | 24 KiB | The attached file |
| `ZHEN_MAX_TURN_BYTES` | 4 KiB | Of each earlier turn that goes with a question; the rest is cut |
| `ZHEN_MAX_ASK_BYTES` | 60 KiB | What zhen-agentd is sent. At most 64 KiB, the daemon's own cap |
| `ZHEN_MAX_SAVED_BYTES` | 32 KiB | A remembered question and answer together. At most 256 KiB |
| **How many at once** | | |
| `ZHEN_MAX_CALLS` | 16 | Calls into zhen-agentd. One more gets 503. The emergency stop and the reads have as many again to themselves |
| `ZHEN_MAX_CALLS_PER_PERSON` | 4 | Of those, for one person. One more gets 429 |
| `ZHEN_CALLS_PER_SECOND` | 8 | Calls into zhen-agentd a second, twice as many at once; the others wait their turn, the emergency stop does not. Keep it under the daemon's `-rate-limit` and twice it under `-rate-burst` (10 and 25 in its unit) |
| `ZHEN_MAX_SEARCHES` | 4 | 1 to 64: `POST /api/v1/search` and `/api/v1/context` at once; one that finds no place within 5 s gets 503. As many retrievals from vor run at once, a question's too, which waits for its turn inside `ZHEN_VOR_TIMEOUT` and then has no sources. For each more, give the unit's `MemoryMax`, `MemoryHigh` and `GOMEMLIMIT` 100 MB |
| `ZHEN_MAX_SEARCHES_PER_PERSON` | 2 | Of those, for one person. One more gets 429 |
| `ZHEN_MAX_LARGE_ANSWERS` | 2 | 1 to 64: rendered sheets (`GET /api/v1/source`) and coloured bodies (`POST /api/v1/highlight`) in memory. One that finds no place within 5 s gets 503 with `Retry-After`. For each more, give the unit's `MemoryMax`, `MemoryHigh` and `GOMEMLIMIT` 100 MB |

Retired: `ZHEN_BIND_ADDR` (no TCP port, ADR-138), `ZHEN_PROXY_VIA_AGENTD` (no way to the model but the gate), `ZHEN_AGENTD_API_KEY` and `ZHEN_AGENTD_NO_AUTH` (the app has no key; a call carries the person's token). Set, each stops the program.

**Runbooks.** A runbook has one name, its path under `runbooks/` without `.yaml` (`wotan/cluster-setup`): in the list, on the confirmation and in the run, as zhen-agentd, the schedule and `/runbook exec` have it. `metadata_name` stands beside it when the file calls itself something else, and is never looked up. A route also takes the file's name alone (`cluster-setup`), and answers 409 when two files have it.

**Stopping.** zhen-agentd does its work inside the call, so a call that is cut stops halfway. At SIGTERM the app waits `ZHEN_STOP_GRACE` for the calls that run, names them in the log, and names those it then cuts: kind, person, age. A live runbook may take 620 s and neither the grace nor the unit waits for that.

**Probes.** On the front's loopback listener, not through TLS:

```bash
curl -s http://127.0.0.1:20112/app/ready     # {"status":"ready","degraded":["model"]}
curl -s http://127.0.0.1:20112/app/metrics
```

zhen-agentd's own `/ready` is one answer for vor and for the model, so it is 503 whenever the model is not running, which is most of the day. Its readiness gauge, `unheaded_service_ready{service="zhen-agentd"}` on its `/metrics`, is vor alone ([[Expectations]], "ready"); the model has its own row, the unit `unheaded-llama`.

`/app/ready` is 200 while the app serves and names what is away in `degraded`: `well`, `zhen-agentd`, `vor`, `model`. It is 503 when `ZHEN_PROJECT_ROOT` holds no `runbooks/`. 502 is the front's: the app did not answer within 2 s. `/health` says whether the app is up and the Well connected, and is the one of the three a browser can reach. The metrics are `unheaded_http_requests_total` and `unheaded_http_request_duration_seconds` with `service="zhen-app"`, and:

| Metric | What |
|---|---|
| `unheaded_zhen_app_well_connected` | 1 while Zhen's database answers |
| `unheaded_zhen_app_gate_unavailable_total` | Questions with no answer because zhen-agentd was away, refused or failed |
| `unheaded_zhen_app_conversations_saved_total{result}` | Questions and answers by what became of each: `saved`, `refused` (by the redactor or the server), `no_well` |

No Prometheus job scrapes them: 20112 is loopback only.

**Memory.** `MemoryMax=512M`, measured 2026-12-24: 72 MB for questions, sheets and coloured code one after another, 266 MB for 20 of the largest sheets and 20 of the largest coloured bodies at once beside 16 questions, 430 MB for 16 questions and 8 contexts at once over twelve sheets of 4 MB, the most the app reads of one (the largest on west is 378 KB).

**Without a unit.** `scripts/zhen-dev.sh` starts the app and the front from `bin/` for development (`make build-zhen`); `--dry-run` prints what it would start.

## Source shard

`zhen-codeindex` keeps one flat index of committed source in `/var/zhen/code-index`: `index-a.json`, `index-b.json` and `CURRENT`, which names the live slot. Go is chunked with `go/parser` and has a call graph; Rust and Python have definitions only. Search is by word; there are no embeddings. Doom, Lich and Grimoire paths are not indexed. `make build-zhen-codeindex install-hooks` turns on refresh: `scripts/git-hooks/post-commit`, also linked as post-merge, runs it in the background when `develop` moves.

`zhen-codeindex --corpus` builds a second index of the same shape from plain files: the Grimoire's threat models, Kingdom docs and MITRE ATT&CK STIX bundles. It needs no git, model or network, so it runs on the air-gapped Tomb VM, where `--search` answers as JSON and the binary links no network code. Only `threat-models/` and `kingdom-docs/` are `local`; everything else, STIX included, is `external`, so it reaches the model and never justifies a write, and past `k` it still reaches the gate with no text. Filler words in a question do not count. `-corpus-index` must name a `corpus-index` directory, the one the file tools are denied. Nothing it does not index is opened, so an NVD feed cannot stop the build. The corpus keeps its own `--out`: neither mode accepts the source shard's directory.

zhen-agentd reads the shard with `-code-index` and queries vor and the shard together, each bounded by `-retrieve-deadline` (2 s). `-corpus-index` adds the Grimoire corpus beside them; unset, it is not asked. When it is first set (Stevie, 2026-11-09), the index holds `threat-models/` and `kingdom-docs/` only: with ATT&CK in it, most questions share a word with STIX text and Rule 2 would hold most writes. ATT&CK joins later, with a cap on external references per call. Each backend gets its share of `k`, the rest go by trust then score, and an untrusted reference past `k` stays in the justification chain with no text, so Rule 2 always sees it. MCP tools `code_definition` and `code_callers` read the same index. Calls are matched by name, with no type resolution.

A hand-started vor needs its port: `cs serve 20110`. The unit gets its corpus from `scripts/vor-export-source.sh` (tracked files only, run as the repo's owner) and reads it once at startup, so a new export or new taught text needs a vor restart. Develop's export refreshes itself: after every commit or merge on develop the post-commit hook (`make install-hooks`) exports develop, and on a host with `unheaded-vor-refresh.path` installed the new export's stamp restarts vor, after a settle delay of `VOR_REFRESH_SETTLE_SEC` (120 s by default, an `Environment=` value of `unheaded-vor-refresh.service`; a host changes it in a drop-in, `deploy/systemd/README.md` "vor refresh"): a burst of commits or merges becomes one restart instead of tripping the unit's limit of 6 starts in 10 minutes, and vor serves a new export up to two minutes later. By hand it is still `scripts/vor-export-source.sh <dest> develop`.

`zhen-cli` shows `[memory hit: 0.06]` above an answer (`--no-memory-recall` hides it); the number is Postgres `ts_rank`, not a similarity. It saves the session to `zhen_conversations` on exit (`--no-persist`), redacted, once migration 045 is applied.

With an API key (`ZHEN_API_KEY` or `zhen-cli.conf`), `zhen-cli` talks to a zhen-agentd on another machine over `https://` only: `ZHEN_AGENTD_URL` with plain `http://` is refused except to loopback, and a redirect to another host is not followed. A deployment's own CA is given with `SSL_CERT_FILE`.

`/teach <title> | <text>` queues a file for `/var/zhen/projects/zhen-taught` and prints a row id. Nothing is written until Stevie runs `zhen-claude confirm -allowed-roots <root> approve <id>` at a terminal: it shows the whole title and text, then asks for a one-time code. That command needs `ZHEN_TAUGHT_DIR`, is the only writer, and runs as him. zhen-agentd has no route to the directory, and no model-driven process can write `zhen-taught`, `code-index`, `corpus-index` or `vor-source`. A secret-shaped or invisible text is refused before it is queued, and taught text stays `external`. Invisible means a character the approver cannot see and a model can read, whatever its Unicode category: controls other than tab and line ends, format characters (zero-width, bidi, tags), private use, everything from U+E0000 up, and since 2026-11-21 Unicode's `Other_Default_Ignorable_Code_Point` (the four Hangul fillers U+115F, U+1160, U+3164 and U+FFA0, the combining grapheme joiner, the Khmer inherent vowels, reserved points) and the blank Braille pattern U+2800 (`teachBadTextRune` in `pkg/champion/teach.go`). The variation selectors U+FE00 to U+FE0F are not refused: ordinary emoji carry them. It needs migration 046 and a vor restart to be served.

Rule 2 fails closed. A retrieval source that does not answer adds an `unavailable` reference, so while vor is down or restarting, reads and answers continue and every mutating agent call is held.

## The switch (ADR-149)

Zhen is a module: `unheaded-zhen.target` is its one switch. `sudo systemctl disable --now unheaded-zhen.target` turns it off (its units stop, `/run/unheaded/modules/zhen` goes, so Prometheus, VictoriaMetrics and the dashboard drop its rules, jobs, targets and menu entry); `sudo systemctl enable --now unheaded-zhen.target` turns it on. `sudo scripts/test-zhen-switch.sh --expect on|off [--wait 90]` checks twelve things either way. On west both directions took 42 s (2026-11-22). Zhen's listeners must be on loopback or an address in the host's bind list (`UNHEADED_MODULE_BIND_ALLOW`, per unit drop-in); the binaries refuse anything else, and a guard timer exports `unheaded_module_listener_public_total`. Zhen's tables are in their own database, `unheaded_zhen` ([[The-Well]]), backed up on their own ([[Well-Backups]]).

## Scheduler

Zhen runs approved runbooks on a schedule from inside `zhen-agentd`
(`-scheduler`), so every run meets the Champion gate, the runbook manifest and
the audit log, under the daemon's own unit and nologin user. The Python
scheduler (`raft/zhen_scheduler.py`, ADR-028) was retired 2026-10-27
(S-CHAMPION-HARDENING Phase 8). Since ADR-149 the health sweep and the
IOC audit are not Zhen's jobs: they run from the platform's own timers
(`unheaded-health-sweep.timer`, `unheaded-ioc-audit.timer`, [[Systemd-Units]])
whether Zhen is on or off. The example below shows the file's shape.

**Unit.** `deploy/systemd/zhen-agentd.service` runs
`-scheduler -schedules /etc/unheaded/zhen/schedules.yaml
-schedules-state /var/lib/zhen-agentd/schedules-state.json`; `-metrics-addr`
(env `ZHEN_METRICS_ADDR`, west: `[fd00:dead:beef::1]:20111`) serves `/metrics`
alone on the WireGuard address for Prometheus (job `zhen-agentd`); the API
stays on `127.0.0.1:20111`.

**Config.** `configs/zhen-schedules.yaml`, installed as
`/etc/unheaded/zhen/schedules.yaml` (`root:zhen-agentd`, 0640; the daemon never
writes it):

```yaml
version: 1
jobs:
  - name: example-check                 # [a-z0-9-]{1,64}
    runbook: observe/example-check      # category/name under runbooks/, approved
    every: 6h                           # <N>m|<N>h (5m..744h), daily@HH:MM, weekly@sun@HH:MM
    enabled: true                       # default
    catch_up: false                     # default; true: a slot the daemon was down for runs at the next start
```

A job may name only an approved runbook: `metadata.status: approved` with
`approved_by` and `approved_at` (ADR-024 "Authorship and approval"; the rule
is the Champion's, `champion.RunbookApproval`, see [[Runbooks]]). The shipped
file holds no job: the one approved runbook runs on a platform timer.

**A refused job.** A job whose runbook is anything else (no status, allowed
until 2026-12-24; a draft or a stub, which until then stopped the daemon; a
runbook that cannot be read) is held and not run. The daemon starts. This is
the same for a job from the file, one added at run time, and a disabled one.

- Reported once, when it becomes refused: a WARN line `scheduler_job_refused`
  (job, runbook, source, reason) and a denied `runbook.schedule` action in
  `zhen_actions`. A restart reports it again.
- Listed with the reason: `GET /api/v1/scheduler/list` (`refused`, `note`) and
  `list schedules` in the web UI. The start line in the journal counts them.
- `zhen_scheduler_job_refused{schedule}` is 1 (0 for a job that runs).
- Asked again at each of its slots, so it runs by itself from the first slot
  after its runbook is approved. To drop it instead: `/schedule remove <name>`.
- A job whose runbook loses its approval while the daemon runs fails that run
  without executing (a card in review), then is held. While the scheduler is
  paused nothing is asked.

`/schedule add` for such a runbook is an error, and a schedule file or state
file that does not parse still stops the daemon.

**Cadence.**
Times are the host's local time; an interval counts from the last run, with no
catch-up burst after downtime. A job with `catch_up: true` is the exception: the
time of its last run is kept in `-schedules-state`, and when the daemon starts
after one of its slots went by (the host was off at 02:00), it runs once at the
first tick, then keeps its cadence. A job that has never run is due at once. Use
it for a job that must happen "daily, whenever the host is on".

Each job's last successful run is kept in `-schedules-state` as well and exported
as `zhen_scheduler_job_last_success_timestamp_seconds{schedule}`, so it survives
a restart; for a job that has never succeeded it is the time the job was first
loaded. An alert on "no success for N days" reads this gauge.

**The daily indicator-of-compromise audit.** `runbooks/security/ioc-audit.yaml`
runs daily at 02:00 from the platform's `unheaded-ioc-audit.timer` (ADR-149;
enabled on west 2026-11-22, the runbook approved by pack row 7 and the manifest
sealed); `platform-schedule.sh` writes `unheaded_schedule_last_exit_code` and
the report goes to the timer's journal. Its 21-day baseline of known sources reads the hourly recording rule
`host_src:unheaded_ssh_accepted:increase70m` (`rules/detection.yml`; pack row 40;
`IOC_BASELINE_RECORDED=0` reads the raw counter); the rule holds history from
2026-11-22, so until 2026-12-13 an older source reads as new (a note). It reads VictoriaMetrics on loopback and nothing else: SSH logins by
host, account, source and method, authentication failures by host and kind, and
host events by kind (`unheaded_host_events_total`, counted by Vector from the
journal), over the last two days. The run fails, and its card lands in Review,
on a login from outside the operator networks (`IOC_OPERATOR_NETS`, by default
every private range), a login as root, or failures over the limits; it also
fails when it could not see (VictoriaMetrics down, the journal shipped in no
hour of the window), so blind never reads as clean. New sources inside the
operator networks, logins not by key and hosts that ship no journal are notes.
Three days without a successful run is the alert `IOCAuditNotSucceeding` (a
ticket in `observability/alerting/policy.yaml`).

Host events and how the audit judges them (Stevie's defaults of 2026-11-12;
each indicator has a switch that makes it a note):

| Kind | What is counted | Judgment | Switch |
|---|---|---|---|
| `account` | useradd, usermod, userdel, groupadd, groupmod, groupdel, gpasswd, passwd, chpasswd, chage, systemd-sysusers: the tool and the account or group it named | indicator | `IOC_ACCOUNT_CHANGE_IS_INDICATOR=0` |
| `cron_edit` | a crontab replaced or deleted: who, and whose | indicator | `IOC_CRON_EDIT_IS_INDICATOR=0` |
| `kernel` / `module_untrusted` | an out-of-tree or unsigned module load, with the module's name | indicator, unless the module is in `IOC_KNOWN_MODULES` | `IOC_MODULE_UNTRUSTED_IS_INDICATOR=0` |
| `sudo_command` | commands sudo ran, per host, user and target account | note (a count) | none |
| `kernel` / `oom_kill`, `segfault` | out-of-memory kills and segfaults | note | none |

It reads counters, not log text: which command sudo ran, what a crontab now
holds and which process was killed stay in the journal. An install that creates
an account, your own crontab edit, and a boot that loads an out-of-tree module
(west loads `spl` for ZFS at every boot) each fail the run for the two-day
window unless the switch or `IOC_KNOWN_MODULES` says otherwise. The account
tools and the kernel are counted on fields only root or the kernel can produce.
sudo, crontab, passwd, gpasswd and chage log under the invoking uid and are
counted on the program's name, plus its path when journald has one: a program
that logs and exits at once is often gone before journald reads `/proc`, and
its line arrives without `_EXE`, sometimes without `_COMM` (seen on west,
2026-11-15). Those lines count; a path that is present and wrong is dropped.
The trade is deliberate: a real edit is not missed, and a local account can
forge a crontab, sudo or passwd count with a short-lived process. So a count is
a reason to read that host's journal, not proof (`config/vector/vector.yaml`,
the comment above `journal_host`). The stronger source for crontab, an audit
watch on the cron spool, is parked with S-EVIDENCE-RUNS's `lab-audited`
profile. A host that ships its journal but counted no host event in the window
is named in a note.

**Adding a job.** Edit the file and restart the daemon, or in `zhen-cli` type
`/schedule add <name> <every> [runbook]`, `/schedule remove <name>` or
`/schedule resume`, then `/confirm <token>`. These are the mutating tool
`schedule_update`: they answer to a person whatever the justification, a model
cannot schedule anything, and they persist to `-schedules-state`.

**Stopping.** `/schedule pause`, or `emergency stop` in the web UI, takes effect
at once and persists. Resuming is `/schedule resume` in `zhen-cli`. The web UI
also has `list schedules`; its `schedule`, `unschedule` and `resume schedules`
are held, and the browser cannot redeem the token, so they point at `zhen-cli`.

**Where runs show up.** Each run is one Kanban card (type `scheduled-run`,
owner `zhen-scheduler`; done on success, review on failure, the worker never
takes it) and one `zhen_agent_runs` row with `mode = 'scheduled'` (migration
037; no branch, never reviewed). A runbook that exits non-zero, including a
failed `verification:` section, is a failed run with its output's tail in
`error`. Cards need `-kanban-store=pg` with `WELL_KANBAN_DSN` (the board's
writer, `app_kanban`); run rows need `WELL_APP_ZHEN_DSN`. Without them a run
still happens and is kept in memory (`GET /api/v1/scheduler/list` shows the
last run of each job); `zhen_scheduler_record_failures_total` counts what the
Well refused. Events also go to `audit_events` and Wotan `zhen.agent.runs`
(`-audit-well`, `-audit-wotan`).

**Heartbeat.** Every 60 s tick, paused or not, sets
`zhen_scheduler_heartbeat_timestamp_seconds` and publishes
`zhen.scheduler.heartbeat`. `ZhenSchedulerStalled`
(`modules/zhen/prometheus/rules/zhen.yml`, loaded only while the Zhen module is on) fires when it is absent or stale for
15 minutes; runbook `runbooks/observe/zhen-scheduler-stalled.yaml`.

## Scripts

| Script | What |
|---|---|
| `scripts/write-zhen-app-env.sh --db-host HOST:PORT` | As root: writes `/etc/unheaded/zhen-app.env` for `unheaded-zhen-app.service`, copying `APP_ZHEN_PASSWORD` from `/etc/unheaded/compose.env` without ever printing it or passing it as an argument |
| `scripts/zhen-dev.sh [-gated] [--dry-run]` | Starts `bin/zhen-app` and `bin/zhen-ui-front` for development (and `bin/release/zhen-agentd` with `-gated`), one PID file a process; leaves an active unit alone. `raft/start-zhen.sh` does the same for the Python app, and exits 1 when it or the front is not ready after `ZHEN_START_WAIT` seconds (30) |
| `scripts/zhen-lan-proof.sh [--dry-run] BASE_URL` | Proves no Zhen route answers a stranger (D-01): every route in `cmd/zhen-app/internal/gate/testdata/routes.golden` off the open list must answer 401 or 403 bare, same-origin without a session, and cross-site; `/ready` and `/metrics` must answer 404 |
| `scripts/zhen-agent-preflight.sh` | `make zhen-agent-up`'s check before launch: `bin/zhen-agent`, vor at `VOR_URL`, llama-server at `LLAMA_URL`, the vor sources directory |
| `scripts/vor-fuzz.sh` | Quick parser fuzz of vor's `GET /api/search?q=`; every input, status and body head to a CSV |
| `scripts/session-to-runbook.py` | Turns the shell commands in a session log into a draft runbook YAML (ADR-024 Phase 3) |
| `scripts/two-brains/author-runbook.sh CATEGORY/NAME` | The runbook authoring pipeline (S-TWO-BRAINS Step 277): local draft in an agent worktree, the repository's checker decides, Claude reviews and patches, authorship fields written by the script (`reviewed_by` stays empty when no review came back), status `draft`; installed under `runbooks/` only when the checker passes ([[Zhen-Routing]]) |
| `scripts/two-brains/split.py TASKS` | The two-brains eval's fixed tune/hold-out split: `sha256(id) % 2` ([[Zhen-Routing]]) |
| `scripts/run-coding-gate.sh` | The 14-prompt coding-gate eval (`eval/coding-gate/prompts.jsonl`) through `bin/zhen-rag`, greedy, raw outputs to `eval/coding-gate/results-<date>.md` for hand grading against `RUBRIC.md` |
| `scripts/run-coding-gate-via-webui.sh`, `scripts/coding-gate-agent.sh`, `scripts/coding-gate-probe.sh`, `scripts/coding-gate-ci.sh` | The same gate through the web UI's `/api/v1/query`, through `zhen-agent`, with per-run seed and system-prompt settings, and over 5 fixed seeds with a variance band (`eval/coding-gate/CONTRIBUTING.md`). A run in which a prompt got no answer fails; none of them writes over an existing result file |
| `scripts/probe-auto-grade.py`, `scripts/probe-sanitization-check.sh` | A heuristic first-pass grader for the 2026-05-02 probe runs (suggestions only; it reads fixed paths under one home directory), and a check that every adversarial finding doc under `eval/coding-gate/probe-*/` is marked `sanitized: true` |

## Vision

Zhen is designed to progressively build itself and Unheaded:

- **Self-improvement:** Zhen builds its own pipeline improvements
- **Codebase generation:** Zhen generates and validates Unheaded code
- **Frontier delegation:** Opus handles tasks beyond Zhen's current capability
- **Autonomous loops:** Inspired by Karpathy's autoresearch pattern -- constrained experiment loops

## Integration

- **20 skills** leverage Zhen's RAG pipeline for context-aware responses
- **Session handoffs** are indexed for continuity across development sessions
- **Protocol awareness** is embedded in all skill interactions

---

*Last updated: 2026-10-27*

---

> **Source:** [ADR-017](../docs/adr/ADR-017-zhen-hybrid-inference.md) · [ADR-060](../docs/adr/ADR-060-zhenai-multi-model-selector.md) · [docs/architecture/ZHEN_ARCHITECTURE.md](../docs/architecture/ZHEN_ARCHITECTURE.md)
