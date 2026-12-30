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
# Run by unheaded-host-inventory.timer every minute as an account of its
# own, with no capability: unit directories, /proc/<pid>/{comm,cmdline,cgroup,
# stat} and the socket table (ss, without -p) are open to every account. It reads
# and changes nothing else. The lists: deploy/host-settings/<host>-units.txt
# and <host>-listeners.txt.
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
# Writes <dir>/host_inventory.prom (host is added by huginn), what matters most
# first, because huginn cuts a file at 64 KiB:
#   unheaded_host_tunnel_seen{name,process}                 1 for each process that no list states;
#                                                           process is PID-START, the start in the
#                                                           kernel's ticks since the boot: a process
#                                                           chooses its name but not its start
#   unheaded_host_inventory_last_run_timestamp_seconds
#   unheaded_host_inventory_part_ok{part}                   0 when tunnels, listeners or units were not
#                                                           read whole; the rest is written all the same
#   unheaded_host_inventory_left_out{kind}                  what is past a limit
#   unheaded_host_listener_unexpected{proto,port,reach}     1
#   unheaded_host_listener_dynamic{proto,reach}             how many listeners in the kernel's
#                                                           dynamic range are only counted
#   unheaded_host_unit_unexpected{unit}                     1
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
# or asked of a running master (-O forward) or typed at its ~C prompt, an ssh
# that wrote over its own arguments, one that lives between two runs.
#
# Any account may start processes, so what is read of one is bounded, no
# program is started for one, and a bound that is hit is a tunnel_seen too:
#   ssh-unread       an ssh whose options are longer than 1 KiB in all, 64 of
#                    them or 64 flags in one, or that hides them
#   past-the-limit   there are more than HOST_TUNNELS_MAX. The newest are named,
#                    and this one's process is the newest of the others and a
#                    checksum of them all, so a tunnel that starts, or a process
#                    that becomes one, changes a series whatever stands there
#                    already; the value is how many others. A process that
#                    was told is not told again, whatever it does later
#   not-looked-at    the time was up; the value is how many were not looked at.
#                    Its process is 0-HOUR (hours since 1970): it is told again
#                    each hour, and with it what started meanwhile
# Every process is looked at once, for its name and first argument (256
# characters of it). Then the options of each ssh are read: those in a unit
# that may run a tunnel first, then the newest first.
#
# Settings (environment; the unit reads /etc/unheaded/host-inventory/settings.env):
#   HOST_TUNNEL_NAMES    default below
#   HOST_UNIT_DIRS       directories of unit files, default below; one that is
#                        not there holds none, but the first must be there
#   HOST_INVENTORY_MAX   units and listeners named, each (default 50, at most 200)
#   HOST_TUNNELS_MAX     tunnels named (default 20, at most 50: what the mailer
#                        takes in one hand-over)
#   HOST_SOCKETS_MAX     sockets read from ss (default 20000)
#   HOST_INVENTORY_SECONDS  for the processes, for ss, and for the directories of
#                        units, each (default 10, at most 15: the three fit in
#                        the unit's TimeoutStartSec)
#   ROOT                 a tree to read instead of / (tests)
#
# A list that is missing or malformed, a /proc that shows no other account's
# processes, an ss that fails or names no listener: that part_ok is 0, the
# other parts are written, exit 1. Without the units list no tunnel is stated.
# A limit that is hit is exit 0: an account must not be able to fail the unit.
# Wrong usage or settings: exit 2, nothing written.
set -euo pipefail
export LC_ALL=C

usage() { echo "host-inventory: $*" >&2; exit 2; }
declare -A ok=([tunnels]=1 [listeners]=1 [units]=1)
failed=0
bad() { # PART MESSAGE: the part is not whole, and the others go on
    echo "host-inventory: $2" >&2
    ok[$1]=0 failed=1
}
(($# == 3)) || { echo "usage: host-inventory.sh <units list> <listeners list> <textfile dir>" >&2; exit 2; }
units_list="$1" listeners_list="$2" dir="$3"
root="${ROOT:-}"
tunnel_names="${HOST_TUNNEL_NAMES:-cloudflared ngrok tailscaled zerotier-one frpc chisel bore}"
unit_dirs="${HOST_UNIT_DIRS:-/etc/systemd/system /run/systemd/system /usr/local/lib/systemd/system /etc/systemd/system.control /run/systemd/system.control}"
max="${HOST_INVENTORY_MAX:-50}"
tunnels_max="${HOST_TUNNELS_MAX:-20}" sockets_max="${HOST_SOCKETS_MAX:-20000}" seconds="${HOST_INVENTORY_SECONDS:-10}"
[[ "$tunnel_names" =~ ^[A-Za-z0-9\ ._-]*[A-Za-z0-9._-][A-Za-z0-9\ ._-]*$ && ! "$tunnel_names" =~ [^\ ]{33} ]] ||
    usage "HOST_TUNNEL_NAMES: one or more names of [A-Za-z0-9._-], at most 32 characters each, with spaces"
[[ "$unit_dirs" =~ ^[A-Za-z0-9/._-][A-Za-z0-9\ /._-]*$ ]] || usage "HOST_UNIT_DIRS: paths of [A-Za-z0-9/._-], with spaces"
# With these the file stays under huginn's 64 KiB.
[[ "$max" =~ ^[1-9][0-9]{0,2}$ && "$max" -le 200 ]] || usage "HOST_INVENTORY_MAX: 1 to 200"
[[ "$tunnels_max" =~ ^[1-9][0-9]{0,2}$ && "$tunnels_max" -le 50 ]] || usage "HOST_TUNNELS_MAX: 1 to 50"
[[ "$sockets_max" =~ ^[1-9][0-9]{0,4}$ ]] || usage "HOST_SOCKETS_MAX: 1 to 99999"
[[ "$seconds" =~ ^[1-9][0-9]?$ && "$seconds" -le 15 ]] || usage "HOST_INVENTORY_SECONDS: 1 to 15"
[[ -d "$dir" && -w "$dir" ]] || usage "$dir is not a directory this account can write"
read -ra tunnels <<<"$tunnel_names"
read -ra dirs <<<"$unit_dirs"

# --- the two lists ----------------------------------------------------------

declare -A unit_exact=() may_tunnel=() tunnel_unit=() reach_of=()
unit_globs=()
rank=0
set_rank() { case "$1" in loopback) rank=1 ;; host) rank=2 ;; any) rank=3 ;; *) rank=0 ;; esac; }

read_units() {
    local n=0 line name tuns why extra k stated
    [[ -f "$units_list" && -r "$units_list" ]] || { bad units "no units list $units_list"; return 1; }
    while IFS= read -r line || [[ -n "$line" ]]; do
        n=$((n + 1))
        [[ -z "$line" || "$line" == \#* ]] && continue
        IFS=$'\t' read -r name tuns why extra <<<"$line"
        [[ "$name" =~ ^[A-Za-z0-9@:._*\\/-]+$ && -n "$tuns" && -n "${why// /}" && -z "$extra" ]] ||
            { bad units "$units_list line $n: want name, tunnels and reason, with tabs"; return 1; }
        if [[ "$tuns" != - ]]; then
            [[ "$name" != *\** ]] || { bad units "$units_list line $n: a unit that may run a tunnel is named in full"; return 1; }
            IFS=, read -ra stated <<<"$tuns"
            for k in "${stated[@]}"; do
                [[ " ssh-reverse ssh-dynamic ssh-tun ${tunnels[*]} " == *" $k "* ]] ||
                    { bad units "$units_list line $n: no tunnel name '$k'"; return 1; }
                may_tunnel["$name $k"]=1 tunnel_unit["$name"]=1
            done
        fi
        if [[ "$name" == *\** ]]; then unit_globs+=("$name"); else unit_exact["$name"]=1; fi
    done <"$units_list"
}

read_listeners() {
    local n=0 line proto reach port why extra
    [[ -f "$listeners_list" && -r "$listeners_list" ]] || { bad listeners "no listeners list $listeners_list"; return 1; }
    while IFS= read -r line || [[ -n "$line" ]]; do
        n=$((n + 1))
        [[ -z "$line" || "$line" == \#* ]] && continue
        IFS=$'\t' read -r proto reach port why extra <<<"$line"
        set_rank "$reach"
        [[ "$proto" =~ ^(tcp|udp)$ && "$rank" != 0 && "$port" =~ ^[1-9][0-9]{0,4}$ && -n "${why// /}" && -z "$extra" ]] ||
            { bad listeners "$listeners_list line $n: want proto, reach, port and reason, with tabs"; return 1; }
        ((rank <= ${reach_of["$proto $port"]:-0})) || reach_of["$proto $port"]=$rank
    done <"$listeners_list"
}

units_known=1 listeners_known=1
# A list with one bad line states nothing.
read_units || { units_known=0 may_tunnel=() tunnel_unit=(); }
read_listeners || listeners_known=0

# --- tunnels ----------------------------------------------------------------

# unit_of CGROUP: sets unit, the host's unit a process runs in, from the root
# down: past the slices, then the first unit. A container's own units lie under
# something that is no slice, and are none of the host's.
unit=""
unit_of() {
    local rest="${1#/}" part user="" n=0
    unit=""
    while [[ -n "$rest" ]] && ((n++ < 32)); do
        part="${rest%%/*}"
        if [[ "$rest" == */* ]]; then rest="${rest#*/}"; else rest=""; fi
        case "$part" in
            *.slice) ;;
            user@*.service)
                [[ -z "$user" && -n "$rest" ]] || return 0
                user="$part/"
                ;;
            *.service)
                unit="$user$part"
                return 0
                ;;
            *) return 0 ;;
        esac
    done
}

add() { [[ " $kinds " == *" $1 "* ]] || kinds+=" $1"; }

# next_arg [MOST]: sets arg from the open cmdline (fd 3); 1 at the end. cut is
# 1 when it was not read whole or this process has used up its bounds. Two
# characters are read even then: they tell an option from the remote command.
arg="" cut=0 args_read=0 bytes_left=0
next_arg() {
    local bound="${1:-$bytes_left}" most
    arg="" cut=0 most=$((bound > 2 ? bound : 2))
    IFS= read -r -d '' -n "$most" -u 3 arg || [[ -n "$arg" ]] || return 1
    args_read=$((args_read + 1)) bytes_left=$((bytes_left - ${#arg} - 1))
    ((${#arg} < bound && args_read <= 64)) || cut=1
}

# option VALUE: what -o asks for. ssh takes white space, one = and quotes
# between the keyword and its value, and a # begins a comment. Where this reads
# less strictly than ssh does, it takes a tunnel for one.
option() {
    local v="${1,,}" w
    v="${v//[[:space:]=\"\'\\]/ }"
    read -ra w <<<"$v"
    case "${w[0]:-}" in
        remoteforward) add ssh-reverse ;;
        dynamicforward) add ssh-dynamic ;;
        tunnel) [[ "${w[1]:-}" == no && (-z "${w[2]:-}" || "${w[2]}" == \#*) ]] || add ssh-tun ;;
    esac
}

# ssh_kinds: adds the tunnels an ssh command line asks for. Read as ssh reads
# it: options, the host, more options, then the remote command.
ssh_kinds() {
    local a c i host=""
    while next_arg; do
        a="$arg"
        if [[ "$a" != -?* && -n "$host" ]]; then return 0; fi
        if ((cut)); then add ssh-unread; return 0; fi
        if [[ "$a" != -?* ]]; then host=1; continue; fi
        [[ "$a" != -- ]] || continue
        for ((i = 1; i < ${#a}; i++)); do
            if ((i > 64)); then add ssh-unread; return 0; fi
            c="${a:i:1}"
            [[ "$c" == [BbcDEeFIiJLlmOoPpQRSWw] ]] || continue
            arg="${a:i+1}"
            if [[ -z "$arg" ]]; then
                next_arg || true
                if ((cut)); then add ssh-unread; return 0; fi
            fi
            case "$c" in
                R) add ssh-reverse ;;
                D) add ssh-dynamic ;;
                w) add ssh-tun ;;
                o) option "$arg" ;;
            esac
            break
        done
    done
}

[[ -r "$root/proc/1/comm" ]] || bad tunnels "$root/proc shows no process of another account (ProtectProc=?): a tunnel would go unseen"
found=() ssh=() unseen=0
deadline=$((SECONDS + seconds))

# read_stat PID: sets start; 1 when the process is gone.
start=""
read_stat() {
    local stat="" f
    { IFS= read -r -d '' -n 1024 stat <"$root/proc/$1/stat"; } 2>/dev/null || [[ -n "$stat" ]] || return 1
    # The name in it may hold anything, a ")" too: what follows the last one is
    # the state (field 3), the threads (20), the start (22) and the size of its
    # memory (23).
    read -ra f <<<"${stat##*)}" || true
    start="${f[19]:-}"
    [[ "$start" =~ ^[0-9]+$ ]] || return 1
    # One that has ended and waits for its parent has no arguments any more. It
    # has not ended while a thread of it lives: only its first one has.
    [[ "${f[0]}" != [ZX] && "${f[20]:-1}" != 0 ]] || ((f[17] > 1))
}

# First every process, the highest pid first, for what is cheap.
procs=("$root"/proc/[0-9]*)
mapfile -t pids <<<"$(printf '%s\n' "${procs[@]##*/}" | sort -rn)"
for ((n = 0; n < ${#pids[@]}; n++)); do
    if ((SECONDS >= deadline)); then
        unseen=$((${#pids[@]} - n))
        break
    fi
    pid="${pids[n]}" p="$root/proc/${pids[n]}"
    # A process may end between any two of these lines: then it is passed over.
    comm="" kind="" args_read=0 bytes_left=0
    IFS= read -r comm 2>/dev/null <"$p/comm" || continue
    first="$comm"
    if [[ "$comm" != ssh ]]; then
        { exec 3<"$p/cmdline"; } 2>/dev/null || continue
        next_arg 256 2>/dev/null || true
        exec 3<&-
        first="${arg##*/}"
    fi
    for t in "${tunnels[@]}"; do
        # The kernel keeps 15 characters of a name.
        if [[ "$comm" == "${t:0:15}" || "$first" == "$t" ]]; then
            kind="$t"
            break
        fi
    done
    [[ -n "$kind" || "$first" == ssh ]] || continue
    read_stat "$pid" || continue
    group=""
    while IFS= read -r line; do
        [[ "$line" == 0::* ]] && group="${line#0::}"
    done 2>/dev/null <"$p/cgroup" || true
    unit_of "$group"
    [[ -n "$unit" && -n "${tunnel_unit["$unit"]:-}" ]] || unit=-
    if [[ -n "$kind" ]]; then
        found+=("$start $pid $kind $unit")
    else
        first=1
        [[ "$unit" != - ]] || first=0
        ssh+=("$first $start $pid $unit")
    fi
done

# Then the options of each ssh: of the first 100 whatever the first look took.
if ((${#ssh[@]})); then
    mapfile -t ssh <<<"$(printf '%s\n' "${ssh[@]}" | sort -k1,1rn -k2,2rn -k3,3rn)"
    for ((n = 0; n < ${#ssh[@]}; n++)); do
        if ((n >= 100 && SECONDS >= deadline)); then
            unseen=$((unseen + ${#ssh[@]} - n))
            break
        fi
        read -r _ began pid unit <<<"${ssh[n]}"
        kinds="" args_read=0 bytes_left=1024
        { exec 3<"$root/proc/$pid/cmdline"; } 2>/dev/null || continue
        next_arg 2>/dev/null || true
        # Without a first argument, or with a title in its place (a master
        # that went to the background), its options are not to be read.
        if [[ -z "$arg" || "$arg" == ssh:* ]] || ((cut)); then kinds="ssh-unread"; else ssh_kinds 2>/dev/null; fi
        exec 3<&-
        # It may have ended since it was found.
        [[ "$kinds" != ssh-unread ]] || read_stat "$pid" || continue
        for k in $kinds; do
            found+=("$began $pid $k $unit")
        done
    done
fi
if ((unseen > 0)); then
    ok[tunnels]=0
    echo "host-inventory: $unseen processes were not looked at in $seconds s" >&2
fi

declare -A used=()
unstated=() seen_tunnel=()
if ((${#found[@]})); then
    while read -r start pid k by; do
        # One process of each name a stated unit may run: the first to start.
        if [[ -n "${may_tunnel["$by $k"]:-}" && -z "${used["$by $k"]:-}" ]]; then
            used["$by $k"]=1
        else
            unstated+=("$k $pid-$start")
        fi
    done <<<"$(printf '%s\n' "${found[@]}" | sort -k1,1n -k2,2n -k3,3)"
fi
tunnels_left=$((${#unstated[@]} > tunnels_max ? ${#unstated[@]} - tunnels_max : 0))
for ((n = ${#unstated[@]} - 1; n >= tunnels_left; n--)); do
    seen_tunnel+=("name=\"${unstated[n]% *}\",process=\"${unstated[n]#* }\"} 1")
done
if ((tunnels_left > 0)); then
    # A process may have started before all the others and become a tunnel now:
    # the sum of what is left out changes with it.
    sum="$(printf '%s\n' "${unstated[@]:0:tunnels_left}" | sha256sum)"
    seen_tunnel+=("name=\"past-the-limit\",process=\"${unstated[tunnels_left - 1]#* }-${sum:0:12}\"} $tunnels_left")
fi
((unseen == 0)) || seen_tunnel+=("name=\"not-looked-at\",process=\"0-$((EPOCHSECONDS / 3600))\"} $unseen")

# --- listeners --------------------------------------------------------------

declare -A seen_listener=() dynamic=()
sockets_left=0
look_at_listeners() {
    local range="" dyn_from dyn_to out status proto at port addr reach count=0 garbled=0
    { read -r range <"$root/proc/sys/net/ipv4/ip_local_port_range"; } 2>/dev/null || true
    read -r dyn_from dyn_to <<<"$range"
    [[ "$dyn_from" =~ ^[0-9]+$ && "$dyn_to" =~ ^[0-9]+$ ]] || { bad listeners "the dynamic port range is '$range'"; return 0; }
    # The last line is how ss ended.
    out="$(set +e; timeout -k 1 "$seconds" ss -Hltnu | head -n $((sockets_max + 1)); echo "${PIPESTATUS[0]}")"
    status="${out##*$'\n'}"
    while read -r proto _ _ _ at _; do
        [[ -n "$at" ]] || { [[ "$proto" =~ ^[0-9]*$ ]] || garbled=1; continue; }
        port="${at##*:}" addr="${at%:*}"
        [[ "$proto" =~ ^(tcp|udp)$ && "$port" =~ ^[0-9]+$ ]] || { garbled=1; continue; }
        if ((++count > sockets_max)); then
            sockets_left=1 ok[listeners]=0
            echo "host-inventory: more than $sockets_max sockets: the rest was not read" >&2
            break
        fi
        case "$addr" in
            127.* | "[::1]" | "[::ffff:127."*) reach=loopback ;;
            "*" | 0.0.0.0 | "[::]") reach=any ;;
            *) reach=host ;;
        esac
        set_rank "$reach"
        ((rank > ${reach_of["$proto $port"]:-0})) || continue
        if ((port >= dyn_from && port <= dyn_to)) && [[ "$proto" == udp || "$reach" == loopback ]]; then
            dynamic["$proto $reach"]=$((${dynamic["$proto $reach"]:-0} + 1))
            continue
        fi
        seen_listener["$proto $port $reach"]=1
    done <<<"$out"
    ((sockets_left)) || [[ "$status" == 0 ]] || bad listeners "ss ended with $status: the listeners are not known"
    ((garbled == 0)) || bad listeners "ss wrote a line this cannot read"
    ((count > 0)) || bad listeners "ss names no listener at all: this account does not see them"
}
((listeners_known == 0)) || look_at_listeners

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
look_at_units() {
    local d f names there=()
    [[ -d "$root${dirs[0]}" && -r "$root${dirs[0]}" ]] || bad units "cannot read $root${dirs[0]}"
    for d in "${dirs[@]}"; do
        [[ ! -d "$root$d" ]] || there+=("$root$d/")
    done
    ((${#there[@]})) || return 0
    names="$(timeout -k 1 "$seconds" find "${there[@]}" -mindepth 1 -maxdepth 2 \
        \( -path '*.wants/*' -o -path '*.requires/*' -o -path '*.upholds/*' \) -prune -o \
        \( -type f -o -type l \) -printf '%P\n')" || bad units "cannot read all of: ${there[*]}"
    while IFS= read -r f; do
        case "$f" in
            "") continue ;;
            */*) [[ "$f" == *.d/*.conf ]] || continue ;;
            # A file or link here: a real directory of drop-ins is not printed.
            *.d) ;;
            *.service | *.socket | *.timer | *.path | *.mount | *.automount | *.swap | *.target | *.slice | *.scope) ;;
            *) continue ;;
        esac
        listed "$f" && continue
        f="${f//[!A-Za-z0-9@:._\/-]/_}"
        seen_unit["${f:0:128}"]=1
    done <<<"$names"
}
((units_known == 0)) || look_at_units

# --- the file ---------------------------------------------------------------

# What a killed run of this account left there goes after an hour.
find "${dir}/" -maxdepth 1 -type f -user "$(id -u)" -name ".host_inventory.*" -mmin +60 -delete 2>/dev/null || true
tmp="$(mktemp "${dir}/.host_inventory.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
units_left=$((${#seen_unit[@]} > max ? ${#seen_unit[@]} - max : 0))
listeners_left=$((${#seen_listener[@]} > max ? ${#seen_listener[@]} - max : 0))
{
    echo "# HELP unheaded_host_tunnel_seen 1 for a process of a tunnel program that runs in no unit stated for it; for a limit that was hit, how many are not named (host-inventory.sh)"
    echo "# TYPE unheaded_host_tunnel_seen gauge"
    for k in "${seen_tunnel[@]}"; do
        printf 'unheaded_host_tunnel_seen{%s\n' "$k"
    done
    echo "# HELP unheaded_host_inventory_last_run_timestamp_seconds When host-inventory.sh last ran"
    echo "# TYPE unheaded_host_inventory_last_run_timestamp_seconds gauge"
    printf 'unheaded_host_inventory_last_run_timestamp_seconds %(%s)T\n' -1
    echo "# HELP unheaded_host_inventory_part_ok 0 when this part was not read whole"
    echo "# TYPE unheaded_host_inventory_part_ok gauge"
    for k in tunnels listeners units; do
        printf 'unheaded_host_inventory_part_ok{part="%s"} %d\n' "$k" "${ok[$k]}"
    done
    echo "# HELP unheaded_host_inventory_left_out What is past a limit; for a socket, 1 when there are more than were read"
    echo "# TYPE unheaded_host_inventory_left_out gauge"
    printf 'unheaded_host_inventory_left_out{kind="%s"} %d\n' tunnel "$tunnels_left" process "$unseen" \
        socket "$sockets_left" listener "$listeners_left" unit "$units_left"
    echo "# HELP unheaded_host_listener_unexpected 1 for a listener the host's list does not state, or not on so wide a reach"
    echo "# TYPE unheaded_host_listener_unexpected gauge"
    i=0
    while read -r proto port reach; do
        [[ -n "$proto" && $((i++)) -lt "$max" ]] || continue
        printf 'unheaded_host_listener_unexpected{proto="%s",port="%s",reach="%s"} 1\n' "$proto" "$port" "$reach"
    done < <(printf '%s\n' "${!seen_listener[@]}" | sort -k1,1 -k2,2n -k3,3)
    echo "# HELP unheaded_host_listener_dynamic Listeners in the kernel's dynamic port range that are counted, not named"
    echo "# TYPE unheaded_host_listener_dynamic gauge"
    for k in "tcp loopback" "udp loopback" "udp host" "udp any"; do
        printf 'unheaded_host_listener_dynamic{proto="%s",reach="%s"} %d\n' "${k% *}" "${k#* }" "${dynamic["$k"]:-0}"
    done
    echo "# HELP unheaded_host_unit_unexpected 1 for a unit file or drop-in the host's list does not state"
    echo "# TYPE unheaded_host_unit_unexpected gauge"
    i=0
    while IFS= read -r u; do
        [[ -n "$u" && $((i++)) -lt "$max" ]] || continue
        printf 'unheaded_host_unit_unexpected{unit="%s"} 1\n' "$u"
    done < <(printf '%s\n' "${!seen_unit[@]}" | sort)
} >"$tmp"
chmod 0644 "$tmp"
mv -fT "$tmp" "${dir}/host_inventory.prom"
trap - EXIT
exit "$failed"
