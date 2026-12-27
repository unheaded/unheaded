#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# check-http-timeouts.sh — every non-test http.Server literal sets
# ReadHeaderTimeout (Slowloris; S-LOW-FRUIT Phase 2). A server without it
# holds a connection open for as long as a client trickles header bytes.
#
#   scripts/check-http-timeouts.sh [DIR...]   default: cmd services pkg internal
#
# The field must stand between the braces of that very literal, and not be 0.
# http.ListenAndServe, http.Serve and their TLS forms, and new(http.Server),
# make a server with no timeout at all, so they fail too. Prints each offender
# as FILE:LINE and exits 1 if any.
set -euo pipefail
cd "$(dirname "$0")/.."
dirs=("$@")
[[ ${#dirs[@]} -eq 0 ]] && dirs=(cmd services pkg internal)
existing=()
for d in "${dirs[@]}"; do [[ -e $d ]] && existing+=("$d"); done
[[ ${#existing[@]} -eq 0 ]] && { echo "FAIL: none of ${dirs[*]} exists"; exit 1; }

python3 -I - "${existing[@]}" <<'PY'
import os, re, sys

BARE = re.compile(r"\bhttp\.(?:ListenAndServe|ListenAndServeTLS|Serve|ServeTLS)\(|\bnew\(http\.Server\)")
FIELD = re.compile(r"\bReadHeaderTimeout\s*:(?!\s*0\s*[,}])")


def code(text):
    """The text with comments and what strings hold blanked, line for line."""
    def blank(m):
        return re.sub(r"[^\n]", " ", m[0])
    return re.sub(r'//[^\n]*|/\*.*?\*/|"(?:[^"\\\n]|\\.)*"|`[^`]*`|\'(?:[^\'\\\n]|\\.)+\'', blank, text, flags=re.S)


def literal(text, start):
    """From an opening brace to the one that closes it."""
    depth = 0
    for i in range(start, len(text)):
        depth += (text[i] == "{") - (text[i] == "}")
        if depth == 0:
            return text[start:i + 1]
    return text[start:]


def go_files(paths):
    for p in paths:
        if os.path.isfile(p):
            yield p
        for root, _, names in sorted(os.walk(p)):
            for n in sorted(names):
                if n.endswith(".go") and not n.endswith("_test.go"):
                    yield os.path.join(root, n)


total = offenders = 0
for path in go_files(sys.argv[1:]):
    with open(path, encoding="utf-8", errors="replace") as f:
        raw = f.read()
    if "http." not in raw:
        continue
    text = code(raw)
    found = []
    for m in re.finditer(r"\bhttp\.Server\{", text):
        total += 1
        if not FIELD.search(literal(text, m.end() - 1)):
            found.append((m.start(), "http.Server without ReadHeaderTimeout"))
    found += [(m.start(), f"{m[0].rstrip('(')} makes a server without ReadHeaderTimeout") for m in BARE.finditer(text)]
    for at, why in sorted(found):
        print(f"FAIL {path}:{text.count(chr(10), 0, at) + 1}: {why}")
        offenders += 1

if total == 0:
    print(f"FAIL: no http.Server literal found under {' '.join(sys.argv[1:])} (wrong directory?)")
    sys.exit(1)
if offenders:
    print(f"{offenders} server(s) lack ReadHeaderTimeout, beside {total} http.Server literals read")
    sys.exit(1)
print(f"OK: {total} http.Server literals set ReadHeaderTimeout")
PY
