-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: an API key made now is stored as its SHA-384, unheaded_app
-- (ADR-159; S-CNSA-NOW Step 101).
--
-- 036 keeps key_hash as CHAR(64), a hex SHA-256. New keys are stored as
-- 'sha384:' and 96 hex digits; a key stored before stays as it is and works
-- until it expires (at most 366 days), so nothing is rewritten and no key is
-- reissued by force. The form says which hash it is, so a service looks a
-- presented key up in both (pkg/auth). `unheaded-cli apikey list` names the
-- keys still on SHA-256.
--
-- Order: services first, then this file, then new keys. A service built
-- before ADR-159 does not find a key stored in the new form, and cannot list
-- a table that holds one.
--
-- Writer, reader, grants, triggers and access paths: 036's. The unique index
-- stays the lookup's.
--
-- Lock plan: CHAR(64) to TEXT rewrites the table and its indexes under an
-- ACCESS EXCLUSIVE lock; one row per key ever issued, hundreds at most, so
-- milliseconds, bounded by lock_timeout. Rollback: a later numbered
-- migration restores 036's type and CHECK once no 'sha384:' row remains.
-- Proof: scripts/well/test-api-keys.sh --with-go.

SET lock_timeout = '5s';

ALTER TABLE api_keys DROP CONSTRAINT api_keys_key_hash_check;
ALTER TABLE api_keys
    -- well:ignore type-change-rewrite one row per key ever issued (hundreds at most): the rewrite takes milliseconds under lock_timeout
    ALTER COLUMN key_hash TYPE TEXT;
ALTER TABLE api_keys ADD CONSTRAINT api_keys_key_hash_check
    CHECK (key_hash ~ '^([0-9a-f]{64}|sha384:[0-9a-f]{96})$') NOT VALID;
ALTER TABLE api_keys VALIDATE CONSTRAINT api_keys_key_hash_check;
