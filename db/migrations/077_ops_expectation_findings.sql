-- SPDX-License-Identifier: GPL-3.0-or-later
-- The Well — expectation_findings, the record of expected signals that
-- stayed missing (ADR-116 R9; S-MONITOR-MONITORS Phase 7), unheaded_ops.
--
-- A host's warden says what is missing now, in a status file. The compliance
-- collector reads that file with the probe expectations-present
-- (pkg/compliance/crosswalk/collect/expectations.go) and, when its
-- environment names the ops writer, appends here what it read
-- (pkg/compliance/well/expectations.go), as it ingests the apply journal:
--
--   lasting    a signal was missing for longer than its own row's
--              max_silence: when the warden first saw it missing, the window,
--              and the registry's sentence of what its absence means
--   cleared    a later reading found that signal no longer missing
--   withdrawn  a later reading found its row gone from what the warden
--              looks at (planned, waived, off, or out of the registry) while
--              the finding was open: it did not come back, it stopped being
--              owed
--
-- One finding is (host, signal, first_seen); it is open while it has a
-- lasting row and no closing one. What a row holds is the registry's own
-- text and the warden's times: a signal id, a kind, the absence sentence, a
-- window. Never a reason, a log line, or anything a unit or a service said
-- (the probe cuts those away on the host), and no address beyond what a
-- signal id names (the registry refuses one there).
--
-- Append-only by trigger, as 015/039: an UPDATE, DELETE or TRUNCATE is
-- refused even for the owner; a cleared finding is a new row, never an edit.
-- Retention class expectation-findings (compliance/retention/classes.yaml):
-- the audit class's 455 days, partition check only, no row is ever deleted.
-- A handful of rows a week at the registry's size.
--
-- Writer: ops_writer (SELECT, INSERT), the login the collector already uses
-- for the apply journal; no new role and no new credential. Reader:
-- ops_reader. retention_runner reads seen_at alone, for the partition
-- check. Owner: well_ops_owner (the runner SET ROLEs to it).
--
-- Access paths: the writer reads one host's open findings (the index of
-- the unique constraint, host first; a few rows); people read by time
-- (expectation_findings_seen_idx). event has three values and gets no index
-- of its own (W-14).
--
-- Lock plan: one new table and one view, no lock on anything that exists.
-- Rollback: stop setting WELL_OPS_PASSWORD for the collector (it then
-- writes nothing here), and while the table is empty a later numbered
-- migration drops the view and the table; with rows they are history, and
-- stay. Proof: scripts/well/test-expectation-findings.sh (throwaway server).

CREATE TABLE expectation_findings (
    id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- The forms pkg/expectations gives a host, a signal and a kind.
    host            TEXT NOT NULL CHECK (host ~ '^[a-z0-9][a-z0-9-]{0,31}$'),
    signal          TEXT NOT NULL CHECK (signal ~ '^[a-z0-9][a-z0-9-]{0,31}/[a-z][a-z-]{0,15}/[A-Za-z0-9][A-Za-z0-9@._-]{0,63}$'),
    kind            TEXT NOT NULL CHECK (kind ~ '^[a-z][a-z-]{0,15}$'),
    event           TEXT NOT NULL CHECK (event IN ('lasting', 'cleared', 'withdrawn')),
    first_seen      TIMESTAMPTZ NOT NULL,
    -- The warden's cycle in which the collector saw the event: for lasting,
    -- past first_seen by more than the window.
    seen_at         TIMESTAMPTZ NOT NULL CHECK (seen_at >= first_seen),
    window_seconds  INTEGER NOT NULL CHECK (window_seconds >= 0),
    absence         TEXT NOT NULL CHECK (length(absence) BETWEEN 1 AND 300 AND absence !~ '[[:cntrl:]]'),
    recorded_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT expectation_findings_once UNIQUE (host, signal, first_seen, event),
    CONSTRAINT expectation_findings_outlived
        CHECK (event <> 'lasting' OR extract(epoch FROM seen_at) - extract(epoch FROM first_seen) > window_seconds)
);

CREATE INDEX expectation_findings_seen_idx ON expectation_findings (seen_at DESC);

CREATE OR REPLACE TRIGGER trg_expectation_findings_append_only
    BEFORE UPDATE OR DELETE ON expectation_findings
    FOR EACH ROW EXECUTE FUNCTION well_append_only();
CREATE OR REPLACE TRIGGER trg_expectation_findings_no_truncate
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

GRANT SELECT, INSERT ON expectation_findings TO ops_writer;
GRANT SELECT ON expectation_findings_open TO ops_writer;
GRANT SELECT ON expectation_findings, expectation_findings_open TO ops_reader;
GRANT SELECT (seen_at) ON expectation_findings TO retention_runner;
