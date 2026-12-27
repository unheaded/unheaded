# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The Well's tools under scripts/well: a step that failed is not a result, and
nothing is touched that the script did not make. Stubs stand in for docker and
sftp; nothing here reaches a database or another host."""
import hashlib
import os
import pathlib
import shutil
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
WELL = pathlib.Path(os.environ.get("WELL_SCRIPTS_UNDER_TEST", REPO / "scripts/well"))


@pytest.fixture
def rig(tmp_path):
    return Rig(tmp_path)


class Rig:
    def __init__(self, tmp):
        self.tmp, self.bin, self.log = tmp, tmp / "bin", tmp / "log"
        self.bin.mkdir()
        self.log.touch()
        for name in ("docker", "sftp", "ssh", "sudo", "systemctl"):
            self.stub(name, "exit 97")

    def stub(self, name, body):
        (self.bin / name).write_text(f'#!/bin/bash\necho "{name} $*" >>"$LOG"\n{body}\n')
        (self.bin / name).chmod(0o755)

    def run(self, name, *args, script=None, **env):
        full = {"PATH": f"{self.bin}:/usr/bin:/bin", "HOME": str(self.tmp), "TMPDIR": str(self.tmp), "LOG": str(self.log), "T": str(self.tmp)}
        full.update(env)
        return subprocess.run(["bash", str(script or WELL / name), *args], env=full, capture_output=True, text=True, timeout=60, stdin=subprocess.DEVNULL, check=False)

    def logged(self):
        return self.log.read_text()

    def set(self, root, name="2026-12-20/well-033000Z", counts="unheaded_app\tpublic.t\t3\n"):
        """A backup set as db-backup.sh leaves it."""
        path = root / name
        path.mkdir(parents=True)
        files = {
            "cluster.env": "superuser=unheaded\n",
            "globals.sql": "CREATE ROLE unheaded;\nCREATE ROLE old_role;\n",
            "rowcounts.tsv": "db\ttable\trows\n" + counts,
            "unheaded_app.dump": "dump",
        }
        for file, text in files.items():
            (path / file).write_text(text)
        (path / "SHA256SUMS").write_text("".join(f"{hashlib.sha256(t.encode()).hexdigest()}  {f}\n" for f, t in files.items()))
        return path


# --- index-drops -------------------------------------------------------------

DROPS = "index-drops-after-2026-11-15.sh"
STATS = """case "$*" in
"info"*) exit 0 ;;
*stats_reset*) echo 1000 ;;
*pg_get_indexdef*) %s ;;
*) exit 9 ;;
esac"""


def test_a_failed_candidates_query_is_not_an_empty_list(rig):
    rig.stub("docker", STATS % "exit 1")
    p = rig.run(DROPS)
    assert p.returncode == 1 and "(none)" not in p.stdout and "Nothing was dropped" not in p.stdout, p.stdout
    assert "candidates query failed" in p.stderr


def test_candidates_are_counted_and_none_is_said(rig):
    rig.stub("docker", STATS % r"printf 'public\tt\tidx_a\t8 kB\tCREATE INDEX idx_a ON t (a)\npublic\tt\tidx_b\t8 kB\tCREATE INDEX idx_b ON t (b)\n'")
    p = rig.run(DROPS, WELL_INDEX_DBS="unheaded_app")
    assert p.returncode == 0 and p.stdout.count("DROP INDEX CONCURRENTLY IF EXISTS public.idx_") == 2, p.stdout + p.stderr
    assert "-- 2 candidate(s)" in p.stdout
    rig.stub("docker", STATS % "exit 0")
    p = rig.run(DROPS, WELL_INDEX_DBS="unheaded_app")
    assert p.returncode == 0 and "-- (none)" in p.stdout and "-- 0 candidate(s)" in p.stdout


# --- restore-drill -----------------------------------------------------------

DRILL = """case "$1" in
info) exit 0 ;;
container) [[ " $HERE " == *" $3 "* ]] ;;
run) exit 0 ;;
stop) exit 0 ;;
exec)
	case "$*" in
	*pg_isready*) n=$(($(cat "$T/tries" 2>/dev/null || echo 0) + 1)); echo $n >"$T/tries"; ((n > ${NOT_READY:-0})) ;;
	*relkind*) printf '%b' "${ROWS-public.t\\t3\\n}" ;;
	*) cat >/dev/null ;;
	esac ;;
*) exit 9 ;;
esac"""


def test_the_drill_leaves_a_container_that_was_there(rig):
    rig.stub("docker", DRILL)
    p = rig.run("restore-drill.sh", "--image", "x", str(rig.set(rig.tmp / "b")), WELL_DRILL_NAME="unheaded-postgres", HERE="unheaded-postgres")
    assert p.returncode == 2 and "already exists" in p.stderr
    assert "docker stop" not in rig.logged() and "docker run" not in rig.logged(), rig.logged()


def test_the_drill_passes_and_stops_its_own(rig):
    rig.stub("docker", DRILL)
    p = rig.run("restore-drill.sh", "--image", "x", str(rig.set(rig.tmp / "b")), WELL_DRILL_NAME="mine")
    assert p.returncode == 0 and "1 tables, 3 rows match" in p.stdout, p.stdout + p.stderr
    assert "docker stop mine" in rig.logged()


def test_a_drill_that_compared_no_table_fails(rig):
    rig.stub("docker", DRILL)
    p = rig.run("restore-drill.sh", "--image", "x", str(rig.set(rig.tmp / "b", counts="")), ROWS="")
    assert p.returncode == 1 and "PASS" not in p.stdout and "no table" in p.stderr, p.stdout


def test_the_drill_waits_longer_than_a_minute_and_as_long_as_told(rig):
    rig.stub("docker", DRILL)
    rig.stub("sleep", "exit 0")
    path = str(rig.set(rig.tmp / "b"))
    p = rig.run("restore-drill.sh", "--image", "x", path, NOT_READY="100")
    assert p.returncode == 0, p.stderr
    (rig.tmp / "tries").unlink()
    p = rig.run("restore-drill.sh", "--image", "x", path, NOT_READY="100", WELL_DRILL_READY_SECS="20")
    assert p.returncode == 1 and "did not become ready in 20s" in p.stderr
    p = rig.run("restore-drill.sh", "--image", "x", path, WELL_DRILL_READY_SECS="soon")
    assert p.returncode == 2


# --- make-tls ----------------------------------------------------------------


def repo_copy(rig):
    script = rig.tmp / "repo/scripts/well/make-tls.sh"
    script.parent.mkdir(parents=True)
    shutil.copy(WELL / "make-tls.sh", script)
    return script


def test_make_tls_makes_nothing_inside_the_repo(rig):
    script = repo_copy(rig)
    p = rig.run("make-tls.sh", str(rig.tmp / "repo/tls/new"), script=script)
    assert p.returncode == 1 and "inside the repo" in p.stderr
    assert not (rig.tmp / "repo/tls").exists()


def test_make_tls_sees_through_a_link_into_the_repo(rig):
    script = repo_copy(rig)
    (rig.tmp / "repo/db").mkdir()
    (rig.tmp / "outside").symlink_to(rig.tmp / "repo/db")
    p = rig.run("make-tls.sh", str(rig.tmp / "outside"), script=script)
    assert p.returncode == 1 and "inside the repo" in p.stderr
    assert not list((rig.tmp / "repo/db").iterdir())


def test_make_tls_makes_and_renews_outside_it(rig):
    script = repo_copy(rig)
    where = rig.tmp / "repo-tls"  # a sibling whose name starts the same
    p = rig.run("make-tls.sh", str(where), script=script)
    assert p.returncode == 0, p.stderr
    first = (where / "server.crt").read_bytes()
    p = rig.run("make-tls.sh", str(where), "--renew", script=script)
    assert p.returncode == 0 and "not P-384" not in p.stderr, p.stderr
    assert (where / "server.crt").read_bytes() != first
    # An older CA, on another curve, is told of.
    subprocess.run(
        ["openssl", "req", "-new", "-x509", "-nodes", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-days", "2", "-subj", "/CN=old",
         "-keyout", str(where / "ca.key"), "-out", str(where / "ca.crt")], check=True, capture_output=True)
    p = rig.run("make-tls.sh", str(where), "--renew", script=script)
    assert p.returncode == 0 and "not P-384" in p.stderr, p.stderr


# --- offsite-copy ------------------------------------------------------------


def test_latest_on_east_names_the_set_that_was_copied(rig):
    # A backup ends while the copy runs, and rewrites LATEST.
    root = rig.tmp / "b"
    rig.set(root)
    (root / "LATEST").write_text("2026-12-20/well-033000Z\n")
    rig.stub("sftp", """while read -r verb a b; do
	[[ "$verb" == put && "$a" == -r ]] && echo 2026-12-21/well-033000Z >"$T/b/LATEST"
	[[ "$verb" == put && "$b" == /sets/LATEST ]] && { cp "$a" "$T/east-latest"; stat -c %a "$a" >"$T/mode"; }
done
exit 0""")
    p = rig.run("offsite-copy.sh", WELL_BACKUP_DIR=str(root), WELL_OFFSITE_DEST="u@east.invalid", WELL_OFFSITE_KEYDIR=str(rig.tmp))
    assert p.returncode == 0, p.stderr
    assert (rig.tmp / "east-latest").read_text() == "2026-12-20/well-033000Z\n"
    assert (rig.tmp / "mode").read_text().strip() == "644"
    assert (root / "OFFSITE").read_text().startswith("set=2026-12-20/well-033000Z\n")
    assert not list(rig.tmp.glob("tmp.*")), "the temporary LATEST stays behind"


# --- batch-rollback ----------------------------------------------------------


def test_the_rollback_says_which_batch_file_it_cannot_read(rig):
    rig.stub("docker", 'case "$1" in info) exit 0 ;; *) exit 9 ;; esac')
    pre, migrations = rig.tmp / "pre", rig.tmp / "migrations"
    rig.set(pre)
    migrations.mkdir()
    (migrations / "090_there.sql").write_text("CREATE ROLE new_role;\n")
    (pre / "pending.tsv").write_text("unheaded_app\t090_there.sql\nunheaded_app\t091_gone.sql\n")
    p = rig.run("batch-rollback.sh", str(pre), WELL_MIGRATIONS_DIR=str(migrations))
    assert p.returncode == 0 and "roles to drop: new_role" in p.stdout, p.stdout + p.stderr
    assert "091_gone.sql is not in" in p.stderr and "090_there.sql is not in" not in p.stderr
