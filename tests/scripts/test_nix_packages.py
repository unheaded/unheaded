# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""What can be held about the nix files without nix: a Go package's source has a
go.mod and the command it names, the same the root Dockerfile builds; no file
names a Go that go.mod refuses; no password or key is written in a file, since
all of it ends in the world-readable store; and a unit has no more rights than
its twin in deploy/systemd."""
import re
import subprocess
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
PACKAGES = REPO / "nix/packages"
# services/developer was removed; nothing imports its package (the sweep's report).
NO_SOURCE = {"developer.nix"}


def code(path):
    """The file without its comments."""
    return "\n".join(line.split("#", 1)[0] for line in path.read_text(encoding="utf-8").splitlines())


def nix_files():
    out = subprocess.run(["git", "-C", str(REPO), "ls-files", "*.nix"], capture_output=True, text=True, check=True).stdout
    files = [REPO / f for f in out.split()]
    assert len(files) > 50, "the list of nix files is not being read"
    return files


def go_packages():
    out = [p for p in sorted(PACKAGES.glob("*.nix")) if p.name not in NO_SOURCE | {"go-service.nix"}]
    assert len(out) == 5, out
    return out


def test_a_go_packages_source_is_a_module():
    src = re.search(r"\bsrc = (?:lib\.cleanSource )?([^\s;]+);", code(PACKAGES / "go-service.nix"))[1]
    assert (PACKAGES / src / "go.mod").is_file()
    for p in go_packages():
        assert "import ./go-service.nix" in code(p), p.name
        assert "src =" not in code(p), p.name


def test_a_go_package_builds_a_command_the_dockerfile_builds():
    built = set(re.findall(r"-o /build/bin/\S+ \./(\S+)", (REPO / "Dockerfile").read_text(encoding="utf-8")))
    for p in go_packages():
        command = re.search(r'command = "([^"]+)"', code(p))[1]
        assert (REPO / command / "main.go").is_file(), p.name
        assert command in built, p.name


def test_no_file_names_a_go_older_than_go_mod():
    need = tuple(map(int, re.search(r"^go (\d+)\.(\d+)", (REPO / "go.mod").read_text(encoding="utf-8"), re.MULTILINE).groups()))
    old = [f"{f.relative_to(REPO)}: {m[0]}" for f in nix_files()
           for m in re.finditer(r"\b(?:go_|buildGo)(\d)_?(\d+)", code(f)) if (int(m[1]), int(m[2])) < need]
    assert old == []


def test_no_secret_is_written_in_a_nix_file():
    """A literal password or key, as a value or as an option's default."""
    found = []
    for f in nix_files():
        text = code(f)
        for m in re.finditer(r'\b(\w*(?:password|secret_key|secretkey|token))\s*=\s*"(?!\$__file\{)([^"]+)"', text, re.IGNORECASE):
            found.append(f"{f.relative_to(REPO)}: {m[1]}")
        for m in re.finditer(r"\b(\w*(?:password|secretkey|token)) = (?:lib\.)?mkOption \{(.*?)\n    \};", text, re.IGNORECASE | re.DOTALL):
            if re.search(r'default = "[^"]+"', m[2]):
                found.append(f"{f.relative_to(REPO)}: {m[1]}'s default")
    assert found == []


def test_the_daemon_has_no_more_rights_than_its_twin():
    twin = (REPO / "deploy/systemd/unheaded-daemon.service").read_text(encoding="utf-8")
    assert re.search(r"^CapabilityBoundingSet=$", twin, re.MULTILINE) and "NoNewPrivileges=yes" in twin
    unit = code(REPO / "nixos/modules/services/unheaded-daemon.nix")
    assert "CAP_" not in unit
    # An empty list writes no line, and no line is every capability.
    assert re.search(r'CapabilityBoundingSet = \[ "" \];', unit)
    assert re.search(r"NoNewPrivileges = true;", unit)
    assert "/sys/kernel" not in unit


def test_zhends_unit_asks_for_no_watchdog_zhend_does_not_feed():
    feeds = any("WATCHDOG=1" in p.read_text(encoding="utf-8") for p in (REPO / "crates/zhend/src").rglob("*.rs"))
    assert feeds or "WatchdogSec" not in code(REPO / "crates/zhend/nix/module.nix")


def test_zhends_data_directory_exists_before_its_unit():
    unit = code(REPO / "crates/zhend/nix/module.nix")
    assert "ReadWritePaths = [ cfg.dataDir ]" in unit
    assert re.search(r'"d \$\{cfg\.dataDir\} 0700 ', unit)


def test_the_units_that_make_keys_keep_them_to_themselves():
    """openssl writes the CA's key before its chmod, and the request and the
    extensions have fixed names in /tmp."""
    text = code(REPO / "nix/modules/tls.nix")
    for unit in ("unheaded-ca-init", "unheaded-cert-generate"):
        config = re.search(rf'systemd\.services\."{unit}" = \{{.*?serviceConfig = \{{(.*?)\}};', text, re.DOTALL)[1]
        assert 'UMask = "0077";' in config, unit
        assert "PrivateTmp = true;" in config, unit
