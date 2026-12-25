#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks unheaded_ops.expectation_findings, the record of expected signals
# that stayed missing (db/migrations/077; ADR-116 R9), on a throwaway
# PostgreSQL server bootstrapped by db/init.sh from the manifest, never the
# real Well:
#   1. the bootstrap records 077 in unheaded_ops' ledger; the table and its
#      view belong to well_ops_owner; PUBLIC holds nothing on them;
#   2. ops_writer, logged in over TCP, records a lasting finding and its
#      clearing, and reads the open ones; the same row twice is refused by
#      the table and taken as nothing by ON CONFLICT;
#   3. nobody, owner included, can UPDATE, DELETE or TRUNCATE it: a cleared
#      finding is a new row;
#   4. the CHECKs refuse an unknown event, a signal, host or kind of no
#      form, an absence of two lines or of none, a lasting row inside its
#      window, and a row seen before it was first seen;
#   5. ops_reader reads and cannot write; retention_runner reads seen_at
#      and nothing else; a login of another database (config_reader) reads
#      nothing;
#   6. well_lint.py has nothing above INFO to say about 077;
#   7. the Go side against this server as ops_writer (WELL_TEST_OPS_DSN):
#      pkg/compliance/well's RecordExpectations, reading by reading.
#
#   scripts/well/test-expectation-findings.sh [--sql-only] [image]   # default postgres:16.15-alpine
#
# --sql-only skips 7 (no Go toolchain needed). WELL_MIGRATIONS_DIR (default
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
OPS_PW="ops-$RANDOM$RANDOM"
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
"${DOCKER[@]}" run -d --rm --name "$N" -p 127.0.0.1::5432 \
	-e POSTGRES_USER=unheaded -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres \
	-v "$TMP/db/migrations:/migrations:ro" -v "$TMP/db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro" \
	"$IMAGE" >/dev/null
ready=0
for _ in $(seq 1 "${WELL_TEST_READY_SECS:-300}"); do
	# pg_isready answers during init too; the ledger row for 077 is the last
	# thing the bootstrap writes to unheaded_ops.
	if "${DOCKER[@]}" exec "$N" psql -X -q -At -h 127.0.0.1 -U unheaded -d unheaded_ops \
		-c "SELECT 1 FROM well_schema_migrations WHERE filename = '$FILE'" 2>/dev/null | grep -q 1; then
		ready=1
		break
	fi
	sleep 1
done
((ready)) || { "${DOCKER[@]}" logs "$N" 2>&1 | tail -20; echo "postgres did not become ready with 077 applied"; exit 1; }
PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"

sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops -c "$1"; }
# login ROLE PASSWORD SQL [DATABASE]: a real login over TCP, not SET ROLE.
login() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$2" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$1" -d "${4:-unheaded_ops}" -c "$3"; }
# Passwords exist only inside this throwaway container.
sq "ALTER ROLE ops_writer PASSWORD '$OPS_PW'; ALTER ROLE ops_reader PASSWORD '$RD_PW'; ALTER ROLE retention_runner PASSWORD '$RD_PW'; ALTER ROLE config_reader PASSWORD '$RD_PW';" >/dev/null
w() { login ops_writer "$OPS_PW" "$1"; }

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
ok() { # label cmd... : must succeed
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then pass "$label"; else fail "$label"; sed 's/^/    /' "$TMP/out" | tail -4; fi
}
refused() { # label cmd... : must fail
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"; else pass "$label refused"; fi
}
denied() { # label cmd...: refused for want of the privilege, not by a constraint or a trigger
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"
	elif grep -q -E 'permission denied|must be owner' "$TMP/out"; then pass "$label denied"
	else fail "$label: refused, but not for want of the privilege"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
is() { # label want sql (as the superuser)
	local got; got="$(sq "$3" 2>&1)" || true
	if [[ "$got" == "$2" ]]; then pass "$1"; else fail "$1: got '$got', want '$2'"; fi
}
INS="INSERT INTO expectation_findings (host, signal, kind, event, first_seen, seen_at, window_seconds, absence)"
ABS="the application is down and nobody can log in"
# row EVENT SEEN_AT [SIGNAL]: a row for west, first seen 2026-12-25 06:00Z, window 5m.
row() { echo "$INS VALUES ('west', '${3:-west/unit/app}', 'unit', '$1', '2026-12-25 06:00:00+00', '$2', 300, '$ABS')"; }

# 1. Ledger, owner, grants.
pass "bootstrap recorded 077 in unheaded_ops"
for t in expectation_findings expectation_findings_open; do
	is "$t belongs to well_ops_owner" well_ops_owner "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = '$t'::regclass"
	is "PUBLIC holds nothing on $t" 0 "SELECT count(*) FROM information_schema.role_table_grants WHERE table_name = '$t' AND grantee = 'PUBLIC'"
done
is "ops_writer holds INSERT and SELECT on the table, and nothing else" "INSERT,SELECT" \
	"SELECT string_agg(privilege_type, ',' ORDER BY privilege_type) FROM information_schema.role_table_grants WHERE table_name = 'expectation_findings' AND grantee = 'ops_writer'"
is "ops_reader holds SELECT alone" "SELECT" \
	"SELECT string_agg(privilege_type, ',' ORDER BY privilege_type) FROM information_schema.role_table_grants WHERE table_name = 'expectation_findings' AND grantee = 'ops_reader'"
is "retention_runner holds no table privilege, and SELECT on seen_at alone" "0|SELECT:seen_at" \
	"SELECT (SELECT count(*) FROM information_schema.role_table_grants WHERE table_name = 'expectation_findings' AND grantee = 'retention_runner') || '|' || (SELECT string_agg(privilege_type || ':' || column_name, ',') FROM information_schema.column_privileges WHERE table_name = 'expectation_findings' AND grantee = 'retention_runner')"

# 2. The writer.
ok "ops_writer records a lasting finding" w "$(row lasting '2026-12-25 06:10:00+00')"
is "it is open" "west|west/unit/app|300" "SELECT host || '|' || signal || '|' || window_seconds FROM expectation_findings_open"
ok "ops_writer reads the open findings" w "SELECT count(*) FROM expectation_findings_open WHERE host = 'west'"
if w "$(row lasting '2026-12-25 06:20:00+00')" >"$TMP/out" 2>&1; then fail "the same finding recorded as lasting twice: was taken"
elif grep -q 'expectation_findings_once' "$TMP/out"; then pass "the same finding recorded as lasting twice refused"
else fail "the same finding twice: refused, but not as a duplicate"; fi
ok "... and taken as nothing with ON CONFLICT" w "$(row lasting '2026-12-25 06:20:00+00') ON CONFLICT ON CONSTRAINT expectation_findings_once DO NOTHING"
is "one lasting row, with the time of the first reading" "2026-12-25 06:10:00+00" "SET timezone = 'UTC'; SELECT seen_at FROM expectation_findings WHERE event = 'lasting'"
ok "ops_writer records its clearing" w "$(row cleared '2026-12-25 09:00:00+00')"
is "it is open no more" 0 "SELECT count(*) FROM expectation_findings_open"
is "the lasting row is as it was: two rows, none changed" "2|2026-12-25 06:10:00+00" "SET timezone = 'UTC'; SELECT count(*) || '|' || min(seen_at) FROM expectation_findings"
is "recorded_at is the server's clock" t "SELECT bool_and(recorded_at > now() - interval '10 minutes' AND recorded_at <= now()) FROM expectation_findings"
ok "a second signal, withdrawn" w "$(row lasting '2026-12-25 06:10:00+00' west/unit/other); $(row withdrawn '2026-12-25 07:00:00+00' west/unit/other)"
is "withdrawn closes a finding too" 0 "SELECT count(*) FROM expectation_findings_open"

# 3. Nobody rewrites the record.
before="$(sq "SELECT count(*) FROM expectation_findings")"
denied "ops_writer UPDATE" w "UPDATE expectation_findings SET absence = 'x'"
denied "ops_writer DELETE" w "DELETE FROM expectation_findings"
denied "ops_writer TRUNCATE" w "TRUNCATE expectation_findings"
denied "ops_writer drops the trigger" w "DROP TRIGGER trg_expectation_findings_append_only ON expectation_findings"
denied "ops_writer disables the trigger" w "ALTER TABLE expectation_findings DISABLE TRIGGER trg_expectation_findings_append_only"
refused "the owner's UPDATE" sq "SET ROLE well_ops_owner; UPDATE expectation_findings SET absence = 'x'"
refused "the owner's DELETE" sq "SET ROLE well_ops_owner; DELETE FROM expectation_findings"
refused "the owner's TRUNCATE" sq "SET ROLE well_ops_owner; TRUNCATE expectation_findings"
refused "the superuser's UPDATE" sq "UPDATE expectation_findings SET absence = 'x'"
refused "the superuser's DELETE" sq "DELETE FROM expectation_findings"
is "the record is whole" "$before|0" "SELECT count(*) || '|' || count(*) FILTER (WHERE absence = 'x') FROM expectation_findings"

# 4. What the table refuses.
bad() { # label values: one good row with one thing wrong, refused by a constraint of the table and by nothing else
	if w "$INS VALUES ($2)" >"$TMP/out" 2>&1; then fail "$1: was taken"
	elif grep -q -E 'violates (check|not-null) constraint' "$TMP/out"; then pass "$1 refused"
	else fail "$1: refused, but not by a constraint"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
G="'west', 'west/unit/z', 'unit', 'lasting', '2026-12-25 06:00:00+00', '2026-12-25 06:10:00+00', 300, '$ABS'"
ok "the row these are made from is taken" w "$INS VALUES (${G/west\/unit\/z/west\/unit\/good})"
bad "an unknown event" "${G/\'lasting\'/\'reopened\'}"
bad "a signal with a space" "${G/west\/unit\/z/west\/unit\/a b}"
bad "a signal of two parts" "${G/west\/unit\/z/west\/z}"
bad "a signal with a line break" "${G/west\/unit\/z/west\/unit\/a$'\n'b}"
bad "a host that is an address" "${G/\'west\',/\'192.0.2.7:5432\',}"
bad "a kind in capitals" "${G/\'unit\',/\'UNIT\',}"
bad "an empty absence" "${G/\'$ABS\'/\'\'}"
bad "an absence of two lines" "${G/\'$ABS\'/E\'one\\ntwo\'}"
bad "an absence of 301 bytes" "${G/\'$ABS\'/repeat(\'a\', 301)}"
bad "a window below zero" "${G/ 300,/ -1,}"
bad "lasting, and seen inside its window" "${G/06:10:00/06:05:00}"
bad "seen before it was first seen" "${G/\'lasting\', \'2026-12-25 06:00:00+00\', \'2026-12-25 06:10:00+00\'/\'cleared\', \'2026-12-25 06:00:00+00\', \'2026-12-25 05:00:00+00\'}"
bad "no first-seen time" "${G/\'2026-12-25 06:00:00+00\', \'2026-12-25 06:10/NULL, \'2026-12-25 06:10}"
is "none of them is in the table" 0 "SELECT count(*) FROM expectation_findings WHERE signal NOT IN ('west/unit/app', 'west/unit/other', 'west/unit/good') OR host <> 'west' OR event = 'reopened'"

# 5. The readers.
ok "ops_reader SELECT" login ops_reader "$RD_PW" "SELECT count(*) FROM expectation_findings; SELECT count(*) FROM expectation_findings_open"
denied "ops_reader INSERT" login ops_reader "$RD_PW" "$(row lasting '2026-12-25 06:10:00+00' west/unit/reader)"
ok "retention_runner reads the oldest seen_at" login retention_runner "$RD_PW" "SELECT min(seen_at) FROM expectation_findings"
denied "retention_runner reads a signal" login retention_runner "$RD_PW" "SELECT signal FROM expectation_findings"
denied "retention_runner reads an absence" login retention_runner "$RD_PW" "SELECT absence FROM expectation_findings"
denied "retention_runner INSERT" login retention_runner "$RD_PW" "$(row lasting '2026-12-25 06:10:00+00' west/unit/runner)"
denied "retention_runner DELETE" login retention_runner "$RD_PW" "DELETE FROM expectation_findings"
refused "a login of another database reads it" login config_reader "$RD_PW" "SELECT count(*) FROM expectation_findings"

# 6. The Well lint on the new file. The whole directory, as
# scripts/check-well-lint.sh reads it (some rules are cross-file).
if python3 "$R/scripts/well/well_lint.py" --format json --fail-on NONE "$SRC"/*.sql >"$TMP/lint.json" 2>&1 &&
	python3 -c 'import json,sys; f=[x for x in json.load(open(sys.argv[1]))["findings"] if x["file"].endswith(sys.argv[2]) and x["severity"] != "INFO"]; [print("   ", x["rule"], x["message"]) for x in f]; sys.exit(1 if f else 0)' "$TMP/lint.json" "$FILE"; then
	pass "well_lint: nothing above INFO on 077"
else
	fail "well_lint findings on 077"
fi

# 7. Go against this server, as the writer.
if ((GO)); then
	export WELL_TEST_OPS_DSN="postgres://ops_writer:$OPS_PW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
	if (cd "$R" && go test -count=1 -race ./pkg/compliance/well/ -run 'TestIntegrationRecordExpectations' -v >"$TMP/go.out" 2>&1); then
		if grep -q -- '--- SKIP' "$TMP/go.out"; then
			fail "RecordExpectations against this server: skipped"
		elif ! grep -q -- '--- PASS' "$TMP/go.out"; then
			fail "RecordExpectations against this server: no test matched"
		else
			pass "RecordExpectations against this server, as ops_writer"
		fi
	else
		fail "RecordExpectations against this server"; tail -30 "$TMP/go.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_OPS_DSN
	is "its seven rows are there, and none open but the one still missing" "7|1" \
		"SELECT (SELECT count(*) FROM expectation_findings WHERE host = 'itest') || '|' || (SELECT count(*) FROM expectation_findings_open WHERE host = 'itest')"
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
