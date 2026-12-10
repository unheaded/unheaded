-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: a revert can be queued and signed like a write, and the
-- snapshots it puts back say who wrote them, unheaded_zhen (review
-- 2026-12-07, F1; ADR-157 section 3; S-HOMECOMING Steps 62 and 87).
--
-- pkg/champion's RevertAction puts back a file change's snapshot through the
-- gates a write goes through. Through zhen-claude it is asked for the way a
-- write is: `zhen-claude confirm revert <action-id>` queues a revert_action
-- row and signs it with both signatures, and the executor runs it.
--
--   1. 052's list of tools a queued call may name gains revert_action.
--   2. zhen_action_snapshots.written_by: the login that inserted the row, set
--      by a trigger from current_user, whatever the INSERT says. Every Zhen
--      service logs in as app_zhen and app_zhen may insert snapshot rows, so
--      without this any of them could plant a row whose before a signed
--      revert would then write (third review of the executor, F1). NULL on
--      rows from before this file: no revert trusts them.
--   3. app_zhen_exec, the executor's own login (064), inserts and reads
--      snapshot rows: it writes the snapshot of every change it makes, and a
--      revert trusts only rows it wrote. It still updates none.
--
-- Writer: app_zhen (052's grants) and app_zhen_exec (this file). Access
-- paths: by id (the primary key) and by action_id (052's index). Volume and
-- retention: 052's.
--
-- Lock plan: the tables are small (the queue holds at most 20 pending rows
-- per service; one snapshot per change). DROP and ADD CONSTRAINT and ADD
-- COLUMN without a default are catalog updates under a short ACCESS
-- EXCLUSIVE, bounded by lock_timeout; the CHECK is added NOT VALID and
-- validated in a second statement. Rollback: a later numbered migration
-- restores 052's tool list once no revert_action row remains, drops the
-- trigger, its function and the column, and revokes app_zhen_exec's two
-- grants. Proof: scripts/well/test-zhen-confirm.sh, section 11.

SET lock_timeout = '5s';

ALTER TABLE zhen_pending_confirmations DROP CONSTRAINT zhen_pending_confirmations_tool_check;
ALTER TABLE zhen_pending_confirmations ADD CONSTRAINT zhen_pending_confirmations_tool_check
    CHECK (tool IN ('write_file', 'patch_file', 'kanban_create', 'kanban_update', 'teach_write', 'revert_action')) NOT VALID;
ALTER TABLE zhen_pending_confirmations VALIDATE CONSTRAINT zhen_pending_confirmations_tool_check;

ALTER TABLE zhen_action_snapshots ADD COLUMN written_by TEXT;

CREATE FUNCTION zhen_snapshot_writer() RETURNS TRIGGER AS $$
BEGIN
    NEW.written_by := current_user;
    RETURN NEW;
END $$ LANGUAGE plpgsql;

CREATE TRIGGER zhen_snapshot_writer BEFORE INSERT ON zhen_action_snapshots
    FOR EACH ROW EXECUTE FUNCTION zhen_snapshot_writer();

GRANT SELECT, INSERT ON zhen_action_snapshots TO app_zhen_exec;
