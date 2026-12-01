#!/usr/bin/env bash
# shellcheck disable=SC2016  # the single-quoted $ are for the inner bash and python
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# The decoy machines (ADR-154) in a real kernel, in throwaway network
# namespaces: "o" plays the host the personas hang off, "w" plays the
# stranger. The personas' own namespaces (hp-<name>) are made and removed by
# `honeypot persona-net up/down` run inside "o"; unused uids play their
# accounts. Nothing on the host's own network is touched.
#
#   1. router: the login page; a default pair gets the DHCP table naming
#      the others; telnet asks and refuses;
#   2. bastion: root/root refused twice and taken the third time; the shell
#      answers id; a command typed is in the log, escaped; stdio forwarding
#      (-W) and scp are refused;
#   3. web: the traversal reads .env, whose key is the canary on disk, and
#      the read is counted in the persona's metrics file;
#   4. the canary served over the network is refused and counted by pkg/auth;
#   5. no persona can start a TCP or UDP flow out, as itself or as root;
#   6. each persona runs as its own uid, with no capability, no new
#      privileges;
#   7. persona-net down leaves no namespace and no link behind.
#
#   scripts/test-honeypot-personas.sh   # raises itself with sudo -n; ip, nft, nsenter, setpriv, curl, ssh, python3, Go (as the caller)
set -euo pipefail

if [[ $EUID -ne 0 ]]; then
	sudo -n true 2>/dev/null || { echo "[FAIL] needs root or passwordless sudo" >&2; exit 1; }
	exec sudo -n env "SUDO_USER=$(id -un)" "PATH=$PATH" "$0" "$@"
fi
R="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
O="hpt-o-$$" W="hpt-w-$$"
RT="rt$$" BS="bs$$" WB="wb$$"
PIDS=()
CFG="$TMP/honeypot.yaml"
cleanup() {
	local p n
	for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
	for n in "$RT" "$BS" "$WB"; do nsenter --net="/run/netns/$O" "$TMP/bin/honeypot" persona-net down -config "$CFG" "$n" 2>/dev/null || true; done
	ip netns del "$O" 2>/dev/null || true
	ip netns del "$W" 2>/dev/null || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT

as_user() { if [[ -n "${SUDO_USER:-}" ]]; then sudo -u "$SUDO_USER" -H env "PATH=$PATH:/usr/local/go/bin" "$@"; else "$@"; fi; }
chmod 711 "$TMP"
mkdir "$TMP/bin"; [[ -z "${SUDO_USER:-}" ]] || chown "$SUDO_USER" "$TMP/bin"
(cd "$R" && as_user go build -o "$TMP/bin/" ./cmd/honeypot)

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
ok() { local l=$1; shift; if "$@" >"$TMP/out" 2>&1; then pass "$l"; else fail "$l"; sed 's/^/    /' "$TMP/out" | tail -4; fi; }
refused() { local l=$1; shift; if "$@" >"$TMP/out" 2>&1; then fail "$l (it was allowed)"; sed 's/^/    /' "$TMP/out" | tail -3; else pass "$l"; fi; }
has() { if grep -q -- "$2" "$3"; then pass "$1"; else fail "$1: no [$2]"; tail -5 "$3" | sed 's/^/    /'; fi; }
w() { ip netns exec "$W" "$@"; }

# The host and the stranger, joined by a veth; the host forwards.
ip netns add "$O"; ip netns add "$W"
ip -n "$O" link set lo up; ip -n "$W" link set lo up
ip link add "hpt$$" netns "$O" type veth peer name "hpt$$" netns "$W"
ip -n "$O" addr add 192.0.2.1/30 dev "hpt$$"; ip -n "$W" addr add 192.0.2.2/30 dev "hpt$$"
ip -n "$O" addr add fd00:ffff::1/64 dev "hpt$$" nodad; ip -n "$W" addr add fd00:ffff::2/64 dev "hpt$$" nodad
ip -n "$O" link set "hpt$$" up; ip -n "$W" link set "hpt$$" up
ip -n "$W" route add 10.99.13.0/29 via 192.0.2.1
ip -n "$W" -6 route add fd00:dead:beef:13::/64 via fd00:ffff::1
# As on east: IPv4 forwarding on the uplink only (persona-net up adds each
# persona's own veth); IPv6 forwarding is all or nothing in Linux.
ip netns exec "$O" sysctl -qw net.ipv4.ip_forward=0 "net.ipv4.conf.hpt$$.forwarding=1" net.ipv6.conf.all.forwarding=1

cat >"$CFG" <<EOF
persona_state_dir: $TMP/state
personas:
  - {name: $RT, kind: router}
  - {name: $BS, kind: bastion}
  - {name: $WB, kind: web}
EOF
chmod 644 "$CFG"
"$TMP/bin/honeypot" check -config "$CFG" >/dev/null
install -d -m 755 "$TMP/state" "$TMP/run"
uid=64200
declare -A UID_OF
NAMES=("$RT" "$BS" "$WB")
for n in "$RT" "$BS" "$WB"; do
	uid=$((uid + 1)); UID_OF[$n]=$uid
	install -d -m 700 "$TMP/state/$n"; install -d -m 755 "$TMP/run/$n"
	chown "$uid:$uid" "$TMP/state/$n" "$TMP/run/$n"
	ok "persona-net up $n" nsenter --net="/run/netns/$O" "$TMP/bin/honeypot" persona-net up -config "$CFG" "$n"
	ip netns exec "hp-$n" setpriv --reuid="$uid" --regid="$uid" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all \
		"$TMP/bin/honeypot" persona serve -config "$CFG" -metrics-file "$TMP/run/$n/metrics.prom" "$n" 2>"$TMP/$n.log" &
	PIDS+=($!)
done
up() { w timeout 1 bash -c "exec 3<>/dev/tcp/$1/$2" 2>/dev/null; }
for i in $(seq 1 50); do up 10.99.13.1 80 && up 10.99.13.2 22 && up 10.99.13.3 80 && break; sleep 0.2; done

# 1. Router.
C="$TMP/cookies"
w curl -s -m 5 "http://10.99.13.1/" >"$TMP/r1"
has "router: the login page" "Router Login" "$TMP/r1"
w curl -s -m 5 -c "$C" -b "$C" -L -d "username=admin&password=admin" "http://10.99.13.1/login" >"$TMP/r2"
has "router: admin/admin shows the DHCP table naming the bastion" "$BS" "$TMP/r2"
has "router: and the web host's address" "10.99.13.3" "$TMP/r2"
w curl -s -m 5 -6 "http://[fd00:dead:beef:13::1]/" >"$TMP/r3"
has "router: over IPv6 too" "Router Login" "$TMP/r3"
printf 'admin\r\nadmin\r\n' | w timeout 3 python3 -c 'import socket,sys; s=socket.create_connection(("10.99.13.1",23),3); s.sendall(sys.stdin.buffer.read()); import time; time.sleep(1); print(s.recv(4096).decode("ascii","replace"))' >"$TMP/r4" 2>&1 || true
has "router: telnet asks for a login" "login:" "$TMP/r4"

# 2. Bastion.
printf '#!/bin/sh\necho root\n' >"$TMP/askpass"; chmod 755 "$TMP/askpass"
sshc() { w env SSH_ASKPASS="$TMP/askpass" SSH_ASKPASS_REQUIRE=force DISPLAY=x setsid -w ssh -F /dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
	-o PreferredAuthentications=password -o PubkeyAuthentication=no -o NumberOfPasswordPrompts=1 -o ConnectTimeout=5 "$@"; }
refused "bastion: root/root refused the first time" sshc -tt root@10.99.13.2 exit </dev/null
refused "bastion: and the second" sshc -tt root@10.99.13.2 exit </dev/null
printf 'id\nhostname$(x)\nexit\n' | sshc -tt root@10.99.13.2 >"$TMP/b1" 2>&1 || true
has "bastion: taken the third time; id answers" "uid=0(root)" "$TMP/b1"
has "bastion: a command typed is logged, escaped" '"line":"hostname$(x)"' "$TMP/$BS.log"
refused "bastion: stdio forwarding (-W) refused" sshc -W 192.0.2.2:22 root@10.99.13.2 </dev/null
echo x >"$TMP/f"
refused "bastion: scp refused" w env SSH_ASKPASS="$TMP/askpass" SSH_ASKPASS_REQUIRE=force DISPLAY=x setsid -w scp -F /dev/null -o StrictHostKeyChecking=no \
	-o UserKnownHostsFile=/dev/null -o PreferredAuthentications=password -o PubkeyAuthentication=no "$TMP/f" root@10.99.13.2:/tmp/f

# 3. Web, and 4. the canary.
w curl -s -m 5 --path-as-is "http://10.99.13.3/cgi-bin/.%2e/.%2e/.%2e/.%2e/home/deploy/.env" >"$TMP/w1"
key="$(sed -n 's/^UNHEADED_API_KEY=//p' "$TMP/w1")"
if [[ -n "$key" && "$key" == "$(cat "$TMP/state/$WB/canary.key")" ]]; then pass "web: the traversal reads .env, holding the canary on disk"; else fail "web: .env [$key]"; fi
for i in $(seq 1 40); do grep -q "bait=\"env\",decoy=\"$WB\"} 1" "$TMP/run/$WB/metrics.prom" 2>/dev/null && break; sleep 0.5; done
has "web: the read is counted in the persona's metrics file" "bait=\"env\",decoy=\"$WB\"} 1" "$TMP/run/$WB/metrics.prom"
install -m 644 "$TMP/state/$WB/canary.sha256" "$TMP/canary.sha256" # as a host does: root copies the hash
ok "the canary served over the network is refused and counted by pkg/auth" \
	as_user env "UNHEADED_CANARY_LIVE_KEY=$key" "UNHEADED_CANARY_LIVE_FILE=$TMP/canary.sha256" bash -c "cd '$R' && go test -count=1 -run TestCanaryLive ./pkg/auth/"

# 5. Egress. A listener at the stranger's records anything that arrives
# (ip netns exec, not w: $! must be the listener itself).
ip netns exec "$W" python3 -c '
import socket,sys,threading
t=socket.socket(); t.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1); t.bind(("192.0.2.2",8080)); t.listen(8)
u=socket.socket(socket.AF_INET,socket.SOCK_DGRAM); u.bind(("192.0.2.2",5353))
def tcp():
    while True:
        c,_=t.accept(); open(sys.argv[1],"a").write("tcp\n"); c.close()
def udp():
    while True:
        u.recv(64); open(sys.argv[1],"a").write("udp\n")
threading.Thread(target=tcp,daemon=True).start(); udp()' "$TMP/arrived" &
PIDS+=($!)
sleep 0.5
ok "the stranger's listener is reachable from the host" ip netns exec "$O" timeout 2 bash -c 'exec 3<>/dev/tcp/192.0.2.2/8080'
: >"$TMP/arrived"
for n in "$RT" "$BS" "$WB"; do
	refused "$n: no TCP flow out, as its own uid" ip netns exec "hp-$n" setpriv --reuid="${UID_OF[$n]}" --regid="${UID_OF[$n]}" --clear-groups timeout 3 bash -c 'exec 3<>/dev/tcp/192.0.2.2/8080'
	refused "$n: nor as root" ip netns exec "hp-$n" timeout 3 bash -c 'exec 3<>/dev/tcp/192.0.2.2/8080'
	ip netns exec "hp-$n" python3 -c 'import socket; s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM); s.sendto(b"x",("192.0.2.2",5353))' 2>/dev/null || true
done
sleep 1
if [[ -s "$TMP/arrived" ]]; then fail "something left a persona: $(tr '\n' ' ' <"$TMP/arrived")"; else pass "nothing reached the stranger from any persona (TCP or UDP)"; fi

# 6. Privilege.
for i in 0 1 2; do
	n="${NAMES[$i]}"
	st="/proc/${PIDS[$i]}/status"
	uidline="$(awk '/^Uid:/{print $2}' "$st")" cap="$(awk '/^CapEff:/{print $2}' "$st")" nnp="$(awk '/^NoNewPrivs:/{print $2}' "$st")"
	if [[ "$uidline" == "${UID_OF[$n]}" && "$cap" == 0000000000000000 && "$nnp" == 1 ]]; then pass "$n: its own uid, no capability, no new privileges"; else fail "$n: uid $uidline cap $cap nnp $nnp"; fi
done

# 7. Down.
for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
PIDS=()
for n in "$RT" "$BS" "$WB"; do nsenter --net="/run/netns/$O" "$TMP/bin/honeypot" persona-net down -config "$CFG" "$n"; done
if ip netns list | grep -q -E "^hp-($RT|$BS|$WB)( |$)"; then fail "a persona's namespace is left"; else pass "down: no persona namespace left"; fi
if ip -n "$O" -o link | grep -q ' hp[0-9a-f]\{8\}h'; then fail "down: a persona's link is left in the host"; else pass "down: no persona link left in the host"; fi
if ip -n "$O" route | grep -q '10.99.13'; then fail "down: a persona's route is left"; else pass "down: no persona route left"; fi

echo
if ((fails)); then echo "$fails check(s) failed"; exit 1; fi
echo "all checks pass"
