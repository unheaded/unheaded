-- SPDX-License-Identifier: GPL-3.0-or-later
-- The Well — retention_runs records a blank, unheaded_ops (057, M-218.4).
--
-- 043 lists the actions a run may record and counts rows deleted, archived
-- and held. A blank keeps the row, so it is its own action and its own count,
-- never a delete; a dry run blanks nothing, as it deletes nothing.
--
-- Writer and readers: 043's grants on the table (no new grant). Access paths
-- and retention: 043's.
--
-- Lock plan: ADD COLUMN with a constant default is a catalog update; each
-- CHECK is added NOT VALID and validated in a second statement (tens of rows
-- a week; none on west, where the job is not installed). Short ACCESS
-- EXCLUSIVE, bounded by lock_timeout. Rollback: a later numbered migration
-- drops the column and restores 043's list once no blank row remains.
-- Proof: scripts/well/test-retention.sh.

SET lock_timeout = '5s';

ALTER TABLE retention_runs DROP CONSTRAINT retention_runs_action_check;
ALTER TABLE retention_runs ADD CONSTRAINT retention_runs_action_check
    CHECK (action IN ('purge', 'purge-function', 'archive-purge', 'blank-function', 'partition-check', 'held')) NOT VALID;
ALTER TABLE retention_runs VALIDATE CONSTRAINT retention_runs_action_check;

ALTER TABLE retention_runs ADD COLUMN blanked BIGINT NOT NULL DEFAULT 0;
ALTER TABLE retention_runs ADD CONSTRAINT retention_runs_blanked_check
    CHECK (blanked >= 0 AND (NOT dry_run OR blanked = 0)) NOT VALID;
ALTER TABLE retention_runs VALIDATE CONSTRAINT retention_runs_blanked_check;
