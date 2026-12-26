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
-- One chain, however many programs write: a writer calls audit_chain_head(),
-- which locks the table against every other writer until the transaction ends
-- and gives the end of the chain and the server's clock, hashes its row
-- (pkg/audit/storage) and calls audit_chain_append(). That one takes a row only
-- at the end of the chain, with the hash of the row before it and a recorded_at
-- of now. Both run as the table's owner, so a login that may call them needs no
-- right to the table, and no reader can hold the lock: it is the table's own
-- (SHARE ROW EXCLUSIVE), not an advisory one that anybody may take. The unique
-- index refuses a second row at a place from anyone who inserts otherwise.
--
-- Three logins, of one table each:
--   audit_writer         EXECUTE on the two functions and nothing else in
--                        unheaded_ops: zhen-agentd, the daemon and the overnight
--                        worker. It cannot read a row, not even its own.
--                        Connection limit 4: a pool of 2, twice at a restart.
--   audit_writer_claude  the same for zhen-claude (its runs and its review).
--                        Connection limit 6: three runs beside each other.
--   audit_verifier       SELECT on audit_events: `unheaded-cli audit verify` and
--                        its daily timer (deploy/systemd/
--                        unheaded-audit-chain.timer), and the audit stream's
--                        sender (ADR-167). Connection limit 3: the sender's
--                        one, the daily check and a check by hand.
-- Each writer can record for its own service alone (source_service), and both
-- programs read their login from WELL_AUDIT_DSN. ops_writer, the login of a
-- dozen programs, loses 022's INSERT and may not call the functions: no login
-- can add a row to the trail but these two, through them.
--
-- Runs as the superuser (MANIFEST flag): only a superuser makes a role. No
-- password here: db/init.sh and scripts/well/set-role-passwords.sh set them from
-- AUDIT_WRITER_PASSWORD, AUDIT_WRITER_CLAUDE_PASSWORD and
-- AUDIT_VERIFIER_PASSWORD; without one the role cannot
-- log in.
--
-- Order on a deployment: stop what writes audit_events (zhen-agentd, the
-- overnight worker, zhen-claude), apply this, set the passwords, give each
-- program its WELL_AUDIT_DSN and start the new programs. A program from before
-- this file is refused at every record and says so in its log; a new program
-- without this file refuses the table at its start.
--
-- Access paths: the newest row (the index, backwards, one row), and the check
-- in the order of the chain (the same index, forwards). Growth: about 130
-- bytes a row for the hash and 20 for the index.
--
-- Lock plan: three nullable columns without a default are catalog updates
-- under a short ACCESS EXCLUSIVE, bounded by lock_timeout; the CHECK is added
-- NOT VALID and validated after; the index is built over no row, since every
-- chain_seq is NULL. Later, a writer's lock holds back other writers, VACUUM and
-- ANALYZE of this table while it lasts (milliseconds), and no reader.
-- Rollback, with the old programs back first:
--   DROP FUNCTION audit_chain_append(text, timestamptz, text, text, text, text,
--     text, text, text, text, text, text, text, text, jsonb, text, text, text,
--     timestamptz, smallint, bigint, text);
--   DROP FUNCTION audit_chain_head();
--   DROP INDEX audit_events_chain_seq_key;
--   ALTER TABLE audit_events DROP CONSTRAINT audit_events_chain_shape;
--   ALTER TABLE audit_events DROP CONSTRAINT audit_events_details_size;
--   GRANT INSERT ON audit_events TO ops_writer;
--   REVOKE ALL ON audit_events FROM audit_verifier;
--   REVOKE CONNECT ON DATABASE unheaded_ops FROM audit_verifier, audit_writer, audit_writer_claude;
--   DROP ROLE audit_verifier; DROP ROLE audit_writer; DROP ROLE audit_writer_claude;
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

-- The floor under every way in, the owner's INSERT too: details that the server
-- cannot write out as text could be stored and never read again, and a check
-- that meets them could not go on. NOT VALID: the rows from before are left as
-- they are, and the check names one it cannot read.
ALTER TABLE audit_events ADD CONSTRAINT audit_events_details_size
    CHECK (octet_length(details::text) <= 1048576) NOT VALID;

CREATE UNIQUE INDEX audit_events_chain_seq_key ON audit_events (chain_seq) WHERE chain_seq IS NOT NULL; -- well:ignore index-not-concurrent built over no row: chain_seq was added above and is NULL in every one

-- The end of the chain, and the lock on it until the transaction ends. Each
-- statement of a VOLATILE function sees what was committed before it, so the
-- read after the lock sees the last writer's row.
CREATE FUNCTION audit_chain_head(OUT head_now BIGINT, OUT head_seq BIGINT, OUT head_hash TEXT)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'the audit chain is written in a read committed transaction, not %', current_setting('transaction_isolation');
    END IF;
    -- A program that stops between the two calls lets go of the lock after three
    -- seconds, before its neighbours give up (5s). It holds until the
    -- transaction ends; a login that means harm can lift it (wiki/Zhen-Audit.md).
    PERFORM set_config('idle_in_transaction_session_timeout', '3s', true);
    LOCK TABLE public.audit_events IN SHARE ROW EXCLUSIVE MODE;
    SELECT e.chain_seq, e.chain_hash INTO head_seq, head_hash
        FROM public.audit_events e WHERE e.chain_seq IS NOT NULL ORDER BY e.chain_seq DESC LIMIT 1;
    IF NOT FOUND THEN
        -- The last version 1 row, by the order its writers followed.
        head_seq := 0;
        SELECT e.hash INTO head_hash FROM public.audit_events e ORDER BY e.occurred_at DESC, e.id DESC LIMIT 1;
        head_hash := coalesce(head_hash, '');
    END IF;
    head_now := (extract(epoch FROM clock_timestamp()) * 1000000)::bigint;
END $$;

-- One row at the end of the chain. It gives the row back as it is stored, for
-- the writer to hold against its hash, and none when there is a row of this id.
CREATE FUNCTION audit_chain_append(
    p_id TEXT, p_occurred_at TIMESTAMPTZ, p_event_type TEXT, p_severity TEXT, p_action TEXT, p_outcome TEXT,
    p_actor_id TEXT, p_actor_type TEXT, p_actor_name TEXT, p_resource_id TEXT, p_resource_type TEXT,
    p_source_ip TEXT, p_source_service TEXT, p_request_id TEXT, p_details JSONB,
    p_previous_hash TEXT, p_hash TEXT, p_signature TEXT,
    p_recorded_at TIMESTAMPTZ, p_hash_version SMALLINT, p_chain_seq BIGINT, p_chain_hash TEXT)
RETURNS SETOF public.audit_events
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    head RECORD;
BEGIN
    SELECT * INTO head FROM public.audit_chain_head();
    IF p_chain_seq IS DISTINCT FROM head.head_seq + 1 OR p_previous_hash IS DISTINCT FROM head.head_hash THEN
        RAISE EXCEPTION 'the audit chain ends at row %: row % does not follow it', head.head_seq, p_chain_seq;
    END IF;
    -- A minute either way for a clock that is set while the transaction runs.
    IF p_recorded_at IS NULL OR p_recorded_at < transaction_timestamp() - interval '1 minute' OR p_recorded_at > clock_timestamp() + interval '1 minute' THEN
        RAISE EXCEPTION 'recorded_at is the server''s to say';
    END IF;
    -- What the check of the chain reads (pkg/audit/chain), and no more: a row it
    -- could not read would stay for ever. pkg/audit/chain.RowOf stays within all
    -- of this whatever an event holds. The numbers come before the length, since
    -- a short one with a large exponent is written out in full.
    IF p_hash_version IS DISTINCT FROM 2::smallint THEN
        RAISE EXCEPTION 'hash version % is not one this function takes', p_hash_version;
    END IF;
    IF p_occurred_at IS NULL OR p_occurred_at < '0001-01-01 00:00:00+00' OR p_occurred_at >= '10000-01-01 00:00:00+00' THEN
        RAISE EXCEPTION 'occurred_at is outside the years 1 to 9999';
    END IF;
    IF octet_length(concat(p_id, p_action, p_actor_id, p_actor_type, p_actor_name, p_resource_id, p_resource_type, p_source_ip, p_source_service, p_request_id, p_signature)) > 65536 THEN
        RAISE EXCEPTION 'the texts of the row are over 64 KiB';
    END IF;
    IF p_details IS NULL OR jsonb_path_exists(p_details, '$.**{41 to last}')
        OR jsonb_path_exists(p_details, '$.** ? (@.type() == "number" && (@ >= 1e41 || @ <= -1e41 || (@ < 1e-41 && @ > -1e-41 && @ != 0)))') THEN
        RAISE EXCEPTION 'details nested deeper than 40, or with a number past 1e41';
    END IF;
    IF octet_length(p_details::text) > 1048576 THEN
        RAISE EXCEPTION 'details are over 1 MiB as text';
    END IF;
    -- Each login is one program's: it cannot speak for another service.
    IF (session_user = 'audit_writer' AND p_source_service IS DISTINCT FROM 'zhen-agentd')
        OR (session_user = 'audit_writer_claude' AND p_source_service IS DISTINCT FROM 'zhen-claude') THEN
        RAISE EXCEPTION '% does not record for this service', session_user;
    END IF;
    IF EXISTS (SELECT 1 FROM public.audit_events e WHERE e.id = p_id) THEN
        RETURN;
    END IF;
    RETURN QUERY INSERT INTO public.audit_events AS e
        (id, occurred_at, event_type, severity, action, outcome, actor_id, actor_type, actor_name, resource_id, resource_type,
         source_ip, source_service, request_id, details, previous_hash, hash, signature, recorded_at, hash_version, chain_seq, chain_hash)
        VALUES (p_id, p_occurred_at, p_event_type, p_severity, p_action, p_outcome, p_actor_id, p_actor_type, p_actor_name, p_resource_id, p_resource_type,
         p_source_ip, p_source_service, p_request_id, p_details, p_previous_hash, p_hash, p_signature, p_recorded_at, p_hash_version, p_chain_seq, p_chain_hash)
        RETURNING e.*;
END $$;

DO $$
DECLARE
    r TEXT;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'audit_verifier') THEN
        CREATE ROLE audit_verifier LOGIN CONNECTION LIMIT 3; -- well:ignore provisioning-in-ledger login roles are made by the ledger (055, 064, 076); the password is set on the host
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'audit_writer') THEN
        CREATE ROLE audit_writer LOGIN CONNECTION LIMIT 4; -- well:ignore provisioning-in-ledger login roles are made by the ledger (055, 064, 076); the password is set on the host
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'audit_writer_claude') THEN
        CREATE ROLE audit_writer_claude LOGIN CONNECTION LIMIT 6; -- well:ignore provisioning-in-ledger login roles are made by the ledger (055, 064, 076); the password is set on the host
    END IF;
    -- The functions act with their owner's rights: the table's owner, not the
    -- superuser this file runs as.
    SELECT tableowner INTO r FROM pg_tables WHERE schemaname = 'public' AND tablename = 'audit_events';
    EXECUTE format('ALTER FUNCTION audit_chain_head() OWNER TO %I', r);
    EXECUTE format('ALTER FUNCTION audit_chain_append(text, timestamptz, text, text, text, text, text, text, text, text, text, text, text, text, jsonb, text, text, text, timestamptz, smallint, bigint, text) OWNER TO %I', r);
END $$;

-- Roles of these names that were there before are brought down to plain logins.
ALTER ROLE audit_verifier LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS; -- well:ignore provisioning-in-ledger attributes only, of a role this file makes; no password, no grant
ALTER ROLE audit_writer LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS; -- well:ignore provisioning-in-ledger attributes only, of a role this file makes; no password, no grant
ALTER ROLE audit_writer_claude LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS; -- well:ignore provisioning-in-ledger attributes only, of a role this file makes; no password, no grant

-- 022 gave ops_writer INSERT, and with it dashboard-backend, Sword, the chaos
-- controller and whoever else logs in so. Nobody inserts now: a program from
-- before this file is refused ("permission denied for table audit_events").
REVOKE INSERT ON audit_events FROM ops_writer;

GRANT CONNECT ON DATABASE unheaded_ops TO audit_verifier, audit_writer, audit_writer_claude;
GRANT SELECT ON audit_events TO audit_verifier;

REVOKE ALL ON FUNCTION audit_chain_head() FROM PUBLIC;
REVOKE ALL ON FUNCTION audit_chain_append(text, timestamptz, text, text, text, text, text, text, text, text, text, text, text, text, jsonb, text, text, text, timestamptz, smallint, bigint, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION audit_chain_head() TO audit_writer, audit_writer_claude;
GRANT EXECUTE ON FUNCTION audit_chain_append(text, timestamptz, text, text, text, text, text, text, text, text, text, text, text, text, jsonb, text, text, text, timestamptz, smallint, bigint, text) TO audit_writer, audit_writer_claude;
