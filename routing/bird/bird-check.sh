#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# bird-check.sh — Verify BIRD BGP peering and routing on host-b
# Exit: 0 every query answered, the BGP session is up and there is a kernel route; 1 otherwise.
set -uo pipefail

failed=0
show() {  # show TITLE COMMAND...
    echo "=== $1 ==="
    shift
    "$@" || { echo "FAIL: $*" >&2; failed=1; }
    echo ""
}
forge_up() { local out; out=$(birdc show protocols forge) && echo "$out" && [[ "$out" == *Established* ]]; }
kernel_routes() { ip -6 route show | grep dead:beef; }

show "BIRD Protocol Status" birdc show protocols all
show "BGP Forge Session" forge_up
show "EVPN Routes from host-a" birdc show route protocol forge
show "IPv6 Routes" birdc "show route where net ~ fd00:dead:beef::/32"
show "BFD Sessions" birdc show bfd sessions
show "Kernel Routes" kernel_routes
exit "$failed"
