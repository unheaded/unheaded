#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-planned-stop.sh: planned-stop.sh against a temp directory, no sudo
# (ADR-147 decision 4, S-SEE-AND-SURVIVE Phase 8).
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/planned-stop.sh"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
export PLANNED_STOP_DIR="$T" PLANNED_STOP_SUDO=
F="$T/planned_stop.prom"
# The limit of these tests is their own, whatever the repository's registry says.
export PLANNED_STOP_REGISTRY="$T/registry.yaml"
unset PLANNED_STOP_MAX
printf 'defaults:\n  planned_stop_max: 30d     # a comment: 90d\n' >"$PLANNED_STOP_REGISTRY"
pass=0
fail=0
check() { # check <name> <command...>
    local name="$1"; shift
    if "$@"; then echo "[PASS] $name"; pass=$((pass + 1)); else echo "[FAIL] $name"; fail=$((fail + 1)); fi
}
samples() { grep -c '^unheaded_planned_stop_until_timestamp_seconds' "$F" || true; }
value() { awk -v s="{scope=\"$1\"}" 'index($1, s) { print $2 }' "$F"; }
near() { # near <value> <expected> : within 5 s
    local v="$1" e="$2"
    [[ -n "$v" ]] && (( v >= e - 5 && v <= e + 5 ))
}

bash "$SCRIPT" all 30m >/dev/null
check "1 all 30m" near "$(value all)" "$(( $(date +%s) + 1800 ))"
bash "$SCRIPT" wotan 1h >/dev/null
check "2 a second scope: two sample lines" test "$(samples)" -eq 2
bash "$SCRIPT" all 15m >/dev/null
check "3 the all line is replaced" bash -c "[[ $(samples) -eq 2 ]]"
check "3 its new value is now+900" near "$(value all)" "$(( $(date +%s) + 900 ))"
bash "$SCRIPT" --end wotan >/dev/null
check "4 --end wotan leaves one line" test "$(samples)" -eq 1

# 5. A mark already past is dropped on the next write.
printf 'unheaded_planned_stop_until_timestamp_seconds{scope="old"} 1000\n' >>"$F"
bash "$SCRIPT" kanban 10m >/dev/null
check "5 a past mark is dropped" bash -c "! grep -q 'scope=\"old\"' '$F' && [[ $(samples) -eq 2 ]]"

# 6. Bad input exits 2 and changes nothing.
cp "$F" "$T/before"
st=0; bash "$SCRIPT" 'Bad Scope' 10m >/dev/null 2>&1 || st=$?
check "6 a bad scope exits 2" test "$st" -eq 2
st=0; bash "$SCRIPT" all 31d >/dev/null 2>&1 || st=$?
check "6 over 30d exits 2" test "$st" -eq 2
st=0; bash "$SCRIPT" all 10x >/dev/null 2>&1 || st=$?
check "6 a bad duration exits 2" test "$st" -eq 2
check "6 the file is unchanged" cmp -s "$F" "$T/before"

check "7 --list prints the scope and a UTC time" bash -c "bash '$SCRIPT' --list | grep -qE '^all [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\$'"

# 8. Every line passes huginn's filter (cmd/huginn/textfile.go:
# textfileSample, textfileComment); the only comments are HELP and TYPE.
sample='^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{[^{}]*\})?[ 	]+([-+]?([0-9]*\.?[0-9]+([eE][-+]?[0-9]+)?|Inf|NaN))$'
comment='^# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?$'
lines_ok() {
    local l
    while IFS= read -r l; do
        [[ "$l" =~ $sample || "$l" =~ $comment ]] || { echo "  bad line: $l"; return 1; }
    done <"$F"
}
check "8 every line is one huginn forwards" lines_ok
check "8 no file is left beside it" bash -c "[[ \"\$(ls -A '$T' | grep -v -x -e planned_stop.prom -e before -e registry.yaml)\" == '' ]]"

# What another account put in the file's place holds no mark: copied, a forged
# one would become root's own.
forged='unheaded_planned_stop_until_timestamp_seconds{scope="all"} 4000000000'
cp "$F" "$T/before"
rm -f "$F"; echo "$forged" >"$T/forged"; ln -s forged "$F"
check "8a a link's marks do not count" bash -c "[[ -z \"\$(bash '$SCRIPT' --list 2>/dev/null)\" ]]"
rm -f "$F" "$T/forged"; mkfifo "$F"
check "8b a pipe does not hold it, and is replaced" bash -c "timeout 20 bash '$SCRIPT' wotan 10m >/dev/null 2>&1 && [[ -f '$F' && ! -p '$F' ]]"
echo "$forged" >"$F"
check "8c another account's marks do not count" bash -c "[[ -z \"\$(PLANNED_STOP_SUDO='sudo -n' bash '$SCRIPT' --list 2>/dev/null)\" ]]"
check "8c and that is said" bash -c "PLANNED_STOP_SUDO='sudo -n' bash '$SCRIPT' --list 2>&1 >/dev/null | grep -q 'do not count'"
check "8d the writer's own do" bash -c "[[ \"\$(bash '$SCRIPT' --list)\" == 'all 2096-10-02T07:06:40Z' ]]"
cp "$T/before" "$F"

bash "$SCRIPT" --end >/dev/null
check "9 --end with no scope empties the marks" bash -c "[[ $(samples) -eq 0 ]] && [[ \$(grep -c '^# ' '$F') -eq 2 ]] && [[ \$(wc -l <'$F') -eq 2 ]]"

# 10. kingdom-shutdown.sh runs on every reboot (kingdom-shutdown.service,
# ExecStop) while kingdom-startup.service may not run at boot, so its "all"
# mark must end on its own within hours, not 30 days: a stale "all" mark mutes
# ContainerStopped and reads every SLO good (review 2026-11-15, REV-2). Read
# from the script, never run: it stops the stack.
SHUTDOWN="$(cd "$(dirname "$0")/.." && pwd)/kingdom-shutdown.sh"
default="$(sed -n 's/^PLANNED_FOR="${KINGDOM_PLANNED_FOR:-\([0-9][0-9]*[mh]\)}"$/\1/p' "$SHUTDOWN")"
hours_ok() { # the default is minutes or hours, at most 12h
    local d="$1"
    case "$d" in
    *m) (( ${d%m} > 0 && ${d%m} <= 720 )) ;;
    *h) (( ${d%h} > 0 && ${d%h} <= 12 )) ;;
    *) return 1 ;;
    esac
}
check "10 kingdom-shutdown's mark defaults to hours ('${default}')" hours_ok "$default"
check "10 kingdom-shutdown marks for PLANNED_FOR, no fixed 30d" bash -c "grep -q 'planned-stop.sh\" all \"\${PLANNED_FOR}\"' '$SHUTDOWN' && ! grep -q 'planned-stop.sh\" all 30d' '$SHUTDOWN'"
check "10 kingdom-shutdown --planned refuses a bad duration" bash -c "! bash '$SHUTDOWN' --planned 99x --help >/dev/null 2>&1 && ! bash '$SHUTDOWN' --planned 31d --help >/dev/null 2>&1"
check "10 kingdom-shutdown --help names --planned" bash -c "bash '$SHUTDOWN' --help | grep -q -- '--planned'"

# 11. A dry run changes nothing on the host: neither script calls a helper of
# this directory but through run(), which only prints it. Without it a
# rehearsal silenced the live Alertmanager for six hours (2026-12-26). Read
# from the scripts, never run. (--check writes nothing.)
STARTUP="$(dirname "$SHUTDOWN")/kingdom-startup.sh"
for f in "$STARTUP" "$SHUTDOWN"; do
    check "11 $(basename "$f") calls its monitoring helpers through run" bash -c "[[ \$(grep -E '^[^#]*/monitoring/(maintenance|planned-stop)\.sh\" ' '$f' | grep -cv -- ' --check ') -eq 2 ]] && ! grep -E '^[^#]*/monitoring/(maintenance|planned-stop)\.sh\" ' '$f' | grep -v -- ' --check ' | grep -qv '^run '"
done

# 12. The longest mark is a setting: the registry's, an override, or 30d.
max_is() { # <want> [VAR=value...]
    local want="$1"; shift
    [[ "$(env "$@" bash "$SCRIPT" --max 2>/dev/null)" == "$want" ]]
}
refuses() { # [VAR=value...]: --max and a mark exit 2, and nothing is written
    local st=0 st2=0
    rm -f "$F"
    env "$@" bash "$SCRIPT" --max >/dev/null 2>&1 || st=$?
    env "$@" bash "$SCRIPT" all 1m >/dev/null 2>&1 || st2=$?
    [[ "$st" -eq 2 && "$st2" -eq 2 && ! -e "$F" ]]
}
R="$T/other.yaml"
reg() { printf 'defaults:\n%b' "$1" >"$R"; }
O="PLANNED_STOP_REGISTRY=$R"
check "12 the registry's value" max_is 30d
reg '  planned_stop_max: "45d"\n'
check "12 another value, quoted" max_is 45d "$O"
env "$O" bash "$SCRIPT" all 45d >/dev/null
check "12 a mark as long as that is written" near "$(value all)" "$(($(date +%s) + 45 * 86400))"
st=0; env "$O" bash "$SCRIPT" all 46d >/dev/null 2>&1 || st=$?
check "12 a longer one is not" test "$st" -eq 2
check "12 the environment wins" max_is 2h "$O" PLANNED_STOP_MAX=2h
check "12 kingdom-shutdown takes the same limit" bash -c "env '$O' bash '$SHUTDOWN' --planned 45d --help >/dev/null 2>&1 && ! env '$O' bash '$SHUTDOWN' --planned 46d --help >/dev/null 2>&1"
reg '  gap_max_age: 60d\n  # planned_stop_max: 60d\n'
check "12 a registry without the key: 30d" max_is 30d "$O"
for v in '' 0d 91d 30 30s -1d abc 1d12h 99999999999999999999d '~' '30d\n  planned_stop_max: 40d'; do
    reg "  planned_stop_max: $v\n"
    check "12 refused: '$v'" refuses "$O"
done
printf 'defaults: {planned_stop_max: 40d}\n' >"$R"
check "12 refused: not on a line of its own" refuses "$O"
check "12 refused: a registry that is not there" refuses "PLANNED_STOP_REGISTRY=$T/none.yaml"
check "12 refused: a registry that cannot be read (a directory)" refuses "PLANNED_STOP_REGISTRY=$T"
check "12 refused: a bad override" refuses PLANNED_STOP_MAX=soon
st=0; PLANNED_STOP_MAX=soon bash "$SCRIPT" --end >/dev/null 2>&1 || st=$?
check "12 a mark can be ended all the same" test "$st" -eq 0

# 13. Where it looks: beside itself in a repository, then /etc/unheaded (here a
# directory of the test), then 30d.
mkdir -p "$T/repo/scripts/monitoring" "$T/repo/config/monitoring" "$T/etc"
sed "s#/etc/unheaded/expectations.yaml;#$T/etc/expectations.yaml;#" "$SCRIPT" >"$T/repo/scripts/monitoring/planned-stop.sh"
found_max() { env -u PLANNED_STOP_REGISTRY bash "$T/repo/scripts/monitoring/planned-stop.sh" --max; }
check "13 neither file: 30d" test "$(found_max)" = 30d
printf 'defaults:\n  planned_stop_max: 20d\n' >"$T/etc/expectations.yaml"
check "13 the installed one" test "$(found_max)" = 20d
printf 'defaults:\n  planned_stop_max: 10d\n' >"$T/repo/config/monitoring/expectations.yaml"
check "13 the repository's own first" test "$(found_max)" = 10d

# 14. maintenance.sh --planned asks before it silences anything (the address
# answers nobody).
out="$(PLANNED_STOP_MAX=1h AM_URL=http://127.0.0.1:1 bash "$(dirname "$SCRIPT")/maintenance.sh" --planned 2h test 2>&1 || true)"
check "14 maintenance --planned refuses first" grep -q 'nothing silenced' <<<"$out"

# 15. The durations and a half-made silence, against a curl on PATH that asks
# nobody: it writes down what it was sent, and refuses from FAKE_POSTS on.
mkdir "$T/bin"
cat >"$T/bin/curl" <<FAKE
#!/usr/bin/env bash
printf '%s\n' "\${!#}" >>"$T/posts"
[[ "\$(wc -l <"$T/posts")" -le "\${FAKE_POSTS:-9}" ]] || exit 22
echo '{"silenceID": "id-1"}'
FAKE
chmod +x "$T/bin/curl"
maintain() { : >"$T/posts"; PATH="$T/bin:$PATH" AM_URL=http://127.0.0.1:1 bash "$(dirname "$SCRIPT")/maintenance.sh" "$@" >"$T/log" 2>&1; }
page_minutes() { python3 -c '
import datetime, json, sys
s = json.loads(open(sys.argv[1]).readline())
f = datetime.datetime.fromisoformat
print(round((f(s["endsAt"]) - f(s["startsAt"])).total_seconds() / 60))' "$T/posts"; }
st=0; maintain 030m test || st=$?
check "15 030m is 30 minutes and the tail, not 24" bash -c "[[ $st == 0 && '$(page_minutes)' == 60 ]]"
st=0; maintain 9223372036854775807h test || st=$?
check "15 a duration past any number is refused, nothing is sent" bash -c "[[ $st == 1 && ! -s '$T/posts' ]]"
st=0; FAKE_POSTS=1 maintain 30m test || st=$?
check "15 tickets that are not silenced after pages were: exit 1, and said" bash -c "[[ $st == 1 ]] && grep -q 'pages are silenced (id-1), tickets are not' '$T/log'"

# 16. Marks that cannot be read are not written over, and nothing is left.
if [[ "$(id -u)" -ne 0 ]]; then
    bash "$SCRIPT" wotan 1h >/dev/null
    cp "$F" "$T/before"
    chmod 000 "$F"
    st=0; bash "$SCRIPT" all 5m >/dev/null 2>&1 || st=$?
    st2=0; bash "$SCRIPT" --end all >/dev/null 2>&1 || st2=$?
    chmod 644 "$F"
    check "16 a file that cannot be read: exit 2, and it stays" bash -c "[[ $st == 2 && $st2 == 2 ]] && cmp -s '$F' '$T/before'"
fi
mkdir "$T/tmp"
st=0; TMPDIR="$T/tmp" PLANNED_STOP_DIR="$T/none" bash "$SCRIPT" all 5m >/dev/null 2>&1 || st=$?
check "16 a directory that is not there: exit 1, no file left in TMPDIR" bash -c "[[ $st == 1 && -z \"\$(ls -A '$T/tmp')\" ]]"

echo "planned-stop: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
