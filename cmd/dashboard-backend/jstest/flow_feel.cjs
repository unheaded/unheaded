// SPDX-License-Identifier: GPL-3.0-or-later
// How the flows page feels (2026-12-17): sharp on any screen, a new picture
// glides instead of jumping, a node lingers when its connections end, a node
// can be pointed at and chosen, and the table neither shuffles under the
// pointer nor loses its rows on a refresh.
// Run: node flow_feel.cjs ../static/dashboard.js
const fs = require('fs');
const path = require('path');
const h = require('./harness.cjs');
const W = 1200, H = 500;

// A canvas that records what is painted and how faint it is.
let arcs = [], texts = [], strokes = [], rings = [], transform = null;
const ctx = (() => {
  let alpha = 1, stack = [], at = null, font = '', style = '', dash = [], ring = null;
  const self = {
    save() { stack.push(alpha); }, restore() { alpha = stack.pop(); },
    setTransform(...a) { transform = a; },
    clearRect() { arcs = []; texts = []; strokes = []; rings = []; },
    beginPath() { at = null; ring = null; }, moveTo(x, y) { at = at || { x, y }; }, lineTo() {}, closePath() { at = null; },
    setLineDash(d) { dash = d; },
    arc(x, y, r) { arcs.push({ x, y, r, alpha }); ring = { x, y, r }; },
    stroke() { if (at) strokes.push({ x: at.x, y: at.y, alpha, dashed: dash.length > 0, style }); else if (ring) rings.push(Object.assign({ style }, ring)); },
    fillText(text, x, y) { texts.push({ text: String(text), x, y, alpha, font }); },
  };
  return new Proxy(self, {
    get: (t, k) => (k in t ? t[k] : () => ({})),
    set: (t, k, v) => { if (k === 'globalAlpha') alpha = v; if (k === 'font') font = v; if (k === 'strokeStyle') style = v; return true; },
  });
})();
const canvas = document.getElementById('flow-canvas');
canvas.parentElement = { clientWidth: W, clientHeight: H };
canvas.getContext = () => ctx;
window.devicePixelRatio = 2;

// Motion on, and the frames run when the test says.
let still = false, frames = [];
window.matchMedia = q => ({ matches: still && /reduce/.test(q), addEventListener() {} });
window.requestAnimationFrame = fn => { frames.push(fn); return frames.length; };
const frame = ts => { const run = frames; frames = []; run.forEach(fn => fn(ts)); };

// The controls' handlers, as a browser would call them.
const on = {};
for (const id of ['flow-pause', 'flow-filter-clear', 'flow-table-wrapper']) {
  document.getElementById(id).addEventListener = (ev, fn) => { on[id + ' ' + ev] = fn; };
}
const pauseClass = new Set();
document.getElementById('flow-pause').classList = { toggle: (c, on) => (on ? pauseClass.add(c) : pauseClass.delete(c)), add() {}, remove() {}, contains: c => pauseClass.has(c) };
document.addEventListener = (ev, fn) => { on['document ' + ev] = fn; };
window.addEventListener = (ev, fn) => { on['window ' + ev] = fn; };

const flow = (src, dst, dp, o) => Object.assign({ key: { src_addr: src, dst_addr: dst, src_port: 45000, dst_port: dp, protocol: 6 }, bytes_in: 100, packets_in: 1, state: 'established', last_seen: 1_000_000 }, o);
const names = {
  '10.0.0.1': { name: 'west', kind: 'host', source: 'hosts' }, '10.0.0.2': { name: 'east', kind: 'host', source: 'hosts' },
  '172.28.1.5': { name: 'wotan', kind: 'container', source: 'dns' }, '172.28.1.6': { name: 'akira', kind: 'container', source: 'dns' },
  '172.28.1.7': { name: 'kanban', kind: 'container', source: 'dns' },
};
let answer = { source: 'ebpf', stats: {}, active_flows: [], names, port_names: { 18001: 'wotan-grpc' } };
const ok = { source: 'ebpf', stats: {}, names, port_names: { 18001: 'wotan-grpc' } };

h.run({
  routes: { '/api/v1/flows': () => answer },
  steps: async ({ check, settle, intervals, clickTab, advance, prop }) => {
    const refresh = async flows => { answer = Object.assign({}, ok, { active_flows: flows }); for (const fn of intervals.refreshFlows) fn(); await settle(); };
    const outage = async () => { answer = { __status: 503, error: 'ebpf ingestor not active' }; for (const fn of intervals.refreshFlows) fn(); await settle(); };
    // A node is the circle just above its name (the glow around it is larger).
    const node = label => {
      const t = texts.find(x => x.text === label);
      const mine = t && arcs.filter(a => Math.abs(a.x - t.x) < 1 && a.y < t.y);
      if (!mine || !mine.length) return undefined;
      const y = Math.max(...mine.map(a => a.y));
      return mine.filter(a => a.y === y).sort((a, b) => a.r - b.r)[0];
    };
    const rows = () => prop('flow-table-body', 'children');
    const srcs = () => rows().map(tr => String(tr.children[0].textContent).split(':')[0]).join(',');

    await settle(); clickTab('flows'); await settle();
    const A = [flow('10.0.0.1', '172.28.1.5', 18001, { bytes_in: 900 }), flow('10.0.0.2', '172.28.1.6', 4242, { bytes_in: 50 })];
    await refresh(A);

    // Sharp: the canvas has the screen's pixels, the picture the page's.
    check('the canvas holds the screen\'s pixels', [canvas.width, canvas.height, canvas.style.width, canvas.style.height].join(), [2 * W, 2 * H, W + 'px', H + 'px'].join());
    check('painted at two screen pixels a page pixel', JSON.stringify(transform), JSON.stringify([2, 0, 0, 2, 0, 0]));
    check('and laid out in page pixels', arcs.every(a => a.x > 0 && a.x < W && a.y > 0 && a.y < H), true);
    check('the first picture comes at once', [!!node('west'), frames.length].join(), 'true,0');

    // Glide: kanban arrives on the right, so wotan moves down. The picture
    // goes there in steps and ends where the new layout says.
    const was = node('wotan').y;
    await refresh(A.concat(flow('10.0.0.1', '172.28.1.7', 80)));
    check('a new picture is not drawn at once', node('wotan').y, was);
    check('it asks for frames', frames.length, 1);
    frame(1000);
    const first = node('wotan').y;
    frame(1150);
    const half = node('wotan').y, kanban = node('kanban');
    check('half way it is between', first === was && half !== was, true);
    check('a node that comes fades in', kanban && kanban.alpha > 0.01 && kanban.alpha < 1, true);
    check('an edge\'s port waits until the line is nearly there', texts.some(t => t.text === ':80 (1)'), false);
    frame(1300);
    const end = node('wotan').y;
    check('the glide ends', frames.length, 0);
    check('where the layout put it', end !== was && Math.abs(half - was) < Math.abs(end - was), true);
    check('everything whole again', [node('kanban').alpha, texts.find(t => t.text === ':80 (1)').alpha].join(), '1,1');

    // A new size mid-glide: the end at once, and the glide stops.
    await refresh(A);
    frame(1500);
    on['window resize']();
    const kanbanNow = node('kanban');
    frame(1550);
    check('a resize mid-glide draws the end at once', [kanbanNow && kanbanNow.alpha, frames.length].join(), '0.45,0');
    // Leaving the page mid-glide stops it; coming back draws the end.
    await refresh(A.concat(flow('10.0.0.1', '172.28.1.7', 80)));
    frame(1600);
    clickTab('overview');
    frame(1650);
    check('leaving the page mid-glide stops it', frames.length, 0);
    clickTab('flows');
    check('back on the page: the end at once', [node('kanban').alpha, frames.length].join(), '1,0');

    // The same flows again: nothing moves, and no label blinks.
    await refresh(A.concat(flow('10.0.0.1', '172.28.1.7', 80)));
    const seen = [];
    for (const ts of [2000, 2060, 2120, 2180, 2240, 2300]) { frame(ts); const t = texts.find(x => x.text === ':wotan-grpc (1)'); seen.push(t ? t.alpha : 0); }
    check('a label that stays is always there', seen.every(a => a === 1), true);

    // Asked for stillness, a new picture comes at once.
    still = true;
    advance(3000); // a refresh later, as in the page
    await refresh(A);
    check('reduced motion: the end at once, no frames', [frames.length, (node('kanban') || {}).alpha].join(), '0,0.45');

    // Linger: kanban's connection ended, so it stays, faint, until 30 s are past.
    check('a node whose connection ended stays faint', node('kanban').alpha < 0.5 && texts.some(t => t.text.includes('no connection now')), true);
    advance(31000);
    await refresh(A);
    check('and goes after 30 s', !!node('kanban'), false);

    // Hover: the node, its edges and their other ends stay; the rest dims.
    const west = node('west');
    canvas.onmousemove({ offsetX: west.x, offsetY: west.y });
    const lit = strokes.filter(s => Math.hypot(s.x - west.x, s.y - west.y) < west.r + 14); // its lines start at its edge
    const rest = strokes.filter(s => !lit.includes(s));
    check('pointing at a node lights its edges', lit.length > 0 && lit.every(s => s.alpha > 0.8), true);
    check('and dims the others', rest.length > 0 && rest.every(s => s.alpha < 0.2), true);
    check('east is dimmed, wotan is not', [node('east').alpha < 0.2, node('wotan').alpha].join(), 'true,1');
    check('a tooltip at once: name, address, source, flows', ['west', '10.0.0.1', 'host, said by hosts', '1 flows | 900B', 'click: only its connections'].every(t => texts.some(x => x.text === t)), true);
    check('the pointer says it can be clicked', canvas.style.cursor, 'pointer');
    canvas.onmouseleave();
    check('leaving puts it back', [node('east').alpha, texts.some(t => t.text === 'click: only its connections')].join(), '1,false');

    // Click: the table shows only west's connections, and says so.
    await refresh(A.concat(flow('10.0.0.2', '172.28.1.7', 80)));
    check('all three in the table', rows().length, 3);
    canvas.onclick({ offsetX: west.x, offsetY: west.y });
    check('a click keeps only its connections', srcs(), '10.0.0.1');
    check('and says whose', [prop('flow-filter', 'hidden'), prop('flow-filter-name', 'textContent')].join(), 'false,west (10.0.0.1)');
    check('the graph stays lit without the pointer', node('east').alpha < 0.2, true);
    check('the chosen node has a gold ring', rings.filter(r => Math.abs(r.x - west.x) < 1 && Math.abs(r.y - west.y) < 1).some(r => r.style === '#d4a843'), true);
    await refresh(A.concat(flow('10.0.0.2', '172.28.1.7', 80)));
    check('a refresh keeps the choice', srcs(), '10.0.0.1');
    on['flow-filter-clear click']();
    check('Show all brings them back', [rows().length, prop('flow-filter', 'hidden')].join(), '3,true');
    canvas.onclick({ offsetX: west.x, offsetY: west.y });
    canvas.onclick({ offsetX: west.x, offsetY: west.y });
    check('a second click on it too', rows().length, 3);
    canvas.onclick({ offsetX: west.x, offsetY: west.y });
    on['document keydown']({ key: 'Escape' });
    check('Escape too', [rows().length, prop('flow-filter', 'hidden')].join(), '3,true');
    canvas.onclick({ offsetX: west.x, offsetY: west.y });
    canvas.onclick({ offsetX: 2, offsetY: 2 });
    check('and a click where no node is', rows().length, 3);

    // The table changes its rows in place: the same row, new numbers.
    const before = rows().slice();
    await refresh([flow('10.0.0.1', '172.28.1.5', 18001, { bytes_in: 905 }), flow('10.0.0.2', '172.28.1.6', 4242, { bytes_in: 50 }), flow('10.0.0.2', '172.28.1.7', 80)]);
    check('a refresh keeps the rows', rows().every((tr, i) => tr === before[i]), true);
    check('with the new numbers', String(rows()[0].children[6].textContent), '905B');

    // Under the pointer the rows hold still.
    on['flow-table-wrapper pointerenter']({ pointerType: 'mouse' });
    const held = srcs();
    await refresh([flow('10.0.0.2', '172.28.1.6', 4242, { bytes_in: 99999 }), flow('10.0.0.2', '172.28.1.7', 80), flow('10.0.0.9', '172.28.1.7', 80)]);
    check('the order holds under the pointer', srcs().startsWith(held), true);
    check('a row that ended stays, greyed', rows()[0].className, 'flow-gone');
    check('a new one goes below', srcs().endsWith('10.0.0.9'), true);
    check('the note says why', /stay in place/.test(prop('flow-table-note', 'textContent')), true);
    on['flow-table-wrapper pointerleave']();
    check('leaving the table sorts it', [srcs(), rows().every(tr => tr.className === '')].join(), '10.0.0.2,10.0.0.2,10.0.0.9,true');

    // Held with many flows: at most 50 rows, and a flow still open is not
    // greyed because it left the first 50.
    const many = n => Array.from({ length: 70 }, (_, i) => flow('10.1.0.' + i, '172.28.1.5', 80, { bytes_in: (i + n) % 70 }));
    await refresh(many(0));
    on['flow-table-wrapper pointerenter']({ pointerType: 'mouse' });
    for (let n = 1; n < 8; n++) await refresh(many(n * 9));
    check('held, still at most 50 rows', rows().length, 50);
    check('held, open flows are not greyed', rows().every(tr => tr.className === ''), true);
    // Held: a flow still open that falls out of the first 50 keeps its row,
    // ungreyed, and is not pushed out by one that rose into them.
    on['flow-table-wrapper pointerleave']();
    const plain = Array.from({ length: 70 }, (_, i) => flow('10.1.0.' + i, '172.28.1.5', 80, { bytes_in: i }));
    await refresh(plain);
    on['flow-table-wrapper pointerenter']({ pointerType: 'mouse' });
    await refresh(plain.map((f, i) => (i === 69 ? Object.assign({}, f, { bytes_in: 0 }) : i === 0 ? Object.assign({}, f, { bytes_in: 1000 }) : f)));
    const r69 = rows().find(tr => String(tr.children[0].textContent).startsWith('10.1.0.69:'));
    check('held, a flow that fell out of the first 50 keeps its row', [!!r69, r69 && r69.className].join(), 'true,');
    // Full and held: a new flow takes an ended one's place.
    await refresh(many(70).slice(0, 69).concat(flow('10.9.9.9', '172.28.1.5', 80, { bytes_in: 999 })));
    const ended = rows().filter(tr => tr.className === 'flow-gone').length;
    check('full and held, a new flow still shows', [rows().length, srcs().includes('10.9.9.9')].join(), '50,true');
    check('in an ended one\'s place', ended < 50, true);
    on['flow-table-wrapper pointerleave']();
    on['flow-table-wrapper pointerenter']({ pointerType: 'touch' });
    await refresh(many(3));
    check('a tap does not hold the table', srcs().split(',')[0], '10.1.0.66');
    on['flow-table-wrapper pointerleave']();
    await refresh([flow('10.0.0.1', '172.28.1.5', 18001, { bytes_in: 905 }), flow('10.0.0.2', '172.28.1.6', 4242, { bytes_in: 50 }), flow('10.0.0.2', '172.28.1.7', 80)]);

    // Pause: the picture and the table stay; the counters do not.
    on['flow-pause click']();
    check('pause says so', [prop('flow-pause', 'textContent'), pauseClass.has('on')].join(), 'Resume,true');
    const pausedRows = srcs();
    await refresh([flow('10.0.0.1', '172.28.1.5', 1)]);
    check('paused, the table stays', srcs(), pausedRows);
    check('paused, the graph stays', !!node('east'), true);
    check('the counter does not', String(prop('flow-graph-count', 'textContent')), '1');
    check('the picture says it is paused', texts.some(t => / paused at /.test(t.text)), true);
    await outage();
    check('paused through an outage: the table stays', srcs(), pausedRows);
    check('and the graph', [node('east') && node('east').alpha].join(), '1');
    check('the counters say it', String(prop('flow-graph-count', 'textContent')), '--');
    await refresh([flow('10.0.0.1', '172.28.1.5', 1)]);
    on['flow-pause click']();
    check('resume shows the newest at once', [srcs(), prop('flow-pause', 'textContent'), pauseClass.has('on')].join(), '10.0.0.1,Pause,false');

    // An outage, not paused: the reason at once, nothing lingering.
    await outage();
    check('an outage says so at once', [texts.some(t => t.text === 'ebpf ingestor not active'), arcs.length].join(), 'true,0');

    // A chosen node that leaves the picture dims nothing, and the pointer
    // that rested on a node that left points at nothing.
    await refresh(A);
    const east = node('east');
    canvas.onclick({ offsetX: east.x, offsetY: east.y });
    canvas.onmousemove({ offsetX: east.x, offsetY: east.y });
    advance(31000);
    await refresh([flow('10.0.0.1', '172.28.1.5', 18001)]);
    check('a chosen node gone: nothing dimmed', [!!node('east'), node('wotan').alpha].join(), 'false,1');
    check('nothing under a still pointer', [texts.some(t => t.text === 'click: show every connection'), canvas.style.cursor].join(), 'false,');
    canvas.onmouseleave();
    // A scan's addresses that were not drawn do not linger after it.
    await refresh([flow('10.0.0.1', '172.28.1.5', 18001)].concat(Array.from({ length: 30 }, (_, i) => flow('203.0.113.' + i, '10.0.0.1', 22))));
    check('a scan: some left out', texts.some(t => / 6 more addresses without a name are not drawn/.test(t.text)), true);
    advance(3000);
    await refresh([flow('10.0.0.1', '172.28.1.5', 18001)]);
    check('after it, those left out do not linger', texts.some(t => /more addresses without a name/.test(t.text)), false);

    // The legend: colours from a class, the same as the lines'.
    const dir = path.dirname(process.argv[2]);
    const html = fs.readFileSync(path.join(dir, 'index.html'), 'utf8'), css = fs.readFileSync(path.join(dir, 'styles.css'), 'utf8');
    const js = fs.readFileSync(process.argv[2], 'utf8');
    const legend = html.slice(html.indexOf('class="flow-legend"'), html.indexOf('</section>', html.indexOf('class="flow-legend"')));
    check('the legend has no inline colour', /style=/.test(legend), false);
    const colour = st => (new RegExp('\\.legend-color\\.st-' + st + ' \\{ background: (#[0-9a-f]+)').exec(css) || [])[1];
    const line = st => (new RegExp(st + ": '(#[0-9a-f]+)'").exec(js) || [])[1];
    check('its colours are the lines\'', [colour('established') === line('established'), colour('opening') === line('syn_sent'), colour('closing') === line('close_wait'), colour('closed') === line('closed')].join(), 'true,true,true,true');
    check('the backend\'s syn_received is opening', line('syn_received'), line('syn_sent'));
    await refresh([flow('10.0.0.1', '172.28.1.5', 18001, { state: 'syn_received' })]);
    check('and dashed as one', strokes.length > 0 && strokes.every(s => s.dashed && s.style === line('syn_sent')), true);
    check('and anything else has its swatch', colour('new'), (/STATE_COLORS\[s\] \|\| '(#[0-9a-f]+)'/.exec(js) || [])[1]);
    // An inline canvas leaves room below it, and its wrapper grew by that at each resize.
    check('the canvas is a block', /\.flow-graph-wrapper canvas \{\s*display: block;/.test(css), true);
  },
});
