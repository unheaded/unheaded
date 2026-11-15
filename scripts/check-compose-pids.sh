#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Every container has a pid ceiling and runs under unheaded-env.slice
# (S-WEST-GROUND, ADR-147; BlackMage F19, Architect A10 and A11).
#
# Without pids_limit a container gets systemd's default of 17,320 tasks, and
# seven of those pass west's kernel.threads-max (115,473): a fork storm in one
# container then leaves sshd unable to fork (the user slice did this on
# 2026-11-04). The arithmetic the limits answer to: 512 per service and 2,048
# for ClickHouse (739 threads at idle on 2026-11-15) is 13,312 for the main
# file's 23 services and 2,048 for monitoring's four, 15,360 in all, 13.3% of
# threads-max. cgroup_parent puts every container under unheaded-env.slice,
# which carries no weight or limit until plan 8 measures them (decision 13).
#
# Rules, per service: pids_limit is an integer from 1 to 4096; cgroup_parent is
# unheaded-env.slice. Per file: the limits sum to 20,000 or less. Across the
# files of one run: the limits sum to 17,320 or less (15% of threads-max).
# YAML merge keys (<<: *ground) count: PyYAML resolves them.
#
#   scripts/check-compose-pids.sh [FILE...]
#   default: docker-compose.yml and monitoring/docker-compose.yml
# Exit 0 pass, 1 a rule broken (each named), 2 a file that cannot be read or
# has no services (never a vacuous pass).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [[ $# -gt 0 ]]; then
	files=("$@")
else
	files=("${REPO_ROOT}/docker-compose.yml" "${REPO_ROOT}/monitoring/docker-compose.yml")
fi

python3 - "${files[@]}" <<'PY'
import sys
import yaml

PER_SERVICE_MAX = 4096
PER_FILE_MAX = 20000
THREADS_MAX = 115473          # kernel.threads-max on west, 2026-11-15
ALL_FILES_MAX = THREADS_MAX * 15 // 100   # 17,320
SLICE = "unheaded-env.slice"

fail = False
total = 0
for path in sys.argv[1:]:
    try:
        with open(path, encoding="utf-8") as f:
            doc = yaml.safe_load(f)
    except (OSError, yaml.YAMLError) as e:
        print(f"check-compose-pids: {path}: {e}", file=sys.stderr)
        sys.exit(2)
    services = (doc or {}).get("services") if isinstance(doc, dict) else None
    if not isinstance(services, dict) or not services:
        print(f"check-compose-pids: {path}: no services; refusing to pass vacuously", file=sys.stderr)
        sys.exit(2)
    file_sum = 0
    for name, spec in services.items():
        spec = spec if isinstance(spec, dict) else {}
        limit = spec.get("pids_limit")
        if limit is None:
            print(f"FAIL {path}: {name}: no pids_limit")
            fail = True
        elif isinstance(limit, bool) or not isinstance(limit, int):
            print(f"FAIL {path}: {name}: pids_limit {limit!r} is not an integer")
            fail = True
        elif limit < 1 or limit > PER_SERVICE_MAX:
            print(f"FAIL {path}: {name}: pids_limit {limit} outside 1..{PER_SERVICE_MAX} (-1 and 0 mean no limit)")
            fail = True
        else:
            file_sum += limit
        parent = spec.get("cgroup_parent")
        if parent != SLICE:
            print(f"FAIL {path}: {name}: cgroup_parent is {parent!r}, want {SLICE}")
            fail = True
    if file_sum > PER_FILE_MAX:
        print(f"FAIL {path}: pids_limit sums to {file_sum}, over {PER_FILE_MAX}")
        fail = True
    print(f"{path}: {len(services)} services, pids_limit sum {file_sum}")
    total += file_sum
if total > ALL_FILES_MAX:
    print(f"FAIL: pids_limit sums to {total} across {len(sys.argv) - 1} file(s), over {ALL_FILES_MAX} (15% of threads-max {THREADS_MAX})")
    fail = True
if fail:
    print("check-compose-pids: FAIL")
    sys.exit(1)
print(f"check-compose-pids: PASS (sum {total}, {100 * total / THREADS_MAX:.1f}% of threads-max {THREADS_MAX})")
PY
