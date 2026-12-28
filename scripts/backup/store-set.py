#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""store-set.py: the one place where the store backups touch what a container
can write (clickhouse-backup.sh, victoria-backup.sh, the drills).

The scripts run as root. A store's container owns its data directory, and
ClickHouse's owns the directory it writes sets into, so every name in there
may be a link, a pipe, or a file swapped between two looks. This program walks
such a directory by descriptor and never follows a name: each component is
opened relative to its parent with O_NOFOLLOW and looked at again once open.
What it finds is data. It is copied with a bound on bytes and files, hashed as
it is copied, and never printed: the answers are counts, sizes, names this
program has checked against a fixed shape, and reasons from this file.

    copy   SRC REL DEST NAME   copy SRC/REL to DEST/NAME, with DEST/NAME.SHA256SUMS
                               (--snapshot S: SRC is VictoriaMetrics' storage and
                               REL its snapshot S; see Snapshot below)
    adopt  SRC NAME DEST       copy an old-layout set (SRC/NAME with its side
                               files beside it) to DEST, if it is whole
    names  SRC PREFIX          the sets in SRC, newest first (--own: only those
                               whose side files are this account's)
    drop   SRC NAME            remove SRC/NAME and its side files
    prune  SRC PREFIX BEFORE   drop every set in SRC older than BEFORE
    put    DIR NAME MODE       stdin to DIR/NAME, made anew and renamed in
    key    DIR NAME            a secret of one line, checked, for a pipe

Exit 0: done. 1: refused, with one line on stderr. 2: usage.
"""

import argparse
import fcntl
import hashlib
import os
import re
import secrets
import shutil
import stat
import sys
import time

SET_NAME = re.compile(r"(ch|vm)-[0-9]{8}T[0-9]{6}Z\Z", re.ASCII)
META_LINE = re.compile(r"[A-Z]+=[A-Za-z0-9_:./@-]*\Z", re.ASCII)
SUM_LINE = re.compile(r"([0-9a-f]{64})  \./([!-\[\]-~]+)\Z", re.ASCII)
# A file's name goes into SHA256SUMS: printable ASCII, no space, and no
# backslash, which sha256sum escapes.
FILE_NAME = re.compile(r"[!-\[\]-~]{1,255}\Z", re.ASCII)
SNAPSHOT = re.compile(r"[A-Za-z0-9_-]{1,64}\Z", re.ASCII)
SIDE = (".SHA256SUMS", ".meta.env")
PARTIAL = ".partial-"
MAX_DEPTH = 32
MAX_META = 4096
MAX_SUMS = 64 << 20
CHUNK = 1 << 20
DIR_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
FILE_FLAGS = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC


class Refused(Exception):
    """A reason written in this file; never text a container chose."""


def open_root(path):
    """A directory the operator names. Its own path is root's to choose."""
    return os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC)


def open_dest(path):
    """Where sets are kept: this account's alone, so no name in it is
    anyone else's doing."""
    fd = open_root(path)
    st = os.fstat(fd)
    if st.st_uid != os.geteuid() or st.st_mode & 0o077:
        raise Refused("the set directory is not this account's alone (install -d -m 0700)")
    return fd


def open_beneath(root, rel):
    """The directory rel under root, each step through a descriptor."""
    fd = os.dup(root)
    try:
        for part in [p for p in rel.split("/") if p not in ("", ".")]:
            if part == "..":
                raise Refused("a path that climbs")
            try:
                nxt = os.open(part, DIR_FLAGS, dir_fd=fd)
            except OSError:
                raise Refused("a directory is missing, or is a link") from None
            os.close(fd)
            fd = nxt
        return fd
    except BaseException:
        os.close(fd)
        raise


def open_file(name, dir_fd):
    """A regular file, by the name in dir_fd. A pipe or a device is refused
    before it is opened, and what was opened is looked at again."""
    try:
        if not stat.S_ISREG(os.stat(name, dir_fd=dir_fd, follow_symlinks=False).st_mode):
            raise Refused("a file is a link, a pipe or a device")
        fd = os.open(name, FILE_FLAGS, dir_fd=dir_fd)
    except OSError:
        raise Refused("a file is missing, is a link, or changed while it was read") from None
    if not stat.S_ISREG(os.fstat(fd).st_mode):
        os.close(fd)
        raise Refused("a file changed while it was read")
    return fd


def read_small(name, dir_fd, limit, own=False):
    """A side file, whole. own: only one this account made, under one name.
    A container cannot give a file to root, so an owner of root is proof."""
    fd = open_file(name, dir_fd)
    with os.fdopen(fd, "rb") as f:
        st = os.fstat(fd)
        if own and (st.st_uid != os.geteuid() or st.st_nlink != 1):
            raise Refused("a side file is not this account's own")
        raw = f.read(limit + 1)
    if len(raw) > limit:
        raise Refused("a side file is too large")
    try:
        return raw.decode("ascii")
    except UnicodeDecodeError:
        raise Refused("a side file is not text") from None


class Snapshot:
    """VictoriaMetrics makes a snapshot of hard links under
    <table>/snapshots/<name>, and joins the tables with symbolic links in
    snapshots/<name>. The links are not followed: one is accepted when it says
    exactly what VictoriaMetrics writes there, and the directory it stands for
    is then opened by its own name, from the storage's root."""

    def __init__(self, root, name):
        if not SNAPSHOT.match(name):
            raise Refused("a bad snapshot name")
        self.root, self.name = root, name

    def target(self, rel, fd, entry):
        table = f"{rel}/{entry}" if rel else entry
        depth = 2 + (rel.count("/") + 1 if rel else 0)
        want = "../" * depth + f"{table}/snapshots/{self.name}"
        try:
            said = os.readlink(entry, dir_fd=fd)
        except OSError:
            raise Refused("a file changed while it was read") from None
        if said != want:
            raise Refused("the snapshot holds a link VictoriaMetrics does not make")
        return open_beneath(self.root, f"{table}/snapshots/{self.name}")


class Copy:
    """Copies a tree of regular files and directories into a new directory,
    within the bounds, and keeps each file's hash."""

    def __init__(self, args, snapshot=None):
        self.max_bytes, self.max_files, self.gid = args.max_bytes, args.max_files, args.gid
        self.snapshot = snapshot
        self.bytes = 0
        self.entries = 0
        self.sums = {}

    def tree(self, src, dst, rel="", depth=0, linked=False):
        if depth > MAX_DEPTH:
            raise Refused("directories nested too deep")
        # scandir yields one entry at a time: a directory of millions of
        # names meets the bound before it fills memory.
        with os.scandir(src) as it:
            for e in it:
                self.entries += 1
                if self.entries > self.max_files:
                    raise Refused(f"more than {self.max_files} files (STORE_SET_MAX_FILES)")
                if not FILE_NAME.match(e.name):
                    raise Refused("a file name a set does not have")
                path = f"{rel}/{e.name}" if rel else e.name
                try:
                    mode = os.stat(e.name, dir_fd=src, follow_symlinks=False).st_mode
                except OSError:
                    raise Refused("a file changed while it was read") from None
                if stat.S_ISREG(mode):
                    self.file(e.name, src, dst, path)
                elif stat.S_ISDIR(mode):
                    self.directory(open_beneath(src, e.name), e.name, dst, path, depth, linked)
                elif stat.S_ISLNK(mode) and self.snapshot and not linked:
                    self.directory(self.snapshot.target(rel, src, e.name), e.name, dst, path, depth, True)
                else:
                    raise Refused("a file is a link, a pipe or a device")

    def directory(self, fd, name, dst, path, depth, linked):
        try:
            os.mkdir(name, 0o700, dir_fd=dst)
            sub = os.open(name, DIR_FLAGS, dir_fd=dst)
            try:
                self.tree(fd, sub, path, depth + 1, linked)
                give(sub, self.gid, 0o550)
            finally:
                os.close(sub)
        finally:
            os.close(fd)

    def file(self, name, src, dst, path):
        fd = open_file(name, src)
        with os.fdopen(fd, "rb", buffering=0) as f:
            out = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600, dir_fd=dst)
            h = hashlib.sha256()
            with os.fdopen(out, "wb", buffering=0) as o:
                while chunk := f.read(CHUNK):
                    self.bytes += len(chunk)
                    if self.bytes > self.max_bytes:
                        raise Refused(f"more than {self.max_bytes} bytes (STORE_SET_MAX_BYTES)")
                    h.update(chunk)
                    view = memoryview(chunk)
                    while view:
                        view = view[o.write(view):]
                give(out, self.gid, 0o440)
        self.sums[path] = h.hexdigest()


def give(fd, gid, mode):
    if gid is not None:
        os.fchown(fd, -1, gid)
    os.fchmod(fd, mode)


def put(dir_fd, name, data, mode):
    """name in dir_fd, made anew under a name nobody can guess and renamed in."""
    tmp = f".{name}.{secrets.token_hex(8)}.tmp"
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600, dir_fd=dir_fd)
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
            f.flush()
            os.fchmod(fd, mode)
            os.fsync(fd)
        os.replace(tmp, name, src_dir_fd=dir_fd, dst_dir_fd=dir_fd)
    except BaseException:
        os.unlink(tmp, dir_fd=dir_fd)
        raise


def sums_text(sums):
    return "".join(f"{sums[p]}  ./{p}\n" for p in sorted(sums)).encode()


def remove(name, dir_fd):
    """name and all under it, by descriptor."""
    try:
        st = os.stat(name, dir_fd=dir_fd, follow_symlinks=False)
    except FileNotFoundError:
        return
    if stat.S_ISDIR(st.st_mode):
        if not shutil.rmtree.avoids_symlink_attacks:
            raise Refused("this Python removes trees by path")
        # A set's directories are 0550: root passes that, another account not.
        if os.geteuid() != 0:
            for _, dirs, _, fd in os.fwalk(name, dir_fd=dir_fd):
                os.fchmod(fd, 0o700)
                for d in dirs:
                    if not stat.S_ISLNK(os.stat(d, dir_fd=fd, follow_symlinks=False).st_mode):
                        os.chmod(d, 0o700, dir_fd=fd)
        shutil.rmtree(name, dir_fd=dir_fd)
    else:
        os.unlink(name, dir_fd=dir_fd)


def into(dest, name, fill):
    """Runs fill(fd of a new directory) and gives the result the name: a set
    is whole or not there. One run at a time in dest, so any other partial
    set there is a killed run's: it is removed first, whatever its name."""
    partial = PARTIAL + name
    if exists(name, dest):
        raise Refused("a set of that name is there already")
    try:
        fcntl.flock(dest, fcntl.LOCK_EX | fcntl.LOCK_NB)  # until this process ends
    except BlockingIOError:
        raise Refused("another run writes in the set directory") from None
    with os.scandir(dest) as it:
        dead = [e.name[len(PARTIAL):] for e in it if e.name.startswith(PARTIAL) and SET_NAME.match(e.name[len(PARTIAL):])]
    for n in dead:
        remove(PARTIAL + n, dest)
        if not exists(n, dest):
            for s in SIDE:
                remove(n + s, dest)
    os.mkdir(partial, 0o700, dir_fd=dest)
    try:
        fd = os.open(partial, DIR_FLAGS, dir_fd=dest)
        try:
            fill(fd)
        finally:
            os.close(fd)
        os.rename(partial, name, src_dir_fd=dest, dst_dir_fd=dest)
    except BaseException:
        for n in (partial, *(name + s for s in SIDE)):
            remove(n, dest)
        raise


def exists(name, dir_fd):
    try:
        os.stat(name, dir_fd=dir_fd, follow_symlinks=False)
        return True
    except FileNotFoundError:
        return False


def set_name(name):
    if not SET_NAME.match(name):
        raise Refused("a name that is no set's")
    return name


def cmd_copy(a):
    set_name(a.name)
    src, dest = open_root(a.src), open_dest(a.dest)
    c = Copy(a, Snapshot(src, a.snapshot) if a.snapshot else None)

    def fill(fd):
        tree = open_beneath(src, a.rel)
        try:
            c.tree(tree, fd)
        finally:
            os.close(tree)
        if not c.sums:
            raise Refused("the set is empty")
        give(fd, a.gid, 0o550)
        # Before the set has its name: a set never stands without its sums.
        put(dest, a.name + ".SHA256SUMS", sums_text(c.sums), 0o600)

    into(dest, a.name, fill)
    print(len(c.sums), c.bytes)


def cmd_adopt(a):
    set_name(a.name)
    src, dest = open_root(a.src), open_dest(a.dest)
    if exists(a.name, dest):
        print("there")
        return
    want = {}
    for line in read_small(a.name + ".SHA256SUMS", src, MAX_SUMS, own=True).splitlines():
        m = SUM_LINE.match(line)
        if not m:
            raise Refused("its SHA256SUMS has a line that is no checksum")
        want[m[2]] = m[1]
    meta = read_small(a.name + ".meta.env", src, MAX_META, own=True)
    lines = meta.splitlines()
    if not all(META_LINE.match(x) for x in lines) or f"NAME={a.name}" not in lines:
        raise Refused("its meta.env is not a set's, or is another set's")
    c = Copy(a)

    def fill(fd):
        tree = open_beneath(src, a.name)
        try:
            c.tree(tree, fd)
        finally:
            os.close(tree)
        if not c.sums or c.sums != want:
            raise Refused("its files do not match its SHA256SUMS")
        give(fd, a.gid, 0o550)
        put(dest, a.name + ".SHA256SUMS", sums_text(c.sums), 0o600)
        put(dest, a.name + ".meta.env", meta.encode(), 0o600)

    into(dest, a.name, fill)
    print("adopted", len(c.sums), c.bytes)


def own_sides(name, dir_fd):
    try:
        sides = [os.stat(name + s, dir_fd=dir_fd, follow_symlinks=False) for s in SIDE]
    except OSError:
        return False
    return all(stat.S_ISREG(st.st_mode) and st.st_uid == os.geteuid() for st in sides)


def sets_in(src, prefix, limit):
    """The names of a set's shape, newest first; any other is not mentioned."""
    found, seen = [], 0
    with os.scandir(src) as it:
        for e in it:
            seen += 1
            if seen > limit:
                raise Refused(f"more than {limit} names in a set directory")
            if SET_NAME.match(e.name) and e.name.startswith(prefix + "-") and e.is_dir(follow_symlinks=False):
                found.append(e.name)
    return sorted(found, reverse=True)


def cmd_names(a):
    src = open_root(a.src)
    for n in sets_in(src, a.prefix, a.max_files):
        if not a.own or own_sides(n, src):
            print(n)


def cmd_prune(a):
    """One set that will not go (a container can nest directories deeper than
    this program may open) does not keep the others."""
    src, gone, stay = open_root(a.src), 0, 0
    for n in sets_in(src, a.prefix, a.max_files):
        if n < set_name(a.before):
            try:
                for x in (n, *(n + s for s in SIDE)):
                    remove(x, src)
                gone += 1
            except (Refused, OSError, RecursionError):
                stay += 1
    print(gone)
    if stay:
        raise Refused(f"{stay} old sets could not be removed")


def cmd_drop(a):
    src = open_root(a.src)
    for n in (set_name(a.name), *(a.name + s for s in SIDE)):
        remove(n, src)


def cmd_put(a):
    if "/" in a.name or a.name in ("", ".", ".."):
        raise Refused("put: a file name, not a path")
    data = sys.stdin.buffer.read(MAX_META + 1)
    if len(data) > MAX_META:
        raise Refused("put: more than a side file holds")
    d = open_root(a.dir)
    sweep(d, a.name)
    put(d, a.name, data, int(a.mode, 8))


def sweep(dir_fd, name):
    """What a killed put of this name left goes after an hour: this account's
    regular files alone, for others write in huginn's textfile directory."""
    left = re.compile(re.escape(f".{name}.") + r"[0-9a-f]{16}\.tmp")
    for n in os.listdir(dir_fd):
        if not left.fullmatch(n):
            continue
        try:
            st = os.stat(n, dir_fd=dir_fd, follow_symlinks=False)
            if stat.S_ISREG(st.st_mode) and st.st_uid == os.geteuid() and st.st_mtime < time.time() - 3600:
                os.unlink(n, dir_fd=dir_fd)
        except OSError:
            pass


def cmd_key(a):
    key = read_small(a.name, open_root(a.dir), 1024).rstrip("\n")
    if not re.fullmatch(r"[A-Za-z0-9._-]+", key, re.ASCII):
        raise Refused("the key holds characters a curl config cannot carry")
    if sys.stdout.isatty():
        raise Refused("the key goes to a pipe, not to a terminal")
    print(key)


def positive(v):
    n = int(v)
    if n < 1:
        raise argparse.ArgumentTypeError("a positive number")
    return n


def main(argv):
    p = argparse.ArgumentParser(prog="store-set.py", description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--max-bytes", type=positive, default=os.environ.get("STORE_SET_MAX_BYTES") or str(20 << 30))
    p.add_argument("--max-files", type=positive, default=os.environ.get("STORE_SET_MAX_FILES") or "200000")
    p.add_argument("--gid", type=int, help="the group that may read the set")
    sub = p.add_subparsers(dest="cmd", required=True)
    for name, run, args in (("copy", cmd_copy, ("src", "rel", "dest", "name")), ("adopt", cmd_adopt, ("src", "name", "dest")),
                            ("names", cmd_names, ("src", "prefix")), ("drop", cmd_drop, ("src", "name")), ("prune", cmd_prune, ("src", "prefix", "before")),
                            ("put", cmd_put, ("dir", "name", "mode")), ("key", cmd_key, ("dir", "name"))):
        s = sub.add_parser(name)
        s.set_defaults(run=run)
        for x in args:
            s.add_argument(x)
        if name == "copy":
            s.add_argument("--snapshot")
        if name == "names":
            s.add_argument("--own", action="store_true")
    a = p.parse_args(argv)
    os.umask(0o077)
    try:
        a.run(a)
    except Refused as e:
        print(f"[store-set] {a.cmd}: {e}", file=sys.stderr)
        return 1
    except OSError as e:
        # strerror alone: the exception's own text holds a file's name.
        print(f"[store-set] {a.cmd}: {os.strerror(e.errno or 0)}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
