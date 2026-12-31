// SPDX-License-Identifier: GPL-3.0-or-later
// script: ../static/js/map.js
// The map page draws every part from one record (/api/v1/map), puts its words
// in as text, and says why when there is no record to draw.
// Run: node map.cjs ../static/js/map.js [record.json]
process.exitCode = 1;
const fs = require('fs'), vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const html = fs.readFileSync(__dirname + '/../static/map.html', 'utf8');
const evil = '<img src=x onerror=alert(1)>';
const place = (name, x, y, date, state, icon, road) => ({ name, x, y, sub: 'sub of ' + name, date, state, icon, road, say: name + ' speaks', src: 'commit:x' });
const small = {
  schema: 1, commit: '0123456789abcdef', commit_date: '2026-03-10', built: '2026-03-10T06:00:00Z', closed: 1, progress: '~70%', unpushed: 3,
  days: { '2026-01-05': 4, '2026-03-10': 2 }, quiet: [{ from: '2026-01-05', to: '2026-03-10' }], left: ['Ship it'], not_read: ['the board'],
  adrs: [{ num: '1', title: evil, class: 'force', status: 'Accepted', date: '2026-01-06' }, { num: '2', title: 'Odd', class: 'unknown', status: '?', date: '2026-03-01' }],
  mirror: [{ subject: 'A gate', declared: 'Open', found: 'Passed' }], problems: ['a source is gone'],
  plan_counts: [{ name: 'S-A', done: 1, all: 2, open: 'x' }], sittings_done: 0, open_asks: ['Q1'], branches: [{ name: 'main', behind: 1234, moved: '2026-01-05' }],
  findings: { high: { open: 1, accepted: 0, resolved: 0 } }, trend: [{ date: '2026-02-01', open: 5, accepted: 0 }, { date: '2026-03-01', open: 1, accepted: 1 }],
  high: [{ host: 'West', text: 'High one', stale: true }], expiry: [{ date: '2026-04-01', n: 1 }],
  all_plans: [{ name: 'S-OPEN', changed: '2026-03-10', done: 1, all: 3, phases: [{ n: 0, name: 'START', done: 1, all: 1 }, { n: 1, name: 'END', done: 0, all: 2 }] }, { name: 'S-SHUT', changed: '2026-03-01', done: 2, all: 2 }],
  merges: [{ hash: 'abc', date: '2026-03-10', subject: 'Merge ' + evil }], unmerged: [{ name: 'feat/x', moved: '2026-03-09', ahead: 2 }],
  register: [{ key: 'FND-1', title: evil, severity: 'high', state: 'open' }, { key: 'FND-2', title: 'Two', severity: 'low', state: 'accepted', until: '2026-04-01' }],
  milestones: [{ phase: '3', name: 'Ship it', status: 'pending' }],
  evidence: { at: '2026-03-10T05:00:00Z', counts: { pass: 9, fail: 1 }, not_passing: [{ key: 'host-probe:h:b', verdict: 'fail', at: '2026-03-09T00:00:00Z', detail: evil }] },
  content: {
    ages: [{ from: '2026-01-05', to: '', short: '1', name: 'Age 1' }], tracks: [{ name: 'Track', items: [{ date: '2026-01-05', label: 'First', state: 'done', src: 'x' }] }],
    series: [{ from: '2026-01-05', to: '', label: 'Series', state: 'open', src: 'x' }],
    places: [place(evil, 128, 520, '2026-01-05', 'done', 'ship', true), place('Two', 232, 440, '2026-02-01', 'open', 'well', true), place('Side', 1085, 352, '2026-02-02', 'done', 'keep', false)],
    ahead: [{ x: 716, y: 560, plan: 1 }, { x: 764, y: 612, plan: 1 }, { x: 1050, y: 488, plan: 1 }, { x: 1122, y: 500, plan: 1 }, { x: 1005, y: 712, plan: 1 }],
    queue: [{ name: 'S-Q', does: 'q', closed: true }], upc: [{ step: 'Doom', done: true, note: 'Done' }], let_go: [{ when: '2026-02-02', what: 'Fiber', why: 'no need', src: 'x' }],
    sittings: [{ phase: 9, name: 'Sit', length: '1 h' }], asks: [{ id: 'Q1', question: 'Why?', recommend: 'Yes' }], seats: [{ seat: 'Captain', word: 'Go' }], notes: [{ id: 'asks', text: 'More' }],
  },
};

class El {
  constructor(tag) { this.tag = tag; this.kids = []; this.attrs = {}; this.style = {}; this.dataset = {}; this.own = ''; this.hidden = false; this.value = ''; this.className = '';
    const set = new Set(); this.classes = set; this.classList = { add: c => set.add(c), toggle: (c, on) => (on ? set.add(c) : set.delete(c)) }; }
  set textContent(v) { this.own = String(v); this.kids = []; }
  get textContent() { return this.own + this.kids.map(k => k.textContent).join(' '); }
  set innerHTML(v) { this.markup = v; } get innerHTML() { return this.markup || ''; }
  setAttribute(k, v) { if (/NaN|undefined/.test(String(v))) throw new Error(`${this.tag} ${k}="${v}"`); this.attrs[k] = String(v); if (k.startsWith('data-')) this.dataset[k.slice(5)] = String(v); }
  getAttribute(k) { return this.attrs[k]; }
  append(...a) { this.kids.push(...a.map(x => (x instanceof El ? x : Object.assign(new El('#text'), { own: String(x) })))); }
  replaceChildren(...a) { this.kids = []; this.own = ''; this.append(...a); }
  querySelector() { return new El('path'); }
  remove() {}
  getComputedTextLength() { return 40; }
  getBoundingClientRect() { return { width: 10, height: 10, left: 0, bottom: 0 }; }
  // a road 2,000 long that passes through every place, so each is found on the way
  getTotalLength() { return 2000; }
  getPointAtLength(l) { const n = this.attrs.d.match(/-?[\d.]+/g).map(Number), p = [[n[0], n[1]]]; for (let i = 6; i < n.length; i += 6) p.push([n[i], n[i + 1]]); const q = p[Math.min(p.length - 1, Math.floor(l / 2000 * p.length))]; return { x: q[0], y: q[1] }; }
  insertRow() { const r = new El('tr'); this.kids.push(r); return r; }
  insertCell() { const c = new El('td'); this.kids.push(c); return c; }
  get tBodies() { return this.kids.filter(k => k.tag === 'tbody'); }
  all() { return this.kids.flatMap(k => [k, ...k.all()]); }
}
async function page(status, body) {
  const els = {};
  for (const m of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) { els[m[2]] = new El(m[1]); els[m[2]].hidden = /\shidden[\s>]/.test(m[0]); }
  for (const id of ['reg', 'at']) els[id].kids.push(new El('tbody'));
  const asked = [], errors = [], timers = [];
  const ctx = { document: { getElementById: id => els[id] || null, createElementNS: (_, t) => new El(t), createElement: t => new El(t), createTextNode: s => Object.assign(new El('#text'), { own: s }), hidden: false },
    fetch: async url => { asked.push(url); return { ok: status < 300, status, json: async () => { if (body === undefined) throw new Error('no json'); return JSON.parse(JSON.stringify(body)); } }; },
    setTimeout: f => timers.push(f), clearTimeout() {}, matchMedia: () => ({ matches: false }), console: { error: (...a) => errors.push(a.map(String).join(' ')) },
    Node: El, Option: class extends El { constructor(t, v) { super('option'); this.own = t; this.value = v; } }, innerWidth: 1000, innerHeight: 800 };
  ctx.window = ctx;
  vm.runInNewContext(src, ctx);
  for (let i = 0; i < 10; i++) await new Promise(setImmediate);
  return { els, asked, errors, timers, text: id => els[id].textContent };
}
let fails = 0;
const check = (name, got, want = true) => { const ok = got === want; if (!ok) fails++; console.log((ok ? 'ok   ' : 'FAIL ') + name + (ok ? '' : ': ' + JSON.stringify(got) + ' want ' + JSON.stringify(want))); };
(async () => {
  const real = process.argv[3] && JSON.parse(fs.readFileSync(process.argv[3]));
  if (real) {
    const p = await page(200, real);
    check('today\'s record draws: ' + p.errors.join(), p.errors.length, 0);
    for (const id of ['open-plans', 'merges', 'unmerged', 'reg', 'evid', 'tg', 'ord', 'seats', 'mir', 'km', 'map']) check(id + ' is filled', p.els[id].kids.length > 0);
    for (const id of ['mp-from', 's-plans', 's-sat', 's-asks', 's-find', 's-find2', 's-ev', 's-ev2', 's-push', 'n-hours', 'notread']) console.log('     ' + id + ': ' + p.text(id));
    process.exit(fails ? 1 : 0);
  }
  let p = await page(200, small);
  check('one address asked', p.asked.join(), '/api/v1/map');
  check('drawn without an error: ' + p.errors.join(), p.errors.length, 0);
  check('the page is shown', p.els['mp-body'].hidden, false);
  check('a plan with steps open, by phase', /S-OPEN 1 of 3/.test(p.text('open-plans')) && /END 0 of 2 Not begun/.test(p.text('open-plans')));
  check('a closed plan is not among the open', !/S-SHUT/.test(p.text('open-plans')) && /S-SHUT/.test(p.text('closed-plans')));
  check('findings counted', p.text('s-find2'), '1 open, 1 accepted');
  check('checks counted', p.text('s-ev'), '9 of 10');
  check('commits not pushed', p.text('s-push'), '3');
  check('what could not be verified is shown', p.els['prob-box'].hidden === false && /a source is gone/.test(p.text('prob')));
  check('an old record says so', p.els.old.hidden, false);
  check('every place is on the map', small.content.places.every(q => p.text('km').includes(q.name)));
  check('words go in as text', Object.values(p.els).flatMap(e => [e, ...e.all()]).some(e => (e.markup || '').includes('<img')), false);
  check('the finding\'s own words are there', p.text('reg').includes(evil));
  p.els.fs.value = 'low'; p.els.fs.onchange();
  check('the filter narrows the findings', p.els.reg.tBodies[0].kids.length === 1 && p.text('fn') === '1 shown');
  p.els.hp.onclick(); check('the walk can be paused', p.text('hp'), 'Walk');

  p = await page(200, { ...small, unpushed: -1, evidence: undefined, mirror: [], problems: undefined });
  check('what was not read is not a zero', p.text('s-push') + ', ' + p.text('s-ev'), 'Not read, Not read');
  check('nothing in the Mirror is said', p.els['mir-none'].hidden, false);
  check('no box for no problem', p.els['prob-box'].hidden, true);
  for (const [status, body, want] of [[401, {}, 'Log in'], [403, {}, 'admin or operator'], [503, { error: 'no map record' }, 'no map record'], [200, { schema: 9 }, 'answered 200'], [502, undefined, 'answered 502']]) {
    p = await page(status, body);
    check(status + ' says why and draws nothing', p.text('mp-say').includes(want) && p.els['mp-body'].hidden === true && !p.els.km.kids.length);
  }
  console.log(fails ? fails + ' FAILED' : 'ALL OK'); process.exit(fails ? 1 : 0);
})();
