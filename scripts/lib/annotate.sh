#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# annotate TITLE FILE: on a GitHub runner, the end of FILE as an error
# annotation. A job's log needs a login; its annotations do not, and a step
# that only says "exit code 1" there tells a reader nothing. Elsewhere this
# prints nothing. The runner masks the secrets it knows in annotations as in
# the log; no other secret may be in FILE, as none may be in the log.
#
# The lines that name a failure come first, wherever they stand, then the last
# lines: a test runner prints the reason long before its summary.
annotate() {
    [[ "${GITHUB_ACTIONS:-}" == true ]] || return 0
    local title="$1" text
    text="$(
        sed 's/\x1b\[[0-9;]*[A-Za-z]//g' "$2" | tr -d '\r' | cut -c1-400 >"$2.plain"
        grep -aE '^[[:space:]]*(\[?FAIL(ED)?\]?|ERROR|E  |>> Issue|panic:|--- FAIL)' "$2.plain" | head -n 40 | head -c 6000
        echo "-- the last lines:"
        tail -n 40 "$2.plain" | tail -c 6000
        rm -f "$2.plain"
    )"
    text="${text//'%'/%25}"
    title="${title//'%'/%25}" title="${title//:/%3A}" title="${title//,/%2C}"
    printf '::error title=%s::%s\n' "${title//$'\n'/ }" "${text//$'\n'/%0A}"
}
