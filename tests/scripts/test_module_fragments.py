# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The platform's monitoring files name nothing of Zhen's; Zhen's rules,
scrape jobs and health targets live in modules/zhen and are read through the
module globs only while the switch is on (ADR-149)."""
import pathlib
import re

import yaml

REPO = pathlib.Path(__file__).resolve().parents[2]
MODULE = REPO / "modules/zhen"

PLATFORM_FILES = [
    "monitoring/prometheus/prometheus.yml",
    "config/victoria/scrape.yml",
    "config/dashboard/services.txt",
    "config/akira/akira.yaml",
    "configs/akira-west.yaml",
]


def code_lines(path):
    """Lines with any # comment removed (a # inside a quoted value is rare in
    these files and never next to a Zhen name), without two things that need no
    module: the generated keep lists (scripts/gen-prom-keep-list.py keeps a
    series a module's rule reads through a platform's job; without the module it
    names a series nobody sends) and a rule's link to a wiki page."""
    generated = False
    for n, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        if "# BEGIN rule-series" in line or "# END rule-series" in line:
            generated = "# BEGIN" in line
        if not generated and not re.match(r'\s*runbook_url: "wiki/', line):
            yield n, line.split("#", 1)[0]


def test_platform_files_name_no_zhen():
    files = [REPO / f for f in PLATFORM_FILES]
    files += sorted((REPO / "monitoring/prometheus/rules").glob("*.yml"))
    found = []
    for f in files:
        for n, line in code_lines(f):
            if re.search(r"zhen|llama", line, re.IGNORECASE):
                found.append(f"{f.relative_to(REPO)}:{n}: {line.strip()}")
    assert not found, "\n".join(found)


def test_code_lines_skips_only_those_two(tmp_path):
    f = tmp_path / "x.yml"
    f.write_text("a: zhen1\n# BEGIN rule-series\nb: zhen2\n# END rule-series\nc: zhen3 # zhen4\n"
                 '  runbook_url: "wiki/Zhen-Audit.md"\n  runbook_url: "runbooks/zhen5.yaml"\n', encoding="utf-8")
    assert re.findall(r"zhen\d", "\n".join(line for _, line in code_lines(f))) == ["zhen1", "zhen3", "zhen5"]


def test_every_fragment_exists():
    manifest = yaml.safe_load((MODULE / "module.yaml").read_text(encoding="utf-8"))
    assert manifest["fragments"]
    for rel in manifest["fragments"]:
        assert (MODULE / rel).is_file(), rel


def test_scrape_fragments_shape():
    # Prometheus's scrape_config_files: a file with only scrape_configs:.
    prom, victoria = (sorted(MODULE.glob(f"{d}/scrape/*.yml")) for d in ("prometheus", "victoria"))
    assert prom and victoria
    for f in prom:
        doc = yaml.safe_load(f.read_text(encoding="utf-8"))
        assert set(doc) == {"scrape_configs"}, f
        jobs = doc["scrape_configs"]
        assert jobs and all(j["job_name"].startswith("zhen") for j in jobs), f
    # VictoriaMetrics's scrape_config_files: a bare list of scrape configs.
    for f in victoria:
        jobs = yaml.safe_load(f.read_text(encoding="utf-8"))
        assert isinstance(jobs, list) and jobs, f
        assert all(j["job_name"].startswith("zhen") for j in jobs), f


def test_platform_reads_module_globs():
    # Prometheus reads the flat directories scripts/modules/module-fragments.sh
    # fills (<module>.<file>); VictoriaMetrics reads each module's own tree.
    prom = yaml.safe_load((REPO / "monitoring/prometheus/prometheus.yml").read_text(encoding="utf-8"))
    assert "/etc/unheaded-modules/_prometheus/rules/*.yml" in prom["rule_files"]
    assert "/etc/unheaded-modules/_prometheus/scrape/*.yml" in prom["scrape_config_files"]
    vm = yaml.safe_load((REPO / "config/victoria/scrape.yml").read_text(encoding="utf-8"))
    assert "/etc/unheaded-modules/*/victoria/scrape/*.yml" in vm["scrape_config_files"]


def test_prometheus_globs_only_in_the_last_path_component():
    # Prometheus refuses the whole config ("invalid rule file path") when a
    # rule_files or scrape_config_files entry has a wildcard in a directory.
    # The 2026-11-18 defect: '/etc/unheaded-modules/*/prometheus/rules/*.yml'.
    # scripts/check-prometheus-rules.sh proves it with promtool; this is the
    # same rule without a container.
    prom = yaml.safe_load((REPO / "monitoring/prometheus/prometheus.yml").read_text(encoding="utf-8"))
    paths = prom["rule_files"] + prom["scrape_config_files"]
    assert not [p for p in paths if "*" in p.rsplit("/", 1)[0]], paths
