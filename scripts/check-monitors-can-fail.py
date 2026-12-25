#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""check-monitors-can-fail.py: a monitor that cannot fail is no monitor (ADR-116 R4).

scripts/check-monitors-can-fail.sh runs this. Rule files and promtool test
files are read as YAML, the way Prometheus and promtool read them, never as
text: a comment, a quote, an alias or the order of keys changes nothing.

  1. Every alert in monitoring/prometheus/rules/*.yml and in each module's
     rules has a case in its own tests/ that expects it to FIRE: an
     alert_rule_test with that alertname whose exp_alerts is a list with
     something in it. An empty list, a missing one and a comment are all "no
     alert expected": a quiet case, which a rule that cannot fire passes too.
  2. Every alert cmd/warden can generate has such a case on the fixtures
     (cmd/warden/testdata/rules/tests): the tree's own registry has no row
     for some of them.
  3. Every generated rule of form over (ExpectedSeriesOver) carries an
     expression a person wrote in the registry: each has a firing case of its
     own, one whose exp_labels.signal is the row's.
  4. Every evaluator pkg/expectations/evaluators.go names can be provoked:
       InStack   the alert has a firing case (1 or 2)
       InWarden  func <name>( is in cmd/warden/*_test.go
       InCI      the script exists and check-gates-can-fail.sh provokes it
       InMailer  a test of cmd/alert-mailer names it
     or it stands in docs/policy/monitors-unprovoked.txt. That list only
     shrinks: it is held to STILL_TO_BUILD below, name for name. A line that
     is not there fails, so a new evaluator cannot be excused by a new line,
     nor an old one again after its line went. A name whose evaluator can be
     provoked now fails too: the phase that builds one takes the name out of
     the list and out of STILL_TO_BUILD in the same commit.

Nothing else is excused.

  MONITORS_RULES_DIR  check this one rules directory only (1 and 3)
  MONITORS_ROOT       the tree to check (default: the repository this file is in)

Exit 0 every monitor can fail, 1 one cannot, 2 the check itself could not run.
Standard library and PyYAML only, as scripts/gen-prom-keep-list.py.
"""

import os
import pathlib
import re
import sys

import yaml

# What a later phase of S-MONITOR-MONITORS builds. Only ever made shorter.
STILL_TO_BUILD = (
    "TestProvoke_Scrape", "TestProvoke_Unit", "TestProvoke_Container", "TestProvoke_Timer", "TestProvoke_File",
    "TestProvoke_Ready", "TestProvoke_Page", "TestProvoke_LogSource", "TestProvoke_Job",   # Phase 4, the warden
    "unheaded_beat_state",                    # Phase 5, the mailer's judgement of a beat
    "DeliveryReceiptMissing",                 # Phase 6, the receipt of an accepted mail
    "scripts/check-artifact-freshness.sh",    # Phase 7, generated documents
)

ROOT = pathlib.Path(os.environ.get("MONITORS_ROOT") or pathlib.Path(__file__).resolve().parent.parent)
TABLE = "pkg/expectations/evaluators.go"
GENERATOR = "cmd/warden/rules.go"
FIXTURES = "cmd/warden/testdata/rules"
UNPROVOKED = "docs/policy/monitors-unprovoked.txt"
OVER = "ExpectedSeriesOver"

failures = []


def bad(text):
    failures.append(text)
    print(f"[FAIL] {text}", file=sys.stderr)


class Unreadable(Exception):
    pass


def load(path):
    try:
        return yaml.safe_load(path.read_text()) or {}
    except (OSError, yaml.YAMLError) as e:
        raise Unreadable(f"{path}: {e}") from e


def rules_of(directory):
    """Every alerting rule of the rule files directly in directory."""
    out = []
    for f in sorted(directory.glob("*.yml")):
        doc = load(f)
        for group in doc.get("groups") or []:
            for rule in (group or {}).get("rules") or []:
                if isinstance(rule, dict) and rule.get("alert"):
                    out.append(rule)
    return out


def firing_cases(directory):
    """(alertname, signals) of every case in directory/tests that expects an alert."""
    out = []
    for f in sorted((directory / "tests").glob("*_test.yml")):
        doc = load(f)
        for test in doc.get("tests") or []:
            for case in (test or {}).get("alert_rule_test") or []:
                expected = (case or {}).get("exp_alerts")
                if not isinstance(expected, list) or not expected:
                    continue  # nothing expected: a quiet case
                signals = set()
                for alert in expected:
                    labels = (alert or {}).get("exp_labels") or {}
                    if labels.get("signal"):
                        signals.add(str(labels["signal"]))
                out.append((str(case.get("alertname")), signals))
    return out


def check_dir(directory, label):
    """1 and 3 for one rules directory; returns the number of alert names."""
    rules = rules_of(directory)
    cases = firing_cases(directory)
    fired = {name for name, _ in cases}
    names = sorted({str(r["alert"]) for r in rules})
    if not names:
        bad(f"{label}: no alert found in {directory}/*.yml; refusing to pass on nothing")
    for name in names:
        if name not in fired:
            bad(f"{label}: alert {name} has no test that fires it (an alert_rule_test in {directory}/tests with alertname: {name} and an exp_alerts that is not empty)")
    over_fired = set().union(*[signals for name, signals in cases if name == OVER]) if cases else set()
    for rule in rules:
        if rule["alert"] != OVER:
            continue
        signal = str((rule.get("labels") or {}).get("signal", ""))
        if signal not in over_fired:
            bad(f"{label}: {signal} has its own expression (form over) and no test fires it: a case in {directory}/tests with alertname: {OVER} whose exp_labels.signal is {signal}")
    return len(names)


def main():
    only = os.environ.get("MONITORS_RULES_DIR")
    if only:
        directory = pathlib.Path(only)
        if not directory.is_dir():
            print(f"[FAIL] MONITORS_RULES_DIR {only} is no directory", file=sys.stderr)
            return 2
        n = check_dir(directory, only)
        if failures:
            return 1
        print(f"[PASS] monitors can fail: {n} alerts in {only} each have a test that fires them")
        return 0

    checked = check_dir(ROOT / "monitoring/prometheus/rules", "platform")
    module_dirs = sorted(d for d in ROOT.glob("modules/*/prometheus/rules") if d.is_dir())
    for d in module_dirs:
        checked += check_dir(d, f"module {d.parts[-3]}")

    # 2: what the generator can make, on the fixtures.
    generated = sorted(set(re.findall(r'^\talert[A-Za-z]* *= *"([A-Za-z]+)"$', (ROOT / GENERATOR).read_text(), re.M)))
    if not generated:
        print(f"[FAIL] no alert name found in {GENERATOR}; this check reads its const block", file=sys.stderr)
        return 2
    fixture_fired = {name for name, _ in firing_cases(ROOT / FIXTURES)}
    for name in generated:
        if name not in fixture_fired:
            bad(f"cmd/warden can generate {name} and no test under {FIXTURES}/tests fires it")

    # 4: the evaluators of the registry.
    all_fired = set(fixture_fired)
    for d in [ROOT / "monitoring/prometheus/rules", *module_dirs]:
        all_fired |= {name for name, _ in firing_cases(d)}
    evaluators = sorted(set(re.findall(r'\{(In[A-Za-z]+), "([^"]+)"', (ROOT / TABLE).read_text())))
    if not evaluators:
        print(f"[FAIL] no evaluator found in {TABLE}; this check reads its table", file=sys.stderr)
        return 2
    list_file = ROOT / UNPROVOKED
    if not list_file.is_file():
        print(f"[FAIL] {UNPROVOKED} is missing; an empty list is a file with comments only", file=sys.stderr)
        return 2
    listed = []
    for line in list_file.read_text().splitlines():
        name = line.split("#", 1)[0].strip()
        if name:
            listed.append(name.split()[0])
    for name in sorted(set(listed)):
        if name not in STILL_TO_BUILD:
            bad(f"{UNPROVOKED} lists {name}, which was not on it: the list only shrinks. An evaluator that nothing provokes needs its test, not a line")
    for name in STILL_TO_BUILD:
        if name not in listed:
            bad(f"{name} is gone from {UNPROVOKED} and still in STILL_TO_BUILD of scripts/check-monitors-can-fail.py: take it out there too, in the same commit, so that it cannot come back")

    warden_tests = "".join(p.read_text() for p in sorted((ROOT / "cmd/warden").glob("*_test.go")))
    mailer_tests = "".join(p.read_text() for p in sorted((ROOT / "cmd/alert-mailer").glob("*_test.go")))
    meta_gate = (ROOT / "scripts/check-gates-can-fail.sh").read_text() if (ROOT / "scripts/check-gates-can-fail.sh").is_file() else ""
    names = set()
    for where, name in evaluators:
        names.add(name)
        if where == "InStack":
            can = name in all_fired
        elif where == "InWarden":
            can = re.search(rf"^func {re.escape(name)}\(", warden_tests, re.M) is not None
        elif where == "InCI":
            can = (ROOT / name).is_file() and re.search(rf"^{re.escape(pathlib.Path(name).stem)}\|", meta_gate, re.M) is not None
        elif where == "InMailer":
            can = f'"{name}"' in mailer_tests
        else:
            bad(f"{TABLE}: {name} is evaluated {where}, which this check does not know")
            continue
        if can and name in listed:
            bad(f"{name} can be provoked now: take it out of {UNPROVOKED} and of STILL_TO_BUILD (the list only shrinks)")
        elif not can and name not in listed:
            bad(f"{name} ({where}) is an evaluator of the registry and nothing provokes it: write its test; {UNPROVOKED} is for what a later phase builds, and takes no new line")
    for name in sorted(set(listed)):
        if name not in names:
            bad(f"{UNPROVOKED} lists {name}, which {TABLE} does not name: take the line out")

    if failures:
        return 1
    print(f"[PASS] monitors can fail: {checked} alerts and {len(generated)} generated ones each have a test that fires them; "
          f"{len(evaluators)} evaluators, {len(set(listed))} still to be built ({UNPROVOKED})")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Unreadable as e:
        print(f"[FAIL] {e}: a file this check cannot read is no pass", file=sys.stderr)
        sys.exit(2)
