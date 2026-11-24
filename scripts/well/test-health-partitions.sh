#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks migration 061 (service_health_transitions by month) and
# well-retention's check of a partitioned table, on a throwaway PostgreSQL
# server, never the real Well:
#   1. a Well without 061, holding rows; 061 with a faulty copy aborts and
#      leaves the old table and its rows;
#   2. 061 as it is: the same rows, each in its month or in the default
#      partition, the sequence going on;
#   3. the grants, the owner, the append-only guards on the parent and on a
#      partition itself;
#   4. well-retention, as retention_runner: due while the default partition
#      holds a row or a month is past its age, not due otherwise.
#
#   scripts/well/test-health-partitions.sh [image]   # default postgres:16.15-alpine
#
# Needs docker (sudo if not in the group) and Go.
set -euo pipefail

IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
M061="$SRC/061_ops_health_transitions_partitions.sql"
DOCKER=(timeout 120 docker); timeout 20 docker info >/dev/null 2>&1 || DOCKER=(timeout 120 sudo -n docker)
N="qa-health-partitions-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
RPW="rr-$RANDOM$RANDOM"
fails=0
cleanup() {
	"${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT
pass() { echo "[PASS] $1"; }
fail() { echo "[FAIL] $1"; fails=$((fails + 1)); }
eq() { if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1: got '$2', want '$3'"; fi; }

mkdir -p "$TMP/db" "$TMP/metrics"
cp -a "$SRC" "$TMP/db/migrations"
cp "$R/db/init.sh" "$TMP/db/init.sh"
# The Well as it is before 061.
rm "$TMP/db/migrations/061_ops_health_transitions_partitions.sql"
sed -i '/061_ops_health_transitions_partitions\.sql/d' "$TMP/db/migrations/MANIFEST"
"${DOCKER[@]}" run -d --rm --name "$N" -p 127.0.0.1::5432 \
	-e POSTGRES_USER=unheaded -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres \
	-v "$TMP/db/migrations:/migrations:ro" -v "$TMP/db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro" \
	"$IMAGE" >/dev/null
ready=0
for _ in $(seq 1 120); do
	if "${DOCKER[@]}" exec "$N" pg_isready -h 127.0.0.1 -U unheaded -q 2>/dev/null; then ready=1; break; fi
	sleep 1
done
((ready)) || { "${DOCKER[@]}" logs "$N" 2>&1 | tail -20; echo "postgres did not become ready"; exit 1; }
PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"

sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops -c "SET TIME ZONE 'UTC'" -c "$1"; }
as() { sq "SET ROLE $1; $2"; }
refused() { if as "$2" "$3" >/dev/null 2>"$TMP/err"; then fail "$1: allowed"; else pass "$1"; fi; }
# As the owner and, like db/init.sh, with no transaction around the file: it
# must be all or nothing by itself.
apply() { { echo 'SET ROLE well_ops_owner;'; cat "$1"; } | "${DOCKER[@]}" exec -i "$N" psql -X -q -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops >"$TMP/out" 2>&1; }

eq "before: a plain table" "$(sq "SELECT relkind FROM pg_class WHERE oid = 'service_health_transitions'::regclass")" r
sq "INSERT INTO service_health_transitions (service_name, host, old_status, new_status, response_time_ms, reason, details, transition_at) VALUES
  ('wotan', 'west', 'ok', 'down', 7, 'refused', '{\"a\": 1}', '2026-10-18 03:43:16.387552+00'),
  ('wotan', 'west', 'down', 'ok', NULL, '', '{}', '2026-10-31 23:59:59.999999+00'),
  ('akira', 'east', 'ok', 'down', 3, NULL, NULL, '2026-11-01 00:00:00+00'),
  ('akira', 'east', 'down', 'ok', 3, 'x', '{}', '2031-01-01 00:00:00+00')"
ALL="SELECT md5(string_agg(t::text, '|' ORDER BY id)) FROM service_health_transitions t"
BEFORE="$(sq "$ALL")"

# 1. A copy that loses a row must not cost the original.
sed -E 's/^( *FROM service_health_transitions_old);$/\1 WHERE id > 1;/' "$M061" >"$TMP/faulty.sql"
cmp -s "$M061" "$TMP/faulty.sql" && fail "the faulty copy is the same file"
if apply "$TMP/faulty.sql"; then fail "a faulty copy was accepted"; else pass "a faulty copy aborts"; fi
grep -q 'the copy differs' "$TMP/out" && pass "for the right reason" || fail "reason: $(tail -2 "$TMP/out")"
eq "the old table stands" "$(sq "SELECT relkind FROM pg_class WHERE oid = 'service_health_transitions'::regclass")" r
eq "with its rows" "$(sq "$ALL")" "$BEFORE"

# 2. The migration.
if apply "$M061"; then pass "061 applies"; else fail "061: $(tail -3 "$TMP/out")"; exit 1; fi
eq "a partitioned table" "$(sq "SELECT relkind FROM pg_class WHERE oid = 'service_health_transitions'::regclass")" p
eq "the same rows" "$(sq "$ALL")" "$BEFORE"
eq "each in its place" "$(sq "SELECT string_agg(id || '=' || tableoid::regclass::text, ' ' ORDER BY id) FROM service_health_transitions")" \
	"1=service_health_transitions_p202610 2=service_health_transitions_p202610 3=service_health_transitions_p202611 4=service_health_transitions_default"
eq "fifteen months and a default" "$(sq "SELECT count(*) FROM pg_inherits WHERE inhparent = 'service_health_transitions'::regclass")" 16
eq "nothing of the old table is left" "$(sq "SELECT count(*) FROM pg_class WHERE relname LIKE '%transitions_old%'")" 0
eq "the sequence goes on" "$(as ops_writer "INSERT INTO service_health_transitions (service_name, old_status, new_status) VALUES ('kanban', 'ok', 'down') RETURNING id")" 5
eq "the sequence belongs to the new table" "$(sq "SELECT pg_get_serial_sequence('service_health_transitions', 'id')")" public.service_health_transitions_id_seq

# 3. Owner, grants, guards.
eq "one owner" "$(sq "SELECT DISTINCT pg_get_userbyid(relowner) FROM pg_class WHERE relname LIKE 'service_health_transitions%'")" well_ops_owner
eq "ops_reader reads" "$(as ops_reader "SELECT count(*) FROM service_health_transitions")" 5
refused "ops_reader writes" ops_reader "INSERT INTO service_health_transitions (service_name, old_status, new_status) VALUES ('x', 'a', 'b')"
refused "ops_writer reads a partition itself" ops_writer "SELECT count(*) FROM service_health_transitions_p202610"
refused "ops_writer updates" ops_writer "UPDATE service_health_transitions SET reason = 'y'"
eq "retention_runner reads the age" "$(as retention_runner "SELECT count(transition_at) FROM service_health_transitions")" 5
refused "retention_runner reads a reason" retention_runner "SELECT reason FROM service_health_transitions"
refused "retention_runner reads a reason in the default" retention_runner "SELECT reason FROM service_health_transitions_default"
refused "retention_runner deletes" retention_runner "DELETE FROM service_health_transitions"
for t in service_health_transitions service_health_transitions_p202610 service_health_transitions_default; do
	refused "the owner deletes from $t" well_ops_owner "DELETE FROM $t"
	grep -q 'append-only' "$TMP/err" || fail "$t: refused, but not by the guard: $(cat "$TMP/err")"
	refused "the owner truncates $t" well_ops_owner "TRUNCATE $t"
	grep -q 'append-only' "$TMP/err" || fail "$t: refused, but not by the guard: $(cat "$TMP/err")"
	refused "the owner updates $t" well_ops_owner "UPDATE $t SET reason = 'z'"
done

# 4. The check, as the job's own role.
"${DOCKER[@]}" exec -i "$N" psql -X -q -v ON_ERROR_STOP=1 -U unheaded -d postgres -c "ALTER ROLE retention_runner PASSWORD '$RPW'" >/dev/null
(cd "$R" && go build -o "$TMP/well-retention" ./cmd/well-retention)
check() { # <online days>
	sed -E "/^  - name: service-health-transitions$/,/online_days:/ s/online_days: .*/online_days: $1/" "$R/compliance/retention/classes.yaml" >"$TMP/classes.yaml"
	WELL_HOST=127.0.0.1 WELL_PORT="$PORT" WELL_USER=retention_runner WELL_PASSWORD="$RPW" WELL_SSLMODE=disable WELL_METRICS_DIR="$TMP/metrics" \
		"$TMP/well-retention" -classes "$TMP/classes.yaml" -class service-health-transitions -dry-run >"$TMP/run" 2>&1 || true
	sq "SELECT concat_ws(' ', detail->'partition'->>'due', detail->'partition'->>'partitioned', detail->'partition'->>'reason') FROM retention_runs WHERE class = 'service-health-transitions' ORDER BY started_at DESC LIMIT 1"
}
case "$(check 90)" in
"true true the default partition holds rows"*) pass "a row in the default partition is due" ;;
*) fail "default row: $(check 90) / $(tail -2 "$TMP/run")" ;;
esac
# Test only: the guard would refuse the delete.
sq "SET session_replication_role = replica; DELETE FROM service_health_transitions_default"
sq "ANALYZE service_health_transitions"
eq "then nothing is due" "$(check 3650)" "false true"
# This check needs a month wholly past; with one day online, October is.
case "$(check 1)" in
"true true past the 1-day online age, to detach and archive: service_health_transitions_p202610"*) pass "a month past its age is due, by name" ;;
*) fail "past month: $(check 1) / $(tail -2 "$TMP/run")" ;;
esac
eq "the rows are counted over the partitions" "$(sq "SELECT (detail->'partition'->>'rows')::int > 0 AND (detail->'partition'->>'bytes')::int > 0 FROM retention_runs WHERE class = 'service-health-transitions' ORDER BY started_at DESC LIMIT 1")" t

((fails == 0)) || { echo "$fails failed"; exit 1; }
echo "all passed"
