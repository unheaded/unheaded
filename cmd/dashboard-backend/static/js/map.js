// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
"use strict";
// /map: how far the Kingdom is. Every word and number comes from one record,
// /api/v1/map, which cmd/chronicle writes; text goes in as text, never as markup.
(() => {
const say = s => { document.getElementById("mp-say").textContent = s; };

function draw(R) {
const T = R.content, NS = "http://www.w3.org/2000/svg";
const $ = id => document.getElementById(id);
const D = s => Date.parse(s + "T00:00:00Z") / 864e5;               // day number
const iso = d => new Date(d * 864e5).toISOString().slice(0, 10);
const nice = n => n.toLocaleString("en-US");
const MON = "Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec".split(" ");
const STATE = {done: "Done", open: "Code merged, live step open", outage: "Outage"};
const TODAY = D(R.built.slice(0, 10));
const commitDays = Object.keys(R.days).sort(), FIRST = D(commitDays[0]), LAST = D(R.commit_date);

function el(name, attrs, parent, text) {
  const e = document.createElementNS(NS, name);
  for (const k in attrs) e.setAttribute(k, attrs[k]);
  if (text != null) e.textContent = text;
  parent.append(e);
  return e;
}
const txt = (s, x, y, o, p) => el("text", {x, y, "font-size": 12, fill: "var(--ink)", ...o}, p, s);
function node(tag, cls, text) { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; }

const tip = $("tip");
function hover(g, head, sub, body, focus = true) {
  if (focus) g.setAttribute("tabindex", 0);
  g.classList.add("hit"); g.setAttribute("role", "img");
  g.setAttribute("aria-label", [head, sub, body].filter(Boolean).join(". "));
  const show = (x, y) => {
    tip.replaceChildren(node("b", "", head), node("small", "", sub));
    if (body) tip.append(node("div", "", body));
    tip.style.display = "block";
    const r = tip.getBoundingClientRect();
    tip.style.left = Math.max(8, Math.min(x + 14, innerWidth - r.width - 8)) + "px";
    tip.style.top = (y + 16 + r.height > innerHeight ? y - r.height - 12 : y + 16) + "px";
  };
  g.onmousemove = e => show(e.clientX, e.clientY);
  g.onmouseleave = g.onblur = () => { tip.style.display = "none"; };
  g.onfocus = () => { const r = g.getBoundingClientRect(); show(r.left, r.bottom - 10); };
}
function row(id, cells) {
  const t = $(id); if (!t) return;
  const r = (t.tBodies[0] || t).insertRow();
  for (const c of cells) {
    const d = r.insertCell();
    if (c instanceof Node) d.append(c); else d.textContent = c ?? "";
    if (/^[\d,-]+$/.test(c)) d.className = "n";
  }
}
const pill = (on, s) => on ? node("span", "seq d", s) : s;

// ---- the timeline chart ----
(() => {
  const svg = $("map"); if (!svg) return;
  const wk0 = FIRST - ((FIRST + 3) % 7);                            // Monday
  const X0 = 150, end = Math.max(TODAY, LAST) + 9, PX = Math.max(3.58, 1216 / (end - wk0));
  const x = d => X0 + (d - wk0) * PX, X1 = x(end), W = Math.round(X1 + 18), RH = 23, now = x(TODAY);
  const grid = el("g", {}, svg);
  const line = (y, c = "var(--grid)", a = 0, b = W) => el("line", {x1: a, x2: b, y1: y, y2: y, stroke: c}, grid);
  const width = s => { const t = txt(s, 0, -50, {}, svg), w = t.getComputedTextLength(); t.remove(); return w; };
  const free = (rows, a, b, gap) => { let r = 0; while ((rows[r] || []).some(([p, q]) => a < q + gap && b > p - gap)) r++; (rows[r] ??= []).push([a, b]); return r; };
  let y = 46;
  txt("Age", 0, y + 16, {"font-weight": 600}, svg);
  T.ages.forEach(a => {
    const run = !a.to, xa = x(D(a.from)), w = x(run ? LAST : D(a.to)) - xa - 2, g = el("g", {}, svg);
    el("rect", {x: xa, y, width: Math.max(4, w), height: 24, rx: 3, fill: run ? "var(--wash)" : "var(--grid)"}, g);
    const s = a.short + (run ? ": in progress" + (R.progress ? ", " + R.progress + " (set by hand)" : "") : "");
    txt(s, xa + (w < 16 ? 1 : 6), y + 16, {"font-size": w < 16 ? 11 : 12}, g);
    hover(g, a.name, a.from + " to " + (a.to || "now"), run ? "In progress" : "Complete");
  });
  y += 42;
  for (const {name, items} of T.tracks) {
    line(y - 7); const rows = [];
    const put = items.map(m => { const X = x(D(m.date)), w = width(m.label), left = X + 12 + w > now - 4; return [m, X, left, free(rows, left ? X - 12 - w : X - 8, left ? X + 8 : X + 12 + w, 10), w]; });
    for (const [m, X, left, r, w] of put) {
      const Y = y + 11 + r * RH, g = el("g", {}, svg), done = m.state === "done";
      el("rect", {x: left ? X - 14 - w : X - 9, y: Y - 11, width: w + 26, height: 22, fill: "var(--card)"}, g);
      if (m.state === "outage") el("path", {d: `M${X} ${Y - 7}l7 7l-7 7l-7 -7Z`, fill: "var(--crit)"}, g);
      else el("circle", {cx: X, cy: Y, r: done ? 5 : 4.2, fill: done ? "var(--acc)" : "var(--card)", stroke: "var(--acc)", "stroke-width": done ? 0 : 2}, g);
      txt(m.label, left ? X - 12 : X + 10, Y + 4, {"text-anchor": left ? "end" : "start"}, g);
      hover(g, m.label, m.date + ", " + STATE[m.state], m.detail);
    }
    txt(name, 0, y + 15, {"font-weight": 600}, svg); y += rows.length * RH + 12;
  }
  { // plan series
    line(y - 7); const rows = [];
    for (const m of T.series) {
      const a = x(D(m.from)), b = Math.max(a + 6, x((m.to ? D(m.to) : LAST) + 1)), w = width(m.label), left = b + 10 + w > now - 4;
      const p = left ? a - 10 - w : a, q = left ? b : b + 10 + w, Y = y + 11 + free(rows, p, q, 12) * RH, g = el("g", {}, svg);
      el("rect", {x: p - 3, y: Y - 11, width: q - p + 6, height: 22, fill: "var(--card)"}, g);
      el("rect", {x: a + 1, y: Y - 5, width: b - a - 2, height: 10, rx: 4, fill: m.state === "done" ? "var(--acc)" : "var(--card)", stroke: "var(--acc)", "stroke-width": 2}, g);
      txt(m.label, left ? a - 7 : b + 7, Y + 4, {"text-anchor": left ? "end" : "start"}, g);
      hover(g, m.label, m.from + " to " + (m.to || "now") + ", " + STATE[m.state], m.detail);
    }
    txt("Plan series", 0, y + 15, {"font-weight": 600}, svg); y += rows.length * RH + 12;
  }
  // weekly bars, each on its own scale
  const week = d => wk0 + Math.floor((d - wk0) / 7) * 7, sum = (o, d, n) => { const w = week(d); o[w] = (o[w] || 0) + n; };
  const commits = {}, adrs = {};
  for (const d of commitDays) sum(commits, D(d), R.days[d]);
  for (const a of R.adrs) if (D(a.date) >= wk0) sum(adrs, D(a.date), 1);
  const bars = (label, data, base, H, word) => {
    const top = Math.max(...Object.values(data)), p10 = 10 ** Math.floor(Math.log10(top)), max = [1, 2, 4, 5, 8, 10].map(k => k * p10).find(v => v >= top * 1.04) || 10 * p10, bw = 7 * PX - 2;
    txt(label, 0, base - H - 7, {"font-weight": 600}, svg);
    for (const v of [max / 2, max]) { const Y = base - v / max * H; line(Y, "var(--grid)", X0, X1); txt(nice(v), X0 - 8, Y + 4, {"text-anchor": "end", fill: "var(--ink2)"}, svg); }
    for (let w = wk0; w <= LAST; w += 7) {
      const v = data[w] || 0, X = x(w), h = v / max * H, g = el("g", {}, svg);
      el("rect", {x: X, y: base - H, width: bw + 2, height: H, fill: "transparent"}, g);
      if (v) { const r = Math.min(4, h); el("path", {d: `M${X} ${base}V${base - h + r}q0 ${-r} ${r} ${-r}H${X + bw - r}q${r} 0 ${r} ${r}V${base}Z`, fill: "var(--acc)"}, g); }
      if (v === top) txt(nice(v), X + bw / 2, base - h - 5, {"text-anchor": "middle"}, g);
      hover(g, nice(v) + " " + word, "Week of " + iso(w));
    }
    line(base, "var(--axis)", X0, X1);
  };
  line(y - 7);
  const y1 = y + 132, y2 = y1 + 100;
  bars("Activity: commits", commits, y1, 110, "commits");
  bars("Activity: ADRs", adrs, y2, 56, "ADRs written");
  for (let w = wk0; w <= LAST; w += 7) row("wk", [iso(w), nice(commits[w] || 0), nice(adrs[w] || 0)]);
  const s = new Date(FIRST * 864e5);
  for (let i = 1; ; i++) {
    const t = Date.UTC(s.getUTCFullYear(), s.getUTCMonth() + i, 1), d = t / 864e5; if (d >= end) break;
    const m = new Date(t).getUTCMonth(), X = x(d);
    el("line", {x1: X, x2: X, y1: 40, y2, stroke: "var(--grid)"}, grid);
    if (X < X1 - 24) for (const Y of [32, y2 + 17]) txt(MON[m] + (m ? "" : " " + new Date(t).getUTCFullYear()), X + 3, Y, {fill: "var(--ink2)"}, svg);
  }
  el("line", {x1: now, x2: now, y1: 22, y2, stroke: "var(--ink2)", "stroke-width": 1.5, "stroke-dasharray": "6 4"}, grid);
  txt("Built " + iso(TODAY), X1 + 8, 14, {"text-anchor": "end"}, svg);
  svg.setAttribute("width", W); svg.setAttribute("height", y2 + 26); svg.setAttribute("viewBox", `0 0 ${W} ${y2 + 26}`);
})();

// ---- ADRs ----
(() => {
  const G = {force: ["f", "In force"], proposed: ["p", "Proposed"], planned: ["n", "Planned or in progress"], someday: ["l", "Someday: deferred, research, idea"], retired: ["r", "Retired"], unknown: ["l", "Status not understood"]};
  const by = {}; for (const a of R.adrs) (by[a.class] ??= []).push(a);
  for (const k in G) if (by[k]) { const s = node("span"); s.append(node("span", "c " + G[k][0], by[k].length), G[k][1]); $("akey").append(s); $("as").append(new Option(G[k][1], k)); }
  const months = {}; for (const a of R.adrs) (months[a.date.slice(0, 7)] ??= []).push(a);
  for (const m of Object.keys(months).sort()) {
    const L = months[m].sort((a, b) => a.date < b.date ? -1 : a.date > b.date ? 1 : parseInt(a.num) - parseInt(b.num));
    const r = node("div", "mo"), c = node("div", "cells"); r.title = m;
    for (const a of L) { const e = node("span", "c " + G[a.class][0], a.num); hover(e, "ADR-" + a.num + ": " + a.title, a.date + ", " + G[a.class][1], a.status); c.append(e); }
    r.append(node("b", "", MON[+m.slice(5) - 1]), c, node("i", "", L.length)); $("amo").append(r);
  }
  const fill = () => {
    const q = $("aq").value.toLowerCase(), k = $("as").value; $("at").tBodies[0].replaceChildren();
    for (const a of R.adrs) if ((!k || a.class === k) && (a.num + " " + a.title + " " + (a.status || "")).toLowerCase().includes(q)) row("at", [a.num, a.title, a.status || G[a.class][1], a.date]);
  };
  $("aq").oninput = $("as").onchange = fill; fill();
})();

// ---- tables ----
(() => {
  for (const l of T.let_go) row("gone", [l.when, l.what, l.why]);
  if ($("quiet")) $("quiet").textContent = R.quiet.map(q => q.from.slice(5) + " to " + q.to.slice(5)).join(", ");
  for (const m of R.mirror) row("mir", [m.subject, m.declared, m.found]);
  T.queue.forEach((q, i) => row("q10", [i + 1, q.name, q.does, pill(q.closed, q.closed ? "Closed" : q.note || "Open")]));
  for (const u of T.upc) row("upc", [u.step, pill(u.done, u.note), u.when]);
  for (const n of R.left || []) row("left", [n]);
  T.tracks.flatMap(t => t.items.map(m => [m.date, t.name, m.label, STATE[m.state], m.detail])).concat(T.series.map(m => [m.from, "Plan series", m.label, STATE[m.state], m.detail])).sort((a, b) => a[0] < b[0] ? -1 : 1).forEach(r => row("all", r));
  // private from here: absent from the public record, and so from the page
  for (const p of R.plan_counts || []) { const s = node("span", "", nice(p.done) + " of " + nice(p.all)), m = node("span", "m"), i = node("i"); i.style.width = (p.all ? p.done / p.all * 100 : 0) + "%"; m.append(i); s.append(m); row("plans", [p.name, s, p.open]); }
  for (const s of T.sittings || []) row("sit", [s.phase - 8, s.name, s.length]);
  for (const id of R.open_asks || []) { const a = (T.asks || []).find(a => a.id === id) || {question: "New in S-ROLL-CALL, not described here yet"}; row("ask", [id, a.question, a.recommend]); }
  (T.order || []).forEach((o, i) => row("ord", [i + 1, o.do, o.why, o.by]));
  for (const g of T.gaps || []) row("gap", [g.gap, g.do, g.effort]);
  for (const s of T.seats || []) row("seats", [s.seat, s.word]);
  for (const b of T.built || []) row("built", [b.num, b.what]);
  for (const b of R.branches || []) row("br", [b.name, nice(b.behind), b.moved]);
  for (const h of R.high || []) row("high", [h.host, h.text + (h.stale ? " (its check passes, see the Mirror)" : "")]);
  for (const k of ["critical", "high", "medium", "low"]) { const c = (R.findings || {})[k]; if (c) row("sev", [k[0].toUpperCase() + k.slice(1), nice(c.open), nice(c.accepted), nice(c.resolved)]); }
  (T.dates || []).map(d => [d.date, d.what]).concat((R.expiry || []).map(e => [e.date, e.n + (e.n === 1 ? " risk acceptance ends" : " risk acceptances end")])).filter(d => D(d[0]) >= TODAY - 7).sort((a, b) => a[0] < b[0] ? -1 : 1).forEach(d => row("dates", d));
  for (const n of T.notes || []) if ($("n-" + n.id)) $("n-" + n.id).textContent = n.text;
  for (const p of R.problems || []) $("prob").append(node("li", "", p));
  $("prob-box").hidden = !(R.problems || []).length;
})();

// ---- findings trend ----
(() => {
  const f = $("fnd"), H = R.trend; if (!f || !H || H.length < 2) return;
  const a = D(H[0].date), b = LAST, top = Math.max(...H.flatMap(r => [r.open, r.accepted])), max = Math.ceil(top / 50) * 50;
  const fx = d => 34 + (d - a) / (b - a) * 376, fy = v => 124 - v / max * 112;
  for (let v = 0; v <= max; v += 50) { el("line", {x1: 34, x2: 410, y1: fy(v), y2: fy(v), stroke: v ? "var(--grid)" : "var(--axis)"}, f); txt(v, 28, fy(v) + 4, {"text-anchor": "end", fill: "var(--ink2)", "font-size": 11}, f); }
  const s = new Date(a * 864e5);
  for (let i = 0; ; i++) { const t = Date.UTC(s.getUTCFullYear(), s.getUTCMonth() + i, 1); if (t / 864e5 > b - 8) break; if (t / 864e5 >= a) txt(MON[new Date(t).getUTCMonth()], fx(t / 864e5), 142, {fill: "var(--ink2)", "font-size": 11}, f); }
  const e = H.at(-1);
  for (const [k, c] of [["open", "var(--acc)"], ["accepted", "var(--s2)"]]) {
    el("path", {d: H.map((r, i) => i ? `H${fx(D(r.date))}V${fy(r[k])}` : `M${fx(D(r.date))} ${fy(r[k])}`).join("") + `H${fx(b)}`, fill: "none", stroke: c, "stroke-width": 2, "stroke-linejoin": "round"}, f);
    el("circle", {cx: fx(b), cy: fy(e[k]), r: 4, fill: c}, f);
  }
  H.forEach((r, i) => { const g = el("g", {}, f), X = fx(D(r.date)), n = H[i + 1] ? fx(D(H[i + 1].date)) : 420; el("rect", {x: X, y: 12, width: Math.max(3, n - X), height: 112, fill: "transparent"}, g); hover(g, r.open + " open, " + r.accepted + " accepted", "From " + r.date, "", false); });
  f.setAttribute("aria-label", `Open findings went from ${H[0].open} to ${e.open}. Accepted went from ${H[0].accepted} to ${e.accepted}.`);
  $("f-open").textContent = e.open; $("f-acc").textContent = e.accepted;
})();

// ---- the Round Table ----
(() => {
  const S = $("rt"), seats = T.seats || []; if (!S || !seats.length) return;
  const t = (s, x, y, o, p = S) => txt(s, x, y, {"text-anchor": "middle", ...o}, p);
  el("circle", {cx: 260, cy: 260, r: 168, fill: "var(--wash)", stroke: "var(--axis)", "stroke-width": 2}, S); el("circle", {cx: 260, cy: 260, r: 154, fill: "none", stroke: "var(--axis)"}, S);
  seats.forEach((q, i) => {
    const a = -Math.PI / 2 + i * 2 * Math.PI / seats.length, c = Math.cos(a), d = Math.sin(a);
    el("line", {x1: 260 + c * 150, y1: 260 + d * 150, x2: 260 + c * 62, y2: 260 + d * 62, stroke: "var(--axis)", "stroke-dasharray": "2 5"}, S);
    const g = el("g", {}, S); el("circle", {cx: 260 + c * 168, cy: 260 + d * 168, r: 11, fill: "var(--acc)", stroke: "var(--card)", "stroke-width": 2}, g);
    t(q.seat, 260 + c * 190, 264 + d * 196, {"text-anchor": Math.abs(c) < .1 ? "middle" : c > 0 ? "start" : "end", "font-size": 15}, g); hover(g, q.seat, "speaks", q.word);
  });
  for (const [d, o] of [["M260 200L296 236L260 322Z", .95], ["M260 200L224 236L260 322Z", .7], ["M224 236H296L260 322Z", .35], ["M260 200L278 236H242Z", .45]]) el("path", {d, fill: "var(--acc)", "fill-opacity": o, stroke: "var(--card)", "stroke-width": 1.5, "stroke-linejoin": "round"}, S);
  t("1.0", 260, 346, {"font-size": 18, "font-weight": 650}); t(`${R.closed} of ${T.queue.length} plans closed`, 260, 364, {fill: "var(--ink2)", "font-size": 14});
})();

// ---- the numbers at the top, and what is under way ----
(() => {
  const set = (id, s) => { $(id).textContent = s; }, ev = R.evidence, day = s => s.slice(0, 10), open = R.register.filter(f => f.state === "open").length;
  const step = p => nice(p.done) + " of " + nice(p.all), full = p => p.done === p.all;
  const bar = p => { const m = node("span", "m"), i = node("i"); i.style.width = p.done / p.all * 100 + "%"; m.append(i); return m; };
  set("mp-from", "develop at " + R.commit.slice(0, 9) + ", " + R.commit_date + ". Record written " + R.built.replace("T", " ").replace("Z", " UTC") + ".");
  set("s-plans", R.closed + " of " + T.queue.length);
  set("s-sat", (R.sittings_done || 0) + " of " + (T.sittings || []).length);
  set("s-asks", (R.open_asks || []).length);
  set("s-adrs", R.adrs.length);
  set("s-find", nice(R.register.length)); set("s-find2", nice(open) + " open, " + nice(R.register.length - open) + " accepted");
  set("s-ev", ev ? nice(ev.counts.pass || 0) + " of " + nice(Object.values(ev.counts).reduce((a, b) => a + b, 0)) : "Not read");
  set("s-ev2", ev ? "newest seen " + ev.at.slice(0, 16).replace("T", " ") + " UTC" : "no evidence file");
  set("s-push", R.unpushed < 0 ? "Not read" : nice(R.unpushed));
  set("notread", (R.not_read || []).join("; "));
  $("mir-none").hidden = R.mirror.length > 0;

  for (const p of R.all_plans.filter(p => !full(p))) {
    const d = node("details", "plan"), s = node("summary");
    s.append(node("b", "", p.name), node("span", "", step(p)), bar(p), node("small", "", p.changed)); d.append(s);
    if ((p.phases || []).length) {
      const t = node("table"); for (const f of p.phases) { const r = t.insertRow(); r.insertCell().textContent = f.n; r.insertCell().textContent = f.name; r.insertCell().textContent = step(f); r.insertCell().append(pill(full(f), full(f) ? "Done" : f.done ? "Begun" : "Not begun")); }
      d.append(t);
    } else d.append(node("p", "sub", "This plan has no numbered phases with steps."));
    $("open-plans").append(d);
  }
  const closed = R.all_plans.filter(full); set("n-closed", closed.length);
  for (const p of closed) row("closed-plans", [p.name, step(p), p.changed]);
  set("n-merges", R.merges.length);
  for (const m of R.merges) row("merges", [m.date, m.subject + " (" + m.hash + ")"]);
  for (const b of R.unmerged) row("unmerged", [b.name, nice(b.ahead), b.moved]);
  for (const m of R.milestones) row("tg", [m.phase, m.name, m.status]);

  const fill = () => {
    const q = $("fq").value.toLowerCase(), v = $("fs").value, t = $("ft").value; $("reg").tBodies[0].replaceChildren();
    const L = R.register.filter(f => (!v || f.severity === v) && (!t || f.state === t) && (f.key + " " + f.title).toLowerCase().includes(q));
    for (const f of L) row("reg", [f.severity, f.state + (f.until ? " to " + f.until : ""), f.title || "No title in the register", f.key]);
    set("fn", nice(L.length) + " shown");
  };
  $("fq").oninput = $("fs").onchange = $("ft").onchange = fill; fill();
  set("ev-note", ev ? "The last result of each check, from the compliance evidence. A check that is no longer run keeps its last result: read the day." : "The evidence was not read.");
  for (const e of ev ? ev.not_passing : []) row("evid", [e.key, day(e.at), e.detail]);
  const hours = (Date.now() - Date.parse(R.built)) / 36e5;
  if (hours > 3) { set("old", "This record is " + Math.floor(hours) + " hours old. Its timer is unheaded-map.timer; look there before trusting a number."); $("old").hidden = false; }
})();

// ---- the Kingdom map, drawn from the record and walked by date ----
(()=>{const M=$("km"),CH=R.content;if(!M)return;let sd=7;const rnd=()=>(sd=(sd*16807)%2147483647)/2147483647,E=(n,a,p=M,t)=>el(n,a,p,t);
const IK={stroke:"var(--ik)","stroke-width":1.4,"stroke-linejoin":"round","stroke-linecap":"round"},P=(d,p,o={})=>E("path",{d,fill:"var(--land)",...IK,...o},p);
const rough=(pts,k,n=4)=>{for(let q=0;q<n;q++){const o=[];pts.forEach((a,i)=>{const b=pts[(i+1)%pts.length],L=Math.hypot(b[0]-a[0],b[1]-a[1]),r=(rnd()-.5)*L*k;o.push(a,[(a[0]+b[0])/2-(b[1]-a[1])/L*r,(a[1]+b[1])/2+(b[0]-a[0])/L*r])});pts=o}return pts},poly=p=>"M"+p.map(q=>q.map(v=>v.toFixed(1)).join(" ")).join("L")+"Z";
const inside=(p,x,y)=>{let c=false;for(let i=0,j=p.length-1;i<p.length;j=i++)if(p[i][1]>y!=p[j][1]>y&&x<(p[j][0]-p[i][0])*(y-p[i][1])/(p[j][1]-p[i][1])+p[i][0])c=!c;return c};
const cr=pts=>{let d=`M${pts[0]}`;for(let i=0;i<pts.length-1;i++){const a=pts[i-1]||pts[i],b=pts[i],c=pts[i+1],e=pts[i+2]||c;d+=`C${b[0]+(c[0]-a[0])/6} ${b[1]+(c[1]-a[1])/6} ${c[0]-(e[0]-b[0])/6} ${c[1]-(e[1]-b[1])/6} ${c[0]} ${c[1]}`}return d};
const df=E("defs",{});df.innerHTML='<filter id="pap" x="0" y="0" width="1" height="1"><feTurbulence type="fractalNoise" baseFrequency=".012 .018" numOctaves="4" seed="4"/><feColorMatrix values="0 0 0 0 .35  0 0 0 0 .24  0 0 0 0 .1  .5 .3 0 0 -.27"/></filter><filter id="mist" x="-.5" y="-.5" width="2" height="2"><feGaussianBlur stdDeviation="13"/></filter><path id="mo" d="M62 660Q150 790 330 806"/>';
E("rect",{width:1400,height:900,fill:"var(--sea)"});
const west=rough([[95,500],[105,400],[90,310],[160,215],[250,150],[370,130],[480,95],[620,75],[745,95],[795,175],[775,270],[735,335],[765,385],[715,430],[775,470],[800,560],[770,660],[660,735],[520,745],[400,765],[290,738],[215,672],[135,612]],.2),
 east=rough([[970,395],[985,305],[1070,240],[1180,215],[1295,255],[1335,360],[1305,460],[1215,530],[1105,535],[1010,485]],.2),l1=rough([[795,290],[822,262],[878,262],[908,288],[900,322],[850,332],[803,322]],.2,3),l2=rough([[905,142],[945,100],[1025,100],[1066,140],[1040,178],[930,178]],.2,3),unk=rough([[930,705],[1010,652],[1130,662],[1240,640],[1345,700],[1360,800],[1250,852],[1100,846],[980,822]],.2);
for(let i=0;i<150;i++){const X=rnd()*1390,Y=rnd()*890;if([west,east,l1,l2,unk].some(p=>[[0,0],[-34,0],[34,0],[0,30],[0,-30]].some(([a,b])=>inside(p,X+a,Y+b))))continue;E("path",{d:`M${X} ${Y}q5 -5 10 0q5 -5 10 0`,fill:"none",stroke:"var(--sea2)","stroke-width":1.5})}
for(const p of [west,east,l1,l2]){const d=poly(p);for(const [w,o] of [[44,.25],[28,.4],[14,.7]])E("path",{d,fill:"none",stroke:"var(--sea2)","stroke-width":w,opacity:o,"stroke-linejoin":"round"});E("path",{d,fill:"var(--land)",stroke:"var(--ik)","stroke-width":2,"stroke-linejoin":"round"})}
E("path",{d:poly(unk),fill:"var(--land)","fill-opacity":.28,stroke:"var(--ik2)","stroke-width":1.6,"stroke-dasharray":"6 6"});
E("rect",{width:1400,height:900,filter:"url(#pap)","pointer-events":"none",opacity:.5});
const T=(t,x,y,z,o={},p=M)=>E("text",{x,y,"font-size":z,"text-anchor":"middle",fill:"var(--ik)",...o},p,t);
const halo={stroke:"var(--land)","stroke-width":4,"paint-order":"stroke","stroke-linejoin":"round"};
// p = [x, y, name, sub, date, state, icon, words]
const pick=road=>CH.places.filter(p=>p.road===road).map(p=>[p.x,p.y,p.name,p.sub,p.date,p.state==="done"?"d":"o",p.icon,p.say]);
const RD=pick(true),XT=pick(false),FU=CH.ahead.map(a=>[a.x,a.y,a.plan,CH.queue[a.plan-1].name,CH.queue[a.plan-1].does,CH.queue[a.plan-1].closed]);
// overlay bridge
const br=E("g",{});for(let i=0;i<=22;i++){const t=i/22,X=778+t*212,Y=476-t*74-Math.sin(t*Math.PI)*16;if(i%2==0)P(`M${X} ${Y+4}V${Y+20}`,br,{stroke:"var(--ik2)"});P(`M${X} ${Y-5}V${Y+5}`,br)}
for(const o of [-5,5])P(cr([0,.25,.5,.75,1].map(t=>[778+t*212,476-t*74-Math.sin(t*Math.PI)*16+o])),br,{fill:"none","stroke-width":2});
T("The Overlay",884,466,14,{"font-weight":700,transform:"rotate(-19 884 466)"},br);T("WireGuard and BGP",890,483,12,{fill:"var(--ik2)",transform:"rotate(-19 890 483)"},br);
br.setAttribute("data-d",D("2026-03-05"));
// trees, clear of places and roads
const busy=[...RD,...XT].map(p=>[p[0],p[1]]),spots=[];
for(let i=0;i<2600&&spots.length<150;i++){const X=90+rnd()*1240,Y=100+rnd()*650;if(![west,east].some(p=>inside(p,X,Y)&&inside(p,X-16,Y+5)&&inside(p,X+16,Y+5)&&inside(p,X,Y-20)))continue;if(busy.some(([a,b])=>Math.abs(a-X)<78&&Y>b-46&&Y<b+50)||FU.some(q=>Math.hypot(q[0]-X,q[1]-Y)<30)||spots.some(([a,b])=>Math.hypot(a-X,b-Y)<17)||(X>470&&X<790&&Y<215))continue;spots.push([X,Y])}
spots.sort((a,b)=>a[1]-b[1]).forEach(([X,Y])=>{const h=10+rnd()*6;rnd()<.6?P(`M${X} ${Y}V${Y-4}M${X-5} ${Y-4}L${X} ${Y-h-4}L${X+5} ${Y-4}Z`,M,{fill:"var(--tree)","stroke-width":1}):P(`M${X} ${Y}V${Y-5}M${X} ${Y-5}a5 5 0 1 1 .1 0Z`,M,{fill:"var(--tree)","stroke-width":1})});
// mountains
const mt=(X,Y,h,w,p=M)=>{P(`M${X-w} ${Y}L${X-w*.35} ${Y-h*.62}L${X} ${Y-h}L${X+w*.4} ${Y-h*.55}L${X+w} ${Y}Z`,p,{fill:"var(--peak)"});for(let i=1;i<5;i++)P(`M${X+w*.12*i} ${Y-h*(1-.2*i)}l${-w*.1} ${h*.17}`,p,{fill:"none","stroke-width":1})};
[[500,140,34,28],[610,120,40,32],[655,150,58,40],[735,150,42,30],[505,176,30,26],[745,190,34,26],[690,195,74,46]].forEach(m=>mt(...m));
// roads
const rp=E("path",{d:cr(RD.map(p=>[p[0],p[1]+4])),fill:"none",stroke:"var(--road)","stroke-width":3,"stroke-linecap":"round"}),LN=rp.getTotalLength(),stop=[0];
{let j=1;for(let l=0;l<=LN&&j<RD.length;l+=2){const q=rp.getPointAtLength(l);if(Math.hypot(q.x-RD[j][0],q.y-RD[j][1]-4)<4){stop[j]=l;j++}}while(stop.length<RD.length)stop.push(LN)}
rp.setAttribute("stroke-dasharray","9 6");df.innerHTML+='<mask id="rm" maskUnits="userSpaceOnUse" x="0" y="0" width="1400" height="900"><path id="rmp" fill="none" stroke="#fff" stroke-width="12"/></mask>';const rm=M.querySelector("#rmp");rm.setAttribute("d",rp.getAttribute("d"));rm.setAttribute("stroke-dasharray",LN+" "+LN);rp.setAttribute("mask","url(#rm)");
const fut=E("g",{"data-d":D(RD.at(-1)[4]),class:"pl"});P(cr([[RD.at(-1)[0],RD.at(-1)[1]+10],...FU.slice(0,2),[850,560],[950,500],...FU.slice(2,4),[1090,590],...FU.slice(4)].map(q=>[q[0],q[1]])),fut,{fill:"none",stroke:"var(--ik2)","stroke-width":3,"stroke-dasharray":"1 8"});
// icons, drawn around 0,0 at ground level
const tw=(x,w,h,g,roof)=>{P(`M${x-w} 0V${-h}H${x+w}V0Z`,g);roof?P(`M${x-w-3} ${-h}L${x} ${-h-w*2-3}L${x+w+3} ${-h}Z`,g,{fill:"var(--roof)"}):P(`M${x-w-2} ${-h}v-6h4v3h${w-3}v-3h4v3h${w-3}v-3h3v6Z`,g)};
const IC={ship:g=>{P("M-20 -6H20L13 4H-13Z",g,{fill:"var(--land2)"});P("M0 -6V-36M0 -34Q17 -24 3 -10M0 -32Q-15 -22 -3 -10",g,{fill:"var(--fog)"})},
grove:g=>{for(const [x,y,r] of [[-15,-14,10],[15,-14,10],[0,-22,13]]){P(`M${x} 0V${y}`,g);E("circle",{cx:x,cy:y,r,fill:"var(--tree)",...IK},g)}for(const [x,y] of [[-24,-30],[22,-32],[0,-42],[-6,-6],[9,-5]])E("circle",{cx:x,cy:y,r:2.4,fill:"var(--gold)"},g)},
spiral:g=>{P("M-22 0L-17 -34Q0 -44 17 -34L22 0Z",g,{fill:"var(--peak)"});let d="M0 -19";for(let a=0;a<15;a+=.4)d+=`L${(Math.cos(a)*a*.8).toFixed(1)} ${(-19+Math.sin(a)*a*.8).toFixed(1)}`;P(d,g,{fill:"none",stroke:"var(--road)","stroke-width":1.8})},
pagoda:g=>{[0,1,2].forEach(i=>{const w=18-i*5,y=-i*14;P(`M${-w+4} ${y}V${y-8}H${w-4}V${y}Z`,g);P(`M${-w-4} ${y-8}Q${-w+4} ${y-9} ${-w+7} ${y-14}H${w-7}Q${w-4} ${y-9} ${w+4} ${y-8}Z`,g,{fill:"var(--roof)"})})},
gate:g=>{tw(-15,6,26,g,1);tw(15,6,26,g,1);P("M-9 0V-18H9V0Z",g,{fill:"var(--road)"});P("M-6 0V-9Q0 -17 6 -9V0Z",g,{fill:"var(--ik)"})},
cabin:g=>{P("M-14 0V-13H14V0Z",g);P("M-18 -13L0 -27L18 -13Z",g,{fill:"var(--roof)"});P("M-9 -8l4 3l-4 3M-2 -2h7",g,{fill:"none"})},
portal:g=>{P("M-19 0V-33H19V0H11V-15Q0 -29 -11 -15V0Z",g,{fill:"var(--road)"});P("M-23 -33H23V-39H-23Z",g)},
harbor:g=>{P("M-30 3H30M-24 3V10M-8 3V10M8 3V10M24 3V10",g,{fill:"none","stroke-width":2.4});for(const x of [-17,14]){P(`M${x-12} -4H${x+12}L${x+8} 3H${x-8}Z`,g,{fill:"var(--land2)"});P(`M${x} -4V-27M${x-6} -20H${x+6}`,g)}},
well:g=>{P("M-16 0V-14H16V0Q0 7 -16 0Z",g,{fill:"var(--peak)"});E("ellipse",{cx:0,cy:-14,rx:16,ry:5,fill:"var(--sea2)",...IK},g);P("M-13 -14V-33M13 -14V-33",g);P("M-20 -32L0 -45L20 -32Z",g,{fill:"var(--roof)"});P("M0 -32V-18",g)},
castle:g=>{tw(-32,8,34,g,1);tw(32,8,34,g,1);P("M-26 0V-24H26V0Z",g);tw(-13,7,46,g);tw(13,7,46,g);tw(0,8,60,g,1);P("M-7 0V-11Q0 -20 7 -11V0Z",g,{fill:"var(--ik)"})},
shield:g=>{tw(-22,7,28,g);tw(22,7,28,g);P("M-14 -38H14V-20Q12 -5 0 1Q-12 -5 -14 -20Z",g,{fill:"var(--gold)"});P("M0 -38V0M-14 -24H14",g,{fill:"none"})},
crystal:g=>{P("M-28 2Q-26 -30 0 -34Q26 -30 28 2Z",g,{fill:"var(--ik)"});for(const [x,h,w] of [[-12,20,5],[0,30,6],[12,18,5]])P(`M${x-w} 0V${-h+6}L${x} ${-h}L${x+w} ${-h+6}V0Z`,g,{fill:"var(--sea2)"})},
camp:g=>{P("M-21 0L-7 -25L8 0ZM-7 -25L-9 0",g,{fill:"var(--land2)"});P("M12 0L17 -10L22 0ZM17 -10V-14",g,{fill:"var(--road)"});P("M0 -30L6 -40A8.500 8.500 0 1 0 -6 -40Z",g,{fill:"var(--road)"});E("circle",{cx:0,cy:-45,r:3,fill:"var(--land)"},g)},
keep:g=>{tw(-22,8,30,g);tw(22,8,30,g);tw(0,15,42,g);P("M-5 0V-9Q0 -16 5 -9V0Z",g,{fill:"var(--ik)"})},
tower:g=>{tw(0,8,44,g,1);E("circle",{cx:0,cy:-34,r:3.500,fill:"var(--gold)",...IK},g);P("M-26 0H-10M10 0H26M-22 -4V2M-16 -4V2M16 -4V2M22 -4V2",g,{fill:"none"})},
hamlet:g=>[-24,0,24].forEach(x=>{P(`M${x-9} 0V-11H${x+9}V0Z`,g,{"stroke-dasharray":"3 2"});P(`M${x-12} -11L${x} -21L${x+12} -11Z`,g,{"stroke-dasharray":"3 2"})}),
books:g=>{tw(0,13,40,g,1);[-30,-20,-10].forEach(y=>P(`M-8 ${y}h16M-5 ${y}v-6M0 ${y}v-6M5 ${y}v-6`,g,{fill:"none"}))},
cave:g=>{P("M-28 0Q-24 -32 0 -36Q25 -31 28 0Z",g,{fill:"var(--peak)"});P("M-14 0Q-12 -22 0 -23Q12 -22 14 0Z",g,{fill:"var(--ik)"});P("M-6 -17H6L-6 -3H6Z",g,{fill:"var(--gold)",stroke:"var(--gold)"})},
chasm:g=>{P("M-34 -10L-20 -17L-8 -11L6 -19L20 -12L34 -16L22 -3L8 -7L-4 1L-18 -4Z",g,{fill:"var(--ik)"});for(const x of [-14,2,16])P(`M${x} -20q-4 -5 0 -10t0 -10`,g,{fill:"none",stroke:"var(--ik2)"})},
light:g=>{P("M-7 0L-4 -30H4L7 0Z",g);P("M-6 -11H6M-5 -20H5",g,{fill:"none",stroke:"var(--road)","stroke-width":4});P("M-6 -30V-39H6V-30ZM-8 -39L0 -47L8 -39Z",g,{fill:"var(--ik2)"})},
lich:g=>{P("M-9 0L-6 -40L-12 -48L-4 -46L0 -58L4 -46L12 -48L6 -40L9 0Z",g,{fill:"var(--ik)"});for(const x of [-2.500,2.500])E("circle",{cx:x,cy:-34,r:1.8,fill:"var(--road)"},g)}};
const flag=(g,x,y,k)=>P(`M${x} ${y}v-17l13 4l-13 5`,g,{fill:k=="d"?"var(--gold)":"var(--land)"}),FX={castle:[38,-54],keep:[28,-34],ship:[0,-34],harbor:[31,2],camp:[25,-2],hamlet:[38,0],lich:[14,0],chasm:[36,-14]};
const nodes=[];for(const p of [...XT,...RD].sort((a,b)=>a[1]-b[1])){const g=E("g",{transform:`translate(${p[0]} ${p[1]})`}),G=E("g",{},g);IC[p[6]](G);const x=FX[p[6]]||[22,-16];flag(G,x[0],x[1],p[5]);const h=p[6]=="light"||p[6]=="lich"?{}:halo;
 T(p[2],0,17,15,{"font-weight":700,...h},g);T(p[3],0,31,12,{fill:"var(--ik2)",...h},g);hover(g,p[2]+", "+p[3],p[4]+", "+(p[5]=="d"?"stands":"work still open"),p[7]);g.classList.add("pl");g.setAttribute("data-d",D(p[4]));nodes.push(g)}
for(const q of FU){const g=E("g",{},fut);E("circle",{cx:q[0],cy:q[1],r:11,fill:"var(--land)",...IK,"stroke-dasharray":"3 2"},g);T(q[2],q[0],q[1]+4.500,13,{"font-weight":700},g);hover(g,q[3],"Plan "+q[2]+" of "+CH.queue.length+(q[5]?", closed":", not done"),q[4])}
// the ten citadels and unknown lands
for(let i=0;i<10;i++){const X=1172+(i%5)*32+(i>4?14:0),Y=i>4?812:792;P(`M${X-7} ${Y}v-12h3v3h2v-3h4v3h2v-3h3v12Z`,fut,{"stroke-dasharray":"2 2",stroke:"var(--ik2)"})}
T("The Ten Citadels, 1.0",1236,831,14,{"font-weight":700},fut);T("Uncharted: Age 4 and Age 5",1072,808,14,{"font-style":"italic",fill:"var(--ik2)"},fut);
// Linux peak in mist
E("ellipse",{cx:694,cy:136,rx:52,ry:20,fill:"var(--fog)",filter:"url(#mist)",opacity:.95});{const g=E("g",{});T("Peak of Unheaded Linux",690,214,14,{"font-weight":700,"font-style":"italic",...halo},g);T("not climbed yet",690,228,12,{fill:"var(--ik2)",...halo},g);hover(g,"Peak of Unheaded Linux","Future, ADR-081","Accepted 07-03. Rung 7, fork and exec, comes first.")}
// sea, serpent, names
{const g=E("g",{});for(const [x,r] of [[600,20],[646,24],[694,19]])P(`M${x-r} 830A${r} ${r} 0 0 1 ${x+r} 830L${x+r-9} 830A${r-9} ${r-9} 0 0 0 ${x-r+9} 830Z`,g,{fill:"var(--tree)"});P("M560 830Q556 800 540 796L522 803L526 793L540 784Q568 784 572 830Z",g,{fill:"var(--tree)"});E("circle",{cx:543,cy:791,r:2,fill:"var(--road)"},g);P("M722 830Q734 812 744 806L748 818Z",g,{fill:"var(--tree)"});T("Yaldabaoth",640,856,15,{"font-weight":700},g);T("chaos, outside the hierarchy, 10-26",640,871,12,{fill:"var(--ik2)"},g);hover(g,"Yaldabaoth","Chaos injection, proven live 2026-10-26","A container killed on purpose came back in 1.7 to 24 seconds.");g.classList.add("pl");g.setAttribute("data-d",D("2026-10-26"));nodes.push(g)}
T("WEST",545,570,34,{"letter-spacing":18,opacity:.28,"font-weight":700});T("EAST",1095,446,30,{"letter-spacing":14,opacity:.28,"font-weight":700});
T("SHADOW",190,82,30,{"letter-spacing":14,opacity:.5,"font-style":"italic"});T("every network outside",190,102,13,{opacity:.75,"font-style":"italic"});
{const t=E("text",{"font-size":17,"letter-spacing":7,fill:"var(--ik)",opacity:.75});const tp=E("textPath",{href:"#mo"},t);tp.textContent="THE MOAT"}
{const g=E("g",{transform:"translate(1318 120)"});for(let i=0;i<8;i++){const a=i*45,l=i%2?24:44;P(`M0 ${-l}L6 -6L0 0Z`,g,{transform:`rotate(${a})`,fill:"var(--ik)"});P(`M0 ${-l}L-6 -6L0 0Z`,g,{transform:`rotate(${a})`})}T("N",0,-50,16,{"font-weight":700},g)}
for(const [m,w] of [[8,3],[15,1]])E("rect",{x:m,y:m,width:1400-2*m,height:900-2*m,fill:"none",stroke:"var(--ik)","stroke-width":w});
nodes.push(br,fut);br.setAttribute("class","pl");
// ---- the hourglass: walks by itself, forever, and stops where there is something to read ----
const hg=$("hg"),hd=$("hd"),wh=$("wh"),hp=$("hp"),hr=$("hr"),ds=RD.map(p=>D(p[4])),lastDay=Math.max(LAST,ds.at(-1));
const AL=[...RD,...XT].sort((a,b)=>a[4]<b[4]?-1:a[4]>b[4]?1:0),events=new Set(AL.map(p=>D(p[4])));
hg.max=lastDay-FIRST;hg.value=hg.max;
const turn=()=>{const t=FIRST+ +hg.value;let i=ds.findLastIndex(d=>d<=t),l=stop[Math.max(0,i)];if(i>=0&&i<ds.length-1)l+=(stop[i+1]-stop[i])*(t-ds[i])/(ds[i+1]-ds[i]);
 rm.setAttribute("stroke-dasharray",l+" "+(LN+20));nodes.forEach(n=>n.classList.toggle("off",+n.dataset.d>t));
 const L=AL.filter(p=>D(p[4])<=t);hd.textContent=iso(t);if(!L.length)return;const same=L.filter(p=>p[4]===L.at(-1)[4]),k=same.find(p=>RD.includes(p))||same.at(-1);
 wh.replaceChildren(document.createTextNode("\u201c"+k[7]+"\u201d"),node("small","",k[2]+", "+k[4]+". "+L.length+" of "+AL.length+" places standing."))};
const DAY=70,READ=2600,REST=6000;let timer=0,walking=false,seen=true;
const step=()=>{timer=0;if(!walking)return;if(document.hidden||!seen){timer=setTimeout(step,500);return}
 let wait=DAY;if(+hg.value>=+hg.max)hg.value=0;else hg.value=+hg.value+1;turn();
 if(+hg.value>=+hg.max)wait=REST;else if(events.has(FIRST+ +hg.value))wait=READ;timer=setTimeout(step,wait)};
const walk=on=>{walking=on;clearTimeout(timer);timer=0;hp.textContent=on?"Pause":"Walk";hp.setAttribute("aria-pressed",String(on));wh.setAttribute("aria-live",on?"off":"polite");if(on)timer=setTimeout(step,DAY)};
hp.onclick=()=>walk(!walking);
hr.onclick=()=>{hg.value=0;turn();walk(true);clearTimeout(timer);timer=setTimeout(step,READ)};
hg.oninput=()=>{walk(false);turn()};
if("IntersectionObserver" in window)new IntersectionObserver(e=>{seen=e[0].isIntersecting}).observe(M);
turn();
// Someone who asked their system for less motion gets the finished map and the button.
if(matchMedia("(prefers-reduced-motion: reduce)").matches)walk(false);else hr.onclick();
})();
}

fetch("/api/v1/map").then(async r => {
  if (r.status === 401) return say("Log in to see the map.");
  if (r.status === 403) return say("The map takes an admin or operator login: it lists open findings.");
  const d = await r.json().catch(() => null);
  if (!r.ok || !d || d.schema !== 1) return say(((d && d.error) || "The dashboard answered " + r.status) + ".");
  document.getElementById("mp-body").hidden = false; // first: text is measured while it is drawn
  try { draw(d); say(""); } catch (e) { console.error("map:", e); say("The record was read, but a part of it could not be drawn: " + e.message); }
}, () => say("The dashboard does not answer."));
})();
