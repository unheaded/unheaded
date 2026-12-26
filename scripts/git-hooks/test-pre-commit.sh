#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# test-pre-commit.sh — Audit-trail test for scripts/git-hooks/pre-commit.
#
# Verifies the hook behaves correctly:
#   T1: empty stage     → exit 0 (silent).
#   T2: gofmt-drift     → exit non-zero, prints offending file.
#   T3: clean Go file   → exit 0.
#   T4: rustfmt-drift   → exit non-zero, prints offending file (skipped if
#                         rustfmt is not on PATH — soft-required toolchain).
#   T5: clean Rust file → exit 0 (skipped if rustfmt missing).
#   T6: SPDX-missing Go → exit non-zero, prints offending file.
#   T7: unparseable workflow YAML → exit non-zero, names the file (skipped if
#       python3 + PyYAML are missing).
#
#   T8: what is staged is judged, not the file on disk: a fault that is only
#       staged blocks, a fault that is only on disk does not.
#   T9: git that cannot answer  → exit non-zero, not "nothing staged".
#
# In a throwaway repository: the caller's index and tree are not touched, and
# two runs do not meet. TMPDIR chooses where it goes.
#
# Run: bash scripts/git-hooks/test-pre-commit.sh

set -euo pipefail

HOOK="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/pre-commit"

# Run from a real hook or a linked worktree, these would point every git call
# below at the caller's repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null

REPO_ROOT="$(mktemp -d)"
trap 'rm -rf -- "$REPO_ROOT"' EXIT
git init -q -b develop "$REPO_ROOT"
cd "$REPO_ROOT"
printf 'module example.invalid/scratch\n\ngo 1.21\n' >go.mod
git add -- go.mod
git -c commit.gpgsign=false -c user.name=t -c user.email=t@example.invalid commit -q -m start

SCRATCH_DIR="scripts/git-hooks/.scratch-test"
DRIFT_FILE="$SCRATCH_DIR/drift_test.go"
CLEAN_FILE="$SCRATCH_DIR/clean_test.go"
RS_DRIFT_FILE="$SCRATCH_DIR/drift_test.rs"
RS_CLEAN_FILE="$SCRATCH_DIR/clean_test.rs"
SPDX_MISSING_FILE="$SCRATCH_DIR/no_spdx_test.go"
# Must sit in .github/workflows/ for the hook's pathspec.
WF_BROKEN_FILE=".github/workflows/zz-hook-selftest-broken.yml"

mkdir -p "$SCRATCH_DIR" .github/workflows

# Drift file: missing space after package keyword and bad indentation/braces.
# gofmt will rewrite it, so `gofmt -l` reports it.
cat >"$DRIFT_FILE" <<'EOF'
// SPDX-License-Identifier: GPL-3.0-or-later
package scratch
import"fmt"
func   Bad( ){fmt.Println( "drift" ) }
EOF

# Clean file: already gofmt'd and vet-clean.
cat >"$CLEAN_FILE" <<'EOF'
// SPDX-License-Identifier: GPL-3.0-or-later
package scratch

import "fmt"

func Good() { fmt.Println("clean") }
EOF

# Rust drift file: bad spacing + braces. rustfmt --check will report.
cat >"$RS_DRIFT_FILE" <<'EOF'
// SPDX-License-Identifier: GPL-3.0-or-later
fn   bad(  )->i32{let   x=1   ;x+1}
EOF

# Rust clean file: already rustfmt'd.
cat >"$RS_CLEAN_FILE" <<'EOF'
// SPDX-License-Identifier: GPL-3.0-or-later
fn good() -> i32 {
    let x = 1;
    x + 1
}
EOF

# Go file with NO SPDX header (gofmt-clean otherwise) — should trigger the
# new SPDX coverage check. Identical body to clean_test.go but without header.
cat >"$SPDX_MISSING_FILE" <<'EOF'
package scratch

import "fmt"

func MissingHeader() { fmt.Println("no spdx") }
EOF

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

# ---------- T1: empty stage → hook exits 0 silently ----------
# (Nothing staged because we haven't `git add`-ed yet.)
out_t1="$(bash "$HOOK" 2>&1)"
rc_t1=$?
if [ "$rc_t1" -ne 0 ]; then
    fail "T1 empty stage: expected exit 0, got $rc_t1 (output: $out_t1)"
fi
if [ -n "$out_t1" ]; then
    fail "T1 empty stage: expected silent, got: $out_t1"
fi

# ---------- T1b: go vet's exit code decides, not its output ----------
# A stand-in go says what the real one says while it fetches a module.
mkdir -p "$SCRATCH_DIR/bin"
for want in 0 1; do
    printf '#!/bin/sh\n[ "$1" = vet ] || exec %s "$@"\necho "go: downloading example.org/x v1.0.0" >&2\nexit %s\n' "$(command -v go)" "$want" >"$SCRATCH_DIR/bin/go"
    chmod +x "$SCRATCH_DIR/bin/go"
    git add -- "$CLEAN_FILE"
    set +e
    out_t1b="$(PATH="$REPO_ROOT/$SCRATCH_DIR/bin:$PATH" bash "$HOOK" 2>&1)"
    rc_t1b=$?
    set -e
    git reset -q -- "$CLEAN_FILE"
    [ "$rc_t1b" -eq "$want" ] || fail "T1b go vet exit $want with a line of output: the hook exits $rc_t1b. Output: $out_t1b"
done
rm -rf "${SCRATCH_DIR:?}/bin"

# ---------- T2: drift staged → hook exits non-zero, names file ----------
git add -- "$DRIFT_FILE"
set +e
out_t2="$(bash "$HOOK" 2>&1)"
rc_t2=$?
set -e
git reset -q -- "$DRIFT_FILE"

if [ "$rc_t2" -eq 0 ]; then
    fail "T2 drift: hook exited 0, expected non-zero. Output: $out_t2"
fi
if ! echo "$out_t2" | grep -q "gofmt drift"; then
    fail "T2 drift: expected 'gofmt drift' in output, got: $out_t2"
fi
if ! echo "$out_t2" | grep -q "drift_test.go"; then
    fail "T2 drift: expected offending filename in output, got: $out_t2"
fi

# ---------- T3: clean staged → hook exits 0 ----------
git add -- "$CLEAN_FILE"
set +e
out_t3="$(bash "$HOOK" 2>&1)"
rc_t3=$?
set -e
git reset -q -- "$CLEAN_FILE"

if [ "$rc_t3" -ne 0 ]; then
    fail "T3 clean: hook exited $rc_t3, expected 0. Output: $out_t3"
fi

# ---------- T4 + T5: Rust paths (skipped if rustfmt unavailable) ----------
if command -v rustfmt >/dev/null 2>&1; then
    # T4: drift staged → hook exits non-zero, names file.
    git add -- "$RS_DRIFT_FILE"
    set +e
    out_t4="$(bash "$HOOK" 2>&1)"
    rc_t4=$?
    set -e
    git reset -q -- "$RS_DRIFT_FILE"

    if [ "$rc_t4" -eq 0 ]; then
        fail "T4 rustfmt drift: hook exited 0, expected non-zero. Output: $out_t4"
    fi
    if ! echo "$out_t4" | grep -q "rustfmt drift"; then
        fail "T4 rustfmt drift: expected 'rustfmt drift' in output, got: $out_t4"
    fi
    if ! echo "$out_t4" | grep -q "drift_test.rs"; then
        fail "T4 rustfmt drift: expected offending filename in output, got: $out_t4"
    fi

    # T5: clean staged → hook exits 0.
    git add -- "$RS_CLEAN_FILE"
    set +e
    out_t5="$(bash "$HOOK" 2>&1)"
    rc_t5=$?
    set -e
    git reset -q -- "$RS_CLEAN_FILE"

    if [ "$rc_t5" -ne 0 ]; then
        fail "T5 rustfmt clean: hook exited $rc_t5, expected 0. Output: $out_t5"
    fi

    echo "PASS: T1 empty=silent/0  T2 gofmt-drift=blocked  T3 go-clean=passes  T4 rustfmt-drift=blocked  T5 rs-clean=passes"
else
    echo "PASS: T1 empty=silent/0  T2 gofmt-drift=blocked  T3 go-clean=passes  (T4/T5 skipped — rustfmt not installed)"
fi

# ---------- T6: SPDX-missing Go file → hook exits non-zero, names file ----------
git add -- "$SPDX_MISSING_FILE"
set +e
out_t6="$(bash "$HOOK" 2>&1)"
rc_t6=$?
set -e
git reset -q -- "$SPDX_MISSING_FILE"

if [ "$rc_t6" -eq 0 ]; then
    fail "T6 spdx-missing: hook exited 0, expected non-zero. Output: $out_t6"
fi
if ! echo "$out_t6" | grep -q "SPDX"; then
    fail "T6 spdx-missing: expected 'SPDX' in output, got: $out_t6"
fi
if ! echo "$out_t6" | grep -q "no_spdx_test.go"; then
    fail "T6 spdx-missing: expected offending filename in output, got: $out_t6"
fi

echo "PASS: T6 spdx-missing=blocked"

# ---------- T7: unparseable workflow → hook exits non-zero, names file ----------
if python3 -c 'import yaml' 2>/dev/null; then
    # The 2026-10-23 breakage: an unquoted ": " inside a run: line.
    cat >"$WF_BROKEN_FILE" <<'YAML'
on: push
jobs:
  x:
    runs-on: ubuntu-latest
    steps:
      - run: pip install --only-binary=:all: -r requirements.txt
YAML
    git add -- "$WF_BROKEN_FILE"
    set +e
    out_t7="$(bash "$HOOK" 2>&1)"
    rc_t7=$?
    set -e
    git reset -q -- "$WF_BROKEN_FILE"
    rm -f "$WF_BROKEN_FILE"
    if [ "$rc_t7" -eq 0 ]; then
        fail "T7 broken workflow: hook exited 0, expected non-zero. Output: $out_t7"
    fi
    if ! echo "$out_t7" | grep -q "zz-hook-selftest-broken.yml"; then
        fail "T7 broken workflow: expected offending filename in output, got: $out_t7"
    fi
    echo "PASS: T7 broken-workflow=blocked"
else
    echo "SKIP: T7 (python3 + PyYAML not available)"
fi

# ---------- T8: the staged content is judged ----------
hook() { set +e; out="$(bash "$HOOK" 2>&1)"; rc=$?; set -e; }
# partly <name> <staged from> <on disk from> <want blocked|passes> <words>
partly() {
    local f="$SCRATCH_DIR/$1"
    cp "$2" "$f"; git add -- "$f"; cp "$3" "$f"
    hook
    git reset -q -- "$f"; rm -f "$f"
    if [ "$4" = blocked ]; then
        [ "$rc" -ne 0 ] || fail "T8 $1: the fault is staged and the hook exited 0"
        grep -q "$5" <<<"$out" || fail "T8 $1: expected '$5' in output, got: $out"
    elif [ "$rc" -ne 0 ]; then
        fail "T8 $1: the staged content is clean and the hook exited $rc. Output: $out"
    fi
}
# go vet reads the tree, so the package on disk is kept a good one here.
cp "$CLEAN_FILE" "$REPO_ROOT/clean.txt"; cp "$DRIFT_FILE" "$REPO_ROOT/drift.txt"; cp "$SPDX_MISSING_FILE" "$REPO_ROOT/nospdx.txt"
rm -f "$DRIFT_FILE" "$CLEAN_FILE" "$SPDX_MISSING_FILE"
partly gofmt_staged.go "$REPO_ROOT/drift.txt" "$REPO_ROOT/clean.txt" blocked 'gofmt_staged.go'
partly gofmt_on_disk.go "$REPO_ROOT/clean.txt" "$REPO_ROOT/drift.txt" passes ''
partly spdx_staged.go "$REPO_ROOT/nospdx.txt" "$REPO_ROOT/clean.txt" blocked 'SPDX'
if command -v rustfmt >/dev/null 2>&1; then
    partly fmt_staged.rs "$RS_DRIFT_FILE" "$RS_CLEAN_FILE" blocked 'fmt_staged.rs'
fi
# Staged, then gone from disk: the commit still holds it.
cp "$REPO_ROOT/drift.txt" "$SCRATCH_DIR/gone.go"; git add -- "$SCRATCH_DIR/gone.go"; rm "$SCRATCH_DIR/gone.go"
hook
git reset -q -- "$SCRATCH_DIR/gone.go"
[ "$rc" -ne 0 ] || fail "T8 gone from disk: the hook exited 0"
if python3 -c 'import yaml' 2>/dev/null; then
    printf 'a: b: c\n' >"$WF_BROKEN_FILE"; git add -- "$WF_BROKEN_FILE"; printf 'a: b\n' >"$WF_BROKEN_FILE"
    hook
    git reset -q -- "$WF_BROKEN_FILE"; rm -f "$WF_BROKEN_FILE"
    [ "$rc" -ne 0 ] || fail "T8 workflow: broken YAML is staged and the hook exited 0"
fi
echo "PASS: T8 staged-content=judged"

# ---------- T9: a git that fails is not an empty stage ----------
set +e
out_t9="$(GIT_INDEX_FILE=/dev/null/index bash "$HOOK" 2>&1)"
rc_t9=$?
set -e
[ "$rc_t9" -ne 0 ] || fail "T9 git fails: hook exited 0. Output: $out_t9"
echo "PASS: T9 git-fails=blocked"
exit 0
