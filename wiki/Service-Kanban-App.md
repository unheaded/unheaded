# Kanban App — The Meta Moment

The self-hosting proof of concept. Displays Unheaded development progress using Unheaded infrastructure.

| | |
|---|---|
| Container | `unheaded-kanban` (live on west), port 20001 |
| Listens on | every interface on `PORT` (20001), or what `KANBAN_LISTEN` names in its place: `host:port`, comma-separated. Every address binds or the board does not start. A container's health check asks `127.0.0.1` |
| Cards | The Well, `unheaded_app.kanban_tasks` as role `app_kanban` over TLS. The binary carries no cards (see below) and has no local copy (ADR-147) |
| Live updates | The page hangs on one stream (`/api/v1/stream`). What others write in the Well shows within seconds (see "Several writers"); editing `references/timeline.md` updates the board with no restart (working in compose since 2026-09-21) |
| Writes | need the database: while it does not answer the cards stay readable and the board says it is read-only |
| Login | Reading the board is public; deleted and archived cards need a login, a reader's role is enough, and the public stream names a deleted card without its text. Writing needs an operator login on the board (`/auth/login` against [unheaded-auth](Service-Auth), HttpOnly session cookie, `AUTH_ISSUER_URL`) or a service token from zhen-agentd (`AUTH_ALLOW_CALLERS`) |

## API

| Route | What |
|-------|------|
| `GET/POST/PUT/DELETE /api/v1/tasks` | List / create / update / delete cards (`/api/v1/timeline/tasks` is a legacy alias) |
| `GET/PUT/DELETE /api/v1/tasks/{id}` | One card. PUT and DELETE say which card they saw (`updated_at`, see "Several writers"); `POST …/{id}/restore?updated_at=` brings back a deleted card |
| `GET /api/v1/tasks/completed` | The done cards |
| `GET /api/v1/tasks/{deleted,archived}` | Cards off the board. With auth on they need a login (any role that may read): 401 without |
| `GET /api/v1/timeline`, `/api/v1/timeline/cards` | Timeline from Timeguru, as cards |
| `GET /api/v1/runbooks` | The committed runbooks (`runbooks/MANIFEST.sha256`): front matter, `manifest_ok`, latest step progress |
| `POST /api/v1/tasks/from-runbook` | `{"runbook": "category/name"}`: a card of type `runbook`, written to the store like any other |
| `GET /api/v1/stream` (SSE), `/ws` | Live updates to every open board. Every 5 minutes an open stream asks again whether its caller may read the cards, and ends when not |
| `/health`, `/ready`, `/metrics`, `/api/v1/health` | Probes, Prometheus. `/ready` is 503 while the Well does not answer (no card can be saved) and says the bus's state in `transport`; `/health` stays 200 |

Card changes publish to `tasks.*` on Wotan ([[Fae Chamber Contracts|Fae-Chamber-Contracts]]). A `tasks.*` message the board receives is applied under the same rule as every write: one whose `updated_at` is not the card's changes nothing, so the board's own message coming back late cannot undo a later change or bring back a deleted card.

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

## Several writers

The Well is the board. kanban-app, zhen-agentd's worker, the Champion, `kanban-git-link.sh` and SQL all write `kanban_tasks`; kanban-app holds only a copy, for reading.

**The rule.** A change writes the fields it names, and only if the card is still as its writer saw it: on the board, with the `updated_at` they read (a trigger renews it on every update, whoever writes). Otherwise nothing is written. No write upserts: a create for an id that exists, deleted cards included, is refused, and `restore` is the only way back.

| Answer | When |
|---|---|
| 409 | the card is no longer the one seen. `reason` is `changed`, `deleted` or `archived`; `task` is the card as it is now |
| 428 | a PUT, DELETE or restore without `updated_at` (body field for PUT, query parameter for the others; send the text as GET gave it) |
| 503 `read_only` | the Well does not answer |

**The page.** It sends only the fields the person changed. On a 409 the form stays open with what was typed, the other fields and a notice show the card as it is, and the next save is made on that; a card deleted meanwhile can be saved as a new one. A move or a delete of a changed card is not made and the board shows the card. An answer that comes after the person has closed the form it was sent from is a toast, never written into another form. An open detail view says its card changed, after a reload too, and does not swap the text by itself: what is handed to Zhen there is the text that was read.

**The other writers.** The worker moves a card only while it is `in-progress`, still `zhen`'s and on the board, and leaves a progress somebody set; else it logs `worker_card_left` and the run keeps the outcome. `kanban_update` is made on the version zhen-agentd last showed or wrote (or `updates.updated_at`); refused, it says what the card is now, and a second try counts as made on that.

**Seeing others' changes.** Every `KANBAN_WELL_POLL_INTERVAL` (default `2s`; a value that is not a duration above zero stops the start) kanban-app asks the Well for one digest over all rows, and reads the cards only when it differs. That is 30 questions a minute with ten open pages, and with none: pages never cause one. Up to five changes are sent as `task.*` events, more as one `board.reload`. A page whose stream broke, or whose queue overflowed, reads the board again; a read that fails is tried again after a random 2 to 8 s. The Archive list is read when a card changes, not on a timer.

**The Well away.** Cards stay readable from the copy; `GET /api/v1/tasks` carries `board` (`read_only`, `reason`, `as_of`), the stream sends `board.state`, the page shows a banner, and every write is 503. It ends by itself when the Well answers. A board started without the Well has no copy and answers 503 until it does (above).

Tests: `scripts/well/test-board-writers.sh` races two boards, SQL, the worker and the Champion on a throwaway PostgreSQL.

## When the board last changed

`unheaded_kanban_board_last_change_timestamp_seconds` on `/metrics` is the newest `updated_at` in `kanban_tasks`, deleted and archived cards included, as Unix seconds. The board asks the Well for it every `KANBAN_FRESHNESS_INTERVAL` (default `5m`; a value that is not a duration above zero stops the start); it is not what the board holds in memory, so a card another writer moved counts and a card the Well never took does not. There is no series while the Well does not answer, for a board with no card, and when the last answer is older than three intervals: the last value would go on saying "changed lately". The registry row `west/series/kanban-newest-change` owes a change every 7 days ([[Expectations]]): in late 2026 nothing fed the board for six weeks and no check failed.

## Behind a path

A proxy may serve the board under a path and strip it (Traefik's `stripPrefix`). Set `KANBAN_BASE_PATH` to that path, for example `/kanban`: a leading slash, no trailing one; anything else and the board does not start. Empty, the default, is the root.

The page's URLs are all relative to its `<base>`. It is the configured path when the proxy names exactly that path in `X-Forwarded-Prefix`, and `/` otherwise, so the board works at its own port as well. `auth.js` (`pkg/bff`) calls the login routes under the path it was loaded from.

Before you publish such a route:

- **Serve it over TLS.** Over plain HTTP the login form sends the password in the clear, and the browser refuses the `__Host-` session cookie.
- **Name the proxy** ([[Behind a proxy|Behind-A-Proxy]]). The board believes a proxy about its clients only when `HTTP_TRUSTED_PROXIES` names it; through any other, nobody is inside `AUTH_ANONYMOUS_FROM` and nobody signs in (ADR-168). A proxy opens `/api` and `/metrics` for none of its clients: that takes the client's own certificate on a direct connection. The users of an unnamed proxy also share one request limit.

This repository's Traefik has no route to the board: its `web` entry is plain HTTP. The board is on its own port, 20001.

## Hardening

Per-IP token bucket (120 req/min, burst 30; `/health`, `/ready`, `/metrics` and the streams pass it), 1 MB request limit, strict field validation, restrictive CORS, CSP and frame headers, `X-Request-ID` on every request. Code: `main.go` (handlers), `runbooks.go` (runbooks, progress, agent runs), `middleware.go`, `pgstore.go` (The Well), `well_wait.go` (waiting for it), `cardwrite.go` (a change over HTTP), `boardcopy.go` and `wellsync.go` (the copy and its renewal), `store.go` (the store interface), `timeline.go`, `wotan.go`; front end in `static/` (embedded in the binary; `kanban/` at the repo root is an older scaffold).

Decisions: ADR-020 (bug fixes), ADR-025 (mobile), ADR-038 (git audit trail, dormant), ADR-041 (timeline sync), ADR-044 (task detail / status query), ADR-106 §6 (agent runs).

---

> **Source:** [cmd/kanban-app/](../cmd/kanban-app/)
