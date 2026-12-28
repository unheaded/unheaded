#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# ci-status-textfile.sh: the ci-develop SLI (ADR-100 Phase 4, S-WELL-SPRING
# Step 179). Reads the latest GitHub Actions runs on develop from the public
# API (no token: the repository is public, 60 requests an hour is plenty at
# one call every 10 minutes) and writes, for huginn's textfile collector:
#
#   unheaded_ci_run_success{workflow="..."}        1 if that workflow's latest
#                                                  decided run succeeded, else 0
#   unheaded_ci_run_checked_timestamp_seconds      when this script last got an answer
#   unheaded_ci_run_finished_timestamp_seconds{workflow="<file>.yml"}
#                                                  when that workflow last finished
#                                                  a scheduled run (ADR-116)
#
# "Decided" skips runs still in progress and runs that were cancelled or
# skipped (a newer push cancels the older run; that is not a red build).
# A workflow with no decided run in the last 30 runs is left out. So is a run
# that is of no file under .github/workflows: the ones GitHub makes up
# (Dependabot's) have a number in their name, so each was a new series for
# good, and one that failed would be a red develop with no build broken.
#
# The finished time is asked apart, of scheduled runs alone and of every
# branch: a schedule runs on the default branch, and among the last 30 runs of
# develop a weekly one is rarely to be found. It says that the run happened,
# failed or not; whether it succeeded is the first series' business. Its
# label is the workflow's file under .github/workflows, the name the registry's
# workflow rows use (config/monitoring/expectations.yaml), and only such a file
# gets a line: runs GitHub makes up (Dependabot's) have a new name each time.
# A workflow with no finished scheduled run among those asked for has no line:
# "not known", never 0.
#
# The answer is an outside service's word, so it is held to bounds. A run
# dated ahead of now (beyond CI_STATUS_CLOCK_SKEW) is not believed: with it
# that workflow could never be late. A file name over 100 characters gets no
# line. More workflows than CI_STATUS_MAX_WORKFLOWS, or an answer over
# CI_STATUS_MAX_BYTES, is refused whole and the file is left as it was: huginn
# reads the first 64 KiB of a textfile, and the real lines must not fall off
# its end.
#
# When the API cannot be read the file is left as it was, so the checked
# timestamp ages and the SLO counts the data as stale (bad), never as green.
#
# Other repositories' scheduled jobs (CI_STATUS_EXTRA_REPOS; the one that waits
# for this host's daily report, wiki/Service-Warden.md) go into a file of their
# own, ci_status_extra.prom, under names of their own, because the ci-develop
# SLO reads every unheaded_ci_run_success there is:
#
#   unheaded_ci_extra_run_finished_timestamp_seconds{repo,workflow}
#   unheaded_ci_extra_run_success{repo,workflow}   1 if that scheduled run succeeded
#   unheaded_ci_extra_workflow_active{repo,workflow}   1 while GitHub runs the
#              workflow at all, 0 once it is switched off (after 60 days in
#              which nothing happened in the repository, or by a hand)
#
# Two questions a repository, held to the same bounds. When one does not answer,
# that whole file stays as it was and the exit code is 1; ci_status.prom is
# written before any of them is asked.
#
# Usage: ci-status-textfile.sh <dir>      writes <dir>/ci_status.prom
#   CI_STATUS_REPO    owner/repo (default unheaded/unheaded)
#   CI_STATUS_BRANCH  branch (default develop)
#   CI_STATUS_API     API base (default https://api.github.com; tests point it elsewhere)
#   CI_STATUS_SCHEDULED_RUNS  how many scheduled runs to ask for, 1 to 100
#                     (default 100: six weeks of two daily and three weekly ones)
#   CI_STATUS_CLOCK_SKEW      seconds a run's time may be ahead of this host's
#                     clock, 0 to 3600 (default 300)
#   CI_STATUS_MAX_WORKFLOWS   the most scheduled workflows one answer may name,
#                     1 to 1000 (default 64)
#   CI_STATUS_MAX_BYTES       the largest answer taken, 1000 to 64000000
#                     (default 4000000; 30 runs are about 400 kB)
#   CI_STATUS_EXTRA_REPOS     other public repositories, owner/repo, at most 3 (the
#                     API answers 60 questions an hour without a token),
#                     separated by spaces (default none)
#   CI_STATUS_NOW     the clock in Unix seconds, for the test
set -euo pipefail

dir="${1:?usage: ci-status-textfile.sh <textfile dir>}"
repo="${CI_STATUS_REPO:-unheaded/unheaded}"
branch="${CI_STATUS_BRANCH:-develop}"
api="${CI_STATUS_API:-https://api.github.com}"
scheduled="${CI_STATUS_SCHEDULED_RUNS:-100}"
command -v jq >/dev/null || { echo "ci-status: jq is required" >&2; exit 2; }
if ! [[ "$scheduled" =~ ^[0-9]{1,3}$ ]] || ((10#$scheduled < 1 || 10#$scheduled > 100)); then
    echo "ci-status: CI_STATUS_SCHEDULED_RUNS $scheduled is not a number from 1 to 100" >&2
    exit 2
fi
scheduled=$((10#$scheduled))
# number NAME VALUE MIN MAX: a setting that is a whole number inside its bounds.
number() {
    if ! [[ "$2" =~ ^[0-9]{1,10}$ ]] || ((10#$2 < $3 || 10#$2 > $4)); then
        echo "ci-status: $1 $2 is not a number from $3 to $4" >&2
        exit 2
    fi
    printf '%s' "$((10#$2))"
}
skew="$(number CI_STATUS_CLOCK_SKEW "${CI_STATUS_CLOCK_SKEW:-300}" 0 3600)" || exit 2
max_workflows="$(number CI_STATUS_MAX_WORKFLOWS "${CI_STATUS_MAX_WORKFLOWS:-64}" 1 1000)" || exit 2
max_bytes="$(number CI_STATUS_MAX_BYTES "${CI_STATUS_MAX_BYTES:-4000000}" 1000 64000000)" || exit 2
now="$(number CI_STATUS_NOW "${CI_STATUS_NOW:-$(date +%s)}" 0 9999999999)" || exit 2
# taken NAME BODY: an answer over the limit is refused, the file stays. curl
# is given the limit too, but holds to it only when the server says the size.
taken() {
    if ((${#2} > max_bytes)); then
        echo "ci-status: the $1 answer is ${#2} bytes, over CI_STATUS_MAX_BYTES $max_bytes; leaving ${dir}/ci_status.prom as it was" >&2
        exit 1
    fi
}
[[ "$repo" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo "ci-status: CI_STATUS_REPO $repo is not owner/repo" >&2; exit 2; }
[[ "$branch" =~ ^[A-Za-z0-9_./-]+$ ]] || { echo "ci-status: CI_STATUS_BRANCH $branch is not a branch name" >&2; exit 2; }
read -ra extra <<<"${CI_STATUS_EXTRA_REPOS:-}"
((${#extra[@]} <= 3)) || { echo "ci-status: CI_STATUS_EXTRA_REPOS names more than 3 repositories" >&2; exit 2; }
for r in "${extra[@]}"; do
    [[ "$r" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] || { echo "ci-status: CI_STATUS_EXTRA_REPOS: $r is not owner/repo" >&2; exit 2; }
done
mkdir -p "$dir"

body="$(curl -fsS -m 20 --max-filesize "$max_bytes" -H 'Accept: application/vnd.github+json' \
    "${api}/repos/${repo}/actions/runs?branch=${branch}&per_page=30")" || {
    echo "ci-status: GitHub API unreachable; leaving ${dir}/ci_status.prom as it was" >&2
    exit 1
}
taken branch "$body"

# One line per workflow: its latest decided run, as a Prometheus sample.
# Label values are escaped (backslash, quote, newline) so a workflow name
# cannot break the line.
samples="$(printf '%s' "$body" | jq -r '
  [.workflow_runs[]? | select(.status == "completed" and (.conclusion | IN("cancelled", "skipped") | not))
    | select((.path // "") | test("^\\.github/workflows/[A-Za-z0-9._-]{1,100}\\.ya?ml$"))]
  | group_by(.name)[]
  | max_by(.created_at)
  | "unheaded_ci_run_success{workflow=\"\(.name | gsub("\\\\"; "\\\\") | gsub("\""; "\\\"") | gsub("\n"; " "))\"} \(if .conclusion == "success" then 1 else 0 end)"
')" || { echo "ci-status: unexpected API answer; leaving the file as it was" >&2; exit 1; }
[[ -n "$samples" ]] || { echo "ci-status: no decided runs on ${branch}; leaving the file as it was" >&2; exit 1; }

# When each scheduled workflow last finished a scheduled run. No answer, or
# one that is not the API's, leaves the file as it was, like the first.
sbody="$(curl -fsS -m 20 --max-filesize "$max_bytes" -H 'Accept: application/vnd.github+json' \
    "${api}/repos/${repo}/actions/runs?event=schedule&status=completed&per_page=${scheduled}")" || {
    echo "ci-status: GitHub API unreachable for the scheduled runs; leaving ${dir}/ci_status.prom as it was" >&2
    exit 1
}
taken scheduled "$sbody"
finished="$(printf '%s' "$sbody" | jq -r --argjson latest "$((now + skew))" '
  if (.workflow_runs | type) != "array" then error("no workflow_runs") else . end
  | [.workflow_runs[]
     | select(.event == "schedule" and .status == "completed" and (.conclusion | IN("cancelled", "skipped") | not))
     | select((.path // "") | test("^\\.github/workflows/[A-Za-z0-9._-]{1,100}\\.ya?ml$"))
     | {file: (.path | sub("^\\.github/workflows/"; "")), at: (.updated_at | try fromdateiso8601 catch null)}
     | select(.at != null and .at <= $latest)]
  | group_by(.file)[]
  | max_by(.at)
  | "unheaded_ci_run_finished_timestamp_seconds{workflow=\"\(.file)\"} \(.at)"
')" || { echo "ci-status: unexpected API answer for the scheduled runs; leaving the file as it was" >&2; exit 1; }
if [[ -n "$finished" ]] && (($(grep -c . <<<"$finished") > max_workflows)); then
    echo "ci-status: the scheduled answer names $(grep -c . <<<"$finished") workflows, over CI_STATUS_MAX_WORKFLOWS $max_workflows; leaving ${dir}/ci_status.prom as it was" >&2
    exit 1
fi

# What a killed run of this account left there goes after an hour.
find "${dir}/" -maxdepth 1 -type f -user "$(id -u)" -name ".ci_status.*" -mmin +60 -delete 2>/dev/null || true
tmp="$(mktemp "${dir}/.ci_status.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
{
    echo "# HELP unheaded_ci_run_success 1 if the workflow's latest decided run on ${branch} succeeded"
    echo "# TYPE unheaded_ci_run_success gauge"
    printf '%s\n' "$samples"
    echo "# HELP unheaded_ci_run_checked_timestamp_seconds When the CI status was last read"
    echo "# TYPE unheaded_ci_run_checked_timestamp_seconds gauge"
    echo "unheaded_ci_run_checked_timestamp_seconds $now"
    echo "# HELP unheaded_ci_run_finished_timestamp_seconds When the workflow last finished a scheduled run, failed or not"
    echo "# TYPE unheaded_ci_run_finished_timestamp_seconds gauge"
    [[ -z "$finished" ]] || printf '%s\n' "$finished"
} > "$tmp"
chmod 0644 "$tmp"
mv -fT "$tmp" "${dir}/ci_status.prom"
trap - EXIT

# The other repositories, after this one's answer is safe on disk.
if ((${#extra[@]} == 0)); then
    rm -f "${dir}/ci_status_extra.prom" # nobody asks any more: no old answer stays
    exit 0
fi
left="leaving ${dir}/ci_status_extra.prom as it was"
runs="" # one line a workflow: repo, file, when it finished, 1 or 0
states="" # one line a workflow: repo, file, 1 or 0
for r in "${extra[@]}"; do
    xbody="$(curl -fsS -m 20 --max-filesize "$max_bytes" -H 'Accept: application/vnd.github+json' \
        "${api}/repos/${r}/actions/runs?event=schedule&status=completed&per_page=${scheduled}")" || {
        echo "ci-status: GitHub API unreachable for ${r}; ${left}" >&2
        exit 1
    }
    ((${#xbody} <= max_bytes)) || { echo "ci-status: the answer for ${r} is over CI_STATUS_MAX_BYTES; ${left}" >&2; exit 1; }
    more="$(printf '%s' "$xbody" | jq -r --arg repo "$r" --argjson latest "$((now + skew))" '
      if (.workflow_runs | type) != "array" then error("no workflow_runs") else . end
      | [.workflow_runs[]
         | select(.event == "schedule" and .status == "completed" and (.conclusion | IN("cancelled", "skipped") | not))
         | select((.path // "") | test("^\\.github/workflows/[A-Za-z0-9._-]{1,100}\\.ya?ml$"))
         | {file: (.path | sub("^\\.github/workflows/"; "")), at: (.updated_at | try fromdateiso8601 catch null), ok: (if .conclusion == "success" then 1 else 0 end)}
         | select(.at != null and .at <= $latest)]
      | group_by(.file)[]
      | max_by(.at)
      | "\($repo) \(.file) \(.at) \(.ok)"
    ')" || { echo "ci-status: unexpected API answer for ${r}; ${left}" >&2; exit 1; }
    [[ -z "$more" ]] || runs+="$more"$'\n'
    # Every word but "active" is a workflow that does not run: one GitHub
    # thinks of later must not read as well.
    xbody="$(curl -fsS -m 20 --max-filesize "$max_bytes" -H 'Accept: application/vnd.github+json' \
        "${api}/repos/${r}/actions/workflows?per_page=100")" || {
        echo "ci-status: GitHub API unreachable for the workflows of ${r}; ${left}" >&2
        exit 1
    }
    ((${#xbody} <= max_bytes)) || { echo "ci-status: the workflows of ${r} are over CI_STATUS_MAX_BYTES; ${left}" >&2; exit 1; }
    more="$(printf '%s' "$xbody" | jq -r --arg repo "$r" '
      if (.workflows | type) != "array" then error("no workflows") else . end
      | .workflows[]
      | select(.state != "deleted" and ((.path // "") | test("^\\.github/workflows/[A-Za-z0-9._-]{1,100}\\.ya?ml$")))
      | "\($repo) \(.path | sub("^\\.github/workflows/"; "")) \(if .state == "active" then 1 else 0 end)"
    ')" || { echo "ci-status: unexpected API answer for the workflows of ${r}; ${left}" >&2; exit 1; }
    [[ -z "$more" ]] || states+="$more"$'\n'
done
if (($(grep -c . <<<"$runs") > max_workflows || $(grep -c . <<<"$states") > max_workflows)); then
    echo "ci-status: the other repositories name more workflows than CI_STATUS_MAX_WORKFLOWS ${max_workflows}; ${left}" >&2
    exit 1
fi
find "${dir}/" -maxdepth 1 -type f -user "$(id -u)" -name ".ci_status_extra.*" -mmin +60 -delete 2>/dev/null || true
tmp="$(mktemp "${dir}/.ci_status_extra.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
{
    echo "# HELP unheaded_ci_extra_run_finished_timestamp_seconds When a scheduled job of another repository last finished, failed or not"
    echo "# TYPE unheaded_ci_extra_run_finished_timestamp_seconds gauge"
    while read -r r file at _; do [[ -z "$r" ]] || echo "unheaded_ci_extra_run_finished_timestamp_seconds{repo=\"$r\",workflow=\"$file\"} $at"; done <<<"$runs"
    echo "# HELP unheaded_ci_extra_run_success 1 if that run succeeded"
    echo "# TYPE unheaded_ci_extra_run_success gauge"
    while read -r r file _ ok; do [[ -z "$r" ]] || echo "unheaded_ci_extra_run_success{repo=\"$r\",workflow=\"$file\"} $ok"; done <<<"$runs"
    echo "# HELP unheaded_ci_extra_workflow_active 1 while GitHub runs that workflow, 0 once it is switched off"
    echo "# TYPE unheaded_ci_extra_workflow_active gauge"
    while read -r r file ok; do [[ -z "$r" ]] || echo "unheaded_ci_extra_workflow_active{repo=\"$r\",workflow=\"$file\"} $ok"; done <<<"$states"
} > "$tmp"
chmod 0644 "$tmp"
mv -fT "$tmp" "${dir}/ci_status_extra.prom"
trap - EXIT
