-- SPDX-License-Identifier: GPL-3.0-or-later
-- The Well — a confirmation nobody decided lapses, unheaded_zhen (asked in
-- 057; Stevie's ruling 2026-11-24). zhen-claude marks a row expired only when
-- someone tries to approve it, so one nobody looks at stayed pending for ever
-- with its call text, and 057's seven days never began.
--
-- zhen_confirm_expire() moves pending rows past expires_at to expired,
-- decided_by 'retention', decided_at = expires_at: the row lapsed then, and
-- the class's days count from then. The row's other columns are 052's
-- immutable ones, and 052's trigger allows pending -> expired. An expired row
-- can never be approved, so this decides nothing an approver could still
-- decide: approval already fails once expires_at has passed (052).
-- decided_at <= now() always, because only lapsed rows are taken.
--
-- Writer: zhen_confirm_expire(), SECURITY DEFINER as well_zhen_owner; EXECUTE
-- for retention_runner only. retention_runner also reads expires_at, for its
-- dry-run count. app_zhen's grants are unchanged.
--
-- Access path: the pending index of 052 (at most 20 pending rows per
-- service). Lock plan: CREATE FUNCTION and GRANT, catalog updates only.
-- Rollback: a later numbered migration drops the function; rows already
-- expired stay expired. Proof: scripts/well/test-zhen-confirm.sh,
-- scripts/well/test-retention.sh.

SET lock_timeout = '5s';

CREATE FUNCTION zhen_confirm_expire(p_limit INTEGER) RETURNS BIGINT
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    n BIGINT;
BEGIN
    UPDATE public.zhen_pending_confirmations
       SET status = 'expired', decided_at = expires_at, decided_by = 'retention'
     WHERE id IN (SELECT c.id FROM public.zhen_pending_confirmations c
                   WHERE c.status = 'pending' AND c.expires_at <= now()
                   ORDER BY c.expires_at
                   LIMIT greatest(coalesce(p_limit, 0), 0)
                     FOR UPDATE SKIP LOCKED);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;
REVOKE ALL ON FUNCTION zhen_confirm_expire(INTEGER) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION zhen_confirm_expire(INTEGER) TO retention_runner;
GRANT SELECT (expires_at) ON zhen_pending_confirmations TO retention_runner;
