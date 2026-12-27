// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// Where auth.js sends its requests when the page is at the root and under a
// path. node authjs_base.cjs <auth.js>
'use strict';
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');

function run({ page, base, script, status }) {
  const calls = [];
  const made = [];
  const node = () => {
    const n = { style: {}, children: [], appendChild(c) { this.children.push(c); this.firstChild = this.children[0]; },
      removeChild(c) { this.children = this.children.filter((x) => x !== c); this.firstChild = this.children[0]; },
      addEventListener(t, f) { (this.on = this.on || {})[t] = f; }, focus() {} };
    made.push(n);
    return n;
  };
  const url = new URL(page);
  const ctx = {
    URL, Headers, Object, String, JSON, Promise,
    location: { href: page, origin: url.origin, reload() {} },
    document: { currentScript: script === null ? null : { src: script }, baseURI: base || page, readyState: 'complete',
      createElement: node, body: node(), addEventListener() {} },
  };
  ctx.window = ctx;
  ctx.fetch = (u, init) => { calls.push([new URL(String(u), ctx.document.baseURI).href, init]); return Promise.resolve({ status, ok: false, json: async () => ({}) }); };
  vm.runInNewContext(src, ctx);
  return { ctx, calls, made };
}

(async () => {
  for (const [name, o, root] of [
    ['root', { page: 'https://h:20001/', script: 'https://h:20001/auth/auth.js' }, 'https://h:20001'],
    ['under a path', { page: 'https://h/kanban', base: 'https://h/kanban/', script: 'https://h/kanban/auth/auth.js' }, 'https://h/kanban'],
    ['deep page, script at the root', { page: 'https://h/viz/a/', script: 'https://h/auth/auth.js' }, 'https://h'],
    ['versioned script', { page: 'https://h/kanban/', script: 'https://h/kanban/auth/auth.js?v=2' }, 'https://h/kanban'],
    ['no currentScript', { page: 'https://h/', script: null }, 'https://h'],
    ['script on another origin', { page: 'https://h/', script: 'https://evil.example/x/auth/auth.js' }, 'https://h'],
    ['script under another name', { page: 'https://h/', script: 'https://h/x/bundle.js' }, 'https://h'],
  ]) {
    const { ctx, calls, made } = run({ status: 401, ...o });
    assert.strictEqual(calls[0][0], root + '/auth/me', name);
    ctx.window.unheadedAuth.logout();
    assert.strictEqual(calls[1][0], root + '/auth/logout', name);
    await new Promise((r) => setImmediate(r)); // /auth/me has answered
    // An API call that answers 401 opens the login panel; its form posts to
    // this base.
    await ctx.window.fetch(root + '/api/v1/tasks');
    const form = made.find((n) => n.on && n.on.submit);
    assert.ok(form, name + ': no login panel after 401');
    form.on.submit({ preventDefault() {} });
    assert.strictEqual(calls[3][0], root + '/auth/login', name);
    assert.strictEqual(calls[2][1].headers.get('X-Requested-With'), 'unheaded', name);
  }
  // A 401 outside the API (or outside the base) opens nothing.
  for (const p of ['https://h/kanban/css/x.css', 'https://h/api/v1/tasks', 'https://h/kanbanx/api/v1']) {
    const { ctx, made } = run({ status: 401, page: 'https://h/kanban/', script: 'https://h/kanban/auth/auth.js' });
    await ctx.window.fetch(p);
    assert.ok(!made.some((n) => n.on && n.on.submit), p);
  }
  // Same origin is judged where the browser resolves the URL: against
  // document.baseURI. The header must not go to another origin.
  const { ctx, calls } = run({ status: 200, page: 'https://h/', base: 'https://evil.example/', script: 'https://h/auth/auth.js' });
  await ctx.window.fetch('api/v1/tasks', { headers: {} });
  assert.ok(!(calls[1][1].headers instanceof Headers), 'header added to a cross-origin request');
  process.exitCode = 0;
})().catch((e) => { console.error(e); process.exit(1); });
