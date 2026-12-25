#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# ADR-116 gate: every unit, timer, container, scrape job, scheduled workflow,
# generated document, page, listener, backup and scheduler job in the tree has
# a row in config/monitoring/expectations.yaml, no row names something that is
# not there, and the file validates (known fields only, a window, what the
# absence means, a reason on every waiver). The tests in pkg/expectations are
# the gate; this wrapper gives CI and the meta-gate
# (scripts/check-gates-can-fail.sh) one exit code.
#
#   ./scripts/check-expectations.sh
#
# Env overrides (used by provocations, not by CI; lists separated by colons):
#   EXPECTATIONS_FILE, EXPECTATIONS_UNITS_DIR, EXPECTATIONS_COMPOSE,
#   EXPECTATIONS_SCRAPE, EXPECTATIONS_WORKFLOWS, EXPECTATIONS_SCRIPTS,
#   EXPECTATIONS_CMD, EXPECTATIONS_SCHEDULES
# A relative path is read from pkg/expectations, where go test runs: give
# absolute ones.
set -euo pipefail
cd "$(dirname "$0")/.."
out=""
rc=0
out="$(go test ./pkg/expectations/ -count=1 -v 2>&1)" || rc=$?
# A rename or a build tag must not turn the gate into a pass that ran nothing.
if [[ $rc -eq 0 ]] && ! grep -q '^--- PASS: TestCoverage ' <<<"$out"; then
    echo "check-expectations: FAIL: TestCoverage did not run" >&2
    exit 1
fi
if [[ $rc -ne 0 ]]; then
    echo "check-expectations: FAIL" >&2
    grep -vE '^(=== |ok|PASS|FAIL|[[:space:]]*--- PASS)' <<<"$out" | sed 's/^/  /' >&2
    exit 1
fi
echo "check-expectations: OK (config/monitoring/expectations.yaml and the tree agree)"
