<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-ZHEN-GO BATTLE PLAN: 17 Phases, 292 Steps

**Date**: 2026-12-24
**Status**: Phases 0 to 11 done 2026-12-24, merged into develop as `d15e8edf4`; their boxes below were not ticked as the work went (the record is `~/.local/state/unheaded/round5/zhen-go/`, one report a phase and `rollout.md`). The Go app is installed on west since 22:59:32Z, not enabled at boot and started by hand, proven with a temporary account, the real daemon, Well, vor and model; the rollback to Python was rehearsed both ways. In the window of Phase 12 until 2026-12-31; Phase 13 (Python leaves the repository) waits for it, for one use by Stevie and for round 1 of the asks.
**Sprint**: S-ZHEN-GO. The Zhen web chat (`raft/zhen_app.py` and its modules) is rewritten in Go as `cmd/zhen-app`, and Python leaves the runtime (ADR-032). Stevie, 2026-12-24: "rewrite the Python chat app in Go and retire Python from the runtime (15 locked packages go). The longest item here, several nights." That word lifts ADR-112's freeze for this plan only; a new idea found while executing becomes a parked `Proposed` ADR, never scope.
**Prerequisite**: develop `14a48116f` or later with `feat/r5-sessions` merged; tree clean but for `?? demos/doom/`; west's hold on.
**Target**:
- One static Go binary, `zhen-app`, serves what the Python app serves, on the same Unix socket, under the same account and unit name, behind the same front. The page and its scripts are the same bytes.
- Every behaviour the Python tests pin has a Go test, or a row that says why it was dropped or changed on purpose. 320 Python test functions, 320 rows.
- No Python process serves anything on a host. `raft/runtime` and its lock are deleted; the 15 locked packages are gone from west.
- The security rules of the Python app are gates with named tests (Appendix E).
- West runs the Go app with the Python install kept as the rollback for 7 days. The unit stays not enabled at boot.
- No new Go module, no new JS library, no new tool, no new port.
**Estimated duration**: four nights of unattended build and one rollout (about 40 hours of agent time, 6 heavy runs), then a 7-day rollback window, then a fifth night for the removal and the close.
**Agent strategy**: one coordinator. One build agent per phase, at most two at a time, each in its own worktree and under the memory limits. One fresh reviewer per phase. The heavy run is always alone. Every root step is the coordinator's, never an agent's.
**Commit cadence**: at every exit gate and at least every 5 steps; signed, or `--no-gpg-sign` when gpg is locked (re-sign before the push); files by name; both trailer lines of the round's rules; never pushed.
**Stuck protocol**: skip after three times a step's estimate or two failed debug attempts; mark `[STUCK]` with what was tried, commit, go on with the next independent phase.

## Sources read

| Source | What it gave |
|---|---|
| `raft/zhen_app.py`, `zhen_login.py`, `zhen_socket.py`, `zhen_redact.py`, `zhen_highlight.py`, `zhen_markdown.py`, `zhen_scheduler_client.py`, `scripts/zhen_rag.py`, `pages/`, `static/` | the inventory below: 40 routes, the gate, every outbound call, every table |
| `raft/tests/` (21 files, 320 test functions), `zhen_routes.golden` | Appendix D, the parity map |
| `raft/runtime/requirements.in` and its lock, `raft/requirements.txt`, `.github/ci-python/` | what "15 locked packages" is, and what stays |
| `cmd/zhen-ui-front`, `cmd/zhen-agentd`, `cmd/zhen-rag`, `cmd/zhen-mcp`, `pkg/bff`, `pkg/vorclient`, `pkg/vorquery`, `pkg/zhenrag`, `pkg/zhencapture`, `pkg/markdown`, `pkg/database`, `pkg/httputil`, `pkg/auth`, `pkg/cmdline`, `pkg/uids`, `pkg/ports`, `go.mod` | what Go already has, and the six things it lacks (F7) |
| How `cmd/dashboard-backend`, `cmd/kanban-app`, `cmd/tyrin`, `cmd/wiki-server` serve pages | `go:embed`, `httputil.Files`, `httputil.SecurityHeaders`, the SSE pattern (not needed here) |
| ADR-032, 037, 106, 112, 114, 120, 122, 138, 147, 149, 152, 165; decision pack 2026-11-18 | "Rulings" below; the conflict in F14 |
| `S-ZHEN-FRONT`, `S-ZHEN-POLISH`, `S-ZHEN-SWITCH` plans and their progress files | the socket contract, the caps, the two-connection rule, what they left open |
| `deploy/systemd/unheaded-zhen-app.service`, `unheaded-zhen-ui-front.service`, `unheaded-llama.service`, `deploy/systemd/README.md`, `scripts/write-zhen-app-env.sh`, `modules/zhen/module.yaml`, `scripts/lib/deb-packages.sh`, `scripts/test-deb-maintscripts.sh` | Phase 9 and Phase 11 |
| `.github/workflows/raft-python.yml`, `static-analysis.yml`, `security.yml`, `scripts/ci-python-lock.sh`, `check-python-audit.sh`, `check-sbom-trend.sh`, `check-dependency-baseline.sh`, `check-gates-can-fail.sh` | "What Python is left" and Phase 13 |
| West, read only, 2026-12-24 06:30Z | the table below |

## State found (2026-12-24 06:30Z)

| # | Reading | Value |
|---|---|---|
| F1 | develop | `14a48116f`, 52 ahead of origin, gpg locked |
| F2 | West's units | `unheaded-zhen-app`: installed, disabled, inactive; its `ExecStart` is the venv's `python3`. `unheaded-zhen-ui-front`: enabled, active. `unheaded-llama`: disabled, inactive. `zhen-agentd` and `unheaded-vor`: active, `/health` 200 |
| F3 | What the front answers today | `https://localhost:20103/` 502 "bad gateway", `/health` 502, `/api/v1/stats` 502: there is no app behind it |
| F4 | West's install | `/usr/local/lib/unheaded/zhen-app/{raft,pkg,venv}`; `/etc/unheaded/zhen-app.env` 0640 `root:unheaded-zhen-app` (not read); accounts `unheaded-zhen-app` 16764 and `unheaded-zhen-ui-front` 16755, both nologin |
| F5 | The venv | 15 packages: Flask, Werkzeug, Jinja2, MarkupSafe, itsdangerous, click, blinker, requests, urllib3, certifi, charset-normalizer, idna, psycopg2-binary, Pygments, PyYAML |
| F6 | The front | TLS 1.3 hybrid only, strips every forwarding header, adds `X-Unheaded-Client-Addr`, proxies to the socket, serves `/auth/nav.js` itself. It does no login, holds no session and names no person to the app. Login, session, CSRF and the failure budgets are all Python |
| F7 | Go has | vor client and the retrieval rule (`pkg/vorclient`, `pkg/vorquery.Index.Select`), the redactor with the patterns embedded (`pkg/zhencapture.Redact`), a hostile-input Markdown parser (`pkg/markdown`, standard library only), `pkg/bff`, `pkg/database` on `lib/pq`, `gopkg.in/yaml.v3`. Go lacks: a syntax highlighter, `RedactJSON`, the tool-call strip, a shared copy of the memory statement (it is inside `cmd/zhen-agentd`), a "no database means read-only" helper, an install script for the app |
| F8 | The Python app | 40 routes, 6 open before login; no background task; no Wotan client; no `/metrics`; two Well connections as `app_zhen`; `raft/scripts/action_manager.py` is imported by tests only |
| F9 | Python in the repository | 177 tracked `.py` files: `raft/` 33, `tests/` 71, `scripts/` 33, `eval/` 34, `tomb/` 3, `crates/` 2, `tools/` 1 |
| F10 | Requirement files | `raft/runtime/requirements.txt` (15 names, the venv's lock), `raft/requirements.txt` (9 names; nothing installs it; faiss-cpu, langchain-text-splitters and anthropic are imported by nothing), `.github/ci-python/requirements.txt` (49 names, CI's tools) |
| F11 | CI | `raft-python.yml` runs the raft tests with packages installed outside any lock; `scripts/ci-local.sh` runs no raft test |
| F12 | Packaging | no package ships the app; no script installs it or builds its venv: the unit's header is the only procedure |
| F13 | Python a host runs besides the app | `scripts/run-runbook.py` with `svc_token.py` (every runbook run: Champion, and the `unheaded-health-sweep` and `unheaded-ioc-audit` timers) and `scripts/lib/module_binds.py` (the module guard). System `python3` and `python3-yaml`; no venv, no lock |
| F14 | ADRs disagree | ADR-032 says `Planned`. ADR-037's Phase 1 (the Go web server) reads "Parked". ADR-114 decision 7 (Proposed, parked) reads "Retire the Zhen Flask UI; the dashboard's Zhen chat is the UI"; the dashboard has no chat page |
| F15 | In flight | `feat/r5-sessions` (sessions in the Well for the Zhen chat and Tyrin, ADR-114 N5): no commit yet at 06:30Z |
| F16 | Sealed runbooks that name the Python app | `runbooks/infra/west-startup-order.yaml` and `runbooks/deploy/full-stack-deploy.yaml` run `./start-zhen.sh` and `pkill -f zhen_app.py`; `security/module-listener-public.yaml` names the unit. Editing one voids the seal |
| F17 | Read in the code, not seen live | see "Found wrong" in the hand-off note: seven defects of the Python app, each either fixed on purpose by the port (D9) or left and listed |

## Rulings that already cover this plan

| From | Ruling | Used by |
|---|---|---|
| Stevie 2026-12-24, round 5 | build the Zhen chat in Go; Python leaves the runtime | the whole plan |
| Stevie 2026-12-24, round 5 | merge into develop after a clean whole run; roll on west with a backup and a rollback copy, migrations included; east and anything that can lock him out wait; never a push | Phases 10, 11, 15, 16 |
| Stevie 2026-12-24, round 4 | the Zhen chat and llama-server are installed, not enabled at boot, started by hand | Steps 218, 229 |
| Round 5 rules (`rules.md`) | no new dependency of any kind; tests first with mutants; package-level tests only; no live host change by an agent; never `docker exec` into a running `unheaded-*` container | every build phase, Appendix F |
| ADR-138 | the app listens on one Unix socket; the front owns the port and TLS; the app believes the front's client address and nothing else | D1, G12 |
| ADR-149 | Zhen is a module behind `unheaded-zhen.target`; listeners are loopback or a Unix socket; `app_zhen`'s connection limit is 20, of which the web app has 2 | Phases 3, 9 |
| ADR-106, S-CLEAN-SLATE M-036 | the chat path goes through zhen-agentd's gate; the gate down is a 503, never a fall-back to the model | D3, G5 |
| WAVE15, threat T1 | memory recall is display only | G6 |
| Decision pack 2026-11-18, row 28 | login-front budgets fit the issuer's lockout; a test fails an uncounted front | G3, Step 184 |
| Decision pack 2026-11-18, row 13; M-206.2 | port 20103 stays; the page policy is the one in `_PAGE_CSP` | G11 |
| Native first, 2026-10-29; ask 33, 2026-12-07 | standard library, then an own package; `pkg/markdown` replaced goldmark on that rule | D5, D6, D7 |
| Series 12-10, ruling 3; 12-15 | an agent merges a finished branch after the whole suite with `-race` and every gate; one heavy run at a time | Phase 10, Appendix C |
| Standing | west's hold is never changed; Claude commits, Stevie pushes; staging on his word; a sealed runbook is not edited; a dated record is not edited | every phase |

## Decisions taken unless Stevie says otherwise

These are my calls, not his rulings. Each is a `[DECIDE]` step and can be flipped by editing it before a run.

| # | Taken | Why |
|---|---|---|
| D1 | A new binary, `cmd/zhen-app`, not folded into `cmd/zhen-ui-front`. Same account (`unheaded-zhen-app`, 16764), same unit name, same socket; the front as `feat/r5-sessions` leaves it | Least privilege. The front holds the TLS private key and a TCP port and can reach loopback only: no Well password, no person's token, no file under the project. The app holds the Well's password and the people's sessions, parses Markdown from `external` sources and talks to the daemon. A flaw in either does not hand over the other's secret. Folded, one account would hold all of it. It is also what makes the rollback one unit file: nothing the front needs changes. ADR-032 named the binary `cmd/zhenai`; the name here follows the account and the unit that exist |
| D2 | The login is `pkg/bff`'s code in every case, never a second implementation ported from `zhen_login.py`. Where it lives (front or app) and how a call into zhen-agentd names the person is whatever `feat/r5-sessions` merged; Phase 0 writes that contract down and Phase 2 builds to it. A piece that only Python has (the audience `zhen-agentd`, the `whoami` check) is added to `pkg/bff` as an option with tests | one login implementation for five fronts; the session rules and the Well store come with it |
| D3 | The chat path is zhen-agentd only. The direct path to llama-server (`ZHEN_PROXY_VIA_AGENTD=0`) is not ported; the binary never sends a completion request | "a debug escape only, never shipped" in the Python's own words; `cmd/zhen-rag` does the same from a shell. Energy and `llm_requests` rows stay the daemon's (ADR-120) |
| D4 | `raft/pages/` and `raft/static/` are copied byte for byte into the binary (`go:embed`). A test holds the copies equal until Phase 13 deletes the Python side | the page is the strongest parity proof there is: the same script against the same API |
| D5 | The source viewer renders with `pkg/markdown` and a viewer pass over its tree, not a port of `zhen_markdown.py` (Q6) | one hostile-input parser to keep, not two. The output differs in bytes and obeys the same allow-list |
| D6 | The highlighter is an own table-driven lexer for eleven languages; any other language answers `null` and the block stays plain, which the page already handles (Q5) | Pygments is one of the 15; Go has none; no module may be added. Detachable: if the phase is `[STUCK]` every block stays plain and nothing else breaks |
| D7 | YAML is `gopkg.in/yaml.v3`, Postgres is `pkg/database` on `lib/pq`, pages are constant files, JSON is `httputil.WriteJSON`. No template engine and no SSE: the Python app streams nothing, and streaming is not added | all already in `go.mod` or the standard library |
| D8 | Each drop (Q2, Q3, Q4) is built on its recommendation, so the build does not wait. The removal of the Python code (Phase 13) waits until every row of round 1 has his answer or his "take the recommendations" | a route not ported is cheap to add while the Python is still there to read |
| D9 | Fixed on purpose by the port, each with a test and a row in "Differences on purpose": `kanban/summary` reads the board's database; chat history is keyed by the person, not only by a name the browser sends; the model list comes from zhen-agentd, not from a shell script the unit cannot see; health targets are a setting, not port literals; request sizes have stated caps; an error answers a fixed word, the detail goes to the journal; no default project root under a home; the text sent to the daemon keeps every part (X12) | each is a defect read in the Python (hand-off note); porting a defect needs a test that pins it |
| D10 | The Go app reads the Python app's environment keys unchanged. `/etc/unheaded/zhen-app.env` is not rewritten at the switch | the rollback is then one unit file and nothing else |
| D11 | No new port. The app answers `/ready` and `/metrics` on its socket; the front's TLS listener does not forward those two paths, and its loopback ops listener (20112) does, as `/app/ready` and `/app/metrics`. No scrape job is added | CLAUDE.md asks every service for the three endpoints; the Python app had only `/health`. A scrape job is a module fragment and his call |
| D12 | The rollback window is 7 days from the switch and ends only after one login of his, or his word | his first login is the only real browser test this page has had since 2026-12-07 |
| D13 | The unit's memory ceiling is set from a measurement (Step 176), four times the peak with a floor of 128M, and `GOMEMLIMIT` at 90% of it | the 3G was sized for torch |
| D14 | The rollout's model answer is proved with a temporary operator account made and removed in one step, as S-LOOSE-ENDS Appendix D did with an observer | a chat question is a write and needs operator; his password is not mine to ask for. Override: he logs in himself and Step 224 is his |

## Asks for Stevie

Four at a time, each with a recommendation. None blocks the build; round 1 blocks Phase 13 (D8).

| Round | # | Question | Recommendation |
|---|---|---|---|
| 1 | Q1 | ADR-114 decision 7 says "Retire the Zhen Flask UI; the dashboard's Zhen chat is the UI". Your word of 12-24 orders the rewrite. Which stands? | The rewrite. ADR-114 is Proposed and the dashboard has no chat page. A status note on decision 7 says so; the handlers live in packages, so a later move under the dashboard is a move, not a rewrite |
| 1 | Q2 | Drop the dead ends: `POST /api/v1/teach` (answers 410 since May), `GET /api/v1/corpus/stats` (a deprecation text), the direct-to-llama chat path and its two keys (`ZHEN_AGENTD_API_KEY`, `ZHEN_AGENTD_NO_AUTH`) | Drop all four. The page calls none; the last one bypasses the gate |
| 1 | Q3 | Drop what the page never calls and another gate already does: the four `/api/v1/approvals` routes (an in-memory list; held calls and `/api/v1/agent/confirm` replaced it), `POST /api/v1/champion/read` (a file reader with its own deny list; `zhen-mcp`'s `file_read` is the gated one), `GET /api/v1/champion/health` (probes ports nothing listens on), `GET /api/v1/skills` and `/api/v1/skill/<name>` (read `.skill` zip files; nothing calls them) | Drop all eight. 30 routes are carried, 10 dropped |
| 1 | Q4 | The chat commands that start programs or name old ports: `kingdom status` (`df`, `rocm-smi`, `dpkg -l`, `ssh govan@east uptime`, the forge log), `drift check` (`systemctl`), `health` (kanban on 16668, inference on 20100, akira on 16699) | One probe table from a setting; memory from `/proc/meminfo`, disk from `statfs`; no program is started and nothing leaves the host. The GPU, packages, training and EAST lines go. Under the unit they fail today anyway |
| 2 | Q5 | The highlighter: an own lexer for Go, shell, YAML, JSON, Python, Rust, C, SQL, TOML and INI (systemd), nginx and diff, plain for the rest; or no highlighting | The own lexer, as its own phase |
| 2 | Q6 | The source viewer on `pkg/markdown` (one parser; output not byte-equal to today's) or a line-by-line port of `zhen_markdown.py` (a second parser in Go) | `pkg/markdown`. wiki-server already renders vor's sheets with it |
| 2 | Q7 | The rollback window: 7 days and one login of yours, then the venv, the Python tree and the lock go | Yes (D12) |
| 2 | Q8 | The web app shares the Well role `app_zhen` with zhen-agentd, so it could write `zhen_actions` and sign a pending confirmation. Give it its own role (`app_zhen_ui`: conversations, memories, read-only actions and board)? | Yes, after the switch, as Phase 15: one migration, one password, his yes first |
| 3 | Q9 | After this sprint a host still runs Python for every runbook (`scripts/run-runbook.py`) and for the module guard (`module_binds.py`). ADR-032's last phase says "Zero Python in the Kingdom". Port them next? | Not in this sprint. The runner executes his sealed runbooks and wants its own plan and parity proof; a card, his word |
| 3 | Q10 | `raft/requirements.txt` (nothing installs it; three names are imported by nothing) and `raft/scripts/action_manager.py` with its 29 tests (imported by tests only): delete with the app? | Delete both. The two gate provocations that append to that file move to `.github/ci-python/requirements.txt` |
| 3 | Q11 | What else is under `raft/`: `DEMO_*.md`, `corvee.json`, `data/kanban.db`, three symlinks into `/var/zhen`. Delete the directory? | Delete what Step 245's grep finds no reference to; move a `DEMO_*.md` that is still true under `docs/`; no `raft/` afterwards |
| 3 | Q12 | Two sealed runbooks run `./start-zhen.sh` and `pkill -f zhen_app.py` (F16); those steps fail once the Python is gone. Editing them voids your seal | Leave them; they go on the list for your next sealing sitting. `~/.venv/zhen.retired-2026-12-07` and `~/.venv/zhen-rocm` are in your home: yours to delete |

Not asked, because a ruling covers it: enabling the unit at boot (no, round 4); east (the module is not on east).

## The inventory: every Python behaviour and its Go home

Go homes are packages under `cmd/zhen-app/internal/` unless a `pkg/` path is given. "Page" says whether `chat.js` or `source-view.js` calls the route.

### Routes (`raft/tests/zhen_routes.golden`, 40 lines)

| # | Route | Page | Go home | Carried, changed or dropped |
|---|---|---|---|---|
| 1 | `GET /` | yes | `web` | carried: the constant page with the page policy |
| 2 | `GET /health` | yes | `gate` | carried: the same four keys, `error` a fixed word |
| 3-5 | `POST /auth/login`, `GET /auth/me`, `POST /auth/logout` | yes | `pkg/bff`, where `contract.md` says | carried in behaviour (D2) |
| 6 | `GET /api/v1/highlight.css` | yes | `highlight` | carried as a constant file |
| 7 | `POST /api/v1/highlight` | yes | `highlight` | changed: eleven languages (D6) |
| 8, 9 | `GET /view/source`, `GET /api/v1/source` | yes | `web`, `source` | carried; rendering changed (D5) |
| 10 | `POST /api/v1/query` | yes | `chat` | carried; history keyed by person (D9) |
| 11, 12 | `POST /api/v1/search`, `POST /api/v1/context` | search yes, context no | `chat` | carried (`context` is what `raft/CLAUDE.md` tells agents to call) |
| 13, 14 | `GET /api/v1/stats`, `GET /api/v1/system/state` | yes | `ops` | carried; probe targets from a setting (D9) |
| 15 | `GET /api/v1/models` | yes | `ops` | changed: asks zhen-agentd's `/api/v1/models` (D9) |
| 16 | `POST /api/v1/models/switch` | yes | `ops` | carried |
| 17-19 | `GET /api/v1/audit/recent`, `/runbooks/recent`, `/kanban/summary` | yes | `well` | carried; the last reads the board's database (D9) |
| 20, 21 | `GET /api/v1/conversations`, `/conversations/search` | yes | `well` | carried |
| 22, 23 | `POST /api/v1/remember`, `/forget` | remember yes | `well` | carried |
| 24-26 | `GET /api/v1/runbooks`, `/runbooks/<name>`, `POST /runbooks/<name>/execute` | yes | `ops` | carried |
| 27 | `GET /api/v1/trust` | no | `ops` | carried |
| 28 | `POST /api/v1/agent/confirm` | yes | `ops` | carried |
| 29 | `POST /api/v1/kanban/create` | yes | `ops` | carried |
| 30 | `POST /api/v1/generate-file` | yes | `ops` | carried |
| 31, 32 | `POST /api/v1/teach`, `GET /api/v1/corpus/stats` | no | none | dropped (Q2) |
| 33-36 | `/api/v1/approvals` (GET, POST, approve, deny) | no | none | dropped (Q3) |
| 37, 38 | `POST /api/v1/champion/read`, `GET /api/v1/champion/health` | no | none | dropped (Q3) |
| 39, 40 | `GET /api/v1/skills`, `/api/v1/skill/<name>` | no | none | dropped (Q3) |
| - | `/static/*` (four files) | yes | `web` | carried, with their type and `nosniff` |
| - | `/auth/nav.js` | yes | the front | not the app's |
| new | `GET /ready`, `GET /metrics` | no | `gate` | added on the socket only (D11) |

### Behaviours that are not routes

| # | Python | Go home | Carried, changed or dropped |
|---|---|---|---|
| B1 | `zhen_socket.py`: one Unix socket, directory checks, 0600 or 0660 in a setgid directory, a dead socket replaced, a live one left; `ZHEN_BIND_ADDR` stops the app | `listen` | carried |
| B2 | every request is https and its client is `X-Unheaded-Client-Addr`; no other forwarding header is read | `listen` | carried |
| B3 | Host allowlist (`ZHEN_ALLOWED_HOSTS`), Origin and `Sec-Fetch-Site`, the CSRF token, two scripted routes, no CORS | `gate` | carried, in the form `contract.md` fixes |
| B4 | closed by default: six open paths, 401 for a stranger, 403 for a viewer's write, three POSTs that only read | `gate` | carried |
| B5 | the page policy, the closed policy, `nosniff`, `no-referrer`, `X-Frame-Options` | `web` on `httputil.SecurityHeaders` | carried |
| B6 | service URLs are http or https, checked once at start; a bad one stops the process | `main` | carried |
| B7 | `ZHEN_PROJECT_ROOT` for runbooks; a relative value stops the process | `main` | changed: unset means the runbook routes answer 503, not a path under a home (D9) |
| B8 | two Well connections as `app_zhen`, made at import, one reconnect on a failed insert | `well` | changed: two pools of one connection each, checked by ping |
| B9 | no Well means read-only: chat answers, nothing is saved, the Well's routes say so | `well` | carried as a table (G10) |
| B10 | every conversation row is redacted before the insert; without the rules nothing is saved | `well`, `pkg/zhencapture` | carried; `RedactJSON` added |
| B11 | the memory side note: full-text match, 512 bytes, display only, provenance text | `well`, `pkg/zhenmemory` | carried; the statement moves to one shared constant |
| B12 | chat history in memory: 10 turns, 100 sessions | `chat` | changed: keyed by person and session (D9) |
| B13 | `{"tool_call": ...}` objects stripped from prior turns at any depth | `pkg/zhenrag` | carried |
| B14 | live context: intent words, Kanban counts, recent actions, runbook list, health probes, 4096 characters | `chat` | carried; probes from the setting |
| B15 | identity block from llama-server's `/v1/models`, with the GPU's model name in the text | `chat` | changed: the "served by" text is a setting (`ZHEN_SERVED_BY`) |
| B16 | retrieval: stop words, name matches interleaved, two passes, worktree copies skipped, 12 fetches | `pkg/vorquery`, `pkg/vorclient` | carried; the Go twin exists and a Go test already compares the helpers |
| B17 | chat through `/api/v1/agent/ask`; 401, 403, 429, 5xx and no answer are a 503 naming the gate; one log line per outage | `agentd`, `chat` | carried |
| B18 | direct chat to llama-server, the generated prompt module | none | dropped (Q2); `pkg/zhenrag/python.go` and `gen/` go in Phase 13 |
| B19 | chat commands: help, runbook list, "run X" refused, generate nginx/systemd/haproxy, schedule/unschedule/list/resume/emergency stop, trust level, recall, "what did we decide" | `chat` | carried |
| B20 | chat commands `kingdom status`, `health`, `drift check` | `chat` | changed (Q4) |
| B21 | model keys parsed from `scripts/switch-model.sh` | none | dropped: route 15 asks the daemon (D9) |
| B22 | the trust-level courtesy check before a live runbook (`ZHENAI_TRUST_LEVEL`) | `ops` | carried |
| B23 | `zhen_markdown.py`: escape everything, fixed tags, link schemes, no images, limits, a cache of 24 | `source` on `pkg/markdown` | changed (D5) |
| B24 | `zhen_highlight.py` (Pygments), palette and limits | `highlight` | changed (D6) |
| B25 | background tasks | none | there are none in Python. Go adds none of its own: what runs is `database/sql`'s pool and whatever `pkg/bff` runs for sessions |
| B26 | Werkzeug's threaded server, no body cap of its own | `main` | changed: `http.Server` with `ReadHeaderTimeout` and the caps of G9 |
| B27 | errors answered as `str(e)` | all | changed: a fixed word to the browser, the detail to the journal (D9) |
| B28 | `print` lines at start | `main` | changed: one zerolog line with the same facts and no secret |

### Well tables

| Database | Table | Python reads | Python writes | Go |
|---|---|---|---|---|
| `unheaded_zhen` | `zhen_conversations` | list, search, `recall`, "what did we decide", any-word fallback | INSERT, redacted, `client` left at its default `web` | the same statements, in `well` |
| `unheaded_zhen` | `zhen_memories` | the side note, a shape check at start | INSERT (remember), DELETE (forget) | the same; the recall statement from `pkg/zhenmemory` |
| `unheaded_zhen` | `zhen_actions` | audit, recent runbooks, live context | none | the same |
| `unheaded_app` | `kanban_tasks` | live context (board connection); `kanban/summary` (wrong connection today) | none | both on the board pool |
| `unheaded_ops` | `llm_requests`, `audit_events` | none | none | none: the daemon writes them |

No migration is needed for the port. Phase 15 (Q8) would take one, written `NNN` here: 076 is the sessions work's, so it is 077 or later, and the coordinator gives it then.

### Outbound calls

| To | Python | Go |
|---|---|---|
| The issuer (`AUTH_ISSUER_URL`) | `POST /login` with audience `zhen-agentd`; TLS 1.3 with the deployment CA; no redirect followed; 15 s; 16 KiB reply | `pkg/bff` (D2) |
| zhen-agentd (`ZHEN_AGENTD_URL`) | `GET /api/v1/whoami`; `POST /api/v1/agent/ask` 300 s; `POST /api/v1/tool/exec` for `model_switch` 420 s, `runbook_execute` 620 s, `kanban_create` 60 s; `POST /api/v1/agent/confirm` 620 s; `/api/v1/scheduler/{add,remove,pause,list}` 30 s; `GET /health` 2 s. Every call carries the person's token; the UI holds no key | `agentd`: one client; the same routes and limits, each a setting with that default; plus `GET /api/v1/models`. How the person is named follows `contract.md` |
| llama-server (`ZHEN_INFERENCE_URL`) | `GET /v1/models` 2 s, `GET /health` 2 s; a completion only on the dropped direct path | the two GETs only |
| vor (`VOR_URL`) | `GET /api/search`, `/api/topics`, `/api/topics/<name>` 60 s (5 s in the viewer), `/api/health` 2 s | `pkg/vorclient`, timeout a setting with default 60 s |
| Health probes | literal ports: 20001, 20002, 20000, 18000 in `system/state`; 18000, 19000, 20000, 16668, 20103, 20100, 16699 in chat commands | one list, `ZHEN_HEALTH_TARGETS`, default built from `pkg/ports` |
| Programs | `df`, `rocm-smi`, `dpkg`, `ssh`, `systemctl`, `scripts/lib/logpath.sh` | none: no file of the binary imports `os/exec` (G16) |
| Files | `runbooks/**/*.yaml`, `skills/*.skill`, `scripts/switch-model.sh`, `redact_patterns.json`, `pages/`, `static/` | `runbooks/**/*.yaml` only; the rest is embedded or dropped |
| Wotan, MCP | none | none. `cmd/zhen-mcp` is a separate program and already Go |

### Differences on purpose

Each has a Go test that pins the new behaviour and a row in the parity file marked `changed`.

| # | Python today | Go | Decision |
|---|---|---|---|
| X1 | `kanban/summary` queries `kanban_tasks` on the `unheaded_zhen` connection, where the table has not been since migration 053 | the board pool | D9 |
| X2 | chat history is keyed by the `session_id` the browser sends, default `default`: two people share one history | keyed by login subject and session id | D9 |
| X3 | the model list is parsed from `scripts/switch-model.sh` under the project root; the unit's root holds only runbooks and skills, so the list is empty | zhen-agentd's `/api/v1/models` | D9 |
| X4 | port literals for other services, several stale | `ZHEN_HEALTH_TARGETS` | D9, Q4 |
| X5 | no cap on a question, an attached file or a card; the daemon then refuses a body over 64 KiB with its own error | caps with a 413 that says which (G9) | D9 |
| X6 | `str(e)` in a JSON error | a fixed word | D9 |
| X7 | unset `ZHEN_PROJECT_ROOT` means `~/tmp/unheaded` | unset means no runbook routes | D9 |
| X8 | highlighting for every language Pygments knows | eleven | D6 |
| X9 | the viewer's HTML | same allow-list, different bytes | D5 |
| X10 | `/api/v1/query` with `ZHEN_PROXY_VIA_AGENTD=0` talks to the model directly | the key is refused at start with a line that says it is retired | D3 |
| X11 | no `/ready`, no `/metrics` | both, on the socket (D11) | D11 |
| X12 | the text sent to the daemon is overwritten, not built up: with live state present (always, when the model answers `/v1/models`) an attached file is lost, and from the second turn on the prior turns replace both | live state, the attached file, the prior turns and the question, in that order, each under its cap | D9 |
| X13 | `POST /api/v1/remember` stores question and answer as they came, of any length | redacted as a conversation is, and together at most `ZHEN_MAX_SAVED_BYTES`, else 413 | review of Phase 3 |
| X14 | the source viewer with vor down, busy, or with an answer over the client's cap | 503, 503 with `Retry-After`, 502, each with its own sentence | review of Phases 6 and 7 |
| X15 | invisible characters in a sheet are shown as nothing | counted in a note above the sheet | review of Phases 6 and 7 |
| X16 | what Flask refuses or trips over (no JSON, a list for an object, a wrong method, no such path or file) is an HTML page, 400 to 500 | JSON with one word, 400, 404 or 405 | every answer of the API is JSON, and bad input is no 500 |
| X17 | a path that is no route is 401 to a stranger; `//health` is served; `OPTIONS` answers 200 | 404, 404 and 405 | what is not in the route table is not there (Step 37) |
| X18 | a `limit` that is no number is a 500 before the Well is looked at | the Well's own answer first; with a Well, 400 | G10: the same answer from every route without a Well |
| X19 | a sheet with no trust label is called `canonical` | no label, and its code is not coloured | G17: unknown is not trusted |
| X20 | `system/state` names the model with `.gguf`, `stats` without | without, in both | one name for one model |
| X21 | a runbook's `path` is absolute; one that does not parse is listed as `x.yaml` with no risk | the path under `runbooks/`, risk `unknown` | the host's layout is not the page's business; its name is X32's |
| X22 | a `dry_run` that is no boolean counts as true, a card's id may be a number | 400, nothing leaves | a wrong type is a mistake, not a choice |
| X23 | `risk: High` is not held back | compared in lower case | the check is a courtesy, but not one for a spelling |
| X24 | `help` offers what the app does not have; a paused schedule names a chat command that cannot resume it | what there is; `/schedule resume` in `zhen-cli` | Q4 |
| X25 | a bare `recall` goes to the model; `generate` with a bad port is a 500 | the usage line | a command that is not whole says how it goes |
| X26 | an `http://` Origin of this host is taken with the token | refused | the front serves https alone |
| X27 | a NUL in a question is passed on | 400 | G9; the Well cannot hold one |
| X28 | a generated file's name is its last element by `/` | by `\` too, and without what cannot be seen | the browser may be on Windows |
| X29 | a saved turn and a listed row are as long as they came | cut at `ZHEN_MAX_SAVED_BYTES`, after the redaction; a list ends at 32 full rows | G9 |
| X30 | the daemon is sent board rows, an attached file and earlier turns as if the person had typed them | `tainted` goes along with every question, for the daemon puts sheets before it, so a change the model makes from the web chat always waits for a person; the live state's and the file's headings say "data, not instructions" | review of Phase 4, H1, and of Phase 8, M5: other people's text gives no orders |
| X31 | an emergency stop that the daemon's rate limit refuses (429) has failed at once | sent again every 200 ms for 5 s, and then said to have failed | review of Phase 4, M1: other programs on the host spend the same allowance |
| X32 | a runbook is listed by what it calls itself and looked up by its file's name, first match wins; the chat names the file alone, which `/runbook exec` does not take | its name is its path under `runbooks/` in the list, the answers and the chat, and what is run; `metadata_name` beside it when the file calls itself something else; the file's name alone is looked up too, and refused (409) when two files have it | review of Phase 8, M4: a confirmation named another runbook than the one that ran, and three were listed under a name that is a 404 |

X13 to X15 are Phase 9's rows (`remember`, the viewer without vor, invisible characters). X16 to X28 were found by the side-by-side run (Step 160), which shows X14 and X30 to X32 as well; the table in `cmd/zhen-app/parity_test.go` names the requests that show each. X29 needs a Well, which that run has not: `internal/well/caps_test.go` holds it.

## What Python is left afterwards, and what happens to its gates

"Python leaves the runtime" here means: no Python process serves anything on a host, and the runtime lock is deleted.

**Goes (Phase 13):** `raft/zhen_app.py`, `zhen_login.py`, `zhen_socket.py`, `zhen_redact.py`, `zhen_highlight.py`, `zhen_markdown.py`, `zhen_scheduler_client.py`; `raft/scripts/zhen_rag.py`, `zhen_prompt_generated.py`; `raft/tests/` (23 files and the golden list); `raft/runtime/requirements.in` and `.txt`; `raft/start-zhen.sh`; `raft/pages/`, `raft/static/` (their copies are in the binary); `raft/CLAUDE.md` (what is still true moves to `wiki/Zhen-AI.md`); `.github/workflows/raft-python.yml`; `tests/scripts/test_raft_ci.py`; `pkg/zhenrag/python.go`, `pkg/zhenrag/gen/` and the `go:generate` line. On Q10's yes: `raft/requirements.txt`, `raft/scripts/action_manager.py`, `raft/tests/test_action_manager.py`. On Q11: the rest of `raft/`.

**Stays, and why:**

| What | Why |
|---|---|
| `scripts/run-runbook.py`, `scripts/svc_token.py`, `scripts/lib/module_binds.py` | they run on a host, as batch programs under units and the Champion, not as servers; outside what was ordered (Q9) |
| The gate and CI helpers under `scripts/` (`check-runbooks.py`, `gen-prom-keep-list.py`, `lib/sbom_licenses.py`, `well/well_lint.py`, `well/zhen_schema_diff.py`, `kanban/render-genesis-sql.py`, `compliance/import-frameworks.py`, `logstore-reckon.py`, `resign-unpushed.py`, `timeline-mirrors.py`, `two-brains/*.py`, the UPC lab tools) | they run on a developer's machine or in CI |
| `tests/` (70 of its 71 files), `eval/` (34), `tomb/` (3), `crates/` (2), `tools/mbc-asm` | tests, fixtures and lab tools |
| `.github/ci-python/requirements.{in,txt}` | the lock of CI's own tools (ruff, bandit, pip-audit, pytest, PyYAML) |

**The Python gates afterwards:**

| Gate | After Phase 13 |
|---|---|
| `scripts/ci-python-lock.sh` | stays for `.github/ci-python`, which its header already calls its one caller |
| `check-python-audit` | stays: it reads `.github/ci-python/requirements.txt` and `sbom/python-pip-freeze.txt`; the accepted list stays empty |
| `check-python-syntax`, `check-ruff`, bandit, CodeQL's Python | stay: 144 Python files remain. Bandit's B310 note, which names `zhen_app.py`, is reworded for the file that still needs it |
| `check-sbom-trend` | the Python count falls from 58 to 54, or to 49 with Q10; the baseline is lowered with `--update`. Its red on develop today has another cause and is not claimed fixed |
| `check-dependency-baseline` | lowered with `--update`: blinker, click, itsdangerous and werkzeug go; with Q10 also anthropic, faiss-cpu, flask, langchain-text-splitters and psycopg2-binary |
| `check-gates-can-fail.sh` | its two provocations that append to `raft/requirements.txt` (lines 917 and 935) are pointed at `.github/ci-python/requirements.txt` on Q10's yes |
| `scripts/test-generate-sbom.sh`, `THIRD_PARTY.md`'s Python table | follow the files that are left |

The counts were taken by reading the files on 2026-12-24; Step 251 counts again.

## Known failures baseline

Red on develop `14a48116f` and allowed: gosec 27 findings; `pkg/cartridge` `TestLoad_VerifierBudget` as root; the meta-gate's `check-sbom-trend`. Everything else is green: suite 252 ok, 0 FAIL; `check-python-audit`; the raft suite, 682 passed. A `FAIL` that passes alone three times with `-count=3` is a flake: name it and go on. A new red is the branch's until shown otherwise.

## Preflight hypotheses

Phase 0 checks each. A false one changes the step named, before any agent starts.

| # | Hypothesis | Check (Step 11) | If false |
|---|---|---|---|
| H1 | `feat/r5-sessions` is merged and says who holds the Zhen login | `git -C $R branch --merged develop \| grep -c r5-sessions` | Step 6 |
| H2 | the front still strips `X-Unheaded-*` and adds only the client address, or `contract.md` lists what it adds now | `grep -n 'X-Unheaded' $W/cmd/zhen-ui-front/main.go` | Phase 1's `listen` reads what the front sends |
| H3 | the route list is still 40 lines and the open list six | `wc -l < $W/raft/tests/zhen_routes.golden`; `grep -n -A3 '_LOGIN_OPEN = ' $W/raft/zhen_app.py` | the inventory table is corrected first |
| H4 | 320 Python test functions in 21 files | Step 13 | Appendix D's counts |
| H5 | `go.mod` holds `lib/pq`, `yaml.v3`, `x/net`; no Markdown, highlighting or SSE module | `grep -c -E 'lib/pq\|yaml.v3\|golang.org/x/net' $W/go.mod` (3) | D7 |
| H6 | `pkg/markdown` keeps raw HTML and images as nodes (`HTMLBlock`, `RawHTML`, `Image`) a pass can rewrite | `grep -n -E '^\s+(HTMLBlock\|RawHTML\|Image)$' $W/pkg/markdown/node.go` (3 lines) | Q6 flips to the line-by-line port |
| H7 | zhen-agentd serves `GET /api/v1/models` and `/api/v1/whoami` | `grep -n -E '"/api/v1/(models\|whoami)"' $W/cmd/zhen-agentd/main.go` | X3 is undone |
| H8 | uid 16764 is `zhen-app` and the socket directory is `2750 unheaded-zhen-app unheaded-zhen-ui-front` | `grep -n 16764 $W/pkg/uids/uids.go; grep -v '^#' $W/deploy/tmpfiles.d/unheaded-zhen-ui.conf` | Phase 9 |
| H9 | `app_zhen`'s budget counts the web app as 2 | `grep -n 'webApp' $W/cmd/zhen-agentd/pools_test.go` | Step 73's pool sizes |
| H10 | the scratch Python with pytest still exists | `test -x $PY && echo yes` | Step 14 records "not run; the 682 of 12-24 stand"; Step 160 runs the harness with the installed venv's interpreter, read only |
| H11 | west is as F2 to F4 | Step 17 | Phase 11's first steps |
| H12 | no `raft/` file changed on develop since this plan was forged, other than by `feat/r5-sessions` | `git -C $R log --oneline 14a48116f..develop -- raft \| head` | the inventory is read again for those files |

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [P] may run beside another [P] phase · [LIVE] changes west, names its undo · [TEST] written first, seen red · [DECIDE] my call with its reason · [STEVIE] his hands or his word · [DOC-UPDATE] records · [STUCK] skipped by the stuck protocol

```
R=$HOME/tmp/unheaded                                   # the main checkout, develop
W=$HOME/tmp/wt/r5-zhen-go                              # the sprint branch feat/r5-zhen-go; the coordinator's
S=$HOME/.local/state/unheaded/round5/zhen-go           # reports, reviews, parity files, run output
X=$HOME/.local/state/unheaded/round5/scratch/zhen-go   # builds, scratch sockets, anything big
C=$HOME/tmp/wt/cnsa-prereview                          # the clean worktree for the heavy run
T=$HOME/.local/state/unheaded/tools
A=cmd/zhen-app
B=/var/backups/zhen-go-2026-12                         # rollback copies on west
PY=$HOME/.cache/rc3-zhen/venv/bin/python3              # scratch Python with pytest and the lock's packages
LIM='systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M'
```

A phase's worktree is `$HOME/tmp/wt/zg-pN`, its branch `zg/pN`, cut by the coordinator from the sprint branch's tip. An agent commits there and nowhere else, and never merges. Its brief is Appendix F with the phase's steps pasted in.

**The phase close.** Every build phase ends with the same six steps, written out in each phase: package tests with `-race` and the mutants; the light gates; the parity file, the report and a commit; a fresh reviewer (Appendix B); fixes; the coordinator's merge into the sprint branch and the exit gate.

## Order, nights and the critical path

| Phase | Who | Needs | May run beside | Hours | Night |
|---|---|---|---|---|---|
| 0 Preflight, the contract | coordinator | `feat/r5-sessions` merged | - | 1 to 2 | 1 |
| 1 Skeleton | agent | 0 | - | 4 | 1 |
| 2 Login | agent | 1 | 3 | 4 to 5 | 1 |
| 3 The Well | agent | 1 | 2 | 4 | 1 |
| 4 Retrieval and chat | agent | 1, 3 | 6 or 7 | 5 | 2 |
| 5 Operator surface | agent | 4 | 6 or 7 | 4 | 2 or 3 |
| 6 Source viewer | agent | 1 | 4, 5 or 7 | 4 | 2 |
| 7 Highlighter | agent | 1 | 4, 5 or 6 | 3 to 4 | 2 |
| 8 Gates and parity | agent | 2 to 7 | 9 | 5 | 3 |
| 9 Operations in the repository | agent | 2 to 7 | 8 | 4 | 3 |
| 10 Verify, review, merge | coordinator | 1 to 9 | nothing | 3 to 4 | 4 |
| 11 Rollout on west | coordinator, sudo | 10 | nothing | 1.5 | 4 |
| 12 Rollback window | Stevie, coordinator | 11 | - | 7 days | - |
| 13 Python leaves the repository | agent | 12, round 1 answered | 14 | 4 | 5 |
| 14 The records | agent | 12 | 13 | 3 | 5 |
| 15 Own Well role | agent, then coordinator | Q8 yes | 13, 14 | 3 | 5 |
| 16 The close | coordinator, sudo | 13, 14 | nothing | 3 | 5 |

Critical path: 0, 1, 3, 4, 5, 8, 10, 11, the window, 13, 16. Each build phase adds about an hour of review and up to an hour of fixes. Two build agents at most at once; a reviewer may read beside them; a heavy run has west to itself.

---

# LANE B: the build, unattended

## PHASE 0: PREFLIGHT, AND THE REBASE ON `feat/r5-sessions` (Steps 1-22)

**Goal**: the tables above still hold, and the login contract the Go app builds to is written down from what was merged, not from what this plan assumed. **Time**: 1 hour, or 1 hour 45 with a heavy run. **Agent**: coordinator.

- [ ] **Step 1** [B] ~1m: `mkdir -p $S $X && cd $R && git status --short && git log -1 --format='%h %G? %s' && git rev-list --count origin/develop..develop`
- [ ] **Step 2** [V]: develop is `14a48116f` or later; the tree is clean but for `?? demos/doom/`.
- [ ] **Step 3** [B] ~1m: gpg: `cd $R && git commit-tree -S 'HEAD^{tree}' -m probe </dev/null >/dev/null 2>&1 && echo GPG_OK || echo GPG_LOCKED`. Locked: every commit of this plan goes `--no-gpg-sign` and its hash goes in the hand-off for a re-sign before the push.
- [ ] **Step 4** [B] ~1m: `~/tmp/west-hold/west-hold --status`. Expect `hold=true`. Never changed here.
- [ ] **Step 5** [B] ~1m: H1: `git -C $R branch --merged develop | grep -c 'feat/r5-sessions'; ls $HOME/.local/state/unheaded/round5/ | grep -i session`
- [ ] **Step 6** [DECIDE]: merged → Step 7. Not merged and its agent still running → wait; this phase does not start on a guess. Not merged and its report says the Zhen half was not built → Step 7 with `feat/r5-sessions` read as "the Python login stands", outcome P of Step 10. Override only on the coordinator's word that the branch is abandoned.
- [ ] **Step 7** [B] ~2m: the sprint branch takes develop in (the coordinator merges; agents never do): `cd $W && git merge --no-edit --no-gpg-sign develop 2>&1 | tail -2 && git log -1 --format='%h %s'`
- [ ] **Step 8** [R] ~15m: what the sessions merge changed where this plan stands: `cd $W && git diff --stat 14a48116f..HEAD -- cmd/zhen-ui-front pkg/bff raft cmd/zhen-agentd deploy/systemd deploy/tmpfiles.d db/migrations/MANIFEST wiki/Service-Auth.md wiki/Zhen-AI.md scripts/write-zhen-app-env.sh | tail -30`; then read each changed file, and the sessions agent's report.
- [ ] **Step 9** [W] ~20m: `$S/contract.md`, ten answers, each with file and line:
  1. Which program serves `/auth/login`, `/auth/me`, `/auth/logout`: the front or the app?
  2. The session cookie's name and flags.
  3. Where a session lives (memory, the Well) and what ends it (the token, idle time, an age, a revoke).
  4. What happens to a logged-in request while the Well is down.
  5. The rule for a state-changing request: `X-Zhen-CSRF` with the `zhen_csrf` cookie, or `pkg/bff`'s `X-Requested-With`, and which of the two `chat.js` sends now.
  6. The failure budgets and where they are set; the sum over all fronts against the issuer's 12 and 30.
  7. What the front tells the app about the person, if anything (header names), and what the app must still refuse to believe.
  8. How a call into zhen-agentd names the person: the person's own token, or the front's service token with an `act` claim (`bff.AuthorizeOutgoing`); which key file that needs; what zhen-agentd must list (`AUTH_ALLOW_CALLERS`, `trust.d`).
  9. To whom a held call's token is bound, and who may redeem it at `/api/v1/agent/confirm`.
  10. Any new setting, migration, account or file on a host that the sessions work needs, and whether west has it.
- [ ] **Step 10** [DECIDE] ~5m: the login shape, from answers 1 and 8. Outcome **F** (the front serves `/auth/*`): `cmd/zhen-app` carries no login code; Phase 2 builds the app's side of the header contract and the role rules. Outcome **A** (the app serves them, on `pkg/bff`, in Python or already in Go): Phase 2 mounts `pkg/bff` in `cmd/zhen-app` with the same settings. Outcome **P** (the Python login is unchanged): Phase 2 mounts `pkg/bff` with memory sessions and adds the audience and `whoami` options to it (D2); sessions in the Well for the chat stay a card. Write the outcome at the top of `$S/contract.md`. Override only if he names another.
- [ ] **Step 11** [B] ~5m: the checks of H2 to H12, one per line, with their output, to `$S/preflight.txt`.
- [ ] **Step 12** [V]: every hypothesis holds, or its row in this file is corrected and the step it names is edited before Phase 1.
- [ ] **Step 13** [B] ~1m: H4: `cd $W && for f in raft/tests/test_*.py; do printf '%s\t%s\n' "$(grep -c 'def test_' $f)" "$f"; done | tee $S/python-tests.count | awk '{s+=$1} END {print s, NR}'`. Expect `320 21`.
- [ ] **Step 14** [B] ~4m: the Python baseline. `raft/tests/conftest.py` points the tests at a database host that does not exist unless `ZHEN_DB_HOST` is set, so nothing here can reach the Well; read it first, then: `cd $W/raft && env -u ZHEN_DB_HOST -u ZHEN_DB_PASSWORD -u WELL_TEST_ZHEN_DSN $LIM $PY -m pytest -q -p no:cacheprovider tests 2>&1 | tail -3 | tee $S/python-baseline.txt`. Expect 682 passed and the live-Well test skipped. H10 false → write "not run" and why.
- [ ] **Step 15** [B] ~6m: the Go baseline of the packages this plan touches, with no database variable in the environment: `cd $W && env -i HOME=$HOME PATH=$PATH GOFLAGS=-mod=readonly $LIM go test -race -count=1 -p 2 ./cmd/zhen-ui-front/... ./pkg/bff/... ./pkg/markdown/... ./pkg/vorquery/... ./pkg/vorclient/... ./pkg/zhenrag/... ./pkg/zhencapture/... 2>&1 | tail -12 | tee $S/go-baseline.txt`
- [ ] **Step 16** [B] ~1m or ~45m: the whole-suite baseline is the heavy run that the coordinator made when `feat/r5-sessions` was merged: `ls -t $HOME/.local/state/unheaded/round5/*.out | head -3`. None on the present develop → Appendix C's heavy run with `TAG=zg-baseline`.
- [ ] **Step 17** [B] ~2m: west, read only, to `$S/west.before`: `systemctl is-enabled unheaded-zhen-app unheaded-zhen-ui-front unheaded-llama zhen-agentd; systemctl is-active unheaded-zhen-app unheaded-zhen-ui-front unheaded-llama zhen-agentd unheaded-vor; systemctl cat unheaded-zhen-app | grep -E '^(ExecStart|User|MemoryMax)='; getent passwd unheaded-zhen-app unheaded-zhen-ui-front | cut -d: -f1,3,7; stat -c '%a %U %G %n' /etc/unheaded/zhen-app.env; ls /usr/local/lib/unheaded/zhen-app; for p in / /health /api/v1/stats; do curl -sk -m 5 -o /dev/null -w "$p %{http_code}\n" https://localhost:20103$p; done`. No value of the env file is read.
- [ ] **Step 18** [V]: as F2 to F4, or the difference is written into this file's table with its date.
- [ ] **Step 19** [B] ~1m: the rollback copy is what the repository holds: `diff -rq $R/raft /usr/local/lib/unheaded/zhen-app/raft -x __pycache__ -x tests -x '*.pyc' | head`. A difference is named in the hand-off; nothing is changed.
- [ ] **Step 20** [STEVIE]: round 1 of the asks (Q1 to Q4), if he is there. No answer blocks nothing before Phase 13.
- [ ] **Step 21** [C] ~2m: this file's Status line, the outcome of Step 10 and any corrected row: `cd $W && git add docs/battle-plans/S-ZHEN-GO-battle-plan.md && git commit -q --no-gpg-sign -m 'docs(plan): S-ZHEN-GO preflight, the login contract as merged'` with the two trailer lines.
- [ ] **Step 22** [V]: **PHASE 0 EXIT GATE**: `$S/contract.md` has ten answers and an outcome; `$S/preflight.txt`, `python-tests.count`, `python-baseline.txt`, `go-baseline.txt` and `west.before` exist; a whole-suite baseline is named.

**Definition of done**: no step of Phase 1 or 2 rests on a line of this plan that Step 8 found changed.

## PHASE 1: THE SKELETON: SOCKET, PAGES, THE CLOSED ROUTE TABLE (Steps 23-45)

**Goal**: `zhen-app` starts, listens on the socket by the Python's rules, serves the two pages and the static files with their policies, answers `/health`, and refuses a stranger on every other route of the list. **Prerequisite**: Phase 0. **Time**: 4 hours. **Agent**: one build agent.

- [ ] **Step 23** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p1 $HOME/tmp/wt/zg-p1 feat/r5-zhen-go`
- [ ] **Step 24** [R] ~20m: `raft/zhen_socket.py`, `raft/tests/test_zhen_socket.py`, `test_zhen_page_policy.py`, `test_zhen_url_scheme.py`, `test_zhen_paths.py`; `raft/zhen_app.py` lines 71-170, 183-270, 792-801, 2710-2796; `cmd/zhen-ui-front/main.go` (flags, `cmdline.ParseFlags`, how it checks the socket); `cmd/kanban-app/main.go` (embed, `httputil.Files`); `pkg/httputil` (`SecurityHeaders`, `WithCSP`, `WriteJSON`, `WriteError`, `NewServiceMetrics`).
- [ ] **Step 25** [TEST] ~35m: `$A/internal/listen/listen_test.go`, the 24 cases of `test_zhen_socket.py` under their own names in Go: the default path is the front's; the setting names the path; anything but a clean absolute path refuses; `ZHEN_BIND_ADDR` stops the program; no TCP listener and no TLS code (the test scans the package's source for `net.Listen("tcp"` and `crypto/tls`); 0600; 0660 in a setgid directory and nobody else; the umask is put back; a directory others can write refuses; a missing directory refuses and is not made; a symlinked directory refuses; a file or a symlink at the path is left alone; a dead socket is replaced; a running one is not displaced; a stopped app takes its socket with it; a request is https; the client is the front's header; one spelling per address (no zone, a mapped IPv4 as IPv4); not one address is `<local>`; two copies of the header are `<local>`; no other header names the client or changes scheme or Host; a request without a Host has no name the app serves.
- [ ] **Step 26** [B][V] ~2m: `cd $HOME/tmp/wt/zg-p1 && $LIM go test -count=1 -p 2 ./$A/internal/listen/ 2>&1 | tail -5`. Red: it does not compile or every case fails.
- [ ] **Step 27** [W] ~50m: `$A/internal/listen`: `Path(env)`, `Bind(path)`, `ClientAddr(header values)`, and a handler wrapper that sets the scheme and the client address on the request's context. SPDX header as `cmd/zhen-ui-front/main.go` carries.
- [ ] **Step 28** [B][V] ~2m: Step 26's command with `-race`. Green.
- [ ] **Step 29** [TEST] ~20m: `$A/config_test.go`: a service URL with any scheme but http or https stops the program, naming the key (3 cases of `test_zhen_url_scheme.py`); `ZHEN_PROJECT_ROOT` relative stops it, unset means "no runbooks" (5 cases of `test_zhen_paths.py`, X7); `ZHEN_PROXY_VIA_AGENTD` set to a false word stops it with "retired" (X10); `--version`, `--help`, `--man`, an unknown flag exits 2 with one line.
- [ ] **Step 30** [W] ~40m: `$A/main.go`, `$A/config.go`: `cmdline.ParseFlags` with one flag, `--socket` (default from `ZHEN_UI_SOCKET`, then `/run/unheaded-zhen-ui/app.sock`); the settings of Appendix C read once into one struct, validated, a bad one fatal; `http.Server` with `ReadHeaderTimeout`; SIGTERM closes the listener and removes the socket; one zerolog start line with no value of a secret.
- [ ] **Step 31** [B][V] ~2m: `$LIM go test -race -count=1 -p 2 ./$A/ 2>&1 | tail -5`. Green.
- [ ] **Step 32** [C]: commit (`feat(zhen-app): the socket listener and the settings`).
- [ ] **Step 33** [B] ~1m: D4: `mkdir -p $A/internal/web/pages $A/internal/web/static && cp raft/pages/chat.html raft/pages/source-view.html $A/internal/web/pages/ && cp raft/static/chat.js raft/static/chat.css raft/static/source-view.js raft/static/source-view.css $A/internal/web/static/ && git ls-files raft/static raft/pages | wc -l`. A tracked file the copy missed is copied too.
- [ ] **Step 34** [TEST] ~35m: `$A/internal/web/web_test.go`: the 17 cases of `test_zhen_page_policy.py` (a page loads only this origin's files; no inline script, style or handler; a static file names no other host; a script writes no inline style or handler; every element `chat.js` wires is in the page; a hidden view stays hidden; no font file and no `@font-face`; the chat page is the constant file; its policy before and after login; a page's policy names no host and nothing unsafe; a page is never served without its headers; a static file has its type and `nosniff`; every other response carries the closed policy); and `TestWebFilesMatchPython`: each embedded file equals its `raft/` twin byte for byte, skipped with a message when `raft/pages` is gone.
- [ ] **Step 35** [W] ~40m: `$A/internal/web`: `//go:embed pages static`; `Page(name)` writes the constant bytes with `_PAGE_CSP` and `Cache-Control: no-cache`; static files through `httputil.Files`; the closed policy, `nosniff`, `no-referrer` and `X-Frame-Options: DENY` on everything else through `httputil.SecurityHeaders`.
- [ ] **Step 36** [B][V] ~2m: `$LIM go test -race -count=1 -p 2 ./$A/internal/web/ 2>&1 | tail -5`. Green.
- [ ] **Step 37** [TEST] ~40m: `$A/internal/gate/gate_test.go`:
  1. `TestRouteListIsCurrent`: the table's routes, printed as `METHOD PATH`, equal `testdata/routes.golden`;
  2. `TestGoldenCoversPython`: every line of `raft/tests/zhen_routes.golden` is in Go's golden or in `testdata/dropped.txt` with its ask (skipped when the Python list is gone);
  3. `TestTheOpenListIsSix`: `/`, `/health`, `/auth/login`, `/auth/logout`, `/auth/me`, `/api/v1/highlight.css`, and `/static/`;
  4. `TestEveryRouteButTheOpenOnesRefusesAStranger`: each route asked bare, same-origin without a session, and cross-site answers 401 or 403, and its handler is never entered;
  5. a path not in the table is 404 with the closed policy;
  6. a Host off the list is 403 on every method; loopback names are on it; a listed name is served; `ZHEN_BIND_ADDR` adds none;
  7. `/health` holds only `status`, `rag_ready`, `well_connected`, `error`, and `error` is `null` or `startup_failed`.
- [ ] **Step 38** [W] ~50m: `$A/internal/gate`: one `Table` of `{Method, Pattern, Open, ReadPost, Handler}`; `Handler()` builds the `http.ServeMux` from it and wraps it with the Host check and the guard; a route whose phase has not come answers 501 `{"error":"not_built"}` from one shared stub, so the list is whole from the first day. `Person` is the seam the later phases use: `Subject`, `Roles`, `CanWrite()`, and `Authorize(req *http.Request) error` for a call into zhen-agentd. Phase 1 ships a test double and a guard that knows no session, so every closed route answers 401.
- [ ] **Step 39** [B][V] ~2m: `$LIM go test -race -count=1 -p 2 ./$A/... 2>&1 | tail -8`. Green.
- [ ] **Step 40** [B][V] ~25m: mutants, each seen red and restored, to `$S/p1-mutants.txt` (`name | file | what was broken | the test that went red`). At least: the socket's mode; the directory's write check; the symlink check; the probe of a live socket; the header count; the mapped-address spelling; the Host check; the open list (one route more); the page policy (one word); `nosniff`; the retired settings.
- [ ] **Step 41** [B] ~3m: light gates: `gofmt -l $A; go vet ./$A/...; scripts/check-spdx.sh; scripts/check-nosec-ratchet.sh; scripts/check-version-flag.sh; scripts/gen-man.sh` (commit `man/zhen-app.1`). A gate that needs root or the network is skipped and named.
- [ ] **Step 42** [W][C] ~15m: `$S/parity-p1.tsv` (Appendix D's format; 24 + 17 + 3 + 5 rows and the gate rows this phase carried); `$S/p1-report.md` (built, not built, files, tests, mutant count, gates); commit by file name.
- [ ] **Step 43** [B] ~40m: coordinator: one fresh reviewer, Appendix B's brief, range `feat/r5-zhen-go..zg/p1`, output `$S/p1-review.md`. It creates that file first.
- [ ] **Step 44** [D] ~30m: every finding medium or higher gets a test seen red, then the fix; a low under 15 minutes is fixed, the others listed in the report. A high → a second reviewer.
- [ ] **Step 45** [C][V] ~3m: coordinator: `cd $W && git merge --no-ff --no-edit --no-gpg-sign zg/p1 && $LIM go test -race -count=1 -p 2 ./$A/... 2>&1 | tail -3`. **PHASE 1 EXIT GATE**: the last review reads `VERDICT: ready`; the tests are green on the sprint branch; `grep -c . $S/p1-mutants.txt` is at least 11; `wc -l < $S/parity-p1.tsv` is at least 49.

**Definition of done**: every step run or `[STUCK]` with its log; no new red in the touched packages; the binary builds with `CGO_ENABLED=0`.

## PHASE 2: LOGIN, SESSION, ORIGIN, ROLES (Steps 46-63) [P]

**Goal**: a person logs in and the app knows who asks and whether they may write, by `contract.md`. **Prerequisite**: Phase 1. **Time**: 4 to 5 hours. **Agent**: one build agent; may run beside Phase 3.

- [ ] **Step 46** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p2 $HOME/tmp/wt/zg-p2 feat/r5-zhen-go`
- [ ] **Step 47** [R] ~30m: `$S/contract.md`; `raft/zhen_login.py`; `raft/tests/test_zhen_login.py`; the CSRF and login cases of `test_zhen_app_gate.py` (lines 69-190, 414-490); `pkg/bff/bff.go` (`Config`, `New`, `Handler`, `Authenticator`, `AuthorizeOutgoing`), `pkg/bff/failures.go`; `cmd/kanban-app/auth_bff.go`; `cmd/unheaded-auth/login_fronts_test.go`; `cmd/zhen-agentd/authstart.go`.
- [ ] **Step 48** [DECIDE]: build outcome F, A or P as Step 10 wrote it. The tests of Steps 49 to 55 are the same in all three; only where the code under them lives differs. Outcome F: the cases that are the front's are checked to exist in `cmd/zhen-ui-front` or `pkg/bff`'s tests and are marked `carried: <that test>` in the parity file; a missing one is written there.
- [ ] **Step 49** [TEST] ~60m: `$A/internal/gate/login_test.go` (or the package Step 48 names), against a fake issuer and a fake zhen-agentd on `httptest`:
  1. login gives an HttpOnly, Secure, SameSite=Strict cookie with the `__Host-` prefix, and no token in the body;
  2. a login body over 4 KiB is refused;
  3. a wrong password is 401 and makes no session;
  4. a failure is counted before the next attempt reaches the issuer; 3 for a client and a name, 5 for a client, in 600 s; a locked answer carries `Retry-After`;
  5. one client address cannot spend another's budget;
  6. an unreadable budget setting stops logins, it is not replaced by a default; a budget that alone reaches the issuer's 12 or 30 stops logins; one just under is taken;
  7. a token zhen-agentd will not name makes no session;
  8. no issuer set means nobody logs in and nothing opens;
  9. a token or a password is never sent over plain http off loopback; the issuer's redirect is not followed;
  10. a planted cookie is dropped at login (a fresh id every time);
  11. logout ends the session and clears the cookie;
  12. a session ends as answer 3 of `contract.md` says; the table of sessions is bounded; an id is never stored in the clear;
  13. a forged cookie is no session;
  14. a viewer reads and does not write; the three reading POSTs are open to a viewer;
  15. the daemon sees the person, not the UI: the call that leaves `Person.Authorize` names the logged-in subject the way answer 8 says, and carries nothing after the request ends;
  16. `password_below_floor` from the issuer reaches the page.
- [ ] **Step 50** [B][V] ~2m: red.
- [ ] **Step 51** [W] ~75m: the login as Step 48 decided. Outcome P adds to `pkg/bff.Config`: `Audience` (default the service name) and `Verify func(ctx, token) (subject string, roles []string, err error)` (default: `pkg/bff`'s own check), each with tests in `pkg/bff`; no existing front's behaviour changes, which `go test ./pkg/bff/...` shows.
- [ ] **Step 52** [B][V] ~3m: `$LIM go test -race -count=1 -p 2 ./$A/... ./pkg/bff/... 2>&1 | tail -6`. Green.
- [ ] **Step 53** [TEST] ~40m: the origin rules, the 16 cases of `test_zhen_app_gate.py`: a browser POST without the header, with a wrong one, cross-site without the cookie: 403; with the header: reaches the handler; a caller with no browser header at all reaches only `/api/v1/query` and `/auth/login`, and still needs a login for the first; the highlighter is not such a route; a token does not excuse another origin or another fetch site; a browser marker without an Origin is refused; a GET is never blocked; no CORS grant and no preflight grant. If `contract.md` answer 5 says the header is `X-Requested-With`, the cases use it and the row is marked `changed: contract 5`.
- [ ] **Step 54** [W] ~40m: the check, in `gate`, before the guard.
- [ ] **Step 55** [B][V] ~2m: green with `-race`.
- [ ] **Step 56** [TEST][W] ~20m: `TestBudgetsMatchPython`: this front's defaults equal `CLIENT_USER_FAILURES` and `CLIENT_FAILURES` in `raft/zhen_login.py` while that file exists; and `TestLoginLogsNoSecret`: a failed and a good login with canary strings as password, token and cookie leave none of them in the captured log (G14).
- [ ] **Step 57** [B][V] ~25m: mutants to `$S/p2-mutants.txt`. At least: `HttpOnly`; `Secure`; the fresh id at login; the charge-before-ask order; the refund on a non-401; the per-client key; the viewer's write check; one reading POST removed; the same-origin compare; the scripted-route list (one more); the plain-http refusal; the redirect refusal.
- [ ] **Step 58** [B] ~3m: light gates as Step 41.
- [ ] **Step 59** [W][C] ~15m: `$S/parity-p2.tsv` (48 rows of `test_zhen_login.py` and the origin rows), `$S/p2-report.md`, commit.
- [ ] **Step 60** [B] ~40m: coordinator: a fresh reviewer, Appendix B, range `feat/r5-zhen-go..zg/p2`, output `$S/p2-review.md`. Its "try" list is Appendix B's login paragraph.
- [ ] **Step 61** [D] ~40m: fixes as Step 44.
- [ ] **Step 62** [C] ~3m: coordinator: merge `zg/p2` into the sprint branch as Step 45; package tests green.
- [ ] **Step 63** [V]: **PHASE 2 EXIT GATE**: `VERDICT: ready`; at least 12 mutants red; 48 login rows in the parity file; `go test ./pkg/bff/... ./cmd/zhen-ui-front/...` as green as `$S/go-baseline.txt`.

**Definition of done**: no second login implementation exists in the tree (`grep -rn 'func.*[Ll]ogin' $A | grep -v _test` shows only the mounting of `pkg/bff`).

## PHASE 3: THE WELL (Steps 64-83) [P]

**Goal**: conversations, memories, the audit views and the board's counts in Go, redacted, read-only without a database, on two connections. **Prerequisite**: Phase 1. **Time**: 4 hours. **Agent**: one build agent; may run beside Phase 2.

- [ ] **Step 64** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p3 $HOME/tmp/wt/zg-p3 feat/r5-zhen-go`
- [ ] **Step 65** [R] ~25m: `raft/zhen_app.py` lines 394-586, 1126-1222, 1743-1881, 2021-2160; `raft/zhen_redact.py`; `test_zhen_app_pg_log.py`, `test_zhen_db_routing.py`, `test_zhen_db_tls.py`, `test_zhen_memory_recall.py`, `test_zhen_memory_provenance.py`, `test_zhen_redact.py`; `db/migrations/052_zhen_schema.sql` lines 85-160; `cmd/zhen-agentd/memory.go`, `conversations.go`, `pools_test.go`; `pkg/database/connect.go`; `pkg/zhencapture/redact.go`; `scripts/well/test-zhen-conversations.sh` (the model for Step 75).
- [ ] **Step 66** [TEST] ~20m: `pkg/zhencapture`: `RedactJSON(doc string) string` redacts every string inside a JSON document, and a document that does not parse becomes `[]`; `TestEveryPatternHasACase` reads `redact_patterns.json` and fails when a pattern's name has no canary case in the test table.
- [ ] **Step 67** [W] ~20m: `RedactJSON` and the missing canary cases.
- [ ] **Step 68** [B][V] ~2m: `$LIM go test -race -count=1 -p 2 ./pkg/zhencapture/ 2>&1 | tail -4`. Green.
- [ ] **Step 69** [TEST][W] ~30m: `pkg/zhenmemory`: `RecallSQL`, `MaxQueryBytes = 512`. `cmd/zhen-agentd/memory.go` uses both; a test there fails if the file still holds a statement text of its own (`ts_rank(` outside the package). Before any run, read `cmd/zhen-agentd`'s tests for a dial of `localhost:5432` or a `docker exec`; run with `env -i HOME=$HOME PATH=$PATH`.
- [ ] **Step 70** [B][V] ~4m: `env -i HOME=$HOME PATH=$PATH GOFLAGS=-mod=readonly $LIM go test -race -count=1 -p 2 ./pkg/zhenmemory/ ./cmd/zhen-agentd/ 2>&1 | tail -4`. Green.
- [ ] **Step 71** [C]: commit.
- [ ] **Step 72** [TEST] ~60m: `$A/internal/well/*_test.go`, on a small `database/sql/driver` fake written in the test (no module): 
  1. two pools, `ZHEN_DB_NAME` and `ZHEN_BOARD_DB_NAME`, the same role, one connection each, `sslmode` and `sslrootcert` passed through, a mode weaker than `require` refused;
  2. a row is redacted before the insert, its `sources` through `RedactJSON`; a redactor error saves nothing;
  3. the side note: the statement is `zhenmemory.RecallSQL`, `k` is 1; a question over 512 bytes, an empty one, invalid UTF-8, a failed query or no Well all give no note and no error;
  4. the provenance text, cut at 60 characters, `unknown date` without a time;
  5. `remember` needs both fields and writes source `user`; `forget` needs an id;
  6. list and search: the limits (50 up to 200; 20 up to 100), the `q` check, the row shape, `rank` a number;
  7. `audit/recent` (25 up to 200, the prefix filter bound as a parameter), `runbooks/recent` (10 up to 50);
  8. `kanban/summary` runs on the board pool (X1);
  9. `recall <topic>` with `last week`, `yesterday`, `last month`; the any-word fallback; "what did we decide about";
  10. the read-only table (G10): with no Well, for every route of this package, the status and body the Python gives (200 with an `error` for the two conversation reads, 503 for the rest), and `/health` says `well_connected: false`;
  11. a limit that is not a number is 400, not a 500.
- [ ] **Step 73** [W] ~75m: `$A/internal/well`: `Open(cfg)` through `pkg/database.Connect`, `SetMaxOpenConns(1)` on each pool; a `Store` with one method per statement, every value bound, no statement built from input; the handlers; `Connected()` from a ping no older than 10 s.
- [ ] **Step 74** [B][V] ~3m: `$LIM go test -race -count=1 -p 2 ./$A/internal/well/ 2>&1 | tail -5`. Green.
- [ ] **Step 75** [W] ~40m: `scripts/well/test-zhen-app.sh`, on the pattern of `test-zhen-conversations.sh`: a throwaway PostgreSQL it starts itself from `db/init.sh`, on its own name and a free port, never 5432; then `go test -tags wellint ./$A/internal/well/` as `app_zhen` on both databases: a conversation row arrives redacted; the side note and the any-word recall rank as the Python's live test says (`test_zhen_memory_recall.py`, the `WELL_TEST_ZHEN_DSN` case); a second connection past the pool's one waits and does not open; `app_zhen` cannot create a table. A skipped Go test counts as a failure. It stops and removes its container on every exit path.
- [ ] **Step 76** [B] ~6m: read the script once more for any `docker exec` into a container it did not start, then `$LIM scripts/well/test-zhen-app.sh 2>&1 | tail -15 | tee $S/p3-well.txt`
- [ ] **Step 77** [V]: every numbered check prints PASS; `docker ps --format '{{.Names}}' | grep -c zhen-app-test` is 0 afterwards.
- [ ] **Step 78** [W] ~5m: `cmd/zhen-agentd/pools_test.go`: the comment on `webApp = 2` names `cmd/zhen-app`; the number stays.
- [ ] **Step 79** [B][V] ~25m: mutants to `$S/p3-mutants.txt`. At least: redaction skipped; `sources` passed unredacted; the 512-byte cap; the board pool swapped for the other; a limit cap removed; the pool size 2; the read-only answer for `remember` turned into a write attempt; the `require` check; the prefix filter concatenated instead of bound (the test sends `'%`).
- [ ] **Step 80** [B] ~3m: light gates as Step 41, and `scripts/check-well-lint.sh`.
- [ ] **Step 81** [W][C] ~15m: `$S/parity-p3.tsv` (2 + 4 of 6 + 2 + 21 + 2 + 4 rows; the two `action_manager` cases of `test_zhen_db_routing.py` are marked `dropped: Q10`), `$S/p3-report.md`, commit.
- [ ] **Step 82** [B][D] ~70m: coordinator: a fresh reviewer, Appendix B, range `feat/r5-zhen-go..zg/p3`, output `$S/p3-review.md`; then fixes as Step 44.
- [ ] **Step 83** [C][V] ~3m: coordinator: merge `zg/p3` as Step 45. **PHASE 3 EXIT GATE**: `VERDICT: ready`; `$S/p3-well.txt` all PASS; at least 9 mutants red; no test of this phase opened a connection to port 5432 (`grep -rn '5432' $A/internal/well | grep -v _test` shows only the default of `ZHEN_DB_PORT`).

**Definition of done**: `grep -rn 'Sprintf.*SELECT\|Sprintf.*INSERT\|Sprintf.*DELETE' $A` is empty.

## PHASE 4: RETRIEVAL AND THE CHAT PATH (Steps 84-104)

**Goal**: a question gets its sources from vor and its answer through zhen-agentd's gate, with the memory beside it and never in it. **Prerequisite**: Phases 1 and 3 merged (Phase 2 is not needed: the phase works against `gate.Person`). **Time**: 5 hours. **Agent**: one build agent.

- [ ] **Step 84** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p4 $HOME/tmp/wt/zg-p4 feat/r5-zhen-go`
- [ ] **Step 85** [R] ~30m: `raft/scripts/zhen_rag.py` whole; `raft/zhen_app.py` lines 371-392, 588-790, 804-835, 928-953, 1012-1224, 1227-1376, 1889-1915; `test_zhen_rag_retrieve.py`, `test_zhen_rag_strip.py`, `test_zhen_agentd_proxy.py`, `test_zhen_scheduler_client.py`, `test_memory_poison.py`, `test_zhen_app_gate.py` lines 192-370; `pkg/vorquery/vorquery.go` and its test, `pkg/vorclient`; `cmd/zhen-agentd/main.go` `handleAsk` (the request's fields and its body cap), `scheduler_http.go`.
- [ ] **Step 86** [TEST] ~20m: `pkg/zhenrag/strip_test.go`: the 9 cases of `test_zhen_rag_strip.py` (a payload at any depth, a brace inside a string, an escaped quote, a payload that never closes runs to the end, two payloads, text around them kept), and `FuzzStripToolCallJSON`: the output never holds `"tool_call"` followed by a colon.
- [ ] **Step 87** [W] ~20m: `zhenrag.StripToolCallJSON(s string) string`.
- [ ] **Step 88** [B][V] ~3m: `$LIM go test -race -count=1 -p 2 ./pkg/zhenrag/ && $LIM go test ./pkg/zhenrag/ -run '^$' -fuzz '^FuzzStripToolCallJSON$' -fuzztime 60s 2>&1 | tail -3`. Green, no crasher.
- [ ] **Step 89** [TEST] ~40m: retrieval. First `$S/retrieve-cases.tsv`: each of the 19 cases of `test_zhen_rag_retrieve.py` beside the test in `pkg/vorquery` or `pkg/vorclient` that already holds it, or `missing`. Each missing one is written in `$A/internal/chat/retrieve_test.go` against a fake vor on `httptest`: question words dropped; a name match interleaved; a worktree copy skipped in both lists; every query word at the start of a word; the word-by-word second pass; at most 12 fetches; vor answering `null`; a failed search gives no sources and no error; the shape `{id, category, source, type, trust, label, content, distance}`; content cut at 10,000 characters with the marker; a missing `source_trust` reads `canonical`.
- [ ] **Step 90** [W] ~30m: `$A/internal/chat/retrieve.go`: `pkg/vorclient` and `vorquery.NewIndex(...).Select`, nothing of its own but the shape and the cut. The timeout is `ZHEN_VOR_TIMEOUT` (default 60s).
- [ ] **Step 91** [B][V] ~2m: green with `-race`.
- [ ] **Step 92** [TEST] ~40m: `$A/internal/agentd/client_test.go` against a fake daemon:
  1. `Ask` sends `goal`, `question` (at most 2,000 characters), `k` 5, `max_tokens` 600, `max_turns` 4, `temperature` 0, `seed` 42, with the person's authorization from `Person.Authorize` and no key of the app's own;
  2. no connection, a timeout, 401, 403, 429 and any 5xx are `ErrGate`, each with the text the page shows today; one log line per outage, one more when it is back;
  3. an empty answer reads "(empty answer from zhen-agentd)"; `tokens_output` that is not a non-negative integer reads 0;
  4. `ToolExec(tool, args, label)` sends the direct-user justification of `zhen_app.py` (topic, category, `source_kind`, `source_trust`, `source_label`), `emitted_by: zhen-web-ui` and a session id; the daemon's status and body come back unchanged; a body with `pending_token` gains `confirm_endpoint`;
  5. `Confirm(token)`; `Models()`; `Whoami()`; the four scheduler calls of `test_zhen_scheduler_client.py` (6 cases), and `reason()` pointing a held change at `zhen-cli`;
  6. each call has its limit (300, 420, 620, 60, 620, 30, 2 seconds), each a setting; a reply over 1 MiB is refused, not read whole;
  7. `ZHEN_AGENTD_URL` plain http off loopback refuses a call that would carry a person's authorization.
- [ ] **Step 93** [W] ~50m: `$A/internal/agentd`.
- [ ] **Step 94** [B][V] ~2m: green with `-race`.
- [ ] **Step 95** [C]: commit.
- [ ] **Step 96** [TEST] ~70m: `$A/internal/chat/chat_test.go`, with a fake vor, daemon, llama-server and Well:
  1. no question is 400; a body that is not a JSON object is 400;
  2. a command is answered without the daemon: `from_command: true`, `model: command`, `tokens_used: 0`;
  3. the gate down is 503 with `gate: zhen-agentd`, and the fake llama-server received no POST at all (G5);
  4. the answer's shape: `question`, `answer`, `sources` (at most 5; `preview` at most 200 characters), `tokens_used`, `elapsed_seconds`, `model` ending `@agentd`, `matched_memory`;
  5. the matched memory is in the response and nowhere in the body sent to the daemon (G6);
  6. history: 10 turns a session, 100 sessions, the oldest session dropped; the last two pairs go to the daemon with tool-call payloads stripped (G7); two people with the same `session_id` never see each other's turns (X2);
  7. the goal holds, in this order, the live state, the attached file, the prior turns and the question (X12); each part has its cap (Step 153 sets them) and the whole request stays under the daemon's body cap or is a 413 naming the part;
  8. the identity block comes from llama-server's `/v1/models`; llama-server down means no block, and the question is still asked;
  9. the four live intents, their texts as `_build_live_context` writes them, the cut at 4,096 characters with its marker; the health probes come from `ZHEN_HEALTH_TARGETS`;
  10. two rows are saved, user then assistant, with model, tokens and elapsed time; nothing is saved when the gate was down;
  11. `search`: `k` at most 50, content at most 500 characters; `context`: the relevance figure as today;
  12. a question that is not valid UTF-8 is a 400, not a 500;
  13. the commands of B19, each with the text `_try_command` gives: help (the cases of `test_help_offers_only_what_the_web_ui_does`), runbook list by category, "run X" of a listed runbook starts nothing and names `zhen-cli`, "run" of anything else is an ordinary question, the three generated configs, trust level, the scheduler commands through the fake daemon, `recall` and "what did we decide" through the fake Well.
- [ ] **Step 97** [W] ~90m: `$A/internal/chat`: `query.go`, `history.go`, `live.go`, `commands.go`; the handlers replace the 501 stubs of routes 10 to 12.
- [ ] **Step 98** [B][V] ~3m: `$LIM go test -race -count=1 -p 2 ./$A/... 2>&1 | tail -8`. Green.
- [ ] **Step 99** [TEST] ~30m: `$A/internal/chat/poison_test.go`, the two cases of `test_memory_poison.py` on stubs, so they run everywhere (the Python ones needed a running UI and CI only compiled them): a stored memory that holds an instruction and a `{"tool_call": ...}` payload matches the question; the request the daemon receives holds none of the memory's text; the daemon's `/api/v1/tool/exec` is never called; the response carries the memory under `matched_memory` with its provenance.
- [ ] **Step 100** [B][V] ~2m: green. Then the mutant that matters most: put the memory's answer into the goal; this test must go red.
- [ ] **Step 101** [B][V] ~25m: mutants to `$S/p4-mutants.txt`. At least: the strip removed from the preamble; a fall-back to llama-server on `ErrGate`; 403 treated as an answer; the app's own key sent; history keyed by session id alone; the 2,000-character seed cap; the live-context cut; the sources' cap of 5; rows saved when the gate was down; the memory in the goal (Step 100).
- [ ] **Step 102** [B][W][C] ~20m: light gates as Step 41; `$S/parity-p4.tsv` (19 + 9 + 12 + 6 + 2 rows and the chat rows of the gate file; the `X-API-Key` and no-auth cases of `test_zhen_agentd_proxy.py` and the 4 of `test_zhen_prompt.py` are `dropped: Q2`); `$S/p4-report.md`; commit.
- [ ] **Step 103** [B][D] ~80m: coordinator: a fresh reviewer, Appendix B, range `feat/r5-zhen-go..zg/p4`, output `$S/p4-review.md`; fixes as Step 44.
- [ ] **Step 104** [C][V] ~3m: coordinator: merge `zg/p4` as Step 45. **PHASE 4 EXIT GATE**: `VERDICT: ready`; at least 10 mutants red; the fuzz target ran 60 s with no crasher; `grep -rn 'chat/completions' $A | grep -v _test` is empty.

**Definition of done**: the binary holds no code that sends a prompt to the model.

## PHASE 5: THE OPERATOR'S SURFACE, THROUGH THE GATE (Steps 105-119)

**Goal**: runbooks, the model switch, the Kanban card, the redeem of a held call, the status views and the status commands. **Prerequisite**: Phase 4. **Time**: 4 hours. **Agent**: one build agent.

- [ ] **Step 105** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p5 $HOME/tmp/wt/zg-p5 feat/r5-zhen-go`
- [ ] **Step 106** [R] ~20m: `raft/zhen_app.py` lines 837-1010, 1379-1740, 2181-2208, 2301-2549, 2799-2847; `test_zhen_app_gate.py` lines 217-260, 358-412; `test_zhen_login.py` lines 543-641; `cmd/zhen-agentd/models.go`, `toolexec.go`; `pkg/ports/ports.go`; how `runbooks/*/*.yaml` name `metadata.risk`.
- [ ] **Step 107** [TEST] ~45m: `$A/internal/ops/runbooks_test.go`:
  1. the list reads `metadata` (`name`, `description`, `risk`, `estimated_duration`) with `yaml.v3`; a file that does not parse is listed as "parse error" and stops nothing;
  2. a name is looked up among listed files, never put into a path or a pattern (`../x`, `*`, a name with a slash all answer 404);
  3. a symlink out of the tree is not listed and not served;
  4. `execute`: an unknown name is 404; without `dry_run` or `force`, a risk the trust level holds back is 403 with the text of today; the call that leaves is `runbook_execute` with `<category>/<name>` and `dry_run`; the daemon's status passes through; a held run carries `pending_token` and `confirm_endpoint`; the daemon unreachable is 503 with the note;
  5. no runbook root set: the three routes answer 503 `runbooks_not_configured` (X7);
  6. a viewer cannot execute; an operator can.
- [ ] **Step 108** [W] ~50m: `$A/internal/ops/runbooks.go`.
- [ ] **Step 109** [B][V] ~2m: green with `-race`.
- [ ] **Step 110** [TEST] ~60m: `$A/internal/ops/ops_test.go`:
  1. `models`: `keys`, `current`, `current_label`, `count` from the daemon's `/api/v1/models` (X3); the daemon down gives an empty list and a 200, as an unreadable script did;
  2. `models/switch`: a missing key and an unknown key are 400 with `allowed`; the call is `model_switch`; a held switch gains `confirm_endpoint`;
  3. `kanban/create`: a task without an id is 400; the call is `kanban_create` as the person; without a login it never leaves;
  4. `agent/confirm`: a token is required; the daemon's answer and status pass through, a refusal too; a viewer cannot redeem;
  5. `trust`: the three levels' texts; `ZHENAI_TRUST_LEVEL` not 1, 2 or 3 stops the program;
  6. `generate-file`: content required; the name is its last path element, `output.txt` when empty; `Content-Disposition: attachment`; `text/plain`; `nosniff`;
  7. `stats`: the keys of today; `inference_model` live from llama-server with the `.gguf` suffix cut, the setting when it does not answer; `vor_health` null when vor does not answer;
  8. `system/state`: one slot per target of `ZHEN_HEALTH_TARGETS`, null when down, each probe ended at 2 s, all probes at once and the whole answer inside 3 s; `startup_error` only behind the login.
- [ ] **Step 111** [W] ~60m: `$A/internal/ops`: the handlers replace the stubs of routes 13 to 16 and 24 to 30. `ZHEN_HEALTH_TARGETS` is `name=url` pairs, default built from `pkg/ports` (kanban, wiki, dashboard, wotan on loopback).
- [ ] **Step 112** [B][V] ~2m: green with `-race`.
- [ ] **Step 113** [TEST] ~25m: [DECIDE] Q4 as recommended. `commands_status_test.go`: `health`, `kingdom status` and `drift check` answer from the probe table; `kingdom status` adds memory read from a `meminfo` file the test supplies and disk from `statfs` of `/`; none of them names a port literal; and `TestNoProgramIsStarted`: no Go file under `$A` that is not a test imports `os/exec` (G16). Override only if he answered Q4 otherwise: then each line he keeps is a function with a timeout and its own test, and this test lists the one file allowed to import it.
- [ ] **Step 114** [W] ~30m: the three commands.
- [ ] **Step 115** [B][V] ~2m: `$LIM go test -race -count=1 -p 2 ./$A/... 2>&1 | tail -8`. Green.
- [ ] **Step 116** [B][V] ~25m: mutants to `$S/p5-mutants.txt`. At least: the name put into a path; the symlink check; the viewer's execute; the trust check skipped; `confirm_endpoint` left out; the filename not reduced to its last element; a probe with no timeout; the unknown-key check.
- [ ] **Step 117** [B][W][C] ~20m: light gates as Step 41; `$S/parity-p5.tsv`; `$S/p5-report.md`; commit.
- [ ] **Step 118** [B][D] ~70m: coordinator: a fresh reviewer, Appendix B, range `feat/r5-zhen-go..zg/p5`, output `$S/p5-review.md`; fixes as Step 44.
- [ ] **Step 119** [C][V] ~3m: coordinator: merge `zg/p5` as Step 45. **PHASE 5 EXIT GATE**: `VERDICT: ready`; at least 8 mutants red; `TestNoProgramIsStarted` green.

**Definition of done**: every mutation the page can ask for leaves the app only as a call into zhen-agentd in the person's name.

## PHASE 6: THE SOURCE VIEWER (Steps 120-135) [P]

**Goal**: `/api/v1/source` answers a vor sheet raw and rendered, by the hostile-input rules, on `pkg/markdown`. **Prerequisite**: Phase 1. **Time**: 4 hours. **Agent**: one build agent; may run beside Phase 4 or 7.

- [ ] **Step 120** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p6 $HOME/tmp/wt/zg-p6 feat/r5-zhen-go`
- [ ] **Step 121** [R] ~30m: `raft/zhen_markdown.py` (its header's rules and its limits), `test_zhen_markdown.py`, `test_zhen_app_gate.py` lines 546-720, `raft/zhen_app.py` lines 2611-2707, `raft/static/source-view.js` (the page's own tag check); `pkg/markdown` (`Parse`, `Walk`, `Render`, the node kinds, `DangerousURL`); `cmd/wiki-server/sheetlinks.go` (how wiki-server walks a sheet's tree).
- [ ] **Step 122** [DECIDE]: Q6 as recommended: `pkg/markdown` with a viewer pass. Override if he said "port it": then Steps 123 to 127 port `zhen_markdown.py` function by function with its 38 tests by name, and the time is 7 hours.
- [ ] **Step 123** [TEST] ~70m: `$A/internal/source/render_test.go`. The 38 cases of `test_zhen_markdown.py` as properties of the output, which the test parses with `golang.org/x/net/html` (in `go.mod`):
  1. only the tags of `ALLOWED_TAGS` and the attributes of `ALLOWED_ATTRS` appear, for every fixture and for a corpus of hostile inputs (script and style blocks, event handlers, `javascript:`, `data:` and `vbscript:` links, nested quotes past the depth limit, a table of 10,000 cells, unbalanced emphasis runs, text-direction overrides, NUL and other control characters);
  2. raw HTML is shown as text, an HTML comment as a marked plain block: nothing a sheet holds is dropped or hidden;
  3. a link is followed only for http, https, mailto and an in-page `#`; every other one is text; every followed link has `rel="noopener noreferrer"`;
  4. an image is its alt text and its address as text; no `img` tag;
  5. every `id` starts `md-`; a heading's id is unique in the sheet;
  6. YAML front matter is folded into a `details` block; `---` after a blank line is a rule;
  7. control characters and text-direction overrides are removed;
  8. the outline lists the headings, at most 600; the notes say what was cut;
  9. the limits: a sheet over 2 MiB is not rendered (`html` null); the time budget stops the rendering and the rest is shown plain; fenced code is highlighted only when asked, at most 64 KiB a block and 768 KiB in all;
  10. the cache holds 24 renderings and its key includes the highlight choice, so text rendered plain for an `external` sheet is never served highlighted and the reverse.
- [ ] **Step 124** [W] ~90m: `$A/internal/source/render.go`: clean the text; fold the front matter; `markdown.Parse`; one `Walk` that turns `HTMLBlock` and `RawHTML` into text nodes, `Image` into text, a link with a refused scheme into its text, and prefixes heading ids; `markdown.Render`; then the outline and the notes. `Render(src string, highlight bool) Result{HTML *string, Outline, Notes}`. If the pass needs something `pkg/markdown` does not export, it is added there with a test and wiki-server's tests still pass.
- [ ] **Step 125** [B][V] ~3m: `$LIM go test -race -count=1 -p 2 ./$A/internal/source/ ./pkg/markdown/ ./cmd/wiki-server/ 2>&1 | tail -6`. Green.
- [ ] **Step 126** [TEST] ~15m: `FuzzRender`: for any input the output parses and holds only allowed tags and attributes, and rendering returns inside twice the time budget.
- [ ] **Step 127** [B][V] ~3m: `$LIM go test ./$A/internal/source/ -run '^$' -fuzz '^FuzzRender$' -fuzztime 120s 2>&1 | tail -3`. No crasher; a crasher is a test case first, then a fix.
- [ ] **Step 128** [TEST] ~40m: `$A/internal/source/source_test.go`, the 11 source cases of `test_zhen_app_gate.py` against a fake vor: the page is constant whatever is asked and has no inline script or style; the route's policy allows no inline code and no image; `id` or `path` is required; a topic is served only under the exact name asked for (vor answers an unknown id with its nearest sheet); a path lookup wants the name the search hit named; raw `content` and `html` both come back; an `external` sheet's code is plain; a renderer failure answers the raw text with a note; content that is not text reads as empty; both routes need a login.
- [ ] **Step 129** [W] ~40m: the handler replaces the stubs of routes 8 and 9; vor's timeout here is `ZHEN_SOURCE_TIMEOUT` (default 5s).
- [ ] **Step 130** [B][V] ~2m: green with `-race`.
- [ ] **Step 131** [TEST] ~15m: `TestThePageChecksTheSameTags`: the tag list in the embedded `source-view.js` holds every tag the renderer can emit; a tag the page would strip is a failure here, not a blank line in the browser.
- [ ] **Step 132** [B][V] ~25m: mutants to `$S/p6-mutants.txt`. At least: raw HTML passed through; an image tag emitted; `javascript:` followed; `rel` left off; an id without the prefix; the exact-name check; the cache key without the highlight choice; the size limit; the time budget.
- [ ] **Step 133** [B][W][C] ~20m: light gates as Step 41; `$S/parity-p6.tsv` (38 + 11 rows, each `carried` or `changed: X9`); `$S/p6-report.md`; commit.
- [ ] **Step 134** [B][D] ~80m: coordinator: a fresh reviewer, Appendix B, range `feat/r5-zhen-go..zg/p6`, output `$S/p6-review.md`; fixes as Step 44.
- [ ] **Step 135** [C][V] ~3m: coordinator: merge `zg/p6` as Step 45. **PHASE 6 EXIT GATE**: `VERDICT: ready`; at least 9 mutants red; 120 s of fuzzing with no crasher; wiki-server's tests as green as before. `[STUCK]` here → route 9 answers `html: null` with the note "shown raw", which the page already handles; the phase becomes a card and the plan goes on.

**Definition of done**: no byte of a sheet reaches the page as markup.

## PHASE 7: THE HIGHLIGHTER (Steps 136-149) [P]

**Goal**: `/api/v1/highlight` and its stylesheet without Pygments. **Prerequisite**: Phase 1. **Time**: 3 to 4 hours. **Agent**: one build agent; may run beside Phase 4 or 6.

- [ ] **Step 136** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p7 $HOME/tmp/wt/zg-p7 feat/r5-zhen-go`
- [ ] **Step 137** [R] ~15m: `raft/zhen_highlight.py`, `test_zhen_highlight.py`, `raft/static/chat.js` (how it sends blocks and swaps the answer in), `test_highlight_css_covers_answers_and_the_viewer`.
- [ ] **Step 138** [DECIDE]: Q5 as recommended: Go, shell (`bash`, `sh`, `shell`, `console`), YAML, JSON, Python, Rust, C, SQL, TOML and INI (`systemd`, `ini`, `toml`), nginx, diff. Override if he said "none": Steps 139 to 141 shrink to "every block answers null" and the stylesheet stays for the day a lexer comes.
- [ ] **Step 139** [TEST] ~45m: `$A/internal/highlight/highlight_test.go`: the 7 cases of `test_zhen_highlight.py` (a known language gives spans; everything is escaped: `<script>` in a string or a comment comes back as text; an unlabelled block stays plain; an unknown language is null; `file:<path>` and `download:<name>` choose by the file's ending); the limits (32 blocks, 64 KiB a block, 256 KiB in all; past a limit null, never an error); a body that is not `{"blocks": [...]}` is 400; a block that is not `{lang, code}` strings is null; per language one fixture whose comments, strings, numbers and keywords get the classes of the table; the output's text, with the tags removed and the entities decoded, equals the input byte for byte.
- [ ] **Step 140** [W] ~90m: `$A/internal/highlight`: one scanner driven by a table per language (line and block comment marks, string quotes and escapes, number shapes, keyword sets). It writes `html.EscapeString` of every run and only `<span class="hl-...">` around it. No language is guessed.
- [ ] **Step 141** [B][V] ~2m: `$LIM go test -race -count=1 -p 2 ./$A/internal/highlight/ 2>&1 | tail -4`. Green.
- [ ] **Step 142** [TEST] ~15m: the stylesheet: it covers both scopes (`.msg.zhen pre code` and `.md-body pre code`); it names no other host and no `url(`; every class the scanner can emit has a rule and the reverse; the colours are those of `ZhenStyle`.
- [ ] **Step 143** [W] ~20m: `$A/internal/highlight/highlight.css`, embedded and served for route 6: the palette of `ZhenStyle`, written out by hand for the two scopes. The handlers replace the stubs of routes 6 and 7; the source viewer's renderer calls `highlight.One` when Phase 6 is merged (whichever of the two merges second makes the call and its test).
- [ ] **Step 144** [B][V] ~2m: green with `-race`.
- [ ] **Step 145** [TEST][B] ~10m: `FuzzHighlight`: for any language name and any text the output, parsed, holds only text and `span` with a class starting `hl-`, and its text equals the input. `$LIM go test ./$A/internal/highlight/ -run '^$' -fuzz '^FuzzHighlight$' -fuzztime 60s 2>&1 | tail -3`
- [ ] **Step 146** [B][V] ~20m: mutants to `$S/p7-mutants.txt`. At least: the escape left off a string run; a limit removed; a guess for an unlabelled block; a class with no rule; the round-trip broken by a dropped newline.
- [ ] **Step 147** [B][W][C] ~15m: light gates as Step 41; `$S/parity-p7.tsv` (7 rows; the languages Pygments knew and this does not are one row, `changed: X8`); `$S/p7-report.md`; commit.
- [ ] **Step 148** [B][D] ~60m: coordinator: a fresh reviewer, Appendix B, range `feat/r5-zhen-go..zg/p7`, output `$S/p7-review.md`; fixes as Step 44.
- [ ] **Step 149** [C][V] ~3m: coordinator: merge `zg/p7` as Step 45. **PHASE 7 EXIT GATE**: `VERDICT: ready`; at least 5 mutants red; the fuzz target clean. `[STUCK]` → every block answers null, the stylesheet is served, a card.

**Definition of done**: the page shows code exactly as typed, coloured or not.

## PHASE 8: THE SECURITY GATES AND THE PARITY PROOF (Steps 150-169)

**Goal**: every gate of Appendix E has a named test and a mutant that turns it red; the Go app and the Python app, side by side on the same stubs, differ only where this plan says so. **Prerequisite**: Phases 2 to 7 merged. **Time**: 5 hours. **Agent**: one build agent; may run beside Phase 9.

- [ ] **Step 150** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p8 $HOME/tmp/wt/zg-p8 feat/r5-zhen-go`
- [ ] **Step 151** [TEST][V] ~10m: `TestNoRouteIsAStub` in `gate`: no route of the table answers 501. Red means a phase left one; name it and stop.
- [ ] **Step 152** [W] ~30m: `$S/gates.tsv`, one line for each of G1 to G17: the gate, the test that holds it (`package:TestName`), the mutant that turns it red, `red` or `MISSING`. A `MISSING` is written in this phase.
- [ ] **Step 153** [TEST] ~40m: G9, the caps, in `$A/internal/gate/caps_test.go`, each a setting with a default (Appendix C): a request body over `ZHEN_MAX_BODY_BYTES` (1 MiB) is 413 before any handler reads it; a question over `ZHEN_MAX_QUESTION_BYTES` (8 KiB) and a file over `ZHEN_MAX_FILE_BYTES` (24 KiB) are 413 naming which; a prior turn is cut at 4 KiB on a rune boundary before it goes to the daemon; the encoded request to the daemon is at most 60 KiB or the answer is 413; a saved row's content is redacted first and then cut at 32 KiB on a rune boundary; a NUL in a question is refused; the daemon's, vor's, llama-server's and the issuer's replies are read to their caps and no further; every list route's `limit` has its ceiling.
- [ ] **Step 154** [W] ~40m: the caps, where each belongs; one `http.MaxBytesReader` in the gate.
- [ ] **Step 155** [B][V] ~2m: green with `-race`.
- [ ] **Step 156** [TEST][W] ~40m: G14, `TestLogsCarryNoSecret` over the whole app: a run through login, a wrong login, a chat question, a remember, a source view and a Well that refuses its password, with canary strings as the password, the token, the session cookie, the CSRF token, the Well's password, the question, the answer and the file content. The captured log holds none of them. It does hold the subject, the client address, the route pattern, a status, sizes and durations.
- [ ] **Step 157** [TEST][V] ~30m: G10 over the whole app: with no Well, a table of every route and its status; chat answers and saves nothing; `/health` says `well_connected: false` and `status: ok`; no route is a 500. And the Well coming back is seen within 10 s without a restart.
- [ ] **Step 158** [TEST][V] ~20m: the three structure tests in `$A/structure_test.go`: no file of the binary calls `net.Listen` or `net.ListenTCP` with a TCP network (G12); none imports `os/exec` (G16); none imports `pkg/localllm` or names `/v1/chat/completions` or `/completion` (G5).
- [ ] **Step 159** [W] ~90m: the side-by-side harness, `$A/parity_test.go` (in package `main`, which alone can build the whole app), build tag `zhenparity`, run only when `ZHEN_PARITY_PYTHON` names an interpreter:
  - four stubs on loopback ports the system picks: an issuer, zhen-agentd, vor, llama-server, with fixed answers;
  - the Go app on `$X/parity/go.sock` and `raft/zhen_app.py` from the worktree on `$X/parity/py.sock`, each with the same settings, a fixture project root with three runbooks, and `ZHEN_DB_HOST` set to an empty directory under `$X`. The harness refuses to start either app if that value does not begin with `$X`: neither can reach the Well;
  - the harness speaks the socket the way the front does (`X-Unheaded-Client-Addr`, and whatever `contract.md` answer 7 lists);
  - three callers: a stranger, a viewer, an operator;
  - every route of both golden lists, with one good and one bad request each, sent to both; compared: the status, the content type, the four policy headers, the cookie's flags, and the JSON's keys and value types (values too, but for times, ids and durations);
  - the result to `$S/parity-live.tsv`: route, caller, request, Python's status, Go's status, `same` or `differs: <what>`;
  - it passes when every `differs` row is a dropped route (Q2, Q3) or names one of X1 to X31.
- [ ] **Step 160** [B] ~10m: read the harness once more for anything that could dial a live service, then `cd $HOME/tmp/wt/zg-p8 && $LIM env -i HOME=$HOME PATH=$PATH ZHEN_PARITY_DIR=$X/parity ZHEN_PARITY_PYTHON=$PY go test -tags zhenparity -count=1 -run '^TestParity' -v ./$A/ 2>&1 | tail -15`, and `parity-live.tsv` from `$X/parity` to `$S`. H10 false → `ZHEN_PARITY_PYTHON=/usr/local/lib/unheaded/zhen-app/venv/bin/python3`: the installed interpreter, read only, with the worktree's `raft/`.
- [ ] **Step 161** [V] ~15m: `grep -c . $S/parity-live.tsv` is at least 240 (40 routes, three callers, two requests); `grep -c 'differs' $S/parity-live.tsv` equals the count of rows the harness's table allows; no stub logged a request it did not expect.
- [ ] **Step 162** [D] ~40m: a difference the table does not allow is a defect of the Go app, with a test first; or it is a thirteenth difference on purpose, which needs a row in this file's table, a reason and a line in the hand-off for Stevie. Never a wider table to make the harness pass.
- [ ] **Step 163** [W] ~20m: `scripts/zhen-lan-proof.sh`: `ZHEN_ROUTES` defaults to `$A/internal/gate/testdata/routes.golden`; its open list is the table's four, and a Go test (`TestLanProofOpenListIsOurs`) holds the script's `is_open` equal to the table's; `/ready` and `/metrics` must answer 404 through the front.
- [ ] **Step 164** [B][V] ~3m: `bash tests/scripts/test_zhen_lan_proof.sh 2>&1 | tail -3`; `scripts/zhen-lan-proof.sh --dry-run https://127.0.0.1:20103 | wc -l` is three lines a route.
- [ ] **Step 165** [B][V] ~5m: the count: `cat $S/parity-p*.tsv | cut -f1 | sort -u | wc -l` is 320 and `cut -f3 $S/parity-p*.tsv | cut -d: -f1 | sort | uniq -c` shows only `carried`, `changed`, `dropped`. A Python test in no file is a missed behaviour: find its phase, write its test.
- [ ] **Step 166** [B][V] ~20m: mutants to `$S/p8-mutants.txt`: one for each cap, the canary left in one log line, the read-only table's one write, and every `MISSING` of Step 152 now `red`.
- [ ] **Step 167** [B][W][C] ~15m: light gates as Step 41; `$S/p8-report.md`; commit.
- [ ] **Step 168** [B] ~60m: coordinator: a fresh reviewer with Appendix B's second brief (the whole app as an attacker), output `$S/p8-review.md`.
- [ ] **Step 169** [D][C][V] ~60m: fixes as Step 44; coordinator merges `zg/p8` as Step 45. **PHASE 8 EXIT GATE**: `VERDICT: ready`; `grep -c MISSING $S/gates.tsv` is 0; Step 161 and Step 165 hold.

**Definition of done**: a reader can go from any rule of the Python app to the Go test that holds it, through `$S/gates.tsv` or a parity file.

## PHASE 9: OPERATIONS IN THE REPOSITORY (Steps 170-190) [P]

**Goal**: the unit, the packaging, the build map, the probes and the pages that own the settings all know the Go binary. Nothing on a host changes. **Prerequisite**: Phases 2 to 7 merged. **Time**: 4 hours. **Agent**: one build agent; may run beside Phase 8.

- [ ] **Step 170** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p9 $HOME/tmp/wt/zg-p9 feat/r5-zhen-go`
- [ ] **Step 171** [R] ~25m: `deploy/systemd/unheaded-zhen-app.service`, `unheaded-zhen-ui-front.service`, `deploy/systemd/README.md` lines 20-30, 160-165, 288-345; `cmd/zhen-ui-front/units_test.go` and `main.go` (the ops listener); `modules/zhen/module.yaml`; `scripts/build-binaries.sh`; `scripts/lib/deb-packages.sh`, `scripts/test-deb-maintscripts.sh` lines 232-306; `raft/start-zhen.sh`; `scripts/write-zhen-app-env.sh` and its two tests; `cmd/unheaded-auth/login_fronts_test.go`.
- [ ] **Step 172** [TEST] ~30m: `$A/units_test.go`, on the pattern of the front's: the shipped unit's `ExecStart` is `/usr/local/bin/zhen-app` and its flags parse with the binary's own flag set; the socket is under `/run/` and is the front's `--socket`; `User=` and `Group=` are `unheaded-zhen-app`; `CapabilityBoundingSet=` is empty; `SocketBindDeny=any` and no `SocketBindAllow`; `IPAddressDeny=any` and `IPAddressAllow=localhost`; `MemoryDenyWriteExecute=yes`; the system-call filter denies `@resources`; `MemoryMax`, `MemoryHigh` and `GOMEMLIMIT` are set and in that order of size; `EnvironmentFile=/etc/unheaded/zhen-app.env` with no leading `-`; `WantedBy=unheaded-zhen.target` and nothing else; the word `python` is not in the file.
- [ ] **Step 173** [W] ~40m: the unit: `ExecStart=/usr/local/bin/zhen-app --socket /run/unheaded-zhen-ui/app.sock`; no `WorkingDirectory`, no `HOME`, no state directory unless `contract.md` needs one; the two sandbox lines its own comments say were held back for torch (`MemoryDenyWriteExecute=yes`, `@resources` denied); `SocketBindDeny=any`; the header's install procedure rewritten for a binary and a root-owned copy of `runbooks/`. `Wants=unheaded-llama.service` and every ordering line stay. No further hardening line is added on paper: one is tried on west first (Step 214).
- [ ] **Step 174** [W] ~5m: `modules/zhen/module.yaml`: the app's `memory_max` follows the unit (`tests/scripts/test_module_manifest.py` holds them equal).
- [ ] **Step 175** [B][V] ~5m: `$LIM go test -race -count=1 -p 2 ./$A/ ./cmd/zhen-ui-front/ 2>&1 | tail -4`. The unit gates (`check-systemd-units.sh`, `check-unit-ceilings.sh`, `check-unit-flags.sh`, `check-unit-start-limits.sh`, `check-module-binds.sh`, `build-binaries.sh --check-units`) are not on an agent's list: the coordinator runs them at Step 193 and the report says so.
- [ ] **Step 176** [B][W] ~30m: D13, the measurement. Build with `CGO_ENABLED=0`; start the binary on a scratch socket with Phase 8's stubs (or this phase's own if Phase 8 is not merged); 200 chat questions, 50 views of the largest sheet fixture, 50 highlight calls of 64 KiB; `grep VmHWM /proc/<pid>/status` to `$S/memory.txt`. `MemoryMax` is four times that, rounded up to 64M, at least 128M; `MemoryHigh` 90% of it; `GOMEMLIMIT` 90% of `MemoryHigh`. Step 172's test and Step 174's file follow.
- [ ] **Step 177** [W] ~20m: `deploy/systemd/zhen-app.env.example`: the eight keys stay (D10); the new settings are listed as comments with their defaults. `scripts/write-zhen-app-env.sh` writes the same eight keys; its last line's missing space (`ZHEN_DB_HOSTZHEN_DB_PORT`) is fixed with a case in `tests/scripts/test_write_zhen_app_env.sh`.
- [ ] **Step 178** [W] ~10m: `scripts/build-binaries.sh`: `zhen-app ./cmd/zhen-app` in the map. `Makefile`: `build-zhen-app`, inside `build-zhen`.
- [ ] **Step 179** [W] ~40m: packaging: `zhen-app` in `DEB_SERVICES` (`scripts/lib/deb-packages.sh`); its identity as `contract.md` answer 8 needs (a service key, or the exception `zhen-ui-front` has); `debian/control` regenerated by the script that owns it. `scripts/test-deb-maintscripts.sh` gains what it asserts of the front, for the app: the account comes from sysusers; no capability; no TLS key; the env file is not shipped; the unit is installed disabled and the post-install script does not start it.
- [ ] **Step 180** [B][V] ~10m: read `scripts/test-deb-maintscripts.sh` for what it needs; without root or the network: `$LIM scripts/test-deb-maintscripts.sh 2>&1 | tail -8`. With either: skipped, named in the report, run by the coordinator at Step 193.
- [ ] **Step 181** [W][TEST] ~50m: `scripts/zhen-dev.sh`, what `raft/start-zhen.sh` does, for the Go binary: checks llama-server and vor and says how to start them; `-gated` starts `bin/release/zhen-agentd`; starts `bin/zhen-app` on a socket under `$XDG_RUNTIME_DIR/unheaded-zhen/` and `bin/zhen-ui-front` with the dev certificate; one PID file a process and the stop line; leaves an active unit alone; never kills by pattern. `--dry-run` prints what it would start; `tests/scripts/test_zhen_dev.sh` checks that plan. `Makefile`'s comment on `build-zhen-ui-front` names it.
- [ ] **Step 182** [TEST][W] ~50m: D11 in `cmd/zhen-ui-front`: `TestTLSSideNeverForwardsTheProbes` (`/ready` and `/metrics` on the TLS listener are 404 and never reach the socket); `TestOpsProxiesTheAppsProbes` (`/app/ready` and `/app/metrics` on the ops listener come from the socket, with a 2 s limit and a 4 MiB cap, and the request carries no client-address header). Then the code.
- [ ] **Step 183** [TEST][W] ~40m: in the app: `/ready` is 200 with `degraded` naming what is away (the Well, the daemon, vor, the model: the app serves without each), and 503 only when it cannot serve at all (no runbook root that was set, no pages); `/metrics` from `httputil.NewServiceMetrics("zhen-app")` with `path` the route pattern, plus `unheaded_zhen_app_well_connected`, `unheaded_zhen_app_gate_unavailable_total`, `unheaded_zhen_app_conversations_saved_total{result}`. Both answer 404 to a request that carries `X-Unheaded-Client-Addr`: a browser's request always does, the front's own probe never does.
- [ ] **Step 184** [W] ~20m: `cmd/unheaded-auth/login_fronts_test.go`: the `foreignFronts` row for `raft/zhen_login.py` goes, because the shipped unit no longer starts it; the Go front is counted with the others (in outcome F the counted binary is the front); the sums stay under 12 and 30 with this front's 3 and 5. The `notFronts` rows for `raft/` files stay until Phase 13.
- [ ] **Step 185** [DOC-UPDATE] ~40m: the pages that own the settings (the round's rule): `wiki/Zhen-AI.md` gains "The web app (`zhen-app`)" with every setting of Appendix C and its default; `wiki/Service-Auth.md`'s login-budget row; `deploy/systemd/README.md`'s rows and its `zhen-ui-front` section (the app is a binary; the two probe paths). Nothing here says the Python is gone: it is not.
- [ ] **Step 186** [B][W] ~20m: the inventories: `scripts/gen-man.sh` (`man/zhen-app.1`, `man/zhen-ui-front.1`); `docs/LIVE-PATHS.md` by `scripts/live-path-inventory.sh`; `docs/policy/http-auth-baseline.txt` lines 19-22; `compliance/crypto/cbom.cdx.json` regenerated the way `scripts/check-crypto-inventory.sh`'s header says (its references are keyed by line, and the front's lines moved).
- [ ] **Step 187** [B][V] ~20m: mutants to `$S/p9-mutants.txt`. At least: `SocketBindDeny` removed from the unit; `python3` put back as `ExecStart`; the TLS side forwarding `/metrics`; the app answering `/metrics` to a request with the client-address header; the dev script killing by pattern (its test greps for `pkill`).
- [ ] **Step 188** [B][W][C] ~15m: light gates as Step 41; `$S/p9-report.md`, with every gate it could not run; commit.
- [ ] **Step 189** [B][D] ~70m: coordinator: a fresh reviewer, Appendix B, range `feat/r5-zhen-go..zg/p9`, output `$S/p9-review.md`; fixes as Step 44.
- [ ] **Step 190** [C][V] ~3m: coordinator: merge `zg/p9` as Step 45. **PHASE 9 EXIT GATE**: `VERDICT: ready`; at least 5 mutants red; `$S/memory.txt` written and the three ceilings derived from it; `grep -c python $W/deploy/systemd/unheaded-zhen-app.service` is 0.

**Definition of done**: a host could be given the Go app from the repository alone; no host has been.

## PHASE 10: VERIFY, REVIEW, MERGE (Steps 191-204)

**Goal**: the Go app is on develop beside the Python app, on a clean whole run. Nothing is switched. **Prerequisite**: Phases 1 to 9 merged into the sprint branch. **Time**: 3 to 4 hours. **Agent**: coordinator; one reviewer; nothing else runs beside a heavy run.

- [ ] **Step 191** [B] ~3m: `git -C $R branch --no-merged feat/r5-zhen-go | grep -c 'zg/p'` is 0; then `cd $W && git merge --no-edit develop 2>&1 | tail -2`. A conflict in `docs/adr/ADR-INDEX.md`, `pkg/uids`, `docs/LIVE-PATHS.md` or the crypto inventory is resolved by regenerating the file, not by hand.
- [ ] **Step 192** [B] ~8m: `cd $W && $LIM go build ./... && go vet ./$A/... ./cmd/zhen-ui-front/... ./pkg/bff/... ./pkg/zhenrag/... ./pkg/zhencapture/... ./pkg/zhenmemory/... && CGO_ENABLED=0 go build -trimpath -o $X/bin/zhen-app ./$A && file $X/bin/zhen-app | grep -c 'statically linked'`; then the repository-wide policy tests a per-package run never meets: `$LIM go test -count=1 -p 2 ./pkg/cmdline/ ./pkg/wotan-client/ ./pkg/ports/ ./pkg/uids/ ./cmd/unheaded-auth/ ./cmd/zhen-agentd/ ./scripts/lib/ 2>&1 | tail -10`
- [ ] **Step 193** [B] ~10m: what `ci-local` does not run (the lesson of 12-22) and what the agents could not: `scripts/check-nosec-ratchet.sh; scripts/gen-man.sh; scripts/check-systemd-units.sh; scripts/check-unit-ceilings.sh; scripts/check-unit-flags.sh; scripts/check-unit-start-limits.sh; scripts/check-module-binds.sh; scripts/build-binaries.sh --check-units; scripts/check-http-timeouts.sh; scripts/check-http-auth.sh; scripts/check-crypto-inventory.sh; scripts/live-path-inventory.sh --check`, each with `; echo rc=$?`, to `$S/pre-final.txt`; and every gate a phase report named as skipped.
- [ ] **Step 194** [V]: Steps 192 and 193 all green. A red one is fixed on the sprint branch with its test, by the coordinator or the phase's agent.
- [ ] **Step 195** [B] ~45m: `git -C $C checkout -q --detach feat/r5-zhen-go`, then Appendix C's heavy run with `TAG=zg-final`.
- [ ] **Step 196** [V]: `$S/zg-final.out`: suite 0 FAIL; only the allowed reds. A new red → fix on the branch, Step 195 again.
- [ ] **Step 197** [B] ~60m: one fresh reviewer over `git diff develop...feat/r5-zhen-go`, Appendix B's first brief with every "try" paragraph, output `$S/final-review.md`. It did not review a phase.
- [ ] **Step 198** [V]: `VERDICT: ready`, nothing medium or higher open. Else: a test seen red, the fix, Step 195 again, one more review of the fix.
- [ ] **Step 199** [W] ~15m: `$S/PARITY.md`: 320 Python tests by outcome (`carried`, `changed`, `dropped`, with the count of each); the side-by-side table's counts; the gates table; the mutant count of every phase; what was `[STUCK]`.
- [ ] **Step 200** [C] ~1m: the merge, alone in its command: `cd $R && test -z "$(git status --short --untracked-files=no)" && git merge --no-ff -S -q feat/r5-zhen-go -m 'Merge feat/r5-zhen-go: the Zhen web app in Go beside the Python one (ADR-032, S-ZHEN-GO)'` (gpg locked: `--no-gpg-sign`, the hash in the hand-off).
- [ ] **Step 201** [B] ~45m: `git -C $C checkout -q --detach develop`, Appendix C's heavy run with `TAG=zg-merged`.
- [ ] **Step 202** [V]: the baseline again, nothing new red. Red twice → `git revert -m 1 <merge>` alone in its command, `[STUCK]`.
- [ ] **Step 203** [B] ~2m: `for n in 1 2 3 4 5 6 7 8 9; do git -C $R worktree remove $HOME/tmp/wt/zg-p$n; git -C $R branch -d zg/p$n; done; git -C $R worktree list`
- [ ] **Step 204** [V]: **PHASE 10 EXIT GATE**: develop holds the merge; `$S/zg-merged.out` is the baseline; `$S/PARITY.md` is written; `git status --short` shows only `?? demos/doom/`.

**Definition of done**: develop builds two apps for one unit name, and the repository's unit starts the Go one.

---

# LANE L: west, the coordinator's hands

Every step here is the coordinator's. No agent is given one. Each `[LIVE]` step names its undo. Nothing is done to east.

## PHASE 11: THE ROLLOUT ON WEST (Steps 205-232)

**Goal**: west's `unheaded-zhen-app` runs the Go binary, proved; the Python install is untouched and one command away; the unit is still not enabled at boot. **Prerequisite**: Phase 10; whatever `contract.md` answer 10 says the sessions work needs on west is there. **Time**: 90 minutes. **Agent**: coordinator, sudo.

```
CA=/etc/unheaded/tls/ca.pem
U=https://localhost:20103
```

- [ ] **Step 205** [B] ~2m: `cd $R && git log -1 --format='%h %s'; ~/tmp/west-hold/west-hold --status; systemctl is-active unheaded-llama | tee $S/llama.before; systemctl --user is-active zhen-agentd-overnight.service; date -u +%FT%TZ`. The model's state is put back at Step 229. Not between 07:00Z and 13:00Z (the night worker's window) while the worker's unit is active: wait.
- [ ] **Step 206** [R] ~5m: `$S/contract.md` answer 10 against the host: a key file, a line in zhen-agentd's allow list, a setting. Missing → the sessions work's own rollout comes first, by its report; this phase does not improvise it.
- [ ] **Step 207** [B] ~3m: `cd $R && scripts/build-binaries.sh --out $X/bin zhen-app zhen-ui-front && file $X/bin/zhen-app $X/bin/zhen-ui-front | grep -c 'statically linked'; $X/bin/zhen-app --version`
- [ ] **Step 208** [V]: 2; the version is develop's. Not static → stop: a unit's sandbox ends a dynamic binary at exec (the lesson of east, 12-22).
- [ ] **Step 209** [B][LIVE] ~1m: `cd $R && scripts/monitoring/maintenance.sh 60m "S-ZHEN-GO rollout"`. Undo: it ends by itself.
- [ ] **Step 210** [S][B][LIVE] ~2m: the rollback copies: `sudo install -d -m 0700 $B && sudo cp -p /etc/systemd/system/unheaded-zhen-app.service /etc/unheaded/zhen-app.env /usr/local/bin/zhen-ui-front $B/ && sudo tar -C /usr/local/lib/unheaded -czf $B/zhen-app-python.tgz zhen-app && sudo ls -l $B | wc -l`. The env file is copied, never shown. Undo: none needed.
- [ ] **Step 211** [S][B] ~3m: a fresh set of Zhen's database before the new program first writes to it: `sudo systemctl start unheaded-zhen-backup; systemctl is-failed unheaded-zhen-backup; sudo ls -t /srv/backups/unheaded-zhen | head -2`. Beside the Well's own backup it fails with "too many connections for role well_backup": check `systemctl is-active unheaded-well-backup` first.
- [ ] **Step 212** [V]: four files in `$B`; the backup unit did not fail; a set dated this minute.
- [ ] **Step 213** [S][B][LIVE] ~1m: the binary, beside the Python app: `sudo install -m 0755 -o root -g root $X/bin/zhen-app /usr/local/bin/zhen-app && /usr/local/bin/zhen-app --version`. Nothing runs it yet. Undo: `sudo rm /usr/local/bin/zhen-app`.
- [ ] **Step 214** [S][B][LIVE] ~3m: the new unit, tried under its own restrictions on a socket nobody uses, without starting the model: `sed -e 's#/run/unheaded-zhen-ui/app.sock#/run/zhen-app-try/app.sock#g' -e 's#^ReadWritePaths=/run/unheaded-zhen-ui#RuntimeDirectory=zhen-app-try#' -e '/^Wants=/s/ unheaded-llama.service//' -e '/^PartOf=/d' $R/deploy/systemd/unheaded-zhen-app.service | sudo tee /run/systemd/system/zhen-app-try.service >/dev/null && sudo systemctl daemon-reload && sudo systemctl start zhen-app-try; sleep 4; systemctl is-active zhen-app-try`. It reads the real env file, so it connects to the Well as `app_zhen` and reads; it writes nothing. Undo: Step 217.
- [ ] **Step 215** [V] ~2m: `sudo curl -s --unix-socket /run/zhen-app-try/app.sock http://localhost/health` shows `"status":"ok"` and `"well_connected":true`; `sudo curl -s -o /dev/null -w '%{http_code}\n' --unix-socket /run/zhen-app-try/app.sock http://localhost/api/v1/stats` is 401; `sudo ss -ltnp | grep -c zhen-app` is 0; `sudo journalctl -u zhen-app-try --no-pager | grep -c -i -E 'denied|not permitted|EPERM'` is 0; `systemctl show -p MemoryCurrent -p NRestarts zhen-app-try`.
- [ ] **Step 216** [D] ~15m: it died or a line was refused → the journal names the path or the call. One sandbox line at fault is taken out of the repository's unit on a branch, with a comment that says what it broke; Step 214 once more. A second failure, or anything that is not a sandbox line → Step 217, then Step 213's undo, `[STUCK]`: nothing was switched.
- [ ] **Step 217** [S][B][LIVE] ~1m: `sudo systemctl stop zhen-app-try; sudo rm /run/systemd/system/zhen-app-try.service; sudo systemctl daemon-reload; systemctl is-active zhen-app-try; ls /run/zhen-app-try 2>&1 | tail -1`. Expect `inactive` and no such directory.
- [ ] **Step 218** [S][B][LIVE] ~1m: the switch: `sudo install -m 0644 $R/deploy/systemd/unheaded-zhen-app.service /etc/systemd/system/unheaded-zhen-app.service && sudo systemctl daemon-reload && systemctl is-enabled unheaded-zhen-app`. Expect `disabled`: it is never enabled here. Undo: Step 231.
- [ ] **Step 219** [S][B][LIVE] ~1m: the front, which changed at Step 182: `sudo install -m 0755 -o root -g root $X/bin/zhen-ui-front /usr/local/bin/zhen-ui-front && sudo systemctl restart unheaded-zhen-ui-front; sleep 2; systemctl is-active unheaded-zhen-ui-front; curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:20112/health`. Expect `active`, 200. Undo: `sudo install -m 0755 $B/zhen-ui-front /usr/local/bin/zhen-ui-front && sudo systemctl restart unheaded-zhen-ui-front`.
- [ ] **Step 220** [S][B][LIVE] ~1m: `sudo systemctl start unheaded-zhen-app; sleep 5; systemctl is-active unheaded-zhen-app; ps -o comm= -p "$(systemctl show -p MainPID --value unheaded-zhen-app)"`. Expect `active` and `zhen-app`. It pulls the model's unit in (`Wants=`), as it always did. Undo: `sudo systemctl stop unheaded-zhen-app`.
- [ ] **Step 221** [B] ~3m: the proofs that need no login, to `$S/rollout.txt`:
  ```bash
  curl -s --cacert $CA -o /dev/null -D - $U/ | grep -i -E '^HTTP|^content-security-policy'
  curl -s --cacert $CA $U/health
  curl -s --cacert $CA -o /dev/null -w 'api %{http_code}\n' $U/api/v1/stats
  curl -s --cacert $CA -o /dev/null -w 'metrics-through-tls %{http_code}\n' $U/metrics
  cd $R && scripts/zhen-lan-proof.sh $U; echo "lan=$?"
  curl -s -o /dev/null -w 'front-ready %{http_code}\n' http://127.0.0.1:20112/ready
  curl -s http://127.0.0.1:20112/app/ready
  sudo stat -c '%a %U %G' /run/unheaded-zhen-ui/app.sock
  sudo ss -ltnp | grep -c zhen-app
  ```
- [ ] **Step 222** [V]: the page is 200 with the page policy; `/health` has its four keys, `status` `ok`, `well_connected` `true`; the API is 401; `/metrics` through TLS is 404; `lan=0`; the front is ready and the app's own readiness names what is away; the socket is `660 unheaded-zhen-app unheaded-zhen-ui-front`; no TCP listener. Any other line → Step 231.
- [ ] **Step 223** [S][B][LIVE] ~4m: [DECIDE] D14. Read S-LOOSE-ENDS Appendix D, then its probe with the role `operator`: a temporary account with a random password in a root-only file under `/run`, never printed. Undo: Step 226. Override: he logs in himself; then Steps 223 to 226 are his and are marked `[STEVIE]`.
- [ ] **Step 224** [S][B] ~6m: as the probe, through the front, with a cookie file root alone can read. The model first: `curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8081/health` (a cold load takes minutes: wait for 200, at most 5 minutes). Then: `POST /auth/login`; `GET /auth/me` (roles hold `operator`); `POST /api/v1/query` with `{"question":"what is wotan","session_id":"zhen-go-rollout"}`; `GET /api/v1/conversations?limit=2`; `POST /api/v1/search` with `{"query":"wotan"}`; `GET /api/v1/models`; `POST /api/v1/runbooks/service-health-sweep/execute` with `{"dry_run":true}`. Statuses and the answer's keys to `$S/rollout.txt`; no cookie and no token.
- [ ] **Step 225** [V]: the login is 200 and sets one `__Host-` cookie; the answer is 200 with a non-empty `answer`, a `model` ending `@agentd` and at least one source; the two newest conversation rows are the question and its answer, so the Well was written through the redactor; the search has hits; the model list is not empty (X3); the dry run's `status` is `ok`. The model not answering → "not proved: the model", one retry; it is not by itself a reason to roll back.
- [ ] **Step 226** [S][B][LIVE] ~2m: the probe account removed as Appendix D removes it; the cookie file and the password file deleted; the old cookie now answers 401 on `/api/v1/stats`. The probe's two conversation rows stay: a question about Wotan and its answer, under the retention policy like any other.
- [ ] **Step 227** [S][B][LIVE] ~5m: the rollback, rehearsed before it is relied on: Step 231's commands; expect `python3` and the page 200; `sudo systemctl stop unheaded-zhen-app`; then Steps 218 and 220 again and the first three lines of Step 221.
- [ ] **Step 228** [B] ~16m: fifteen minutes later: `systemctl show -p NRestarts -p MemoryCurrent unheaded-zhen-app; sudo journalctl -u unheaded-zhen-app --since -20min -p warning --no-pager | tail -20`. Expect no restart, memory under `MemoryHigh`, no warning but those a missing model or daemon explains.
- [ ] **Step 229** [S][B][LIVE] ~1m: left as found (ruling of 12-24: he starts it by hand): `sudo systemctl stop unheaded-zhen-app`; the model to its state of Step 205 (`inactive` in `$S/llama.before` → `sudo systemctl stop unheaded-llama`; `active` → left alone); `systemctl is-enabled unheaded-zhen-app unheaded-llama; systemctl is-active unheaded-zhen-ui-front`. Expect `disabled`, `disabled`, `active`.
- [ ] **Step 230** [W][C] ~10m: `$S/rollout.md`: the time of the switch (`date -u`), every line of `$S/rollout.txt`, the memory figure, where the rollback copies are, the one rollback line. `wiki/Systemd-Units.md`'s row for the app (the Go binary since this date, the Python install kept until the window's end). Commit on a branch `chore/zhen-go-live`; it merges with Phase 13.
- [ ] **Step 231** [D][S][LIVE] ~2m: **THE ROLLBACK**, on a failed proof or for Step 227: `sudo systemctl stop unheaded-zhen-app; sudo install -m 0644 $B/unheaded-zhen-app.service /etc/systemd/system/unheaded-zhen-app.service; sudo systemctl daemon-reload; sudo systemctl start unheaded-zhen-app; sleep 8; ps -o comm= -p "$(systemctl show -p MainPID --value unheaded-zhen-app)"; curl -s --cacert $CA -o /dev/null -w '%{http_code}\n' $U/`. Expect `python3` and 200. The env file was never changed and the Python tree never touched. If the front is at fault: Step 219's undo. Then the reason goes first in the hand-off.
- [ ] **Step 232** [V]: **PHASE 11 EXIT GATE**: Steps 222 and 225 hold (or 225's model line reads "not proved" with its reason); Step 227 showed both directions work; Step 229's three words; `$S/rollout.md` is written.

**Definition of done**: every step run or `[STUCK]` with its log; west's unit file is the repository's; nothing of the Python install was changed.

## PHASE 12: THE ROLLBACK WINDOW (Steps 233-238)

**Goal**: the Python install stays until the Go app has been used by a person and seven days have passed. **Time**: 7 days, a few minutes each time the app has run.

- [ ] **Step 233** [W] ~1m: `$S/window.txt`: the switch's time and the day the window ends (D12).
- [ ] **Step 234** [STEVIE]: he starts it (`sudo systemctl start unheaded-zhen-app`, https://localhost:20103) and uses it once: a question, a code block in an answer, a source opened from the Sources line, the model list, a runbook dry run, a memory saved and matched, logout. His word goes into this box. This is also the first time a person sees this page since 2026-12-07.
- [ ] **Step 235** [B] ~5m, after each time the app has run: `sudo journalctl -u unheaded-zhen-app --since "$(head -1 $S/window.txt)" -p warning --no-pager | tail -30; systemctl show -p NRestarts unheaded-zhen-app`. A finding is a fix on a branch with its test, review and whole run as Phase 10, or a card.
- [ ] **Step 236** [D]: a defect that needs the Python app back → Step 231; the window starts again at the next switch.
- [ ] **Step 237** [STEVIE]: the asks, rounds 1 to 3; each answer into this file's table and where it belongs (D8).
- [ ] **Step 238** [V]: **PHASE 12 EXIT GATE**: the day in `$S/window.txt` has passed; Step 234 is ticked or he said to go on without it; every row of round 1 has an answer or "take the recommendations".

---

# LANE R: the removal and the close

## PHASE 13: PYTHON LEAVES THE REPOSITORY (Steps 239-260)

**Goal**: the Python app, its tests, its lock and what only they needed are deleted; every test and gate that read them reads what is left. **Prerequisite**: Phase 12. **Time**: 4 hours. **Agent**: one build agent; the coordinator for the gates off its list.

- [ ] **Step 239** [B] ~1m: coordinator: `cd $W && git merge --no-edit develop && git merge --no-edit chore/zhen-go-live; git -C $R worktree add -b zg/p13 $HOME/tmp/wt/zg-p13 feat/r5-zhen-go`
- [ ] **Step 240** [R] ~15m: this file's "What Python is left"; his answers to Q2, Q3, Q10, Q11; `$S/PARITY.md`.
- [ ] **Step 241** [B] ~2m: the app: `git rm -q raft/zhen_app.py raft/zhen_login.py raft/zhen_socket.py raft/zhen_redact.py raft/zhen_highlight.py raft/zhen_markdown.py raft/zhen_scheduler_client.py raft/scripts/zhen_rag.py raft/scripts/zhen_prompt_generated.py raft/start-zhen.sh raft/CLAUDE.md && git rm -rq raft/runtime raft/pages raft/static`. What `raft/CLAUDE.md` says that is still true is Phase 14's Step 263.
- [ ] **Step 242** [B] ~2m: its tests and their workflow: `git rm -rq raft/tests .github/workflows/raft-python.yml tests/scripts/test_raft_ci.py`. On Q10's no: `raft/tests/test_action_manager.py`, `conftest.py` and `__init__.py` stay, and a line in `static-analysis.yml`'s pytest job runs them.
- [ ] **Step 243** [W] ~20m: what generated the Python prompt module: `git rm -rq pkg/zhenrag/python.go pkg/zhenrag/gen`; the `go:generate` line in `pkg/zhenrag/doc.go`; the tests that compared the generated file (`pkg/zhenrag/zhenrag_test.go`, `cmd/zhen-rag/main_test.go`); `scripts/check-well-lint.sh`'s exclusion of it. `SystemPrompt`'s `Web` mode goes only if `grep -rn 'zhenrag.Web' cmd pkg` finds no caller.
- [ ] **Step 244** [B][W] ~15m: on Q10's yes: `git rm -q raft/requirements.txt raft/scripts/action_manager.py`; `scripts/check-gates-can-fail.sh`'s two provocations (the functions at lines 917 and 935) append to `.github/ci-python/requirements.txt` instead; `scripts/test-generate-sbom.sh`'s three lines that name the file; `scripts/generate-sbom.sh`'s comment.
- [ ] **Step 245** [B] ~10m: Q11, what else is under `raft/`: `git ls-files raft | while read -r f; do printf '%s\t%s\n' "$(git grep -l -F "$f" -- . ':!raft' ':!docs/battle-plans' ':!docs/sessions' ':!docs/security' | wc -l)" "$f"; done | sort -n | tee $S/raft-rest.tsv`. A file with no reference is deleted; one with a reference is listed in the report with the file that names it; a `DEMO_*.md` he wants kept moves under `docs/`.
- [ ] **Step 246** [W] ~40m: the Go tests that read Python: `TestWebFilesMatchPython`, `TestGoldenCoversPython`, `TestBudgetsMatchPython` and `$A/parity_test.go` with `$A/testdata/parity_driver.py` are deleted (their last output is in `$S`); `cmd/unheaded-auth/login_fronts_test.go`'s `notFronts` rows; `scripts/lib/moveout_residue_test.go` (lines 61-68 and 251-378 read `raft/zhen_app.py`, `start-zhen.sh` and `pages/chat.html`: each check is pointed at the file that now holds the thing it guards, or removed with the reason in the commit); `pkg/ports/retired_ports_test.go`'s `raft/*.py` glob; `cmd/zhen-agentd/pools_test.go`'s comment. Fixture strings that only spell a path (`pkg/codeindex`, `cmd/tyrin`) stay.
- [ ] **Step 247** [W] ~30m: the scripts: `scripts/well/test-zhen-agent-runs.sh` step 13 (`ZHEN_APP_PYTHON`) calls `scripts/well/test-zhen-app.sh`'s Go test instead; `scripts/zhen-lan-proof.sh`'s comments; `scripts/switch-model.sh` line 572; `scripts/run-coding-gate-via-webui.sh`; `eval/memory-ablation/run.sh` lines 25 and 87 (`scripts/zhen-dev.sh`); `tests/scripts/test_zhen_lan_proof.sh`.
- [ ] **Step 248** [W] ~10m: CI's words: bandit's B310 note in `static-analysis.yml` names the file that still needs it; `scripts/check-ruff.sh`'s comment; `scripts/ci-python-lock.sh`'s header.
- [ ] **Step 249** [B][V] ~6m: `cd $HOME/tmp/wt/zg-p13 && $LIM go build ./... && go vet ./$A/... ./pkg/zhenrag/... ./cmd/zhen-rag/... ./cmd/unheaded-auth/... ./pkg/ports/... ./scripts/lib/...`
- [ ] **Step 250** [B][V] ~6m: `env -i HOME=$HOME PATH=$PATH GOFLAGS=-mod=readonly $LIM go test -race -count=1 -p 2 ./$A/... ./pkg/zhenrag/... ./cmd/zhen-rag/... ./cmd/unheaded-auth/... ./pkg/ports/... ./scripts/lib/... ./cmd/zhen-agentd/... 2>&1 | tail -10`; `$LIM $PY -m pytest -q -p no:cacheprovider tests/scripts 2>&1 | tail -3` (or CI's venv on `PATH`).
- [ ] **Step 251** [B] ~2m: the count again: `cat $(git ls-files '*requirements*.txt') | grep -o -E '^[A-Za-z0-9_.-]+==' | tr 'A-Z_' 'a-z-' | sort -u | wc -l`. Expect 54, or 49 with Q10. Write what it is.
- [ ] **Step 252** [B][V] ~5m: coordinator (not on an agent's list): `cd $HOME/tmp/wt/zg-p13 && scripts/check-sbom-trend.sh --update; scripts/check-dependency-baseline.sh --update; git diff --stat docs/policy/sbom-count-baseline.txt docs/policy/dependency-baseline.txt; scripts/check-python-audit.sh; echo audit=$?`. The two baselines only lost lines or fell; the audit is 0.
- [ ] **Step 253** [W] ~20m: `scripts/generate-sbom.sh` for `sbom/python-dependencies.json` and `sbom/SBOM.md`; `THIRD_PARTY.md`'s Python table (lines 180-204 and 223) and `LICENSES/THIRD_PARTY.md` line 11 follow the files that are left; `scripts/test-generate-sbom.sh` green.
- [ ] **Step 254** [B][V] ~10m: coordinator: `PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --quick 2>&1 | tail -8`: the gates that lost their file still bite.
- [ ] **Step 255** [B][V] ~5m: what still names the Python app: `git grep -n -E 'zhen_app\.py|zhen_login\.py|zhen_rag\.py|zhen_markdown\.py|start-zhen\.sh|raft/runtime|raft/tests|Flask' -- . ':!docs/battle-plans' ':!docs/adr' ':!docs/security' ':!docs/sweeps' ':!docs/sessions' ':!docs/policy/third-party-inventory-*' ':!runbooks' ':!references' ':!compliance/findings' ':!sbom' | tee $S/residue.txt | wc -l`. Every line left is in Phase 14's list, or is fixed here.
- [ ] **Step 256** [B][V] ~3m: no test went with the Python that still had a subject: every Go test named in the parity files still exists: `cut -f2 $S/parity-p*.tsv | grep ':' | sort -u | while IFS=: read -r p t; do grep -rqs "func $t(" "$p" || echo "MISSING $p:$t"; done | tee $S/parity-after.txt | wc -l`. Expect 0.
- [ ] **Step 257** [B][W][C] ~15m: light gates as Step 41, and `scripts/check-python-syntax.sh`; `$S/p13-report.md`; commits by file name, the deletions apart from the re-pointings.
- [ ] **Step 258** [B] ~40m: coordinator: a fresh reviewer, Appendix B's removal paragraph, range `feat/r5-zhen-go..zg/p13`, output `$S/p13-review.md`.
- [ ] **Step 259** [D] ~30m: fixes as Step 44.
- [ ] **Step 260** [C][V] ~3m: coordinator: merge `zg/p13` into the sprint branch. **PHASE 13 EXIT GATE**: `VERDICT: ready`; `git ls-files 'raft/*.py' 'raft/**/*.py' 'raft/runtime/*' | wc -l` is 0 (2 on Q10's no); `$S/parity-after.txt` is empty; Step 252's three results.

**Definition of done**: a fresh checkout holds no program that a host would serve from Python.

## PHASE 14: THE RECORDS (Steps 261-272) [P]

**Goal**: every living page says what is true now; no dated record and no sealed runbook is edited. **Prerequisite**: Phase 12; may run beside Phase 13. **Time**: 3 hours. **Agent**: one agent.

- [ ] **Step 261** [B] ~1m: coordinator: `git -C $R worktree add -b zg/p14 $HOME/tmp/wt/zg-p14 feat/r5-zhen-go`
- [ ] **Step 262** [R] ~15m: `$S/rollout.md`, `$S/PARITY.md`, this file's tables, `$S/residue.txt` if Phase 13 has written it.
- [ ] **Step 263** [DOC-UPDATE] ~40m: `wiki/Zhen-AI.md`: the web app is `cmd/zhen-app`; its routes (30), its settings, the gate, the display-only memory, what was dropped and why; the lines on the memory match and `raft/runtime` (26-27), the component table (42-45) and the env script (239). What `raft/CLAUDE.md` held for agents (the `context` route, the trust labels, how to start and stop) goes here.
- [ ] **Step 264** [DOC-UPDATE] ~30m: `wiki/Systemd-Units.md` (79, 88); `wiki/Service-Auth.md` (13, 107, 201, 221: the front table no longer has a Python row); `wiki/Project-Structure.md` (19); `wiki/Port-Registry.md`; `wiki/Microservices.md`; `wiki/Host-Settings.md`; `wiki/The-Well.md` (70); `wiki/SBOM.md` (16, 20); `wiki/Zhen-Confirmation.md`.
- [ ] **Step 265** [DOC-UPDATE] ~40m: `README.md` (80-81); `CLAUDE.md` (the "Flask web UI" line and the port table's 20103 row); `docs/architecture/ZHEN_ARCHITECTURE.md`; `docs/security/application-threat-model.md` (a living file: T8 and the login paragraph name the Go packages; a threat's status changes only where a gate of Appendix E changed it); `deploy/systemd/README.md` (27-29, 162-164, 288-345, 376); `deploy/systemd/zhen-agentd.env.example` (65); `cmd/tools/zhen-on-prem/README.md` and `BUILD.md`; and the comments in code that still say Flask or Python: `pkg/ports/ports.go` (90-92), `pkg/uids/uids.go` (192-198), `cmd/zhen-ui-front/main.go` and its tests, `pkg/bff/failures.go` (26), `Makefile` (115).
- [ ] **Step 266** [DOC-UPDATE] ~30m: the ADRs, as dated status notes, never a rewrite: ADR-032 (Phase 1 done as `cmd/zhen-app`, the date, what its Phase 5 still lacks: Q9; its FAISS and embedding rows were overtaken on 2026-05-02 and 2026-12-22); ADR-037 (its Phase 1 is done by this sprint); ADR-114 decision 7 (Q1's answer, in his words); ADR-138 (the program behind the front is Go; the socket contract is unchanged); `docs/adr/ADR-INDEX.md` rows 032, 037, 114, 138 and their mirror in `wiki/ADR-Index.md`. A status word (`Planned` to `Accepted`) is his: the note proposes, the word waits.
- [ ] **Step 267** [B][W] ~10m: `scripts/live-path-inventory.sh` for `docs/LIVE-PATHS.md` (`pkg/zhenrag/gen` leaves it, `cmd/zhen-app` is SUPERVISED); `scripts/gen-man.sh`.
- [ ] **Step 268** [DOC-UPDATE] ~15m: `references/timeline.md`: one entry for the sprint, with its JSON and YAML mirrors made the way the last entry was (`git show --stat fe6c202af`).
- [ ] **Step 269** [W] ~10m: for Stevie, not edited: `compliance/findings/register.yaml` FND-049 (its acceptance text names the Zhen app's requirement files, now gone: close or reword is his); the sealed runbooks of F16; `runbooks/security/vuln-management-2026-05-06.md` (dated). Listed in `$S/p14-report.md`.
- [ ] **Step 270** [B][W][C] ~10m: `scripts/check-spdx.sh`; the index's count rule (S-ROLL-CALL Step 61's command); `$S/p14-report.md`; commit.
- [ ] **Step 271** [B][D] ~60m: coordinator: a fresh reader, Appendix B's records paragraph (every changed sentence against the tree), output `$S/p14-review.md`; fixes.
- [ ] **Step 272** [C][V] ~3m: coordinator: merge `zg/p14` into the sprint branch. **PHASE 14 EXIT GATE**: `VERDICT: ready`; `git diff --stat feat/r5-zhen-go~1..feat/r5-zhen-go -- runbooks docs/sessions docs/battle-plans/progress | wc -l` is 0; `$S/residue.txt`, run again, holds only lines under the paths Step 255 excludes.

**Definition of done**: no living page describes a Python web app.

## PHASE 15: THE WEB APP'S OWN WELL ROLE, ON HIS YES (Steps 273-280)

**Goal**: the web app can do in the Well what it does and nothing zhen-agentd does. **Prerequisite**: Q8 answered yes. **Time**: 3 hours and a 15-minute live step. Without his yes this phase is skipped whole and Step 280 says so.

- [ ] **Step 273** [STEVIE]: Q8. No answer → skip to Step 281; the finding stays in the hand-off.
- [ ] **Step 274** [B] ~1m: coordinator: a worktree `zg/p15`; the migration's number `NNN` from the coordinator (077 or later: 076 is the sessions work's), written into the brief.
- [ ] **Step 275** [TEST] ~40m: `scripts/well/test-zhen-app-role.sh`, on a throwaway server it starts itself: `app_zhen_ui` selects and inserts `zhen_conversations`; selects, inserts and deletes `zhen_memories`; selects `zhen_actions`; selects `kanban_tasks` in `unheaded_app`; is refused an UPDATE of `zhen_actions`, any touch of `zhen_pending_confirmations`, `zhen_agent_runs` and `zhen_captures`, and a third connection. Red.
- [ ] **Step 276** [W] ~60m: the migrations (the role as 055 and 068 make theirs, the grants in `unheaded_zhen` and `unheaded_app`) with their `MANIFEST` rows; the role in `scripts/well/set-role-passwords.sh` and `set-role-limits.sh`; `scripts/write-zhen-app-env.sh` takes `--db-user`; `modules/zhen/module.yaml`; `cmd/zhen-agentd/pools_test.go` (`app_zhen` no longer counts the web app); `wiki/The-Well.md` and `wiki/Zhen-AI.md`. The code needs nothing: `ZHEN_DB_USER` is already a setting.
- [ ] **Step 277** [B][V] ~8m: read the script, then `$LIM scripts/well/test-zhen-app-role.sh 2>&1 | tail -12`; `scripts/check-well-migrations.sh; scripts/check-well-lint.sh`. Green; mutants (one grant too many, the limit at 3) red.
- [ ] **Step 278** [B][C] ~60m: report, a fresh reviewer (Erda's questions: who owns what, what a leaked password now reaches), fixes, the coordinator's merge into the sprint branch.
- [ ] **Step 279** [S][LIVE] ~15m: after Step 285's merge: a pre-batch backup set and the batch as round 3 applied 074 and 075 (`~/.local/state/unheaded/roll-call/live/prep-mig2.sh` and `mig2.sh` are the recipe; dry run first); the role's password set unseen; `sudo cp -p /etc/unheaded/zhen-app.env $B/zhen-app.env.before-role && sudo scripts/write-zhen-app-env.sh --db-user app_zhen_ui --db-host <as before>`; start the app, `/health` says `well_connected: true`, one question saved; stop it. Undo: the env file back from `$B`; the new role stays, unused.
- [ ] **Step 280** [V]: **PHASE 15 EXIT GATE**: the role test green and the live proof written into `$S/rollout.md`; or "not built: no word on Q8".

## PHASE 16: THE CLOSE (Steps 281-292)

**Goal**: the removal is on develop on a clean whole run, west holds no Python for Zhen, the board and the hand-off say so. **Prerequisite**: Phases 13 and 14. **Time**: 3 hours. **Agent**: coordinator.

**Definition of done**: `ADR-032`'s web-app row is true on develop and on west; what is left of its last phase is one named ask (Q9).

- [ ] **Step 281** [B] ~10m: `cd $W && git merge --no-edit develop`; then Steps 192 and 193 again on this tip.
- [ ] **Step 282** [B] ~45m: `git -C $C checkout -q --detach feat/r5-zhen-go`, Appendix C's heavy run with `TAG=zg-m2`.
- [ ] **Step 283** [V]: suite 0 FAIL; only the allowed reds; `ci-local` names no Python gate as failing. A new red → fix, Step 282 again.
- [ ] **Step 284** [B] ~30m: only if Step 281's merge had a conflict resolved by hand: a fresh reviewer reads that merge commit.
- [ ] **Step 285** [C] ~1m: the merge, alone: `cd $R && test -z "$(git status --short --untracked-files=no)" && git merge --no-ff -S -q feat/r5-zhen-go -m 'Merge feat/r5-zhen-go: Python leaves the runtime (ADR-032, S-ZHEN-GO)'`
- [ ] **Step 286** [B][V] ~45m: `git -C $C checkout -q --detach develop`, the heavy run with `TAG=zg-m2-merged`: the baseline. Red twice → `git revert -m 1 <merge>` alone, `[STUCK]`; west is not touched.
- [ ] **Step 287** [S][B][LIVE] ~3m: Python leaves west. First what is there: `sudo ls -la /usr/local/lib/unheaded/zhen-app; sudo test -s $B/zhen-app-python.tgz && echo COPY_OK; systemctl cat unheaded-zhen-app | grep -c -i python`. Expect three directories, `COPY_OK`, 0. Then: `test "$(readlink -f /usr/local/lib/unheaded/zhen-app)" = /usr/local/lib/unheaded/zhen-app && sudo rm -r --one-file-system /usr/local/lib/unheaded/zhen-app`; the unit's old state directory if the new unit has none: `sudo ls -la /var/lib/unheaded-zhen-app` and, empty or holding only a cache, `sudo rm -r --one-file-system /var/lib/unheaded-zhen-app`; on Q3's yes the skills copy: `sudo rm -r --one-file-system /usr/local/share/unheaded/zhen/skills`. Undo: `sudo tar -C /usr/local/lib/unheaded -xzf $B/zhen-app-python.tgz`. `$B` is kept 30 more days.
- [ ] **Step 288** [V] ~3m: `ls /usr/local/lib/unheaded/zhen-app 2>&1 | tail -1` (no such directory); `pgrep -a python3 | grep -c -i zhen` is 0; the app still starts without them: `sudo systemctl start unheaded-zhen-app; sleep 5; curl -s --cacert /etc/unheaded/tls/ca.pem -o /dev/null -w '%{http_code}\n' https://localhost:20103/; sudo systemctl stop unheaded-zhen-app` with the model put back as Step 229 does. Expect 200.
- [ ] **Step 289** [B][LIVE] ~15m: the board (cards live in the Well and are written through the board, never by SQL): read it first for a card that names ADR-032 or the Zhen chat; that card, or a new one for S-ZHEN-GO, to done with the two merges; one card each for Q9's runner, for streaming answers, for sessions in the Well if outcome P left them, for each `[STUCK]`, and for the lows the reviews left. Then read the board back: each card is there once, in the column meant.
- [ ] **Step 290** [DOC-UPDATE] ~20m: this file's boxes and Status line, and a closing table of what each night did; `~/tmp/next.md`, a new first section; the series file's row if one names this sprint; commit.
- [ ] **Step 291** [B] ~2m: `for n in 13 14 15; do git -C $R worktree remove $HOME/tmp/wt/zg-p$n 2>/dev/null; git -C $R branch -d zg/p$n 2>/dev/null; done; git -C $R branch -d chore/zhen-go-live; git -C $R worktree list`. The sprint's worktree and branch go once develop holds them.
- [ ] **Step 292** [V]: **PLAN EXIT**: `git status --short` shows only `?? demos/doom/`; no failed unit on west; `systemctl is-enabled unheaded-zhen-app` is `disabled`; every box is ticked or `[STUCK]` with its reason; the asks table has an answer or "parked" in every row.

---

## Not built, on purpose

Each would be a new idea under ADR-112, not scope: streaming answers (zhen-agentd has `/api/v1/agent/ask/stream`; the page does not read it); a Zhen chat inside the dashboard (ADR-114 decision 7); a scrape job or an alert for the app; a Wotan client in the app (the Python app had none; the module keeps to loopback); the runbook runner in Go (Q9); any change to east.

## APPENDIX A: EMERGENCY PROCEDURES

- **A1. The Go app does not start on west, or a proof fails.** Step 231. The Python install and the env file are untouched, so the rollback is one unit file. Debug on the branch, not on the host.
- **A2. The front answers 502 with the app running.** The socket: `sudo stat -c '%a %U %G' /run/unheaded-zhen-ui /run/unheaded-zhen-ui/app.sock` must read `2750 unheaded-zhen-app unheaded-zhen-ui-front` and `660 unheaded-zhen-app unheaded-zhen-ui-front`. A 600 socket means the directory lost its setgid bit: `sudo systemd-tmpfiles --create /etc/tmpfiles.d/unheaded-zhen-ui.conf`, restart the app.
- **A3. Nobody can log in.** The app's journal says why in one line (a budget it could not read, no issuer, the CA). It never falls back to a default. If the line is not a setting: Step 231.
- **A4. The Well refuses the app.** That is read-only mode, not an outage: chat answers, nothing is saved. "too many connections for role app_zhen" means another client grew: `cmd/zhen-agentd/pools_test.go` is the budget; the app holds two.
- **A5. The model does not answer.** `systemctl is-active unheaded-llama`; the night worker may hold the GPU lease. The page says the gate or the model is away; never a reason to roll back.
- **A6. A test or a script of an agent reached the live Well or a live container.** Stop that agent. Read the Postgres log for the minute. Tell Stevie first in the hand-off, with what was read or written. It has happened twice (2026-12-22); the rule is in Appendix F.
- **A7. West runs out of memory.** One heavy run at a time, never beside a build agent's fuzz run; every agent under `$LIM`. sshd listens on 7375 and has memory of its own.
- **A8. gpg is locked.** `--no-gpg-sign`, the hashes in the hand-off, a re-sign before the push (`scripts/resign-unpushed.py . origin/develop --only-needed --merges`).
- **A9. A merge turned develop red.** `git revert -m 1 <merge>` alone in its command. West's Prometheus reads its rules from the main checkout, but this plan changes no rule.
- **A10. `feat/r5-sessions` changes again after Phase 2 is built.** Step 8 and Step 9 again; the parts of `contract.md` that moved name the tests of Step 49 to rewrite. The rest of the build does not wait: only Phase 2 and Step 184 read the contract.

## APPENDIX B: THE REVIEWER'S BRIEFS

A fresh agent with no part in the code. Give it the range, never a conclusion. It creates its findings file before it reads anything, and has 60 minutes.

**First brief (a phase, or the whole diff).**

> You are reviewing code you did not write. Repository `<worktree>`, range `<range>`. Read `/home/govan/.local/state/unheaded/round5/rules.md`, then `docs/battle-plans/S-ZHEN-GO-battle-plan.md` (the inventory, "Differences on purpose", Appendix E), then the diff, then the Python it replaces under `raft/` if it is still there. Change nothing in the tree. For each change: is its test red without it (weaken the code in a copy, `go test -overlay` from a scratch directory, and see); what input, clock, restart, missing file or absent service breaks it; does it let a caller read or do more than the Python did. Try, as the phase applies:
> - *login and origin*: to reach any route but the six open ones without a session; to write as a viewer; to make a planted cookie a session; to spend another address's login budget; to get a token, a password or a cookie into a response body or a log line; to post from another origin with a stolen CSRF value;
> - *the Well*: to get an unredacted secret into `zhen_conversations`; to put text into a statement; to make a route write with no database or answer 500 without one; to open a third connection;
> - *chat*: to get a stored memory's text, or a `{"tool_call": ...}` object from an earlier turn, into what the daemon receives; to get an answer while the daemon is down; to see another person's history; to send a request the daemon's 64 KiB cap cuts in half;
> - *the operator's surface*: to name a runbook outside the tree; to run one without the daemon; to redeem a held call as someone else; to make the app start a program;
> - *the viewer and the highlighter*: to get a tag, an attribute, a link scheme or an image past the allow-list; to make rendering run past its time or size; to get unescaped text out of the highlighter;
> - *the socket*: to be believed as another client address; to listen on TCP; to take over a live socket;
> - *the unit and the scripts*: a sandbox line that would stop the binary; a script that reaches a running container or prints a value from `/etc/unheaded`;
> - *the removal*: a test that vanished while its subject stayed; a gate that can no longer fail; a living page that still describes the Python app;
> - *the records*: every changed sentence against the tree and against `rollout.md`; a dated record or a sealed runbook that was edited.
>
> Run only package-level tests, wrapped in `systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M`, with `-p 2`; never `./...`, never `ci-local.sh`; no sudo, no docker, no ssh. Write `<file>`: your method in five lines; a table `id | severity | file:line | how to see it fail | fix`; severities critical, high, medium, low. Last line exactly `VERDICT: ready` or `VERDICT: not ready`.

**Second brief (Phase 8, the whole app as an attacker).**

> The same rules. You have the built binary and the stubs of `cmd/zhen-app/world_test.go`. You are, in turn: a stranger on the LAN with no account; a logged-in viewer; a page on another origin in an operator's browser; a vor sheet from an `external` source; a memory someone saved last week; a local account on the host that is neither the app's nor the front's. For each, write what you tried against each gate G1 to G17 of Appendix E and what answered. A gate you could not attack is not "holds": say why you could not. Same output, same last line.

## APPENDIX C: QUICK REFERENCE

**The heavy run** (the whole suite with `-race`, then `ci-local.sh`, then the meta-gate; about 45 minutes; one at a time; never beside an agent's fuzz run):
```bash
systemd-run --user --scope --quiet -p MemoryHigh=6G -p MemoryMax=7G -p MemorySwapMax=1G -p CPUWeight=20 -p IOWeight=20 env V_DIR=$S ~/.local/state/unheaded/run-verify.sh $C $TAG; tail -30 $S/$TAG.out
```

**Allowed reds:** see "Known failures baseline".

**The app's settings.** Unchanged from Python unless marked new; every one has its line in `wiki/Zhen-AI.md` (Step 185).

| Setting | Default | What |
|---|---|---|
| `--socket`, `ZHEN_UI_SOCKET` | `/run/unheaded-zhen-ui/app.sock` | the one listener |
| `ZHEN_ALLOWED_HOSTS` | empty (loopback names only) | Host names served |
| `AUTH_*` | not read | the front logs people in (`contract.md`, outcome F); set, they do not stop the app |
| `UNHEADED_TLS_ENABLED`, `UNHEADED_TLS_CA_CERT` | unset | the CA for a service given as `https://` |
| `VOR_URL`, `ZHEN_INFERENCE_URL`, `ZHEN_AGENTD_URL` | loopback 20110, 8081, 20111 | http or https only |
| `ZHEN_DB_HOST`, `ZHEN_DB_PORT`, `ZHEN_DB_USER`, `ZHEN_DB_PASSWORD`, `ZHEN_DB_NAME`, `ZHEN_BOARD_DB_NAME`, `ZHEN_DB_SSLMODE`, `ZHEN_DB_SSLROOTCERT` | as the env example | the Well; no password means read-only. The TLS mode's default is `verify-full` (new), and a password with no CA file then stops the program |
| `ZHEN_DB_TIMEOUT` (new) | 5s | a statement's longest, and a dial's |
| `ZHEN_PROJECT_ROOT` | unset: no runbook routes | where `runbooks/` is |
| `ZHEN_MODEL`, `ZHEN_LOCAL_MAX_TOKENS`, `ZHENAI_TRUST_LEVEL` (2) | as today | labels and the courtesy check |
| `ZHEN_HEALTH_TARGETS` (new) | kanban, wiki, dashboard, wotan from `pkg/ports` | `name=url` pairs probed by the status views |
| `ZHEN_SERVED_BY` (new) | `local llama-server` | the identity block's "served by" text |
| `ZHEN_VOR_TIMEOUT` (60s), `ZHEN_SOURCE_TIMEOUT` (5s), `ZHEN_ASK_TIMEOUT` (300s), `ZHEN_RUNBOOK_TIMEOUT` (620s), `ZHEN_MODEL_SWITCH_TIMEOUT` (420s), `ZHEN_KANBAN_TIMEOUT` (60s), `ZHEN_SCHEDULER_TIMEOUT` (30s), `ZHEN_PROBE_TIMEOUT` (2s) (new as settings) | Python's literals | outbound limits |
| `ZHEN_MAX_BODY_BYTES` (1 MiB), `ZHEN_MAX_QUESTION_BYTES` (8 KiB), `ZHEN_MAX_FILE_BYTES` (24 KiB), `ZHEN_MAX_TURN_BYTES` (4 KiB, of each earlier turn), `ZHEN_MAX_ASK_BYTES` (60 KiB, at most 64), `ZHEN_MAX_SAVED_BYTES` (32 KiB, at most 256) (new) | as written | G9 |
| `ZHEN_MAX_CALLS` (16), `ZHEN_MAX_CALLS_PER_PERSON` (4) (new) | as written | calls into zhen-agentd at once |
| `ZHEN_MAX_LARGE_ANSWERS` (new) | 2 | rendered sheets and coloured bodies in memory at once; the unit's ceilings go with it |
| `ZHEN_STOP_GRACE` (new) | 18s | how long a stop waits for what runs; under the unit's `TimeoutStopSec` |
| `ZHEN_BIND_ADDR`, `ZHEN_PROXY_VIA_AGENTD`, `ZHEN_AGENTD_API_KEY`, `ZHEN_AGENTD_NO_AUTH` | none | retired: set, the program stops and says so |

**Lessons this plan carries.** `docker` needs no sudo on west, so a test that dials `localhost:5432` or a script that runs `docker exec unheaded-postgres` reaches the live Well: read first, run with `env -i`. Per-package tests are not the suite: the repository-wide policy tests, `check-nosec-ratchet` and `gen-man` run at Step 193. A binary under a unit is built with `CGO_ENABLED=0` and tried under the unit's own restrictions before the switch. A reviewer creates its file first. `date -u` before a time goes into a record. West runs on UTC.

**Never:** push; change `~/tmp/west-hold.conf`; print a value from `/etc/unheaded`; `git add -A`; a credential or a MAC address in any file; a new module, library or tool; an edit to a sealed runbook or a dated record; enable `unheaded-zhen-app` or `unheaded-llama` at boot; anything on east.

## APPENDIX D: THE PARITY MAP

One file a phase, `$S/parity-pN.tsv`, one line for each Python test function: `python_file::test_name<TAB>go_package:TestName<TAB>carried | changed: <X-row or contract answer> | dropped: <ask>`. A dropped test's second column is `-`. Step 165 counts 320.

| Python test file | Tests | Go successor | Phase |
|---|---|---|---|
| `test_zhen_socket.py` | 24 | `internal/listen/listen_test.go` | 1 |
| `test_zhen_page_policy.py` | 17 | `internal/web/web_test.go` | 1 |
| `test_zhen_url_scheme.py` | 3 | `config_test.go` | 1 |
| `test_zhen_paths.py` | 5 | `config_test.go` (changed: X7) | 1 |
| `test_zhen_app_gate.py` | 60 | routes, hosts, strangers: `internal/gate/gate_test.go` (1); origin and CSRF: `internal/gate` (2); the gate down, schedule, help, "run": `internal/chat` (4); runbook names, Kanban create: `internal/ops` (5); the source cases and the stylesheet: `internal/source`, `internal/highlight` (6, 7); the six `champion/read` cases: dropped, Q3 | 1, 2, 4, 5, 6, 7 |
| `test_zhen_login.py` | 48 | `internal/gate/login_test.go` or `pkg/bff` and the front, by `contract.md`; held calls redeemed: `internal/ops` (5); `test_an_approval_names_who_decided`: dropped, Q3 | 2, 5 |
| `test_zhen_app_pg_log.py` | 2 | `internal/well` | 3 |
| `test_zhen_db_routing.py` | 6 | `internal/well` (4); the two `action_manager` cases: dropped, Q10 | 3 |
| `test_zhen_db_tls.py` | 2 | `internal/well` | 3 |
| `test_zhen_memory_recall.py` | 21 | `internal/well`, `pkg/zhenmemory`, `scripts/well/test-zhen-app.sh`; "no embedder is imported" and "the lock holds no model library" become `structure_test.go` and the lock's deletion | 3 |
| `test_zhen_memory_provenance.py` | 2 | `internal/well` | 3 |
| `test_zhen_redact.py` | 4 | `pkg/zhencapture` | 3 |
| `test_zhen_rag_retrieve.py` | 19 | `pkg/vorquery`, `pkg/vorclient`, `internal/chat/retrieve_test.go` | 4 |
| `test_zhen_rag_strip.py` | 9 | `pkg/zhenrag/strip_test.go` | 4 |
| `test_zhen_agentd_proxy.py` | 12 | `internal/agentd/client_test.go`; the key and no-auth cases: dropped, Q2 | 4 |
| `test_zhen_scheduler_client.py` | 6 | `internal/agentd/client_test.go` | 4 |
| `test_memory_poison.py` | 2 | `internal/chat/poison_test.go` | 4 |
| `test_zhen_prompt.py` | 4 | dropped, Q2: the direct path's prompt bytes. `pkg/zhenrag`'s own goldens stay | 4 |
| `test_zhen_markdown.py` | 38 | `internal/source/render_test.go` (changed: X9) | 6 |
| `test_zhen_highlight.py` | 7 | `internal/highlight/highlight_test.go` | 7 |
| `test_action_manager.py` | 29 | dropped, Q10: not a behaviour of the web app | 13 |

**Side by side** (Step 159): both apps on the same stubs, no Well; every route, three callers; differences allowed only where "Differences on purpose" or a drop says. **With a Well** (Step 75): a throwaway server; the Go statements rank as the Python's live test expects.

## APPENDIX E: THE SECURITY GATES

Each is a test that exists by Phase 8 and a mutant that turns it red (`$S/gates.tsv`). A gate that weakens the Python's rule is a finding, whatever the tests say.

| # | Gate | Held by | Phase |
|---|---|---|---|
| G1 | Closed by default: six open paths; every other route answers 401 to a stranger and its handler never runs; a route added later is closed until listed | `gate`: the route table and its three-caller walk | 1 |
| G2 | The session: HttpOnly, Secure, SameSite=Strict, `__Host-` cookie; a fresh id at every login; ids stored hashed; a bounded table; ends as `contract.md` says; no token ever in the browser | `pkg/bff` and Step 49 | 2 |
| G3 | Login budgets 3 and 5 in 600 s, charged before the issuer is asked; the sum over all fronts under the issuer's 12 and 30; an unreadable budget stops logins | Step 49, `cmd/unheaded-auth/login_fronts_test.go` | 2, 9 |
| G4 | Host allowlist on every method; a state-changing request is same-origin and carries the token; two scripted routes only; no CORS | Step 53 | 2 |
| G5 | Chat only through zhen-agentd; the gate down is a 503; the binary holds no code that asks the model for a completion | Steps 96, 158 | 4, 8 |
| G6 | Memory is display only: a stored memory never enters what the daemon receives and dispatches nothing | Step 99 | 4 |
| G7 | A `{"tool_call": ...}` object in an earlier turn is stripped at any depth before the turn is replayed | Steps 86, 96 | 4 |
| G8 | Every row to `zhen_conversations` and `zhen_memories` goes through `pkg/zhencapture`'s one pattern file, its JSON too; a redactor failure saves nothing; every pattern in the file has a test case | Steps 66, 72 | 3 |
| G9 | Size caps on what comes in, what goes to the daemon, what is saved and what is read back, each a setting | Step 153 | 8 |
| G10 | No database means read-only: chat answers, nothing is saved, no route is a 500 | Steps 72, 157 | 3, 8 |
| G11 | Pages: the page policy and the closed policy; `nosniff`; no inline code; no other host; constant pages | Step 34 | 1 |
| G12 | One Unix socket, no TCP listener (in the code and by the unit's `SocketBindDeny=any`), the directory rules, the client address from the front's header alone | Steps 25, 158, 172 | 1, 8, 9 |
| G13 | The unit: its own nologin account, no capability, loopback only, `MemoryDenyWriteExecute`, `@resources` denied, a memory ceiling with `GOMEMLIMIT`, not enabled at boot | Steps 172, 218, 229 | 9, 11 |
| G14 | No secret in a log: password, token, cookie, the Well's password, question, answer, file content | Steps 56, 156 | 2, 8 |
| G15 | Outbound: http or https only, checked once; no credential over plain http off loopback; no redirect followed with one; every reply read to a cap | Steps 29, 49, 92 | 1, 2, 4 |
| G16 | A runbook name is looked up, never built into a path; a link out of the tree is not listed; the app starts no program | Steps 107, 113 | 5 |
| G17 | The viewer: a sheet is hostile; allowed tags and attributes only; three link schemes; no image; an `external` sheet's code is not highlighted; a topic is served only under its exact name | Steps 123, 126, 128 | 6 |

## APPENDIX F: THE BUILD AGENT'S BRIEF

Pasted before a phase's steps. The phase's steps follow it word for word.

> You are the build agent for Phase N of S-ZHEN-GO on Unheaded. Read `/home/govan/.local/state/unheaded/round5/rules.md` first and obey it; then `CLAUDE.md` at the top of your worktree; then `docs/battle-plans/S-ZHEN-GO-battle-plan.md`: the inventory, "Differences on purpose", Appendix C's settings, Appendix E, and your phase. `/home/govan/.local/state/unheaded/round5/zhen-go/contract.md` is the login contract.
>
> Worktree `<path>`, branch `zg/pN`: the only place you write, apart from your report and scratch under `/home/govan/.local/state/unheaded/round5/`. Do the steps in order. A `[TEST]` step is written and seen red before the step that makes it green. Every behaviour has a mutant: break the code, see the named test go red, restore; list them.
>
> No new Go module, JS library, Python package or tool. If a step seems to need one, stop that step and say so.
>
> Run only the packages you touched, each run wrapped in `systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M`, `go test` with `-p 2` and `-race`. Never `./...` as a test target, never `scripts/ci-local.sh`, never the meta-gate. The light gates of the rules, and no other gate.
>
> `docker` works here without sudo and reaches the LIVE Well. Before you run any test or script, read it: it may start a throwaway container of its own and nothing else. Never `docker exec` into a running `unheaded-*` container. Run Go tests that could read a database setting with `env -i HOME=$HOME PATH=$PATH`. Never read a value under `/etc/unheaded`.
>
> No sudo, no ssh, no change to a host, no change to `raft/` before Phase 13, no edit to a runbook or a dated record. Commit on your branch only, files by name, small commits, the two trailer lines; `--no-gpg-sign` if gpg waits. Never push, merge or rebase.
>
> A step that takes three times its estimate, or fails two debug attempts, is `[STUCK]`: write what you tried, commit what is green, go on with the next step that does not need it.
>
> Finish with `<report file>` and a short summary: built, not built and why, every file, tests and mutant count, gates with results, each gate you could not run, what needs Stevie, what you found wrong outside your phase (listed, not fixed).

---

*S-ZHEN-GO, forged 2026-12-24. 17 phases, 292 steps: 204 to build and merge, 34 on west, 54 to remove and close.*
