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
SERVICES = ("wotan", "unheaded-daemon", "trace-collector-go", "timeguru", "dashboard-backend", "kanban-app", "protocol-api")
REACH = ("docker", "lxc", "pgrep", "pkill", "systemctl", "sudo", "ss", "ssh", "curl", "sleep", "go", "jq")


def rows(ready=SERVICES, host="west", extra="", **status):
    """A registry in which each named program is a ready row of host; status
    gives a row's own (protocol_api="waived: no host runs it")."""
    out = "schema: unheaded.monitoring.expectations/v1\nhosts:\n  west: {warden: none}\n  east: {warden: none}\nexpectations:\n"
    for n in ready:
        s = status.get(n.replace("-", "_"))
        out += f"  - {{host: {host}, kind: ready, match: cmd/{n}" + (f', status: "{s}"' if s else "") + "}\n"
    return out + extra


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
        self.stub("id", "echo 0")
        # Every service has its container, and it runs; the two without one have a unit.
        self.stub("systemctl", """case "$1 $2" in list-units*|reset-failed*|start*) exit 0 ;; show*) echo User=unheaded-x; exit 0 ;;
cat\\ unheaded-trace-collector.service|cat\\ unheaded-protocol-api.service) exit 0 ;; esac; exit 1""")
        self.stub("docker", 'case "$1" in inspect) echo true ;; esac')
        self.registry(rows() + rows(host="east").split("expectations:\n")[1])

    def registry(self, text):
        f = self.root / "config/monitoring/expectations.yaml"
        f.parent.mkdir(parents=True, exist_ok=True)
        f.write_text(text, encoding="utf-8")

    def stub(self, name, body=":"):
        (self.bin / name).write_text(f'#!/bin/bash\necho "{name} $*" >>"$LOG"\n{body}\n', encoding="utf-8")
        (self.bin / name).chmod(0o755)

    def run(self, which, *args, scripts=SCRIPTS, **env):
        copy = self.root / f"scripts/kingdom-{which}.sh"
        text = (scripts / copy.name).read_text(encoding="utf-8")
        copy.write_text(text.replace("/sys/fs/bpf/unheaded", str(self.tmp / "bpf")).replace("/opt/unheaded/bin", str(self.tmp / "opt")), encoding="utf-8")
        e = {k: v for k, v in os.environ.items() if not k.startswith("KINGDOM")}
        return subprocess.run(["bash", str(copy), "--force", *args], capture_output=True, text=True, check=False, timeout=60,
                              env=dict(e, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", LOG=str(self.log), **{"KINGDOM_HOST": "west", **env}))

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
    rig.stub("docker", 'case "$*" in inspect*) echo true ;; *up\\ -d*) echo "Error response from daemon: no such image" >&2; exit 1 ;; esac')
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


def test_at_a_power_off_lxd_stops_its_own(rig):
    """The snap's client gets no scope from a systemd that is stopping
    (2026-12-29); LXD's own stop shuts its instances down."""
    rig.stub("lxc", "exit 1")
    rig.stub("systemctl", '[[ "$1" == is-system-running ]] && { echo stopping; exit 1; }; exit 1')
    p = rig.run("shutdown")
    assert p.returncode == 0 and "Phase 3 complete" in p.stdout, p.stdout
    assert "lxc " not in rig.logged()


@pytest.mark.parametrize(("env", "want"), [({}, "60"), ({"KINGDOM_STOP_GRACE": "90"}, "90")])
def test_a_store_has_time_to_close(rig, env, want):
    """With Docker's 10 s the three stores were killed (2026-12-29)."""
    rig.stub("docker", 'case "$1" in ps) echo "abc unheaded-dev" ;; esac')
    assert rig.run("shutdown", **env).returncode == 0
    assert f"docker stop -t {want} abc" in rig.logged()
    assert re.search(rf"^docker compose .* down --timeout {want}$", rig.logged(), re.MULTILINE)


@pytest.mark.parametrize("bad", ["", "x", "0", "-5", "241", "1m"])
def test_a_grace_that_is_no_number_of_seconds_is_the_default(rig, bad):
    rig.stub("docker", 'case "$1" in ps) echo "abc unheaded-dev" ;; esac')
    p = rig.run("shutdown", KINGDOM_STOP_GRACE=bad)
    assert "docker stop -t 60 abc" in rig.logged()
    assert ("KINGDOM_STOP_GRACE" in p.stdout) == bool(bad)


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
    rig.registry(rows(host="east"))  # nothing of its own on this host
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


# ── what the startup starts (S-POSTERN-GATE Q7) ─────────────────────────

UNITS = """case "$1" in
list-units) printf '%s' "$FAILED" ;;
cat) case " $UNITS " in *" ${2%.service} "*) exit 0 ;; esac; exit 1 ;;
show) case "$*" in *User*) echo "User=$AS" ;; *) echo "ActiveState=${STATE:-active}"; echo "SubState=${SUB:-running}" ;; esac ;;
start) [[ " $BAD " != *" ${@: -1} "* ]] ;;
esac"""


def units_of(rig, **env):
    """The rig of a host with units and no containers."""
    rig.stub("docker", 'case "$1" in inspect) exit 1 ;; esac')
    rig.stub("systemctl", UNITS)
    return {"UNITS": "", "AS": "unheaded-x", "FAILED": "", "BAD": "", **env}


def started(rig):
    return re.findall(r"^systemctl start (?:--no-block )?(\S+)$", rig.logged(), re.MULTILINE)


def test_no_program_is_started_bare(rig):
    """With no container and no unit it ran the binary of /opt/unheaded/bin, or
    go run in the checkout, as root and on every interface."""
    env = units_of(rig)
    (rig.tmp / "opt").mkdir()
    for n in SERVICES:
        (rig.root / "cmd" / n).mkdir(parents=True)
        (rig.tmp / "opt" / n).write_text('#!/bin/bash\necho "bare $0" >>"$LOG"\n', encoding="utf-8")
        (rig.tmp / "opt" / n).chmod(0o755)
    dry = rig.run("startup", "--dry-run", **env)
    assert not re.search(r"go[ -]run|start /", dry.stdout)
    p = rig.run("startup", **env)
    assert p.returncode == 1
    assert not re.search(r"^(go|bare) ", rig.logged(), re.MULTILINE)
    for n in SERVICES:
        assert re.search(rf"{n}: no container and no unit", p.stdout), p.stdout


def test_an_installed_unit_is_started(rig):
    env = units_of(rig, UNITS="unheaded-wotan unheaded-dashboard unheaded-trace-collector")
    rig.registry(rows(["wotan", "dashboard-backend", "trace-collector-go"]))
    p = rig.run("startup", "--native-only", **env)
    assert p.returncode == 0, p.stdout + p.stderr
    assert started(rig) == ["unheaded-wotan", "unheaded-trace-collector", "unheaded-dashboard"]


@pytest.mark.parametrize("user", ["", "root", "0"])
def test_a_unit_that_runs_as_root_is_not_started(rig, user):
    env = units_of(rig, UNITS="unheaded-wotan", AS=user)
    rig.registry(rows(["wotan"]))
    p = rig.run("startup", "--native-only", **env)
    assert p.returncode == 1 and "no user of its own" in p.stdout
    assert started(rig) == []


@pytest.mark.parametrize("status", ["waived: no host runs it", "planned: later"])
def test_what_the_registry_does_not_expect_is_not_started(rig, status):
    env = units_of(rig, UNITS="unheaded-wotan unheaded-daemon unheaded-protocol-api")
    rig.registry(rows(["wotan", "unheaded-daemon", "protocol-api"], unheaded_daemon=status, protocol_api=status))
    for args in (["--dry-run"], []):
        p = rig.run("startup", *args, **env)
        assert p.returncode == 0, p.stdout + p.stderr
        assert not re.search("protocol-api|unheaded-daemon|17000|17100", p.stdout), p.stdout
    assert started(rig) == ["unheaded-wotan"]
    assert not re.search("17000|17100", rig.logged())


def test_a_row_of_another_host_starts_nothing_here(rig):
    env = units_of(rig, UNITS="unheaded-wotan")
    rig.registry(rows(["wotan"], host="east"))
    assert rig.run("startup", "--native-only", **env).returncode == 0
    assert started(rig) == []


def test_compose_leaves_out_what_the_registry_does_not_expect(rig):
    """Cuirass's profile may be on in .env; the registry decides."""
    rig.stub("docker", 'case "$*" in *config\\ --services) printf "wotan\\ncuirass\\ntraefik\\n" ;; inspect*) echo true ;; esac')
    rig.registry(rows(["wotan", "unheaded-daemon"], unheaded_daemon="waived: no tenant"))
    assert rig.run("startup", "--docker-only").returncode == 0
    assert re.search(r"^docker compose .* up -d wotan traefik$", rig.logged(), re.MULTILINE)
    rig.registry(rows(["wotan", "unheaded-daemon"]))
    rig.log.unlink()
    assert rig.run("startup", "--docker-only").returncode == 0
    assert re.search(r"^docker compose .* up -d$", rig.logged(), re.MULTILINE)


BAD_REGISTRIES = {
    "missing": None,
    "no yaml": "a: [",
    "no list": "schema: unheaded.monitoring.expectations/v1\nhosts: {west: {}}\n",
    "other schema": rows().replace("/v1", "/v9"),
    "a status it does not know": rows(wotan="off"),
    "host unknown": rows().replace("  west: {warden: none}\n", ""),
}


@pytest.mark.parametrize("text", BAD_REGISTRIES.values(), ids=BAD_REGISTRIES)
def test_without_a_registry_only_the_containers_start(rig, text):
    env = units_of(rig, UNITS="unheaded-wotan unheaded-x", FAILED="unheaded-x.service loaded failed failed x\n")
    if text is None:
        (rig.root / "config/monitoring/expectations.yaml").unlink()
        env["KINGDOM_REGISTRY"] = str(rig.tmp / "none.yaml")
    else:
        rig.registry(text)
    p = rig.run("startup", **env)
    assert p.returncode == 1 and "registry" in p.stdout, p.stdout + p.stderr
    assert started(rig) == []
    assert re.search(r"^docker compose .* up -d$", rig.logged(), re.MULTILINE)
    assert "unheaded-x.service" in p.stdout


# ── failed units, once more ─────────────────────────────────────────────

FAILED = "unheaded-a.service loaded failed failed a\nunheaded-b.service loaded failed failed b\n"


def test_failed_units_are_started_once_more(rig):
    env = units_of(rig, FAILED=FAILED)
    rig.registry(rows([]))
    p = rig.run("startup", "--native-only", **env)
    assert p.returncode == 0, p.stdout + p.stderr
    assert started(rig) == ["unheaded-a.service", "unheaded-b.service"]
    assert "systemctl reset-failed unheaded-a.service" in rig.logged()


@pytest.mark.parametrize("state,sub", [("failed", "failed"), ("activating", "auto-restart")])
def test_a_unit_that_fails_again_is_red(rig, state, sub):
    env = units_of(rig, FAILED=FAILED, STATE=state, SUB=sub, BAD="unheaded-a.service unheaded-b.service")
    rig.registry(rows([]))
    p = rig.run("startup", "--native-only", **env)
    assert p.returncode == 1 and "unheaded-a.service failed again" in p.stdout
    assert started(rig) == ["unheaded-a.service", "unheaded-b.service"]


def test_a_long_job_does_not_hold_the_start(rig):
    env = units_of(rig, FAILED=FAILED, STATE="activating", SUB="start", KINGDOM_UNIT_WAIT="1")
    rig.stub("systemctl", UNITS.replace('start) ', 'start) [[ "$*" == *--no-block* ]] || exec /usr/bin/sleep 30; '))
    rig.registry(rows([]))
    p = rig.run("startup", "--native-only", **env)
    assert p.returncode == 0, p.stdout + p.stderr
    assert "unheaded-a.service still at work" in p.stdout and "unheaded-b.service still at work" in p.stdout
    assert started(rig) == ["unheaded-a.service", "unheaded-b.service"]


def test_a_failed_unit_the_registry_does_not_expect_is_left(rig):
    env = units_of(rig, FAILED=FAILED + "unheaded-c@1.service loaded failed failed c\n")
    row = '  - {host: west, kind: %s, match: %s, status: "planned: later"}\n'
    rig.registry(rows([], extra=row % ("unit", "unheaded-a.service") + row % ("timer", "unheaded-b.timer") + row % ("unit", "unheaded-c@.service")))
    p = rig.run("startup", "--native-only", **env)
    assert p.returncode == 0, p.stdout + p.stderr
    assert started(rig) == [] and all(f"{u}" in p.stdout for u in ("unheaded-a.service", "unheaded-b.service", "unheaded-c@1.service"))


def test_docker_only_starts_no_unit(rig):
    env = units_of(rig, UNITS="unheaded-wotan", FAILED=FAILED)
    p = rig.run("startup", "--docker-only", **env)
    assert started(rig) == [] and "unheaded-a.service" in p.stdout


def test_a_dry_run_starts_no_failed_unit(rig):
    env = units_of(rig, FAILED=FAILED)
    rig.registry(rows([]))
    p = rig.run("startup", "--dry-run", **env)
    assert p.returncode == 0 and "[dry-run] systemctl start unheaded-a.service" in p.stdout
    assert not re.search(r"^systemctl (start|reset)", rig.logged(), re.MULTILINE)


def test_the_installer_of_lxd_is_not_run(rig):
    """Ubuntu's /usr/sbin/lxc is a script that installs the snap when called."""
    rig.stub("lxc", ": /run/lxd-installer.socket")
    for which in ("startup", "shutdown"):
        assert rig.run(which, "--dry-run").returncode == 0
        assert rig.run(which).returncode == 0
    assert "lxc " not in rig.logged()


def test_the_repository_registry_can_be_read(rig):
    """The real registry through the real script: what is waived on west stays out."""
    env = units_of(rig)
    p = rig.run("startup", "--dry-run", KINGDOM_REGISTRY=str(REPO / "config/monitoring/expectations.yaml"), **env)
    assert "wotan: its container" in p.stdout, p.stdout + p.stderr
    assert not re.search("protocol-api|cuirass|go run|unheaded-daemon", p.stdout)


def test_east_gets_only_what_the_registry_expects_there(rig):
    rig.stub("ssh", 'bash -c "${@: -1}"')
    rig.stub("sudo", '"$@"')
    env = units_of(rig, UNITS="unheaded-wotan unheaded-dashboard")
    rig.registry(rows(["wotan", "dashboard-backend"], host="east", wotan="planned: later"))
    assert rig.run("startup", "--east", **env).returncode == 0
    assert started(rig) == ["unheaded-dashboard"]
    rig.registry(rows(["wotan"], host="east", wotan="planned: later"))
    p = rig.run("startup", "--east", **env)
    assert p.returncode == 1 and "EAST: no service started" in p.stdout


def test_what_the_startup_starts_the_shutdown_stops():
    text = {n: (SCRIPTS / f"kingdom-{n}.sh").read_text(encoding="utf-8") for n in ("startup", "shutdown")}
    table = re.search(r"^SERVICES=\(\n(.*?)^\)", text["startup"], re.MULTILINE | re.DOTALL).group(1)
    names = [ln.split("|")[0].strip(' "') for ln in table.splitlines() if "|" in ln]
    assert tuple(names) == SERVICES
    stops = re.search(r"^BINARIES=\(\n(.*?)^\)", text["shutdown"], re.MULTILINE | re.DOTALL).group(1).split()
    assert set(names) <= set(stops) and stops[-1] == "wotan"
    units = {u for ln in table.splitlines() if "|" in ln for u in ln.split("|")[2].split()}
    for u in units:
        assert re.search(rf"\b{u}\b", text["shutdown"]), u


# ── the shutdown at a power-off (2026-12-28) ────────────────────────────

def test_root_never_calls_sudo(rig):
    """Under the unit's NoNewPrivileges sudo refused, and the script ended there."""
    (rig.tmp / "bpf").mkdir()
    rig.stub("sudo", "exit 1")
    rig.stub("ssh", 'bash -c "${@: -1}"')
    rig.stub("systemctl", 'case "$1" in cat|stop) exit 0 ;; esac; exit 1')
    p = rig.run("shutdown", "--east")
    assert p.returncode == 0, p.stdout + p.stderr
    assert not re.search("^sudo", rig.logged(), re.MULTILINE) and not (rig.tmp / "bpf").exists()


def test_a_user_goes_through_sudo(rig):
    (rig.tmp / "bpf").mkdir()
    rig.stub("id", "echo 1000")
    rig.stub("sudo", '"$@"')
    assert rig.run("shutdown").returncode == 0
    assert f"sudo rm -rf {rig.tmp}/bpf" in rig.logged()


def test_a_failed_phase_is_said_and_the_others_run(rig):
    (rig.tmp / "bpf").mkdir()
    rig.stub("docker", 'case "$1" in ps) echo "abc unheaded-dev" ;; *) echo "error during connect: EOF" >&2; exit 1 ;; esac')
    rig.stub("lxc", "echo no LXD here >&2; exit 1")
    rig.stub("rm", "exit 1")
    p = rig.run("shutdown")
    assert p.returncode == 1 and "Shutdown Complete" not in p.stdout
    for n in (2, 3, 4):
        assert f"Phase {n} FAILED" in p.stdout and f"Phase {n} complete" not in p.stdout, p.stdout
    for n in (1, 5):
        assert f"Phase {n} complete" in p.stdout
    assert "no LXD here" in p.stderr


def test_a_line_nobody_expected_to_fail_ends_nothing(rig):
    text = (SCRIPTS / "kingdom-shutdown.sh").read_text(encoding="utf-8")
    assert "set -uo pipefail" in text and re.search(r"^trap 'problem .*' ERR$", text, re.MULTILINE)
    copy = rig.tmp / "scripts"
    copy.mkdir()
    (copy / "kingdom-shutdown.sh").write_text(text.replace('log_info "Phase 4: ', 'false\nlog_info "Phase 4: '), encoding="utf-8")
    p = rig.run("shutdown", scripts=copy)
    assert p.returncode == 1 and re.search(r"line \d+ failed: false", p.stdout)
    assert "Phase 5 complete" in p.stdout


def test_units_are_stopped_without_waiting_for_their_job(rig):
    """systemctl stop inside ExecStop waits for a job of the transaction that
    waits for ExecStop."""
    rig.stub("systemctl", """case "$1" in
is-active) [[ " unheaded-wotan unheaded-kanban " == *" ${@: -1} "* && ! -e "$LOG.${@: -1}" ]] ;;
stop) [[ "$2" == --no-block ]] || exec /usr/bin/sleep 90; : >"$LOG.${@: -1}" ;;
esac""")
    p = rig.run("shutdown")
    assert p.returncode == 0, p.stdout + p.stderr
    assert re.findall(r"^systemctl stop (.*)$", rig.logged(), re.MULTILINE) == ["--no-block unheaded-kanban", "--no-block unheaded-wotan"]


def test_a_unit_that_does_not_stop_is_red(rig):
    rig.stub("systemctl", '[[ "$1" != is-active || "${@: -1}" == unheaded-wotan ]]')
    p = rig.run("shutdown")
    assert p.returncode == 1 and "unheaded-wotan is still running" in p.stdout and "Phase 1 FAILED" in p.stdout


def unit(path):
    """The keys of a unit file, each with its values in order."""
    keys = {}
    for ln in (REPO / path).read_text(encoding="utf-8").splitlines():
        if "=" in ln and not ln.startswith(("#", ";")):
            k, v = ln.split("=", 1)
            keys.setdefault(k.strip(), []).extend(v.split())
    return keys


def test_the_unit_stops_before_what_it_needs():
    u = unit("systemd/kingdom-shutdown.service")
    # The stop runs in the reverse of After=.
    assert {"docker.service", "containerd.service", "snap.lxd.daemon.service", "unheaded-alert-mailer.service"} <= set(u["After"])
    assert not {"Requires", "Requisite", "BindsTo", "PartOf", "Wants", "Upholds"} & set(u)
    assert set(u["Before"]) == {"shutdown.target", "reboot.target", "halt.target"}
    assert int(re.fullmatch(r"(\d+)min", u["TimeoutStopSec"][0]).group(1)) >= 5  # 16 containers at 10 s, and the rest
    # What the script writes to, and LXD's snap.
    assert u.get("ProtectSystem") == ["full"]  # /usr, /boot and /etc alone
    assert not {"NoNewPrivileges", "ProtectHome", "ProtectKernelTunables", "ReadOnlyPaths", "PrivateTmp"} & set(u)


@pytest.mark.parametrize("name", ["unheaded.slice", "unheaded-env.slice"])
def test_the_slice_of_the_containers_outlives_the_unit(name):
    """On 2026-12-28 the slices stopped with everything else and took each
    container's scope along, 13 s before dockerd was asked to stop."""
    assert unit(f"deploy/systemd/{name}")["DefaultDependencies"] == ["no"]
