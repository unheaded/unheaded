#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-host-state-textfile.sh: host-state-textfile.sh against fake docker and
# systemctl on PATH (ADR-147, S-SEE-AND-SURVIVE Phase 5). Touches no Docker
# daemon and no unit; runs as any user.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/monitoring/host-state-textfile.sh"
command -v jq >/dev/null || { echo "[FAIL] jq is required" >&2; exit 2; }

T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin" "$T/out"
pass=0
fail=0
check() { # check <name> <command...>
    local name="$1"; shift
    if "$@"; then echo "[PASS] $name"; pass=$((pass + 1)); else echo "[FAIL] $name"; fail=$((fail + 1)); fi
}

H64=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
cat >"$T/inspect.json" <<JSON
[
 {"Id":"a$H64","Name":"/unheaded-wotan","State":{"Running":true,"ExitCode":0,"OOMKilled":false,"StartedAt":"2026-11-15T02:00:35.123456789Z","Health":{"Status":"healthy"}},
  "Config":{"Labels":{"com.docker.compose.project":"unheaded-dev","com.docker.compose.service":"wotan"}}},
 {"Id":"b$H64","Name":"/unheaded-postgres","State":{"Running":false,"ExitCode":137,"OOMKilled":true,"StartedAt":"2026-11-14T00:00:00Z"},
  "Config":{"Labels":{"com.docker.compose.project":"unheaded-dev","com.docker.compose.service":"postgres"}}},
 {"Id":"c$H64","Name":"/unheaded-volume-init","State":{"Running":false,"ExitCode":0,"OOMKilled":false,"StartedAt":"2026-11-14T00:00:00Z"},
  "Config":{"Labels":{"com.docker.compose.project":"unheaded-dev","com.docker.compose.service":"volume-init"}}},
 {"Id":"d$H64","Name":"/netbox-docker-redis-1","State":{"Running":false,"ExitCode":0,"OOMKilled":false,"StartedAt":"2026-04-01T00:00:00Z"},
  "Config":{"Labels":{"com.docker.compose.project":"netbox-docker","com.docker.compose.service":"redis"}}},
 {"Id":"e$H64","Name":"/unheaded-\"odd\"","State":{"Running":true,"ExitCode":0,"OOMKilled":false,"StartedAt":"2026-11-15T00:00:00Z"},
  "Config":{"Labels":{"com.docker.compose.project":"unheaded-dev","com.docker.compose.service":"odd"}}},
 {"Id":"f$H64","Name":"/unheaded-prometheus","RestartCount":41,"State":{"Status":"restarting","Running":true,"Restarting":true,"ExitCode":2,"OOMKilled":false,"StartedAt":"2026-12-25T05:00:00Z"},
  "Config":{"Labels":{"com.docker.compose.project":"monitoring","com.docker.compose.service":"prometheus"}}},
 {"Id":"g$H64","Name":"/unheaded-grafana","RestartCount":2,"State":{"Status":"running","Running":true,"ExitCode":0,"OOMKilled":false,"StartedAt":"2026-12-25T05:00:00Z"},
  "Config":{"Labels":{"com.docker.compose.project":"monitoring","com.docker.compose.service":"grafana"}}},
 {"Id":"h$H64","Name":"/unheaded-vector","State":{"Status":"Up 3 hours\"} 1","Running":true,"ExitCode":0,"OOMKilled":false,"StartedAt":"2026-12-25T05:00:00Z"},
  "Config":{"Labels":{"com.docker.compose.project":"monitoring","com.docker.compose.service":"vector"}}}
]
JSON
cat >"$T/show.txt" <<'SHOW'
Id=unheaded-kev-poller.service
Type=simple
LoadState=loaded
ActiveState=active
NRestarts=0

Id=unheaded-wiki-server.service
Type=simple
LoadState=loaded
ActiveState=failed
NRestarts=15

Id=unheaded-well-backup.service
Type=oneshot
LoadState=loaded
ActiveState=inactive
NRestarts=0

Id=nginx.service
Type=
LoadState=not-found
ActiveState=inactive
NRestarts=0

Id=unheaded-clickhouse-backup.service
Type=oneshot
LoadState=loaded
ActiveState=failed
NRestarts=0

Id=unheaded-vor-refresh.path
Type=
LoadState=loaded
ActiveState=failed
NRestarts=0

Id=unheaded-baseline.path
Type=
LoadState=loaded
ActiveState=active
NRestarts=0
SHOW
cat >"$T/bin/docker" <<FAKE
#!/usr/bin/env bash
[[ -n "\${FAKE_DOCKER_FAIL:-}" ]] && exit 1
case "\$1" in
  ps) printf '%s\n' a b c d e f g h; echo ps >>"$T/ps" ;;
  inspect)
    cat "$T/inspect.json"
    # A container was removed since the list, on the first FAKE_GONE looks.
    [[ "\$(wc -l <"$T/ps")" -gt "\${FAKE_GONE:-0}" ]] || exit 1 ;;
  *) exit 1 ;;
esac
FAKE
cat >"$T/bin/systemctl" <<FAKE
#!/usr/bin/env bash
[[ "\$1" == show ]] || exit 1
cat "$T/show.txt"
[[ -z "\${FAKE_SYSTEMD_FAIL:-}" ]] # half a list, then the failure
FAKE
chmod +x "$T/bin/docker" "$T/bin/systemctl"

run() { : >"$T/ps"; PATH="$T/bin:$PATH" bash "$SCRIPT" "$T/out"; }
F="$T/out/host_state.prom"
has() { grep -qxF "$1" "$F"; }
hasnt() { ! grep -qF "$1" "$F"; }

if ! run; then echo "[FAIL] host-state-textfile.sh exited non-zero"; exit 1; fi

check "1 running container with project and service" has 'unheaded_container_running{name="unheaded-wotan",project="unheaded-dev",service="wotan"} 1'
check "2 stopped, exit code, memory kill" bash -c "grep -qxF 'unheaded_container_running{name=\"unheaded-postgres\",project=\"unheaded-dev\",service=\"postgres\"} 0' '$F' &&
    grep -qxF 'unheaded_container_exit_code{name=\"unheaded-postgres\"} 137' '$F' && grep -qxF 'unheaded_container_oom_killed{name=\"unheaded-postgres\"} 1' '$F'"
check "3 health only where a healthcheck exists" bash -c "grep -qxF 'unheaded_container_healthy{name=\"unheaded-wotan\"} 1' '$F' && ! grep -qF 'unheaded_container_healthy{name=\"unheaded-postgres\"}' '$F'"
check "4 one-shots and unwatched projects skipped" bash -c "! grep -qF 'unheaded-volume-init' '$F' && ! grep -qF netbox '$F'"
check "5 a quote in a name is escaped" has 'unheaded_container_running{name="unheaded-\"odd\"",project="unheaded-dev",service="odd"} 1'
# A container that restarts in a loop: Docker's own boolean still says
# Running, its Status says restarting. It is not running, and the state Docker
# names and the count of restarts are written beside (ADR-116: the warden
# takes only "running" as present, and a count that rises as a finding).
check "14 restarting: not running, though Docker's boolean says so" has 'unheaded_container_running{name="unheaded-prometheus",project="monitoring",service="prometheus"} 0'
check "15 the state Docker names, and the restart count" bash -c "grep -qxF 'unheaded_container_state{name=\"unheaded-prometheus\",state=\"restarting\"} 1' '$F' &&
    grep -qxF 'unheaded_container_restart_count{name=\"unheaded-prometheus\"} 41' '$F' &&
    grep -qxF 'unheaded_container_state{name=\"unheaded-grafana\",state=\"running\"} 1' '$F' &&
    grep -qxF 'unheaded_container_restart_count{name=\"unheaded-grafana\"} 2' '$F' &&
    grep -qxF 'unheaded_container_state{name=\"unheaded-postgres\",state=\"exited\"} 1' '$F' &&
    grep -qxF 'unheaded_container_restart_count{name=\"unheaded-wotan\"} 0' '$F'"
check "16 a Docker that names no Status: the boolean decides" bash -c "grep -qxF 'unheaded_container_state{name=\"unheaded-wotan\",state=\"running\"} 1' '$F' &&
    grep -qxF 'unheaded_container_running{name=\"unheaded-wotan\",project=\"unheaded-dev\",service=\"wotan\"} 1' '$F'"
check "17 a state that is none of Docker's words is 'other', and not running" bash -c "grep -qxF 'unheaded_container_state{name=\"unheaded-vector\",state=\"other\"} 1' '$F' &&
    grep -qxF 'unheaded_container_running{name=\"unheaded-vector\",project=\"monitoring\",service=\"vector\"} 0' '$F' && ! grep -qF 'Up 3 hours' '$F'"
check "6 units: failed, restarts, active; not-found skipped" bash -c "grep -qxF 'unheaded_unit_failed{unit=\"unheaded-wiki-server.service\"} 1' '$F' &&
    grep -qxF 'unheaded_unit_restarts{unit=\"unheaded-wiki-server.service\"} 15' '$F' && grep -qxF 'unheaded_unit_active{unit=\"unheaded-kev-poller.service\"} 1' '$F' &&
    ! grep -qF nginx '$F'"
# A oneshot or a .path unit is inactive or waiting between runs: only its
# failed state is reported, so UnitFailed sees it and nothing reads a 0 active.
check "11 oneshot: only failed, 0 when it finished, 1 when it failed" bash -c "grep -qxF 'unheaded_unit_failed{unit=\"unheaded-well-backup.service\"} 0' '$F' &&
    grep -qxF 'unheaded_unit_failed{unit=\"unheaded-clickhouse-backup.service\"} 1' '$F' &&
    ! grep -qE 'unheaded_unit_(active|restarts)\{unit=\"unheaded-(well|clickhouse)-backup.service\"' '$F'"
check "12 path units: only failed, 1 when the start limit tripped" bash -c "grep -qxF 'unheaded_unit_failed{unit=\"unheaded-vor-refresh.path\"} 1' '$F' &&
    grep -qxF 'unheaded_unit_failed{unit=\"unheaded-baseline.path\"} 0' '$F' &&
    ! grep -qE 'unheaded_unit_(active|restarts)\{unit=\"[a-z-]+\.path\"' '$F'"
check "13 the default unit list names path units" grep -qF 'unheaded-*.path' "$SCRIPT"
check "7 last run and docker_ok" bash -c "grep -qE '^unheaded_host_state_last_run_timestamp_seconds [0-9]+$' '$F' && grep -qxF 'unheaded_host_state_docker_ok 1' '$F'"
# Every line must pass huginn's filter (cmd/huginn/textfile.go: textfileSample,
# textfileComment, textfileLabel), or huginn drops it.
sample='^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{[^{}]*\})?[ 	]+([-+]?([0-9]*\.?[0-9]+([eE][-+]?[0-9]+)?|Inf|NaN))$'
comment='^# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?$'
all_lines_ok() {
    local l
    while IFS= read -r l; do
        [[ -z "$l" ]] && continue
        [[ "$l" =~ $sample || "$l" =~ $comment ]] || { echo "  bad line: $l"; return 1; }
    done <"$F"
    [[ "$(wc -c <"$F")" -lt 65536 ]]
}
check "9 every line passes huginn's regex; under 64 KiB" all_lines_ok
check "10 atomic: nothing but host_state.prom left in the directory" bash -c "[[ \"\$(ls -A '$T/out')\" == host_state.prom ]]"
check "10 file mode 0644" bash -c "[[ \"\$(stat -c %a '$F')\" == 644 ]]"

FAKE_DOCKER_FAIL=1 run || true
check "8 docker down: units still written, docker_ok 0, no container lines" bash -c "grep -qxF 'unheaded_host_state_docker_ok 0' '$F' &&
    grep -qF 'unheaded_unit_failed{unit=\"unheaded-wiki-server.service\"} 1' '$F' && ! grep -q '^unheaded_container_' '$F'"

FAKE_GONE=2 run && st=0 || st=$?
check "18 a container removed during the look: asked again, nothing lost" bash -c "[[ $st == 0 ]] && grep -qxF 'unheaded_host_state_docker_ok 1' '$F' && grep -q '^unheaded_container_running{name=.unheaded-wotan' '$F'"
FAKE_GONE=99 run && st=0 || st=$?
check "18 but not for ever: docker_ok 0" bash -c "[[ $st == 0 && \$(wc -l <'$T/ps') == 3 ]] && grep -qxF 'unheaded_host_state_docker_ok 0' '$F'"

# No unit line and a fresh time would read as "no unit has failed".
sed -i 's/^\(unheaded_host_state_last_run_timestamp_seconds\) .*/\1 1700000000/' "$F"
FAKE_SYSTEMD_FAIL=1 run 2>"$T/err" && st=0 || st=$?
check "19 systemd down: exit 1, said, containers still written, the last run keeps its old time" bash -c "[[ $st == 1 ]] && grep -q 'systemctl does not answer' '$T/err' &&
    grep -q '^unheaded_container_running{name=.unheaded-wotan' '$F' && ! grep -q '^unheaded_unit_' '$F' && grep -qxF 'unheaded_host_state_last_run_timestamp_seconds 1700000000' '$F'"
# Others write in that directory: a pipe there must not hold root's run, and
# the time in a link's target is nobody's word.
rm "$F"; mkfifo "$F"
st=0; PATH="$T/bin:$PATH" FAKE_SYSTEMD_FAIL=1 timeout 20 bash "$SCRIPT" "$T/out" 2>/dev/null || st=$?
check "20 a pipe in its place does not hold it, and is replaced" bash -c "[[ $st == 1 && -f '$F' ]] && grep -qxF 'unheaded_host_state_last_run_timestamp_seconds 0' '$F'"
rm "$F"; echo 'unheaded_host_state_last_run_timestamp_seconds 4000000000' >"$T/forged"; ln -s "$T/forged" "$F"
FAKE_SYSTEMD_FAIL=1 run 2>/dev/null || true
check "20 nor is a link believed" has 'unheaded_host_state_last_run_timestamp_seconds 0'

rm "$F"
FAKE_SYSTEMD_FAIL=1 run 2>/dev/null || true
check "19 with no run before it: 0, which is stale at once" has 'unheaded_host_state_last_run_timestamp_seconds 0'

HOST_STATE_PROJECTS='bad;rm' run >/dev/null 2>&1 && st=0 || st=$?
check "a bad setting is refused with exit 2" test "$st" -eq 2

echo "host-state-textfile: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
