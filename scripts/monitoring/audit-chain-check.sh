#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# The runner platform-schedule.sh starts for the schedule audit-chain, in the
# place of run-runbook.py: one check of the Well's audit chain
# (wiki/Zhen-Audit.md). Exit 0 whole, 1 broken, 2 it could not look, which
# platform-schedule.sh leaves as
# unheaded_schedule_last_exit_code{schedule="audit-chain"}.
#
# Usage: audit-chain-check.sh <file of accepted breaks>
#   AUDIT_CHAIN_ANCHOR  what the last whole check saw
#                       (default /var/lib/unheaded-audit-chain/anchor)
#   AUDIT_CHAIN_CLI     the program (default /usr/local/bin/unheaded-cli)
# The Well's settings (WELL_HOST, ...) are the program's: `unheaded audit
# verify --help`.
set -uo pipefail
[ "$#" -eq 1 ] || { echo "usage: audit-chain-check.sh <file of accepted breaks>" >&2; exit 2; }
exec "${AUDIT_CHAIN_CLI:-/usr/local/bin/unheaded-cli}" audit verify \
    --accepted "$1" --anchor "${AUDIT_CHAIN_ANCHOR:-/var/lib/unheaded-audit-chain/anchor}" --write-anchor
