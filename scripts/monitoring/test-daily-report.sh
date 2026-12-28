#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-daily-report.sh: daily-report.sh with a warden built from this tree,
# against a bare repository in a temporary directory. ssh on PATH is a fake
# that runs the other side's command here, so nothing asks the network; the
# git is the real one behind a wrapper that writes down what it was given.
# Needs go, git, jq, python3 with PyYAML and OpenSSH's client tools; runs as
# any user.
#   DAILY_REPORT_SCRIPT   another copy of the script (a mutant, to see this fail)
#   DAILY_REPORT_TEST_WARDEN   a warden built already
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
SCRIPT="${DAILY_REPORT_SCRIPT:-$HERE/daily-report.sh}"
for c in go git jq python3 ssh ssh-keygen; do
	command -v "$c" >/dev/null || { echo "test-daily-report: $c is required" >&2; exit 2; }
done
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin" "$T/state" "$T/textfile" "$T/creds" "$T/tmp"
pass=0 fail=0
check() {
	local name="$1"; shift
	if "$@"; then echo "[PASS] $name"; pass=$((pass + 1)); else echo "[FAIL] $name"; fail=$((fail + 1)); fi
}
no() { ! "$@"; }

W="${DAILY_REPORT_TEST_WARDEN:-$T/warden}"
[[ -x "$W" ]] || (cd "$ROOT" && go build -o "$W" ./cmd/warden)
(cd "$ROOT" && go run ./cmd/unheaded-keygen -algo mldsa87 -dir "$T/keys" daily-report) >"$T/keygen.out" 2>&1 || { cat "$T/keygen.out" >&2; exit 2; }
PUB="$T/keys/daily-report.pub"
install -m 0400 "$T/keys/daily-report.key" "$T/creds/report-key"
ssh-keygen -q -t ed25519 -N '' -C '' -f "$T/creds/push-key"
rm "$T/creds/push-key.pub"
echo "git.example ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" >"$T/creds/known_hosts"

# What every program was given, its arguments and its whole environment.
REALGIT="$(command -v git)" REALSSH="$(command -v ssh)"
# shellcheck disable=SC2016  # the wrappers expand it, not this script
record='{ printf "argv:"; printf " <%s>" "$0" "$@"; echo; env; echo; }'
cat >"$T/bin/git" <<FAKE
#!/usr/bin/env bash
$record >>"$T/given"
exec "$REALGIT" "\$@"
FAKE
cat >"$T/bin/warden" <<FAKE
#!/usr/bin/env bash
$record >>"$T/given"
exec "$W" "\$@"
FAKE
cat >"$T/bin/ssh" <<FAKE
#!/usr/bin/env bash
$record >>"$T/given"
printf '%s\n' "\$@" >"$T/ssh-args"
echo call >>"$T/ssh-calls"
if [[ -e "$T/refuse" ]]; then
	printf 'remote: \033[31mdenied\033[0m by the other side\n' >&2
	exit 128
fi
[[ ! -e "$T/hang" ]] || exec sleep 20
if [[ -e "$T/race" && "\${!#}" == git-receive-pack* ]]; then
	# Somebody else pushes between the look and the push.
	"$REALGIT" --git-dir="$T/race.git" update-ref refs/heads/report "\$(cat "$T/race")"
	rm "$T/race"
fi
exec bash -c "\${!#}"
FAKE
chmod +x "$T/bin/"*

status() { # status AGE MISSING: a status file of 5 judged rows
	jq -n --argjson at "$(($(date +%s) - $1))" --argjson m "$2" '
		[range(5) | {signal: "west/unit/secret-\(.)", kind: "unit", state: (if . < $m then "missing" elif . == 4 then "manual" else "present" end), reason: "at 192.0.2.77"}] as $r
		| {host: "west", boot_id: "secret-boot", started: $at, ended: $at, rows: $r,
		   counts: {present: (4 - $m), missing: $m, unknown: 0, manual: 1}}' >"$T/status.json"
}
# run [NAME=VALUE...]: the script as its unit runs it.
run() {
	: >"$T/ssh-calls"
	env -i PATH="$T/bin:$PATH" HOME="$T" TMPDIR="$T/tmp" STATE_DIRECTORY="$T/state" CREDENTIALS_DIRECTORY="$T/creds" \
		DAILY_REPORT_REMOTE="git@git.example:$T/remote.git" DAILY_REPORT_METRICS_DIR="$T/textfile" \
		DAILY_REPORT_STATUS="$T/status.json" DAILY_REPORT_STATUS_WAIT=0s DAILY_REPORT_WARDEN="$T/bin/warden" \
		DAILY_REPORT_RETRY_WAIT=0 DAILY_REPORT_TRIES=2 "$@" bash "$SCRIPT" >"$T/log" 2>&1 && st=0 || st=$?
	cat "$T/log" >>"$T/logs"
}
calls() { [[ "$(wc -l <"$T/ssh-calls")" == "$1" ]]; }
line() { grep -qxE "$1" "$T/textfile/daily_report.prom"; }
rgit() { "$REALGIT" --git-dir="$T/remote.git" "$@"; }
F="$T/textfile/daily_report.prom"
# A run over midnight would hold yesterday's reports against today.
left=$((86400 - $(date +%s) % 86400))
((left > 90)) || sleep "$left"
today="$(date -u +%F)"

# The remote has a default branch and nothing else.
"$REALGIT" init -q --bare --initial-branch=main "$T/remote.git"
"$REALGIT" init -q --initial-branch=main "$T/seed"
seed=("$REALGIT" -C "$T/seed" -c user.name=x -c user.email=x@x -c commit.gpgsign=false)
"${seed[@]}" commit -q --allow-empty -m main
"${seed[@]}" push -q "$T/remote.git" HEAD:main
before="$(rgit rev-parse main)"
status 30 2

# --- not configured
run DAILY_REPORT_REMOTE= CREDENTIALS_DIRECTORY= STATE_DIRECTORY=
check "no remote: exit 0, and it says so" bash -c "[[ $st == 0 ]] && grep -q 'not configured' '$T/log'"
check "no remote: one line, and no word of a fault" test "$(wc -l <"$T/log")" -eq 1
check "no remote: counted as not configured, with no time of a push" bash -c "grep -qx 'unheaded_daily_report_configured 0' '$F' && ! grep -q last_push '$F' && ! grep -q report_checked '$F'"
# Others write in that directory: a pipe there must not hold the run.
rm "$F"; mkfifo "$F"
env -i PATH="$PATH" DAILY_REPORT_REMOTE= DAILY_REPORT_METRICS_DIR="$T/textfile" timeout 20 bash "$SCRIPT" >/dev/null 2>&1 && st=0 || st=$?
check "a pipe in the textfile's place does not hold it, and is replaced" bash -c "[[ $st == 0 && -f '$F' ]]"
rm "$F"; echo 'unheaded_daily_report_last_push_timestamp_seconds 4000000000' >"$T/forged"; ln -s "$T/forged" "$F"
run DAILY_REPORT_REMOTE= CREDENTIALS_DIRECTORY= STATE_DIRECTORY=
check "a link's time of a push is not believed" bash -c "[[ $st == 0 ]] && ! grep -q last_push '$F'"
check "no remote: nothing is signed and nobody is called" bash -c "[[ ! -s '$T/ssh-calls' && ! -e '$T/given' && -z \$(ls -A '$T/state') ]]"

# --- a report goes out
run
check "configured: exit 0" test "$st" -eq 0
check "two calls to the other side: a look, and the push" calls 2
rgit cat-file -p report:report.txt >"$T/got" 2>/dev/null || true
check "the verifier takes what the repository holds" "$W" verify-report --pub "$PUB" "$T/got"
check "it says today, and nothing of the host" bash -c "head -1 '$T/got' | grep -qxF '{\"v\":1,\"day\":\"$today\"}'"
check "the branch holds one file" test "$(rgit ls-tree -r --name-only report)" = report.txt
check "the branch is one commit" test "$(rgit rev-list --count report)" = 1
check "the default branch is untouched" test "$(rgit rev-parse main)" = "$before"
# Everything else a stranger can read: the commit, whole.
at="$(date -u -d "$today" +%s)"
printf 'tree %s\nauthor report <report@localhost> %s +0000\ncommitter report <report@localhost> %s +0000\n\nreport\n' "$(rgit rev-parse 'report^{tree}')" "$at" "$at" >"$T/want"
rgit cat-file -p report >"$T/commit"
check "the commit is fixed words and the start of the day" cmp -s "$T/want" "$T/commit"
check "configured 1 and the time of the push; no count" bash -c "grep -qx 'unheaded_daily_report_configured 1' '$F' && ! grep -q daily_report_checked '$F' && [[ \$(awk '\$1 ~ /last_push/ {print \$2}' '$F') -ge \$(( \$(date +%s) - 60 )) ]]"
check "the textfile is 0644 and nothing is left beside it" bash -c "[[ \$(stat -c %a '$F') == 644 && \$(ls -A '$T/textfile') == daily_report.prom ]]"
check "every line passes huginn's regex" bash -c "! grep -vE '^(# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?|[a-zA-Z_:][a-zA-Z0-9_:]*(\{[^{}]*\})?[[:space:]]+[0-9.]+)$' '$F'"
check "no working copy is left" test -z "$(ls -A "$T/tmp")"

# --- how ssh is called: read by the real one, which asks nobody with -G
mapfile -t args <"$T/ssh-args"
hybrids=mlkem768x25519-sha256,sntrup761x25519-sha512,sntrup761x25519-sha512@openssh.com
check "ssh is given the hybrid key exchanges and no other" grep -qxF "KexAlgorithms=$hybrids" "$T/ssh-args"
# An older OpenSSH (a CI runner's) does not know all three and would refuse
# the whole list: it is asked about the ones it knows.
known="$("$REALSSH" -Q kex | grep -xF "${hybrids//,/$'\n'}" | paste -sd,)"
args=("${args[@]/#KexAlgorithms=*/KexAlgorithms=$known}")
"$REALSSH" -G "${args[@]:0:${#args[@]}-1}" >"$T/ssh-G" 2>"$T/ssh-G.err" || true
for want in "stricthostkeychecking true" "userknownhostsfile $T/creds/known_hosts" "globalknownhostsfile /dev/null" \
	"identityfile $T/creds/push-key" "identitiesonly yes" "identityagent none" "batchmode yes" "forwardagent no" "updatehostkeys false" \
	"kexalgorithms $known" "hostname git.example" "user git"; do
	check "ssh: $want" grep -qxF "$want" "$T/ssh-G"
done
check "ssh reads no configuration of the host" bash -c "head -2 '$T/ssh-args' | tr '\n' ' ' | grep -qxF -- '-F /dev/null '"

# --- a second run of the day
sha="$(rgit rev-parse report)"
status 30 0
run
check "a second run the same day: exit 0, the same commit, the first report" bash -c "[[ $st == 0 ]] && [[ '$(rgit rev-parse report)' == '$sha' ]] && grep -q 'signed already' '$T/log'"

run GIT_DIR="$T/none" GIT_SSH_COMMAND="$T/none" GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.sshCommand GIT_CONFIG_VALUE_0="$T/none"
check "git takes nothing from the environment the script was given" test "$st" -eq 0

# --- the next day: the commit this host made is replaced, and no other is.
R="$T/remote.git"
on() { "$REALGIT" --git-dir="$R" rev-parse "$1"; }
orphan() { # orphan FILE...: a commit with no parent that holds these files of the seed
	"${seed[@]}" checkout -q --orphan "o$(date +%s%N)"
	"${seed[@]}" rm -rfq --cached . 2>/dev/null || true
	"${seed[@]}" add -f -- "$@"
	"${seed[@]}" commit -q -m orphan
	"${seed[@]}" rev-parse HEAD
}
put() { "${seed[@]}" push -q --force "$R" "$1:refs/heads/report"; }
# kept NAME COMMIT WORDS: the run refused, said WORDS, and the branch is as it was
kept() { check "$1: refused with exit 2, said, and untouched" bash -c "[[ $st == 2 && '$(on report)' == '$2' ]] && grep -q 'nothing was pushed' '$T/log' && grep -q '$3' '$T/log'"; }
cp "$T/state/report.txt" "$T/seed/report.txt"
echo "a project" >"$T/seed/README.md"
mine="$(orphan report.txt)" # this key's report under another commit: yesterday's, as far as git can tell
put "$mine"
printf '%s\t%s\t%s\n' "git@git.example:$R" report "$mine" >"$T/state/pushed"
run
check "the commit of the day before, known from the state, is replaced" bash -c "[[ $st == 0 && '$(on report)' == '$sha' ]]"
check "the state holds what is there now" grep -qxF "git@git.example:$R	report	$sha" "$T/state/pushed"

# A lost state file: what is there is read, and a report of this key is ours.
put "$mine"
rm -f "$T/state/pushed"
run
check "the state file is lost: a report this key signed is replaced" bash -c "[[ $st == 0 && '$(on report)' == '$sha' ]]"

# What is not ours is never replaced, state or no state.
x="$(orphan README.md)"; put "$x"; run
kept "a branch with a foreign commit" "$x" "not report.txt"
rm -f "$T/state/pushed"; run
kept "the same with the state lost" "$x" "not report.txt"
x="$(orphan report.txt README.md)"; put "$x"; run
kept "our report beside another file" "$x" "2 files"
"${seed[@]}" checkout -q -f main
cp "$T/state/report.txt" "$T/seed/report.txt"
"${seed[@]}" add report.txt
"${seed[@]}" commit -q -m "a report on top of a history"
x="$("${seed[@]}" rev-parse HEAD)"; put "$x"; run
kept "our report on top of a history" "$x" "commits before it"
echo "no report" >"$T/seed/report.txt"
x="$(orphan report.txt)"; put "$x"; run
kept "a file of that name that nobody signed" "$x" "did not sign"
(cd "$ROOT" && go run ./cmd/unheaded-keygen -algo mldsa87 -dir "$T/keys2" other) >/dev/null 2>&1
"$W" report --key "$T/keys2/other.key" --out "$T/seed/report.txt" >/dev/null
x="$(orphan report.txt)"; put "$x"; run
kept "a report another key signed" "$x" "did not sign"
rm "$T/seed/report.txt"; ln -s README.md "$T/seed/report.txt"
x="$(orphan report.txt)"; put "$x"; run
kept "a link of that name" "$x" "not report.txt"
rm "$T/seed/report.txt"
head -c 3000000 /dev/urandom >"$T/seed/report.txt"
x="$(orphan report.txt)"; put "$x"; run
check "three megabytes there: nothing pushed, not fetched whole" bash -c "[[ $st == 1 && '$(on report)' == '$x' ]] && grep -q 'larger than any report' '$T/log'"
cp "$T/state/report.txt" "$T/seed/report.txt"

# Somebody pushes between the look and the push.
put "$mine"
"${seed[@]}" push -q "$R" "$x:refs/heads/kept"
ln -sfn "$R" "$T/race.git"
echo "$x" >"$T/race"
run DAILY_REPORT_TRIES=1
check "a commit that came between the look and the push stays" bash -c "[[ $st == 1 && '$(on report)' == '$x' ]]"

# The settings name another repository.
R="$T/moved.git"
"$REALGIT" init -q --bare --initial-branch=trunk "$R"
"${seed[@]}" checkout -q -f main
for n in 1 2 3; do echo $n >"$T/seed/$n"; "${seed[@]}" add "$n"; "${seed[@]}" commit -q -m "$n"; done
x="$("${seed[@]}" rev-parse HEAD)"
"${seed[@]}" push -q "$R" HEAD:trunk HEAD:develop HEAD:report
to=DAILY_REPORT_REMOTE="git@git.example:$R"
run "$to"
kept "another remote whose branch has a history" "$x" "commits before it"
run "$to" DAILY_REPORT_BRANCH=trunk
check "the default branch, under any name: refused with exit 2 and untouched" bash -c "[[ $st == 2 && '$(on trunk)' == '$x' ]] && grep -q 'default branch' '$T/log'"
for b in main master develop staging Develop; do
	run "$to" DAILY_REPORT_BRANCH=$b
	check "DAILY_REPORT_BRANCH=$b: refused by name with exit 2, nobody called" bash -c "[[ $st == 2 && ! -s '$T/ssh-calls' && '$(on develop)' == '$x' ]]"
done
run "$to" DAILY_REPORT_BRANCH=day
check "another remote without the branch: made there" bash -c "[[ $st == 0 && '$(on day)' == '$sha' ]]"
R="$T/empty.git"
"$REALGIT" init -q --bare --initial-branch=main "$R"
run DAILY_REPORT_REMOTE="git@git.example:$R"
check "a repository with no branch at all: refused, or the report would be its default" bash -c "[[ $st == 2 && -z \"\$('$REALGIT' --git-dir='$R' for-each-ref)\" ]] && grep -q 'no default branch' '$T/log'"

# A new report key, with the state: the old key's report is known by its commit.
R="$T/remote.git"
put "$mine"
printf '%s\t%s\t%s\n' "git@git.example:$R" report "$mine" >"$T/state/pushed"
cp -a "$T/state/report.txt" "$T/first.txt"
mv "$T/creds/report-key" "$T/key"; install -m 0400 "$T/keys2/other.key" "$T/creds/report-key"
run
check "a new key replaces the old key's report" bash -c "[[ $st == 0 && '$(on report)' != '$mine' ]]"
mv -f "$T/key" "$T/creds/report-key"
cp -a "$T/first.txt" "$T/state/report.txt"
rm -f "$T/state/pushed"; run
kept "a report of the new key, seen by the old one with no state" "$(on report)" "did not sign"
put "$mine"; run
check "and back" test "$st" -eq 0

# --- a push that is not taken
sed -i 's/^\(unheaded_daily_report_last_push_timestamp_seconds\) .*/\1 1700000000/' "$F"
touch "$T/refuse"
run
rm "$T/refuse"
check "a push that fails: exit 1, after DAILY_REPORT_TRIES tries" bash -c "[[ $st == 1 && \$(wc -l <'$T/ssh-calls') == 2 ]]"
check "a push that fails: the time of the last good one stays" line 'unheaded_daily_report_last_push_timestamp_seconds 1700000000'
check "a push that fails: said, with the other side's words in plain letters" bash -c "grep -q 'was not pushed' '$T/log' && grep -q 'denied' '$T/log' && ! LC_ALL=C grep -q '[^[:print:][:space:]]' '$T/log'"
check "a push that fails leaves no working copy" test -z "$(ls -A "$T/tmp")"

touch "$T/hang"
run DAILY_REPORT_PUSH_TIMEOUT=1 DAILY_REPORT_TRIES=1
rm "$T/hang"
check "a push that hangs is cut: exit 1, and said" bash -c "[[ $st == 1 ]] && grep -q 'no answer in 1 seconds' '$T/log'"

# --- the timer's road: platform-schedule.sh with bash as the runner
env -i PATH="$T/bin:$PATH" PLATFORM_SCHEDULE_RUNNER=/bin/bash bash "$HERE/platform-schedule.sh" daily-report "$SCRIPT" "$T/textfile" >"$T/log" 2>&1 && st=0 || st=$?
check "through platform-schedule.sh, not configured: exit 0 and its series" bash -c "[[ $st == 0 ]] && grep -q 'not configured' '$T/log' && grep -qx 'unheaded_schedule_last_exit_code{schedule=\"daily-report\"} 0' '$T/textfile/schedule_daily-report.prom'"
env -i PATH="$T/bin:$PATH" PLATFORM_SCHEDULE_RUNNER=/bin/bash DAILY_REPORT_REMOTE=git@git.example:x STATE_DIRECTORY="$T/state" bash "$HERE/platform-schedule.sh" daily-report "$SCRIPT" "$T/textfile" >"$T/log" 2>&1 && st=0 || st=$?
check "through platform-schedule.sh, no credentials: its exit code is the run's" bash -c "[[ $st == 1 ]] && grep -qx 'unheaded_schedule_last_exit_code{schedule=\"daily-report\"} 1' '$T/textfile/schedule_daily-report.prom'"

# --- the counts, for who asks for them
rm -f "$T/state/report.txt"
status 30 2
run DAILY_REPORT_COUNTS=on
rgit cat-file -p report:report.txt >"$T/got"
check "DAILY_REPORT_COUNTS=on: three numbers, and the series" bash -c "[[ $st == 0 ]] && head -1 '$T/got' | grep -qxF '{\"v\":1,\"day\":\"$today\",\"checked\":5,\"waiting\":1,\"missing\":2}' && grep -qx 'unheaded_daily_report_checked 5' '$F'"
rm -f "$T/state/report.txt"
status 9000 0
run DAILY_REPORT_COUNTS=on
rgit cat-file -p report:report.txt >"$T/got"
check "counts of an old status: pushed, nothing checked, and the series says 0" bash -c "[[ $st == 0 ]] && head -1 '$T/got' | grep -qF '\"checked\":0,\"waiting\":0,\"missing\":0}' && grep -qx 'unheaded_daily_report_checked 0' '$F'"
touch "$T/refuse"
run
rm "$T/refuse"
check "the counts off again, and a push that fails: no old number stays" bash -c "[[ $st == 1 ]] && ! grep -q daily_report_checked '$F'"
rm -f "$T/state/report.txt" "$T/status.json"
run
check "without them the status file is not needed, and the series goes" bash -c "[[ $st == 0 ]] && ! grep -q 'status.json' '$T/log' && ! grep -q daily_report_checked '$F'"

# --- another repository, branch and file, by the settings alone
"$REALGIT" init -q --bare --initial-branch=main "$T/other.git"
"${seed[@]}" push -q "$T/other.git" main:main
status 30 1
mkdir "$T/state2"
run DAILY_REPORT_REMOTE="ssh://git@git.example$T/other.git" DAILY_REPORT_BRANCH=pages/day DAILY_REPORT_FILE=other.txt DAILY_REPORT_STATE_DIR="$T/state2"
check "another remote, branch and file" bash -c "[[ $st == 0 ]] && [[ \$('$REALGIT' --git-dir='$T/other.git' ls-tree -r --name-only pages/day) == other.txt ]]"

# --- a credential that is not there is never "no need of one"
for c in report-key push-key known_hosts; do
	mv "$T/creds/$c" "$T/kept"
	run
	check "no $c: exit 1, named, nobody called" bash -c "[[ $st == 1 && ! -s '$T/ssh-calls' ]] && grep -q 'credential $c' '$T/log'"
	: >"$T/creds/$c"
	run
	check "an empty $c: the same" bash -c "[[ $st == 1 && ! -s '$T/ssh-calls' ]] && grep -q 'credential $c' '$T/log'"
	mv -f "$T/kept" "$T/creds/$c"
done
run CREDENTIALS_DIRECTORY=
check "no credentials at all: exit 1, nobody called" bash -c "[[ $st == 1 && ! -s '$T/ssh-calls' ]]"
rm -f "$T/state/report.txt"
install -m 0600 "$PUB" "$T/kept"
mv "$T/creds/report-key" "$T/key"
mv "$T/kept" "$T/creds/report-key"
run
check "a report-key that signs nothing: exit 1, nothing pushed" bash -c "[[ $st == 1 && ! -s '$T/ssh-calls' ]] && grep -q 'no report' '$T/log'"
mv -f "$T/key" "$T/creds/report-key"

# --- a textfile that cannot be written: the run fails, or the last push would
# look older than it is and nobody would know why
mkdir "$T/shut"
chmod 0555 "$T/shut"
run DAILY_REPORT_METRICS_DIR="$T/shut"
if [[ "$(id -u)" -ne 0 ]]; then
	check "the textfile cannot be written: exit 1, and said" bash -c "[[ $st == 1 ]] && grep -q 'could not be written' '$T/log'"
fi

# --- settings
for bad in "DAILY_REPORT_REMOTE=https://git.example/x.git" "DAILY_REPORT_REMOTE=ext::sh -c id" "DAILY_REPORT_REMOTE=$T/remote.git" \
	"DAILY_REPORT_REMOTE=-oProxyCommand=id@git.example:x" "DAILY_REPORT_REMOTE=git:word@git.example:x" "DAILY_REPORT_REMOTE=git@git.example:x;id" \
	"DAILY_REPORT_BRANCH=a..b" "DAILY_REPORT_BRANCH=-f" "DAILY_REPORT_FILE=../x" "DAILY_REPORT_FILE=.git" "DAILY_REPORT_TRIES=0" \
	"DAILY_REPORT_COUNTS=yes" "DAILY_REPORT_RETRY_WAIT=soon" "DAILY_REPORT_PUSH_TIMEOUT=0" "DAILY_REPORT_SSH_KEX=x y" "STATE_DIRECTORY=$T/none"; do
	run "$bad"
	check "$bad: exit 2, nobody called" bash -c "[[ $st == 2 && ! -s '$T/ssh-calls' ]]"
done

# --- the keys. Their bytes are in no argument, variable, log line, series,
# state file or object of the repository, over every run above.
{ grep -v -- '-----' "$T/creds/push-key"; grep -v -- '-----' "$T/creds/report-key"; } >"$T/secrets"
check "the test knows both keys" test "$(wc -l <"$T/secrets")" -ge 4
check "what the programs were given was written down" grep -q 'argv:.*<push>' "$T/given"
check "no key in an argument or a variable" no grep -qFf "$T/secrets" "$T/given"
check "no key in the log" no grep -qFf "$T/secrets" "$T/logs"
check "no key in the series or the state" no grep -rqFf "$T/secrets" "$T/textfile" "$T/state"
"$REALGIT" clone -q --mirror "$T/remote.git" "$T/all.git"
"$REALGIT" --git-dir="$T/all.git" cat-file --batch --batch-all-objects >"$T/objects"
check "no key, host, signal or address in any object that was pushed" bash -c "! grep -aqFf '$T/secrets' '$T/objects' && ! grep -aqE 'secret|west|192\.0\.2|$(id -un)@|$(uname -n)' '$T/objects'"

# --- the job outside: its own last step, on what the repository holds
JOB="$ROOT/deploy/ci/daily-report/expect-report.yml"
python3 - "$JOB" "$T/hold.sh" <<'PY'
import sys, yaml
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["expect-report"]["steps"]
open(sys.argv[2], "w").write(next(s["run"] for s in steps if s.get("id") == "hold"))
PY
mkdir -p "$T/job/here" "$T/job/day"
ln -s "$W" "$T/job/warden"
hold() { (cd "$T/job" && bash -e "$T/hold.sh") >"$T/log" 2>&1 && st=0 || st=$?; }
rm -f "$T/state/report.txt"
status 30 2
run
rgit cat-file -p report:report.txt >"$T/job/day/report.txt"
hold
check "the job, with no public key: red" bash -c "[[ $st != 0 && ! -e '$T/job/seen' ]]"
cp "$PUB" "$T/job/here/daily-report.pub"
hold
check "the job, first run: green, and the report is kept as seen" bash -c "[[ $st == 0 ]] && cmp -s '$T/job/day/report.txt' '$T/job/seen/report.txt'"
hold
check "the job, the same report again: green" test "$st" -eq 0
rm -f "$T/state/report.txt"
status 30 0
run DAILY_REPORT_COUNTS=on
rgit cat-file -p report:report.txt >"$T/job/day/report.txt"
hold
check "the job, a second report for the day (the state was lost): red" bash -c "[[ $st != 0 ]] && grep -q 'second report' '$T/log' && ! cmp -s '$T/job/day/report.txt' '$T/job/seen/report.txt'"
rm "$T/job/day/report.txt"
hold
check "the job, no report: red" test "$st" -ne 0

# --- the unit runs what this test ran
UNIT="$ROOT/deploy/systemd/unheaded-daily-report.service"
check "the unit and its drop-in are in the tree" test -s "$UNIT" -a -s "$UNIT.d/west.conf"
for c in report-key push-key known_hosts; do
	check "the drop-in loads $c as a credential" grep -qE "^LoadCredential=$c:/etc/unheaded/daily-report/" "$UNIT.d/west.conf"
done
check "the unit gives no key by argument or variable" bash -c "! grep -hE '^(ExecStart|Environment)=' '$UNIT' '$UNIT.d/west.conf' | grep -qiE 'report-key|push-key|/etc/unheaded/daily-report/'"
# Loopback is this host's other listeners, the Well among them: nothing there
# is this account's business (review F6).
denied="127.0.0.0/8 ::1/128 169.254.0.0/16 fe80::/10 224.0.0.0/4 ff00::/8 10.0.0.0/8 100.64.0.0/10 172.16.0.0/12 192.168.0.0/16 fc00::/7"
check "the unit may reach neither loopback nor a private network" bash -c "grep -qxF 'IPAddressDeny=$denied' '$UNIT' && ! grep -qE '^IPAddressAllow=.*(localhost|127\.|::1|any)' '$UNIT' '$UNIT.d/west.conf'"
check "the account reads no status file unless the counts are on" bash -c "! grep -qhE '^SupplementaryGroups=' '$UNIT' '$UNIT.d/west.conf'"
check "the unit runs it through platform-schedule.sh with bash" bash -c "grep -qx 'Environment=PLATFORM_SCHEDULE_RUNNER=/bin/bash' '$UNIT' && grep -q '^ExecStart=.*/platform-schedule.sh daily-report .*/daily-report.sh /var/lib/unheaded/textfile\$' '$UNIT'"

echo "daily-report: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
