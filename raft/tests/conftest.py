# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The unit tier dials no Well.

raft/zhen_app.py connects to Postgres when it is imported, and its default is
localhost:5432: on a host that runs the Well, that is the live one. CI has no
psycopg2, so nothing happens there; a venv built from raft/runtime's lock has
it, and on 2026-12-22 a test run in such a venv knocked on west's live Well
100 times (no password was set, so none got in). With ZHEN_DB_PASSWORD in the
shell a route test could have written conversation rows to it.

So, before any test imports the app: unless the caller named a host (the
integration tier, test_memory_poison.py, is run with ZHEN_DB_HOST set), the
app's connection is pointed at a socket directory that does not exist. libpq
fails there at once and opens no TCP connection. Tests that need rows put a
fake in zhen_app.pg_conn; the one that wants a real server takes
WELL_TEST_ZHEN_DSN (a throwaway, scripts/well/test-zhen-agent-runs.sh) and
connects by itself.
"""
import os

NO_WELL = '/nonexistent/unheaded-raft-unit-tests-dial-no-well'

if not os.environ.get('ZHEN_DB_HOST'):
    os.environ['ZHEN_DB_HOST'] = NO_WELL
    # Says the default was applied (raft/tests/test_zhen_memory_recall.py).
    os.environ['ZHEN_TESTS_WELL'] = 'none'
