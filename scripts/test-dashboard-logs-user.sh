#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-dashboard-logs-user.sh: the log viewer's ClickHouse user and its reader
# (ADR-164) against a throwaway ClickHouse of the pinned image: what the user
# may do, what it may not, its limits, and cmd/dashboard-backend/internal/
# logsource reading real rows through it. Needs docker; touches no running
# container; one CPU and 1 GiB at most.
set -euo pipefail

R="$(cd "$(dirname "$0")/.." && pwd)"
IMG="$(awk '/image: clickhouse\/clickhouse-server/ {print $2; exit}' "$R/docker-compose.yml")"
[[ -n "$IMG" ]] || { echo "[FAIL] no clickhouse image in docker-compose.yml" >&2; exit 2; }
DOCKER=(docker)
docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
"${DOCKER[@]}" info >/dev/null 2>&1 || { echo "[FAIL] docker is required" >&2; exit 2; }

C="dashboard-logs-test-$$"
PW="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
ADMIN="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
trap '"${DOCKER[@]}" rm -fv "$C" >/dev/null 2>&1' EXIT
pass=0 fail=0
check() {
	local name="$1"; shift
	if "$@"; then echo "[PASS] $name"; pass=$((pass + 1)); else echo "[FAIL] $name"; fail=$((fail + 1)); fi
}

"${DOCKER[@]}" run -d --name "$C" --memory 1g --cpus 1 -p 127.0.0.1::8123 \
	-e CLICKHOUSE_DB=unheaded_logs -e CLICKHOUSE_USER=unheaded -e CLICKHOUSE_PASSWORD="$ADMIN" -e CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 \
	-v "$R/config/clickhouse/schema:/schema:ro" -v "$R/config/clickhouse/dashboard-logs-user.sh:/dashboard-logs-user.sh:ro" "$IMG" >/dev/null
admin() { "${DOCKER[@]}" exec -i "$C" clickhouse-client --host 127.0.0.1 --user unheaded --password "$ADMIN" --multiquery; }
ready=0
# With CLICKHOUSE_DB set the entrypoint first runs a server of its own on the
# container's 127.0.0.1, makes the database there and stops it: asked over
# loopback alone, that one passes for the real one and is gone at the next
# statement. The published port is answered by the real one only.
PORT="$("${DOCKER[@]}" port "$C" 8123/tcp | head -1 | sed 's/.*://')"
for _ in $(seq 1 120); do
	if curl -fsS -m 2 "http://127.0.0.1:$PORT/ping" >/dev/null 2>&1 && echo 'SELECT 1 FROM system.databases WHERE name = '"'unheaded_logs'" | admin 2>/dev/null | grep -q 1; then ready=1; break; fi
	sleep 1
done
((ready)) || { "${DOCKER[@]}" logs "$C" 2>&1 | tail -20; echo "clickhouse did not become ready" >&2; exit 1; }
for f in "$R"/config/clickhouse/schema/*.sql; do admin <"$f"; done
setup() { "${DOCKER[@]}" exec -e CLICKHOUSE_HOST=127.0.0.1 -e CLICKHOUSE_PASSWORD="$ADMIN" -e DASHBOARD_LOGS_PASSWORD="$1" "$C" sh /dashboard-logs-user.sh; }
as() { "${DOCKER[@]}" exec -i "$C" clickhouse-client --host 127.0.0.1 --user dashboard_logs --password "$PW" "$@"; }
refused() { # refused CODE QUERY...: the server says no, with this error
	local code="$1" out; shift
	out="$(as "$@" 2>&1)" && { echo "  it was allowed: $out" | head -c 200; return 1; }
	grep -q "Code: $code" <<<"$out" || { echo "  another error: ${out:0:200}"; return 1; }
}

setup "" >/dev/null
check "an empty password leaves no user" bash -c "[[ \$1 == 0 ]]" _ "$(echo "SELECT count() FROM system.users WHERE name = 'dashboard_logs'" | admin)"
setup short >/dev/null 2>&1 && st=0 || st=$?
check "a short password is refused" test "$st" -eq 1
setup "$PW" >/dev/null
check "run again it still works (every compose up runs it)" bash -c "$(printf '%q ' "${DOCKER[@]}") exec -e CLICKHOUSE_HOST=127.0.0.1 -e CLICKHOUSE_PASSWORD=$ADMIN -e DASHBOARD_LOGS_PASSWORD=$PW $C sh /dashboard-logs-user.sh >/dev/null"

# Rows as Vector writes them: containers on stderr are "err" to the journal.
admin <<'SQL'
INSERT INTO unheaded_logs.logs (timestamp, host, source, unit, level, retention, message, entry, fields)
SELECT now64(3) - INTERVAL t SECOND, host, 'journald', unit, level, 'operational', message, entry, '{}' FROM VALUES(
 't UInt32, host String, unit String, level String, message String, entry String',
 (10, 'west', 'unheaded-wotan', 'err', '{"level":"warn","service":"wotan","status_code":403,"message":"http_request_failed"}', 'e1'),
 (20, 'west', 'unheaded-akira', 'err', '\x1b[90m2026-12-15T21:01:39Z\x1b[0m \x1b[32mINF\x1b[0m \x1b[1mhealth check complete\x1b[0m', 'e2'),
 (30, 'west', 'unheaded-dashboard', 'err', '\x1b[2m19:09:14.799\x1b[0m \x1b[32minfo \x1b[0m event streamer started', 'e3'),
 (40, 'east', 'kernel', 'emerg', 'it is on fire', 'e4'),
 (50, 'east', 'huginn.service', 'info', 'push failed: 50% of C:\\temp\tdone ''quoted'' {search:String}', 'e5'),
 (60, 'west', 'unheaded-kev-poller.service', 'warning', 'ÄRGER in UTF-8', 'e6'),
 (70, 'west', 'sudo', 'notice', '{"no":"level"}', 'e7'),
 (7200, 'west', 'unheaded-wotan', 'info', 'two hours ago', 'e8'),
 (10800, 'west', 'unheaded-dashboard', 'err', '\x1b[2m19:09:14.799\x1b[0m \x1b[31mERR\x1b[0m request \x1b[36mservice\x1b[0m=x', 'f1'),
 (10801, 'west', 'unheaded-auth', 'info', '{"level":"critical","message":"user \\"bob\\" \\u001b[1mleft\\u001b[0m early"}', 'f2'),
 (10802, 'west', 'unheaded-auth', 'warning', '{"level":"odd","message":"x"}', 'f3'),
 (10803, 'east', 'kernel', 'crit', 'EXT4-fs error (device sda1)', 'f4'),
 (10804, 'east', 'kernel', 'info', 'No error found', 'f5'));
INSERT INTO unheaded_logs.logs (timestamp, host, source, unit, level, retention, message, entry, fields)
SELECT now64(3) - INTERVAL 4 HOUR, 'west', 'journald', 'loud', 'info', 'operational', repeat(unhex('01'), 4096) || repeat('"', 5000), 'g' || leftPad(toString(number), 4, '0'), '{}' FROM numbers(1500);
SQL

check "it reads the table" bash -c "[[ \$1 == 1513 ]]" _ "$(as -q 'SELECT count() FROM unheaded_logs.logs')"
check "it cannot write it" refused 497 -q "INSERT INTO unheaded_logs.logs (message) VALUES ('x')"
check "nor empty it" refused 497 -q 'TRUNCATE TABLE unheaded_logs.logs'
check "nor change it" refused 497 -q 'ALTER TABLE unheaded_logs.logs DROP COLUMN fields'
check "nor see the users" refused 497 -q 'SELECT * FROM system.users'
check "nor the queries of others" refused 497 -q 'SELECT query FROM system.query_log LIMIT 1'
check "nor read a file or an address" refused 497 -q "SELECT * FROM url('http://127.0.0.1:8123/', 'LineAsString')"
echo 'GRANT INSERT ON unheaded_logs.logs TO dashboard_logs' | admin
check "with the right to write it is still read-only" refused 164 -q "INSERT INTO unheaded_logs.logs (message) VALUES ('x')"
setup "$PW" >/dev/null
check "and the next setup takes that right away" refused 497 -q "INSERT INTO unheaded_logs.logs (message) VALUES ('x')"
check "nor lift its own limits" refused 164 --max_execution_time 600 -q 'SELECT 1'
# The short column of one pair: with the long messages of four tables the memory
# limit could be met first, which is the next check.
check "over 1,000 rows is refused" refused 396 -q 'SELECT a.entry FROM unheaded_logs.logs a, unheaded_logs.logs b'
check "over its memory is refused" refused 241 -q 'SELECT length(groupArray(concat(a.message, b.message, c.message, d.message, e.message, f.message, g.message, h.message))) FROM unheaded_logs.logs a, unheaded_logs.logs b, unheaded_logs.logs c, unheaded_logs.logs d, unheaded_logs.logs e, unheaded_logs.logs f, unheaded_logs.logs g, unheaded_logs.logs h'
out="$("${DOCKER[@]}" logs "$C" 2>&1; echo 'SYSTEM FLUSH LOGS; SELECT query FROM system.query_log' | admin)"
check "the password is in no log" bash -c '! grep -qF "$1" <<<"$2"' _ "$PW" "$out"

check "the reader against it (go test)" env DASHBOARD_LOGS_TEST_URL="http://127.0.0.1:$PORT" DASHBOARD_LOGS_TEST_PASSWORD="$PW" \
	go -C "$R" test -count=1 -run TestAgainstAClickHouse ./cmd/dashboard-backend/internal/logsource

setup "" >/dev/null
check "taking the password away takes the user away" refused 516 -q 'SELECT 1'
echo "dashboard-logs-user: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
