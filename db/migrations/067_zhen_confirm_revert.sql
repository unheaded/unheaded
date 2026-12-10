-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: a revert can be queued and signed like a write, unheaded_zhen
-- (review 2026-12-07, F1; ADR-157 section 3; S-HOMECOMING Step 62).
--
-- pkg/champion's RevertAction puts back a file change's snapshot through the
-- gates a write goes through. Through zhen-claude it is asked for the way a
-- write is: `zhen-claude confirm revert <action-id>` queues a revert_action
-- row and signs it with both signatures, and the executor runs it. 052's
-- list of tools a queued call may name does not have it, so the row would be
-- refused. This adds revert_action to that list and changes nothing else.
--
-- Writer: app_zhen, through 052's grants (no new grant). Access paths and
-- volume: 052's. Retention: 052's.
--
-- Lock plan: the table is small (at most 20 pending rows per service, plus
-- decided ones). DROP CONSTRAINT is a catalog update under a short ACCESS
-- EXCLUSIVE, bounded by lock_timeout; the new CHECK is added NOT VALID and
-- validated in a second statement. Rollback: a later numbered migration
-- restores 052's list once no revert_action row remains. Proof:
-- scripts/well/test-zhen-confirm.sh, section 11.

SET lock_timeout = '5s';

ALTER TABLE zhen_pending_confirmations DROP CONSTRAINT zhen_pending_confirmations_tool_check;
ALTER TABLE zhen_pending_confirmations ADD CONSTRAINT zhen_pending_confirmations_tool_check
    CHECK (tool IN ('write_file', 'patch_file', 'kanban_create', 'kanban_update', 'teach_write', 'revert_action')) NOT VALID;
ALTER TABLE zhen_pending_confirmations VALIDATE CONSTRAINT zhen_pending_confirmations_tool_check;
