// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.
//
// Compliance crosswalk page (ADR-097). Renders /api/v1/compliance/summary
// /api/v1/compliance/findings (ADR-098), /api/v1/compliance/profiles
// (ADR-099, read-only) and, on demand, /api/v1/compliance/frameworks/{id}.
// Every response says where its data came from; anything but The Well is
// shown in a banner so fallback data never passes for live. All data is written
// with textContent; only http(s) evidence details become links.
'use strict';

(function () {
    const REQ_STATUSES = ['EVIDENCED', 'DECLARED', 'FAILING', 'INCOMPLETE', 'UNMAPPED'];

    function el(tag, opts, children) {
        const e = document.createElement(tag);
        if (opts) {
            if (opts.text !== undefined) e.textContent = String(opts.text);
            if (opts.cls) e.className = opts.cls;
            if (opts.title) e.title = opts.title;
        }
        (children || []).forEach(c => { if (c) e.appendChild(c); });
        return e;
    }

    function badge(status) {
        return el('span', { text: status, cls: 'badge s-' + status });
    }

    function safeLink(detail) {
        if (typeof detail === 'string' && /^https?:\/\//.test(detail)) {
            const a = el('a', { text: 'details' });
            a.href = detail;
            a.rel = 'noopener noreferrer';
            a.target = '_blank';
            return a;
        }
        return detail ? el('span', { text: detail, cls: 'muted' }) : null;
    }

    function age(iso) {
        const t = Date.parse(iso);
        if (isNaN(t)) return '';
        const h = (Date.now() - t) / 3.6e6;
        if (h < 1) return Math.max(1, Math.round(h * 60)) + 'm ago';
        if (h < 48) return Math.round(h) + 'h ago';
        return Math.round(h / 24) + 'd ago';
    }

    function renderFrameworks(fws) {
        const body = document.querySelector('#fw-table tbody');
        body.textContent = '';
        fws.forEach(fw => {
            const bar = el('div', { cls: 'bar' });
            ['EVIDENCED', 'DECLARED', 'FAILING', 'INCOMPLETE'].forEach(s => {
                const n = fw.counts[s] || 0;
                if (n > 0 && fw.total > 0) {
                    const seg = el('span', { cls: 'b-' + s, title: n + ' ' + s.toLowerCase() });
                    seg.style.width = Math.max(1, (100 * n) / fw.total) + '%';
                    bar.appendChild(seg);
                }
            });
            // A button, for the keyboard; its click is the row's.
            const open = el('button', { text: fw.name + ' ' + fw.version });
            open.type = 'button';
            const name = el('td', null, [
                el('div', null, [open]),
                fw.derived_from ? el('div', { text: 'mappings from ' + fw.derived_from, cls: 'muted' }) : null,
            ]);
            const row = el('tr', { cls: 'fw-row', title: 'show every requirement' }, [
                name,
                el('td', { text: fw.granularity, cls: 'muted' }),
                el('td', null, [bar]),
                el('td', { text: fw.counts.EVIDENCED || 0, cls: 'num s-EVIDENCED' }),
                el('td', { text: fw.counts.DECLARED || 0, cls: 'num s-DECLARED' }),
                el('td', { text: fw.counts.FAILING || 0, cls: 'num s-FAILING' }),
                el('td', { text: fw.counts.INCOMPLETE || 0, cls: 'num s-INCOMPLETE' }),
                el('td', { text: fw.counts.UNMAPPED || 0, cls: 'num s-UNMAPPED' }),
                el('td', { text: fw.total, cls: 'num' }),
            ]);
            row.addEventListener('click', () => showFramework(fw.id));
            body.appendChild(row);
        });
    }

    function renderMatrix(controls, fws) {
        const head = document.querySelector('#matrix thead');
        const body = document.querySelector('#matrix tbody');
        head.textContent = '';
        body.textContent = '';
        head.appendChild(el('tr', null, [el('th', { text: 'Control' })].concat(
            fws.map(fw => el('th', { text: fw.id, cls: 'rot', title: fw.name + ' ' + fw.version })))));
        controls.forEach(c => {
            const cells = fws.map(fw => {
                const n = ((c.mappings || {})[fw.id] || []).length;
                return el('td', { text: n || '·', cls: 'cell' + (n ? '' : ' zero'), title: ((c.mappings || {})[fw.id] || []).join(', ') });
            });
            body.appendChild(el('tr', null, [el('td', { text: c.id, cls: 'mono', title: c.title })].concat(cells)));
        });
    }

    function renderControls(controls) {
        const body = document.querySelector('#ctl-table tbody');
        body.textContent = '';
        controls.forEach(c => {
            const ev = el('td');
            (c.evidence || []).forEach(e => {
                const line = el('span', { cls: 'ev' });
                line.appendChild(el('span', { text: e.kind + ' ', cls: 'muted' }));
                if (e.kind === 'attestation') {
                    // A signed human statement, not machine evidence: say so.
                    line.appendChild(el('span', { text: 'self-attested ', cls: 'badge s-STALE', title: 'A signed, expiring statement in compliance/attestations/, not an automated check' }));
                }
                line.appendChild(el('span', { text: e.ref + ' ' }));
                if (e.latest) {
                    line.appendChild(el('span', { text: e.latest.verdict.toUpperCase() + ' ', cls: e.latest.verdict === 'pass' ? 's-PASS' : 's-FAIL' }));
                    line.appendChild(el('span', { text: age(e.latest.observed_at) + ' ', cls: 'muted', title: e.latest.observed_at + (e.latest.commit ? ' @ ' + e.latest.commit : '') }));
                    const link = safeLink(e.latest.detail);
                    if (link) line.appendChild(link);
                } else {
                    line.appendChild(el('span', { text: 'no evidence', cls: 's-NOT_ASSESSED' }));
                }
                ev.appendChild(line);
            });
            body.appendChild(el('tr', null, [
                el('td', null, [el('div', { text: c.id, cls: 'mono' }), el('div', { text: c.title }), el('div', { text: c.statement, cls: 'muted' }), c.declared ? el('div', { text: 'Declared: ' + c.declared, cls: 's-DECLARED' }) : null]),
                el('td', null, [badge(c.status)]),
                ev,
                el('td', { text: c.rationale || '', cls: 'muted' }),
            ]));
        });
    }

    // The findings register (ADR-098): open findings come from evidence,
    // triage from compliance/findings/register.yaml.
    // Filters over the open findings: one value per dimension, or none.
    // "decision" narrows to findings waiting on a decision from Stevie.
    const FIND_DIMS = [
        ['severity', f => f.severity],
        ['host', f => f.host || '-'],
        ['class', f => (f.entry && f.entry.class) || '-'],
        ['step', f => String((f.entry && f.entry.step) || '-')],
        ['decision', f => (f.entry && f.entry.decision) ? 'pending' : 'none'],
    ];
    const findFilter = {};
    let lastReport = null;

    function findMatches(f, skip) {
        return FIND_DIMS.every(([dim, get]) => dim === skip || findFilter[dim] === undefined || get(f) === findFilter[dim]);
    }

    function renderFindFilters(open) {
        const box = document.getElementById('find-filters');
        box.textContent = '';
        FIND_DIMS.forEach(([dim, get]) => {
            // Counts reflect the other active filters, so every chip says
            // how many rows clicking it would leave.
            const counts = {};
            open.filter(f => findMatches(f, dim)).forEach(f => { const v = get(f); counts[v] = (counts[v] || 0) + 1; });
            const row = el('span', { cls: 'muted' }, [el('span', { text: dim + ':' })]);
            Object.keys(counts).sort().forEach(v => {
                const b = el('button', { text: v + ' ' + counts[v], cls: findFilter[dim] === v ? 'on' : '' });
                b.addEventListener('click', () => {
                    if (findFilter[dim] === v) delete findFilter[dim]; else findFilter[dim] = v;
                    renderFindings(lastReport);
                });
                row.appendChild(b);
            });
            box.appendChild(row);
        });
        if (Object.keys(findFilter).length) {
            const clear = el('button', { text: 'clear filters' });
            clear.addEventListener('click', () => { Object.keys(findFilter).forEach(k => delete findFilter[k]); renderFindings(lastReport); });
            box.appendChild(clear);
        }
    }

    function renderFindings(rep) {
        lastReport = rep;
        const body = document.querySelector('#find-table tbody');
        body.textContent = '';
        renderFindFilters(rep.open || []);
        (rep.open || []).filter(f => findMatches(f, null)).forEach(f => {
            const e = f.entry || {};
            let plan = e.plan || (f.severity === 'untriaged' ? 'add an entry to compliance/findings/register.yaml' : '');
            if (f.accepted) plan = (f.acceptance_expired ? 'ACCEPTANCE EXPIRED; ' : 'accepted until ' + e.accepted.until + '; ') + plan;
            const planCell = el('td', { text: plan, cls: 'muted' });
            if (e.decision) planCell.appendChild(el('div', { text: 'decision: ' + e.decision }));
            const due = f.due ? f.due.slice(0, 10) + (f.overdue ? ' overdue' : '') : '';
            const detail = el('td');
            const d = safeLink(f.detail);
            if (d) detail.appendChild(d);
            body.appendChild(el('tr', null, [
                el('td', null, [el('span', { text: f.severity, cls: 'badge sev-' + f.severity })]),
                el('td', { text: f.key, cls: 'mono', title: (f.controls || []).join(', ') }),
                el('td', { text: f.host || '' }),
                el('td', { text: e.step || '', cls: 'num' }),
                el('td', { text: e.lockout || '' }),
                el('td', { text: due, cls: f.overdue ? 's-FAIL' : 'muted' }),
                detail,
                planCell,
            ]));
        });
        const n = (rep.open || []).length;
        const shown = (rep.open || []).filter(f => findMatches(f, null)).length;
        const counts = ['untriaged', 'critical', 'high', 'medium', 'low']
            .filter(s => rep.counts && rep.counts[s]).map(s => rep.counts[s] + ' ' + s).join(', ');
        document.getElementById('findings-title').textContent =
            'Open findings: ' + n + (counts ? ' (' + counts + ')' : '') + (shown !== n ? ', ' + shown + ' shown' : '') +
            '. Zero claimable: ' + (rep.zero_claimable ? 'yes' : 'no' + (rep.zero_reason ? ' (' + rep.zero_reason + ')' : ''));
        const extra = document.getElementById('find-extra');
        extra.textContent = '';
        const list = (title, keys) => {
            if (!keys || !keys.length) return;
            extra.appendChild(el('p', { text: title, cls: 'cx-note' }));
            extra.appendChild(el('ul', { cls: 'cx-note' }, keys.map(k => el('li', { text: k, cls: 'mono' }))));
        };
        list('Resolved: remove from the register', rep.resolved);
        list('Never observed (NOT_ASSESSED, not a pass)', rep.unobserved);
        list('Stale (latest pass older than its freshness window)', rep.stale);
    }

    // Where each part of the page came from. A part served from the repo
    // files instead of The Well is named in the banner with the reason.
    const sources = {};

    function noteSource(part, src) {
        if (!src) return;
        const parts = [];
        if (src.evidence && src.evidence !== 'well') parts.push('evidence: ' + src.evidence);
        if (src.register && src.register !== 'well') parts.push('findings triage: ' + src.register);
        if (src.source && src.source !== 'well') parts.push('profiles: ' + src.source);
        sources[part] = parts.length ? { parts: parts, reason: src.reason || '' } : null;
        const all = Object.values(sources).filter(Boolean);
        const box = document.getElementById('cx-source');
        if (!all.length) { box.hidden = true; return; }
        const kinds = Array.from(new Set(all.flatMap(a => a.parts)));
        const reasons = Array.from(new Set(all.map(a => a.reason).filter(Boolean)));
        document.getElementById('cx-source-text').textContent =
            'Not from The Well: ' + kinds.join(', ') + '. Showing the repository files instead' +
            (reasons.length ? ' (' + reasons.join('; ') + ')' : '') +
            '. Changes made in The Well are not shown, and nothing can be changed until it is back.';
        box.hidden = false;
    }

    function renderProfiles(p) {
        noteSource('profiles', p);
        document.getElementById('profiles-title').textContent = 'Control profiles'; // it may say "unavailable"
        document.getElementById('profiles-source').textContent =
            p.source === 'well' ? 'Source: The Well.' : 'Source: repository files (' + p.source + ').';
        const byName = {};
        (p.profiles || []).forEach(x => { byName[x.name] = x; });
        const hosts = document.querySelector('#host-table tbody');
        hosts.textContent = '';
        (p.bindings || []).forEach(b => hosts.appendChild(el('tr', null, [
            el('td', { text: b.host, cls: 'mono' }),
            el('td', { text: b.profile, cls: 'mono' }),
            el('td', { text: b.mode }),
            el('td', { text: byName[b.profile] ? byName[b.profile].fixes.length : '?', cls: 'num' }),
        ])));
        const names = (p.profiles || []).map(x => x.name);
        const head = document.querySelector('#prof-table thead');
        head.textContent = '';
        head.appendChild(el('tr', null, [el('th', { text: 'Fix' }), el('th', { text: 'Risk' }), el('th', { text: 'Class' })]
            .concat(names.map(n => el('th', { text: n, cls: 'mono' })))));
        const body = document.querySelector('#prof-table tbody');
        body.textContent = '';
        (p.fixes || []).forEach(f => body.appendChild(el('tr', null, [
            el('td', { text: f.id, cls: 'mono', title: f.title + (f.note ? '\n' + f.note : '') }),
            el('td', { text: f.risk }),
            el('td', { text: f.class, cls: 'muted' }),
        ].concat(names.map(n => el('td', { text: byName[n].fixes.indexOf(f.id) >= 0 ? 'on' : '', cls: 's-PASS' }))))));
    }

    async function loadProfiles() {
        try {
            const res = await fetch('/api/v1/compliance/profiles');
            if (!res.ok) {
                document.getElementById('profiles-title').textContent = 'Control profiles: unavailable (' + res.status + ')';
                return;
            }
            renderProfiles(await res.json());
        } catch (_e) {
            document.getElementById('profiles-title').textContent = 'Control profiles: unreachable';
        }
    }

    async function loadFindings() {
        try {
            const res = await fetch('/api/v1/compliance/findings');
            if (!res.ok) {
                document.getElementById('findings-title').textContent = 'Open findings: unavailable (' + res.status + ')';
                return;
            }
            const rep = await res.json();
            noteSource('findings', rep.source);
            renderFindings(rep);
        } catch (_e) {
            document.getElementById('findings-title').textContent = 'Open findings: unreachable';
        }
    }

    let currentFramework = null;
    let currentFilter = null;

    function renderRequirements() {
        const body = document.querySelector('#req-table tbody');
        body.textContent = '';
        currentFramework.requirements
            .filter(r => !currentFilter || r.status === currentFilter)
            .forEach(r => body.appendChild(el('tr', null, [
                el('td', { text: r.id, cls: 'mono' }),
                el('td', { text: r.title || '', cls: 'muted' }),
                el('td', null, [badge(r.status)]),
                el('td', { text: (r.controls || []).concat(r.sources || []).join(', '), cls: 'mono' }),
            ])));
    }

    function renderFilters() {
        const box = document.getElementById('fw-filters');
        box.textContent = '';
        [null].concat(REQ_STATUSES).forEach(s => {
            const n = s ? (currentFramework.counts[s] || 0) : currentFramework.total;
            const b = el('button', { text: (s || 'ALL') + ' ' + n, cls: currentFilter === s ? 'on' : '' });
            b.addEventListener('click', () => { currentFilter = s; renderFilters(); renderRequirements(); });
            box.appendChild(b);
        });
    }

    let wantedFramework = null; // the last one asked for: an older answer comes too late

    async function showFramework(id) {
        wantedFramework = id;
        let fw, why;
        try {
            const res = await fetch('/api/v1/compliance/frameworks/' + encodeURIComponent(id));
            if (res.ok) fw = await res.json();
            else why = 'unavailable (' + res.status + ')';
        } catch (_e) {
            why = 'unreachable';
        }
        if (wantedFramework !== id) return;
        if (!fw) {
            // Not the framework shown before, under a click on this one.
            document.getElementById('fw-detail').style.display = 'none';
            document.getElementById('cx-status').textContent = id + ': ' + why;
            return;
        }
        currentFramework = fw;
        currentFilter = null;
        document.getElementById('fw-detail').style.display = 'block';
        document.getElementById('fw-csv').href = '/api/v1/compliance/frameworks/' + encodeURIComponent(id) + '?format=csv';
        document.getElementById('fw-detail-title').textContent =
            currentFramework.name + ' ' + currentFramework.version + ' (' + currentFramework.granularity + ')';
        renderFilters();
        renderRequirements();
        document.getElementById('fw-detail').scrollIntoView({ behavior: 'smooth' });
    }

    // The page stays behind one spinner until the summary, the findings and
    // the profiles have all answered, so no card shows ahead of the rest. A
    // part that fails still answers: it says so in its own title. The 60 s
    // refresh redraws in place and never brings the spinner back.
    let shown = false;

    function reveal() {
        if (shown) return;
        shown = true;
        document.querySelector('main.cx-page').classList.remove('cx-loading');
    }

    function waiting(text, failed) {
        if (shown) return;
        document.getElementById('cx-wait').classList.toggle('cx-failed', failed);
        document.getElementById('cx-wait-text').textContent = text;
    }

    async function load() {
        const status = document.getElementById('cx-status');
        waiting('Loading compliance data', false);
        let res;
        try {
            res = await fetch('/api/v1/compliance/summary');
        } catch (_e) {
            status.textContent = 'unreachable';
            waiting('Compliance data unreachable. Trying again each minute.', true);
            return;
        }
        if (!res.ok) {
            status.textContent = 'unavailable (' + res.status + ')';
            waiting('Compliance data unavailable (' + res.status + '). Trying again each minute.', true);
            return;
        }
        let s;
        try {
            s = await res.json();
        } catch (_e) {
            status.textContent = 'unreadable';
            waiting('Compliance data unreadable. Trying again each minute.', true);
            return;
        }
        const parts = [loadFindings(), loadProfiles()];
        try {
            noteSource('summary', s.source);
            renderFrameworks(s.frameworks || []);
            renderMatrix(s.controls || [], s.frameworks || []);
            renderControls(s.controls || []);
            await Promise.all(parts);
            status.textContent = s.evidence_available
                ? s.evidence_records + ' evidence records'
                : 'no evidence collected yet: every control NOT_ASSESSED';
        } finally {
            reveal();
        }
    }

    load();
    setInterval(load, 60000);
})();
