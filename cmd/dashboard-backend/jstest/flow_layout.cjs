// SPDX-License-Identifier: GPL-3.0-or-later
// The flow graph (ADR-161): hosts on the left, containers and services on
// the right, unnamed addresses in the middle, over the whole width.
// Run: node flow_layout.cjs ../static/dashboard.js
const h = require('./harness.cjs');
let W = 1500; const H = 500;
let drawn = [], texts = [], lines = [], font = '', resized = () => {};
// The final picture at once: no glide (flow_feel.cjs has it).
window.matchMedia = q => ({ matches: /reduce/.test(q), addEventListener() {} });
window.addEventListener = (ev, fn) => { if (ev === 'resize') resized = fn; };
const canvas = document.getElementById('flow-canvas');
canvas.parentElement = { get clientWidth() { return W; }, clientHeight: H };
canvas.getContext = () => new Proxy({}, { get: (_t, k) => k === 'arc' ? (x, y, r) => drawn.push({ x, y, r })
  : k === 'fillText' ? (text, x, y) => texts.push({ text: String(text), x, y, w: String(text).length * 0.6 * (parseInt(font.replace('bold ', ''), 10) || 10) })
  : k === 'moveTo' ? (x, y) => lines.push([[x, y]]) : k === 'lineTo' ? (x, y) => lines[lines.length - 1].push([x, y])
  : k === 'closePath' ? () => lines.pop() // an arrowhead
  : k === 'clearRect' ? () => { drawn = []; texts = []; lines = []; } : () => ({}), set: (_t, k, v) => { if (k === 'font') font = v; return true; } });

const flow = (src, dst, dp, bytes) => ({ key: { src_addr: src, dst_addr: dst, src_port: 45000, dst_port: dp, protocol: 6 }, bytes_in: bytes || 10, packets_in: 1, state: 'closed', last_seen: 1_000_000 });
let hosts = [];
let answer = { source: 'ebpf', stats: {}, active_flows: [], names: {}, port_names: {} };
h.run({
  routes: { '/api/v1/flows': () => answer, '/api/v1/hosts': () => ({ hosts }) },
  steps: async ({ check, settle, intervals, clickTab, advance }) => {
    // A new picture each time: the nodes of the last one have stopped lingering.
    const draw = async (flows, names, ports) => {
      advance(31000);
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
      for (const l of lines) for (const d of drawn) {
        const ends = [l[0], l[l.length - 1]].map(p => Math.hypot(p[0] - d.x, p[1] - d.y) - d.r);
        if (Math.min(...ends) < 12) continue; // its own two nodes
        for (let i = 1; i < l.length; i++) for (let s = 0; s <= 10; s++) {
          const x = l[i - 1][0] + (l[i][0] - l[i - 1][0]) * s / 10, y = l[i - 1][1] + (l[i][1] - l[i - 1][1]) * s / 10;
          least = Math.min(least, Math.hypot(x - d.x, y - d.y) - d.r);
        }
      }
      return least;
    };
    // Every node to every other, in a picture of n containers, h hosts and u
    // addresses nobody names: no edge over a third node, and each one drawn.
    for (const [n, h, u, w] of [[2, 0, 0, 1500], [5, 0, 0, 1000], [9, 0, 0, 1500], [16, 0, 0, 1500], [16, 0, 1, 1500], [17, 2, 3, 1000], [21, 0, 1, 1500], [21, 11, 12, 1900], [5, 2, 1, 600]]) {
      W = w; resized();
      const some = {}, all3 = [];
      const add = (a, name, kind) => { if (kind) some[a] = { name, kind }; all3.push(a); };
      for (let i = 0; i < n; i++) add('172.28.1.' + (i + 2), 'unheaded-' + (stack[i] || 'x' + i), 'container');
      for (let i = 0; i < h; i++) add('10.0.0.' + (i + 1), 'host' + i, 'host');
      for (let i = 0; i < u; i++) add('9.9.9.' + (i + 1), '', '');
      const others = all3.map(a => flow(a, a, 1));
      let least = Infinity, drew = 0, out = 0;
      for (const a of all3) for (const b of all3) if (a !== b) {
        await draw([flow(a, b, 5432, 99), ...others], some);
        least = Math.min(least, clear()); drew += lines.some(l => l.length > 1 && Math.hypot(l[0][0] - l[l.length - 1][0], l[0][1] - l[l.length - 1][1]) > 20);
        out += lines.some(l => l.some(([x, y]) => !(x >= 0 && x <= W && y >= 0 && y <= H)));
      }
      const pairs = all3.length * (all3.length - 1);
      check([n, h, u].join('+') + ' nodes at ' + w + ': no edge over a third', [least > 2, drew === pairs, out].join(), 'true,true,0');
    }
    // What joins two edges into one line makes a connection that is not there:
    // a stretch of one on a stretch of the other, level or upright. Random
    // pictures of the stack, the same ones at every run.
    const joined = () => {
      let n = 0;
      const runs = lines.map(l => l.slice(1).map((q, i) => [l[i], q]).filter(([p, q]) => Math.hypot(p[0] - q[0], p[1] - q[1]) > 0.5));
      for (let a = 0; a < runs.length; a++) for (let b = a + 1; b < runs.length; b++) {
        n += runs[a].some(([p, q]) => runs[b].some(([t, u]) => [0, 1].some(k => p[k] === q[k] && t[k] === u[k] && Math.abs(p[k] - t[k]) < 2 &&
          Math.min(Math.max(p[1 - k], q[1 - k]), Math.max(t[1 - k], u[1 - k])) > Math.max(Math.min(p[1 - k], q[1 - k]), Math.min(t[1 - k], u[1 - k])))));
      }
      return n;
    };
    let seed = 7; const dice = n => { seed = (seed * 48271) % 2147483647; return seed % n; };
    W = 1500; resized();
    const people = stack.map((_n, i) => ip(i)).concat('10.0.0.1', '10.0.0.2', '9.9.9.9'), crowd = Object.assign({}, names, all);
    for (const [edges, pictures] of [[4, 100], [12, 100], [30, 40]]) {
      let bad = 0, whole = 0, under = 0, outside = 0;
      for (let p = 0; p < pictures; p++) {
        const fs = people.map(a => flow(a, a, 1, 1));
        while (fs.length < people.length + edges) { const a = dice(20), b = dice(20); if (a !== b) fs.push(flow(people[a], people[b], 1000 + fs.length, 50 + dice(900))); }
        await draw(fs, crowd);
        bad += joined(); whole += lines.length === Math.min(30, fs.length);
        for (const t of texts.filter(x => /^:\S+ \(\d+\)$/.test(x.text))) {
          under += drawn.some(d => Math.abs(d.x - t.x) < d.r + t.w / 2 - 1 && Math.abs(d.y - t.y) < d.r + 3);
          outside += t.x - t.w / 2 < 0 || t.x + t.w / 2 > W || t.y < 5;
        }
      }
      check(edges + ' edges: none joined to another', bad, 0);
      check(edges + ' edges: all drawn, no port under a node or cut off', [whole, under, outside].join(), pictures + ',0,0');
    }
    // Narrower, and one column alone with many ports: nothing under a node,
    // nothing off the picture.
    for (const w of [1000, 1280]) {
      W = w; resized();
      let under = 0;
      for (let p = 0; p < 40; p++) {
        const fs = people.map(a => flow(a, a, 1, 1));
        while (fs.length < people.length + 20) { const a = dice(20), b = dice(20); if (a !== b) fs.push(flow(people[a], people[b], 1000 + fs.length, 50 + dice(900))); }
        await draw(fs, crowd);
        for (const t of texts.filter(x => /^:\S+ \(\d+\)$/.test(x.text))) under += drawn.some(d => Math.abs(d.x - t.x) < d.r + t.w / 2 - 1 && Math.abs(d.y - t.y) < d.r + 3);
      }
      check('no port under a node at ' + w, under, 0);
    }
    W = 420; resized();
    await draw(Array.from({ length: 24 }, (_, i) => flow(ip(0), ip(1), 100 + i)), all);
    check('24 ports between two nodes of one column', [lines.length, lines.every(l => l.every(([x, y]) => x >= 0 && x <= W && y >= 0 && y <= H))].join(), '24,true');
    W = 1500; resized();
    // Nodes that face each other: every port and direction a line of its own.
    const facing = { '10.0.0.1': names['10.0.0.1'], [ip(16)]: all[ip(16)] };
    await draw([flow('10.0.0.1', ip(16), 18001), flow('10.0.0.1', ip(16), 19000), flow(ip(16), '10.0.0.1', 22)], facing);
    check('two ports and the way back', [lines.length, joined(), texts.filter(t => /^:(18001|19000|22) /.test(t.text)).length].join(), '3,0,3');
    const [w1, w2] = [drawn[0], drawn[1]].sort((a, b) => a.x - b.x);
    check('each between the two, from side to side', lines.every(l => [l[0], l[l.length - 1]].every(p => p[0] > w1.x && p[0] < w2.x)), true);
    await draw([flow(ip(0), ip(0), 80)], all);
    check('a node that talks to itself', lines.length + ' ' + (lines[0].length >= 4), '1 true');
    // A refresh moves nothing: the same flows in another order; and one more
    // flow moves next to nothing.
    const ten = Array.from({ length: 10 }, (_, i) => flow(ip(i), ip((i * 5 + 3) % 17), 80 + i)), stay = stack.map((_n, i) => flow(ip(i), ip(i), 1, 1));
    const sheet = () => lines.map(l => l.map(p => p.map(Math.round).join(' ')).join('|'));
    await draw(ten.concat(stay), all); const first = sheet();
    await draw(stay.concat(ten.slice().reverse()), all);
    check('another order: every line stays', sheet().filter(l => first.includes(l)).length, first.length);
    await draw(ten.concat(stay, flow(ip(16), ip(2), 443)), all);
    check('one flow more: nearly every line stays', sheet().filter(l => first.includes(l)).length >= first.length - 2, true);
    // A scan: the names stay, and it says how many addresses are not drawn.
    await draw(stack.map((_n, i) => flow(ip(i), ip((i + 1) % 17), 80, 500)).concat(Array.from({ length: 300 }, (_, i) => flow('9.9.' + (i >> 8) + '.' + (i & 255), ip(0), 80, 1 + i))), all);
    check('300 unnamed addresses', [drawn.length, texts.filter(t => t.text.startsWith('unheaded-')).length, texts.some(t => / \| 276 more addresses/.test(t.text))].join(), '41,17,true');
    check('the ones with the most bytes', [['9.9.1.43', true], ['9.9.1.20', true], ['9.9.1.19', false], ['9.9.0.0', false]].every(([a, is]) => texts.some(t => t.text === a) === is), true);
    await draw(Array.from({ length: 40 }, (_, i) => flow('9.9.0.' + i, ip(0), 80, 900 + i)).concat(stack.map((_n, i) => flow(ip(i), ip((i + 1) % 17), 80, 5))), all);
    check('an address left out takes no line from the others', lines.length, 30);
    const fan = []; for (let i = 0; i < 15; i++) fan.push(flow(ip(i), ip(i + 2), 80), flow(ip(16), ip(i), 443));
    await draw(fan, all);
    const tags = texts.filter(t => /^:\S+ \(\d+\)$/.test(t.text));
    check('no label over a label', tags.length > 10 && tags.every(a => tags.every(b => a === b || Math.abs(a.y - b.y) > 10 || Math.abs(a.x - b.x) >= (a.w + b.w) / 2)), true);
    // One unnamed address does not squeeze the containers.
    await draw(stack.map((_n, i) => flow(ip(i), ip((i + 1) % stack.length), 80)).concat(flow('9.9.9.9', ip(0), 80), flow('9.9.9.9', ip(16), 80), flow(ip(0), ip(16), 80), flow(ip(2), ip(14), 80)), all);
    const whole = texts.filter(t => t.text.startsWith('unheaded-')).length;
    check('with an unnamed address too, names are whole', whole, 17);
    const perColumn = {}; drawn.forEach(d => { perColumn[Math.round(d.x)] = (perColumn[Math.round(d.x)] || 0) + 1; });
    check('with room, short columns', Math.max(...Object.values(perColumn)) <= 5, true);
    const under = texts.filter(t => /^(unheaded-|172\.)/.test(t.text));
    const struck = lines.some(l => l.slice(1).some((q, i) => q[1] === l[i][1] && under.some(t => Math.abs(t.y - q[1]) < 5 && Math.max(q[0], l[i][0]) > t.x - t.w / 2 && Math.min(q[0], l[i][0]) < t.x + t.w / 2)));
    check('no edge strikes a name through', struck, false);
    const tagged = texts.filter(t => /^:\S+ \(\d+\)$/.test(t.text));
    check('no port over a name', tagged.length > 5 && tagged.some(a => under.some(b => Math.abs(a.y - b.y) < 9 && Math.abs(a.x - b.x) < (a.w + b.w) / 2 - 1)), false);
    for (const w of [768, 1000, 1200, 1500]) {
      W = w; resized();
      await draw(stack.map((_n, i) => flow(ip(i), ip((i + 1) % stack.length), 80)), all);
      const labels = texts.filter(t => !/[|:]/.test(t.text) && !t.text.startsWith('source')).map(t => t.text);
      check('at ' + w + ' every name is there and its own', labels.length + ' ' + new Set(labels).size, '17 17');
    }
    // Tight: an unnamed address takes the middle, and the sides are narrow.
    const named = () => texts.filter(t => !/[|:]/.test(t.text) && !t.text.startsWith('source') && t.text !== '9.9.9.9').map(t => t.text);
    const ring = list => list.map((_n, i) => flow(ip(i), ip((i + 1) % list.length), 80)).concat(flow('9.9.9.9', ip(0), 80));
    W = 300; resized(); await draw(ring(stack), all);
    check('tight: each name its own', named().length + ' ' + new Set(named()).size, '17 17');
    check('tight: what they share is left out', named().includes('wotan') && named().includes('kanban'), true);
    const twins = {}, alike = ['applicationserverone', 'applicationservertwo', 'applicationserversix'];
    alike.forEach((n, i) => { twins[ip(i)] = { name: n, kind: 'container' }; });
    W = 240; resized(); await draw(ring(alike), twins);
    check('tight: names that differ at the end', named().length + ' ' + new Set(named()).size + ' ' + named().every(n => n.includes('\u2026')), '3 3 true');
    W = 1500; resized(); await draw(stack.map((_n, i) => flow(ip(i), ip((i + 1) % stack.length), 80)), all);
    W = 300; resized();
    await draw(ring(stack).concat(flow('10.0.0.1', ip(1), 80), flow('172.28.1.200', ip(0), 80), flow('172.28.1.201', ip(0), 80)),
      Object.assign({}, all, names, { '172.28.1.200': { name: 'unheaded-east', kind: 'container' }, '172.28.1.201': { name: 'wotan', kind: 'service' } }, { '172.28.1.5': all[ip(3)], '172.28.1.6': all[ip(4)] }, { '10.0.0.2': { name: 'east', kind: 'host' } }));
    check('a container that would read as a host', named().filter(n => n === 'east').length, 0);
    // Also when the host has no flow in this answer.
    const { '10.0.0.2': _east, ...others2 } = names;
    hosts = [{ id: 'east' }, { id: 'west' }]; for (const fn of intervals.refreshHosts) fn(); await settle();
    await draw(ring(stack).concat(flow('172.28.1.200', ip(0), 80)), Object.assign({}, all, others2, { '172.28.1.200': { name: 'unheaded-east', kind: 'container' } }));
    check('nor as one that is quiet now', named().filter(n => n === 'east').length, 0);
    W = 1500; resized(); await draw(stack.map((_n, i) => flow(ip(i), ip((i + 1) % stack.length), 80)), all);
    check('with room a name is whole', texts.some(t => t.text === 'unheaded-logstore-writer' || t.text === 'logstore-writer'), true);
    const spot = drawn[0]; canvas.onmousemove({ offsetX: spot.x, offsetY: spot.y });
    const tip = texts.filter(t => t.x > spot.x);
    check('under the pointer it is whole, with its address', [tip.some(t => /^unheaded-[a-z-]+$/.test(t.text) && t.text.length > 15), tip.some(t => /^172\.28\.1\.\d+$/.test(t.text))].join(), 'true,true');
    canvas.onmousemove({ offsetX: 1, offsetY: 1 });
    check('and beside it nothing', texts.some(t => /^172\.28\.1\.\d+$/.test(t.text)), false);
    const plain = new Set(texts.map(t => t.text + t.x));
    const far = drawn.reduce((a, d) => (d.x > a.x ? d : a));
    canvas.onmousemove({ offsetX: far.x, offsetY: far.y });
    const box = texts.filter(t => !plain.has(t.text + t.x));
    check('the box of a node at the right edge stays inside', box.length > 2 && box.every(t => t.x >= 0 && t.x + t.text.length * 6.6 <= W), true);
    canvas.onmouseleave();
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
