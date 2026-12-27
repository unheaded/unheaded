#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Runs pkg/database's TestIntegrationHealthBridge (the health bridge with its
# heartbeat gate, ADR-147 Phase 14) as ops_writer against a throwaway
# PostgreSQL server bootstrapped by db/init.sh from the manifest, never the
# real Well. The same throwaway setup as scripts/well/test-api-keys.sh.
#
#   scripts/well/test-health-bridge.sh [image]   # default postgres:16.15-alpine
#
# Needs docker (sudo if not in the group). Not run before the S-WASTE-OUT
# E-GATE (it starts a container); its Step 321 runs it.
set -euo pipefail

IMAGE="${1:-postgres:16.15-alpine}"
R="$(cd "$(dirname "$0")/../.." && pwd)"
# shellcheck source=scripts/well/lib/throwaway.sh
source "$R/scripts/well/lib/throwaway.sh"
well_server qa-health-bridge 120
OPW="ops-$RANDOM$RANDOM"

well_tree
well_start
well_wait

# The password exists only inside this throwaway container.
"${DOCKER[@]}" exec -i "$N" psql -X -q -At -v ON_ERROR_STOP=1 -U unheaded -d postgres \
	-c "ALTER ROLE ops_writer PASSWORD '$OPW'" >/dev/null

export WELL_TEST_OPS_DSN="postgres://ops_writer:$OPW@127.0.0.1:$PORT/unheaded_ops?sslmode=disable"
if (cd "$R" && go test -count=1 -run TestIntegrationHealthBridge -v ./pkg/database >"$TMP/go.out" 2>&1) &&
	grep -q '^--- PASS: TestIntegrationHealthBridge' "$TMP/go.out"; then
	echo "[PASS] TestIntegrationHealthBridge against a throwaway server"
else
	echo "[FAIL] TestIntegrationHealthBridge"
	tail -25 "$TMP/go.out" | sed 's/^/    /'
	exit 1
fi
