#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# llama-night.sh: the model for Zhen's overnight worker, on a host where
# llama-server is started by hand and not at boot. Starts it if it is not
# running, waits until the worker's user unit has run and ended, and stops it
# only if it started it. Run by unheaded-llama-night.service, as root.
#
# ZHEN_NIGHT_USER  whose user manager runs zhen-agentd-overnight.service (required)
set -u
U=${ZHEN_NIGHT_USER:?set ZHEN_NIGHT_USER in /etc/unheaded/llama-night.env} W=zhen-agentd-overnight.service M=unheaded-llama.service
show() { systemctl --user -M "$U@" show "$W" -p "$1" --value 2>/dev/null; }
running() { case "$(show ActiveState)" in active | activating | deactivating) return 0 ;; esac; return 1; }
[ -d /run/unheaded/modules/zhen ] || { echo "the Zhen module is off"; exit 0; }
if systemctl is-active -q "$M"; then echo "$M already runs: left alone"; exit 0; fi
last=$(show ExecMainStartTimestampMonotonic) || last=
[ -n "$last" ] || { echo "cannot ask $U's service manager about $W"; exit 1; }
systemctl start "$M" || exit 1
trap 'systemctl stop "$M"; echo "$M stopped"' EXIT
trap 'exit 0' TERM INT
echo "$M started for the night"
# A run that ends at once (no card, outside its window) is a run too: the
# start time says so, the state may not.
i=0
while [ "$(show ExecMainStartTimestampMonotonic)" = "$last" ]; do
	i=$((i + 1))
	[ "$i" -gt 60 ] && { echo "$W did not start"; exit 0; }
	sleep 10
done
while running; do sleep 15; done
