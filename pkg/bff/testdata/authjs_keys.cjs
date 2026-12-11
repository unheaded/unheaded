// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// auth.js's security key helpers (S-KEY-GATE Step 115): the base64url codec
// round-trips every byte, and the script holds no eval, no innerHTML and no
// inline event handler. node authjs_keys.cjs <auth.js>
'use strict';
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');

for (const bad of [/\beval\s*\(/, /new Function\s*\(/, /\.innerHTML\b/, /\.outerHTML\b/, /insertAdjacentHTML/, /setAttribute\(\s*['"]on/, /\bon[a-z]+\s*=\s*['"]/]) {
  assert.ok(!bad.test(src), 'auth.js holds ' + bad);
}

const node = () => ({ style: {}, children: [], appendChild(c) { this.children.push(c); }, removeChild() {}, addEventListener() {}, focus() {} });
const ctx = {
  URL, Headers, Object, String, JSON, Promise, Uint8Array, atob, btoa,
  location: { href: 'https://h/', origin: 'https://h', reload() {} },
  document: { currentScript: { src: 'https://h/auth/auth.js' }, baseURI: 'https://h/', readyState: 'complete', createElement: node, body: node(), addEventListener() {} },
};
ctx.window = ctx;
ctx.fetch = () => Promise.resolve({ status: 404, ok: false, json: async () => ({}) });
vm.runInNewContext(src, ctx);
const { b64uToBuf, bufToB64u } = ctx.unheadedAuth;

const all = new Uint8Array(256).map((_, i) => i);
for (let n = 0; n <= 256; n++) {
  const part = all.slice(0, n);
  const enc = bufToB64u(part.buffer);
  assert.ok(!/[+/=]/.test(enc), 'not base64url: ' + enc);
  assert.strictEqual(enc, Buffer.from(part).toString('base64url'));
  assert.deepStrictEqual(new Uint8Array(b64uToBuf(enc)), part);
}
console.log('auth.js key helpers ok');
