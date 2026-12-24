-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: session roles for two more login fronts (ADR-114 N5, note of
-- 2026-12-24), unheaded_app.
--
-- 055 made one login role per login front and 056 granted each the view
-- bff_sessions_own, for the three fronts there were: dashboard-backend,
-- kanban-app, wiki-server. "A front added later gets its role in a later
-- numbered migration, with the same grant as 056 gives these three" (055).
-- These are the two added since:
--
--   bff_tyrin            Tyrin, the verdicts register (cmd/tyrin, ADR-113).
--                        Its verdicts stay with tyrin_svc in unheaded_config
--                        (065, 066); this role sees none of that.
--   bff_zhen_ui_front    the Zhen web UI's front (cmd/zhen-ui-front), once it
--                        logs people in itself (AUTH_ISSUER_URL in its unit).
--                        Zhen's own rows stay with app_zhen in unheaded_zhen.
--
-- Each is the role name pkg/bff/sessions derives from the front's name: bff_
-- and the name with - as _. The view shows a role the rows of the front it is
-- named after and no others, and accepts no others (056), so neither role can
-- read, forge or end a session of another front, nor the other way round.
-- Nothing else is granted: not the table, not any other object, not
-- unheaded_config or unheaded_zhen.
--
-- Runs as the superuser (MANIFEST flag): only a superuser makes a role, and
-- the roles and their one grant belong in one file. No password here:
-- db/init.sh and scripts/well/set-role-passwords.sh set each from its
-- variable (BFF_TYRIN_PASSWORD, BFF_ZHEN_UI_FRONT_PASSWORD; W-07). Without
-- one the role cannot log in, and a front told AUTH_SESSION_STORE=well does
-- not start. Connection limit 3, as 055: a front's session pool is 2
-- (pkg/bff/sessions WellStoreConns) and one more lets a restart overlap.
-- <ROLE>_CONNECTION_LIMIT and scripts/well/set-role-limits.sh change it on a
-- deployment.
--
-- Lock plan: two roles, a database grant and a grant on a view: brief locks
-- on catalog rows only; bff_sessions itself is not locked. Rollback, with
-- both fronts back on AUTH_SESSION_STORE unset first (they would not start):
--   REVOKE ALL ON bff_sessions_own FROM bff_tyrin, bff_zhen_ui_front;
--   REVOKE CONNECT ON DATABASE unheaded_app FROM bff_tyrin, bff_zhen_ui_front;
--   DROP ROLE bff_tyrin; DROP ROLE bff_zhen_ui_front;
--   DELETE FROM bff_sessions WHERE front IN ('tyrin', 'zhen-ui-front');  -- as well_app_owner
-- Proof: scripts/well/test-bff-front-roles.sh (throwaway server; --with-go
-- runs both binaries' own logins against it).

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'bff_tyrin') THEN
        CREATE ROLE bff_tyrin LOGIN CONNECTION LIMIT 3; -- well:ignore provisioning-in-ledger login roles are made by the ledger (055, 064); the password is set on the host
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'bff_zhen_ui_front') THEN
        CREATE ROLE bff_zhen_ui_front LOGIN CONNECTION LIMIT 3; -- well:ignore provisioning-in-ledger login roles are made by the ledger (055, 064); the password is set on the host
    END IF;
END $$;

-- A role of either name that was there before is brought down to a plain
-- login. Its connection limit is left: set-role-limits.sh owns that.
ALTER ROLE bff_tyrin LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS; -- well:ignore provisioning-in-ledger attributes only, of a role this file makes; no password, no grant
ALTER ROLE bff_zhen_ui_front LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS; -- well:ignore provisioning-in-ledger attributes only, of a role this file makes; no password, no grant

GRANT CONNECT ON DATABASE unheaded_app TO bff_tyrin, bff_zhen_ui_front;

GRANT SELECT, INSERT, UPDATE (last_used_at, expires_at, revoked_at, revoked_by), DELETE ON bff_sessions_own
    TO bff_tyrin, bff_zhen_ui_front;
