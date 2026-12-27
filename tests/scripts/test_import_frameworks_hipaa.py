# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/compliance/import-frameworks.py reads the HIPAA Security Rule from eCFR's XML: ids and
marks come from the paragraphs, and a disagreement with the rule's own Appendix A stops the import.
The fixture has eCFR's layout and invented headings. No network."""
import gzip
import importlib.util
import io
import json
import pathlib

import pytest

ROOT = pathlib.Path(__file__).resolve().parents[2]

XML = """<DIV6 N="C">
<DIV8 N="164.306"><P>(d) <I>Implementation specifications.</I> Shown as (Required) or (Addressable).</P></DIV8>
<DIV8 N="164.308"><P>(a) An entity must:</P>
<P>(1)(i) <I>Standard: First thing.</I> Do it.</P>
<P>(ii) <I>Implementation specifications:</I></P>
<P>(A) <I>Workforce clearance procedure (Addressable).</I> Text of (a)(1).</P>
<P>(B) <I>Second parts (Required).</I> Text.</P>
<P>(2) <I>Standard: Lone thing.</I> Text.</P>
<P>(b)(1) <I>Contracts.</I> Text.</P>
<P>(3) <I>Implementation specifications: Written contract (Required).</I> Text.</P></DIV8>
<DIV8 N="164.316"><P>(a) <I>Standard: Extra.</I> Text.</P></DIV8>
<DIV9 N="Appendix A to Subpart C of Part 164"><TABLE>
<TR><TH>Standards</TH><TH>Sections</TH><TH>Specifications</TH></TR>
<TR><TD colspan="3"><strong>Technical Safeguards</strong> (see 164.312)</TD></TR>
<TR><TD>First Thing</TD><TD>164.308(a)(1)</TD><TD>Workforce Clearance Procedure (A)</TD></TR>
<TR><TD> </TD><TD/><TD>Second Part (R)</TD></TR>
<TR><TD>Lone Thing</TD><TD>164.308(a)(2)</TD><TD>(R)</TD></TR>
<TR><TD>Contracts</TD><TD>164.308(b)(1)</TD><TD>Written Contract (R)</TD></TR>
</TABLE></DIV9></DIV6>"""


@pytest.fixture(scope="module")
def imp():
    spec = importlib.util.spec_from_file_location("import_frameworks", ROOT / "scripts" / "compliance" / "import-frameworks.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def read(imp, xml):
    root = imp.ET.fromstring(xml)
    matrix = imp.hipaa_matrix(root)
    reqs = imp.hipaa_rule(root, matrix)
    return reqs, imp.hipaa_agree(reqs, matrix)


def test_reads_ids_and_marks(imp):
    reqs, differ = read(imp, XML)
    assert reqs == [
        ("164.308(a)(1)", "Standard: First thing"),
        ("164.308(a)(1)(ii)(A)", "Workforce clearance procedure (Addressable)"),
        ("164.308(a)(1)(ii)(B)", "Second parts (Required)"),
        ("164.308(a)(2)", "Standard: Lone thing (Required)"),
        ("164.308(b)(1)", "Standard: Contracts"),
        ("164.308(b)(3)", "Written contract (Required)"),
        ("164.316(a)", "Standard: Extra"),
    ]
    assert differ == []


@pytest.mark.parametrize("old,new", [
    ("Second Part (R)", "Second Part (A)"),
    ("Second Part (R)", "Second Part"),
    ("Second Part (R)", "Other Part (R)"),
    ("<TR><TD> </TD><TD/><TD>Second Part (R)</TD></TR>", ""),
    ("Lone Thing", "Another Thing"),
    ("164.308(a)(2)</TD>", "164.308(a)(9)</TD>"),
])
def test_a_disagreement_is_reported(imp, old, new):
    assert old in XML
    assert len(read(imp, XML.replace(old, new))[1]) == 1


def test_a_mark_outside_a_heading_stops_the_import(imp):
    with pytest.raises(SystemExit, match="marks in the text"):
        read(imp, XML.replace("Text of (a)(1).", "Also (Required) here."))


def test_import_refuses_an_unknown_disagreement(imp, monkeypatch, tmp_path):
    meta = json.dumps({"meta": {"latest_amendment_date": "2020-01-01"}}).encode()
    monkeypatch.setattr(imp, "fetch_gzip", lambda url: meta if "versions" in url else XML.encode())
    with pytest.raises(SystemExit, match="Appendix A differ"):
        imp.hipaa(str(tmp_path), "now")
    assert not list(tmp_path.iterdir())


class Reply(io.BytesIO):
    def __init__(self, body):
        super().__init__(gzip.compress(body))
        self.headers = {"Content-Encoding": "gzip"}


def test_fetch_is_generic_and_bounded(imp, monkeypatch):
    seen = []
    monkeypatch.setattr(imp, "MAX_BYTES", 1024)

    def answer(body):
        monkeypatch.setattr(imp.urllib.request, "urlopen", lambda req, timeout: seen.append(req) or Reply(body))

    answer(b"x" * 1024)
    assert imp.fetch_gzip(imp.HIPAA_ECFR) == b"x" * 1024
    assert "unheaded" not in str(seen[0].header_items()).lower() + seen[0].full_url
    answer(b"x" * 1025)
    with pytest.raises(SystemExit):
        imp.fetch_gzip(imp.HIPAA_ECFR)


def test_every_download_sends_the_generic_name(imp, monkeypatch):
    seen = []
    monkeypatch.setattr(imp.urllib.request, "urlopen", lambda req, timeout: seen.append(req) or Reply(b"x"))
    for url in (imp.CSF_REFS_XLSX, imp.FEDRAMP_XLSX, imp.CIS_UBUNTU2404, imp.OSCAL):
        assert imp.fetch(url)
    imp.fetch_gzip(imp.HIPAA_ECFR)
    # NIST's CPRT refuses urllib's own name, so there must be one.
    assert {r.get_header("User-agent") for r in seen} == {"compliance-catalog-import/1.0"}
    assert not [r.full_url for r in seen if "unheaded" in str(r.header_items()).lower() + r.full_url]
