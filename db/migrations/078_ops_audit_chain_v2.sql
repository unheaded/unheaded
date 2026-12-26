-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well — version 2 of the audit chain, and a login that can check it
-- (ADR-166, note of 2026-12-25), unheaded_ops.
--
-- 022's hash leaves out the severity, who acted, on what and from where, and
-- two writers at once could follow the same row. Beside it, never in its
-- place:
--
--   hash_version  what the row was hashed under: NULL is version 1 (every row
--                 written before this file), 2 is pkg/audit/chain
--   chain_seq     the row's place in the chain, from 1, with no gap: a reader
--                 who has only the rows sees that one is missing
--   chain_hash    version 2: SHA-384 (ADR-159) over every other column,
--                 hash_version and chain_seq with them
--
-- A version 2 row's previous_hash is its predecessor's chain_hash; the first
-- one's is the hash of the last version 1 row, so the old chain is continued
-- and not begun again. Its hash column still holds the version 1 hash: 022
-- requires one. Rows from before are not touched: a dated record is never
-- edited, and 015's triggers refuse it.
--
-- One chain is the writer's work (pkg/audit/storage: an advisory lock from
-- reading the last row to the commit). The unique index is the second
-- control: a writer without the lock is refused, and cannot fork the chain.
--
-- audit_verifier reads audit_events and nothing else: the login of
-- `unheaded-cli audit verify` and its daily timer (deploy/systemd/
-- unheaded-audit-chain.timer). ops_reader could read the table too, with every
-- other table of unheaded_ops. Connection limit 2: one check, and one by hand
-- beside it.
--
-- Runs as the superuser (MANIFEST flag): only a superuser makes a role. No
-- password here: db/init.sh and scripts/well/set-role-passwords.sh set it from
-- AUDIT_VERIFIER_PASSWORD; without one the role cannot log in.
--
-- Order on a deployment: stop what writes audit_events (zhen-agentd with
-- -audit-well, zhen-claude), apply this, then start the new programs. A
-- program from before this file still inserts, under version 1; once a version
-- 2 row is there the check names such a row. A new program without this file
-- refuses the table.
--
-- Access paths: the newest row (the index, backwards, one row), and the check
-- in the order of the chain (the same index, forwards). Growth: about 130
-- bytes a row for the hash and 20 for the index.
--
-- Lock plan: three nullable columns without a default are catalog updates
-- under a short ACCESS EXCLUSIVE, bounded by lock_timeout; the CHECK is added
-- NOT VALID and validated after; the index is built over no row, since every
-- chain_seq is NULL. Rollback, with the old programs back first:
--   DROP INDEX audit_events_chain_seq_key;
--   REVOKE ALL ON audit_events FROM audit_verifier;
--   REVOKE CONNECT ON DATABASE unheaded_ops FROM audit_verifier;
--   DROP ROLE audit_verifier;
-- and the columns stay: once a version 2 row is there, dropping them takes the
-- proof of that row away.
-- Proof: scripts/well/test-audit-chain.sh (throwaway server).

SET lock_timeout = '5s';

ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS hash_version SMALLINT;
ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS chain_seq BIGINT;
ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS chain_hash TEXT;

ALTER TABLE audit_events ADD CONSTRAINT audit_events_chain_shape
    CHECK ((hash_version IS NULL AND chain_seq IS NULL AND chain_hash IS NULL)
           OR (hash_version IS NOT NULL AND hash_version >= 2
               AND chain_seq IS NOT NULL AND chain_seq >= 1
               AND chain_hash IS NOT NULL AND chain_hash ~ '^[0-9a-f]{96}$')) NOT VALID;
ALTER TABLE audit_events VALIDATE CONSTRAINT audit_events_chain_shape;

CREATE UNIQUE INDEX audit_events_chain_seq_key ON audit_events (chain_seq) WHERE chain_seq IS NOT NULL; -- well:ignore index-not-concurrent built over no row: chain_seq was added above and is NULL in every one

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'audit_verifier') THEN
        CREATE ROLE audit_verifier LOGIN CONNECTION LIMIT 2; -- well:ignore provisioning-in-ledger login roles are made by the ledger (055, 064, 076); the password is set on the host
    END IF;
END $$;

-- A role of this name that was there before is brought down to a plain login.
ALTER ROLE audit_verifier LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS; -- well:ignore provisioning-in-ledger attributes only, of a role this file makes; no password, no grant

GRANT CONNECT ON DATABASE unheaded_ops TO audit_verifier;
GRANT SELECT ON audit_events TO audit_verifier;
