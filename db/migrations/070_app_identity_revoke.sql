-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: the issuer ends a federated person's browser sessions (ADR-158:
-- SCIM active:false, a SCIM delete, a back-channel logout; S-FEDERATE Step
-- 125), in unheaded_app, run as its owner so the function is the table's
-- owner's.
--
-- app_auth (056) may revoke any session, and reads them all: more than the
-- issuer needs. identity_svc gets one function instead, and no right on the
-- table: bff_revoke_subject(subject, by) ends every live session of one
-- federated subject ('<provider>:<subject>'; a local name, which holds no
-- ':', is never touched), recorded as revoked by 'scim:<provider>' or
-- 'fed:<provider>', and only for that provider's own people. It returns how
-- many sessions it ended. 068 gives identity_svc CONNECT on unheaded_app.
--
-- Lock plan: one function and one grant; bff_sessions is not altered.
-- Rollback: DROP FUNCTION bff_revoke_subject(text, text).

CREATE OR REPLACE FUNCTION bff_revoke_subject(p_subject text, p_by text) RETURNS integer
    LANGUAGE plpgsql
    SECURITY DEFINER
    SET search_path = pg_catalog, public
AS $$
DECLARE
    n integer;
BEGIN
    IF p_by !~ '^(scim|fed):[a-z0-9][a-z0-9_-]{0,31}$' THEN
        RAISE EXCEPTION 'bff_revoke_subject: by must be scim:<provider> or fed:<provider>'
            USING ERRCODE = 'check_violation';
    END IF;
    IF position(':' IN p_subject) = 0 OR split_part(p_subject, ':', 1) <> split_part(p_by, ':', 2) THEN
        RAISE EXCEPTION 'bff_revoke_subject: a provider ends only its own people''s sessions'
            USING ERRCODE = 'check_violation';
    END IF;
    UPDATE public.bff_sessions SET revoked_at = now(), revoked_by = p_by
        WHERE subject = p_subject AND revoked_at IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END
$$;

REVOKE ALL ON FUNCTION bff_revoke_subject(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION bff_revoke_subject(text, text) TO identity_svc;
