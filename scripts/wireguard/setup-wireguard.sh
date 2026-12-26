#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
# setup-wireguard.sh — Deploy WireGuard IPv6 overlay between WEST and EAST
# Phase 2: S77 Age 2 Acceleration — WireGuard IPv6 Overlay
#
#   scripts/wireguard/setup-wireguard.sh              # deploy where the overlay is missing on a host
#   scripts/wireguard/setup-wireguard.sh --redeploy   # also when wg0 is up on both hosts but silent
#
# Run on west. New keys and a new PSK replace the ones both hosts have, so it
# changes nothing until east has answered over SSH, and does nothing when the
# overlay works. The previous wg0.conf stays beside the new one as
# wg0.conf.previous. Keys exist outside /etc/wireguard only in a private
# directory that is removed on exit.
# EAST_SSH: ssh target for east (default govan@east; the alias picks the key).
set -euo pipefail
umask 077

###############################################################################
# Configuration
###############################################################################
WEST_P2P="192.168.13.2"
EAST_P2P="192.168.13.1"
WG_PORT=51820
WG_IFACE="wg0"
WEST_WG_ADDR="fd00:dead:beef::1/64"
EAST_WG_ADDR="fd00:dead:beef::2/64"
EAST_SSH="${EAST_SSH:-govan@east}"
REDEPLOY=false

###############################################################################
# Helpers
###############################################################################
log()  { printf '[%s] %s\n' "$(date '+%H:%M:%S')" "$*"; }
die()  { log "FATAL: $*"; exit 1; }
ok()   { log "OK: $*"; }
warn() { log "WARN: $*"; }

on_east() { ssh -o ConnectTimeout=5 -o BatchMode=yes "$EAST_SSH" "$1"; }

check_deps() {
    for cmd in wg ssh ping6; do
        command -v "$cmd" >/dev/null 2>&1 || die "Missing dependency: $cmd"
    done
    on_east "sudo -n true" || die "no SSH login with sudo on ${EAST_SSH}; nothing changed"
}

###############################################################################
# Idempotency check
###############################################################################
east_has_wg() {
    local rc=0
    on_east "ip link show ${WG_IFACE}" >/dev/null 2>&1 || rc=$?
    # 255 is ssh's own failure: it says nothing about the interface.
    [ "$rc" -ne 255 ] || die "lost SSH to ${EAST_SSH}; nothing changed"
    [ "$rc" -eq 0 ]
}

check_already_running() {
    local west_up=false east_up=false

    if ip link show "$WG_IFACE" >/dev/null 2>&1; then
        west_up=true
        log "WEST wg0 already exists"
    fi
    if east_has_wg; then
        east_up=true
        log "EAST wg0 already exists"
    fi

    if $west_up && $east_up; then
        log "WireGuard already configured on both hosts"
        log "Verifying connectivity..."
        if ping6 -c 1 -W 2 "fd00:dead:beef::2" >/dev/null 2>&1; then
            ok "IPv6 overlay fully operational — nothing to do"
            exit 0
        fi
        $REDEPLOY || die "wg0 is up on both hosts but east does not answer; check the link first, --redeploy replaces the keys on both"
        teardown_existing
    elif $west_up || $east_up; then
        warn "Partial deployment detected — tearing down and redeploying"
        teardown_existing
    fi
}

teardown_existing() {
    log "Tearing down existing WireGuard configuration..."
    sudo wg-quick down "$WG_IFACE" 2>/dev/null || true
    on_east "sudo wg-quick down ${WG_IFACE}" 2>/dev/null || true
}

###############################################################################
# Key generation
###############################################################################
generate_keys() {
    log "Generating WireGuard keypairs..."
    wg genkey > "${WORK}/west_private"
    wg pubkey < "${WORK}/west_private" > "${WORK}/west_public"
    wg genkey > "${WORK}/east_private"
    wg pubkey < "${WORK}/east_private" > "${WORK}/east_public"
    wg genpsk > "${WORK}/preshared"
    ok "Keys generated"
}

###############################################################################
# Config generation
###############################################################################
generate_configs() {
    log "Generating WireGuard configurations..."

    local west_priv east_priv west_pub east_pub psk
    west_priv=$(cat "${WORK}/west_private")
    east_priv=$(cat "${WORK}/east_private")
    west_pub=$(cat "${WORK}/west_public")
    east_pub=$(cat "${WORK}/east_public")
    psk=$(cat "${WORK}/preshared")

    # WEST config (local host — 192.168.13.2)
    cat > "${WORK}/wg0-west.conf" <<EOF
# WireGuard config for WEST (${WEST_P2P})
# Unheaded S77 — IPv6 overlay fd00:dead:beef::/48
[Interface]
PrivateKey = ${west_priv}
Address = ${WEST_WG_ADDR}
ListenPort = ${WG_PORT}
PostUp = ip -6 route add fd00:dead:beef::/48 dev %i; sysctl -w net.ipv6.conf.all.forwarding=1; sysctl -w net.ipv6.conf.%i.forwarding=1
PostDown = ip -6 route del fd00:dead:beef::/48 dev %i; sysctl -w net.ipv6.conf.%i.forwarding=0

[Peer]
# EAST
PublicKey = ${east_pub}
PresharedKey = ${psk}
AllowedIPs = fd00:dead:beef::2/128, fd00:dead:beef:0:2::/80
Endpoint = ${EAST_P2P}:${WG_PORT}
PersistentKeepalive = 25
EOF

    # EAST config (remote host — 192.168.13.1)
    cat > "${WORK}/wg0-east.conf" <<EOF
# WireGuard config for EAST (${EAST_P2P})
# Unheaded S77 — IPv6 overlay fd00:dead:beef::/48
[Interface]
PrivateKey = ${east_priv}
Address = ${EAST_WG_ADDR}
ListenPort = ${WG_PORT}
PostUp = ip -6 route add fd00:dead:beef::/48 dev %i; sysctl -w net.ipv6.conf.all.forwarding=1; sysctl -w net.ipv6.conf.%i.forwarding=1
PostDown = ip -6 route del fd00:dead:beef::/48 dev %i; sysctl -w net.ipv6.conf.%i.forwarding=0

[Peer]
# WEST
PublicKey = ${west_pub}
PresharedKey = ${psk}
AllowedIPs = fd00:dead:beef::1/128, fd00:dead:beef:0:1::/80
Endpoint = ${WEST_P2P}:${WG_PORT}
PersistentKeepalive = 25
EOF

    ok "Configs written"
}

###############################################################################
# Deployment
###############################################################################
deploy_west() {
    log "Deploying WireGuard on WEST (local)..."
    if sudo test -e "/etc/wireguard/${WG_IFACE}.conf"; then
        sudo cp -p "/etc/wireguard/${WG_IFACE}.conf" "/etc/wireguard/${WG_IFACE}.conf.previous"
    fi
    sudo install -D -m 600 "${WORK}/wg0-west.conf" "/etc/wireguard/${WG_IFACE}.conf"
    sudo systemctl enable "wg-quick@${WG_IFACE}" || warn "WEST wg-quick@${WG_IFACE} not enabled: wg0 will not return after a reboot"
    sudo wg-quick up "$WG_IFACE"
    ok "WEST wg0 is up"
}

deploy_east() {
    log "Deploying WireGuard on EAST (${EAST_SSH})..."
    local conf="/etc/wireguard/${WG_IFACE}.conf"
    # The config crosses on stdin, so east never holds it outside /etc/wireguard.
    on_east "sudo sh -c 'umask 077; mkdir -p /etc/wireguard; if [ -e ${conf} ]; then cp -p ${conf} ${conf}.previous; fi; cat >${conf}.new && mv ${conf}.new ${conf}'" < "${WORK}/wg0-east.conf"
    on_east "sudo systemctl enable wg-quick@${WG_IFACE}" || warn "EAST wg-quick@${WG_IFACE} not enabled: wg0 will not return after a reboot"
    on_east "sudo wg-quick up ${WG_IFACE}"
    ok "EAST wg0 is up"
}

###############################################################################
# Verification
###############################################################################
verify_connectivity() {
    log "Testing IPv6 connectivity over WireGuard..."

    # WEST → EAST
    if ping6 -c 3 -W 3 "fd00:dead:beef::2" >/dev/null 2>&1; then
        ok "WEST → EAST ping6 successful"
    else
        die "WEST → EAST ping6 FAILED"
    fi

    # EAST → WEST
    if on_east "ping6 -c 3 -W 3 fd00:dead:beef::1" >/dev/null 2>&1; then
        ok "EAST → WEST ping6 successful"
    else
        die "EAST → WEST ping6 FAILED"
    fi

    # Show wg status
    log "=== WEST wg show ==="
    sudo wg show "$WG_IFACE"
    echo

    log "=== EAST wg show ==="
    on_east "sudo wg show ${WG_IFACE}"
    echo

    ok "WireGuard IPv6 overlay is fully operational"
}

###############################################################################
# Main
###############################################################################
main() {
    case "${1:-}" in
    "") ;;
    --redeploy) REDEPLOY=true ;;
    *) die "usage: $0 [--redeploy]" ;;
    esac
    log "=========================================="
    log "Unheaded S77 — WireGuard IPv6 Overlay Setup"
    log "WEST: ${WEST_P2P} → ${WEST_WG_ADDR}"
    log "EAST: ${EAST_P2P} → ${EAST_WG_ADDR}"
    log "=========================================="

    check_deps
    check_already_running
    WORK="$(mktemp -d)"
    trap 'rm -rf -- "$WORK"' EXIT
    generate_keys
    generate_configs
    deploy_west
    deploy_east
    verify_connectivity

    log "=========================================="
    log "Deployment complete."
    log "  WEST: fd00:dead:beef::1"
    log "  EAST: fd00:dead:beef::2"
    log "  Port: ${WG_PORT}/UDP"
    log "=========================================="
}

main "$@"
