#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""ADR-090 file ledger: bring the rows level with the tree, without touching a verdict.

Run with `python3 -I scripts/sweep-ledger-sync.py [--apply]` from the repository root.

- A PENDING row whose file is no longer tracked becomes `SWEPT / DELETED` with the commit that
  removed it and the note `removed outside the sweep`, or `moved to PATH` when that commit
  renamed the file.
- A tracked source file without a row is added as PENDING, in path order.

Every row with another status is written back byte for byte. Two kinds of such rows are counted
and named, for a person to read: a judged file that is gone since, and a file marked DELETED
whose path is tracked again. A PENDING row whose removal is in no commit (removed in the index,
or a shallow clone) stays PENDING and is named too. A second run changes nothing.

Source files are those of ADR-090's language table (SUFFIXES), and files without a suffix that
start with `#!`. Generated and vendored files are added like the rest: run
scripts/sweep-ledger-step1.py afterwards to mark them SKIPPED.

Dry run is the default; `--apply` writes the ledger in place. Exit: 0 done, 2 a ledger or git error."""
import argparse
import collections
import pathlib
import subprocess
import sys

HEADER = ["path", "status", "verdict", "commit", "notes"]
SUFFIXES = (".go", ".sh", ".py", ".rs", ".js", ".cjs", ".nix", ".html", ".css", ".sql", ".proto")
REMOVED = "removed outside the sweep"


def git(root, *args):
    return subprocess.run(["git", "-C", str(root), *args], check=True, capture_output=True).stdout


def is_source(path, root):
    """True for a tracked path the sweep reads."""
    name = path.rsplit("/", 1)[-1]
    if name.endswith(SUFFIXES):
        return True
    full = pathlib.Path(root) / path
    if "." in name or full.is_symlink() or not full.is_file():
        return False
    with open(full, "rb") as fh:
        return fh.read(2) == b"#!"


def removals(root):
    """Map each path ever removed to (commit, new path or ""), the newest removal first."""
    out = {}
    commit = ""
    # -m: a file dropped while resolving a merge is in no ordinary diff.
    raw = git(root, "log", "-m", "-M", "-l0", "--diff-filter=DR", "--name-status", "-z",
              "--abbrev=8", "--format=@%h")
    fields = iter(raw.decode("utf-8", "surrogateescape").split("\0"))
    for field in fields:
        field = field.lstrip("\n")
        if field.startswith("@"):
            commit = field[1:]
        elif field == "D":
            out.setdefault(next(fields), (commit, ""))
        elif field.startswith("R"):
            old = next(fields)
            out.setdefault(old, (commit, next(fields)))
    return out


def read_ledger(ledger):
    with open(ledger, "r", encoding="utf-8", newline="") as fh:
        lines = fh.readlines()
    if not lines or lines[0].rstrip("\n").split("\t") != HEADER:
        raise ValueError(f"first line is not the ADR-090 header {HEADER}")
    rows = {}
    for line in lines[1:]:
        cols = line.rstrip("\n").split("\t")
        if len(cols) != len(HEADER):
            raise ValueError(f"malformed row {line!r}")
        if cols[0] in rows:
            raise ValueError(f"two rows for {cols[0]}")
        rows[cols[0]] = line if line.endswith("\n") else line + "\n"
    return lines[0], rows


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--apply", action="store_true", help="write the ledger in place (default: report only)")
    ap.add_argument("--ledger", default="docs/sweeps/TOTAL-SOURCE-SWEEP.tsv")
    ap.add_argument("--root", default=".", help="top of the git work tree the ledger paths are relative to")
    args = ap.parse_args(argv)

    ledger = pathlib.Path(args.ledger)
    try:
        header, rows = read_ledger(ledger)
        tracked = set(git(args.root, "ls-files", "-z").decode("utf-8", "surrogateescape").split("\0")) - {""}
        removed = removals(args.root)
    except (OSError, ValueError) as err:
        print(f"[FAIL] {ledger}: {err}", file=sys.stderr)
        return 2
    except subprocess.CalledProcessError as err:
        print(f"[FAIL] {err.stderr.decode(errors='replace').strip()}", file=sys.stderr)
        return 2

    before = collections.Counter(line.split("\t")[1] for line in rows.values())
    marked = moved = 0
    look = []
    for path, line in rows.items():
        status, verdict = line.split("\t")[1:3]
        if path in tracked:
            if verdict == "DELETED":
                look.append(f"marked DELETED, tracked again: {path}")
        elif status != "PENDING":
            if verdict != "DELETED":
                look.append(f"{status} {verdict or '-'}, gone since: {path}")
        elif path not in removed:
            look.append(f"PENDING, not tracked, no commit removes it: {path}")
        else:
            commit, target = removed[path]
            rows[path] = "\t".join([path, "SWEPT", "DELETED", commit,
                                    f"moved to {target}" if target else REMOVED]) + "\n"
            marked += 1
            moved += bool(target)
    new = [p for p in tracked if p not in rows and is_source(p, args.root)]
    for path in new:
        rows[path] = f"{path}\tPENDING\t\t\t\n"

    after = collections.Counter(line.split("\t")[1] for line in rows.values())
    print(f"{'applied' if args.apply else 'dry run'}: gone {marked} (of them moved {moved}), new {len(new)}")
    for status in ("PENDING", "SWEPT", "SKIPPED", "DEFERRED"):
        print(f"  {status:<8} {before[status]:>5} -> {after[status]:>5}")
    print(f"  total    {sum(before.values()):>5} -> {sum(after.values()):>5}")
    for item in sorted(look):
        print(f"  look: {item}")
    if args.apply and (marked or new):
        tmp = ledger.with_name(ledger.name + ".tmp")
        with open(tmp, "w", encoding="utf-8", newline="") as fh:
            fh.write(header)
            fh.writelines(rows[p] for p in sorted(rows))
        tmp.replace(ledger)
    return 0


if __name__ == "__main__":
    sys.exit(main())
