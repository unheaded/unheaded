// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// The page when somebody else has changed the card under it, run by
// board_writers_ui_test.go: node board_writers.cjs <static/js directory>.
// The page's scripts run as they are, on a stand-in for
// the document and a server written here.
'use strict';
const assert = require('node:assert/strict');
process.exitCode = 1; // a run that stops half way, waiting for what never comes, has failed
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

class Element {
    constructor() {
        this.value = ''; this.textContent = ''; this.innerHTML = ''; this.hidden = false; this.disabled = false;
        this.dataset = {}; this.style = {}; this.on = {}; this.classes = new Set();
        this.classList = {
            add: c => this.classes.add(c), remove: (...cs) => cs.forEach(c => this.classes.delete(c)),
            contains: c => this.classes.has(c), toggle: c => !this.classes.delete(c) && !!this.classes.add(c)
        };
    }
    addEventListener(type, f) { (this.on[type] ||= []).push(f); }
    async fire(type) { for (const f of this.on[type] || []) await f({ preventDefault() {}, target: this }); }
    querySelector() { return new Element(); }
    querySelectorAll() { return []; }
    appendChild() {} replaceChildren() {} replaceWith() {} remove() {} focus() {} reset() {}
}

async function page() {
    const p = { later: [], made: [] };
    const els = {};
    const el = id => (els[id] ||= new Element());
    const win = new Element();
    win.dispatchEvent = e => (win.on[e.type] || []).forEach(f => f(e));
    const doc = new Element();
    Object.assign(doc, { getElementById: el, createElement: () => { const e = new Element(); p.made.push(e); return e; }, baseURI: 'http://board.test/', querySelector: () => null });
    const stream = {};
    const server = { cards: new Map(), asked: [], answer: null, board: { read_only: false } };
    const json = (status, body) => ({
        ok: status < 400, status, headers: { get: () => 'application/json' }, json: async () => structuredClone(body)
    });
    server.json = json;
    server.read = [];
    server.other = () => json(200, { tasks: [] });
    const fetch = async (url, o = {}) => {
        const u = new URL(url, doc.baseURI);
        const method = o.method || 'GET';
        const body = o.body ? JSON.parse(o.body) : null;
        if (method === 'GET' && u.pathname === '/api/v1/tasks') {
            if (server.answer) return server.answer(method, u, body);
            return json(200, { tasks: [...server.cards.values()], count: server.cards.size, board: server.board });
        }
        if (method === 'GET') { server.read.push(u.pathname); return server.other(u); }
        server.asked.push({ method, path: u.pathname, seen: body ? body.updated_at : u.searchParams.get('updated_at'), body });
        if (server.answer) return server.answer(method, u, body);
        // The server's rule: the card as it was seen, or 409.
        if (method === 'POST') {
            const made = { ...body, updated_at: 'v1' };
            server.cards.set(body.id, made);
            return json(201, { task: made });
        }
        const id = decodeURIComponent(u.pathname.split('/').pop());
        const now = server.cards.get(id);
        if (!now) return json(404, {});
        if (now.deleted_at || now.updated_at !== server.asked.at(-1).seen) {
            return json(409, { error: 'nothing was saved', reason: now.deleted_at ? 'deleted' : 'changed', task: now });
        }
        if (method === 'DELETE') { server.cards.delete(id); return json(200, {}); }
        const { id: _i, updated_at: _u, ...changes } = body;
        const saved = { ...now, ...changes, updated_at: now.updated_at + '+' };
        server.cards.set(id, saved);
        return json(200, { task: saved });
    };
        const ctx = vm.createContext({
        window: win, document: doc, fetch, URL, AbortController, structuredClone,
        console: { log() {}, warn() {}, error() {} },
        CustomEvent: class { constructor(type, o) { this.type = type; this.detail = o?.detail; } },
        // At once, except what the page puts off for more than a second.
        setTimeout: (f, ms) => {
            if ((ms > 1000 && ms < 10000 && ms !== 4000) || ms >= 60000) { const t = { f, ms }; p.later.push(t); return t; }
            setImmediate(f);
            return 0;
        },
        clearTimeout(t) { const i = p.later.indexOf(t); if (i >= 0) p.later.splice(i, 1); }, requestAnimationFrame() {}, setInterval() {}, clearInterval() {},
        WebSocketClient: {
            ConnectionState: {}, connect: async () => {}, onStatusChange() {},
            on: (type, f) => (stream[type] ||= []).push(f)
        }
    });
    const dir = process.argv[2];
    // One script scope, as the page's <script> tags share one.
    vm.runInContext(['api.js', 'cards.js', 'board.js', 'app.js', 'runbooks.js', 'archive.js'].map(f => fs.readFileSync(path.join(dir, f), 'utf8')).join('\n'), ctx);
    Object.assign(p, {
        el, server, win, Board: win.Board,
        send: async (type, data) => { for (const f of stream[type] || []) await f(data); },
        edit: card => win.dispatchEvent({ type: 'task:edit', detail: { task: { ...card } } }),
        save: () => el('taskForm').fire('submit'),
        toasts: []
    });
    p.tick = async () => { for (let i = 0; i < 20; i++) await new Promise(setImmediate); };
    win.API.configure({ retryDelay: 0 });
    p.start = async () => { await win.App.init(); doc.on.DOMContentLoaded.at(-1)(); };
    const container = el('toastContainer');
    container.appendChild = t => p.toasts.push(t.innerHTML);
    return p;
}

const card = (id, more) => ({ id, title: 'title', description: 'text', status: 'todo', type: 'runbook', owner: 'stevie', progress: 5, updated_at: 'v1', ...more });
const tests = {};

tests['a save sends what the person changed, and the card they saw'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.edit(p.server.cards.get('a'));
    p.el('taskDescription').value = 'mine';
    await p.save();
    assert.deepEqual(p.server.asked, [{ method: 'PUT', path: '/api/v1/tasks/a', seen: 'v1', body: { id: 'a', updated_at: 'v1', description: 'mine' } }]);
    assert.equal(p.Board.getTask('a').description, 'mine');
    assert.ok(!p.el('taskModal').classList.contains('active'));
    // Nothing changed: nothing sent.
    p.edit(p.server.cards.get('a'));
    await p.save();
    assert.equal(p.server.asked.length, 1);
};

tests['a card changed under the form: nothing typed is lost, and a second save goes on top'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.edit(p.server.cards.get('a'));
    p.el('taskDescription').value = 'a long text I typed ';
    p.server.cards.set('a', card('a', { status: 'in-progress', description: 'theirs', owner: 'zhen', updated_at: 'v2' }));
    await p.save();
    assert.ok(p.el('taskModal').classList.contains('active'), 'the form stays open');
    assert.equal(p.el('taskDescription').value, 'a long text I typed ');
    assert.equal(p.el('taskAssignee').value, 'zhen', 'an untouched field shows the card as it is');
    assert.equal(p.el('taskStatus').value, 'in_progress');
    assert.ok(!p.el('taskNotice').hidden);
    assert.match(p.el('taskNotice').textContent, /Description is now: theirs/);
    assert.equal(p.Board.getTask('a').status, 'in-progress', 'the board shows it too');
    await p.save();
    const now = p.server.cards.get('a');
    assert.deepEqual([now.description, now.status, now.owner], ['a long text I typed', 'in-progress', 'zhen']);
    assert.deepEqual(p.server.asked.at(-1).body, { id: 'a', updated_at: 'v2', description: 'a long text I typed' });
};

tests['a card deleted under the form: the text can be saved as a new card'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.edit(p.server.cards.get('a'));
    p.el('taskTitle').value = 'my title';
    p.server.cards.set('a', card('a', { deleted_at: 'x', updated_at: 'v2' }));
    await p.save();
    assert.ok(p.el('taskModal').classList.contains('active'));
    assert.equal(p.el('taskTitle').value, 'my title');
    assert.match(p.el('taskNotice').textContent, /deleted/);
    assert.equal(p.el('modalSubmit').textContent, 'Save as New Card');
    assert.equal(p.Board.getTask('a'), undefined);
    await p.save();
    assert.equal(p.server.asked.at(-1).method, 'POST');
    assert.notEqual(p.server.asked.at(-1).body.id, 'a');
    assert.equal(p.server.asked.at(-1).body.title, 'my title');
};

tests['a save whose answer was lost is not a conflict'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.edit(p.server.cards.get('a'));
    p.el('taskProgress').value = '0';
    p.server.answer = () => {
        p.server.answer = null;
        p.server.cards.set('a', card('a', { progress: undefined, updated_at: 'v2' }));
        throw new Error('connection reset');
    };
    await p.save();
    assert.equal(p.server.asked.length, 2);
    assert.ok(!p.el('taskModal').classList.contains('active'), 'saved, and closed');
};

tests['read-only: the form stays, the banner says so'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    assert.ok(p.el('boardState').hidden);
    await p.send('board.state', { read_only: true, reason: 'read-only: the Well does not answer', as_of: '2026-12-26T01:00:00Z' });
    assert.ok(!p.el('boardState').hidden);
    assert.match(p.el('boardState').textContent, /read-only.*Cards as of/);
    p.edit(p.server.cards.get('a'));
    p.el('taskTitle').value = 'kept';
    p.server.answer = () => p.server.json(503, { error: 'read-only: the Well does not answer', read_only: true });
    await p.save();
    assert.ok(p.el('taskModal').classList.contains('active'));
    assert.equal(p.el('taskTitle').value, 'kept');
    // A reload that fails keeps the cards on the page.
    await p.Board.loadTasks({ quiet: true });
    assert.ok(p.Board.getTask('a'));
    p.server.answer = null;
    await p.Board.loadTasks({ quiet: true });
    assert.ok(p.el('boardState').hidden, 'and the banner goes when the answer says so');
};

tests['a move of a changed card is not made, and the board shows the card'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.server.cards.set('a', card('a', { status: 'review', updated_at: 'v2' }));
    assert.equal(await p.Board.moveTask('a', 'done'), false);
    assert.equal(p.server.cards.get('a').status, 'review');
    assert.equal(p.Board.getTask('a').status, 'review');
    assert.equal(await p.Board.moveTask('a', 'done'), true);
    assert.equal(p.server.cards.get('a').status, 'done');
};

tests['a delete of a changed card asks again'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.win.dispatchEvent({ type: 'task:delete', detail: { task: card('a') } });
    p.server.cards.set('a', card('a', { owner: 'zhen', updated_at: 'v2' }));
    await p.el('deleteConfirm').fire('click');
    assert.ok(p.server.cards.has('a') && p.Board.getTask('a'));
    assert.ok(p.el('deleteModal').classList.contains('active'));
    assert.match(p.el('deleteNotice').textContent, /nothing was deleted.*owner zhen/);
    await p.el('deleteConfirm').fire('click');
    assert.ok(!p.server.cards.has('a'));
    assert.equal(p.Board.getTask('a'), undefined);
};

tests["others' changes show on the open page"] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    await p.send('tasks.loaded', {}); // the stream's first cards
    p.win.dispatchEvent({ type: 'task:view', detail: { task: card('a') } });
    p.el('detailNotice').hidden = true;
    await p.send('task.updated', card('a', { status: 'done', updated_at: 'v2' }));
    assert.equal(p.Board.getTask('a').status, 'done');
    assert.ok(!p.el('detailNotice').hidden, 'the open view says its card changed');
    await p.send('task.updated', card('b'));
    assert.ok(p.Board.getTask('b'), 'an update of a card the page lacks shows it');
    await p.send('task.deleted', { id: 'b' });
    assert.equal(p.Board.getTask('b'), undefined);
    // Many at once, and a stream that broke: the page reads the board again.
    for (const type of ['board.reload', 'tasks.loaded']) {
        p.server.cards.set(type, card(type));
        await p.send(type, {});
        for (let i = 0; i < 20 && !p.Board.getTask(type); i++) await new Promise(setImmediate);
        assert.ok(p.Board.getTask(type), type);
    }
};

tests['a change told while the board loads is not lost'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    const old = structuredClone([...p.server.cards.values()]);
    p.server.answer = async () => {
        p.server.answer = null;
        const now = card('a', { status: 'done', updated_at: 'v2' });
        p.server.cards.set('a', now);
        await p.send('task.updated', now);
        return p.server.json(200, { tasks: old });
    };
    await p.Board.loadTasks({ quiet: true });
    assert.equal(p.Board.getTask('a').status, 'done');
};

// hold makes the next write wait: until its result decides what comes back.
const hold = p => new Promise(started => {
    p.server.answer = (method, u, body) => {
        p.server.answer = null;
        return new Promise(answer => started({ answer, method, u, body }));
    };
});

tests['an answer for a card whose form was closed does not touch the form open now'] = async () => {
    const theirs = card('a', { description: 'theirs', updated_at: 'v2' });
    const outcomes = {
        changed: p => p.server.json(409, { error: 'x', reason: 'changed', task: theirs }),
        deleted: p => p.server.json(409, { error: 'x', reason: 'deleted', task: theirs }),
        saved: p => p.server.json(200, { task: theirs }),
        failed: p => p.server.json(500, { error: 'x' })
    };
    for (const [name, answer] of Object.entries(outcomes)) {
        const p = await page();
        p.server.cards.set('a', card('a')); p.server.cards.set('b', card('b'));
        await p.start();
        p.edit(p.server.cards.get('a'));
        p.el('taskDescription').value = 'for a';
        const held = hold(p);
        const saving = p.save();
        const request = await held;
        await p.el('modalClose').fire('click');
        p.edit(p.server.cards.get('b'));
        p.el('taskDescription').value = 'for b';
        if (name === 'failed') p.server.answer = () => answer(p); // API tries again
        request.answer(answer(p));
        await saving;
        p.server.answer = null;
        assert.ok(p.el('taskModal').classList.contains('active'), name + ': the form for b stays open');
        assert.equal(p.el('taskDescription').value, 'for b', name);
        assert.ok(p.el('taskNotice').hidden, name + ': no notice about a over b');
        assert.equal(p.el('modalSubmit').textContent, 'Save Changes', name);
        await p.save();
        assert.deepEqual([p.server.asked.at(-1).path, p.server.asked.at(-1).body.description], ['/api/v1/tasks/b', 'for b'], name);
        assert.equal(p.server.cards.get('b').description, 'for b', name);
    }
};

tests['the same card opened again is another form'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.edit(p.server.cards.get('a'));
    p.el('taskDescription').value = 'first';
    const held = hold(p);
    const saving = p.save();
    const request = await held;
    await p.el('modalClose').fire('click');
    p.edit(p.server.cards.get('a'));
    p.el('taskDescription').value = 'second';
    request.answer(p.server.json(200, { task: card('a', { description: 'first', updated_at: 'v2' }) }));
    await saving;
    assert.equal(p.el('taskDescription').value, 'second');
    assert.ok(p.el('taskModal').classList.contains('active'));
};

tests['a new card typed while a save is on its way stays a new card'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.edit(p.server.cards.get('a'));
    p.el('taskDescription').value = 'x';
    const held = hold(p);
    const saving = p.save();
    const request = await held;
    await p.el('modalClose').fire('click');
    await p.el('newTaskBtn').fire('click');
    p.el('taskTitle').value = 'new one';
    request.answer(p.server.json(409, { error: 'x', reason: 'deleted', task: card('a', { updated_at: 'v2' }) }));
    await saving;
    assert.equal(p.el('modalSubmit').textContent, 'Create Task');
    await p.save();
    assert.deepEqual([p.server.asked.at(-1).method, p.server.asked.at(-1).body.title], ['POST', 'new one']);
};

tests['a late answer to a delete does not turn the next delete to another card'] = async () => {
    for (const reason of ['changed', 'deleted']) {
        const p = await page();
        p.server.cards.set('a', card('a')); p.server.cards.set('b', card('b', { title: 'b title' }));
        await p.start();
        p.win.dispatchEvent({ type: 'task:delete', detail: { task: card('a') } });
        const held = hold(p);
        const deleting = p.el('deleteConfirm').fire('click');
        const request = await held;
        await p.el('deleteClose').fire('click');
        p.win.dispatchEvent({ type: 'task:delete', detail: { task: card('b', { title: 'b title' }) } });
        request.answer(p.server.json(409, { error: 'x', reason, task: card('a', { updated_at: 'v2' }) }));
        await deleting;
        assert.ok(p.el('deleteModal').classList.contains('active'), reason);
        assert.equal(p.el('deleteTaskTitle').textContent, 'b title', reason);
        await p.el('deleteConfirm').fire('click');
        assert.equal(p.server.asked.at(-1).path, '/api/v1/tasks/b', reason);
        assert.ok(p.server.cards.has('a'), reason);
    }
};

tests['a late answer to a delete leaves the form open now on its card'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a')); p.server.cards.set('b', card('b'));
    await p.start();
    p.win.dispatchEvent({ type: 'task:delete', detail: { task: card('a') } });
    const held = hold(p);
    const deleting = p.el('deleteConfirm').fire('click');
    const request = await held;
    await p.el('deleteClose').fire('click');
    p.edit(p.server.cards.get('b'));
    p.el('taskTitle').value = 'new b';
    request.answer(p.server.json(200, {}));
    await deleting;
    await p.save();
    assert.deepEqual([p.server.asked.at(-1).method, p.server.asked.at(-1).path], ['PUT', '/api/v1/tasks/b']);
};

tests['a reload that fails is tried again after a random few seconds, until it works'] = async () => {
    const waits = new Set();
    for (let i = 0; i < 5; i++) {
        const p = await page();
        p.server.cards.set('a', card('a'));
        await p.start();
        p.server.cards.set('b', card('b'));
        p.server.answer = () => p.server.json(429, { error: 'too many' });
        await p.send('board.reload', {});
        await p.tick();
        assert.equal(p.later.length, 1);
        await p.send('board.reload', {}); // a second failure does not add a second try
        await p.tick();
        assert.equal(p.later.length, 1);
        const { f, ms } = p.later.shift();
        assert.ok(ms >= 2000 && ms <= 8000, `${ms} ms`);
        waits.add(ms);
        await f();
        await p.tick();
        assert.equal(p.later.length, 1, 'still failing: tried again');
        p.server.answer = null;
        await p.later.shift().f();
        await p.tick();
        assert.ok(p.Board.getTask('b'));
        assert.equal(p.later.length, 0, 'it worked: no more tries');
    }
    assert.ok(waits.size > 1, 'fifty pages must not come back at once');
};

tests['a page nobody is signed in to asks about once a minute, and a quick try is not held up by it'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    p.server.answer = () => p.server.json(401, { error: 'login required' });
    await p.send('board.reload', {});
    await p.tick();
    assert.equal(p.later.length, 1);
    const { f, ms } = p.later.shift();
    assert.ok(ms >= 60000 && ms <= 66000, `${ms} ms`);
    await f();
    await p.tick();
    assert.equal(p.later.length, 1, 'still signed out: tried again');
    assert.ok(p.later[0].ms >= 60000, `${p.later[0].ms} ms`);
    // Signed in again, and the reload meets the rate limit.
    p.server.answer = () => p.server.json(429, { error: 'too many' });
    await p.send('board.reload', {});
    await p.tick();
    assert.equal(p.later.length, 1, 'one try, not two');
    assert.ok(p.later[0].ms <= 8000, `${p.later[0].ms} ms`);
    p.server.answer = () => p.server.json(401, { error: 'login required' });
    await p.send('board.reload', {});
    await p.tick();
    assert.ok(p.later.length === 1 && p.later[0].ms <= 8000, 'a slow try does not replace a quick one');
    p.server.answer = null;
    p.server.cards.set('b', card('b'));
    await p.later.shift().f();
    await p.tick();
    assert.ok(p.Board.getTask('b'));
    assert.equal(p.later.length, 0);
};

tests["a refresh the timeline does not answer keeps the timeline's cards, and is tried again"] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    p.server.other = () => p.server.json(200, { tasks: [card('tl-1')] });
    await p.start();
    p.server.other = () => p.server.json(429, {});
    await p.send('board.reload', {});
    await p.tick();
    assert.ok(p.Board.getTask('tl-1') && p.Board.getTask('a'));
    assert.equal(p.later.length, 1);
    p.server.other = () => p.server.json(200, { tasks: [] });
    await p.later.shift().f();
    await p.tick();
    assert.equal(p.Board.getTask('tl-1'), undefined);
};

tests['an open card that changed or went in a reload says so'] = async () => {
    for (const type of ['board.reload', 'tasks.loaded']) {
        const p = await page();
        p.server.cards.set('a', card('a')); p.server.cards.set('b', card('b'));
        await p.start();
        await p.send('tasks.loaded', {});
        const view = () => { p.win.dispatchEvent({ type: 'task:view', detail: { task: { ...p.server.cards.get('a') } } }); };
        view();
        await p.send(type, {});
        await p.tick();
        assert.ok(p.el('detailNotice').hidden, 'an unchanged card says nothing');
        p.server.cards.set('a', card('a', { title: 'now', updated_at: 'v2' }));
        await p.send(type, {});
        await p.tick();
        assert.ok(!p.el('detailNotice').hidden, type);
        assert.equal(p.el('detailTitle').textContent, 'title', 'the text that was read stays');
        await p.el('detailReload').fire('click');
        assert.equal(p.el('detailTitle').textContent, 'now');
        assert.ok(p.el('detailNotice').hidden);
        p.server.cards.delete('a');
        await p.send(type, {});
        await p.tick();
        assert.ok(!p.el('detailNotice').hidden && p.el('detailReload').hidden, type + ': the card is gone');
    }
};

tests['the Archive: read when a card changes, restored as shown, and a login is asked for once'] = async () => {
    const p = await page();
    await p.start();
    const reads = () => p.server.read.filter(r => r.endsWith('/tasks/deleted')).length;
    const row = { id: 'gone', title: 'gone', updated_at: '2026-12-26T01:02:03.123456+00:00' };
    p.server.other = u => u.pathname.endsWith('/deleted') ? p.server.json(401, {}) : p.server.json(200, { tasks: [] });
    await p.send('task.updated', card('x'));
    await p.tick();
    assert.equal(reads(), 0, 'not while it is hidden');
    await p.el('archiveViewBtn').fire('click');
    await p.tick();
    assert.equal(reads(), 1);
    assert.match(p.made.at(-1).textContent, /[Ll]og in/);
    await p.send('task.updated', card('x', { updated_at: 'v2' }));
    await p.tick();
    assert.equal(reads(), 1, 'a refresh does not ask for the login again');
    p.server.other = () => p.server.json(200, { tasks: [row] });
    await p.el('archTabDeleted').fire('click');
    await p.tick();
    assert.equal(reads(), 2);
    for (const type of ['task.deleted', 'board.reload']) {
        const before = reads();
        await p.send(type, { id: 'y' });
        await p.tick();
        assert.ok(reads() > before, type);
    }
    p.server.answer = () => { p.server.answer = null; return p.server.json(200, {}); };
    await p.made.findLast(e => e.textContent === 'Restore').fire('click');
    await p.tick();
    assert.deepEqual([p.server.asked.at(-1).path, p.server.asked.at(-1).seen], ['/api/v1/tasks/gone/restore', row.updated_at]);
};

tests['a delete that failed after its dialog was closed leaves the same card in the form'] = async () => {
    const p = await page();
    p.server.cards.set('a', card('a'));
    await p.start();
    // The board hands the dialog and the form one and the same object.
    const same = p.Board.getTask('a');
    p.win.dispatchEvent({ type: 'task:delete', detail: { task: same } });
    const held = hold(p);
    const deleting = p.el('deleteConfirm').fire('click');
    const request = await held;
    await p.el('deleteClose').fire('click');
    p.win.dispatchEvent({ type: 'task:edit', detail: { task: same } });
    p.el('taskTitle').value = 'edited';
    p.server.answer = () => p.server.json(503, { error: 'x' });
    request.answer(p.server.json(503, { error: 'x' }));
    await deleting;
    p.server.answer = null;
    await p.save();
    assert.deepEqual([p.server.asked.at(-1).method, p.server.asked.at(-1).path], ['PUT', '/api/v1/tasks/a']);
};

tests['a late answer to "Hand to Zhen" says nothing about the card open now'] = async () => {
    const handed = { by: 'stevie', current: true };
    const zhen = (id, opt) => card(id, { owner: 'zhen', zhen_module: true, card_sha256: 's-' + id, zhen_opt_in: opt });
    // The other card is opened before the press is answered, or before the card is read again.
    for (const when of ['press', 'reread']) {
        for (const status of when === 'press' ? [200, 403, 409] : [200]) {
            const p = await page();
            let opened = false, letGo;
            p.server.other = u => {
                const id = u.pathname.split('/').pop();
                if (id !== 'a' || !opened) return p.server.json(200, zhen(id, null));
                const now = p.server.json(200, zhen('a', handed));
                return when === 'reread' ? new Promise(f => { letGo = () => f(now); }) : now;
            };
            await p.start();
            const button = p.el('detailZhenOptInButton');
            const open = async id => { p.win.dispatchEvent({ type: 'task:view', detail: { task: zhen(id, null) } }); await p.tick(); };
            await open('a');
            assert.equal(button.textContent, 'Hand to Zhen');
            const held = hold(p);
            const pressed = button.onclick();
            const request = await held;
            opened = true;
            if (when === 'press') await open('b');
            request.answer(p.server.json(status, {}));
            if (when === 'reread') { await p.tick(); await open('b'); letGo(); }
            await pressed;
            const name = `${when} ${status}`;
            assert.equal(p.el('detailZhenOptIn').textContent, 'Not handed to Zhen: the worker leaves it alone.', name);
            assert.equal(button.textContent, 'Hand to Zhen', name);
            assert.ok(!button.disabled, name);
            p.server.answer = () => p.server.json(200, {});
            await button.onclick();
            assert.deepEqual([p.server.asked.at(-1).method, p.server.asked.at(-1).path], ['POST', '/api/v1/tasks/b/zhen-opt-in'], name);
        }
    }
};

tests['a late list does not fill another tab of the Archive'] = async () => {
    for (const status of [200, 401, 'slow body']) {
        const p = await page();
        await p.start();
        let late;
        const slow = new Promise(f => { late = f; });
        const answer = status === 'slow body' ? { ok: true, status: 200, json: async () => (await slow).json() } : slow;
        p.server.other = u => u.pathname.endsWith('/deleted') ? answer : p.server.json(200, { tasks: [] });
        const first = p.el('archTabDeleted').fire('click');
        await p.tick();
        await p.el('archTabArchived').fire('click');
        await p.tick();
        const made = p.made.length;
        late(p.server.json(status === 401 ? 401 : 200, { tasks: [{ id: 'gone', title: 'gone' }] }));
        await first;
        await p.tick();
        assert.equal(p.made.length, made, `${status}: nothing is drawn`);
        p.el('archiveView').classList.add('visible');
        const reads = p.server.read.length;
        await p.send('board.reload', {});
        await p.tick();
        assert.ok(p.server.read.slice(reads).some(r => r.endsWith('/archived')), `${status}: the open tab is still refreshed`);
    }
};

tests['the answer to a save does not hide a later change the stream brought first'] = async () => {
    const p = await page();
    const at = n => '2026-12-26T01:02:0' + n + '.123456Z';
    p.server.cards.set('a', card('a', { updated_at: at(1) }));
    await p.start();
    p.edit(p.server.cards.get('a'));
    p.el('taskTitle').value = 'mine';
    const held = hold(p);
    const saving = p.save();
    const request = await held;
    await p.send('task.updated', card('a', { title: 'mine', status: 'done', updated_at: at(3) }));
    request.answer(p.server.json(200, { task: card('a', { title: 'mine', updated_at: at(2) }) }));
    await saving;
    assert.equal(p.Board.getTask('a').status, 'done');
};

tests['a new card whose answer was lost is there, once'] = async () => {
    const p = await page();
    await p.start();
    await p.el('newTaskBtn').fire('click');
    p.el('taskTitle').value = 'typed once';
    p.server.other = u => {
        const now = p.server.cards.get(u.pathname.split('/').pop());
        return now ? p.server.json(200, now) : p.server.json(200, { tasks: [] });
    };
    let tries = 0;
    p.server.answer = (method, u, body) => {
        if (tries++ === 0) { p.server.cards.set(body.id, { ...body, updated_at: 'v1' }); throw new Error('connection reset'); }
        return p.server.json(409, null); // http.Error: "task already exists"
    };
    await p.save();
    assert.equal(tries, 2);
    assert.ok(!p.el('taskModal').classList.contains('active'), 'saved, and closed: nobody types it again');
    assert.equal(p.Board.getAllTasks().filter(t => t.title === 'typed once').length, 1);
    assert.ok(!p.toasts.join().includes('Not saved'));
};

tests["a card's own buttons work from the keyboard"] = async () => {
    const p = await page();
    await p.start();
    const made = p.win.Cards.createCard(card('a', { type: '"><img src=x>', owner: '<b' }));
    let viewed = 0, stopped = 0;
    p.win.addEventListener('task:view', () => viewed++);
    const key = target => made.on.keydown[0]({ key: 'Enter', target, preventDefault() { stopped++; } });
    key(new Element());
    assert.deepEqual([viewed, stopped], [0, 0], 'Enter on Edit is Edit, not the card');
    key(made);
    assert.deepEqual([viewed, stopped], [1, 1]);
    assert.ok(!made.innerHTML.includes('<B'), 'initials are text too');
    assert.match(made.innerHTML, /class="type-badge type-[\w-]*">/, 'a type is text, not markup');
};

tests['"Hand to Zhen" without an answer says so, and can be pressed again'] = async () => {
    const zhen = { ...card('a', { owner: 'zhen' }), zhen_module: true, card_sha256: 's', zhen_opt_in: null };
    const p = await page();
    p.server.other = () => p.server.json(200, zhen);
    await p.start();
    p.win.dispatchEvent({ type: 'task:view', detail: { task: zhen } });
    await p.tick();
    const button = p.el('detailZhenOptInButton');
    for (const [answer, want] of [[() => { throw new Error('gone'); }, /No answer/], [() => p.server.json(503, {}), /Not done \(503\)/], [() => p.server.json(403, {}), /operator login/]]) {
        p.server.answer = answer;
        await button.onclick();
        assert.match(p.el('detailZhenOptIn').textContent, want);
        assert.ok(!button.disabled);
    }
    // Handed over, and the card cannot be read again: "Not handed" is no longer so.
    p.server.answer = () => p.server.json(200, {});
    p.server.other = () => p.server.json(503, {});
    await button.onclick();
    assert.match(p.el('detailZhenOptIn').textContent, /^Done\./);
};

(async () => {
    let failed = 0;
    for (const [name, f] of Object.entries(tests)) {
        try { await f(); console.log('ok   ' + name); } catch (e) { failed++; console.log('FAIL ' + name + '\n' + e.stack); }
    }
    process.exit(failed ? 1 : 0);
})();
