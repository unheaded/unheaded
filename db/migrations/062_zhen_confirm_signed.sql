-- SPDX-License-Identifier: GPL-3.0-or-later
-- The Well — a confirmation can carry the approver's signature, and an
-- executor can claim it once, unheaded_zhen (M-218.5; Stevie's answer 28,
-- 2026-11-24).
--
-- zhen-agentd queues writes inside its own root, /var/zhen/projects/default,
-- which only its account can open; `zhen-claude confirm approve` runs as the
-- person and cannot make them. With -confirm-execute (off by default) the
-- daemon runs such a call itself, and only with a signature: every service
-- of Zhen's logs in as app_zhen, and app_zhen may set status to approved, so
-- the status alone proves nothing about who approved. The signature is
-- ML-DSA-65 under a key only the approver holds (pkg/zhenapproval); this
-- file stores it and keeps it from moving.
--
--   approval_sig, approval_device_sig, approval_signed_at
--                                      set together, once, in the pending ->
--                                      approved step and never after. The
--                                      second is a FIDO2 security key's
--                                      (answers 2026-11-24c, 10a)
--   exec_claimed_at                    set once, on a signed, approved row,
--                                      with nothing else; the server's time.
--                                      A claimed call is never run again: a
--                                      crash between the claim and the end
--                                      leaves the row approved and claimed,
--                                      for a person to look at
--
-- A row without a signature behaves as before. Verification is the
-- executor's: the Well does not know the key.
--
-- Writer: app_zhen, four more columns. Access path: the executor reads
-- signed, unclaimed rows by status; the table is small (057): no index.
--
-- Lock plan: ADD COLUMN without a default is a catalog update; the CHECK is
-- added NOT VALID and validated in a second statement; the trigger function
-- is replaced (057's, with the new rules). Short ACCESS EXCLUSIVE, bounded by
-- lock_timeout. Rollback: a later numbered migration restores 057's function
-- and drops the columns. Proof: scripts/well/test-zhen-confirm.sh.

SET lock_timeout = '5s';

ALTER TABLE zhen_pending_confirmations ADD COLUMN approval_sig BYTEA;
ALTER TABLE zhen_pending_confirmations ADD COLUMN approval_device_sig BYTEA;
ALTER TABLE zhen_pending_confirmations ADD COLUMN approval_signed_at TIMESTAMPTZ;
ALTER TABLE zhen_pending_confirmations ADD COLUMN exec_claimed_at TIMESTAMPTZ;
-- refused: the executor found the row's signatures do not hold for it (a
-- forged or broken approval), kept apart from failed, a run that went wrong
-- (review 2026-12-02, M1). lapsed: its signatures hold, but it was too old or
-- past expires_at when the executor got to it (review 2026-12-07, F3).
ALTER TABLE zhen_pending_confirmations DROP CONSTRAINT zhen_pending_confirmations_status_check;
ALTER TABLE zhen_pending_confirmations ADD CONSTRAINT zhen_pending_confirmations_status_check
    CHECK (status IN ('pending', 'approved', 'denied', 'expired', 'executed', 'failed', 'refused', 'lapsed')) NOT VALID;
ALTER TABLE zhen_pending_confirmations VALIDATE CONSTRAINT zhen_pending_confirmations_status_check;
ALTER TABLE zhen_pending_confirmations ADD CONSTRAINT zhen_pending_confirmations_signed_check
    CHECK ((approval_sig IS NULL) = (approval_signed_at IS NULL)
           -- a device signature only beside the approver's; the approver's alone is
           -- allowed: per_action_device_signature may be off (ADR-156 S1).
           AND (approval_device_sig IS NULL OR approval_sig IS NOT NULL)
           AND (approval_device_sig IS NULL OR octet_length(approval_device_sig) BETWEEN 64 AND 1024)
           AND (approval_sig IS NULL OR (octet_length(approval_sig) = 3309 AND status NOT IN ('pending', 'denied', 'expired')))
           AND (exec_claimed_at IS NULL OR approval_sig IS NOT NULL)) NOT VALID;
ALTER TABLE zhen_pending_confirmations VALIDATE CONSTRAINT zhen_pending_confirmations_signed_check;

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
    -- The executor's login (064) does two things and nothing else; a signed row's
    -- claim and end are its alone (review 2026-12-02, L1).
    IF current_user = 'app_zhen_exec' AND NOT (
           (OLD.exec_claimed_at IS NULL AND NEW.exec_claimed_at IS NOT NULL)
        OR (OLD.status = 'approved' AND OLD.approval_sig IS NOT NULL AND NEW.status IN ('executed', 'failed', 'refused', 'lapsed'))) THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: app_zhen_exec claims and ends signed approvals, nothing else';
    END IF;
    IF current_user <> 'app_zhen_exec' AND OLD.approval_sig IS NOT NULL
       AND ((OLD.exec_claimed_at IS NULL AND NEW.exec_claimed_at IS NOT NULL)
            OR (OLD.status = 'approved' AND NEW.status IN ('executed', 'failed', 'refused', 'lapsed'))) THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: only the executor (app_zhen_exec) claims or ends a signed approval';
    END IF;
    IF OLD.exec_claimed_at IS NULL AND NEW.exec_claimed_at IS NOT NULL THEN
        IF OLD.status <> 'approved' OR OLD.approval_sig IS NULL OR OLD.call_blanked_at IS NOT NULL THEN
            RAISE EXCEPTION 'zhen_pending_confirmations: % is not a signed approval with a call to run', OLD.id;
        END IF;
        IF (to_jsonb(NEW) - 'exec_claimed_at') IS DISTINCT FROM (to_jsonb(OLD) - 'exec_claimed_at') THEN
            RAISE EXCEPTION 'zhen_pending_confirmations: a claim changes nothing else';
        END IF;
        NEW.exec_claimed_at := now();
        RETURN NEW;
    END IF;
    IF NOT ((OLD.status = 'pending'  AND NEW.status IN ('approved', 'denied', 'expired')) OR
            (OLD.status = 'approved' AND NEW.status IN ('executed', 'failed', 'refused', 'lapsed'))) THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: % -> % refused', OLD.status, NEW.status;
    END IF;
    -- A signed row: executed or failed only after the executor's claim, so
    -- the Well never says a signed call ran when nothing ran; refused and
    -- lapsed only before it, and only a signed row (review 2026-12-02, L1, M1).
    IF OLD.approval_sig IS NOT NULL AND NEW.status IN ('executed', 'failed') AND OLD.exec_claimed_at IS NULL THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: % was not claimed', OLD.id;
    END IF;
    IF NEW.status IN ('refused', 'lapsed') AND (OLD.approval_sig IS NULL OR OLD.exec_claimed_at IS NOT NULL) THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: only a signed, unclaimed row is refused or lapsed';
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.created_at IS DISTINCT FROM OLD.created_at
       OR NEW.expires_at IS DISTINCT FROM OLD.expires_at OR NEW.source_service IS DISTINCT FROM OLD.source_service
       OR NEW.emitted_by IS DISTINCT FROM OLD.emitted_by OR NEW.project_root IS DISTINCT FROM OLD.project_root
       OR NEW.tool IS DISTINCT FROM OLD.tool OR NEW.call IS DISTINCT FROM OLD.call
       OR NEW.call_sha256 IS DISTINCT FROM OLD.call_sha256 OR NEW.summary IS DISTINCT FROM OLD.summary
       OR NEW.card_id IS DISTINCT FROM OLD.card_id OR NEW.call_blanked_at IS DISTINCT FROM OLD.call_blanked_at
       OR NEW.exec_claimed_at IS DISTINCT FROM OLD.exec_claimed_at THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: the call is immutable';
    END IF;
    IF (NEW.approval_sig IS DISTINCT FROM OLD.approval_sig OR NEW.approval_device_sig IS DISTINCT FROM OLD.approval_device_sig
        OR NEW.approval_signed_at IS DISTINCT FROM OLD.approval_signed_at)
       AND NOT (OLD.status = 'pending' AND NEW.status = 'approved') THEN
        RAISE EXCEPTION 'zhen_pending_confirmations: a signature is set when the call is approved and never after';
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

GRANT UPDATE (approval_sig, approval_device_sig, approval_signed_at) ON zhen_pending_confirmations TO app_zhen;
