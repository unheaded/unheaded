# Zhen Agents

`zhen-agentd -worker` turns a Kanban card into a local `zhen/<card>` branch for Stevie to review. The card lives in the Well (`unheaded_app.kanban_tasks`); the worker reads it there, never from a file or the binary. Nothing is pushed, ever.

## Handing Zhen a card

A card is worked only when Stevie hands it over:

- `owner` is `zhen` (the agent never touches anyone else's cards);
- an operator handed it over: **Hand to Zhen** in the card modal (`POST /api/v1/tasks/{id}/zhen-opt-in`, an operator's own login, never a service token or a Wotan message). The press names the card text it read and is refused if the card has moved on; it records the title and description, so an edit to either needs doing again; `DELETE` takes it back. An API key is not a login;
- `status` is `todo`, `type` one of `task`, `tech-debt`, `bug`, `docs`; not deleted or archived;
- the description holds one fenced `zhen` block:

````
The constructor leaves the map nil; fix NewRegistry.

```zhen
family: repo-task
check: fixture-check
path: eval/two-brains/live/go-nil-map
max_claude_usd: 0.25
```
````

| Key | Meaning |
|---|---|
| `family` | routing family in `configs/zhen-routing.yaml` (an unknown one uses `default`) |
| `check` | a key of `configs/zhen-checks.yaml` (`go-test`, `py-unittest`, `shellcheck`, `fixture-check`, ...); the only thing the worker runs, in the `run_check` sandbox (no network; home and `/run` empty, so no Docker or LXD socket) |
| `path` | the check's path, relative to the repository; a Go `/...` pattern is fine; never absolute, `..`, `.git` or an option |
| `max_claude_usd` | optional; lowers the family's per-task Claude budget, never raises it (over the family cap: the card is skipped) |

The block is parsed strictly: an unknown key, a second block, a check that is not allowlisted, or a description over 16 KiB, and the card is skipped (logged with the reason), never guessed at. The rest of the description goes to the model as untrusted data between `<<<CARD` and `CARD>>>` markers; the card title becomes the commit subject on one line.

A budget below about $0.15 leaves room for only one Claude request at the worst-case reservation (see Spend below); `$0.25` fits a short tool loop.

## What the worker does

1. Claims the card in `unheaded_app.zhen_agent_runs` (migration 032): one active run per card, a 30-minute lease renewed every 5 minutes; the card moves to `in-progress`.
2. Adds a worktree from local `develop` at `~/.cache/unheaded/zhen-worktrees/<card>` on branch `zhen/<card>` (the agent root must be outside the checkout; the worker refuses to start otherwise).
3. Runs the routed loop in process (`pkg/zhenroute`, [[Zhen Routing|Zhen-Routing]]): the local model drafts, the check judges in the sandbox, a failing check escalates to Claude within the caps. Writes inside the agent worktree need no per-call approval (branch-sandbox mode, ADR-019 amendment, accepted 2026-11-03): the review gate is the branch.
4. A passing check: commits as `Zhenai <zhenai@unheaded.invalid>` (committer: the repo's identity; unsigned; no git hooks), with trailers `Zhen-Card`, `Zhen-Route`, `Zhen-Run`, and `Co-Authored-By: Claude ...` when the Claude leg ran. New files in a hidden top-level directory (`.config/`, `.cache/`) are tool leftovers and are never committed. The card moves to `review` (progress 90) with the branch in its `commits` list.
5. A failing check, no change, or an infrastructure error: the run is `failed`, the card goes back to `todo`, the worktree is kept. A card gets 2 attempts (the second on `zhen/<card>-2`), then the worker leaves it alone. Such a card does not hide the ones behind it: a poll reads the opted-in `todo` cards oldest first, up to `-scan-cards` (5000), and looks at the first 100 that have an attempt left. Reaching either bound without a card to take is logged as `worker_scan_full`.

One card at a time. Every claim, card move and run outcome is an `audit_events` row (`actor_type` `service`) and a `zhen.agent.runs` message on Wotan; every model request is an `llm_requests` row ([[Zhen Audit|Zhen-Audit]]).

## Reviewing

Each run leaves a note at `~/.local/state/unheaded/zhen-reviews/<branch name>.md` (outside the repo, 0600): route, attempts, escalation, check output tail, Claude cost, diff stat, and the commands below.

```bash
zhen-claude review list
zhen-claude review show <run>
git log --stat develop..zhen/<card>
git switch develop && git merge --no-ff zhen/<card>      # your merge
zhen-claude review accept <run> [-reason "..."]          # refused until the head is in develop
zhen-claude review reject <run> -reason "..."            # card back to todo
```

`review` needs `WELL_APP_ZHEN_DSN` (the runs and cards) and `WELL_AUDIT_DSN` as `audit_writer_claude` (one `audit_events` row per decision, `actor_type` `human`). Decisions are one-way. Accept and reject remove the worktree and keep the branch: rejected diffs are training data for the flywheel. Worktrees of abandoned, failed and cancelled runs are removed by the worker after 7 days; their branches stay.

## Running it

```bash
export WELL_APP_ZHEN_DSN=...   # unheaded_app as app_zhen (your shell, never the repo)
export WELL_AUDIT_DSN=...      # unheaded_ops as audit_writer, for -audit-well (zhen-claude has its own login)
export WELL_OPS_DSN=...        # unheaded_ops as ops_writer, for llm_requests rows
zhen-agentd -worker -once -project-root ~/tmp/unheaded -claude fake -audit-well   # one card, then exit
zhen-agentd -worker -claude live -effort low -daily-cap-usd 2 -audit-well          # poll every 60 s beside the HTTP API (needs AUTH_ENABLED=true + AUTH_API_KEYS, or -no-auth on loopback)
```

`-claude fake` never calls the API: a route that needs Claude ends with the check's verdict on the unchanged worktree. `-claude live` uses `ANTHROPIC_API_KEY` from the environment and the zhen-claude spend ledger (`-ledger`, `-daily-cap-usd`).

## Spend

The bridge reserves every request's worst case before sending it (input estimated from the body, plus `max_tokens` priced at the routed model when fallbacks are off). Each request's `max_tokens` is fitted to what the family cap has left (`Ledger.FitMaxTokens`, at least 1024 for routed legs), so a tool loop's later requests still fit; before S-CHAMPION-HARDENING Phase 5 the first request took about 70 % of the cap and every leg stopped after one request (F-23). When the cap stops a Claude leg that already changed files, the check still judges them.

## Stopping it

Stop the process (SIGTERM: the card in flight is cancelled, nothing partial is committed, the card goes back to `todo`). In overnight mode, `touch ~/.local/state/unheaded/zhen-agentd.stop` does the same at the next check (remove the file before the next night). The full procedure is the runbook `runbooks/observe/zhen-overnight-abort.yaml`; `scripts/zhen-morning-report.sh` prints what the night did.

## Confirmations and the scheduler (S-CHAMPION-HARDENING)

A confirmation token is bound to the principal that asked for the write: only the same principal (or `queue:stevie` through `zhen-claude confirm approve`) can redeem it, and a `-no-auth` agentd cannot redeem any (403). With the Zhen UI's single API key, all UI users share one principal; per-owner `uhk_` keys separate them.

### Signed approvals (M-218.5, built, off)

zhen-agentd queues writes inside its own root, which only its account can open, so `zhen-claude confirm approve` cannot run them. With `-confirm-execute` the daemon runs such a write itself:

1. `ZHEN_APPROVER_KEY=... ZHEN_APPROVER_DEVICE_KEY=... zhen-claude confirm -for-daemon approve <id>` shows the whole call escaped, asks for a typed code on the terminal, and signs the row twice: ML-DSA, and a FIDO2 security key's signature through `ssh-keygen -Y sign`, with its PIN and a touch. It refuses a session that is not at the host's own console. It runs nothing.
2. The daemon (poll `-confirm-execute-poll`, 10s) runs it only if both signatures verify, under `-confirm-approver-key` (`/etc/unheaded/zhen/approver.pub`) and one of `-confirm-device-keys` (`/etc/unheaded/zhen/approver-devices.pub`, one to four keys made with `-O application=ssh:zhen-approval -O verify-required`), both files root's and writable by nobody else; they are no older than `-confirm-max-age` (10m), and cover this id, root, tool, hash, emitter and approver. Only `write_file`, `patch_file` and `revert_action` (below), only in `-project-root`, which must be this account's and closed to writes by others. The Champion's gate runs again.
3. The call is claimed first (migration 062) and never run twice. A crash after the claim leaves the row approved and claimed, for a person to look at.

The status alone is not trusted: every service of Zhen's logs in as `app_zhen`, and `app_zhen` may set it. Metric: `zhen_agentd_confirm_executed_total{outcome}`. **Off until an independent security review** (Stevie, 2026-11-24): `docs/security/zhen-executor-review-brief.md`. Reviewed 2026-12-02 (`~/tmp/zhen-executor-review-2026-12-02.md` on west): the gate held; all nine findings are fixed on `feat/zhen-executor` (2026-12-02/03). It stays off until a second independent review and Stevie's word.

What the executor needs, or it does not start: `-action-store=pg` (its writes on the Well's record), `-audit-well` or `-audit-wotan`, and its own Well login, `WELL_ZHEN_EXEC_DSN` as `app_zhen_exec` (migration 064; password `APP_ZHEN_EXEC_PASSWORD` through `scripts/well/set-role-passwords.sh`), which it checks with `SELECT current_user`. Only that login claims a signed approval or marks it executed, failed or refused; `app_zhen` cannot, so no other Zhen service can make the Well say a signed call ran. Each approval names this Kingdom (`/etc/unheaded/zhen/deployment`, one name of 8 to 64 `[A-Za-z0-9._-]`, root's), and one signed for another is refused. The keys, the settings and the Kingdom's name are read again at every poll: a key removed from its file stops at the next poll, and files it cannot read stop everything. A `patch_file` approval binds the file's SHA-256 when it is queued; a file changed since is refused, and so is `old_text` found more than once. The signing screen shows who signs and for which Kingdom first, then each argument's size, lines and hash before its text; a call over 64 KiB is not offered. Every refusal, claim, run and failure is an audit event (`exec_refused`, `exec_claimed`, `exec_executed`, `exec_failed`) with the approver, the signing time, the security key's fingerprint and the device mode; a row whose signatures do not hold ends `refused` (not `failed`) and pages at once (`ZhenApprovalRefused`); a row whose signatures hold but which is too old (`-confirm-max-age`) or past its expiry when the executor reaches it ends `lapsed` (`exec_lapsed`, a warning, no page), so a restart after an outage does not look like an intrusion. Every signature is checked before the age, so a forged row cannot pass for a lapsed one. Each write saves a snapshot in `zhen_action_snapshots` first, and writes through a temporary file renamed over the old one, so a failed write leaves the old file whole. Each snapshot records whether the file was there before the write, so a write can be reverted.

**On west (2026-12-11):** migrations 062, 064 and 067 are applied and `app_zhen_exec` has its password. zhen-agentd and zhen-claude are the develop builds (`b12d8e02`), and the executor is off: no unit passes its flags. To switch it on, Stevie still provides: the Kingdom's name in `/etc/unheaded/zhen/deployment`, the approver's key and the security key's handle (`ZHEN_APPROVER_KEY`, `ZHEN_APPROVER_DEVICE_KEY`), the unit's `-confirm-execute`, `-action-store=pg` and audit flags with `WELL_ZHEN_EXEC_DSN`, and his word after the second review.

#### Reverting a write (built 2026-12-10, review 2026-12-07 F1)

`ZHEN_APPROVER_KEY=... ZHEN_APPROVER_DEVICE_KEY=... zhen-claude confirm revert <action-id>` asks the daemon to put back one of its file changes. The action id is the `zhen_actions` row of the write. The command reads that action's snapshot row through the person's own Well login, and only a row the executor's own login wrote: the Well stamps every snapshot row with the login that inserted it (`written_by`, migration 067), and every Zhen service can insert rows as `app_zhen`, so no such row is ever offered or run. It refuses an action with no executor row or with more than one, a change that is not a file, and a file outside the daemon's root (`-daemon-root`, default `/var/zhen/projects/default`). It then queues a `revert_action` row and signs it as `-for-daemon approve` does. The signed call names everything the revert depends on: the action, the snapshot row, the path, the SHA-256 of the bytes that go back (or that the file is removed), and what the file must be now (its SHA-256, or absent). The signing terminal shows these in words before the typed code. `-for-daemon approve` will not sign a `revert_action` row found in the queue, the unsigned `approve` never runs one, and no model can ask for one: Zhen's tools do not include it, and no pending token is made for it.

The executor runs it through `RevertAction` (`pkg/champion/write.go`), reading the named row through its own login and refusing it unless it is a row that login wrote and every signed fact matches it. Then come the gates a write has: an audit row first (`file.revert`), the path validator and its denied patterns, the size cap, the reads and writes beneath the sandbox root with no symlink, and a snapshot of the revert itself before anything changes, so a revert can be reverted. It restores the write's own bytes and nothing else:

- the file must hash to what the write left (and to the signed hash), or the row ends `failed` and the file is untouched; a second revert of the same write is refused the same way;
- a write that created the file is reverted by removing it (a regular file only; its directory stays);
- a snapshot from before 2026-12-10 with an empty `before` is refused, because an empty file and an absent one cannot be told apart; restore that one by hand.

The other way is the API behind a security key (ADR-157, `cmd/zhen-agentd/revert_api.go`), off until `ZHEN_REVERT_FRONTS` names a front: [[Security-Keys]], "Reverting an executor write".

**The approver key signs approvals and nothing else.** Make it for this alone (`unheaded-keygen -algo mldsa87`), never reuse a runbook-manifest, evidence, drift or Wotan key: the purpose string (`zhen-approval-v2`) keeps these signatures apart from others made with the same key, but a key that signs other things in other tools is a key more people and programs can reach.

**The per-action security key is a setting** (ADR-156 S1): `per_action_device_signature` in `/etc/unheaded/zhen/start.yaml`, root's and writable by nobody else (`-confirm-start-config`). Missing, or anything but an explicit `false`, means every approval needs the key. With `false` (this lab, Stevie 2026-11-27) the approver's ML-DSA signature alone is enough, typed at a terminal; a device signature that is there must still hold. **With the key off, root on west can approve with no person at all**: the approver's key is a file on that host (known limit 1). Turn it on wherever that matters.


(West since 2026-12-24: the schedule file is the repository's, with no job; the scheduler has been paused since 2026-11-12, and the daemon's own copy of `runbooks/` under `/var/zhen/projects/default` is of that day and carries no seal, so a live run is refused there whatever its approval.) `zhen-agentd -scheduler` runs approved runbooks (`metadata.status: approved` with `approved_by` and `approved_at`; a job naming any other runbook is held, not run, and listed with the reason; a runbook with no status counts as unapproved since 2026-12-24) on the cadences in `/etc/unheaded/zhen/schedules.yaml` (`configs/zhen-schedules.yaml`): each run goes through the Champion gate, makes one `scheduled-run` Kanban card and one `zhen_agent_runs` row (mode `scheduled`), and a failed run (including a failed `verification:` section) sends its card to review. Jobs change through `/api/v1/scheduler/{add,remove,pause,list}` (mutating tool `schedule_update`); a pause or a remove also holds for jobs due at the same tick that have not started; the heartbeat gauge feeds `ZhenSchedulerStalled`. The Python scheduler is retired (ADR-028 superseded).

## Overnight mode

`zhen-agentd -worker -overnight` works cards inside a window, writes a morning report and exits. The user units `deploy/systemd/user/zhen-agentd-overnight.{service,timer}` start it at 01:00 for the window 01:00-07:00. Shipped not enabled. **On west since 2026-12-24 (Stevie): on, with the local model only.** Three host settings, none in the repository:

- `~/.config/systemd/user/zhen-agentd-overnight.service.d/local-only.conf` runs it with `-claude fake`: no API call, no spend, and the env file holds no Claude key. A card whose family routes to Claude ends with its check's verdict on the unchanged worktree. The same file sets `TZ=America/Chicago`.
- `zhen-agentd-overnight.timer.d/chicago.conf`: `OnCalendar=*-*-* 01:00 America/Chicago`. West runs on UTC, where 01:00 is the evening.
- The model is not started at boot. `unheaded-llama-night.timer` (00:57, same zone) starts `unheaded-llama` for the night and stops it after the run, unless it was already running (`scripts/llama-night.sh`; `ZHEN_NIGHT_USER` in `/etc/unheaded/llama-night.env`).

Nothing is worked until an operator presses **Hand to Zhen** on a card. The worker's bus key is the operator's own copy of the `zhen-agentd` identity (`AUTH_KEY_FILE` in the env file). Wotan also asks for a client certificate (ADR-168): the env file names a pair that the operator can read, in `UNHEADED_TLS_CLIENT_CERT` and `UNHEADED_TLS_CLIENT_KEY_FILE`.

```bash
# enable (the env file is yours, 0600, outside the repo: ANTHROPIC_API_KEY, WELL_APP_ZHEN_DSN, WELL_AUDIT_DSN, WELL_OPS_DSN, LLAMA_URL)
make build-zhen-agentd
systemctl --user link ~/tmp/unheaded/deploy/systemd/user/zhen-agentd-overnight.{service,timer}
systemctl --user daemon-reload && systemctl --user enable --now zhen-agentd-overnight.timer
systemctl --user list-timers | grep zhen
# disable
systemctl --user disable --now zhen-agentd-overnight.timer
# stop tonight's run now
touch ~/.local/state/unheaded/zhen-agentd.stop
```

Before every card the night checks, in order, and stops with a typed reason written into the report:

| Check | Default | Stop reason |
|---|---|---|
| stop file | `~/.local/state/unheaded/zhen-agentd.stop` | `stop_file` |
| window | `-window 01:00-07:00` (local time; may cross midnight) | `window_end` (`outside_window` if started outside it) |
| cards per night | `-max-cards 5` | `max_cards` |
| Claude spend | its own ledger `~/.local/state/unheaded/zhen-claude/spend-overnight.json`, `-daily-cap-usd 3` (never the interactive ledger) | `spend_cap` |
| infrastructure failures | 2 in a row (a failing check is the model's failure and does not count; a poll that worked and found no card ends the row) | `infra_failures` |
| SIGTERM / SIGINT | | `signal` |

Three conditions defer a card to the next poll instead of stopping the night:

- **memory floor**: `MemAvailable` (from `/proc/meminfo`) must be at least 2 GiB plus one check's `MemoryMax` (2G), 4 GiB in all. Swap is never counted: fitting in swap is how this box livelocks. `ZHEN_MEM_FLOOR_BYTES` can raise the floor, never lower it.
- **GPU lease** (below) held exclusively.
- **a critical alert firing** (ADR-147 D2 = B, `pkg/critalert` on `alerts.critical`), for every worker run, interactive or overnight. The tracker rides the `-audit-wotan` client (the overnight unit passes it, with `WOTAN_ADDR` in its env file; it reads the topic over gRPC, on port 18001 of that host unless `WOTAN_GRPC_ADDR` says otherwise). A fresh tracker has heard nothing and Wotan replays nothing, so the worker also waits until the first `alerts.critical` message (alert-mailer sends a snapshot every 5 min; `-worker -once` right after start is therefore deferred); 15 min with nothing heard is unknown and runs go ahead, as for Sword and chaos-controller. Without the client zhen-agentd logs `critical_alert_hold_off` once and runs go ahead. The morning report counts these deferrals as `critical_alert`, apart from `gpu_lease`.

Privacy is forced to `strict` (no Kingdom-ops tool result leaves the host while nobody watches).

The morning report is `~/.local/state/unheaded/zhen-reports/<date>.md` (0600): the stop reason, cards tried, succeeded, failed, cancelled and deferred (by reason), Claude spend against the cap, escalations, every run's branch and note, and the review commands. A counts-only summary goes to Wotan `zhen.agent.report`.

## One GPU: forge training and the worker

The RX 7700 XT (12 GB) cannot hold a served model and a Gemma-4 training run at once. One lease decides who has it: an `flock` on `$GPU_LOCK` (default `$XDG_RUNTIME_DIR/unheaded/gpu.lock`), `scripts/lib/gpu-lease.sh` in shell and `pkg/gpulease` in Go.

| Who | Lease |
|---|---|
| each llama-server request (`pkg/localllm`: worker, `/ask`, summariser) | shared, for the call (waits up to 10-30 s) |
| `scripts/switch-model.sh` | exclusive, for the whole swap |
| `scripts/forge-train.sh` (in `unheaded-forge` since 2026-11-04) | exclusive, for the whole run: stops llama-server first and loads `FORGE_RESTART_MODEL` (default `qwen-7b`) after, through `switch-model.sh` and its fit check |

The worker never starts, stops or swaps a model. Finding the lease held, it defers the card (no claim); a lease taken mid-card cancels that run (no attempt used, nothing committed) and the card waits for the next poll. It never escalates to Claude because the GPU is busy. A stuck lease is a stuck process: `fuser -v "$GPU_LOCK"` names it; stopping it frees the lease. Never delete the lock file.

## Limits of one /api/v1/agent/ask request

`-ask-max-turns` (16), `-ask-max-tokens` (2048, per turn) and `-ask-max-k` (20) are the most a request may name; more is 400. The model serves one call at a time, so this bounds how long one caller holds it.

## /api/v1/agent/ask and approval tokens

`/ask` runs a model loop and answers whoever called it over HTTP, which may itself be a model. Its refused-pending writes are therefore treated like any agent loop's: queued in the Well with `-confirm-queue` (the trace carries only the queue id; Stevie decides with `zhen-claude confirm`), otherwise denied. No token is returned. `-ask-tokens` restores the old behaviour for a listener no model can reach.

**`tainted`.** The gate holds a run's changes once the model has read tool output, because that text is not the person's. A caller that puts such text into `goal` itself (card titles, a file, earlier turns, live state) sends `"tainted": true`, and the run's first change is held as well. Such a run, and one that has read tool output, does not pause the scheduler or start a runbook's dry run either: both need no confirmation from a person who asks for them (`emergency stop` in the chat, `/schedule pause` in `zhen-cli`, a button), and are held when a model does. The field only makes a run stricter: `false` is the same as leaving it out, a change after an observation is held either way, and a value that is no boolean is a 400. `cmd/zhen-app` sets it on every question, so a change the model makes from the web chat always waits for a person. A daemon from before the field ignores it and holds nothing more, so roll out the daemon first, then the app.
