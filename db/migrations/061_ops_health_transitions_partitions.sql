-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: service_health_transitions by month, unheaded_ops (ERDA 5.4,
-- retention policy v1 §11; the ages ratified 2026-11-24).
--
-- Transitions are append-only (015): rows are never deleted, so a 90-day
-- online age needs partitions that can be detached and archived. A month is
-- detached when all of it is past the age, so a row stays online between 90
-- and 121 days.
--
-- Shape:
--   PARTITION BY RANGE (transition_at), one partition per UTC month named
--                        service_health_transitions_pYYYYMM, from October
--                        2026 (the first row is of 2026-10-18) to December
--                        2027. well-retention's partition check says when
--                        fewer than 90 days are left; more months are a later
--                        migration.
--   _default             takes a row outside those months. The bridge writes
--                        a reporter's own timestamp in the same transaction
--                        as service_health_current, so refusing a row would
--                        lose the current state as well (048 refuses; its
--                        writer counts). The check says when it is not empty.
--   PRIMARY KEY          (id, transition_at): the key must hold the partition
--                        column. id keeps its sequence, so it stays unique in
--                        practice; nothing refers to it.
--   transition_at        NOT NULL now (no row is null; every writer sets it or
--                        takes the default).
--   indexes              the three of 004, unchanged.
--   triggers             015's: the row trigger is cloned to every partition;
--                        TRUNCATE's is per statement and is not, so each
--                        partition gets its own. A detached partition loses
--                        the cloned row trigger: whoever detaches one for the
--                        archive puts it back.
--
-- Writer and readers: 015 and 043's grants, restated on the new parent.
-- retention_runner also reads transition_at on _default, to see that it is
-- empty. No role is granted a partition; backups read through
-- pg_read_all_data (023).
--
-- Access paths: pkg/database/bridge.go and health.go read one service's last
-- rows, ORDER BY transition_at DESC LIMIT; well-retention reads min().
--
-- Lock plan: one DO block, so it is one transaction also where the file is
-- applied without one (db/init.sh). ACCESS EXCLUSIVE on the old table, taken first
-- under lock_timeout, while its rows are copied (144 on 2026-11-24). The copy
-- is compared with the original in both directions before the original is
-- dropped; a difference aborts the whole migration. Refused above 100,000
-- rows: a copy that long under the lock needs another plan.
-- Rollback: a later numbered migration copies the rows back into a plain
-- table the same way; before commit, any error leaves the old table as it was.
-- Proof: scripts/well/test-health-partitions.sh (throwaway server).

SET lock_timeout = '5s';

DO $mig$
DECLARE
    n BIGINT;
    m    DATE;
    part TEXT;
    diff BIGINT;
BEGIN
    LOCK TABLE service_health_transitions IN ACCESS EXCLUSIVE MODE;

    SELECT count(*) INTO n FROM service_health_transitions;
    IF n > 100000 THEN
        RAISE EXCEPTION 'service_health_transitions has % rows: too many to copy under the lock', n;
    END IF;

    ALTER TABLE service_health_transitions RENAME TO service_health_transitions_old;
    ALTER INDEX service_health_transitions_pkey RENAME TO service_health_transitions_old_pkey;
    ALTER INDEX idx_health_transitions_service RENAME TO idx_health_transitions_old_service;
    ALTER INDEX idx_health_transitions_at RENAME TO idx_health_transitions_old_at;
    ALTER INDEX idx_health_transitions_new_status RENAME TO idx_health_transitions_old_new_status;

    CREATE TABLE service_health_transitions (
        id               BIGINT NOT NULL DEFAULT nextval('service_health_transitions_id_seq'),
        service_name     VARCHAR(50) NOT NULL,
        host             VARCHAR(50) NOT NULL DEFAULT 'west',
        old_status       VARCHAR(10) NOT NULL,
        new_status       VARCHAR(10) NOT NULL,
        response_time_ms INTEGER,
        reason           TEXT DEFAULT '',
        details          JSONB DEFAULT '{}',
        transition_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
        CONSTRAINT service_health_transitions_pkey PRIMARY KEY (id, transition_at)
    ) PARTITION BY RANGE (transition_at);

    CREATE INDEX idx_health_transitions_service ON service_health_transitions (service_name, host);
    CREATE INDEX idx_health_transitions_at ON service_health_transitions (transition_at DESC);
    CREATE INDEX idx_health_transitions_new_status ON service_health_transitions (new_status);

    -- Cloned to every partition, present and later.
    CREATE TRIGGER trg_service_health_transitions_append_only
        BEFORE UPDATE OR DELETE ON service_health_transitions
        FOR EACH ROW EXECUTE FUNCTION well_append_only();
    CREATE TRIGGER trg_service_health_transitions_no_truncate
        BEFORE TRUNCATE ON service_health_transitions
        FOR EACH STATEMENT EXECUTE FUNCTION well_append_only();

    FOR m IN SELECT g::date FROM generate_series(TIMESTAMP '2026-10-01', TIMESTAMP '2027-12-01', INTERVAL '1 month') AS g LOOP
        part := 'service_health_transitions_p' || to_char(m, 'YYYYMM');
        EXECUTE format('CREATE TABLE %I PARTITION OF service_health_transitions FOR VALUES FROM (%L) TO (%L)',
            part, m::text || ' 00:00:00+00', (m + INTERVAL '1 month')::date::text || ' 00:00:00+00');
        EXECUTE format('CREATE TRIGGER trg_no_truncate BEFORE TRUNCATE ON %I FOR EACH STATEMENT EXECUTE FUNCTION well_append_only()', part);
    END LOOP;

    CREATE TABLE service_health_transitions_default PARTITION OF service_health_transitions DEFAULT;
    CREATE TRIGGER trg_no_truncate BEFORE TRUNCATE ON service_health_transitions_default
        FOR EACH STATEMENT EXECUTE FUNCTION well_append_only();

    INSERT INTO service_health_transitions
           (id, service_name, host, old_status, new_status, response_time_ms, reason, details, transition_at)
    SELECT  id, service_name, host, old_status, new_status, response_time_ms, reason, details, transition_at
      FROM service_health_transitions_old;

    SELECT count(*) INTO diff FROM (
        (SELECT * FROM service_health_transitions_old EXCEPT ALL SELECT * FROM service_health_transitions)
        UNION ALL
        (SELECT * FROM service_health_transitions EXCEPT ALL SELECT * FROM service_health_transitions_old)) d;
    IF diff <> 0 THEN
        RAISE EXCEPTION 'the copy differs from service_health_transitions in % rows', diff;
    END IF;

    ALTER SEQUENCE service_health_transitions_id_seq OWNED BY service_health_transitions.id;
    DROP TABLE service_health_transitions_old;

    GRANT SELECT, INSERT ON service_health_transitions TO ops_writer;
    GRANT SELECT ON service_health_transitions TO ops_reader;
    GRANT SELECT (transition_at) ON service_health_transitions TO retention_runner;
    GRANT SELECT (transition_at) ON service_health_transitions_default TO retention_runner;
END $mig$;
