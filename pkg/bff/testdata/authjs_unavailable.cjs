// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// What auth.js says when the key step is not passed: that login is
// unavailable when the server says so (a 5xx), and that the key was not
// recognised only when it was refused. At the login, and at the touch of an
// enrolled key before a new one is added. node authjs_unavailable.cjs <auth.js>
'use strict';
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };

// says opens the page, sends the form the button opens and returns the text
// of the form's status line; step answers with status.
async function says(me, button, answers) {
  const made = [];
  const node = (tag) => {
    const n = { tag, style: {}, children: [], on: {}, value: 'x', textContent: '', appendChild(c) { this.children.push(c); this.firstChild = this.children[0]; },
      removeChild(c) { this.children = this.children.filter((x) => x !== c); this.firstChild = this.children[0]; },
      addEventListener(t, f) { this.on[t] = f; }, focus() {} };
    made.push(n);
    return n;
  };
  const bytes = new Uint8Array([1]).buffer;
  const ctx = {
    URL, Headers, atob, btoa,
    location: { href: 'https://h/', origin: 'https://h', pathname: '/', search: '', hash: '', reload() { ctx.reloaded = true; } },
    document: { currentScript: { src: 'https://h/auth/auth.js' }, baseURI: 'https://h/', readyState: 'complete',
      createElement: node, body: node('body'), addEventListener() {} },
    navigator: { credentials: { get: async () => ({ id: 'a', response: { clientDataJSON: bytes, authenticatorData: bytes, signature: bytes } }) } },
    PublicKeyCredential: function PublicKeyCredential() {},
  };
  ctx.window = ctx;
  ctx.fetch = async (u) => {
    const [status, body] = u === '/auth/me' ? me : answers[u] || [404, {}];
    return { status, ok: status === 200, json: async () => body };
  };
  vm.runInNewContext(src, ctx);
  await settle();
  made.find((n) => n.tag === 'button' && n.textContent === button).on.click();
  const form = made.find((n) => n.tag === 'form');
  form.on.submit({ preventDefault() {} });
  await settle();
  assert.ok(!ctx.reloaded, 'the page took it for a login');
  return made.find((n) => n.role === 'alert' || n.role === 'status').textContent;
}

(async () => {
  const pk = { challenge: 'Y2hhbA', allowCredentials: [] };
  const first = { '/auth/login': [200, { mfa_required: true, public_key: pk, keys_needed: 1 }] };
  const begin = { '/auth/keys/begin': [200, { touch_required: true, public_key: pk }] };
  const out = [401, {}];
  const person = [200, { sub: 'stevie', roles: ['admin'], amr: ['pwd', 'hwk'] }];
  const down = [502, { error: 'issuer_unavailable' }];
  const refused = [401, { error: 'mfa_failed' }];

  assert.strictEqual(await says(out, 'Log in', { ...first, '/auth/mfa': down }), 'Login is unavailable. Log in again.');
  assert.strictEqual(await says(out, 'Log in', { ...first, '/auth/mfa': refused }), 'Security key not recognised. Log in again.');
  assert.strictEqual(await says(person, 'Security keys', { ...begin, '/auth/keys/touch': down }), 'Login is unavailable. Try again later.');
  assert.strictEqual(await says(person, 'Security keys', { ...begin, '/auth/keys/touch': refused }), 'That key was not recognised.');
  console.log('auth.js unavailable ok');
  process.exitCode = 0;
})().catch((e) => { console.error(e); process.exit(1); });
