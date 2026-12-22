-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: a federated account keeps the issuer that vouched for it
-- (ADR-158; S-FEDERATE review F6, closed 2026-12-22), in unheaded_config.
-- Run as the superuser (MANIFEST flag), as 069 is: identity.users belongs
-- to identity_owner, which the database's owner is not.
--
-- 069 keys a person by (provider, subject), and the provider id is a name
-- in the host's providers file. Pointing that id at another issuer handed
-- every account, with its roles, to whoever holds the same subject there.
-- The row now keeps the issuer: the verified iss of the ID token at the
-- login that made the account (an OAuth-only provider's configured issuer;
-- the provider's configured issuer for an account made over SCIM).
-- pkg/identity refuses a login whose issuer is another's and never
-- re-binds a row.
--
-- Rows from before this file, and accounts made by `unheaded-auth fed user
-- add`, have no issuer (NULL): the next login binds them, in the UPDATE
-- that records that login. SQL cannot fill them, since the issuer of a
-- provider id is in the host's providers file, not in the Well. Let every
-- existing person log in once before a provider's issuer is ever changed
-- (wiki/Identity-Providers.md).
--
-- Order: this file first, then the issuer. An issuer built for it names
-- the column in every read of a user, so federated sign-in fails with an
-- error (never open) until this file is applied; an issuer built before
-- it does not name the column and works unchanged, leaving new rows
-- unbound.
--
-- Writer, reader and grants: 069's. identity_svc's UPDATE on the table
-- covers the column. The lookup stays (provider, subject): no index.
--
-- Lock plan: a nullable column with no default is a catalogue change. Its
-- CHECK is added NOT VALID (a catalogue change too) and validated in its
-- own statement, which scans identity.users (one row per federated person,
-- thousands at most) under a lock that lets reads and writes go on. Both
-- ALTERs wait at most lock_timeout. Safe to run again: the column is added
-- only if missing and the constraint is replaced by itself.
-- Rollback, as a superuser, after the issuer is back on a build from before
-- this file: ALTER TABLE identity.users DROP COLUMN issuer.
-- Proof: scripts/well/test-identity.sh.

SET lock_timeout = '5s';

ALTER TABLE identity.users ADD COLUMN IF NOT EXISTS issuer text;
ALTER TABLE identity.users DROP CONSTRAINT IF EXISTS users_issuer_check;
ALTER TABLE identity.users ADD CONSTRAINT users_issuer_check
    CHECK (issuer IS NULL OR char_length(issuer) BETWEEN 1 AND 1024) NOT VALID;
ALTER TABLE identity.users VALIDATE CONSTRAINT users_issuer_check;

COMMENT ON COLUMN identity.users.issuer IS
    'The issuer that vouched for this person (ADR-158, review F6). NULL until the first login after migration 073; never changed once set.';
