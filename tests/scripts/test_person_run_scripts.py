# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""Scripts a person starts by hand: scripts/vault-to-runway.py deletes
models and scripts/session-to-runbook.py writes commands someone may run."""
import os
import pathlib
import subprocess
import sys

import yaml

REPO = pathlib.Path(__file__).resolve().parents[2]


def runway(tmp_path, *args):
    env = {**os.environ, "VAULT_PATH": str(tmp_path / "vault"), "RUNWAY_PATH": str(tmp_path / "runway")}
    return subprocess.run([sys.executable, str(REPO / "scripts/vault-to-runway.py"), *args], env=env,
                          capture_output=True, text=True, timeout=60, check=False)


def model(tmp_path, where, name, size=10):
    d = tmp_path / where / name
    d.mkdir(parents=True)
    (d / "m.gguf").write_bytes(b"x" * size)
    return d


def test_a_purge_keeps_what_the_vault_does_not_hold(tmp_path):
    only_here = model(tmp_path, "runway", "only-here")
    half = model(tmp_path, "runway", "half")
    model(tmp_path, "vault", "half", 5)
    both = model(tmp_path, "runway", "both")
    model(tmp_path, "vault", "both")
    r = runway(tmp_path, "--purge-only", "--threshold", "0")
    assert only_here.exists() and half.exists() and not both.exists(), r.stdout
    assert r.returncode == 1, r.stdout  # still over the threshold


def test_a_transfer_that_did_not_happen_is_no_success(tmp_path):
    assert runway(tmp_path, "gone").returncode == 1
    r = runway(tmp_path, "../elsewhere")
    assert r.returncode == 1 and "is a path" in r.stdout, r.stdout


def test_a_session_becomes_a_draft_and_replaces_nothing(tmp_path):
    out = tmp_path / "x.yaml"
    cmd = [sys.executable, str(REPO / "scripts/session-to-runbook.py"), "--name", "x", "--output", str(out)]
    text = "$ docker run \\\n    --rm \\\n    image\nsome prose\n$ touch ran\n"
    r = subprocess.run(cmd, input=text, capture_output=True, text=True, timeout=60, check=False)
    assert r.returncode == 0, r.stderr
    book = yaml.safe_load(out.read_text())
    assert [s["command"] for s in book["steps"]] == ["docker run --rm image", "touch ran"]
    run = subprocess.run([sys.executable, str(REPO / "scripts/run-runbook.py"), str(out)], cwd=tmp_path,
                         capture_output=True, text=True, timeout=60, check=False)
    assert run.returncode == 1 and "DRAFT" in run.stdout, run.stdout
    assert not (tmp_path / "ran").exists()

    out.write_text("a person's runbook\n")
    r = subprocess.run(cmd, input=text, capture_output=True, text=True, timeout=60, check=False)
    assert r.returncode == 1 and out.read_text() == "a person's runbook\n", r.stderr


def test_a_flood_that_sent_nothing_ends_and_says_so():
    # 2001:db8::/32 is for documentation: no host has it, so the bind fails.
    r = subprocess.run([sys.executable, str(REPO / "scripts/stress-cannon.py"), "--src-ip", "2001:db8::1",
                        "--dst-ip", "2001:db8::2"], capture_output=True, text=True, timeout=20, check=False)
    assert r.returncode == 1 and "not one packet" in r.stderr, r.stderr
