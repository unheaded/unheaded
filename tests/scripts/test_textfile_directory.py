# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""huginn's textfile directory is sticky, no document takes the bit away
again, and textfile-owners.sh finds the files whose writer it would stop."""
import pathlib
import re
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
DIR = "/var/lib/unheaded/textfile"
OWNERS = REPO / "scripts/monitoring/textfile-owners.sh"
READERS = {"unheaded-alert-mailer"}


def test_the_directory_is_sticky_and_keeps_its_group_bits():
    lines = [ln.split() for ln in (REPO / "deploy/tmpfiles.d/unheaded-textfile.conf").read_text().splitlines() if not ln.startswith("#")]
    # 1755 would cut the ACL's mask; without ":" east's group would be lost.
    assert lines == [["d", DIR, "1775", ":root", ":root", "-"]]


def test_no_unit_or_page_makes_it_without_the_bit():
    found = []
    for f in [*(REPO / "deploy").rglob("*"), *(REPO / "wiki").glob("*.md"), *(REPO / "scripts").rglob("*.sh")]:
        if f.is_file():
            for ln in f.read_text(errors="replace").splitlines():
                m = re.search(r"install -d\b[^`]*" + DIR + r"(?![\w/])", ln)
                if m and "-m 1775" not in m[0]:
                    found.append(f"{f.relative_to(REPO)}: {ln.strip()}")
    assert not found


def owners(tmp_path, *files):
    """The script over a directory that holds files (name, type, uid, user)."""
    (tmp_path / "bin").mkdir()
    (tmp_path / "list").write_bytes(b"".join("\t".join(map(str, f)).encode() + b"\0" for f in files))
    (tmp_path / "bin/find").write_text(f"#!/bin/bash\ncat {tmp_path}/list\n")
    (tmp_path / "bin/find").chmod(0o755)
    return subprocess.run([OWNERS, str(tmp_path)], capture_output=True, text=True, check=False, timeout=30,
                          env={"PATH": f"{tmp_path}/bin:/usr/bin:/bin"})


GOOD = [("host_state.prom", "f", 0, "root"), ("warden.prom", "f", 16766, "unheaded-warden"), ("user_units_1000.prom", "f", 1000, "someone"),
        ("git_mirror.prom", "f", 1000, "someone"), ("module_zhen.prom", "f", 16700, "unheaded-modules"), (".host_state.R9", "f", 0, "root")]


def test_every_file_its_writers(tmp_path):
    p = owners(tmp_path, *GOOD)
    assert p.returncode == 0 and "ok: 5 files" in p.stdout, p.stdout + p.stderr


@pytest.mark.parametrize("bad", [
    ("osv_poller.prom", "f", 0, "root"), ("planned_stop.prom", "f", 16766, "unheaded-warden"), ("user_units_1000.prom", "f", 0, "root"),
    ("git_mirror.prom", "f", 0, "root"), ("git_mirror.prom", "f", 16794, "unheaded-osv-poller"), ("new.prom", "f", 0, "root"),
    ("ci_status.prom", "l", 16700, "unheaded-ci-status")])
def test_a_file_that_is_not_its_writers_is_named(tmp_path, bad):
    p = owners(tmp_path, *GOOD, bad)
    assert p.returncode == 1 and p.stdout.count(f"{bad[0]}: ") == 1 and "ok:" not in p.stdout, p.stdout + p.stderr


def test_every_account_of_a_unit_that_writes_there_is_known():
    script, seen = OWNERS.read_text(), 0
    for unit in (REPO / "deploy/systemd").glob("*.service"):
        text = unit.read_text()
        user = re.search(r"^User=(\S+)$", text, re.MULTILINE)
        if DIR in text and user and user[1] not in READERS:
            seen += 1
            assert f"echo {user[1]} ;;" in script, unit.name
    assert seen >= 13
