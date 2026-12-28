#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# planned-stop.sh: mark a stop as planned, so it spends no error budget
# (ADR-147 decision 4, S-SEE-AND-SURVIVE Phase 8).
#
#   scripts/monitoring/planned-stop.sh all 30m          # the whole stack, 30 minutes
#   scripts/monitoring/planned-stop.sh wotan 2h         # one SLO, or one container by name
#   scripts/monitoring/planned-stop.sh --list           # active marks: scope and UTC end
#   scripts/monitoring/planned-stop.sh --end wotan      # end one mark now
#   scripts/monitoring/planned-stop.sh --end            # end every mark now
#   scripts/monitoring/planned-stop.sh --max            # the longest mark it writes
#   scripts/monitoring/planned-stop.sh --check 8h       # 0 if it would write one that long; writes nothing
#
# It writes unheaded_planned_stop_until_timestamp_seconds{scope} into
# planned_stop.prom in huginn's textfile directory (PLANNED_STOP_DIR,
# default /var/lib/unheaded/textfile); huginn forwards it with its host's
# name, so run it on the host that stops. slo:good counts a minute under a
# mark for the SLO's name or "all" as good if the mark is of one of the SLO's
# own hosts (cmd/alert-policy), and ContainerStopped stays quiet for a container
# under a mark for its name or "all" (rules/containers.yml), as do the alerts
# made from the registry (wiki/Expectations.md, "Planned stops"). A silence
# (maintenance.sh) only stops mail; a mark stops the budget burning.
# maintenance.sh --planned and kingdom-shutdown.sh / kingdom-startup.sh call
# this.
#
# The directory is root's: as a normal user the write goes through
# PLANNED_STOP_SUDO (default "sudo -n"; empty writes directly, for tests).
# Scope: [a-z0-9][a-z0-9_.-]{0,63}. Duration: <n>m, <n>h or <n>d.
#
# The longest mark is defaults.planned_stop_max of the registry of expected
# signals, which bounds what the generated rules honour too (wiki/Expectations.md,
# "Planned stops"). Read from the first of these there is: PLANNED_STOP_REGISTRY
# (a path), the registry of the repository this script is in,
# /etc/unheaded/expectations.yaml. With none, or none that has the key, 30d.
# PLANNED_STOP_MAX overrides it. A value that cannot be read is refused.
# A mark past its time is dropped on the next write.
set -euo pipefail

dir="${PLANNED_STOP_DIR:-/var/lib/unheaded/textfile}"
file="${dir}/planned_stop.prom"
metric="unheaded_planned_stop_until_timestamp_seconds"
scope_re='^[a-z0-9][a-z0-9_.-]{0,63}$'
usage() { sed -n '5,15p' "$0"; }
longest_default=30d # pkg/expectations has the same two (defaultPlannedStop, maxPlannedStop)
longest_bound=90d
bad() { echo "planned-stop: $*" >&2; exit 2; }

# seconds <duration>: in seconds, or 1 for what is no duration over zero.
seconds() {
    [[ "$1" =~ ^([0-9]{1,6})([mhd])$ ]] || return 1
    local n=$((10#${BASH_REMATCH[1]})) unit=60
    case "${BASH_REMATCH[2]}" in
        h) unit=3600 ;;
        d) unit=86400 ;;
    esac
    ((n > 0)) || return 1
    echo $((n * unit))
}

# registry: the path of the registry to read, or nothing when there is none.
registry() {
    if [[ -n "${PLANNED_STOP_REGISTRY:-}" ]]; then
        echo "$PLANNED_STOP_REGISTRY"
        return
    fi
    local f
    for f in "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/../../config/monitoring/expectations.yaml" /etc/unheaded/expectations.yaml; do
        # A directory that may not be entered hides a registry: longest says so.
        if [[ -e "$f" || (-d "$(dirname "$f")" && ! -x "$(dirname "$f")") ]]; then
            echo "$f"
            return
        fi
    done
}

# longest: the longest mark, as written. There may be no YAML parser here, so
# the key is read from a line of its own; written any other way it is refused,
# not taken for absent.
longest() {
    local v="${PLANNED_STOP_MAX:-}" from=PLANNED_STOP_MAX f text found secs
    if [[ -z "$v" ]]; then
        f="$(registry)"
        [[ -n "$f" ]] || { echo "$longest_default"; return; }
        text="$(sed -E '/^[[:space:]]*#/d; s/[[:space:]]#.*//' "$f")" || bad "cannot read ${f}, which says how long a mark may be"
        found="$(grep -E "planned_stop_max[\"']?[[:space:]]*:" <<<"$text" || true)"
        [[ -n "$found" ]] || { echo "$longest_default"; return; }
        from="planned_stop_max of ${f}"
        [[ "$found" =~ ^[[:space:]]+planned_stop_max:[[:space:]]+[\"\']?([0-9]+[mhd])[\"\']?[[:space:]]*$ ]] ||
            bad "${from}: want one line 'planned_stop_max: <n>m, <n>h or <n>d', got '${found}'"
        v="${BASH_REMATCH[1]}"
    fi
    secs="$(seconds "$v")" || bad "${from} '${v}': want <n>m, <n>h or <n>d, over zero"
    ((secs <= $(seconds "$longest_bound"))) || bad "${from} '${v}': at most ${longest_bound}"
    echo "$v"
}

# checked <duration>: its seconds; exits 2 if no mark may be that long.
checked() {
    local secs max
    secs="$(seconds "$1")" || bad "duration '$1': want <n>m, <n>h or <n>d"
    max="$(longest)" || exit 2
    ((secs <= $(seconds "$max"))) || bad "duration '$1': at most ${max}"
    echo "$secs"
}

# as_writer: the command the file is written through, "" for none.
as_writer() {
    if [[ "$(id -u)" -ne 0 ]]; then
        echo "${PLANNED_STOP_SUDO-sudo -n}"
    fi
}

# marks: "scope until" per line, from the current file, past ones dropped. A
# file that cannot be read is an error: written over, its marks would be gone.
# Other accounts write in the directory too. What is no regular file of the
# writer's own holds no mark: copied from it, a forged one would become root's.
marks() {
    local now writer=0 is
    now="$(date +%s)"
    [[ -n "$(as_writer)" ]] || writer="$(id -u)"
    is="$(stat -c '%F %u' -- "$file" 2>/dev/null || true)"
    case "$is" in
        "") return 0 ;;
        "regular file ${writer}" | "regular empty file ${writer}") ;;
        *)
            echo "planned-stop: ${file} is not uid ${writer}'s own file (${is}): its marks do not count" >&2
            return 0
            ;;
    esac
    [[ -r "$file" ]] || return 1
    timeout 10 dd if="$file" iflag=nonblock,nofollow bs=65536 count=16 2>/dev/null |
        sed -n "s/^${metric}{scope=\"\\([a-z0-9][a-z0-9_.-]*\\)\"} \\([0-9][0-9]*\\)\$/\\1 \\2/p" |
        awk -v now="$now" '$2 > now'
}

# write <marks text>: the whole file, atomically, through PLANNED_STOP_SUDO.
write() {
    local sudo beside
    tmp="$(mktemp)"
    trap 'rm -f "$tmp"' EXIT
    # Other accounts write in the directory: a name nobody could take before.
    beside="$(mktemp -u "${dir}/.planned_stop.XXXXXXXXXXXX")"
    {
        echo "# HELP ${metric} Until when a stop of this scope (all, an SLO or a container) is planned (scripts/monitoring/planned-stop.sh)"
        echo "# TYPE ${metric} gauge"
        [[ -n "$1" ]] && awk -v m="$metric" '{ printf "%s{scope=\"%s\"} %s\n", m, $1, $2 }' <<<"$1"
    } >"$tmp"
    sudo="$(as_writer)"
    # What a killed run of the writer left there goes after an hour.
    # shellcheck disable=SC2086 # sudo is "" or a command and its flag
    $sudo find "${dir}/" -maxdepth 1 -type f -user "$([[ -n "$sudo" ]] && echo 0 || id -u)" -name '.planned_stop.*' -mmin +60 -delete 2>/dev/null || true
    # shellcheck disable=SC2086 # sudo is "" or a command and its flag
    if ! $sudo install -T -m 0644 "$tmp" "$beside" || ! $sudo mv -fT "$beside" "$file"; then
        $sudo rm -f -- "$beside" || true
        echo "planned-stop: cannot write ${file}: run with sudo" >&2
        exit 1
    fi
}

case "${1:-}" in
"" | -h | --help)
    usage
    ;;
--list)
    marks | while read -r s u; do
        echo "$s $(date -u -d "@$u" +%Y-%m-%dT%H:%M:%SZ)"
    done
    ;;
--end)
    if [[ -n "${2:-}" ]]; then
        [[ "$2" =~ $scope_re ]] || bad "scope '$2': want [a-z0-9][a-z0-9_.-]{0,63}"
        have="$(marks)" || bad "cannot read ${file}"
        write "$(awk -v s="$2" '$1 != s' <<<"$have" | sed '/^$/d')"
        echo "[ok] ended the planned stop of $2"
    else
        write ""
        echo "[ok] ended every planned stop"
    fi
    ;;
--max)
    longest
    ;;
--check)
    checked "${2:-}" >/dev/null
    ;;
*)
    scope="$1"
    dur="${2:-}"
    [[ "$scope" =~ $scope_re ]] || bad "scope '$scope': want all, an SLO or a container name ([a-z0-9][a-z0-9_.-]{0,63})"
    secs="$(checked "$dur")" || exit 2
    until=$(($(date +%s) + secs))
    have="$(marks)" || bad "cannot read ${file}"
    write "$( { awk -v s="$scope" '$1 != s' <<<"$have"; echo "$scope $until"; } | sed '/^$/d')"
    echo "[ok] planned stop of ${scope} until $(date -u -d "@$until" +%Y-%m-%dT%H:%M:%SZ)"
    ;;
esac
