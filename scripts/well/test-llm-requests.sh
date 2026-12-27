#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Checks unheaded_ops.llm_requests (db/migrations/030) on a throwaway
# PostgreSQL server bootstrapped by db/init.sh from the manifest, never the
# real Well:
#   1. the bootstrap records 030 in unheaded_ops' ledger; the table belongs
#      to well_ops_owner;
#   2. ops_writer, logged in over TCP, can INSERT and SELECT;
#   3. ops_writer cannot UPDATE, DELETE or TRUNCATE (no grant), and neither
#      can the owner (the append-only triggers);
#   4. the CHECKs refuse an unknown backend, a negative cost and an unknown
#      route_reason;
#   5. ops_reader can read and cannot write.
#  5b. the energy columns (044): a local estimate is stored, a row without
#      one reads NULL and '', and the CHECKs refuse an unknown method, a
#      figure without a method, a method without a figure, a negative figure;
#  5c. the reporting view llm_energy_daily (074): recorded in the ledger,
#      owned by well_ops_owner, granted to ops_reader and not to PUBLIC;
#      one row per UTC day, backend, model and task family; joules summed
#      over the requests that carry an estimate, and both ratios divided by
#      those, not by all requests; a day with estimates on no row reads
#      NULL, never 0; NaN and Infinity (which 044's CHECK lets in) and
#      unsent requests are left out; nobody writes through the view; the
#      dashboard's statement (cmd/dashboard-backend, build tag wellint)
#      reads it as ops_reader (WELL_TEST_OPS_READER_DSN);
#   6. pkg/claudebridge's Well integration test (build tag wellint) runs
#      one bridge turn against the fake Claude API with the Well auditor
#      writing to this server as ops_writer (WELL_TEST_DSN): one row per
#      request, one audit event per tool decision, a valid hash chain;
#  6b. cmd/zhen-agentd's AppendTurns (build tag wellint) against the same
#      server, logged in as app_zhen on unheaded_zhen (WELL_TEST_ZHEN_DSN;
#      zhen_conversations moved there with ADR-149), the
#      daemon's role: a session's turns are written and read back, and a turn
#      the schema refuses mid-batch leaves no row (one transaction);
#   7. a pg_dump of unheaded_ops holds no trace of the prompt marker.
#
#   scripts/well/test-llm-requests.sh [--sql-only] [image]   # default postgres:16.15-alpine
#
# --sql-only skips 6, 6b, 7 and the Go half of 5c (no Go toolchain needed).
#
# WELL_MIGRATIONS_DIR (default db/migrations) points the bootstrap at
# another copy of the migrations, so a provocation can be tested.
# Needs docker (sudo if not in the group).
set -euo pipefail

GO=1
if [[ "${1:-}" == --sql-only ]]; then GO=0; shift; fi
IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
N="qa-llm-requests-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
OPS_PW="ops-$RANDOM$RANDOM"
RD_PW="rd-$RANDOM$RANDOM"
ZH_PW="zhen-$RANDOM$RANDOM"
cleanup() {
	"${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/db"
cp -a "$SRC" "$TMP/db/migrations"
cp "$R/db/init.sh" "$TMP/db/init.sh"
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
PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"

sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops -c "$1"; }
# login ROLE PASSWORD SQL: a real login over TCP, not SET ROLE.
login() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$2" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$1" -d unheaded_ops -c "$3"; }
# Passwords exist only inside this throwaway container.
sq "ALTER ROLE ops_writer PASSWORD '$OPS_PW'; ALTER ROLE ops_reader PASSWORD '$RD_PW'; ALTER ROLE audit_writer_claude PASSWORD '$OPS_PW'; ALTER ROLE audit_verifier PASSWORD '$RD_PW'; ALTER ROLE app_zhen PASSWORD '$ZH_PW';" >/dev/null

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
ok() { # label cmd... : must succeed
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then pass "$label"; else fail "$label"; sed 's/^/    /' "$TMP/out" | tail -4; fi
}
# What a refusal by the server reads like. A dead container, a login that
# failed or a statement that is wrong in itself also fail, and prove nothing.
REFUSAL='(^|: )(ERROR:  (?!.*(syntax error|does not exist|canceling))|FATAL:  (permission denied|role "[^"]+" is not permitted))'
refused() { # label cmd... : must fail
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"
	elif grep -q -P "$REFUSAL" "$TMP/out"; then pass "$label refused"
	else fail "$label: failed, but the server did not refuse it"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}

ROW="INSERT INTO llm_requests (occurred_at, source_service, backend, model_requested, conversation_id, iteration, duration_ms, sent, cost_nano_usd)"

# 1. Ledger and owner.
[[ "$(sq "SELECT count(*) FROM well_schema_migrations WHERE filename = '030_ops_llm_requests.sql'")" == 1 ]] &&
	pass "bootstrap recorded 030 in unheaded_ops" || fail "030 not in the unheaded_ops ledger"
[[ "$(sq "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'llm_requests'::regclass")" == well_ops_owner ]] &&
	pass "llm_requests belongs to well_ops_owner" || fail "llm_requests owner"

# 2. The writer.
ok "ops_writer INSERT" login ops_writer "$OPS_PW" "$ROW VALUES (now(), 'zhen-claude', 'claude', 'claude-opus-5-5', 'c1', 1, 10, true, 1004000)"
ok "ops_writer INSERT (local)" login ops_writer "$OPS_PW" "$ROW VALUES (now(), 'zhen-agentd', 'local', 'qwen-7b', 'c2', 0, 10, true, 0)"
[[ "$(login ops_writer "$OPS_PW" "SELECT count(*) FROM llm_requests")" == 2 ]] && pass "ops_writer SELECT" || fail "ops_writer SELECT"

# 3. Append-only.
refused "ops_writer UPDATE" login ops_writer "$OPS_PW" "UPDATE llm_requests SET cost_nano_usd = 0"
refused "ops_writer DELETE" login ops_writer "$OPS_PW" "DELETE FROM llm_requests"
refused "ops_writer TRUNCATE" login ops_writer "$OPS_PW" "TRUNCATE llm_requests"
refused "owner UPDATE" sq "SET ROLE well_ops_owner; UPDATE llm_requests SET cost_nano_usd = 0"
refused "owner DELETE" sq "SET ROLE well_ops_owner; DELETE FROM llm_requests"
refused "owner TRUNCATE" sq "SET ROLE well_ops_owner; TRUNCATE llm_requests"
[[ "$(sq "SELECT sum(cost_nano_usd) FROM llm_requests")" == 1004000 ]] && pass "rows unchanged" || fail "rows changed"

# 4. CHECKs.
refused "backend 'gpt'" login ops_writer "$OPS_PW" "$ROW VALUES (now(), 'zhen-claude', 'gpt', 'm', 'c3', 1, 1, true, 0)"
refused "negative cost" login ops_writer "$OPS_PW" "$ROW VALUES (now(), 'zhen-claude', 'claude', 'm', 'c3', 1, 1, true, -1)"
refused "unknown source_service" login ops_writer "$OPS_PW" "$ROW VALUES (now(), 'mallory', 'claude', 'm', 'c3', 1, 1, true, 0)"
refused "unknown route_reason" login ops_writer "$OPS_PW" "INSERT INTO llm_requests (occurred_at, source_service, backend, model_requested, conversation_id, iteration, duration_ms, sent, route_reason) VALUES (now(), 'zhen-claude', 'claude', 'm', 'c3', 1, 1, true, 'because')"
refused "empty model" login ops_writer "$OPS_PW" "$ROW VALUES (now(), 'zhen-claude', 'claude', '', 'c3', 1, 1, true, 0)"

# 5. The reader.
ok "ops_reader SELECT" login ops_reader "$RD_PW" "SELECT count(*) FROM llm_requests"
refused "ops_reader INSERT" login ops_reader "$RD_PW" "$ROW VALUES (now(), 'zhen-claude', 'claude', 'm', 'c4', 1, 1, true, 0)"

# 5b. Energy (044).
EROW="INSERT INTO llm_requests (occurred_at, source_service, backend, model_requested, conversation_id, iteration, duration_ms, sent, energy_joules_est, energy_method)"
ok "a local estimate" login ops_writer "$OPS_PW" "$EROW VALUES (now(), 'zhen-agentd', 'local', 'm', 'e1', 0, 1, true, 40.5, 'gpu_sampled')"
[[ "$(sq "SELECT energy_joules_est, energy_method FROM llm_requests WHERE conversation_id = 'e1'")" == "40.5|gpu_sampled" ]] &&
	pass "estimate reads back" || fail "estimate reads back"
[[ "$(sq "SELECT count(*) FROM llm_requests WHERE energy_joules_est IS NULL AND energy_method = ''")" -ge 2 ]] &&
	pass "rows without an estimate read NULL and ''" || fail "default energy columns"
refused "unknown energy_method" login ops_writer "$OPS_PW" "$EROW VALUES (now(), 'zhen-agentd', 'local', 'm', 'e2', 0, 1, true, 1, 'guess')"
refused "figure without a method" login ops_writer "$OPS_PW" "$EROW VALUES (now(), 'zhen-agentd', 'local', 'm', 'e3', 0, 1, true, 0, '')"
refused "method without a figure" login ops_writer "$OPS_PW" "$EROW VALUES (now(), 'zhen-agentd', 'local', 'm', 'e4', 0, 1, true, NULL, 'gpu_sampled')"
refused "negative figure" login ops_writer "$OPS_PW" "$EROW VALUES (now(), 'zhen-agentd', 'local', 'm', 'e5', 0, 1, true, -1, 'gpu_sampled')"

# 5c. The reporting view (074). Its rows are written on two fixed days, so
# the rows above (now()) are not in them.
[[ "$(sq "SELECT count(*) FROM well_schema_migrations WHERE filename = '074_ops_llm_energy_daily.sql'")" == 1 ]] &&
	pass "bootstrap recorded 074 in unheaded_ops" || fail "074 not in the unheaded_ops ledger"
[[ "$(sq "SELECT pg_get_userbyid(relowner) || ' ' || relkind::text FROM pg_class WHERE oid = 'llm_energy_daily'::regclass")" == "well_ops_owner v" ]] &&
	pass "llm_energy_daily is a view of well_ops_owner" || fail "llm_energy_daily owner or kind"
got="$(sq "SELECT string_agg(grantee || ':' || privilege_type, ',' ORDER BY grantee, privilege_type) FROM information_schema.role_table_grants WHERE table_name = 'llm_energy_daily' AND grantee NOT IN ('well_ops_owner', 'unheaded')")"
[[ "$got" == "ops_reader:SELECT" ]] && pass "the view is granted to ops_reader for SELECT and to nobody else" || fail "view grants: $got"
VROW="INSERT INTO llm_requests (occurred_at, source_service, backend, model_requested, model_served, task_family, conversation_id, iteration, duration_ms, sent, output_tokens, energy_joules_est, energy_method)"
D1="'2026-01-15 12:00:00+00'"
ok "view rows: two local estimates" login ops_writer "$OPS_PW" "$VROW VALUES
	($D1, 'zhen-agentd', 'local', 'q', 'qwen-7b', 'fam', 'v1', 0, 1, true, 100, 40, 'gpu_sampled'),
	($D1, 'zhen-agentd', 'local', 'q', 'qwen-7b', 'fam', 'v2', 0, 1, true, 300, 60, 'gpu_sampled')"
ok "view rows: a local request with no estimate, and one never sent" login ops_writer "$OPS_PW" "$VROW VALUES
	($D1, 'zhen-agentd', 'local', 'q', 'qwen-7b', 'fam', 'v3', 0, 1, true, 500, NULL, ''),
	($D1, 'zhen-agentd', 'local', 'q', 'qwen-7b', 'fam', 'v4', 0, 1, false, 0, NULL, '')"
ok "view rows: two claude requests (no estimate)" login ops_writer "$OPS_PW" "$VROW VALUES
	($D1, 'zhen-claude', 'claude', 'claude-opus-5-5', 'claude-opus-5-5', '', 'v5', 1, 1, true, 900, NULL, ''),
	($D1, 'zhen-claude', 'claude', 'claude-opus-5-5', 'claude-opus-5-5', '', 'v6', 2, 1, true, 900, NULL, '')"
# 23:30 on the 15th in UTC-6 is 05:30 on the 16th in UTC; no model_served.
ok "view rows: a late evening west of UTC" login ops_writer "$OPS_PW" "$VROW VALUES
	('2026-01-15 23:30:00-06', 'zhen-agentd', 'local', 'fallback-m', '', '', 'v7', 0, 1, true, 0, 7, 'gpu_sampled')"
# 044's CHECK lets NaN and Infinity in (both pass >= 0). If a later
# migration refuses them these inserts fail, and the counts below follow.
odd=0
login ops_writer "$OPS_PW" "$VROW VALUES ($D1, 'zhen-agentd', 'local', 'q', 'qwen-7b', 'fam', 'v8', 0, 1, true, 50, 'NaN', 'gpu_sampled')" >/dev/null 2>&1 && odd=$((odd + 1))
login ops_writer "$OPS_PW" "$VROW VALUES ($D1, 'zhen-agentd', 'local', 'q', 'qwen-7b', 'fam', 'v9', 0, 1, true, 50, 'Infinity', 'gpu_sampled')" >/dev/null 2>&1 && odd=$((odd + 1))
VSEL="SELECT day, backend, model, task_family, requests, requests_with_estimate, energy_joules_est, output_tokens_with_estimate, joules_per_request, joules_per_1k_output_tokens FROM llm_energy_daily"
got="$(login ops_reader "$RD_PW" "$VSEL WHERE day = '2026-01-15' AND backend = 'local'")"
[[ "$got" == "2026-01-15|local|qwen-7b|fam|$((3 + odd))|2|100|400|50|250" ]] &&
	pass "local day: 100 J over the 2 estimated of $((3 + odd)) sent, 50 J per request, 250 J per 1,000 output tokens ($odd non-finite figure(s) left out)" ||
	fail "local day: $got"
got="$(login ops_reader "$RD_PW" "$VSEL WHERE day = '2026-01-15' AND backend = 'claude'")"
[[ "$got" == "2026-01-15|claude|claude-opus-5-5||2|0||0||" ]] && pass "a day with no estimate reads NULL joules and NULL ratios, never 0" || fail "claude day: $got"
got="$(login ops_reader "$RD_PW" "$VSEL WHERE day = '2026-01-16'")"
[[ "$got" == "2026-01-16|local|fallback-m||1|1|7|0|7|" ]] && pass "the day is the UTC day; no served model falls back to the requested one; no tokens, no per-token figure" || fail "UTC day: $got"
[[ "$(login ops_reader "$RD_PW" "SELECT count(*) FROM llm_energy_daily WHERE day = '2025-06-01'")" == 0 ]] && pass "a day with no request has no row" || fail "empty day"
# The query wiki/Zhen-Audit.md gives a person with psql: joules per request by model.
got="$(login ops_reader "$RD_PW" "SELECT model, sum(energy_joules_est) / NULLIF(sum(requests_with_estimate), 0) FROM llm_energy_daily WHERE day > (now() AT TIME ZONE 'UTC')::date - 7 AND backend = 'local' GROUP BY 1 ORDER BY 1")"
[[ "$got" == "m|40.5"$'\n'"qwen-7b|" ]] && pass "the wiki's query runs as ops_reader (this week: m at 40.5 J per request, qwen-7b with no estimate)" || fail "the wiki's query: $got"
refused "ops_reader INSERT through the view" login ops_reader "$RD_PW" "INSERT INTO llm_energy_daily (day, backend, model, task_family) VALUES ('2026-01-15', 'local', 'm', '')"
refused "ops_reader DELETE through the view" login ops_reader "$RD_PW" "DELETE FROM llm_energy_daily"
refused "owner UPDATE through the view" sq "SET ROLE well_ops_owner; UPDATE llm_energy_daily SET requests = 0"
refused "ops_writer SELECT of the view (no grant)" login ops_writer "$OPS_PW" "SELECT count(*) FROM llm_energy_daily"
if ((GO)); then
	export WELL_TEST_OPS_READER_DSN="postgres://ops_reader:$RD_PW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
	if (cd "$R" && go test -count=1 -tags wellint ./cmd/dashboard-backend/internal/server/ -run '^TestWellLLMEnergy$' -v >"$TMP/go-energy.out" 2>&1) &&
		grep -q '^--- PASS: TestWellLLMEnergy' "$TMP/go-energy.out"; then
		pass "go test -tags wellint ./cmd/dashboard-backend/internal/server -run TestWellLLMEnergy (as ops_reader)"
	else
		fail "the dashboard's energy statement as ops_reader"; tail -25 "$TMP/go-energy.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_OPS_READER_DSN
fi

# 6. Go integration test against this server.
if ((GO)); then
	export WELL_TEST_DSN="postgres://ops_writer:$OPS_PW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
	export WELL_TEST_AUDIT_DSN="postgres://audit_writer_claude:$OPS_PW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
	export WELL_TEST_AUDIT_READ_DSN="postgres://audit_verifier:$RD_PW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
	# By name: "Well" also matches tests that need no server, and the queue's,
	# which test-zhen-confirm.sh runs.
	if (cd "$R" && go test -count=1 -tags wellint ./pkg/claudebridge/ -run Well -v >"$TMP/go.out" 2>&1) &&
		grep -q '^--- PASS: TestWellIntegration_OneTurnTwoToolCalls ' "$TMP/go.out"; then
		pass "go test -tags wellint ./pkg/claudebridge -run Well"
	else
		fail "go integration test"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_DSN WELL_TEST_AUDIT_DSN WELL_TEST_AUDIT_READ_DSN
	# 6b. AppendTurns as app_zhen on unheaded_zhen (ADR-149). Both tests must have run:
	# without the DSN they skip, and a skip is not a pass.
	export WELL_TEST_ZHEN_DSN="postgres://app_zhen:$ZH_PW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable"
	if (cd "$R" && go test -count=1 -tags wellint ./cmd/zhen-agentd/ -run WellAppendTurns -v >"$TMP/go-agentd.out" 2>&1) &&
		[[ "$(grep -c '^--- PASS: TestWellAppendTurns' "$TMP/go-agentd.out")" == 2 ]]; then
		pass "go test -tags wellint ./cmd/zhen-agentd -run WellAppendTurns (as app_zhen)"
	else
		fail "AppendTurns integration test"; tail -25 "$TMP/go-agentd.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_ZHEN_DSN
	# 7. The marker was in the prompt and in a tool input; neither is stored.
	"${DOCKER[@]}" exec "$N" pg_dump -U unheaded -d unheaded_ops >"$TMP/dump.sql"
	n=$(grep -c 'S2B-SECRET-MARKER' "$TMP/dump.sql" || true)
	rows=$(sq "SELECT count(*) FROM llm_requests")
	[[ "$n" == 0 && "$rows" -gt 2 ]] && pass "pg_dump: $rows llm_requests rows, 0 hits for the prompt marker" ||
		fail "pg_dump: $n hit(s) for the marker, $rows rows"
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
