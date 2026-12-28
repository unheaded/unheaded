#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-lab-netns.sh: scripts/lab-netns.sh, run for real and without root.
#
# The script needs root on a host. Here it runs inside a throwaway user,
# network and mount namespace (unshare -Urnm) with a tmpfs over /run, where
# this user is root over namespaces of its own and over nothing else: the
# host's namespaces, interfaces and /run/netns are out of reach, so nothing
# on the host changes. What is proved is the script's own logic: what `up`
# makes, that it is idempotent, what `status` calls broken, what `down`
# removes, and that no argument makes it touch a namespace not named lab<N>.
#
# With STEEL_ECHO=<path to a built steel-echo> it also sends Monad frames on
# steel<N>-h and counts them on steel<N>-n: the path a program on steel<N>-n
# sees its packets by.
#
# Where unprivileged user namespaces are off (Ubuntu's AppArmor setting, which
# CI's runners have) it makes the same namespaces through sudo -n, when that
# needs no password; the script still runs inside them. That root owns no file
# of the caller's: only uid 0 is mapped, so it has no right over a directory of
# another user, and cannot pass a home that others may not enter (0750, a
# runner's). It therefore runs copies, in a directory anyone may enter.
#
# Exit 0 all cases pass, 1 a case failed, 77 this host cannot make the
# namespaces either way: a skip, said as one.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="${LAB_NETNS_SCRIPT:-${REPO_ROOT}/scripts/lab-netns.sh}"

if [[ ${1:-} != --inside ]]; then
    if unshare -Urnm true 2>/dev/null; then
        exec unshare -Urnm "$0" --inside
    fi
    if sudo -n unshare -Urnm true 2>/dev/null; then
        # Not under TMPDIR: that may lie in the home that cannot be entered.
        copies="$(mktemp -d /tmp/lab-netns-test.XXXXXX)" || exit 1
        trap 'rm -rf "$copies"' EXIT
        echo_copy=""
        cp "$0" "$copies/test.sh" && cp "$SCRIPT" "$copies/lab-netns.sh" || exit 1
        if [[ -n ${STEEL_ECHO:-} ]]; then
            echo_copy="$copies/steel-echo"
            cp "$STEEL_ECHO" "$echo_copy" || exit 1
        fi
        chmod 0755 "$copies" "$copies"/*
        cd / || exit 1
        sudo -n env "PATH=$PATH" "LAB_NETNS_SCRIPT=$copies/lab-netns.sh" "STEEL_ECHO=$echo_copy" \
            unshare -Urnm "$copies/test.sh" --inside
        exit $?
    fi
    echo "SKIP: unshare -Urnm is not allowed here (unprivileged user namespaces off, no sudo without a password)"
    exit 77
fi

mount -t tmpfs tmpfs /run || { echo "SKIP: cannot mount a tmpfs over /run in the namespace"; exit 77; }

PASSED=0 FAILED=0
ok() { PASSED=$((PASSED + 1)); echo "ok    $1"; }
bad() { FAILED=$((FAILED + 1)); echo "FAIL  $1"; }
# expect <want exit> <name> <command...>
expect() {
    local want="$1" name="$2" rc
    shift 2
    "$@" >/run/out 2>&1
    rc=$?
    if [[ $rc -eq $want ]]; then ok "$name"; else bad "$name (exit $rc, want $want): $(tr '\n' ' ' </run/out)"; fi
}
# same <got> <want> <name>
same() { if [[ "$1" == "$2" ]]; then ok "$3"; else bad "$3: got '$1'"; fi; }
links() { ip netns exec "$1" ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//' | sort | tr '\n' ' '; }

# A namespace that is not the lab's: it must be there, unchanged, at the end.
ip netns add upc0
ip netns exec upc0 ip link add veth-upc0 type veth peer name veth-upc0p
before="$(links upc0)"

expect 1 "status says absent before up" "$SCRIPT" status 125
expect 0 "up makes the namespace" "$SCRIPT" up 125
same "$(links lab125)" "lo steel125-h steel125-n " "lab125 holds lo and the pair, nothing else"
expect 0 "status passes after up" "$SCRIPT" status 125
expect 0 "up again changes nothing" "$SCRIPT" up 125
same "$(links lab125)" "lo steel125-h steel125-n " "a second up added no interface"
same "$(ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//' | tr '\n' ' ')" "lo " "nothing was added to the namespace the script ran in"

ip netns exec lab125 ip link set steel125-h down
expect 1 "status fails on a link that is down" "$SCRIPT" status 125
expect 0 "up brings it back" "$SCRIPT" up 125
ip netns exec lab125 ip link add leak0 type dummy
expect 1 "status fails on an interface that is not the pair" "$SCRIPT" status 125
ip netns exec lab125 ip link del leak0

if [[ -n ${STEEL_ECHO:-} ]]; then
    ip netns exec lab125 "$STEEL_ECHO" monad-count --iface steel125-n --seconds 3 >/run/count.json 2>/run/count.err &
    counter=$!
    sleep 1
    expect 0 "monad-send writes frames on steel125-h" ip netns exec lab125 "$STEEL_ECHO" monad-send \
        --iface steel125-h --dst fd00:125::2 --src fd00:125::1 --flow-label 0x125 --count 3 --interval 10ms
    wait "$counter"
    if grep -q '"received": *3' /run/count.json && grep -q '"crc_ok": *3' /run/count.json; then
        ok "all 3 frames arrive on steel125-n with a valid Monad CRC"
    else
        bad "monad-count on steel125-n saw: $(tr '\n' ' ' </run/count.json) $(tr '\n' ' ' </run/count.err)"
    fi
fi

expect 0 "a second lab stands beside the first" "$SCRIPT" up 127
expect 0 "down removes one lab" "$SCRIPT" down 125
expect 1 "status says absent after down" "$SCRIPT" status 125
expect 0 "the other lab is still whole" "$SCRIPT" status 127
expect 0 "down of an absent lab is not an error" "$SCRIPT" down 125
expect 0 "down removes the other" "$SCRIPT" down 127

for arg in 0 1000 upc0 abc "" "125 extra" "-1" "12a"; do
    # shellcheck disable=SC2086  # word splitting is the case under test
    expect 2 "refuses N='$arg'" "$SCRIPT" down $arg
done
expect 2 "refuses an unknown action" "$SCRIPT" restart 125
expect 2 "refuses no arguments" "$SCRIPT"

if ip netns list | awk '{print $1}' | grep -qx upc0 && [[ "$(links upc0)" == "$before" ]]; then
    ok "upc0 is untouched"
else
    bad "upc0 changed: $(links upc0 2>&1)"
fi
same "$(ip netns list | awk '{print $1}' | sort | tr '\n' ' ')" "upc0 " "no namespace is left behind"

echo "test-lab-netns: ${PASSED} passed, ${FAILED} failed"
[[ $FAILED -eq 0 ]]
