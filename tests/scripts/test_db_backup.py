# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/db-backup.sh fails when a step of it failed, and leaves nothing of a
killed run behind. A stub stands in for docker: nothing here reaches the Well.
scripts/well/test-backup-restore.sh runs the same script on a real server."""
import fcntl
import os
import pathlib
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
SCRIPT = pathlib.Path(os.environ.get("DB_BACKUP_UNDER_TEST", REPO / "scripts/db-backup.sh"))

DOCKER = r"""#!/usr/bin/env bash
set -euo pipefail
case "$1" in
info) exit 0 ;;
inspect) echo "$DATA_DIR"; exit 0 ;;
exec) shift ;;
*) exit 9 ;;
esac
[[ "$1" == -i ]] && shift
shift # the container
case "$1 $*" in
pg_isready*) ;;
pg_dumpall*) echo 'CREATE ROLE x;' ;;
pg_dump\ *) echo dump ;;
pg_restore*) cat >/dev/null ;;
psql*"rolname FROM pg_roles"*) echo su ;;
psql*server_version_num*) [[ -z "${NO_VERSION:-}" ]] || exit 1; echo 170002 ;;
psql*"datname FROM pg_database"*) echo app ;;
psql*)
	read -r _
	echo 00000003-0000001B-1
	while read -r line; do
		case "$line" in
		*__end__*) echo 'public.t|3'; echo __end__ ;;
		COMMIT*) exit 0 ;;
		esac
	done ;;
esac
"""


class Rig:
    def __init__(self, tmp):
        self.tmp, self.root, self.prom, self.bin = tmp, tmp / "sets", tmp / "prom", tmp / "bin"
        for d in (self.root, self.prom, self.bin, tmp / "data"):
            d.mkdir()
        self.stub("docker", DOCKER)
        self.env = dict(os.environ, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", WELL_BACKUP_DIR=str(self.root),
                        WELL_METRICS_DIR=str(self.prom), DATA_DIR=str(tmp / "data"), WELL_CONTAINER="nobody", HOME=str(tmp))

    def stub(self, name, text):
        (self.bin / name).write_text(text, encoding="utf-8")
        (self.bin / name).chmod(0o755)

    def run(self, script=SCRIPT, **env):
        return subprocess.run(["bash", str(script)], env=dict(self.env, **env), capture_output=True, text=True, check=False, timeout=60)

    def sets(self):
        return sorted(p.name for p in self.root.glob("*/*") if p.name.startswith("well-"))

    def partials(self):
        return sorted(p.name for p in self.root.glob("*/.partial*"))


@pytest.fixture
def rig(tmp_path):
    return Rig(tmp_path)


def test_a_set(rig):
    p = rig.run()
    assert p.returncode == 0, p.stderr
    assert len(rig.sets()) == 1 and not rig.partials()
    latest = rig.root / (rig.root / "LATEST").read_text(encoding="utf-8").strip()
    assert (latest / "cluster.env").read_text(encoding="utf-8") == "superuser=su\nserver_version=170002\n"
    assert "app\tpublic.t\t3" in (latest / "rowcounts.tsv").read_text(encoding="utf-8")
    assert (rig.prom / "well_backup.prom").exists()


def test_a_version_that_cannot_be_read_fails(rig):
    """restore-drill.sh picks its server by it: an empty one is found at the restore."""
    p = rig.run(NO_VERSION="1")
    assert p.returncode == 1 and "version" in p.stderr
    assert not rig.sets() and not (rig.root / "LATEST").exists()


@pytest.mark.parametrize("cmd,arg", [("chmod", ".LATEST.tmp"), ("chmod", ".well_backup.prom."), ("find", "well-[0-9]")])
def test_a_late_step_that_fails_is_red(rig, cmd, arg):
    """LATEST left as it was, a metric not written, retention that did not run."""
    real = subprocess.run(["sh", "-c", f"command -v {cmd}"], capture_output=True, text=True, check=True).stdout.strip()
    rig.stub(cmd, f'#!/bin/bash\ncase "$*" in *partial*) ;; *"{arg}"*) exit 1 ;; esac\nexec {real} "$@"\n')
    p = rig.run()
    assert p.returncode != 0 and "backup complete" not in p.stdout, p.stdout


def test_what_a_killed_run_left_goes(rig):
    dead = rig.root / "2026-12-01/.partial-well-034500Z"
    other = rig.root / "2026-12-01/.partial-notes"
    dead.mkdir(parents=True)
    other.mkdir()
    (dead / "app.dump").write_text("x", encoding="utf-8")
    p = rig.run()
    assert p.returncode == 0 and "killed run" in p.stdout, p.stderr
    assert rig.partials() == [".partial-notes"]


def test_two_runs_do_not_share_a_root(rig):
    (rig.root / "2026-12-01/.partial-well-034500Z").mkdir(parents=True)
    fd = os.open(rig.root, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        p = rig.run()
    finally:
        os.close(fd)
    assert p.returncode == 1 and "another backup" in p.stderr
    assert rig.partials() == [".partial-well-034500Z"]


def test_half_a_list_of_disks_is_no_list(rig):
    """The data on a volume of two disks, of which one cannot be read."""
    sys_dev = rig.tmp / "sysdev"
    (sys_dev / "1:1/slaves").mkdir(parents=True)
    for n, d in (("a", "disk-a"), ("b", "disk-b")):
        (rig.tmp / d).mkdir()
        (rig.tmp / d / "dev").write_text(("2:1" if n == "a" else "9:9") + "\n", encoding="utf-8")
        (sys_dev / "1:1/slaves" / n).symlink_to(rig.tmp / d)
    for d in ("2:1", "3:1"):
        (sys_dev / d).mkdir()
    rig.stub("findmnt", '#!/bin/sh\ncase "$*" in *data) echo 1:1 ;; *) echo 3:1 ;; esac\n')
    copy = rig.tmp / "scripts/db-backup.sh"
    copy.parent.mkdir()
    copy.write_text(SCRIPT.read_text(encoding="utf-8").replace("/sys/dev/block", str(sys_dev)), encoding="utf-8")
    root = rig.tmp.parent / (rig.tmp.name + "-sets")
    root.mkdir()
    p = rig.run(copy, WELL_BACKUP_OTHER_DISK="1", WELL_BACKUP_DIR=str(root))
    assert p.returncode == 1 and "cannot tell which disk" in p.stderr, p.stdout + p.stderr
