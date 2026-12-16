#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# The user the dashboard's log viewer reads the log store with (ADR-164 G2).
# It can SELECT from unheaded_logs.logs and nothing else, its queries are
# read-only, and the server ends one that takes too long, too much memory or
# too many rows.
#
# Run by the clickhouse-schema one-shot on every `docker compose up`, after
# the schema, as `unheaded` (which manages access). It fails without stopping
# the one-shot: Vector waits for that, and no log waits for a viewer.
# Environment:
#   CLICKHOUSE_PASSWORD       unheaded's
#   DASHBOARD_LOGS_PASSWORD   the new user's. Empty: there is no such user
#                             afterwards, and the page says that no log store
#                             is configured.
#   CLICKHOUSE_HOST           default "clickhouse"
set -eu

ch() { clickhouse-client --host "${CLICKHOUSE_HOST:-clickhouse}" --user unheaded --multiquery; }

if [ -z "${DASHBOARD_LOGS_PASSWORD:-}" ]; then
	echo "DROP USER IF EXISTS dashboard_logs;" | ch
	echo "dashboard-logs-user: no DASHBOARD_LOGS_PASSWORD: the log viewer has no user"
	exit 0
fi
if [ "${#DASHBOARD_LOGS_PASSWORD}" -lt 24 ]; then
	echo "dashboard-logs-user: DASHBOARD_LOGS_PASSWORD has under 24 characters: refused" >&2
	exit 1
fi
# The statement gets the hash: hex, so nothing of the password is SQL, and
# the password is in no log.
hash="$(printf %s "$DASHBOARD_LOGS_PASSWORD" | sha256sum | cut -d' ' -f1)"
ch <<SQL
CREATE SETTINGS PROFILE OR REPLACE dashboard_logs SETTINGS
    readonly = 1,
    max_execution_time = 5,
    max_result_rows = 1000,
    result_overflow_mode = 'throw',
    max_memory_usage = 268435456,
    max_memory_usage_for_user = 536870912,
    max_threads = 2,
    max_concurrent_queries_for_user = 40;
CREATE USER OR REPLACE dashboard_logs IDENTIFIED WITH sha256_hash BY '$hash' SETTINGS PROFILE 'dashboard_logs';
GRANT SELECT ON unheaded_logs.logs TO dashboard_logs;
SQL
echo "dashboard-logs-user: dashboard_logs may read unheaded_logs.logs"
