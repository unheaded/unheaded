// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// What auth.js does when the session ends while the page is open: it asks
// /auth/me how this front logs in. A front in code mode has no password
// login (POST /auth/login is a 404 there), and the page, which may hold
// typed text, leaves only when the person says so.
// node authjs_ended.cjs <auth.js>
'use strict';
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');
const settle = async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setImmediate(r)); };

async function open(me) {
  const made = [];
  const assigned = [];
  const posted = [];
  let key = null; // settles navigator.credentials.get
  const node = (tag) => {
    const n = { tag, style: {}, children: [], on: {}, appendChild(c) { this.children.push(c); this.firstChild = this.children[0]; },
      removeChild(c) { this.children = this.children.filter((x) => x !== c); this.firstChild = this.children[0]; },
      addEventListener(t, f) { this.on[t] = f; }, focus() {} };
    made.push(n);
    return n;
  };
  const st = { me, login: { status: 200, body: {} } };
  const ctx = {
    URL, Headers, Object, String, JSON, Promise, Uint8Array, atob, btoa,
    location: { href: 'https://h/', origin: 'https://h', pathname: '/', search: '', hash: '', reload() {}, assign(u) { assigned.push(u); } },
    document: { currentScript: { src: 'https://h/auth/auth.js' }, baseURI: 'https://h/', readyState: 'complete',
      createElement: node, body: node('body'), addEventListener() {} },
    navigator: { credentials: { get: () => new Promise((_, no) => { key = no; }) } }, PublicKeyCredential: {},
  };
  ctx.window = ctx;
  ctx.fetch = async (u) => {
    if (u === '/auth/me') return { status: st.me[0], ok: st.me[0] === 200, json: async () => st.me[1] };
    if (u === '/auth/login') { posted.push(u); return { status: 200, ok: true, json: async () => st.login.body }; }
    return { status: 401, ok: false, json: async () => ({}) };
  };
  vm.runInNewContext(src, ctx);
  await settle();
  const button = (text) => made.filter((n) => n.tag === 'button' && n.textContent === text).pop();
  return { ctx, st, made, assigned, posted, button, noKey: () => key(new Error('none')),
    form: () => made.find((n) => n.tag === 'form'), api: async () => { await ctx.window.fetch('/api/v1/x'); await settle(); } };
}

(async () => {
  const person = [200, { sub: 'stevie', roles: ['admin'] }];

  // Code mode, session ended under an open page.
  let p = await open(person);
  p.st.me = [401, { login: 'code' }];
  await p.api();
  assert.ok(!p.form(), 'a password panel on a front that takes no password');
  assert.strictEqual(p.assigned.length, 0, 'the page left by itself');
  assert.ok(!p.made[0].children.some((b) => JSON.stringify(b.children.map((c) => c.textContent)).includes('stevie')), 'still shown as logged in');
  const shut = p.button('Close');
  shut.on.click();
  await p.api();
  assert.strictEqual(shut, p.button('Close'), 'a second dialog');
  assert.strictEqual(p.made.find((n) => n.role === 'dialog').style.display, 'none', 'opened again under a person who closed it');
  p.button('Log in').on.click();
  assert.deepStrictEqual(p.assigned, ['/auth/start?return=%2F']);

  // Password mode: the panel, as before.
  p = await open(person);
  p.st.me = [401, {}];
  await p.api();
  assert.ok(p.form(), 'no password panel');

  // Never logged in, code mode: straight to the issuer.
  p = await open([401, { login: 'code' }]);
  await p.api();
  assert.strictEqual(p.assigned.length, 1);

  // The front is in trouble: it has not said how it logs in; ask again.
  p = await open(person);
  p.st.me = [503, {}];
  await p.api();
  assert.ok(!p.form() && !p.assigned.length, '503 is no answer to how');
  p.st.me = [401, { login: 'code' }];
  await p.api();
  assert.ok(p.button('Log in') && !p.form(), 'the next 401 asks again');

  // While the browser waits for the key the form cannot be sent again.
  p = await open([401, {}]);
  p.st.login.body = { mfa_required: true, keys_needed: 1, public_key: { challenge: 'AAAA' } };
  p.ctx.window.unheadedAuth.showLogin();
  p.form().on.submit({ preventDefault() {} });
  await settle();
  const submit = p.button('Log in');
  assert.strictEqual(submit.disabled, true, 'the login can be sent twice');
  p.noKey();
  await settle();
  assert.strictEqual(submit.disabled, false, 'no second try after a missing key');
  process.exitCode = 0;
})().catch((e) => { console.error(e); process.exit(1); });
