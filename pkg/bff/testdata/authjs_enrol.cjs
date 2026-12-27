// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// auth.js's "Add a security key" window (Stevie, 2026-12-17): it says the
// steps, where the one-time code comes from and that a second key needs a
// touch of the first; it names the enrolled keys only once the server has
// said them, which is after the password; and what the server says reaches
// the page as text. node authjs_enrol.cjs <auth.js>
'use strict';
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');

const tick = async () => { for (let i = 0; i < 20; i++) { await Promise.resolve(); } };

// open loads auth.js with a session for me, presses "Security keys" and
// returns the window's nodes. answers maps a path to what fetch gives.
async function open(me, answers) {
  const calls = [];
  const made = [];
  const node = (tag) => {
    const n = { tag, style: {}, children: [], textContent: '', value: '',
      appendChild(c) { this.children.push(c); this.firstChild = this.children[0]; },
      removeChild(c) { this.children = this.children.filter((x) => x !== c); this.firstChild = this.children[0]; },
      addEventListener(t, f) { (this.on = this.on || {})[t] = f; }, focus() {} };
    made.push(n);
    return n;
  };
  const ctx = {
    URL, Headers, atob, btoa,
    location: { href: 'https://h/', origin: 'https://h', hash: '', reload() {} },
    document: { currentScript: { src: 'https://h/auth/auth.js' }, baseURI: 'https://h/', readyState: 'complete',
      createElement: node, body: node('body'), addEventListener() {} },
    navigator: { credentials: {
      get: () => new Promise(() => {}), // the key is never touched: the test reads the window while it waits
      create: async () => ({ response: { clientDataJSON: new Uint8Array([1]).buffer, attestationObject: new Uint8Array([2]).buffer } }),
    } },
    PublicKeyCredential: function PublicKeyCredential() {},
  };
  ctx.window = ctx;
  ctx.fetch = (u, init) => {
    const path = new URL(String(u), 'https://h/').pathname;
    calls.push([path, init]);
    if (path === '/auth/me') {
      return Promise.resolve({ status: 200, ok: true, json: async () => me });
    }
    const a = answers[path];
    return Promise.resolve(a ? { status: 200, ok: true, json: async () => a } : { status: 401, ok: false, json: async () => ({}) });
  };
  vm.runInNewContext(src, ctx);
  await tick();
  const button = made.find((n) => n.textContent === 'Security keys' && n.on && n.on.click);
  assert.ok(button, 'no "Security keys" button for a session');
  const before = made.length;
  button.on.click();
  const win = made.slice(before);
  const text = () => win.map((n) => n.textContent).filter(Boolean).join('\n');
  const form = win.find((n) => n.on && n.on.submit);
  const inputs = win.filter((n) => n.tag === 'input');
  return { calls, win, text, form, inputs };
}

(async () => {
  const admin = { sub: 'stevie', roles: ['admin'], amr: ['pwd', 'hwk'] };
  const hostile = '<img src=x onerror=alert(1)>';

  // What the window says before anything is typed.
  {
    const w = await open(admin, {});
    const t = w.text();
    assert.ok(t.includes('Add a security key'), 'no title');
    for (const want of [
      'Type your password.',
      'If this account has no key yet, type the one-time code.',
      'Give the new key a name',
      'Press Add key.',
      'If a key is already enrolled, the browser asks for that key first. Touch it.',
      'The browser then asks for the new key. Plug it in and touch it.',
      'The one-time code comes from the host. An operator runs this there:',
      "sudo docker exec unheaded-auth /app/unheaded-auth user key enrol-code stevie --users-file <the deployment's users file>",
      'good for 10 minutes and for one key',
      'Adding a second key needs a touch of the first.',
    ]) {
      assert.ok(t.includes(want), 'the window does not say: ' + want + '\n' + t);
    }
    // No path of one deployment, and plain text: ASCII, no emoji.
    assert.ok(!/dev-users\.json|\/etc\/unheaded/.test(t), 'the window names one deployment\'s users file');
    assert.ok(/^[\x20-\x7e\n]*$/.test(t), 'the window holds a character outside printable ASCII');
    // Nothing was asked of the server about keys before the password.
    assert.deepStrictEqual(w.calls.map((c) => c[0]), ['/auth/me'], 'a call before the password');
    assert.ok(!/Keys enrolled for this account/.test(t), 'enrolled keys named before the password');
    assert.strictEqual(w.inputs.length, 3, 'password, code and name');
  }

  // A name that is not a plain local name is not put into a shell command.
  for (const sub of ['okta:alice', 'a b', 'x;rm -rf /', '$(id)', '']) {
    const w = await open({ sub, roles: ['admin'], amr: ['pwd'] }, {});
    assert.ok(w.text().includes('enrol-code <user> --users-file'), 'command for sub ' + JSON.stringify(sub) + ':\n' + w.text());
  }

  // After the password the server names the keys: shown as text, as sent.
  {
    const w = await open(admin, { '/auth/keys/begin': { touch_required: true, public_key: { challenge: 'Y2hhbA', allowCredentials: [] }, keys: ['yk5', hostile] } });
    w.inputs[0].value = 'a password for the test';
    w.form.on.submit({ preventDefault() {} });
    await tick();
    const t = w.text();
    assert.ok(t.includes('Keys enrolled for this account: yk5, ' + hostile + '.'), 'enrolled keys not shown as text:\n' + t);
    assert.ok(t.includes('Touch a key that is already enrolled.'), 'no prompt for the enrolled key:\n' + t);
    assert.strictEqual(w.calls[1][0], '/auth/keys/begin');
    assert.strictEqual(JSON.parse(w.calls[1][1].body).password, 'a password for the test');
    for (const n of w.win) {
      assert.ok(!('innerHTML' in n), 'innerHTML was set on a node');
    }
  }

  // One enrolled key: the prompt says "the key".
  {
    const w = await open(admin, { '/auth/keys/begin': { touch_required: true, public_key: { challenge: 'Y2hhbA', allowCredentials: [] }, keys: ['yk5'] } });
    w.inputs[0].value = 'a password for the test';
    w.form.on.submit({ preventDefault() {} });
    await tick();
    assert.ok(w.text().includes('Touch the key that is already enrolled.'), w.text());
  }

  // A first key: none yet, then the new one by the name the server gives.
  {
    const w = await open({ sub: 'stevie', roles: [], amr: ['pwd'] }, {
      '/auth/keys/begin': { public_key: { challenge: 'Y2hhbA', user: { id: 'dQ', name: 'stevie' } }, keys: [] },
      '/auth/keys/finish': { enrolled: 'yk5' },
    });
    w.inputs[0].value = 'a password for the test';
    w.inputs[1].value = 'AAAA-BBBB';
    w.inputs[2].value = 'yk5';
    w.form.on.submit({ preventDefault() {} });
    await tick();
    const t = w.text();
    assert.strictEqual(JSON.parse(w.calls[1][1].body).code, 'AAAA-BBBB');
    assert.ok(t.includes('Keys enrolled for this account: yk5.'), 'the new key is not listed:\n' + t);
    assert.ok(t.includes('Key enrolled.'), 'no success line:\n' + t);
    assert.strictEqual(w.inputs[0].value, '', 'the password stayed in its field');
    assert.strictEqual(w.inputs[1].value, '', 'the spent code stayed in its field');
  }

  // A server that names no keys (an older front or issuer), or sends
  // something that is not a list of names: nothing is claimed.
  for (const keys of [undefined, 'yk5', { a: 1 }, null]) {
    const w = await open(admin, { '/auth/keys/begin': { touch_required: true, public_key: { challenge: 'Y2hhbA', allowCredentials: [] }, keys } });
    w.inputs[0].value = 'a password for the test';
    w.form.on.submit({ preventDefault() {} });
    await tick();
    assert.ok(!/Keys enrolled for this account/.test(w.text()), 'keys claimed from ' + JSON.stringify(keys) + ':\n' + w.text());
  }
  {
    const w = await open(admin, { '/auth/keys/begin': { touch_required: true, public_key: { challenge: 'Y2hhbA', allowCredentials: [] }, keys: [7, '', 'x'.repeat(33), 'ok', null] } });
    w.inputs[0].value = 'a password for the test';
    w.form.on.submit({ preventDefault() {} });
    await tick();
    assert.ok(w.text().includes('Keys enrolled for this account: ok.'), w.text());
  }

  // A refusal says what to check and names no key.
  {
    const w = await open(admin, {});
    w.inputs[0].value = 'a wrong password';
    w.form.on.submit({ preventDefault() {} });
    await tick();
    const t = w.text();
    assert.ok(t.includes('Refused. Check the password.'), t);
    assert.ok(!/Keys enrolled for this account/.test(t), t);
    assert.strictEqual(w.inputs[0].value, '', 'the password stayed in its field');
  }
  console.log('auth.js enrolment window ok');
  process.exitCode = 0;
})().catch((e) => { console.error(e); process.exit(1); });
