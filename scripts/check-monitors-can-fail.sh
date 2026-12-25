#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-monitors-can-fail.sh: a monitor that cannot fail is no monitor
# (ADR-116 R4). check-gates-can-fail.sh holds the gates to that; this holds
# the monitors: every alert and every evaluator of the registry of expected
# signals has a test in which it speaks.
#
# The check itself is scripts/check-monitors-can-fail.py, which says what it
# asks: it reads the rule files and the promtool tests as YAML, because an
# alert counts as provoked only by a case that expects it to fire, and text
# cannot tell that from a comment or an empty list.
# scripts/test-check-monitors-can-fail.sh holds the check to that.
#
#   MONITORS_RULES_DIR   check this one rules directory only
#   MONITORS_ROOT        the tree to check (default: this repository)
#
# Exit 0 every monitor can fail, 1 one cannot, 2 the check itself could not run.
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
if ! python3 -c 'import yaml' 2>/dev/null; then
    echo "[FAIL] python3 with PyYAML is required; this gate does not pass by skipping." >&2
    exit 2
fi
exec python3 "${here}/check-monitors-can-fail.py"
