-- SPDX-License-Identifier: GPL-3.0-or-later
-- The Well — a decided confirmation's call text can be blanked, unheaded_zhen
-- (M-218.4; Stevie's ruling 2026-11-24: after seven days). 031 said it would
-- be: "bodies older than 7 days after a decision are to be blanked by a later
-- maintenance migration (the trigger below will need an exception for it
-- then)". This is that migration.
--
-- The row stays: id, tool, project root, who asked, who decided, when, the
-- summary (no file body, pkg/claudebridge callSummary) and call_sha256. Only
-- `call` becomes '{}', and call_blanked_at says when.
--
-- The period is not here. It is the class zhen-confirmations in
-- compliance/retention/classes.yaml (7), passed as the cutoff by
-- well-retention. What is here cannot be configured away:
--   - a pending row is never blanked (the approver reads that text);
--   - a decision less than a day old is never blanked, so one run of a
--     stolen retention_runner login cannot hide a call just approved;
--   - blanking changes nothing else on the row, happens once, and the time
--     is the server's;
--   - a blanked row can never become executed. An approved call that never
--     ran is blanked like any decided one: its hash no longer matches, so
--     zhen-claude and any executor refuse it, and this refuses it again.
--     approved -> failed still works, to close such a row.
--
-- Not covered: a pending row nobody decided. Nothing moves it to expired
-- (zhen-claude does, only when someone tries to approve it), so it has no
-- decision to count from and keeps its text.
--
-- Writer of the blank: zhen_confirm_blank(), SECURITY DEFINER as
-- well_zhen_owner; EXECUTE for retention_runner only. retention_runner may
-- read the three columns its dry-run count reads, and no payload. app_zhen's
-- grants are unchanged: it cannot name `call` or call_blanked_at in an
-- UPDATE (031), and the CHECK refuses a row born blanked.
--
-- Access path: the runner's count and batch read decided rows by age. The
-- table holds at most 20 pending rows per service plus decided ones (none on
-- west on 2026-11-24), read once a week: no index.
--
-- The old text stays in the dead tuple until vacuum, and in backups until
-- they age out (retention policy §3).
--
-- Lock plan: ADD COLUMN without a default is a catalog update; the CHECK is
-- added NOT VALID and validated in a second statement; the functions are
-- replaced. Short ACCESS EXCLUSIVE, bounded by lock_timeout. Rollback: a
-- later numbered migration drops the function and restores 052's trigger
-- function; blanked text does not come back. Proof:
-- scripts/well/test-zhen-confirm.sh, scripts/well/test-retention.sh.

SET lock_timeout = '5s';

ALTER TABLE zhen_pending_confirmations ADD COLUMN call_blanked_at TIMESTAMPTZ;
ALTER TABLE zhen_pending_confirmations ADD CONSTRAINT zhen_pending_confirmations_blanked_check
    CHECK (call_blanked_at IS NULL OR (status <> 'pending' AND call = '{}'::jsonb)) NOT VALID;
ALTER TABLE zhen_pending_confirmations VALIDATE CONSTRAINT zhen_pending_confirmations_blanked_check;

-- 052's function, with the one exception (first IF) and the two rules that
-- keep a blanked row blanked.
CREATE OR REPLACE FUNCTION zhen_confirm_transition() RETURNS TRIGGER AS $$
BEGIN
    IF OLD.call_blanked_at IS NULL AND NEW.call_blanked_at IS NOT NULL THEN
        IF OLD.status = 'pending' OR OLD.decided_at IS NULL THEN
            RAISE EXCEPTION 'zhen_pending_confirmations: % is pending; its call is not blanked', OLD.id;
        END IF;
        IF OLD.decided_at > now() - interval '1 day' THEN
            RAISE EXCEPTION 'zhen_pending_confirmations: % was decided less than a day ago; its call is not blanked', OLD.id;
        END IF;
        IF (to_jsonb(NEW) - 'call' - 'call_blanked_at') IS DISTINCT FROM (to_jsonb(OLD) - 'call' - 'call_blanked_at') THEN
            RAISE EXCEPTION 'zhen_pending_confirmations: blanking changes the call and nothing else';
        END IF;
        NEW.call := '{}'::jsonb;
        NEW.call_blanked_at := now();
        RETURN NEW;
    END IF;
    IF NOT ((OLD.status = 'pending'  AND NEW.status IN ('approved', 'denied', 'expired')) OR
            (OLD.status = 'approved' AND NEW.status IN ('executed', 'failed'))) THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: % -> % refused', OLD.status, NEW.status;
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.created_at IS DISTINCT FROM OLD.created_at
       OR NEW.expires_at IS DISTINCT FROM OLD.expires_at OR NEW.source_service IS DISTINCT FROM OLD.source_service
       OR NEW.emitted_by IS DISTINCT FROM OLD.emitted_by OR NEW.project_root IS DISTINCT FROM OLD.project_root
       OR NEW.tool IS DISTINCT FROM OLD.tool OR NEW.call IS DISTINCT FROM OLD.call
       OR NEW.call_sha256 IS DISTINCT FROM OLD.call_sha256 OR NEW.summary IS DISTINCT FROM OLD.summary
       OR NEW.card_id IS DISTINCT FROM OLD.card_id OR NEW.call_blanked_at IS DISTINCT FROM OLD.call_blanked_at THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: the call is immutable';
    END IF;
    IF OLD.call_blanked_at IS NOT NULL AND NEW.status = 'executed' THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: % has no call left to execute', OLD.id;
    END IF;
    IF OLD.status = 'pending' AND NEW.status = 'approved' AND now() >= OLD.expires_at THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: % expired at %', OLD.id, OLD.expires_at;
    END IF;
    IF OLD.status = 'approved' AND (NEW.decided_at IS DISTINCT FROM OLD.decided_at OR NEW.decided_by IS DISTINCT FROM OLD.decided_by) THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: the decision is immutable';
    END IF;
    RETURN NEW;
END $$ LANGUAGE plpgsql;

-- One batch: the oldest decided rows before p_cutoff. Returns how many.
CREATE FUNCTION zhen_confirm_blank(p_cutoff TIMESTAMPTZ, p_limit INTEGER) RETURNS BIGINT
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    n BIGINT;
BEGIN
    UPDATE public.zhen_pending_confirmations SET call = '{}'::jsonb, call_blanked_at = now()
     WHERE id IN (SELECT c.id FROM public.zhen_pending_confirmations c
                   WHERE c.call_blanked_at IS NULL AND c.status <> 'pending'
                     AND c.decided_at < p_cutoff AND c.decided_at <= now() - interval '1 day'
                   ORDER BY c.decided_at
                   LIMIT greatest(coalesce(p_limit, 0), 0)
                     FOR UPDATE SKIP LOCKED);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;
REVOKE ALL ON FUNCTION zhen_confirm_blank(TIMESTAMPTZ, INTEGER) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION zhen_confirm_blank(TIMESTAMPTZ, INTEGER) TO retention_runner;
GRANT SELECT (status, decided_at, call_blanked_at) ON zhen_pending_confirmations TO retention_runner;
