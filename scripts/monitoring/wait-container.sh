#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# wait-container.sh: wait until a container is up and, where it has a health
# check, done starting. "unhealthy" ends the wait: the container is there and
# its check fails, so the job behind it runs, fails and is named at once. unheaded-wait-container@NAME.service runs it, and the timers'
# services that need that container are ordered after it: west does not start
# the stack at boot (ADR-150, answer 15), and a timer that catches up at boot
# ran before its store was there, failed, and lost its day.
#
# Usage: wait-container.sh NAME
#   WAIT_CONTAINER_EVERY  seconds between two looks (default 5)
#   WAIT_CONTAINER_MAX    seconds to wait at most (default 72000, 20 hours: under
#                         a day, so that the next daily slot is its own run)
# Exit: 0 it is up, healthy or not; 1 it was not in time; 2 usage. Docker that does not answer
# (the daemon takes minutes at a boot) counts as not up yet. It only reads.
set -euo pipefail

name="${1:-}"
every="${WAIT_CONTAINER_EVERY:-5}"
max="${WAIT_CONTAINER_MAX:-72000}"
[[ $# -eq 1 && "$name" =~ ^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$ ]] || { echo "usage: wait-container.sh NAME" >&2; exit 2; }
[[ "$every" =~ ^[1-9][0-9]{0,3}$ ]] || { echo "wait-container: WAIT_CONTAINER_EVERY='$every': want 1 to 9999 seconds" >&2; exit 2; }
[[ "$max" =~ ^[1-9][0-9]{0,5}$ ]] || { echo "wait-container: WAIT_CONTAINER_MAX='$max': want 1 to 999999 seconds" >&2; exit 2; }

SECONDS=0
said=""
while :; do
    state="$(timeout 10 docker inspect --type container \
        --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$name" 2>/dev/null)" || state="absent"
    case "$state" in
        healthy | running)
            [[ -z "$said" ]] || echo "wait-container: $name is $state after ${SECONDS}s"
            exit 0
            ;;
        unhealthy)
            echo "wait-container: $name is unhealthy after ${SECONDS}s: it is up, and what needs it can say what is wrong"
            exit 0
            ;;
    esac
    if ((SECONDS + every > max)); then
        echo "wait-container: $name is $state after ${SECONDS}s, the limit is ${max}s" >&2
        exit 1
    fi
    [[ -n "$said" ]] || { echo "wait-container: $name is $state, waiting"; said=1; }
    sleep "$every"
done
