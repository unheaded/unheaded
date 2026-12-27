#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Checks migrations 061 (service_health_transitions by month), 063 and
# well-retention's check of a partitioned table, on a throwaway PostgreSQL
# server, never the real Well:
#   1. a Well without 061, holding rows; 061 with a faulty copy aborts and
#      leaves the old table and its rows;
#   2. 061 as it is: the same rows, each in its month or in the default
#      partition, the sequence going on;
#   3. the grants, the owner, the append-only guards on the parent and on a
#      partition itself;
#   4. well-retention, as retention_runner: due while the default partition
#      holds a row or a month is past its age, not due otherwise;
#   5. 063: a month moves to the schema archive only when the newest
#      well-retention run names it, with its rows and guards, and can come back.
#
#   scripts/well/test-health-partitions.sh [image]   # default postgres:16.15-alpine
#
# Needs docker (sudo if not in the group) and Go.
set -euo pipefail

IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="${WELL_MIGRATIONS_DIR:-$R/db/migrations}"
M061="$SRC/061_ops_health_transitions_partitions.sql"
M063="$SRC/063_ops_health_transitions_archive.sql"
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
rm "$TMP/db/migrations/061_ops_health_transitions_partitions.sql" "$TMP/db/migrations/063_ops_health_transitions_archive.sql"
sed -i '/061_ops_health_transitions_partitions\.sql/d;/063_ops_health_transitions_archive\.sql/d' "$TMP/db/migrations/MANIFEST"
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

sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_ops -c "SET TIME ZONE 'UTC'" -c "$1"; }
as() { sq "SET ROLE $1; $2"; }
# What a refusal by the server reads like. A dead container, a login that
# failed or a statement that is wrong in itself also fail, and prove nothing.
REFUSAL='(^|: )(ERROR:  (?!.*(syntax error|does not exist|canceling))|FATAL:  (permission denied|role "[^"]+" is not permitted))'
refused() { # label role sql
	if as "$2" "$3" >/dev/null 2>"$TMP/err"; then fail "$1: allowed"
	elif grep -q -P "$REFUSAL" "$TMP/err"; then pass "$1: refused"
	else fail "$1: failed, but the server did not refuse it: $(head -1 "$TMP/err")"; fi
}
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

# 5. The archive. A refusal must leave the month where it is, for the reason given.
if apply "$M063"; then pass "063 applies"; else fail "063: $(tail -3 "$TMP/out")"; exit 1; fi
P=service_health_transitions_p202610
attached() { sq "SELECT count(*) FROM pg_inherits WHERE inhparent = 'service_health_transitions'::regclass"; }
named() { # <what> <partition> <reason> [second argument]
	if sq "SELECT service_health_transitions_archive('$2'${4:+, $4})" >/dev/null 2>"$TMP/err"; then fail "$1: moved"; return; fi
	if grep -q -- "$3" "$TMP/err" && [[ "$(attached)" == 16 ]]; then pass "$1: refused"; else fail "$1: $(head -1 "$TMP/err"), $(attached) attached"; fi
}
# A run of the job, written as its role writes it.
run_row() { # <action> <error> <past, as JSON>
	as retention_runner "INSERT INTO retention_runs (run_id, class, action, dry_run, host, started_at, finished_at, error, detail)
	  VALUES (substr(md5(random()::text), 1, 16), 'service-health-transitions', '$1', true, 'west', now(), now(), '$2', jsonb_build_object('partition', jsonb_build_object('past', '$3'::jsonb)))"
}
MONTH="SELECT count(*) || ' ' || md5(string_agg(t::text, '|' ORDER BY id))"
OCT="$(sq "$MONTH FROM $P t")"
NOV="$(sq "$MONTH FROM service_health_transitions_p202611 t")"
check 3650 >/dev/null
named "a month inside its age" "$P" 'is not past its online age'
check 1 >/dev/null
named "a run too old" "$P" 'no well-retention run' "'0 seconds'"
named "no age for the run" "$P" 'no well-retention run' NULL
named "no name" '' 'is not a month'
named "the default partition" service_health_transitions_default 'is not a month'
named "the table itself" service_health_transitions 'is not a month'
named "another table" retention_runs 'is not a month'
named "a name that is SQL" "x; DROP TABLE retention_runs" 'is not a month'
run_row partition-check '' '["service_health_transitions_p202712"]'
named "a month that is not over" service_health_transitions_p202712 'is not over'
run_row held '' "[\"$P\"]"
named "a class on hold" "$P" 'is no check'
run_row partition-check 'boom' "[\"$P\"]"
named "a failed run" "$P" 'is no check'
run_row partition-check '' 'null'
named "a run that names nothing" "$P" 'is not past its online age'
check 1 >/dev/null
for r in ops_writer ops_reader retention_runner; do
	refused "$r archives" "$r" "SELECT service_health_transitions_archive('$P')"
	grep -q 'permission denied for function' "$TMP/err" || fail "$r: refused, but not by the grant: $(head -1 "$TMP/err")"
done
# A reader in the way: the call gives up, nothing moves.
"${DOCKER[@]}" exec -i "$N" psql -X -q -U unheaded -d unheaded_ops -c "BEGIN; SELECT count(*) FROM service_health_transitions; SELECT pg_sleep(20); COMMIT" >/dev/null 2>&1 &
held=0
for _ in $(seq 1 60); do
	held="$(sq "SELECT count(*) FROM pg_locks WHERE relation = '$P'::regclass AND mode = 'AccessShareLock' AND granted AND pid <> pg_backend_pid()")"
	((held > 0)) && break
	sleep 0.5
done
((held > 0)) || fail "the reader never held its lock"
named "a reader in the way" "$P" 'lock timeout'
wait

eq "the owner archives October" "$(as well_ops_owner "SELECT service_health_transitions_archive('$P')")" "${OCT%% *}"
eq "one month fewer" "$(attached)" 15
eq "the same rows, in the archive" "$(sq "$MONTH FROM archive.$P t")" "$OCT"
eq "none of them online" "$(sq "SELECT count(*) FROM service_health_transitions WHERE transition_at < '2026-11-01 00:00:00+00'")" 0
eq "November stays" "$(sq "$MONTH FROM service_health_transitions_p202611 t")" "$NOV"
eq "its owner" "$(sq "SELECT tableowner FROM pg_tables WHERE schemaname = 'archive'")" well_ops_owner
eq "its comment says what happened" "$(sq "SELECT obj_description('archive.$P'::regclass) ~ '^2 rows; moved here 20[0-9T:-]+Z by unheaded; named by well-retention run [0-9a-f]{16}\$'")" t
for s in "DELETE FROM archive.$P" "UPDATE archive.$P SET reason = 'z'" "TRUNCATE archive.$P"; do
	refused "the owner: ${s%% *} in the archive" well_ops_owner "$s"
	grep -q 'append-only' "$TMP/err" || fail "refused, but not by the guard: $(head -1 "$TMP/err")"
done
for r in ops_writer ops_reader retention_runner; do
	refused "$r reads the archive" "$r" "SELECT count(*) FROM archive.$P"
done
eq "the backup role reads it" "$(as well_backup "SELECT count(*) FROM archive.$P")" 2
named_again() { if sq "SELECT service_health_transitions_archive('$P')" >/dev/null 2>"$TMP/err"; then fail "twice: moved"; else grep -q 'is not a month' "$TMP/err" && pass "twice is refused" || fail "twice: $(head -1 "$TMP/err")"; fi; }
named_again
as ops_writer "INSERT INTO service_health_transitions (service_name, old_status, new_status, transition_at) VALUES ('late', 'ok', 'down', '2026-10-20 00:00:00+00')"
eq "a late row is kept, in the default" "$(sq "SELECT tableoid::regclass FROM service_health_transitions WHERE service_name = 'late'")" service_health_transitions_default
case "$(check 1)" in
"true true the default partition holds rows"*) pass "and the check says so" ;;
*) fail "late row: $(check 1)" ;;
esac

# And back, as the migration's header says (the late row out of the way first).
sq "SET session_replication_role = replica; DELETE FROM service_health_transitions_default"
as well_ops_owner "DROP TRIGGER trg_service_health_transitions_append_only ON archive.$P;
  ALTER TABLE archive.$P SET SCHEMA public;
  ALTER TABLE service_health_transitions ATTACH PARTITION $P FOR VALUES FROM ('2026-10-01 00:00:00+00') TO ('2026-11-01 00:00:00+00')"
eq "the month is back" "$(attached) $(sq "$MONTH FROM $P t")" "16 $OCT"
refused "with its guard" well_ops_owner "DELETE FROM $P"
check 1 >/dev/null
eq "and can be archived again" "$(sq "SELECT service_health_transitions_archive('$P')")" 2

((fails == 0)) || { echo "$fails failed"; exit 1; }
echo "all passed"
