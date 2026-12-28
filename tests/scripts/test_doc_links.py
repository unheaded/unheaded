# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""Every relative Markdown link in a tracked .md file points at a file that
exists. On 2026-11-08, 24 did not (docs moved under docs/architecture/, links
written from the repo root). Archived docs are left as they were written, and a
sprint record may link a file the sweep ledger says was deleted; wiki pages may
link a page by name without .md, as GitHub's wiki does."""
import re
import subprocess
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
SKIP = ("docs/archive/", "demos/")
RECORDS = REPO / "docs/sprints"
LEDGER = REPO / "docs/sweeps/TOTAL-SOURCE-SWEEP.tsv"
FENCE = re.compile(r"```.*?```", re.DOTALL)
CODE = re.compile(r"`[^`\n]*`")
LINK = re.compile(r"\]\(([^)\s#]+)(?:#[^)]*)?\)")


def tracked_markdown():
    out = subprocess.run(["git", "ls-files", "-z", "*.md"], cwd=REPO, capture_output=True, text=True, check=True)
    return [REPO / f for f in out.stdout.split("\0") if f and not f.startswith(SKIP)]


def deleted_in_sweep():
    rows = (line.split("\t") for line in LEDGER.read_text(encoding="utf-8").splitlines())
    return {(REPO / r[0]).resolve() for r in rows if len(r) > 2 and r[2] == "DELETED"}


def broken(path, gone=frozenset()):
    text = CODE.sub("", FENCE.sub("", path.read_text(encoding="utf-8", errors="replace")))
    for target in LINK.findall(text):
        if re.match(r"[a-z][a-z0-9+.-]*:", target) or target.startswith("/"):
            continue
        dest = path.parent / target
        if dest.exists() or dest.resolve() in gone:
            continue
        if path.parent.name == "wiki" and (path.parent / f"{target}.md").exists():
            continue
        yield target


def test_relative_links_resolve():
    gone = deleted_in_sweep()
    bad = [f"{p.relative_to(REPO)} -> {t}" for p in tracked_markdown()
           for t in broken(p, gone if RECORDS in p.parents else frozenset())]
    assert not bad, "\n".join(bad)


def test_the_check_sees_a_broken_link(tmp_path):
    page = tmp_path / "page.md"
    page.write_text("[ok](page.md) [gone](nowhere.md) `[code](x.md)` [web](https://example.org)\n")
    assert list(broken(page)) == ["nowhere.md"]


def test_only_a_deletion_on_the_ledger_is_excused(tmp_path):
    gone = deleted_in_sweep()
    assert gone and not any(p.exists() for p in gone if p.name.startswith("s77"))
    page = tmp_path / "page.md"
    page.write_text("[a](was.go) [b](never.go)\n")
    assert list(broken(page, {tmp_path / "was.go"})) == ["never.go"]
