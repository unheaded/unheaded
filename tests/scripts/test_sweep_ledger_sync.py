# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/sweep-ledger-sync.py brings ADR-090's file ledger level with the tree.

Pinned here: a PENDING row of a removed file carries the commit that removed it, a new source file
is added PENDING, a judged row never changes by a byte, and a second run changes nothing. The last
test reads the real ledger for its form only, so a new file in the tree never turns it red."""
import pathlib
import re
import subprocess
import sys

import pytest

ROOT = pathlib.Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts" / "sweep-ledger-sync.py"
LEDGER = ROOT / "docs" / "sweeps" / "TOTAL-SOURCE-SWEEP.tsv"
HEADER = "path\tstatus\tverdict\tcommit\tnotes\n"


class Repo:
    def __init__(self, path):
        self.path = path
        self.ledger = path / "ledger.tsv"
        self.git("init", "-q", "-b", "main")

    def git(self, *args):
        return subprocess.run(
            ["git", "-C", str(self.path), "-c", "user.name=t", "-c", "user.email=t@localhost",
             "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", *args],
            check=True, capture_output=True, text=True).stdout.strip()

    def write(self, rel, body):
        p = self.path / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(body)
        self.git("add", rel)

    def commit(self, msg):
        self.git("commit", "-q", "-m", msg)
        return self.git("rev-parse", "HEAD")

    def rows(self):
        lines = self.ledger.read_text().splitlines()
        assert lines[0] + "\n" == HEADER
        return {ln.split("\t")[0]: ln for ln in lines[1:]}

    def sync(self, *args):
        return subprocess.run([sys.executable, "-I", str(SCRIPT), "--root", str(self.path), "--ledger", str(self.ledger), *args],
                              capture_output=True, text=True, check=False)


def long_body(word):
    return "".join(f"{word} line {i}\n" for i in range(30))


@pytest.fixture
def repo(tmp_path):
    r = Repo(tmp_path)
    for rel in ("a/keep.go", "a/gone.go", "a/moved.go", "a/judged.go", "a/judged_gone.go", "a/back.go"):
        r.write(rel, long_body(rel))
    r.commit("base")
    r.git("rm", "-q", "a/gone.go", "a/judged_gone.go")
    r.gone = r.commit("remove")
    r.git("mv", "a/moved.go", "b.go")
    r.moved = r.commit("move")
    r.write("a/new.sh", "#!/bin/sh\n")
    r.write("a/page.cjs", "1;\n")
    r.write("hooks/pre-commit", "#!/bin/sh\n")
    r.write("LICENSE", "text\n")
    r.write("a/table.awk", "#!/usr/bin/awk -f\n")
    r.write("notes.md", "text\n")
    r.commit("add")
    r.ledger.write_text(HEADER + "".join(f"{x}\n" for x in (
        "a/back.go\tSWEPT\tDELETED\tabc12345\tfirst tranche",
        "a/gone.go\tPENDING\t\t\t",
        "a/judged.go\tSWEPT\tFLAGGED\t\todd  spacing kept ",
        "a/judged_gone.go\tSWEPT\tCLEAN\t\t",
        "a/keep.go\tPENDING\t\t\t",
        "a/moved.go\tPENDING\t\t\t",
    )))
    return r


def test_dry_run_writes_nothing(repo):
    before = repo.ledger.read_bytes()
    p = repo.sync()
    assert p.returncode == 0, p.stderr
    assert repo.ledger.read_bytes() == before
    assert "dry run: gone 2 (of them moved 1), new 4" in p.stdout


def test_apply(repo):
    before = repo.rows()
    p = repo.sync("--apply")
    assert p.returncode == 0, p.stderr
    rows = repo.rows()
    status, verdict, commit, notes = rows["a/gone.go"].split("\t")[1:]
    assert (status, verdict, notes) == ("SWEPT", "DELETED", "removed outside the sweep")
    assert len(commit) >= 8 and repo.gone.startswith(commit)
    status, verdict, commit, notes = rows["a/moved.go"].split("\t")[1:]
    assert (status, verdict, notes) == ("SWEPT", "DELETED", "moved to b.go") and commit and repo.moved.startswith(commit)
    for new in ("a/new.sh", "a/page.cjs", "b.go", "hooks/pre-commit"):
        assert rows[new] == f"{new}\tPENDING\t\t\t"
    assert not {"LICENSE", "notes.md", "a/table.awk"} & set(rows)
    for judged in ("a/back.go", "a/judged.go", "a/judged_gone.go", "a/keep.go"):
        assert rows[judged] == before[judged]
    assert list(rows) == sorted(rows)
    assert "SWEPT CLEAN, gone since: a/judged_gone.go" in p.stdout
    assert "marked DELETED, tracked again: a/back.go" in p.stdout


def test_second_run_changes_nothing(repo):
    repo.sync("--apply")
    once = repo.ledger.read_bytes()
    p = repo.sync("--apply")
    assert "gone 0 (of them moved 0), new 0" in p.stdout
    assert repo.ledger.read_bytes() == once


def test_removal_in_a_merge_is_found(repo):
    repo.git("checkout", "-q", "-b", "side", "HEAD~1")
    repo.write("side.md", "x\n")
    repo.commit("side")
    repo.git("checkout", "-q", "main")
    repo.git("merge", "-q", "--no-commit", "--no-ff", "side")
    repo.git("rm", "-q", "a/keep.go")
    merge = repo.commit("merge that drops a file")
    repo.sync("--apply")
    commit = repo.rows()["a/keep.go"].split("\t")[3]
    assert commit and merge.startswith(commit)


def test_a_removal_no_commit_holds_stays_pending(repo):
    repo.git("rm", "-q", "a/keep.go")
    p = repo.sync("--apply")
    assert repo.rows()["a/keep.go"] == "a/keep.go\tPENDING\t\t\t"
    assert "PENDING, not tracked, no commit removes it: a/keep.go" in p.stdout


@pytest.mark.parametrize("body", ["file\tstate\n", HEADER + "a.go\tPENDING\n", HEADER + "a.go\tPENDING\t\t\t\n" * 2])
def test_a_broken_ledger_is_refused(repo, body):
    repo.ledger.write_text(body)
    p = repo.sync("--apply")
    assert p.returncode == 2 and "[FAIL]" in p.stderr
    assert repo.ledger.read_text() == body


def test_the_real_ledger_keeps_adr_090s_form():
    lines = LEDGER.read_text(encoding="utf-8").splitlines()
    assert lines[0] + "\n" == HEADER
    paths = []
    for line in lines[1:]:
        path, status, verdict, commit, notes = line.split("\t")
        paths.append(path)
        if status == "SWEPT":
            assert verdict in {"CLEAN", "TRIMMED", "DELETED", "MERGED", "FLAGGED"}, line
        else:
            assert status in {"PENDING", "SKIPPED", "DEFERRED"} and not verdict, line
        assert status == "PENDING" or verdict == "CLEAN" or notes, f"no reason given: {line}"
        assert not commit or re.fullmatch(r"[0-9a-f]{8,40}", commit), line
        assert verdict != "DELETED" or commit, line
    assert paths == sorted(set(paths))
