#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# zhen-dev.sh — the Zhen web UI from this checkout, without units.
#
#   scripts/zhen-dev.sh [-gated] [--dry-run]
#
# Starts what does not run yet:
#   bin/zhen-app       the app, on $XDG_RUNTIME_DIR/unheaded-zhen/app/app.sock
#   bin/zhen-ui-front  TLS 1.3 with hybrid key exchange on 127.0.0.1:20103,
#                      in front of that socket (make build-zhen builds both)
#   -gated: bin/release/zhen-agentd on 127.0.0.1:20111 (make binaries). Without
#   a daemon chat and every change answer 503.
# llama-server and vor are checked, and how to start them is said; the app runs
# without them. --dry-run prints what would be started and starts nothing.
#
# Units win: what an active unit runs is left alone, and so is a port or a
# socket that already answers. Each process started has a PID file in
# $XDG_RUNTIME_DIR/unheaded-zhen/, and the last lines say how to stop it.
#
# Login. The front does it, when AUTH_ISSUER_URL is set
# (deploy/systemd/zhen-ui-front.env.example lists what else it needs; here
# AUTH_KEY_FILE too). The app believes the front only if it runs as another
# account, so the front gets one of this account's subordinate ids (/etc/subuid)
# in a user namespace. Where that cannot be had both run as you, and every route
# but the page and /health answers 401.
#
# Settings: ZHEN_UI_LISTEN (127.0.0.1:20103), ZHEN_UI_METRICS
# (127.0.0.1:20112), UNHEADED_TLS_CERT and UNHEADED_TLS_KEY_FILE (default: the
# pair of `scripts/gen-dev-certs.sh zhen-ui-front`), and every setting of the
# app (wiki/Zhen-AI.md, "The web app").
#
# Exit: 0 running (or printed), 1 something is missing or did not start, 2 usage.

set -euo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
gated=0
dry=0
for arg in "$@"; do
	case "$arg" in
	-gated | --gated) gated=1 ;;
	--dry-run) dry=1 ;;
	-h | --help)
		sed -n '5,34p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	*)
		echo "usage: zhen-dev.sh [-gated] [--dry-run]" >&2
		exit 2
		;;
	esac
done

state="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/unheaded-zhen"
sockdir="$state/app"
socket="$sockdir/app.sock"
listen="${ZHEN_UI_LISTEN:-127.0.0.1:20103}"
metrics="${ZHEN_UI_METRICS:-127.0.0.1:20112}"
vor="${VOR_URL:-http://127.0.0.1:20110}"
model="${ZHEN_INFERENCE_URL:-http://127.0.0.1:8081}"
cert="${UNHEADED_TLS_CERT:-$REPO/configs/certs/dev/zhen-ui-front/zhen-ui-front.pem}"
key="${UNHEADED_TLS_KEY_FILE:-$REPO/configs/certs/dev/zhen-ui-front/zhen-ui-front-key.pem}"
stops=()

unit_active() { systemctl is-active --quiet "$1" 2>/dev/null; }
port_bound() { ss -lntH 2>/dev/null | awk -v p=":${1##*:}" '{ n = length($4) - length(p) + 1; if (n > 0 && substr($4, n) == p) f = 1 } END { exit !f }'; }
answers() { curl -sf -o /dev/null --max-time 3 "$@"; }

# The front as another account: a user namespace where this account is 0 and the
# front is 1, a subordinate id. It may read this account's files (its
# certificate and key) and is in the group of the socket's directory.
namespace=(unshare --user --map-root-user --map-auto --)
other=("${namespace[@]}" setpriv --reuid 1 --regid 1 --clear-groups "--inh-caps=-all,+dac_override" "--ambient-caps=-all,+dac_override" "--bounding-set=-all,+dac_override")
can_split() { command -v setpriv >/dev/null && "${other[@]}" true 2>/dev/null; }

# started NAME PROGRAM: the PID of an earlier run, if it is still that program.
started() {
	local pid
	pid="$(cat "$state/$1.pid" 2>/dev/null)" || return 1
	[[ "$pid" =~ ^[0-9]+$ && "$(tr '\0' '\n' 2>/dev/null <"/proc/$pid/cmdline" | head -n 1)" == "$2" ]]
}

# left NAME PROGRAM UNIT: how to stop what this run did not start.
left() {
	if unit_active "$3"; then
		stops+=("sudo systemctl stop $3")
	elif started "$1" "$2"; then
		stops+=("kill \$(cat $state/$1.pid)")
	fi
}

# start NAME COMMAND...: in the background, with a PID file and a durable log.
start() {
	local name=$1 log
	shift
	echo "start $name: $*"
	[ "$dry" = 0 ] || return 0
	log="$("$REPO/scripts/lib/logpath.sh" zhen "$name.log")"
	nohup "$@" >"$log" 2>&1 </dev/null &
	printf '%s\n' "$!" >"$state/$name.pid"
	stops+=("kill \$(cat $state/$name.pid)")
	echo "  PID $!, log $log"
}

# wait_for NAME CURL-ARGS...: until it answers, 10 s at most.
wait_for() {
	local name=$1 pid
	shift
	[ "$dry" = 0 ] || return 0
	pid="$(cat "$state/$name.pid")"
	for _ in $(seq 50); do
		answers "$@" && return 0
		kill -0 "$pid" 2>/dev/null || break
		sleep 0.2
	done
	echo "$name does not answer; the end of its log:" >&2
	tail -n 3 "$("$REPO/scripts/lib/logpath.sh" zhen "$name.log")" >&2
	exit 1
}

need() { # need FILE HOW
	[ -r "$1" ] || {
		echo "missing: $1. $2" >&2
		[ "$dry" = 1 ] || exit 1
	}
}

# ── what the app calls ───────────────────────────────────────────────────
if answers "$model/health"; then
	echo "llama-server: up at $model"
else
	echo "llama-server: not at $model. Start it: sudo systemctl start unheaded-llama, or scripts/switch-model.sh <key>"
fi
if answers "$vor/api/health"; then
	echo "vor: up at $vor"
else
	echo "vor: not at $vor. Start it: sudo systemctl start unheaded-vor, or vor serve 20110"
fi

[ "$dry" = 1 ] || install -d -m 0700 "$state"

# ── zhen-agentd ──────────────────────────────────────────────────────────
agentd="$REPO/bin/release/zhen-agentd"
if unit_active zhen-agentd.service || port_bound 20111; then
	echo "zhen-agentd: running on 20111, left alone"
	left zhen-agentd "$agentd" zhen-agentd.service
elif [ "$gated" = 1 ]; then
	need "$agentd" "Build it: make binaries"
	# The limits are the unit's: with the defaults of the program (5 and 10) the
	# app alone (ZHEN_CALLS_PER_SECOND) would be refused.
	# It runs with the auth this environment has (wiki/Service-Auth.md) and
	# without any only on loopback, where nobody is logged in.
	auth=()
	if [ -n "${AUTH_ISSUER_URL:-}" ]; then
		export AUTH_OIDC_ISSUER_URL="${AUTH_OIDC_ISSUER_URL:-$AUTH_ISSUER_URL}"
		export ZHEN_UI_FRONTS="${ZHEN_UI_FRONTS:-zhen-ui-front}" AUTH_ALLOW_CALLERS="${AUTH_ALLOW_CALLERS:-zhen-ui-front}"
	fi
	if [ -n "${AUTH_API_KEYS:-}${AUTH_API_KEY_FILE:-}${AUTH_OIDC_ISSUER_URL:-}" ]; then
		export AUTH_ENABLED=true
	else
		auth=(-no-auth)
	fi
	start zhen-agentd "$agentd" -host 127.0.0.1 -port 20111 -rate-limit 10 -rate-burst 25 -project-root "$REPO" "${auth[@]}"
	wait_for zhen-agentd http://127.0.0.1:20111/health
else
	echo "zhen-agentd: not running; chat and every change answer 503 (-gated starts it)"
fi

# ── the app ──────────────────────────────────────────────────────────────
split=0
if can_split; then split=1; fi
if unit_active unheaded-zhen-app.service; then
	socket=/run/unheaded-zhen-ui/app.sock
	echo "zhen-app: unheaded-zhen-app.service runs it, left alone"
	left zhen-app "$REPO/bin/zhen-app" unheaded-zhen-app.service
elif answers --unix-socket "$socket" http://localhost/health; then
	echo "zhen-app: answers on $socket, left alone"
	left zhen-app "$REPO/bin/zhen-app" unheaded-zhen-app.service
else
	need "$REPO/bin/zhen-app" "Build it: make build-zhen-app"
	if [ "$dry" = 0 ]; then
		install -d -m 0700 "$sockdir"
		if [ "$split" = 1 ]; then
			# As on a host (deploy/tmpfiles.d/unheaded-zhen-ui.conf): the group is
			# the front's own, and the socket is born in it.
			# shellcheck disable=SC2016 # the inner shell's own arguments
			"${namespace[@]}" sh -c 'chgrp 1 "$1" && chmod 2750 "$1"' sh "$sockdir"
		fi
	fi
	start zhen-app env ZHEN_PROJECT_ROOT="${ZHEN_PROJECT_ROOT:-$REPO}" "$REPO/bin/zhen-app" --socket "$socket"
	wait_for zhen-app --unix-socket "$socket" http://localhost/health
fi

# ── the front ────────────────────────────────────────────────────────────
if unit_active unheaded-zhen-ui-front.service; then
	echo "zhen-ui-front: unheaded-zhen-ui-front.service runs it, left alone; it is in front of /run/unheaded-zhen-ui/app.sock"
	left zhen-ui-front "$REPO/bin/zhen-ui-front" unheaded-zhen-ui-front.service
elif port_bound "$listen"; then
	echo "zhen-ui-front: $listen is taken, left alone"
	left zhen-ui-front "$REPO/bin/zhen-ui-front" unheaded-zhen-ui-front.service
else
	need "$REPO/bin/zhen-ui-front" "Build it: make build-zhen-ui-front"
	need "$cert" "Make the pair: scripts/gen-dev-certs.sh zhen-ui-front"
	need "$key" "Make the pair: scripts/gen-dev-certs.sh zhen-ui-front"
	as=()
	if [ "$split" = 1 ]; then
		as=("${other[@]}")
	else
		echo "no second account for the front (it needs unshare, setpriv, newuidmap and a line in /etc/subuid): nobody can be logged in"
	fi
	[ -n "${AUTH_ISSUER_URL:-}" ] || echo "AUTH_ISSUER_URL is not set: nobody can log in, and every route but the page and /health answers 401"
	start zhen-ui-front "${as[@]}" env UNHEADED_TLS_CERT="$cert" UNHEADED_TLS_KEY_FILE="$key" \
		"$REPO/bin/zhen-ui-front" --listen "$listen" --socket "$socket" --metrics "$metrics"
	wait_for zhen-ui-front "http://$metrics/ready"
fi

[ "$dry" = 0 ] || exit 0
echo
echo "Browse: https://localhost:${listen##*:} (the client must offer X25519MLKEM768: a current browser, curl on OpenSSL 3.5)"
echo "Ready:  $(curl -s --max-time 3 "http://$metrics/app/ready" || echo "no answer at http://$metrics/app/ready")"
echo "Stop:"
if [ "${#stops[@]}" -gt 0 ]; then
	printf '  %s\n' "${stops[@]}"
else
	echo "  nothing here was started by this script or by a unit it knows"
fi
