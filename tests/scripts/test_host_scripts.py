# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""Scripts of scripts/ that a host's root runs: setup-host, deploy-alpha,
load-ebpf, unload-ebpf, node-guard, install-chaos-east, install-nerdctl. A copy
runs with its absolute paths moved into a temporary tree and a stub for every
command that reaches a host."""
import hashlib
import io
import os
import pathlib
import re
import subprocess
import tarfile

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
PATHS = r"(?<![\w./}\"$])/(etc|opt|usr/local|run|sys/fs/bpf|nix)(?=[/\s\"\[]|$)"
REACH = ("lxc", "lxd", "sudo", "ssh", "docker", "systemctl", "systemd-run", "systemd-sysusers", "sysctl", "mount", "findmnt", "ip", "tc", "bpftool",
         "curl", "go", "apt-get", "nix", "sleep", "chown", "pkill", "ping", "containerd")


class Rig:
    def __init__(self, tmp):
        self.tmp, self.root, self.bin, self.log = tmp, tmp / "root", tmp / "bin", tmp / "log"
        self.bin.mkdir()
        self.log.touch()
        for d in ("etc/sysctl.d", "etc/security/limits.d", "etc/unheaded", "etc/systemd/system", "opt/unheaded/bin", "run", "sys/fs/bpf", "usr/local/bin"):
            (self.root / d).mkdir(parents=True)
        for n in REACH:
            self.stub(n)
        self.stub("lxd", "[ ! -p /dev/stdin ] || cat >/dev/null")

    def stub(self, name, body=":"):
        (self.bin / name).write_text(f'#!/bin/bash\necho "{name} $*" >>"$LOG"\n{body}\n', encoding="utf-8")
        (self.bin / name).chmod(0o755)

    def run(self, name, *args, tail=None, **env):
        """A copy in <tmp>/repo/scripts; tail replaces its last line."""
        text = (REPO / "scripts" / name).read_text(encoding="utf-8")
        text = re.sub(PATHS, rf"{self.root}/\1", text, flags=re.MULTILINE).replace('"/sys', f'"{self.root}/sys').replace('"/opt', f'"{self.root}/opt').replace('"/usr', f'"{self.root}/usr')
        text = text.replace("$EUID", "0").replace('"$(id -u)"', "0")
        if tail:
            assert text.rstrip().endswith('main "$@"')
            text = text.rstrip().removesuffix('main "$@"') + tail + "\n"
        copy = self.tmp / "repo/scripts" / name
        copy.parent.mkdir(parents=True, exist_ok=True)
        copy.write_text(text, encoding="utf-8")
        return subprocess.run(["bash", str(copy), *args], capture_output=True, text=True, check=False, timeout=60, stdin=subprocess.DEVNULL,
                              env=dict(os.environ, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", LOG=str(self.log), HOME=str(self.tmp), **env))

    def logged(self):
        return self.log.read_text(encoding="utf-8")


@pytest.fixture
def rig(tmp_path):
    return Rig(tmp_path)


# ── setup-host.sh ───────────────────────────────────────────────────────

@pytest.mark.parametrize("networks,rc,init", [("echo lxdbr0,bridge", 0, False), ("exit 1", 1, False), (":", 0, True)])
def test_lxd_is_not_initialized_over_what_is_there(rig, networks, rc, init):
    rig.stub("lxc", networks)
    p = rig.run("setup-host.sh", tail="setup_lxd")
    assert p.returncode == rc, p.stdout + p.stderr
    assert ("lxd init" in rig.logged()) == init


def test_a_second_setup_adds_nothing(rig):
    (rig.root / "etc/fstab").write_text("# none\n", encoding="utf-8")
    rig.stub("findmnt", "exit 1")

    def state():
        return {str(f): f.read_bytes() for f in (rig.root / "etc").rglob("*") if f.is_file()}
    steps = "ulimit() { :; }; setup_networking; setup_ebpf"
    assert rig.run("setup-host.sh", tail=steps).returncode == 0
    once = state()
    assert rig.run("setup-host.sh", tail=steps).returncode == 0
    assert state() == once
    assert (rig.root / "etc/fstab").read_text(encoding="utf-8").count("bpf") == 3


def test_an_installer_that_breaks_off_is_not_run(rig):
    ran, tmp = rig.tmp / "ran", rig.tmp / "tmp"
    tmp.mkdir()
    rig.stub("curl", f'out=/dev/stdout; while [ $# -gt 1 ]; do [ "$1" = -o ] && out=$2; shift; done; echo "touch {ran}" >"$out"; exit 18')
    p = rig.run("setup-host.sh", tail='command() { [[ $2 != nix ]] && builtin command "$@"; }; install_nix', TMPDIR=str(tmp))
    assert p.returncode != 0 and not ran.exists() and not list(tmp.iterdir())


def test_the_installed_kingdom_scripts_have_what_they_need(rig):
    src = rig.tmp / "repo"
    for d in ("scripts/monitoring", "systemd"):
        (src / d).mkdir(parents=True)
    for n in ("scripts/kingdom-shutdown.sh", "scripts/kingdom-startup.sh", "scripts/monitoring/maintenance.sh", "scripts/monitoring/planned-stop.sh",
              "systemd/kingdom-shutdown.service", "systemd/kingdom-startup.service"):
        (src / n).write_bytes((REPO / n).read_bytes())
    p = rig.run("setup-host.sh", tail="setup_kingdom_shutdown")
    assert p.returncode == 0, p.stderr
    for n in ("maintenance.sh", "planned-stop.sh"):
        assert os.access(rig.root / "opt/unheaded/bin/monitoring" / n, os.X_OK)
    env = rig.root / "etc/unheaded/kingdom.env"
    assert env.read_text(encoding="utf-8") == f"KINGDOM_ROOT={src}\n"
    for n in ("startup", "shutdown"):
        assert "EnvironmentFile=-/etc/unheaded/kingdom.env" in (REPO / f"systemd/kingdom-{n}.service").read_text(encoding="utf-8")
    env.write_text("KINGDOM_ROOT=/mine\n", encoding="utf-8")
    assert rig.run("setup-host.sh", tail="setup_kingdom_shutdown").returncode == 0
    assert env.read_text(encoding="utf-8") == "KINGDOM_ROOT=/mine\n"


# ── deploy-alpha.sh ─────────────────────────────────────────────────────

LXC = '[ ! -p /dev/stdin ] || cat >/dev/null; case "$1 $2" in "info "*) [[ " $THERE " == *" $2 "* || -e "$LOG.$2" ]] && echo "Status: ${STATE:-RUNNING}" ;; "launch "*) : >"$LOG.$3" ;; "delete "*) [ -z "$STUCK" ] ;; esac'


def alpha(rig, *args, binaries=True, **env):
    rig.stub("lxc", LXC)
    rig.stub("curl", "printf 200")
    if binaries:
        d = rig.tmp / "repo/.build/lxd-bins"
        d.mkdir(parents=True, exist_ok=True)
        for n in ("wotan", "timeguru", "cuirass"):
            (d / n).write_text("x", encoding="utf-8")
    return rig.run("deploy-alpha.sh", *args, **dict({"THERE": "", "STUCK": ""}, **env))


def test_alpha_deploys(rig):
    p = alpha(rig, "--skip-build")
    assert p.returncode == 0 and "3/3" in p.stdout, p.stdout + p.stderr


def test_alpha_keeps_a_container_and_its_data(rig):
    p = alpha(rig, "--skip-build", THERE="unheaded-timeguru")
    assert p.returncode == 1 and "unheaded-timeguru" in p.stdout and "delete" not in rig.logged()
    p = alpha(rig, "--skip-build", "--recreate", THERE="unheaded-timeguru")
    assert p.returncode == 0 and "lxc delete unheaded-timeguru" in rig.logged()


def test_alpha_deletes_nothing_it_cannot_replace(rig):
    p = alpha(rig, "--skip-build", "--recreate", binaries=False, THERE="unheaded-timeguru")
    assert p.returncode == 1 and "delete" not in rig.logged()


def test_alpha_takes_no_argument_it_does_not_know(rig):
    p = alpha(rig, "--tear-down")
    assert p.returncode == 2 and not rig.logged()


def test_alpha_says_when_a_container_does_not_start(rig):
    p = alpha(rig, "--skip-build", STATE="STOPPED")
    assert p.returncode == 1 and "did not start" in p.stdout


def test_alpha_teardown_that_leaves_something_is_red(rig):
    assert alpha(rig, "--teardown", THERE="unheaded-wotan").returncode == 0
    p = alpha(rig, "--teardown", THERE="unheaded-wotan", STUCK="1")
    assert p.returncode == 1 and "Teardown complete" not in p.stdout


# ── load-ebpf.sh, unload-ebpf.sh ────────────────────────────────────────

@pytest.mark.parametrize("name,tail", [("load-ebpf.sh", None), ("setup-host.sh", "ulimit() { :; }; setup_ebpf")])
def test_a_mounted_bpffs_is_not_mounted_over(rig, name, tail):
    d = rig.tmp / "repo/ebpf/target/bpfel-unknown-none/release"
    d.mkdir(parents=True)
    for n in ("packet-marker", "flow-tracker", "latency-probe", "syscall-tracer"):
        (d / n).touch()
    # A host with many mounts: more than a pipe holds after the first match.
    line = f"bpf on {rig.root}/sys/fs/bpf type bpf (rw)"
    rig.stub("mount", f'[ $# -gt 0 ] && exit 0; yes "{line}" | head -n 20000')
    rig.stub("bpftool", "exit 1")
    rig.run(name, tail=tail)
    assert "mount -t bpf" not in rig.logged()
    # Without one it is mounted: the run above did come that far.
    rig.stub("mount")
    rig.stub("findmnt", "exit 1")
    rig.run(name, tail=tail)
    assert "mount -t bpf" in rig.logged()


def test_unload_leaves_what_is_not_ours(rig):
    pin = rig.root / "sys/fs/bpf/unheaded/packet-marker"
    pin.mkdir(parents=True)
    (pin / "prog").touch()
    rig.stub("bpftool", 'echo "12: xdp  name m  tag x"')
    rig.stub("ip", 'case "$*" in *-d*) echo "    prog/xdp id $XDP name x tag y jited" ;; esac')
    rig.stub("tc", """case "$*" in "filter show"*ingress) [ -e "$LOG.gone" ] || echo "filter protocol all pref 10 bpf chain 0 handle 0x1 a direct-action not_in_hw id 12 name a"
echo "$THEIRS" ;; "filter del"*) : >"$LOG.gone" ;; esac""")
    theirs = "filter protocol all pref 20 bpf chain 0 handle 0x1 b direct-action not_in_hw id 99 name b"
    p = rig.run("unload-ebpf.sh", XDP="99", THEIRS=theirs)
    assert p.returncode == 0, p.stdout + p.stderr
    log = rig.logged()
    assert "xdp off" not in log and "qdisc del" not in log
    assert re.findall(r"^tc filter del.*$", log, re.MULTILINE) == ["tc filter del dev eth0 ingress pref 10"]
    assert not pin.exists()


def test_unload_takes_ours(rig):
    pin = rig.root / "sys/fs/bpf/unheaded/packet-marker"
    pin.mkdir(parents=True)
    (pin / "prog").touch()
    rig.stub("bpftool", 'echo "12: xdp  name m  tag x"')
    rig.stub("ip", 'case "$*" in *-d*) echo "    prog/xdp id 12 name x tag y jited" ;; esac')
    rig.stub("tc", 'case "$*" in "filter show"*ingress) [ -e "$LOG.gone" ] || echo "filter protocol all pref 10 bpf chain 0 handle 0x1 a id 12 name a" ;; "filter del"*) : >"$LOG.gone" ;; esac')
    assert rig.run("unload-ebpf.sh").returncode == 0
    assert "ip link set dev eth0 xdp off" in rig.logged() and "tc qdisc del dev eth0 clsact" in rig.logged()


def test_unload_leaves_a_qdisc_it_took_nothing_from(rig):
    assert rig.run("unload-ebpf.sh").returncode == 0
    assert "qdisc del" not in rig.logged() and "xdp off" not in rig.logged()


# ── node-guard.sh ───────────────────────────────────────────────────────

def test_disarm_does_not_say_so_of_an_armed_guard(rig):
    state = rig.root / "run/unheaded-node-guard"
    state.mkdir()
    (state / "deadline").write_text("1\n", encoding="utf-8")
    p = rig.run("node-guard.sh", "disarm")  # is-active answers 0
    assert p.returncode != 0 and "disarmed" not in p.stdout and (state / "deadline").exists()
    rig.stub("systemctl", "exit 3")
    p = rig.run("node-guard.sh", "disarm")
    assert p.returncode == 0 and "disarmed" in p.stdout and not (state / "deadline").exists()


def test_a_renewal_never_shows_an_empty_deadline(rig):
    """The loop reads the file every 2 s, and an empty deadline is one long past:
    it would kill the lab in the middle of a renewal. The old file is replaced,
    never written into."""
    state = rig.root / "run/unheaded-node-guard"
    state.mkdir()
    (state / "deadline").write_text("1\n", encoding="utf-8")
    with open(state / "deadline", encoding="utf-8") as reader:
        assert rig.run("node-guard.sh", "renew", "60").returncode == 0
        assert reader.read() == "1\n"
    assert int((state / "deadline").read_text(encoding="utf-8")) > 1
    assert [f.name for f in state.iterdir()] == ["deadline"]


# ── install-chaos-east.sh ───────────────────────────────────────────────

def test_a_polkit_rule_that_cannot_be_rendered_leaves_the_old_one(rig):
    for n in ("configs/chaos/allowlist.yaml", "observability/alerting/policy.yaml", "deploy/systemd/unheaded-chaos-controller.service",
              "deploy/systemd/unheaded-chaos-controller.service.d/east.conf", "deploy/sysusers.d/unheaded.conf"):
        (rig.tmp / "repo" / n).parent.mkdir(parents=True, exist_ok=True)
        (rig.tmp / "repo" / n).touch()
    rules = rig.root / "etc/polkit-1/rules.d"
    rules.mkdir(parents=True)
    (rules / "60-unheaded-chaos.rules").write_text("old\n", encoding="utf-8")
    rig.stub("install", f'case "$*" in *bin/chaos-controller) cp "$RENDER" {rig.root}/usr/local/bin/chaos-controller ;; esac')
    render = rig.tmp / "render"
    render.write_text("#!/bin/sh\necho half; exit $RC\n", encoding="utf-8")
    render.chmod(0o755)
    p = rig.run("install-chaos-east.sh", "--apply", f"--binary={render}", RENDER=str(render), RC="1")
    assert p.returncode != 0 and (rules / "60-unheaded-chaos.rules").read_text(encoding="utf-8") == "old\n"
    p = rig.run("install-chaos-east.sh", "--apply", f"--binary={render}", RENDER=str(render), RC="0")
    assert p.returncode == 0, p.stderr
    assert [(f.name, f.read_text(encoding="utf-8")) for f in rules.iterdir()] == [("60-unheaded-chaos.rules", "half\n")]


# ── install-nerdctl.sh ──────────────────────────────────────────────────

def archive(path, *names):
    with tarfile.open(path, "w:gz") as t:
        for n in names:
            info = tarfile.TarInfo(n)
            info.size, info.mode = 9, 0o755
            t.addfile(info, io.BytesIO(b"#!/bin/sh"))
    return hashlib.sha256(path.read_bytes()).hexdigest()


def test_nerdctl_is_unpacked_only_when_it_is_the_one_named(rig, tmp_path):
    a, b = archive(tmp_path / "a.tgz", "nerdctl"), archive(tmp_path / "b.tgz", "bridge")
    rig.stub("sudo", '"$@"')
    rig.stub("curl", f'case "$2" in *nerdctl*) cp {tmp_path}/a.tgz "${{@: -1}}" ;; *) cp {tmp_path}/b.tgz "${{@: -1}}" ;; esac')
    # A nerdctl of this host must not answer "already installed".
    rig.stub("nerdctl", "echo 0")
    rig.stub("tar", 'case "$*" in *--no-same-owner*) exec /usr/bin/tar "$@" ;; esac; exit 9')
    text = (REPO / "scripts/install-nerdctl.sh").read_text(encoding="utf-8")
    assert "command -v nerdctl" in text

    def go(**env):
        # The prompt reads "y".
        rig.run("install-nerdctl.sh", **env)  # writes the copy; stdin is empty, so it stops at the prompt
        return subprocess.run(["bash", str(rig.tmp / "repo/scripts/install-nerdctl.sh")], input="y\n", capture_output=True, text=True, check=False, timeout=60,
                              env=dict(os.environ, PATH=f"{rig.bin}{os.pathsep}{os.environ['PATH']}", LOG=str(rig.log), HOME=str(rig.tmp), **env))
    dst, cni = rig.root / "usr/local/bin/nerdctl", rig.root / "opt/cni/bin/bridge"
    p = go()
    assert p.returncode == 1 and "NERDCTL_SHA256" in p.stdout and not dst.exists()
    p = go(NERDCTL_SHA256=b, CNI_SHA256=b)
    assert p.returncode == 1 and "does not match" in p.stdout and not dst.exists()
    p = go(NERDCTL_SHA256=a, CNI_SHA256=a)
    assert p.returncode == 1 and dst.exists() and not cni.exists()
    p = go(NERDCTL_SHA256=a, CNI_SHA256=b)
    assert p.returncode == 0 and cni.exists(), p.stdout + p.stderr
