-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: the executor's own login, unheaded_zhen (review 2026-12-02, L1).
--
-- Every Zhen service logs in as app_zhen, so before this any of them could
-- claim a signed approval or mark it executed, failed or refused, and the
-- Well would then say a signed call ran when nothing ran. app_zhen_exec is
-- the only login that claims a signed row and gives it its end; 062's
-- trigger refuses those changes from every other login, and refuses
-- app_zhen_exec everything else. It reads the queue and updates two
-- columns; it inserts, deletes and signs nothing.
--
-- Runs as the superuser (MANIFEST flag): only a superuser makes a role.
-- No password here: scripts/well/set-role-passwords.sh sets it from
-- APP_ZHEN_EXEC_PASSWORD on the host. Without one it cannot log in, and the
-- executor (off by default) does not start. One executor per host: two
-- connections at most.
--
-- Lock plan: GRANT takes a brief lock on the catalog row only; the table
-- has no lock beyond that. Rollback: REVOKE ALL ON zhen_pending_confirmations
-- FROM app_zhen_exec; REVOKE CONNECT ON DATABASE unheaded_zhen FROM
-- app_zhen_exec; DROP ROLE app_zhen_exec.

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_zhen_exec') THEN
        CREATE ROLE app_zhen_exec LOGIN NOINHERIT CONNECTION LIMIT 2; -- well:ignore provisioning-in-ledger login roles are made by the ledger (002, 051); the password is set on the host
    END IF;
END $$;

GRANT CONNECT ON DATABASE unheaded_zhen TO app_zhen_exec;
GRANT SELECT ON zhen_pending_confirmations TO app_zhen_exec;
GRANT UPDATE (status, exec_claimed_at) ON zhen_pending_confirmations TO app_zhen_exec;
