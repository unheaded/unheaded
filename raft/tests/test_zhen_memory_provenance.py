# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""A recalled memory carries its origin (S-CHAMPION-HARDENING Step 183):
the side-channel `matched_memory` names where it came from and when, as
`[memory: <topic> @ <date> via well]`. Memories never enter the prompt."""
import datetime as dt
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'scripts'))

import zhen_app


class _Cur:
    def __init__(self, rows):
        self.rows = rows

    def execute(self, sql, *a):
        self.sql = sql

    def fetchall(self):
        return self.rows

    def close(self):
        pass


class _Conn:
    def __init__(self, rows):
        self.rows = rows

    def cursor(self):
        return _Cur(self.rows)


def test_matched_memory_names_its_origin(monkeypatch):
    when = dt.datetime(2026, 10, 1, 12, 0, tzinfo=dt.UTC)
    # The recall's row: id, question, answer, source, model, created_at, score.
    rows = [(7, "how do I restart wotan safely?", "use the runbook", "user", "qwen-7b", when, 0.1)]
    monkeypatch.setattr(zhen_app, 'pg_conn', _Conn(rows))
    m = zhen_app._search_memories("how do I restart wotan safely?")
    assert m is not None and m['id'] == 7
    assert m['created_at'] == '2026-10-01'
    assert m['provenance'] == '[memory: how do I restart wotan safely? @ 2026-10-01 via well]'


def test_long_question_topic_is_trimmed(monkeypatch):
    q = "x" * 200
    rows = [(1, q, "a", "user", "m", None, 0.1)]
    monkeypatch.setattr(zhen_app, 'pg_conn', _Conn(rows))
    m = zhen_app._search_memories(q)
    assert m['provenance'] == '[memory: ' + 'x' * 60 + '… @ unknown date via well]'
