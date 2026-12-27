// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// Where auth.js asks the front to send the browser back to after the
// issuer's login page (AUTH_BFF_FLOW=code): the page's path, query and a
// fragment of plain characters, so a link to one item (/#item=<id>) still
// opens it after the login. node authjs_return.cjs <auth.js>
'use strict';
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');

// hash, when given, stands in for what location.hash holds: a browser
// percent-encodes a fragment's spaces, quotes and angle brackets, so the
// raw forms below reach the script only from something that is not one.
async function returnFor(page, hash) {
  const assigned = [];
  const node = () => ({ style: {}, children: [], appendChild(c) { this.children.push(c); this.firstChild = this.children[0]; },
    removeChild() {}, addEventListener() {}, focus() {} });
  const url = new URL(page);
  const ctx = {
    URL, Headers, Object, String, JSON, Promise,
    location: { href: page, origin: url.origin, pathname: url.pathname, search: url.search, hash: hash === undefined ? url.hash : hash,
      reload() {}, assign(u) { assigned.push(String(u)); } },
    document: { currentScript: { src: url.origin + '/auth/auth.js' }, baseURI: page, readyState: 'complete',
      createElement: node, body: node(), addEventListener() {} },
  };
  ctx.window = ctx;
  // No session, and the front says its login is the issuer's page.
  ctx.fetch = () => Promise.resolve({ status: 401, ok: false, json: async () => ({ login: 'code' }) });
  vm.runInNewContext(src, ctx);
  for (let i = 0; i < 10; i++) { await Promise.resolve(); }
  await new Promise((r) => setTimeout(r, 0));
  ctx.window.unheadedAuth.showLogin();
  assert.strictEqual(assigned.length, 1, page + ': no redirect to /auth/start');
  const start = new URL(assigned[0], page);
  assert.strictEqual(start.pathname, '/auth/start', page);
  return start.searchParams.get('return');
}

(async () => {
  for (const [page, want] of [
    ['https://h:20003/', '/'],
    ['https://h:20003/x?y=1', '/x?y=1'],
    // The dashboard's verdicts table links to one item on Tyrin's page.
    ['https://h:20003/#item=pkg%3Agolang%2Fgolang.org%2Fx%2Fsys%40v0.31.0', '/#item=pkg%3Agolang%2Fgolang.org%2Fx%2Fsys%40v0.31.0'],
    ['https://h:20003/#item=pkg:npm@1.2.3', '/#item=pkg:npm@1.2.3'],
    ['https://h:20003/x?y=1#item=abc-1_2.3~4', '/x?y=1#item=abc-1_2.3~4'],
    ['https://h:20003/#item=a%2Fb', '/#item=a%2Fb'],
  ]) {
    assert.strictEqual(await returnFor(page), want, page);
  }
  // Exactly 200 characters after the '#' pass; 201 do not (above).
  assert.strictEqual(await returnFor('https://h:20003/x', '#' + 'a'.repeat(200)), '/x#' + 'a'.repeat(200), '200');
  // Anything else in a fragment is dropped, never passed on.
  // A slash would be cleaned as a path by the front's redirect
  // (/#x/../auth/logout would land on /auth/logout); a bare percent sign
  // fails the front's check, which would then drop the path and query too.
  for (const hash of ['#item=<script>', '#a b', '#item="x"', '#item=a\\b', '#item=a\nb', '#' + 'a'.repeat(201), '#', '', 'item=1',
    '#item=a/b', '#x/../auth/logout', '#//evil.example', '#item=50%', '#item=%2', '#item=%zz', '#<x>#item=1', '#item=1#<x>']) {
    assert.strictEqual(await returnFor('https://h:20003/x?y=1', hash), '/x?y=1', JSON.stringify(hash));
  }
  process.exitCode = 0;
})().catch((e) => { console.error(e); process.exit(1); });
