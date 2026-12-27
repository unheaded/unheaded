// SPDX-License-Identifier: GPL-3.0-or-later
// Tyrin's page while a person works on it: what is typed and what has the
// focus survive a redraw, a connection that came back is said to be back, and
// a verdict recorded elsewhere shows after a note was typed here.
// Run: node typing.cjs ../web/app.js
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
let fails = 0;
const check = (name, got, want) => { const ok = JSON.stringify(got) === JSON.stringify(want); if (!ok) fails++; console.log((ok ? 'ok   ' : 'FAIL ') + name + ': ' + JSON.stringify(got) + (ok ? '' : ' want ' + JSON.stringify(want))); };
const els = {};
const mk = () => ({ textContent: '', value: '', dataset: {}, style: {}, on: {}, classList: { toggle() {}, contains: () => false }, setAttribute() {}, addEventListener(t, f) { this.on[t] = f; }, insertAdjacentHTML() {}, replaceChildren() {}, append() {} });
const get = s => (els[s] ||= mk());
// The rows, made again each time the page writes them.
let rows = [];
const groups = get('#groups');
let html = '';
Object.defineProperty(groups, 'innerHTML', { get: () => html, set(v) {
  html = v; document.activeElement = null;
  rows = [...v.matchAll(/data-id="([^"]*)" data-v="([^"]*)"[\s\S]*?class="note-in"[^>]*?value="([^"]*)"/g)].map(m => {
    const row = { dataset: { id: m[1], v: m[2] }, scrollIntoView() {} };
    const part = o => Object.assign(o, { closest: s => (s === '.row' ? row : s === '.seg button' && o.dataset.v ? o : null), focus() { document.activeElement = o; }, setSelectionRange(a, b) { o.selectionStart = a; o.selectionEnd = b; } });
    row.note = part({ dataset: {}, value: m[3], selectionStart: 0, selectionEnd: 0, classList: { contains: c => c === 'note-in' } });
    row.keep = part({ dataset: { v: 'keep' }, classList: { contains: () => false } });
    row.querySelector = s => (s === '.note-in' ? row.note : s.includes('"keep"') ? row.keep : null);
    return row;
  });
} });
global.document = { activeElement: null, querySelector: get, getElementById: id => get('#' + id), querySelectorAll: s => (s === '.row' ? rows : []), createElement: mk };
global.location = { hash: '' }; global.window = { addEventListener() {} };
const every = []; global.setInterval = f => every.push(f);
let timer = null; global.setTimeout = f => { timer = f; return 1; }; global.clearTimeout = () => { timer = null; };
const state = { snapshot: 's', rubric: 'r', source: 's', items: ['one', 'two'].map(id => ({ id, name: id, where: 'go.mod', sec: 'Go' })), recs: {}, verdicts: {}, writable: true };
let answer = () => ({ status: 200, body: state });
const posts = []; let release, refuse = null;
global.fetch = async (url, o) => {
  if (o.method === 'POST') { posts.push(JSON.parse(o.body)); await new Promise(r => { release = r; }); if (refuse) return { ok: false, status: 500, json: async () => refuse }; return { ok: true, status: 200, json: async () => ({ changed: true, state: { ...posts.at(-1), at: '2026-12-27T10:00:00Z' } }) }; }
  if (url.startsWith('/api/v1/advisories')) return { ok: false, status: 404 };
  const a = answer();
  return { ok: a.status === 200, status: a.status, headers: { get: () => '"1"' }, json: async () => a.body };
};
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise(r => setImmediate(r)); };
const type = (row, text) => { row.note.focus(); row.note.value = text; row.note.setSelectionRange(text.length, text.length); groups.on.input({ target: row.note }); };
(async () => {
  (0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
  await settle();
  type(rows[0], 'because');
  timer(); await settle(); // the typing paused: it is being saved
  check('the note keeps the focus when it is saved', document.activeElement === rows[0].note, true);
  type(rows[0], 'because it is ours');
  release(); await settle();
  check('what was typed since is there', [rows[0].note.value, rows[0].note.selectionStart], ['because it is ours', 18]);
  timer(); await settle(); release(); await settle();
  check('and saved', posts.at(-1).note, 'because it is ours');

  document.activeElement = null;
  state.verdicts = { one: { v: 'cut', note: 'by another', at: '2026-12-27T11:00:00Z' } };
  await every[0](); await settle();
  check("another person's verdict shows", [rows[0].dataset.v, rows[0].note.value], ['cut', 'by another']);

  rows[1].keep.focus();
  groups.on.click({ target: rows[1].keep });
  check('a pressed button keeps the focus', document.activeElement === rows[1].keep, true);
  await settle(); release(); await settle();

  answer = () => { throw new Error('gone'); };
  await every[0]();
  check('lost', /Lost the connection/.test(get('#status').textContent), true);
  answer = () => ({ status: 304 });
  await every[0]();
  check('and back', get('#status').textContent, 'Verdicts are live and saved to the log.');

  answer = () => ({ status: 200, body: { ...state, stale: true, verdicts_read_at: '2026-12-27T10:30:00Z', age_seconds: 9000 } });
  await every[0](); await settle();
  check('verdicts that could not be read anew say their age', /cannot read its verdicts.* 2 hours old/.test(get('#status').textContent), true);
  answer = () => ({ status: 200, body: state });
  await every[0](); await settle();
  check('and no more once they are read', get('#status').textContent, 'Verdicts are live and saved to the log.');
  refuse = { error: 'it is not known', unsure: true };
  groups.on.click({ target: rows[0].keep });
  await settle(); release(); await settle();
  check('an unknown end is told as one', [/not known whether the verdict was kept/.test(get('#status').textContent), /Could not save/.test(get('#status').textContent)], [true, false]);
  refuse = { error: 'could not save' };
  groups.on.click({ target: rows[0].keep });
  await settle(); release(); await settle();
  check('and a refusal as a refusal', /Could not save/.test(get('#status').textContent), true);
  console.log(fails ? fails + ' FAILED' : 'ALL OK');
  process.exit(fails ? 1 : 0);
})();
