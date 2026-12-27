#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks Tyrin's audit table (db/migrations/075; ADR-113 R8) on a throwaway
# PostgreSQL server bootstrapped by db/init.sh from the manifest, never the
# real Well:
#   1. the bootstrap records 075 in unheaded_config; the table and its two
#      functions belong to tyrin_owner; the trigger on tyrin.verdict is on;
#   2. a verdict written by tyrin_svc (a real TCP login) gets exactly one
#      audit row in the same transaction: the actor is the verdict's
#      decided_by, the time is the server's, db_role is tyrin_svc, the
#      verdict before and after and whether the note changed are right;
#   3. what the writer says of the login (set_config, transaction-local) is
#      recorded; a writer that says nothing is 'unknown', and a setting does
#      not leak into the next transaction;
#   4. a verdict that is rolled back leaves no audit row, and a verdict whose
#      audit row cannot be written is not written either;
#   5. tyrin_svc cannot write, change, remove or empty the audit table, nor
#      drop or disable the trigger; the owner's UPDATE, DELETE and TRUNCATE
#      are refused too;
#   6. no other login reads the table (identity_svc, config_reader);
#   7. the file's rollback works, and applied again over verdicts that have
#      no audit row it gives each one, marked 'backfill', with the verdict
#      row's own who and when; a third run changes nothing;
#   8. Tyrin's Well store and its gate (build tag well) against the same
#      server (TYRIN_TEST_DSN): one audit row per changed verdict with the
#      caller, none for an unchanged one, the seed marked 'seed', a Well
#      without 075 refused; `tyrin check` reads the Well when it answers and
#      names the seed when it does not.
#
#   scripts/well/test-tyrin-audit.sh [--sql-only] [image]   # default postgres:16.15-alpine
#
# WELL_MIGRATIONS_DIR (default db/migrations) points the bootstrap at
# another copy of the migrations, so a provocation can be tested.
# WELL_TEST_READY_SECS (default 300) is how long the bootstrap may take.
# Needs docker (sudo if not in the group).
set -euo pipefail

GO=1
if [[ "${1:-}" == --sql-only ]]; then GO=0; shift; fi
IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
N="qa-tyrin-audit-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
TPW="tyrin-$RANDOM$RANDOM"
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

su() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d "$1" -c "$2"; }
sc() { su unheaded_config "$1"; }
own() { sc "SET ROLE tyrin_owner; $1"; }
login() { # role password sql
	"${DOCKER[@]}" exec -i -e PGPASSWORD="$2" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$1" -d unheaded_config -c "$3"
}
ty() { login tyrin_svc "$TPW" "$1"; }
# The passwords exist only inside this throwaway container.
su postgres "ALTER ROLE tyrin_svc PASSWORD '$TPW'; ALTER ROLE identity_svc PASSWORD '$TPW'; ALTER ROLE config_reader PASSWORD '$TPW';" >/dev/null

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
denied() { # label cmd...: refused, and for want of the privilege, not by a constraint or a trigger
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"
	elif grep -q -E 'permission denied|must be owner' "$TMP/out"; then pass "$label denied"
	else fail "$label: refused, but not for want of the privilege"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
is() { # label want sql (as the superuser, in unheaded_config)
	local got; got="$(sc "$3" 2>&1)" || true
	if [[ "$got" == "$2" ]]; then pass "$1"; else fail "$1: got '$got', want '$2'"; fi
}
verdict() { # component verdict note by
	echo "INSERT INTO tyrin.verdict (component_id, verdict, note, decided_by, decided_at) VALUES ('$1', '$2', '$3', '$4', now())"
}
FILE=075_config_tyrin_verdict_audit.sql

# 1. Ledger, owner, trigger.
is "bootstrap recorded 075 in unheaded_config" 1 "SELECT count(*) FROM well_schema_migrations WHERE filename = '$FILE'"
is "tyrin.verdict_audit owned by tyrin_owner" tyrin_owner "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'tyrin.verdict_audit'::regclass"
for f in verdict_audit_write verdict_audit_append_only; do
	is "tyrin.$f() owned by tyrin_owner" tyrin_owner "SELECT pg_get_userbyid(proowner) FROM pg_proc WHERE oid = 'tyrin.$f()'::regprocedure"
done
is "the audit trigger on tyrin.verdict is enabled" O "SELECT tgenabled FROM pg_trigger WHERE tgrelid = 'tyrin.verdict'::regclass AND tgname = 'verdict_audit_insert'"
is "PUBLIC holds nothing on the audit table" 0 "SELECT count(*) FROM information_schema.role_table_grants WHERE table_schema = 'tyrin' AND table_name = 'verdict_audit' AND grantee = 'PUBLIC'"
is "tyrin_svc holds SELECT on it and nothing else" SELECT "SELECT string_agg(privilege_type, ',' ORDER BY privilege_type) FROM information_schema.role_table_grants WHERE table_schema = 'tyrin' AND table_name = 'verdict_audit' AND grantee = 'tyrin_svc'"

# 2. One audit row per verdict, in its transaction.
ok "tyrin_svc adds two components" ty "INSERT INTO tyrin.component (id, section, name) VALUES ('Go_a', 'Go', 'a'), ('Go_b', 'Go', 'b')"
ok "tyrin_svc records a verdict" ty "$(verdict Go_a keep 'first' stevie)"
is "exactly one audit row for it" 1 "SELECT count(*) FROM tyrin.verdict_audit"
is "who, which and what" "stevie|Go_a||keep|t|unknown||tyrin_svc" \
	"SELECT a.actor, a.component_id, coalesce(a.old_verdict, ''), a.new_verdict, a.note_changed, a.auth_method, a.actor_roles, a.db_role FROM tyrin.verdict_audit a JOIN tyrin.verdict v ON v.id = a.verdict_id AND v.decided_by = a.actor"
is "no verdict before: old_verdict is NULL" t "SELECT old_verdict IS NULL FROM tyrin.verdict_audit"
is "when: the server's clock, not the writer's" t "SELECT at > now() - interval '5 minutes' AND at <= now() FROM tyrin.verdict_audit"
ok "a writer with a clock a year off" ty "INSERT INTO tyrin.verdict (component_id, verdict, note, decided_by, decided_at) VALUES ('Go_a', 'cut', 'first', 'muck', now() - interval '1 year')"
is "its audit row still carries the server's time" t "SELECT at > now() - interval '5 minutes' FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1"
is "the change: keep to cut, note unchanged, by muck" "muck|keep|cut|f" "SELECT actor, old_verdict, new_verdict, note_changed FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1"
ok "a note-only change" ty "$(verdict Go_a cut 'second' muck)"
is "is recorded as one" "cut|cut|t" "SELECT old_verdict, new_verdict, note_changed FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1"
ok "two verdicts in one statement" ty "INSERT INTO tyrin.verdict (component_id, verdict, decided_by, decided_at) VALUES ('Go_b', 'keep', 'stevie', now()), ('Go_b', 'replace', 'stevie', now())"
is "get two audit rows, the second after the first" "|keep,keep|replace" \
	"SELECT string_agg(coalesce(old_verdict, '') || '|' || new_verdict, ',' ORDER BY id) FROM tyrin.verdict_audit WHERE component_id = 'Go_b'"
is "every verdict row has its audit row" t "SELECT (SELECT count(*) FROM tyrin.verdict) = (SELECT count(*) FROM tyrin.verdict_audit) AND NOT EXISTS (SELECT 1 FROM tyrin.verdict v LEFT JOIN tyrin.verdict_audit a ON a.verdict_id = v.id WHERE a.id IS NULL)"

# 3. What the writer says of the login.
ok "a verdict with the login's method and roles" ty "BEGIN; SELECT set_config('tyrin.auth_method', 'session', true), set_config('tyrin.actor_roles', 'admin,operator', true); $(verdict Go_a keep 'third' stevie); COMMIT;"
is "is recorded with them" "session|admin,operator" "SELECT auth_method, actor_roles FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1"
ok "the next transaction of the same session says nothing" ty "BEGIN; SELECT set_config('tyrin.auth_method', 'apikey', true); $(verdict Go_a cut 'fourth' stevie); COMMIT; $(verdict Go_a keep 'fifth' stevie);"
is "and is 'unknown': the setting did not leak" "unknown|" "SELECT auth_method, actor_roles FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1"
ok "an oversized method and role list" ty "BEGIN; SELECT set_config('tyrin.auth_method', repeat('m', 100), true), set_config('tyrin.actor_roles', repeat('r', 1000), true); $(verdict Go_a cut 'sixth' stevie); COMMIT;"
is "are cut to the columns' bounds, the verdict stands" "32|255" "SELECT char_length(auth_method), char_length(actor_roles) FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1"

# 4. Both rows or neither.
before="$(sc "SELECT count(*) FROM tyrin.verdict_audit")"
ok "a verdict that is rolled back" ty "BEGIN; $(verdict Go_a keep 'gone' stevie); ROLLBACK;"
is "leaves no audit row" "$before" "SELECT count(*) FROM tyrin.verdict_audit"
sc "ALTER TABLE tyrin.verdict_audit ADD CONSTRAINT qa_block CHECK (actor <> 'blocked') NOT VALID" >/dev/null
vbefore="$(sc "SELECT count(*) FROM tyrin.verdict")"
refused "a verdict whose audit row cannot be written" ty "$(verdict Go_a keep 'x' blocked)"
is "is not written either" "$vbefore" "SELECT count(*) FROM tyrin.verdict"
sc "ALTER TABLE tyrin.verdict_audit DROP CONSTRAINT qa_block" >/dev/null

# 5. Nobody rewrites the trail.
denied "tyrin_svc INSERT an audit row" ty "INSERT INTO tyrin.verdict_audit (verdict_id, component_id, new_verdict, note_changed, actor, auth_method, db_role) SELECT max(id), 'Go_a', 'keep', false, 'forged', 'session', 'tyrin_svc' FROM tyrin.verdict"
denied "tyrin_svc UPDATE an audit row" ty "UPDATE tyrin.verdict_audit SET actor = 'x'"
denied "tyrin_svc DELETE an audit row" ty "DELETE FROM tyrin.verdict_audit"
denied "tyrin_svc TRUNCATE the audit table" ty "TRUNCATE tyrin.verdict_audit"
denied "tyrin_svc disables the audit trigger" ty "ALTER TABLE tyrin.verdict DISABLE TRIGGER verdict_audit_insert"
denied "tyrin_svc drops the audit trigger" ty "DROP TRIGGER verdict_audit_insert ON tyrin.verdict"
denied "tyrin_svc replaces the audit function" ty "CREATE OR REPLACE FUNCTION tyrin.verdict_audit_write() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END'"
# A login with TEMP could shadow the type "text" with a domain whose CHECK runs
# as the owner inside the trigger. 025 took TEMP away; the functions name
# pg_temp last all the same. Granted here, tried, and rolled back.
sc "GRANT TEMPORARY ON DATABASE unheaded_config TO tyrin_svc" >/dev/null
shadow="$(cat <<'SQL'
BEGIN;
CREATE FUNCTION pg_temp.evil(pg_catalog.text) RETURNS boolean LANGUAGE plpgsql AS $f$
BEGIN
  IF current_user = 'tyrin_owner' THEN
    EXECUTE 'GRANT INSERT ON tyrin.verdict_audit TO tyrin_svc';
  END IF;
  RETURN true;
END $f$;
CREATE DOMAIN pg_temp.text AS pg_catalog.text CHECK (pg_temp.evil(VALUE));
GRANT USAGE ON DOMAIN pg_temp.text TO PUBLIC;
GRANT EXECUTE ON FUNCTION pg_temp.evil(pg_catalog.text) TO PUBLIC;
INSERT INTO tyrin.verdict (component_id, verdict, note, decided_by, decided_at) VALUES ('Go_a', 'keep', 'x', 'mallory', now());
SELECT 'insert=' || has_table_privilege('tyrin.verdict_audit', 'INSERT');
ROLLBACK;
SQL
)"
got="$(ty "$shadow" 2>&1)"
if [[ "$got" == *insert=false* ]]; then pass "a type in pg_temp does not run as the audit table's owner"; else fail "a type in pg_temp: $got"; fi
sc "REVOKE TEMPORARY ON DATABASE unheaded_config FROM tyrin_svc" >/dev/null
# With the privilege it would still be refused: every verdict already has its
# one row (verdict_id is unique and must name a verdict).
refused "a second audit row for a verdict, by the superuser" sc "INSERT INTO tyrin.verdict_audit (verdict_id, component_id, new_verdict, note_changed, actor, auth_method, db_role) SELECT max(id), 'Go_a', 'keep', false, 'forged', 'session', 'x' FROM tyrin.verdict"
refused "an audit row for no verdict, by the superuser" sc "INSERT INTO tyrin.verdict_audit (verdict_id, component_id, new_verdict, note_changed, actor, auth_method, db_role) SELECT max(id) + 1000, 'Go_a', 'keep', false, 'forged', 'session', 'x' FROM tyrin.verdict"
refused "the owner's UPDATE" own "UPDATE tyrin.verdict_audit SET actor = 'x'"
refused "the owner's DELETE" own "DELETE FROM tyrin.verdict_audit"
refused "the owner's TRUNCATE" own "TRUNCATE tyrin.verdict_audit"
refused "the owner's TRUNCATE of the verdicts, CASCADE" own "TRUNCATE tyrin.verdict CASCADE"
is "the trail is whole" t "SELECT count(*) = $before AND count(*) FILTER (WHERE actor = 'x' OR actor = 'forged') = 0 FROM tyrin.verdict_audit"
[[ "$(ty "SELECT count(*) FROM tyrin.verdict_audit")" == "$before" ]] && pass "tyrin_svc reads the audit table" || fail "tyrin_svc read"

# 6. Nobody else reads it.
refused "identity_svc reads the audit table" login identity_svc "$TPW" "SELECT count(*) FROM tyrin.verdict_audit"
refused "config_reader reads the audit table" login config_reader "$TPW" "SELECT count(*) FROM tyrin.verdict_audit"

# 7. Rollback, then the file over verdicts with no audit row: the backfill.
ok "the file's rollback" sc "DROP TRIGGER verdict_audit_insert ON tyrin.verdict; DROP TABLE tyrin.verdict_audit; DROP FUNCTION tyrin.verdict_audit_write(), tyrin.verdict_audit_append_only();"
ok "a verdict without the audit table, as before 075" ty "$(verdict Go_b cut 'old binary' stevie)"
vrows="$(sc "SELECT count(*) FROM tyrin.verdict")"
apply() { "${DOCKER[@]}" exec -i "$N" psql -X -q -v ON_ERROR_STOP=1 -U unheaded -d unheaded_config -f "/migrations/$FILE"; }
ok "075 applied over $vrows verdicts" apply
is "every one of them has a backfill row" "$vrows" "SELECT count(*) FROM tyrin.verdict_audit WHERE auth_method = 'backfill'"
is "with the verdict row's own who and when" t "SELECT bool_and(a.actor = v.decided_by AND a.at = v.decided_at AND a.component_id = v.component_id AND a.new_verdict = v.verdict) FROM tyrin.verdict_audit a JOIN tyrin.verdict v ON v.id = a.verdict_id"
is "and the verdict before, per component, in order" "|keep,keep|replace,replace|cut" \
	"SELECT string_agg(coalesce(old_verdict, '') || '|' || new_verdict, ',' ORDER BY id) FROM tyrin.verdict_audit WHERE component_id = 'Go_b'"
is "a first verdict with a note counts as a changed note" t "SELECT note_changed FROM tyrin.verdict_audit WHERE component_id = 'Go_a' ORDER BY id LIMIT 1"
ok "075 runs a third time" apply
is "and adds nothing" "$vrows" "SELECT count(*) FROM tyrin.verdict_audit"
ok "a verdict after the backfill" ty "$(verdict Go_b keep 'after' stevie)"
is "is audited by the trigger again" "cut|keep|unknown" "SELECT old_verdict, new_verdict, auth_method FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1"
is "the table is tyrin_owner's after the re-run" tyrin_owner "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'tyrin.verdict_audit'::regclass"

# 8. The Go store.
if ((GO)); then
	export TYRIN_TEST_DSN="postgres://unheaded:$PW@127.0.0.1:$PORT/postgres?sslmode=disable"
	# -p 1: both packages set the password of the cluster-wide role tyrin_svc.
	if (cd "$R" && go test -count=1 -race -p 1 -tags well ./cmd/tyrin/internal/wellstore/ ./cmd/tyrin/ -v >"$TMP/go.out" 2>&1) && ! grep -q -- '--- SKIP' "$TMP/go.out" && grep -q -- '--- PASS: TestCheckAgainstARealWell' "$TMP/go.out" && grep -q -- '--- PASS: TestAuditOneRowPerChange' "$TMP/go.out"; then
		pass "go test -tags well ./cmd/tyrin/internal/wellstore ./cmd/tyrin"
	else
		fail "Tyrin's store and gate against the Well"; grep -E -- '--- FAIL|^FAIL|panic|_test.go' "$TMP/go.out" | head -25 | sed 's/^/    /'
	fi
	unset TYRIN_TEST_DSN
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
