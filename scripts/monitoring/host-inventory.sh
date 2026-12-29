#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# host-inventory.sh: names each unit file, each listener and each tunnel
# program on this host that its two lists do not state (S-POSTERN-GATE Phase
# 7). A tunnel client ran on west for three and a half days in December 2026
# and nothing named it.
#
#   host-inventory.sh <units list> <listeners list> <textfile dir>
#
# Run by unheaded-host-inventory.timer every 5 minutes as an account of its
# own, with no capability: unit directories, /proc/<pid>/{comm,cmdline,cgroup}
# and the socket table (ss, without -p) are open to every account. It reads
# and changes nothing else. The lists: deploy/host-settings/<host>-units.txt
# and <host>-listeners.tsv.
#
# Units list, tab-separated: name, tunnels, reason.
#   name     a unit file (x.service), or a drop-in (x.service.d/y.conf); a *
#            matches any run of characters but a slash. A user's unit is
#            written user@UID.service/x.service, and serves a tunnel only: no
#            user's unit directory is read.
#   tunnels  "-", or the tunnel names (see below) this unit may run, with
#            commas; one process of each name. The only way to state a tunnel.
# Listeners list, tab-separated: proto, reach, port, reason.
#   reach    loopback, host (an address of this host, or one interface) or
#            any (every address). A port seen on a wider reach than stated is
#            unexpected.
#
# Writes <dir>/host_inventory.prom (host is added by huginn):
#   unheaded_host_unit_unexpected{unit}                     1
#   unheaded_host_listener_unexpected{proto,port,reach}     1
#   unheaded_host_listener_dynamic{proto,reach}             how many listeners in the kernel's
#                                                           dynamic range are only counted
#   unheaded_host_tunnel_seen{name}                         processes that no list states
#   unheaded_host_inventory_left_out{kind}                  findings past HOST_INVENTORY_MAX
#   unheaded_host_inventory_last_run_timestamp_seconds
#
# Dynamic ports (net.ipv4.ip_local_port_range): the kernel gives them out, to
# every UDP client and to every test that listens on port 0. UDP there, and
# TCP there on loopback, is counted and not named. TCP there that others can
# reach is named; HostListenerUnexpected waits 10 minutes before it says so.
#
# Tunnels: a process whose name, or the base name of its first argument, is in
# HOST_TUNNEL_NAMES, and ssh with -R (ssh-reverse), -D (ssh-dynamic) or -w
# (ssh-tun), also written as -o RemoteForward, DynamicForward or Tunnel. Only
# those fixed names become labels, never an argument: a token may sit in one.
# The unit a process runs in is read from its cgroup, never from what it says
# of itself. Not seen: a renamed program, a forward set in an ssh config file
# or asked of a running master (-O forward), one that lives between two runs.
#
# Settings (environment; the unit reads /etc/unheaded/host-inventory/settings.env):
#   HOST_TUNNEL_NAMES    default below
#   HOST_UNIT_DIRS       directories of unit files, default below; one that is
#                        not there holds none, but the first must be there
#   HOST_INVENTORY_MAX   findings named a kind (default 50)
#   ROOT                 a tree to read instead of / (tests)
#
# A list that is missing or malformed, a /proc that shows no other account's
# processes, an ss that fails or names no listener: exit 1, nothing written.
# The old file's time ages, and HostInventoryStale fires.
set -euo pipefail
export LC_ALL=C

bad() { echo "host-inventory: $*" >&2; exit "${2:-1}"; }
(($# == 3)) || { echo "usage: host-inventory.sh <units list> <listeners list> <textfile dir>" >&2; exit 2; }
units_list="$1" listeners_list="$2" dir="$3"
root="${ROOT:-}"
tunnel_names="${HOST_TUNNEL_NAMES:-cloudflared ngrok tailscaled zerotier-one frpc chisel bore}"
unit_dirs="${HOST_UNIT_DIRS:-/etc/systemd/system /run/systemd/system /usr/local/lib/systemd/system}"
max="${HOST_INVENTORY_MAX:-50}"
[[ "$tunnel_names" =~ ^[A-Za-z0-9\ ._-]+$ ]] || { echo "host-inventory: HOST_TUNNEL_NAMES: names of [A-Za-z0-9._-], with spaces" >&2; exit 2; }
[[ "$unit_dirs" =~ ^[A-Za-z0-9\ /._-]+$ ]] || { echo "host-inventory: HOST_UNIT_DIRS: paths of [A-Za-z0-9/._-], with spaces" >&2; exit 2; }
[[ "$max" =~ ^[1-9][0-9]{0,3}$ ]] || { echo "host-inventory: HOST_INVENTORY_MAX: 1 to 9999" >&2; exit 2; }
[[ -d "$dir" && -w "$dir" ]] || { echo "host-inventory: $dir is not a directory this account can write" >&2; exit 2; }
read -ra tunnels <<<"$tunnel_names"
read -ra dirs <<<"$unit_dirs"

# --- the two lists ----------------------------------------------------------

declare -A unit_exact=() may_tunnel=() reach_of=()
unit_globs=()
rank() { case "$1" in loopback) echo 1 ;; host) echo 2 ;; any) echo 3 ;; *) echo 0 ;; esac; }

[[ -f "$units_list" && -r "$units_list" ]] || bad "no units list $units_list"
[[ -f "$listeners_list" && -r "$listeners_list" ]] || bad "no listeners list $listeners_list"

n=0
while IFS= read -r line || [[ -n "$line" ]]; do
    n=$((n + 1))
    [[ -z "$line" || "$line" == \#* ]] && continue
    IFS=$'\t' read -r name tuns why extra <<<"$line"
    [[ "$name" =~ ^[A-Za-z0-9@:._*\\/-]+$ && -n "$tuns" && -n "${why// /}" && -z "$extra" ]] ||
        bad "$units_list line $n: want name, tunnels and reason, with tabs"
    if [[ "$tuns" != - ]]; then
        [[ "$name" != *\** ]] || bad "$units_list line $n: a unit that may run a tunnel is named in full"
        IFS=, read -ra stated <<<"$tuns"
        for k in "${stated[@]}"; do
            [[ " ssh-reverse ssh-dynamic ssh-tun ${tunnels[*]} " == *" $k "* ]] || bad "$units_list line $n: no tunnel name '$k'"
            may_tunnel["$name $k"]=1
        done
    fi
    if [[ "$name" == *\** ]]; then unit_globs+=("$name"); else unit_exact["$name"]=1; fi
done <"$units_list"

n=0
while IFS= read -r line || [[ -n "$line" ]]; do
    n=$((n + 1))
    [[ -z "$line" || "$line" == \#* ]] && continue
    IFS=$'\t' read -r proto reach port why extra <<<"$line"
    r="$(rank "$reach")"
    [[ "$proto" =~ ^(tcp|udp)$ && "$r" != 0 && "$port" =~ ^[1-9][0-9]{0,4}$ && -n "${why// /}" && -z "$extra" ]] ||
        bad "$listeners_list line $n: want proto, reach, port and reason, with tabs"
    ((r > ${reach_of["$proto $port"]:-0})) && reach_of["$proto $port"]=$r
done <"$listeners_list"

# --- unit files -------------------------------------------------------------

listed() { # NAME: stated, in full or by a pattern
    [[ -z "${unit_exact["$1"]:-}" ]] || return 0
    local g
    for g in "${unit_globs[@]}"; do
        # A * stops at a slash: x* does not cover a drop-in of x.
        [[ "${g//[!\/]/}" == "${1//[!\/]/}" ]] || continue
        # shellcheck disable=SC2053 # the pattern is meant
        [[ "$1" == ${g//\\/\\\\} ]] && return 0
    done
    return 1
}

declare -A seen_unit=()
[[ -d "$root${dirs[0]}" && -r "$root${dirs[0]}" ]] || bad "cannot read $root${dirs[0]}"
for d in "${dirs[@]}"; do
    [[ -d "$root$d" ]] || continue
    found="$(find "$root$d/" -mindepth 1 -maxdepth 2 \
        \( -path '*.wants/*' -o -path '*.requires/*' -o -path '*.upholds/*' \) -prune -o \
        \( -type f -o -type l \) -printf '%P\n')" || bad "cannot read $root$d"
    while IFS= read -r f; do
        case "$f" in
            "") continue ;;
            */*) [[ "$f" == *.d/*.conf ]] || continue ;;
            *.service | *.socket | *.timer | *.path | *.mount | *.automount | *.swap | *.target | *.slice | *.scope) ;;
            *) continue ;;
        esac
        listed "$f" || seen_unit["${f//[!A-Za-z0-9@:._\/-]/_}"]=1
    done <<<"$found"
done

# --- listeners --------------------------------------------------------------

range="$(cat "$root/proc/sys/net/ipv4/ip_local_port_range")" || bad "cannot read the dynamic port range"
read -r dyn_from dyn_to <<<"$range"
[[ "$dyn_from" =~ ^[0-9]+$ && "$dyn_to" =~ ^[0-9]+$ ]] || bad "the dynamic port range is '$range'"

sockets="$(ss -Hltnu)" || bad "ss failed: the listeners are not known"
declare -A seen_listener=() dynamic=()
count=0
while read -r proto _ _ _ at _; do
    [[ -n "$proto" ]] || continue
    port="${at##*:}" addr="${at%:*}"
    [[ "$proto" =~ ^(tcp|udp)$ && "$port" =~ ^[0-9]+$ ]] || bad "ss wrote a line this cannot read"
    count=$((count + 1))
    case "$addr" in
        127.* | "[::1]" | "[::ffff:127."*) reach=loopback ;;
        "*" | 0.0.0.0 | "[::]") reach=any ;;
        *) reach=host ;;
    esac
    (($(rank "$reach") <= ${reach_of["$proto $port"]:-0})) && continue
    if ((port >= dyn_from && port <= dyn_to)) && [[ "$proto" == udp || "$reach" == loopback ]]; then
        dynamic["$proto $reach"]=$((${dynamic["$proto $reach"]:-0} + 1))
        continue
    fi
    seen_listener["$proto $port $reach"]=1
done <<<"$sockets"
((count > 0)) || bad "ss names no listener at all: this account does not see them"

# --- tunnels ----------------------------------------------------------------

# unit_of CGROUP: the host's unit a process runs in, from the root down: past
# the slices, then the first unit. A container's own units lie under
# something that is no slice, and are none of the host's.
unit_of() {
    local rest="${1#/}" part user=""
    while [[ -n "$rest" ]]; do
        part="${rest%%/*}"
        if [[ "$rest" == */* ]]; then rest="${rest#*/}"; else rest=""; fi
        case "$part" in
            *.slice) ;;
            user@*.service)
                [[ -z "$user" && -n "$rest" ]] || return 0
                user="$part/"
                ;;
            *.service)
                echo "$user$part"
                return 0
                ;;
            *) return 0 ;;
        esac
    done
}

# ssh_kinds ARG...: the tunnels an ssh command line asks for. Read as ssh reads
# it: options, the host, more options, then the remote command.
ssh_kinds() {
    local a rest c v host="" kinds=" "
    add() { [[ "$kinds" == *" $1 "* ]] || kinds+="$1 "; }
    while (($#)); do
        a="$1"
        shift
        if [[ "$a" != -?* ]]; then
            [[ -z "$host" ]] || break
            host=1
            continue
        fi
        if [[ "$a" == -- ]]; then
            continue
        fi
        rest="${a#-}"
        while [[ -n "$rest" ]]; do
            c="${rest:0:1}" rest="${rest:1}"
            case "$c" in
                [BbcDEeFIiJLlmOoPpQRSWw])
                    v="$rest"
                    rest=""
                    if [[ -z "$v" ]] && (($#)); then
                        v="$1"
                        shift
                    fi
                    case "$c" in
                        R) add ssh-reverse ;;
                        D) add ssh-dynamic ;;
                        w) add ssh-tun ;;
                        o)
                            v="${v#"${v%%[![:space:]]*}"}"
                            v="${v,,}"
                            case "$v" in
                                remoteforward[=\ ]*) add ssh-reverse ;;
                                dynamicforward[=\ ]*) add ssh-dynamic ;;
                                tunnel[=\ ]*no) ;;
                                tunnel[=\ ]*) add ssh-tun ;;
                            esac
                            ;;
                    esac
                    ;;
            esac
        done
    done
    # shellcheck disable=SC2086 # one name per line
    printf '%s\n' $kinds
}

[[ "$(cat "$root/proc/1/comm" 2>/dev/null)" ]] || bad "$root/proc shows no process of another account (ProtectProc=?): a tunnel would go unseen"
declare -A tunnel_count=() used=()
for p in "$root"/proc/[0-9]*; do
    # A process may end between any two of these lines: then it is passed over.
    comm=""
    IFS= read -r comm 2>/dev/null <"$p/comm" || continue
    args=()
    { mapfile -d '' -t args <"$p/cmdline"; } 2>/dev/null || true
    first="${args[0]:-}"
    first="${first##*/}"
    kinds=""
    for t in "${tunnels[@]}"; do
        # The kernel keeps 15 characters of a name.
        if [[ "$comm" == "${t:0:15}" || "$first" == "$t" ]]; then
            kinds="$t"
            break
        fi
    done
    if [[ -z "$kinds" && ("$comm" == ssh || "$first" == ssh) ]]; then
        kinds="$(ssh_kinds "${args[@]:1}")"
    fi
    [[ -n "$kinds" ]] || continue
    group=""
    while IFS= read -r line; do
        [[ "$line" == 0::* ]] && group="${line#0::}"
    done 2>/dev/null <"$p/cgroup" || true
    unit="$(unit_of "$group")"
    for k in $kinds; do
        if [[ -n "$unit" && -n "${may_tunnel["$unit $k"]:-}" && -z "${used["$unit $k"]:-}" ]]; then
            used["$unit $k"]=1
            continue
        fi
        tunnel_count["$k"]=$((${tunnel_count["$k"]:-0} + 1))
    done
done

# --- the file ---------------------------------------------------------------

now="$(date +%s)"
declare -A left=([unit]=0 [listener]=0)
# What a killed run of this account left there goes after an hour.
find "${dir}/" -maxdepth 1 -type f -user "$(id -u)" -name ".host_inventory.*" -mmin +60 -delete 2>/dev/null || true
tmp="$(mktemp "${dir}/.host_inventory.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
{
    echo "# HELP unheaded_host_unit_unexpected 1 for a unit file or drop-in the host's list does not state (host-inventory.sh)"
    echo "# TYPE unheaded_host_unit_unexpected gauge"
    i=0
    while IFS= read -r u; do
        [[ -n "$u" ]] || continue
        i=$((i + 1))
        ((i <= max)) || continue
        printf 'unheaded_host_unit_unexpected{unit="%s"} 1\n' "${u:0:128}"
    done < <(printf '%s\n' "${!seen_unit[@]}" | sort)
    ((i <= max)) || left[unit]=$((i - max))
    echo "# HELP unheaded_host_listener_unexpected 1 for a listener the host's list does not state, or not on so wide a reach"
    echo "# TYPE unheaded_host_listener_unexpected gauge"
    i=0
    while read -r proto port reach; do
        [[ -n "$proto" ]] || continue
        i=$((i + 1))
        ((i <= max)) || continue
        printf 'unheaded_host_listener_unexpected{proto="%s",port="%s",reach="%s"} 1\n' "$proto" "$port" "$reach"
    done < <(printf '%s\n' "${!seen_listener[@]}" | sort -k1,1 -k2,2n -k3,3)
    ((i <= max)) || left[listener]=$((i - max))
    echo "# HELP unheaded_host_listener_dynamic Listeners in the kernel's dynamic port range that are counted, not named"
    echo "# TYPE unheaded_host_listener_dynamic gauge"
    for k in "tcp loopback" "udp loopback" "udp host" "udp any"; do
        printf 'unheaded_host_listener_dynamic{proto="%s",reach="%s"} %d\n' "${k% *}" "${k#* }" "${dynamic["$k"]:-0}"
    done
    echo "# HELP unheaded_host_tunnel_seen Processes of a tunnel program that run in no unit stated for it"
    echo "# TYPE unheaded_host_tunnel_seen gauge"
    for k in $(printf '%s\n' "${!tunnel_count[@]}" | sort); do
        printf 'unheaded_host_tunnel_seen{name="%s"} %d\n' "$k" "${tunnel_count["$k"]}"
    done
    echo "# HELP unheaded_host_inventory_left_out Findings past HOST_INVENTORY_MAX, which are named nowhere"
    echo "# TYPE unheaded_host_inventory_left_out gauge"
    printf 'unheaded_host_inventory_left_out{kind="listener"} %d\n' "${left[listener]}"
    printf 'unheaded_host_inventory_left_out{kind="unit"} %d\n' "${left[unit]}"
    echo "# HELP unheaded_host_inventory_last_run_timestamp_seconds When host-inventory.sh last read everything"
    echo "# TYPE unheaded_host_inventory_last_run_timestamp_seconds gauge"
    echo "unheaded_host_inventory_last_run_timestamp_seconds $now"
} >"$tmp"
chmod 0644 "$tmp"
mv -fT "$tmp" "${dir}/host_inventory.prom"
trap - EXIT
