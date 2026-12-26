# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/backup/clickhouse-backup.sh runs as root in a directory that is
ClickHouse's own and mounted in its container: no name in it is followed.

A stub stands in for docker; nothing here reaches a container."""

import os
import pathlib
import stat
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
SCRIPT = REPO / "scripts/backup/clickhouse-backup.sh"

# BACKUP makes the set, and plants what $PLANT says under the names root is
# about to write.
DOCKER_STUB = """#!/usr/bin/env bash
set -euo pipefail
case "$1" in
info) ;;
inspect) case "$*" in *Config.Image*) echo image ;; *) echo "$SETS" ;; esac ;;
exec)
	q="${*: -1}"
	case "$q" in
	SELECT*) echo 7 ;;
	BACKUP*)
		n="${q#*File(\\'}"; n="${n%\\')}"
		mkdir "$SETS/$n"; echo data >"$SETS/$n/part"
		[[ -z "$PLANT" ]] || ln -s "$VICTIM" "$SETS/${PLANT/NAME/$n}"
		printf 'id\\tBACKUP_CREATED\\n' ;;
	esac ;;
esac
"""


def backup(tmp_path, plant):
    sets, victim, bindir = tmp_path / "sets", tmp_path / "victim", tmp_path / "bin"
    sets.mkdir()
    bindir.mkdir()
    victim.write_text("root's own", encoding="utf-8")
    victim.chmod(0o600)
    docker = bindir / "docker"
    docker.write_text(DOCKER_STUB, encoding="utf-8")
    docker.chmod(0o755)
    env = dict(os.environ, PATH=f"{bindir}:{os.environ['PATH']}", CH_BACKUP_DIR=str(sets), SETS=str(sets), VICTIM=str(victim), PLANT=plant)
    env.pop("STORE_METRICS_DIR", None)
    proc = subprocess.run(["bash", str(SCRIPT)], capture_output=True, text=True, check=False, env=env)
    return proc, sets, victim


def test_a_set_and_its_side_files(tmp_path):
    proc, sets, _ = backup(tmp_path, "")
    assert proc.returncode == 0, proc.stderr
    name = (sets / "LATEST").read_text(encoding="utf-8").strip()
    assert (sets / name / "part").is_file()
    assert stat.S_IMODE((sets / "LATEST").stat().st_mode) == 0o644
    assert stat.S_IMODE((sets / f"{name}.meta.env").stat().st_mode) == 0o600
    assert "ROWS=7" in (sets / f"{name}.meta.env").read_text(encoding="utf-8")


@pytest.mark.parametrize("plant", [".LATEST.tmp", "NAME.SHA256SUMS", "NAME.meta.env"])
def test_a_planted_link_is_not_followed(tmp_path, plant):
    _, _, victim = backup(tmp_path, plant)
    assert victim.read_text(encoding="utf-8") == "root's own"
    assert stat.S_IMODE(victim.stat().st_mode) == 0o600
