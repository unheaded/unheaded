# Zhen Audit

Both brains (Claude through `zhen-claude`, the local model through `zhen-agentd`) record what they do in the same two places. Records carry counts, cost, timing and hashes, **never prompt, response or tool input text**.

## Where records go

| What | Where | Writer |
|---|---|---|
| One row per model request (either brain) | `unheaded_ops.llm_requests` (migration 030, append-only) | `ops_writer` |
| One event per tool-gate decision | `unheaded_ops.audit_events` (migrations 022, 078; pkg/audit taxonomy, hash-chained: "The chain" below) | `zhen-agentd` as `audit_writer`, `zhen-claude` as `audit_writer_claude` (078); no other login |
| Live view of both | Wotan topics `zhen.llm.requests`, `zhen.audit.toolcalls` (JSON, at most 4 KiB) | `zhen-claude`, `zhen-agentd`, `zhen-eval` (allowlisted in `configs/wotan.yaml`) |
| Champion's own action log | `unheaded_app.zhen_actions` (ADR-019), unchanged | `app_zhen` |

The Well is the record; Wotan is the live view (its store is memory only).

## Turning it on

| Binary | Flag | Environment (never a flag value) |
|---|---|---|
| `zhen-claude` | `-audit-well`, `review` | `WELL_AUDIT_DSN` (unheaded_ops as `audit_writer_claude`) for the audit trail; `-audit-well` also `WELL_OPS_DSN` (as `ops_writer`) for `llm_requests` |
| `zhen-claude` | `-audit-wotan` | `WOTAN_ADDR` (Wotan HTTP `host:port`, e.g. `127.0.0.1:18000`) |
| `zhen-agentd` | `-audit-well`, `-audit-wotan` | `WELL_AUDIT_DSN` (as `audit_writer`); `WELL_OPS_DSN` only for `llm_requests` rows; `WOTAN_ADDR` |

A flag without its variable stops at startup (exit 2 for `zhen-claude`).

**Well down = read-only.** If `zhen-claude -audit-well` cannot reach the Well (or its 022/030 tables), the run continues read-only: `write_file`, `patch_file` and the Kanban writes are not offered, and a `read_only` log line says why (ADR-019: no actions without an audit trail). `zhen-agentd` warns loudly and keeps its `zhen_actions` trail.

**The packaged `zhen-agentd` unit** (`deploy/systemd/zhen-agentd.service`) has `-audit-well` as a switch in its env file, off: without a login the daemon exits at its start. Until it is on, the packaged daemon's gate decisions are in `zhen_actions` only, which its own login can change. On west it is on since 2026-12-26. The operator sets, once migration 078 is applied:

1. `AUDIT_WRITER_PASSWORD` in the Well's secrets, then `scripts/well/set-role-passwords.sh`.
2. In `/etc/zhen-agentd.env`: `ZHEN_AUDIT_WELL=true` and `WELL_AUDIT_DSN`, `unheaded_ops` as `audit_writer`. That login can add a row at the end of the audit trail and do nothing else in `unheaded_ops`; it cannot read one.
3. Only for `llm_requests` rows as well: `WELL_OPS_DSN` as `ops_writer`, which may write every table there. Left out, there are none. It does not stand in for `WELL_AUDIT_DSN`. The overnight unit needs both in its own env file.

Writes are queued (1024 records per sink) and never block a model call. A full queue drops and counts (`zhen_audit_dropped_total{sink}`); a refused write is counted (`zhen_audit_errors_total{sink}`) and logged. Either is the alert `ZhenAuditRecordsLost` (the digest; label `reason`: `dropped`, or `refused` by the Well). It sees `zhen-agentd` only: nothing scrapes a `zhen-claude` run or the overnight worker, whose own log says it.

## Fields

`llm_requests`: `occurred_at`, `source_service` (zhen-claude, zhen-agentd, zhen-eval, zhen-mcp), `backend` (claude, local), `model_requested`, `model_served`, `conversation_id`, `iteration`, `task_family`, `route_reason` (local_first, escalated_check_fail, escalated_parse_fail, escalated_refusal, claude_direct, local_only, manual), `stop_reason`, token counts, `cost_nano_usd` (0 for local), `reserved_nano_usd`, `duration_ms`, `redactions`, `sent`, `error` (512 B max).

`audit_events` for a tool call: `event_type='authorization'`, `action='tool_call'` (Phase 2 adds `confirm_issue`, `confirm_approve`, `confirm_deny`, `confirm_expire`), `outcome` success / pending / failure, `actor_id` `claude-api/<model>` or `zhen-local/<model>`, `actor_type='model'`, `resource_type='tool'`, `resource_id` = tool name (or `invalid` if it is not `^[a-z0-9_.-]{1,64}$`), `source_service`, `request_id` = conversation. `details`: provider, decision, reason (512 B), `input_sha256`, input/output bytes, truncated, pending, redactions.

## The chain

`audit_events` is a hash chain: each row holds the hash of the row before it. This is what it proves and what it does not.

| | Version 1 (022, before migration 078) | Version 2 (078, `pkg/audit/chain`) |
|---|---|---|
| Covers | id, time, type, action, outcome, details, the row before | every column: also who acted, on what, from where, the severity, when the Well took it, the row's place |
| Hash | SHA-256, fields joined by `\|` | SHA-384 (ADR-159), each field with its name, whether it is NULL, and its length |
| Order | by time; two writers at once could follow the same row (a fork) | `chain_seq`, from 1, no gaps; one lock for every writer |

A row says its version in `hash_version`; NULL is version 1. Old rows are never rewritten, so **who acted in a version 1 row is not proven by the chain**. The first version 2 row follows the last version 1 row, so the old rows cannot be removed unseen.

**What it proves.** That the rows from the first to the last are the ones that were written, in that order: a field changed, a row taken out, put in or moved, or a second row after the same one is found and named.

**What it does not.**

- That a record is true, or that nothing was left out. **Whoever holds `audit_writer` or `audit_writer_claude` can write an event in anybody's name**, a person's approval too, with any `occurred_at`; it can only say that it comes from that login's own program (`zhen-agentd`, `zhen-claude`). `recorded_at` is the Well's own clock. The writer says what happened; a program that never writes leaves no gap. A record the queue dropped is the alert above, not a gap.
- That the tail is there. Rows cut off the end leave a whole, shorter chain.
- That the chain was not written again. Whoever can write as the table's owner can change a row and hash every row after it anew.
- Anything against root on this host. Root can rewrite the table, the anchor below and the program that checks them, together. `docker exec` into the Well needs no password.

For the second and third there is an **anchor**: what the last whole check saw (the newest row's place and hash, the counts, one hash over all version 1 rows), in a file only the checking account writes, and in the journal. What was written after the last anchor can be written again unseen until the next one, a day at most. It finds an accident, a restore of an old backup, or someone who holds a login to the Well and nothing else. It is not a second record. **Only a copy of the events that has left the host settles the rest**: [[Audit Stream|Audit-Stream]], built and not installed yet. A row carries all that such a copy needs to be judged on its own (its place, the row before, its hash), and `unheaded-cli audit verify --events FILE` runs the same check over such rows, one JSON object a line (`chain.Row`), with no database. A program that checks them as they come gives `chain.Verify` the end of what it has checked (`Options.After`), so a day's file can be judged after the one before it.

### Checking it

```bash
WELL_PASSWORD_FILE=... unheaded-cli audit verify      # as audit_verifier; WELL_HOST, WELL_PORT as everywhere
unheaded-cli audit verify --events rows.jsonl         # a copy, no database
```

Exit 0 whole, 1 broken, 2 it could not look. `-o json` gives the report. It reads one snapshot to its end, ten rows at a time, names the first hundred breaks of each kind that nobody has accepted and counts all of them, by kind, as `audit_verifier` (migration 078), which may read this table and nothing else.

`unheaded-audit-chain.timer` runs it daily at 03:05 as `unheaded-audit-chain` (uid 16767; on west since 2026-12-26; the unit's header says how to install it) through `platform-schedule.sh`: `unheaded_schedule_last_exit_code{schedule="audit-chain"}` is the verdict.

| Break | Meaning |
|---|---|
| `changed` | the row's contents do not give its hash, or it was hashed anew and the next row names the old hash |
| `missing` | rows are gone before this one |
| `inserted` | a row that follows no row, or stands where another one does |
| `fork` | two rows follow the same one: two old programs at once, or a row put in with a hash made for the place |
| `order` | a row stands elsewhere than it was written |
| `version` | a hash version this program does not know, or version 1 after version 2 began: no login can write that since 078, only the owner |
| `unreadable` | a row whose contents cannot be read: a time outside the years 1 to 9999, details nested deeper than 40 or over 1 MiB as text, a number past 1e41; in a file of events also a key given twice or half a character. No program of ours writes one and 078 takes none; a row from before it, or the owner's hand, can be one |
| `cut` | the anchor saw more rows |
| `rewritten` | the anchor saw another hash at that row |
| `legacy-changed` | the version 1 rows are not those the anchor saw, who acted included |

### AuditChainBroken

The daily check exited 1. In the digest, not a page: what it shows is done already.

1. `journalctl -u unheaded-audit-chain -n 40`: the first row, how, and its mark. Run the check by hand; a second run that says the same rules out a passing cause.
2. `version` with a recent row: only the table's owner or a superuser can have written it.
3. `cut`, or `missing` at the start: was the Well restored from a backup, or a partition dropped? After a restore, move the anchor aside (`/var/lib/unheaded-audit-chain/anchor`); the next whole check begins a new one.
4. Anything else: compare the row with the newest backup from before it changed ([[Well Backups|Well-Backups]]), and treat it as an intrusion until it is explained. Do not repair the row: a repair is one more change.
5. Explained: add its mark and the reason to `/etc/unheaded/well/audit-chain-accepted`. The mark is this break of this row, as it is: the same row changed again has another, and so has a cut that goes deeper or that new rows were written after. It holds the hash of the row before too, so nothing before an accepted break can be written again behind it. So take the mark of a `cut` from the newest run. Accepted breaks stay in every report and do not count against its hundred.

### AuditChainNotChecked

Three days without a whole verdict, and not because the chain is broken: the Well was down, `audit_verifier` has no password, the anchor or the accept file cannot be read, or the timer is off. `journalctl -u unheaded-audit-chain`.

### Writing to it

Any program that writes `audit_events` goes through `pkg/audit/storage`, and that through two functions of the table's owner: `audit_chain_head()` locks the table against other writers until the commit and gives the end of the chain, `audit_chain_append()` takes a row there and nowhere else, with the Well's own time. A writer waits at most `WELL_AUDIT_LOCK_TIMEOUT` (5s; 1ms to 30s) and the event then counts as refused. Readers are never held up and cannot hold the lock. A program that stops between the two calls loses the lock after 3 seconds. That bound is the login's own to lift: somebody who has stolen one of the two logins can hold the lock and stop every writer for as long as the connection lives; each event is then refused after 5 seconds and counted, `log_lock_waits` names the holder, and `pg_terminate_backend` ends it. A program held up so long tries once more, so its record is not lost.

**No other login can write there.** `ops_writer`, which a dozen programs use, lost its INSERT with 078. A program from before it is refused at every record: `permission denied for table audit_events` (42501). An old `zhen-claude` logs `audit_sink_error` and goes on, its `review` says that the audit row was not written; an old `zhen-agentd` counts it (`zhen_audit_errors_total{sink="well"}`). A new program with the wrong login, the other program's too, says so at its start and names the variable: `zhen-claude` then runs read-only, `zhen-agentd` without a trail (`zhen_audit_trail_up` 0).

### No content keeps a record out

A model chooses part of what a record says, and PostgreSQL refuses a text with a NUL, bytes that are no UTF-8, a value a CHECK does not list, or an indexed text that is too long. So a row is made of the event that the table takes, before it is hashed (`chain.RowOf`), and the same event always gives the same row. What had to be written otherwise shows:

| In the event | In the row |
|---|---|
| a NUL, a byte that is no UTF-8 | `\x00`, `\xff`: `\x` and two lower-case hex digits, one byte each |
| a text that already reads so (`\x00` as four characters) | its backslash as `\x5c`: `\x5cx00`. Every `\xNN` therefore reads back as one byte, and any other backslash is itself |
| a text over 1,024 bytes (the signature: 16,384) | its beginning, then `\x5c(cut: N bytes, sha384 ...)` |
| in `details`: NaN, infinity, a number of over 64 characters or outside 1e-20 to 1e20 | `{"unstorable": "number", "value": "NaN"}` |
| in `details`: a string over 8,192 bytes; a value nested deeper than 32, of more than 5,000 parts, or too large for the row | `{"unstorable": "too long"}` or `"too large"`, with `bytes` and `sha384`; the largest go first, so a short value beside it stays |
| in `details`: raw JSON, a value that has no JSON | `{"unstorable": "raw JSON", "value": ...}`, `{"unstorable": "value of type ...", "error": ...}` |
| a key of its own named `unstorable` | `\x75nstorable` |
| a type, severity or outcome that is not listed, an empty action, a time outside the years 1 to 9999 | `system`, `warning`, `failure`, `unknown`, the time the Well took it; what was given is in `details.unstorable` by the column's name |
| an id that is there already | the id and `\x5c(again, row N)` |

`WELL_AUDIT_MAX_DETAILS` (65536 bytes; 4096 to 131072) is the size of `details`. Before that, the sinks cut a reason, an id or a name to a fixed length; `details.cut` then has the size and SHA-256 of the whole, by field, and of a tool name that is no plain identifier (`resource_id` is `invalid`). The columns of `llm_requests` and `zhen_actions` get the same escape, shortened to their width; `zhen_actions.parameters.unstorable` keeps what did not fit.

A gate decision that `zhen_actions` refuses is an audit event all the same. Until 2026-12-26 it was in neither: a caller's name of more than 20 characters was enough.

### When the Well does not take a record

The cause is then not the content: the Well is down, slow, or without a role. The record is counted and logged. Whether the action still happens:

| Refused | Goes on |
|---|---|
| Any change through the Champion whose own row in `zhen_actions` cannot be written (`ErrAuditUnavailable`): files, cards, runbooks, reverts, memories, the schedule, a model switch. In `zhen-agentd` with `-action-store=pg` | A gate decision's row, and reads: they are counted (`champion_audit_write_failures_total`) |
| A change of a file or card whose state before it cannot be read or, with `-action-store=pg`, kept in `zhen_action_snapshots`. The answer says that nothing changed. In `zhen-agentd` and the executor | |
| `zhen-claude -audit-well` that finds no Well at its start: read-only for the whole run | The Well lost during a `zhen-claude` run: the change is made, the record is lost and counted. Its Champion has no action log |
| A write that needs a person, when the queue cannot be written | `zhen-agentd -audit-well` that finds no Well at its start: no audit trail until its next start. `zhen_audit_trail_up` is 0, and the ticket `ZhenAuditTrailMissing` says so |
| An approved call: the executor claims it in the Well first, and does not start without `-action-store=pg` and an auditor; with `-audit-well`, not without the Well's trail either. The whole daemon then does not start (systemd tries for a quarter of an hour, then a person has to) | **Every `audit_events` row.** It is queued and written after the action, so its loss stops nothing: a full queue, a refused row, or up to 1,024 records when the program is killed |

Retention only measures the table (class `audit-events`); no row is deleted. Dropping old partitions one day would show as `missing` at the start until its mark is accepted.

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

`scripts/well/test-audit-chain.sh` (throwaway server): a fuzz target stores 4,000 events of any content as one row each (`WELL_TEST_FUZZ`), `audit_writer` can add and nothing else, two processes of ten writers make one chain, every column changed by the owner with the triggers off is found, each kind of break is named, and the command's exit codes, the anchor and the daily run. Registered there too.

---

> **Source:** [ADR-104](../docs/adr/ADR-104-zhenai-claude-api-bridge.md) · [S-TWO-BRAINS plan](../docs/battle-plans/S-TWO-BRAINS-battle-plan.md) Phase 1 · `db/migrations/030_ops_llm_requests.sql` · `db/migrations/078_ops_audit_chain_v2.sql` · `pkg/claudebridge/audit_sinks.go` · `pkg/audit/chain`
