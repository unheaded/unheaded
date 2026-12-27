#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# The audit stream's tap of audit_events (pkg/auditstream/tap, ADR-167) on a
# throwaway PostgreSQL server bootstrapped by db/init.sh from the manifest, never
# the real Well: eight writers write as audit_writer while the tap reads as
# audit_verifier, and every row comes once, in order, and gives its hash.
#
#   scripts/well/test-audit-stream.sh [image]   # default postgres:16.15-alpine
#
# WELL_TEST_READY_SECS (default 300) is how long the bootstrap may take.
# Needs docker (sudo if not in the group) and Go.
set -euo pipefail

IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n docker)
N="qa-audit-stream-$$"
PW="throwaway-$RANDOM$RANDOM"
VPW="verifier-$RANDOM$RANDOM"
APW="adder-$RANDOM$RANDOM"
trap '"${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true' EXIT

"${DOCKER[@]}" run -d --rm --name "$N" -p 127.0.0.1::5432 \
	-e POSTGRES_USER=unheaded -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=postgres \
	-e AUDIT_VERIFIER_PASSWORD="$VPW" -e AUDIT_WRITER_PASSWORD="$APW" \
	-v "$R/db/migrations:/migrations:ro" -v "$R/db/init.sh:/docker-entrypoint-initdb.d/00-init.sh:ro" \
	"$IMAGE" -c fsync=off >/dev/null
ready=0
for _ in $(seq 1 "${WELL_TEST_READY_SECS:-300}"); do
	if "${DOCKER[@]}" exec "$N" pg_isready -h 127.0.0.1 -U unheaded -q 2>/dev/null; then ready=1; break; fi
	sleep 1
done
((ready)) || { "${DOCKER[@]}" logs "$N" 2>&1 | tail -20; echo "postgres did not become ready"; exit 1; }
PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"

export WELL_TEST_CHAIN_ADDER="host=127.0.0.1 port=$PORT user=audit_writer password=$APW dbname=unheaded_ops sslmode=disable"
export WELL_TEST_CHAIN_READER="host=127.0.0.1 port=$PORT user=audit_verifier password=$VPW dbname=unheaded_ops sslmode=disable"
cd "$R"
out="$(go test -count=1 -tags wellint -run '^TestWell_' -v ./pkg/auditstream/tap 2>&1)" && rc=0 || rc=$?
grep -v '^=== ' <<<"$out" || true
if ((rc == 0)) && grep -q '^--- PASS: TestWell_' <<<"$out" && ! grep -q -- '--- SKIP' <<<"$out"; then
	echo "[PASS] audit stream: every row of audit_events once, in order, whole"
else
	echo "[FAIL] audit stream: the tap of audit_events"
	exit 1
fi
