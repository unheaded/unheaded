# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""Every shell and Python writer of huginn's textfile directory
(/var/lib/unheaded/textfile), run against stubs. Root and a dozen accounts
write there, so each takes a temporary name nobody could plant, never writes
through what another put in its way, and leaves nothing of its own behind.
What each writes in its file is for its own test."""
import os
import pathlib
import shutil
import stat
import subprocess
import time

import pytest
from test_db_backup import DOCKER as BACKUP_DOCKER
from test_well_scripts import DRILL
from test_well_scripts import Rig as WellRig

REPO = pathlib.Path(__file__).resolve().parents[2]
SCRIPTS = pathlib.Path(os.environ.get("TEXTFILE_WRITERS_UNDER_TEST", REPO / "scripts"))


class Rig(WellRig):
    """WellRig: stubs first on PATH, an environment with nothing of ours."""

    def __init__(self, tmp):
        super().__init__(tmp)
        self.dir = tmp / "textfile"
        self.dir.mkdir()

    def call(self, script, *args, **env):
        return self.run("", *args, script=SCRIPTS / script, **env)


def modules(rig):
    for d in ("src/zhen/prometheus/rules", "run"):
        (rig.tmp / d).mkdir(parents=True, exist_ok=True)
    return rig.call("modules/module-fragments.sh", "publish", "zhen", MODULES_SRC=str(rig.tmp / "src"),
                    MODULES_RUN=str(rig.tmp / "run"), MODULES_TEXTFILE=str(rig.dir))


def git_mirror(rig):
    env = {"GIT_MIRROR_REPO": str(rig.tmp / "src"), "GIT_MIRROR_DEST": str(rig.tmp / "east.git"), "XDG_RUNTIME_DIR": str(rig.tmp),
           "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_MIRROR_METRICS": str(rig.dir)}
    if not (rig.tmp / "src").exists():
        ident = ["-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"]
        for args in (["init", "-q"], [*ident, "commit", "-q", "--allow-empty", "-m", "one"]):
            subprocess.run(["git", "-C", str(rig.tmp / "src"), *args] if args[0] != "init" else ["git", *args, str(rig.tmp / "src")],
                           env=dict(os.environ, **env), check=True)
        assert rig.call("backup/git-mirror.sh", "init", **env).returncode == 0
    return rig.call("backup/git-mirror.sh", "push", **env)


def offsite(rig):
    root = rig.tmp / "b"
    if not root.exists():
        rig.set(root)
        (root / "LATEST").write_text("2026-12-20/well-033000Z\n")
    rig.stub("sftp", "cat >/dev/null")
    return rig.call("well/offsite-copy.sh", WELL_BACKUP_DIR=str(root), WELL_OFFSITE_DEST="u@east.invalid",
                    WELL_OFFSITE_KEYDIR=str(rig.tmp), WELL_METRICS_DIR=str(rig.dir))


def drill(rig):
    rig.stub("docker", DRILL)
    if not (rig.tmp / "b").exists():
        rig.set(rig.tmp / "b")
    return rig.call("well/restore-drill.sh", "--image", "x", str(rig.tmp / "b/2026-12-20/well-033000Z"), WELL_METRICS_DIR=str(rig.dir))


def backup(rig, **env):
    (rig.bin / "docker").write_text(BACKUP_DOCKER)
    (rig.bin / "docker").chmod(0o755)
    for d in ("sets", "data"):
        (rig.tmp / d).mkdir(exist_ok=True)
    return rig.call("db-backup.sh", WELL_BACKUP_DIR=str(rig.tmp / "sets"), WELL_METRICS_DIR=str(rig.dir),
                    DATA_DIR=str(rig.tmp / "data"), WELL_CONTAINER="nobody", **env)


def schedule(rig):
    rig.stub("runner", "exit 0")
    (rig.tmp / "book.yaml").touch()
    return rig.call("monitoring/platform-schedule.sh", "ioc-audit", str(rig.tmp / "book.yaml"), str(rig.dir), PLATFORM_SCHEDULE_RUNNER=str(rig.bin / "runner"))


def host_state(rig):
    rig.stub("docker", "exit 0")
    rig.stub("systemctl", "exit 0")
    return rig.call("monitoring/host-state-textfile.sh", str(rig.dir))


def user_units(rig):
    rig.stub("systemctl", "exit 0")
    return rig.call("monitoring/user-units-textfile.sh", str(rig.dir))


def ci_status(rig):
    now = int(time.time())
    at = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now - 600))
    run = ('{"id":1,"name":"CI","path":".github/workflows/ci.yml","event":"schedule","head_branch":"develop","status":"completed",'
           f'"conclusion":"success","created_at":"{at}","run_started_at":"{at}","updated_at":"{at}"}}')
    rig.stub("curl", f"""echo '{{"total_count":1,"workflow_runs":[{run}]}}'""")
    return rig.call("monitoring/ci-status-textfile.sh", str(rig.dir), CI_STATUS_API="http://fake.invalid")


def boot_event(rig):
    proc = rig.tmp / "proc/sys/kernel/random"
    proc.mkdir(parents=True, exist_ok=True)
    (rig.tmp / "state").mkdir(exist_ok=True)
    (proc / "boot_id").write_text("01234567-89ab-cdef-0123-456789abcdef\n")
    (rig.tmp / "proc/stat").write_text("btime 1798000000\n")
    rig.stub("docker", "exit 0")
    rig.stub("systemctl", "echo running")
    return rig.call("monitoring/boot-event.sh", "record", str(rig.tmp / "state"), str(rig.dir),
                    BOOT_EVENT_PROC=str(rig.tmp / "proc"), BOOT_EVENT_HOST="west", BOOT_EVENT_STACK_WAIT="0")


def daily_report(rig):
    return rig.call("monitoring/daily-report.sh", DAILY_REPORT_METRICS_DIR=str(rig.dir))


def planned_stop(rig):
    return rig.call("monitoring/planned-stop.sh", "all", "30m", PLANNED_STOP_DIR=str(rig.dir), PLANNED_STOP_SUDO="", PLANNED_STOP_MAX="30d")


def host_settings(rig):
    repo = rig.tmp / "repo"
    (repo / "deploy/host-settings").mkdir(parents=True, exist_ok=True)
    (repo / "deploy/host-settings/west.tsv").write_text("/etc/nothing-here\t-\tabsent\n")
    (rig.tmp / "root").mkdir(exist_ok=True)
    return rig.call("check-host-settings.sh", "--host", "west", "--repo", str(repo), "--root", str(rig.tmp / "root"), "--textfile", str(rig.dir))


def module_guard(rig):
    rig.stub("ss", "exit 0")
    (rig.tmp / "src/zhen").mkdir(parents=True, exist_ok=True)
    (rig.tmp / "src/zhen/module.yaml").write_text("name: zhen\nports: [1]\n")
    return rig.call("monitoring/module-listener-guard.sh", str(rig.tmp / "src"), str(rig.dir), MODULE_GUARD_HOST="west")


def host_inventory(rig):
    root = rig.tmp / "root"
    for d in ("etc/systemd/system", "proc/1", "proc/sys/net/ipv4"):
        (root / d).mkdir(parents=True, exist_ok=True)
    (root / "proc/1/comm").write_text("systemd\n")
    (root / "proc/1/cgroup").write_text("0::/init.scope\n")
    (root / "proc/sys/net/ipv4/ip_local_port_range").write_text("32768\t60999\n")
    rig.stub("ss", "echo 'tcp LISTEN 0 128 127.0.0.1:22 0.0.0.0:*'")
    lists = [rig.tmp / "units.txt", rig.tmp / "listeners.txt"]
    for f in lists:
        f.write_text("# nothing is stated\n")
    return rig.call("monitoring/host-inventory.sh", *map(str, lists), str(rig.dir), ROOT=str(root))


def store(rig):
    return subprocess.run(["python3", "-I", str(SCRIPTS / "backup/store-set.py"), "put", str(rig.dir), "store_backup_victoria.prom", "0644"],
                          input="x 1\n", capture_output=True, text=True, check=False, timeout=60)


# The file each writes, the prefix of its temporary names, and the fixed
# temporary name it once took, if it did.
WRITERS = {
    "module-fragments": (modules, "module_zhen.prom", ".module_zhen.prom.", ".module_zhen.prom.tmp"),
    "git-mirror": (git_mirror, "git_mirror.prom", ".git_mirror.prom.", ".git_mirror.prom.tmp"),
    "offsite-copy": (offsite, "well_offsite.prom", ".well_offsite.prom.", ".well_offsite.prom.tmp"),
    "restore-drill": (drill, "well_drill.prom", ".well_drill.prom.", ".well_drill.prom.tmp"),
    "db-backup": (backup, "well_backup.prom", ".well_backup.prom.", ".well_backup.prom.tmp"),
    "platform-schedule": (schedule, "schedule_ioc-audit.prom", ".schedule_ioc-audit.", ".schedule_ioc-audit.tmp"),
    "host-state": (host_state, "host_state.prom", ".host_state.", None),
    "user-units": (user_units, f"user_units_{os.getuid()}.prom", ".user_units.", None),
    "ci-status": (ci_status, "ci_status.prom", ".ci_status.", None),
    "boot-event": (boot_event, "host_boot.prom", ".host_boot.", None),
    "daily-report": (daily_report, "daily_report.prom", ".daily_report.prom.", ".daily_report.tmp"),
    "planned-stop": (planned_stop, "planned_stop.prom", ".planned_stop.", ".planned_stop.tmp"),
    "host-settings": (host_settings, "unheaded_host_settings.prom", ".unheaded_host_settings.prom.", None),
    "module-guard": (module_guard, "module_listeners.prom", ".module_listeners.", None),
    "host-inventory": (host_inventory, "host_inventory.prom", ".host_inventory.", None),
    "store-set": (store, "store_backup_victoria.prom", ".store_backup_victoria.prom.", None),
}
FIXED = [n for n, w in WRITERS.items() if w[3]]
SHELL = [n for n in WRITERS if n not in ("module-guard", "store-set")]


@pytest.fixture
def rig(tmp_path):
    if not shutil.which("jq"):
        pytest.fail("jq is required")
    return Rig(tmp_path)


def written(rig, out):
    f = rig.dir / out
    st = f.lstat()
    assert stat.S_ISREG(st.st_mode) and stat.S_IMODE(st.st_mode) == 0o644 and st.st_size > 0, oct(st.st_mode)


@pytest.mark.parametrize("name", WRITERS)
def test_it_writes_its_own_file_and_no_other(rig, name):
    run, out, _, _ = WRITERS[name]
    p = run(rig)
    assert p.returncode == 0, p.stdout + p.stderr
    written(rig, out)
    assert sorted(f.name for f in rig.dir.iterdir()) == [out]


@pytest.mark.parametrize("name", FIXED)
def test_a_link_under_the_old_temporary_name_leads_nowhere(rig, name):
    run, out, _, fixed = WRITERS[name]
    victim = rig.tmp / "victim"
    victim.write_text("root's own")
    victim.chmod(0o600)
    (rig.dir / fixed).symlink_to(victim)
    p = run(rig)
    assert p.returncode == 0, p.stdout + p.stderr
    assert victim.read_text() == "root's own" and stat.S_IMODE(victim.stat().st_mode) == 0o600
    written(rig, out)
    assert (rig.dir / fixed).is_symlink()


@pytest.mark.parametrize("name", WRITERS)
def test_a_link_to_a_directory_in_the_files_place_takes_nothing(rig, name):
    run, out, _, _ = WRITERS[name]
    away = rig.tmp / "away"
    away.mkdir()
    (rig.dir / out).symlink_to(away)
    p = run(rig)
    assert p.returncode == 0, p.stdout + p.stderr
    assert not list(away.iterdir())
    written(rig, out)


@pytest.mark.parametrize("name", SHELL)
def test_a_write_that_fails_is_said_and_leaves_nothing(rig, name):
    run, _, _, _ = WRITERS[name]
    # Only the move into the directory's file fails.
    rig.stub("mv", f'[[ "${{!#}}" != "{rig.dir}/"* ]] || exit 1\nexec /usr/bin/mv "$@"')
    p = run(rig)
    assert p.returncode != 0
    assert not list(rig.dir.iterdir())


@pytest.mark.parametrize("name", WRITERS)
def test_what_a_killed_run_left_goes_after_an_hour(rig, name):
    run, out, prefix, _ = WRITERS[name]
    suffix = "0123456789abcdef.tmp" if name == "store-set" else "Ab3dEf"
    gone, young = rig.dir / (prefix + suffix), rig.dir / (prefix + ("1123456789abcdef.tmp" if name == "store-set" else "Zb3dEf"))
    other, link, old_dir = rig.dir / ".another.prom.Ab3dEf", rig.dir / (prefix + "link"), rig.dir / (prefix + "dir")
    for f in (gone, young, other):
        f.write_text("half")
    old_dir.mkdir()
    link.symlink_to(other)
    two_hours_ago = time.time() - 7200
    for f in (gone, other, old_dir):
        os.utime(f, (two_hours_ago, two_hours_ago))
    os.utime(link, (two_hours_ago, two_hours_ago), follow_symlinks=False)
    p = run(rig)
    assert p.returncode == 0, p.stdout + p.stderr
    written(rig, out)
    assert sorted(f.name for f in rig.dir.iterdir()) == sorted(f.name for f in (young, other, link, old_dir, rig.dir / out))


# The Go writers: pkg/statefile's own test holds what the call does.
@pytest.mark.parametrize("source", [
    "cmd/audit-sender/main.go", "cmd/crypto-inventory/reconcile.go", "cmd/osv-poller/main.go", "cmd/unheaded-baseline/main.go",
    "cmd/unheaded-crypto-facts/main.go", "cmd/unheaded-watch/sample.go", "cmd/warden/output.go", "cmd/well-retention/metrics.go"])
def test_a_go_writer_writes_by_the_shared_function(source):
    text = (REPO / source).read_text()
    assert "statefile.WriteShared(" in text and "os.CreateTemp(" not in text
