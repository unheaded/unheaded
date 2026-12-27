// SPDX-License-Identifier: GPL-3.0-or-later
// VictoriaMetrics away: /metrics/summary and /latency answer 503 while the
// other polls go on, so the header is not stale. The last numbers must not
// stand as today's. And no number stands on the page before an answer.
// Run: node unavailable.cjs ../static/dashboard.js
const h = require('./harness.cjs');
const fs = require('fs');
const path = require('path');
const op = { max_ns: 9e6, mean_ns: 1e6, min_ns: 1e5, p50_ns: 1e6, p90_ns: 2e6, p99_ns: 3e6, sample_count: 50 };
let down = false;
let flows = {};
const away = { __status: 503, error: 'VictoriaMetrics does not answer' };
h.run({
  routes: {
    '/api/v1/metrics/summary': () => (down ? away : { request_rate: 12.34, error_rate: 0, latency_ms: { p50: 1, p95: 2, p99: 3 }, services_reporting: 3, services_scraped: 3, window_seconds: 15 }),
    '/api/v1/latency': () => (down ? away : { source: 'victoriametrics', percentiles: { http_wotan: [op] } }),
    '/api/v1/flows': () => ({ active_flows: [], stats: flows }),
  },
  steps: async ({ intervals, text, html, prop, check, settle, clickTab, advance }) => {
    clickTab('latency');
    intervals.refreshLatency[0](); intervals.refreshSummary[0](); await settle();
    check('the rate', text('request-rate'), '12.3');
    check('the hero', /http_wotan/.test(html('latency-hero')), true);
    down = true;
    intervals.refreshLatency[0](); intervals.refreshSummary[0](); await settle();
    check('no old rate', text('request-rate'), '--');
    check('no old error rate', text('error-rate-5xx'), '--');
    check('no old p95', text('latency-p95'), '--');
    check('why', prop('metric-request-rate', 'title'), away.error);
    check('no old latency, and why', html('latency-hero'), '<div class="latency-hero-empty">' + away.error + '</div>');
    check('nor its tiles', html('latency-summary-grid'), '');
    down = false;
    intervals.refreshSummary[0](); intervals.refreshLatency[0](); await settle();
    check('back', text('request-rate') + /http_wotan/.test(html('latency-hero')), '12.3true');

    // A rate is a fraction: no "3.3333333333333335B".
    flows = { total_packets: 10, total_bytes: 1000 };
    intervals.refreshFlows[0](); await settle();
    advance(3000); flows = { total_packets: 20, total_bytes: 1100 };
    intervals.refreshFlows[0](); await settle();
    check('bytes a second', text('flow-bytes-sec'), '33B');
    check('packets a second', text('flow-pkts-sec'), '3.3');

    const page = fs.readFileSync(path.join(__dirname, '..', 'static', 'index.html'), 'utf8');
    check('no figure before the first answer', (page.match(/id="[^"]+">0</g) || []).join(), '');
  }
});
