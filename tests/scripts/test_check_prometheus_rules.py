# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/check-prometheus-rules.sh runs each rule test file on its own, side
by side. With a stub for docker: none is left out, one that fails or dies fails
the gate, and its output is shown. promtool itself runs in the CI job."""

import os
import pathlib
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
RULE_TESTS = sorted(p.name for p in (REPO / "monitoring/prometheus/rules/tests").glob("*_test.yml"))
DOCKER = """#!/bin/bash
[[ "$*" == *" test rules "* ]] || exit 0
name="${!#}"
echo "$name" >>"$STUB/ran"
echo "$*" >>"$STUB/calls"
: >"$STUB/now.$name"
sleep 0.05
set -- "$STUB"/now.*
echo "$#" >>"$STUB/together"
rm "$STUB/now.$name"
if [[ "$name" == "$BAD" ]]; then
    echo "stub: $name says no"
    [[ "$HOW" == dies ]] && kill -9 $$
    exit 1
fi
"""


def gate(tmp, **env):
    bin_ = tmp / "bin"
    bin_.mkdir()
    for name, text in {"docker": DOCKER, "go": "#!/bin/sh\nexit 0\n"}.items():
        (bin_ / name).write_text(text, encoding="utf-8")
        (bin_ / name).chmod(0o755)
    r = subprocess.run([str(REPO / "scripts/check-prometheus-rules.sh")], capture_output=True, text=True, check=False, timeout=120,
                       env={**os.environ, "PATH": f"{bin_}:{os.environ['PATH']}", "STUB": str(tmp), "BAD": "", "HOW": "", **env})
    return r.returncode, r.stdout + r.stderr


def lines(path):
    return path.read_text(encoding="utf-8").split()


@pytest.mark.parametrize("jobs", ["1", "3"])
def test_every_file_runs_and_no_more_than_allowed_at_once(tmp_path, jobs):
    rc, out = gate(tmp_path, PROM_TEST_JOBS=jobs)
    assert rc == 0, out
    ran = lines(tmp_path / "ran")
    assert RULE_TESTS and set(RULE_TESTS) <= set(ran)
    calls = (tmp_path / "calls").read_text(encoding="utf-8").splitlines()
    assert len(calls) == len(set(calls)), "a file was run twice in one image"
    assert max(map(int, lines(tmp_path / "together"))) <= int(jobs)


@pytest.mark.parametrize("how", ["fails", "dies"])
@pytest.mark.parametrize("bad", [RULE_TESTS[0], RULE_TESTS[-1]])
def test_one_bad_file_fails_the_gate_and_is_shown(tmp_path, bad, how):
    rc, out = gate(tmp_path, PROM_TEST_JOBS="3", BAD=bad, HOW=how)
    assert rc == 1, out
    assert f"stub: {bad} says no" in out and "[FAIL] platform: rule tests fail" in out
    assert set(RULE_TESTS) <= set(lines(tmp_path / "ran"))


@pytest.mark.parametrize("jobs", ["0", "-1", "many"])
def test_a_bad_number_of_jobs_is_refused(tmp_path, jobs):
    rc, out = gate(tmp_path, PROM_TEST_JOBS=jobs)
    assert rc == 2 and "PROM_TEST_JOBS" in out
