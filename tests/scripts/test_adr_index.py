# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The ADR index says what the ADR files say: a row for every file and a file
for every row, the same first word of status in both, and the two count tables
(the index and its wiki mirror) equal to a count of the rows. On 2026-12-28 the
table said 162 ADRs, 85 of them accepted; the rows held 164 and 90."""
import re
from collections import Counter
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[2]
ADRS = REPO / "docs/adr"
PAGES = {"index": ADRS / "ADR-INDEX.md", "wiki": REPO / "wiki/ADR-Index.md"}
ROW = re.compile(r"^\| \[(\w+)\]\((?:[^)]*/)?(ADR-[^)/]+\.md)\) \|(.*)\|\s*$", re.MULTILINE)
COUNT = re.compile(r"^\| ([A-Z][A-Za-z /]+) \| (\d+) \|$", re.MULTILINE)
TOTAL = re.compile(r"^\| \*\*Total\*\* \| \*\*(\d+)\*\* \|$", re.MULTILINE)
HEAD = re.compile(r"^\*\*(?:Total:\*\*|Last synced from canonical:\*\* [\d-]+ \()\s*(\d+) entries,? \(?ADR-001 to ADR-(\d+)", re.MULTILINE)
# "## Status: X", "- **Status:** X", "**Status (2026-12-22):** X", "| **Status** | X |"
STATUS = re.compile(r"^(?:#+ |- |\| )?\**Status(?: \([\d-]+\))?(?::\**|\**:|\** \|)\s+(\S.*)$", re.MULTILINE)


def word(status):
    """A status' first word; case, emphasis and punctuation do not count."""
    return re.search(r"[a-z]+", status.lower()).group()


def rows(text):
    """File name to status, from the third cell (a title may hold no bare pipe)."""
    return {name: re.split(r"(?<!\\)\|", rest)[1].strip() for _, name, rest in ROW.findall(text)}


def counted(text):
    """What the table should say, under the labels it has."""
    labels = [label for label, _ in COUNT.findall(text)]
    by_word = {word(part): label for label in labels for part in label.split(" / ")}
    return Counter(by_word.get(word(s), f"no line for {s[:40]!r}") for s in rows(text).values())


def file_status(path):
    m = STATUS.search(path.read_text(encoding="utf-8"))
    return word(m.group(1)) if m else "none"


def files():
    return {p.name: p for p in ADRS.glob("ADR-*.md") if p.name != "ADR-INDEX.md"}


@pytest.mark.parametrize("page", PAGES)
def test_every_file_has_a_row_and_every_row_a_file(page):
    assert set(rows(PAGES[page].read_text(encoding="utf-8"))) == set(files())


@pytest.mark.parametrize("page", PAGES)
def test_a_row_has_the_status_of_its_file(page):
    said = rows(PAGES[page].read_text(encoding="utf-8"))
    wrong = {n: (word(s), file_status(ADRS / n)) for n, s in said.items() if word(s) != file_status(ADRS / n)}
    assert not wrong, f"row, file: {wrong}"


@pytest.mark.parametrize("page", PAGES)
def test_the_counts_are_the_rows(page):
    text = PAGES[page].read_text(encoding="utf-8")
    total = len(rows(text))
    assert {k: int(v) for k, v in COUNT.findall(text)} == dict(counted(text))
    assert [int(n) for n in TOTAL.findall(text)] == [total]
    numbers = [int(re.match(r"ADR-(\d+)", n).group(1)) for n in files()]
    newest = max(n for n in numbers if n != 69420)
    assert [(int(n), int(last)) for n, last in HEAD.findall(text)] == [(total, newest)]


def test_the_check_sees_a_wrong_count_and_an_unknown_status():
    page = "| Accepted | 2 |\n| PoC / Research | 1 |\n" \
        "| [1](ADR-001-a.md) | A | **ACCEPTED**, live | d |\n| [2](x/ADR-002-b.md) | B | Research | d |\n" \
        "| [3](ADR-003-c.md) | C | Odd | d |\n"
    assert counted(page) == {"Accepted": 1, "PoC / Research": 1, "no line for 'Odd'": 1}
