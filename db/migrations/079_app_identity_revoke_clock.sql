-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: ending a federated person's sessions holds when a login front's
-- clock is ahead of the Well's (ADR-158; found by the source sweep
-- 2026-12-27), unheaded_app.
--
-- A session's created_at is the front's clock, held to the Well's within
-- AUTH_SESSION_MAX_CLOCK_SKEW (2 minutes unless set). 070's
-- bff_revoke_subject writes revoked_at = now(), the Well's. For a session
-- begun less than that difference ago, now() is before created_at, 056's
-- CHECK (revoked_at >= created_at) refuses the row, and the statement ends
-- none of the person's sessions, on any front: a person disabled over SCIM
-- kept every open session until it was idle. The front's own store and
-- app_auth's command line write the later of the two; so does this now.
--
-- Everything else in the function is 070's, word for word: who may call it,
-- whose sessions it ends, what it returns.
--
-- Lock plan: CREATE OR REPLACE FUNCTION changes one catalog row;
-- bff_sessions is neither locked nor read. A call that is running ends with
-- the old body. Safe to run twice. Owner and grants are kept by the
-- replacement (identity_svc alone may execute it). Rollback: a later
-- numbered migration with 070's body.
-- Proof: scripts/well/test-identity.sh, step 6b.

SET lock_timeout = '5s';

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
    UPDATE public.bff_sessions SET revoked_at = greatest(now(), created_at), revoked_by = p_by
        WHERE subject = p_subject AND revoked_at IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END
$$;
