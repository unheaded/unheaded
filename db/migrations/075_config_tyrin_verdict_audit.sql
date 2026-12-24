-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: Tyrin's audit table (ADR-113 R8), in unheaded_config, schema
-- tyrin (065, 066). Run as the superuser (MANIFEST flag), like 066: the
-- objects go to tyrin_owner.
--
-- Who changed which verdict, and when, written by the database, not by the
-- service:
--   verdict_audit         one row per row of tyrin.verdict, added by a trigger
--                         in the transaction that adds the verdict. If the
--                         audit row cannot be written, the verdict is not.
--   who                   actor is the verdict's decided_by: the subject the
--                         service authenticated. auth_method and actor_roles
--                         are what the service says of that login in the
--                         transaction (set_config('tyrin.auth_method', ..,
--                         true), 'tyrin.actor_roles'); a writer that says
--                         nothing (a binary from before this file, psql by
--                         hand) is recorded as 'unknown'. db_role is the login
--                         role of the session, which no writer chooses.
--   whose word it is      actor, auth_method and actor_roles are the service's:
--                         whoever holds tyrin_svc's login can record a verdict
--                         under any name. at, db_role and the verdict before
--                         are the database's own.
--   when                  at is the Well's clock, not the service's.
--   which                 verdict_id, component_id, the verdict before (NULL:
--                         there was none) and after, and whether the note
--                         changed. The note itself stays in tyrin.verdict.
--   tyrin_svc             may read the table and nothing else: it has no
--                         INSERT, so it cannot write an audit row of its own,
--                         and it owns nothing, so it cannot drop the trigger.
--   append-only           UPDATE, DELETE and TRUNCATE are refused for
--                         everyone, the owner included (015, 016, 066).
-- Rows from before this file get one audit row each, marked 'backfill': who
-- and when are the verdict row's own decided_by and decided_at.
--
-- Rows are never removed: the audit class keeps 455 days at least (ADR-092),
-- and no role may delete here. The table grows by one short row per verdict.
--
-- Lock plan: a new table, two functions, and one trigger on tyrin.verdict
-- (CREATE TRIGGER holds SHARE ROW EXCLUSIVE on it until commit: a verdict
-- written at that moment waits, a read does not). The backfill reads
-- tyrin.verdict once. Re-runnable. Rollback, as a superuser:
--   DROP TRIGGER verdict_audit_insert ON tyrin.verdict;
--   DROP TABLE tyrin.verdict_audit;
--   DROP FUNCTION tyrin.verdict_audit_write(), tyrin.verdict_audit_append_only();

CREATE TABLE IF NOT EXISTS tyrin.verdict_audit (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at           timestamptz NOT NULL DEFAULT now(),
    verdict_id   bigint      NOT NULL UNIQUE REFERENCES tyrin.verdict(id),
    component_id text        NOT NULL REFERENCES tyrin.component(id),
    old_verdict  text        CHECK (old_verdict IN ('', 'keep', 'replace', 'cut')),
    new_verdict  text        NOT NULL CHECK (new_verdict IN ('', 'keep', 'replace', 'cut')),
    note_changed boolean     NOT NULL,
    actor        text        NOT NULL CHECK (char_length(actor) BETWEEN 1 AND 255),
    auth_method  text        NOT NULL CHECK (char_length(auth_method) BETWEEN 1 AND 32),
    actor_roles  text        NOT NULL DEFAULT '' CHECK (char_length(actor_roles) <= 255),
    db_role      text        NOT NULL CHECK (char_length(db_role) BETWEEN 1 AND 63)
);
CREATE INDEX IF NOT EXISTS verdict_audit_component_id ON tyrin.verdict_audit (component_id, id);

-- SECURITY DEFINER: the function writes as its owner (tyrin_owner, below), so
-- the service needs no INSERT on the audit table. session_user is still the
-- login that wrote the verdict. A setting that was never set reads NULL, one
-- left over from an earlier transaction reads ''.
-- pg_temp is named, and last: left out, it is searched first for a type, and a
-- login with TEMP could put a domain called "text" there and run its check as
-- the owner.
CREATE OR REPLACE FUNCTION tyrin.verdict_audit_write() RETURNS trigger
    LANGUAGE plpgsql
    SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    prev_verdict text;
    prev_note    text;
    had_prev     boolean;
BEGIN
    SELECT v.verdict, v.note INTO prev_verdict, prev_note
      FROM tyrin.verdict v
     WHERE v.component_id = NEW.component_id AND v.id < NEW.id
     ORDER BY v.id DESC
     LIMIT 1;
    had_prev := FOUND;
    INSERT INTO tyrin.verdict_audit
        (verdict_id, component_id, old_verdict, new_verdict, note_changed, actor, auth_method, actor_roles, db_role)
    VALUES
        (NEW.id, NEW.component_id, prev_verdict, NEW.verdict,
         CASE WHEN had_prev THEN prev_note IS DISTINCT FROM NEW.note ELSE NEW.note <> '' END,
         NEW.decided_by,
         left(coalesce(nullif(current_setting('tyrin.auth_method', true), ''), 'unknown'), 32),
         left(coalesce(current_setting('tyrin.actor_roles', true), ''), 255),
         session_user);
    RETURN NULL;
END
$$;

DROP TRIGGER IF EXISTS verdict_audit_insert ON tyrin.verdict;
CREATE TRIGGER verdict_audit_insert
    AFTER INSERT ON tyrin.verdict
    FOR EACH ROW EXECUTE FUNCTION tyrin.verdict_audit_write();

CREATE OR REPLACE FUNCTION tyrin.verdict_audit_append_only() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RAISE EXCEPTION 'tyrin.verdict_audit is append-only: % refused', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

DROP TRIGGER IF EXISTS verdict_audit_no_update_delete ON tyrin.verdict_audit;
CREATE TRIGGER verdict_audit_no_update_delete
    BEFORE UPDATE OR DELETE ON tyrin.verdict_audit
    FOR EACH ROW EXECUTE FUNCTION tyrin.verdict_audit_append_only();
DROP TRIGGER IF EXISTS verdict_audit_no_truncate ON tyrin.verdict_audit;
CREATE TRIGGER verdict_audit_no_truncate
    BEFORE TRUNCATE ON tyrin.verdict_audit
    FOR EACH STATEMENT EXECUTE FUNCTION tyrin.verdict_audit_append_only();

-- The verdicts recorded before this file: one row each, in their order. A
-- second run adds nothing (verdict_id is unique).
INSERT INTO tyrin.verdict_audit
    (at, verdict_id, component_id, old_verdict, new_verdict, note_changed, actor, auth_method, db_role)
SELECT v.decided_at, v.id, v.component_id,
       lag(v.verdict) OVER w, v.verdict,
       CASE WHEN lag(v.id) OVER w IS NULL THEN v.note <> '' ELSE lag(v.note) OVER w IS DISTINCT FROM v.note END,
       v.decided_by, 'backfill', session_user
  FROM tyrin.verdict v
WINDOW w AS (PARTITION BY v.component_id ORDER BY v.id)
 ORDER BY v.id
ON CONFLICT (verdict_id) DO NOTHING;

ALTER TABLE tyrin.verdict_audit OWNER TO tyrin_owner;
ALTER FUNCTION tyrin.verdict_audit_write() OWNER TO tyrin_owner;
ALTER FUNCTION tyrin.verdict_audit_append_only() OWNER TO tyrin_owner;
REVOKE ALL ON tyrin.verdict_audit FROM PUBLIC;
REVOKE ALL ON FUNCTION tyrin.verdict_audit_write() FROM PUBLIC;
REVOKE ALL ON FUNCTION tyrin.verdict_audit_append_only() FROM PUBLIC;

GRANT SELECT ON tyrin.verdict_audit TO tyrin_svc;
