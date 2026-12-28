# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/fuzz-go-targets.sh fuzzes every target of the default build, names
those behind a build tag, and loses none of either in silence. The real go
lists and builds a small module; nothing is fuzzed for longer than one input."""
import os
import shutil
import subprocess
from pathlib import Path

import pytest

TOOL = Path(__file__).resolve().parents[2] / "scripts/fuzz-go-targets.sh"
FUZZ = "package {pkg}\n\nimport \"testing\"\n\nfunc {name}(f *testing.F) {{ f.Fuzz(func(t *testing.T, b []byte) {{ {body} }}) }}\n"


class Mod:
    def __init__(self, root):
        self.root = root
        (root / "scripts").mkdir(parents=True)
        shutil.copy(TOOL, root / "scripts")
        self.write("go.mod", "module m\n\ngo 1.26\n")
        self.write("plain/a_test.go", FUZZ.format(pkg="plain", name="FuzzPlain", body=""))
        subprocess.run(["git", "init", "-q"], cwd=root, check=True)

    def write(self, path, text):
        p = self.root / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")

    def run(self):
        subprocess.run(["git", "add", "-A"], cwd=self.root, check=True)
        p = subprocess.run([str(self.root / "scripts/fuzz-go-targets.sh")], capture_output=True, text=True, check=False, timeout=300,
                           env=dict(os.environ, FUZZ_TIME="1x", GOFLAGS="", GOWORK="off"))
        return p.returncode, p.stdout + p.stderr


@pytest.fixture
def mod(tmp_path):
    return Mod(tmp_path / "m")


def tagged(mod):
    mod.write("db/a.go", "package db\n")
    mod.write("db/b_test.go", "//go:build wellint\n\n" + FUZZ.format(pkg="db", name="FuzzRow", body=""))


def test_a_target_behind_a_tag_that_a_script_fuzzes_is_named(mod):
    tagged(mod)
    mod.write("scripts/db.sh", "go test -tags wellint -fuzz '^FuzzRow$' ./db\n")
    rc, out = mod.run()
    assert rc == 0 and "Not in this build: ./db :: FuzzRow (//go:build wellint)" in out and "All 1 fuzz targets passed" in out, out


def test_a_target_behind_a_tag_that_nothing_fuzzes_fails(mod):
    tagged(mod)
    rc, out = mod.run()
    assert rc == 1 and "::error::./db :: FuzzRow is behind a build tag" in out, out


def test_a_finding_and_a_package_that_does_not_build_fail(mod):
    mod.write("bad/a_test.go", FUZZ.format(pkg="bad", name="FuzzBad", body="t.Fatal(1)"))
    mod.write("broken/a_test.go", FUZZ.format(pkg="broken", name="FuzzBroken", body="nonsense"))
    rc, out = mod.run()
    assert rc == 1 and "Fuzz failure in ./bad :: FuzzBad" in out and "go test -list failed for ./broken" in out, out


def test_no_target_is_no_pass(mod):
    shutil.rmtree(mod.root / "plain")
    rc, out = mod.run()
    assert rc == 1 and "refusing to pass vacuously" in out, out
