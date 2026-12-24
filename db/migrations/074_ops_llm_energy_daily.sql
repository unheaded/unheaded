-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well — the reporting view over estimated energy per LLM request
-- (ADR-120), unheaded_ops. 030 and 044 stay as they are; nothing is stored.
--
-- llm_energy_daily: one row per UTC day, backend, model and task family.
--   day                          (occurred_at AT TIME ZONE 'UTC')::date
--   backend                      'local' or 'claude' (030's CHECK)
--   model                        model_served, or model_requested when the
--                                server named none
--   task_family                  '' when the request had none
--   requests                     requests sent (rows with sent)
--   requests_with_estimate       those that carry a usable estimate
--   energy_joules_est            joules, summed over those; NULL when none
--                                has one, never 0 for "unknown"
--   output_tokens_with_estimate  output tokens of those requests
--   joules_per_request           energy_joules_est / requests_with_estimate
--   joules_per_1k_output_tokens  1000 * energy_joules_est /
--                                output_tokens_with_estimate; NULL when that
--                                is 0
-- Units: joules (watt-seconds), as pkg/energy integrates them. Every figure
-- is an estimate (ADR-120, "Honest limits"). Both ratios divide by the
-- requests that have an estimate, not by all requests: a Claude row (NULL
-- until a published figure exists) or a row written before 044 lowers no
-- average. A stored figure that is not a number (NaN and Infinity pass 044's
-- ">= 0") is read as no estimate, so one such row cannot turn a day's sum
-- into NaN. Requests refused before they were sent (sent = false) used no
-- model and are not counted.
--
-- Not here: quality from the routing evals, which ADR-120 wants beside the
-- joules. The evals are files (eval/two-brains), not rows in the Well.
--
-- Reader: ops_reader (the dashboard's /api/v1/llm/energy, and a person with
-- psql). It already reads llm_requests (030), so the view widens nothing.
-- The view is its owner's (well_ops_owner; the runner SET ROLEs to it) and
-- is not updatable (it aggregates). Writer: none.
-- Access paths: a read is one pass over llm_requests (the day is an
-- expression, so `WHERE day = ...` filters rows but does not use
-- llm_requests_occurred_at_idx). At 030's volume (a few thousand rows a
-- day) that is milliseconds; the dashboard keeps an answer for a minute, so
-- it happens at most once a minute however many pages are open. When 030
-- gets time partitions (W-15), give this view a window.
-- Volume and retention: none, a view.
--
-- Lock plan: CREATE VIEW takes ACCESS SHARE on llm_requests for a moment;
-- no table is rewritten or scanned. Rollback: a later numbered migration
-- runs DROP VIEW llm_energy_daily; the dashboard then answers 503 "no data".
-- Proof: scripts/well/test-llm-requests.sh (step 5c).

SET lock_timeout = '5s';

CREATE VIEW llm_energy_daily AS
SELECT r.day,
       r.backend,
       r.model,
       r.task_family,
       count(*)                                                        AS requests,
       count(r.joules)                                                 AS requests_with_estimate,
       sum(r.joules)                                                   AS energy_joules_est,
       COALESCE(sum(r.output_tokens) FILTER (WHERE r.joules IS NOT NULL), 0)::bigint
                                                                       AS output_tokens_with_estimate,
       sum(r.joules) / NULLIF(count(r.joules), 0)                      AS joules_per_request,
       1000 * sum(r.joules)
           / NULLIF(sum(r.output_tokens) FILTER (WHERE r.joules IS NOT NULL), 0)::double precision
                                                                       AS joules_per_1k_output_tokens
FROM (
    SELECT (occurred_at AT TIME ZONE 'UTC')::date AS day,
           backend,
           CASE WHEN model_served <> '' THEN model_served ELSE model_requested END AS model,
           task_family,
           output_tokens,
           -- NaN sorts above Infinity in PostgreSQL, so "< Infinity" keeps
           -- finite figures only.
           CASE WHEN energy_joules_est < 'Infinity'::double precision THEN energy_joules_est END AS joules
    FROM llm_requests
    WHERE sent
) r
GROUP BY r.day, r.backend, r.model, r.task_family;

GRANT SELECT ON llm_energy_daily TO ops_reader;
