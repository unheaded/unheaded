#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-wait-container.sh: wait-container.sh against a fake docker on PATH, and
# the units that must be ordered after it. Touches no Docker daemon and no unit;
# runs as any user.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/monitoring/wait-container.sh"
UNITS="$REPO_ROOT/deploy/systemd"

T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir "$T/bin"
pass=0
fail=0
ok() { echo "[PASS] $1"; pass=$((pass + 1)); }
no() { echo "[FAIL] $1"; fail=$((fail + 1)); }
same() { if [[ "$2" == "$3" ]]; then ok "$1"; else no "$1: '$2', want '$3'"; fi; } # same <name> <got> <want>

# The fake says the next line of $T/says at each look, the last one for ever;
# "-" is a docker that fails. It checks that it is only asked to inspect.
cat >"$T/bin/docker" <<FAKE
#!/usr/bin/env bash
[[ "\$1" == inspect ]] || { echo "\$*" >> "$T/wrong"; exit 1; }
echo x >> "$T/looks"
n=\$(wc -l < "$T/looks"); last=\$(wc -l < "$T/says")
line="\$(sed -n "\$((n < last ? n : last))p" "$T/says")"
[[ "\$line" != - ]] || exit 1
echo "\$line"
FAKE
chmod +x "$T/bin/docker"

run() { # run <expected exit> <expected looks, or ""> <text or ""> <name> <says...>
    local want="$1" looks="$2" text="$3" what="$4" rc=0 out
    shift 4
    printf '%s\n' "$@" >"$T/says"
    : >"$T/looks"
    out="$(PATH="$T/bin:$PATH" WAIT_CONTAINER_EVERY=1 WAIT_CONTAINER_MAX="${MAX:-4}" "$SCRIPT" unheaded-postgres 2>&1)" || rc=$?
    local n
    n="$(wc -l <"$T/looks")"
    if [[ "$rc" == "$want" && ( -z "$looks" || "$n" == "$looks" ) && "$out" == *"$text"* ]]; then
        ok "$what"
    else
        no "$what: exit $rc after $n looks, want $want after ${looks:-any}: $out"
    fi
}
run 0 1 "" "healthy at the first look, nothing said" healthy
same "no line for a container that is there" "$(PATH="$T/bin:$PATH" "$SCRIPT" unheaded-postgres 2>&1)" ""
run 0 3 "is healthy after" "no daemon, then starting, then healthy" - starting healthy
run 0 2 "is running" "a container with no health check: running is enough" created running
run 0 1 "is unhealthy" "unhealthy is up and says why: the job runs at once and fails aloud" unhealthy
run 0 2 "is unhealthy" "starting is waited for, whatever it ends in" starting unhealthy
run 1 "" "is starting after" "one that is starting to the end is a failure" starting
run 1 "" "is absent after" "a container that never comes is a failure" -
run 1 "" "is exited after" "a stopped one is not up" exited

for bad in "" "-x" "a b" "x;y"; do
    rc=0
    PATH="$T/bin:$PATH" "$SCRIPT" "$bad" >/dev/null 2>&1 || rc=$?
    same "name '$bad' refused" "$rc" 2
done
for s in WAIT_CONTAINER_EVERY=0 WAIT_CONTAINER_MAX=soon WAIT_CONTAINER_EVERY=1s; do
    rc=0
    env PATH="$T/bin:$PATH" "$s" "$SCRIPT" unheaded-postgres >/dev/null 2>&1 || rc=$?
    same "$s refused" "$rc" 2
done
same "docker is only asked to inspect" "$(cat "$T/wrong" 2>/dev/null || true)" ""

# Who waits for what. Both lines are needed: Wants= starts the wait, After=
# holds the job until it has ended. Never Requires=: past the limit the job
# runs, fails and is named by UnitFailed.
while read -r unit container; do
    f="$UNITS/$unit.service"
    w="unheaded-wait-container@$container.service"
    if grep -qx "Wants=$w" "$f" && grep -qx "After=$w" "$f" && ! grep -q "Requires=.*wait-container" "$f"; then
        ok "$unit waits for $container"
    else
        no "$unit does not wait for $container (Wants= and After= $w)"
    fi
done <<'WHO'
unheaded-well-backup unheaded-postgres
unheaded-zhen-backup unheaded-postgres
unheaded-well-retention unheaded-postgres
unheaded-clickhouse-backup unheaded-clickhouse
unheaded-victoria-backup unheaded-victoria
unheaded-ioc-audit unheaded-victoria
unheaded-crypto-reconcile unheaded-victoria
unheaded-health-sweep unheaded-dashboard
WHO

# The two services that wait inside: without the line the wait is off, and they
# fail every ten seconds until somebody starts the stack.
for unit in unheaded-tyrin zhen-agentd; do
    same "$unit waits for the Well at its start" "$(grep -cx 'Environment=WELL_START_WAIT=[1-9][0-9]*h' "$UNITS/$unit.service" || true)" 1
done

echo "wait-container: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
