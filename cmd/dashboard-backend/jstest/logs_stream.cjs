// SPDX-License-Identifier: GPL-3.0-or-later
// script: ../static/js/log-viewer.js
// The Logs page says what it is doing and never sits at "connecting"
// (ADR-164): the live view opening, held back, in trouble, renewed, refused
// and lost; a line once and in its place, however it came.
// Run: node logs_stream.cjs ../static/js/log-viewer.js
const h = require('./harness.cjs');
const sources = [];
global.EventSource = class {
  constructor(url) { this.url = url; this.on = {}; sources.push(this); }
  addEventListener(ev, fn) { this.on[ev] = fn; }
  close() { this.closed = true; }
};
let timers = new Map(), next = 0;
global.setTimeout = (fn, ms) => { timers.set(++next, { fn, ms }); return next; };
global.clearTimeout = id => { timers.delete(id); };
const pass = ms => { for (const [id, t] of [...timers]) if (t.ms === ms) { timers.delete(id); t.fn(); } };
const on = {};
for (const id of ['log-service', 'log-level', 'log-search', 'log-timerange', 'log-autoscroll']) {
  document.getElementById(id).addEventListener = (ev, fn) => { on[id + ':' + ev] = fn; };
}
const line = (id, time, message) => ({ id, timestamp: '2026-12-15T' + time + 'Z', host: 'west', service: 'wotan', level: 'info', message: message || id });
let history = () => [line('b', '20:00:02')];
h.run({
  routes: { '/api/v1/logs/services': () => ['huginn.service', 'unheaded-wotan'], '/api/v1/logs': () => history() },
  steps: async ({ check, settle, text, rows, prop, fetched, fireIntervals, liveIntervals }) => {
    const live = () => sources[sources.length - 1];
    const said = () => text('log-status');
    const shown = () => prop('log-output', 'children').map(r => r.children.length ? String(r.children[3].textContent) : String(r.textContent)).join(',');
    const reads = () => fetched.filter(u => u.startsWith('/api/v1/logs?')).length;

    check('it says connecting', said(), 'connecting...');
    check('the services are offered', prop('log-service', 'children').map(o => o.value).join(), 'huginn.service,unheaded-wotan');
    live().onopen();
    check('then streaming', said(), 'streaming');
    check('both places say so', text('log-status-bar'), 'streaming');

    live().onmessage({ data: JSON.stringify(line('c', '20:00:03')) });
    live().onmessage({ data: JSON.stringify(line('b', '20:00:02')) });
    live().onmessage({ data: JSON.stringify(line('a', '20:00:01')) });
    live().onmessage({ data: 'not JSON' });
    check('each line once, in the order of its time', shown(), 'a,b,c');
    check('the count', text('log-count'), '3 entries');

    live().on.trouble({ data: '{"error":"the log store does not answer"}' });
    check('a store in trouble', said(), 'error: the log store does not answer');
    check('the stream is kept', live().closed, undefined);
    history = () => [line('b', '20:00:02'), line('gap', '20:00:02.5')];
    live().on.trouble({ data: '{}' }); await settle();
    check('and over it', said(), 'streaming');
    check('the history fills what the trouble left out', shown(), 'a,b,gap,c');
    live().on.skipped({ data: '{}' });
    check('skipped lines are said', /more lines came at once/.test(shown()), true);

    let n = sources.length;
    live().on.renew({ data: '{}' });
    check('renew opens another', sources.length, n + 1);
    check('and closes the old', sources[n - 1].closed, true);
    check('without a word', said(), 'streaming');
    let r = reads();
    live().onopen(); await settle();
    check('what came in between is the history\'s', reads(), r + 1);

    // Lost: try again in 5 s.
    n = sources.length;
    live().onerror(); await settle();
    check('a lost stream', said(), 'disconnected, trying again');
    pass(5000);
    check('is tried again', sources.length, n + 1);
    r = reads();
    live().onopen(); await settle();
    check('and the gap is filled', reads(), r + 1);
    live().onerror(); await settle(); pass(5000);

    // Held back: nothing in 10 s.
    const before = reads();
    pass(10000); await settle();
    check('no answer', /^no answer from the live view/.test(said()), true);
    check('the held stream is closed', live().closed, true);
    history = () => [line('b', '20:00:02'), line('d', '20:00:04')];
    fireIntervals(); await settle();
    check('the history is loaded instead', reads(), before + 1);
    check('and adds what is new', shown().includes('d'), true);
    live().onopen();
    check('a closed stream says nothing', /^no answer/.test(said()), true);

    // One reload that fails is not the end of it.
    history = () => ({ __status: 503, error: 'the log store does not answer' });
    fireIntervals(); await settle();
    check('a reload that fails', said().endsWith('; the history did not load: the log store does not answer'), true);
    check('its colour', prop('log-status', 'className'), 'log-status-error');
    history = () => [];
    fireIntervals(); await settle();
    check('and one that works', /reloading every 10 s$/.test(said()), true);

    // A filter starts over: page, history, live view, and the reloads end.
    history = () => [line('x', '20:00:09')];
    document.getElementById('log-service').value = 'wotan';
    on['log-service:change'](); await settle();
    check('a filter empties the page', shown(), 'x');
    check('the reloads end', liveIntervals(), 0);
    check('the live view has the filter', live().url, '/ws/logs?service=wotan');

    // An answer to an older filter is not shown.
    let release; const held = new Promise(r => { release = r; });
    const real = global.fetch;
    global.fetch = url => held.then(() => real(url));
    document.getElementById('log-level').value = 'warn';
    on['log-level:change']();
    global.fetch = real;
    history = () => [line('new', '20:00:10')];
    document.getElementById('log-level').value = 'error';
    on['log-level:change'](); await settle();
    history = () => [line('stale', '20:00:08')];
    release(); await settle();
    check('a late answer to the last filter', shown(), 'new');

    // The history and the live view fail and work apart, in any order.
    const down = { __status: 503, error: 'the log store does not answer' };
    history = () => down;
    on['log-level:change'](); await settle();
    check('no history', said(), 'connecting...; the history did not load: the log store does not answer');
    live().onopen(); await settle();
    check('a live view does not hide it', said(), 'streaming; the history did not load: the log store does not answer');
    live().onmessage({ data: JSON.stringify(line('now', '20:00:11')) });
    history = () => [line('then', '20:00:01')];
    pass(20000); /* it failed twice */ await settle();
    check('it is tried again', shown(), 'then,now');
    check('and is over', said(), 'streaming');
    const net = global.fetch;
    global.fetch = () => Promise.reject(new Error('away'));
    live().onerror(); await settle();
    check('the network away', said(), 'disconnected, trying again');
    pass(5000);
    global.fetch = net;
    history = () => [line('slept', '20:00:05')];
    live().onopen(); await settle();
    check('back after a sleep', shown() + ' ' + said(), 'then,slept,now streaming');

    // A live view that flaps while the history loads: one load, then one more.
    let go; const slow = new Promise(r => { go = r; });
    global.fetch = url => slow.then(() => net(url));
    let asked = 0; const counted = global.fetch; global.fetch = url => { asked++; return counted(url); };
    for (let i = 0; i < 10; i++) live().on.trouble({ data: '{}' });
    await settle();
    check('ten flaps, one load', asked, 1);
    go(); await settle(); await settle();
    check('and one more after it', asked, 2);
    global.fetch = net;

    // A history that keeps failing is asked less and less often.
    history = () => down;
    live().on.trouble({ data: '{}' }); await settle();
    const waits = [];
    for (let i = 0; i < 8; i++) {
      const ms = Math.max(...[...timers.values()].map(t => t.ms));
      waits.push(ms / 1000);
      pass(ms); await settle();
    }
    check('longer and longer', waits.join(), '10,20,40,80,160,320,320,320');
    history = () => [line('then', '20:00:01')];
    pass(320000); await settle();
    check('until it loads', said(), 'streaming');
    history = () => down;
    live().on.trouble({ data: '{}' }); await settle();
    check('then from the start', [...timers.values()].some(t => t.ms === 10000), true);

    // Another filter owes nothing to the last one's failure, late or not.
    history = () => [];
    let fail; const late = new Promise((_, r) => { fail = r; });
    global.fetch = () => late;
    on['log-level:change']();
    global.fetch = net;
    on['log-level:change'](); await settle();
    live().onopen(); fail(new Error('away')); await settle();
    check('a late failure of the last filter', said(), 'streaming');
    history = () => down;
    on['log-level:change'](); await settle();
    history = () => ({ __status: 401 });
    live().onerror(); await settle();
    check('logged out: no timer is left', timers.size, 0);
    history = () => down;
    on['log-level:change'](); await settle();
    history = () => [];
    on['log-level:change']();
    check('a new filter has not failed yet', said(), 'connecting...');
    await settle();
    live().onopen(); await settle();
    check('and a new filter starts clean', said(), 'streaming');

    live().on.busy({ data: '{}' });
    check('no place', said(), 'too many live views at once; reloading every 10 s');
    check('the history goes on', liveIntervals(), 1);

    for (const [name, answer, want] of [
      ['logged out', { __status: 401 }, 'logged out: log in and reload'],
      ['not allowed', { __status: 403 }, 'logs are for admin and operator only'],
      ['no store', { __status: 503, error: 'the log store is not configured' }, 'error: the log store is not configured'],
      ['a refused filter', { __status: 400, error: 'log filter: level' }, 'error: log filter: level']]) {
      history = () => [];
      on['log-level:change'](); await settle();
      history = () => answer;
      n = sources.length;
      live().onerror(); await settle();
      check(name, said(), want);
      pass(5000); pass(10000); await settle();
      check(name + ': not tried again', sources.length, n);
    }

    history = () => Array.from({ length: 1000 }, (_, i) => line('m' + i, '21:' + String(Math.floor(i / 60)).padStart(2, '0') + ':' + String(i % 60).padStart(2, '0')));
    on['log-level:change'](); await settle();
    live().onmessage({ data: JSON.stringify(line('last', '22:00:00')) });
    check('at most 1000 lines', rows('log-output'), 1000);
    check('the oldest goes', shown().startsWith('m1,'), true);
  }
});
