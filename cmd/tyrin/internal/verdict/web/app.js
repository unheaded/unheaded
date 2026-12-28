// SPDX-License-Identifier: GPL-3.0-or-later
"use strict";
// Tyrin's page (ADR-113). Ported from the 2026-11-15 audit page; state comes
// from GET /api/v1/state and verdicts go to POST /api/v1/verdicts/{id}. The
// login, the CSRF header and the 401 panel come from /auth/auth.js (pkg/bff).
const REPO = "https://github.com/unheaded/unheaded/commit/";
let ITEMS = [], REC = {}, CAVEATS = {}, etag = "";
let ADV = {}, ADVMETA = null;   // item id -> advisories; the report's scan (GET /api/v1/advisories)
const V = ["keep", "replace", "cut"];
const LABEL = { keep: "Keep", replace: "Replace", cut: "Cut" };
const state = {};            // id -> {v, note, at, history}
let writable = false, filter = "all";
const $ = s => document.querySelector(s);
const esc = s => String(s ?? "").replace(/[&<>"]/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
const md = s => esc(s).replace(/`([^`]+)`/g, "<code>$1</code>").replace(/\*\*([^*]+)\*\*/g, "<b>$1</b>");

function byBadge(by, date) {
  if (by === "assistant") return '<span class="by ai">Claude co-authored</span>';
  if (!date) return "";
  return date < "2026-02-07" ? '<span class="by">unknown, before trailers</span>' : '<span class="by">no Claude trailer</span>';
}
function commitLine(label, c) {
  return `<div class="meta"><span class="lbl">${label}</span><a class="mono" href="${REPO}${esc(c.commit)}" target="_blank" rel="noopener">${esc(c.commit)}</a> ${esc(c.date)} ${byBadge(c.by, c.date)} · ${esc(c.subj)}</div>`;
}
function rowHTML(it) {
  const s = state[it.id] || {};
  let lines = `<div class="meta"><span class="lbl">Where</span>${md(it.where)}</div>`;
  if (it.sec.startsWith("Python")) {
    if (it.imp) lines += commitLine("First imported", it.imp);
    else if ("imp" in it) lines += `<div class="meta"><span class="lbl">First imported</span>no import found in git history</div>`;
  }
  if (it.commit) lines += commitLine(it.sec.startsWith("Python") ? "In requirements" : "First added", it);
  if (it.note) lines += `<div class="meta"><span class="lbl">Notes</span>${md(it.note)}</div>`;
  if (it.cn) lines += `<div class="cn"><span class="lbl">Audit note</span>${md(it.cn)}</div>`;
  const adv = ADV[it.id] || [];
  if (adv.length) {
    const list = adv.map(a => `<a class="mono" href="https://osv.dev/vulnerability/${encodeURIComponent(a.id)}" target="_blank" rel="noopener">${esc(a.id)}</a>${a.kev ? ' <span class="kev">KEV</span>' : ""} ${esc(a.version)}${a.fixed_in ? ` → ${esc(a.fixed_in)}` : " · no fix released"}${a.summary ? ` · ${esc(a.summary)}` : ""}`).join("<br>");
    lines += `<div class="adv"><span class="lbl">${adv.length} advisor${adv.length === 1 ? "y" : "ies"}</span>${list}</div>`;
  }
  const r = REC[it.id];
  if (r) lines += `<div class="rec ${r.verdict}"><span class="lbl">Recommend ${LABEL[r.verdict]} · ${r.tier}</span>${md(r.reason)}${s.v && s.v !== r.verdict ? '<span class="diff">differs from your verdict</span>' : ''}</div>`;
  const btns = V.map(v => `<button type="button" data-v="${v}" aria-pressed="${s.v === v}" ${!writable ? "disabled" : ""}>${LABEL[v]}</button>`).join("");
  const stamp = s.at ? `${LABEL[s.v] || "Cleared"} · ${new Date(s.at).toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}` : "No verdict yet";
  return `<div class="row${it.id === opened ? " opened" : ""}" data-id="${esc(it.id)}" data-v="${s.v || ""}">
    <div class="info"><div><span class="name">${esc(it.name)}</span>${it.ver ? `<span class="ver">${esc(it.ver)}</span>` : ""}</div>${lines}</div>
    <div class="decide"><div class="seg" role="group" aria-label="Verdict for ${esc(it.name)}">${btns}</div>
      <input class="note-in" id="note-${esc(it.id)}" placeholder="Why (optional)" value="${esc(s.note)}" ${!writable ? "disabled" : ""} aria-label="Reason for ${esc(it.name)}">
      <div class="stamp">${stamp}</div></div></div>`;
}
function matches(it) {
  const q = $("#q").value.trim().toLowerCase(), sec = $("#sec").value, s = state[it.id];
  if (sec && it.sec !== sec) return false;
  if (filter === "undecided" && s?.v) return false;
  if (filter === "decided" && !s?.v) return false;
  if (filter === "noted" && !it.cn) return false;
  if (filter === "differs" && !(s?.v && REC[it.id] && s.v !== REC[it.id].verdict)) return false;
  if (filter === "advisories" && !ADV[it.id]?.length) return false;
  if (filter === "ai" && it.by !== "assistant" && it.imp?.by !== "assistant") return false;
  if (q && ![it.name, it.where, it.commit, it.subj, it.cn, it.note, it.imp?.commit, REC[it.id]?.reason].join(" ").toLowerCase().includes(q)) return false;
  return true;
}
function renderSummary() {
  const n = ITEMS.length, c = { keep: 0, replace: 0, cut: 0 };
  for (const it of ITEMS) { const v = state[it.id]?.v; if (v) c[v]++; }
  const done = c.keep + c.replace + c.cut;
  $("#summary").innerHTML = `
    <div class="stat"><span class="eyebrow">Decided</span><b>${done} / ${n}</b></div>
    <div class="stat keep"><span class="eyebrow">Keep</span><b>${c.keep}</b></div>
    <div class="stat replace"><span class="eyebrow">Replace with ours</span><b>${c.replace}</b></div>
    <div class="stat cut"><span class="eyebrow">Cut</span><b>${c.cut}</b></div>
    <div class="stat"><span class="eyebrow">Undecided</span><b>${n - done}</b></div>
    <div class="stat cut"><span class="eyebrow">With advisories</span><b>${Object.keys(ADV).length}</b>${ADVMETA ? `<span class="small">${ADVMETA.kev ? `${ADVMETA.kev} in KEV · ` : ""}${ADVMETA.other} more not in the list</span>` : ""}</div>
    <div class="stat"><span class="eyebrow">Recommended</span><b class="small">${["keep","replace","cut"].map(v => `${ITEMS.filter(i => REC[i.id]?.verdict === v).length} ${v}`).join(" · ")}</b></div>`;
  const bar = $("#bar"); bar.replaceChildren();
  for (const v of V) { const sp = document.createElement("span"); sp.style.width = `${(c[v] / n) * 100}%`; sp.style.background = `var(--${v})`; bar.append(sp); }
}
// The rows are drawn anew, so what a person has the focus on goes with them:
// the note being typed, which nothing else holds until the typing stops, or
// the button just pressed.
function render() {
  const a = document.activeElement, row = a?.closest?.(".row")?.dataset.id;
  const typing = row && a.classList.contains("note-in") ? { v: a.value, from: a.selectionStart, to: a.selectionEnd } : null;
  const button = row && !typing ? a.dataset.v : null;
  draw();
  if (!row) return;
  const now = [...document.querySelectorAll(".row")].find(r => r.dataset.id === row);
  const el = typing ? now?.querySelector(".note-in") : button && now?.querySelector(`.seg button[data-v="${button}"]`);
  if (!el) return;
  if (typing) el.value = typing.v;
  el.focus({ preventScroll: true });
  if (typing) el.setSelectionRange(typing.from, typing.to);
}
function draw() {
  renderSummary();
  const secs = [...new Set(ITEMS.map(i => i.sec))];
  let html = "";
  for (const sec of secs) {
    const all = ITEMS.filter(i => i.sec === sec), shown = all.filter(matches);
    if (!shown.length) continue;
    const decided = all.filter(i => state[i.id]?.v).length;
    html += `<section class="group"><div class="group-head"><h2>${esc(sec)}</h2><span class="count">${shown.length} shown · ${decided}/${all.length} decided</span></div>
      ${CAVEATS[sec] ? `<p class="caveat">${esc(CAVEATS[sec])}</p>` : ""}
      <div class="rows">${shown.map(rowHTML).join("")}</div></section>`;
  }
  $("#groups").innerHTML = html || '<div class="rows"><div class="empty">Nothing matches these filters. Clear the search or pick "All".</div></div>';
}
function setStatus(msg, err) { const el = $("#status"); el.textContent = msg; el.classList.toggle("err", !!err); }

const pending = new Map();   // id -> promise chain, one write at a time per item
async function post(id, body) {
  const headers = { "Content-Type": "application/json" };
  const res = await fetch(`/api/v1/verdicts/${encodeURIComponent(id)}`, { method: "POST", headers, body: JSON.stringify(body) });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) { const e = new Error(data.error || res.statusText); e.status = res.status; e.unsure = data.unsure === true; throw e; }
  return data;
}
async function save(id, patch) {
  if (!writable) return;
  const it = ITEMS.find(i => i.id === id), prev = state[id] || {};
  const next = { ...prev, ...patch };
  state[id] = { ...next, at: new Date().toISOString() };   // optimistic
  render();
  const body = { v: next.v || "", note: next.note || "" };
  const run = (pending.get(id) || Promise.resolve()).then(() => post(id, body));
  const mine = run.catch(() => {});
  pending.set(id, mine);
  try {
    const r = await run;
    if (r.state && r.state.at) state[id] = r.state;
    setStatus(r.changed ? `Saved ${it.name}.` : `No change for ${it.name}.`);
  } catch (e) {
    state[id] = prev;
    if (e.status === 401) setStatus("Log in to record verdicts.", true);
    else if (e.status === 403) { writable = false; setStatus(`Not recorded: ${e.message}.`, true); }
    else if (e.unsure) setStatus(`${it.name}: it is not known whether the verdict was kept. Click again to give it once more.`, true);
    else setStatus(`Could not save ${it.name}: ${e.message}. Click again to retry.`, true);
  }
  if (pending.get(id) === mine) pending.delete(id);
  render();
}

$("#groups").addEventListener("click", e => {
  const b = e.target.closest(".seg button"); if (!b) return;
  const id = b.closest(".row").dataset.id, v = b.dataset.v;
  save(id, { v: state[id]?.v === v ? null : v });
});
const noteTimers = {};
$("#groups").addEventListener("input", e => {
  if (!e.target.classList.contains("note-in")) return;
  const id = e.target.closest(".row").dataset.id, val = e.target.value;
  clearTimeout(noteTimers[id]);
  noteTimers[id] = setTimeout(() => { delete noteTimers[id]; if ((state[id]?.note || "") !== val) save(id, { note: val }); }, 900);
});
$("#q").addEventListener("input", render);
$("#sec").addEventListener("change", render);
document.querySelectorAll(".chip").forEach(c => c.addEventListener("click", () => {
  filter = c.dataset.f;
  document.querySelectorAll(".chip").forEach(x => x.setAttribute("aria-pressed", x === c));
  render();
}));

// The enrichment report: written daily by `tyrin enrich` from a clone of
// develop; absent until the first run.
async function loadAdvisories() {
  let res;
  const first = !advShown;
  advShown = true;
  try { res = await fetch("/api/v1/advisories", { cache: "no-cache" }); } catch { return; }
  if (!res.ok) { ADV = {}; ADVMETA = null; $("#advsrc").textContent = res.status === 404 ? "No advisories report yet." : ""; render(); return; }
  const d = await res.json();
  const by = {};
  let kev = 0, other = 0;
  for (const f of d.findings || []) {
    if (f.kev) kev++;
    if (!f.item) { other++; continue; }
    (by[f.item] ||= []).push(f);
  }
  ADV = by; ADVMETA = { kev, other };
  const when = d.scanned_at ? new Date(d.scanned_at).toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) : "?";
  $("#advsrc").textContent = `Advisories: OSV and CISA KEV against develop ${d.commit ? d.commit.slice(0, 8) : "(commit unknown)"}, scanned ${when}.`;
  render();
  // It adds boxes above the opened row and moves it away. A later report
  // must not move the page under a person who reads or types.
  if (first) showOpened();
}
let advShown = false;

// /#item=<id> opens one component: the dashboard's table links here
// (ADR-163). An id that is not in the register changes nothing.
let opened = "";
function openItem() {
  const m = /^#item=(.+)$/.exec(location.hash);
  if (!m) return;
  let id;
  try { id = decodeURIComponent(m[1]); } catch { return; }
  if (id === opened || !ITEMS.some(i => i.id === id)) return;
  opened = id;
  filter = "all"; $("#q").value = ""; $("#sec").value = "";
  document.querySelectorAll(".chip").forEach(x => x.setAttribute("aria-pressed", x.dataset.f === "all"));
  render();
  showOpened();
}
function showOpened() {
  if (opened) [...document.querySelectorAll(".row")].find(r => r.dataset.id === opened)?.scrollIntoView({ block: "center" });
}
window.addEventListener("hashchange", openItem);

let sectionsBuilt = false, trouble = false;
const ago = s => s < 120 ? `${s} seconds` : s < 7200 ? `${Math.floor(s / 60)} minutes` : s < 172800 ? `${Math.floor(s / 3600)} hours` : `${Math.floor(s / 86400)} days`;
const sayLive = () => setStatus(writable ? "Verdicts are live and saved to the log." : "Read-only view: recording a verdict needs an operator or admin login.");
async function load() {
  const headers = etag ? { "If-None-Match": etag } : {};
  let res;
  try { res = await fetch("/api/v1/state", { headers, cache: "no-cache" }); }
  catch { trouble = true; setStatus("Lost the connection to Tyrin. Retrying…", true); return; }
  if (res.status === 304) { if (trouble) sayLive(); trouble = false; return; }
  trouble = !res.ok;
  if (res.status === 401) { setStatus("Log in to see the verdicts.", true); return; }
  if (!res.ok) { setStatus(`Could not load state (${res.status}).`, true); return; }
  etag = res.headers.get("ETag") || "";
  const d = await res.json();
  ITEMS = d.items; REC = d.recs; CAVEATS = d.caveats || {};
  writable = d.writable;
  $("#eyebrow").textContent = `Policy audit · snapshot ${d.snapshot} · rubric ${d.rubric}`;
  $("#source").textContent = d.source;
  for (const id of Object.keys(state)) if (!(id in d.verdicts)) delete state[id];
  for (const [id, st] of Object.entries(d.verdicts)) {
    if (document.activeElement?.id === "note-" + id) continue;   // don't clobber a note being typed
    if (pending.has(id) || noteTimers[id]) continue;             // nor one not saved yet
    state[id] = st;
  }
  if (!sectionsBuilt) {
    for (const s of [...new Set(ITEMS.map(i => i.sec))]) $("#sec").insertAdjacentHTML("beforeend", `<option>${esc(s)}</option>`);
    sectionsBuilt = true;
  }
  render();
  openItem();
  trouble = d.stale === true;
  if (trouble) setStatus(`Tyrin cannot read its verdicts. The ones below are ${ago(d.age_seconds || 0)} old (${new Date(d.verdicts_read_at).toLocaleString()}).`, true);
  else sayLive();
}
load();
setInterval(load, 10000);   // cheap: 304 unless the log changed
loadAdvisories();
setInterval(loadAdvisories, 10 * 60 * 1000);
