#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# fuzz-go-targets.sh: every Go fuzz target of the tree, each for FUZZ_TIME
# (default 10s). The CI job "Lich Fuzz Harnesses" (security.yml) runs it.
#
# A target behind a build tag is not in this build: it needs a throwaway
# database or a kernel nobody minds losing, and `go test` here does not see it.
# It is named on each run, and it fails the run unless something in the tree
# gives the command that fuzzes it (-fuzz '^Name$'), so none is lost in silence.
#
# Exit 0: every target passed. 1: a finding, a package that does not build, a
# target that would be fuzzed nowhere, or no target at all.
#
# Usage: scripts/fuzz-go-targets.sh
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
FUZZ_TIME="${FUZZ_TIME:-10s}"

failed=0
n=0
err() { echo "::error::$*"; failed=1; }

dirs="$(git ls-files '*_test.go' | xargs -r grep -l '^func Fuzz' | xargs -r -n1 dirname | sort -u)"
for dir in $dirs; do
    pkg="./$dir"
    # A package that fails to build lists nothing: without these checks its
    # targets would drop out of the job silently.
    if ! list="$(go test -list '^Fuzz' "$pkg")"; then
        err "go test -list failed for $pkg"
        continue
    fi
    targets="$(grep '^Fuzz' <<<"$list")"
    if ! left_out="$(go list -f '{{range .IgnoredGoFiles}}{{println .}}{{end}}' "$pkg")"; then
        err "go list failed for $pkg"
        continue
    fi
    elsewhere=""
    for f in $left_out; do
        [[ "$f" == *_test.go ]] || continue
        for target in $(sed -n 's/^func \(Fuzz[A-Za-z0-9_]*\)(.*/\1/p' "$dir/$f"); do
            elsewhere+=" $target"
            if git grep -qF -e "-fuzz '^${target}\$'" -- '*.sh' '*.yml' '*.go' Makefile; then
                echo "Not in this build: $pkg :: $target ($(grep -m1 '^//go:build' "$dir/$f"))"
            else
                err "$pkg :: $target is behind a build tag, and nothing in the tree says -fuzz '^${target}\$'"
            fi
        done
    done
    # Every func Fuzz* in the source is either listed by go or named above.
    for target in $(git ls-files "$dir/*_test.go" | grep -v "^$dir/.*/" | xargs -r sed -n 's/^func \(Fuzz[A-Za-z0-9_]*\)(.*/\1/p' | sort -u); do
        grep -qxF "$target" <<<"$targets" || [[ " $elsewhere " == *" $target "* ]] ||
            err "$pkg has func $target in its tests but go test -list does not find it"
    done
    for target in $targets; do
        n=$((n + 1))
        echo "Fuzzing $pkg :: $target (${FUZZ_TIME})"
        if ! go test -run '^$' -fuzz="^${target}\$" -fuzztime="${FUZZ_TIME}" -timeout 120s "$pkg"; then
            err "Fuzz failure in $pkg :: $target"
        fi
    done
done
if [[ "$n" -eq 0 ]]; then
    echo "::error::no fuzz targets found; refusing to pass vacuously"
    exit 1
fi
if [[ "$failed" -ne 0 ]]; then
    echo "::error::One or more fuzz targets found issues"
    exit 1
fi
echo "All $n fuzz targets passed"
