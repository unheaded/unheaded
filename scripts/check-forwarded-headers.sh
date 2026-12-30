#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-forwarded-headers.sh — one reader of the client's address (ADR-168 D2,
# GATING). A non-test Go file other than pkg/httputil/clientaddr.go that names a
# forwarding header in a string fails, unless
# docs/policy/forwarded-headers-baseline.txt has a row for it. A second reader
# is how a header from anyone becomes an address somebody believes. The headers a
# proxy names its client's certificate in are on the list too: X-Client-Cert,
# X-SSL-Client-Verify and X-Forwarded-Client-Cert (under x-forwarded).
#
# The rows can only become fewer: a row whose file names no such header any
# more fails, and so do more rows than CEILING. Whoever adds one changes both.
#
# It reads source text, comments left out: a name put together at run time is
# not seen.
#
#   scripts/check-forwarded-headers.sh
#
# Exit 0: no other reader. 1: one was found, or a row is stale. 2: could not look.
set -euo pipefail
cd "$(dirname "$0")/.."

CEILING=3
BASELINE="docs/policy/forwarded-headers-baseline.txt"
READER="pkg/httputil/clientaddr.go"
[[ -r "$BASELINE" ]] || { echo "[FAIL] $BASELINE cannot be read" >&2; exit 2; }
[[ -r "$READER" ]] || { echo "[FAIL] $READER is missing; this gate knows no other reader" >&2; exit 2; }

# Tracked and untracked: a new reader must be caught before it is committed.
files="$(git ls-files --cached --others --exclude-standard '*.go')" || exit 2
files="$(grep -v '_test\.go$' <<<"$files" || true)"
[[ -n "$files" ]] || { echo "[FAIL] no Go files found; refusing to pass vacuously" >&2; exit 2; }

python3 -I - "$BASELINE" "$READER" "$CEILING" 3<<<"$files" <<'PY'
import os, re, sys

baseline, reader, ceiling = sys.argv[1], sys.argv[2], int(sys.argv[3])
TOKEN = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:[^"\\\n]|\\.)*"|`[^`]*`|\'(?:[^\'\\\n]|\\.)+\'', re.S)
# In any case, with underscores as hyphens. "Forwarded" is also a plain word,
# so it counts only as the whole string.
NAME = re.compile(r"x-forwarded|x-original-forwarded-for|x-real-ip|cf-connecting-ip|(?:true|fly|fastly|x|x-cluster)-client-ip"
                  r"|x-envoy-external-address|x-azure-clientip|proxy-client-ip|x-proxyuser-ip|x-vercel-forwarded-for|x-nf-client-connection-ip"
                  r"|do-connecting-ip|incap-client-ip"
                  # A proxy's word for its client's certificate stands for none (ADR-168 D10).
                  r"|x-client-cert|x-ssl-client-verify")


def found(text):
    for m in TOKEN.finditer(text):
        if m[0][0] not in "\"`":
            continue
        s = m[0][1:-1].lower().replace("_", "-")
        if NAME.search(s) or s.strip(" :") == "forwarded":
            yield text.count("\n", 0, m.start()) + 1, m[0].split("\n")[0][:80]


rows, bad = {}, 0
with open(baseline, encoding="utf-8") as f:
    for line in f:
        line = line.rstrip("\n")
        if not line.strip() or line.startswith("#"):
            continue
        path, _, why = line.partition("\t")
        if not why.strip():
            print(f"[FAIL] {baseline}: {path!r} has no reason after a tab")
            bad += 1
        rows[path] = why

named, looked = set(), 0
for path in os.fdopen(3, encoding="utf-8").read().split("\n"):
    if not path or not os.path.exists(path):
        continue  # deleted in the working tree
    looked += 1
    with open(path, encoding="utf-8", errors="replace") as f:
        hits = list(found(f.read()))
    if not hits or path == reader:
        continue
    named.add(path)
    if path not in rows:
        bad += len(hits)
        for n, what in hits:
            print(f"[FAIL] {path}:{n}: {what} names a forwarding header; ask httputil.ClientAddr who the client is")
for path in sorted(set(rows) - named):
    print(f"[FAIL] {baseline}: {path} names no forwarding header any more; remove its row")
    bad += 1
if len(rows) > ceiling:
    print(f"[FAIL] {baseline}: {len(rows)} rows, the ceiling is {ceiling}")
    bad += 1
if bad:
    sys.exit(1)
print(f"[PASS] {looked} Go files: {reader} is the only reader of a client's address from a header; {len(rows)} other files name one")
PY
