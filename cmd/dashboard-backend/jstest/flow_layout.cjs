// SPDX-License-Identifier: GPL-3.0-or-later
// The flow graph (ADR-161): hosts on the left, containers and services on
// the right, unnamed addresses in the middle, over the whole width.
// Run: node flow_layout.cjs ../static/dashboard.js
const h = require('./harness.cjs');
let W = 1500; const H = 500;
let drawn = [], texts = [], lines = [], font = '', resized = () => {};
window.addEventListener = (ev, fn) => { if (ev === 'resize') resized = fn; };
const canvas = document.getElementById('flow-canvas');
canvas.parentElement = { get clientWidth() { return W; }, clientHeight: H };
canvas.getContext = () => new Proxy({}, { get: (_t, k) => k === 'arc' ? (x, y, r) => drawn.push({ x, y, r })
  : k === 'fillText' ? (text, x, y) => texts.push({ text: String(text), x, y, w: String(text).length * 0.6 * (parseInt(font.replace('bold ', ''), 10) || 10) })
  : k === 'moveTo' ? (x, y) => lines.push([[x, y]]) : k === 'lineTo' ? (x, y) => lines[lines.length - 1].push([x, y])
  : k === 'clearRect' ? () => { drawn = []; texts = []; lines = []; } : () => ({}), set: (_t, k, v) => { if (k === 'font') font = v; return true; } });

const flow = (src, dst, dp) => ({ key: { src_addr: src, dst_addr: dst, src_port: 45000, dst_port: dp, protocol: 6 }, bytes_in: 10, packets_in: 1, state: 'closed', last_seen: 1_000_000 });
let answer = { source: 'ebpf', stats: {}, active_flows: [], names: {}, port_names: {} };
h.run({
  routes: { '/api/v1/flows': () => answer },
  steps: async ({ check, settle, intervals, clickTab }) => {
    const draw = async (flows, names, ports) => {
      answer = { source: 'ebpf', stats: {}, active_flows: flows, names: names || {}, port_names: ports || {} };
      for (const fn of intervals.refreshFlows) fn();
      await settle();
    };
    const at = label => texts.find(t => t.text === label);
    await settle(); clickTab('flows'); await settle();

    const names = { '10.0.0.1': { name: 'west', kind: 'host' }, '10.0.0.2': { name: 'east', kind: 'host' },
      '172.28.1.5': { name: 'wotan', kind: 'container' }, '172.28.1.6': { name: 'akira', kind: 'service' }, '8.8.8.8': { name: 'unknown', kind: 'unknown' } };
    await draw([flow('10.0.0.1', '172.28.1.5', 18001), flow('10.0.0.2', '172.28.1.6', 4242), flow('10.0.0.1', '8.8.8.8', 53), flow('9.9.9.9', '10.0.0.1', 22)], names, { 18001: 'wotan-grpc' });
    check('hosts in the left fifth', ['west', 'east'].every(n => at(n).x < W / 5), true);
    check('containers and services in the right fifth', ['wotan', 'akira'].every(n => at(n).x > W * 4 / 5), true);
    check('the unknown in the middle, by address', ['8.8.8.8', '9.9.9.9'].every(n => at(n).x > W / 5 && at(n).x < W * 4 / 5), true);
    check('each side sorted by name', at('east').y < at('west').y && at('akira').y < at('wotan').y && at('8.8.8.8').y < at('9.9.9.9').y, true);
    check('the width is used', Math.max(...drawn.map(d => d.x)) - Math.min(...drawn.map(d => d.x)) > W * 0.6, true);
    check('the address is beneath a name', texts.some(t => t.text.startsWith('172.28.1.5 | ')), true);
    check('a port by its name', texts.some(t => t.text === ':wotan-grpc (1)'), true);
    check('or by its number', texts.some(t => t.text === ':4242 (1)'), true);
    check('a name no source gave is not made up', texts.some(t => /localhost|dashboard/.test(t.text)), false);

    const apart = () => { let least = Infinity; for (const a of drawn) for (const b of drawn) if (a !== b) least = Math.min(least, Math.hypot(a.x - b.x, a.y - b.y) - a.r - b.r); return least; };
    const inside = () => drawn.every(d => d.x - d.r >= 0 && d.x + d.r <= W && d.y - d.r >= 0 && d.y + d.r <= H);
    // Text on one line never runs into its neighbour's.
    const readable = () => { const t = texts.filter(x => /^(a-rather|172\.28)/.test(x.text)); return t.every(a => t.every(b => a === b || Math.abs(a.y - b.y) > 4 || Math.abs(a.x - b.x) >= (a.w + b.w) / 2)); };
    for (const n of [1, 2, 30, 300]) {
      const many = {}, flows = [];
      for (let i = 0; i < n; i++) { const ip = '172.28.1.' + i; many[ip] = { name: 'a-rather-long-container-name-' + i, kind: 'container' }; flows.push(flow('10.0.0.1', ip, 80)); }
      await draw(flows, Object.assign(many, names));
      check(n + ' containers: all drawn', drawn.length, n + 1);
      check(n + ' containers: none over another', apart() > 0, true);
      check(n + ' containers: all inside', inside(), true);
      check(n + ' containers: no label over another', readable(), true);
    }
    // Containers of one stack, as west has them: an edge between two of them
    // touches no third one, and no two names read alike.
    const stack = ['akira', 'alert-mailer', 'alertmanager', 'auth', 'clickhouse', 'coredns', 'dashboard', 'grafana', 'kanban', 'logstore-writer', 'postgres', 'prometheus', 'timeguru', 'traefik', 'vector', 'victoria', 'wotan'];
    const ip = i => '172.28.1.' + (i + 2), all = {};
    stack.forEach((n, i) => { all[ip(i)] = { name: 'unheaded-' + n, kind: 'container' }; });
    const clear = () => {
      let least = Infinity;
      for (const l of lines.filter(x => x.length !== 3)) for (const d of drawn) {
        const ends = [l[0], l[l.length - 1]].map(p => Math.hypot(p[0] - d.x, p[1] - d.y) - d.r);
        if (Math.min(...ends) < 12) continue; // its own two nodes
        for (let i = 1; i < l.length; i++) for (let s = 0; s <= 10; s++) {
          const x = l[i - 1][0] + (l[i][0] - l[i - 1][0]) * s / 10, y = l[i - 1][1] + (l[i][1] - l[i - 1][1]) * s / 10;
          least = Math.min(least, Math.hypot(x - d.x, y - d.y) - d.r);
        }
      }
      return least;
    };
    for (const n of [2, 3, 5, 9]) for (const kind of ['container', 'host']) {
      const some = {}; for (let i = 0; i < n; i++) some[ip(i)] = { name: all[ip(i)].name, kind };
      let least = Infinity, drew = 0;
      for (let a = 0; a < n; a++) for (let b = 0; b < n; b++) if (a !== b) {
        const others = []; for (let i = 0; i < n; i++) others.push(flow(ip(i), ip(i), 1));
        await draw([flow(ip(a), ip(b), 5432), ...others], some);
        least = Math.min(least, clear()); drew += lines.length > 0;
      }
      check(n + ' ' + kind + 's: no edge over a third node', least > 0 && drew === n * (n - 1), true);
    }
    for (const w of [768, 1000, 1200, 1500]) {
      W = w; resized();
      await draw(stack.map((_n, i) => flow(ip(i), ip((i + 1) % stack.length), 80)), all);
      const labels = texts.filter(t => !/[|:]/.test(t.text) && !t.text.startsWith('source')).map(t => t.text);
      check('at ' + w + ' every name is there and its own', labels.length + ' ' + new Set(labels).size, '17 17');
    }
    // Tight: an unnamed address takes the middle, and the sides are narrow.
    const named = () => texts.filter(t => !/[|:]/.test(t.text) && !t.text.startsWith('source') && t.text !== '9.9.9.9').map(t => t.text);
    const ring = list => list.map((_n, i) => flow(ip(i), ip((i + 1) % list.length), 80)).concat(flow('9.9.9.9', ip(0), 80));
    W = 1000; resized(); await draw(ring(stack), all);
    check('tight: each name its own', named().length + ' ' + new Set(named()).size, '17 17');
    check('tight: what they share is left out', named().includes('wotan') && named().includes('kanban'), true);
    const twins = {}, alike = ['applicationserverone', 'applicationservertwo', 'applicationserversix'];
    alike.forEach((n, i) => { twins[ip(i)] = { name: n, kind: 'container' }; });
    W = 600; resized(); await draw(ring(alike), twins);
    check('tight: names that differ at the end', named().length + ' ' + new Set(named()).size + ' ' + named().every(n => n.includes('\u2026')), '3 3 true');
    W = 1500; resized(); await draw(stack.map((_n, i) => flow(ip(i), ip((i + 1) % stack.length), 80)), all);
    check('with room a name is whole', texts.some(t => t.text === 'unheaded-logstore-writer' || t.text === 'logstore-writer'), true);
    const spot = drawn[0]; canvas.onmousemove({ offsetX: spot.x, offsetY: spot.y });
    check('under the pointer it is whole', /^unheaded-[a-z-]+ \(container\), 172\.28\.1\.\d+$/.test(canvas.title), true);
    canvas.onmousemove({ offsetX: 1, offsetY: 1 });
    check('and beside it nothing', canvas.title, '');
    const widest = Math.max(...drawn.map(d => d.x)); W = 900; resized();
    check('a new width is drawn at once', Math.max(...drawn.map(d => d.x)) < widest, true);
    W = 1500; resized();

    await draw([flow('10.0.0.1', '10.0.0.1', 80)], names);
    check('one node', drawn.length, 1);
    await draw([flow('__proto__', 'constructor', 'toString')], {});
    check('an odd address is an unknown', drawn.length, 2);
    check('and an odd port is itself', texts.some(t => t.text === ':toString (1)'), true);
    await draw([], {});
    check('no nodes', drawn.length, 0);
  }
});
