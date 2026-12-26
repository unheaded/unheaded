#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks cmd/zhen-app's side of the Well (internal/well, build tag wellint) on
# a throwaway PostgreSQL server bootstrapped by db/init.sh from the manifest,
# never the real Well. The Go tests log in as app_zhen over TLS (verify-full)
# to both databases, as the app does:
#   1. the bootstrap made unheaded_zhen (052) and app_zhen's login;
#   2. each connection is TLS, and one is all a pool opens: a second statement
#      waits for the first;
#   3. a conversation row arrives redacted, its sources too;
#   4. the side note ranks as zhen-agentd's recall does, and `recall <topic>`
#      falls back to any word, the closest row first; text is never a query;
#   5. every route's statement runs: conversations, search, audit, runbook
#      runs, the board's counts (from unheaded_app), remember, forget; a long
#      row is cut by the server and a list of them ends early;
#   6. app_zhen cannot create a table in either database, and the board's
#      connection cannot write at all;
#   7. a connection the server ends is replaced; a server that freezes under
#      open connections costs one timeout, and is found when it is back; a slow
#      statement is cancelled;
#   8. the program itself, set up from its environment, says it is connected,
#      and holds a saved answer to its settings.
# A skipped Go test counts as a failure.
#
#   scripts/well/test-zhen-app.sh [image]   # default postgres:16.15-alpine
#
# WELL_MIGRATIONS_DIR (default db/migrations) points the bootstrap at
# another copy of the migrations, so a provocation can be tested.
# Needs docker as the normal user, go and openssl; it never uses sudo. Every
# docker exec here names the container this script started.
set -euo pipefail

IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(timeout 120 docker)
N="qa-zhen-app-test-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
ZPW="zhen-$RANDOM$RANDOM"
cleanup() {
	"${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/db" "$TMP/tls"
cp -a "$SRC" "$TMP/db/migrations"
cp "$R/db/init.sh" "$TMP/db/init.sh"
openssl req -new -x509 -sha384 -nodes -newkey ec -pkeyopt ec_paramgen_curve:P-384 -days 2 \
	-subj "/CN=throwaway zhen-app-test" -addext "subjectAltName=IP:127.0.0.1" \
	-keyout "$TMP/tls/server.key" -out "$TMP/tls/server.crt" 2>/dev/null
# The server's account (uid 70) copies the pair into its own directory: it
# refuses a key that belongs to another user.
printf '%s\n' 'cp /tls/server.crt /tls/server.key "$PGDATA/"' 'chmod 600 "$PGDATA/server.key"' \
	'echo "ssl = on" >>"$PGDATA/postgresql.conf"' >"$TMP/db/tls.sh"
chmod -R a+rX "$TMP"

"${DOCKER[@]}" run -d --rm --name "$N" -p 127.0.0.1::5432 \
	-e POSTGRES_USER=unheaded -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres \
	-v "$TMP/db/migrations:/migrations:ro" -v "$TMP/db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro" \
	-v "$TMP/tls:/tls:ro" -v "$TMP/db/tls.sh:/docker-entrypoint-initdb.d/99-tls.sh:ro" \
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

sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d "$1" -c "$2"; }

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }

# 1. The bootstrap. The password exists only inside this throwaway container.
sq unheaded_app "ALTER ROLE app_zhen PASSWORD '$ZPW'" >/dev/null
if [[ "$(sq unheaded_zhen "SELECT count(*) FROM well_schema_migrations WHERE filename = '052_zhen_schema.sql'")" == 1 ]]; then
	pass "unheaded_zhen's ledger records 052"
else
	fail "unheaded_zhen's ledger records 052"
fi
# A board of 15 cards, in place of the ones the migrations seed.
sq unheaded_app "DELETE FROM kanban_tasks; INSERT INTO kanban_tasks (id, title, status, owner, progress)
	SELECT 'card-' || n, 'card ' || n, CASE WHEN n <= 14 THEN 'todo' ELSE 'done' END, 'zhen', n FROM generate_series(1, 15) n" >/dev/null

# 2-8. The app's own code against it. No name here is skipped quietly.
export WELL_TEST_ZHEN_APP_PORT="$PORT" WELL_TEST_ZHEN_APP_PASSWORD="$ZPW" WELL_TEST_ZHEN_APP_CA="$TMP/tls/server.crt"
status=0
(cd "$R" && go test -count=1 -p 1 -race -tags wellint -run '^TestWell_' -v ./cmd/zhen-app/ ./cmd/zhen-app/internal/well/) >"$TMP/go.out" 2>&1 || status=$?
for name in OneTLSConnectionEach ARowArrivesRedacted TheSideNoteRanksAsTheDaemonsRecall RecallFallsBackToAnyWord \
	EveryStatementRuns ALongRowIsCut TheRoleCannotCreateATable TheBoardIsReadOnly AnEndedConnectionIsReplaced \
	AFrozenServerCostsOneTimeout ASlowStatementIsCancelled TheProgramConnects RememberIsHeldToItsSettings; do
	if grep -q "^--- PASS: TestWell_$name " "$TMP/go.out"; then pass "$name"; else fail "$name"; fi
done
if ((status == 0)) && ! grep -q '^--- SKIP' "$TMP/go.out"; then
	pass "go test -tags wellint ./cmd/zhen-app/ ./cmd/zhen-app/internal/well/"
else
	fail "go test -tags wellint ./cmd/zhen-app/ ./cmd/zhen-app/internal/well/"
	grep -vE '^(=== |--- PASS)' "$TMP/go.out" | tail -20 | sed 's/^/    /'
fi

# What reached the tables, read as the superuser.
if [[ "$(sq unheaded_zhen "SELECT count(*) FROM zhen_conversations WHERE content LIKE '%@example.%' OR sources::text LIKE '%@example.%' OR content LIKE '%sk-ant-%'")" == 0 &&
	"$(sq unheaded_zhen "SELECT count(*) FROM zhen_conversations WHERE content LIKE '%[REDACTED:email]%' AND client = 'web'")" -ge 1 ]]; then
	pass "no address and no key in zhen_conversations, and the rows are the web client's"
else
	fail "no address and no key in zhen_conversations, and the rows are the web client's"
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
