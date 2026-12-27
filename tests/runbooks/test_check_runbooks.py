# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""Tests for scripts/check-runbooks.py (S-TWO-BRAINS Steps 261-264).

Every rule has a fixture that breaks it; a good fixture passes; the
baseline ratchet lets known problems through, refuses new ones, and
reports an entry that no longer fails as removable.
Run: python -m pytest tests/runbooks/test_check_runbooks.py
"""
import os
import subprocess
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[2]
CHECKER = REPO / "scripts" / "check-runbooks.py"

GOOD_LEGACY = """\
apiVersion: runbook/v1
kind: Runbook
metadata:
  name: {name}
  description: A legacy runbook with no status
  owner: micromanager
  estimated_duration: 2m
  risk: low
  requires_sudo: false
steps:
  - name: look
    action: shell
    command: "echo hi"
    verify: "true"
  - name: by-hand
    action: manual
    command: |
      edit <the file> by hand
"""

GOOD_DRAFT = """\
apiVersion: runbook/v1
kind: Runbook
metadata:
  name: {name}
  description: A new runbook
  owner: micromanager
  estimated_duration: 5m
  risk: medium
  requires_sudo: false
  status: draft
  authored_by: zhen-local
  reviewed_by: claude-opus-5-5
  approved_by: ""
  dry_run_test: tests/runbooks/test_{stem}.py
steps:
  - name: read
    action: shell
    host: west
    command: |
      set -euo pipefail
      echo one
      echo two
    verify: "test -d /"
  - name: push
    action: manual
    irreversible: true
    command: "git push origin develop"
rollback:
  - name: undo
    action: manual
    command: "git revert <sha>"
"""


def write(root, rel, text):
    p = root / rel
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(text)
    return p


def make_draft(root, name="good-draft", text=None, with_test=True):
    stem = name.replace("-", "_")
    body = (text or GOOD_DRAFT).format(name=name, stem=stem)
    p = write(root, f"runbooks/data/{name}.yaml", body)
    if with_test:
        write(root, f"tests/runbooks/test_{stem}.py", "def test_x():\n    pass\n")
    return p


def run(root, *args):
    r = subprocess.run(
        [sys.executable, "-B", str(CHECKER), "--root", str(root), *args],
        capture_output=True, text=True, timeout=120, check=False,
    )
    return r.returncode, r.stdout + r.stderr


def rules(out):
    """The rule ids reported, from lines 'path: rule: where: message'."""
    found = set()
    for line in out.splitlines():
        parts = line.split(": ")
        if len(parts) >= 3 and parts[0].endswith(".yaml"):
            found.add(parts[1])
    return found


def test_good_legacy_and_draft_pass(tmp_path):
    write(tmp_path, "runbooks/data/good-legacy.yaml", GOOD_LEGACY.format(name="good-legacy"))
    make_draft(tmp_path)
    code, out = run(tmp_path, str(tmp_path / "runbooks"))
    assert code == 0, out
    assert "2 runbook(s)" in out


@pytest.mark.parametrize("mutate, rule", [
    (lambda s: s.replace("kind: Runbook\n", ""), "required-key"),
    (lambda s: s.replace("apiVersion: runbook/v1", "apiVersion: runbook/v2"), "api-version"),
    (lambda s: s.replace("  owner: micromanager\n", ""), "metadata-key"),
    (lambda s: s.replace("risk: low", "risk: spicy"), "risk"),
    (lambda s: s.replace("action: shell", "action: python"), "action"),
    (lambda s: s.replace('command: "echo hi"', 'command: "echo $(("'), "bash-n"),
    (lambda s: s.replace("- name: by-hand", "- name: look"), "step-name-dup"),
    (lambda s: s.replace('    verify: "true"\n', '    verify: "true"\n    host: north\n'), "host"),
    (lambda s: s.replace("  - name: by-hand\n", "  - action: manual\n"), "step-key"),
    (lambda s: s.replace("{name}", "other-name", 1), "name-mismatch"),
    (lambda s: "a: [1, 2\n", "parse"),
    (lambda s: s.replace('command: "echo hi"', 'command: "echo [REDACTED:host#1]"'), "redaction-placeholder"),
])
def test_each_legacy_rule_fails(tmp_path, mutate, rule):
    text = mutate(GOOD_LEGACY)
    write(tmp_path, "runbooks/data/fx.yaml", text.format(name="fx"))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1, out
    assert rule in rules(out), out


def test_host_may_name_a_declared_parameter(tmp_path):
    text = GOOD_LEGACY.replace('    verify: "true"\n', '    verify: "true"\n    host: "${{HOST}}"\n')
    text += "parameters:\n  - name: HOST\n    description: west or east\n"
    write(tmp_path, "runbooks/data/fx.yaml", text.format(name="fx"))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out


@pytest.mark.parametrize("mutate, rule", [
    (lambda s: s.replace("status: draft", "status: final"), "status"),
    (lambda s: s.replace("authored_by: zhen-local", "authored_by: gpt"), "authored-by"),
    (lambda s: s.replace("  reviewed_by: claude-opus-5-5\n", ""), "reviewed-by"),
    (lambda s: s.replace('approved_by: ""', "approved_by: stevie"), "approved-by"),
    (lambda s: s.replace("  dry_run_test: tests/runbooks/test_{stem}.py\n", ""), "dry-run-test"),
    (lambda s: s.replace("      set -euo pipefail\n", ""), "set-euo"),
    (lambda s: s.replace("      echo one\n", "      ! grep -q x /etc/hostname\n"), "negated-command"),
    (lambda s: s.replace("    action: manual\n    irreversible: true", "    action: shell\n    irreversible: true"),
     "irreversible-manual"),
    (lambda s: s.replace('verify: "test -d /"', 'verify: "git push --force origin main"'),
     "irreversible-manual"),
])
def test_each_draft_rule_fails(tmp_path, mutate, rule):
    make_draft(tmp_path, text=mutate(GOOD_DRAFT))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1, out
    assert rule in rules(out), out


def test_draft_test_file_must_exist(tmp_path):
    make_draft(tmp_path, with_test=False)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1, out
    assert "dry-run-test" in rules(out), out


def test_approved_needs_approver(tmp_path):
    make_draft(tmp_path, text=GOOD_DRAFT.replace("status: draft", "status: approved"))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1 and "approved-by" in rules(out), out
    make_draft(tmp_path, text=APPROVED)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out


APPROVED = (GOOD_DRAFT.replace("status: draft", "status: approved")
            .replace("authored_by: zhen-local", "authored_by: claude")
            .replace('approved_by: ""', "approved_by: stevie\n  approved_at: \"2026-10-27\""))


def test_approved_needs_iso_approved_at(tmp_path):
    make_draft(tmp_path, text=APPROVED.replace('  approved_at: "2026-10-27"\n', ""))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1 and "approved-at" in rules(out), out
    make_draft(tmp_path, text=APPROVED.replace('"2026-10-27"', '"last tuesday"'))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1 and "approved-at" in rules(out), out
    make_draft(tmp_path, text=APPROVED)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out


def test_draft_needs_no_approved_at(tmp_path):
    make_draft(tmp_path)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out


RESULT_ROW = "| local/qwen-7b | **all** | 54 | 43 | {rate} | 0.85{mark} | 0 | |\n"


def results(root, name, rate, passed):
    write(root, f"eval/champion-runbooks/{name}",
          "| config | family | n | pass | rate | bar | refused | failing tasks |\n|---|---|---|---|---|---|---|---|\n"
          + RESULT_ROW.format(rate=rate, mark="" if passed else " \u2717"))


def test_zhen_local_may_draft_but_not_be_approved_below_the_bar(tmp_path):
    local = "authored_by: zhen-local"
    make_draft(tmp_path, text=GOOD_DRAFT)  # GOOD_DRAFT is zhen-local
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out  # Zhen may propose a draft
    make_draft(tmp_path, text=APPROVED.replace("authored_by: claude", local))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1 and "authored-by" in rules(out), out  # no results at all
    results(tmp_path, "RESULTS-2026-10-26.md", "0.796", passed=False)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1 and "authored-by" in rules(out), out


def test_zhen_local_approved_once_latest_results_clear_the_bar(tmp_path):
    make_draft(tmp_path, text=APPROVED.replace("authored_by: claude", "authored_by: zhen-local"))
    results(tmp_path, "RESULTS-2026-10-26.md", "0.796", passed=False)
    results(tmp_path, "RESULTS-2026-11-30.md", "0.870", passed=True)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out
    results(tmp_path, "RESULTS-2026-12-31.md", "0.800", passed=False)  # latest file rules
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1 and "authored-by" in rules(out), out


def test_single_line_shell_needs_no_set_euo(tmp_path):
    text = GOOD_DRAFT.replace("command: |\n      set -euo pipefail\n      echo one\n      echo two\n",
                              'command: "echo one"\n')
    make_draft(tmp_path, text=text)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out


def test_comment_lines_before_set_euo_are_allowed(tmp_path):
    text = GOOD_DRAFT.replace("      set -euo pipefail\n", "      # why\n\n      set -euo pipefail\n")
    make_draft(tmp_path, text=text)
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 0, out


def test_baseline_lets_known_through_and_refuses_new(tmp_path):
    bad = GOOD_LEGACY.replace("risk: low", "risk: spicy")
    write(tmp_path, "runbooks/data/fx.yaml", bad.format(name="fx"))
    base = tmp_path / "runbooks" / ".check-baseline"
    code, out = run(tmp_path, "--write-baseline", str(base), str(tmp_path / "runbooks"))
    assert code == 0, out
    assert base.read_text().count("\n") >= 1
    code, out = run(tmp_path, "--baseline", str(base), str(tmp_path / "runbooks"))
    assert code == 0, out
    # a new problem in the same file is not covered by the old entry
    write(tmp_path, "runbooks/data/fx.yaml",
          bad.replace("action: shell", "action: python").format(name="fx"))
    code, out = run(tmp_path, "--baseline", str(base), str(tmp_path / "runbooks"))
    assert code == 1 and "action" in rules(out), out


def test_baseline_entry_that_no_longer_fails_is_removable(tmp_path):
    bad = GOOD_LEGACY.replace("risk: low", "risk: spicy")
    write(tmp_path, "runbooks/data/fx.yaml", bad.format(name="fx"))
    base = tmp_path / "runbooks" / ".check-baseline"
    run(tmp_path, "--write-baseline", str(base), str(tmp_path / "runbooks"))
    write(tmp_path, "runbooks/data/fx.yaml", GOOD_LEGACY.format(name="fx"))
    code, out = run(tmp_path, "--baseline", str(base), str(tmp_path / "runbooks"))
    assert code == 1, out
    assert "removable" in out, out


def test_write_baseline_refuses_to_grow(tmp_path):
    write(tmp_path, "runbooks/data/fx.yaml", GOOD_LEGACY.replace("risk: low", "risk: spicy").format(name="fx"))
    base = tmp_path / "runbooks" / ".check-baseline"
    run(tmp_path, "--write-baseline", str(base), str(tmp_path / "runbooks"))
    write(tmp_path, "runbooks/data/fy.yaml", GOOD_LEGACY.replace("risk: low", "risk: spicy").format(name="fy"))
    code, out = run(tmp_path, "--write-baseline", str(base), str(tmp_path / "runbooks"))
    assert code == 1 and "grow" in out, out


def test_deleting_a_baseline_line_bites(tmp_path):
    write(tmp_path, "runbooks/data/fx.yaml", GOOD_LEGACY.replace("risk: low", "risk: spicy").format(name="fx"))
    base = tmp_path / "runbooks" / ".check-baseline"
    run(tmp_path, "--write-baseline", str(base), str(tmp_path / "runbooks"))
    lines = [ln for ln in base.read_text().splitlines() if ln and not ln.startswith("#")]
    base.write_text("\n".join(lines[1:]) + "\n")
    code, out = run(tmp_path, "--baseline", str(base), str(tmp_path / "runbooks"))
    assert code == 1, out


def test_single_file_ignores_other_files_baseline_entries(tmp_path):
    write(tmp_path, "runbooks/data/fx.yaml", GOOD_LEGACY.replace("risk: low", "risk: spicy").format(name="fx"))
    write(tmp_path, "runbooks/data/ok.yaml", GOOD_LEGACY.format(name="ok"))
    base = tmp_path / "runbooks" / ".check-baseline"
    run(tmp_path, "--write-baseline", str(base), str(tmp_path / "runbooks"))
    code, out = run(tmp_path, "--baseline", str(base), str(tmp_path / "runbooks/data/ok.yaml"))
    assert code == 0, out


def test_default_baseline_is_root_runbooks_check_baseline(tmp_path):
    write(tmp_path, "runbooks/data/fx.yaml", GOOD_LEGACY.replace("risk: low", "risk: spicy").format(name="fx"))
    run(tmp_path, "--write-baseline", str(tmp_path / "runbooks" / ".check-baseline"), str(tmp_path / "runbooks"))
    code, out = run(tmp_path, str(tmp_path / "runbooks"))
    assert code == 0, out


def test_missing_path_is_usage_error(tmp_path):
    code, out = run(tmp_path, str(tmp_path / "nope"))
    assert code == 2, out


@pytest.mark.skipif(not (REPO / "runbooks" / ".check-baseline").exists(), reason="baseline not written yet")
def test_repo_corpus_passes_with_its_baseline():
    r = subprocess.run([sys.executable, "-B", str(CHECKER), str(REPO / "runbooks")],
                       capture_output=True, text=True, timeout=300, check=False, cwd=REPO,
                       env={**os.environ})
    assert r.returncode == 0, r.stdout + r.stderr


def test_verification_command_is_bash_n_checked(tmp_path):
    # run-runbook.py executes verification: since S-CHAMPION-HARDENING Step 152
    text = GOOD_LEGACY + "verification:\n  - name: after\n    command: \"echo $((\"\n"
    write(tmp_path, "runbooks/data/fx.yaml", text.format(name="fx"))
    code, out = run(tmp_path, "--no-baseline", str(tmp_path / "runbooks"))
    assert code == 1, out
    assert "bash-n" in rules(out) and "verification[0].command" in out, out


# --one: the zhen-eval runbook-draft judge (S-CHAMPION-HARDENING Step 145).
# One file, no baseline, strict rules whether or not the file carries a
# status, and the file must be a draft. A model's draft has no dry-run test
# yet (the judge dry-runs it instead), so dry-run-test is not checked.

def one(root, path):
    return run(root, "--one", str(path))


def test_one_passes_a_good_draft_without_its_test(tmp_path):
    p = make_draft(tmp_path, with_test=False)
    code, out = one(tmp_path, p)
    assert code == 0, out
    assert "1 runbook(s), 0 new finding(s)" in out, out


def test_one_is_strict_without_a_status(tmp_path):
    p = write(tmp_path, "x/fx.yaml", GOOD_LEGACY.format(name="fx"))
    code, out = one(tmp_path, p)
    assert code == 1, out
    assert {"status", "authored-by", "approved-by"} <= rules(out), out


def test_one_refuses_a_non_draft(tmp_path):
    text = GOOD_DRAFT.replace("status: draft", "status: approved").replace('approved_by: ""', "approved_by: stevie")
    text = text.replace("  dry_run_test:", "  approved_at: \"2026-10-27\"\n  dry_run_test:")
    p = make_draft(tmp_path, text=text)
    code, out = one(tmp_path, p)
    assert code == 1, out
    assert "status" in rules(out), out


def test_one_ignores_the_baseline(tmp_path):
    text = GOOD_DRAFT.replace("risk: medium", "risk: spicy").format(name="fx", stem="fx")
    p = write(tmp_path, "runbooks/data/fx.yaml", text)
    (tmp_path / "runbooks" / ".check-baseline").write_text("runbooks/data/fx.yaml|risk|metadata.risk\n")
    code, out = one(tmp_path, p)
    assert code == 1, out
    assert "risk" in rules(out), out


def test_one_keeps_the_name_rule(tmp_path):
    p = write(tmp_path, "x/wanted-name.yaml", GOOD_DRAFT.format(name="other-name", stem="x"))
    code, out = one(tmp_path, p)
    assert code == 1, out
    assert "name-mismatch" in rules(out), out


def test_one_takes_exactly_one_file(tmp_path):
    a = make_draft(tmp_path, name="a-draft")
    b = make_draft(tmp_path, name="b-draft")
    assert run(tmp_path, "--one", str(a), str(b))[0] == 2
    assert run(tmp_path, "--one", str(tmp_path / "runbooks"))[0] == 2
    assert run(tmp_path, "--one", "--write-baseline", str(tmp_path / "bl"), str(a))[0] == 2



@pytest.mark.parametrize(("extra", "where"), [
    ("preconditions:\n  - description: disk is free\n    command: df\n", "preconditions[0]"),
    ("preconditions:\n  check: df\n", "preconditions"),
    ("verification:\n  - name: v\n    cmd: df\n", "verification[0]"),
    ("verification:\n  command: df\n", "verification"),
])
def test_a_check_with_nothing_to_run(tmp_path, extra, where):
    p = write(tmp_path, "runbooks/x/empty-check.yaml", GOOD_LEGACY.format(name="empty-check") + extra)
    r = subprocess.run([sys.executable, str(CHECKER), "--root", str(tmp_path), "--no-baseline", str(p)],
                       capture_output=True, text=True, timeout=60, check=False)
    assert r.returncode == 1 and f"nothing-to-run: {where}:" in r.stdout, r.stdout + r.stderr


def test_a_step_with_nothing_to_run(tmp_path):
    text = GOOD_LEGACY.format(name="empty-step").replace('command: "echo hi"\n    verify: "true"', 'command: ""')
    p = write(tmp_path, "runbooks/x/empty-step.yaml", text)
    r = subprocess.run([sys.executable, str(CHECKER), "--root", str(tmp_path), "--no-baseline", str(p)],
                       capture_output=True, text=True, timeout=60, check=False)
    assert r.returncode == 1 and "nothing-to-run: steps[0]:" in r.stdout, r.stdout + r.stderr


def test_a_push_with_a_directory_is_irreversible_too(tmp_path):
    text = GOOD_DRAFT.format(name="x", stem="x").replace("echo one", 'git -C "${HOME}" push origin main')
    p = write(tmp_path, "runbooks/x/x.yaml", text)
    r = subprocess.run([sys.executable, str(CHECKER), "--one", str(p)],
                       capture_output=True, text=True, timeout=60, check=False)
    assert r.returncode == 1 and "irreversible-manual" in r.stdout, r.stdout + r.stderr
