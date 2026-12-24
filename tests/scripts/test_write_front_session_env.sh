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
# line of an existing file is kept, and the file it replaces is kept in a
# directory nobody else can enter; the file ends 0600 whatever its mode was;
# --off takes every key out again that would stop the front or that the script
# wrote; it fails loud, and writes nothing, when there is no compose.env, no
# password, a password one of its readers would alter, no Well named, (the
# Zhen front) no issuer named, a link for a target, or a backup directory
# others can enter.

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

backups="$tmp/backups"
run() { bash "$script" "$@" --compose-env "$tmp/compose.env" --backup-dir "$backups"; }
mode() { stat -c '%a' "$1"; }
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
[ "$(mode "$t")" = 600 ] || fail "tyrin: mode is $(mode "$t"), want 600"
grep -q 'keys:.* AUTH_SESSION_STORE AUTH_SESSION_WELL_PASSWORD' "$tmp/stdout" || fail "tyrin: the key names were not listed"
keep="$(find "$backups" -name 'tyrin.env.before-sessions-*')"
[ "$(wc -l <<<"$keep")" = 1 ] && [ -n "$keep" ] || fail "tyrin: want one copy of the file it replaced, got: $keep"
[ "$(cat "$keep")" = "$before" ] || fail "tyrin: the kept copy is not the file as it was"
[ "$(mode "$keep")" = 600 ] || fail "tyrin: the kept copy is mode $(mode "$keep")"
[ "$(mode "$backups")" = 700 ] || fail "tyrin: the backup directory was made $(mode "$backups"), want 700"
grep -qF "$keep" "$tmp/stdout" || fail "tyrin: the script does not say where the copy is: $(cat "$tmp/stdout")"
[ -z "$(find "$tmp" -maxdepth 1 -name '*.before-sessions-*')" ] || fail "tyrin: a copy was left beside the file, where the directory is not private"
[ "$(find "$tmp" -name 'tyrin.env.??????' | wc -l)" = 0 ] || fail "tyrin: a temporary file was left beside the target"

# A second run in the same second does not overwrite the first copy.
run tyrin --out "$t" >"$tmp/stdout" 2>"$tmp/stderr" || fail "tyrin, again: $(cat "$tmp/stderr")"
run tyrin --out "$t" >"$tmp/stdout" 2>"$tmp/stderr" || fail "tyrin, again: $(cat "$tmp/stderr")"
[ "$(find "$backups" -name 'tyrin.env.before-sessions-*' | wc -l)" = 3 ] || fail "tyrin: three runs over a file did not keep three copies"
[ "$(cat "$keep")" = "$before" ] || fail "tyrin: a later run changed the first copy"

# --off: no AUTH_SESSION_* line is left, the limits a person added included
# (pkg/bff refuses a limit without a store, so Tyrin would not start), however
# systemd lets them be spelled. Everything else stays, Tyrin's Well above all.
{
    echo 'AUTH_SESSION_IDLE=45m'
    echo 'AUTH_SESSION_MAX_AGE=8h'
    echo '  AUTH_SESSION_RETENTION = 24h'
    echo 'AUTH_SESSION_MAX_PER_USER=5'
    echo 'AUTH_SESSION_MAX_CLOCK_SKEW=2m'
    echo 'AUTH_SESSION_MISS_BUDGET=30'
    echo 'AUTH_SESSION_WELL_SSLMODE=verify-ca'
    echo '# AUTH_SESSION_IDLE is a note, and stays'
} >>"$t"
run tyrin --off --out "$t" >"$tmp/stdout" 2>"$tmp/stderr" || fail "tyrin --off failed: $(cat "$tmp/stderr")"
quiet "tyrin --off"
if grep -q '^[[:space:]]*AUTH_SESSION_' "$t"; then fail "tyrin --off: a session key is still there: $(grep -o '^[[:space:]]*AUTH_SESSION_[A-Z_]*' "$t" | tr '\n' ' ')"; fi
grep -q 'removed:.* AUTH_SESSION_WELL_PASSWORD.* AUTH_SESSION_IDLE.* AUTH_SESSION_RETENTION' "$tmp/stdout" || fail "tyrin --off: the keys taken out are not named: $(cat "$tmp/stdout")"
for line in 'AUTH_ISSUER_URL=https://auth:19020' "TYRIN_WELL_PASSWORD=$verdict_secret" 'WELL_HOST=127.0.0.1' \
    'WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt' '# AUTH_SESSION_IDLE is a note, and stays'; do
    grep -qxF "$line" "$t" || fail "tyrin --off: lost '${line%%=*}', which Tyrin needs without sessions in the Well"
done
[ "$(mode "$t")" = 600 ] || fail "tyrin --off: mode is $(mode "$t"), want 600"

# --off with no file: nothing to do, and no file is made.
run tyrin --off --out "$tmp/none.env" >"$tmp/stdout" 2>"$tmp/stderr" || fail "--off with no file failed: $(cat "$tmp/stderr")"
[ ! -e "$tmp/none.env" ] || fail "--off with no file made one"

# A file others can read ends 0600: it now holds a password. Its old mode is
# said, and the copy of it is private too.
for m in 0644 0640 0604; do
    w="$tmp/wide-$m.env"
    echo 'WELL_HOST=127.0.0.1' >"$w"
    chmod "$m" "$w"
    run tyrin --out "$w" >"$tmp/stdout" 2>"$tmp/stderr" || fail "a $m file: $(cat "$tmp/stderr")"
    [ "$(mode "$w")" = 600 ] || fail "a $m file holds the password at mode $(mode "$w"), want 600"
    grep -q "it was $m" "$tmp/stdout" || fail "a $m file: its old mode is not said: $(cat "$tmp/stdout")"
    [ "$(mode "$(find "$backups" -name "wide-$m.env.before-sessions-*")")" = 600 ] || fail "a $m file: the copy is not 0600"
done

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
[ "$(mode "$z")" = 600 ] || fail "zhen-ui-front: a new file is mode $(mode "$z"), want 600"
[ "$(find "$tmp" -name 'zhen-ui-front.env.before-sessions-*' | wc -l)" = 0 ] || fail "zhen-ui-front: a copy of a file that did not exist"

# A second run with a host's own CA keeps what is there and changes what is
# asked.
run zhen-ui-front --out "$z" --ca /etc/unheaded/tls/zhen-ui-front/ca.pem >"$tmp/stdout" 2>"$tmp/stderr" || fail "zhen-ui-front, second run: $(cat "$tmp/stderr")"
grep -qx 'UNHEADED_TLS_CA_CERT=/etc/unheaded/tls/zhen-ui-front/ca.pem' "$z" || fail "zhen-ui-front: --ca"
[ "$(grep -c '^UNHEADED_TLS_CA_CERT=' "$z")" = 1 ] || fail "zhen-ui-front: two CA lines"
grep -qx 'WELL_HOST=fd00::1' "$z" || fail "zhen-ui-front: the Well named before was dropped"
grep -qx 'AUTH_ISSUER_URL=https://auth:19020' "$z" || fail "zhen-ui-front: the issuer named before was dropped"

# --off: the front stops logging people in, and nothing the script wrote is
# left. A line it never wrote stays.
echo 'AUTH_KEY_FILE=/etc/unheaded/keys/zhen-ui-front.key' >>"$z"
run zhen-ui-front --off --out "$z" >"$tmp/stdout" 2>"$tmp/stderr" || fail "zhen-ui-front --off failed"
if grep -q '^AUTH_SESSION_\|^AUTH_ISSUER_URL=\|^UNHEADED_TLS_CA_CERT=\|^WELL_' "$z"; then fail "zhen-ui-front --off: a key the script wrote is still there: $(cut -d= -f1 "$z" | tr '\n' ' ')"; fi
grep -qx 'AUTH_KEY_FILE=/etc/unheaded/keys/zhen-ui-front.key' "$z" || fail "zhen-ui-front --off: lost a line it does not manage"

# ── refusals: loud, and nothing written ──────────────────────────────────
refuse() { # label want-exit want-text args...
    local label=$1 want=$2 text=$3 code=0
    shift 3
    local target="$tmp/refused.env"
    rm -f "$target"
    bash "$script" --backup-dir "$backups" "$@" --out "$target" >"$tmp/stdout" 2>"$tmp/stderr" || code=$?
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
# The last two are values that run over two lines, as compose reads them.
for bad in 'with space' 'with#hash' 'with\backslash' "with'quote" 'with"quote' 'with$HOME' '"with$HOME"' 'with`id`' 'with;semi' 'with&amp' \
    $'with\ttab' $'with\rreturn' $'"first\nsecond"' $'\'first\nsecond\''; do
    printf 'BFF_TYRIN_PASSWORD=%s\n' "$bad" >"$tmp/bad.env"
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
refuse "a relative backup directory" 2 'absolute' tyrin --well 127.0.0.1:5432 --compose-env "$tmp/compose.env" --backup-dir backups
refuse "--off with an option" 2 'no other option' tyrin --off --well 127.0.0.1:5432 --compose-env "$tmp/compose.env"

# Refused with the target left exactly as it was: a link (a rename would
# replace the link and leave the file it names), and a backup directory that
# others can enter or that is a link.
untouched() { # label want-text target backup-dir
    local label=$1 text=$2 target=$3 dir=$4 code=0 was
    was="$(cat "$target")"
    bash "$script" tyrin --compose-env "$tmp/compose.env" --out "$target" --backup-dir "$dir" >"$tmp/stdout" 2>"$tmp/stderr" || code=$?
    [ "$code" = 1 ] || fail "$label: exit $code, want 1 ($(cat "$tmp/stderr"))"
    grep -q -- "$text" "$tmp/stderr" || fail "$label: stderr does not say '$text': $(cat "$tmp/stderr")"
    [ "$(cat "$target")" = "$was" ] || fail "$label: the file was changed"
    quiet "$label"
}
echo 'WELL_HOST=127.0.0.1' >"$tmp/real.env"
ln -s "$tmp/real.env" "$tmp/link.env"
untouched "a link" 'symbolic link' "$tmp/link.env" "$backups"
[ -L "$tmp/link.env" ] || fail "a link: it was replaced"
mkdir -m 0755 "$tmp/open"
untouched "an open backup directory" 'nobody else can enter' "$tmp/real.env" "$tmp/open"
[ "$(mode "$tmp/open")" = 755 ] || fail "an open backup directory: its mode was changed"
[ -z "$(ls -A "$tmp/open")" ] || fail "an open backup directory: something was put in it"
ln -s "$backups" "$tmp/linked"
untouched "a backup directory that is a link" 'nobody else can enter' "$tmp/real.env" "$tmp/linked"

# Without the test flags it is root's to run, and says so before it reads anything.
if [ "$(id -u)" != 0 ]; then
    code=0
    bash "$script" tyrin --well 127.0.0.1:5432 >"$tmp/stdout" 2>"$tmp/stderr" || code=$?
    [ "$code" = 2 ] && grep -q 'run as root' "$tmp/stderr" || fail "not root: exit $code, $(cat "$tmp/stderr")"
fi

echo "PASS: write-front-session-env copies each front's own password unseen, keeps the rest of the file, and refuses loudly"
