// SPDX-License-Identifier: GPL-3.0-or-later
// script: ../static/js/verdicts.js
// The /verdicts table (ADR-163): every row as text, sort, search, filters,
// the address, the CSV, and what the page says when there is no table.
// Run: node verdicts_table.cjs ../static/js/verdicts.js
const h = require('./harness.cjs');
const make = document.createElement;
document.createElement = t => {
  const e = make(t);
  e.attrs = {}; e.on = {};
  e.setAttribute = (k, v) => { e.attrs[k] = v; };
  e.addEventListener = (ev, fn) => { e.on[ev] = fn; };
  return e;
};
const on = {};
for (const id of ['vd-q', 'vd-verdict', 'vd-recommendation', 'vd-tier', 'vd-section', 'vd-advisories', 'vd-clear', 'vd-csv', 'vd-refresh']) {
  document.getElementById(id).addEventListener = (ev, fn) => { on[id] = fn; };
}
for (const id of ['vd-verdict', 'vd-recommendation', 'vd-tier', 'vd-section', 'vd-advisories']) document.getElementById(id).children.push({ value: '' }); // "all"
Object.assign(window.location, { hostname: 'west.example', pathname: '/verdicts', search: '?tier=T4&section=nowhere&verdict=<b>&sort=-advisories' });
let address = ''; window.history = { replaceState: (_s, _t, u) => { address = u; } };
let blob = null; global.Blob = class { constructor(parts) { blob = parts.join(''); } };
global.URL.createObjectURL = () => 'blob:x'; global.URL.revokeObjectURL = () => {};

const mark = '<img src=x onerror=alert(1)>';
const row = (id, o) => Object.assign({ id, name: id, version: '', section: 'Go modules', where: 'go.mod', recommendation: 'keep', tier: 'T3', reason: 'wide use', verdict: 'undecided', note: '', by: '', at: null, advisories: [], exploited: false, about: '', added: '' }, o);
const rows = [
  row('zeta', { version: '1.10', verdict: 'keep', by: 'stevie', at: '2026-11-20T10:00:00Z', note: 'fine, "really"' }),
  row('alpha', { version: '1.9', tier: 'T4', recommendation: 'cut', advisories: ['GHSA-1', 'GHSA-2'], exploited: true }),
  row('Beta', { version: '1.2', section: 'Python', verdict: 'shelve', tier: 'T4', note: '=HYPERLINK("http://x")' }),
  row('evil', { name: mark, note: mark, version: mark, section: mark, by: mark, verdict: 'replace', advisories: [mark], where: mark }),
];
const table = { generated_at: '2026-12-15T22:00:00Z', inventory: '2026-10-29', advisories_at: '2026-12-15T07:20:31Z', page_port: 20003, rows };
h.run({
  routes: { '/api/v1/verdicts': () => table },
  steps: async ({ check, settle, text, prop, setRoute }) => {
    await settle();
    const trs = () => prop('vd-body', 'children');
    const names = () => trs().map(tr => String(tr.children[0].children[0].textContent)).join(',').split(mark).join('EVIL');
    const head = i => prop('vd-head', 'children')[i];
    const sortBy = i => head(i).children[0].on.click();
    const reload = async () => { on['vd-refresh'](); await settle(); };
    const set = (id, v) => { document.getElementById(id).value = v; on[id](); };

    // The address: what is right in it holds, what is not is left out.
    check('the address filters and sorts', names(), 'alpha,Beta');
    check('what it says wrongly is dropped', address, '/verdicts?tier=T4&sort=-advisories');
    check('the filter shows it', document.getElementById('vd-tier').value, 'T4');
    check('aria-sort', head(9).attrs['aria-sort'], 'descending');

    on['vd-clear']();
    check('clear shows all', trs().length, 4);
    sortBy(0);
    check('by name, any case', names(), 'EVIL,alpha,Beta,zeta');
    check('aria-sort moved', [head(0).attrs['aria-sort'], head(9).attrs['aria-sort']].join(), 'ascending,none');
    sortBy(0);
    check('again turns it round', names(), 'zeta,Beta,alpha,EVIL');
    sortBy(1);
    check('versions as numbers', names().startsWith('EVIL') ? names() : names(), 'EVIL,Beta,alpha,zeta');
    sortBy(8);
    check('an empty cell comes last', names().startsWith('zeta'), true);
    sortBy(8);
    check('also turned round', names().startsWith('zeta'), true);

    sortBy(0);
    check('the counts', text('vd-counts'), '4 of 4: 1 undecided, 1 keep, 1 replace, 1 other');
    set('vd-verdict', 'other');
    check('other is what no verdict of ours is', names(), 'Beta');
    check('the counts follow', text('vd-counts'), '1 of 4: 1 other');
    set('vd-verdict', ''); set('vd-advisories', 'exploited');
    check('exploited', names(), 'alpha');
    set('vd-advisories', 'none'); set('vd-section', 'Go modules');
    check('filters combine', names(), 'zeta');
    on['vd-clear'](); set('vd-q', 'ghsa-2');
    check('the search finds an advisory', names(), 'alpha');
    check('and is in the address', address, '/verdicts?q=ghsa-2');
    set('vd-q', 'nothing like it');
    check('nothing is said', [trs().length, prop('vd-none', 'hidden')].join(), '0,false');
    on['vd-clear']();

    const evil = trs()[0];
    const all = [evil, ...evil.children, ...evil.children.flatMap(c => c.children)];
    check('no cell is markup', all.some(e => String(e.innerHTML).includes('<img')), false);
    check('the text is there', String(evil.children[0].children[0].textContent), mark);
    rows[3].verdict = mark; rows[3].id = 'a/b"#?&' + mark; await reload();
    const bad = trs()[0], parts = [bad, ...bad.children, ...bad.children.flatMap(c => c.children)];
    check('nor is a verdict', [parts.some(e => String(e.innerHTML).includes('<img')), parts.some(e => e.className === 'badge c-other')].join(), 'false,true');
    check('nor an id', bad.children[0].children[0].href, 'https://west.example:20003/#item=' + encodeURIComponent(rows[3].id));
    rows[3].verdict = 'replace'; rows[3].id = 'evil'; await reload();
    const a = trs()[1].children[0].children[0];
    check('a row links to Tyrin', a.href + ' ' + a.rel, 'https://west.example:20003/#item=alpha noopener');
    check('live from when', /^Live from Tyrin at .*the inventory of 2026-10-29\. Advisories checked/.test(text('vd-live')), true);

    set('vd-q', 'fine'); on['vd-csv']();
    check('the CSV is the view', blob.trim().split('\r\n').length, 2);
    check('quotes doubled', blob.includes('"fine, ""really"""'), true);
    set('vd-q', 'hyperlink'); on['vd-csv']();
    check('no formula', blob.includes(`"'=HYPERLINK(""http://x"")"`), true);
    on['vd-clear'](); on['vd-csv']();
    for (const start of ['=', '+', '-', '@', '\t']) {
      rows[0].note = start + '1'; on['vd-csv']();
      check('a cell that starts with ' + JSON.stringify(start), blob.includes(`,"'` + start + '1",'), true);
      rows[0].note = 'x; ' + start + '1\n' + start + '2'; on['vd-csv']();
      if (start !== '\t') check('and one behind a separator', blob.includes(`"x; '${start}1\n'${start}2"`), true);
    }
    rows[0].note = 'x;"=1+1;y'; on['vd-csv']();
    check('nor behind a quote', blob.includes(`"x;""'=1+1;y"`), true);
    rows[0].note = '\n'.repeat(40000); const t1 = process.hrtime.bigint(); on['vd-csv']();
    check('in no time', Number(process.hrtime.bigint() - t1) / 1e6 < 500, true);
    rows[0].note = '';

    // "When" is a time, not a text.
    const at = rows.map(r => r.at);
    ['10:00:00.5Z', '10:00:00.123Z', '10:00:00Z', '11:30:00+02:00'].forEach((t, i) => { rows[i].at = '2026-11-20T' + t; });
    await reload(); sortBy(8);
    check('by time', names(), 'EVIL,Beta,alpha,zeta');
    rows.forEach((r, i) => { r.at = at[i]; });
    await reload(); sortBy(0);

    // No report: the column claims nothing.
    table.advisories_at = null; await reload();
    check('no advisory report', String(trs()[0].children[9].textContent), '?');
    check('and no filter that claims one', document.getElementById('vd-advisories').children.length, 1);
    on['vd-csv']();
    check('nor does the CSV', [blob.split('"unknown","unknown"').length - 1, blob.includes('"false"')].join(), '4,false');
    table.page_url = 'https://tyrin.example'; await reload();
    check('another address of the page', trs()[1].children[0].children[0].href.startsWith('https://tyrin.example/#item='), true);

    // 2,000 rows: 235 today, and the table's way out is at 5,000 (ADR-163 E3).
    table.rows = Array.from({ length: 2000 }, (_, i) => row('c' + i, { version: String(i % 97) }));
    const t0 = process.hrtime.bigint();
    await reload(); sortBy(1);
    const ms = Number(process.hrtime.bigint() - t0) / 1e6;
    check('2,000 rows drawn and sorted in under a second' + (ms < 1000 ? '' : ' (' + ms + ' ms)'), ms < 1000 && trs().length === 2000, true);

    for (const [answer, want] of [
      [{ __status: 401 }, 'Log in to see the register.'],
      [{ __status: 503, error: 'Tyrin is not answering' }, 'Tyrin is not answering.'],
      [{ __status: 503, error: 'Tyrin is not configured' }, 'Tyrin is not configured.'],
      [{ __status: 200, something: 'else' }, 'The dashboard answered 200.']]) {
      setRoute('/api/v1/verdicts', () => answer);
      await reload();
      check('no table: ' + want, [text('vd-wait-text'), prop('vd-page', 'className')].join(), want + ',vd-page vd-loading vd-failed');
    }
  }
});
