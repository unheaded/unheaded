#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks the audit chain (db/migrations/078, pkg/audit/chain,
# pkg/audit/storage, `unheaded-cli audit verify`) on a throwaway PostgreSQL
# server bootstrapped by db/init.sh from the manifest, never the real Well:
#   1. the bootstrap records 078 in unheaded_ops; audit_verifier reads
#      audit_events and nothing else, writes nothing, and is a plain login;
#      audit_writer calls the two functions and can do nothing else;
#      ops_writer still cannot change or remove a row, nor the owner;
#   2. the CHECK and the unique index refuse half a place, a second row at a
#      place and a hash of the wrong length;
#   3. the storage against the server (build tag wellint): two processes of ten
#      writers make one chain, the lock is enough without the index, a held
#      lock times out, odd JSON comes back to its hash, every column changed by
#      the owner with the triggers off breaks the chain, each kind of break is
#      named, and the rows alone pass the same check with no database. The last
#      test prints what an event costs;
#      A fuzz target stores what it makes of an event as audit_writer
#      (WELL_TEST_FUZZ, default 4000x): each is one row, none is refused;
#      zhen_actions (pkg/champion/pgstore) takes any action too: the gate's
#      decisions go there first;
#   4. the command, as audit_verifier over TCP: exit 0 whole, 1 broken with the
#      row named, 2 when it cannot look; the runner of the daily timer keeps
#      the anchor, and platform-schedule.sh leaves the verdict;
#   5. the file's rollback works, and an old program goes on writing after it.
#
#   scripts/well/test-audit-chain.sh [image]   # default postgres:16.15-alpine
#
# WELL_MIGRATIONS_DIR (default db/migrations) points the bootstrap at another
# copy of the migrations, so a provocation can be tested. WELL_TEST_READY_SECS
# (default 300) is how long the bootstrap may take.
# Needs docker (sudo if not in the group) and Go.
set -euo pipefail

IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
N="qa-audit-chain-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
WPW="writer-$RANDOM$RANDOM"
VPW="verifier-$RANDOM$RANDOM"
APW="adder-$RANDOM$RANDOM"
CPW="claude-$RANDOM$RANDOM"
cleanup() {
	"${DOCKER[@]}" rm -f "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT

(cd "$R" && go build -o "$TMP/unheaded-cli" ./cmd/unheaded-cli)

mkdir -p "$TMP/db"
cp -a "$SRC" "$TMP/db/migrations"
cp "$R/db/init.sh" "$TMP/db/init.sh"
"${DOCKER[@]}" run -d --name "$N" -p 127.0.0.1::5432 \
	-e POSTGRES_USER=unheaded -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres \
	-e OPS_WRITER_PASSWORD="$WPW" -e AUDIT_VERIFIER_PASSWORD="$VPW" -e AUDIT_WRITER_PASSWORD="$APW" -e AUDIT_WRITER_CLAUDE_PASSWORD="$CPW" \
	-v "$TMP/db/migrations:/migrations:ro" -v "$TMP/db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro" \
	"$IMAGE" -c fsync=off >/dev/null
ready=0
for _ in $(seq 1 "${WELL_TEST_READY_SECS:-300}"); do
	if "${DOCKER[@]}" exec "$N" pg_isready -h 127.0.0.1 -U unheaded -q 2>/dev/null; then ready=1; break; fi
	[[ "$("${DOCKER[@]}" inspect -f '{{.State.Running}}' "$N" 2>/dev/null)" == true ]] || break # a migration failed: its error is in the log
	sleep 1
done
((ready)) || { "${DOCKER[@]}" logs "$N" 2>&1 | tail -20; echo "postgres did not become ready"; exit 1; }
PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"

su() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops -c "$1"; }
login() { # role password sql
	"${DOCKER[@]}" exec -i -e PGPASSWORD="$2" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$1" -d "${DB:-unheaded_ops}" -c "$3"
}
verifier() { login audit_verifier "$VPW" "$1"; }
writer() { login ops_writer "$WPW" "$1"; }
adder() { login audit_writer "$APW" "$1"; }

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
ok() { # label cmd...
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then pass "$label"; else fail "$label"; sed 's/^/    /' "$TMP/out" | tail -4; fi
}
refused() { # label pattern cmd...: refused, and for that reason
	local label=$1 why=$2; shift 2
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"
	elif grep -q -E "$why" "$TMP/out"; then pass "$label refused"
	else fail "$label: refused, but not for '$why'"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
is() { # label want sql (as the superuser)
	local got; got="$(su "$3" 2>&1)" || true
	if [[ "$got" == "$2" ]]; then pass "$1"; else fail "$1: got '$got', want '$2'"; fi
}
FILE=078_ops_audit_chain_v2.sql

# 1. The ledger and the logins.
is "bootstrap recorded 078 in unheaded_ops" 1 "SELECT count(*) FROM well_schema_migrations WHERE filename = '$FILE'"
is "audit_events still belongs to well_ops_owner" well_ops_owner "SELECT tableowner FROM pg_tables WHERE tablename = 'audit_events'"
is "audit_verifier is a plain login, 3 connections" "t|f|f|f|f|f|3" \
	"SELECT rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolreplication, rolbypassrls, rolconnlimit FROM pg_roles WHERE rolname = 'audit_verifier'"
is "it holds SELECT on audit_events and nothing else here" "audit_events:SELECT" \
	"SELECT string_agg(table_name || ':' || privilege_type, ',' ORDER BY table_name, privilege_type) FROM information_schema.role_table_grants WHERE grantee = 'audit_verifier'"
is "it may call neither of the writers' functions" "" "SELECT string_agg(proname, ',') FROM pg_proc WHERE proname LIKE 'audit_chain%' AND has_function_privilege('audit_verifier', oid, 'EXECUTE')"
is "audit_writer_claude is one too, 6 connections, with the same rights" "t|f|f|f|f|f|6|2|0" \
	"SELECT rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolreplication, rolbypassrls, rolconnlimit, (SELECT count(*) FROM pg_proc p WHERE p.proname LIKE 'audit_chain%' AND has_function_privilege('audit_writer_claude', p.oid, 'EXECUTE')), (SELECT count(*) FROM information_schema.column_privileges WHERE grantee = 'audit_writer_claude') FROM pg_roles WHERE rolname = 'audit_writer_claude'"
is "no other login may add a row, by INSERT or by the functions" "" \
	"SELECT string_agg(rolname, ',') FROM pg_roles WHERE rolcanlogin AND NOT rolsuper AND rolname NOT IN ('audit_writer', 'audit_writer_claude') AND (has_table_privilege(oid, 'audit_events', 'INSERT') OR has_any_column_privilege(oid, 'audit_events', 'INSERT') OR EXISTS (SELECT 1 FROM pg_proc p WHERE p.proname LIKE 'audit_chain%' AND has_function_privilege(pg_roles.oid, p.oid, 'EXECUTE')))"
is "audit_writer is a plain login, 4 connections" "t|f|f|f|f|f|4" \
	"SELECT rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolreplication, rolbypassrls, rolconnlimit FROM pg_roles WHERE rolname = 'audit_writer'"
is "it holds no table, column or sequence here" 0 \
	"SELECT (SELECT count(*) FROM information_schema.role_table_grants WHERE grantee = 'audit_writer') + (SELECT count(*) FROM information_schema.column_privileges WHERE grantee = 'audit_writer') + (SELECT count(*) FROM information_schema.usage_privileges WHERE grantee = 'audit_writer')"
is "it may call the two functions, and of ours no other that PUBLIC may not" "audit_chain_append,audit_chain_head" \
	"SELECT string_agg(p.proname, ',' ORDER BY p.proname) FROM pg_proc p WHERE p.pronamespace = 'public'::regnamespace AND has_function_privilege('audit_writer', p.oid, 'EXECUTE') AND NOT has_function_privilege('public', p.oid, 'EXECUTE')"
is "both run as the table's owner, with a fixed search path" 2 \
	"SELECT count(*) FROM pg_proc WHERE proname LIKE 'audit_chain%' AND pg_get_userbyid(proowner) = 'well_ops_owner' AND prosecdef AND proconfig = ARRAY['search_path=pg_catalog, pg_temp']"
is "neither role is a member of another" 0 "SELECT count(*) FROM pg_auth_members WHERE member IN ('audit_verifier'::regrole, 'audit_writer'::regrole, 'audit_writer_claude'::regrole)"
refused "audit_writer reading audit_events" 'permission denied' adder "SELECT count(*) FROM audit_events"
DB=unheaded_config refused "audit_writer connecting to unheaded_config" 'permission denied for database' adder "SELECT 1"
ok "audit_verifier reads audit_events" verifier "SELECT count(*) FROM audit_events"
refused "audit_verifier INSERT" 'permission denied' verifier "INSERT INTO audit_events (id) VALUES ('x')"
refused "audit_verifier UPDATE" 'permission denied' verifier "UPDATE audit_events SET action = 'x'"
refused "audit_verifier reading llm_requests" 'permission denied' verifier "SELECT count(*) FROM llm_requests"
DB=unheaded_config refused "audit_verifier connecting to unheaded_config" 'permission denied for database' verifier "SELECT 1"
refused "ops_writer UPDATE" 'permission denied' writer "UPDATE audit_events SET action = 'x'"
refused "ops_writer DELETE" 'permission denied' writer "DELETE FROM audit_events"
refused "the owner's TRUNCATE" 'append-only' su "SET ROLE well_ops_owner; TRUNCATE audit_events"

# 2. The table's own rules.
row() { # id version seq hash
	echo "INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, hash, hash_version, chain_seq, chain_hash) VALUES ('$1', now(), 'system', 'info', 'x', 'success', repeat('0', 64), $2, $3, $4)"
}
H96="repeat('a', 96)"
refused "a place without a hash" audit_events_chain_shape su "$(row a 2 1 NULL)"
refused "a hash without a place" audit_events_chain_shape su "$(row a 2 NULL "$H96")"
refused "a place without a version" audit_events_chain_shape su "$(row a NULL 1 "$H96")"
refused "version 1 with a place" audit_events_chain_shape su "$(row a 1 1 "$H96")"
refused "place 0" audit_events_chain_shape su "$(row a 2 0 "$H96")"
refused "a hash of 64 digits" audit_events_chain_shape su "$(row a 2 1 "repeat('a', 64)")"
refused "two rows at one place" audit_events_chain_seq_key su "$(row a 2 1 "$H96"); $(row b 2 1 "$H96")"
refused "an old program's INSERT as ops_writer" "permission denied for table audit_events" writer "INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, hash) VALUES ('old', now(), 'system', 'info', 'x', 'success', repeat('0', 64))"
is "none of them is there" 0 "SELECT count(*) FROM audit_events"

refused "ops_writer giving a place" "permission denied" writer "$(row a 2 9223372036854775807 "$H96")"

# 3. The storage.
# The tests start twenty writers at once, which the role's limit is not for, and a
# commit takes a tenth of a second on a machine that others keep busy: thirty
# seconds of waiting tell a slow machine from a fault. The tests of the limits set
# their own.
su "ALTER ROLE audit_writer_claude CONNECTION LIMIT 60" >/dev/null
export WELL_AUDIT_LOCK_TIMEOUT=30s
export WELL_TEST_CHAIN_OPS="host=127.0.0.1 port=$PORT user=ops_writer password=$WPW dbname=unheaded_ops sslmode=disable"
export WELL_TEST_CHAIN_WRITER="host=127.0.0.1 port=$PORT user=audit_writer_claude password=$CPW dbname=unheaded_ops sslmode=disable"
export WELL_TEST_CHAIN_ADDER="host=127.0.0.1 port=$PORT user=audit_writer password=$APW dbname=unheaded_ops sslmode=disable"
export WELL_TEST_CHAIN_READER="host=127.0.0.1 port=$PORT user=audit_verifier password=$VPW dbname=unheaded_ops sslmode=disable"
export WELL_TEST_CHAIN_OWNER="host=127.0.0.1 port=$PORT user=unheaded password=$PW dbname=unheaded_ops sslmode=disable"
su "ALTER ROLE app_zhen PASSWORD '$APW'" >/dev/null
if (cd "$R" && WELL_TEST_ZHEN_DSN="host=127.0.0.1 port=$PORT user=app_zhen password=$APW dbname=unheaded_zhen sslmode=disable" \
	go test -count=1 -tags wellint -run '^TestWellActions' ./pkg/champion/pgstore/ -v >"$TMP/go.out" 2>&1) && grep -q -- '--- PASS: TestWellActions' "$TMP/go.out"; then
	pass "no content keeps an action out of zhen_actions either"
else
	fail "an action kept itself out of zhen_actions"; grep -E '_test.go|^FAIL|panic' "$TMP/go.out" | head -12 | cut -c1-240 | sed 's/^/    /'
fi
if (cd "$R" && go test -count=1 -timeout 40m -race -p 1 -tags wellint -run '^TestChain' ./pkg/audit/storage/ -v >"$TMP/go.out" 2>&1) &&
	grep -q -- '--- PASS: TestChain_ManyWritersOneChain' "$TMP/go.out" && grep -q -- '--- PASS: TestChain_EachKind' "$TMP/go.out"; then
	pass "go test -tags wellint ./pkg/audit/storage"
	sed -n 's/.*COST /       /p' "$TMP/go.out"
else
	fail "the storage against the server"; grep -E -- '--- FAIL|^FAIL|panic|_test.go' "$TMP/go.out" | head -25 | sed 's/^/    /'
fi
if (cd "$R" && go test -count=1 -tags wellint -run '^TestWellTrail' ./cmd/zhen-agentd/ ./cmd/zhen-claude/ -v >"$TMP/go.out" 2>&1) && [[ "$(grep -c -- '^--- PASS: TestWellTrail' "$TMP/go.out")" == 2 ]]; then
	pass "each program says at its start that it has the other one's login"
else
	fail "a program with the other one's login"; grep -E '_test.go|^FAIL|panic' "$TMP/go.out" | head -12 | cut -c1-240 | sed 's/^/    /'
fi
before="$(su "SELECT count(*) FROM audit_events")"
if (cd "$R" && go test -tags wellint -run '^$' -fuzz '^FuzzChain_EveryEventIsOneRow$' -fuzztime "${WELL_TEST_FUZZ:-4000x}" -parallel 2 ./pkg/audit/storage/ >"$TMP/fuzz.out" 2>&1); then
	events=$(($(su "SELECT count(*) FROM audit_events") - before))
	((events > 0)) && pass "whatever an event holds, it is one row ($events events)" || fail "the fuzz run wrote no event"
else
	fail "an event kept itself out"; tail -25 "$TMP/fuzz.out" | cut -c1-300 | sed 's/^/    /'
fi
unset WELL_AUDIT_LOCK_TIMEOUT WELL_TEST_CHAIN_OPS WELL_TEST_CHAIN_WRITER WELL_TEST_CHAIN_ADDER WELL_TEST_CHAIN_READER WELL_TEST_CHAIN_OWNER

# 4. The command. Rows come from the Go test's last chain, still there.
export WELL_HOST=127.0.0.1 WELL_PORT="$PORT" WELL_SSLMODE=disable WELL_PASSWORD="$VPW"
export HOME="$TMP" # no config file of the operator's
exits() { # label want pattern cmd...
	local label=$1 want=$2 pattern=$3 rc=0; shift 3
	"$@" >"$TMP/out" 2>&1 || rc=$?
	if ((rc == want)) && grep -q -E "$pattern" "$TMP/out"; then pass "$label (exit $rc)"
	else fail "$label: exit $rc, want $want and '$pattern'"; tail -4 "$TMP/out" | sed 's/^/    /'; fi
}
CLI=("$TMP/unheaded-cli" audit verify)
is "there is a chain to check" t "SELECT count(*) > 100 FROM audit_events WHERE chain_seq IS NOT NULL"
exits "a whole chain" 0 '^whole$' "${CLI[@]}"
exits "the wrong password" 2 'not checked' env WELL_PASSWORD=wrong "${CLI[@]}"
exits "no server" 2 'not checked' env WELL_PORT=1 "${CLI[@]}"
exits "no password" 2 'not checked' env -u WELL_PASSWORD "${CLI[@]}"

mkdir -p "$TMP/state" "$TMP/textfile"
export AUDIT_CHAIN_CLI="$TMP/unheaded-cli" AUDIT_CHAIN_ANCHOR="$TMP/state/anchor"
export PLATFORM_SCHEDULE_RUNNER="$R/scripts/monitoring/audit-chain-check.sh"
DAILY=("$R/scripts/monitoring/platform-schedule.sh" audit-chain "$R/configs/audit-chain-accepted" "$TMP/textfile")
verdict() { # label want
	if grep -q "^unheaded_schedule_last_exit_code{schedule=\"audit-chain\"} $2\$" "$TMP/textfile/schedule_audit-chain.prom"; then pass "$1"; else fail "$1"; fi
}
exits "the daily run, first" 0 '^anchor \{' "${DAILY[@]}"
verdict "leaves the verdict 0" 0
exits "the daily run, against its anchor" 0 '^anchor: 20' "${DAILY[@]}"
su "ALTER TABLE audit_events DISABLE TRIGGER USER" >/dev/null
su "CREATE TABLE chain_kept AS SELECT * FROM audit_events WHERE chain_seq > (SELECT max(chain_seq) - 5 FROM audit_events)" >/dev/null
su "DELETE FROM audit_events WHERE id IN (SELECT id FROM chain_kept)" >/dev/null
exits "five rows cut off the end, without an anchor" 0 'would not show' env -u AUDIT_CHAIN_ANCHOR "${CLI[@]}"
exits "five rows cut off the end, the daily run" 1 '^BROKEN: cut' "${DAILY[@]}"
verdict "leaves the verdict 1" 1
exits "and the day after" 1 '^BROKEN: cut' "${DAILY[@]}"
su "INSERT INTO audit_events SELECT * FROM chain_kept; DROP TABLE chain_kept" >/dev/null
su "UPDATE audit_events SET actor_id = 'someone else' WHERE chain_seq = 7" >/dev/null
exits "who acted, changed by the owner" 1 '^BROKEN: changed at row 7 ' "${CLI[@]}"
cp "$TMP/state/anchor" "$TMP/anchor.before"
exits "the daily run over it" 1 '^BROKEN: changed at row 7 ' "${DAILY[@]}"
ok "leaves the anchor where it was" cmp "$TMP/state/anchor" "$TMP/anchor.before"
mark="$("${CLI[@]}" 2>/dev/null | sed -n 's/^BROKEN.*\[mark \([0-9a-f]*\)\]$/\1/p')" || true
echo "$mark a drill" >"$TMP/accepted"
exits "the same break, accepted" 0 'accepted: changed at row 7 ' "${CLI[@]}" --accepted "$TMP/accepted"
su "UPDATE audit_events SET actor_id = 'and another' WHERE chain_seq = 7" >/dev/null
exits "the same row changed again" 1 '^BROKEN: changed at row 7 ' "${CLI[@]}" --accepted "$TMP/accepted"

# 5. The rollback of 078's header.
rollback="$(sed -n '/^-- Rollback, with/,/^-- and the columns stay/{/^--   /{s/^-- *//;p}}' "$SRC/$FILE")"
ok "the rollback" su "$rollback"
ok "and the file again" su "$(cat "$SRC/$FILE")"
ok "the rollback again" su "$rollback"
is "leaves no role and no function" "0|0" "SELECT (SELECT count(*) FROM pg_roles WHERE rolname IN ('audit_writer', 'audit_writer_claude', 'audit_verifier')), (SELECT count(*) FROM pg_proc WHERE proname LIKE 'audit_chain%')"
ok "an old program writes after it" writer "INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, hash) VALUES ('old-program', now(), 'system', 'info', 'x', 'success', repeat('0', 64))"
exits "the check has no login any more" 2 'not checked' "${CLI[@]}"
"${DOCKER[@]}" stop -t 1 "$N" >/dev/null 2>&1 || true
exits "the server gone, the daily run" 2 'not checked' "${DAILY[@]}"
verdict "leaves the verdict 2" 2

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
