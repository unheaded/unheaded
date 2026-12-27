#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# ADR-092 gate: every compose service must declare its own log cap.
#
# Two ways to satisfy it:
#   json-file   options.max-size set to a size above zero (Docker reads -1 as
#               no limit), and the cap is in the compose file
#   journald    the host journal is the cap, so the profile every host in
#               compliance/hosts/*.yaml is bound to must apply the
#               journald-caps fix (SystemMaxUse/RuntimeMaxUse,
#               compliance/profiles/profiles.yaml); a host whose profile
#               lacks it fails every journald service (ADR-092 step 1,
#               amended 2026-10-27).
# Any other driver fails.
#
# Reads every tracked compose file (test data and runbooks aside), or the files
# named as arguments. In an overlay (compose.*.yml) a service that says nothing
# of logging keeps the log cap of the file it is laid over; a service no other
# file has must bring its own.
#
# Deliberately reads the compose file, NOT the running containers. Inspecting
# live containers passes on any host whose /etc/docker/daemon.json happens to
# set a default — which is how this went unnoticed: the cap existed on one
# long-lived dev box and nowhere in the repository. The repo is what a fresh
# host, a CI runner and a disaster-recovery rebuild actually get.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
COMPLIANCE_DIR="${COMPLIANCE_DIR:-$REPO_ROOT/compliance}"

if [[ $# -gt 0 ]]; then
    files=("$@")
else
    cd "$REPO_ROOT"
    tracked="$(git ls-files)" || { echo "check-compose-log-caps: git ls-files failed; cannot judge" >&2; exit 2; }
    mapfile -t files < <(grep -E '(^|/)(docker-)?compose[^/]*\.ya?ml$' <<<"$tracked" | grep -vE '/testdata/|^runbooks/')
fi
[[ ${#files[@]} -gt 0 ]] || { echo "check-compose-log-caps: no compose files; refusing to pass vacuously" >&2; exit 2; }
for f in "${files[@]}"; do
    [[ -f "$f" ]] || { echo "check-compose-log-caps: no such file: $f" >&2; exit 2; }
done

COMPLIANCE_DIR="$COMPLIANCE_DIR" python3 - "${files[@]}" <<'PY'
import glob, os, re, subprocess, sys, yaml

def cannot(why):
    print(f"check-compose-log-caps: {why}")
    sys.exit(2)

def resolved(path):
    """docker compose config resolves extends and overrides; the file as written
    where the docker CLI is missing or refuses it (an overlay, an unset variable)."""
    try:
        p = subprocess.run(["docker", "compose", "-f", path, "config"], capture_output=True, text=True)
        if p.returncode == 0:
            return p.stdout
    except OSError:
        pass
    print(f"check-compose-log-caps: docker compose unavailable, reading {path} directly", file=sys.stderr)
    return open(path, encoding="utf-8").read()

def services_of(path):
    try:
        services = (yaml.safe_load(resolved(path)) or {}).get("services") or {}
    except yaml.YAMLError as e:
        cannot(f"{path} is not YAML: {e}")
    if not services:
        cannot(f"no services found in {path}; refusing to pass vacuously")
    return services

def is_overlay(path):
    return re.fullmatch(r"compose\..+\.ya?ml", os.path.basename(path)) is not None

stacks = {f: services_of(f) for f in sys.argv[1:]}
in_a_base = {name for f, services in stacks.items() if not is_overlay(f) for name in services}

def journald_capped():
    """Empty when the profile of every bound host applies journald-caps; else the reason."""
    base = os.environ["COMPLIANCE_DIR"]
    try:
        profs = (yaml.safe_load(open(os.path.join(base, "profiles", "profiles.yaml"))) or {}).get("profiles") or []
    except OSError as e:
        return f"cannot read profiles: {e}"
    fixes = {p.get("name"): (p.get("fixes") or []) for p in profs if isinstance(p, dict)}
    hosts = sorted(glob.glob(os.path.join(base, "hosts", "*.yaml")))
    if not hosts:
        return "no hosts under compliance/hosts"
    lacking = []
    for h in hosts:
        prof = (yaml.safe_load(open(h)) or {}).get("profile")
        if "journald-caps" not in fixes.get(prof, []):
            lacking.append(f"{os.path.basename(h)[:-5]} ({prof})")
    if lacking:
        return "host profile without journald-caps: " + ", ".join(lacking)
    return ""

missing = []
journald_reason = None
for path, name, spec in [(f, n, s) for f in sorted(stacks) for n, s in sorted(stacks[f].items())]:
    logging = (spec or {}).get("logging") or {}
    if not logging and is_overlay(path) and name in in_a_base:
        continue
    name = f"{path}: {name}"
    driver = logging.get("driver", "json-file")
    opts = logging.get("options") or {}
    if driver == "journald":
        if journald_reason is None:
            journald_reason = journald_capped()
        if journald_reason:
            missing.append(f"{name} (journald: {journald_reason})")
    elif driver != "json-file":
        missing.append(f"{name} (driver {driver!r}: only json-file with max-size, or journald)")
    elif not opts.get("max-size"):
        missing.append(name)
    elif not re.fullmatch(r"0*[1-9][0-9]*[bkmg]?b?", str(opts["max-size"]).lower()):
        missing.append(name + " (max-size " + str(opts["max-size"]) + ": no limit)")

total = sum(len(s) for s in stacks.values())
if missing:
    print(f"[FAIL] {len(missing)} of {total} services have no log cap (ADR-092):")
    for name in missing:
        print(f"         - {name}")
    print("       add to each service:")
    print("         logging:")
    print('           driver: "json-file"')
    print('           options: { max-size: "10m", max-file: "3" }')
    sys.exit(1)

print(f"[PASS] all {total} services in {len(stacks)} compose files declare a log cap (json-file max-size, or journald under journald-caps)")
PY
