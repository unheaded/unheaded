-- SPDX-License-Identifier: GPL-3.0-or-later
-- The Well — expectation_findings, the record of expected signals that
-- stayed missing (ADR-116 R9; S-MONITOR-MONITORS Phase 7), cluster-level and
-- unheaded_ops.
--
-- A host's warden says what is missing now, in a status file. The compliance
-- collector reads that file with the probe expectations-present
-- (pkg/compliance/crosswalk/collect/expectations.go) and, when its
-- environment holds this record's own login, appends here what it read
-- (pkg/compliance/well/expectations.go):
--
--   lasting    a signal was missing for longer than its own row's
--              max_silence: when the warden first saw it missing, the window,
--              and the registry's sentence of what its absence means
--   cleared    a later reading found that signal present again
--   withdrawn  a later reading found its row no longer owed (planned, waived,
--              off, waiting for a manual start, or out of the registry) while
--              the finding was open: it did not come back
--
-- One finding is (host, signal, first_seen); it is open while it has a
-- lasting row and no closing one.
--
-- What the record is, and what it is not:
--   - As fine as the collector's rounds (two hours on west). A finding that
--     outlives its window and clears between two rounds leaves NO row; it is
--     in the warden's journal only. No row is not "nothing was missing".
--   - Written only while a control of the catalog names the probe and the
--     collector holds the login below. Before that the table is empty.
--   - No better than its witness: the warden's account writes the status
--     file, and a file that says "present" closes a finding.
--   - host is the host of the warden that watched, not the signal's own:
--     west's warden answers for the Pi-hole's and the LAN's rows, so a row
--     may say host west and signal pihole/....
--   - One login writes for every host: a row for another host by the same
--     login cannot be refused here.
--   - What a row holds is the registry's own text and the warden's times: a
--     signal id, a kind, the absence sentence, a window. Never a reason, a
--     log line, or anything a unit or a service said (the probe leaves those
--     on the host), and no address (the registry refuses one in a signal id,
--     and so does the table).
--
-- Held by the table itself:
--   - id and recorded_at are the server's: the writer's grant names the
--     other columns only, and a trigger sets recorded_at whoever inserts;
--   - seen_at lies within a day before and ten minutes after recorded_at, so
--     history cannot be written after the fact or ahead of time; first_seen
--     is finite and not after seen_at;
--   - a lasting row has outlived its window; none is taken for a signal
--     whose finding is still open;
--   - a closing row needs the lasting row of that very finding, seen before
--     it, and a finding has one closing row at most;
--   - kind is the signal's own middle part.
--
-- Append-only BY TRIGGER, as 015/039: an UPDATE, DELETE or TRUNCATE is
-- refused for every role while the triggers are on; a cleared finding is a
-- new row, never an edit. The owner (well_ops_owner) and a superuser can
-- still switch a trigger off, set session_replication_role, or drop the
-- table: that is a schema change no ledger row shows, and the backups and
-- the server's log are what would show it. No login of a program can.
-- Retention class expectation-findings (compliance/retention/classes.yaml):
-- the audit class's 455 days, partition check only, no row is ever deleted.
--
-- Roles: owner well_ops_owner. expectation_recorder: a login of its own for
-- this one record (connection limit 2), INSERT on the eight columns a
-- reading gives and SELECT on the view of open findings, nothing else: not
-- the table, no other table, no sequence. ops_writer, the login six programs
-- share, holds nothing here. ops_reader reads. retention_runner reads
-- seen_at alone, for the partition check. No password here: db/init.sh and
-- scripts/well/set-role-passwords.sh set it from EXPECTATION_RECORDER_PASSWORD.
--
-- Applied twice (MANIFEST), like 048: in `postgres` it creates the login
-- role and grants CONNECT; in unheaded_ops it creates the table, its two
-- functions, the view and the grants. Every statement sits in a DO block
-- that checks the database, so each application does only its half.
--
-- Access paths: the writer reads one host's open findings through the view
-- (the index of the unique constraint, host first; a few rows); people read
-- by time (expectation_findings_seen_idx). A handful of rows a week at the
-- registry's size.
--
-- Lock plan: a new role, a new table, two functions and a view; no lock on
-- anything that exists. Rollback: take EXPECTATION_RECORDER_PASSWORD out of
-- the collector's environment (it then writes nothing here), and while the
-- table is empty a later numbered migration drops the view, the table, the
-- functions and the role; with rows they are history, and stay.
-- Proof: scripts/well/test-expectation-findings.sh (throwaway server).

SET lock_timeout = '5s';

DO $$
BEGIN
    IF current_database() = 'postgres' THEN
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'expectation_recorder') THEN
            CREATE ROLE expectation_recorder LOGIN CONNECTION LIMIT 2; -- well:ignore provisioning-in-ledger a login for one record, as 048's log_writer
        END IF;
        GRANT CONNECT ON DATABASE unheaded_ops TO expectation_recorder;
    END IF;
END $$;

DO $$
BEGIN
    IF current_database() = 'unheaded_ops' THEN
        CREATE TABLE expectation_findings (
            id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
            -- The forms pkg/expectations gives a host, a signal and a kind.
            host            TEXT NOT NULL CHECK (host ~ '^[a-z0-9][a-z0-9-]{0,31}$'),
            signal          TEXT NOT NULL
                CHECK (signal ~ '^[a-z0-9][a-z0-9-]{0,31}/[a-z][a-z-]{0,15}/[A-Za-z0-9][A-Za-z0-9@._-]{0,63}$'
                       AND signal !~ '[0-9]{1,3}(\.[0-9]{1,3}){3}'),
            kind            TEXT NOT NULL CHECK (kind ~ '^[a-z][a-z-]{0,15}$'),
            event           TEXT NOT NULL CHECK (event IN ('lasting', 'cleared', 'withdrawn')),
            first_seen      TIMESTAMPTZ NOT NULL CHECK (isfinite(first_seen)),
            -- The warden's cycle in which the collector saw the event.
            seen_at         TIMESTAMPTZ NOT NULL CHECK (isfinite(seen_at)),
            window_seconds  INTEGER NOT NULL CHECK (window_seconds >= 0),
            -- One line of text, as the registry holds it (OneLine).
            absence         TEXT NOT NULL
                CHECK (length(absence) BETWEEN 1 AND 300 AND absence !~ '[[:cntrl:]]'
                       AND absence !~ U&'[\0085\2028\2029]'),
            recorded_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
            CONSTRAINT expectation_findings_once UNIQUE (host, signal, first_seen, event),
            CONSTRAINT expectation_findings_kind CHECK (kind = split_part(signal, '/', 2)),
            CONSTRAINT expectation_findings_order CHECK (seen_at >= first_seen),
            CONSTRAINT expectation_findings_outlived
                CHECK (event <> 'lasting' OR extract(epoch FROM seen_at) - extract(epoch FROM first_seen) > window_seconds),
            -- Seen close to when it was written down: at most a day before
            -- (a round reads a file of minutes), ten minutes after (clocks).
            CONSTRAINT expectation_findings_seen_now
                CHECK (extract(epoch FROM seen_at) BETWEEN extract(epoch FROM recorded_at) - 86400
                                                       AND extract(epoch FROM recorded_at) + 600)
        );

        CREATE INDEX expectation_findings_seen_idx ON expectation_findings (seen_at DESC);
        -- A finding is closed once: cleared or withdrawn, never both.
        CREATE UNIQUE INDEX expectation_findings_closed_once ON expectation_findings (host, signal, first_seen)
            WHERE event IN ('cleared', 'withdrawn');

        -- Before every insert: the arrival time is the server's whoever
        -- writes; a lasting row is not taken for a signal whose finding is
        -- open; a closing row needs its lasting row, seen before it. An
        -- event that is none of the three is left to the column's CHECK.
        -- SECURITY DEFINER: the writer may not read the table, and this
        -- reads it as its owner. pg_temp last, so no temporary object of the
        -- caller's stands in for a name used here.
        CREATE FUNCTION expectation_findings_hold() RETURNS trigger
            LANGUAGE plpgsql SECURITY DEFINER
            SET search_path = pg_catalog, pg_temp
        AS $fn$
        BEGIN
            NEW.recorded_at := pg_catalog.now();
            IF NEW.event = 'lasting' THEN
                IF EXISTS (
                    SELECT 1 FROM public.expectation_findings l
                    WHERE l.host = NEW.host AND l.signal = NEW.signal AND l.event = 'lasting'
                      AND NOT EXISTS (
                        SELECT 1 FROM public.expectation_findings c
                        WHERE c.host = l.host AND c.signal = l.signal AND c.first_seen = l.first_seen
                          AND c.event IN ('cleared', 'withdrawn'))
                ) THEN
                    RAISE EXCEPTION 'expectation_findings: % has an open finding on %: one a signal', NEW.signal, NEW.host
                        USING ERRCODE = 'unique_violation', CONSTRAINT = 'expectation_findings_one_open';
                END IF;
            ELSIF NEW.event IN ('cleared', 'withdrawn') AND NOT EXISTS (
                SELECT 1 FROM public.expectation_findings l
                WHERE l.host = NEW.host AND l.signal = NEW.signal AND l.first_seen = NEW.first_seen
                  AND l.event = 'lasting' AND l.seen_at < NEW.seen_at
            ) THEN
                RAISE EXCEPTION 'expectation_findings: a % row needs the lasting row of that finding, seen before it', NEW.event
                    USING ERRCODE = 'check_violation', CONSTRAINT = 'expectation_findings_closes_one';
            END IF;
            RETURN NEW;
        END $fn$;
        REVOKE ALL ON FUNCTION expectation_findings_hold() FROM PUBLIC;

        CREATE TRIGGER trg_expectation_findings_hold
            BEFORE INSERT ON expectation_findings
            FOR EACH ROW EXECUTE FUNCTION expectation_findings_hold();
        CREATE TRIGGER trg_expectation_findings_append_only
            BEFORE UPDATE OR DELETE ON expectation_findings
            FOR EACH ROW EXECUTE FUNCTION well_append_only();
        CREATE TRIGGER trg_expectation_findings_no_truncate
            BEFORE TRUNCATE ON expectation_findings
            FOR EACH STATEMENT EXECUTE FUNCTION well_append_only();

        -- For people with psql, and for the writer: the findings still open.
        CREATE VIEW expectation_findings_open AS
        SELECT l.host, l.signal, l.kind, l.first_seen, l.seen_at, l.window_seconds, l.absence
        FROM expectation_findings l
        WHERE l.event = 'lasting'
          AND NOT EXISTS (
            SELECT 1 FROM expectation_findings c
            WHERE c.host = l.host AND c.signal = l.signal AND c.first_seen = l.first_seen
              AND c.event IN ('cleared', 'withdrawn')
        );

        COMMENT ON TABLE expectation_findings IS
            'Expected signals that stayed missing past their window (ADR-116 R9), appended by the compliance collector from each host''s warden status file. As fine as the collector''s rounds (two hours): a finding that clears between two rounds leaves no row, and no row is not "nothing was missing". Written only while a control names the probe and the collector holds expectation_recorder''s login. Append-only by trigger: the owner and a superuser can switch that off.';
        COMMENT ON COLUMN expectation_findings.host IS 'The host of the warden that watched, not the signal''s own: west''s warden answers for pihole/ and lan/ rows.';
        COMMENT ON COLUMN expectation_findings.seen_at IS 'The end of the warden''s cycle in which the collector saw the event: for cleared and withdrawn, up to one round after the fact.';
        COMMENT ON COLUMN expectation_findings.recorded_at IS 'The server''s clock at the insert; no writer can set it.';

        GRANT INSERT (host, signal, kind, event, first_seen, seen_at, window_seconds, absence)
            ON expectation_findings TO expectation_recorder;
        GRANT SELECT ON expectation_findings_open TO expectation_recorder;
        GRANT SELECT ON expectation_findings, expectation_findings_open TO ops_reader;
        GRANT SELECT (seen_at) ON expectation_findings TO retention_runner;
    END IF;
END $$;
