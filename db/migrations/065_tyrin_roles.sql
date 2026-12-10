-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: Tyrin's roles (ADR-113), cluster-level. 064 is on the executor
-- branch; 066 builds the schema in unheaded_config.
--
--   tyrin_owner   NOLOGIN; owns schema tyrin and everything in it (066).
--   tyrin_svc     the only login role; what it may do is granted in 066.
--
-- No password here: db/init.sh and scripts/well/set-role-passwords.sh set it
-- from TYRIN_WELL_PASSWORD (W-07). Connection limit 3: the service opens at
-- most 2 (WELL_MAX_OPEN_CONNS=2 in its unit; THE_WELL_OPERATIONS.md budget).
--
-- Lock plan: two roles and a database grant; no table is touched. Rollback,
-- after 066's: REVOKE CONNECT ON DATABASE unheaded_config FROM tyrin_svc;
-- DROP ROLE tyrin_svc; DROP ROLE tyrin_owner.

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'tyrin_owner') THEN
        CREATE ROLE tyrin_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'tyrin_svc') THEN
        CREATE ROLE tyrin_svc LOGIN CONNECTION LIMIT 3;
    END IF;
END $$;

GRANT CONNECT ON DATABASE unheaded_config TO tyrin_svc;
