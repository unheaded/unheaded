# Kanban App — The Meta Moment

The self-hosting proof of concept. Displays Unheaded development progress using Unheaded infrastructure.

| | |
|---|---|
| Container | `unheaded-kanban` (live on west), port 20001 |
| Cards | The Well, `unheaded_app.kanban_tasks` as role `app_kanban` over TLS. The binary carries no cards (see below) and has no local copy (ADR-147) |
| Live updates | Wotan streams; editing `references/timeline.md` updates the board with no restart (working in compose since 2026-09-21) |
| Writes | need the database: without it, the board is read-only |
| Login | Reading is public. Writing needs an operator login on the board (`/auth/login` against [unheaded-auth](Service-Auth), HttpOnly session cookie, `AUTH_ISSUER_URL`) or a service token from zhen-agentd (`AUTH_ALLOW_CALLERS`) |

## API

| Route | What |
|-------|------|
| `GET/POST/PUT/DELETE /api/v1/tasks` | List / create / update / delete cards (`/api/v1/timeline/tasks` is a legacy alias) |
| `GET/PUT/DELETE /api/v1/tasks/{id}` | One card; `POST …/{id}/restore` brings back a deleted card |
| `GET /api/v1/tasks/{deleted,archived,completed}` | Filtered views |
| `GET /api/v1/timeline`, `/api/v1/timeline/cards` | Timeline from Timeguru, as cards |
| `GET /api/v1/runbooks` | The committed runbooks (`runbooks/MANIFEST.sha256`): front matter, `manifest_ok`, latest step progress |
| `POST /api/v1/tasks/from-runbook` | `{"runbook": "category/name"}`: a card of type `runbook`, written to the store like any other |
| `GET /api/v1/stream` (SSE), `/ws` | Live updates to every open board |
| `/health`, `/ready`, `/metrics`, `/api/v1/health` | Probes, Prometheus. `/ready` is 503 while the Well does not answer (no card can be saved) and says the bus's state in `transport`; `/health` stays 200 |

Card changes publish to `tasks.*` on Wotan ([[Fae Chamber Contracts|Fae-Chamber-Contracts]]).

`GET /api/v1/tasks/{id}` also carries `agent_run` (the card's newest `zhen_agent_runs` row) and, for a runbook card, `runbook` and `runbook_progress`.

## Runbooks view and agent runs

The **Runbooks** button lists every runbook in `runbooks/MANIFEST.sha256` (category/name, status, risk, steps; a file changed since the manifest is flagged). **Create task** makes a card of type `runbook` through the same store as every other card; the runbook travels in a fenced `runbook` block in the card description (`kanban_tasks` has no metadata column). The view reads `KANBAN_RUNBOOKS_DIR` (default `runbooks`, `/app/runbooks` in the image) through an `os.Root`, cached 30 s.

**Step progress.** `scripts/run-runbook.py` publishes one event per step on Wotan `runbooks.progress` (`{runbook, step, total, name, state, dry_run, ts}`; state running, ok, failed, manual, skipped, stopped, done) when `RUNBOOK_PROGRESS_WOTAN` names Wotan's HTTP address. It joins with `display_name` `runbook-runner` and an EdDSA service token for Wotan (`scripts/svc_token.py`, the format `pkg/auth` mints; needs Python's `cryptography`): the key is `AUTH_KEY_FILE`, presented as the name it is filed under, so a Champion run reports as `zhen-agentd` (its unit sets `AUTH_KEY_FILE`); by hand the operator's CLI key (`~/.config/unheaded/cli.key`, then `/etc/unheaded/keys/unheaded-cli.key`) as `unheaded-cli`; `RUNBOOK_PROGRESS_IDENTITY` overrides the name. Both are on Wotan's `AUTH_ALLOW_CALLERS` and `auto_approve`. No key: one stderr line, no token, and a Wotan with auth on refuses the join; a refused join or a down Wotan turns progress off for that run and never changes its outcome. The Champion's `runbook_execute` sets `RUNBOOK_REF`, so a live run of the private verified copy is still named. The board keeps the newest event per runbook in memory and forwards each as SSE `runbook.progress`: the list and an open card show `step k/n`. Without Wotan the board shows no progress.

**Agent run block.** The card modal shows the newest `zhen_agent_runs` row for the card: run id, mode (interactive, overnight, scheduled), status and check, the `zhen/<card>` branch with a copyable `git log --oneline zhen/<card>` (a scheduled run has none), head commit, the review note's path on the agentd host, and Stevie's review reason. `app_kanban` reads only those columns (migration 041; not the error text, cost or lease). Before 041 is applied the read is refused and cards show no agent run (one warning in the log).

## What the GUID is for

Every card has a GUID (`kanban_tasks.guid`, made by the Well when the card is created; read-only in the card's modal, click to select it). It is the card's name outside the board: a commit whose message has the line `Task: <guid>` belongs to that card (ADR-038), and the modal lists those commits under "Linked Commits" (hash, subject, date). Agent commits are linked another way, through `zhen_agent_runs` (the agent run block above).

- **Stating a card.** `KANBAN_TASK=<guid> git commit ...` for one commit, or `git config branch.<branch>.kanbanTask <guid>` for every commit on a branch (the environment wins; `KANBAN_TASK=none` skips one commit). The `commit-msg` hook, `scripts/git-hooks/commit-msg`, then writes `Task: <guid>` at the start of the message's trailer block, so the message still ends with the lines it ended with. Install it with `make install-hooks`, once per clone; linked worktrees share it. With no card stated the message is untouched. The hook never guesses a card, never blocks a commit (a value that is not a GUID costs one line on stderr), uses no network, and leaves alone a merge, a commit replayed by rebase, cherry-pick or revert, and any message that already has a `Task:` line. A line typed by hand counts the same.
- **Feeding the board.** `scripts/kanban-git-link.sh [--since=<when>]` (default one month) reads those lines from `git log --all`, only reading git, and appends each commit to its card's `commits`, once; a GUID no card has links nothing. `--print` lists what it would link and touches no database. It reaches the Well through psql: `KANBAN_LINK_PSQL` (the command) when set, else `docker exec -i $DOCKER_PG_CONTAINER psql -U $WELL_USER -d $WELL_DB` (defaults `unheaded-postgres`, `unheaded`, `unheaded_app`). Commit values travel as psql variables, never as SQL text. Run it by hand or through the runbook `infra/kanban-git-link`; nothing in the repository runs it on a timer.

Tests: `make test-hooks` (`scripts/git-hooks/test-commit-msg.sh`, `scripts/test-kanban-git-link.sh`; throwaway repositories, a stub for psql).

## Where cards come from

The Well is the only source of cards. Add or change them through the API above; they persist in `kanban_tasks`.

A fresh Well gets the 65 Genesis cards (milestones, armor, services, tech debt, vision, wishlist) from migration `034_app_kanban_genesis.sql`, which inserts them only when `kanban_tasks` is empty: on a Well that already has a board it is a recorded no-op. The cards are reviewed in `db/seed/kanban-genesis.json`, with the dates git records for each (`scripts/kanban/genesis-timestamps.py`); 034 is rendered from it (`scripts/kanban/render-genesis-sql.py`) and `scripts/check-kanban-genesis.sh` fails in CI when the two differ. To change the Genesis cards for future Wells: edit the JSON, re-render, add the change as a new migration if 034 is already applied anywhere.

kanban-app itself carries no cards (until 2026-10-23 it seeded an empty store from a hardcoded list and invented the dates at startup). Without the Well it waits, read-only: the task routes answer 503 `{"error":"the Well is unavailable"}`, `/health` says `"well":"waiting"`, and it retries every 1 s, doubling to 30 s; the cards load when the Well answers. A card that arrives on Wotan meanwhile is not shown: it waits in a queue of at most 256 (`/health` `well_queued`) and goes on the board once the Well has saved it; past 256 it is refused. One Well gate per process: when Wotan is late at start the standalone fallback keeps it. A Well that answers without kanban's migrations stops it, as before. The SQLite fallback of 2026-10-28 is gone (ADR-147 Phase 16): it split the board into a second copy whenever the Well was slow at start. `KANBAN_GENESIS_FILE` now seeds only the tests' SQLite fixture.

## When the board last changed

`unheaded_kanban_board_last_change_timestamp_seconds` on `/metrics` is the newest `updated_at` in `kanban_tasks`, deleted and archived cards included, as Unix seconds. The board asks the Well for it every `KANBAN_FRESHNESS_INTERVAL` (default `5m`; a value that is not a duration above zero stops the start); it is not what the board holds in memory, so a card another writer moved counts and a card the Well never took does not. There is no series while the Well does not answer, for a board with no card, and when the last answer is older than three intervals: the last value would go on saying "changed lately". The registry row `west/series/kanban-newest-change` owes a change every 7 days ([[Expectations]]): in late 2026 nothing fed the board for six weeks and no check failed.

## Behind a path

A proxy may serve the board under a path and strip it (Traefik's `stripPrefix`). Set `KANBAN_BASE_PATH` to that path, for example `/kanban`: a leading slash, no trailing one; anything else and the board does not start. Empty, the default, is the root.

The page's URLs are all relative to its `<base>`. It is the configured path when the proxy names exactly that path in `X-Forwarded-Prefix`, and `/` otherwise, so the board works at its own port as well. `auth.js` (`pkg/bff`) calls the login routes under the path it was loaded from.

Before you publish such a route:

- **Serve it over TLS.** Over plain HTTP the login form sends the password in the clear, and the browser refuses the `__Host-` session cookie.
- **The proxy becomes every caller's address.** The board reads the peer address only. With `AUTH_ANONYMOUS_FROM` set, a proxy inside those networks opens `/api` and `/metrics` to everyone it serves. The request limit and the login limits are then shared by all of its users.

This repository's Traefik has no route to the board: its `web` entry is plain HTTP. The board is on its own port, 20001.

## Hardening

Per-IP token bucket (120 req/min, burst 30), 1 MB request limit, strict field validation, restrictive CORS, CSP and frame headers, `X-Request-ID` on every request. Code: `main.go` (handlers), `runbooks.go` (runbooks, progress, agent runs), `middleware.go`, `pgstore.go` (The Well), `well_wait.go` (waiting for it), `store.go` (the store interface), `timeline.go`, `wotan.go`; front end in `static/` (embedded in the binary; `kanban/` at the repo root is an older scaffold).

Decisions: ADR-020 (bug fixes), ADR-025 (mobile), ADR-038 (git audit trail, dormant), ADR-041 (timeline sync), ADR-044 (task detail / status query), ADR-106 §6 (agent runs).

---

> **Source:** [cmd/kanban-app/](../cmd/kanban-app/)
