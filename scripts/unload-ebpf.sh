#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
# unload-ebpf.sh — Unload Unheaded eBPF programs from the kernel
#
# Usage: sudo ./scripts/unload-ebpf.sh
#
# It detaches only programs pinned under /sys/fs/bpf/unheaded: an XDP program
# or TC filter somebody else put on the interface stays.

set -euo pipefail

BPFFS_ROOT="/sys/fs/bpf/unheaded"
INTERFACE="${UNHEADED_INTERFACE:-eth0}"

RED='\033[0;31m'
GREEN='\033[0;32m'
NC='\033[0m'

log_info()  { echo -e "${GREEN}[INFO]${NC}  $*"; }
log_error() { echo -e "${RED}[ERROR]${NC} $*"; }

if [[ $EUID -ne 0 ]]; then
    log_error "Must be run as root (sudo)"
    exit 1
fi

# Detach XDP from interface
if ip link show "$INTERFACE" &>/dev/null; then
    ours=" "
    for pin in "$BPFFS_ROOT"/*/prog; do
        [[ -e "$pin" ]] || continue
        id="$(bpftool prog show pinned "$pin")"
        ours+="${id%%:*} "
    done

    xdp="$(ip -d link show dev "$INTERFACE" | sed -nE 's|.*prog/xdp id ([0-9]+).*|\1|p')"
    for id in $xdp; do
        if [[ "$ours" == *" $id "* ]]; then
            log_info "Detaching XDP program $id from ${INTERFACE}..."
            ip link set dev "$INTERFACE" xdp off
        else
            log_info "XDP program $id on ${INTERFACE} is not ours: left"
        fi
    done

    filters="$(tc filter show dev "$INTERFACE" ingress 2>/dev/null || true)" # no clsact: none
    removed=0
    while read -r pref id; do
        [[ -n "$id" && "$ours" == *" $id "* ]] || continue
        log_info "Removing TC filter pref $pref (program $id) from ${INTERFACE}..."
        tc filter del dev "$INTERFACE" ingress pref "$pref"
        removed=1
    done < <(sed -nE 's/.* pref ([0-9]+) .* id ([0-9]+).*/\1 \2/p' <<<"$filters")
    if [[ $removed -eq 1 && -z "$(tc filter show dev "$INTERFACE" ingress)$(tc filter show dev "$INTERFACE" egress)" ]]; then
        tc qdisc del dev "$INTERFACE" clsact
    fi
fi

# Remove pinned programs and maps
if [[ -d "$BPFFS_ROOT" ]]; then
    log_info "Removing pinned BPF objects from ${BPFFS_ROOT}..."
    rm -rf "${BPFFS_ROOT}"
    log_info "Pinned objects removed"
else
    log_info "No pinned objects found at ${BPFFS_ROOT}"
fi

log_info "eBPF programs unloaded"
