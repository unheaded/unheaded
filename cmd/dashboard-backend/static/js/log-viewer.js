/**
 * Log Viewer — Unheaded Dashboard (ADR-164)
 *
 * Reads the log store through the dashboard: the history of a filter from
 * /api/v1/logs, new lines from /ws/logs (Server-Sent Events). A line can come
 * from both, and late: its id says whether it is here already, and it goes
 * where its time puts it.
 */

const LogViewer = {
    // An answer that does not begin in this long is held somewhere on the
    // way (a proxy that buffers); the page then reloads the history instead.
    WATCHDOG_MS: 10000,
    RELOAD_MS: 10000,
    RECONNECT_MS: 5000,
    MAX_ROWS: 1000,

    // What the status line says: [class of the dot and the text, text].
    STATUS: {
        connecting: ['connecting', 'connecting...'],
        streaming: ['streaming', 'streaming'],
        disconnected: ['disconnected', 'disconnected, trying again'],
        buffered: ['connected', 'no answer from the live view (a proxy may be buffering); reloading every 10 s'],
        loggedOut: ['disconnected', 'logged out: log in and reload'],
        refused: ['disconnected', 'logs are for admin and operator only'],
        trouble: ['error', 'error']
    },

    service: '',
    level: '',
    search: '',
    timeRange: '15m',
    autoScroll: true,
    entries: [],
    ids: new Set(),
    eventSource: null,
    generation: 0, // of the filter: an answer to an older one is not shown

    init() {
        const el = id => document.getElementById(id);
        this.output = el('log-output');
        this.serviceSelect = el('log-service');
        this.statusEls = [el('log-status'), el('log-status-bar')];
        this.dots = [el('live-dot'), el('live-dot-bar')];
        this.countEl = el('log-count');

        const on = (id, event, fn) => el(id).addEventListener(event, fn);
        on('log-service', 'change', () => { this.service = this.serviceSelect.value; this.restart(); });
        on('log-level', 'change', () => { this.level = el('log-level').value; this.restart(); });
        on('log-timerange', 'change', () => { this.timeRange = el('log-timerange').value; this.restart(); });
        on('log-autoscroll', 'change', () => { this.autoScroll = el('log-autoscroll').checked; });
        let debounce;
        on('log-search', 'input', () => {
            clearTimeout(debounce);
            debounce = setTimeout(() => { this.search = el('log-search').value; this.restart(); }, 300);
        });

        this.restart();
        this.loadServices();
    },

    /** A new filter: an empty page, its history, its live view. */
    restart() {
        this.generation++;
        this.entries = [];
        this.ids = new Set();
        while (this.output.firstChild) this.output.removeChild(this.output.firstChild);
        this.count();
        this.connect();
        this.refresh();
    },

    params(extra) {
        const p = new URLSearchParams();
        if (this.service) p.set('service', this.service);
        if (this.level) p.set('level', this.level);
        if (this.search) p.set('search', this.search);
        for (const [k, v] of Object.entries(extra || {})) p.set(k, v);
        const s = p.toString();
        return s ? '?' + s : '';
    },

    async loadServices() {
        try {
            const resp = await fetch('/api/v1/logs/services');
            if (!resp.ok) return; // the history's answer says why
            for (const name of await resp.json()) {
                const option = document.createElement('option');
                option.value = name;
                option.textContent = name;
                this.serviceSelect.appendChild(option);
            }
        } catch {
            // the filter stays at "All Services"
        }
    },

    /**
     * Load the history of the filter. Returns whether it makes sense to go
     * on: not when logged out, not allowed, or without a log store.
     */
    async refresh() {
        const generation = this.generation;
        const ms = { '5m': 300000, '15m': 900000, '1h': 3600000, '24h': 86400000, '7d': 604800000 }[this.timeRange] || 900000;
        const from = new Date(Date.now() - ms).toISOString();
        let resp, body;
        try {
            resp = await fetch('/api/v1/logs' + this.params({ limit: '500', from }));
            body = await resp.json().catch(() => null);
        } catch {
            return true; // the network; the live view says so
        }
        if (generation !== this.generation) return true;
        if (resp.status === 401) return this.stop('loggedOut');
        if (resp.status === 403) return this.stop('refused');
        if (!resp.ok || !Array.isArray(body)) {
            const said = (body && body.error) || ('the dashboard answered ' + resp.status);
            if (said.includes('not configured') || resp.status === 400) return this.stop('trouble', said);
            this.status('trouble', said);
            return true;
        }
        for (const entry of body) this.insert(entry);
        this.shown();
        return true;
    },

    /** Open the live view; quietly when it only renews itself. */
    connect(quietly) {
        this.disconnect();
        if (!quietly) this.status('connecting');
        const es = new EventSource('/ws/logs' + this.params());
        this.eventSource = es;
        const mine = fn => event => { if (this.eventSource === es) fn(event); };

        this.watchdog = setTimeout(mine(() => {
            this.disconnect();
            this.status('buffered');
            this.reload = setInterval(() => this.refresh(), this.RELOAD_MS);
        }), this.WATCHDOG_MS);

        es.onopen = mine(() => {
            clearTimeout(this.watchdog);
            this.status('streaming');
        });
        es.onmessage = mine(event => {
            let entry;
            try { entry = JSON.parse(event.data); } catch { return; }
            this.insert(entry);
            this.shown();
        });
        es.addEventListener('trouble', mine(event => {
            let said = '';
            try { said = JSON.parse(event.data).error || ''; } catch { /* as if it were over */ }
            if (said) this.status('trouble', said); else this.status('streaming');
        }));
        es.addEventListener('skipped', mine(() => {
            this.note('more lines came at once than the live view reads: reload the page for all of them');
        }));
        es.addEventListener('renew', mine(() => this.connect(true)));
        // EventSource does not say why; the history's answer does.
        es.onerror = mine(async () => {
            this.disconnect();
            this.status('disconnected');
            const generation = this.generation;
            if (!await this.refresh() || generation !== this.generation || this.eventSource) return;
            this.again = setTimeout(() => this.connect(), this.RECONNECT_MS);
        });
    },

    disconnect() {
        if (this.eventSource) this.eventSource.close();
        this.eventSource = null;
        clearTimeout(this.watchdog);
        clearTimeout(this.again);
        clearInterval(this.reload);
    },

    stop(status, said) {
        this.disconnect();
        this.status(status, said);
        return false;
    },

    /** Put a line where its time puts it, once. */
    insert(entry) {
        if (entry.id) {
            if (this.ids.has(entry.id)) return;
            this.ids.add(entry.id);
        }
        const at = Date.parse(entry.timestamp) || 0;
        let i = this.entries.length;
        while (i > 0 && this.entries[i - 1].at > at) i--;
        const row = this.row(entry);
        this.output.insertBefore(row, i < this.entries.length ? this.entries[i].row : null);
        this.entries.splice(i, 0, { id: entry.id, at, row });
        while (this.entries.length > this.MAX_ROWS) {
            const old = this.entries.shift();
            this.output.removeChild(old.row);
            this.ids.delete(old.id);
        }
    },

    /** A remark of the page's own between the lines. */
    note(text) {
        const row = document.createElement('div');
        row.className = 'log-line log-note';
        row.textContent = '— ' + text + ' —';
        this.output.insertBefore(row, null);
        this.entries.push({ at: Date.now(), row });
        this.shown();
    },

    /** One line, every part of it as text: a log line can hold anything. */
    row(entry) {
        const level = entry.level || 'info';
        const line = document.createElement('div');
        line.className = 'log-line level-' + (/^[a-z]+$/.test(level) ? level : 'info');
        const part = (cls, text) => {
            const span = document.createElement('span');
            span.className = cls;
            span.textContent = text;
            line.appendChild(span);
        };
        const at = new Date(entry.timestamp);
        part('log-ts', (Number.isNaN(at.getTime()) ? '--:--:--' : at.toLocaleString()) + ' ');
        part('log-level log-level-' + (/^[a-z]+$/.test(level) ? level : 'info'), level.toUpperCase().padEnd(5) + ' ');
        part('log-service', '[' + (entry.host ? entry.host + '/' : '') + (entry.service || '?') + '] ');
        part('log-msg', entry.message || '');
        if (entry.fields && Object.keys(entry.fields).length > 0) part('log-fields', ' ' + JSON.stringify(entry.fields));
        line.addEventListener('click', () => {
            if (navigator.clipboard) navigator.clipboard.writeText(JSON.stringify(entry, null, 2));
        });
        return line;
    },

    shown() {
        this.count();
        if (this.autoScroll) this.output.scrollTop = this.output.scrollHeight;
    },

    count() {
        this.countEl.textContent = this.entries.length + ' entries';
    },

    status(name, said) {
        const [cls, text] = this.STATUS[name];
        for (const el of this.statusEls) {
            el.textContent = said ? text + ': ' + said : text;
            el.className = 'log-status-' + cls;
        }
        for (const dot of this.dots) dot.className = 'live-dot ' + cls;
    }
};

if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => LogViewer.init());
} else {
    LogViewer.init();
}
