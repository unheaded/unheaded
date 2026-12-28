# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/ci-annotate.sh keeps a command's exit code and output, and says on a
GitHub runner, and only there, why it failed."""
import os
import subprocess
from pathlib import Path

import pytest
import yaml

TOOL = Path(__file__).resolve().parents[2] / "scripts/ci-annotate.sh"


def run(*cmd, actions="true"):
    p = subprocess.run([str(TOOL), *cmd], capture_output=True, text=True, check=False, timeout=30,
                       env=dict(os.environ, GITHUB_ACTIONS=actions))
    notes = [line for line in p.stdout.splitlines() if line.startswith("::")]
    return p.returncode, p.stdout, notes


@pytest.mark.parametrize("rc", [1, 2, 77, 126])
def test_the_exit_code_is_the_commands(rc):
    got, out, notes = run("bash", "-c", f"echo seen; exit {rc}")
    assert got == rc and out.startswith("seen\n")
    assert len(notes) == 1 and notes[0].startswith(f"::error title=bash (exit {rc})::") and "seen" in notes[0]


def test_as_a_steps_shell_the_title_is_the_steps_command(tmp_path):
    body = tmp_path / "step.sh"
    body.write_text("# why\n\nls /none: 2>&1\necho not reached\n", encoding="utf-8")
    rc, out, (note,) = run("bash", "-e", str(body))
    assert rc != 0 and "not reached" not in out
    assert note.startswith(f"::error title=ls /none%3A 2>&1 (exit {rc})::")


def test_every_job_that_names_it_checks_out_first():
    seen = 0
    for path in sorted((TOOL.parents[1] / ".github/workflows").glob("*.yml")):
        for name, job in yaml.safe_load(path.read_text(encoding="utf-8"))["jobs"].items():
            if "ci-annotate" not in str((job.get("defaults") or {}).get("run", {}).get("shell", "")):
                continue
            seen += 1
            assert job["defaults"]["run"]["shell"] == "bash ./scripts/ci-annotate.sh bash -e {0}", (path.name, name)
            assert "actions/checkout@" in job["steps"][0].get("uses", ""), (path.name, name)
    assert seen


def test_a_pass_and_another_host_get_no_annotation():
    assert run("bash", "-c", "echo FAIL") == (0, "FAIL\n", [])
    assert run("bash", "-c", "echo FAIL; exit 1", actions="") == (1, "FAIL\n", [])


def test_the_reason_is_there_however_long_the_output():
    _, _, (note,) = run("bash", "-c", "echo '[FAIL] 5% of it: why'; for i in {1..500}; do echo line $i; done; exit 1")
    assert "[FAIL] 5%25 of it: why%0A" in note
    assert "line 500" in note and "line 300%0A" not in note


def test_no_command_is_a_mistake():
    assert run()[0] == 2
