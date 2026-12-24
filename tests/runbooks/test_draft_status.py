# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""H5: run-runbook.py runs no command of a draft. A draft is dry-run only until
its owner approves it (ADR-024). Every run here is in a temp dir.

--require-approved (RUNBOOK_REQUIRE_APPROVED=1) is opt-in: with it a live run
needs the approval the Champion asks for, judged against the Champion's own
table (pkg/champion/testdata/runbook-approval-states.json)."""
import datetime
import json
import os
import subprocess

import harness
import yaml

RUNNER = harness.RUNNER


def write_runbook(tmp_path, status):
    meta = {"name": "draft-fixture", "description": "fixture", "owner": "test", "estimated_duration": "1m",
            "risk": "low", "requires_sudo": False}
    if status is not None:
        meta["status"] = status
    rb = {
        "apiVersion": "runbook/v1", "kind": "Runbook", "metadata": meta, "env": {"DIR": str(tmp_path)},
        "preconditions": [{"check": "touch ${DIR}/precondition", "description": "a check"}],
        "steps": [{"name": "make-mark", "action": "shell", "command": "touch ${DIR}/mark"}],
    }
    p = tmp_path / "draft-fixture.yaml"
    p.write_text(yaml.safe_dump(rb, sort_keys=False))
    return p


def run(path, *args, env=None):
    base = {k: v for k, v in os.environ.items() if k != "RUNBOOK_REQUIRE_APPROVED"}
    r = subprocess.run(["python3", "-B", str(RUNNER), *args, str(path)], capture_output=True, text=True,
                       timeout=60, check=False, cwd=harness.REPO, env={**base, **(env or {})})
    return r.returncode, r.stdout + r.stderr


def test_a_draft_runs_nothing_live(tmp_path):
    code, out = run(write_runbook(tmp_path, "draft"))
    assert code != 0, out
    assert "DRAFT" in out and "--dry-run" in out, out
    assert not (tmp_path / "mark").exists()
    assert not (tmp_path / "precondition").exists()


def test_a_draft_runs_nothing_from_a_later_step(tmp_path):
    code, _ = run(write_runbook(tmp_path, "draft"), "--step", "0")
    assert code != 0
    assert not (tmp_path / "mark").exists()


def test_a_draft_dry_runs(tmp_path):
    code, out = run(write_runbook(tmp_path, "draft"), "--dry-run")
    assert code == 0, out
    assert not (tmp_path / "mark").exists()


def test_status_is_read_the_way_people_write_it(tmp_path):
    code, _ = run(write_runbook(tmp_path, " Draft "))
    assert code != 0
    assert not (tmp_path / "mark").exists()


def test_approved_and_unmarked_runbooks_run(tmp_path):
    for status in ("approved", None):
        code, out = run(write_runbook(tmp_path, status))
        assert code == 0, out
        assert (tmp_path / "mark").exists()
        (tmp_path / "mark").unlink()


# --require-approved -------------------------------------------------------

STATES = json.loads((harness.REPO / "pkg/champion/testdata/runbook-approval-states.json").read_text(encoding="utf-8"))


def write_raw(tmp_path, body, name="fixture.yaml"):
    p = tmp_path / name
    p.write_bytes(body.encode("utf-8"))
    return p


def approved_on(day):
    return ("apiVersion: runbook/v1\nkind: Runbook\nmetadata:\n  name: x\n  status: approved\n  approved_by: stevie\n"
            f'  approved_at: "{day.isoformat()}"\n'
            "steps:\n  - name: look\n    action: shell\n    command: echo hello\n")


def test_the_table_is_the_champions():
    assert len(STATES) >= 60
    assert sum(1 for s in STATES if s["want"] == "") >= 4
    names = {s["name"] for s in STATES}
    assert {"no status", "draft", "stub", "capital A", "trailing space", "status twice, approved last",
            "status in a second document", "status at the top level", "no approver", "no date", "a far year"} <= names


def test_require_approved_follows_the_champions_table(tmp_path):
    for i, s in enumerate(STATES):
        if s.get("clock"):
            continue  # judged against the table's own day; see the two tests below
        p = write_raw(tmp_path, s["body"], f"row-{i}.yaml")
        code, out = run(p, "--require-approved")
        if s["want"] == "":
            assert code == 0 and "hello" in out, (s["name"], out)
            continue
        assert code == 1, (s["name"], out)
        assert f"REFUSED: {p} is not approved: " in out and s["want"] in out, (s["name"], out)
        assert "hello" not in out and "Step" not in out, (s["name"], out)


def test_require_approved_judges_the_date_by_today(tmp_path):
    today = datetime.datetime.now().astimezone().date()
    code, out = run(write_raw(tmp_path, approved_on(today)), "--require-approved")
    assert code == 0 and "hello" in out, out
    code, out = run(write_raw(tmp_path, approved_on(today + datetime.timedelta(days=1))), "--require-approved")
    assert code == 1 and "is in the future" in out and "hello" not in out, out


def test_require_approved_from_the_environment(tmp_path):
    p = write_runbook(tmp_path, None)
    for value in ("1", "true", "YES", " on "):
        code, out = run(p, env={"RUNBOOK_REQUIRE_APPROVED": value})
        assert code == 1 and "metadata.status is missing" in out, (value, out)
        assert not (tmp_path / "mark").exists() and not (tmp_path / "precondition").exists()
    for value in ("", "0", "false", "no", "off"):
        code, out = run(p, env={"RUNBOOK_REQUIRE_APPROVED": value})
        assert code == 0, (value, out)
        assert (tmp_path / "mark").exists()
        (tmp_path / "mark").unlink()
    # The flag wins over an environment that says off.
    code, out = run(p, "--require-approved", env={"RUNBOOK_REQUIRE_APPROVED": "0"})
    assert code == 1 and not (tmp_path / "mark").exists(), out


def test_a_mistyped_environment_value_is_not_read_as_off(tmp_path):
    p = write_runbook(tmp_path, None)
    for value in ("enabled", "2", "tru"):
        code, out = run(p, env={"RUNBOOK_REQUIRE_APPROVED": value})
        assert code == 2 and "RUNBOOK_REQUIRE_APPROVED" in out, (value, out)
        assert not (tmp_path / "mark").exists() and not (tmp_path / "precondition").exists()
        # A dry run does not excuse it either.
        code, out = run(p, "--dry-run", env={"RUNBOOK_REQUIRE_APPROVED": value})
        assert code == 2, (value, out)


def test_require_approved_leaves_a_dry_run_alone(tmp_path):
    for status in (None, "draft", "stub", "approved"):
        code, out = run(write_runbook(tmp_path, status), "--dry-run", "--require-approved")
        assert code == 0 and "is not approved" not in out, (status, out)
        assert not (tmp_path / "mark").exists()


def test_without_the_flag_nothing_changes(tmp_path):
    # What ran before this flag existed still runs: no status, a stub, and
    # an approved status with no approver or date (the Champion refuses all
    # three; by hand they are refused only when asked).
    for status in (None, "stub", "approved"):
        code, out = run(write_runbook(tmp_path, status))
        assert code == 0 and "is not approved" not in out, (status, out)
        assert (tmp_path / "mark").exists()
        (tmp_path / "mark").unlink()
        (tmp_path / "precondition").unlink()
        code, out = run(write_runbook(tmp_path, status), "--require-approved")
        assert code == 1 and "REFUSED" in out, (status, out)
        assert not (tmp_path / "mark").exists() and not (tmp_path / "precondition").exists()
