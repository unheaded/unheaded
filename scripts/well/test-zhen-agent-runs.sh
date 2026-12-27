#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Checks zhen_agent_runs (db/migrations/032; since ADR-149 in unheaded_zhen,
# made by 052, while the board, kanban_tasks and kanban_zhen_optin, stays in
# unheaded_app) on a throwaway PostgreSQL server bootstrapped by db/init.sh
# from the manifest, never the real Well:
#   1. the bootstrap records 032 in unheaded_app and 052 in unheaded_zhen;
#      the table belongs to well_zhen_owner;
#   2. a claim race: eight app_zhen sessions INSERT a claim for one card
#      at once, exactly one wins; a second card is unaffected;
#   3. claimed -> running -> succeeded -> accepted works, and so do
#      claimed -> abandoned, running -> failed; every other move is
#      refused (claimed -> succeeded, failed -> running, accepted ->
#      rejected, succeeded -> running, a run born running);
#   4. identity columns are immutable (owner included); a finished run's
#      outcome is fixed; a review is recorded only with accept/reject;
#      DELETE and TRUNCATE are refused;
#   5. after a run ends, the card can be claimed again;
#   6. CHECKs: branch zhen/../x, branch main, bad id, bad family; a run
#      naming no card is NOT refused here (no foreign key across
#      databases: pkg/zhenagent's Claim checks the board);
#   7. app_zhen moves a card (status, commits) and takes FOR UPDATE SKIP
#      LOCKED on it, but cannot change its title or delete it; a card with
#      runs can be hard-deleted (well-retention holds such cards instead);
#   8. pkg/zhenagent's SQL store (build tag wellint) against the same
#      server: runs as app_zhen on unheaded_zhen (WELL_TEST_ZHEN_DSN), the
#      board as app_zhen on unheaded_app (WELL_TEST_APP_DSN), cards created
#      as app_kanban (WELL_TEST_KANBAN_DSN), runs read as app_kanban on
#      unheaded_zhen (WELL_TEST_KANBAN_ZHEN_DSN); a skipped Go test counts as
#      a failure;
#   9. scheduled runs (037): born without a branch or base commit, finish
#      succeeded or failed, never take a head commit or a review; every
#      other mode still needs both; an unknown mode is refused;
#  10. app_kanban (041) reads the columns the card modal shows, not the
#      error text or the cost, and cannot write a run; kanban-app's
#      PgStore.LatestAgentRun (build tag wellint) as app_kanban;
#  11. kanban_zhen_optin (049): the board writes it, the worker only reads;
#  12. zhen_actions.status (047) takes the Champion gate's verdicts
#      (accepted, denied, denied_<reason> up to 40 characters) and still
#      refuses anything else; pkg/champion's integration tests (build tag
#      integration) and zhen-agentd's SQL memory store run as app_zhen on
#      unheaded_zhen,
#      zhen-agentd's kanban store as app_kanban; a skipped one counts as
#      a failure.
#  13. with ZHEN_APP_PYTHON set (a Python that has pytest, psycopg2 and
#      raft/runtime/requirements.txt): the web UI's memory match, the same
#      full-text statement as zhen-agentd's recall, and its any-word recall
#      over zhen_conversations run as app_zhen and rank as the app says
#      (raft/tests/test_zhen_memory_recall.py); unset, the step says NOT RUN.
#
#   scripts/well/test-zhen-agent-runs.sh [--sql-only] [--keep] [image]   # default postgres:16.15-alpine
#
# --keep leaves the server running for a demo (Step 216) and writes the
# throwaway DSNs (app_zhen on both databases, app_kanban, ops_writer; passwords that exist
# only in this container) to $KEEP_ENV (default ./qa-zhen-agent-runs.env,
# 0600). Stop it with `docker stop <name>` (printed).
#
# WELL_MIGRATIONS_DIR (default db/migrations) points the bootstrap at
# another copy of the migrations, so a provocation can be tested.
# Needs docker (sudo if not in the group).
set -euo pipefail

GO=1 KEEP=0
while (($#)); do
	case "$1" in
	--sql-only) GO=0; shift ;;
	--keep) KEEP=1; shift ;;
	*) break ;;
	esac
done
IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
N="qa-zhen-agent-runs-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
ZPW="zhen-$RANDOM$RANDOM"
KPW="kanban-$RANDOM$RANDOM"
OPW="ops-$RANDOM$RANDOM"
cleanup() {
	((KEEP)) || "${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/db"
cp -a "$SRC" "$TMP/db/migrations"
cp "$R/db/init.sh" "$TMP/db/init.sh"
chmod -R a+rX "$TMP/db"
"${DOCKER[@]}" run -d --rm --name "$N" -p 127.0.0.1::5432 \
	-e POSTGRES_USER=unheaded -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres \
	-v "$TMP/db/migrations:/migrations:ro" -v "$TMP/db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro" \
	"$IMAGE" -c fsync=off >/dev/null
ready=0
for _ in $(seq 1 "${WELL_TEST_READY_SECS:-300}"); do
	if "${DOCKER[@]}" exec "$N" pg_isready -h 127.0.0.1 -U unheaded -q 2>/dev/null; then ready=1; break; fi
	sleep 1
done
((ready)) || { "${DOCKER[@]}" logs "$N" 2>&1 | tail -20; echo "postgres did not become ready"; exit 1; }
# init.sh runs before the final server start; wait for the ledger.
for _ in $(seq 1 60); do
	"${DOCKER[@]}" exec "$N" psql -X -q -At -h 127.0.0.1 -U unheaded -d unheaded_app -c "SELECT 1 FROM well_schema_migrations LIMIT 1" >/dev/null 2>&1 && break
	sleep 1
done
PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"

# Zhen's tables (unheaded_zhen): sq superuser, zh app_zhen, kb app_kanban,
# own well_zhen_owner. The board (unheaded_app): sa, za, ka.
sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_zhen -c "$1"; }
zh() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$ZPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U app_zhen -d unheaded_zhen -c "$1"; }
kb() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$KPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U app_kanban -d unheaded_zhen -c "$1"; }
own() { sq "SET ROLE well_zhen_owner; $1"; }
sa() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_app -c "$1"; }
za() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$ZPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U app_zhen -d unheaded_app -c "$1"; }
ka() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$KPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U app_kanban -d unheaded_app -c "$1"; }
# The passwords exist only inside this throwaway container.
sq "ALTER ROLE app_zhen PASSWORD '$ZPW'; ALTER ROLE app_kanban PASSWORD '$KPW';" >/dev/null
"${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops -c "ALTER ROLE ops_writer PASSWORD '$OPW'; ALTER ROLE audit_writer_claude PASSWORD '$OPW'; ALTER ROLE audit_writer PASSWORD '$OPW';" >/dev/null

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
ok() { # label cmd...
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then pass "$label"; else fail "$label"; sed 's/^/    /' "$TMP/out" | tail -4; fi
}
# What a refusal by the server reads like. A dead container, a login that
# failed or a statement that is wrong in itself also fail, and prove nothing.
REFUSAL='(^|: )(ERROR:  (?!.*(syntax error|does not exist|canceling))|FATAL:  (permission denied|role "[^"]+" is not permitted))'
refused() { # label cmd...
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"
	elif grep -q -P "$REFUSAL" "$TMP/out"; then pass "$label refused"
	else fail "$label: failed, but the server did not refuse it"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}

SHA=$(printf 'a%.0s' $(seq 1 40))
card() { sa "INSERT INTO kanban_tasks (id, title, status, owner) VALUES ('$1', 'card $1', 'todo', 'zhen')" >/dev/null; }
# shellcheck disable=SC2016  # the SQL's quotes, not the shell's
claim() { # id card [branch] [status] [family]
	echo "INSERT INTO zhen_agent_runs (id, card_id, lease_until, mode, family, branch, base_commit${4:+, status})
	      VALUES ('$1', '$2', now() + interval '30 minutes', 'interactive', '${5:-repo-task}', '${3:-zhen/$2}', '$SHA'${4:+, '$4'})"
}
setst() { echo "UPDATE zhen_agent_runs SET status = '$2' WHERE id = '$1'"; }

# 1. Ledger and owner.
if [[ "$(sa "SELECT count(*) FROM well_schema_migrations WHERE filename = '032_app_zhen_agent_runs.sql'")" == 1 ]]; then
	pass "bootstrap recorded 032 in unheaded_app"; else fail "032 not in the ledger"; fi
if [[ "$(sq "SELECT count(*) FROM well_schema_migrations WHERE filename = '052_zhen_schema.sql'")" == 1 ]]; then
	pass "bootstrap recorded 052 in unheaded_zhen"; else fail "052 not in unheaded_zhen's ledger"; fi
if [[ "$(sq "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'zhen_agent_runs'::regclass")" == well_zhen_owner ]]; then
	pass "owned by well_zhen_owner"; else fail "owner"; fi

# 2. The claim race: eight sessions, one card.
card race-card
card other-card
for i in $(seq 1 8); do
	zh "BEGIN; $(claim "$(printf 'e%015x' "$i")" race-card); SELECT pg_sleep(0.3); COMMIT;" >"$TMP/race.$i" 2>&1 &
done
wait || true
winners=$(sq "SELECT count(*) FROM zhen_agent_runs WHERE card_id = 'race-card'")
if [[ "$winners" == 1 ]]; then pass "claim race: exactly one of 8 won"; else fail "claim race: $winners winners"; sed 's/^/    /' "$TMP/race.1" | tail -3; fi
dups=$(grep -l 'zhen_agent_runs_one_active' "$TMP"/race.* 2>/dev/null | wc -l || true)
if [[ "$dups" == 7 ]]; then pass "the 7 losers hit the one-active index"; else fail "losers on the index: $dups"; fi
ok "another card is claimable meanwhile" zh "$(claim 0000000000000002 other-card)"

# 3. Transitions.
W=$(sq "SELECT id FROM zhen_agent_runs WHERE card_id = 'race-card'")
refused "claimed -> succeeded" zh "$(setst "$W" succeeded)"
ok "claimed -> running" zh "$(setst "$W" running)"
ok "lease renewal while running" zh "UPDATE zhen_agent_runs SET lease_until = now() + interval '35 minutes' WHERE id = '$W'"
ok "running -> succeeded with the outcome" zh "UPDATE zhen_agent_runs SET status = 'succeeded', head_commit = '$(printf 'b%.0s' $(seq 1 40))', route_summary = '{\"check\":\"pass\"}' WHERE id = '$W'"
refused "succeeded -> running" zh "$(setst "$W" running)"
refused "review fields without accept/reject" zh "UPDATE zhen_agent_runs SET review_reason = 'nice' WHERE id = '$W'"
ok "succeeded -> accepted with a review" zh "UPDATE zhen_agent_runs SET status = 'accepted', reviewed_at = now(), review_reason = 'merged' WHERE id = '$W'"
refused "accepted -> rejected" zh "UPDATE zhen_agent_runs SET status = 'rejected' WHERE id = '$W'"
ok "claimed -> abandoned" zh "$(setst 0000000000000002 abandoned)"
ok "claim again after the run ended" zh "$(claim 0000000000000003 other-card zhen/other-card-2)"
ok "claimed -> running (3)" zh "$(setst 0000000000000003 running)"
ok "running -> failed" zh "UPDATE zhen_agent_runs SET status = 'failed', error = 'check failed' WHERE id = '0000000000000003'"
refused "failed -> running" zh "$(setst 0000000000000003 running)"
refused "a run born running" zh "$(claim 0000000000000004 other-card zhen/other-card-3 running)"

# 4. Identity, finished outcomes, deletes.
card id-card
ok "claim (5)" zh "$(claim 0000000000000005 id-card)"
refused "app_zhen UPDATE of branch" zh "UPDATE zhen_agent_runs SET branch = 'zhen/evil' WHERE id = '0000000000000005'"
refused "owner UPDATE of branch" own "UPDATE zhen_agent_runs SET branch = 'zhen/evil' WHERE id = '0000000000000005'"
refused "owner UPDATE of card_id" own "UPDATE zhen_agent_runs SET card_id = 'race-card' WHERE id = '0000000000000005'"
refused "owner UPDATE of base_commit" own "UPDATE zhen_agent_runs SET base_commit = '$(printf 'c%.0s' $(seq 1 40))' WHERE id = '0000000000000005'"
refused "owner rewrites a failed run's error" own "UPDATE zhen_agent_runs SET error = '' WHERE id = '0000000000000003'"
refused "app_zhen DELETE" zh "DELETE FROM zhen_agent_runs"
refused "owner DELETE" own "DELETE FROM zhen_agent_runs"
refused "owner TRUNCATE" own "TRUNCATE zhen_agent_runs"

# 6. CHECKs.
card chk-card
refused "branch zhen/../x" zh "$(claim 0000000000000006 chk-card 'zhen/../x')"
refused "branch main" zh "$(claim 0000000000000007 chk-card main)"
refused "id not 16 hex" zh "$(claim XYZ chk-card)"
refused "family with a space" zh "$(claim 0000000000000008 chk-card zhen/chk-card '' 'repo task')"
# No foreign key across databases (052): the database takes a run for a
# card it cannot see; pkg/zhenagent's Claim (run first, card second) cancels it.
ok "a run naming no card (no cross-database key)" zh "$(claim 0000000000000009 no-such-card)"

# 7. The card columns app_zhen may move.
ok "app_zhen moves a card" za "UPDATE kanban_tasks SET status = 'in-progress', commits = '[{\"branch\":\"zhen/id-card\"}]' WHERE id = 'id-card'"
ok "app_zhen FOR UPDATE SKIP LOCKED" za "BEGIN; SELECT id FROM kanban_tasks WHERE owner = 'zhen' AND status = 'todo' ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED; COMMIT;"
refused "app_zhen UPDATE of a card title" za "UPDATE kanban_tasks SET title = 'pwned' WHERE id = 'id-card'"
refused "app_zhen UPDATE of a card owner" za "UPDATE kanban_tasks SET owner = 'zhen' WHERE id = 'race-card'"
refused "app_zhen DELETE of a card" za "DELETE FROM kanban_tasks WHERE id = 'id-card'"
# The runs no longer hold the card in its own database (ADR-149);
# well-retention reads unheaded_zhen and holds such a card instead.
ok "hard delete of a card with runs (no cross-database key)" sa "DELETE FROM kanban_tasks WHERE id = 'id-card'"

# 9. Scheduled runs (037): no branch, no base commit, never reviewed.
if [[ "$(sa "SELECT count(*) FROM well_schema_migrations WHERE filename = '037_app_zhen_agent_runs_scheduled.sql'")" == 1 ]]; then
	pass "bootstrap recorded 037 in unheaded_app"; else fail "037 not in the ledger"; fi
sa "INSERT INTO kanban_tasks (id, title, status, type, owner) VALUES ('sched-card', 'Scheduled: sweep', 'in-progress', 'scheduled-run', 'zhen-scheduler')" >/dev/null
sched() { # id [extra-cols] [extra-vals]
	echo "INSERT INTO zhen_agent_runs (id, card_id, lease_until, mode, family${2:-}) VALUES ('$1', 'sched-card', now() + interval '15 minutes', 'scheduled', 'service-health-sweep'${3:-})"
}
ok "a scheduled run without a branch" zh "$(sched 000000000000000a)"
ok "scheduled claimed -> running" zh "$(setst 000000000000000a running)"
refused "a head commit on a scheduled run" zh "UPDATE zhen_agent_runs SET status = 'succeeded', head_commit = '$SHA' WHERE id = '000000000000000a'"
ok "scheduled running -> succeeded" zh "UPDATE zhen_agent_runs SET status = 'succeeded', route_summary = '{\"route\":\"runbook\",\"check\":\"pass\"}' WHERE id = '000000000000000a'"
refused "a scheduled run reviewed" zh "UPDATE zhen_agent_runs SET status = 'accepted', reviewed_at = now() WHERE id = '000000000000000a'"
refused "a scheduled run with a branch" zh "$(sched 000000000000000b ', branch' ", 'zhen/sched-card'")"
refused "a scheduled run with a base commit" zh "$(sched 000000000000000c ', base_commit' ", '$SHA'")"
refused "an interactive run without a branch" zh "INSERT INTO zhen_agent_runs (id, card_id, lease_until, mode, family, base_commit) VALUES ('000000000000000d', 'chk-card', now() + interval '30 minutes', 'interactive', 'repo-task', '$SHA')"
refused "an overnight run without a base commit" zh "INSERT INTO zhen_agent_runs (id, card_id, lease_until, mode, family, branch) VALUES ('000000000000000e', 'chk-card', now() + interval '30 minutes', 'overnight', 'repo-task', 'zhen/chk-card')"
refused "mode cron" zh "INSERT INTO zhen_agent_runs (id, card_id, lease_until, mode, family) VALUES ('000000000000000f', 'sched-card', now() + interval '15 minutes', 'cron', 'x')"

# 10. The Kanban board reads runs (041): the columns the card modal shows,
#     nothing else, and never writes.
if [[ "$(sa "SELECT count(*) FROM well_schema_migrations WHERE filename = '041_app_kanban_reads_agent_runs.sql'")" == 1 ]]; then
	pass "bootstrap recorded 041 in unheaded_app"; else fail "041 not in the ledger"; fi
ok "app_kanban reads a card's newest run" kb "SELECT id, status, mode, family, branch, head_commit, route_summary->>'review_note', review_reason, claimed_at, reviewed_at FROM zhen_agent_runs WHERE card_id = 'race-card' ORDER BY claimed_at DESC LIMIT 1"
refused "app_kanban SELECT error" kb "SELECT error FROM zhen_agent_runs LIMIT 1"
refused "app_kanban SELECT claude_nano_usd" kb "SELECT claude_nano_usd FROM zhen_agent_runs LIMIT 1"
refused "app_kanban SELECT *" kb "SELECT * FROM zhen_agent_runs LIMIT 1"
refused "app_kanban UPDATE of a run" kb "UPDATE zhen_agent_runs SET status = 'cancelled' WHERE id = '0000000000000005'"
refused "app_kanban INSERT of a run" kb "INSERT INTO zhen_agent_runs (id, card_id, lease_until, mode, family) VALUES ('00000000000000ff', 'sched-card', now() + interval '15 minutes', 'scheduled', 'x')"

# 11. What hands a card to Zhen (049): the board writes it, the worker only reads.
if [[ "$(sa "SELECT count(*) FROM well_schema_migrations WHERE filename = '049_app_kanban_zhen_optin.sql'")" == 1 ]]; then
	pass "bootstrap recorded 049 in unheaded_app"; else fail "049 not in the ledger"; fi
if [[ "$(sa "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'kanban_zhen_optin'::regclass")" == well_app_owner ]]; then
	pass "kanban_zhen_optin owned by well_app_owner"; else fail "kanban_zhen_optin owner"; fi
OPTSHA=$(printf 'a%.0s' $(seq 1 64))
card opt-card
ok "app_kanban records an opt-in" ka "INSERT INTO kanban_zhen_optin (card_id, card_sha256, opted_in_by) VALUES ('opt-card', '$OPTSHA', 'stevie')"
ok "app_zhen reads it" za "SELECT card_sha256 FROM kanban_zhen_optin WHERE card_id = 'opt-card'"
refused "app_zhen INSERT of an opt-in" za "INSERT INTO kanban_zhen_optin (card_id, card_sha256, opted_in_by) VALUES ('race-card', '$OPTSHA', 'zhen')"
refused "app_zhen UPDATE of an opt-in" za "UPDATE kanban_zhen_optin SET card_sha256 = '$OPTSHA'"
refused "app_zhen DELETE of an opt-in" za "DELETE FROM kanban_zhen_optin"
refused "an opt-in on no card" ka "INSERT INTO kanban_zhen_optin (card_id, card_sha256, opted_in_by) VALUES ('no-such-card', '$OPTSHA', 'stevie')"
refused "a hash that is not one" ka "UPDATE kanban_zhen_optin SET card_sha256 = 'nope' WHERE card_id = 'opt-card'"
refused "an opt-in by nobody" ka "UPDATE kanban_zhen_optin SET opted_in_by = '' WHERE card_id = 'opt-card'"
ok "a hard-deleted card takes its opt-in with it" sa "DELETE FROM kanban_tasks WHERE id = 'opt-card'"
if [[ "$(sa "SELECT count(*) FROM kanban_zhen_optin WHERE card_id = 'opt-card'")" == 0 ]]; then
	pass "no opt-in outlives its card"; else fail "an opt-in outlived its card"; fi

# 12. The Champion's action log takes the gate's verdicts (047). Before it,
#     every 'accepted' and 'denied_*' UPDATE failed and a refused call
#     stayed 'planned'.
if [[ "$(sa "SELECT count(*) FROM well_schema_migrations WHERE filename = '047_app_zhen_actions_gate_status.sql'")" == 1 ]]; then
	pass "bootstrap recorded 047 in unheaded_app"; else fail "047 not in the ledger"; fi
ACT="$(zh "INSERT INTO zhen_actions (session_id, action_type, status, intent) VALUES ('qa-047', 'tool_call_attempt', 'planned', 'qa') RETURNING id")"
for st in accepted denied denied_path denied_untrusted_justification completed; do
	ok "app_zhen sets a zhen_actions row to $st" zh "UPDATE zhen_actions SET status = '$st' WHERE id = $ACT"
done
for st in bogus denied_ DENIED_PATH 'denied path' "denied_$(printf 'x%.0s' $(seq 1 40))"; do
	refused "zhen_actions status '${st:0:20}'" zh "UPDATE zhen_actions SET status = '$st' WHERE id = $ACT"
done

# 8. The Go stores against this server: pkg/zhenagent as app_zhen, and
#    kanban-app's agent-run read (041) as app_kanban.
if ((GO)); then
	export WELL_TEST_APP_DSN="postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_app?sslmode=disable"
	export WELL_TEST_ZHEN_DSN="postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable"
	export WELL_TEST_KANBAN_DSN="postgres://app_kanban:$KPW@127.0.0.1:$PORT/unheaded_app?sslmode=disable"
	export WELL_TEST_KANBAN_ZHEN_DSN="postgres://app_kanban:$KPW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable"
	if (cd "$R" && go test -count=1 -race -tags wellint ./pkg/zhenagent/ -run Well -v >"$TMP/go.out" 2>&1) && grep -q '^--- PASS: TestWellAgentRuns' "$TMP/go.out"; then
		pass "go test -tags wellint ./pkg/zhenagent -run Well"
	else
		fail "go store test"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	if (cd "$R" && go test -count=1 -race -tags wellint ./cmd/kanban-app/ -run TestWell -v >"$TMP/go.out" 2>&1) && grep -q '^--- PASS: TestWellLatestAgentRun' "$TMP/go.out"; then
		pass "go test -tags wellint ./cmd/kanban-app -run TestWell"
	else
		fail "kanban-app agent-run read"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	# 12. The gate's verdicts reach the action log through pkg/champion.
	if (cd "$R" && go test -count=1 -race -tags integration ./pkg/champion/ -run '^TestIntegration_' -v >"$TMP/go.out" 2>&1) &&
		[[ "$(grep -c '^--- PASS: TestIntegration_' "$TMP/go.out")" == 3 ]]; then
		pass "go test -tags integration ./pkg/champion -run TestIntegration_ (3 passed)"
	else
		fail "champion action log"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	if (cd "$R" && go test -count=1 -race ./cmd/zhen-agentd/ -run '^TestPGMemoryStore_Live$' -v >"$TMP/go.out" 2>&1) &&
		grep -q '^--- PASS: TestPGMemoryStore_Live' "$TMP/go.out"; then
		pass "go test ./cmd/zhen-agentd -run TestPGMemoryStore_Live"
	else
		fail "zhen-agentd memory store"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	# zhen-agentd's kanban_create through its Well store, as app_kanban
	# (-kanban-store pg reads WELL_KANBAN_DSN, else WELL_DSN).
	if (cd "$R" && WELL_DSN="$WELL_TEST_KANBAN_DSN" go test -count=1 -race ./cmd/zhen-agentd/ -run '^TestKanban_PG_LiveSmoke$' -v >"$TMP/go.out" 2>&1) &&
		grep -q '^--- PASS: TestKanban_PG_LiveSmoke' "$TMP/go.out"; then
		pass "go test ./cmd/zhen-agentd -run TestKanban_PG_LiveSmoke"
	else
		fail "zhen-agentd kanban store"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_APP_DSN WELL_TEST_ZHEN_DSN WELL_TEST_KANBAN_DSN WELL_TEST_KANBAN_ZHEN_DSN
fi

# 13. The web UI's memory match and its any-word recall (raft/zhen_app.py),
#     the statements themselves, as app_zhen. Runs with or without --sql-only.
if [[ -n "${ZHEN_APP_PYTHON:-}" ]]; then
	# The app connects when it is imported, by default to localhost:5432 (on
	# a Well host, the live one). Name a host that does not exist, whatever
	# the caller's shell exports; the test itself connects to this server.
	if (cd "$R" && WELL_TEST_ZHEN_DSN="postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable" \
		ZHEN_DB_HOST=/nonexistent/unheaded-well-proof ZHEN_DB_PORT=5432 ZHEN_DB_PASSWORD='' \
		"$ZHEN_APP_PYTHON" -m pytest -p no:cacheprovider -q -rs raft/tests/test_zhen_memory_recall.py -k test_live_ranking_as_app_zhen >"$TMP/py.out" 2>&1) &&
		grep -q '^1 passed' "$TMP/py.out"; then
		pass "pytest raft/tests/test_zhen_memory_recall.py -k test_live_ranking_as_app_zhen"
	else
		fail "the web UI's memory match as app_zhen"; tail -25 "$TMP/py.out" | sed 's/^/    /'
	fi
else
	echo "[NOT RUN] the web UI's memory match as app_zhen: set ZHEN_APP_PYTHON to a Python with pytest, psycopg2 and raft/runtime/requirements.txt"
fi

if ((KEEP)); then
	ENVF="${KEEP_ENV:-$PWD/qa-zhen-agent-runs.env}"
	umask 077
	cat >"$ENVF" <<EOF
# throwaway Well $N on 127.0.0.1:$PORT; stop with: docker stop $N
export WELL_APP_ZHEN_DSN='postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_app?sslmode=disable'
export WELL_ZHEN_DSN='postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable'
export WELL_OPS_DSN='postgres://ops_writer:$OPW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable'
# zhen-claude's; the worker's is audit_writer, with the same password.
export WELL_AUDIT_DSN='postgres://audit_writer_claude:$OPW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable'
export WELL_HOST=127.0.0.1 WELL_PORT=$PORT WELL_USER=app_kanban WELL_PASSWORD='$KPW' WELL_DB=unheaded_app WELL_SSLMODE=disable
export QA_WELL_CONTAINER=$N
EOF
	echo "kept $N on 127.0.0.1:$PORT; DSNs in $ENVF"
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
