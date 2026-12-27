#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks that no writer of the Kanban board undoes another's change, on a
# throwaway PostgreSQL server bootstrapped by db/init.sh from the manifest,
# never the real Well. The writers: kanban-app (app_kanban), zhen-agentd's
# worker (app_zhen), the Champion's kanban tools (app_kanban) and SQL.
#   1. two boards and an SQL writer race on one card: every change is in it at
#      the end, and some saves were refused on the way (else they never raced);
#   2. a card deleted while the page saves it stays deleted, a create does not
#      bring it back, restore does, once; a delete, a restore or an edit that
#      meets the card in another state writes nothing;
#   3. a save on a card the worker claimed is refused with the card as it is;
#      the worker leaves a card a person moved, took or deleted;
#   4. the board's one question to the Well sees every kind of change, one
#      that moves updated_at backwards and a hard delete too; ten open pages
#      cost no more questions than one;
#   5. the Champion's update of a card somebody changed is refused and says
#      what the card is now;
#      Beside the race: what the board does only on the Well (hand a card to
#      Zhen, show its run) works on the board as main wires it;
#   6. the kanban-app program: a card written by SQL shows without a restart,
#      an edit on the old card is 409; with the server frozen the cards stay
#      readable and a write is 503 read-only; when it is back, writes work.
# A skipped Go test counts as a failure.
#
#   scripts/well/test-board-writers.sh [image]   # default postgres:16.15-alpine
#
# WELL_MIGRATIONS_DIR (default db/migrations) points the bootstrap at
# another copy of the migrations, so a provocation can be tested.
# Needs docker as the normal user, go, curl and python3; it never uses sudo.
# Every docker command here names the container this script started.
set -euo pipefail

IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
DOCKER=(timeout 120 docker)
N="qa-board-writers-test-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
ZPW="zhen-$RANDOM$RANDOM"
KPW="kanban-$RANDOM$RANDOM"
APP=""
PAGE=""
cleanup() {
	if [[ -n "$PAGE" ]]; then kill "$PAGE" 2>/dev/null || true; fi
	if [[ -n "$APP" ]]; then kill "$APP" 2>/dev/null || true; fi
	"${DOCKER[@]}" unpause "$N" >/dev/null 2>&1 || true
	"${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT

mkdir -p "$TMP/db"
cp -a "$SRC" "$TMP/db/migrations"
cp "$R/db/init.sh" "$TMP/db/init.sh"
chmod -R a+rX "$TMP"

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

sa() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_app -c "$1"; }

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }

# The passwords exist only inside this throwaway container.
sa "ALTER ROLE app_zhen PASSWORD '$ZPW'; ALTER ROLE app_kanban PASSWORD '$KPW'" >/dev/null

# 1-5. The writers' own code against it. No name here is skipped quietly.
export WELL_TEST_KANBAN_DSN="postgres://app_kanban:$KPW@127.0.0.1:$PORT/unheaded_app?sslmode=disable"
export WELL_TEST_APP_DSN="postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_app?sslmode=disable"
export WELL_TEST_ZHEN_DSN="postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable"
status=0
(cd "$R" && go test -count=1 -p 1 -race -tags wellint -run '^(TestBoardWriters_|TestBoardProduction_|TestWellMoveCard_|TestWellReviewCard_)' -v \
	./cmd/kanban-app/ ./pkg/zhenagent/ ./cmd/zhen-agentd/) >"$TMP/go.out" 2>&1 || status=$?
for name in TestBoardWriters_TwoBoardsAndSQLRace TestBoardWriters_ADeleteWins TestBoardWriters_EachConditionHolds \
	TestBoardWriters_TheWorkerAndThePage \
	TestBoardWriters_TheDigestSeesEveryChange TestBoardWriters_TenPagesOneQuestion TestWellMoveCard_LeavesOthersChanges TestWellReviewCard_LeavesOthersChanges \
	TestBoardWriters_TheChampion TestBoardProduction_HandToZhen \
	TestBoardProduction_AgentRun; do
	if grep -q "^--- PASS: $name " "$TMP/go.out"; then pass "$name"; else fail "$name"; fi
done
if ((status == 0)) && ! grep -q '^--- SKIP' "$TMP/go.out"; then
	pass "go test -tags wellint, three packages"
	grep -E '(saves|pages told)' "$TMP/go.out" | sed 's/^ */    /' || true
else
	fail "go test -tags wellint, three packages"
	{ grep -E '_test\.go:|panic|DATA RACE|^#|cannot|undefined' "$TMP/go.out" || tail -20 "$TMP/go.out"; } | head -40 | sed 's/^/    /'
fi

# 6. The program. Everything it might call besides this server is an address
#    nobody listens on, so a run on a live host reaches no live service.
(cd "$R" && go build -o "$TMP/kanban-app" ./cmd/kanban-app)
HTTP="$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
sa "INSERT INTO kanban_tasks (id, title, description) VALUES ('prog', 'as shown', 'text')" >/dev/null
env -i PATH="$PATH" HOME="$TMP" PORT="$HTTP" WOTAN_ENABLED=false WOTAN_ADDR=127.0.0.1:1 WOTAN_GRPC_ADDR=127.0.0.1:1 \
	TIMEGURU_ADDR=127.0.0.1:1 RATE_LIMIT_ENABLED=false KANBAN_WELL_POLL_INTERVAL=500ms WELL_IO_TIMEOUT=2s \
	WELL_HOST=127.0.0.1 WELL_PORT="$PORT" WELL_USER=app_kanban WELL_PASSWORD="$KPW" WELL_DB=unheaded_app WELL_SSLMODE=disable \
	"$TMP/kanban-app" >"$TMP/app.out" 2>&1 &
APP=$!
B="http://127.0.0.1:$HTTP/api/v1/tasks"
# field <python expression on d>: a value of the JSON on stdin, "" for none.
field() { python3 -I -c 'import json, sys
try:
    d = json.load(sys.stdin)
    print(eval(sys.argv[1]))
except Exception:
    print("")' "$1"; }
get() { curl -s -m 10 "$B$1"; }
put() { curl -s -m 20 -o "$TMP/put.out" -w '%{http_code}' -X PUT -H 'Content-Type: application/json' -d "$2" "$B/$1"; }
# until <seconds> <expected> <command...>: the command's output becomes that.
until_is() {
	local end=$((SECONDS + $1)) want="$2"
	shift 2
	while ((SECONDS < end)); do
		if [[ "$("$@")" == "$want" ]]; then return 0; fi
		sleep 0.2
	done
	return 1
}
# seen <text> <file>: "yes" once the file holds it, however often.
seen() { grep -q -- "$1" "$2" && echo yes; }
title() { get "" | field 'next(t["title"] for t in d["tasks"] if t["id"] == "prog")'; }
readonly_now() { get "" | field 'd["board"]["read_only"]'; }

if until_is 20 "as shown" title; then pass "the program shows the Well's cards"; else
	fail "the program shows the Well's cards"
	tail -10 "$TMP/app.out" | sed 's/^/    /'
fi
SEEN="$(get /prog | field 'd["updated_at"]')"
# An open page: the change has to come down its stream, not only be there for
# whoever asks.
curl -s -N "http://127.0.0.1:$HTTP/api/v1/stream" >"$TMP/stream.out" &
PAGE=$!
until_is 30 yes seen '"type":"board.state"' "$TMP/stream.out" || fail "the page's stream opens"
sa "UPDATE kanban_tasks SET title = 'by SQL' WHERE id = 'prog'" >/dev/null
if until_is 30 yes seen '"title":"by SQL"' "$TMP/stream.out"; then pass "a change by SQL reaches an open page"; else fail "a change by SQL reaches an open page"; fi
kill "$PAGE" 2>/dev/null || true
if until_is 30 "by SQL" title; then pass "a change by SQL shows without a restart"; else fail "a change by SQL shows without a restart"; fi
code="$(put prog "{\"title\": \"old page\", \"updated_at\": \"$SEEN\"}")"
if [[ "$code" == 409 && "$(sa "SELECT title FROM kanban_tasks WHERE id = 'prog'")" == "by SQL" && "$(field 'd["task"]["title"]' <"$TMP/put.out")" == "by SQL" ]]; then
	pass "an edit made on the old card is 409, with the card as it is"
else
	fail "an edit made on the old card: $code $(head -c 200 "$TMP/put.out")"
fi

SEEN="$(get /prog | field 'd["updated_at"]')"
"${DOCKER[@]}" pause "$N" >/dev/null
if until_is 30 True readonly_now; then pass "server frozen: the board says it is read-only"; else fail "server frozen: the board says it is read-only"; fi
if [[ "$(title)" == "by SQL" ]]; then pass "server frozen: the cards stay readable"; else fail "server frozen: the cards stay readable"; fi
code="$(put prog "{\"title\": \"frozen\", \"updated_at\": \"$SEEN\"}")"
if [[ "$code" == 503 && "$(field 'd["read_only"]' <"$TMP/put.out")" == True ]]; then
	pass "server frozen: a write is 503 read-only"
else
	fail "server frozen: a write is $code"
fi
"${DOCKER[@]}" unpause "$N" >/dev/null
if until_is 30 False readonly_now; then pass "server back: the board can be written"; else fail "server back: the board can be written"; fi
SEEN="$(get /prog | field 'd["updated_at"]')"
code="$(put prog "{\"title\": \"back\", \"updated_at\": \"$SEEN\"}")"
if [[ "$code" == 200 && "$(sa "SELECT title || '/' || description FROM kanban_tasks WHERE id = 'prog'")" == "back/text" ]]; then
	pass "server back: an edit is saved, its field alone"
else
	fail "server back: an edit is $code"
fi

# What the board's question costs the server, for the report.
echo "the question: $(sa "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) SELECT COALESCE(sum(hashtextextended(id || ':' || xmin::text, 0)), 0)::text FROM kanban_tasks" | grep Execution | sed 's/^ *//') over $(sa 'SELECT count(*) FROM kanban_tasks') cards"

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
