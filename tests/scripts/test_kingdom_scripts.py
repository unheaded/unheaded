# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/kingdom-startup.sh and kingdom-shutdown.sh say what did not start or
stop, stop only Unheaded's programs, and delete nothing. A copy runs with stubs
for everything that reaches a host; no container, process or unit is touched."""
import os
import pathlib
import re
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
SCRIPTS = pathlib.Path(os.environ.get("KINGDOM_SCRIPTS_UNDER_TEST", REPO / "scripts"))
REACH = ("docker", "lxc", "pgrep", "pkill", "systemctl", "sudo", "ss", "ssh", "curl", "sleep", "go", "jq")


class Rig:
    def __init__(self, tmp):
        self.tmp, self.root, self.bin, self.log = tmp, tmp / "root", tmp / "bin", tmp / "log"
        (self.root / "scripts/monitoring").mkdir(parents=True)
        self.bin.mkdir()
        (self.root / "docker-compose.yml").touch()
        for n in ("maintenance.sh", "planned-stop.sh"):
            (self.root / "scripts/monitoring" / n).write_text("#!/bin/sh\n", encoding="utf-8")
            (self.root / "scripts/monitoring" / n).chmod(0o755)
        for n in REACH:
            self.stub(n)
        self.stub("pgrep", "exit 1")
        self.stub("systemctl", "exit 1")

    def stub(self, name, body=":"):
        (self.bin / name).write_text(f'#!/bin/bash\necho "{name} $*" >>"$LOG"\n{body}\n', encoding="utf-8")
        (self.bin / name).chmod(0o755)

    def run(self, which, *args, **env):
        copy = self.root / f"scripts/kingdom-{which}.sh"
        text = (SCRIPTS / copy.name).read_text(encoding="utf-8")
        copy.write_text(text.replace("/sys/fs/bpf/unheaded", str(self.tmp / "bpf")).replace("/opt/unheaded/bin", str(self.tmp / "opt")), encoding="utf-8")
        e = {k: v for k, v in os.environ.items() if not k.startswith("KINGDOM")}
        return subprocess.run(["bash", str(copy), "--force", *args], capture_output=True, text=True, check=False, timeout=60,
                              env=dict(e, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", LOG=str(self.log), **env))

    def logged(self):
        return self.log.read_text(encoding="utf-8")


@pytest.fixture
def rig(tmp_path):
    return Rig(tmp_path)


def test_both_pass_when_all_goes_well(rig):
    for which in ("startup", "shutdown"):
        p = rig.run(which)
        assert p.returncode == 0 and "Complete" in p.stdout, p.stdout + p.stderr


def test_a_stack_that_does_not_start_is_red(rig):
    rig.stub("docker", 'case "$*" in *up\\ -d*) echo "Error response from daemon: no such image" >&2; exit 1 ;; esac')
    p = rig.run("startup", "--docker-only")
    assert p.returncode == 1 and "no such image" in p.stdout and "Complete" not in p.stdout


def test_a_monitoring_stack_that_does_not_start_is_red(rig):
    (rig.root / "monitoring").mkdir()
    (rig.root / "monitoring/docker-compose.yml").touch()
    rig.stub("docker", 'case "$PWD $*" in */monitoring\\ *up*) exit 1 ;; esac')
    rig.stub("jq", "echo 1")
    p = rig.run("startup", "--docker-only")
    assert p.returncode == 1 and "monitoring stack did not start" in p.stdout


def test_the_monitoring_stack_is_the_one_its_env_names(rig):
    """monitoring/.env names the overlay of a host whose mailer is a unit
    (COMPOSE_FILE); a -f, or this stack's own COMPOSE_FILE, would hide it and
    start a second mailer in a container."""
    (rig.root / "monitoring").mkdir()
    (rig.root / "monitoring/docker-compose.yml").touch()
    rig.stub("docker", 'echo "at $PWD COMPOSE_FILE=${COMPOSE_FILE-unset} docker $*" >>"$LOG"')
    rig.stub("jq", "echo 1")
    rig.run("startup", "--docker-only", COMPOSE_FILE="the-stack-of-the-caller.yml")
    ups = [l for l in rig.logged().splitlines() if l.startswith(f"at {rig.root}/monitoring ") and " up " in l]
    assert ups and set(ups) == {f"at {rig.root}/monitoring COMPOSE_FILE=unset docker compose up -d"}


def test_an_installed_copy_finds_the_checkout_or_says_so(rig, tmp_path):
    """/opt/unheaded/bin holds no docker-compose.yml: the boot unit started
    nothing and was green."""
    (rig.root / "docker-compose.yml").unlink()
    p = rig.run("startup", "--docker-only")
    assert p.returncode == 1 and "KINGDOM_ROOT" in p.stdout
    co = tmp_path / "checkout"
    co.mkdir()
    (co / "docker-compose.yml").touch()
    assert rig.run("startup", "--docker-only", KINGDOM_ROOT=str(co)).returncode == 0
    assert f"docker compose -f {co}/docker-compose.yml up -d" in rig.logged()
    assert rig.run("shutdown", KINGDOM_ROOT=str(co)).returncode == 0
    assert f"docker compose -f {co}/docker-compose.yml down" in rig.logged()


def test_a_tls_service_is_healthy(rig):
    rig.stub("curl", 'case "$*" in *https://*) exit 0 ;; *) exit 7 ;; esac')
    p = rig.run("startup", "--docker-only")
    assert "6 healthy, 0 not responding" in p.stdout


@pytest.mark.parametrize("fail", ["compose", "stop", "ps"])
def test_containers_that_do_not_stop_are_red(rig, fail):
    rig.stub("docker", f'case "$1" in ps) echo "abc unheaded-dev"; [ {fail} != ps ] ;; {fail}) exit 1 ;; esac')
    p = rig.run("shutdown")
    assert p.returncode == 1 and "did not stop" in p.stdout and "Complete" not in p.stdout


LXC = """case "$1" in
list) case "$*" in *-cn,s*) printf 'unheaded-a,RUNNING\\nunheaded-b,STOPPED\\npihole,RUNNING\\n' ;; *) printf 'unheaded-a\\nunheaded-b\\npihole\\n' ;; esac ;;
stop) %s ;;
esac"""


def test_lxd_containers_are_stopped_and_kept(rig):
    rig.stub("lxc", LXC % ":")
    assert rig.run("shutdown").returncode == 0
    assert "lxc stop --timeout 30 unheaded-a" in rig.logged()
    assert not re.search(r"delete|--force|pihole|unheaded-b", rig.logged())


def test_an_lxd_container_that_hangs_is_forced_and_one_that_stays_is_red(rig):
    rig.stub("lxc", LXC % '[[ "$2" == --force ]]')
    assert rig.run("shutdown").returncode == 0
    rig.stub("lxc", LXC % "exit 1")
    assert rig.run("shutdown").returncode == 1


# What pgrep -f sees, and whether it is ours to stop.
LINES = {
    "/app/wotan --log-level info": True,
    "wotan": True,
    "/opt/unheaded/bin/unheaded-daemon -c x": True,
    "vim /etc/unheaded/wotan.yaml": False,
    "/app/akira --wotan wotan:18000": False,
    "tail -f /var/log/wotan": False,
    "/usr/bin/wotan-notes": False,
}


@pytest.mark.parametrize("line,ours", LINES.items())
def test_only_our_programs_are_killed(rig, line, ours):
    """pgrep and pkill match a pattern against a command line, as grep does."""
    rig.stub("pgrep", 'grep -qE -- "${@: -1}" <<<"$LINE"')
    assert rig.run("shutdown", LINE=line).returncode == 0
    killed = [ln.split(" -f ", 1)[1] for ln in rig.logged().splitlines() if ln.startswith("pkill")]
    assert bool(killed) == ours
    assert all(re.search(k, line) for k in killed)
    p = rig.run("startup", "--native-only", LINE=line)
    assert ("already running" in p.stdout) == ours


@pytest.mark.parametrize("which,verb", [("startup", "start"), ("shutdown", "stop")])
@pytest.mark.parametrize("units,rc", [("unheaded-wotan unheaded-daemon", 0), ("unheaded-wotan unheaded-unheaded-daemon", 0), ("", 1)])
def test_east_by_the_units_it_has(rig, which, verb, units, rc):
    # ssh runs its command here, among the stubs.
    rig.stub("ssh", 'bash -c "${@: -1}"')
    rig.stub("sudo", '"$@"')
    rig.stub("systemctl", 'case "$1" in cat) case " $UNITS " in *" $2 "*) exit 0 ;; esac; exit 1 ;; is-active) exit 1 ;; esac')
    p = rig.run(which, "--east", UNITS=units)
    assert p.returncode == rc, p.stdout + p.stderr
    done = re.findall(rf"^systemctl {verb} (\S+)$", rig.logged(), re.MULTILINE)
    assert sorted(done) == sorted(units.split())
    if done:
        assert done[0 if verb == "start" else -1] == "unheaded-wotan"


@pytest.mark.parametrize("which", ["startup", "shutdown"])
def test_a_dry_run_changes_nothing(rig, which):
    # Something of every kind to act on: a container and a program that run
    # (for the start, that do not), a unit, LXD's two.
    rig.stub("lxc", LXC % ":")
    rig.stub("docker", 'case "$1" in ps) echo "abc unheaded-dev" ;; esac')
    if which == "shutdown":
        rig.stub("pgrep")
        rig.stub("systemctl")
    p = rig.run(which, "--dry-run", "--east")
    assert p.returncode == 0, p.stdout + p.stderr
    acts = r"^(docker compose|docker stop|lxc st|pkill|ssh|sudo|systemctl st)"
    assert not re.search(acts, rig.logged(), re.MULTILINE)
    if which == "shutdown":
        rig.run(which, "--east")
        assert set(re.findall(acts, rig.logged(), re.MULTILINE)) == {"docker compose", "docker stop", "lxc st", "pkill", "ssh", "systemctl st"}


@pytest.mark.parametrize("args,env,want", [
    ([], {}, "all 2h"),
    ([], {"KINGDOM_PLANNED_FOR": "15m"}, "all 15m"),
    (["--planned", "3d"], {"KINGDOM_PLANNED_FOR": "15m"}, "all 3d"),
])
def test_how_long_the_stop_is_marked_as_planned(rig, args, env, want):
    mark = rig.root / "scripts/monitoring/planned-stop.sh"
    mark.write_text('#!/bin/sh\necho "mark $*" >>"$LOG"\n', encoding="utf-8")
    assert rig.run("shutdown", *args, **env).returncode == 0
    assert f"mark {want}\n" in rig.logged()
