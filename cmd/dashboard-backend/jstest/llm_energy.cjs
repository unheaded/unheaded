// SPDX-License-Identifier: GPL-3.0-or-later
// The Overview's LLM energy card (ADR-120): joules today over the requests
// that carry an estimate, joules per request, and "no data" said in words.
// Run: node llm_energy.cjs ../static/dashboard.js
const h = require('./harness.cjs');
const base = { estimated: true, unit: 'J', view: 'unheaded_ops.llm_energy_daily', day: '2026-12-23', rows: [] };
let energy = { ...base, today: { requests: 17, requests_with_estimate: 10, energy_joules_est: 1000, joules_per_request: 100, joules_per_1k_output_tokens: 400 } };
h.run({
  routes: { '/api/v1/llm/energy': () => energy },
  steps: async ({ intervals, fetched, text, html, prop, check, settle }) => {
    const poll = async () => { intervals.refreshLLMEnergy[0](); await settle(); };
    check('the card is filled at load, before any interval', fetched.includes('/api/v1/llm/energy'), true);
    check('it has its own poll', intervals.refreshLLMEnergy.length, 1);

    // A sane day.
    check('joules today', text('llm-energy'), '1000 J');
    check('requests and joules per request', text('llm-energy-detail'), 'over 10 requests, 100.0 J per request');
    const title = String(prop('metric-llm-energy', 'title'));
    check('the title says estimated', /Estimated/.test(title), true);
    check('the title says how many requests carry an estimate', /10 of 17 requests on 2026-12-23 \(UTC\) carry an estimate/.test(title), true);
    check('the title gives joules per 1,000 output tokens', /400\.0 J per 1,000 output tokens/.test(title), true);
    check('the title names the UTC day and the view', /2026-12-23 \(UTC\)/.test(title) && /unheaded_ops\.llm_energy_daily/.test(title), true);

    // Small and large figures keep their unit; one request is singular.
    energy = { ...base, today: { requests: 1, requests_with_estimate: 1, energy_joules_est: 3.25, joules_per_request: 3.25, joules_per_1k_output_tokens: null } };
    await poll();
    check('a small figure keeps a decimal', text('llm-energy'), '3.3 J');
    check('one request', text('llm-energy-detail'), 'over 1 request, 3.3 J per request');
    check('no per-token figure is not shown as 0', /per 1,000 output tokens/.test(String(prop('metric-llm-energy', 'title'))), false);
    energy = { ...base, today: { requests: 900, requests_with_estimate: 900, energy_joules_est: 123456.7, joules_per_request: 137.17, joules_per_1k_output_tokens: 512.04 } };
    await poll();
    check('a large figure is whole joules', text('llm-energy'), '123457 J');

    // No request today.
    energy = { ...base, today: null };
    await poll();
    check('no request: no data', text('llm-energy'), 'no data');
    check('no request: said in words', text('llm-energy-detail'), 'no LLM request today (UTC)');

    // Requests, none with an estimate (Claude): a count, never 0 J.
    energy = { ...base, today: { requests: 4, requests_with_estimate: 0, energy_joules_est: null, joules_per_request: null, joules_per_1k_output_tokens: null } };
    await poll();
    check('no estimate: no data, not 0 J', text('llm-energy'), 'no data');
    check('no estimate: the count is said', text('llm-energy-detail'), '4 requests today, none with an estimate');

    // The Well away: the backend's sentence, and the last figure does not stay.
    energy = { __status: 503, error: 'no data: the Well\'s energy view cannot be read' };
    await poll();
    check('503: no data', text('llm-energy'), 'no data');
    check('503: why', text('llm-energy-detail'), 'the Well\'s energy view cannot be read');

    // A hostile or broken answer is not a figure and is never markup.
    energy = { ...base, today: { requests: '<img src=x onerror=alert(1)>', requests_with_estimate: 2, energy_joules_est: '<b>9</b>', joules_per_request: 'NaN' } };
    await poll();
    check('a string is not a figure', text('llm-energy'), 'no data');
    check('nothing from the answer becomes markup', /<img|<b>/.test(html('llm-energy') + html('llm-energy-detail')), false);
    energy = { ...base, today: { requests: 2, requests_with_estimate: 2, energy_joules_est: -5, joules_per_request: -2.5 } };
    await poll();
    check('a negative figure is not shown', text('llm-energy'), 'no data');
    energy = { __status: 503, error: '<script>alert(1)</script>' };
    await poll();
    check('an error is text', /<script>/.test(html('llm-energy-detail')), false);
  }
});
