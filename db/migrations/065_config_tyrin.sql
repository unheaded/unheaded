-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: Tyrin, the third-party verdicts register (ADR-113), in
-- unheaded_config. 062 and 064 are on the executor branch.
--
-- Shape (ADR-113 R2, the Well's first per-application schema):
--   schema tyrin        owned by the NOLOGIN role tyrin_owner. No grant to
--                         PUBLIC, ops_reader, the retention runner or anyone
--                         else: every other reader goes through the service.
--   tyrin_svc           the only login role. It upserts the catalog it ships
--                         with (component, recommendation) and appends
--                         verdicts. It cannot UPDATE, DELETE or TRUNCATE a
--                         verdict, and does not own the table, so it cannot
--                         disable the append-only trigger either.
--   component             one row per inventory item (Item.ID).
--   recommendation        the rubric's recommendation per item and rubric date.
--   verdict               append-only; the latest row (highest id) per item
--                         wins; verdict '' is a cleared verdict.
--   current_verdict       the latest row per item.
-- scan, occurrence and finding (the draft's drift and enrichment tables) are
-- not created: nothing writes them yet, and they come with what does.
--
-- No password here: db/init.sh and scripts/well/set-role-passwords.sh set it
-- from TYRIN_WELL_PASSWORD (W-07). Connection limit 3: the service opens at
-- most 2 (WELL_MAX_OPEN_CONNS=2 in its unit; THE_WELL_OPERATIONS.md budget).
--
-- Lock plan: new roles, a new schema and new tables; nothing existing is
-- touched. Rollback, as a superuser: DROP SCHEMA tyrin CASCADE; REVOKE
-- CONNECT ON DATABASE unheaded_config FROM tyrin_svc; DROP ROLE tyrin_svc;
-- DROP ROLE tyrin_owner.

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'tyrin_owner') THEN
        CREATE ROLE tyrin_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'tyrin_svc') THEN
        CREATE ROLE tyrin_svc LOGIN CONNECTION LIMIT 3;
    END IF;
END $$;

GRANT CONNECT ON DATABASE unheaded_config TO tyrin_svc;

CREATE SCHEMA IF NOT EXISTS tyrin AUTHORIZATION tyrin_owner;
REVOKE ALL ON SCHEMA tyrin FROM PUBLIC;

CREATE TABLE IF NOT EXISTS tyrin.component (
    id         text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 200), -- well:ignore text-surrogate-pk the inventory ID (Ecosystem_name) is the natural key; recommendation and verdict rows name it
    section    text NOT NULL,
    name       text NOT NULL,
    audit_note text
);

CREATE TABLE IF NOT EXISTS tyrin.recommendation (
    component_id text NOT NULL REFERENCES tyrin.component(id),
    rubric       date NOT NULL,
    verdict      text NOT NULL CHECK (verdict IN ('keep', 'replace', 'cut')),
    tier         text NOT NULL CHECK (tier IN ('T1', 'T2', 'T3', 'T4')),
    reason       text NOT NULL,
    PRIMARY KEY (component_id, rubric)
);

-- Bounds as in cmd/tyrin/internal/verdict (MaxNoteRunes, MaxByRunes).
CREATE TABLE IF NOT EXISTS tyrin.verdict (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    component_id text        NOT NULL REFERENCES tyrin.component(id),
    verdict      text        NOT NULL CHECK (verdict IN ('', 'keep', 'replace', 'cut')),
    note         text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 1000),
    decided_by   text        NOT NULL CHECK (char_length(decided_by) BETWEEN 1 AND 255),
    decided_at   timestamptz NOT NULL
);
-- "Latest wins" is latest inserted: the service takes one advisory lock for
-- every insert, so id order is commit order.
CREATE INDEX IF NOT EXISTS verdict_component_id ON tyrin.verdict (component_id, id);

CREATE OR REPLACE VIEW tyrin.current_verdict AS
    SELECT DISTINCT ON (component_id) component_id, verdict, note, decided_by, decided_at
    FROM tyrin.verdict
    ORDER BY component_id, id DESC;

CREATE OR REPLACE FUNCTION tyrin.verdict_append_only() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog
AS $$
BEGIN
    RAISE EXCEPTION 'tyrin.verdict is append-only: % refused', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

DROP TRIGGER IF EXISTS verdict_no_update_delete ON tyrin.verdict;
CREATE TRIGGER verdict_no_update_delete
    BEFORE UPDATE OR DELETE ON tyrin.verdict
    FOR EACH ROW EXECUTE FUNCTION tyrin.verdict_append_only();
DROP TRIGGER IF EXISTS verdict_no_truncate ON tyrin.verdict;
CREATE TRIGGER verdict_no_truncate
    BEFORE TRUNCATE ON tyrin.verdict
    FOR EACH STATEMENT EXECUTE FUNCTION tyrin.verdict_append_only();

ALTER TABLE tyrin.component OWNER TO tyrin_owner;
ALTER TABLE tyrin.recommendation OWNER TO tyrin_owner;
ALTER TABLE tyrin.verdict OWNER TO tyrin_owner;
ALTER VIEW tyrin.current_verdict OWNER TO tyrin_owner;
ALTER FUNCTION tyrin.verdict_append_only() OWNER TO tyrin_owner;
REVOKE ALL ON ALL TABLES IN SCHEMA tyrin FROM PUBLIC;
REVOKE ALL ON FUNCTION tyrin.verdict_append_only() FROM PUBLIC;

GRANT USAGE ON SCHEMA tyrin TO tyrin_svc;
GRANT SELECT, INSERT, UPDATE ON tyrin.component, tyrin.recommendation TO tyrin_svc;
GRANT SELECT, INSERT ON tyrin.verdict TO tyrin_svc;
GRANT SELECT ON tyrin.current_verdict TO tyrin_svc;
