# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""Shell scripts that live outside scripts/ (tomb/, lxd/, routing/, eval/, raft/,
nix/, crates/, services/): none reports a result it did not look at, none removes
or overwrites what it did not make. Each case runs a copy in a small git tree
(Tree, test_check_gates.py); every tool that could reach a host (ssh, scp, sudo,
docker, lxc, systemctl, curl, birdc, qemu) is a stub before the script starts."""
import json
import os
import re
import subprocess

import pytest
from test_check_gates import REPO, tree  # noqa: F401  (tree is a fixture)

pytestmark = pytest.mark.usefixtures("tree")

REACHES_OUT = ["ssh", "scp", "sudo", "docker", "docker-compose", "lxc", "lxd", "zfs", "systemctl", "curl", "wget", "birdc", "ip",
               "sysctl", "modprobe", "qemu-system-x86_64", "protoc", "go", "sleep", "snap", "ping", "ss", "nohup"]


def run(tree, script, *args, cut=None, stdin=None, timeout=60, **env):  # noqa: F811
    """Runs a copy of REPO/<script> in the tree: (exit status, all output).
    cut=(old, new) changes the copy; a tool with no stub of the test's own fails."""
    text = (REPO / script).read_text(encoding="utf-8")
    if cut:
        assert text.count(cut[0]) == 1, cut[0]
        text = text.replace(*cut)
    tree.write(script, text)
    for name in REACHES_OUT:
        if not (tree.bin / name).exists():
            tree.stub(name, f'echo "stub: {name} $*" >&2\nexit 97\n' if name != "sleep" else "exit 0\n")
    p = subprocess.run(["bash", str(tree.root / script), *args], cwd=tree.root.parent, env={**tree.env, **env}, check=False,
                       input=stdin or "", capture_output=True, text=True, timeout=timeout)
    return p.returncode, p.stdout + p.stderr


def calls(tree):  # noqa: F811
    f = tree.root.parent / "calls"
    return f.read_text().splitlines() if f.exists() else []


def recording(tree, name, body="exit 0\n"):  # noqa: F811
    tree.stub(name, f'echo "{name} $*" >>"{tree.root.parent}/calls"\n' + body)


# --- tomb/lich ---------------------------------------------------------------

RUNNER = "tomb/lich/lich-runner.sh"


def test_lich_runner_lists_every_fuzz_function_there_is():
    listed = sorted(re.findall(r'^    "(\d{3}):(Fuzz\w+):', (REPO / RUNNER).read_text(), re.MULTILINE))
    there = sorted((f.name.split("_")[1], fn) for f in (REPO / "tomb/lich/harnesses").glob("lich_*_test.go")
                   for fn in re.findall(r"^func (Fuzz\w+)", f.read_text(), re.MULTILINE))
    assert there and listed == there


GO = """case "$*" in
version) echo "go version go1.27.5 linux/amd64"; exit 0 ;;
"test -c"*) exit 0 ;;
esac
for a in "$@"; do case "$a" in -fuzz=*) name="${a#-fuzz=}" ;; esac; done
echo "$name" >>"$HOME/patterns"
case "$name" in *"${STUB_GONE:-none}"*) echo PASS; exit 0 ;; esac
echo "fuzz: elapsed: 0s, gathering baseline coverage"
case "$name" in *"${STUB_CRASH:-none}"*) echo "panic: boom"; exit 1 ;; esac
echo PASS
"""


def test_lich_runner_passes_when_every_target_fuzzed(tree):  # noqa: F811
    tree.stub("go", GO)
    rc, out = run(tree, RUNNER, "--harness", "001", "--time", "1s", "--output", f"{tree.root}/res")
    assert rc == 0 and "2 passed, 0 failed" in out, out
    assert (tree.root / "res/logs").is_dir() and (tree.root / "res/LICH-REPORT.txt").is_file()
    assert not (tree.root / "tomb/lich/results").exists()
    # A name that another one begins with is not run in its place.
    assert (tree.root.parent / "patterns").read_text().splitlines()[0].endswith("$")


@pytest.mark.parametrize("env", [{"STUB_CRASH": "Roundtrip"}, {"STUB_GONE": "Roundtrip"}])
def test_lich_runner_fails_on_a_crash_and_on_a_target_that_is_gone(tree, env):  # noqa: F811
    tree.stub("go", GO)
    rc, out = run(tree, RUNNER, "--harness", "001", "--output", f"{tree.root}/res", **env)
    assert rc == 1 and "1 passed, 1 failed" in out, out


def test_lich_runner_refuses_a_harness_that_is_none(tree):  # noqa: F811
    tree.stub("go", GO)
    rc, out = run(tree, RUNNER, "--harness", "999", "--output", f"{tree.root}/res")
    assert rc == 2 and "No harness LICH-999" in out, out


def test_lich_runner_reports_on_an_earlier_run(tree):  # noqa: F811
    tree.write("res/logs/lich_001_FuzzMonadWireParse.exitcode", "1\n")
    rc, out = run(tree, RUNNER, "--report-only", "--output", f"{tree.root}/res")
    assert rc == 1 and "[FAIL] LICH-001 FuzzMonadWireParse" in out, out
    rc, out = run(tree, RUNNER, "--report-only")
    assert rc == 2 and "--output" in out, out


def triage(tree, name="run", **files):  # noqa: F811
    for path, text in files.items():
        tree.write(f"{name}/{path.replace('__', '/')}", text)
    (tree.root / name).mkdir(exist_ok=True)
    rc, out = run(tree, "tomb/lich/crash-triage.sh", f"{tree.root}/{name}")
    return rc, out, (tree.root / name / "TRIAGE-REPORT.txt").read_text()


def test_crash_triage_counts_a_crash_file(tree):  # noqa: F811
    tree.write("run/logs/lich_001_FuzzX.log", "panic: boom\n")
    tree.write("run/logs/lich_001_FuzzX.exitcode", "1\n")
    rc, out, report = triage(tree, crashes__lich_001_FuzzX__c1="x")
    assert rc == 0 and "RISK: BLOCK RELEASE" in report, out
    assert "CRITICAL: 1\n" in report, "one crash, counted once"
    # No log at all: unclassified, which is MEDIUM and never a low risk.
    rc, out, report = triage(tree, "nolog", crashes__lich_002_FuzzY__c1="x")
    assert "MEDIUM:   1\n" in report and "RISK: LOW" not in report, report


def test_crash_triage_of_nothing_is_not_a_low_risk(tree):  # noqa: F811
    rc, out, report = triage(tree)
    assert rc == 0 and "RISK: UNKNOWN" in report and "Nothing was triaged" in out, report
    rc, out, report = triage(tree, "clean", logs__a="", **{"logs__h.log": "ok\n", "logs__h.exitcode": "0\n"})
    assert "RISK: LOW" in report, report


def test_crash_triage_says_so_when_there_are_no_results(tree):  # noqa: F811
    rc, out = run(tree, "tomb/lich/crash-triage.sh")
    assert rc == 1 and "No results found" in out, out


def test_crash_triage_finds_a_panic_early_in_a_long_log(tree):  # noqa: F811
    tree.write("run/logs/h.exitcode", "1\n")
    _rc, _out, report = triage(tree, **{"logs__h.log": "panic: boom\n" + "timeout x\n" * 40000})
    assert "CRITICAL: 1\n" in report, report


# --- tomb/dark-mirror ----------------------------------------------------------

DOCKER = """[ "$1" = save ] && echo image >"$3"
[ "$1 $2" = "compose down" ] && [ -n "${STUB_DOWN:-}" ] && exit 1
if [ "$1 $2" = "compose down" ] && [ -z "$GRAFANA_ADMIN_PASSWORD" ]; then echo "required variable" >&2; exit 1; fi
exit 0
"""


def test_load_images_saves_and_loads_every_image(tree):  # noqa: F811
    recording(tree, "docker", DOCKER)
    rc, out = run(tree, "tomb/dark-mirror/load-images.sh", "--save", f"{tree.root}/img")
    assert rc == 0 and "Saved:  4 / 4" in out, out
    assert len((tree.root / "img/checksums.sha256").read_text().splitlines()) == 4
    rc, out = run(tree, "tomb/dark-mirror/load-images.sh", "--load", f"{tree.root}/img")
    assert rc == 0 and "Loaded: 4" in out, out
    (tree.root / "img/checksums.sha256").unlink()
    rc, out = run(tree, "tomb/dark-mirror/load-images.sh", "--load", f"{tree.root}/img")
    assert "the images are not checked" in out, out


ROOT_CHECK = ("    if [[ $EUID -ne 0 ]]; then\n", "    if false; then\n")


def test_dark_mirror_loads_every_image(tree):  # noqa: F811
    recording(tree, "docker")
    for n in "abc":
        tree.write(f"img/{n}.tar", "x")
    script = "tomb/dark-mirror/setup-dark-mirror.sh"
    tree.write("s.sh", (REPO / script).read_text().replace(*ROOT_CHECK).replace('"/tmp/dark-mirror-images"', f'"{tree.root}/img"'))
    p = subprocess.run(["bash", str(tree.root / "s.sh"), "--load-images"], env=tree.env, check=False, capture_output=True, text=True, timeout=60)
    assert p.returncode == 0 and "Loaded 3 Docker image(s)" in p.stdout, p.stdout + p.stderr


def test_dark_mirror_teardown_needs_no_password_and_says_when_it_failed(tree):  # noqa: F811
    recording(tree, "docker", DOCKER)
    tree.write("tomb/dark-mirror/docker-compose.yml", "services: {}\n")
    script = "tomb/dark-mirror/setup-dark-mirror.sh"
    rc, out = run(tree, script, "--teardown", cut=ROOT_CHECK)
    assert rc == 0 and "stopped and removed" in out, out
    rc, out = run(tree, script, "--teardown", cut=ROOT_CHECK, STUB_DOWN="1")
    assert rc == 1 and "may still run" in out and "stopped and removed" not in out, out


def test_attack_report_writes_json_and_fails_without_prometheus(tree):  # noqa: F811
    env = {"REPORTS_DIR": f"{tree.root}/r", "CERYDWYN_ROOT": f"{tree.root}/none"}
    tree.stub("curl", "exit 7\n")
    rc, out = run(tree, "tomb/dark-mirror/attack-report.sh", "--output-dir", f"{tree.root}/r/a", **env)
    assert rc == 1 and "has no metrics" in out, out
    assert json.loads((tree.root / "r/a/summary.json").read_text())["services_up"] is None
    tree.stub("curl", """case "$*" in */-/ready*) exit 0 ;; *count*) echo '{"data":{"result":[{"metric":{},"value":[0,"3"]}]}}' ;;
*) echo '{"data":{"result":[],"alerts":[]}}' ;; esac
""")
    rc, out = run(tree, "tomb/dark-mirror/attack-report.sh", "--output-dir", f"{tree.root}/r/b", **env)
    assert rc == 0, out
    assert json.loads((tree.root / "r/b/summary.json").read_text())["services_up"] == 3
    report = (tree.root / "r/b/attack-report.md").read_text()
    assert "(no data)" in report and "(no logs)" in report, report


# --- tomb/grimoire ---------------------------------------------------------------

def test_collect_docs_takes_what_git_tracks_and_nothing_else(tree):  # noqa: F811
    tree.write(".gitignore", "configs/auth/\n")
    for f in ("go.mod", "CLAUDE.md", "docs/adr/a.md", "docs/adr/sub/b.md", "docs/security/c.md", "configs/x.yaml", "nix/a/b.nix"):
        tree.write(f, "x")
    tree.commit()
    tree.write("configs/auth/dev-users.json", "a secret")
    tree.write("docs/adr/draft.md", "not tracked")
    rc, out = run(tree, "tomb/grimoire/kingdom-docs/collect-kingdom-docs.sh", "--repo-root", str(tree.root), "--output-dir", f"{tree.root.parent}/o")
    o = tree.root.parent / "o"
    assert rc == 0 and "COLLECTION COMPLETE" in out, out
    assert "ADRs: 2 files" in out and (o / "adr/sub/b.md").is_file() and (o / "configs/configs/x.yaml").is_file(), out
    assert not list(o.rglob("dev-users.json")) and not list(o.rglob("draft.md"))


MITRE = "tomb/grimoire/mitre-attck/fetch-mitre-data.sh"
FETCH = """while [ "$1" != -o ]; do shift; done
out="$2"
case "$out" in *"${STUB_DOWN:-none}"*) echo cut >"$out"; exit 22 ;; *"${STUB_JUNK:-none}"*) echo "<html>" >"$out"; exit 0 ;; esac
echo '{"type":"bundle","objects":[]}' >"$out"
"""


def test_mitre_fetch_tries_every_set_and_keeps_the_old_file(tree):  # noqa: F811
    tree.stub("curl", FETCH)
    tree.write("m/ics-attack.json", '{"type":"bundle","objects":[1]}')
    rc, out = run(tree, MITRE, "--output-dir", f"{tree.root}/m", STUB_DOWN="ics-attack")
    assert rc == 1 and "1 data set(s) missing" in out, out
    assert "[1]" in (tree.root / "m/ics-attack.json").read_text()
    assert sorted(p.name for p in (tree.root / "m").iterdir()) == ["enterprise-attack.json", "ics-attack.json", "mobile-attack.json"]


def test_mitre_fetch_refuses_what_is_no_bundle(tree):  # noqa: F811
    tree.stub("curl", FETCH)
    rc, out = run(tree, MITRE, "--output-dir", f"{tree.root}/m", STUB_JUNK="mobile-attack")
    assert rc == 1 and "mobile-attack: not a STIX bundle" in out, out
    rc, out = run(tree, MITRE, "--output-dir", f"{tree.root}/m")
    assert rc == 0 and "DOWNLOAD COMPLETE" in out, out


def test_setup_grimoire_installs_the_search_and_counts_what_is_missing(tree):  # noqa: F811
    tree.write("tomb/grimoire/threat-models/a.md", "x")
    tree.write("tomb/grimoire/bin/zhen-codeindex", '#!/bin/bash\ncase "$*" in *--search*) echo \'{"source":"a"}\' ;; esac\n')
    root = tree.root.parent / "opt"
    text = (REPO / "tomb/grimoire/setup-grimoire.sh").read_text().replace('"/opt/tomb/grimoire"', f'"{root}"')
    text = text.replace("/var/log/tomb", f"{tree.root.parent}/log").replace('    chown -R root:root "${GRIMOIRE_ROOT}"\n', "").replace("$EUID -ne 0", "1 -eq 0")
    tree.write("tomb/grimoire/s.sh", text)
    p = subprocess.run(["bash", str(tree.root / "tomb/grimoire/s.sh")], env=tree.env, check=False, capture_output=True, text=True, timeout=60)
    out = p.stdout + p.stderr
    assert p.returncode == 1 and "Errors:            2" in out, out
    assert (root / "bin/zhen-codeindex").is_file() and (root / "threat-models/a.md").is_file(), out


# --- tomb/cerydwyn -----------------------------------------------------------------

CERYDWYN = "tomb/cerydwyn/cerydwyn.sh"


def test_cerydwyn_says_when_the_model_does_not_answer(tree):  # noqa: F811
    env = {"CERYDWYN_ROOT": f"{tree.root}/c", "GRIMOIRE_ROOT": f"{tree.root}/g"}
    tree.stub("curl", 'case "$*" in */api/tags*) exit 0 ;; esac\ncat >/dev/null\nexit 22\n')
    for mode in ([], ["--no-stream"]):
        rc, out = run(tree, CERYDWYN, *mode, "threat?", **env)
        assert rc == 1 and "No complete response from Ollama" in out, out
    # Half an answer is not an answer.
    tree.stub("curl", 'case "$*" in */api/tags*) exit 0 ;; esac\ncat >/dev/null\necho \'{"response":"ha"}\'\n')
    rc, out = run(tree, CERYDWYN, "threat?", **env)
    assert rc == 1 and "ha" in out, out


def test_cerydwyn_sends_a_context_longer_than_an_argument(tree):  # noqa: F811
    tree.write("crash.txt", "x" * 300_000)
    tree.stub("curl", f"""case "$*" in */api/tags*) exit 0 ;; esac
cat >"{tree.root}/sent"
echo '{{"response":"hel"}}'
echo '{{"response":"lo","done":true}}'
""")
    rc, out = run(tree, CERYDWYN, "--context-file", f"{tree.root}/crash.txt", "threat?",
                  CERYDWYN_ROOT=f"{tree.root}/c", GRIMOIRE_ROOT=f"{tree.root}/g")
    assert rc == 0 and "hello" in out, out[-500:]
    sent = json.loads((tree.root / "sent").read_text())
    assert "x" * 300_000 in sent["prompt"] and sent["stream"] is True


def test_setup_cerydwyn_counts_every_failure(tree):  # noqa: F811
    script = "tomb/cerydwyn/setup-cerydwyn.sh"
    text = (REPO / script).read_text().replace('"/opt/tomb"', f'"{tree.root}/none"').replace('main "$@"\n', "verify_installation\n")
    tree.write("s.sh", text)
    p = subprocess.run(["bash", str(tree.root / "s.sh"), "--skip-model"], env=tree.env, check=False, capture_output=True, text=True, timeout=60)
    assert p.returncode == 5 and "completed with 5 error(s)" in p.stdout, p.stdout


def test_setup_cerydwyn_installs_only_what_the_caller_wrote(tree):  # noqa: F811
    script = "tomb/cerydwyn/setup-cerydwyn.sh"
    text = (REPO / script).read_text().replace('main "$@"\n', 'take "$OLLAMA_SRC" "$HOME/out-o"; take "$MODEL_SRC" "$HOME/out-m"; echo taken\n')
    tree.write("s.sh", text)
    home = tree.root.parent
    ollama, model = tree.root / "o", tree.root / "m"

    def setup(*args):
        env = {**tree.env, "HOME": str(home)}
        env.pop("SUDO_UID", None)
        p = subprocess.run(["bash", str(tree.root / "s.sh"), "--ollama", str(ollama), "--model", str(model), *args], env=env, check=False,
                           capture_output=True, text=True, timeout=60)
        return p.returncode, p.stdout + p.stderr

    ollama.write_text("O")
    model.write_text("M")
    ollama.chmod(0o755)
    model.chmod(0o644)
    rc, out = setup()
    assert rc == 0 and "taken" in out and (home / "out-o").read_text() == "O" and (home / "out-m").read_text() == "M", out
    for mode in (0o664, 0o646):
        model.chmod(mode)
        rc, out = setup()
        assert rc == 1 and "not installed" in out, out
    model.chmod(0o644)
    # Somebody else's file under the expected name.
    tree.stub("stat", 'case "$*" in *%u*) echo 4711 ;; *) echo 644 ;; esac\n')
    rc, out = setup()
    assert rc == 1 and "uid 4711" in out, out
    (tree.bin / "stat").unlink()
    ollama.unlink()
    ollama.symlink_to(model)
    rc, out = setup()
    assert rc == 1 and "not a plain file" in out, out
    rc, out = setup("--model")
    assert rc == 1 and "needs a file" in out, out


# --- tomb/ansible, tomb/Makefile ------------------------------------------------------

def test_tomb_playbooks_copy_files_that_exist():
    books = sorted((REPO / "tomb/ansible").glob("playbook-*.yml"))
    named = [(b.name, src) for b in books for src in re.findall(r'src: "?((?:files|templates)/[^"\s]+)', b.read_text())]
    assert len(named) >= 5, named
    assert [n for n in named if not (REPO / "tomb/ansible" / n[1]).is_file()] == []


def test_tomb_grafana_has_no_password_of_the_repo():
    ini = (REPO / "tomb/ansible/templates/grafana.ini.j2").read_text()
    assert re.findall(r"^admin_password = (.*)$", ini, re.MULTILINE) == ["$__file{ {{- mirror_root }}/grafana/admin-password}"]
    assert "/grafana/admin-password" in (REPO / "tomb/ansible/playbook-dark-mirror.yml").read_text()


def make(tree, target, **env):  # noqa: F811
    p = subprocess.run(["make", "-f", str(REPO / "tomb/Makefile"), target], cwd=tree.root, env={**tree.env, **env}, check=False,
                       capture_output=True, text=True, timeout=60)
    return p.returncode, p.stdout + p.stderr


def test_tomb_make_airgap_is_only_intact_when_the_tomb_says_so(tree):  # noqa: F811
    tree.stub("ssh", SSH)
    tree.stub("ping", PING)
    rc, out = make(tree, "test-airgap")
    assert rc == 0 and "[PASS] Air-gap intact" in out, out
    rc, out = make(tree, "test-airgap", NET="0")
    assert rc != 0 and "AIR-GAP VIOLATION" in out and "8.8.8.8" in out and "1.1.1.1" in out and "[PASS]" not in out, out
    rc, out = make(tree, "test-airgap", LOOP="2")
    assert rc != 0 and "not verified" in out and "[PASS]" not in out, out
    tree.stub("ssh", "exit 255\n")
    rc, out = make(tree, "test-airgap")
    assert rc != 0 and "not verified" in out and "[PASS]" not in out, out


@pytest.mark.parametrize("target", ["test-connectivity", "test-layers", "test-services"])
def test_tomb_make_tests_fail_when_a_line_says_fail(tree, target):  # noqa: F811
    good = 'systemctl() { :; }; curl() { :; }; ping() { :; }; test() { [ "$1" != -d ] && [ "$1" != -f ] && builtin test "$@" || [ "$#" -eq 2 ]; }; sudo() { echo DROP; }; '
    tree.stub("ssh", f"""exec bash -c '{good}'"${{@: -1}}"\n""")
    rc, out = make(tree, target)
    assert rc == 0 and "[FAIL]" not in out and "[PASS]" in out, out
    for broken in ("systemctl() { return 3; }; curl() { return 7; }; ping() { return 1; }; sudo() { :; }; ", None):
        tree.stub("ssh", f"""exec bash -c '{good}{broken}'"${{@: -1}}"\n""" if broken else "exit 255\n")
        rc, out = make(tree, target)
        assert rc != 0 and "[FAIL]" in out, out


# --- tomb/provision.sh ----------------------------------------------------------------

PROVISION = "tomb/provision.sh"
# ssh runs the command here, as the Tomb's login shell would; sudo marks what ran under it.
SSH = 'exec bash -c "${@: -1}"\n'
SUDO = '[ "$1" = -n ] && shift\nAS=root exec "$@"\n'
PING = 'case "$*" in *127.0.0.1*) exit "${LOOP:-0}" ;; *) exit "${NET:-1}" ;; esac\n'


def functions(tree, body, **env):  # noqa: F811
    """Runs body with provision.sh's functions and no main."""
    return run(tree, PROVISION, cut=('main "$@"\n', "RETRY_DELAY=0\n" + body + "\n"), **env)


def test_provision_airgap_is_only_verified_by_the_tomb_itself(tree):  # noqa: F811
    tree.stub("ssh", SSH)
    tree.stub("ping", PING)
    rc, out = functions(tree, "verify_airgap")
    assert rc == 0 and "Air-gap verified" in out, out
    rc, out = functions(tree, "verify_airgap", NET="0")
    assert rc == 1 and "AIR-GAP VIOLATION" in out, out
    rc, out = functions(tree, "verify_airgap", LOOP="2")
    assert rc == 1 and "not verified" in out, out
    tree.stub("ssh", "exit 255\n")
    rc, out = functions(tree, "verify_airgap")
    assert rc == 1 and "not verified" in out and "Air-gap verified" not in out, out


def test_provision_runs_all_of_a_root_command_as_root(tree):  # noqa: F811
    tree.stub("ssh", SSH)
    tree.stub("sudo", SUDO)
    f = tree.root / "unit"
    rc, out = functions(tree, f"tomb_root 'echo \"${{AS:-user}}\" > {f}; echo \"${{AS:-user}} it'\"'\"'s\" >> {f}'")
    assert rc == 0 and f.read_text() == "root\nroot it's\n", out


def test_provision_tries_a_connection_again_and_a_command_once(tree):  # noqa: F811
    recording(tree, "ssh", "exit 1\n")
    _rc, out = functions(tree, "tomb_exec false || echo rc=$?")
    assert "rc=1" in out and len(calls(tree)) == 1, out
    recording(tree, "ssh", "exit 255\n")
    _rc, out = functions(tree, "tomb_exec true || echo rc=$?")
    assert "rc=255" in out and len(calls(tree)) == 4, out


def test_provision_gives_scp_the_port_in_a_form_it_takes(tree):  # noqa: F811
    recording(tree, "scp")
    rc, _out = functions(tree, "tomb_scp a b", TOMB_SSH_PORT="2022")
    assert rc == 0 and "-o Port=2022" in calls(tree)[0] and " -p " not in calls(tree)[0], calls(tree)


def test_provision_dry_run_goes_to_the_end_and_reaches_nothing(tree):  # noqa: F811
    recording(tree, "ssh", "exit 1\n")
    recording(tree, "scp", "exit 1\n")
    rc, out = run(tree, PROVISION, "--dry-run")
    assert rc == 0 and "Provisioning complete" in out and calls(tree) == [], out[-1500:]
    # Grafana's password is made on the Tomb: none is in what is sent.
    assert "admin_password = $__file{/opt/tomb/dark-mirror/grafana/admin-password}" in out
    assert "changeme" not in out


def test_provision_verify_fails_when_checks_fail(tree):  # noqa: F811
    tree.stub("ssh", "exit 1\n")
    rc, out = run(tree, PROVISION, "--phase", "verify")
    assert rc == 1 and "0/12 CHECKS PASSED" in out and "Provisioning complete" not in out, out


# --- lxd/ --------------------------------------------------------------------------------

def test_lxd_examples_clean_up_only_what_they_launched(tree):  # noqa: F811
    recording(tree, "lxc", """case "$*" in
"list user.unheaded-example=true --format=csv --columns=n") echo shield ;;
list*) printf 'pihole,RUNNING\\nshield,RUNNING\\n' ;;
esac
""")
    rc, _out = run(tree, "lxd/LAUNCH_EXAMPLES.sh", "cleanup", stdin="yes\n")
    assert rc == 0 and [c for c in calls(tree) if "delete" in c] == ["lxc delete -f shield"], calls(tree)
    run(tree, "lxd/LAUNCH_EXAMPLES.sh", "all")
    launched = [c for c in calls(tree) if c.startswith("lxc launch")]
    assert len(launched) == 25 and all("user.unheaded-example=true" in c for c in launched)


LXC = """case "$1 $2" in
"network show"|"storage show"|"profile show") case " ${STUB_HAVE:-} " in *" $3 "*) exit 0 ;; *) exit 1 ;; esac ;;
"storage create") exit "${STUB_STORAGE:-0}" ;;
"info "*) [ "$#" -eq 1 ] && exit 0; exit 1 ;;
launch*) case "$3" in *"${STUB_NOLAUNCH:-none}") exit 1 ;; esac ;;
"exec "*) case "$*" in *systemctl*) exit "${STUB_START:-0}" ;; esac ;;
esac
exit 0
"""


def test_lxd_deploy_keeps_what_is_there_and_fails_without_storage(tree):  # noqa: F811
    recording(tree, "lxc", LXC)
    tree.write("lxd/profiles/unheaded-base.yaml", "x")
    rc, out = run(tree, "lxd/deploy.sh", "profiles", STUB_HAVE="unheaded-base")
    assert rc == 0 and not [c for c in calls(tree) if "profile create" in c], out
    rc, out = run(tree, "lxd/deploy.sh", "init", STUB_STORAGE="1")
    assert rc != 0 and "Initialization complete" not in out, out
    rc, out = run(tree, "lxd/deploy.sh", "init")
    assert rc == 0 and "Initialization complete" in out, out


@pytest.mark.parametrize("host,have", [("a", "unheaded unheaded-ssd"), ("b", "unheaded-outpost unheaded-minimal")])
def test_lxd_host_init_fails_without_its_network_or_pool(tree, host, have):  # noqa: F811
    tree.stub("lxc", LXC)
    tree.stub("lxd", 'case "$1" in --version) echo 5.21 ;; *) cat >/dev/null; exit 1 ;; esac\n')
    script = f"lxd/hosts/host-{host}/init.sh"
    text = (REPO / script).read_text().replace("$EUID -ne 0", "1 -eq 0").replace('"/opt/unheaded/bin"', f'"{tree.root}/opt"')
    tree.write(script, text)
    tree.write(f"lxd/hosts/host-{host}/preseed.yaml", "x")

    def go(have):
        return subprocess.run(["bash", str(tree.root / script)], env={**tree.env, "STUB_HAVE": have}, check=False, capture_output=True,
                              text=True, timeout=60)
    for one in have.split():
        p = go(one)
        assert p.returncode == 1 and "does not exist" in p.stderr and "complete" not in p.stderr, p.stderr
    p = go(have)
    assert p.returncode == 0, p.stderr


@pytest.mark.parametrize("script", ["lxd/hosts/host-a/launch-all.sh", "lxd/hosts/host-b/launch-minimal.sh"])
def test_lxd_launchers_go_on_and_count_what_failed(tree, script):  # noqa: F811
    recording(tree, "lxc", LXC)
    tree.stub("sleep", "exit 0\n")
    text = (REPO / script).read_text().replace("/opt/unheaded/bin/${svc_name}\"", f"{tree.root}/b/${{svc_name}}\"")
    tree.write(script, text)
    names = sorted({c.split('"')[1] for c in text.splitlines() if c.startswith("push_and_start_service \"")} |
                   {"kanban", "timeguru", "developer", "lore", "busboy", "kingdom", "blackmage", "moatghost", "prometheus",
                    "victoriametrics", "loki", "grafana"})
    for n in names:
        tree.write(f"b/{n}", "x")

    def go(**env):
        return subprocess.run(["bash", str(tree.root / script)], env={**tree.env, **env}, check=False, capture_output=True, text=True, timeout=60)
    p = go()
    assert p.returncode == 0 and "launched successfully" in p.stderr, p.stdout + p.stderr
    p = go(STUB_NOLAUNCH="wotan")
    assert p.returncode == 1 and "Failed to launch (1)" in p.stdout and "gateway" in p.stdout, p.stdout + p.stderr
    p = go(STUB_START="1")
    assert p.returncode == 1 and "wotan: service not started" in p.stdout, p.stdout
    (tree.root / "b/wotan").unlink()
    p = go()
    assert p.returncode == 1 and "wotan: no binary" in p.stdout, p.stdout


# --- routing/ -----------------------------------------------------------------------------

def test_mpls_setup_refuses_an_interface_that_is_not_there(tree):  # noqa: F811
    recording(tree, "sysctl")
    recording(tree, "modprobe")
    tree.stub("ip", '[ "$3" = "${STUB_IF:-lo}" ]\n')
    rc, out = run(tree, "routing/mpls/setup-mpls-kernel.sh", "wg0")
    assert rc == 1 and calls(tree) == [] and "complete" not in out, out
    rc, out = run(tree, "routing/mpls/setup-mpls-kernel.sh", "wg0", STUB_IF="wg0")
    assert rc == 0 and "sysctl -w net.mpls.conf.wg0.input=1" in calls(tree), out


def test_bird_check_fails_when_the_session_is_down(tree):  # noqa: F811
    tree.stub("ip", "echo 'fd00:dead:beef::/64 dev x'\n")
    tree.stub("birdc", 'case "$*" in "show protocols forge") echo "forge BGP --- ${STATE:-up Established}" ;; esac\n')
    rc, out = run(tree, "routing/bird/bird-check.sh")
    assert rc == 0, out
    rc, out = run(tree, "routing/bird/bird-check.sh", STATE="start Active")
    assert rc == 1, out
    tree.stub("birdc", "exit 1\n")
    rc, out = run(tree, "routing/bird/bird-check.sh")
    assert rc == 1, out


# --- eval/, services/, crates/ ------------------------------------------------------------

def test_memory_ablation_keeps_graded_results_and_fails_on_an_error(tree):  # noqa: F811
    script = "eval/memory-ablation/run.sh"
    tree.write("pw", "x")
    tree.write("eval/memory-ablation/prompts.jsonl",
               json.dumps({"id": "p1", "kind": "k", "prior": "Q: a?\nA: b", "prompt": "and?"}) + "\n")
    tree.stub("date", "echo 2026-01-02\n")
    env = {"ZHEN_UI_USER": "u", "ZHEN_UI_PASSWORD_FILE": f"{tree.root}/pw"}
    out_file = tree.root / "eval/memory-ablation/results-2026-01-02.md"
    # curl without -f calls an HTTP error a success, with the error page as its answer.
    tree.stub("curl", """case "$*" in */api/v1/query*) ;; */auth/login*) cat >/dev/null; exit 0 ;; *) exit 0 ;; esac
if [ -n "${STUB_500:-}" ] && [[ "$*" = *"$STUB_500"* ]]; then case "$1" in -*f*) exit 22 ;; esac; echo '{"error":"down"}'; exit 0; fi
printf '{"answer":"%s"}' "$(printf 'a%.0s' $(seq 1 200))"
""")
    for question in ("a?", "and?"):     # the priming turn, and the one that is graded
        rc, out = run(tree, script, STUB_500=f'"question": "{question}"', **env)
        assert rc != 0 and not out_file.exists(), out
    rc, out = run(tree, script, **env)
    assert rc == 0 and f"| p1 | k | {'a' * 140} | {'a' * 140} |" in out_file.read_text(), out
    out_file.write_text("graded")
    rc, out = run(tree, script, **env)
    assert rc == 1 and out_file.read_text() == "graded", out
    out_file.unlink()
    tree.write("eval/memory-ablation/prompts.jsonl", "\n")
    rc, out = run(tree, script, **env)
    assert rc == 1 and "no prompts" in out, out


def test_wotan_proto_generator_runs_from_anywhere_with_pinned_plugins(tree):  # noqa: F811
    recording(tree, "go", 'case "$1" in env) echo "$HOME/go" ;; esac\n')
    tree.stub("protoc", 'ls *.proto >/dev/null || exit 1\nfor n in chat topic; do echo "package chatpb" >$n.pb.go; chmod 644 $n.pb.go; done\n')
    tree.write("services/wotan/proto/chat.proto", "x")
    tree.without("protoc-gen-go", "protoc-gen-go-grpc")
    rc, out = run(tree, "services/wotan/proto/generate.sh")
    assert rc == 0, out
    installs = [c for c in calls(tree) if c.startswith("go install")]
    assert len(installs) == 2 and "@latest" not in "".join(installs), installs
    f = tree.root / "services/wotan/proto/chat.pb.go"
    assert f.stat().st_mode & 0o777 == 0o644 and f.read_text().startswith("// SPDX-License-Identifier"), oct(f.stat().st_mode)


def test_vendor_xv6_leaves_a_tree_that_is_there(tree):  # noqa: F811
    recording(tree, "git", 'case "$1" in clone) mkdir -p "$3" ;; rev-parse) echo 0123456789abcdef ;; esac\n')
    script = "crates/xv6-mbc/scripts/vendor-xv6.sh"
    tree.write("crates/xv6-mbc/upstream/kernel/ours.c", "ours")
    rc, out = run(tree, script)
    assert rc == 1 and (tree.root / "crates/xv6-mbc/upstream/kernel/ours.c").is_file() and calls(tree) == [], out
    (tree.root / "crates/xv6-mbc/upstream").rename(tree.root / "old")
    rc, out = run(tree, script)
    assert rc == 0, out


# --- tests of tests: a fault early in a long plan is seen ------------------------------------

def test_the_zhen_plan_tests_see_a_fault_early_in_a_long_plan(tree):  # noqa: F811
    """grep -q leaves at the first match; the printf before it then dies of the
    closed pipe, and under pipefail the match counted as none."""
    text = (REPO / "tests/scripts/test_zhen_dev.sh").read_text()
    body = text[text.index("has() {"):text.index("nothing() {")]
    tree.write("t.sh", 'set -euo pipefail\nfail() { echo FAIL; exit 1; }\nout="bad $(seq 1 60000)"\n' + body + "hasnt '^bad'\n")
    p = subprocess.run(["bash", str(tree.root / "t.sh")], check=False, capture_output=True, text=True, timeout=60)
    assert p.returncode == 1 and "FAIL" in p.stdout, p.stderr
    # 3000 routes, one with its parameter left in, all else as the real script prints it.
    routes = ["GET /", "GET /api/v1/highlight.css", "GET /health", "GET /static/", "GET /a/<id>"] + [f"GET /r{i}" for i in range(3000)]
    tree.write("cmd/zhen-app/internal/gate/testdata/routes.golden", "\n".join(routes) + "\n")
    plan = [f"{r} {who} {'open' if n < 4 else '401|403'}" for n, r in enumerate(routes) for who in ("bare", "same-origin", "cross-site")]
    plan[-6:] = ["POST /api/v1/highlight bare 401|403", *plan[-5:-1], "POST /api/v1/query cross-site 401|403"]
    tree.write("plan", "\n".join(plan) + "\n")
    tree.write("scripts/zhen-lan-proof.sh", f"cat {tree.root}/plan\n")
    rc, out = run(tree, "tests/scripts/test_zhen_lan_proof.sh")
    assert rc == 1 and "a path parameter was left" in out, out


# --- raft/start-zhen.sh, nix/yggdrasil ------------------------------------------------------

def test_start_zhen_fails_when_the_front_is_not_ready(tree):  # noqa: F811
    tree.stub("systemctl", 'case "$*" in *is-active*) exit 0 ;; esac\nexit 1\n')
    tree.stub("ss", "exit 0\n")
    tree.stub("curl", 'case "$*" in *20112/ready*) exit "${FRONT:-0}" ;; esac\necho "{}"\n')
    env = {"XDG_RUNTIME_DIR": f"{tree.root}/run", "ZHEN_START_WAIT": "2"}
    rc, out = run(tree, "raft/start-zhen.sh", **env)
    assert rc == 0, out
    rc, out = run(tree, "raft/start-zhen.sh", FRONT="7", **env)
    assert rc == 1 and "not ready" in out, out


SMOKE = "nix/yggdrasil/tests/smoke-boot.sh"


def test_smoke_boot_fails_when_the_doctor_or_a_check_fails(tree):  # noqa: F811
    tree.write("a.qcow2", "x")
    recording(tree, "qemu-system-x86_64", """while [ "$1" != -pidfile ]; do shift; done
timeout 20 tail -f /dev/null >/dev/null 2>&1 & echo $! >"$2"
echo $! >"$HOME/qemu-pid"
""")
    # The last command holds the image's own checks: run them here, where curl is a stub.
    tree.stub("ssh", """last="${@: -1}"
case "$last" in *doctor*) echo report; exit "${DOCTOR:-0}" ;; *pipefail*) exec bash -c "$last" ;; esac
""")
    tree.stub("upc-bootctl", "exit 0\n")
    tree.stub("systemctl", "echo enabled\n")
    tree.stub("curl", "exit 7\n")
    env = {"IMAGE": f"{tree.root}/a.qcow2"}
    rc, out = run(tree, SMOKE, DOCTOR="3", **env)
    assert rc == 1 and "yggdrasil-doctor upc exited 3" in out and "report" in out, out
    rc, out = run(tree, SMOKE, **env)
    assert rc != 0 and "tty-bridge unreachable" in out and "PASSED" not in out and "monad-cpu-ebpf.o" not in out, out
    assert "hostfwd=tcp:127.0.0.1:2222-:22" in calls(tree)[0] and "stdio" not in calls(tree)[0]
    pid = int((tree.root.parent / "qemu-pid").read_text())
    with pytest.raises(ProcessLookupError):
        for _ in range(50):
            os.kill(pid, 0)
            subprocess.run(["/usr/bin/sleep", "0.1"], check=True)
