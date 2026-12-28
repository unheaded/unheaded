#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Copies every ref of the working repository to a bare repository on east
# (FND-005): commits that are not on GitHub yet exist on west's disk only.
#
# It is a push of all refs, not `git push --mirror`: a ref deleted or
# rewritten on west stays recoverable on east. Nothing is pruned, the bare
# repo refuses deletions (receive.denyDeletes), and its reflogs never expire,
# so the tip a force-push replaced (a re-signed branch) is still there.
# Working-tree changes that are not committed are not covered.
#
#   GIT_MIRROR_DEST=govan@east:backups/unheaded.git scripts/backup/git-mirror.sh init
#   GIT_MIRROR_DEST=... scripts/backup/git-mirror.sh push    # what the timer runs
#   GIT_MIRROR_DEST=... scripts/backup/git-mirror.sh check   # exit 1 if east lags
#
# GIT_MIRROR_REPO defaults to the repository this script is in. With
# GIT_MIRROR_METRICS set to a directory, push writes
# unheaded_git_mirror_last_success_timestamp_seconds there (Huginn textfile).
#
# Keeping everything forever must not mean growing without bound: push
# fails (the unit goes red) once the mirror passes GIT_MIRROR_MAX_MB
# (default 2048 MiB; the repository's .git was ~200 MiB on 2026-10-22).
set -euo pipefail

REPO="${GIT_MIRROR_REPO:-$(cd "$(dirname "$0")/../.." && pwd)}"
DEST="${GIT_MIRROR_DEST:?set GIT_MIRROR_DEST (user@host:path/repo.git, or a local path)}"
METRICS="${GIT_MIRROR_METRICS:-}"
MAX_MB="${GIT_MIRROR_MAX_MB:-2048}"
[[ "$MAX_MB" =~ ^[1-9][0-9]*$ ]] || { echo "[git-mirror] GIT_MIRROR_MAX_MB must be a positive integer: $MAX_MB" >&2; exit 2; }
export GIT_SSH_COMMAND="${GIT_SSH_COMMAND:-ssh -o BatchMode=yes -o ConnectTimeout=15}"

git -C "$REPO" rev-parse --git-dir >/dev/null 2>&1 || { echo "[git-mirror] not a git repository: $REPO" >&2; exit 2; }

# The bare repository's settings, applied by init. Kept here so check can
# confirm east was not set up some other way.
BARE_SETTINGS=(
	"core.logAllRefUpdates always"
	"gc.reflogExpire never"
	"gc.reflogExpireUnreachable never"
	"receive.denyDeletes true"
	"receive.denyNonFastForwards false"
	"receive.fsckObjects true"
)

# Run a command in the destination: over ssh for host:path, locally otherwise.
on_dest() {
	if [[ "$DEST" == *:* && "$DEST" != /* ]]; then
		local host="${DEST%%:*}" path="${DEST#*:}"
		# shellcheck disable=SC2029 # path and args are expanded here on purpose
		ssh -o BatchMode=yes -o ConnectTimeout=15 "$host" "cd $(printf '%q' "$path") && $(printf '%q ' "$@")"
	else
		(cd "$DEST" && "$@")
	fi
}

cmd_init() {
	if [[ "$DEST" == *:* && "$DEST" != /* ]]; then
		local host="${DEST%%:*}" path="${DEST#*:}"
		ssh -o BatchMode=yes -o ConnectTimeout=15 "$host" "git init --quiet --bare $(printf '%q' "$path")"
	else
		git init --quiet --bare "$DEST"
	fi
	local kv
	for kv in "${BARE_SETTINGS[@]}"; do
		# shellcheck disable=SC2086 # "key value" splits into two arguments
		on_dest git config $kv
	done
	echo "[git-mirror] bare repository ready: $DEST"
}

cmd_push() {
	local lock="${XDG_RUNTIME_DIR:-/tmp}/unheaded-git-mirror.lock"
	exec 9>"$lock"
	flock -n 9 || { echo "[git-mirror] another run holds $lock; skipping"; exit 0; }
	# Fail on a destination nobody initialised, rather than pushing into a
	# repository whose reflogs expire.
	local kv
	for kv in "${BARE_SETTINGS[@]}"; do
		local key="${kv%% *}" want="${kv#* }" got
		got="$(on_dest git config --get "$key" || true)"
		[[ "$got" == "$want" ]] || { echo "[git-mirror] $DEST has $key='$got', want '$want': run init" >&2; exit 1; }
	done
	git -C "$REPO" push --quiet --force "$DEST" '+refs/*:refs/*'
	local now size_mb
	now="$(date +%s)"
	size_mb="$(on_dest du -sm . | cut -f1)"
	echo "[git-mirror] $(git -C "$REPO" for-each-ref | wc -l) refs -> $DEST (${size_mb} MiB)"
	if ((size_mb > MAX_MB)); then
		echo "[git-mirror] FAIL: $DEST is ${size_mb} MiB, over GIT_MIRROR_MAX_MB=${MAX_MB}; find out what grew before raising it" >&2
		exit 1
	fi
	if [[ -n "$METRICS" ]]; then
		# Other accounts write in that directory: a name nobody could take before.
		local tmp
		# What a killed run of this account left there goes after an hour.
		find "$METRICS/" -maxdepth 1 -type f -user "$(id -u)" -name ".git_mirror.prom.*" -mmin +60 -delete 2>/dev/null || true
		tmp="$(mktemp "$METRICS/.git_mirror.prom.XXXXXXXX")"
		# shellcheck disable=SC2064 # the name is fixed now, on purpose
		trap "rm -f -- '$tmp'" EXIT
		printf '# HELP unheaded_git_mirror_last_success_timestamp_seconds Last push of every repository ref to east (FND-005).\n# TYPE unheaded_git_mirror_last_success_timestamp_seconds gauge\nunheaded_git_mirror_last_success_timestamp_seconds %s\n' "$now" >"$tmp"
		chmod 0644 "$tmp"
		mv -fT "$tmp" "$METRICS/git_mirror.prom"
		trap - EXIT
	fi
}

# Every local ref must be on east at the same commit. Refs only east has
# (deleted or renamed here) are fine: that is the point.
cmd_check() {
	local remote refs missing=0 name sha
	remote="$(git -C "$REPO" ls-remote "$DEST")"
	refs="$(git -C "$REPO" for-each-ref --format='%(objectname) %(refname)')" && [[ -n "$refs" ]] ||
		{ echo "[git-mirror] FAIL: cannot list the refs of $REPO" >&2; return 1; }
	while read -r sha name; do
		if ! grep -qxF "$sha	$name" <<<"$remote"; then
			echo "[git-mirror] behind: $name ($(git -C "$REPO" log -1 --format='%cr' "$sha"))"
			missing=$((missing + 1))
		fi
	done <<<"$refs"
	if [[ $missing -gt 0 ]]; then
		echo "[git-mirror] FAIL: $missing ref(s) not on $DEST at west's commit" >&2
		return 1
	fi
	echo "[git-mirror] PASS: every ref is on $DEST"
}

case "${1:-push}" in
init) cmd_init ;;
push) cmd_push ;;
check) cmd_check ;;
*) echo "usage: $0 [init|push|check]" >&2; exit 2 ;;
esac
