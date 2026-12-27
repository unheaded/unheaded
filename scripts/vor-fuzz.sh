#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.
#
# scripts/vor-fuzz.sh — quick parser fuzz of cs/vor's GET /api/search?q=
#
# Probes for: crash conditions, odd HTTP status codes, parser confusion.
# Records every (input, http_code, body_first_120_chars) in a CSV.

set -euo pipefail

VOR_URL="${VOR_URL:-http://127.0.0.1:20110}"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
OUT="${OUT:-$(mktemp "${TMPDIR:-/tmp}/vor-fuzz-results.XXXXXX.csv")}"

# answers: vor says 200 to a plain search.
answers() { [[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$VOR_URL/api/search?q=test")" == 200 ]]; }
answers || { echo "vor does not answer at $VOR_URL: nothing was probed" >&2; exit 1; }

echo "input,http,body_first120" > "$OUT"

# probe LABEL URL [curl option...]: one row; 000 is no answer. The URL goes in
# a file: a long one does not fit in an argument.
probe() {
    local label=$1 url=$2 code body
    shift 2
    : > "$work/body"
    printf 'url = "%s"\n' "$url" > "$work/url"
    code=$(curl -s -o "$work/body" -w "%{http_code}" --max-time 10 --path-as-is "$@" -K "$work/url") || code="${code:-000}"
    body=$(head -c 120 "$work/body" | tr '\n\r\0' '   ')
    printf '%s,%s,"%s"\n' "$label" "$code" "$body" >> "$OUT"
}

# Probe 1: classic injection chars (escaped)
for c in ';' '%' '?' '#' '&' '=' '+' $'\n' $'\r' $'\t' '\' '"' "'" '<' '>' '|' '`' '$' '(' ')' '[' ']' '{' '}'; do
    enc=$(printf '%s' "$c" | python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.stdin.buffer.read()))')
    probe "char:${enc}" "$VOR_URL/api/search?q=test${enc}test"
done

# Probe 2: very long queries (DoS surface)
for n in 100 1000 10000 100000 1000000; do
    probe "len=$n" "$VOR_URL/api/search?q=$(printf '%*s' "$n" '' | tr ' ' q)"
done

# Probe 3: malformed percent encoding
for v in '%' '%g' '%0' '%X' '%FF' '%%' '%00'; do
    probe "malformed:$v" "$VOR_URL/api/search?q=test${v}test"
done

# Probe 4: missing q param + odd params
for path in "/api/search" "/api/search?" "/api/search?q=" "/api/search?Q=test" "/api/search?q" "/api/search?q=&q=second"; do
    probe "path:$path" "${VOR_URL}${path}"
done

# Probe 5: path traversal on /api/topics/<name>
for name in '../etc/passwd' '..%2Fetc%2Fpasswd' '%2e%2e%2fetc' 'a/b/c' 'A%00B' 'normal'; do
    probe "topic:$name" "$VOR_URL/api/topics/$name"
done

# Probe 6: HTTP method confusion
for method in POST PUT DELETE PATCH OPTIONS TRACE; do
    probe "method:$method" "$VOR_URL/api/search?q=test" -X "$method"
done

echo "Done. Results: $OUT"
echo ""
echo "=== summary by HTTP code ==="
tail -n +2 "$OUT" | awk -F, '{print $2}' | sort | uniq -c | sort -rn
answers || { echo "vor no longer answers at $VOR_URL: a probe took it down" >&2; exit 1; }
