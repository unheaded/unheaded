#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# lab-netns.sh: a network namespace for one eBPF program to see its first
# packets in, with nothing of the host's in reach (hop-ebpf, ADR-125;
# compliance-ebpf, ADR-127).
#
# `up N` creates netns `lab<N>` with BOTH ends of one veth pair inside it:
#   steel<N>-n  the program's end: the loader attaches XDP here
#   steel<N>-h  the sender's end: `steel-echo monad-send --iface steel<N>-h`
# The names are the ones steel-echo accepts (steel<N>-h, steel<N>-n), so the
# lab traffic source needs no change. Nothing links the namespace to the root
# namespace: no interface, route, address or firewall rule is added there, and
# a packet a program drops or rewrites here was never going anywhere. The
# interfaces get no address beyond the kernel's own link-local one; frames are
# written to the link (AF_PACKET), not routed.
#
# upc0 (scripts/upc-netns.sh) is the UPC's and is not touched: this never
# creates, enters or removes a namespace that is not named lab<N>.
#
# Usage: lab-netns.sh up|down|status N    (N: 1 to 999; needs root; idempotent)
# Exit: 0 ok; 1 failure; 2 usage. `status` exits 1 when anything is missing.
# `down` refuses while unheaded-lab-netns@N.service is active (it owns lab<N>);
# LAB_NETNS_FORCE=1 overrides.
set -euo pipefail

usage() { echo "usage: $0 up|down|status N   (N: 1 to 999)" >&2; exit 2; }

[[ $# -eq 2 ]] || usage
ACTION="$1" N="$2"
[[ $N =~ ^[1-9][0-9]{0,2}$ ]] || usage

NS="lab${N}"
PROG_IF="steel${N}-n"
SEND_IF="steel${N}-h"

in_ns() { ip netns exec "$NS" "$@"; }

ns_exists() { ip netns list | awk '{print $1}' | grep -qx "$NS"; }

up() {
    ns_exists || ip netns add "$NS"
    in_ns ip link set lo up
    if ! in_ns ip link show "$PROG_IF" >/dev/null 2>&1; then
        in_ns ip link add "$PROG_IF" type veth peer name "$SEND_IF"
    fi
    in_ns ip link set "$PROG_IF" up
    in_ns ip link set "$SEND_IF" up
    echo "up: netns $NS, $PROG_IF (program) + $SEND_IF (sender), no link to the root namespace"
}

down() {
    # While the unit is active it owns the namespace; removing it by hand
    # leaves the unit "active" with nothing behind it. The unit's own ExecStop
    # runs while it is deactivating, so it passes this check.
    if [[ ${LAB_NETNS_FORCE:-0} != 1 ]] \
        && systemctl is-active --quiet "unheaded-lab-netns@${N}.service" 2>/dev/null; then
        echo "down: unheaded-lab-netns@${N}.service owns $NS; use systemctl stop unheaded-lab-netns@${N} (or LAB_NETNS_FORCE=1)" >&2
        exit 1
    fi
    if ns_exists; then
        ip netns del "$NS"
        echo "down: netns $NS removed (its interfaces and any program attached to them go with it)"
    else
        echo "down: netns $NS not present"
    fi
}

status() {
    local rc=0 i
    if ! ns_exists; then
        echo "netns $NS: absent"
        return 1
    fi
    echo "netns $NS: present"
    for i in "$PROG_IF" "$SEND_IF"; do
        if in_ns ip link show "$i" 2>/dev/null | grep -q 'state UP\|,UP'; then
            echo "  $i: up"
        else
            echo "  $i: missing or down"
            rc=1
        fi
    done
    # Anything but lo and the pair is a link out of the lab.
    local extra
    extra="$(in_ns ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//' \
        | grep -vx -e lo -e "$PROG_IF" -e "$SEND_IF" || true)"
    if [[ -n $extra ]]; then
        echo "  unexpected interface(s) in $NS: $(tr '\n' ' ' <<<"$extra")"
        rc=1
    fi
    return $rc
}

case "$ACTION" in
    up) up ;;
    down) down ;;
    status) status ;;
    *) usage ;;
esac
