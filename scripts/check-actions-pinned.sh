#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# ADR-095 track two, step 4: every GitHub Action is pinned to a full commit
# SHA. A tag or branch (`@v5`, `@master`) can be moved by whoever controls
# that repository, and the next run executes the new code with this repo's
# token: the tag-hijack class, closed outright by pinning. The comment after
# the SHA records the tag it was taken from (`@<sha> # v5`). Local actions
# (`uses: ./...`) and docker:// images are out of scope here. A `uses` key in
# any other form (quoted, or in braces) fails: write it plain. What stands
# behind the reference excuses nothing. deploy/ci holds
# workflows that are copied into another repository and run there.
set -euo pipefail
cd "$(dirname "$0")/.."

shopt -s nullglob
files=(.github/workflows/*.yml .github/workflows/*.yaml)
((${#files[@]} > 0)) || { echo "check-actions-pinned: no workflows found; refusing to pass vacuously" >&2; exit 2; }
files+=(deploy/ci/*/*.yml deploy/ci/*/*.yaml)

# Every line that holds a `uses` key and is no comment, then those in the one
# form that passes taken away. -H keeps "file:line:" also for a single file.
uses=$(grep -HnE "^[^#]*(^|[[:space:]{,\"'])uses[\"']?:([[:space:]]|\$)" "${files[@]}" || [[ $? -eq 1 ]])
bad=$(grep -vE '^[^:]+:[0-9]+:[[:space:]]*(-[[:space:]]+)?uses:[[:space:]]*(\./|docker://|[^@[:space:]]+@[0-9a-f]{40}([[:space:]]|$))' <<<"$uses" || [[ $? -eq 1 ]])
total=$(grep -c . <<<"$uses" || true)
((total > 0)) || { echo "check-actions-pinned: no uses: lines found; refusing to pass vacuously" >&2; exit 2; }

if [[ -n "$bad" ]]; then
	echo "check-actions-pinned: actions not pinned to a commit SHA:"
	printf '%s\n' "$bad" | sed 's/^/  /'
	echo "Pin with: git ls-remote https://github.com/<owner>/<repo> 'refs/tags/<tag>^{}' and write @<sha> # <tag>"
	exit 1
fi
echo "[PASS] all $total uses: lines pinned to a commit SHA"
