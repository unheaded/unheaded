#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# ci-annotate.sh CMD [ARG...]: run CMD, show its output as it comes, and exit
# as it does. When it fails on a GitHub runner, the end of its output is also
# an error annotation, which can be read without a login (lib/annotate.sh).
# It has no verdict of its own.
#
# A workflow job names it as the shell of its steps, so their bodies stay plain
# commands: shell: bash ./scripts/ci-annotate.sh bash -e {0}
# The title is then the body's first command.
set -uo pipefail
[[ $# -gt 0 ]] || { echo "usage: $0 CMD [ARG...]" >&2; exit 2; }
# shellcheck source=scripts/lib/annotate.sh
source "$(dirname "$0")/lib/annotate.sh"
out="$(mktemp)" || exit 2
trap 'rm -f "$out"' EXIT
"$@" 2>&1 | tee "$out"
rc=${PIPESTATUS[0]}
if [[ $rc -ne 0 ]]; then
    title="$1"
    if [[ $# -gt 1 && -f "${!#}" ]]; then
        title="$(grep -m1 -vE '^[[:space:]]*(#|$)' "${!#}" | cut -c1-100)"
    fi
    annotate "$title (exit $rc)" "$out"
fi
exit "$rc"
