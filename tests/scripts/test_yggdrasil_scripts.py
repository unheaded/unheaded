# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The image provisioners and checks of nix/yggdrasil fail when a step of them
did not happen. A copy of each provisioner runs with its absolute paths moved
into a temporary tree and stubs first on PATH: it changes nothing of the host."""
import json
import os
import pathlib
import re
import shutil
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
YGG = REPO / "nix/yggdrasil"
KEY = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4f t@example.invalid\n"


class Image:
    def __init__(self, tmp):
        self.root, self.bin, self.log = tmp / "root", tmp / "bin", tmp / "log"
        self.tmp = tmp
        self.bin.mkdir()
        for d in ("home/yggdrasil", "etc/ssh/sshd_config.d", "etc/sudoers.d", "etc/modprobe.d", "etc/sysctl.d", "etc/audit/rules.d", "etc/pam.d", "var/log", "root", "tmp"):
            (self.root / d).mkdir(parents=True)
        for n in ("etc/ssh/sshd_config", "etc/passwd", "etc/group"):
            (self.root / n).touch()
        for n in ("systemctl", "sysctl", "apt-get", "chown", "sshd", "quilt", "sudo", "ssh", "docker"):
            self.stub(n, f'echo "{n} $*" >>"$LOG"')
        self.stub("install", 'mkdir -p "${@: -1}"')

    def stub(self, name, body):
        (self.bin / name).write_text(f"#!/bin/bash\n{body}\n", encoding="utf-8")
        (self.bin / name).chmod(0o755)

    def run(self, name, **env):
        text = (YGG / "provisioners" / name).read_text(encoding="utf-8")
        text = re.sub(r"(?<![\w./}\"$])/(home|etc|var|root|tmp|opt)(?=[/\s\"]|$)", rf"{self.root}/\1", text, flags=re.MULTILINE)
        text = text.replace('"/etc', f'"{self.root}/etc').replace("\ncd /\n", f"\ncd {self.root}\n")
        copy = self.tmp / name
        copy.write_text(text, encoding="utf-8")
        e = dict(os.environ, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", LOG=str(self.log), **env)
        return subprocess.run(["bash", str(copy)], env=e, capture_output=True, text=True, check=False, timeout=30)

    def logged(self):
        return self.log.read_text(encoding="utf-8") if self.log.exists() else ""


@pytest.fixture
def image(tmp_path):
    return Image(tmp_path)


@pytest.mark.parametrize("curl,ok", [(f"printf %s '{KEY}'", True), ("exit 22", False), ("printf '<html>'", False), (":", False)])
def test_no_image_without_a_login_key(image, curl, ok):
    image.stub("curl", f'exec >"${{@: -1}}"; {curl}')
    p = image.run("01-ssh-and-sudo.sh")
    assert (p.returncode == 0) == ok, p.stdout + p.stderr
    assert ("systemctl restart ssh" in image.logged()) == ok
    assert ok or "FAIL:" in p.stdout


@pytest.mark.parametrize("name", ["01-ssh-and-sudo.sh", "05-cis-hardening.sh"])
def test_sshd_is_not_restarted_on_a_bad_config(image, name):
    image.stub("curl", f"printf %s '{KEY}' >\"${{@: -1}}\"")
    image.stub("sshd", "exit 255")
    assert image.run(name).returncode != 0
    assert "restart ssh" not in image.logged()


def test_a_dead_client_is_dropped(image):
    """ClientAliveCountMax 0 turns the check off since OpenSSH 8.2. (An idle
    client that answers stays, whatever the number.)"""
    assert image.run("05-cis-hardening.sh").returncode == 0
    conf = (image.root / "etc/ssh/sshd_config.d/cis-yggdrasil.conf").read_text(encoding="utf-8")
    assert int(re.search(r"^ClientAliveCountMax (\d+)$", conf, re.MULTILINE)[1]) > 0


def overlay(image, series, inserted=1):
    d = image.tmp / "patches"
    d.mkdir()
    if series is not None:
        (d / "series").write_text(series, encoding="utf-8")
    image.stub("diffstat", f"echo INSERTED,DELETED,MODIFIED,FILENAME; echo {inserted},0,0,f")
    return image.run("02-apply-overlay.sh", OVERLAY_PATCHES_DIR=str(d))


@pytest.mark.parametrize("series", [None, "", "# only a comment\n\n"])
def test_no_image_without_its_patches(image, series):
    p = overlay(image, series)
    assert p.returncode == 1 and "FAIL:" in p.stdout
    assert "quilt push" not in image.logged()


def test_overlay_applies_and_counts(image):
    p = overlay(image, "# comment\n\na.patch\nb.patch\n", 2)
    assert p.returncode == 0 and "2 patches, 4 LOC" in p.stdout, p.stdout + p.stderr


def test_added_lines_count_against_the_budget(image):
    p = overlay(image, "a.patch\n", 5001)
    assert p.returncode == 1 and "budget (5000)" in p.stdout


LYNIS = 'printf "%s\\n" "$REPORT" >"$DAT"'


def lynis(image, report, body=LYNIS):
    for n in ("etc/modprobe.d/cis-cramfs.conf", "etc/sysctl.d/cis-aslr.conf", "etc/sysctl.d/cis-network.conf", "etc/audit/rules.d/cis-yggdrasil.rules",
              "etc/ssh/sshd_config.d/cis-yggdrasil.conf", "etc/pam.d/common-password-cis", "etc/issue", "etc/issue.net"):
        (image.root / n).touch()
    image.stub("lynis", body)
    return image.run("07-lynis-gate.sh", REPORT=report, DAT=str(image.root / "var/log/lynis-report.dat"))


def test_lynis_gate_writes_its_result(image):
    p = lynis(image, "hardening_index=93")
    assert p.returncode == 0, p.stdout + p.stderr
    got = json.loads((image.root / "var/lib/yggdrasil/cis-benchmark.json").read_text(encoding="utf-8"))
    assert got["lynis_hardening_score"] == 93 and got["score_percent"] == 100


def test_lynis_gate_says_why(image):
    p = lynis(image, "suggestion[]=AUTH-1|do x\nhardening_index=60")
    assert p.returncode == 1 and "do x" in p.stdout
    p = lynis(image, "nothing")
    assert p.returncode == 1 and "could not extract" in p.stdout


def test_an_older_audit_does_not_answer(image):
    (image.root / "var/log/lynis-report.dat").write_text("hardening_index=99\n", encoding="utf-8")
    p = lynis(image, "", body="exit 1")
    assert p.returncode == 1 and "could not extract" in p.stdout


@pytest.fixture
def tree(tmp_path):
    t = tmp_path / "ygg"
    shutil.copytree(YGG, t)
    return t


def check(tree, name):
    return subprocess.run(["bash", str(tree / "scripts" / name)], capture_output=True, text=True, check=False, timeout=30, cwd="/")


@pytest.mark.parametrize("d", ["patches", "upc"])
def test_series_and_patches_agree(tree, d):
    assert check(tree, "yggdrasil-verify-overlay.sh").returncode == 0
    series = tree / "overlay" / d / "series"
    text = series.read_text(encoding="utf-8")
    for bad in (text + "0099-missing.patch\n", text.rstrip("\n").rsplit("\n", 1)[0] + "\n", "# none\n"):
        series.write_text(bad, encoding="utf-8")
        p = check(tree, "yggdrasil-verify-overlay.sh")
        assert p.returncode == 1 and f"overlay/{d}/series" in p.stdout, bad


def test_anchor_without_a_codename_says_so(tree):
    assert check(tree, "yggdrasil-verify-anchor.sh").returncode == 0
    nix = tree / "anchor.nix"
    nix.write_text(re.sub(r"^\s*codename.*\n", "", nix.read_text(encoding="utf-8"), flags=re.MULTILINE), encoding="utf-8")
    p = check(tree, "yggdrasil-verify-anchor.sh")
    assert p.returncode == 1 and "missing codename" in p.stdout


def pack(tree, **env):
    work = tree.parent / "work"
    img = work / "build/yggdrasil-amd64"
    img.mkdir(parents=True, exist_ok=True)
    (img / "x.iso").write_bytes(b"iso")
    p = subprocess.run(["bash", str(tree / "scripts/yggdrasil-build-evidence-pack.sh")], cwd=work, capture_output=True, text=True, check=False, timeout=30,
                       env=dict(os.environ, **env))
    return p, list((work / "build").glob("*.tar.gz"))


def test_the_pack_names_the_anchor_it_was_built_on(tree):
    nix = tree / "anchor.nix"
    nix.write_text(nix.read_text(encoding="utf-8").replace('codename = "bookworm"', 'codename = "trixie"'), encoding="utf-8")
    p, packs = pack(tree)
    assert p.returncode == 0 and len(packs) == 1, p.stderr
    text = subprocess.run(["tar", "-xzOf", str(packs[0]), "manifest/manifest.yaml"], capture_output=True, text=True, check=True).stdout
    assert 'release_codename: "trixie"' in text and 'release_version: "TBD"' in text and "patch_count: 3" in text


def test_placeholders_are_not_signed(tree):
    """The manifest says 0 CVEs and CIS 95 of an image nobody scanned."""
    signer = tree.parent / "signer"
    signer.write_text('#!/bin/sh\necho "$*" >>"$0.log"\nwhile [ $# -gt 1 ]; do [ "$1" = --out ] && echo s >"$2"; shift; done\n', encoding="utf-8")
    signer.chmod(0o755)
    p, packs = pack(tree, YGGDRASIL_BUILD_KEY="/nonexistent/seed", YGGDRASIL_EVIDENCE=str(signer))
    assert p.returncode == 1 and "not signing" in p.stderr
    assert not packs and not pathlib.Path(f"{signer}.log").exists()
