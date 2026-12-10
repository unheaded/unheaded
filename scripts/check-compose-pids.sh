#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Every container has a pid ceiling and runs under the env slice
# (S-WEST-GROUND, ADR-147; BlackMage F19, Architect A10 and A11).
#
# Without pids_limit a container gets systemd's default of 17,320 tasks, and
# seven of those pass west's kernel.threads-max (115,473): a fork storm in one
# container then leaves sshd unable to fork (the user slice did this on
# 2026-11-04). The arithmetic the default limits answer to: 512 per service and
# 2,048 for ClickHouse (739 threads at idle on 2026-11-15) is 10,752 for the
# main file's 18 services and 2,048 for monitoring's four, 12,800 in all, 11.1%
# of west's threads-max (23 services and 15,360 before ADR-147 removed five). cgroup_parent puts every container under
# unheaded-env.slice, which carries no weight or limit until plan 8 measures
# them (decision 13).
#
# Rules, per service: pids_limit is an integer from 1 to the per-service
# ceiling; cgroup_parent is the slice; a deploy.resources.limits block, when
# there is one, carries pids with the same value as pids_limit (Docker
# Compose v5 refuses the project otherwise, "can't set distinct values on
# 'pids_limit' and 'deploy.resources.limits.pids'", found 2026-12-10 when the
# stack would not start under v5.4.0). Per file: the limits sum to the per-file
# ceiling or less. Across the files of one run: the limits sum to the share of
# threads-max or less. YAML merge keys (<<: *ground) count: PyYAML resolves
# them.
#
# The compose files write these values as variables (UNHEADED_PIDS_LIMIT,
# UNHEADED_CH_PIDS_LIMIT, UNHEADED_CGROUP_PARENT; db/.env.example). The gate
# resolves ${VAR:-default} and ${VAR-default} the way compose does: the
# environment's value when set (for :-, set and not empty), else the default.
# It reads the environment only, never .env: export a variable to check the
# value a host will run with. A variable with no default ($VAR, ${VAR},
# ${VAR:?message}) breaks a rule, set or not: on another host it is empty.
#
#   scripts/check-compose-pids.sh [FILE...]
#   default: docker-compose.yml and monitoring/docker-compose.yml
#
# Env (the defaults are west's, measured 2026-11-15; a host with another
# thread limit, or another slice, sets its own):
#   COMPOSE_PIDS_THREADS_MAX        the host's kernel.threads-max
#                                   (sysctl -n kernel.threads-max; default 115473)
#   COMPOSE_PIDS_SHARE_PERCENT      share of threads-max the limits of one run
#                                   may sum to, 1 to 100 (default 15, which is
#                                   17,320 of the default threads-max)
#   COMPOSE_PIDS_PER_SERVICE_MAX    highest pids_limit one service may have
#                                   (default 4096)
#   COMPOSE_PIDS_PER_FILE_MAX       highest sum for one file (default 20000)
#   COMPOSE_PIDS_SLICE              the cgroup_parent every service must have
#                                   (default unheaded-env.slice; set it to the
#                                   same value as UNHEADED_CGROUP_PARENT)
# Empty is the default. A numeric one that is not a positive integer is exit 2.
#
# Exit 0 pass, 1 a rule broken (each named), 2 a file that cannot be read or
# has no services (never a vacuous pass), or a bad COMPOSE_PIDS_* value.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [[ $# -gt 0 ]]; then
	files=("$@")
else
	files=("${REPO_ROOT}/docker-compose.yml" "${REPO_ROOT}/monitoring/docker-compose.yml")
fi

export COMPOSE_PIDS_THREADS_MAX="${COMPOSE_PIDS_THREADS_MAX:-115473}"
export COMPOSE_PIDS_SHARE_PERCENT="${COMPOSE_PIDS_SHARE_PERCENT:-15}"
export COMPOSE_PIDS_PER_SERVICE_MAX="${COMPOSE_PIDS_PER_SERVICE_MAX:-4096}"
export COMPOSE_PIDS_PER_FILE_MAX="${COMPOSE_PIDS_PER_FILE_MAX:-20000}"
export COMPOSE_PIDS_SLICE="${COMPOSE_PIDS_SLICE:-unheaded-env.slice}"

for name in COMPOSE_PIDS_THREADS_MAX COMPOSE_PIDS_SHARE_PERCENT COMPOSE_PIDS_PER_SERVICE_MAX COMPOSE_PIDS_PER_FILE_MAX; do
	if [[ ! "${!name}" =~ ^[1-9][0-9]*$ ]]; then
		echo "check-compose-pids: ${name} must be a positive integer, got '${!name}'" >&2
		exit 2
	fi
done
if [[ "${COMPOSE_PIDS_SHARE_PERCENT}" -gt 100 ]]; then
	echo "check-compose-pids: COMPOSE_PIDS_SHARE_PERCENT must be 1 to 100, got '${COMPOSE_PIDS_SHARE_PERCENT}'" >&2
	exit 2
fi

python3 - "${files[@]}" <<'PY'
import os
import re
import sys
import yaml

# Validated by the shell above; every one is set.
THREADS_MAX = int(os.environ["COMPOSE_PIDS_THREADS_MAX"])
SHARE_PERCENT = int(os.environ["COMPOSE_PIDS_SHARE_PERCENT"])
PER_SERVICE_MAX = int(os.environ["COMPOSE_PIDS_PER_SERVICE_MAX"])
PER_FILE_MAX = int(os.environ["COMPOSE_PIDS_PER_FILE_MAX"])
SLICE = os.environ["COMPOSE_PIDS_SLICE"]
ALL_FILES_MAX = THREADS_MAX * SHARE_PERCENT // 100

WITH_DEFAULT = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)(:?-)([^${}]*)\}")


def resolve(value):
    """What compose would put here: (value, where it came from, what is wrong).

    A value with no '$' is returned as it is. The whole value must be one
    ${VAR:-default} or ${VAR-default}; anything else holding a '$' is a
    variable with no default."""
    if not isinstance(value, str) or "$" not in value:
        return value, "", None
    m = WITH_DEFAULT.fullmatch(value.strip())
    if not m:
        return None, "", f"{value!r} is a variable with no default (write ${{NAME:-value}})"
    name, form, default = m.groups()
    env = os.environ.get(name)
    if env is None or (form == ":-" and env == ""):
        return default, f" (the default of {name})", None
    return env, f" (from {name} in the environment)", None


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
        limit, source, wrong = resolve(spec.get("pids_limit"))
        if source and re.fullmatch(r"-?[0-9]+", limit):
            limit = int(limit)   # compose casts an interpolated pids_limit too
        if wrong:
            print(f"FAIL {path}: {name}: pids_limit {wrong}")
            fail = True
        elif limit is None:
            print(f"FAIL {path}: {name}: no pids_limit")
            fail = True
        elif isinstance(limit, bool) or not isinstance(limit, int):
            print(f"FAIL {path}: {name}: pids_limit {limit!r}{source} is not an integer")
            fail = True
        elif limit < 1 or limit > PER_SERVICE_MAX:
            print(f"FAIL {path}: {name}: pids_limit {limit}{source} outside 1..{PER_SERVICE_MAX} (-1 and 0 mean no limit)")
            fail = True
        else:
            file_sum += limit
        deploy = spec.get("deploy") if isinstance(spec.get("deploy"), dict) else {}
        res = deploy.get("resources") if isinstance(deploy.get("resources"), dict) else {}
        lims = res.get("limits") if isinstance(res.get("limits"), dict) else None
        if lims is not None:
            dpids, _, dwrong = resolve(lims.get("pids"))
            if isinstance(dpids, str) and re.fullmatch(r"-?[0-9]+", dpids):
                dpids = int(dpids)
            if dwrong:
                print(f"FAIL {path}: {name}: deploy.resources.limits.pids {dwrong}")
                fail = True
            elif dpids is None:
                print(f"FAIL {path}: {name}: deploy.resources.limits has no pids; Compose v5 refuses it beside pids_limit (give it the same value)")
                fail = True
            elif dpids != limit:
                print(f"FAIL {path}: {name}: deploy.resources.limits.pids {dpids!r} differs from pids_limit {limit!r}; Compose v5 refuses the two apart")
                fail = True
        parent, source, wrong = resolve(spec.get("cgroup_parent"))
        if wrong:
            print(f"FAIL {path}: {name}: cgroup_parent {wrong}")
            fail = True
        elif parent != SLICE:
            print(f"FAIL {path}: {name}: cgroup_parent is {parent!r}{source}, want {SLICE}")
            fail = True
    if file_sum > PER_FILE_MAX:
        print(f"FAIL {path}: pids_limit sums to {file_sum}, over {PER_FILE_MAX}")
        fail = True
    print(f"{path}: {len(services)} services, pids_limit sum {file_sum}")
    total += file_sum
if total > ALL_FILES_MAX:
    print(f"FAIL: pids_limit sums to {total} across {len(sys.argv) - 1} file(s), over {ALL_FILES_MAX} ({SHARE_PERCENT}% of threads-max {THREADS_MAX})")
    fail = True
if fail:
    print("check-compose-pids: FAIL")
    sys.exit(1)
print(f"check-compose-pids: PASS (sum {total}, {100 * total / THREADS_MAX:.1f}% of threads-max {THREADS_MAX})")
PY
