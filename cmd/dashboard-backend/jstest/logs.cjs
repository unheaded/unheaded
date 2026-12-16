// SPDX-License-Identifier: GPL-3.0-or-later
// script: ../static/js/log-viewer.js
// Every filter of the Logs page goes to the server, in the history and in the
// live view alike.
// Run: node logs.cjs ../static/js/log-viewer.js
const h = require('./harness.cjs');
const sources = [];
global.EventSource = class { constructor(url) { this.url = url; sources.push(this); } addEventListener() {} close() { this.closed = true; } };
global.setTimeout = (fn, ms) => { if (ms === 300) fn(); return 1; }; // the search box's debounce, now
const on = {};
for (const id of ['log-service', 'log-level', 'log-search', 'log-timerange', 'log-autoscroll']) {
  document.getElementById(id).addEventListener = (ev, fn) => { on[id + ':' + ev] = fn; };
}
h.run({
  routes: { '/api/v1/logs/services': () => [], '/api/v1/logs': () => [] },
  steps: async ({ check, settle, fetched }) => {
    const live = () => sources[sources.length - 1];
    const asked = () => new URLSearchParams(fetched[fetched.length - 1].split('?')[1]);
    check('the live view opens without a filter', live().url, '/ws/logs');
    const set = async (id, ev, value) => { document.getElementById(id).value = value; on[id + ':' + ev](); await settle(); };
    await set('log-service', 'change', 'unheaded-wotan');
    check('service', live().url, '/ws/logs?service=unheaded-wotan');
    check('the old live view closed', sources[0].closed, true);
    await set('log-level', 'change', 'error');
    check('level', live().url, '/ws/logs?service=unheaded-wotan&level=error');
    await set('log-search', 'input', 'a&b=c');
    check('search', live().url, '/ws/logs?service=unheaded-wotan&level=error&search=a%26b%3Dc');
    check('the history has them too', [asked().get('service'), asked().get('level'), asked().get('search'), asked().get('limit')].join(), 'unheaded-wotan,error,a&b=c,1000');
    const back = () => Math.round((Date.now() - Date.parse(asked().get('from'))) / 60000);
    check('the last 15 minutes', back(), 15);
    await set('log-timerange', 'change', '7d');
    check('seven days', back(), 10080);
    check('a range is the history\'s alone', live().url.includes('from'), false);
  }
});
