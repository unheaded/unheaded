#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Checks zhen_pending_confirmations (db/migrations/031; since ADR-149 in
# unheaded_zhen, made by 052) on a throwaway PostgreSQL server bootstrapped
# by db/init.sh from the manifest, never the real Well:
#   1. the bootstrap records 031 in unheaded_app and 052 in unheaded_zhen;
#      the table belongs to well_zhen_owner;
#   2. app_zhen (a real TCP login) inserts a pending row;
#      pending -> approved -> executed works, and so does pending -> denied;
#   3. every other transition is refused: approved -> pending,
#      executed -> approved, denied -> approved, a row born approved;
#   4. the call is immutable (owner included); app_zhen cannot even name
#      another column in an UPDATE; DELETE and TRUNCATE are refused;
#   5. CHECKs: an unconfirmable tool (runbook_execute), a bad id, a
#      relative project root;
#   6. an approval after expires_at is refused;
#   7. at most 20 pending rows per source_service.
#   8. blanking (057): nobody can insert a row born blanked; app_zhen can
#      neither blank nor call the function; the owner's UPDATE is refused for
#      a pending row, a decision under a day old, and any other column;
#      retention_runner's function blanks decided rows before its cutoff in
#      batches (a same-day cutoff included: the day's floor holds), keeps
#      every other column, and reads no payload; a blanked row stays blanked
#      and can become failed but not executed.
#   9. signed approvals (062, 071): a signature goes in with the approval only,
#      is 3309 bytes (ML-DSA-65) or 4627 (ML-DSA-87), and never changes; a claim needs a signed, approved,
#      unblanked row, changes nothing else, and happens once; a claimed row
#      can still become executed or failed; a signed row only after its claim,
#      and refused (a signature that does not hold) or lapsed (genuine but
#      too old) only before it.
#  11. a revert_action row (067) is admitted and approved like a write;
#      runbook_execute is still refused; every snapshot row carries the
#      login that wrote it, which neither app_zhen nor the executor can set
#      or change, and the executor inserts its own.
#  10. pkg/claudebridge's queue store (build tag wellint) against the same
#      server as app_zhen on unheaded_zhen (WELL_TEST_ZHEN_DSN), and a
#      teach_write row from the
#      queue through zhen-claude confirm approve to a file.
#
#   scripts/well/test-zhen-confirm.sh [--sql-only] [image]   # default postgres:16.15-alpine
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
N="qa-zhen-confirm-$$"
TMP="$(mktemp -d)"
PW="throwaway-$RANDOM$RANDOM"
ZPW="zhen-$RANDOM$RANDOM"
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

sa() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_app -c "$1"; }
sq() { "${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d unheaded_zhen -c "$1"; }
zh() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$ZPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U app_zhen -d unheaded_zhen -c "$1"; }
own() { sq "SET ROLE well_zhen_owner; $1"; }
zx() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$ZPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U app_zhen_exec -d unheaded_zhen -c "$1"; }
# The password exists only inside this throwaway container.
sq "ALTER ROLE app_zhen PASSWORD '$ZPW';" >/dev/null
sq "ALTER ROLE app_zhen_exec PASSWORD '$ZPW';" >/dev/null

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

H64=$(printf 'a%.0s' $(seq 1 64))
row() { # id [tool] [expires] [source] [status]
	echo "INSERT INTO zhen_pending_confirmations (id, expires_at, source_service, emitted_by, project_root, tool, call, call_sha256, summary${5:+, status})
	      VALUES ('$1', ${3:-now() + interval '1 hour'}, '${4:-zhen-claude}', 'claude-api/m', '/home/x/repo', '${2:-write_file}',
	              '{\"path\":\"/home/x/repo/a\",\"content\":\"hi\"}', '$H64', 'write a'${5:+, '$5'})"
}
setst() { echo "UPDATE zhen_pending_confirmations SET status = '$2', decided_at = now(), decided_by = 'stevie@west' WHERE id = '$1'"; }

# 1. Ledger and owner.
[[ "$(sa "SELECT count(*) FROM well_schema_migrations WHERE filename = '031_app_zhen_pending_confirmations.sql'")" == 1 ]] &&
	pass "bootstrap recorded 031 in unheaded_app" || fail "031 not in the ledger"
[[ "$(sq "SELECT count(*) FROM well_schema_migrations WHERE filename = '052_zhen_schema.sql'")" == 1 ]] &&
	pass "bootstrap recorded 052 in unheaded_zhen" || fail "052 not in unheaded_zhen's ledger"
[[ "$(sq "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'zhen_pending_confirmations'::regclass")" == well_zhen_owner ]] &&
	pass "owned by well_zhen_owner" || fail "owner"

# 2. The happy paths, as app_zhen.
ok "app_zhen INSERT pending" zh "$(row 0000000000000001)"
ok "pending -> approved" zh "$(setst 0000000000000001 approved)"
ok "approved -> executed" zh "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '0000000000000001'"
ok "INSERT a second" zh "$(row 0000000000000002)"
ok "pending -> denied" zh "$(setst 0000000000000002 denied)"
ok "INSERT a third" zh "$(row 0000000000000003)"
ok "pending -> approved (third)" zh "$(setst 0000000000000003 approved)"

# 3. Every other transition.
refused "approved -> pending" zh "UPDATE zhen_pending_confirmations SET status = 'pending', decided_at = NULL, decided_by = NULL WHERE id = '0000000000000003'"
refused "executed -> approved" zh "UPDATE zhen_pending_confirmations SET status = 'approved' WHERE id = '0000000000000001'"
refused "denied -> approved" zh "UPDATE zhen_pending_confirmations SET status = 'approved' WHERE id = '0000000000000002'"
refused "approved -> approved (re-decide)" zh "UPDATE zhen_pending_confirmations SET decided_by = 'mallory' WHERE id = '0000000000000003'"
refused "a row born approved" zh "$(row 0000000000000004 write_file "now() + interval '1 hour'" zhen-claude approved)"

# 4. The call is immutable; no deletes.
refused "app_zhen UPDATE of call" zh "UPDATE zhen_pending_confirmations SET call = '{}' WHERE id = '0000000000000003'"
refused "owner UPDATE of call" own "UPDATE zhen_pending_confirmations SET status = 'executed', call = '{\"path\":\"/etc/passwd\"}' WHERE id = '0000000000000003'"
refused "owner UPDATE of project_root" own "UPDATE zhen_pending_confirmations SET status = 'executed', project_root = '/' WHERE id = '0000000000000003'"
refused "app_zhen DELETE" zh "DELETE FROM zhen_pending_confirmations"
refused "owner DELETE" own "DELETE FROM zhen_pending_confirmations"
refused "owner TRUNCATE" own "TRUNCATE zhen_pending_confirmations"

# 5. CHECKs.
refused "tool runbook_execute" zh "$(row 0000000000000005 runbook_execute)"
ok "tool teach_write (046)" zh "$(row 0000000000000009 teach_write)"
refused "id not 16 hex" zh "$(row 'XYZ')"
refused "relative project root" zh "$(row 0000000000000006 | sed "s|'/home/x/repo'|'repo'|")"

# 6. Expiry.
ok "INSERT one that expires in 1 s" zh "$(row 0000000000000007 write_file "now() + interval '1 second'")"
sleep 2
refused "approval after expiry" zh "$(setst 0000000000000007 approved)"
ok "pending -> expired" zh "$(setst 0000000000000007 expired)"

# 7. The cap: 20 pending per source_service.
for i in $(seq 1 20); do
	zh "$(row "$(printf 'b%015x' "$i")" write_file "now() + interval '1 hour'" zhen-agentd)" >/dev/null || fail "pending row $i refused below the cap"
done
refused "21st pending for zhen-agentd" zh "$(row b000000000000099 write_file "now() + interval '1 hour'" zhen-agentd)"
ok "zhen-claude has its own cap" zh "$(row c000000000000001)"

# 8. Blanking (057).
RPW="rr-$RANDOM$RANDOM"
sq "ALTER ROLE retention_runner PASSWORD '$RPW';" >/dev/null
rr() { "${DOCKER[@]}" exec -i -e PGPASSWORD="$RPW" "$N" psql -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U retention_runner -d unheaded_zhen -c "$1"; }
# Aged rows: the triggers forbid editing decided_at, so seed past them.
seed() { # id status decided-age
	sq "SET session_replication_role = replica;
	    INSERT INTO zhen_pending_confirmations (id, created_at, expires_at, source_service, emitted_by, project_root, tool, call, call_sha256, summary, status, decided_at, decided_by)
	    VALUES ('$1', now() - interval '30 days', now() - interval '29 days', 'zhen-claude', 'claude-api/m', '/home/x/repo', 'write_file',
	            '{\"path\":\"/home/x/repo/a\",\"content\":\"body $1\"}', '$H64', 'write a', '$2', now() - interval '$3', 'stevie@west')"
}
D=d00000000000000
seed ${D}1 executed '10 days'; seed ${D}2 denied '9 days'; seed ${D}3 expired '8 days'; seed ${D}4 failed '8 days'
seed ${D}5 approved '8 days'; seed ${D}6 approved '8 days'; seed ${D}7 executed '6 days'; seed ${D}8 executed '2 hours'
BLANK="SET call = '{}', call_blanked_at = now()"
val() { sq "SELECT $2 FROM zhen_pending_confirmations WHERE id = '$1'"; }
refused "a row born blanked" zh "INSERT INTO zhen_pending_confirmations (id, expires_at, source_service, emitted_by, project_root, tool, call, call_sha256, summary, call_blanked_at)
	VALUES ('e000000000000001', now() + interval '1 hour', 'zhen-claude', 'm', '/x', 'write_file', '{}', '$H64', 's', now())"
refused "app_zhen blanks by UPDATE" zh "UPDATE zhen_pending_confirmations $BLANK WHERE id = '${D}1'"
refused "app_zhen calls the function" zh "SELECT zhen_confirm_blank(now(), 10)"
refused "retention_runner blanks by UPDATE" rr "UPDATE zhen_pending_confirmations $BLANK WHERE id = '${D}1'"
refused "retention_runner reads the call" rr "SELECT call FROM zhen_pending_confirmations"
refused "retention_runner reads the summary" rr "SELECT summary FROM zhen_pending_confirmations"
refused "owner blanks a pending row" own "UPDATE zhen_pending_confirmations $BLANK WHERE id = 'c000000000000001'"
refused "owner blanks a two-hour-old decision" own "UPDATE zhen_pending_confirmations $BLANK WHERE id = '${D}8'"
refused "owner blanks and changes the summary" own "UPDATE zhen_pending_confirmations $BLANK, summary = 'x' WHERE id = '${D}1'"
refused "owner blanks and changes the hash" own "UPDATE zhen_pending_confirmations $BLANK, call_sha256 = '$(printf 'b%.0s' $(seq 1 64))' WHERE id = '${D}1'"
refused "owner blanks and changes the status" own "UPDATE zhen_pending_confirmations $BLANK, status = 'failed' WHERE id = '${D}5'"
refused "owner swaps the call for another" own "UPDATE zhen_pending_confirmations SET call = '{\"path\":\"/etc/passwd\"}' WHERE id = '${D}1'"
same() { sq "SELECT md5(string_agg((to_jsonb(t) - 'call' - 'call_blanked_at')::text, ',' ORDER BY id)) FROM zhen_pending_confirmations t WHERE id LIKE '$D%'"; }
BEFORE="$(same)"
[[ "$(rr "SELECT zhen_confirm_blank(NULL, 10)")/$(rr "SELECT zhen_confirm_blank(now(), NULL)")/$(rr "SELECT zhen_confirm_blank(now(), -1)")" == 0/0/0 ]] &&
	pass "a NULL cutoff, a NULL limit and a negative limit blank nothing" || fail "NULL or negative arguments blanked rows"
[[ "$(rr "SELECT zhen_confirm_blank(now() - interval '7 days', 2)")" == 2 && "$(val ${D}1 call)/$(val ${D}2 call)" == '{}/{}' && "$(val ${D}3 "call ? 'content'")" == t ]] &&
	pass "a batch of 2 takes the two oldest" || fail "batch order"
[[ "$(rr "SELECT zhen_confirm_blank(now() - interval '7 days', 100)")" == 4 ]] && pass "the rest before the cutoff: 4" || fail "the rest before the cutoff"
[[ "$(rr "SELECT zhen_confirm_blank(now() - interval '7 days', 100)")" == 0 ]] && pass "a second run blanks nothing" || fail "second run"
[[ "$(val ${D}7 "call ? 'content'")" == t ]] && pass "a six-day-old decision keeps its text" || fail "six-day-old decision"
[[ "$(rr "SELECT zhen_confirm_blank(now() + interval '1 day', 100)")" == 1 && "$(val ${D}8 "call ? 'content'")" == t ]] &&
	pass "a cutoff in the future stops at the day's floor" || fail "the day's floor"
[[ "$(sq "SELECT count(*) FROM zhen_pending_confirmations WHERE status = 'pending' AND call_blanked_at IS NOT NULL")" == 0 ]] && pass "no pending row was blanked" || fail "a pending row was blanked"
[[ "$(same)" == "$BEFORE" ]] && pass "every other column is as it was" || fail "another column changed"
[[ "$(val ${D}1 "call_blanked_at > now() - interval '10 minutes'")" == t ]] && pass "call_blanked_at is the server's time" || fail "call_blanked_at"
refused "owner restores a blanked call" own "UPDATE zhen_pending_confirmations SET call = '{\"path\":\"/etc/passwd\"}', call_blanked_at = NULL WHERE id = '${D}1'"
refused "owner re-dates a blank" own "UPDATE zhen_pending_confirmations SET call_blanked_at = now() WHERE id = '${D}1'"
refused "a blanked approval becomes executed" zh "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '${D}5'"
ok "a blanked approval becomes failed" zh "UPDATE zhen_pending_confirmations SET status = 'failed' WHERE id = '${D}5'"

# 8b. Lapsing (060).
refused "app_zhen expires by function" zh "SELECT zhen_confirm_expire(10)"
refused "retention_runner expires by UPDATE" rr "UPDATE zhen_pending_confirmations SET status = 'expired', decided_at = now() WHERE id = 'c000000000000001'"
[[ "$(rr "SELECT zhen_confirm_expire(NULL)")/$(rr "SELECT zhen_confirm_expire(-1)")" == 0/0 ]] &&
	pass "a NULL and a negative limit expire nothing" || fail "NULL or negative limit expired rows"
sq "SET session_replication_role = replica;
    INSERT INTO zhen_pending_confirmations (id, created_at, expires_at, source_service, emitted_by, project_root, tool, call, call_sha256, summary)
    VALUES ('e000000000000001', now() - interval '30 days', now() - interval '29 days', 'zhen-claude', 'claude-api/m', '/home/x/repo', 'write_file', '{\"content\":\"b\"}', '$H64', 'write a')" >/dev/null
BEFORE="$(sq "SELECT count(*) FROM zhen_pending_confirmations WHERE status = 'pending' AND expires_at > now()")"
[[ "$(rr "SELECT zhen_confirm_expire(100)")" == 1 ]] && pass "one lapsed row expired" || fail "zhen_confirm_expire"
[[ "$(sq "SELECT status || '/' || (decided_at = expires_at) || '/' || decided_by || '/' || (call->>'content') FROM zhen_pending_confirmations WHERE id = 'e000000000000001'")" == expired/true/retention/b ]] &&
	pass "dated at expires_at, its call untouched" || fail "the expired row"
[[ "$(sq "SELECT count(*) FROM zhen_pending_confirmations WHERE status = 'pending' AND expires_at > now()")" == "$BEFORE" ]] &&
	pass "rows not yet lapsed stay pending" || fail "a live pending row was expired"
refused "an expired row is approved" zh "$(setst e000000000000001 approved)"

# 9. Signed approvals (062).
SIG="decode(repeat('ab', 4627), 'hex')"
SIG65="decode(repeat('ab', 3309), 'hex')"
DEV="decode(repeat('ef', 200), 'hex')"
appr() { echo "UPDATE zhen_pending_confirmations SET status = 'approved', decided_at = now(), decided_by = 'stevie@west', approval_sig = ${2:-$SIG}, approval_signed_at = ${3:-now()}, approval_device_sig = ${4:-$DEV} WHERE id = '$1'"; }
claim() { echo "UPDATE zhen_pending_confirmations SET exec_claimed_at = now()${2:-} WHERE id = '$1'"; }
F=f00000000000000
for n in 1 2 3 4 5 6 7; do zh "$(row ${F}$n)" >/dev/null; done
refused "a row born signed" zh "INSERT INTO zhen_pending_confirmations (id, expires_at, source_service, emitted_by, project_root, tool, call, call_sha256, summary, approval_sig, approval_signed_at, approval_device_sig)
	VALUES ('${F}9', now() + interval '1 hour', 'zhen-claude', 'm', '/x', 'write_file', '{}', '$H64', 's', $SIG, now(), $DEV)"
refused "a short signature" zh "$(appr ${F}1 "'\\x00'")"
for n in 2420 3308 3310 4626 4628; do # 2420: ML-DSA-44
	refused "a signature of $n bytes" zh "$(appr ${F}1 "decode(repeat('ab', $n), 'hex')")"
done
refused "a signature without its time" zh "$(appr ${F}1 "$SIG" NULL)"
refused "the device's signature alone" zh "$(appr ${F}1 NULL NULL "$DEV")"
refused "a device signature too short" zh "$(appr ${F}1 "$SIG" 'now()' "'\\x00'")"
refused "a device signature too long" zh "$(appr ${F}1 "$SIG" 'now()' "decode(repeat('ef', 1025), 'hex')")"
refused "a signature on a pending row" zh "UPDATE zhen_pending_confirmations SET approval_sig = $SIG, approval_signed_at = now(), approval_device_sig = $DEV WHERE id = '${F}1'"
refused "a signed denial" zh "UPDATE zhen_pending_confirmations SET status = 'denied', decided_at = now(), approval_sig = $SIG, approval_signed_at = now(), approval_device_sig = $DEV WHERE id = '${F}1'"
refused "a claim of a pending row" zh "$(claim ${F}1)"
ok "a signed approval" zh "$(appr ${F}1)"
ok "an approval signed with ML-DSA-65" zh "$(appr ${F}7 "$SIG65")"
refused "another signature on it" zh "UPDATE zhen_pending_confirmations SET approval_sig = decode(repeat('cd', 4627), 'hex') WHERE id = '${F}1'"
refused "another device signature on it" zh "UPDATE zhen_pending_confirmations SET approval_device_sig = decode(repeat('cd', 200), 'hex') WHERE id = '${F}1'"
refused "another device signature with its outcome" zh "UPDATE zhen_pending_confirmations SET status = 'failed', approval_device_sig = decode(repeat('cd', 200), 'hex') WHERE id = '${F}1'"
refused "another signature with its outcome" zh "UPDATE zhen_pending_confirmations SET status = 'failed', approval_sig = decode(repeat('cd', 4627), 'hex') WHERE id = '${F}1'"
refused "a claim that also finishes" zh "$(claim ${F}1 ", status = 'executed'")"
refused "owner: a claim that also swaps the call" own "$(claim ${F}1 ", call = '{\"path\":\"/etc/passwd\"}'")"
# Review 2026-12-02 L1: only the executor's own login claims and ends a
# signed approval, and it does nothing else.
refused "app_zhen claims" zh "$(claim ${F}1)"
refused "the owner claims" own "$(claim ${F}1)"
refused "the executor's claim that also finishes" zx "$(claim ${F}1 ", status = 'executed'")"
ok "a claim" zx "$(claim ${F}1)"
refused "a second claim" zx "$(claim ${F}1)"
refused "a claim undone" zx "UPDATE zhen_pending_confirmations SET exec_claimed_at = NULL WHERE id = '${F}1'"
refused "app_zhen: claimed -> executed" zh "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '${F}1'"
refused "app_zhen: claimed -> failed" zh "UPDATE zhen_pending_confirmations SET status = 'failed' WHERE id = '${F}1'"
ok "claimed -> executed" zx "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '${F}1'"
refused "a claim after the end" zx "$(claim ${F}1)"
ok "an unsigned approval still works" zh "$(setst ${F}2 approved)"
refused "a claim of an unsigned approval" zx "$(claim ${F}2)"
refused "the executor ends an unsigned approval" zx "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '${F}2'"
refused "the executor decides a pending row" zx "UPDATE zhen_pending_confirmations SET status = 'denied' WHERE id = '${F}6'"
refused "the executor signs" zx "$(appr ${F}6)"
refused "the executor inserts" zx "$(row ${F}8)"
refused "the executor deletes" zx "DELETE FROM zhen_pending_confirmations WHERE id = '${F}6'"
refused "a signature added later" zh "UPDATE zhen_pending_confirmations SET approval_sig = $SIG, approval_signed_at = now(), approval_device_sig = $DEV WHERE id = '${F}2'"
ok "a second signed approval" zh "$(appr ${F}3)"
# ADR-156 S1: with the per-action device signature off, the approver's alone.
ok "a signature without the device's" zh "$(appr ${F}4 "$SIG" 'now()' NULL)"
refused "a device signature added later" zh "UPDATE zhen_pending_confirmations SET approval_device_sig = $DEV WHERE id = '${F}4'"
# Review 2026-12-02 L1: a signed row ends executed or failed only after the
# executor's claim; a signature that does not hold ends it refused, unclaimed.
refused "signed, unclaimed -> executed" zx "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '${F}3'"
refused "signed, unclaimed -> failed" zx "UPDATE zhen_pending_confirmations SET status = 'failed' WHERE id = '${F}3'"
refused "app_zhen: signed, unclaimed -> refused" zh "UPDATE zhen_pending_confirmations SET status = 'refused' WHERE id = '${F}3'"
ok "signed, unclaimed -> refused" zx "UPDATE zhen_pending_confirmations SET status = 'refused' WHERE id = '${F}3'"
refused "refused -> executed" zx "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '${F}3'"
ok "a third signed approval" zh "$(appr ${F}5)"
ok "its claim" zx "$(claim ${F}5)"
refused "claimed -> refused" zx "UPDATE zhen_pending_confirmations SET status = 'refused' WHERE id = '${F}5'"
ok "claimed -> failed" zx "UPDATE zhen_pending_confirmations SET status = 'failed' WHERE id = '${F}5'"
refused "an unsigned approval -> refused" zh "$(setst ${F}6 approved); UPDATE zhen_pending_confirmations SET status = 'refused' WHERE id = '${F}6'"
# lapsed (review 2026-12-07, F3): a genuine approval nobody ran in time ends
# like a refusal, by the executor alone, before a claim and only when signed.
zh "$(row ${F}a)" >/dev/null
zh "$(row ${F}b)" >/dev/null
ok "a fourth signed approval" zh "$(appr ${F}a)"
refused "app_zhen: signed, unclaimed -> lapsed" zh "UPDATE zhen_pending_confirmations SET status = 'lapsed' WHERE id = '${F}a'"
ok "signed, unclaimed -> lapsed" zx "UPDATE zhen_pending_confirmations SET status = 'lapsed' WHERE id = '${F}a'"
refused "lapsed -> executed" zx "UPDATE zhen_pending_confirmations SET status = 'executed' WHERE id = '${F}a'"
refused "claimed -> lapsed" zx "UPDATE zhen_pending_confirmations SET status = 'lapsed' WHERE id = '${F}5'"
refused "an unsigned approval -> lapsed" zh "$(setst ${F}b approved); UPDATE zhen_pending_confirmations SET status = 'lapsed' WHERE id = '${F}b'"

# 11. A revert is queued like a write (067).
ok "tool revert_action (067)" zh "$(row 0000000000000011 revert_action)"
ok "a revert_action row is approved like a write" zh "$(setst 0000000000000011 approved)"
refused "tool runbook_execute, still" zh "$(row 0000000000000012 runbook_execute)"
# Every snapshot row says which login wrote it, whatever the INSERT says
# (third review of the executor, F1): a revert trusts only app_zhen_exec's.
AID=$(zh "INSERT INTO zhen_actions (session_id, action_type, intent) VALUES ('exec-test', 'file.write', 't') RETURNING id" | head -1)
snap() { echo "INSERT INTO zhen_action_snapshots (action_id, resource_type, resource_id, content_before, content_after${2:+, written_by}) VALUES ($AID, 'file', '/r/a', 'b', 'a'${2:+, '$2'}) RETURNING written_by"; }
writer_is() { # label want cmd...
	local label=$1 want=$2; shift 2
	if got=$("$@" 2>&1 | head -1) && [[ $got == "$want" ]]; then pass "$label"; else fail "$label: got '$got', want '$want'"; fi
}
writer_is "app_zhen's snapshot row is marked app_zhen" app_zhen zh "$(snap 1)"
writer_is "app_zhen cannot mark a row as the executor's" app_zhen zh "$(snap 1 app_zhen_exec)"
writer_is "the executor's snapshot row is marked app_zhen_exec" app_zhen_exec zx "$(snap 1)"
refused "the executor changes a snapshot" zx "UPDATE zhen_action_snapshots SET content_before = 'x' WHERE action_id = $AID"
refused "app_zhen changes a snapshot's writer" zh "UPDATE zhen_action_snapshots SET written_by = 'app_zhen_exec' WHERE action_id = $AID"
refused "the executor deletes a snapshot" zx "DELETE FROM zhen_action_snapshots WHERE action_id = $AID"

# 10. The Go queue store against this server.
if ((GO)); then
	export WELL_TEST_ZHEN_DSN="postgres://app_zhen:$ZPW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable"
	export WELL_TEST_ZHEN_EXEC_DSN="postgres://app_zhen_exec:$ZPW@127.0.0.1:$PORT/unheaded_zhen?sslmode=disable"
	if (cd "$R" && go test -count=1 -tags wellint ./pkg/claudebridge/ -run WellConfirm -v >"$TMP/go.out" 2>&1) && ! grep -q -- '--- SKIP' "$TMP/go.out" && grep -q -- '--- PASS' "$TMP/go.out"; then
		pass "go test -tags wellint ./pkg/claudebridge -run WellConfirm"
	else
		fail "go queue-store test"; tail -25 "$TMP/go.out" | sed 's/^/    /'
	fi
	# Section 7 filled zhen-agentd's queue to its cap.
	zh "UPDATE zhen_pending_confirmations SET status = 'denied', decided_at = now(), decided_by = 'stevie@west' WHERE status = 'pending' AND source_service = 'zhen-agentd'" >/dev/null
	if (cd "$R" && go test -count=1 -tags wellint ./cmd/zhen-agentd/ -run WellConfirm -v >"$TMP/go3.out" 2>&1) && ! grep -q -- '--- SKIP' "$TMP/go3.out" && grep -q -- '--- PASS' "$TMP/go3.out"; then
		pass "go test -tags wellint ./cmd/zhen-agentd -run WellConfirm (the executor)"
	else
		fail "the executor against the Well"; tail -25 "$TMP/go3.out" | sed 's/^/    /'
	fi
	if (cd "$R" && go test -count=1 -tags wellint ./pkg/champion/pgstore/ -run WellSnapshots -v >"$TMP/go4.out" 2>&1) && ! grep -q -- '--- SKIP' "$TMP/go4.out" && grep -q -- '--- PASS' "$TMP/go4.out"; then
		pass "go test -tags wellint ./pkg/champion/pgstore -run WellSnapshots (the executor's revert record)"
	else
		fail "snapshots against the Well"; tail -25 "$TMP/go4.out" | sed 's/^/    /'
	fi
	if (cd "$R" && go test -count=1 -tags wellint ./cmd/zhen-claude/ -run TestAdv_QueueRoundTrip -v >"$TMP/go2.out" 2>&1) && ! grep -q -- '--- SKIP' "$TMP/go2.out" && grep -q -- '--- PASS' "$TMP/go2.out"; then
		pass "go test -tags wellint ./cmd/zhen-claude -run TestAdv_QueueRoundTrip"
	else
		fail "teach queue round trip"; tail -25 "$TMP/go2.out" | sed 's/^/    /'
	fi
	unset WELL_TEST_ZHEN_DSN WELL_TEST_ZHEN_EXEC_DSN
fi

if ((fails > 0)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks passed"
