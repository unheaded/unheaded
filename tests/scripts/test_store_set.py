# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/backup/store-set.py: root's one way into a directory a container
writes. Nothing planted there is followed, printed or waited for."""

import fcntl
import hashlib
import os
import pathlib
import re
import stat
import subprocess
import sys

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
TOOL = REPO / "scripts/backup/store-set.py"
NAME = "ch-20261226T041500Z"
SNAP = "20261226121627-18F4CCD8BAF92FB9"
SECRET = "root:$y$SECRET"  # nosec B105 - a stand-in, nobody's


def tool(*args, stdin=b"", **env):
    return subprocess.run([sys.executable, "-I", str(TOOL), *map(str, args)], input=stdin, capture_output=True, check=False,
                          timeout=20, env=dict(os.environ, **env))


@pytest.fixture
def dirs(tmp_path):
    src, dest, secret = tmp_path / "src", tmp_path / "dest", tmp_path / "secret"
    (src / NAME / "data").mkdir(parents=True)
    dest.mkdir(mode=0o700)
    (src / NAME / "data/part.bin").write_bytes(b"part")
    (src / NAME / ".backup").write_bytes(b"manifest")
    secret.write_text(SECRET, encoding="utf-8")
    return src, dest, secret


def left(dest):
    return sorted(p.name for p in dest.iterdir())


def quiet(proc):
    assert b"SECRET" not in proc.stdout + proc.stderr
    return proc


def test_copy(dirs):
    src, dest, _ = dirs
    p = tool("copy", src, NAME, dest, NAME)
    assert (p.returncode, p.stdout) == (0, b"2 12\n"), p.stderr
    assert (dest / NAME / "data/part.bin").read_bytes() == b"part"
    assert stat.S_IMODE((dest / NAME).stat().st_mode) == 0o550
    assert stat.S_IMODE((dest / NAME / "data/part.bin").stat().st_mode) == 0o440
    check = subprocess.run(["sha256sum", "-c", "--strict", f"../{NAME}.SHA256SUMS"], cwd=dest / NAME, capture_output=True, check=False)
    assert check.returncode == 0, check.stderr
    assert tool("copy", src, NAME, dest, NAME).returncode == 1  # never over a set


@pytest.mark.parametrize("plant", ["link", "dirlink", "pipe", "socketlike", "set"])
def test_copy_follows_nothing(dirs, plant):
    src, dest, secret = dirs
    evil = src / NAME / "data/evil"
    if plant == "link":
        evil.symlink_to(secret)
    elif plant == "dirlink":
        evil.symlink_to(secret.parent)
    elif plant == "pipe":
        os.mkfifo(evil)
    elif plant == "socketlike":
        evil.symlink_to("/dev/zero")
    else:
        (src / "real").mkdir()
        (src / NAME).rename(src / "real/x")
        (src / NAME).symlink_to("real/x")
    p = quiet(tool("copy", src, NAME, dest, NAME))
    assert p.returncode == 1 and p.stderr.startswith(b"[store-set] copy: ")
    assert left(dest) == []


def test_copy_prints_no_name_of_a_containers(dirs):
    src, dest, _ = dirs
    (src / NAME / "SECRET\nforged log line").write_bytes(b"x")
    assert quiet(tool("copy", src, NAME, dest, NAME)).returncode == 1
    assert left(dest) == []


def test_copy_is_bounded(dirs):
    src, dest, _ = dirs
    (src / NAME / "big").write_bytes(b"x" * 5000)
    p = tool("copy", src, NAME, dest, NAME, STORE_SET_MAX_BYTES="4000")
    assert p.returncode == 1 and b"STORE_SET_MAX_BYTES" in p.stderr
    p = tool("--max-files", 3, "copy", src, NAME, dest, NAME)
    assert p.returncode == 1 and b"STORE_SET_MAX_FILES" in p.stderr
    assert left(dest) == []
    # A sparse file counts for what is read, not for what it holds.
    os.truncate(src / NAME / "big", 1 << 40)
    assert tool("copy", src, NAME, dest, NAME, STORE_SET_MAX_BYTES="4000000").returncode == 1


def test_sets_go_only_to_a_directory_of_ones_own(dirs):
    src, dest, _ = dirs
    dest.chmod(0o750)
    p = tool("copy", src, NAME, dest, NAME)
    assert p.returncode == 1 and b"not this account's alone" in p.stderr


def snapshot(src):
    """VictoriaMetrics' layout, as v1's /snapshot/create leaves it."""
    snap = src / "snapshots" / SNAP
    (snap / "data").mkdir(parents=True)
    (snap / "metadata").mkdir()
    (snap / "metadata/m").write_bytes(b"m")
    for t in ("big", "small", "indexdb"):
        d = src / "data" / t / "snapshots" / SNAP / "2026_12"
        d.mkdir(parents=True)
        (d / "parts.json").write_bytes(t.encode())
        (snap / "data" / t).symlink_to(f"../../../data/{t}/snapshots/{SNAP}")
    return snap


def test_snapshot(dirs):
    src, dest, _ = dirs
    snapshot(src)
    p = tool("copy", "--snapshot", SNAP, src, f"snapshots/{SNAP}", dest, "vm-20261226T044500Z")
    assert (p.returncode, p.stdout) == (0, b"4 16\n"), p.stderr
    out = dest / "vm-20261226T044500Z"
    assert (out / "data/small/2026_12/parts.json").read_bytes() == b"small"
    assert not [x for x in out.rglob("*") if x.is_symlink()]


@pytest.mark.parametrize("to", ["/etc", "../../../../secretdir", "../../../data/big/snapshots/" + SNAP, "../../../data/small/snapshots/other"])
def test_snapshot_takes_no_other_link(dirs, to):
    src, dest, secret = dirs
    snap = snapshot(src)
    (secret.parent / "secretdir").mkdir()
    (secret.parent / "secretdir/s").write_text(SECRET, encoding="utf-8")
    (snap / "data/small").unlink()
    (snap / "data/small").symlink_to(to)
    assert quiet(tool("copy", "--snapshot", SNAP, src, f"snapshots/{SNAP}", dest, "vm-20261226T044500Z")).returncode == 1
    assert left(dest) == []


def test_snapshot_joins_tables_once(dirs):
    """The same wording one level down, inside a table: not VictoriaMetrics'."""
    src, dest, _ = dirs
    snapshot(src)
    deep = src / "data/small/x/snapshots" / SNAP
    deep.mkdir(parents=True)
    (deep / "f").write_bytes(b"x")
    (src / "data/small/snapshots" / SNAP / "x").symlink_to(f"../../../../data/small/x/snapshots/{SNAP}")
    assert tool("copy", "--snapshot", SNAP, src, f"snapshots/{SNAP}", dest, "vm-20261226T044500Z").returncode == 1


def test_snapshot_link_to_a_link(dirs):
    """The link says what it should, and what it stands for is a link."""
    src, dest, secret = dirs
    snapshot(src)
    (secret.parent / "secretdir").mkdir()
    real = src / "data/small/snapshots" / SNAP
    real.rename(src / "aside")
    real.symlink_to(secret.parent / "secretdir")
    assert quiet(tool("copy", "--snapshot", SNAP, src, f"snapshots/{SNAP}", dest, "vm-20261226T044500Z")).returncode == 1


def old_layout(src, name=NAME, rows=7):
    lines = []
    for p in sorted(x for x in (src / name).rglob("*") if x.is_file()):
        lines.append(f"{hashlib.sha256(p.read_bytes()).hexdigest()}  ./{p.relative_to(src / name)}\n")
    (src / f"{name}.SHA256SUMS").write_text("".join(lines), encoding="utf-8")
    (src / f"{name}.meta.env").write_text(f"NAME={name}\nROWS={rows}\nIMAGE=clickhouse/clickhouse-server:1\n", encoding="utf-8")


def test_adopt(dirs):
    src, dest, _ = dirs
    old_layout(src)
    p = tool("adopt", src, NAME, dest)
    assert (p.returncode, p.stdout) == (0, b"adopted 2 12\n"), p.stderr
    assert left(dest) == [NAME, f"{NAME}.SHA256SUMS", f"{NAME}.meta.env"]
    assert (dest / f"{NAME}.meta.env").read_bytes() == (src / f"{NAME}.meta.env").read_bytes()
    assert (dest / f"{NAME}.SHA256SUMS").read_bytes().splitlines() == sorted((src / f"{NAME}.SHA256SUMS").read_bytes().splitlines(), key=lambda x: x.split()[1])
    assert (src / NAME).is_dir()  # the way back stays
    assert tool("adopt", src, NAME, dest).stdout == b"there\n"


@pytest.mark.parametrize("how", ["damaged", "extra", "meta link", "sums link", "meta of another", "meta not key=value", "meta huge", "meta hard link", "meta pipe"])
def test_adopt_refuses(dirs, how):
    src, dest, secret = dirs
    old_layout(src)
    meta = src / f"{NAME}.meta.env"
    if how == "damaged":
        (src / NAME / "data/part.bin").write_bytes(b"tarp")
    elif how == "extra":
        (src / NAME / "data/new").write_bytes(b"x")
    elif how == "meta link":
        meta.unlink()
        meta.symlink_to(secret)
    elif how == "sums link":
        (src / f"{NAME}.SHA256SUMS").unlink()
        (src / f"{NAME}.SHA256SUMS").symlink_to(secret)
    elif how == "meta of another":
        meta.write_text("NAME=ch-20200101T000000Z\n", encoding="utf-8")
    elif how == "meta not key=value":
        meta.write_text(f"NAME={NAME}\n{SECRET}\n", encoding="utf-8")
    elif how == "meta huge":
        meta.write_text(f"NAME={NAME}\n" + "A=b\n" * 5000, encoding="utf-8")
    elif how == "meta hard link":
        os.link(meta, src / "second")
    elif how == "meta pipe":
        meta.unlink()
        os.mkfifo(meta)
    assert quiet(tool("adopt", src, NAME, dest)).returncode == 1
    assert left(dest) == []


def test_adopt_takes_only_side_files_of_its_own_account(dirs):
    """A container cannot give a file to root: one it wrote is its own uid's."""
    src, dest, _ = dirs
    old_layout(src)
    code = f"""
import os, runpy, sys
os.geteuid = lambda: {os.geteuid() + 1}
real = os.fstat
sys.argv = ["store-set.py", "adopt", {str(src)!r}, {NAME!r}, {str(dest)!r}]
class St:
    def __init__(self, st): self.st = st
    def __getattr__(self, k): return getattr(self.st, k)
def fstat(fd):
    st = St(real(fd))
    if os.path.realpath(f"/proc/self/fd/{{fd}}") == {str(dest)!r}:
        st.st_uid = os.geteuid()
    return st
os.fstat = fstat
runpy.run_path({str(TOOL)!r}, run_name="__main__")
"""
    p = subprocess.run([sys.executable, "-c", code], capture_output=True, check=False)
    assert p.returncode == 1 and b"not this account's own" in p.stderr, p.stderr


def test_names_and_drop(dirs):
    src, _, secret = dirs
    for n in ("ch-20261225T041500Z", "vm-20261225T041500Z", "ch-SECRET", "ch-20261224T041500Z\n"):
        (src / n).mkdir()
    (src / "ch-20261223T041500Z").symlink_to(secret.parent)
    p = quiet(tool("names", src, "ch"))
    assert p.stdout.decode().split() == [NAME, "ch-20261225T041500Z"]
    old_layout(src)
    (src / "ch-20261225T041500Z.meta.env").symlink_to(secret)
    assert tool("names", "--own", src, "ch").stdout.decode().split() == [NAME]
    p = tool("prune", src, "ch", NAME)
    assert (p.returncode, p.stdout) == (0, b"1\n") and not (src / "ch-20261225T041500Z").exists() and (src / NAME).exists() and secret.exists()
    victim = secret.parent / "victim"
    victim.mkdir()
    (victim / "f").write_bytes(b"x")
    (src / NAME / "data/evil").symlink_to(victim)
    old_layout(src)
    assert tool("drop", src, NAME).returncode == 0
    assert not (src / NAME).exists() and not (src / f"{NAME}.meta.env").exists()
    assert (victim / "f").exists()
    assert tool("drop", src, "ch-20261223T041500Z").returncode == 0  # the link itself
    assert (victim / "f").exists() and secret.exists()
    assert tool("drop", src, "../dest").returncode == 1


def test_put_makes_the_file_anew(dirs):
    src, _, secret = dirs
    (src / "x.prom").symlink_to(secret)
    (src / ".x.prom.tmp").symlink_to(secret)
    assert tool("put", src, "x.prom", "0644", stdin=b"new\n").returncode == 0
    assert (src / "x.prom").read_bytes() == b"new\n" and not (src / "x.prom").is_symlink()
    assert stat.S_IMODE((src / "x.prom").stat().st_mode) == 0o644
    assert secret.read_text(encoding="utf-8") == SECRET
    assert tool("put", src, "../x", "0644", stdin=b"x").returncode == 1
    assert not [n for n in left(src) if re.search(r"^\.x\.prom\.[0-9a-f]{16}\.tmp$", n)]


def test_key(dirs):
    src, _, secret = dirs
    (src / "admin.key").write_text("abc123\n", encoding="utf-8")
    assert tool("key", src, "admin.key").stdout == b"abc123\n"
    (src / "admin.key").unlink()
    (src / "admin.key").symlink_to(secret)
    assert quiet(tool("key", src, "admin.key")).returncode == 1


def test_what_a_killed_run_left_goes(dirs):
    """Each run names its set by the second, so nobody asks for that name again."""
    src, dest, _ = dirs
    dead = "ch-20261220T041500Z"
    (dest / f".partial-{dead}/data").mkdir(parents=True)
    (dest / f".partial-{dead}/data/part.bin").write_bytes(b"x" * 100)
    (dest / f"{dead}.SHA256SUMS").write_bytes(b"")
    (dest / ".partial-notes").mkdir()  # not a set's name: not ours to remove
    p = tool("copy", src, NAME, dest, NAME)
    assert p.returncode == 0, p.stderr
    assert left(dest) == [".partial-notes", NAME, f"{NAME}.SHA256SUMS"]


def test_two_runs_do_not_share_a_directory(dirs):
    src, dest, _ = dirs
    (dest / ".partial-ch-20261220T041500Z").mkdir()
    fd = os.open(dest, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        p = tool("copy", src, NAME, dest, NAME)
        assert p.returncode == 1 and b"another run" in p.stderr
        assert left(dest) == [".partial-ch-20261220T041500Z"]  # the other run's work
    finally:
        os.close(fd)


def test_every_partial_set_goes_first(dirs):
    """Of its own name, which would be refused for ever, and of any other."""
    src, dest, _ = dirs
    for n in (NAME, "ch-20261225T041500Z", "vm-20261224T041500Z"):
        (dest / f".partial-{n}/data").mkdir(parents=True)
        (dest / f".partial-{n}/data/part.bin").write_bytes(b"half")
    (dest / ".partial-notes").mkdir()  # no set's: not this program's to remove
    p = tool("copy", src, NAME, dest, NAME)
    assert p.returncode == 0, p.stderr
    assert left(dest) == [".partial-notes", NAME, f"{NAME}.SHA256SUMS"]


def test_two_runs_do_not_meet(dirs):
    """A run in progress keeps its partial set: the other one is refused."""
    src, dest, _ = dirs
    (dest / f".partial-{NAME}").mkdir()
    fd = os.open(dest, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        p = tool("copy", src, NAME, dest, NAME)
        assert p.returncode == 1 and b"another run" in p.stderr
        assert left(dest) == [f".partial-{NAME}"]
    finally:
        os.close(fd)


def test_an_empty_set_is_refused(dirs):
    src, dest, _ = dirs
    (src / "ch-20261225T041500Z/data").mkdir(parents=True)
    p = tool("copy", src, "ch-20261225T041500Z", dest, "ch-20261225T041500Z")
    assert p.returncode == 1 and b"the set is empty" in p.stderr
    assert left(dest) == []


def test_an_error_of_the_system_names_no_file(dirs):
    """The exception's own text holds the name; the line has the reason alone."""
    p = quiet(tool("names", dirs[0] / "SECRET", "ch"))
    assert (p.returncode, p.stderr) == (1, b"[store-set] names: No such file or directory\n")
