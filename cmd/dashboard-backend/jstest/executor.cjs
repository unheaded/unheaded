// SPDX-License-Identifier: GPL-3.0-or-later
// script: ../static/js/executor.js
// A revert that was asked for and not answered may have been done: the page
// must not say "Not reverted".
// Run: node executor.cjs ../static/js/executor.js
const h = require('./harness.cjs');
let submit;
const get = document.getElementById;
document.getElementById = id => { const e = get(id); if (id === 'ex-form') e.addEventListener = (_, fn) => { submit = fn; }; return e; };
window.unheadedAuth = { b64uToBuf: x => x, bufToB64u: x => x };
window.PublicKeyCredential = {};
let key = () => Promise.resolve({ id: 'k', response: {} });
global.navigator.credentials = { get: () => key() };
let answer;
h.run({
  routes: { '/api/v1/executor/actions/7/revert-challenge': () => ({ nonce: 'n', path: '/x', public_key: {} }), '/api/v1/executor/actions/7/revert': () => answer },
  steps: async ({ check, settle, text }) => {
    document.getElementById('ex-id').value = '7';
    const run = async () => { submit({ preventDefault() {} }); await settle(); await settle(); return text('ex-status'); };
    answer = { path: '/x', credential: 'yubikey-1' };
    check('done', await run(), 'Reverted /x (key yubikey-1).');
    answer = { __status: 409, error: 'the file changed since' };
    check('refused', await run(), 'Not reverted: the file changed since');
    answer = { __status: 502, error: 'zhen-agentd unreachable' };
    check('no answer', await run(), 'No answer to the revert (zhen-agentd unreachable): it may have been done. Look at the file before trying again.');
    const net = global.fetch;
    global.fetch = (u, o) => (o && o.method === 'POST' ? Promise.reject(new Error('Failed to fetch')) : net(u));
    check('the network away', (await run()).startsWith('No answer to the revert'), true);
    global.fetch = net;
    key = () => Promise.reject(new Error('no key'));
    check('no key: nothing was asked for', await run(), 'Not reverted: no key');
  }
});
