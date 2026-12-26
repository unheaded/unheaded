# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""What run-runbook.py's own exit code says about a step that failed.

A check that could not see (exit 2 by the repository's convention) is not a
check that found something (1): the IOC audit's unit tries the first again and
must fail at once on the second. Runs without pytest too: python3 <this file>.
"""

import pathlib
import re
import subprocess
import tempfile

REPO = pathlib.Path(__file__).resolve().parents[2]
RUNNER = REPO / "scripts" / "run-runbook.py"
SCHEDULE = REPO / "scripts" / "monitoring" / "platform-schedule.sh"
UNIT = REPO / "deploy" / "systemd" / "unheaded-ioc-audit.service"


def _book(d, command, verify=""):
    p = pathlib.Path(d) / "book.yaml"
    p.write_text("metadata: {name: exit-codes, status: approved}\nsteps:\n"
                 f"  - {{name: audit, action: shell, command: '{command}', verify: '{verify}'}}\n")
    return p


def test_exit_codes():
    with tempfile.TemporaryDirectory() as d:
        for command, verify, want in (("exit 0", "", 0), ("exit 1", "", 1), ("exit 7", "", 1), ("exit 2", "", 3),
                                      ("exit 0", "exit 2", 1)):
            r = subprocess.run(["python3", "-B", str(RUNNER), str(_book(d, command, verify))],
                               capture_output=True, text=True, timeout=60, check=False)
            assert r.returncode == want, (command, verify, r.returncode, r.stdout[-300:])


def test_the_schedule_passes_it_on():
    with tempfile.TemporaryDirectory() as d:
        for command, want in (("exit 1", 1), ("exit 2", 3)):
            r = subprocess.run(["bash", str(SCHEDULE), "ioc-audit", str(_book(d, command)), d],
                               capture_output=True, text=True, timeout=60, check=False,
                               env={"PATH": "/usr/bin:/bin", "PLATFORM_SCHEDULE_RUNNER": str(RUNNER)})
            assert r.returncode == want, (command, r.returncode, r.stderr[-300:])


def test_only_a_blind_audit_is_tried_again():
    unit = UNIT.read_text()
    assert re.search(r"^Restart=on-failure$", unit, re.MULTILINE)
    stop = re.search(r"^RestartPreventExitStatus=(.*)$", unit, re.MULTILINE)
    assert stop, "a found indicator must fail the unit at once"
    codes = stop.group(1).split()
    assert "1" in codes and "2" in codes, codes  # found something; could not start at all
    assert "3" not in codes, codes  # blind


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("[PASS]", name)
