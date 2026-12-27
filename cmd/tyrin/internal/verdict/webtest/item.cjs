// SPDX-License-Identifier: GPL-3.0-or-later
// /#item=<id> on Tyrin's page (ADR-163): the dashboard's table links there.
// Run: node item.cjs ../web/app.js
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
let fails = 0;
const check = (name, got, want) => { const ok = got === want; if (!ok) fails++; console.log((ok ? 'ok   ' : 'FAIL ') + name + ': ' + JSON.stringify(got) + (ok ? '' : ' want ' + JSON.stringify(want))); };
const els = {}, scrolled = [], on = {};
const mk = () => ({ textContent: '', innerHTML: '', value: '', dataset: {}, style: {}, classList: { toggle() {}, add() {}, remove() {} }, setAttribute() {}, addEventListener() {}, appendChild() {}, focus() {}, insertAdjacentHTML() {}, replaceChildren() {}, append() {}, querySelectorAll: () => [] });
const get = s => (els[s] ||= mk());
const unesc = s => s.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&amp;/g, '&');
const rows = () => [...get('#groups').innerHTML.matchAll(/<div class="(row[^"]*)" data-id="([^"]*)"/g)].map(m => ({ cls: m[1], dataset: { id: unesc(m[2]) }, scrollIntoView() { scrolled.push(unesc(m[2])); } }));
global.document = { querySelector: get, getElementById: id => get('#' + id), querySelectorAll: s => s === '.row' ? rows() : [], createElement: mk, addEventListener() {}, activeElement: null };
global.location = { hash: '#item=a%2Fb%22%3Cimg%3E' };
global.window = { addEventListener: (ev, fn) => { on[ev] = fn; }, location: global.location };
const every = []; global.setInterval = fn => { every.push(fn); return 0; };
const item = id => ({ id, name: id, ver: '', where: 'go.mod', sec: 'Go modules' });
const evil = 'a/b"<img>';
const state = { snapshot: '2026-10-29', rubric: 'r', source: 's', caveats: {}, items: [item('one'), item(evil), item('two')], recs: {}, verdicts: {}, counts: {}, writable: false, seq: 1 };
let release; const held = new Promise(r => { release = r; });
const answer = (body, status) => ({ ok: !status, status: status || 200, headers: { get: () => '"1"' }, json: () => Promise.resolve(body) });
global.fetch = url => url.startsWith('/api/v1/state') ? Promise.resolve(answer(state)) : held.then(() => answer({ scanned_at: '2026-12-15T07:20:31Z', findings: [{ item: 'one', id: 'GHSA-1', version: '1' }] }));
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise(r => setImmediate(r)); };
const open = () => rows().filter(r => r.cls.includes('opened')).map(r => r.dataset.id).join();
(async () => {
  (0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
  await settle();
  check('the row of the address is opened', open(), evil);
  check('and in sight', scrolled.join(), evil);
  check('its id is no markup', get('#groups').innerHTML.includes('<img>'), false);
  release(); await settle();
  check('again after the advisories moved it', scrolled.join(), [evil, evil].join());
  get('#q').value = 'something'; location.hash = '#item=two'; on.hashchange();
  check('another one', open() + ' ' + scrolled.at(-1), 'two two');
  check('a search that could hide it is cleared', get('#q').value, '');
  for (const hash of ['#item=nobody', '#item=%E0%A4%A', '#item=', '#other', '']) { location.hash = hash; on.hashchange(); }
  check('what names nothing changes nothing', open() + ' ' + scrolled.length, 'two 3');
  await every[1](); await settle();
  check('a later report does not move the page', scrolled.length, 3);
  console.log(fails ? fails + ' FAILED' : 'ALL OK');
  process.exit(fails ? 1 : 0);
})();
