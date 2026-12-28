#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# daily-report.sh: this host's signed report, once a day, to a public
# repository whose own scheduled job fails when it is missing or wrong
# (ADR-116, wiki/Service-Warden.md "The daily report"). Run by
# unheaded-daily-report.timer through platform-schedule.sh.
#
# `warden report` makes and signs the file, one a day; this pushes it as the
# only file of the only commit of a branch. The repository is public and so is
# everything around the file: the commit's names, message and times are fixed
# words and the start of the day, and nothing of this host.
#
# It replaces its own last commit and nothing else. The commit it last pushed is
# in its state directory; when the branch holds another one, that is fetched and
# must be a commit with no history whose only file is a report this key signed.
# Then the push is bound to the commit that was looked at (--force-with-lease).
# The remote's default branch, and main, master, develop and staging by name,
# are refused. A refusal says what was found, and exits 2.
#
#   DAILY_REPORT_REMOTE       user@host:path or ssh://user@host/path. Unset or
#                             empty: said, counted, and exit 0
#   DAILY_REPORT_BRANCH       the branch that holds the file (report). It is
#                             replaced each day: never the default branch,
#                             where the job that reads it lives
#   DAILY_REPORT_FILE         the file's name in the repository (report.txt)
#   DAILY_REPORT_STATE_DIR    where the day's signed report and the last pushed
#                             commit stay ($STATE_DIRECTORY)
#   DAILY_REPORT_METRICS_DIR  huginn's textfile directory; empty: no series
#   DAILY_REPORT_COUNTS       on: the report also says how many signals were
#                             checked, wait for a manual start, and are missing
#                             or unreadable. In public. (off: a day, no more)
#   DAILY_REPORT_STATUS       read with the counts only: the warden's status file (/var/lib/unheaded/warden/status.json)
#   DAILY_REPORT_STATUS_AGE   how old it may be (3m)
#   DAILY_REPORT_STATUS_WAIT  how long to wait for one that young (5m)
#   DAILY_REPORT_WARDEN       the binary (/usr/local/bin/warden)
#   DAILY_REPORT_TRIES        how often a push is tried (4)
#   DAILY_REPORT_RETRY_WAIT   seconds between two tries (300)
#   DAILY_REPORT_PUSH_TIMEOUT seconds one look, fetch or push may take (120)
#   DAILY_REPORT_SSH_KEX      the key exchanges ssh may use (the hybrid ones)
#
# Three files come from $CREDENTIALS_DIRECTORY (systemd's LoadCredential=),
# and only their paths are ever in an argument or a variable:
#   report-key    signs the report (ML-DSA-87)
#   push-key      the deploy key: writes to that one repository
#   known_hosts   the remote's pinned host key
#
# It writes daily_report.prom:
#   unheaded_daily_report_configured                    1 with a remote, 0 without
#   unheaded_daily_report_last_push_timestamp_seconds   the last push that was
#                                 taken; no line when there has been none
#   unheaded_daily_report_checked   with the counts: the signals that report
#                                 says were checked; 0: nothing was known
#
# Exit: 0 pushed, or not configured; 1 no report or no push; 2 a setting, or a
# repository, that it will not push to.
set -uo pipefail
umask 077

say() { echo "daily-report: $*"; }
die() { local rc="$1"; shift; echo "daily-report: $*" >&2; exit "$rc"; }

remote="${DAILY_REPORT_REMOTE:-}"
branch="${DAILY_REPORT_BRANCH:-report}"
file="${DAILY_REPORT_FILE:-report.txt}"
state="${DAILY_REPORT_STATE_DIR:-${STATE_DIRECTORY:-}}"
metrics="${DAILY_REPORT_METRICS_DIR:-}"
counts="${DAILY_REPORT_COUNTS:-off}"
warden="${DAILY_REPORT_WARDEN:-/usr/local/bin/warden}"
tries="${DAILY_REPORT_TRIES:-4}"
retry_wait="${DAILY_REPORT_RETRY_WAIT:-300}"
push_timeout="${DAILY_REPORT_PUSH_TIMEOUT:-120}"
kex="${DAILY_REPORT_SSH_KEX:-mlkem768x25519-sha256,sntrup761x25519-sha512,sntrup761x25519-sha512@openssh.com}"

work="" tmp="" configured=0 pushed="" checked=""

# old NAME: the value the last run left, if it is a number. Every collector
# may write in that directory: what is no regular file of this account's own is
# not read, and a pipe put there after the look holds nobody.
old() {
	local f="$metrics/daily_report.prom"
	[[ "$(stat -c '%F %u' -- "$f" 2>/dev/null)" == "regular file $(id -u)" ]] || return 0
	timeout 10 dd if="$f" iflag=nonblock,nofollow bs=65536 count=1 2>/dev/null |
		awk -v n="$1" '$1 == n && $2 ~ /^[0-9]+$/ { v = $2 } END { print v }'
}

write_metrics() {
	[[ -n "$metrics" ]] || return 0
	# A name nobody could take before; finish removes it.
	# What a killed run of this account left there goes after an hour.
	find "$metrics/" -maxdepth 1 -type f -user "$(id -u)" -name ".daily_report.*" -mmin +60 -delete 2>/dev/null || true
	tmp="$(mktemp "$metrics/.daily_report.prom.XXXXXXXX")" || return 1
	[[ -n "$pushed" ]] || { pushed="$(old unheaded_daily_report_last_push_timestamp_seconds)"; [[ "$counts" != on ]] || checked="$(old unheaded_daily_report_checked)"; }
	{
		echo "# HELP unheaded_daily_report_configured 1 when the daily report has somewhere to go (DAILY_REPORT_REMOTE), 0 when none is sent."
		echo "# TYPE unheaded_daily_report_configured gauge"
		echo "unheaded_daily_report_configured $configured"
		if [[ -n "$pushed" ]]; then
			echo "# HELP unheaded_daily_report_last_push_timestamp_seconds When the remote last took a daily report."
			echo "# TYPE unheaded_daily_report_last_push_timestamp_seconds gauge"
			echo "unheaded_daily_report_last_push_timestamp_seconds $pushed"
		fi
		if [[ -n "$checked" ]]; then
			echo "# HELP unheaded_daily_report_checked Signals the last report taken says were checked; 0: it says that nothing is known."
			echo "# TYPE unheaded_daily_report_checked gauge"
			echo "unheaded_daily_report_checked $checked"
		fi
	} >"$tmp" && chmod 0644 "$tmp" && mv -fT "$tmp" "$metrics/daily_report.prom"
}

# shellcheck disable=SC2317,SC2329  # the EXIT trap
finish() {
	local rc=$?
	[[ -z "$work" ]] || rm -rf -- "$work"
	if ! write_metrics; then
		echo "daily-report: $metrics/daily_report.prom could not be written" >&2
		[[ -z "$tmp" ]] || rm -f -- "$tmp"
		[[ $rc -ne 0 ]] || rc=1
	fi
	exit "$rc"
}
trap finish EXIT

if [[ -z "$remote" ]]; then
	say "not configured: DAILY_REPORT_REMOTE is not set, so no report is made and none is sent"
	exit 0
fi
configured=1

name='[A-Za-z0-9_][A-Za-z0-9_.-]*'
[[ "$remote" =~ ^$name@$name:[A-Za-z0-9_./~][A-Za-z0-9_./~-]*$ || "$remote" =~ ^ssh://$name@$name(:[0-9]{1,5})?/[A-Za-z0-9_./~-]+$ ]] ||
	die 2 "DAILY_REPORT_REMOTE is not user@host:path or ssh://user@host/path"
[[ "$branch" =~ ^[A-Za-z0-9_][A-Za-z0-9_./-]*$ ]] || die 2 "DAILY_REPORT_BRANCH is not a branch name"
git check-ref-format "refs/heads/$branch" || die 2 "DAILY_REPORT_BRANCH is not a branch name"
case "${branch,,}" in
main | master | develop | staging) die 2 "DAILY_REPORT_BRANCH is $branch, a name projects keep their work under: nothing was pushed" ;;
esac
[[ "$counts" == on || "$counts" == off ]] || die 2 "DAILY_REPORT_COUNTS is not on or off"
[[ "$file" =~ ^$name$ && ${#file} -le 100 ]] || die 2 "DAILY_REPORT_FILE is not a file name"
[[ "$kex" =~ ^[A-Za-z0-9@.,-]+$ ]] || die 2 "DAILY_REPORT_SSH_KEX is not a list of key exchanges"
[[ "$tries" =~ ^[1-9][0-9]?$ ]] || die 2 "DAILY_REPORT_TRIES is not 1 to 99"
[[ "$retry_wait" =~ ^[0-9]{1,4}$ ]] || die 2 "DAILY_REPORT_RETRY_WAIT is not 0 to 9999"
[[ "$push_timeout" =~ ^[1-9][0-9]{0,3}$ ]] || die 2 "DAILY_REPORT_PUSH_TIMEOUT is not 1 to 9999"
[[ -n "$state" && -d "$state" ]] || die 2 "no state directory: set DAILY_REPORT_STATE_DIR"

creds="${CREDENTIALS_DIRECTORY:-}"
# The path goes into ssh's command line, which a shell reads.
[[ "$creds" =~ ^/[A-Za-z0-9_./@:-]+$ ]] || die 1 "no credentials: the unit has no LoadCredential= (its drop-in), or CREDENTIALS_DIRECTORY is odd"
for c in report-key push-key known_hosts; do
	[[ -s "$creds/$c" && -r "$creds/$c" ]] || die 1 "the credential $c is missing or empty"
done

# make_report leaves the day's signed file in $1.
make_report() {
	local more=()
	[[ "$counts" != on ]] || more=(--counts --status "${DAILY_REPORT_STATUS:-/var/lib/unheaded/warden/status.json}"
		--max-status-age "${DAILY_REPORT_STATUS_AGE:-3m}" --wait "${DAILY_REPORT_STATUS_WAIT:-5m}")
	"$warden" report --key "$creds/report-key" --out "$1" "${more[@]}"
}

# refuse WORDS: this repository is not one to push to, and trying again will
# not change that.
refuse() { echo "daily-report: refused, nothing was pushed: $*" >&2; return 2; }

# far ARGUMENT...: git against the other side, for a limited time. No file it
# writes may pass 1 MiB: what is there may be somebody's whole project.
far() {
	local rc=0
	(ulimit -c 0; ulimit -f 1024; exec timeout -k 10 "$push_timeout" "${clean[@]}" git -C "$work/repo" "$@") || rc=$?
	[[ $rc -ne 124 && $rc -ne 137 ]] || echo "no answer in $push_timeout seconds" >&2
	return "$rc"
}

# look finds what the push would replace and leaves its commit in $lease, empty
# when the branch is not there. 1: could not be read now; 2: refused.
look() {
	local default have
	far ls-remote --symref -- "$remote" HEAD "refs/heads/$branch" >"$work/refs" 2>"$err" || return 1
	default="$(awk '$1 == "ref:" && $3 == "HEAD" { sub("^refs/heads/", "", $2); print $2; exit }' "$work/refs")"
	have="$(awk -v r="refs/heads/$branch" '$2 == r { print $1; exit }' "$work/refs")"
	lease=""
	[[ -n "$default" ]] || { refuse "the repository has no default branch, and the first one pushed to it would become that: make it first"; return; }
	[[ "$default" != "$branch" ]] || { refuse "$branch is the repository's default branch"; return; }
	[[ -n "$have" ]] || return 0
	[[ "$have" =~ ^[0-9a-f]{40,64}$ ]] || { echo "the branch has no commit's name" >"$err"; return 1; }
	lease="$have"
	[[ "$have" != "$mine" ]] || return 0
	# The state: where it was pushed, and what.
	! grep -qxF "$remote	$branch	$have" "$state/pushed" 2>/dev/null || return 0
	ours "$have"
}

# ours COMMIT: whether the branch, which this script does not remember making,
# holds no more than a report of this key.
ours() {
	local n parents
	far fetch -q --depth=1 --no-tags -- "$remote" "+refs/heads/$branch:refs/found" 2>"$err" ||
		{ echo "$branch holds a commit this host does not remember, which could not be read, or is larger than any report" >>"$err"; return 1; }
	"${clean[@]}" git -C "$work/repo" cat-file commit refs/found >"$work/commit" 2>"$err" || return 1
	[[ "$("${clean[@]}" git -C "$work/repo" rev-parse refs/found)" == "$1" ]] || { echo "$branch changed while it was read" >"$err"; return 1; }
	parents="$(sed '/^$/q' "$work/commit" | grep -c '^parent ')"
	[[ "$parents" -eq 0 ]] || { refuse "$branch at $1 has commits before it: it is somebody's history"; return; }
	"${clean[@]}" git -C "$work/repo" ls-tree -r refs/found >"$work/tree" 2>"$err" || return 1
	n="$(wc -l <"$work/tree")"
	[[ "$n" -eq 1 ]] || { refuse "$branch at $1 holds $n files, not one report"; return; }
	grep -qE "^100644 blob [0-9a-f]+	${file//./\\.}$" "$work/tree" || { refuse "$branch at $1 holds one file, and it is not $file"; return; }
	(ulimit -c 0; ulimit -f 1024; exec "${clean[@]}" git -C "$work/repo" cat-file blob "refs/found:$file" >"$work/found") 2>"$err" || return 1
	"$warden" own-report --key "$creds/report-key" "$work/found" >/dev/null 2>"$err" ||
		{ refuse "$branch at $1 holds a $file that this host's report key did not sign (after a new key: delete that branch by hand)"; return; }
}

# publish FILE: 0 pushed, 1 not taken, 2 refused. The only file of the only commit of the branch. git and ssh
# read no configuration but what is written here, talk to no agent, run no
# hook, and take only the pinned host key. The commit is made of the bytes and
# the day alone, so a second run of a day pushes the very same one.
publish() {
	local day err rc mine lease n=0
	work="$(mktemp -d "${TMPDIR:-/tmp}/daily-report.XXXXXX")" || return 1
	err="$work/err"
	day="$(date -u +%F)T00:00:00Z"
	local ssh="ssh -F /dev/null -T -i $creds/push-key"
	local o
	for o in IdentitiesOnly=yes IdentityAgent=none BatchMode=yes StrictHostKeyChecking=yes \
		UserKnownHostsFile="$creds/known_hosts" GlobalKnownHostsFile=/dev/null UpdateHostKeys=no \
		KexAlgorithms="$kex" ForwardAgent=no ControlPath=none \
		ConnectTimeout=20 ServerAliveInterval=15 ServerAliveCountMax=4; do
		ssh+=" -o $o"
	done
	local clean=(env -i PATH="$PATH" HOME="$work" LC_ALL=C TZ=UTC
		GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=ssh
		GIT_AUTHOR_NAME=report GIT_AUTHOR_EMAIL=report@localhost GIT_AUTHOR_DATE="$day"
		GIT_COMMITTER_NAME=report GIT_COMMITTER_EMAIL=report@localhost GIT_COMMITTER_DATE="$day"
		GIT_SSH_COMMAND="$ssh" GIT_SSH_VARIANT=ssh)
	{
		"${clean[@]}" git init -q --template= --initial-branch=report "$work/repo" &&
			install -m 0644 -- "$1" "$work/repo/$file" &&
			"${clean[@]}" git -C "$work/repo" add -- "$file" &&
			"${clean[@]}" git -C "$work/repo" commit -q --no-verify -m report
	} >"$err" 2>&1 || { complain "$err"; return 1; }
	mine="$("${clean[@]}" git -C "$work/repo" rev-parse HEAD)" || return 1
	while :; do
		n=$((n + 1))
		: >"$err"
		look
		rc=$?
		[[ $rc -ne 2 ]] || return 2
		if [[ $rc -eq 0 ]]; then
			# With no commit to replace, the lease says that there must be none.
			far push -q --force-with-lease="refs/heads/$branch:$lease" -- "$remote" "HEAD:refs/heads/$branch" >"$err" 2>&1
			rc=$?
		fi
		if [[ $rc -eq 0 ]]; then
			remember "$mine" || echo "daily-report: $state/pushed could not be written: the next run will read the branch instead" >&2
			return 0
		fi
		echo "daily-report: push $n of $tries was not taken" >&2
		complain "$err"
		((n < tries)) || return 1
		sleep "$retry_wait"
	done
}

# remember COMMIT: what the next run may replace without reading it.
remember() { printf '%s\t%s\t%s\n' "$remote" "$branch" "$1" >"$state/.pushed.tmp" && mv -f "$state/.pushed.tmp" "$state/pushed"; }

# complain FILE: the end of what git and the other side said, in plain letters.
complain() { tail -n 5 -- "$1" | LC_ALL=C tr -cd '\40-\176\n' | cut -c1-200 | sed 's/^/daily-report:   /' >&2; }

report="$state/report.txt"
make_report "$report" || die 1 "there is no report to push"
publish "$report"
case $? in
0) ;;
2) exit 2 ;;
*) die 1 "the report was not pushed: whoever waits for it will say that it is missing" ;;
esac
pushed="$(date +%s)"
checked="$(sed -n '1s/.*"checked":\([0-9]\{1,6\}\),.*/\1/p' "$report")"
say "pushed"
