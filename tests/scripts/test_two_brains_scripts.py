# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""What scripts/two-brains/author-runbook.sh records and installs, and run-fixture.sh's empty split.

zhen-claude is a stub that writes the draft, so no model, no sandbox and no user systemd is needed
(scripts/two-brains/test_author_runbook.py drives the real one). The script runs from a copy of the
few files it reads, so an install lands in the copy."""
import json
import os
import pathlib
import shutil
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
REL = "runbooks/observe/toy-disk-check.yaml"
GOOD = """apiVersion: runbook/v1
kind: Runbook
metadata:
  name: toy-disk-check
  description: Toy runbook for the pipeline test
  owner: micromanager
  estimated_duration: 2m
  risk: low
  requires_sudo: false
  status: draft
steps:
  - name: show-disk
    action: shell
    command: |
      set -euo pipefail
      df -h /
    verify: "test -d /"
"""
STUB = """#!/usr/bin/env bash
printf '%s\\n' "$*" >>"$T/calls"
wt=""
args=("$@")
for i in "${!args[@]}"; do [ "${args[i]}" = -worktree ] && wt="${args[i + 1]}"; done
case "$*" in
*"-route local"*) cp "$T/draft" "$wt/$REL"; [ ! -f "$T/evil" ] || . "$T/evil"; echo '{"local_attempts": 1}' ;;
*"-tools none"*) cat "$T/review"; exit "$(cat "$T/review_rc")" ;;
*"-route auto"*) [ ! -f "$T/patch" ] || cp "$T/patch" "$wt/$REL" ;;
esac
"""


@pytest.fixture
def author(tmp_path):
    root = tmp_path / "repo"
    for rel in ("scripts/two-brains/author-runbook.sh", "scripts/check-runbooks.py", "docs/runbook-briefs/SCHEMA.md",
                "runbooks/data/postgresql-backup-restore.yaml", "configs/zhen-checks.yaml"):
        (root / rel).parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(REPO / rel, root / rel)
    (root / "docs/runbook-briefs/toy-disk-check.md").write_text("# Toy\nShow disk use with `df -h /`.\n")
    stub = tmp_path / "zhen-claude"
    stub.write_text(STUB)
    stub.chmod(0o755)

    def run(draft=GOOD, review="[]", review_rc=0, patch=None, evil=None):
        """evil: shell a check left behind in the worktree wt would have run."""
        if evil is not None:
            (tmp_path / "evil").write_text(evil)
        (tmp_path / "draft").write_text(draft)
        (tmp_path / "review").write_text(review)
        (tmp_path / "review_rc").write_text(str(review_rc))
        if patch is not None:
            (tmp_path / "patch").write_text(patch)
        env = {**os.environ, "ZHEN_CLAUDE": str(stub), "T": str(tmp_path), "REL": REL, "HOME": str(tmp_path),
               "AGENT_WT_ROOT": str(tmp_path / "wt"), "XDG_STATE_HOME": str(tmp_path / "state")}
        p = subprocess.run(["bash", str(root / "scripts/two-brains/author-runbook.sh"), "observe/toy-disk-check"],
                           capture_output=True, text=True, check=False, env=env, cwd=root, timeout=60)
        if evil is not None:
            return p
        assert p.stdout.startswith("{"), p.stderr
        s = json.loads(p.stdout)
        return p, s, (pathlib.Path(s["worktree"]) / REL).read_text(), root / REL

    run.calls = tmp_path / "calls"
    return run


def test_a_review_is_recorded_and_the_runbook_installed(author):
    p, s, text, installed = author()
    assert p.returncode == 0, p.stderr
    assert s["reviewed"] is True and "reviewed_by: claude-opus-5-5\n" in text
    assert installed.read_text() == text
    assert "-model claude-opus-5-5 -tools none" in author.calls.read_text()


def test_a_git_directory_a_check_left_runs_nothing(author, tmp_path):
    p = author(evil='rm -rf "$wt/.git"; git init -q "$wt"; '
                    'git -C "$wt" config core.fsmonitor "touch $T/ran; false"\n')
    assert p.returncode == 0, p.stderr
    assert not (tmp_path / "ran").exists()


@pytest.mark.parametrize("link", ['ln -sf "$T/outside" "$wt/$REL"',
                                  'mv "$wt/runbooks/observe" "$T/dir"; ln -s "$T/dir" "$wt/runbooks/observe"'])
def test_a_link_in_place_of_the_draft_is_refused(author, tmp_path, link):
    (tmp_path / "outside").write_text(GOOD)
    p = author(evil=link + "\n")
    assert p.returncode == 1 and "refused" in p.stderr, p.stderr
    assert (tmp_path / "outside").read_text() == GOOD
    assert not (tmp_path / "repo" / REL).exists()


@pytest.mark.parametrize("review,rc", [("[]", 1), ("", 1), ("I cannot help with that.", 0), ("[not json]", 0)])
def test_no_review_is_not_recorded_as_one(author, review, rc):
    p, s, text, _ = author(review=review, review_rc=rc)
    assert s["reviewed"] is False and 'reviewed_by: ""\n' in text
    assert "NOT REVIEWED" in p.stderr
    # --resume-patch would take these findings as a review.
    assert not (pathlib.Path(s["worktree"] + ".d") / "findings.json").exists()


HIGH = json.dumps([{"severity": "high", "step": "show-disk", "finding": "x", "fix": "y"}])


def test_claude_is_the_author_only_of_what_it_changed(author):
    _, s, text, _ = author(review=HIGH)
    assert s["claude_patched"] is False and "authored_by: zhen-local\n" in text
    _, s, text, _ = author(review=HIGH, patch=GOOD.replace("df -h /", "df -h -i /"))
    assert s["claude_patched"] is True and "authored_by: claude\n" in text


def test_a_runbook_the_harness_fails_is_not_installed(author):
    p, s, _, installed = author(draft=GOOD.replace("action: shell", "action: python"))
    assert p.returncode == 1 and s["harness"] == "fail"
    assert not installed.exists() and "not installed" in p.stderr


def test_run_fixture_refuses_an_empty_choice(tmp_path):
    env = {**os.environ, "ZHEN_CLAUDE": "false", "AGENT_WT_ROOT": str(tmp_path / "wt")}
    p = subprocess.run(["bash", str(REPO / "scripts/two-brains/run-fixture.sh"), "--family", "no-such-family"],
                       capture_output=True, text=True, check=False, env=env, timeout=60)
    assert p.returncode == 2 and "no fixture for family no-such-family" in p.stderr
