#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
# check-python-syntax.sh — every tracked .py file must actually parse.
#
# GATING from day one, and the tree was NOT clean when this was written:
# scripts/vault-to-runway.py had a SyntaxError at HEAD ("name 'THRESHOLD_PCT'
# is used prior to global declaration"). The script could not be imported or
# run at all — `python3 scripts/vault-to-runway.py --list` died before
# printing anything. It had presumably been broken since the --threshold flag
# was added, because nothing in CI ever parsed the Python.
#
# ruff was in the tree but non-gating and does not flag this class; bandit
# skips files it cannot parse. So a file that cannot run read as "clean" from
# both. Same shape as the YAML manifests bug that check-manifest-yaml.sh was
# written for: a whole category of artifact nobody had ever loaded.
#
# This is deliberately the dumbest possible check — compile, don't lint. It
# cannot have opinions to argue with, and it cannot be satisfied by a file
# that does not run.
#
# 2026-08-03: extended to .ipynb after the exact same blind spot showed up one
# artifact class over. notebooks/02_hypothesis_matrix.ipynb had three code
# cells that could not parse — labels written as 'H1 RAM<newline>(MB)' where
# 'H1 RAM\n(MB)' was meant, so every one was an unterminated string literal.
# It was born that way in 3dbd7eee and had never been run. This check was
# GATING and green the whole time, because it only ever looked at *.py.
#
# That single file was 104 of ruff's 427 findings — the parser cascades — so
# it also made the ruff baseline read far worse than the tree deserved.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${REPO_ROOT}" || exit 1

command -v python3 >/dev/null 2>&1 || { echo "FAIL: python3 not found; this gate does not pass by skipping" >&2; exit 2; }

# One process for all of them, compiling in memory. Until 2026-12-27 each file
# had its own (5 s), and py_compile's caches were cleaned up by deleting every
# __pycache__ under the checkout, a virtual environment's among them.
#
# Notebooks: each code cell is compiled by itself. Cells are not a single
# module (a NameError across cells is normal), so a finding names the cell
# index, which is what Jupyter shows you. stdlib only; no nbformat.
python3 -I - <<'PY'
import json
import subprocess
import sys
import warnings

warnings.simplefilter("ignore")     # an invalid escape is a warning, not a file that cannot run


def tracked(pattern):
    try:
        out = subprocess.run(["git", "ls-files", "-z", pattern], check=True, capture_output=True, text=True).stdout
    except (OSError, subprocess.CalledProcessError) as e:
        print(f"FAIL: git ls-files: {e}", file=sys.stderr)
        sys.exit(2)
    return [f for f in out.split("\0") if f]


def source(path):
    """The file, or None when it is gone from the working tree."""
    try:
        with open(path, "rb") as f:
            return f.read()
    except FileNotFoundError:
        return None


def why_not(src, name):
    try:
        compile(src, name, "exec", dont_inherit=True)
    except (SyntaxError, ValueError) as e:
        return f"line {getattr(e, 'lineno', '?')}: {getattr(e, 'msg', None) or e}"
    return None


bad, py, notebooks = {}, 0, 0
for path in tracked("*.py"):
    src = source(path)
    if src is None:
        continue
    py += 1
    if why := why_not(src, path):
        bad[path] = [why]

for path in tracked("*.ipynb"):
    src = source(path)
    if src is None:
        continue
    notebooks += 1
    try:
        cells = json.loads(src).get("cells", [])
    except (ValueError, AttributeError) as e:
        bad[path] = [f"not valid notebook JSON: {e}"]
        continue
    for i, cell in enumerate(cells):
        if cell.get("cell_type") != "code":
            continue
        # `%matplotlib inline`, `!pip install foo` and `?obj` are legal in a
        # cell: Jupyter takes them out before Python sees them. Blanked, not
        # deleted, so that line numbers stay those of the cell.
        text = "\n".join("" if ln.lstrip().startswith(("%", "!", "?")) else ln
                         for ln in "".join(cell.get("source", [])).split("\n"))
        if why := why_not(text, f"{path}:cell{i}"):
            bad.setdefault(path, []).append(f"cell {i}, {why}")

if not py:
    print("FAIL: git lists no Python file here; refusing to pass on nothing", file=sys.stderr)
    sys.exit(2)
if bad:
    print("=" * 60)
    print("  FAIL: Python files that do not parse")
    print("=" * 60)
    for path, whys in bad.items():
        print(f"\n  {path}")
        for why in whys:
            print(f"      {why}")
    print(f"\n  {len(bad)} of {py + notebooks} tracked Python files/notebooks do not compile.")
    print("  A file that cannot parse cannot run, and no linter output about")
    print("  it means anything until this passes.")
    print("=" * 60)
    sys.exit(1)
print(f"PASS: all {py} tracked Python files and {notebooks} notebooks parse.")
PY
