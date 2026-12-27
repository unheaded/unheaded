#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks the two session roles of migration 076 (bff_tyrin,
# bff_zhen_ui_front; ADR-114 N5) on a throwaway PostgreSQL server
# bootstrapped by db/init.sh from the manifest, never the real Well:
#   1. the bootstrap records 076 in unheaded_app; both roles exist with a
#      connection limit of 3, are no superuser and no member of anything,
#      and the file can be applied a second time, which takes any attribute
#      beyond a login from a role that was there before;
#   2. each role (a real TCP login) writes and reads its own front's session
#      through the view; neither reads or writes the table; neither sees the
#      other's rows, nor a 055 front's, and a 055 front sees neither's;
#   3. the view holds each to its own name: an insert naming another front
#      is refused, and a revocation or a delete aimed at another front's row
#      changes nothing;
#   4. neither role reaches anything else: no other table of unheaded_app,
#      and no table of Tyrin's or Zhen's own in unheaded_config and
#      unheaded_zhen;
#   5. app_auth (unheaded session) lists and revokes both fronts' sessions;
#   6. --with-go: the two binaries' own logins against this server (build
#      tag wellint): cmd/tyrin and cmd/zhen-ui-front, each configured from
#      the environment as its unit configures it, log a person in, keep the
#      session across a restart, and end it on a revocation and on logout;
#   7. the rollback in the migration's header runs and leaves neither role.
#
#   scripts/well/test-bff-front-roles.sh [--with-go] [image]   # default postgres:16.15-alpine
#
# Needs docker (sudo if not in the group). Every docker exec here names the
# container this script started.
set -euo pipefail

GO=0
if [[ "${1:-}" == --with-go ]]; then GO=1; shift; fi
IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(timeout 120 docker); timeout 20 docker info >/dev/null 2>&1 || DOCKER=(timeout 120 sudo -n docker)
N="qa-bff-front-roles-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
TPW="tyrin-$RANDOM$RANDOM"
ZPW="zhenfront-$RANDOM$RANDOM"
DPW="dash-$RANDOM$RANDOM"
APW="auth-$RANDOM$RANDOM"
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
# The live Well listens on 5432. docker picked this port; if it ever picked
# that one, something else is wrong and nothing below runs.
[[ "$PORT" != 5432 && -n "$PORT" ]] || { echo "the throwaway server is on port '$PORT': refusing"; exit 1; }

sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d "${DB:-unheaded_app}" -c "$1"; }
as() { # role password sql [database]
	"${DOCKER[@]}" exec -i -e PGPASSWORD="$2" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$1" -d "${4:-unheaded_app}" -c "$3"
}
tyrin() { as bff_tyrin "$TPW" "$1" "${2:-}"; }
zfront() { as bff_zhen_ui_front "$ZPW" "$1" "${2:-}"; }
dash() { as bff_dashboard_backend "$DPW" "$1"; }
au() { as app_auth "$APW" "$1"; }
# The passwords exist only inside this throwaway container.
sq "ALTER ROLE bff_tyrin PASSWORD '$TPW'; ALTER ROLE bff_zhen_ui_front PASSWORD '$ZPW';
    ALTER ROLE bff_dashboard_backend PASSWORD '$DPW'; ALTER ROLE app_auth PASSWORD '$APW';" >/dev/null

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
is() { # label want got
	if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1: want [$2] got [$3]"; fi
}

hex() { printf '%064x' "$1"; }
row() { # n front [target]
	echo "INSERT INTO ${3:-bff_sessions_own} (id_hash, front, subject, roles, created_at, last_used_at, expires_at, absolute_expires_at)
	      VALUES ('$(hex "$1")', '$2', 'dev', 'operator', now(), now(), now() + interval '30 minutes', now() + interval '12 hours')"
}

# 1. Ledger and roles.
is "bootstrap recorded 076 in unheaded_app" 1 \
	"$(sq "SELECT count(*) FROM well_schema_migrations WHERE filename = '076_app_bff_front_roles.sql'")"
is "five front roles, each limited to 3 connections" \
	"bff_dashboard_backend:3,bff_kanban_app:3,bff_tyrin:3,bff_wiki_server:3,bff_zhen_ui_front:3" \
	"$(DB=postgres sq "SELECT string_agg(rolname || ':' || rolconnlimit, ',' ORDER BY rolname) FROM pg_roles WHERE rolname LIKE 'bff\_%'")"
is "neither new role is a superuser, makes roles, bypasses row security or is a member of anything" 0 \
	"$(DB=postgres sq "SELECT count(*) FROM pg_roles r WHERE rolname IN ('bff_tyrin', 'bff_zhen_ui_front') AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication OR EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid))")"
is "each new role holds exactly the view's grant in unheaded_app" \
	"bff_tyrin:DELETE,INSERT,SELECT;bff_zhen_ui_front:DELETE,INSERT,SELECT" \
	"$(sq "SELECT string_agg(g, ';' ORDER BY g) FROM (SELECT grantee || ':' || string_agg(privilege_type, ',' ORDER BY privilege_type) AS g FROM information_schema.role_table_grants WHERE grantee IN ('bff_tyrin', 'bff_zhen_ui_front') AND table_name = 'bff_sessions_own' GROUP BY grantee) t")"
is "and nothing on any other relation there" 0 \
	"$(sq "SELECT count(*) FROM information_schema.role_table_grants WHERE grantee IN ('bff_tyrin', 'bff_zhen_ui_front') AND table_name <> 'bff_sessions_own'")"
is "the update grant is the four moving columns" "expires_at,last_used_at,revoked_at,revoked_by" \
	"$(sq "SELECT string_agg(column_name, ',' ORDER BY column_name) FROM information_schema.column_privileges WHERE grantee = 'bff_tyrin' AND table_name = 'bff_sessions_own' AND privilege_type = 'UPDATE'")"
DB=postgres sq "ALTER ROLE bff_tyrin CREATEDB CREATEROLE BYPASSRLS REPLICATION CONNECTION LIMIT 7; ALTER ROLE bff_zhen_ui_front SUPERUSER" >/dev/null
ok "the file applies a second time" "${DOCKER[@]}" exec -i "$N" psql -X -q -v ON_ERROR_STOP=1 -U unheaded -d unheaded_app -f /migrations/076_app_bff_front_roles.sql
is "a role that was there before with more than it needs is brought down to a plain login; its limit stays the host's" \
	"bff_tyrin:7,bff_zhen_ui_front:3" \
	"$(DB=postgres sq "SELECT string_agg(rolname || ':' || rolconnlimit, ',' ORDER BY rolname) FROM pg_roles WHERE rolname IN ('bff_tyrin', 'bff_zhen_ui_front') AND rolcanlogin AND NOT (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolreplication)")"
DB=postgres sq "ALTER ROLE bff_tyrin CONNECTION LIMIT 3" >/dev/null

# 2. Each front writes and reads its own; nobody else does.
ok "tyrin INSERT its own session" tyrin "$(row 1 tyrin)"
ok "the Zhen front INSERT its own session" zfront "$(row 2 zhen-ui-front)"
ok "the dashboard INSERT its own session" dash "$(row 3 dashboard-backend)"
is "tyrin reads its own back, and only that" "1 tyrin" "$(tyrin "SELECT count(*), min(front) FROM bff_sessions_own" | tr '|' ' ')"
is "the Zhen front reads its own back, and only that" "1 zhen-ui-front" "$(zfront "SELECT count(*), min(front) FROM bff_sessions_own" | tr '|' ' ')"
is "the dashboard sees neither" "1 dashboard-backend" "$(dash "SELECT count(*), min(front) FROM bff_sessions_own" | tr '|' ' ')"
refused "tyrin SELECT the table" tyrin "SELECT count(*) FROM bff_sessions"
refused "the Zhen front SELECT the table" zfront "SELECT count(*) FROM bff_sessions"
refused "tyrin INSERT into the table" tyrin "$(row 4 tyrin bff_sessions)"
refused "the Zhen front INSERT into the table" zfront "$(row 5 zhen-ui-front bff_sessions)"

# 3. The view holds each to its own name.
refused "tyrin INSERT a session naming the Zhen front" tyrin "$(row 6 zhen-ui-front)"
refused "tyrin INSERT a session naming the dashboard" tyrin "$(row 7 dashboard-backend)"
refused "the Zhen front INSERT a session naming tyrin" zfront "$(row 8 tyrin)"
refused "the dashboard INSERT a session naming tyrin" dash "$(row 9 tyrin)"
is "none of those was written" 0 "$(sq "SELECT count(*) FROM bff_sessions WHERE id_hash IN ('$(hex 6)', '$(hex 7)', '$(hex 8)', '$(hex 9)')")"
tyrin "UPDATE bff_sessions_own SET revoked_at = now(), revoked_by = 'logout' WHERE id_hash IN ('$(hex 2)', '$(hex 3)')" >/dev/null
tyrin "DELETE FROM bff_sessions_own WHERE id_hash IN ('$(hex 2)', '$(hex 3)')" >/dev/null
zfront "UPDATE bff_sessions_own SET revoked_at = now(), revoked_by = 'logout' WHERE id_hash IN ('$(hex 1)', '$(hex 3)')" >/dev/null
zfront "DELETE FROM bff_sessions_own WHERE id_hash IN ('$(hex 1)', '$(hex 3)')" >/dev/null
is "a revocation and a delete aimed at another front's row changed nothing" "3 t" \
	"$(sq "SELECT count(*), bool_and(revoked_at IS NULL) FROM bff_sessions WHERE id_hash IN ('$(hex 1)', '$(hex 2)', '$(hex 3)')" | tr '|' ' ')"
refused "tyrin revoking in the command line's name" tyrin "UPDATE bff_sessions_own SET revoked_at = now(), revoked_by = 'cli:root@west' WHERE id_hash = '$(hex 1)'"
refused "tyrin UPDATE of roles (no grant)" tyrin "UPDATE bff_sessions_own SET roles = 'admin' WHERE id_hash = '$(hex 1)'"

# 4. Nothing else is theirs.
refused "tyrin SELECT kanban_tasks" tyrin "SELECT count(*) FROM kanban_tasks"
refused "tyrin SELECT api_keys" tyrin "SELECT count(*) FROM api_keys"
refused "the Zhen front SELECT kanban_tasks" zfront "SELECT count(*) FROM kanban_tasks"
refused "the Zhen front SELECT api_keys" zfront "SELECT count(*) FROM api_keys"
refused "tyrin CREATE a table" tyrin "CREATE TABLE bff_tyrin_scratch (x int)"
refused "the session role reads Tyrin's verdicts (unheaded_config)" tyrin "SELECT count(*) FROM tyrin.verdict" unheaded_config
refused "the Zhen front's session role reads Zhen's rows (unheaded_zhen)" zfront "SELECT count(*) FROM zhen_conversations" unheaded_zhen

# 5. The command line's role sees and revokes both.
is "app_auth lists both new fronts' sessions" "tyrin,zhen-ui-front" \
	"$(au "SELECT string_agg(front, ',' ORDER BY front) FROM bff_sessions WHERE front IN ('tyrin', 'zhen-ui-front')")"
ok "app_auth revokes tyrin's session" au "UPDATE bff_sessions SET revoked_at = GREATEST(now(), created_at), revoked_by = 'cli:tester@host' WHERE id_hash = '$(hex 1)' AND revoked_at IS NULL"
is "tyrin sees its session revoked, and by whom" "cli:tester@host" "$(tyrin "SELECT revoked_by FROM bff_sessions_own WHERE id_hash = '$(hex 1)'")"
ok "tyrin sweeps its ended session" tyrin "DELETE FROM bff_sessions_own WHERE id_hash = '$(hex 1)' AND revoked_at IS NOT NULL"
is "the Zhen front's row is untouched by the sweep" 1 "$(sq "SELECT count(*) FROM bff_sessions WHERE front = 'zhen-ui-front'")"

# 6. The two binaries' own logins against this server.
if ((GO)); then
	export WELL_TEST_FRONT_PORT="$PORT"
	export WELL_TEST_BFF_TYRIN_PASSWORD="$TPW"
	export WELL_TEST_BFF_ZHEN_UI_FRONT_PASSWORD="$ZPW"
	export WELL_TEST_SESSION_ADMIN_DSN="postgres://app_auth:$APW@127.0.0.1:$PORT/unheaded_app?sslmode=disable"
	for target in "./cmd/tyrin/ TestLoginFront_SessionsInTheWellSurviveARestart" "./cmd/zhen-ui-front/ TestLogin_SessionsInTheWellSurviveARestart"; do
		pkg="${target%% *}"
		name="${target##* }"
		if (cd "$R" && go test -count=1 -p 2 -race -tags wellint "$pkg" -run "^$name\$" -v >"$TMP/go.out" 2>&1) && grep -q "^--- PASS: $name" "$TMP/go.out"; then
			pass "go test -tags wellint $pkg -run $name"
		else
			fail "go test -tags wellint $pkg -run $name"; grep -E '^(---|\s+\S+_test.go|FAIL|ok)' "$TMP/go.out" | tail -12 | sed 's/^/    /'
		fi
	done
	unset WELL_TEST_FRONT_PORT WELL_TEST_BFF_TYRIN_PASSWORD WELL_TEST_BFF_ZHEN_UI_FRONT_PASSWORD WELL_TEST_SESSION_ADMIN_DSN
fi

# 7. The rollback the migration's header gives.
rollback="$(sed -n 's/^--   \(\(REVOKE\|DROP\|DELETE\) .*\)$/\1/p' "$SRC/076_app_bff_front_roles.sql" | sed 's/;[[:space:]]*-- as well_app_owner$/;/')"
is "the header holds the four rollback lines" 4 "$(grep -c . <<<"$rollback")"
ok "the header's rollback runs" sq "$rollback"
is "neither role is left" 0 "$(DB=postgres sq "SELECT count(*) FROM pg_roles WHERE rolname IN ('bff_tyrin', 'bff_zhen_ui_front')")"
is "the three 055 roles are" 3 "$(DB=postgres sq "SELECT count(*) FROM pg_roles WHERE rolname IN ('bff_dashboard_backend', 'bff_kanban_app', 'bff_wiki_server')")"
is "their rows went with them; the dashboard's stayed" "dashboard-backend" "$(sq "SELECT string_agg(DISTINCT front, ',') FROM bff_sessions")"

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
