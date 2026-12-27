// SPDX-License-Identifier: GPL-3.0-or-later
// Latency page numbers: global percentiles, empty operations.
// Run: node latency.cjs ../static/dashboard.js
const h = require('./harness.cjs');
const win = (n, p50, p99) => [1e9, 1e10, 6e10].map(w => ({ window: w, sample_count: n, p50_ns: p50 * 1e6, p90_ns: p99 * 1e6, p99_ns: p99 * 1e6, min_ns: p50 * 1e6, max_ns: p99 * 1e6, mean_ns: p50 * 1e6 }));
let latency = {
  percentiles: { tcp_send: win(99, 1, 1), tcp_connect: win(1, 100, 100), tcp_accept: win(0, 0, 0) },
  combined: [1e9, 1e10, 6e10].map(w => ({ window: w, sample_count: 100, p50_ns: 1e6, p99_ns: 1e6 })),
};
h.run({
  routes: { '/api/v1/latency': () => latency },
  steps: async ({ intervals, check, settle, clickTab, html, text }) => {
    clickTab('latency');
    intervals.refreshLatency[0](); await settle();
    const tile = label => { const m = html('latency-summary-grid').match(new RegExp(label + '</div><div class="lat-kpi-value"[^>]*>([^<]*)<')); return m ? m[1] : '(missing)'; };
    // 99 samples at 1 ms and 1 at 100 ms: p50 and p99 are both 1 ms.
    check('global p50 is a percentile of all samples', tile('Global p50'), '1.00 ms'); // was 1.99 (weighted mean of op p50s)
    check('global p99 is a percentile of all samples', tile('Global p99'), '1.00 ms'); // was 100.00 (max op p99)
    check('an op with no samples is not active', tile('Active ops'), '2');
    check('ops over SLO counts only ops with samples', /\/ 2$/.test(tile('Ops over SLO')), true);
    check('hero is the worst op with samples', /tcp_connect/.test(html('latency-hero')), true);

    // Each operation in its own panel, and an empty one says why.
    latency = {
      percentiles: { tcp_send: win(50, 1, 2), tcp_recv: win(40, 3, 4), tcp_connect: win(0, 0, 0), tcp_accept: win(0, 0, 0) },
      stats: { total_samples: { tcp_send: 900, tcp_recv: 800, tcp_connect: 7 } }, dropped_per_second: { tcp_send: 12.3, tcp_recv: 0, tcp_connect: 1 },
      measured: { tcp_send: 1, tcp_recv: 1, tcp_connect: 1, tcp_accept: 1 },
    };
    intervals.refreshLatency[0](); await settle();
    check('send has its own numbers', /P50: 1\.00ms.*P99: 2\.00ms/.test(html('percentiles-send')), true);
    check('recv has its own numbers', /P50: 3\.00ms.*P99: 4\.00ms/.test(html('percentiles-recv')), true);
    check('what was not counted is said', /13\/s not counted/.test(html('percentiles-send')), true);
    check('and only where it was', /not counted/.test(html('percentiles-recv')), false);
    check('a quiet operation', text('percentiles-connect'), 'no tcp_connect measured in the last 60 s; 1/s not counted');
    check('one never seen', text('percentiles-accept'), 'no tcp_accept measured since the dashboard started');
    latency.measured.tcp_accept = 0;
    latency.lost_per_second = { any: 0.2 };
    intervals.refreshLatency[0](); await settle();
    check('one this host cannot measure', text('percentiles-accept'), 'tcp_accept is not measured on this host');
    check('what the probe lost is said at each', /1\/s lost, of any operation/.test(html('percentiles-recv')), true);
    check('at an empty one too', text('percentiles-connect'), 'no tcp_connect measured in the last 60 s; 1/s not counted; 1/s lost, of any operation');

    // As west has them (2026-12-16): microseconds, not "0.00ms".
    latency = { percentiles: { tcp_accept: win(110, 0.0024, 0.0041), tcp_connect: win(188, 0.0353, 0.999) }, combined: [1e9, 1e10, 6e10].map(w => ({ window: w, sample_count: 298, p50_ns: 12300, p99_ns: 999999 })) };
    intervals.refreshLatency[0](); await settle();
    check('a few microseconds', /P50: 2\.4µs.*P99: 4\.1µs/.test(html('percentiles-accept')), true);
    check('more of them', /P50: 35µs.*P99: 999µs/.test(html('percentiles-connect')), true);
    check('the tiles too', tile('Global p50') + ' ' + tile('Global p99'), '12 µs 1.00 ms');
    check('and the worst one', /999 µs/.test(html('latency-hero')), true);
    latency = { percentiles: { tcp_accept: win(1, 0.00004, 0.9996) } };
    intervals.refreshLatency[0](); await settle();
    check('the edges of the unit', /P50: <0\.1µs.*P99: 1\.00ms/.test(html('percentiles-accept')), true);

    // An axis has 40 pixels: no label begins left of them (10px monospace is
    // 6 wide, 9px is 5.4).
    const drawn = [];
    for (const [id, size] of [['latency-history-canvas', 6], ['latency-chart-send', 5.4]]) {
      const ctx = new Proxy({ textAlign: 'left' }, { get: (t, k) => k in t ? t[k] : k === 'fillText' ? (s, x) => {
        drawn.push([id, String(s), t.textAlign === 'right' ? x - size * String(s).length : t.textAlign === 'center' ? 40 : x, t.textAlign === 'left' ? x + size * String(s).length : 0]);
      } : () => {}, set: (t, k, v) => { t[k] = v; return true; } });
      document.getElementById(id).getContext = () => ctx;
    }
    for (const p99 of [0.004, 0.9, 9.99, 10, 250, 1500, 99999]) {
      latency = { percentiles: { tcp_send: win(9, p99 / 2, p99) } };
      for (let i = 0; i < 400; i++) { intervals.refreshLatency[0](); await settle(); if (i > 1 && drawn.some(d => d[0] === 'latency-history-canvas')) break; }
    }
    check('labels were drawn on both', new Set(drawn.map(d => d[0])).size, 2);
    check('none is cut off', JSON.stringify(drawn.filter(d => d[2] < 0 || d[3] > 46)), '[]');
    check('an axis says ms', drawn.some(d => d[1] === '250ms'), true);

    latency = { percentiles: { tcp_send: win(0, 0, 0), tcp_recv: win(0, 0, 0) }, combined: [] };
    intervals.refreshLatency[0](); await settle();
    check('no samples anywhere says so', /No latency data yet/.test(html('latency-hero')), true); // was "0.00 ms"

    // No eBPF ingestor: each service's HTTP request latency from
    // VictoriaMetrics over 5 minutes (vmLatencyPercentiles), one entry per
    // service and no window. The page called them eBPF, 60 s (2026-12-27).
    latency = { source: 'victoriametrics', percentiles: { http_timeguru: [{ max_ns: 9534830, mean_ns: 672934.422, min_ns: 287937, p50_ns: 529342, p90_ns: 1017900, p99_ns: 2763174, sample_count: 500 }] } };
    intervals.refreshLatency[0](); await settle();
    check('they are not called 60s', /Samples \(5 min\)/.test(html('latency-summary-grid')), true); // was "Samples (60s)"
    check('source is named', text('latency-fresh'), 'source: HTTP requests in VictoriaMetrics, 5 min window (no eBPF ingestor)'); // was "source: eBPF, 60s window"
    check('a panel without a probe', text('percentiles-send'), 'not measured: no eBPF events reach this dashboard');
    check('hero is the service', /http_timeguru/.test(html('latency-hero')), true);
  }
});
