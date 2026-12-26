#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-expect-report.sh: the job that waits outside the house for the daily
# report (deploy/ci/daily-report/expect-report.yml) can be red. It is the only
# thing that speaks when the house is dark, it runs in a repository this one
# does not test, and a word in it is enough to make it green for ever. So its
# YAML is read, not searched: every key it has must be one named here, every
# checkout is compared whole, its two shell steps are run, and its hour is held
# against the timer's. Then the same reading is given copies with one edit
# each, and must refuse every one.
#
# Reads the tree and writes in a temporary directory; needs python3 with PyYAML
# and bash; asks no network.
#   EXPECT_REPORT_JOB     another copy of the workflow
#   EXPECT_REPORT_TIMER   another copy of the timer
set -euo pipefail
cd "$(dirname "$0")/../.."
exec python3 -I - "${EXPECT_REPORT_JOB:-deploy/ci/daily-report/expect-report.yml}" \
	"${EXPECT_REPORT_TIMER:-deploy/systemd/unheaded-daily-report.timer}" \
	deploy/systemd/unheaded-daily-report.service scripts/monitoring/daily-report.sh <<'PY'
import os, re, subprocess, sys, tempfile

try:
    import yaml
except ImportError:
    print("test-expect-report: PyYAML is required", file=sys.stderr)
    sys.exit(2)

job_file, timer_file, unit_file, script_file = sys.argv[1:]
read = lambda p: open(p, encoding="utf-8").read()
PIN = re.compile(r"actions/(checkout|setup-go|cache)@[0-9a-f]{40}\Z")
KEEP = {"persist-credentials": False}
CHECKOUTS = [
    {"ref": "${{ github.event.repository.default_branch }}", "path": "here", **KEEP},
    {"ref": "report", "path": "day", **KEEP},
    {"repository": "unheaded/unheaded", "ref": "${{ env.UNHEADED_COMMIT }}", "path": "unheaded", **KEEP},
]
VERIFY = ["verify-report", "--pub", "here/daily-report.pub", "--max-age", "26h"]


def minutes(text):
    m = re.fullmatch(r"([0-9]+)(min|h)", text)
    return int(m[1]) * (60 if m[2] == "h" else 1)


def shell(body, env, verdict=None, seen=False):
    """Run a step as the runner does, beside a warden that answers verdict.
    Gives its exit code and what the warden was asked."""
    with tempfile.TemporaryDirectory() as d:
        for p in ("here", "day") + (("seen",) if seen else ()):
            os.mkdir(f"{d}/{p}")
        for p in ("here/daily-report.pub", "day/report.txt") + (("seen/report.txt",) if seen else ()):
            open(f"{d}/{p}", "w").close()
        if verdict is not None:
            with open(f"{d}/warden", "w") as f:
                f.write(f'#!/bin/sh\nprintf "%s\\n" "$@" >>asked\necho -- >>asked\nexit {verdict}\n')
            os.chmod(f"{d}/warden", 0o755)
        with open(f"{d}/step.sh", "w") as f:
            f.write(body)
        r = subprocess.run(["bash", "-e", "step.sh"], cwd=d, capture_output=True, env={"PATH": os.environ["PATH"], **env})
        asked = read(f"{d}/asked").split("\n") if os.path.exists(f"{d}/asked") else []
        return r.returncode, asked


def judge(text, timer):
    """What is wrong with this workflow, beside this timer."""
    bad = []
    try:
        w = yaml.safe_load(text)
    except yaml.YAMLError as e:
        return [f"no YAML: {e}"]
    want = lambda ok, why: ok or bad.append(why)
    on = w.get(True, w.get("on"))  # YAML 1.1 reads the key on as true
    want(set(w) - {True, "on"} == {"name", "permissions", "concurrency", "env", "jobs"}, f"keys: {sorted(map(str, w))}")
    want(w.get("permissions") == {"contents": "read"}, f"permissions are {w.get('permissions')}, not contents: read alone")
    env = dict(w.get("env") or {})
    pin = str(env.pop("UNHEADED_COMMIT", ""))
    want(pin == "set me" or re.fullmatch(r"[0-9a-f]{40}", pin), f"UNHEADED_COMMIT is {pin!r}, neither a full commit nor 'set me'")
    want(env == {"GOFLAGS": "-mod=readonly", "GOSUMDB": "sum.golang.org", "GOTOOLCHAIN": "local"}, f"env: {env}")

    # The hour. A report holds for 26 hours from the start of its day.
    if not isinstance(on, dict) or set(on) != {"schedule", "workflow_dispatch"} or on["workflow_dispatch"]:
        bad.append(f"triggers: {on}")
    crons = [c.get("cron", "") for c in (on or {}).get("schedule") or []] if isinstance(on, dict) else []
    m = re.fullmatch(r"([0-9]{1,2}) ([0-9]{1,2}) \* \* \*", crons[0]) if len(crons) == 1 else None
    if not m:
        bad.append(f"schedule: {crons}, not once a day")
    else:
        at = int(m[2]) * 60 + int(m[1])
        want(at > 2 * 60, f"it runs at {m[2]}:{m[1]} UTC: until 02:00 yesterday's report still holds")
        t = re.search(r"^OnCalendar=\*-\*-\* ([0-9]{2}):([0-9]{2}):00 UTC$", timer, re.M)
        late = re.search(r"^RandomizedDelaySec=(\S+)$", timer, re.M)
        longest = re.search(r"^TimeoutStartSec=(\S+)$", read(unit_file), re.M)
        if not (t and late and longest):
            bad.append("the timer has no time of day in UTC, no random delay, or its unit no limit")
        else:
            done = int(t[1]) * 60 + int(t[2]) + minutes(late[1]) + minutes(longest[1])
            want(at > done, f"it runs at {m[2]}:{m[1]} UTC, and the host may be sending until {done // 60}:{done % 60:02}")

    jobs = w.get("jobs") or {}
    want(list(jobs) == ["expect-report"], f"jobs: {list(jobs)}")
    job = jobs.get("expect-report") or {}
    # No if:, no continue-on-error, no permissions, container or defaults.
    want(set(job) == {"name", "runs-on", "timeout-minutes", "steps"}, f"the job's keys: {sorted(job)}")
    steps = job.get("steps") or []
    for s in steps:
        extra = set(s) - {"name", "id", "uses", "with", "run"}
        want(not extra, f"step {s.get('name')!r} has {sorted(extra)}")
        want("uses" not in s or PIN.match(str(s["uses"])), f"step {s.get('name')!r} runs {s.get('uses')}, not one of three actions at a full commit")
    of = lambda a: [s.get("with") for s in steps if str(s.get("uses", "")).startswith(f"actions/{a}@")]
    want(of("checkout") == CHECKOUTS, "a checkout is not the one expected: the public key from the default branch, the report from its own, the verifier at its commit")
    want(of("setup-go") == [{"go-version-file": "unheaded/go.mod", "cache": False}], f"setup-go: {of('setup-go')}")
    key = "seen-${{ hashFiles('here/daily-report.pub') }}-"
    want(of("cache") == [{"path": "seen", "key": key + "${{ github.run_id }}-${{ github.run_attempt }}", "restore-keys": key}], f"cache: {of('cache')}")

    runs = [s for s in steps if "run" in s]
    want([("uses" in s) for s in steps] == [False, True, True, True, True, False, True, False] and len(runs) == 3, "the steps are not the eight expected, in their order")
    if len(runs) != 3:
        return bad
    first, build, hold = (s["run"] for s in runs)
    for commit, ok in (("set me", False), ("", False), ("a" * 39, False), ("main", False), ("a" * 40, True)):
        code, _ = shell(first, {"UNHEADED_COMMIT": commit})
        want((code == 0) == ok, f"the first step exits {code} with the commit {commit!r}")
    want(build == "cd unheaded && CGO_ENABLED=0 go build -trimpath -o ../warden ./cmd/warden", f"the verifier is built by: {build}")
    for seen in (False, True):
        ask = VERIFY + (["--seen", "seen/report.txt"] if seen else []) + ["day/report.txt", "--", ""]
        for verdict in (0, 1, 2):
            code, asked = shell(hold, {}, verdict, seen)
            want(asked == ask, f"the verifier is asked {asked[:-2]}, not {ask[:-2]}")
            want((code == 0) == (verdict == 0), f"the last step exits {code} when the verifier says {verdict}")
    return bad


text, timer = read(job_file), read(timer_file)
passed = failed = 0


def check(name, ok, why=()):
    global passed, failed
    print(f"[{'PASS' if ok else 'FAIL'}] {name}")
    for y in why:
        print(f"         {y}")
    passed, failed = passed + bool(ok), failed + (not ok)


found = judge(text, timer)
check("the workflow is the one that can be red", not found, found)
script = read(script_file)
check("the script pushes the branch and the file the job reads", all(d in script for d in ("${DAILY_REPORT_BRANCH:-report}", "${DAILY_REPORT_FILE:-report.txt}")))

# One edit each: (what, old, new) in the workflow, and in the timer.
SHA = r"@[0-9a-f]{40}"
HOLD = "      - name: Hold it against the key and the clock\n"
BRANCH = "ref: ${{ github.event.repository.default_branch }}"
for what, old, new in [
    ("a report of ten days holds", '--max-age 26h "', '--max-age 260h "'),
    ("no age is asked", " --max-age 26h", ""),
    ("the verdict's step may fail", HOLD, HOLD + "        continue-on-error: true\n"),
    ("the job may fail", "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    continue-on-error: true\n"),
    ("the verdict's step is skipped", HOLD, HOLD + "        if: false\n"),
    ("the job is skipped", "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    if: github.event_name == 'push'\n"),
    ("the public key from the branch the push key writes", BRANCH, "ref: report"),
    ("the public key from beside the report", "--pub here/", "--pub day/"),
    ("a token that writes", "contents: read", "contents: write"),
    ("one more permission", "  contents: read\n", "  contents: read\n  actions: write\n"),
    ("no permissions said", "permissions:\n  contents: read\n", ""),
    ("permissions raised in the job", "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    permissions: write-all\n"),
    ("the pin is not asked for", "            exit 1\n", ""),
    ("the verifier at a branch", '"set me"', "develop"),
    ("the verifier from another repository", "repository: unheaded/unheaded", "repository: someone/unheaded"),
    ("before 02:00 UTC", '"47 12 * * *"', '"30 1 * * *"'),
    ("before the host has sent", '"47 12 * * *"', '"30 7 * * *"'),
    ("once a week", '"47 12 * * *"', '"47 12 * * 1"'),
    ("no schedule", '  schedule:\n', '  push:\n'),
    ("an action at a tag", "actions/setup-go" + SHA, "actions/setup-go@v6"),
    ("another action", "actions/cache" + SHA, "someone/cache@" + "a" * 40),
    ("the verdict swallowed", " day/report.txt\n          mkdir", " day/report.txt || true\n          mkdir"),
    ("the last report not compared", "seen=(--seen seen/report.txt)", "seen=()"),
    ("credentials kept", "persist-credentials: false", "persist-credentials: true"),
]:
    edited = re.sub(old, new, text, count=1) if SHA in old else text.replace(old, new, 1)
    if edited == text and old == '"set me"':
        continue  # a copy that is pinned already
    why = judge(edited, timer) if edited != text else []
    check(f"red with one edit: {what}", bool(why) and not found)
check("red with the timer after the job", bool(judge(text, timer.replace(" 07:20:00 UTC", " 13:20:00 UTC"))) and "07:20:00 UTC" in timer)
check("red with a timer in the host's own zone", bool(judge(text, timer.replace(":00 UTC", ":00"))))

print(f"expect-report: {passed} passed, {failed} failed")
sys.exit(1 if failed else 0)
PY
