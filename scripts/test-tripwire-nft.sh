#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# The tripwire's two nft tables in a real kernel (ADR-153), in two throwaway
# network namespaces joined by a veth: "e" plays east (its addresses, the
# honeypot, the watch), "w" plays west. Nothing on the host is touched.
#
#   1. both rendered tables load;
#   2. a touch on a decoy below 1024 from the peer reaches the honeypot and
#      counts as decoy, not as peer (ADR-153 R1, R3); so does one above;
#   3. a flow to a port in the peer's list counts as peer, open or closed
#      (R2); to any other port as probe_in, with a log line's rule hit;
#   4. outbound: a peer, a profile, and a flow to nobody's address each land
#      in their class;
#   5. a window: shut, the flow is unexpected; open, it is the window's, for
#      apt's account only (another account's flow stays unexpected); the
#      kernel closes it by itself; a close shuts it at once;
#   5b. a profile for one account: that account's flow is the profile's,
#      another's is unexpected (when the account exists on this host);
#   6. the honeypot's account cannot start a connection; another can;
#   7. nothing but the rate and that account is ever dropped: the peer still
#      reaches a listed service after a flood of decoy connections;
#   8. the sampler says table_present 0 once the table is gone.
#
#   sudo scripts/test-tripwire-nft.sh      # needs root, ip, nft, python3, Go (as SUDO_USER)
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 2; }
R="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
E="tripwire-e-$$" W="tripwire-w-$$"
PIDS=()
cleanup() {
	local p
	for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
	ip netns del "$E" 2>/dev/null || true
	ip netns del "$W" 2>/dev/null || true
	rm -rf -- "$TMP"
}
trap cleanup EXIT

as_user() { if [[ -n "${SUDO_USER:-}" ]]; then sudo -u "$SUDO_USER" -H env "PATH=$PATH:/usr/local/go/bin" "$@"; else "$@"; fi; }
chmod 711 "$TMP"
mkdir "$TMP/bin"; [[ -z "${SUDO_USER:-}" ]] || chown "$SUDO_USER" "$TMP/bin"
(cd "$R" && as_user go build -o "$TMP/bin/" ./cmd/honeypot ./cmd/unheaded-watch)

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
ok() { local l=$1; shift; if "$@" >"$TMP/out" 2>&1; then pass "$l"; else fail "$l"; sed 's/^/    /' "$TMP/out" | tail -4; fi; }
eq() { if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1: got [$2] want [$3]"; fi; }
e() { ip netns exec "$E" "$@"; }
w() { ip netns exec "$W" "$@"; }
count() { e nft -j list counter inet unheaded_watch "$1" | grep -o '"packets": [0-9]*' | grep -o '[0-9]*'; }
# delta NAME CMD...: how many more NAME counts after CMD
delta() { local n=$1 a b; shift; a=$(count "$n"); "$@" >/dev/null 2>&1 || true; b=$(count "$n"); echo $((b - a)); }

ip netns add "$E"; ip netns add "$W"
ip -n "$E" link set lo up; ip -n "$W" link set lo up
ip link add "tw$$" netns "$E" type veth peer name "tw$$" netns "$W"
ip -n "$E" addr add 192.168.13.1/30 dev "tw$$"; ip -n "$W" addr add 192.168.13.2/30 dev "tw$$"
ip -n "$E" addr add fd00:dead:beef::2/64 dev "tw$$" nodad; ip -n "$W" addr add fd00:dead:beef::1/64 dev "tw$$" nodad
ip -n "$E" link set "tw$$" up; ip -n "$W" link set "tw$$" up
ip -n "$E" route add default via 192.168.13.2
ip -n "$W" addr add 203.0.113.9/32 dev lo      # "the internet" behind west
ip -n "$W" addr add 1.1.1.1/32 dev lo
w sysctl -qw net.ipv4.ip_forward=1

H="$R/deploy/honeypot/honeypot.yaml"
install -d -m 700 -o nobody "$TMP/hp-state"
sed "s|^state_dir:.*|state_dir: $TMP/hp-state|; s|max_conns_per_source: 4 |max_conns_per_source: 60 |" "$H" >"$TMP/honeypot.yaml"
sed "s|^textfile:.*|textfile: $TMP/watch.prom|; s|^  - name: fwupd|  - name: quick\n    default: 2s\n    max: 2s\n    out:\n      - {proto: tcp, ports: [8443], to: [203.0.113.9]}\n  - name: fwupd|" "$R/deploy/watch/watch.yaml" >"$TMP/watch.yaml"
chmod 644 "$TMP"/*.yaml

# 1. Load. The account may not exist here: nobody plays it.
"$TMP/bin/honeypot" render-nft -config "$TMP/honeypot.yaml" | sed 's/skuid "unheaded-honeypot"/skuid "nobody"/' >"$TMP/honeypot.nft"
"$TMP/bin/unheaded-watch" render -config "$TMP/watch.yaml" -honeypot "$TMP/honeypot.yaml" >"$TMP/watch.nft"
ok "the honeypot's table loads" e nft -f "$TMP/honeypot.nft"
ok "the watch's table loads" e nft -f "$TMP/watch.nft"
ok "and both load again over themselves" e sh -c "nft -f $TMP/honeypot.nft && nft -f $TMP/watch.nft"

ip netns exec "$E" setpriv --reuid=nobody --regid=nogroup --clear-groups --bounding-set=-all --no-new-privs "$TMP/bin/honeypot" serve -config "$TMP/honeypot.yaml" 2>"$TMP/hp.log" &
PIDS+=($!)
for _ in $(seq 50); do grep -q '"event":"started"' "$TMP/hp.log" 2>/dev/null && break; sleep 0.1; done
eq "the honeypot runs with no capability, 8 decoys" "$(grep -o '"decoys":[0-9]*' "$TMP/hp.log")" '"decoys":8'
# A real service on a listed port.
e python3 -I -m http.server 9100 --bind 192.168.13.1 >/dev/null 2>&1 & PIDS+=($!)
w python3 -I -m http.server 443 --bind 203.0.113.9 >/dev/null 2>&1 & PIDS+=($!)
w python3 -I -m http.server 8443 --bind 203.0.113.9 >/dev/null 2>&1 & PIDS+=($!)
sleep 1

# 2. Decoys.
eq "telnet decoy (redirected) counts as decoy" "$(delta decoy_in w bash -c '</dev/tcp/192.168.13.1/23')" 1
eq "and not as peer or probe" "$(delta peer_in w bash -c '</dev/tcp/192.168.13.1/445')/$(delta probe_in w bash -c '</dev/tcp/192.168.13.1/80')" 0/0
eq "a high decoy counts as decoy" "$(delta decoy_in w bash -c '</dev/tcp/192.168.13.1/6379')" 1
eq "over IPv6 too" "$(delta decoy_in w bash -c '</dev/tcp/fd00:dead:beef::2/23')" 1
eq "the banner arrives through the redirect" "$(w timeout 2 bash -c 'exec 3<>/dev/tcp/192.168.13.1/23; head -c 8 <&3 | tr -d "\r\n"')" "Ubuntu"
sleep 0.3
eq "the journal names the decoy and the source" "$(grep -c '"decoy":"telnet".*"src":"192.168.13.2:' "$TMP/hp.log")" 2

# 3. Peer services and probes.
eq "a listed, open port counts as peer" "$(delta peer_in w bash -c '</dev/tcp/192.168.13.1/9100')" 1
eq "a listed, stopped service is not a probe" "$(delta probe_in w bash -c '</dev/tcp/192.168.13.1/20000')" 0
eq "an unlisted port is a probe" "$(delta probe_in w bash -c '</dev/tcp/192.168.13.1/4444')" 1
eq "the honeypot's own port, asked for directly, is a probe" "$(delta probe_in w bash -c '</dev/tcp/192.168.13.1/42023')" 1
eq "udp to an unlisted port is a probe" "$(delta probe_in w bash -c 'echo x >/dev/udp/192.168.13.1/9999')" 1
eq "a ping from a peer is not" "$(delta probe_in w ping -c1 -W1 192.168.13.1)" 0

# 4. Outbound.
eq "to a peer" "$(delta peer_out e bash -c '</dev/tcp/192.168.13.2/22')" 1
eq "dns to a listed resolver" "$(delta profile_dns_out e bash -c 'echo x >/dev/udp/1.1.1.1/53')" 1
eq "dns to another is unexpected" "$(delta unexpected_out e bash -c 'echo x >/dev/udp/203.0.113.9/53')" 1
eq "ntp" "$(delta profile_ntp_out e bash -c 'echo x >/dev/udp/203.0.113.9/123')" 1

# 5. Windows.
WC=(e "$TMP/bin/unheaded-watch")
# as ACCOUNT CMD...: run CMD in "e" as that account, nothing else kept. Not
# nobody: it plays the honeypot's account here, whose connections are dropped.
as() { local a="$1"; shift; ip netns exec "$E" setpriv --reuid="$a" --regid=nogroup --clear-groups --bounding-set=-all --no-new-privs "$@"; }
eq "https with no window is unexpected" "$(delta unexpected_out e bash -c '</dev/tcp/203.0.113.9/443')" 1
ok "open apt" "${WC[@]}" open -config "$TMP/watch.yaml" apt 1m
eq "apt's https in the window" "$(delta window_apt_out as _apt bash -c '</dev/tcp/203.0.113.9/443')" 1
eq "and not unexpected" "$(delta unexpected_out as _apt bash -c '</dev/tcp/203.0.113.9/443')" 0
eq "another account's https in it is still unexpected" "$(delta unexpected_out as daemon bash -c '</dev/tcp/203.0.113.9/443')" 1
eq "root's too" "$(delta unexpected_out e bash -c '</dev/tcp/203.0.113.9/443')" 1
eq "a port outside the window still is" "$(delta unexpected_out e bash -c '</dev/tcp/203.0.113.9/8443')" 1
"${WC[@]}" status -config "$TMP/watch.yaml" >"$TMP/st"; grep -q '^apt .*open, ' "$TMP/st" && grep -q '^fwupd .*shut' "$TMP/st" && pass "status" || fail "status: $(cat "$TMP/st")"
ok "a longer one is not cut short (10s asked)" bash -c "$(printf '%q ' ip netns exec "$E" "$TMP/bin/unheaded-watch") open -config $TMP/watch.yaml apt 10s | grep -qE 'open for [45][0-9]s'"
ok "close apt" "${WC[@]}" close -config "$TMP/watch.yaml" apt
eq "unexpected again" "$(delta unexpected_out as _apt bash -c '</dev/tcp/203.0.113.9/443')" 1
if getent passwd unheaded-kev-poller >/dev/null; then
	eq "the KEV poller's https is its profile's" "$(delta profile_kev_out as unheaded-kev-poller bash -c '</dev/tcp/203.0.113.9/443')" 1
	eq "another account's is not" "$(delta unexpected_out as daemon bash -c '</dev/tcp/203.0.113.9/443')" 1
else
	echo "[SKIP] no unheaded-kev-poller account here: its profile is left out of the table"
fi
ok "open quick for 2 s" "${WC[@]}" open -config "$TMP/watch.yaml" quick
eq "in it" "$(delta window_quick_out e bash -c '</dev/tcp/203.0.113.9/8443')" 1
sleep 3
eq "the kernel closed it" "$(delta unexpected_out e bash -c '</dev/tcp/203.0.113.9/8443')" 1
if "${WC[@]}" open -config "$TMP/watch.yaml" nope >/dev/null 2>&1; then fail "an unknown window opened"; else pass "an unknown window is refused"; fi

# 6. The honeypot's account.
if e setpriv --reuid=nobody --regid=nogroup --clear-groups bash -c 'timeout 2 bash -c "</dev/tcp/192.168.13.2/22"' 2>"$TMP/out"; then fail "the account connected out"; else pass "the account starts nothing"; fi
if e setpriv --reuid=nobody --regid=nogroup --clear-groups timeout 2 bash -c '</dev/tcp/203.0.113.9/443' 2>/dev/null; then fail "the account reached a server"; else pass "the account cannot reach a server that answers"; fi
ok "another account can" e timeout 2 bash -c '</dev/tcp/203.0.113.9/443'

# 7. A flood of one decoy.
FLOOD=()
for _ in $(seq 200); do w timeout 1 bash -c '</dev/tcp/192.168.13.1/5432' 2>/dev/null & FLOOD+=($!); done
wait "${FLOOD[@]}" 2>/dev/null || true
dropped=$(e nft list chain inet unheaded_honeypot input | grep rate4 | grep -o 'counter packets [0-9]*' | grep -o '[0-9]*')
((dropped > 0)) && pass "the rate held ($dropped dropped)" || fail "no SYN over the rate was dropped"
ok "a listed service still answers" w timeout 2 bash -c "</dev/tcp/192.168.13.1/9100"

# 8. Blind.
timeout 5 ip netns exec "$E" "$TMP/bin/unheaded-watch" sample -config "$TMP/watch.yaml" & sleep 1.5
grep -q '^unheaded_watch_table_present 1' "$TMP/watch.prom" && pass "sampled, table present" || fail "sample: $(cat "$TMP/watch.prom")"
wait $! 2>/dev/null || true
e nft delete table inet unheaded_watch
timeout 3 ip netns exec "$E" "$TMP/bin/unheaded-watch" sample -config "$TMP/watch.yaml" || true
grep -q '^unheaded_watch_table_present 0' "$TMP/watch.prom" && pass "table gone: table_present 0" || fail "blind: $(cat "$TMP/watch.prom")"

((fails == 0)) && { echo "test-tripwire-nft: all checks pass"; exit 0; }
echo "test-tripwire-nft: $fails check(s) failed"; exit 1
