# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The two-host scripts read in the ADR-090 sweep of 2026-12-26: scripts/wireguard,
scripts/three-crowns, scripts/firewall, scripts/bare-metal.

Each case is a fault that sweep found. Every program that would touch a host or the network is a
stub on PATH; the stubs write each call down."""
import json
import os
import pathlib
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
CRED = 'k"e\\y with space'  # what a curl config must have escaped


class Host:
    """A PATH of stubs. Each records its arguments in calls."""

    def __init__(self, tmp_path):
        self.dir = tmp_path
        self.bin = tmp_path / "bin"
        self.bin.mkdir()
        self.log = tmp_path / "calls"
        self.log.touch()
        (tmp_path / "tmp").mkdir()

    def stub(self, name, body=":"):
        p = self.bin / name
        p.write_text(f'#!/usr/bin/env bash\nprintf \'%s %s\\n\' {name} "$*" >>"{self.log}"\n{body}\n')
        p.chmod(0o755)

    def run(self, script, *args, **env):
        full = {**os.environ, "PATH": f"{self.bin}:{os.environ['PATH']}", "T": str(self.dir),
                "TMPDIR": str(self.dir / "tmp"), "HOME": str(self.dir), **env}
        return subprocess.run(["bash", str(REPO / script), *args], capture_output=True, text=True,
                              check=False, env=full, cwd=REPO, stdin=subprocess.DEVNULL, timeout=60)

    def calls(self):
        return self.log.read_text()


@pytest.fixture
def host(tmp_path):
    return Host(tmp_path)


# --- wireguard/setup-wireguard.sh --------------------------------------------

@pytest.fixture
def overlay(host):
    """West and east; WEST_WG/EAST_WG say who has wg0, PING says whether it carries, SSH_RC fails ssh."""
    host.stub("wg", 'case "$1" in genkey|genpsk) echo "SECRET-$RANDOM$RANDOM" | tee -a "$T/secrets" ;; pubkey) sed s/SECRET/PUB/ ;; esac')
    host.stub("ip", '[ "${WEST_WG:-}" = 1 ]')
    # Up again once wg-quick has run.
    host.stub("ping6", '[ "${PING:-0}" = 1 ] || [ -e "$T/deployed" ]')
    host.stub("sudo", 'case "$1 $2" in "test -e") exit 0 ;; "install -D") cp "$5" "$T/west.conf" ;; "wg-quick up") : >"$T/deployed" ;; esac')
    host.stub("ssh", 'rc="${SSH_RC:-0}"; [ "$rc" = 0 ] || exit "$rc"\n'
              'case "${!#}" in "ip link"*) [ "${EAST_WG:-}" = 1 ] ;; *"cat >"*) cat >"$T/east.conf" ;; esac')
    host.stub("scp")
    return host


SETUP = "scripts/wireguard/setup-wireguard.sh"


def changed(host):
    return [c for c in host.calls().splitlines()
            if any(w in c for w in ("wg-quick", "install", "cat >", "systemctl", "genkey", "scp"))]


def test_setup_changes_nothing_when_east_cannot_be_reached(overlay):
    p = overlay.run(SETUP, WEST_WG="1", PING="1", SSH_RC="255")
    assert p.returncode == 1 and "nothing changed" in p.stdout
    assert changed(overlay) == []


@pytest.mark.parametrize("fails,rc", [("sudo -n true", "1"), ("ip link", "255")])
def test_setup_changes_nothing_on_half_an_answer(overlay, fails, rc):
    """No sudo on east; and SSH lost between the first look and the second."""
    overlay.stub("ssh", f'case "${{!#}}" in "{fails}"*) exit {rc} ;; esac')
    p = overlay.run(SETUP, WEST_WG="1", PING="1")
    assert p.returncode == 1 and "nothing changed" in p.stdout
    assert changed(overlay) == []


def test_setup_leaves_a_working_overlay_alone(overlay):
    p = overlay.run(SETUP, WEST_WG="1", EAST_WG="1", PING="1")
    assert p.returncode == 0 and "nothing to do" in p.stdout
    assert changed(overlay) == []


def test_setup_keeps_the_keys_of_a_silent_overlay_unless_told(overlay):
    p = overlay.run(SETUP, WEST_WG="1", EAST_WG="1")
    assert p.returncode == 1 and "--redeploy" in p.stdout
    assert changed(overlay) == []
    p = overlay.run(SETUP, "--redeploy", WEST_WG="1", EAST_WG="1")
    assert p.returncode == 0, p.stdout + p.stderr
    assert (overlay.dir / "west.conf").exists()


def test_setup_deploys_and_leaves_no_key_behind(overlay):
    p = overlay.run(SETUP)
    assert p.returncode == 0, p.stdout + p.stderr
    secrets = (overlay.dir / "secrets").read_text().split()
    west, east = ((overlay.dir / f"{h}.conf").read_text() for h in ("west", "east"))
    assert len(secrets) == 3
    assert f"PrivateKey = {secrets[0]}\n" in west and f"PrivateKey = {secrets[1]}\n" in east
    assert all(f"PresharedKey = {secrets[2]}\n" in conf for conf in (west, east))
    assert list((overlay.dir / "tmp").iterdir()) == []
    assert "scp" not in overlay.calls()
    assert not [s for s in secrets if s in overlay.calls() + p.stdout + p.stderr]


# --- wireguard/verify-wireguard.sh -------------------------------------------

@pytest.mark.parametrize("loss,verdict,rc", [("0", "PASS", 0), ("5", "WARN", 0), ("10", "FAIL", 1), ("100", "FAIL", 1), (None, "FAIL", 1)])
def test_verify_judges_the_loss_as_a_number(host, loss, verdict, rc):
    line = f"10 packets transmitted, x received, {loss}% packet loss" if loss else "ping6: unreachable"
    for name in ("ping6", "ping"):
        host.stub(name, f"echo '{line}'")
    host.stub("ssh", f"case \"${{!#}}\" in ping6*) echo '{line}' ;; esac")
    for name in ("ip", "sudo", "tcpdump", "sleep"):
        host.stub(name)
    p = host.run("scripts/wireguard/verify-wireguard.sh")
    assert p.returncode == rc, p.stdout
    for way in ("WEST -> EAST", "EAST -> WEST"):
        assert f"{verdict}: {way}" in p.stdout


# --- three-crowns ------------------------------------------------------------

PHASES = ["phase0-prerequisites", "phase1-tunnel", "phase2-docker", "phase3-lxd", "phase3b-nixos-lxd",
          "phase4-containerd", "phase5-tunnel-teardown"]


@pytest.mark.parametrize("phase", PHASES)
@pytest.mark.parametrize("docker", ["echo unheaded-wotan; echo unheaded-postgres", "exit 1"])
def test_three_crowns_refuses_a_host_that_runs_the_stack(host, phase, docker):
    host.stub("docker")
    host.stub("sudo", docker)
    for name in ("ssh", "scp", "lxc", "nerdctl", "nix", "make", "pkill", "wg", "curl", "systemctl"):
        host.stub(name)
    p = host.run(f"scripts/three-crowns/{phase}.sh", PROJECT_ROOT=str(host.dir))
    assert p.returncode == 1, p.stdout
    assert host.calls().splitlines() == ["sudo docker ps --filter name=unheaded- --format {{.Names}}"]


# --- firewall API logins -----------------------------------------------------

PASS = {"OPNSENSE_PASS": CRED}
API = {"OPNSENSE_API_KEY": "a", "OPNSENSE_API_SECRET": CRED}

# Like curl: a refusal is exit 22 only with -f, else exit 0 and the error page.
CURL = '''case "$1" in *f*) refused=22 ;; *) refused=0 ;; esac
while [ $# -gt 0 ]; do [ "$1" = --config ] && cat "$2" >>"$T/config"; shift; done
[ "${REFUSED:-}" = 1 ] && exit "$refused"
echo '{"rows": [{"description": "HbH"}]}' '''


@pytest.mark.parametrize("script,env", [
    ("scripts/firewall/firewall-health-check.sh", {"OPNSENSE_API_KEY": "id", "OPNSENSE_API_SECRET": CRED}),
    ("scripts/bare-metal/validate-host-a.sh", {"OPNSENSE_API_KEY": "id", "OPNSENSE_API_SECRET": CRED}),
    ("scripts/firewall/setup-opnsense.sh", {"OPNSENSE_USER": "id", "OPNSENSE_PASS": CRED}),
])
def test_firewall_login_is_never_an_argument(host, script, env):
    host.stub("curl", CURL)
    for name in ("sudo", "docker", "ping", "ping6", "virsh", "vtysh", "birdc", "nc", "tcpdump", "ip", "getent", "timeout", "nslookup"):
        host.stub(name)
    p = host.run(script, **env)
    assert 'user = "id:k\\"e\\\\y with space"\n' in (host.dir / "config").read_text(), p.stderr
    assert "with space" not in host.calls()


def test_opnsense_setup_needs_a_password_and_stops_at_a_refusal(host):
    # Reads are answered; the first change is refused.
    host.stub("curl", 'case "$*" in *POST*) case "$1" in *f*) exit 22 ;; esac ;; esac\n' + CURL)
    p = host.run("scripts/firewall/setup-opnsense.sh")
    assert p.returncode != 0 and "OPNSENSE_PASS" in p.stderr and host.calls() == ""
    p = host.run("scripts/firewall/setup-opnsense.sh", **PASS)
    assert p.returncode == 22 and "setup complete" not in p.stdout
    assert sum("POST" in c for c in host.calls().splitlines() if c.startswith("curl")) == 1


def test_opnsense_setup_opens_the_wan_only_by_protocol(host):
    host.stub("curl", 'while [ $# -gt 0 ]; do [ "$1" = -d ] && printf \'%s\\0\' "$2" >>"$T/posts"; shift; done; echo "{}"')
    p = host.run("scripts/firewall/setup-opnsense.sh", **PASS)
    assert p.returncode == 0, p.stderr
    rules = [json.loads(b)["rule"] for b in (host.dir / "posts").read_text().split("\0") if '"rule"' in b]
    wan = [r for r in rules if r["interface"] == "wan" and r["action"] == "pass"]
    assert wan and all("protocol" in r for r in wan)


def test_firewall_health_fails_a_refused_login(host):
    host.stub("curl", CURL)
    for name in ("ping6", "nc", "ip", "vtysh", "birdc", "pgrep", "timeout"):
        host.stub(name)
    p = host.run("scripts/firewall/firewall-health-check.sh", **API, REFUSED="1")
    assert "✗ OPNsense API reachable" in p.stdout and p.returncode != 0


# --- bare-metal validators ---------------------------------------------------

@pytest.mark.parametrize("which", ["a", "b"])
@pytest.mark.parametrize("docker,up,logs", [
    ("exit 1", "FAIL", "FAIL"),
    (":", "FAIL", "PASS"),
    ('[ "$2" = ps ] && echo running || echo ok', "PASS", "PASS"),
    ('[ "$2" = ps ] && printf "running\\nrestarting\\n" || echo "panic: x"', "FAIL", "FAIL"),
])
def test_validators_do_not_pass_without_an_answer_from_docker(host, which, docker, up, logs):
    host.stub("docker", docker)
    for name in ("sudo", "curl", "ping", "virsh", "vtysh", "birdc", "ip", "getent", "ssh", "timeout", "nslookup"):
        host.stub(name)
    p = host.run(f"scripts/bare-metal/validate-host-{which}.sh", "--json", **API)
    checks = json.loads(p.stdout)["checks"]
    assert (checks["docker_services_up"]["status"], checks["no_fatal_errors"]["status"]) == (up, logs)


def test_cross_host_json_is_json(host):
    host.stub("ssh", "exit 255")
    p = host.run("scripts/bare-metal/validate-cross-host.sh", "--json")
    assert json.loads(p.stdout)["summary"]["passed"] == "0", p.stdout
