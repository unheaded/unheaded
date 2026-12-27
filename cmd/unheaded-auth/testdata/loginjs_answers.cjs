// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// What login.js says when the key step is not passed: that the sign-in
// service is unavailable for a 5xx, and that the key was not accepted only
// when it was refused. node loginjs_answers.cjs <login.js>
'use strict';
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };

async function says(status, body) {
  const nodes = {
    keystep: { dataset: { options: '{"challenge":"Y2hhbA","allowCredentials":[]}', keys: '1', endpoint: '/authorize/mfa' } },
    keystatus: { textContent: '' },
    keyretry: { addEventListener() {} },
  };
  const bytes = new Uint8Array([1]).buffer;
  const went = [];
  const ctx = {
    atob, btoa, document: { getElementById: (id) => nodes[id] },
    location: { assign(u) { went.push(u); } },
    navigator: { credentials: { get: async () => ({ id: 'a', response: { clientDataJSON: bytes, authenticatorData: bytes, signature: bytes } }) } },
    PublicKeyCredential: {},
    fetch: async () => ({ status, ok: status === 200, json: async () => body }),
  };
  ctx.window = ctx;
  vm.runInNewContext(src, ctx);
  await settle();
  return went.length ? went[0] : nodes.keystatus.textContent;
}

(async () => {
  assert.strictEqual(await says(500, { error: 'server_error' }), 'The sign-in service is unavailable. Go back to the application and sign in again later.');
  assert.strictEqual(await says(401, { error: 'mfa_failed' }), 'The key was not accepted. Go back to the application and sign in again.');
  assert.strictEqual(await says(200, { redirect: 'https://front/cb' }), 'https://front/cb');
  console.log('login.js answers ok');
  process.exitCode = 0;
})().catch((e) => { console.error(e); process.exit(1); });
