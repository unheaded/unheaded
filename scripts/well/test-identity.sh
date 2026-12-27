#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks the schema identity (db/migrations/068, 069, 070, 073, 079; ADR-158,
# S-FEDERATE Phase 4) on a throwaway PostgreSQL server bootstrapped by db/init.sh from
# the manifest, never the real Well:
#   1. the bootstrap records 068 in postgres and 069 in unheaded_config; the
#      tables belong to identity_owner;
#   2. identity_svc (a real TCP login) inserts and reads users and roles,
#      appends events, updates a user's status and last login;
#   3. events are append-only, the owner's UPDATE, DELETE and TRUNCATE too;
#      identity_svc cannot DELETE a user or TRUNCATE anything;
#   4. a public or OAuth-only user holds observer or guest at most: admin
#      and operator are refused on the role row, and a user holding operator
#      cannot be turned public or OAuth-only;
#   5. who a user is never changes (provider, subject, name), and name is
#      '<provider>:<subject>': a name without ':' or with another subject is
#      refused; (provider, subject), name and (provider, external_id) are
#      unique;
#  5b. a user keeps the issuer that vouched for it (073, review F6): the
#      column is nullable text, a row written without it is NULL, the
#      service binds it, an empty or oversized issuer is refused, and the
#      file runs a second time without changing a bound row;
#   6. identity_svc reads no other schema (tyrin) and nothing in the other
#      databases' tables;
#  6b. bff_revoke_subject (070, 079) ends one federated person's sessions and
#      nobody else's, also when a front's clock is ahead of the Well's;
#   7. pkg/identity's Well store (build tag wellint) against the same server
#      as identity_svc (WELL_TEST_IDENTITY_DSN): the store's contract, the
#      races, and the issuer rule (first login stores it, the same issuer
#      logs in again, another is refused and the row unchanged, a row from
#      before 073 is bound at its first login).
#
#   scripts/well/test-identity.sh [--sql-only] [image]   # default postgres:16.15-alpine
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
N="qa-identity-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
IPW="identity-$RANDOM$RANDOM"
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
own() { sc "SET ROLE identity_owner; $1"; }
id() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$IPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U identity_svc -d unheaded_config -c "$1"; }
idb() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$IPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U identity_svc -d "$1" -c "$2"; }
# The password exists only inside this throwaway container.
su postgres "ALTER ROLE identity_svc PASSWORD '$IPW';" >/dev/null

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
user() { # provider subject [public] [assurance]
	echo "INSERT INTO identity.users (provider, subject, name, public, assurance) VALUES ('$1', '$2', '$1:$2', ${3:-false}, '${4:-oidc}') RETURNING id"
}
H32="'\\x$(printf 'ab%.0s' $(seq 1 32))'"

# 1. Ledger and owner.
[[ "$(su postgres "SELECT count(*) FROM well_schema_migrations WHERE filename = '068_identity_roles.sql'")" == 1 ]] &&
	pass "bootstrap recorded 068 in postgres" || fail "068 not in postgres's ledger"
[[ "$(sc "SELECT count(*) FROM well_schema_migrations WHERE filename = '069_config_identity.sql'")" == 1 ]] &&
	pass "bootstrap recorded 069 in unheaded_config" || fail "069 not in unheaded_config's ledger"
[[ "$(sc "SELECT count(*) FROM well_schema_migrations WHERE filename = '073_config_identity_issuer.sql'")" == 1 ]] &&
	pass "bootstrap recorded 073 in unheaded_config" || fail "073 not in unheaded_config's ledger"
for t in users user_roles user_keys provider_state events; do
	[[ "$(sc "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'identity.$t'::regclass")" == identity_owner ]] &&
		pass "identity.$t owned by identity_owner" || fail "identity.$t owner"
done
[[ "$(su postgres "SELECT rolconnlimit FROM pg_roles WHERE rolname = 'identity_svc'")" == 8 ]] &&
	pass "identity_svc connection limit 8" || fail "identity_svc connection limit"

# 2. The service's own work.
U1=$(id "$(user acme 00u1)")
[[ -n "$U1" ]] && pass "identity_svc INSERT a user ($U1)" || fail "insert a user"
ok "identity_svc grants operator" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($U1, 'operator')"
ok "identity_svc grants admin to an OIDC user" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($U1, 'admin')"
ok "identity_svc removes a role" id "DELETE FROM identity.user_roles WHERE user_id = $U1 AND role = 'admin'"
ok "identity_svc appends an event" id "INSERT INTO identity.events (provider, subject_sha256, kind, reason, source) VALUES ('acme', $H32, 'created', 'jit', '192.0.2.1')"
ok "identity_svc disables a user" id "UPDATE identity.users SET status = 'disabled', disabled_at = now() WHERE id = $U1"
ok "identity_svc enables a user" id "UPDATE identity.users SET status = 'active', disabled_at = NULL, last_login_at = now() WHERE id = $U1"
ok "identity_svc sets provider state" id "INSERT INTO identity.provider_state (provider, scim_token_sha256) VALUES ('acme', $H32)"
refused "disabled without disabled_at" id "UPDATE identity.users SET status = 'disabled' WHERE id = $U1"
[[ "$(id "SELECT name FROM identity.users WHERE id = $U1")" == acme:00u1 ]] && pass "identity_svc reads users" || fail "read users"

H16="'\\x$(printf 'cd%.0s' $(seq 1 16))'"
H40="'\\x$(printf 'ef%.0s' $(seq 1 40))'"
ok "identity_svc adds a key" id "INSERT INTO identity.user_keys (user_id, cred_id, cose_key, alg, name) VALUES ($U1, $H16, $H40, -7, 'k1')"
refused "the same credential for another user" id "INSERT INTO identity.user_keys (user_id, cred_id, cose_key, alg, name) VALUES ($U1, $H16, $H40, -8, 'k2')"
refused "an RS256 key" id "INSERT INTO identity.user_keys (user_id, cred_id, cose_key, alg, name) VALUES ($U1, '\\x$(printf '11%.0s' $(seq 1 16))', $H40, -257, 'k3')"
refused "identity_svc changes a key" id "UPDATE identity.user_keys SET alg = -8"

# 3. Append-only events; no deletes of users.
refused "identity_svc UPDATE an event" id "UPDATE identity.events SET reason = 'x'"
refused "identity_svc DELETE an event" id "DELETE FROM identity.events"
refused "owner UPDATE an event" own "UPDATE identity.events SET reason = 'x'"
refused "owner DELETE an event" own "DELETE FROM identity.events"
refused "owner TRUNCATE events" own "TRUNCATE identity.events"
refused "identity_svc DELETE a user" id "DELETE FROM identity.users WHERE id = $U1"
refused "identity_svc TRUNCATE users" id "TRUNCATE identity.users CASCADE"
refused "an event of an unknown kind" id "INSERT INTO identity.events (provider, subject_sha256, kind) VALUES ('acme', $H32, 'became_admin')"
refused "an event with a short hash" id "INSERT INTO identity.events (provider, subject_sha256, kind) VALUES ('acme', '\\x01', 'login')"

# 4. Public and OAuth-only users: observer or guest at most.
P1=$(id "$(user demo 4242 true)")
O1=$(id "$(user github 99 false oauth)")
ok "a public user may be observer" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($P1, 'observer')"
refused "admin for a public user" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($P1, 'admin')"
refused "operator for a public user" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($P1, 'operator')"
refused "admin for an OAuth-only user" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($O1, 'admin')"
refused "viewer for an OAuth-only user" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($O1, 'viewer')"
refused "admin for a public user, as the owner" own "INSERT INTO identity.user_roles (user_id, role) VALUES ($P1, 'admin')"
refused "an operator turned public" id "UPDATE identity.users SET public = true WHERE id = $U1"
refused "an operator turned OAuth-only" id "UPDATE identity.users SET assurance = 'oauth' WHERE id = $U1"
refused "a role row moved onto a public user" id "UPDATE identity.user_roles SET user_id = $P1 WHERE user_id = $U1"
refused "the service role" id "INSERT INTO identity.user_roles (user_id, role) VALUES ($U1, 'service')"

# 4b. Idle public accounts, and only they, can be deleted (Phase 7).
su unheaded_config "UPDATE identity.users SET last_login_at = now() - interval '40 days' WHERE id IN ($P1, $U1)" >/dev/null
[[ "$(id "SELECT count(*) FROM identity.delete_idle_public('demo', now() - interval '30 days')")" == 1 ]] &&
	pass "delete_idle_public removes the idle public account" || fail "delete_idle_public"
[[ "$(id "SELECT count(*) FROM identity.delete_idle_public('acme', now() - interval '30 days')")" == 0 ]] &&
	pass "delete_idle_public leaves an idle non-public account" || fail "a non-public account deleted"
[[ "$(id "SELECT count(*) FROM identity.users WHERE id = $U1")" == 1 ]] && pass "the operator is still there" || fail "operator gone"
ok "an event of kind deleted" id "INSERT INTO identity.events (provider, subject_sha256, kind, reason) VALUES ('demo', $H32, 'deleted', 'idle')"

# 5. Who a user is.
refused "a second (provider, subject)" id "$(user acme 00u1)"
refused "a name without ':'" id "INSERT INTO identity.users (provider, subject, name) VALUES ('acme', 'x', 'admin')"
refused "a name of another subject" id "INSERT INTO identity.users (provider, subject, name) VALUES ('acme', 'x', 'acme:y')"
refused "a provider id with ':'" id "INSERT INTO identity.users (provider, subject, name) VALUES ('a:b', 'x', 'a:b:x')"
refused "an uppercase provider id" id "INSERT INTO identity.users (provider, subject, name) VALUES ('Acme', 'x', 'Acme:x')"
refused "subject changed" id "UPDATE identity.users SET subject = 'other', name = 'acme:other' WHERE id = $U1"
refused "provider changed" id "UPDATE identity.users SET provider = 'evil', name = 'evil:00u1' WHERE id = $U1"
ok "an external_id" id "UPDATE identity.users SET external_id = 'ext-1' WHERE id = $U1"
U2=$(id "$(user acme 00u2)")
refused "the same external_id twice at one provider" id "UPDATE identity.users SET external_id = 'ext-1' WHERE id = $U2"
U3=$(id "$(user other 00u1)")
ok "the same external_id at another provider" id "UPDATE identity.users SET external_id = 'ext-1' WHERE id = $U3"

# 5b. The issuer a user is bound to (073).
[[ "$(sc "SELECT is_nullable || ' ' || data_type FROM information_schema.columns WHERE table_schema = 'identity' AND table_name = 'users' AND column_name = 'issuer'")" == "YES text" ]] &&
	pass "identity.users.issuer is nullable text" || fail "identity.users.issuer shape"
[[ "$(sc "SELECT convalidated FROM pg_constraint WHERE conname = 'users_issuer_check' AND conrelid = 'identity.users'::regclass")" == t ]] &&
	pass "users_issuer_check is validated" || fail "users_issuer_check not validated"
[[ "$(id "SELECT issuer IS NULL FROM identity.users WHERE id = $U2")" == t ]] &&
	pass "a row written without an issuer is NULL" || fail "an issuer appeared by itself"
ok "identity_svc binds an unbound user" id "UPDATE identity.users SET issuer = 'https://idp.acme.example' WHERE id = $U2 AND issuer IS NULL"
ok "identity_svc inserts a bound user" id "INSERT INTO identity.users (provider, subject, name, issuer) VALUES ('acme', '00u4', 'acme:00u4', 'https://idp.acme.example')"
refused "an empty issuer" id "UPDATE identity.users SET issuer = '' WHERE id = $U3"
refused "an issuer past 1024 characters" id "UPDATE identity.users SET issuer = 'https://' || repeat('x', 1024) WHERE id = $U3"
ok "073 runs a second time" "${DOCKER[@]}" exec -i "$N" psql -X -q -v ON_ERROR_STOP=1 -U unheaded -d unheaded_config -f /migrations/073_config_identity_issuer.sql
[[ "$(id "SELECT issuer FROM identity.users WHERE id = $U2")" == https://idp.acme.example ]] &&
	pass "a bound user is still bound after 073 ran again" || fail "073 run again changed a bound row"
[[ "$(sc "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'identity.users'::regclass")" == identity_owner ]] &&
	pass "identity.users still owned by identity_owner" || fail "identity.users owner after 073"

# 6. Nothing else.
refused "identity_svc reads tyrin" id "SELECT count(*) FROM tyrin.component"
refused "identity_svc creates in schema identity" id "CREATE TABLE identity.x (a int)"
refused "identity_svc creates in public" id "CREATE TABLE public.x (a int)"
refused "identity_svc reads bff_sessions" idb unheaded_app "SELECT count(*) FROM bff_sessions"
refused "identity_svc updates bff_sessions" idb unheaded_app "UPDATE bff_sessions SET revoked_at = now(), revoked_by = 'scim:acme'"

# 6b. Ending a federated person's sessions (070), and nobody else's.
sess() { # id-hex-char subject
	local h; h=$(printf "$1%.0s" $(seq 1 64))
	echo "INSERT INTO bff_sessions (id_hash, front, subject, roles, created_at, last_used_at, expires_at, absolute_expires_at)
	      VALUES ('$h', 'dashboard-backend', '$2', 'operator', now(), now(), now() + interval '30 minutes', now() + interval '12 hours')"
}
su unheaded_app "$(sess a acme:00u1)" >/dev/null
su unheaded_app "$(sess b acme:00u1)" >/dev/null
su unheaded_app "$(sess c dev)" >/dev/null
su unheaded_app "$(sess d other:00u1)" >/dev/null
[[ "$(idb unheaded_app "SELECT bff_revoke_subject('acme:00u1', 'scim:acme')")" == 2 ]] &&
	pass "bff_revoke_subject ends the person's two sessions" || fail "bff_revoke_subject count"
[[ "$(su unheaded_app "SELECT count(*) FROM bff_sessions WHERE subject = 'acme:00u1' AND revoked_by = 'scim:acme'")" == 2 ]] &&
	pass "recorded as revoked by scim:acme" || fail "revoked_by"
# A front's clock may be ahead of the Well's (AUTH_SESSION_MAX_CLOCK_SKEW, 2
# minutes): one session begun "a minute from now" must not keep the person's
# others open (079).
su unheaded_app "$(sess e acme:00u9)" >/dev/null
su unheaded_app "INSERT INTO bff_sessions (id_hash, front, subject, roles, created_at, last_used_at, expires_at, absolute_expires_at)
	VALUES (repeat('f', 64), 'kanban-app', 'acme:00u9', 'operator', now() + interval '1 minute', now() + interval '1 minute', now() + interval '30 minutes', now() + interval '12 hours')" >/dev/null
[[ "$(idb unheaded_app "SELECT bff_revoke_subject('acme:00u9', 'scim:acme')" 2>&1)" == 2 ]] &&
	pass "a session from a front whose clock is ahead is ended with the others" || fail "a front's clock ahead kept the person's sessions open"
[[ "$(su unheaded_app "SELECT count(*) || ' ' || bool_and(revoked_at >= created_at) FROM bff_sessions WHERE subject = 'acme:00u9' AND revoked_by = 'scim:acme'")" == "2 true" ]] &&
	pass "both recorded as revoked, none before it began" || fail "the two rows after the revocation"
ok "079 runs a second time" "${DOCKER[@]}" exec -i "$N" psql -X -q -v ON_ERROR_STOP=1 -U unheaded -d unheaded_app -f /migrations/079_app_identity_revoke_clock.sql
[[ "$(su unheaded_app "SELECT pg_get_userbyid(proowner) || ' ' || has_function_privilege('identity_svc', oid, 'EXECUTE') || ' ' || has_function_privilege('app_kanban', oid, 'EXECUTE') FROM pg_proc WHERE proname = 'bff_revoke_subject'")" == "well_app_owner true false" ]] &&
	pass "bff_revoke_subject: owner and grants as 070 left them" || fail "bff_revoke_subject owner or grants"
refused "a local user's sessions" idb unheaded_app "SELECT bff_revoke_subject('dev', 'scim:acme')"
refused "another provider's people" idb unheaded_app "SELECT bff_revoke_subject('other:00u1', 'scim:acme')"
refused "an actor in the command line's name" idb unheaded_app "SELECT bff_revoke_subject('acme:00u1', 'cli:stevie')"
[[ "$(su unheaded_app "SELECT count(*) FROM bff_sessions WHERE revoked_at IS NULL")" == 2 ]] &&
	pass "dev's and other's sessions untouched" || fail "other sessions touched"
refused "identity_svc connects to unheaded_ops" idb unheaded_ops "SELECT 1"

# 7. The Go store.
if ((GO)); then
	export WELL_TEST_IDENTITY_DSN="postgres://identity_svc:$IPW@127.0.0.1:$PORT/unheaded_config?sslmode=disable"
	if (cd "$R" && go test -count=1 -race -tags wellint ./pkg/identity/ -run Well -v >"$TMP/go.out" 2>&1) && ! grep -q -- '--- SKIP' "$TMP/go.out" && grep -q -- '--- PASS' "$TMP/go.out"; then
		pass "go test -tags wellint ./pkg/identity -run Well"
	else
		fail "pkg/identity against the Well"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_IDENTITY_DSN
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
