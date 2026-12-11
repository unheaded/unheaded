-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: the federated users' roles (ADR-158 Q3, S-FEDERATE Phase 4),
-- cluster-level. 069 builds the schema in unheaded_config.
--
--   identity_owner  NOLOGIN; owns schema identity and everything in it (069).
--   identity_svc    the only login role: the issuer (cmd/unheaded-auth) and
--                   its host commands. What it may do is granted in 069.
--
-- No password here: db/init.sh and scripts/well/set-role-passwords.sh set it
-- from IDENTITY_WELL_PASSWORD (W-07). Connection limit 8: the issuer opens at
-- most 3 (2 on unheaded_config, 1 on unheaded_app), each host command 1, with
-- room for a second issuer behind the same Well.
--
-- Lock plan: two roles and a database grant; no table is touched. Rollback,
-- after 069's and 070's: REVOKE CONNECT ON DATABASE unheaded_config,
-- unheaded_app FROM identity_svc;
-- DROP ROLE identity_svc; DROP ROLE identity_owner.

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'identity_owner') THEN
        CREATE ROLE identity_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'identity_svc') THEN
        CREATE ROLE identity_svc LOGIN CONNECTION LIMIT 8;
    END IF;
END $$;

GRANT CONNECT ON DATABASE unheaded_config TO identity_svc;
-- For 070's one function: ending a federated person's sessions.
GRANT CONNECT ON DATABASE unheaded_app TO identity_svc;
