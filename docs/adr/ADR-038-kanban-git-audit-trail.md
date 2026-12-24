# ADR-038: Kanban Task GUID → Git Commit Audit Trail

## Status: ACCEPTED; trailer hook built 2026-12-22 (dormant 2026-10-27 to 2026-12-22)

2026-12-22 (Stevie's ruling: "Install the hook"): the hook exists and is
installed per clone with `make install-hooks`. `scripts/git-hooks/commit-msg` writes `Task: <guid>` when the
author states a card (`KANBAN_TASK=<guid>`, or `git config
branch.<branch>.kanbanTask <guid>`); it never guesses one and never blocks a
commit. `scripts/kanban-git-link.sh` passes commit values to psql as
variables (it pasted the subject into the statement before) and has
`--print`. How to use both: `wiki/Service-Kanban-App.md`, "What the GUID is
for". The paragraph below is the 2026-10-27 status, kept as written; the
agent-run link it describes stays.

Dormant since 2026-10-27 (S-CHAMPION-HARDENING Step 222): the
`zhen_agent_runs` row (migration 032; `branch` = `zhen/<card>`, `card_id`)
links every agent commit to its card, and the Kanban card modal shows that
run (branch, review note, review reason; migration 038). The post-commit
trailer hook was never installed; `scripts/kanban-git-link.sh` stays as a
manual scanner and the `commits` column and modal list stay. Revive the
hook only if human commits need the link.

## Date: 2026-04-05
## Decision Makers: Stevie Bellis (Principal), Claude (Advisor)

---

## Context

Every Kanban task has a GUID. Every git commit has a hash. Linking them
creates an audit trail: which commits delivered which tasks. This enables
traceability from requirement → implementation → verification.

## Decision

Add a `commits` JSONB column to `kanban_tasks`. When committing, include
the task GUID in the commit message trailer. A post-commit hook or periodic
scanner maps commit hashes back to task GUIDs in PostgreSQL.

### Commit Format

```
feat(wotan): add replication proto

Task: f543319f-c65d-484d-b074-a66cf619b66c
Co-Authored-By: Claude Opus 4.6 (1M context) <noreply@anthropic.com>
```

### Schema

```sql
ALTER TABLE kanban_tasks ADD COLUMN IF NOT EXISTS commits JSONB DEFAULT '[]';
-- Each entry: {"hash": "abc123", "message": "feat(...)", "date": "2026-04-05T..."}
```

### Scanner

`scripts/kanban-git-link.sh` runs periodically or as post-commit hook:
1. `git log --format='%H %s' --grep='Task:' | extract GUID + hash`
2. UPDATE kanban_tasks SET commits = commits || new_entry WHERE guid = $1

### API

- `GET /api/v1/tasks/:id` — includes `commits` array in response
- Detail modal shows linked commits with hash (click to copy)

## Consequences

### Positive
- Full audit trail: task → commits → code changes
- Searchable: "which commits implemented this feature?"
- Reverse lookup: "which task does this commit belong to?"

### Negative
- Requires discipline: include `Task: <guid>` in commit messages
- Scanner needs periodic execution (hook or cron)
