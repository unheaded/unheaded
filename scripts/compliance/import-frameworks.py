#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
"""Regenerate compliance/catalog/frameworks/*.yaml (the numeric prefix is the
display order) from the publishers' own
machine-readable releases, so every framework's requirement list (the
denominator of every coverage figure, ADR-097) is the publisher's, not typed
from memory.

  NIST SP 800-53 Rev 5, CSF 2.0, SP 800-171 r3, SP 800-218 (SSDF):
      OSCAL catalogs, github.com/usnistgov/oscal-content
  CIS Ubuntu Linux 24.04 LTS Benchmark v1.0.0 (Level 2 Server, and the
  Level 1 Server subset): ComplianceAsCode's transcription of the benchmark
  structure (controls/cis_ubuntu2404.yml, BSD-3-Clause), pinned to a commit.
  IDs and levels only: the recommendation text is CIS's (CC BY-NC-SA 4.0).
  FedRAMP Rev 5 Low / Moderate / High:
      FedRAMP's own baseline workbook, github.com/FedRAMP/docs-legacy
      (FedRAMP labels it LEGACY: the program moved to FedRAMP 20x; Rev 5
      baselines remain what a Rev 5 authorization is assessed against)
  HIPAA Security Rule, 45 CFR Part 164 Subpart C:
      eCFR (ecfr.gov), pinned to a date. Titles are the rule's own headings,
      with its (Required) or (Addressable); Appendix A to the subpart goes to
      references/ and the two must agree

Each output records its source URL, retrieval time and sha256, and the
upstream version. Withdrawn controls are excluded. Every FedRAMP control is
checked to exist in the 800-53 catalog; the script fails otherwise.

Stdlib only. Usage: scripts/compliance/import-frameworks.py [--out DIR] [--only hipaa]
"""
import argparse
import datetime
import hashlib
import io
import json
import pyexpat
import re
import sys
import urllib.request
import xml.etree.ElementTree as ET  # nosec B405 - parses only the fixed-URL downloads below, size-capped; see xlsx_member
import zipfile
import zlib

OSCAL = "https://raw.githubusercontent.com/usnistgov/oscal-content/main/nist.gov"
CSF_REFS_XLSX = "https://csrc.nist.gov/extensions/nudp/services/json/csf/download?olirids=all"
FEDRAMP_XLSX = ("https://raw.githubusercontent.com/FedRAMP/docs-legacy/main/overrides/assets/"
                "LEGACY%20FedRAMP_Security_Controls_Baseline.xlsx")
CIS_UBUNTU2404 = ("https://raw.githubusercontent.com/ComplianceAsCode/content/"
                  "9fba127e4443de563bbcfbff61543ad0f8c054c6/controls/cis_ubuntu2404.yml")
# eCFR answers any date since 2016-12-30 with the text in force that day; move
# the date to take in an amendment.
HIPAA_DATE = "2026-12-22"
HIPAA_ECFR = f"https://www.ecfr.gov/api/versioner/v1/full/{HIPAA_DATE}/title-45.xml?part=164&subpart=C"
HIPAA_VERSIONS = (f"https://www.ecfr.gov/api/versioner/v1/versions/title-45.json?part=164&subpart=C"
                  f"&issue_date%5Blte%5D={HIPAA_DATE}")
MAX_BYTES = 64 << 20
# What every publisher is told: a generic name, no project and no address.
# NIST's CPRT answers 403 to urllib's own.
CLIENT = "compliance-catalog-import/1.0"

# ElementTree resolves no external entities; expat >= 2.4.1 also caps entity
# amplification ("billion laughs"). That is the control behind the B314/B405
# nosec comments below (S-TRUE-WIRE Step 361; defusedxml would be a new
# dependency under ADR-004). Refuse to parse with an older expat.
if pyexpat.version_info < (2, 4, 1):
    sys.exit(f"expat {pyexpat.EXPAT_VERSION} has no entity-amplification limit; need >= 2.4.1")


def fetch(url):
    # Only the fixed https URLs defined above are ever fetched.
    req = urllib.request.Request(url, headers={"User-Agent": CLIENT})
    with urllib.request.urlopen(req, timeout=120) as r:
        data = r.read(MAX_BYTES + 1)
    if len(data) > MAX_BYTES:
        sys.exit(f"{url}: larger than {MAX_BYTES} bytes")
    return data


def fetch_gzip(url):
    """eCFR answers 406 to a client that takes no compression."""
    req = urllib.request.Request(url, headers={"User-Agent": CLIENT, "Accept-Encoding": "gzip"})
    with urllib.request.urlopen(req, timeout=120) as r:
        data = r.read(MAX_BYTES + 1)
        encoding = r.headers.get("Content-Encoding", "")
    if encoding == "gzip":
        data = zlib.decompressobj(wbits=31).decompress(data, MAX_BYTES + 1)
    if len(data) > MAX_BYTES:
        sys.exit(f"{url}: larger than {MAX_BYTES} bytes")
    return data


def props(c):
    return {p["name"]: p.get("value") for p in c.get("props", [])}


def label(c):
    for p in c.get("props", []):
        if p["name"] == "label" and p.get("class") != "zero-padded":
            return p["value"]
    return c["id"]


def paren_id(lbl):
    """'Organizational Context (GV.OC)' -> 'GV.OC'; plain labels unchanged."""
    m = re.search(r"\(([^()]+)\)\s*$", lbl)
    return m.group(1) if m else lbl


def oscal_levels(cat):
    """Controls by nesting depth (0 = directly under a top-level group)."""
    levels = {}

    def walk(cs, depth, parent_title):
        for c in cs:
            if props(c).get("status") != "withdrawn":
                levels.setdefault(depth, []).append((c, parent_title))
            walk(c.get("controls", []), depth + 1, c.get("title", ""))

    for g in cat.get("groups", []):
        walk(g.get("controls", []), 0, g.get("title", ""))
    return levels


def q(s):
    return json.dumps(s, ensure_ascii=False)  # JSON strings are valid YAML scalars


def write(path, fw, requirements, provenance):
    if not requirements:  # the denominator of a coverage figure
        sys.exit(f"{fw['id']}: no requirement read; the publisher's layout changed. {path} is left as it is")
    lines = ["# GENERATED by scripts/compliance/import-frameworks.py - do not edit by hand."]
    for k, v in provenance.items():
        lines.append(f"# {k}: {v}")
    lines += ["frameworks:",
              f"  - id: {fw['id']}",
              f"    name: {q(fw['name'])}",
              f"    version: {q(fw['version'])}",
              f"    granularity: {q(fw['granularity'])}",
              f"    source: {q(fw['source'])}"]
    if fw.get("derived_from"):
        lines.append(f"    derived_from: {fw['derived_from']}")
    lines.append("    requirements:")
    for rid, title in requirements:
        if title:
            lines.append(f"      - {{id: {q(rid)}, title: {q(title)}}}")
        else:
            lines.append(f"      - {{id: {q(rid)}}}")
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")
    print(f"{path}: {len(requirements)} requirements")


def xlsx_member(z, name):
    """Parse one XML member of a downloaded workbook, refusing one that inflates past MAX_BYTES."""
    if z.getinfo(name).file_size > MAX_BYTES:
        sys.exit(f"{name}: uncompressed size {z.getinfo(name).file_size} is over {MAX_BYTES} bytes")
    return ET.fromstring(z.read(name))  # nosec B314 - fixed-URL download, member size-capped, expat >= 2.4.1 checked


def xlsx_sheets(data):
    m_ns = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
    r_ns = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
    ns = {"m": m_ns, "r": r_ns}
    z = zipfile.ZipFile(io.BytesIO(data))
    strings = []
    if "xl/sharedStrings.xml" in z.namelist():
        for si in xlsx_member(z, "xl/sharedStrings.xml").findall("m:si", ns):
            strings.append("".join(t.text or "" for t in si.iter(f"{{{m_ns}}}t")))
    rels = {r.get("Id"): r.get("Target") for r in xlsx_member(z, "xl/_rels/workbook.xml.rels")}
    out = {}
    for s in xlsx_member(z, "xl/workbook.xml").find("m:sheets", ns):
        target = rels[s.get(f"{{{r_ns}}}id")]
        target = target if target.startswith("xl/") else "xl/" + target.lstrip("/")
        rows = []
        for row in xlsx_member(z, target).iter(f"{{{m_ns}}}row"):
            vals = {}
            for c in row.findall("m:c", ns):
                col = re.match(r"[A-Z]+", c.get("r")).group(0)
                v = c.find("m:v", ns)
                if c.get("t") == "s" and v is not None:
                    vals[col] = strings[int(v.text)]
                elif c.get("t") == "inlineStr":
                    vals[col] = "".join(x.text or "" for x in c.iter(f"{{{m_ns}}}t"))
                else:
                    vals[col] = v.text if v is not None else ""
            rows.append(vals)
        out[s.get("name")] = rows
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default="compliance/catalog/frameworks")
    ap.add_argument("--only", choices=["hipaa"], help="regenerate this framework alone")
    args = ap.parse_args()
    out = args.out
    now = datetime.datetime.now(datetime.UTC).strftime("%Y-%m-%dT%H:%M:%SZ")
    if args.only == "hipaa":
        hipaa(out, now)
        return

    def prov(url, data, meta):
        return {"source": url, "retrieved_utc": now, "sha256": hashlib.sha256(data).hexdigest(),
                "upstream_version": meta.get("version", ""), "upstream_last_modified": meta.get("last-modified", "")}

    # NIST SP 800-53 Rev 5: every active control and enhancement.
    url = f"{OSCAL}/SP800-53/rev5/json/NIST_SP-800-53_rev5_catalog.json"
    data = fetch(url)
    cat = json.loads(data)["catalog"]
    reqs, known = [], set()
    for depth, cs in sorted(oscal_levels(cat).items()):
        for c, _ in cs:
            reqs.append((label(c), c["title"]))
    order = {g["id"]: i for i, g in enumerate(cat["groups"])}

    def key53(rid):
        m = re.match(r"([A-Z]{2})-(\d+)(?:\((\d+)\))?$", rid)
        return (order.get(m.group(1).lower(), 99), int(m.group(2)), int(m.group(3) or 0))
    reqs.sort(key=lambda r: key53(r[0]))
    known = {r[0] for r in reqs}
    titles53 = dict(reqs)
    write(f"{out}/10-nist-800-53r5.yaml",
          {"id": "nist-800-53r5", "name": "NIST SP 800-53", "version": f"Rev 5 ({cat['metadata'].get('version')})",
           "granularity": "controls and control enhancements (withdrawn excluded)", "source": url},
          reqs, prov(url, data, cat["metadata"]))

    # FedRAMP Rev 5 baselines, cross-checked against 800-53.
    data = fetch(FEDRAMP_XLSX)
    sheets = xlsx_sheets(data)
    for rank, level, sheet in ((20, "low", "Low Baseline"), (21, "moderate", "Moderate Baseline"), (22, "high", "High Baseline")):
        ids = []
        for r in sheets[sheet][2:]:
            rid = re.sub(r"\s+", "", r.get("C", "")).upper()
            if re.match(r"^[A-Z]{2}-\d+(\(\d+\))?$", rid) and rid not in ids:
                ids.append(rid)
        missing = [i for i in ids if i not in known]
        if missing:
            sys.exit(f"FedRAMP {level}: not in 800-53 Rev 5: {missing[:10]}")
        write(f"{out}/{rank}-fedramp-rev5-{level}.yaml",
              {"id": f"fedramp-{level}", "name": f"FedRAMP {level.capitalize()} Baseline", "version": "Rev 5 (legacy workbook)",
               "granularity": "800-53 Rev 5 controls and enhancements in the baseline", "source": FEDRAMP_XLSX,
               "derived_from": "nist-800-53r5"},
              [(i, titles53[i]) for i in ids],
              {"source": FEDRAMP_XLSX, "retrieved_utc": now, "sha256": hashlib.sha256(data).hexdigest(),
               "note": "FedRAMP labels this workbook LEGACY (FedRAMP 20x); Rev 5 baselines unchanged"})

    # CSF 2.0 subcategories, SP 800-171 r3 requirements, SSDF practices.
    # depth counts controls below the top-level groups (functions/families):
    # 0 = CSF categories, 171 requirements, SSDF practices; 1 = CSF
    # subcategories, SSDF tasks.
    for rank, fid, name, ver, path, depth, gran in (
        (50, "nist-csf-2", "NIST Cybersecurity Framework", "2.0", "CSF/v2.0/json/NIST_CSF_v2.0_catalog.json", 1, "subcategories"),
        (60, "nist-800-171r3", "NIST SP 800-171", "Rev 3", "SP800-171/rev3/json/NIST_SP800-171_rev3_catalog.json", 0, "security requirements"),
        (70, "nist-ssdf", "NIST SP 800-218 (SSDF)", "1.1", "SP800-218/ver1/json/NIST_SP800-218_ver1_catalog.json", 0, "practices"),
    ):
        url = f"{OSCAL}/{path}"
        data = fetch(url)
        cat = json.loads(data)["catalog"]
        reqs = []
        for c, parent in oscal_levels(cat).get(depth, []):
            rid = paren_id(label(c))
            title = c.get("title", "")
            if title == rid:  # CSF subcategories carry no title of their own
                title = parent
            reqs.append((rid, title))
        write(f"{out}/{rank}-{fid}.yaml",
              {"id": fid, "name": name, "version": f"{ver} (OSCAL {cat['metadata'].get('version', '')})",
               "granularity": gran, "source": url},
              reqs, prov(url, data, cat["metadata"]))

    cis_ubuntu2404(out, now)
    csf_references(out, now)
    hipaa(out, now)


def cis_ubuntu2404(out, now):
    """CIS Ubuntu 24.04 recommendations with their profile levels, parsed
    from the fixed layout of the ComplianceAsCode control file (stdlib
    only). Fails on anything unexpected rather than guessing."""
    data = fetch(CIS_UBUNTU2404)
    text = data.decode("utf-8")
    m = re.search(r'^version:\s*"?([0-9.]+)"?\s*$', text, re.MULTILINE)
    if not m:
        sys.exit("cis_ubuntu2404: no version")
    version = m.group(1)
    body = text.split("\ncontrols:\n", 1)
    if len(body) != 2:
        sys.exit("cis_ubuntu2404: no controls section")
    recs, cur, in_levels = [], None, False
    for line in body[1].splitlines():
        if re.match(r"^\s+controls:", line):
            sys.exit("cis_ubuntu2404: nested controls; the layout changed")
        mid = re.match(r"^    - id: ([0-9]+(?:\.[0-9]+)*)\s*$", line)
        if mid:
            cur = {"id": mid.group(1), "levels": []}
            recs.append(cur)
            in_levels = False
            continue
        if re.match(r"^      levels:\s*$", line):
            in_levels = True
            continue
        mlv = re.match(r"^          - (l[12]_(?:server|workstation))\s*$", line)
        if in_levels and mlv and cur:
            cur["levels"].append(mlv.group(1))
            continue
        if re.match(r"^      \S", line):
            in_levels = False
    ids = [r["id"] for r in recs]
    if len(ids) != len(set(ids)) or len(ids) < 200:
        sys.exit(f"cis_ubuntu2404: {len(ids)} ids ({len(set(ids))} unique); the layout changed")
    if any(not r["levels"] for r in recs):
        sys.exit("cis_ubuntu2404: a recommendation without levels")
    prov = {"source": CIS_UBUNTU2404, "retrieved_utc": now, "sha256": hashlib.sha256(data).hexdigest(),
            "upstream_version": version,
            "note": "benchmark structure as transcribed by ComplianceAsCode; titles omitted (CIS text is CC BY-NC-SA 4.0)",
            "applicability": "west and east run Ubuntu 25.10; CIS publishes LTS benchmarks only, 24.04 is the nearest"}
    # Level 2 Server includes Level 1 Server: every recommendation with a
    # server level. Workstation-only recommendations are excluded.
    l2 = [(r["id"], "") for r in recs if any(lv.endswith("_server") for lv in r["levels"])]
    l1 = [(r["id"], "") for r in recs if "l1_server" in r["levels"]]
    write(f"{out}/80-cis-ubuntu2404-l2-server.yaml",
          {"id": "cis-ubuntu2404", "name": "CIS Ubuntu Linux 24.04 LTS Benchmark (Level 2 Server)",
           "version": version, "granularity": "recommendations (Level 1 + Level 2 Server)", "source": CIS_UBUNTU2404},
          l2, prov)
    write(f"{out}/81-cis-ubuntu2404-l1-server.yaml",
          {"id": "cis-ubuntu2404-l1", "name": "CIS Ubuntu Linux 24.04 LTS Benchmark (Level 1 Server)",
           "version": version, "granularity": "recommendations (Level 1 Server)", "source": CIS_UBUNTU2404,
           "derived_from": "cis-ubuntu2404"},
          l1, prov)


def csf_references(out, now):
    """NIST's own CSF 2.0 informative references (CSF 2.0 Reference Tool
    export), reduced to SP 800-53 and ISO/IEC 27001:2022 per subcategory.
    TestMappingsCorroborated checks controls.yaml against it."""
    data = fetch(CSF_REFS_XLSX)
    rows = xlsx_sheets(data)["CSF 2.0"]
    refs = {}
    for r in rows:
        m = re.match(r"([A-Z]{2}\.[A-Z]{2}-\d{2})", r.get("C", ""))
        if not m:
            continue
        s53, iso = set(), set()
        for line in r.get("E", "").split("\n"):
            mm = re.match(r"SP 800-53 Rev 5\.[0-9.]+: ([A-Z]{2})-0*(\d+)(?:\(0*(\d+)\))?", line)
            if mm:
                s53.add(f"{mm.group(1)}-{mm.group(2)}" + (f"({mm.group(3)})" if mm.group(3) else ""))
            mm = re.match(r"ISO/IEC 27001:2022: (?:Annex A Controls|Control):? (\d+\.\d+)", line)
            if mm:
                iso.add("A." + mm.group(1))
        refs[m.group(1)] = (sorted(s53), sorted(iso))
    if not any(s53 for s53, _ in refs.values()):
        sys.exit("nist-csf2-informative: no reference read; the workbook's layout changed")
    lines = ["# GENERATED by scripts/compliance/import-frameworks.py - do not edit by hand.",
             f"# source: {CSF_REFS_XLSX} (NIST CSF 2.0 Reference Tool export)",
             f"# retrieved_utc: {now}",
             f"# sha256: {hashlib.sha256(data).hexdigest()}",
             "# NIST's informative references per CSF 2.0 subcategory, SP 800-53 and",
             "# ISO/IEC 27001:2022 only.",
             "subcategories:"]
    for sub in sorted(refs):
        s53, iso = refs[sub]
        lines.append(f"  {q(sub)}: {{sp800_53: {json.dumps(s53)}, iso27001_2022: {json.dumps(iso)}}}")
    path = f"{out}/../references/nist-csf2-informative.yaml"
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")
    print(f"{path}: {len(refs)} subcategories")


def flat(el):
    return " ".join("".join(el.itertext()).split())


def hipaa_matrix(root):
    """Appendix A as printed: [safeguards, standard, section, [[specification, mark], ...]].
    mark is R, A, or "" where the table prints none; a standard whose own row
    carries the mark has one entry with an empty name."""
    appendix = [d for d in root.iter("DIV9") if d.get("N", "").startswith("Appendix A to Subpart C")]
    if len(appendix) != 1:
        sys.exit("hipaa: Appendix A to Subpart C not found")
    rows, group = [], ""
    for tr in appendix[0].iter("TR"):
        cells = [flat(td) for td in tr.findall("TD")]
        if not cells:
            continue
        if len(cells) == 1:
            group = cells[0].split(" (see")[0]
            continue
        m = re.fullmatch(r"(.*?)\s*(?:\(([RA])\))?", cells[2])
        if cells[1]:
            rows.append([group, cells[0], cells[1], []])
        elif cells[0] or not rows:
            sys.exit(f"hipaa: Appendix A row {cells}; the layout changed")
        rows[-1][3].append([m.group(1), m.group(2) or ""])
    return rows


def hipaa_rule(root, matrix):
    """Standards and implementation specifications of 164.308 to 164.316, in
    order, as (id, title), from the headings of the rule's own paragraphs."""
    own_mark = {sec: specs[0][1] for _, _, sec, specs in matrix if not specs[0][0]}
    listed = {sec for _, _, sec, _ in matrix}
    words = {"R": "Required", "A": "Addressable"}
    reqs, marks = [], 0
    for sec in root.iter("DIV8"):
        num = re.fullmatch(r"(?:§ )?(164\.\d+)", sec.get("N", "").strip())
        if not num:
            sys.exit(f"hipaa: section {sec.get('N')!r}; the layout changed")
        path = ["", "", "", ""]
        for p in sec.iter("P"):
            text = flat(p)
            lead = re.match(r"(?:\([A-Za-z0-9]+\)\s*)*", text).group(0)
            for tok in re.findall(r"\(([A-Za-z0-9]+)\)", lead):
                # The subpart has no paragraph (i), (v) or (x) at the first
                # level, so those letters are always roman numerals.
                level = 1 if tok.isdigit() else 3 if tok.isupper() else 2 if re.fullmatch(r"[ivx]+", tok) else 0
                path[level:] = [tok] + [""] * (3 - level)
            head = p.find("I")
            if head is None or num.group(1) in ("164.302", "164.304", "164.306", "164.318"):
                continue
            title = flat(head).rstrip(".:")
            # Appendix A cites 164.308(a)(1) for the paragraph (a)(1)(i).
            rid = num.group(1) + "".join(f"({t})" for t in path if t)
            cite = re.sub(r"\(i\)$", "", rid)
            marks += len(re.findall(r"\((?:Required|Addressable)\)", text))
            if re.search(r"\((?:Required|Addressable)\)$", title):
                reqs.append((rid, re.sub(r"^Implementation specifications?: ", "", title)))
            elif title.startswith("Standard: ") or cite in listed:
                title = "Standard: " + title.removeprefix("Standard: ")
                if cite in own_mark:
                    title += f" ({words[own_mark[cite]]})"
                reqs.append((cite, title))
    specs = sum(1 for _, t in reqs if not t.startswith("Standard: "))
    if specs != marks:
        sys.exit(f"hipaa: {marks} (Required)/(Addressable) marks in the text, {specs} specifications read")
    return reqs


def hipaa_agree(reqs, matrix):
    """Where the text and Appendix A differ in more than case or a plural."""
    def norm(s):
        return " ".join(w.rstrip("s") for w in re.sub(r"[^a-z -]", "", s.lower()).split())

    text, cur = {}, None
    for rid, title in reqs:
        if title.startswith("Standard: "):
            cur = text[rid] = [re.sub(r"^Standard: | \((?:Required|Addressable)\)$", "", title), []]
        else:
            m = re.fullmatch(r"(.*) \((R|A)[a-z]+\)", title)
            cur[1].append((m.group(1), m.group(2)))
    out = []
    for _, name, sec, specs in matrix:
        if sec not in text:
            out.append(f"{sec}: not in the text")
            continue
        if norm(name) != norm(text[sec][0]):
            out.append(f"{sec}: {name!r}, text {text[sec][0]!r}")
        table = [(norm(n), m) for n, m in specs if n]
        rule = [(norm(n), m) for n, m in text[sec][1]]
        if [n for n, _ in table] != [n for n, _ in rule]:
            out.append(f"{sec}: specifications {specs}, text {text[sec][1]}")
            continue
        out += [f"{sec}: {n}: printed mark {m!r}, text {rm!r}" for (n, m), (_, rm) in zip(table, rule, strict=True) if m != rm]
    return out


# Appendix A prints no (A) here; 164.308(a)(3)(ii)(B) says (Addressable).
# The 2025 annual edition (govinfo) prints it the same way.
HIPAA_KNOWN = ["164.308(a)(3): workforce clearance procedure: printed mark '', text 'A'"]


def hipaa(out, now):
    data = fetch_gzip(HIPAA_ECFR)
    amended = json.loads(fetch_gzip(HIPAA_VERSIONS))["meta"]["latest_amendment_date"]
    root = ET.fromstring(data)  # nosec B314 - fixed-URL download, size-capped, expat >= 2.4.1 checked
    matrix = hipaa_matrix(root)
    reqs = hipaa_rule(root, matrix)
    if (differ := hipaa_agree(reqs, matrix)) != HIPAA_KNOWN:
        sys.exit(f"hipaa: the rule's text and its Appendix A differ: {differ}")
    prov = {"source": HIPAA_ECFR, "retrieved_utc": now, "sha256": hashlib.sha256(data).hexdigest(),
            "text_in_force_on": HIPAA_DATE, "upstream_last_modified": amended}
    write(f"{out}/90-hipaa-security.yaml",
          {"id": "hipaa-security", "name": "HIPAA Security Rule (45 CFR 164 Subpart C)", "version": f"eCFR {HIPAA_DATE}",
           "granularity": "standards and implementation specifications, 164.308 to 164.316", "source": HIPAA_ECFR},
          reqs, prov | {
              "titles": "the rule's headings. (Required)/(Addressable) is its own mark on a specification (164.306(d));",
              "marks": "on a standard it is Appendix A's (R). A standard with no mark carries none in either place;"
                       " 164.306(c) makes every standard binding",
              "omitted": "164.302, 164.304, 164.306 and 164.318 (scope, definitions, general rules, dates) state no standard"})
    path = f"{out}/../references/hipaa-appendix-a.yaml"
    lines = ["# GENERATED by scripts/compliance/import-frameworks.py - do not edit by hand."]
    lines += [f"# {k}: {v}" for k, v in prov.items()]
    lines += ["# Appendix A to Subpart C of Part 164, Security Standards: Matrix, as printed.",
              "# mark: R = Required, A = Addressable, empty = the table prints none. It has",
              "# no rows for 164.314 and 164.316.",
              "standards:"]
    for group, name, sec, specs in matrix:
        lines.append(f"  - {{safeguards: {q(group)}, section: {q(sec)}, standard: {q(name)}, specifications: ["
                     + ", ".join(f"{{name: {q(n)}, mark: {q(m)}}}" for n, m in specs) + "]}")
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(lines) + "\n")
    print(f"{path}: {len(matrix)} standards")


if __name__ == "__main__":
    main()
