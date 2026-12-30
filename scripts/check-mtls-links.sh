#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-mtls-links.sh — config/tls/links.yaml names every link between two
# programs, and says truly whether the caller shows a certificate (ADR-168 D8,
# D11, GATING). It fails when
#   - a compose service or a unit has a TLS listener or a TLS client that the
#     inventory does not name, or the inventory names one that is not there;
#   - a compose variable, a scrape job, Vector's sink, Traefik's backend, a row
#     of the registry of expected signals or a health list leads from one
#     program to another and no row has that caller and that port;
#   - a row says "cert" and the caller has no certificate configured;
#   - an exception has no reason;
#   - a tracked file sets UNHEADED_TLS_MTLS_ENABLED to anything but true: what we
#     ship requires a certificate, and a deployment that does not says so in its
#     own environment;
#   - there are more exceptions, or more pending rows, than the number beside
#     them, or fewer: then the number goes down with them.
#
# It reads configuration. A link that only code knows (a default address, an
# address on a command line) is in the inventory by hand and is not checked.
#
#   scripts/check-mtls-links.sh
#
# Exit 0: true. 1: a finding. 2: could not look.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ -r config/tls/links.yaml ]] || { echo "[FAIL] config/tls/links.yaml cannot be read" >&2; exit 2; }
python3 -c 'import yaml' 2>/dev/null || { echo "[FAIL] python3 with PyYAML is needed" >&2; exit 2; }

python3 -I - <<'PY'
import glob, os, re, subprocess, sys
import yaml

INV = "config/tls/links.yaml"
bad = []


def fail(msg):
    bad.append(msg)


def load(path):
    class Lax(yaml.SafeLoader):
        pass
    Lax.add_multi_constructor("!", lambda loader, suffix, node: None)
    with open(path, encoding="utf-8") as f:
        return yaml.load(f, Loader=Lax)


inv = load(INV)
listeners, links = inv["listeners"], inv["links"]
if not listeners or not links:
    sys.exit(f"[FAIL] {INV}: no listeners or no links; refusing to pass vacuously")
port_of = {p: n for n, l in listeners.items() for p in l["ports"]}
by_compose = {l["compose"]: n for n, l in listeners.items() if "compose" in l}
by_unit = {l["unit"]: n for n, l in listeners.items() if "unit" in l}

# ---- the rows themselves ----
rows = {}  # (caller, port) → state
count = {"cert": 0, "pending": 0, "exception": 0}
for i, r in enumerate(links):
    where = f"{INV}: row {i + 1} (to {r.get('to')})"
    state = r.get("state")
    if state not in count:
        fail(f"{where}: state {state!r}: want cert, pending or exception")
        continue
    count[state] += 1
    if state == "exception" and len(str(r.get("reason") or "").split()) < 4:
        fail(f"{where}: an exception needs a reason")
    if r["to"] == "itself":
        for c in r["from"]:
            rows[(c, "itself")] = state
        continue
    if r["to"] in listeners and r["port"] not in listeners[r["to"]]["ports"]:
        fail(f"{where}: {r['to']} does not listen on {r['port']}")
    if r["to"] not in listeners and r["port"] in port_of:
        fail(f"{where}: port {r['port']} is {port_of[r['port']]}'s")
    for c in r["from"]:
        if (c, r["port"]) in rows:
            fail(f"{where}: {c} has another row for port {r['port']}")
        rows[(c, r["port"])] = state
for n, l in listeners.items():
    if l.get("kind") not in ("service", "front"):
        fail(f"{INV}: {n}: kind {l.get('kind')!r}: want service or front")
for what in ("exception", "pending"):
    key = "exceptions_max" if what == "exception" else "pending_max"
    if count[what] > inv[key]:
        fail(f"{INV}: {count[what]} {what} rows, {key} is {inv[key]}: a new link shows a certificate instead")
    elif count[what] < inv[key]:
        fail(f"{INV}: {count[what]} {what} rows, {key} is {inv[key]}: lower it, so the number cannot rise again")

has_cert = {}  # caller → True when some file gives it a certificate, False when none does


def cert(caller, yes):
    has_cert[caller] = has_cert.get(caller, False) or yes


def need(caller, port, src):
    """There is a link from caller to port; it needs a row."""
    if (caller, port) not in rows:
        fail(f"{src}: {caller} calls port {port} and {INV} has no such row")


# ---- compose ----
composes = ["docker-compose.yml", "monitoring/docker-compose.yml"]
docs = {f: load(f) for f in composes}
names = {n for d in docs.values() for n in d["services"]}
seen_listeners, looked = set(), 0
CALL = re.compile(r"(?:^|[/@]|:-)([a-z][a-z0-9.-]*):(\d{2,5})\b")
for f, d in docs.items():
    for n, s in d["services"].items():
        looked += 1
        e = s.get("environment") or {}
        if isinstance(e, list):
            e = dict(x.partition("=")[::2] for x in e)
        e = {k: str(v) for k, v in e.items() if v is not None}
        who = "alert-mailer" if n == "alert-mailer" else n
        if e.get("UNHEADED_TLS_CERT"):
            if n in by_compose:
                seen_listeners.add(by_compose[n])
            else:
                fail(f"{f}: {n} has a TLS listener (UNHEADED_TLS_CERT) that {INV} does not name")
        if e.get("UNHEADED_TLS_ENABLED", "false") != "false":
            cert(who, bool(e.get("UNHEADED_TLS_CERT") or e.get("UNHEADED_TLS_CLIENT_CERT")))
            if not any(c == who for c, _ in rows):
                fail(f"{f}: {n} is a TLS client (UNHEADED_TLS_ENABLED) and is no caller in {INV}")
        test = " ".join((s.get("healthcheck") or {}).get("test") or [])
        if "healthprobe" in test and n in by_compose:
            need(n, "itself", f"{f} healthcheck")
        for k, v in e.items():
            for host, port in CALL.findall(v):
                if host in names and host != n:
                    need(who, int(port), f"{f}: {n} {k}")

# ---- units ----
for path in sorted(glob.glob("deploy/systemd/*.service") + glob.glob("deploy/systemd/*.service.d/*.conf")):
    unit = os.path.basename(path if path.endswith(".service") else os.path.dirname(path)).removesuffix(".d").removesuffix(".service")
    with open(path, encoding="utf-8") as fh:
        e = dict(m.groups() for m in re.finditer(r"^Environment=\"?([A-Z0-9_]+)=(.*?)\"?\s*$", fh.read(), re.M))
    if not any(k.startswith("UNHEADED_TLS_") for k in e):
        continue
    looked += 1
    if e.get("UNHEADED_TLS_CERT"):
        if unit in by_unit:
            seen_listeners.add(by_unit[unit])
        else:
            fail(f"{path}: a TLS listener (UNHEADED_TLS_CERT) that {INV} does not name")
    who = unit.removeprefix("unheaded-")
    if unit in by_unit:
        l = listeners[by_unit[unit]]
        who = l.get("compose", by_unit[unit])
    cert(who, bool(e.get("UNHEADED_TLS_CERT") or e.get("UNHEADED_TLS_CLIENT_CERT")))
    if not any(c == who for c, _ in rows):
        fail(f"{path}: {who} is a TLS client and is no caller in {INV}")
for n, l in listeners.items():
    if n not in seen_listeners:
        fail(f"{INV}: {n}: no compose service and no unit gives it a certificate")

# ---- what we ship requires a certificate ----
SET = re.compile(r"""^(?:[^#]*[\s"'=-])?UNHEADED_TLS_MTLS_ENABLED["']?\s*[:=]\s*["']?(?!true\b|\$\{UNHEADED_TLS_MTLS_ENABLED:-true\})([^"'\s#]+)""")
tracked = subprocess.run(["git", "ls-files", "-z", "--", "*.yml", "*.yaml", "*.service", "*.conf", "*.env", "*.env.*", "*.example"],
                         check=True, capture_output=True, text=True).stdout.split("\0")
for path in filter(None, tracked):
    if not os.path.isfile(path):
        continue
    with open(path, encoding="utf-8", errors="replace") as fh:
        for i, line in enumerate(fh, 1):
            m = SET.match(line)
            if m:
                fail(f"{path}:{i}: UNHEADED_TLS_MTLS_ENABLED is {m[1]}: what we ship requires a client certificate")

# ---- scrapes ----
for path, who in (("config/victoria/scrape.yml", "victoria"), ("monitoring/prometheus/prometheus.yml", "prometheus")):
    for job in load(path)["scrape_configs"]:
        tls = job.get("tls_config") or {}
        shows = bool(tls.get("cert_file") and tls.get("key_file"))
        for sc in job.get("static_configs") or []:
            scheme = (sc.get("labels") or {}).get("__scheme__", job.get("scheme", "http"))
            for t in sc["targets"]:
                port = int(t.rsplit(":", 1)[1])
                looked += 1
                need(who, port, f"{path}: job {job['job_name']}")
                state = rows.get((who, port))
                if state == "cert" and not (scheme == "https" and shows):
                    fail(f"{path}: job {job['job_name']}: the row says cert, and the job is not https with cert_file and key_file")
                if state == "pending" and shows:
                    fail(f"{path}: job {job['job_name']}: shows a certificate; the row still says pending")
        cert(who, shows)

# ---- one sink, one backend ----
sink = load("config/vector/vector.yaml")["sinks"]
for n, s in sink.items():
    for url in [s.get("uri"), s.get("endpoint")]:
        m = re.match(r"(https?)://[^/]*?:(\d+)", str(url or ""))
        if m:
            looked += 1
            need("vector", int(m[2]), f"config/vector/vector.yaml: sink {n}")
            tls = s.get("tls") or {}
            shows = bool(tls.get("crt_file") and tls.get("key_file"))
            cert("vector", shows)
            if rows.get(("vector", int(m[2]))) == "cert" and not shows:
                fail(f"config/vector/vector.yaml: sink {n}: the row says cert, and it has no crt_file and key_file")
for n, s in load("config/traefik/dynamic.yml")["http"]["services"].items():
    for b in s["loadBalancer"]["servers"]:
        need("traefik", int(re.search(r":(\d+)", b["url"].split("//")[1])[1]), f"config/traefik/dynamic.yml: service {n}")
for n, t in load("config/traefik/dynamic.yml")["http"].get("serversTransports", {}).items():
    if t.get("certificates"):
        fail(f"config/traefik/dynamic.yml: serversTransport {n} has a certificate: a proxy must not hold one (ADR-168)")

# ---- registry and health lists ----
def urls(x):
    if isinstance(x, dict):
        for k, v in x.items():
            if k == "url" and isinstance(v, str):
                yield v
            else:
                yield from urls(v)
    elif isinstance(x, list):
        for v in x:
            yield from urls(v)


for u in urls(load("config/monitoring/expectations.yaml")):
    looked += 1
    need("warden", int(re.search(r":(\d+)", u.split("//")[1])[1]), f"config/monitoring/expectations.yaml: {u}")
for t in load("config/akira/akira.yaml")["targets"]:
    if "port" in t:
        need("akira", t["port"], f"config/akira/akira.yaml: {t['name']}")
with open("configs/health-sweep-west.targets", encoding="utf-8") as f:
    for line in f:
        w = line.split("#")[0].split()
        if len(w) >= 2:
            need("health-sweep", int(w[1]), f"configs/health-sweep-west.targets: {w[0]}")
with open("config/dashboard/services.txt", encoding="utf-8") as f:
    for line in f:
        m = re.search(r":(\d+)\s*$", line.split("#")[0])
        if m:
            need("dashboard-backend", int(m[1]), f"config/dashboard/services.txt: {line.strip()}")

# ---- what the rows say of a caller ----
for (who, port), state in sorted(rows.items(), key=str):
    if state == "cert" and has_cert.get(who) is False:
        fail(f"{INV}: {who} to {port} says cert, and nothing configures one for {who}")

for b in dict.fromkeys(bad):
    print(f"[FAIL] {b}")
if bad:
    sys.exit(1)
print(f"[PASS] {len(listeners)} TLS listeners, {len(rows)} links, {looked} places read: "
      f"{count['pending']} rows pending, {count['exception']} exceptions, each with a reason")
PY
