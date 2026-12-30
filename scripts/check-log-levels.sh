#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-log-levels.sh — one level setting in every program (ADR-168 D6,
# GATING). LOG_LEVEL (pkg/logger, Start) says how much a program logs. This
# fails when:
#   - a main under cmd/ or services/ does not call logger.MustStart or
#     logger.Start, and docs/policy/log-level-exempt.txt has no row for it;
#   - a row there names a main that calls it, that is gone, or that writes
#     through a logging library;
#   - a file sets the level or the shape of log/slog's lines by itself;
#   - the calls of the standard library's log outside tests are not
#     PLAIN_LOG. Their lines get a level only by a "[WARN] " in front, so the
#     number may only fall: whoever removes one lowers it here.
#
# It reads source text, comments and strings left out.
#
#   scripts/check-log-levels.sh
#
# Exit 0: every program follows the setting. 1: one does not. 2: could not look.
set -euo pipefail
cd "$(dirname "$0")/.."

PLAIN_LOG=20
EXEMPT="docs/policy/log-level-exempt.txt"
[[ -r "$EXEMPT" ]] || { echo "[FAIL] $EXEMPT cannot be read" >&2; exit 2; }

# Tracked and untracked: a new program must be caught before it is committed.
files="$(git ls-files --cached --others --exclude-standard 'cmd/*.go' 'services/*.go' 'pkg/*.go')" || exit 2
files="$(grep -Ev '_test\.go$|/testdata/' <<<"$files" || true)"
[[ -n "$files" ]] || { echo "[FAIL] no Go files found; refusing to pass vacuously" >&2; exit 2; }

python3 -I - "$EXEMPT" "$PLAIN_LOG" 3<<<"$files" <<'PY'
import os, re, sys

exempt, allowed = sys.argv[1], int(sys.argv[2])
TOKEN = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:[^"\\\n]|\\.)*"|`[^`]*`|\'(?:[^\'\\\n]|\\.)+\'', re.S)
IMPORT = re.compile(r'^\s*(?:import\s+)?(\w+\s+|\.\s+)?"([^"]+)"', re.M)
LIBS = {"log", "log/slog", "github.com/rs/zerolog", "github.com/rs/zerolog/log", "unheaded/pkg/logger"}
OWNERS = {
    "pkg/logger/level.go": "the function itself",
    "cmd/honeypot/main.go": "keeps warn when LOG_LEVEL is error: its lines are evidence",
    "services/wotan/internal/logger/logger.go": "takes the level Start returned",
}


def blank(m):
    return re.sub(r"[^\n]", " ", m[0])


rows, bad = {}, 0
with open(exempt, encoding="utf-8") as f:
    for line in f:
        line = line.rstrip("\n")
        if not line.strip() or line.startswith("#"):
            continue
        path, _, why = line.partition("\t")
        if not why.strip():
            print(f"[FAIL] {exempt}: {path!r} has no reason after a tab")
            bad += 1
        rows[path] = why

mains, logging, plain, looked = {}, set(), [], 0
for path in os.fdopen(3, encoding="utf-8").read().split("\n"):
    if not path or not os.path.exists(path):
        continue  # deleted in the working tree
    looked += 1
    with open(path, encoding="utf-8", errors="replace") as f:
        text = f.read()
    end = text.find("\n)")
    libs = {name: (alias or "").strip() for alias, name in IMPORT.findall(text[:end if end > 0 else None]) if name in LIBS}
    code = TOKEN.sub(blank, text)
    at = lambda m: code.count("\n", 0, m.start()) + 1
    if "log" in libs:
        std = libs["log"] or "log"
        plain += [f"{path}:{at(m)}" for m in re.finditer(rf"\b{std}\.(?:Print|Fatal|Panic)(?:f|ln)?\(", code)]
    if path not in OWNERS:
        for m in re.finditer(r"\bzerolog\.SetGlobalLevel\(|\bslog\.HandlerOptions\b|\bslog\.New(?:JSON|Text)Handler\([^,()]*(?:\([^()]*\))?,\s*nil\)", code):
            if "io.Discard" in m[0]:
                continue
            print(f"[FAIL] {path}:{at(m)}: {m[0]} sets a level or a spelling of its own; use logger.Start and logger.SlogOptions")
            bad += 1
    if libs:
        logging.add(os.path.dirname(path) + "/")
    if re.match(r"(?:cmd|services)/", path) and re.search(r"^func main\(\)", code, re.M):
        mains[path] = re.search(r"\bk?log(?:ger)?\.(?:Must)?Start\(", code) is not None
if not mains:
    print("[FAIL] no main found under cmd/ or services/; refusing to pass vacuously")
    sys.exit(2)

for path, calls in sorted(mains.items()):
    logs = any(d.startswith(os.path.dirname(path) + "/") for d in logging)
    if path in rows and calls:
        print(f"[FAIL] {exempt}: {path} calls logger.Start; remove its row")
        bad += 1
    elif path in rows and logs:
        print(f"[FAIL] {exempt}: {path} writes through a logging library; call logger.MustStart and remove its row")
        bad += 1
    elif path not in rows and not calls:
        print(f"[FAIL] {path}: main does not call logger.MustStart, so LOG_LEVEL does nothing there")
        bad += 1
for path in sorted(set(rows) - set(mains)):
    print(f"[FAIL] {exempt}: {path} has no main any more; remove its row")
    bad += 1
if len(plain) != allowed:
    print(f"[FAIL] {len(plain)} calls of the standard library's log, PLAIN_LOG says {allowed}:")
    print("\n".join("  " + p for p in plain))
    bad += 1
if bad:
    sys.exit(1)
print(f"[PASS] {looked} Go files: {len(mains) - len(rows)} of {len(mains)} programs take LOG_LEVEL, {len(rows)} write no log; {len(plain)} plain log calls")
PY
