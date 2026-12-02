-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: move a past month of service_health_transitions into the archive,
-- unheaded_ops (ERDA 5.4, retention policy v1 §11: 90 days online, one year of
-- archive). 062 is on the executor branch.
--
-- Shape:
--   schema archive       what has left the online tables. Owned by
--                        well_ops_owner; no role is granted anything in it.
--                        Backups read it through pg_read_all_data (023), so
--                        the nightly set, its copy on east and the restore
--                        drill hold it as they hold the rest.
--   service_health_transitions_archive(part, max_run_age)
--                        detaches one month, puts back the append-only row
--                        trigger a detach removes, and moves the table to
--                        `archive`. Returns its number of rows. No row is
--                        copied, changed or deleted.
--
-- The call is a person's (policy §11): no role may execute the function but
-- its owner. The age is not repeated here. The month must be named by the
-- newest well-retention run of the class (detail.partition.past, from
-- classes.yaml's online_days), that run must be no older than max_run_age and
-- without error, and the month must be over. A class on legal hold records
-- action `held`, which names nothing, so it is refused.
--
-- A month that arrives late (a reporter's old timestamp) goes to the default
-- partition; the partition check says so.
--
-- Undo, as well_ops_owner, with the month's bounds:
--   DROP TRIGGER trg_service_health_transitions_append_only ON archive.<part>;
--   ALTER TABLE archive.<part> SET SCHEMA public;
--   ALTER TABLE service_health_transitions ATTACH PARTITION <part>
--       FOR VALUES FROM ('<first day> 00:00:00+00') TO ('<next month> 00:00:00+00');
--
-- Access paths: none online; the archive is read by a person.
-- Lock plan: this file makes a schema and a function. A call takes ACCESS
-- EXCLUSIVE on the parent for a catalog change, under lock_timeout; DETACH
-- CONCURRENTLY is not possible beside a default partition.
-- Rollback: a later numbered migration moves the tables back (above) and drops
-- the function and the schema.
-- Proof: scripts/well/test-health-partitions.sh (throwaway server).

SET lock_timeout = '5s';

CREATE SCHEMA archive;
REVOKE ALL ON SCHEMA archive FROM PUBLIC;

CREATE FUNCTION service_health_transitions_archive(part TEXT, max_run_age INTERVAL DEFAULT '8 days')
RETURNS BIGINT
LANGUAGE plpgsql
SET search_path = pg_catalog, public
SET lock_timeout = '5s'
AS $fn$
DECLARE
    parent CONSTANT REGCLASS := 'public.service_health_transitions'::regclass;
    run    public.retention_runs%ROWTYPE;
    ends   TIMESTAMPTZ;
    n      BIGINT;
BEGIN
    -- Held from here on, so what is checked is what is moved.
    LOCK TABLE public.service_health_transitions IN ACCESS EXCLUSIVE MODE;

    SELECT substring(pg_get_expr(p.relpartbound, p.oid) FROM $re$^FOR VALUES FROM \('[^']+'\) TO \('([0-9: +-]+)'\)$$re$)::timestamptz
      INTO ends
      FROM pg_inherits i
      JOIN pg_class p ON p.oid = i.inhrelid
      JOIN pg_namespace s ON s.oid = p.relnamespace
     WHERE i.inhparent = parent AND s.nspname = 'public' AND p.relname = part;
    IF ends IS NULL THEN
        RAISE EXCEPTION '% is not a month of service_health_transitions', quote_literal(part);
    END IF;
    IF ends > now() THEN
        RAISE EXCEPTION '% is not over before %', part, ends;
    END IF;

    SELECT * INTO run FROM public.retention_runs
     WHERE class = 'service-health-transitions' ORDER BY id DESC LIMIT 1;
    -- IS NOT TRUE: no run at all, or no age, is refused too.
    IF (run.finished_at > now() - max_run_age) IS NOT TRUE THEN
        RAISE EXCEPTION 'no well-retention run of service-health-transitions in the last %: run it first (-dry-run will do)', max_run_age;
    END IF;
    IF run.action <> 'partition-check' OR run.error <> '' THEN
        RAISE EXCEPTION 'the newest well-retention run of service-health-transitions is no check (action %, error %)', run.action, quote_literal(run.error);
    END IF;
    IF NOT coalesce(run.detail #> '{partition,past}' @> to_jsonb(part), false) THEN
        RAISE EXCEPTION '% is not past its online age: the newest well-retention run does not name it', part;
    END IF;

    EXECUTE format('ALTER TABLE public.service_health_transitions DETACH PARTITION public.%I', part);
    EXECUTE format('CREATE TRIGGER trg_service_health_transitions_append_only BEFORE UPDATE OR DELETE ON public.%I FOR EACH ROW EXECUTE FUNCTION public.well_append_only()', part);
    EXECUTE format('ALTER TABLE public.%I SET SCHEMA archive', part);
    EXECUTE format('SELECT count(*) FROM archive.%I', part) INTO n;
    EXECUTE format('COMMENT ON TABLE archive.%I IS %L', part,
        format('%s rows; moved here %s by %s; named by well-retention run %s', n,
            to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), session_user, run.run_id));
    RETURN n;
END $fn$;

REVOKE ALL ON FUNCTION service_health_transitions_archive(TEXT, INTERVAL) FROM PUBLIC;
