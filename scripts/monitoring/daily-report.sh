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
#   DAILY_REPORT_REMOTE       user@host:path or ssh://user@host/path. Unset or
#                             empty: said, counted, and exit 0
#   DAILY_REPORT_BRANCH       the branch that holds the file (report). It is
#                             pushed over each day: never the default branch,
#                             where the job that reads it lives
#   DAILY_REPORT_FILE         the file's name in the repository (report.txt)
#   DAILY_REPORT_STATE_DIR    where the day's signed report stays ($STATE_DIRECTORY)
#   DAILY_REPORT_METRICS_DIR  huginn's textfile directory; empty: no series
#   DAILY_REPORT_STATUS       the warden's status file (/var/lib/unheaded/warden/status.json)
#   DAILY_REPORT_STATUS_AGE   how old it may be (3m)
#   DAILY_REPORT_STATUS_WAIT  how long to wait for one that young (5m)
#   DAILY_REPORT_WARDEN       the binary (/usr/local/bin/warden)
#   DAILY_REPORT_TRIES        how often a push is tried (4)
#   DAILY_REPORT_RETRY_WAIT   seconds between two tries (300)
#   DAILY_REPORT_PUSH_TIMEOUT seconds one push may take (120)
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
#   unheaded_daily_report_hosts   the hosts that report speaks for: 0 is a
#                                 report that says nothing is known
#
# Exit: 0 pushed, or not configured; 1 no report or no push; 2 a setting.
set -uo pipefail
umask 077

say() { echo "daily-report: $*"; }
die() { local rc="$1"; shift; echo "daily-report: $*" >&2; exit "$rc"; }

remote="${DAILY_REPORT_REMOTE:-}"
branch="${DAILY_REPORT_BRANCH:-report}"
file="${DAILY_REPORT_FILE:-report.txt}"
state="${DAILY_REPORT_STATE_DIR:-${STATE_DIRECTORY:-}}"
metrics="${DAILY_REPORT_METRICS_DIR:-}"
warden="${DAILY_REPORT_WARDEN:-/usr/local/bin/warden}"
tries="${DAILY_REPORT_TRIES:-4}"
retry_wait="${DAILY_REPORT_RETRY_WAIT:-300}"
push_timeout="${DAILY_REPORT_PUSH_TIMEOUT:-120}"
kex="${DAILY_REPORT_SSH_KEX:-mlkem768x25519-sha256,sntrup761x25519-sha512,sntrup761x25519-sha512@openssh.com}"

work="" configured=0 pushed="" hosts=""

# old NAME: the value the last run left, if it is a number.
old() {
	[[ -r "$metrics/daily_report.prom" ]] || return 0
	awk -v n="$1" '$1 == n && $2 ~ /^[0-9]+$/ { v = $2 } END { print v }' "$metrics/daily_report.prom"
}

write_metrics() {
	[[ -n "$metrics" ]] || return 0
	local tmp="$metrics/.daily_report.tmp"
	[[ -n "$pushed" ]] || { pushed="$(old unheaded_daily_report_last_push_timestamp_seconds)"; hosts="$(old unheaded_daily_report_hosts)"; }
	{
		echo "# HELP unheaded_daily_report_configured 1 when the daily report has somewhere to go (DAILY_REPORT_REMOTE), 0 when none is sent."
		echo "# TYPE unheaded_daily_report_configured gauge"
		echo "unheaded_daily_report_configured $configured"
		if [[ -n "$pushed" ]]; then
			echo "# HELP unheaded_daily_report_last_push_timestamp_seconds When the remote last took a daily report."
			echo "# TYPE unheaded_daily_report_last_push_timestamp_seconds gauge"
			echo "unheaded_daily_report_last_push_timestamp_seconds $pushed"
		fi
		if [[ -n "$hosts" ]]; then
			echo "# HELP unheaded_daily_report_hosts Hosts the last report taken speaks for; 0: it says that nothing is known."
			echo "# TYPE unheaded_daily_report_hosts gauge"
			echo "unheaded_daily_report_hosts $hosts"
		fi
	} >"$tmp" && chmod 0644 "$tmp" && mv -f "$tmp" "$metrics/daily_report.prom"
}

# shellcheck disable=SC2317,SC2329  # the EXIT trap
finish() {
	local rc=$?
	[[ -z "$work" ]] || rm -rf -- "$work"
	if ! write_metrics; then
		echo "daily-report: $metrics/daily_report.prom could not be written" >&2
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
	"$warden" report --key "$creds/report-key" --out "$1" \
		--status "${DAILY_REPORT_STATUS:-/var/lib/unheaded/warden/status.json}" \
		--max-status-age "${DAILY_REPORT_STATUS_AGE:-3m}" --wait "${DAILY_REPORT_STATUS_WAIT:-5m}"
}

# publish FILE: the only file of the only commit of the branch. git and ssh
# read no configuration but what is written here, talk to no agent, run no
# hook, and take only the pinned host key. The commit is made of the bytes and
# the day alone, so a second run of a day pushes the very same one.
publish() {
	local day err rc n=0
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
	while :; do
		n=$((n + 1))
		timeout -k 10 "$push_timeout" "${clean[@]}" git -C "$work/repo" push -q --force -- "$remote" "HEAD:refs/heads/$branch" >"$err" 2>&1 && return 0
		rc=$?
		[[ $rc -ne 124 && $rc -ne 137 ]] || echo "no answer in $push_timeout seconds" >>"$err"
		echo "daily-report: push $n of $tries was not taken" >&2
		complain "$err"
		((n < tries)) || return 1
		sleep "$retry_wait"
	done
}

# complain FILE: the end of what git and the other side said, in plain letters.
complain() { tail -n 5 -- "$1" | LC_ALL=C tr -cd '\40-\176\n' | cut -c1-200 | sed 's/^/daily-report:   /' >&2; }

report="$state/report.txt"
make_report "$report" || die 1 "there is no report to push"
publish "$report" || die 1 "the report was not pushed: whoever waits for it will say that it is missing"
pushed="$(date +%s)"
hosts="$(sed -n '1s/.*"hosts":\([0-9]\{1,3\}\)}$/\1/p' "$report")"
say "pushed"
