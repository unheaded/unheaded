#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# write-front-session-env.sh — give a host-unit login front its session
# keys in /etc/unheaded/<front>.env, unseen (ADR-114 N5).
#
# Tyrin and the Zhen web UI's front are host units that read an environment
# file. To keep sessions in the Well each needs AUTH_SESSION_STORE=well and
# the password of its own Well role (bff_tyrin, bff_zhen_ui_front; migration
# 076). The password already lives in /etc/unheaded/compose.env as
# BFF_TYRIN_PASSWORD or BFF_ZHEN_UI_FRONT_PASSWORD (set on the Well with
# scripts/well/set-role-passwords.sh); this script copies it across without
# showing it: it is never printed, never an argument, never echoed. The
# output names the keys written and nothing else.
#
# Usage (as root):
#   scripts/write-front-session-env.sh FRONT [--well HOST:PORT] [--issuer URL] [--ca FILE] [--backup-dir DIR]
#   scripts/write-front-session-env.sh FRONT --off [--backup-dir DIR]
#
#   FRONT            tyrin or zhen-ui-front
#   --well HOST:PORT where the Well listens for this host (IPv6 in brackets).
#                    Needed unless the file already holds WELL_HOST. Tyrin's
#                    verdicts are read from the same WELL_HOST and WELL_PORT
#   --issuer URL     zhen-ui-front only: the issuer the front logs people in
#                    at (AUTH_ISSUER_URL, https). Needed unless the file
#                    already holds it. Naming an issuer is what makes the
#                    front, and no longer the app behind it, do the login
#   --ca FILE        zhen-ui-front only: the CA that signed the issuer's
#                    certificate (UNHEADED_TLS_CA_CERT); default
#                    /etc/unheaded/tls/ca.pem unless the file already holds one
#   --off            take the session keys out again: every AUTH_SESSION_* line,
#                    the limits a person added included (a front does not start
#                    on a limit without a store). For zhen-ui-front the issuer,
#                    its CA and the Well's address too: the front uses none
#                    of them and logs nobody in (the Python app then does it
#                    itself; cmd/zhen-app answers 401). Tyrin keeps WELL_*:
#                    its verdicts are read through them
#   --backup-dir DIR where the file it replaces is kept; default
#                    /var/backups/unheaded-env. Made 0700 if it is not there;
#                    one that others can enter is refused
#
# Every other line of an existing file is kept as it is. The file it replaces
# is kept in the backup directory as <file>.before-sessions-<UTC time>.<random>,
# 0600, and the script says where: that copy is the exact rollback, and it
# holds whatever password the file held.
#
# The file ends 0600 root:root whatever it was before: it holds a password, and
# only systemd reads it, as root, before it drops to the service's account
# (EnvironmentFile= in unheaded-tyrin.service and
# unheaded-zhen-ui-front.service). Neither service opens the file itself, so no
# group is given it. A target that is a symbolic link is refused: replacing it
# would leave the file it names as it was.
#
# For the test (tests/scripts/test_write_front_session_env.sh), not for a host:
#   --compose-env FILE     read the password from FILE
#   --out FILE             write FILE; root is then not required
#
# Exit: 0 written (or --off and there is no file), 1 refused (no compose.env,
# no password in it, a password one of its readers would alter, a link, a
# backup directory others can enter), 2 usage.

set -euo pipefail

me=write-front-session-env
compose_env=/etc/unheaded/compose.env
backup_dir=/var/backups/unheaded-env
out=""
front=""
well=""
issuer=""
ca=""
off=0
test_mode=0

usage() {
    echo "usage: $me.sh tyrin|zhen-ui-front [--well HOST:PORT] [--issuer URL] [--ca FILE] | --off; either with [--backup-dir DIR]" >&2
    exit 2
}

while [ $# -gt 0 ]; do
    case "$1" in
        --well) well="${2:-}"; shift 2 || usage ;;
        --issuer) issuer="${2:-}"; shift 2 || usage ;;
        --ca) ca="${2:-}"; shift 2 || usage ;;
        --off) off=1; shift ;;
        --backup-dir) backup_dir="${2:-}"; shift 2 || usage ;;
        --compose-env) compose_env="${2:-}"; test_mode=1; shift 2 || usage ;;
        --out) out="${2:-}"; test_mode=1; shift 2 || usage ;;
        -h|--help) sed -n '5,/^$/p' "$0"; exit 0 ;;
        -*) echo "$me: unknown argument $1" >&2; exit 2 ;;
        *) [ -z "$front" ] || usage; front="$1"; shift ;;
    esac
done

case "$front" in
    tyrin) password_key=BFF_TYRIN_PASSWORD ;;
    zhen-ui-front) password_key=BFF_ZHEN_UI_FRONT_PASSWORD ;;
    *) usage ;;
esac
[ -n "$out" ] || out="/etc/unheaded/$front.env"

if [ "$front" != zhen-ui-front ] && { [ -n "$issuer" ] || [ -n "$ca" ]; }; then
    echo "$me: --issuer and --ca are for zhen-ui-front; $front's issuer is already in its file" >&2
    exit 2
fi
if [ "$off" = 1 ] && { [ -n "$well" ] || [ -n "$issuer" ] || [ -n "$ca" ]; }; then
    echo "$me: --off takes no other option" >&2
    exit 2
fi

host=""
port=""
if [ -n "$well" ]; then
    # HOST:PORT, with an IPv6 host in brackets.
    port="${well##*:}"
    host="${well%:*}"
    host="${host#[}"
    host="${host%]}"
    case "$port" in
        ''|*[!0-9]*) echo "$me: --well needs HOST:PORT, with a numeric port" >&2; exit 2 ;;
    esac
    case "$host" in
        ''|*[!A-Za-z0-9.:_-]*) echo "$me: --well has a host that is not a name or an address" >&2; exit 2 ;;
    esac
fi
case "$issuer" in
    '') ;;
    https://*[!]A-Za-z0-9.:/_[-]*) echo "$me: --issuer has a character a URL of host and port does not" >&2; exit 2 ;;
    https://?*) ;;
    *) echo "$me: --issuer must be an https URL" >&2; exit 2 ;;
esac
case "$ca" in
    '') ;;
    /*[!A-Za-z0-9./_-]*) echo "$me: --ca has a character a plain path does not" >&2; exit 2 ;;
    /*) ;;
    *) echo "$me: --ca must be an absolute path" >&2; exit 2 ;;
esac

case "$backup_dir" in
    /*) ;;
    *) echo "$me: --backup-dir must be an absolute path" >&2; exit 2 ;;
esac

if [ "$test_mode" = 0 ] && [ "$(id -u)" != 0 ]; then
    echo "$me: run as root (it reads $compose_env and writes $out)" >&2
    exit 2
fi

if [ -L "$out" ]; then
    echo "$me: $out is a symbolic link; run this on the file it names, or make it a file. Nothing written" >&2
    exit 1
fi
if [ "$off" = 1 ] && [ ! -e "$out" ]; then
    echo "$out does not exist: there are no session keys to take out"
    exit 0
fi

# has KEY: the existing file sets KEY to something. systemd takes a key with
# white space around it, so this does too.
has() { [ -f "$out" ] && grep -qE "^[[:space:]]*$1[[:space:]]*=[[:space:]]*[^[:space:]]" "$out"; }

password=""
if [ "$off" = 0 ]; then
    [ -r "$compose_env" ] || {
        echo "$me: cannot read $compose_env: credentials are not stored in this repo, and there is nothing to copy" >&2
        exit 1
    }
    # The last line for the key wins, as it does for compose. The value is
    # held in one variable and written once, below; it is never echoed.
    found=0
    while IFS= read -r line || [ -n "$line" ]; do
        case "$line" in
            "$password_key="*) password="${line#"$password_key="}"; found=1 ;;
        esac
    done <"$compose_env"
    # One layer of matching quotes, as compose reads them.
    case "$password" in
        \"*\") password="${password#\"}"; password="${password%\"}" ;;
        \'*\') password="${password#\'}"; password="${password%\'}" ;;
    esac
    if [ "$found" = 0 ] || [ -z "$password" ]; then
        echo "$me: $password_key is missing or empty in $compose_env; nothing written. Make one, add it there, and set it on the Well with scripts/well/set-role-passwords.sh" >&2
        exit 1
    fi
    # Three readers take this value: systemd's EnvironmentFile, compose, and a
    # shell that sources compose.env for set-role-passwords.sh. Each alters
    # something (quotes, backslashes, white space, #, $, a backquote, ;, &), and
    # a password with one would reach the front other than it reached the Well,
    # which would then refuse it with no hint why. Only characters all three
    # take as they are get through; a value that runs over several lines still
    # has its opening quote here, and does not.
    case "$password" in
        *[!A-Za-z0-9._+/=:@%,-]*)
            echo "$me: $password_key has a character that systemd, compose or a shell would alter (a quote, a dollar sign, a backslash, a space, a newline, # and the like); rotate it to letters, digits and ._+/=:@%,- then run this again. Nothing written" >&2
            exit 1
            ;;
    esac
    # What the front cannot start without, said before anything is written.
    if [ -z "$well" ] && ! has WELL_HOST; then
        echo "$me: $out names no Well: give --well HOST:PORT. Nothing written" >&2
        exit 2
    fi
    if [ "$front" = zhen-ui-front ] && [ -z "$issuer" ] && ! has AUTH_ISSUER_URL; then
        echo "$me: $out names no issuer: give --issuer URL (the front logs people in only when it has one). Nothing written" >&2
        exit 2
    fi
fi

# The keys this run sets or removes; every other line is kept. The last one is
# a pattern: a limit left behind without a store stops the front.
managed="AUTH_SESSION_STORE AUTH_SESSION_WELL_PASSWORD"
if [ "$off" = 1 ]; then
    managed="AUTH_SESSION_*"
    [ "$front" = zhen-ui-front ] && managed="AUTH_ISSUER_URL UNHEADED_TLS_CA_CERT WELL_HOST WELL_PORT WELL_SSLROOTCERT $managed"
else
    [ -n "$well" ] && managed="$managed WELL_HOST WELL_PORT"
    [ -n "$issuer" ] && managed="$managed AUTH_ISSUER_URL"
    [ -n "$ca" ] && managed="$managed UNHEADED_TLS_CA_CERT"
fi
set -f # the pattern is matched against keys, never against file names
is_managed() {
    local k
    for k in $managed; do
        # shellcheck disable=SC2254 # $k is a pattern on purpose
        case "$1" in $k) return 0 ;; esac
    done
    return 1
}
# key_of LINE: the key a line sets, white space around it dropped as systemd
# drops it; empty for a line that sets none.
key_of() {
    local k="${1%%=*}"
    [ "$k" != "$1" ] || return 0
    k="${k#"${k%%[![:space:]]*}"}"
    printf '%s' "${k%"${k##*[![:space:]]}"}"
}

# The backup directory, before anything is written: it will hold passwords.
if [ -f "$out" ]; then
    if [ ! -e "$backup_dir" ] && [ ! -L "$backup_dir" ]; then
        (umask 077 && mkdir -p -- "$backup_dir")
    fi
    # stat does not follow a link, so a linked directory (0777) is refused too.
    if [ ! -d "$backup_dir" ] || [ "$(stat -c %u -- "$backup_dir")" != "$(id -u)" ] ||
        [ $((0$(stat -c %a -- "$backup_dir") & 077)) != 0 ]; then
        echo "$me: $backup_dir must be a directory of this account's that nobody else can enter (0700): the file kept there holds passwords. Nothing written" >&2
        exit 1
    fi
fi

umask 077
tmp="$(mktemp "$out.XXXXXX")" # 0600 and this account's, and it stays so
trap 'rm -f "$tmp"' EXIT

written=""
removed=""
{
    if [ -f "$out" ]; then
        while IFS= read -r line || [ -n "$line" ]; do
            key="$(key_of "$line")"
            if [ -n "$key" ] && is_managed "$key"; then
                case " $removed " in *" $key "*) ;; *) removed="$removed $key" ;; esac
                continue
            fi
            printf '%s\n' "$line"
        done <"$out"
    else
        printf '# Written by scripts/write-front-session-env.sh. Keys: wiki/Service-Auth.md, "Server-side sessions".\n'
    fi
    if [ "$off" = 0 ]; then
        if [ -n "$issuer" ]; then printf 'AUTH_ISSUER_URL=%s\n' "$issuer"; written="$written AUTH_ISSUER_URL"; fi
        if [ -n "$ca" ]; then
            printf 'UNHEADED_TLS_CA_CERT=%s\n' "$ca"; written="$written UNHEADED_TLS_CA_CERT"
        elif [ "$front" = zhen-ui-front ] && ! has UNHEADED_TLS_CA_CERT; then
            printf 'UNHEADED_TLS_CA_CERT=/etc/unheaded/tls/ca.pem\n'; written="$written UNHEADED_TLS_CA_CERT"
        fi
        if [ -n "$well" ]; then
            printf 'WELL_HOST=%s\nWELL_PORT=%s\n' "$host" "$port"; written="$written WELL_HOST WELL_PORT"
        fi
        if ! has WELL_SSLROOTCERT; then
            printf 'WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt\n'; written="$written WELL_SSLROOTCERT"
        fi
        printf 'AUTH_SESSION_STORE=well\n'
        printf 'AUTH_SESSION_WELL_PASSWORD=%s\n' "$password"
        written="$written AUTH_SESSION_STORE AUTH_SESSION_WELL_PASSWORD"
    fi
} >"$tmp"
password=""

note="mode 0600"
if [ -f "$out" ]; then
    # The file being replaced is the rollback. mktemp: 0600, and never a name
    # that is taken, so a second run in the same second loses nothing.
    keep="$(mktemp "$backup_dir/${out##*/}.before-sessions-$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")"
    cat -- "$out" >"$keep"
    was="$(stat -c %a -- "$out")"
    if [ $((0$was & 077)) != 0 ]; then
        note="mode 0600 (it was 0$was: whoever that let in could read what it held)"
    fi
fi
mv -f -- "$tmp" "$out"
trap - EXIT

if [ "$off" = 1 ]; then
    echo "wrote $out without its session keys, $note"
    echo "removed:${removed:- nothing, there were none}"
else
    echo "wrote $out, $note"
    echo "keys:$written"
fi
if [ -n "${keep:-}" ]; then
    echo "the file it replaces, passwords included, is kept as $keep (0600); delete it once the change has proved itself"
fi
