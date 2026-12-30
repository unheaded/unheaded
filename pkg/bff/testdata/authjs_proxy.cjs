// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// What auth.js says when the page is reached through a proxy the host does
// not know (ADR-168 D4): the server's own line, as text, before a password is
// typed and when one was refused for it. node authjs_proxy.cjs <auth.js>
'use strict';
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };
const line = 'this page is reached through a proxy the host does not know: ask the operator to declare it';

// open loads the page and opens the window; it returns the status line when
// it opened and after the form was sent.
async function open(me, login) {
  const made = [];
  const node = (tag) => {
    const n = { tag, style: {}, children: [], on: {}, value: 'x', textContent: '', appendChild(c) { this.children.push(c); this.firstChild = this.children[0]; },
      removeChild(c) { this.children = this.children.filter((x) => x !== c); this.firstChild = this.children[0]; },
      addEventListener(t, f) { this.on[t] = f; }, focus() {} };
    made.push(n);
    return n;
  };
  const ctx = {
    URL, Headers, atob, btoa,
    location: { href: 'https://h/', origin: 'https://h', pathname: '/', search: '', hash: '', reload() { ctx.reloaded = true; },
      assign(u) { ctx.assigned = String(u); } },
    document: { currentScript: { src: 'https://h/auth/auth.js' }, baseURI: 'https://h/', readyState: 'complete',
      createElement: node, body: node('body'), addEventListener() {} },
    navigator: {},
  };
  ctx.window = ctx;
  ctx.fetch = async (u) => {
    const [status, body] = u === '/auth/me' ? me : login;
    return { status, ok: status === 200, json: async () => { if (body === undefined) throw new Error('not JSON'); return body; } };
  };
  vm.runInNewContext(src, ctx);
  await settle();
  ctx.unheadedAuth.showLogin();
  const status = made.find((n) => n.role === 'alert');
  if (!status) return { assigned: ctx.assigned };
  const opened = status.textContent;
  made.find((n) => n.tag === 'form').on.submit({ preventDefault() {} });
  await settle();
  assert.ok(!ctx.reloaded, 'the page took it for a login');
  return { opened, sent: status.textContent };
}

(async () => {
  const refused = [403, { error: 'unknown_proxy', message: line }];
  let got = await open([401, { error: 'no_session', message: line }], refused);
  assert.deepStrictEqual(got, { opened: line, sent: line });
  // An older answer of /auth/me: said when the sign-in is refused.
  got = await open([401, { error: 'no_session' }], refused);
  assert.deepStrictEqual(got, { opened: '', sent: line });
  // Any other 403 (a proxy's own page) is not taken for the server's line.
  for (const other of [[403, { error: 'forbidden', message: 'x' }], [403, undefined], [403, null], [403, { error: 'unknown_proxy' }], [403, { error: 'unknown_proxy', message: 7 }]]) {
    got = await open([401, { error: 'no_session' }], other);
    assert.strictEqual(got.sent, 'Login is unavailable (HTTP 403).', JSON.stringify(other));
  }
  // In code mode /auth/start answers with the line itself.
  got = await open([401, { error: 'no_session', login: 'code', message: line }], refused);
  assert.ok(got.assigned.startsWith('/auth/start?'), JSON.stringify(got));
  console.log('auth.js proxy ok');
  process.exitCode = 0;
})().catch((e) => { console.error(e); process.exit(1); });
