#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Sets The Well's role passwords from the environment, as db/init.sh does
# on an empty volume (and the superuser's from POSTGRES_PASSWORD): after a restore (backups carry no password hashes,
# pg_dumpall --no-role-passwords) or to rotate one. Only roles whose
# variable is set are touched; the value goes to psql through the
# environment (\getenv), never a command line or SQL text, and the session
# keeps the statement out of the server log and pg_stat_statements.
#
#   APP_KANBAN_PASSWORD=... scripts/well/set-role-passwords.sh   # e.g. with `set -a; . ./.env`
set -euo pipefail
C="${WELL_CONTAINER:-unheaded-postgres}"
# The value travels in the environment: `docker exec -e PW` (no "=value")
# copies it from docker's own environment, so it is never in any argv
# (/proc/<pid>/cmdline is readable by every local user).
DOCKER=(docker); docker info >/dev/null 2>&1 || DOCKER=(sudo -n --preserve-env=PW docker)
SU="$("${DOCKER[@]}" exec "$C" printenv POSTGRES_USER)"
n=0
while read -r role var; do
	[[ -n "${!var:-}" ]] || continue
	PW="${!var}" "${DOCKER[@]}" exec -i -e PW "$C" psql -X -q -v ON_ERROR_STOP=1 -v role="$role" -U "$SU" -d postgres <<'SQL'
\getenv pw PW
SET log_statement = 'none';
SET log_min_duration_statement = -1;
SET log_min_error_statement = 'panic';
SET pg_stat_statements.track_utility = off;
ALTER ROLE :"role" PASSWORD :'pw';
SQL
	echo "[well] $role: password set from $var"
	n=$((n + 1))
done <<ROLES
$SU POSTGRES_PASSWORD
app_kanban APP_KANBAN_PASSWORD
app_timeguru APP_TIMEGURU_PASSWORD
app_zhen APP_ZHEN_PASSWORD
app_zhen_exec APP_ZHEN_EXEC_PASSWORD
app_auth APP_AUTH_PASSWORD
ops_writer OPS_WRITER_PASSWORD
ops_reader OPS_READER_PASSWORD
config_admin CONFIG_ADMIN_PASSWORD
config_reader CONFIG_READER_PASSWORD
huginn_reader HUGINN_READER_PASSWORD
well_backup WELL_BACKUP_PASSWORD
retention_runner RETENTION_RUNNER_PASSWORD
log_writer LOG_WRITER_PASSWORD
expectation_recorder EXPECTATION_RECORDER_PASSWORD
audit_verifier AUDIT_VERIFIER_PASSWORD
audit_writer AUDIT_WRITER_PASSWORD
audit_writer_claude AUDIT_WRITER_CLAUDE_PASSWORD
bff_dashboard_backend BFF_DASHBOARD_BACKEND_PASSWORD
bff_kanban_app BFF_KANBAN_APP_PASSWORD
bff_wiki_server BFF_WIKI_SERVER_PASSWORD
bff_tyrin BFF_TYRIN_PASSWORD
bff_zhen_ui_front BFF_ZHEN_UI_FRONT_PASSWORD
tyrin_svc TYRIN_WELL_PASSWORD
identity_svc IDENTITY_WELL_PASSWORD
ROLES
echo "[well] $n role password(s) set"
