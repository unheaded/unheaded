#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test_write_front_session_env.sh — scripts/write-front-session-env.sh
# against a throwaway compose.env and throwaway targets. No root, nothing
# under /etc.
#
# Holds the script to: each front gets its own role's password and no other;
# the password is in the file and in nothing the script prints; every other
# line of an existing file is kept, its mode too, and the file it replaces is
# kept beside it; --off takes the keys out again; it fails loud, and writes
# nothing, when there is no compose.env, no password, a password systemd
# would alter, no Well named, or (the Zhen front) no issuer named.

set -euo pipefail
cd "$(dirname "$0")/../.."

script=scripts/write-front-session-env.sh
fail() { echo "FAIL: $*" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# Made-up values, not credentials: they exist only in this temp directory.
rnd() { od -An -N8 -tx1 /dev/urandom | tr -d ' \n'; }
tyrin_secret="fixture-t-$(rnd)"
zhen_secret="fixture-z-$(rnd)"
old_secret="fixture-old-$(rnd)"
verdict_secret="fixture-v-$(rnd)"
{
    echo '# compose.env fixture'
    echo "BFF_WIKI_SERVER_PASSWORD=other-fixture-value"
    echo "BFF_TYRIN_PASSWORD=stale-fixture-value"
    echo "BFF_TYRIN_PASSWORD=\"$tyrin_secret\""
    echo "BFF_ZHEN_UI_FRONT_PASSWORD=$zhen_secret"
} >"$tmp/compose.env"

run() { bash "$script" "$@" --compose-env "$tmp/compose.env"; }
quiet() { # the two secrets appear in nothing the script printed
    if grep -qF -e "$tyrin_secret" -e "$zhen_secret" -e "$old_secret" -e "$verdict_secret" "$tmp/stdout" "$tmp/stderr"; then
        fail "$1: a password was printed"
    fi
}

# ── Tyrin: an existing file, 0600, with its own keys ─────────────────────
t="$tmp/tyrin.env"
{
    echo '# tyrin.env fixture'
    echo "TYRIN_WELL_PASSWORD=$verdict_secret"
    echo 'WELL_HOST=127.0.0.1'
    echo 'WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt'
    echo 'AUTH_ISSUER_URL=https://auth:19020'
    echo 'AUTH_SESSION_STORE=dev-memory'
    echo "AUTH_SESSION_WELL_PASSWORD=$old_secret"
    echo 'TYRIN_LISTEN=127.0.0.1:20003'
} >"$t"
chmod 0600 "$t"
before="$(cat "$t")"

run tyrin --out "$t" >"$tmp/stdout" 2>"$tmp/stderr" || fail "tyrin: the script failed: $(cat "$tmp/stderr")"
quiet tyrin
grep -qx 'AUTH_SESSION_STORE=well' "$t" || fail "tyrin: AUTH_SESSION_STORE"
grep -qx "AUTH_SESSION_WELL_PASSWORD=$tyrin_secret" "$t" || fail "tyrin: its own role's password is not in the file (the last line for the key, unquoted)"
[ "$(grep -c '^AUTH_SESSION_STORE=' "$t")" = 1 ] || fail "tyrin: AUTH_SESSION_STORE is there twice"
[ "$(grep -c '^AUTH_SESSION_WELL_PASSWORD=' "$t")" = 1 ] || fail "tyrin: the old session password line was kept"
if grep -qF -e "$zhen_secret" -e other-fixture-value -e stale-fixture-value -e "$old_secret" "$t"; then fail "tyrin: another value was copied or kept"; fi
for line in "TYRIN_WELL_PASSWORD=$verdict_secret" 'WELL_HOST=127.0.0.1' 'WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt' \
    'AUTH_ISSUER_URL=https://auth:19020' 'TYRIN_LISTEN=127.0.0.1:20003' '# tyrin.env fixture'; do
    grep -qxF "$line" "$t" || fail "tyrin: the line '${line%%=*}' of the existing file was not kept"
done
[ "$(grep -c '^WELL_SSLROOTCERT=' "$t")" = 1 ] || fail "tyrin: WELL_SSLROOTCERT was added beside the one there"
if grep -q '^WELL_PORT=\|^UNHEADED_TLS_CA_CERT=' "$t"; then fail "tyrin: a key nobody asked for was written"; fi
[ "$(stat -c '%a' "$t")" = 600 ] || fail "tyrin: mode is $(stat -c '%a' "$t"), want the 600 it had"
grep -q 'keys:.* AUTH_SESSION_STORE AUTH_SESSION_WELL_PASSWORD' "$tmp/stdout" || fail "tyrin: the key names were not listed"
keep="$(find "$tmp" -name 'tyrin.env.before-sessions-*')"
[ "$(wc -l <<<"$keep")" = 1 ] && [ -n "$keep" ] || fail "tyrin: want one copy of the file it replaced, got: $keep"
[ "$(cat "$keep")" = "$before" ] || fail "tyrin: the kept copy is not the file as it was"
[ "$(stat -c '%a' "$keep")" = 600 ] || fail "tyrin: the kept copy is mode $(stat -c '%a' "$keep")"
[ "$(find "$tmp" -name 'tyrin.env.??????' | wc -l)" = 0 ] || fail "tyrin: a temporary file was left beside the target"

# --off: the two keys go, everything else stays.
rm -f "$keep"
run tyrin --off --out "$t" >"$tmp/stdout" 2>"$tmp/stderr" || fail "tyrin --off failed: $(cat "$tmp/stderr")"
quiet "tyrin --off"
if grep -q '^AUTH_SESSION_STORE=\|^AUTH_SESSION_WELL_PASSWORD=' "$t"; then fail "tyrin --off: a session key is still there"; fi
grep -qx 'AUTH_ISSUER_URL=https://auth:19020' "$t" || fail "tyrin --off: took Tyrin's issuer out; its login stays, in memory"
grep -qxF "TYRIN_WELL_PASSWORD=$verdict_secret" "$t" || fail "tyrin --off: lost a line that is not a session key"

# ── the Zhen front: no file yet ──────────────────────────────────────────
z="$tmp/zhen-ui-front.env"
run zhen-ui-front --out "$z" --well '[fd00::1]:5433' --issuer https://auth:19020 >"$tmp/stdout" 2>"$tmp/stderr" \
    || fail "zhen-ui-front: the script failed: $(cat "$tmp/stderr")"
quiet zhen-ui-front
for line in 'AUTH_ISSUER_URL=https://auth:19020' 'UNHEADED_TLS_CA_CERT=/etc/unheaded/tls/ca.pem' 'WELL_HOST=fd00::1' 'WELL_PORT=5433' \
    'WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt' 'AUTH_SESSION_STORE=well' "AUTH_SESSION_WELL_PASSWORD=$zhen_secret"; do
    grep -qxF "$line" "$z" || fail "zhen-ui-front: '${line%%=*}' is not in the new file as asked"
done
if grep -qF -e "$tyrin_secret" -e other-fixture-value "$z"; then fail "zhen-ui-front: another front's password was copied"; fi
[ "$(stat -c '%a' "$z")" = 600 ] || fail "zhen-ui-front: a new file is mode $(stat -c '%a' "$z"), want 600"
[ "$(find "$tmp" -name 'zhen-ui-front.env.before-sessions-*' | wc -l)" = 0 ] || fail "zhen-ui-front: a copy of a file that did not exist"

# A second run with a host's own CA keeps what is there and changes what is
# asked, and keeps a mode the host gave the file.
chmod 0640 "$z"
run zhen-ui-front --out "$z" --ca /etc/unheaded/tls/zhen-ui-front/ca.pem >"$tmp/stdout" 2>"$tmp/stderr" || fail "zhen-ui-front, second run: $(cat "$tmp/stderr")"
grep -qx 'UNHEADED_TLS_CA_CERT=/etc/unheaded/tls/zhen-ui-front/ca.pem' "$z" || fail "zhen-ui-front: --ca"
[ "$(grep -c '^UNHEADED_TLS_CA_CERT=' "$z")" = 1 ] || fail "zhen-ui-front: two CA lines"
grep -qx 'WELL_HOST=fd00::1' "$z" || fail "zhen-ui-front: the Well named before was dropped"
grep -qx 'AUTH_ISSUER_URL=https://auth:19020' "$z" || fail "zhen-ui-front: the issuer named before was dropped"
[ "$(stat -c '%a' "$z")" = 640 ] || fail "zhen-ui-front: mode is $(stat -c '%a' "$z"), want the 640 the file had"

# --off: the front stops logging people in.
run zhen-ui-front --off --out "$z" >"$tmp/stdout" 2>"$tmp/stderr" || fail "zhen-ui-front --off failed"
if grep -q '^AUTH_SESSION_STORE=\|^AUTH_SESSION_WELL_PASSWORD=\|^AUTH_ISSUER_URL=' "$z"; then fail "zhen-ui-front --off: a login key is still there"; fi
grep -qx 'WELL_HOST=fd00::1' "$z" || fail "zhen-ui-front --off: lost a line it does not manage"

# ── refusals: loud, and nothing written ──────────────────────────────────
refuse() { # label want-exit want-text args...
    local label=$1 want=$2 text=$3 code=0
    shift 3
    local target="$tmp/refused.env"
    rm -f "$target"
    bash "$script" "$@" --out "$target" >"$tmp/stdout" 2>"$tmp/stderr" || code=$?
    [ "$code" = "$want" ] || fail "$label: exit $code, want $want ($(cat "$tmp/stderr"))"
    grep -q -- "$text" "$tmp/stderr" || fail "$label: stderr does not say '$text': $(cat "$tmp/stderr")"
    [ ! -e "$target" ] || fail "$label: a file was written"
    [ "$(find "$tmp" -name 'refused.env*' | wc -l)" = 0 ] || fail "$label: something was left beside the target"
    quiet "$label"
}
refuse "no compose.env" 1 'cannot read' tyrin --well 127.0.0.1:5432 --compose-env "$tmp/absent.env"
grep -v '^BFF_ZHEN_UI_FRONT_PASSWORD=' "$tmp/compose.env" >"$tmp/no-zhen.env"
refuse "no password for this front" 1 'BFF_ZHEN_UI_FRONT_PASSWORD is missing or empty' zhen-ui-front --well 127.0.0.1:5432 --issuer https://auth:19020 --compose-env "$tmp/no-zhen.env"
echo 'BFF_TYRIN_PASSWORD=' >"$tmp/empty.env"
refuse "an empty password" 1 'missing or empty' tyrin --well 127.0.0.1:5432 --compose-env "$tmp/empty.env"
for bad in 'with space' 'with#hash' 'with\backslash' "with'quote"; do
    echo "BFF_TYRIN_PASSWORD=$bad" >"$tmp/bad.env"
    refuse "a password systemd would alter ($bad)" 1 'would alter' tyrin --well 127.0.0.1:5432 --compose-env "$tmp/bad.env"
done
refuse "no Well named" 2 'names no Well' tyrin --compose-env "$tmp/compose.env"
refuse "the Zhen front with no issuer" 2 'names no issuer' zhen-ui-front --well 127.0.0.1:5432 --compose-env "$tmp/compose.env"
refuse "a plain-http issuer" 2 'https' zhen-ui-front --well 127.0.0.1:5432 --issuer http://auth:19020 --compose-env "$tmp/compose.env"
refuse "an issuer with a space" 2 'issuer' zhen-ui-front --well 127.0.0.1:5432 --issuer 'https://auth:19020 X=1' --compose-env "$tmp/compose.env"
refuse "a Well with no port" 2 'HOST:PORT' tyrin --well 127.0.0.1 --compose-env "$tmp/compose.env"
refuse "a Well host with a newline" 2 'not a name or an address' tyrin --well $'127.0.0.1\nX=1:5432' --compose-env "$tmp/compose.env"
refuse "a relative CA" 2 'absolute' zhen-ui-front --well 127.0.0.1:5432 --issuer https://auth:19020 --ca ca.pem --compose-env "$tmp/compose.env"
refuse "an issuer for Tyrin" 2 'zhen-ui-front' tyrin --well 127.0.0.1:5432 --issuer https://auth:19020 --compose-env "$tmp/compose.env"
refuse "another front" 2 'usage' wiki-server --well 127.0.0.1:5432 --compose-env "$tmp/compose.env"
refuse "no front" 2 'usage' --well 127.0.0.1:5432 --compose-env "$tmp/compose.env"
refuse "--off with an option" 2 'no other option' tyrin --off --well 127.0.0.1:5432 --compose-env "$tmp/compose.env"

# Without the test flags it is root's to run, and says so before it reads anything.
if [ "$(id -u)" != 0 ]; then
    code=0
    bash "$script" tyrin --well 127.0.0.1:5432 >"$tmp/stdout" 2>"$tmp/stderr" || code=$?
    [ "$code" = 2 ] && grep -q 'run as root' "$tmp/stderr" || fail "not root: exit $code, $(cat "$tmp/stderr")"
fi

echo "PASS: write-front-session-env copies each front's own password unseen, keeps the rest of the file, and refuses loudly"
