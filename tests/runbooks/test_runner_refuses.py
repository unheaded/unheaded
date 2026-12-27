# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""run-runbook.py must not call done what it did not do, or failed what it did.

Every runbook here is made in a temp dir and touches nothing outside it.
"""
import os
import socket
import subprocess
import threading
import time

import harness
import pytest

HEAD = "metadata: {name: refuses}\n"
STEP = "steps:\n  - {name: a, action: shell, command: 'touch ran'}\n"


def run(tmp_path, text, *args, env=None):
    p = tmp_path / "book.yaml"
    p.write_text(text)
    r = subprocess.run(["python3", "-B", str(harness.RUNNER), *args, str(p)], cwd=tmp_path,
                       capture_output=True, text=True, timeout=60, check=False, env={**os.environ, **(env or {})})
    return r.returncode, r.stdout + r.stderr


@pytest.mark.parametrize(("text", "says"), [
    (HEAD + "preconditions:\n  - {description: disk is free, command: 'false'}\n" + STEP, "preconditions[0]"),
    (HEAD + STEP + "verification:\n  - {name: v, cmd: 'false'}\n", "verification[0]"),
    (HEAD + STEP + "verification: {command: 'false'}\n", "verification: not a list"),
    (HEAD + STEP + "  - {name: b, action: bash, command: 'false'}\n", "steps[1]"),
    (HEAD + STEP + "  - {name: b, action: shell, cmd: 'false'}\n", "steps[1]"),
    (HEAD + STEP + "rollback:\n  - {name: r, cmd: 'touch undone'}\n", "rollback[0]"),
    (HEAD + "steps: []\nrollback:\n  - {name: r, command: 'touch undone'}\n", "steps"),
])
def test_what_would_be_passed_over_is_refused_before_anything_runs(tmp_path, text, says):
    for args in ((), ("--dry-run",)):
        code, out = run(tmp_path, text, *args)
        assert code == 1 and "REFUSED" in out and says in out, out
    assert not (tmp_path / "ran").exists()
    assert not (tmp_path / "undone").exists()


@pytest.mark.parametrize("step", ["1", "-1", "99"])
def test_a_step_that_is_not_there(tmp_path, step):
    code, out = run(tmp_path, HEAD + STEP, f"--step={step}")
    assert code == 2 and "SUCCESS" not in out, out


def test_output_that_is_not_utf8_is_no_failure(tmp_path):
    code, out = run(tmp_path, HEAD + "steps:\n  - {name: a, action: shell, command: \"printf 'x\\\\377y'\"}\n"
                    "rollback:\n  - {name: r, command: 'touch undone'}\n")
    assert code == 0, out
    assert not (tmp_path / "undone").exists()


def test_a_timeout_ends_all_the_step_started_before_the_rollback(tmp_path):
    code, out = run(tmp_path, HEAD + "steps:\n  - name: a\n    action: shell\n    timeout: 1\n"
                    "    command: |\n      (sleep 3; touch late) | cat\n      true\n"
                    "rollback:\n  - {name: r, command: 'touch undone'}\n")
    assert code == 1 and "TIMEOUT" in out, out
    assert (tmp_path / "undone").exists()
    time.sleep(3)
    assert not (tmp_path / "late").exists(), "the step went on after its rollback"


@pytest.mark.parametrize("answer", [
    b"\x00\x00\x06\x04\x00\x00\x00\x00\x00\x00\x05\x00\x00\x40\x00\r\n",  # a gRPC port
    b"HTTP/1.1 201 Created\r\nContent-Length: 2\r\nConnection: close\r\n\r\n[]",
])
def test_a_strange_answer_to_progress_does_not_end_the_run(tmp_path, answer):
    srv = socket.create_server(("127.0.0.1", 0))

    def serve():
        c, _ = srv.accept()
        c.recv(65536)
        c.sendall(answer)
        c.close()

    threading.Thread(target=serve, daemon=True).start()
    try:
        code, out = run(tmp_path, HEAD + STEP, env={
            "RUNBOOK_PROGRESS_WOTAN": f"127.0.0.1:{srv.getsockname()[1]}", "RUNBOOK_REF": "test/refuses",
            "AUTH_KEY_FILE": str(tmp_path / "none.key")})
    finally:
        srv.close()
    assert code == 0 and "[progress] off" in out, out
    assert (tmp_path / "ran").exists()
