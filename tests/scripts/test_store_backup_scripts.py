# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The store backups and drills run as root beside directories a container
writes. Whatever a container plants there, no name of it is followed, nothing
of it reaches the log, and what root keeps is in a directory of its own.

Stubs stand in for docker and curl; nothing here reaches a container.
scripts/backup/test-store-backups.sh runs the same scripts on real stores."""

import os
import pathlib
import re
import resource
import stat
import subprocess
import time

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
SCRIPTS = pathlib.Path(os.environ.get("STORE_SCRIPTS_UNDER_TEST", REPO / "scripts/backup"))
SECRET = "root:$y$SECRET"  # nosec B105 - a stand-in, nobody's
SNAP = "20261226121627-18F4CCD8BAF92FB9"

# BACKUP makes the set and runs $PLANT, the container's own doing, with $n the
# set's name. A drill's container answers $GOT rows.
DOCKER_STUB = r"""#!/usr/bin/env bash
set -euo pipefail
echo "$*" >>"$LOG"
case "$1" in
info) ;;
ps) echo 0123456789abcdef ;;
inspect) case "$*" in
	*Config.Image*) echo "$IMAGE" ;;
	*RW*) printf '%s\n' "$DROP" ${RWMOUNT:-} ;;
	*victoria-data*) echo "$DATA" ;;
	*victoria-auth*) echo "$AUTH" ;;
	*) echo "$DROP" ;;
	esac ;;
run) ;;
rm) ;;
logs) echo "$SECRET" ;;
exec)
	q="${*: -1}"
	case "$q" in
	"SELECT 1") echo 1 ;;
	SELECT*) if [[ -n "${STREAM:-}" ]]; then head -c 20000000 /dev/zero | tr "\\0" 7; echo streamed-whole >>"$LOG"; fi; printf '%s\n' "$GOT" ;;
	RESTORE*) printf '%s\n' "${RESTORE:-$(printf 'id\tRESTORED')}" ;;
	BACKUP*)
		n="${q#*File(\'}"; n="${n%\')}"
		mkdir "$DROP/$n"; echo data >"$DROP/$n/part"
		eval "$PLANT"
		printf '%s\n' "${CREATED:-$(printf 'id\tBACKUP_CREATED')}" ;;
	esac ;;
esac
"""

CURL_STUB = r"""#!/usr/bin/env bash
case "$*" in
*snapshot/create*) cat >/dev/null; printf '{"status":"ok","snapshot":"%s"}' "$SNAP" ;;
*snapshot/delete*) cat >/dev/null ;;
*query*) printf '{"data":{"result":[{"value":[0,"%s"]}]}}' "$GOT" ;;
esac
"""


class Rig:
    def __init__(self, tmp):
        self.tmp = tmp
        self.drop, self.sets, self.vm = tmp / "ch", tmp / "ch.sets", tmp / "vm"
        self.data, self.auth, self.prom, self.secret = tmp / "vmdata", tmp / "vmauth", tmp / "prom", tmp / "secret"
        for d in (self.drop, self.sets, self.vm, self.data, self.auth, self.prom, tmp / "bin"):
            d.mkdir(mode=0o700)
        (self.auth / "admin.key").write_text("key\n", encoding="utf-8")
        self.secret.write_text(SECRET + "\n", encoding="utf-8")
        self.secret.chmod(0o600)
        for n, t in (("docker", DOCKER_STUB), ("curl", CURL_STUB)):
            (tmp / "bin" / n).write_text(t, encoding="utf-8")
            (tmp / "bin" / n).chmod(0o755)
        (tmp / "backups.xml").write_text("<x/>", encoding="utf-8")
        uid = str(os.getuid())
        self.env = dict(os.environ, PATH=f"{tmp / 'bin'}:{os.environ['PATH']}", LOG=str(tmp / "docker.log"), SECRET=SECRET, GOT="7", PLANT="",
                        DROP=str(self.drop), DATA=str(self.data), AUTH=str(self.auth), SNAP=SNAP, VICTIM=str(self.secret), IMAGE="clickhouse/clickhouse-server:1",
                        CH_BACKUP_DIR=str(self.drop), CH_SETS_DIR=str(self.sets), CH_UID=uid, CH_DRILL_SCRATCH=str(tmp / "s1"),
                        CH_BACKUPS_XML=str(tmp / "backups.xml"), CH_DRILL_WAIT="1", STORE_METRICS_DIR=str(self.prom),
                        VM_BACKUP_DIR=str(self.vm), VM_UID=uid, VM_DRILL_SCRATCH=str(tmp / "s2"), VM_DRILL_WAIT="1")

    def run(self, script, *args, **env):
        if "backup" in script:
            time.sleep(1.01)  # a set is named by the second
        p = subprocess.run(["bash", str(SCRIPTS / script), *args], capture_output=True, text=True, check=False, timeout=60, env=dict(self.env, **env))
        # Every road, whatever happened: the secret is not shown, not changed.
        assert "SECRET" not in p.stdout + p.stderr, p.stdout + p.stderr
        assert self.secret.read_text(encoding="utf-8") == SECRET + "\n" and stat.S_IMODE(self.secret.stat().st_mode) == 0o600
        return p

    def snapshot(self):
        for t in ("big", "small"):
            d = self.data / "data" / t / "snapshots" / SNAP
            d.mkdir(parents=True)
            (d / "parts.json").write_text(t, encoding="utf-8")
        (self.data / "snapshots" / SNAP / "data").mkdir(parents=True)
        for t in ("big", "small"):
            (self.data / "snapshots" / SNAP / "data" / t).symlink_to(f"../../../data/{t}/snapshots/{SNAP}")


@pytest.fixture
def rig(tmp_path):
    return Rig(tmp_path)


def names(d):
    return sorted(p.name for p in d.iterdir())


def test_clickhouse_backup_and_drill(rig):
    p = rig.run("clickhouse-backup.sh")
    assert p.returncode == 0, p.stderr
    name = (rig.sets / "LATEST").read_text(encoding="utf-8").strip()
    assert names(rig.sets) == ["LATEST", name, f"{name}.SHA256SUMS", f"{name}.meta.env"]
    assert "ROWS=7" in (rig.sets / f"{name}.meta.env").read_text(encoding="utf-8")
    assert names(rig.drop) == []  # ClickHouse's copy is gone, and nothing of root's is there
    assert 'last_success_timestamp_seconds{store="clickhouse"}' in (rig.prom / "store_backup_clickhouse.prom").read_text(encoding="utf-8")
    p = rig.run("clickhouse-drill.sh")
    assert p.returncode == 0, p.stderr
    log = (rig.tmp / "docker.log").read_text(encoding="utf-8")
    assert f"-v {rig.sets}/{name}:/backups/{name}:ro" in log
    # The client reads its password from the container's environment itself.
    assert "exec clickhouse-client --user" in log and "--password" not in log


@pytest.mark.parametrize("plant", ['ln -s "$VICTIM" "$DROP/LATEST"', 'ln -s "$VICTIM" "$DROP/.LATEST.tmp"', 'ln -s "$VICTIM" "$DROP/$n.SHA256SUMS"',
                                   'ln -s "$VICTIM" "$DROP/$n.meta.env"', 'mkfifo "$DROP/$n.meta.env"', 'printf "%s\\n" "$SECRET" >"$DROP/$n.meta.env"'])
def test_what_is_planted_beside_the_set_is_not_looked_at(rig, plant):
    p = rig.run("clickhouse-backup.sh", PLANT=plant)
    assert p.returncode == 0, p.stderr
    p = rig.run("clickhouse-drill.sh")
    assert p.returncode == 0, p.stderr


@pytest.mark.parametrize("plant", ['ln -s "$VICTIM" "$DROP/$n/x"', 'mkfifo "$DROP/$n/x"', 'rm -r "$DROP/$n"; ln -s "$(dirname "$VICTIM")" "$DROP/$n"',
                                   'mkdir "$DROP/$n/$SECRET"$\'\\n\'forged', 'head -c 5000 /dev/zero >"$DROP/$n/x"'])
def test_a_planted_set_is_refused_and_not_kept(rig, plant):
    p = rig.run("clickhouse-backup.sh", PLANT=plant, STORE_SET_MAX_BYTES="4000")
    assert p.returncode == 1
    assert names(rig.sets) == [] and not list(rig.prom.iterdir())


@pytest.mark.parametrize("env", [{"GOT": SECRET}, {"CREATED": SECRET}, {"GOT": "7" * 5000}])
def test_a_containers_answer_is_not_printed(rig, env):
    p = rig.run("clickhouse-backup.sh", **env)
    assert p.returncode != 0 and len(p.stdout + p.stderr) < 1000
    assert rig.run("clickhouse-backup.sh").returncode == 0
    assert rig.run("clickhouse-drill.sh", **env, RESTORE=env.get("CREATED", "")).returncode != 0


def test_an_answer_without_end_is_cut(rig):
    assert rig.run("clickhouse-backup.sh", STREAM="1").returncode != 0
    assert rig.run("clickhouse-backup.sh").returncode == 0
    assert rig.run("clickhouse-drill.sh", STREAM="1").returncode != 0
    assert "streamed-whole" not in (rig.tmp / "docker.log").read_text(encoding="utf-8")


def test_the_drill_never_reads_the_containers_directory(rig):
    """The old hole: LATEST there was a link, and its target was printed."""
    (rig.drop / "LATEST").symlink_to(rig.secret)
    p = rig.run("clickhouse-drill.sh")
    assert p.returncode == 1 and "run clickhouse-backup.sh first" in p.stderr


def old_layout(rig, name, rows=7):
    d = rig.drop / name
    d.mkdir()
    (d / "part").write_text(name, encoding="utf-8")
    with open(rig.drop / f"{name}.SHA256SUMS", "w", encoding="utf-8") as f:
        subprocess.run(["sha256sum", "./part"], cwd=d, stdout=f, check=True)
    (rig.drop / f"{name}.meta.env").write_text(f"NAME={name}\nDB=unheaded_logs\nTABLE=logs\nFROM=1\nCUTOFF=2\nROWS={rows}\nIMAGE=clickhouse/clickhouse-server:1\nBYTES=1\n", encoding="utf-8")


def test_the_old_layout_is_taken_over(rig):
    old = [f"ch-2026122{d}T041500Z" for d in range(1, 6)]
    for n in old:
        old_layout(rig, n)
    (rig.drop / "LATEST").write_text(old[-1] + "\n", encoding="utf-8")
    (rig.drop / old[2] / "part").write_text("damaged", encoding="utf-8")
    (rig.drop / f"{old[3]}.meta.env").unlink()
    (rig.drop / f"{old[3]}.meta.env").symlink_to(rig.secret)
    p = rig.run("clickhouse-backup.sh")
    assert p.returncode == 0, p.stderr
    new = (rig.sets / "LATEST").read_text(encoding="utf-8").strip()
    assert [n for n in names(rig.sets) if re.fullmatch(r"ch-\w+", n)] == [old[0], old[1], old[4], new]
    assert "taken over: 3" in p.stdout and p.stderr.count("is not taken over") == 1
    # Each is restorable from where it is now, and the old copy is still there.
    p = rig.run("clickhouse-drill.sh", old[1])
    assert p.returncode == 0, p.stderr
    assert set(old) < set(names(rig.drop)) and (rig.drop / "LATEST").exists()
    # A second run takes nothing over again. With three kept, the old copies
    # older than those go, whole or not.
    p = rig.run("clickhouse-backup.sh", CH_BACKUP_KEEP="3")
    assert p.returncode == 0 and "taken over: 0" in p.stdout, p.stderr
    kept = [n for n in names(rig.sets) if re.fullmatch(r"ch-\w+", n)]
    assert len(kept) == 3 and kept[0] == old[4]
    assert [n for n in names(rig.drop) if re.fullmatch(r"ch-\w+", n)] == [old[4]]


@pytest.mark.parametrize("script", ["clickhouse-backup.sh", "victoria-backup.sh"])
def test_the_set_is_on_the_disk_before_latest_names_it(rig, script):
    rig.snapshot()
    sets = rig.sets if script.startswith("click") else rig.vm
    (sets / "LATEST").write_text("the one before\n", encoding="utf-8")
    stub = rig.tmp / "bin/sync"
    stub.write_text('#!/bin/sh\n{ echo "sync $*"; cat "$2/LATEST"; ls "$2" "$DROP"; } >"$SYNCED"\n', encoding="utf-8")
    stub.chmod(0o755)
    p = rig.run(script, SYNCED=str(rig.tmp / "synced"))
    assert p.returncode == 0, p.stderr
    name = (sets / "LATEST").read_text(encoding="utf-8").strip()
    seen = (rig.tmp / "synced").read_text(encoding="utf-8").splitlines()
    assert seen[:2] == [f"sync -f {sets}", "the one before"]
    assert {name, f"{name}.SHA256SUMS", f"{name}.meta.env"} <= set(seen)
    if sets == rig.sets:
        assert seen.count(name) == 2  # ClickHouse's own copy is there still
    # A set that did not reach the disk is not named.
    stub.write_text("#!/bin/sh\nexit 1\n", encoding="utf-8")
    assert rig.run(script).returncode != 0
    assert (sets / "LATEST").read_text(encoding="utf-8").strip() == name


def nest(top, depth):
    """depth directories, one in the other: more than a process may open."""
    top.mkdir()
    fd = os.open(top, os.O_RDONLY)
    for _ in range(depth):
        os.mkdir("d", dir_fd=fd)
        nxt = os.open("d", os.O_RDONLY, dir_fd=fd)
        os.close(fd)
        fd = nxt
    os.close(fd)


def test_an_old_set_that_will_not_go_is_a_warning(rig):
    """A container planted it; the backup is complete without its removal."""
    old_layout(rig, "ch-20200101T000000Z")
    nest(rig.drop / "ch-20200102T000000Z", 600)
    soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
    resource.setrlimit(resource.RLIMIT_NOFILE, (256, hard))  # the script inherits it; a unit's is 1024
    try:
        p = rig.run("clickhouse-backup.sh", CH_BACKUP_KEEP="1")
        assert p.returncode == 0, p.stderr
        assert "1 old sets could not be removed" in p.stderr and "backup complete" in p.stdout
        assert (rig.prom / "store_backup_clickhouse.prom").exists()
        assert names(rig.drop) == ["ch-20200102T000000Z"]  # the other one went
    finally:
        resource.setrlimit(resource.RLIMIT_NOFILE, (soft, hard))
        subprocess.run(["rm", "-rf", str(rig.drop / "ch-20200102T000000Z")], check=True)


@pytest.mark.parametrize("script", ["clickhouse-backup.sh", "clickhouse-drill.sh", "victoria-backup.sh", "victoria-drill.sh"])
def test_a_set_directory_a_container_can_write_is_refused(rig, script):
    rig.snapshot()
    assert rig.run("clickhouse-backup.sh").returncode == 0
    assert rig.run("victoria-backup.sh").returncode == 0
    own = rig.sets if script.startswith("click") else rig.vm
    for mount in (own, own.parent, own / "deeper"):
        p = rig.run(script, RWMOUNT=str(mount))
        assert p.returncode == 1 and "can write in" in p.stderr, (mount, p.stderr)
    assert "can write in" not in rig.run(script, RWMOUNT=str(own) + "-other").stderr


def test_the_set_directory_must_be_ones_own(rig):
    rig.sets.chmod(0o750)
    p = rig.run("clickhouse-backup.sh")
    assert p.returncode == 1 and "not this account's alone" in p.stderr


@pytest.mark.parametrize("script,image", [("clickhouse", "evil/image:1"), ("clickhouse", "clickhouse/clickhouse-server-evil:1"), ("victoria", "evil/victoria-metrics")])
def test_a_set_does_not_choose_the_image(rig, script, image):
    rig.snapshot()
    assert rig.run(f"{script}-backup.sh", IMAGE=image).returncode == 0
    p = rig.run(f"{script}-drill.sh")
    assert p.returncode == 1 and "IMAGE_REPO" in p.stderr
    assert "run -d" not in (rig.tmp / "docker.log").read_text(encoding="utf-8")


def test_the_meta_parser_shows_no_line(rig):
    assert rig.run("clickhouse-backup.sh").returncode == 0
    name = (rig.sets / "LATEST").read_text(encoding="utf-8").strip()
    with open(rig.sets / f"{name}.meta.env", "a", encoding="utf-8") as f:
        f.write(SECRET + "\n")
    p = rig.run("clickhouse-drill.sh")
    assert p.returncode == 1 and "line 9 is not KEY=VALUE" in p.stderr


def test_victoria_backup_and_drill(rig):
    rig.snapshot()
    p = rig.run("victoria-backup.sh", IMAGE="victoriametrics/victoria-metrics:v1")
    assert p.returncode == 0, p.stderr
    name = (rig.vm / "LATEST").read_text(encoding="utf-8").strip()
    assert (rig.vm / name / "data/small/parts.json").read_text(encoding="utf-8") == "small"
    p = rig.run("victoria-drill.sh")
    assert p.returncode == 0, p.stderr
    assert not (rig.tmp / "s2").exists()


@pytest.mark.parametrize("plant", ["file", "dir", "key"])
def test_victoria_storage_is_not_followed(rig, plant):
    rig.snapshot()
    small = rig.data / "data/small/snapshots" / SNAP
    if plant == "file":
        (small / "x").symlink_to(rig.secret)
    elif plant == "dir":
        (rig.data / "snapshots" / SNAP / "etc").symlink_to("/etc")
    else:
        (rig.auth / "admin.key").unlink()
        (rig.auth / "admin.key").symlink_to(rig.secret)
    p = rig.run("victoria-backup.sh")
    assert p.returncode == 1
    assert names(rig.vm) == []


@pytest.mark.parametrize("script,store", [("clickhouse-backup.sh", "backup_clickhouse"), ("clickhouse-drill.sh", "drill_clickhouse"),
                                          ("victoria-backup.sh", "backup_victoria"), ("victoria-drill.sh", "drill_victoria")])
def test_the_textfile_is_made_anew(rig, script, store):
    """Other accounts of the host write in that directory too."""
    rig.snapshot()
    assert rig.run("clickhouse-backup.sh").returncode == 0
    assert rig.run("victoria-backup.sh", IMAGE="victoriametrics/victoria-metrics:v1").returncode == 0
    for n in (f"store_{store}.prom", f".store_{store}.prom.tmp"):
        (rig.prom / n).unlink(missing_ok=True)
        (rig.prom / n).symlink_to(rig.secret)
    p = rig.run(script)
    assert p.returncode == 0, p.stderr
    out = rig.prom / f"store_{store}.prom"
    assert not out.is_symlink() and stat.S_IMODE(out.stat().st_mode) == 0o644


def test_frr_configs_replace_what_was_planted(tmp_path):
    etc, victim, bindir = tmp_path / "frr", tmp_path / "victim", tmp_path / "bin"
    etc.mkdir()
    bindir.mkdir()
    victim.write_text("root's own", encoding="utf-8")
    victim.chmod(0o600)
    (bindir / "chown").write_text('#!/bin/sh\necho "$*" >>"$CHOWNS"\n', encoding="utf-8")
    (bindir / "chown").chmod(0o755)
    planted = ("frr.conf", "daemons", "vtysh.conf", "other.conf")
    for n in planted:
        (etc / n).symlink_to(victim)
    env = dict(os.environ, PATH=f"{bindir}:{os.environ['PATH']}", FRR_ETC=str(etc), CHOWNS=str(tmp_path / "chowns"))
    p = subprocess.run(["bash", str(REPO / "scripts/firewall/install-frr.sh"), "--configs-only"], capture_output=True, text=True, check=False, env=env, cwd="/")
    assert p.returncode == 0, p.stderr
    assert victim.read_text(encoding="utf-8") == "root's own" and stat.S_IMODE(victim.stat().st_mode) == 0o600
    for n in planted[:3]:
        assert (etc / n).read_bytes() == (REPO / "routing/frr" / n).read_bytes() and not (etc / n).is_symlink()
        assert stat.S_IMODE((etc / n).stat().st_mode) == 0o640
    # Root takes the directory before it writes, and gives it back last.
    assert (tmp_path / "chowns").read_text(encoding="utf-8").splitlines() == [f"-h root:root {etc}", f"-hR frr:frrvty {etc}"]


@pytest.mark.parametrize("script", ["clickhouse-backup.sh", "victoria-backup.sh"])
def test_retention_that_cannot_list_is_a_failure(rig, script):
    """Sets nobody removes fill the disk, and the run said "sets retained: 0"."""
    rig.snapshot()
    own = rig.sets if script.startswith("click") else rig.vm
    for i in range(12):
        (own / f"stray-{i}").mkdir()
    p = rig.run(script, STORE_SET_MAX_FILES="10")
    assert p.returncode == 1 and "retention cannot list" in p.stderr, p.stdout + p.stderr
    assert (own / "LATEST").exists() and not list(rig.prom.iterdir())


def test_an_old_layout_that_cannot_be_listed_does_not_stop_the_backup(rig):
    """ClickHouse writes there: names it makes must not cost the day's copy."""
    for i in range(12):
        (rig.drop / f"stray-{i}").mkdir()
    p = rig.run("clickhouse-backup.sh", STORE_SET_MAX_FILES="10", CH_BACKUP_KEEP="5")
    assert p.returncode == 0 and "the old layout is not read" in p.stderr, p.stderr
    assert (rig.sets / "LATEST").exists()


def test_a_container_that_cannot_be_inspected_is_not_harmless(rig):
    stub = rig.tmp / "bin/docker"
    text = stub.read_text(encoding="utf-8")
    stub.write_text(text.replace("*RW*)", "*RW*) [[ -z ${GONE:-} ]] || { : >$GONE; exit 1; };"), encoding="utf-8")
    gone = rig.tmp / "gone"
    p = rig.run("clickhouse-backup.sh", GONE=str(gone))
    assert p.returncode == 1 and "cannot see what container" in p.stderr, p.stderr
    # One that ended meanwhile is in no second list.
    gone.unlink()
    stub.write_text(stub.read_text(encoding="utf-8").replace("ps) echo", 'ps) [[ -n ${GONE:-} && -e $GONE ]] || echo'), encoding="utf-8")
    p = rig.run("clickhouse-backup.sh", GONE=str(gone))
    assert p.returncode == 0, p.stderr


def test_a_mount_by_another_name_is_seen(rig):
    (rig.tmp / "alias").symlink_to(rig.sets)
    p = rig.run("clickhouse-backup.sh", RWMOUNT=str(rig.tmp / "alias"))
    assert p.returncode == 1 and "can write in" in p.stderr


@pytest.mark.parametrize("bad", ["a", "b", "comm"])
def test_half_a_list_of_disks_is_no_list(tmp_path, bad):
    """A volume group on two disks, of which one cannot be read: the other
    must not stand for both. Nor may a comparison that failed mean "apart"."""
    lines = {"a": 'disks_of_dev() { if [[ $1 == a ]]; then echo sda; return 1; else echo sdb; fi; }',
             "b": 'disks_of_dev() { if [[ $1 == b ]]; then echo sdb; return 1; else echo sda; fi; }',
             "comm": 'disks_of_dev() { [[ $1 == a ]] && echo sda || echo sdb; }; comm() { return 1; }'}
    code = f'set -euo pipefail; . "{SCRIPTS}/lib-disks.sh"; findmnt() {{ echo "${{@: -1}}"; }}; {lines[bad]}; refuse_shared_disk a b t; echo went on'
    p = subprocess.run(["bash", "-c", code], capture_output=True, text=True, check=False)
    assert p.returncode == 1 and "went on" not in p.stdout, p.stdout + p.stderr
