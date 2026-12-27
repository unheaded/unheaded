#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks unheaded_ops.expectation_findings, the record of expected signals
# that stayed missing (db/migrations/077; ADR-116 R9), on a throwaway
# PostgreSQL server bootstrapped by db/init.sh from the manifest, never the
# real Well:
#   1. the bootstrap records 077 in postgres and in unheaded_ops; the table,
#      its view and its function belong to well_ops_owner; PUBLIC holds
#      nothing; expectation_recorder logs in with a connection limit of 2,
#      holds INSERT on eight columns and SELECT on the view, and nothing
#      else in the database; ops_writer holds nothing here;
#   2. expectation_recorder, logged in over TCP, records a lasting finding
#      and its clearing, and reads the open ones through the view; the same
#      row twice is refused by the table and taken as nothing by a bare
#      ON CONFLICT (one that names the constraint would need to read the
#      table, which the writer may not);
#   3. the server sets id and recorded_at: the writer can give neither, and
#      a row whose own time is a day behind the server's clock, ahead of it,
#      or infinite is refused, so history cannot be written after the fact;
#   4. a closing row needs the lasting row of that very finding, seen before
#      it; a finding is closed once; a signal has one open finding;
#   5. nobody can UPDATE, DELETE or TRUNCATE while the triggers are on: the
#      writer for want of the privilege, the owner and the superuser by
#      trigger. What the owner and a superuser can still do (switch a
#      trigger off) is shown, not hidden;
#   6. the CHECKs refuse an unknown event, a signal, host or kind of no
#      form, a kind that is not the signal's, a signal that holds an
#      address, an absence of two lines, of none, or with a line break YAML
#      knows, a lasting row inside its window, a row seen before it was
#      first seen;
#   7. the writer cannot read the table, another table, a sequence, nor make
#      anything; ops_reader reads and cannot write; retention_runner reads
#      seen_at and nothing else; ops_writer and a login of another database
#      read nothing;
#   8. well_lint.py has nothing above INFO to say about 077;
#   9. the Go side against this server as expectation_recorder
#      (WELL_TEST_RECORDER_DSN): pkg/compliance/well's RecordExpectations,
#      reading by reading, two collectors at once included.
#
#   scripts/well/test-expectation-findings.sh [--sql-only] [image]   # default postgres:16.15-alpine
#
# --sql-only skips 9 (no Go toolchain needed). WELL_MIGRATIONS_DIR (default
# db/migrations) points the bootstrap at another copy of the migrations, so
# a provocation can be tested. Needs docker (sudo if not in the group).
# Every docker call is capped. The container is this script's own, by name;
# it never touches another.
set -euo pipefail

GO=1
if [[ "${1:-}" == --sql-only ]]; then GO=0; shift; fi
IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(timeout 60 docker)
timeout 20 docker info >/dev/null 2>&1 || DOCKER=(timeout 60 sudo -n docker)
N="qa-expectation-findings-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
REC_PW="rec-$RANDOM$RANDOM"
RD_PW="rd-$RANDOM$RANDOM"
cleanup() {
	"${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT
FILE=077_ops_expectation_findings.sql

mkdir -p "$TMP/db"
cp -a "$SRC" "$TMP/db/migrations"
cp "$R/db/init.sh" "$TMP/db/init.sh"
# The role's password goes in as db/init.sh takes it, from the environment.
"${DOCKER[@]}" run -d --rm --name "$N" -p 127.0.0.1::5432 \
	-e POSTGRES_USER=unheaded -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres \
	-e EXPECTATION_RECORDER_PASSWORD="$REC_PW" \
	-v "$TMP/db/migrations:/migrations:ro" -v "$TMP/db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro" \
	"$IMAGE" -c fsync=off >/dev/null
ready=0
for _ in $(seq 1 "${WELL_TEST_READY_SECS:-300}"); do
	# pg_isready answers during init too; the ledger row for 077 is the last
	# thing the bootstrap writes to unheaded_ops, and the passwords come
	# after the migrations: wait for a login of the role itself.
	if "${DOCKER[@]}" exec -e PGPASSWORD="$REC_PW" "$N" psql -X -q -At -h 127.0.0.1 -U expectation_recorder -d unheaded_ops \
		-c "SELECT 1" 2>/dev/null | grep -q 1; then
		ready=1
		break
	fi
	sleep 1
done
((ready)) || { "${DOCKER[@]}" logs "$N" 2>&1 | tail -20; echo "postgres did not become ready with 077 applied and expectation_recorder able to log in"; exit 1; }
PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"

sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops -c "$1"; }
# login ROLE PASSWORD SQL [DATABASE]: a real login over TCP, not SET ROLE.
login() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$2" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$1" -d "${4:-unheaded_ops}" -c "$3"; }
# Passwords exist only inside this throwaway container.
sq "ALTER ROLE ops_writer PASSWORD '$RD_PW'; ALTER ROLE ops_reader PASSWORD '$RD_PW'; ALTER ROLE retention_runner PASSWORD '$RD_PW'; ALTER ROLE config_reader PASSWORD '$RD_PW';" >/dev/null
w() { login expectation_recorder "$REC_PW" "$1"; }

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
denied() { # label cmd...: refused for want of the privilege, not by a constraint or a trigger
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"
	elif grep -q -E 'permission denied|must be owner' "$TMP/out"; then pass "$label denied"
	else fail "$label: refused, but not for want of the privilege"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
by() { # label constraint-or-words cmd...: refused, and by that very rule
	local label=$1 rule=$2; shift 2
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was taken"
	elif grep -q -E "$rule" "$TMP/out"; then pass "$label refused"
	else fail "$label: refused, but not by $rule"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
is() { # label want sql (as the superuser)
	local got; got="$(sq "$3" 2>&1)" || true
	if [[ "$got" == "$2" ]]; then pass "$1"; else fail "$1: got '$got', want '$2'"; fi
}
COLS="host, signal, kind, event, first_seen, seen_at, window_seconds, absence"
INS="INSERT INTO expectation_findings ($COLS)"
ABS="the application is down and nobody can log in"
# Times are the server's own: a reading is seen minutes before it is
# written down. FIRST is two days ago, the same value all through one run.
FIRST="$(sq "SELECT date_trunc('second', now() - interval '2 days')")"
ago() { echo "now() - interval '$1'"; }
# row EVENT SEEN_AT-EXPRESSION [SIGNAL]: a row for west, first seen FIRST, window 5m.
row() { local s="${3:-west/unit/app}"; echo "$INS VALUES ('west', '$s', '$(cut -d/ -f2 <<<"$s")', '$1', '$FIRST', $2, 300, '$ABS')"; }

# 1. Ledger, owner, grants.
if [[ "$("${DOCKER[@]}" exec -i "$N" psql -X -q -At -U unheaded -d postgres -c "SELECT count(*) FROM well_schema_migrations WHERE filename = '$FILE'")" == 1 ]]; then pass "bootstrap recorded 077 in postgres"; else fail "077 not in postgres' ledger"; fi
is "bootstrap recorded 077 in unheaded_ops" 1 "SELECT count(*) FROM well_schema_migrations WHERE filename = '$FILE'"
for t in expectation_findings expectation_findings_open; do
	is "$t belongs to well_ops_owner" well_ops_owner "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = '$t'::regclass"
	is "PUBLIC holds nothing on $t" 0 "SELECT count(*) FROM information_schema.role_table_grants WHERE table_name = '$t' AND grantee = 'PUBLIC'"
done
is "the function belongs to well_ops_owner, and PUBLIC may not call it" "well_ops_owner|false" \
	"SELECT pg_get_userbyid(proowner) || '|' || has_function_privilege('public', oid, 'EXECUTE') FROM pg_proc WHERE proname = 'expectation_findings_hold'"
is "expectation_recorder may log in, two connections at most, and is nobody's member" "true|2|0" \
	"SELECT rolcanlogin || '|' || rolconnlimit || '|' || (SELECT count(*) FROM pg_auth_members m WHERE m.member = r.oid) FROM pg_roles r WHERE rolname = 'expectation_recorder'"
is "it is no superuser and makes no role or database" "false|false|false|false" \
	"SELECT rolsuper || '|' || rolcreaterole || '|' || rolcreatedb || '|' || rolbypassrls FROM pg_roles WHERE rolname = 'expectation_recorder'"
is "it holds no privilege on the table as a whole" 0 \
	"SELECT count(*) FROM information_schema.role_table_grants WHERE table_name = 'expectation_findings' AND grantee = 'expectation_recorder'"
is "it holds INSERT on the eight columns a reading gives, and on no other" "absence,event,first_seen,host,kind,seen_at,signal,window_seconds" \
	"SELECT string_agg(column_name, ',' ORDER BY column_name) FROM information_schema.column_privileges WHERE table_name = 'expectation_findings' AND grantee = 'expectation_recorder' AND privilege_type = 'INSERT'"
is "it holds no other column privilege" 0 \
	"SELECT count(*) FROM information_schema.column_privileges WHERE table_name = 'expectation_findings' AND grantee = 'expectation_recorder' AND privilege_type <> 'INSERT'"
is "it holds SELECT on the view, and that is all it holds in the database" "expectation_findings_open:SELECT" \
	"SELECT string_agg(table_name || ':' || privilege_type, ' ' ORDER BY table_name, privilege_type) FROM information_schema.role_table_grants WHERE grantee = 'expectation_recorder'"
is "ops_writer holds nothing on the table or the view" 0 \
	"SELECT (SELECT count(*) FROM information_schema.role_table_grants WHERE table_name LIKE 'expectation_findings%' AND grantee = 'ops_writer') + (SELECT count(*) FROM information_schema.column_privileges WHERE table_name LIKE 'expectation_findings%' AND grantee = 'ops_writer')"
is "ops_reader holds SELECT alone" "SELECT" \
	"SELECT string_agg(privilege_type, ',' ORDER BY privilege_type) FROM information_schema.role_table_grants WHERE table_name = 'expectation_findings' AND grantee = 'ops_reader'"
is "retention_runner holds no table privilege, and SELECT on seen_at alone" "0|SELECT:seen_at" \
	"SELECT (SELECT count(*) FROM information_schema.role_table_grants WHERE table_name = 'expectation_findings' AND grantee = 'retention_runner') || '|' || (SELECT string_agg(privilege_type || ':' || column_name, ',') FROM information_schema.column_privileges WHERE table_name = 'expectation_findings' AND grantee = 'retention_runner')"
is "the table says what it is to a reader in psql" t "SELECT obj_description('expectation_findings'::regclass) LIKE '%two hours%' AND obj_description('expectation_findings'::regclass) LIKE '%no row is not%' AND obj_description('expectation_findings'::regclass) LIKE '%switch that off%'"

# 2. The writer.
ok "expectation_recorder records a lasting finding" w "$(row lasting "$(ago '6 hours')")"
is "it is open" "west|west/unit/app|300" "SELECT host || '|' || signal || '|' || window_seconds FROM expectation_findings_open"
ok "it reads the open findings through the view" w "SELECT count(*) FROM expectation_findings_open WHERE host = 'west'"
by "the same finding recorded as lasting twice" 'has an open finding' w "$(row lasting "$(ago '5 hours')")"
ok "a second signal, to be withdrawn" w "$(row lasting "$(ago '6 hours')" west/unit/other)"
ok "ops_reader, for the checks below" login ops_reader "$RD_PW" "SELECT count(*) FROM expectation_findings"
ok "it records the clearing" w "$(row cleared "$(ago '3 hours')")"
is "that one is open no more" "west/unit/other" "SELECT string_agg(signal, ',') FROM expectation_findings_open"
ok "... and the withdrawing of the other" w "$(row withdrawn "$(ago '2 hours')" west/unit/other)"
is "withdrawn closes a finding too" 0 "SELECT count(*) FROM expectation_findings_open"
denied "ON CONFLICT that names the constraint (it would need to read the table's columns)" w "$(row lasting "$(ago '5 hours')") ON CONFLICT ON CONSTRAINT expectation_findings_once DO NOTHING"
ok "the closed finding's lasting row again, with ON CONFLICT, is nothing" w "$(row lasting "$(ago '5 hours')") ON CONFLICT DO NOTHING"
is "four rows, the lasting ones as they were" "4|2" "SELECT count(*) || '|' || count(*) FILTER (WHERE event = 'lasting' AND seen_at < now() - interval '5 hours 30 minutes') FROM expectation_findings"

# 3. The server's clock, and the server's numbers.
is "recorded_at is the server's clock" t "SELECT bool_and(recorded_at > now() - interval '10 minutes' AND recorded_at <= now()) FROM expectation_findings"
denied "the writer gives recorded_at (2020)" w "INSERT INTO expectation_findings ($COLS, recorded_at) VALUES ('west', 'west/unit/back', 'unit', 'lasting', '2020-01-01 06:00:00+00', '2020-01-01 06:10:00+00', 300, '$ABS', '2020-01-01 06:10:01+00')"
denied "the writer gives id" w "INSERT INTO expectation_findings (id, $COLS) OVERRIDING SYSTEM VALUE VALUES (999999, 'west', 'west/unit/id', 'unit', 'lasting', '$FIRST', $(ago '1 hour'), 300, '$ABS')"
denied "the writer asks the identity sequence for a number" w "SELECT nextval(pg_get_serial_sequence('public.expectation_findings', 'id'))"
by "a reading two days old (first seen and seen in the past, written now)" expectation_findings_seen_now w "$INS VALUES ('west', 'west/unit/old', 'unit', 'lasting', now() - interval '30 days', now() - interval '2 days', 300, '$ABS')"
by "a reading from 1999" expectation_findings_seen_now w "$INS VALUES ('west', 'west/unit/old', 'unit', 'lasting', '1999-01-01 06:00:00+00', '1999-01-01 06:10:00+00', 300, '$ABS')"
by "a reading seen in 2099" expectation_findings_seen_now w "$INS VALUES ('west', 'west/unit/future', 'unit', 'lasting', '$FIRST', '2099-01-01 06:10:00+00', 300, '$ABS')"
by "a reading seen eleven minutes ahead of the server" expectation_findings_seen_now w "$INS VALUES ('west', 'west/unit/future', 'unit', 'lasting', '$FIRST', now() + interval '11 minutes', 300, '$ABS')"
ok "a finding first seen a year ago, seen now, is history that can be true" w "$INS VALUES ('west', 'west/unit/longago', 'unit', 'lasting', now() - interval '365 days', $(ago '1 minute'), 300, '$ABS')"
by "first seen at -infinity" expectation_findings_first_seen_check w "$INS VALUES ('west', 'west/unit/inf', 'unit', 'lasting', '-infinity', $(ago '1 minute'), 300, '$ABS')"
by "seen at infinity" expectation_findings_seen_at_check w "$INS VALUES ('west', 'west/unit/inf', 'unit', 'lasting', '$FIRST', 'infinity', 300, '$ABS')"
# With the privilege it is still the server's: the owner's own insert gets now().
ok "the owner inserts with a recorded_at of its own choosing" sq "SET ROLE well_ops_owner; INSERT INTO expectation_findings ($COLS, recorded_at) VALUES ('west', 'west/unit/owner', 'unit', 'lasting', '$FIRST', $(ago '1 minute'), 300, '$ABS', '2020-01-01 00:00:00+00')"
is "and the row carries the server's time all the same" t "SELECT recorded_at > now() - interval '10 minutes' FROM expectation_findings WHERE signal = 'west/unit/owner'"

# 4. Openings and closings belong together.
by "cleared with no lasting row before it" 'needs the lasting row' w "$(row cleared "$(ago '1 hour')" west/unit/orphan)"
by "withdrawn with no lasting row before it" 'needs the lasting row' w "$(row withdrawn "$(ago '1 hour')" west/unit/orphan)"
by "cleared for another first-seen time than the finding's" 'needs the lasting row' w "$INS VALUES ('west', 'west/unit/longago', 'unit', 'cleared', now() - interval '364 days', $(ago '30 seconds'), 300, '$ABS')"
# west/unit/owner is open with the very first-seen time FIRST: only the host is another.
by "cleared for another host than the finding's" 'needs the lasting row' w "$INS VALUES ('east', 'west/unit/owner', 'unit', 'cleared', '$FIRST', now(), 300, '$ABS')"
ok "a third finding" w "$(row lasting "$(ago '90 minutes')" west/unit/third)"
by "cleared dated before its lasting row was seen" 'needs the lasting row' w "$(row cleared "$(ago '100 minutes')" west/unit/third)"
by "cleared dated at the very time its lasting row was seen" 'needs the lasting row' w "$(row cleared "(SELECT seen_at FROM expectation_findings_open WHERE signal = 'west/unit/third')" west/unit/third)"
by "a second lasting row for a signal whose finding is open" 'has an open finding' w "$INS VALUES ('west', 'west/unit/third', 'unit', 'lasting', now() - interval '3 hours', $(ago '10 minutes'), 300, '$ABS')"
by "withdrawn for a finding that is cleared" expectation_findings_closed_once w "$(row withdrawn "$(ago '1 hour')")"
by "cleared for a finding that is withdrawn" expectation_findings_closed_once w "$(row cleared "$(ago '1 hour')" west/unit/other)"
ok "the third one clears" w "$(row cleared "$(ago '20 minutes')" west/unit/third)"
ok "and is missing again later: a new finding of the same signal" w "$INS VALUES ('west', 'west/unit/third', 'unit', 'lasting', now() - interval '15 minutes', $(ago '1 minute'), 300, '$ABS')"

# 5. Nobody rewrites the record while the triggers are on.
before="$(sq "SELECT count(*) FROM expectation_findings")"
denied "the writer's UPDATE" w "UPDATE expectation_findings SET absence = 'x'"
denied "the writer's DELETE" w "DELETE FROM expectation_findings"
denied "the writer's TRUNCATE" w "TRUNCATE expectation_findings"
denied "the writer's SELECT of the table" w "SELECT count(*) FROM expectation_findings"
denied "the writer's COPY out of the table" w "COPY expectation_findings TO STDOUT"
denied "the writer drops the trigger" w "DROP TRIGGER trg_expectation_findings_append_only ON expectation_findings"
denied "the writer disables the trigger" w "ALTER TABLE expectation_findings DISABLE TRIGGER trg_expectation_findings_append_only"
denied "the writer replaces the trigger's function" w "CREATE OR REPLACE FUNCTION expectation_findings_hold() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'"
denied "the writer calls the trigger's function" w "SELECT expectation_findings_hold()"
denied "the writer replaces the view" w "CREATE OR REPLACE VIEW expectation_findings_open AS SELECT host, signal, kind, first_seen, seen_at, window_seconds, absence FROM expectation_findings WHERE false"
denied "the writer sets session_replication_role" w "SET session_replication_role = replica"
refused "the owner's UPDATE" sq "SET ROLE well_ops_owner; UPDATE expectation_findings SET absence = 'x'"
refused "the owner's DELETE" sq "SET ROLE well_ops_owner; DELETE FROM expectation_findings"
refused "the owner's TRUNCATE" sq "SET ROLE well_ops_owner; TRUNCATE expectation_findings"
refused "the superuser's UPDATE" sq "UPDATE expectation_findings SET absence = 'x'"
refused "the superuser's DELETE" sq "DELETE FROM expectation_findings"
refused "the superuser's TRUNCATE" sq "TRUNCATE expectation_findings"
is "the record is whole" "$before|0" "SELECT count(*) || '|' || count(*) FILTER (WHERE absence = 'x') FROM expectation_findings"
# What "append-only" does not mean: the owner and a superuser can switch it
# off. Shown here in a transaction that is rolled back, so that the header's
# sentence is held to the server and nobody reads more into the word.
if sq "BEGIN; SET ROLE well_ops_owner; ALTER TABLE expectation_findings DISABLE TRIGGER trg_expectation_findings_append_only; UPDATE expectation_findings SET absence = 'x' WHERE signal = 'west/unit/owner'; ROLLBACK" >"$TMP/out" 2>&1; then
	pass "by trigger only: the owner can switch the trigger off and rewrite a row (rolled back here), as 077's header says"
else
	fail "the owner could not switch the trigger off: 077's header and the wiki say it can"; sed 's/^/    /' "$TMP/out" | tail -2
fi
is "the record is whole after that" "$before|0" "SELECT count(*) || '|' || count(*) FILTER (WHERE absence = 'x') FROM expectation_findings"

# 6. What the table refuses.
bad() { # label values: one good row with one thing wrong, refused by a constraint of the table and by nothing else
	if w "$INS VALUES ($2)" >"$TMP/out" 2>&1; then fail "$1: was taken"
	elif grep -q -E 'violates (check|not-null) constraint' "$TMP/out"; then pass "$1 refused"
	else fail "$1: refused, but not by a constraint"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
G="'west', 'west/unit/z', 'unit', 'lasting', now() - interval '2 hours', now() - interval '1 hour', 300, '$ABS'"
ok "the row these are made from is taken" w "$INS VALUES (${G/west\/unit\/z/west\/unit\/good})"
bad "an unknown event" "${G/\'lasting\'/\'reopened\'}"
bad "a signal with a space" "${G/west\/unit\/z/west\/unit\/a b}"
bad "a signal of two parts" "${G/west\/unit\/z/west\/z}"
bad "a signal with a line break" "${G/west\/unit\/z/west\/unit\/a$'\n'b}"
bad "a signal whose name is an address" "${G/west\/unit\/z/west\/unit\/10.1.2.3}"
bad "a host that is an address" "${G/\'west\',/\'192.0.2.7:5432\',}"
bad "a kind in capitals" "${G/\'unit\',/\'UNIT\',}"
bad "a kind that is not the signal's" "${G/\'unit\',/\'timer\',}"
bad "an empty absence" "${G/\'$ABS\'/\'\'}"
bad "an absence of two lines" "${G/\'$ABS\'/E\'one\\ntwo\'}"
bad "an absence with U+0085" "${G/\'$ABS\'/U\&\'a\\0085b\'}"
bad "an absence with U+2028" "${G/\'$ABS\'/U\&\'a\\2028b\'}"
bad "an absence with U+2029" "${G/\'$ABS\'/U\&\'a\\2029b\'}"
bad "an absence of 301 bytes" "${G/\'$ABS\'/repeat(\'a\', 301)}"
bad "an absence of a megabyte" "${G/\'$ABS\'/repeat(\'a\', 1048576)}"
bad "a window below zero" "${G/ 300,/ -1,}"
bad "lasting, and seen inside its window" "${G/interval \'2 hours\', now() - interval \'1 hour\'/interval \'64 minutes\', now() - interval \'1 hour\'}"
bad "seen before it was first seen" "${G/interval \'2 hours\'/interval \'30 minutes\'}"
bad "no first-seen time" "${G/now() - interval \'2 hours\'/NULL}"
# The order of the two times by its own rule: for a lasting row the window says
# it too, and for a closing one the trigger, so the trigger is switched off
# here, in a transaction that ends.
by "a closing row seen before it was first seen, with the trigger out of the way" expectation_findings_order \
	sq "BEGIN; ALTER TABLE expectation_findings DISABLE TRIGGER trg_expectation_findings_hold; $INS VALUES ('west', 'west/unit/order', 'unit', 'cleared', now(), now() - interval '1 hour', 300, '$ABS'); ROLLBACK"
is "none of them is in the table" 0 "SELECT count(*) FROM expectation_findings WHERE signal NOT IN ('west/unit/app', 'west/unit/other', 'west/unit/good', 'west/unit/third', 'west/unit/longago', 'west/unit/owner') OR host <> 'west' OR event = 'reopened'"
# Said in the header, and so here: one login writes for every host.
ok "a row for another host by the same login is taken (one login for all hosts)" w "$INS VALUES ('east', 'east/unit/app', 'unit', 'lasting', now() - interval '2 hours', now() - interval '1 hour', 300, '$ABS')"

# 7. The writer's reach, and the readers.
denied "the writer reads another table of the database" w "SELECT count(*) FROM retention_runs"
denied "the writer reads the audit trail" w "SELECT count(*) FROM audit_events"
denied "the writer makes a table" w "CREATE TABLE review_x (a int)"
denied "the writer makes a temporary table" w "CREATE TEMP TABLE review_t (a int)"
denied "the writer replaces well_append_only()" w "CREATE OR REPLACE FUNCTION well_append_only() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'"
refused "the writer logs in to another database" login expectation_recorder "$REC_PW" "SELECT 1" unheaded_app
ok "ops_reader SELECT" login ops_reader "$RD_PW" "SELECT count(*) FROM expectation_findings; SELECT count(*) FROM expectation_findings_open"
denied "ops_reader INSERT" login ops_reader "$RD_PW" "$(row lasting "$(ago '1 hour')" west/unit/reader)"
denied "ops_writer INSERT" login ops_writer "$RD_PW" "$(row lasting "$(ago '1 hour')" west/unit/opswriter)"
denied "ops_writer reads the table" login ops_writer "$RD_PW" "SELECT count(*) FROM expectation_findings"
denied "ops_writer reads the view" login ops_writer "$RD_PW" "SELECT count(*) FROM expectation_findings_open"
ok "retention_runner reads the oldest seen_at" login retention_runner "$RD_PW" "SELECT min(seen_at) FROM expectation_findings"
denied "retention_runner reads a signal" login retention_runner "$RD_PW" "SELECT signal FROM expectation_findings"
denied "retention_runner reads an absence" login retention_runner "$RD_PW" "SELECT absence FROM expectation_findings"
denied "retention_runner INSERT" login retention_runner "$RD_PW" "$(row lasting "$(ago '1 hour')" west/unit/runner)"
denied "retention_runner DELETE" login retention_runner "$RD_PW" "DELETE FROM expectation_findings"
refused "a login of another database reads it" login config_reader "$RD_PW" "SELECT count(*) FROM expectation_findings"

# 8. The Well lint on the new file. The whole directory, as
# scripts/check-well-lint.sh reads it (some rules are cross-file).
if python3 "$R/scripts/well/well_lint.py" --format json --fail-on NONE "$SRC"/*.sql >"$TMP/lint.json" 2>&1 &&
	python3 -c 'import json,sys; f=[x for x in json.load(open(sys.argv[1]))["findings"] if x["file"].endswith(sys.argv[2]) and x["severity"] != "INFO"]; [print("   ", x["rule"], x["message"]) for x in f]; sys.exit(1 if f else 0)' "$TMP/lint.json" "$FILE"; then
	pass "well_lint: nothing above INFO on 077"
else
	fail "well_lint findings on 077"
fi

# 9. Go against this server, as the record's own login.
if ((GO)); then
	export WELL_TEST_RECORDER_DSN="postgres://expectation_recorder:$REC_PW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
	export WELL_TEST_OPS_READER_DSN="postgres://ops_reader:$RD_PW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
	if (cd "$R" && go test -count=1 -race ./pkg/compliance/well/ -run 'TestIntegrationRecordExpectations' -v >"$TMP/go.out" 2>&1); then
		if grep -q -- '--- SKIP' "$TMP/go.out"; then
			fail "RecordExpectations against this server: skipped"
		elif ! grep -q -- '--- PASS' "$TMP/go.out"; then
			fail "RecordExpectations against this server: no test matched"
		else
			pass "RecordExpectations against this server, as expectation_recorder"
		fi
	else
		fail "RecordExpectations against this server"; tail -30 "$TMP/go.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_RECORDER_DSN WELL_TEST_OPS_READER_DSN
	is "its nine rows are there, and none open but the one still missing" "9|1" \
		"SELECT (SELECT count(*) FROM expectation_findings WHERE host = 'itest') || '|' || (SELECT count(*) FROM expectation_findings_open WHERE host = 'itest')"
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
