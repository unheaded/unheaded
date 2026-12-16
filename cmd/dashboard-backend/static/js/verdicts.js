// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// /verdicts: the third-party register as one table (ADR-163), live from
// Tyrin through GET /api/v1/verdicts. Search, filters and sort are done here,
// over every row, and are kept in the address, so a view can be linked to.
// It only reads: a verdict is given on Tyrin's page, which each row links to.
'use strict';

const Verdicts = {
    // key of the row, header, how it sorts. The order is the table's.
    COLUMNS: [
        { key: 'name', label: 'Component' },
        { key: 'version', label: 'Version' },
        { key: 'section', label: 'Section' },
        { key: 'tier', label: 'Tier' },
        { key: 'recommendation', label: 'Recommended' },
        { key: 'verdict', label: 'Verdict' },
        { key: 'note', label: 'Note' },
        { key: 'by', label: 'By' },
        { key: 'at', label: 'When' },
        { key: 'advisories', label: 'Advisories' }
    ],
    VERDICTS: ['undecided', 'keep', 'replace', 'cut'],
    FILTERS: ['verdict', 'recommendation', 'tier', 'section', 'advisories'],

    rows: [],
    meta: {},
    loaded: false,
    sort: { key: 'name', desc: false },
    filter: { q: '', verdict: '', recommendation: '', tier: '', section: '', advisories: '' },

    async init() {
        const el = id => document.getElementById(id);
        this.body = el('vd-body');
        this.headers = {};
        for (const c of this.COLUMNS) {
            const th = document.createElement('th');
            th.scope = 'col';
            const button = document.createElement('button');
            button.type = 'button';
            button.textContent = c.label;
            button.addEventListener('click', () => this.sortBy(c.key));
            th.appendChild(button);
            el('vd-head').appendChild(th);
            this.headers[c.key] = th;
        }
        el('vd-q').addEventListener('input', () => { this.filter.q = el('vd-q').value; this.show(); });
        for (const f of this.FILTERS) {
            el('vd-' + f).addEventListener('change', () => { this.filter[f] = el('vd-' + f).value; this.show(); });
        }
        el('vd-clear').addEventListener('click', () => { for (const k of Object.keys(this.filter)) this.filter[k] = ''; this.controls(); this.show(); });
        el('vd-csv').addEventListener('click', () => this.download());
        el('vd-refresh').addEventListener('click', () => this.load());
        await this.load();
    },

    async load() {
        let resp, data;
        try {
            resp = await fetch('/api/v1/verdicts');
            data = await resp.json().catch(() => null);
        } catch {
            return this.say('The dashboard does not answer.');
        }
        if (resp.status === 401) return this.say('Log in to see the register.');
        if (!resp.ok || !data || !Array.isArray(data.rows)) return this.say(((data && data.error) || 'The dashboard answered ' + resp.status) + '.');
        this.rows = data.rows;
        this.meta = data;
        this.options();
        if (!this.loaded) this.fromAddress(); // later the page knows better
        this.loaded = true;
        for (const f of this.FILTERS) if (!this.values(f).includes(this.filter[f])) this.filter[f] = '';
        this.controls();
        document.getElementById('vd-page').className = 'vd-page';
        document.getElementById('vd-live').textContent = 'Live from Tyrin at ' + this.date(data.generated_at, true) +
            ', the inventory of ' + (data.inventory || 'an unknown day') + '. ' +
            (data.advisories_at ? 'Advisories checked ' + this.date(data.advisories_at, true) + '.' : 'No advisory report yet: the column says nothing.');
        this.show();
    },

    /** No table: why. */
    say(text) {
        document.getElementById('vd-page').className = 'vd-page vd-loading vd-failed';
        document.getElementById('vd-wait-text').textContent = text;
        document.getElementById('vd-status').textContent = '';
    },

    distinct(key) {
        return [...new Set(this.rows.map(r => r[key]).filter(Boolean))].sort((a, b) => a.localeCompare(b));
    },

    /** What each filter offers: what the rows hold, and nothing else. */
    values(filter) {
        // Without a report nothing was checked: "none" would be a claim.
        if (filter === 'advisories') return this.meta.advisories_at ? ['any', 'exploited', 'none'] : [];
        if (filter !== 'verdict') return this.distinct(filter);
        const known = this.VERDICTS.filter(v => this.rows.some(r => r.verdict === v));
        return this.rows.some(r => !this.VERDICTS.includes(r.verdict)) ? [...known, 'other'] : known;
    },

    options() {
        for (const f of this.FILTERS) {
            const select = document.getElementById('vd-' + f);
            while (select.children.length > 1) select.removeChild(select.children[select.children.length - 1]);
            for (const v of this.values(f)) {
                const o = document.createElement('option');
                o.value = v;
                o.textContent = v;
                select.appendChild(o);
            }
        }
    },

    controls() {
        document.getElementById('vd-q').value = this.filter.q;
        for (const f of this.FILTERS) document.getElementById('vd-' + f).value = this.filter[f];
    },

    /** The address says the view; what it says wrongly is left out. */
    fromAddress() {
        const p = new URLSearchParams(window.location.search || '');
        this.filter.q = (p.get('q') || '').slice(0, 200);
        for (const f of this.FILTERS) this.filter[f] = p.get(f) || ''; // load() drops what no row has
        const key = (p.get('sort') || '').replace(/^-/, '');
        if (this.COLUMNS.some(c => c.key === key)) this.sort = { key, desc: p.get('sort').startsWith('-') };
    },

    toAddress() {
        const p = new URLSearchParams();
        for (const [k, v] of Object.entries(this.filter)) if (v) p.set(k, v);
        if (this.sort.key !== 'name' || this.sort.desc) p.set('sort', (this.sort.desc ? '-' : '') + this.sort.key);
        const s = p.toString();
        window.history.replaceState(null, '', window.location.pathname + (s ? '?' + s : ''));
    },

    matches(r) {
        const f = this.filter;
        if (f.verdict && (this.VERDICTS.includes(r.verdict) ? r.verdict : 'other') !== f.verdict) return false;
        for (const k of ['recommendation', 'tier', 'section']) if (f[k] && r[k] !== f[k]) return false;
        if (f.advisories === 'any' && !r.advisories.length) return false;
        if (f.advisories === 'none' && r.advisories.length) return false;
        if (f.advisories === 'exploited' && !r.exploited) return false;
        const q = f.q.trim().toLowerCase();
        return !q || [r.name, r.version, r.section, r.tier, r.recommendation, r.reason, r.verdict, r.note, r.by, r.where, r.about, ...r.advisories]
            .some(v => String(v || '').toLowerCase().includes(q));
    },

    /** The rows of this view, in its order; an empty cell comes last. */
    view() {
        const { key, desc } = this.sort;
        const value = r => key === 'advisories' ? r.advisories.length : key === 'at' ? Date.parse(r.at) || '' : r[key] || '';
        return this.rows.filter(r => this.matches(r)).sort((a, b) => {
            const x = value(a), y = value(b);
            if ((x === '') !== (y === '')) return x === '' ? 1 : -1;
            const d = typeof x === 'number' ? x - y : String(x).localeCompare(String(y), undefined, { numeric: true, sensitivity: 'base' });
            return (desc ? -d : d) || a.name.localeCompare(b.name);
        });
    },

    sortBy(key) {
        this.sort = { key, desc: this.sort.key === key && !this.sort.desc };
        this.show();
    },

    show() {
        const rows = this.view();
        for (const [key, th] of Object.entries(this.headers)) {
            th.setAttribute('aria-sort', key !== this.sort.key ? 'none' : this.sort.desc ? 'descending' : 'ascending');
        }
        while (this.body.firstChild) this.body.removeChild(this.body.firstChild);
        for (const r of rows) this.body.appendChild(this.row(r));
        const count = v => rows.filter(r => v === 'other' ? !this.VERDICTS.includes(r.verdict) : r.verdict === v).length;
        const parts = [...this.VERDICTS, 'other'].map(v => [v, count(v)]).filter(([, n]) => n > 0).map(([v, n]) => n + ' ' + v);
        document.getElementById('vd-counts').textContent = rows.length + ' of ' + this.rows.length + (parts.length ? ': ' + parts.join(', ') : '');
        document.getElementById('vd-none').hidden = rows.length > 0;
        this.toAddress();
    },

    link(r) {
        const page = this.meta.page_url || 'https://' + window.location.hostname + ':' + this.meta.page_port;
        return page + '/#item=' + encodeURIComponent(r.id);
    },

    date(v, time) {
        const d = new Date(v);
        if (!v || Number.isNaN(d.getTime())) return '';
        return time ? d.toLocaleString() : d.toISOString().slice(0, 10);
    },

    /** One component. Every cell is text: the register holds what people and
     *  other projects wrote. */
    row(r) {
        const tr = document.createElement('tr');
        const cell = (cls, text, title) => {
            const td = document.createElement('td');
            if (cls) td.className = cls;
            if (title) td.title = title;
            td.textContent = text;
            tr.appendChild(td);
            return td;
        };
        const badge = (td, text) => {
            const b = document.createElement('span');
            b.className = 'badge c-' + (this.VERDICTS.includes(text) ? text : 'other');
            b.textContent = text;
            td.appendChild(b);
        };
        const name = cell('name', '', [r.where, r.about].filter(Boolean).join(' — '));
        const a = document.createElement('a');
        a.href = this.link(r);
        a.target = '_blank';
        a.rel = 'noopener';
        a.textContent = r.name;
        name.appendChild(a);
        cell('mono', r.version || '');
        cell('', r.section || '');
        cell('', r.tier || '');
        const rec = cell('', '', r.reason);
        if (r.recommendation) badge(rec, r.recommendation);
        badge(cell('', ''), r.verdict);
        cell('', r.note || '');
        cell('', r.by || '');
        cell('mono', this.date(r.at));
        const adv = cell(r.exploited ? 'c-cut' : '', r.advisories.join(', '), r.exploited ? 'one of these is being exploited (CISA KEV)' : '');
        if (!this.meta.advisories_at) adv.textContent = '?';
        return tr;
    },

    /** The view as CSV (RFC 4180). A cell that a spreadsheet would take for a
     *  formula gets an apostrophe before it, also one inside a text that the
     *  spreadsheet might split (at a semicolon, a tab or a line), quotes or
     *  spaces before it or not. */
    csv() {
        const cell = v => '"' + String(v === null || v === undefined ? '' : v)
            .replace(/(^|[;\t\r\n][ "']{0,20})(?=[=+\-@])/g, "$1'").replace(/^(?=[\t\r])/, "'").replace(/"/g, '""') + '"';
        const checked = Boolean(this.meta.advisories_at);
        const keys = ['id', 'name', 'version', 'section', 'where', 'tier', 'recommendation', 'reason', 'verdict', 'note', 'by', 'at', 'advisories', 'exploited', 'about', 'added'];
        const lines = [keys.join(',')];
        for (const r of this.view()) lines.push(keys.map(k => cell(
            k === 'advisories' ? (checked ? r.advisories.join(' ') : 'unknown') : k === 'exploited' && !checked ? 'unknown' : r[k])).join(','));
        return lines.join('\r\n') + '\r\n';
    },

    download() {
        const url = URL.createObjectURL(new Blob([this.csv()], { type: 'text/csv;charset=utf-8' }));
        const a = document.createElement('a');
        a.href = url;
        a.download = 'third-party-' + this.date(this.meta.generated_at) + '.csv';
        a.click();
        URL.revokeObjectURL(url);
    }
};

Verdicts.init();
