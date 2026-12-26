#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-findings-register.sh: compliance/findings/register.yaml still holds
# against the catalog it is triage for. It writes nothing.
#
# The register is kept by hand: no command makes it anew, and a new control
# owes it no line. What it is made from is the catalog's evidence sources that
# its entries name. So this loads it exactly as `compliance-evidence findings`
# does (cmd/compliance-evidence, crosswalk.LoadRegister): an entry whose
# source the catalog no longer declares, a duplicate, an acceptance past its
# ninety days of form, a severity or class that is none, fails. That is the
# register judged by what it holds, whatever the date of anybody's commit;
# scripts/check-artifact-freshness.sh runs it as the register's `compare:`.
#
# Exit 0 it holds, 1 it does not (the loader's own words on stderr), 2 it
# could not run. Needs go.
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT" || exit 2
[ "$#" -eq 0 ] || { echo "usage: $0" >&2; exit 2; }
command -v go >/dev/null || { echo "check-findings-register: go not found; this check does not pass by skipping" >&2; exit 2; }
work="$(mktemp -d)" || exit 2
trap 'rm -rf "$work"' EXIT
# Built once and run: `go run` answers 1 for a program that does not build too.
if ! go build -o "$work/compliance-evidence" ./cmd/compliance-evidence >"$work/out" 2>&1; then
	cat "$work/out" >&2
	echo "check-findings-register: cmd/compliance-evidence does not build: nothing was judged" >&2
	exit 2
fi
# The evidence file is not this check's: with none, every source is "never
# observed", and the register is loaded all the same.
if "$work/compliance-evidence" findings -repo-dir "$ROOT" -evidence "$work/no-evidence" >"$work/out" 2>&1; then
	echo "check-findings-register: compliance/findings/register.yaml holds against the catalog"
	exit 0
fi
cat "$work/out" >&2
echo "check-findings-register: the register does not load against compliance/catalog/controls.yaml" >&2
exit 1
