// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// websocket.js against a server that has only the stream (SSE; /ws answers a
// stream too, so a WebSocket never opens), run by board_writers_ui_test.go:
// node stream.cjs <static/js directory>.
'use strict';
const assert = require('node:assert/strict');
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const sockets = [], streams = [], states = [];
let timers = new Map(), ids = 0, now = 0;
const asked = [];
let status = 502;
const win = { fetch: async url => { asked.push([url, status]); return { status }; } };
const ctx = vm.createContext({
    window: win, URL, document: { baseURI: 'https://board.test/' }, console: { log() {}, warn() {}, error() {} },
    setTimeout: (f, ms) => { timers.set(++ids, { f, ms, at: now + (ms || 0) }); return ids; },
    clearTimeout: id => timers.delete(id), setInterval: () => 0, clearInterval() {},
    WebSocket: class { static OPEN = 1; static CONNECTING = 0; constructor(url) { this.url = url; this.readyState = 0; sockets.push(this); } close() { this.readyState = 3; } },
    EventSource: class { static CONNECTING = 0; static OPEN = 1; static CLOSED = 2; constructor() { this.readyState = 0; streams.push(this); } addEventListener() {} close() { this.readyState = 2; } }
});
vm.runInContext(fs.readFileSync(path.join(process.argv[2], 'websocket.js'), 'utf8'), ctx);
const client = win.WebSocketClient;
const settle = async () => { for (let i = 0; i < 5; i++) await new Promise(setImmediate); };
const advance = async ms => {
    now += ms;
    for (const [id, t] of [...timers]) if (t.at <= now) { timers.delete(id); t.f(); }
    await settle();
};
const noSocket = async () => { const s = sockets.at(-1); s.readyState = 3; s.onerror({}); s.onclose({ code: 1006 }); await settle(); };
const stream = async (state, event) => { const s = streams.at(-1); s.readyState = state; s[event]({}); await settle(); };

(async () => {
    client.onStatusChange(s => states.push(s));
    client.connect().catch(() => {});
    await noSocket();
    await stream(1, 'onopen');
    assert.equal(client.getState(), 'connected');

    // The server goes: the browser retries by itself, and the page says so.
    await stream(0, 'onerror');
    assert.equal(client.getState(), 'reconnecting', '"Connected" to a server that is gone');
    await stream(1, 'onopen');
    assert.equal(client.getState(), 'connected');

    // A front answers 502 for an hour: the browser gives up, the page does
    // not, and it has one try waiting at a time.
    await stream(2, 'onerror');
    for (let spent = 0; spent < 3600e3; spent += 30e3) {
        const opened = sockets.length;
        await advance(30e3);
        assert.ok(sockets.length - opened <= 1, `${sockets.length - opened} tries at once`);
        if (sockets.length > opened) { await noSocket(); await stream(2, 'onerror'); }
        // 5 s and 10 s are the two connection timeouts; the rest is a try.
        const waiting = [...timers.values()].filter(t => t.ms !== 5000 && t.ms !== 10000 && t.ms !== 300000).length;
        assert.ok(waiting <= 1, `${waiting} tries waiting`);
    }
    assert.notEqual(client.getState(), 'error', 'gave up');
    // A refused stream does not say why: one read does, and shows the login.
    // The 502 says nothing about a login, so it is asked again; after a 401
    // only every five minutes: auth.js may have had no answer of its own.
    assert.ok(asked.length > 1 && asked.length <= sockets.length, `asked ${asked.length} times`);
    status = 401;
    asked.length = 0;
    const refused = async n => { for (let i = 0; i < n; i++) { await advance(31e3); await noSocket(); await stream(2, 'onerror'); } };
    await refused(9);
    assert.deepEqual(asked, [['https://board.test/api/v1/tasks', 401]]);
    await refused(2);
    assert.equal(asked.length, 2, 'a login that was not shown is asked for again');
    const opened = sockets.length;
    await advance(31e3);
    assert.equal(sockets.length, opened + 1, 'it still tries');
    await noSocket();
    await stream(1, 'onopen');
    assert.equal(client.getState(), 'connected');
    await stream(2, 'onerror');
    assert.equal(asked.length, 3, 'asked again after a stream that was open');
    client.disconnect();
    await advance(3600e3);
    assert.equal(sockets.length, opened + 1, 'closed means closed');
    process.exitCode = 0;
})().catch(e => { console.error(e); process.exit(1); });
