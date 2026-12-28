# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The builders, checks and helpers of scripts/ that had no test: none reports
a result it did not look at, none removes or overwrites what it did not make.
Each case runs a copy in a small git tree (Tree, test_check_gates.py); every
tool that could reach the host (sudo, docker, lxc, cargo, go, curl) is a stub."""
import re
import subprocess

import pytest
from test_check_gates import REPO, tree  # noqa: F401  (tree is a fixture)

pytestmark = pytest.mark.usefixtures("tree")


def run(tree, script, *args, timeout=60, **env):  # noqa: F811
    """Runs a copy of scripts/<script> in the tree: (exit status, all output)."""
    dst = tree.root / "scripts" / script
    dst.parent.mkdir(parents=True, exist_ok=True)
    dst.write_bytes((REPO / "scripts" / script).read_bytes())
    dst.chmod(0o755)
    p = subprocess.run(["bash", str(dst), *args], cwd=tree.root, env={**tree.env, **env}, check=False,
                       stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=timeout)
    return p.returncode, p.stdout + p.stderr


# --- what a clean-up may reach ----------------------------------------------

KEPT = ["secrets/token", ".env", "data/kanban.db", "configs/keys/a.key", "sub/x.pem", "raft/models/m.gguf",
        "docker-compose.override.yml", "cmd/kanban-app/data/k.db-wal", ".claude/settings.local.json"]
GONE = ["bin/tool", "target/debug/x", "coverage.out", "sub/__pycache__/a.pyc"]


def ignored_files(tree):  # noqa: F811
    tree.write(".gitignore", "secrets/\n.env\n/data/\nconfigs/keys/\n*.pem\nraft/models/\ndocker-compose.override.yml\n*.db-wal\n"
               "cmd/*/data/\n.claude/\nbin/\ntarget/\ncoverage.out\n__pycache__/\n*.swp\n")
    tree.write("notes.bak", "tracked")
    tree.write("sub/keep.txt", "tracked")
    tree.commit()
    for f in KEPT + GONE:
        tree.write(f, "x")
    tree.write("mine.bak", "neither tracked nor ignored")


def test_clean_artifacts_keeps_what_no_build_makes(tree):  # noqa: F811
    ignored_files(tree)
    rc, out = run(tree, "clean-artifacts.sh", "--nuke")
    assert rc == 0, out
    assert [f for f in KEPT if not (tree.root / f).exists()] == []
    assert [f for f in GONE if (tree.root / f).exists()] == []
    assert not (tree.root / "target").exists() and not (tree.root / "sub/__pycache__").exists()
    assert (tree.root / "notes.bak").exists() and (tree.root / "mine.bak").exists()


def test_clean_artifacts_dry_run_says_what_the_real_one_does(tree):  # noqa: F811
    ignored_files(tree)
    rc, out = run(tree, "clean-artifacts.sh")
    assert rc == 0, out
    assert "bin/tool" in out and "secrets" not in out and ".bak" not in out
    assert all((tree.root / f).exists() for f in KEPT + GONE)


def test_cross_compile_leaves_an_elf_it_did_not_make(tree):  # noqa: F811
    tree.write("demo/a.c", "int main;")
    tree.write("demo/a.elf", "mine")
    tree.stub("riscv64-unknown-elf-gcc", 'while [ $# -gt 0 ]; do [ "$1" = -o ] && echo elf >"$2"; shift; done\n')
    tree.stub("riscv64-unknown-elf-size", "exit 0\n")
    tree.write("target/release/rv32i-to-mbc", '#!/bin/bash\nfor a in "$@"; do case $a in *.mbc) echo mbc >"$a";; esac; done\n')
    (tree.root / "target/release/rv32i-to-mbc").chmod(0o755)
    rc, out = run(tree, "cross-compile.sh", "demo/a.c", "demo/a.mbc")
    assert rc == 0 and (tree.root / "demo/a.mbc").read_text() == "mbc\n", out
    assert (tree.root / "demo/a.elf").read_text() == "mine"


@pytest.mark.parametrize("script", ["run-coding-gate.sh", "coding-gate-probe.sh", "coding-gate-agent.sh"])
def test_a_graded_result_is_not_overwritten(tree, script):  # noqa: F811
    gate_tree(tree, "exit 0")
    out_file = tree.root / "eval/coding-gate/out.md"
    if script == "run-coding-gate.sh":
        today = subprocess.run(["date", "+%Y-%m-%d"], check=True, capture_output=True, text=True).stdout.strip()
        name = re.search(r'^RESULTS="([^"]+)"', (REPO / "scripts" / script).read_text(encoding="utf-8"), re.MULTILINE).group(1)
        out_file = tree.root / name.replace("${DATE}", today)
        assert "$" not in str(out_file)
    out_file.write_text("graded by hand")
    rc, out = run(tree, script, PROBE_OUT=str(out_file))
    assert rc == 1 and "exists" in out, out
    assert out_file.read_text() == "graded by hand"


# --- a run nothing answered -------------------------------------------------

def gate_tree(tree, body):  # noqa: F811
    tree.write("eval/coding-gate/prompts.jsonl", '{"id": "syntax-go", "kind": "syntax", "language": "go", "prompt": "p"}\n')
    tree.write("eval/coding-gate/RESULTS-TEMPLATE.md", "t\n")
    for name in ("zhen-rag", "zhen-agent"):
        tree.write(f"bin/{name}", f"#!/bin/bash\n{body}\n")
        (tree.root / "bin" / name).chmod(0o755)
    tree.stub("curl", "exit 0\n")
    tree.stub("sha256sum", "echo 0 -\n")  # the real one reads this host's model, gigabytes of it


@pytest.mark.parametrize("script", ["run-coding-gate.sh", "coding-gate-probe.sh", "coding-gate-agent.sh"])
def test_a_prompt_with_no_answer_fails_the_run(tree, script):  # noqa: F811
    gate_tree(tree, "exit 7")
    rc, out = run(tree, script, PROBE_OUT="eval/coding-gate/out.md")
    assert rc == 1 and "1 of 1 prompts got no answer" in out, out


def test_a_prompt_answered_is_a_run(tree):  # noqa: F811
    gate_tree(tree, "echo 'if err != nil'")
    rc, out = run(tree, "coding-gate-probe.sh", PROBE_OUT="eval/coding-gate/out.md")
    assert rc == 0, out


def test_the_ci_gate_is_not_ok_when_nothing_answered(tree):  # noqa: F811
    gate_tree(tree, "exit 7")
    tree.write("scripts/coding-gate-probe.sh", (REPO / "scripts/coding-gate-probe.sh").read_text(encoding="utf-8"))
    rc, out = run(tree, "coding-gate-ci.sh")
    assert rc != 0 and "CI GATE: OK" not in out, out


def test_the_webui_run_reads_an_error_as_one(tree):  # noqa: F811
    gate_tree(tree, "exit 0")
    tree.write("login", "x")
    tree.stub("curl", 'case "$*" in *auth/login*) cat >/dev/null ;; *api/v1/query*) echo "{}"; exit 22 ;; esac\n')
    rc, out = run(tree, "run-coding-gate-via-webui.sh", ZHEN_UI_USER="u", ZHEN_UI_PASSWORD_FILE=str(tree.root / "login"))
    assert rc == 1 and "1 of 1 prompts got no answer" in out, out
    (res,) = (tree.root / "eval/coding-gate").glob("results-via-webui-*.md")
    assert "status: FAILED" in res.read_text(encoding="utf-8")


def test_sanitization_check_needs_a_doc(tree):  # noqa: F811
    rc, out = run(tree, "probe-sanitization-check.sh")
    assert rc == 1 and "nothing was read" in out, out


def test_drift_detect_needs_a_layer_and_reads_every_one(tree):  # noqa: F811
    rc, out = run(tree, "drift-detect.sh", TERRAGRUNT="true")
    assert rc == 1, out
    tree.write("deploy/tofu/environments/lab/dns/terragrunt.hcl", "")
    tree.write("deploy/tofu/.state/lab/dns/terraform.tfstate", "{}")
    tree.stub("terragrunt", "exit 2\n")
    rc, out = run(tree, "drift-detect.sh")
    assert rc == 2 and "DRIFT in lab/dns" in out, out


def test_kingdom_health_takes_go_tests_own_answer():
    text = (REPO / "scripts/kingdom-health.sh").read_text(encoding="utf-8")
    assert "242" not in text and "./... 2>&1) && exit 0" in text


def test_boot_linux_without_the_tool_booted_nothing():
    text = (REPO / "scripts/boot-linux.sh").read_text(encoding="utf-8")
    tail = text[text.index("nothing was booted"):]
    assert "exit 1" in tail.split("\nfi")[0], tail


def test_the_smoke_run_of_ascend_names_no_fixed_count_or_file():
    text = (REPO / "scripts/ascend-linux-smoke.sh").read_text(encoding="utf-8")
    assert "251" not in text and "/upc-tty-bridge.smoke" not in text and "target/*" not in text


def test_the_sealed_cask_is_built_from_the_locked_crates():
    text = (REPO / "scripts/build-sealed-cask.sh").read_text(encoding="utf-8")
    builds = re.findall(r"^[^#\n]*cargo build.*$", text, re.MULTILINE)
    assert builds and all("--locked" in b for b in builds), builds


def test_ci_local_skips_nothing_that_should_be_there():
    text = (REPO / "scripts/ci-local.sh").read_text(encoding="utf-8")
    assert "Cargo.toml not present" not in text
    for step in ("gosec", "GPL Boundary Check"):
        assert f'run_step "{step}' in text and f'skip_step "{step}' not in text, step
    assert 'run_step "SPDX Headers" scripts/check-spdx.sh' in text
    assert not [ln for ln in text.splitlines() if re.search(r"cargo (check|test|build) (?!.*--locked)", ln) and not ln.lstrip().startswith("#")]


def test_qa_smoke_counts_the_containers_it_read(tree):  # noqa: F811
    tree.write("docker-compose.yml", "name: t\n")
    tree.stub("docker", "exit 0\n")
    for name in ("curl", "pgrep"):
        tree.stub(name, "exit 7\n")
    _, out = run(tree, "qa-smoke.sh")
    line = next(ln for ln in out.splitlines() if "no-repeated-entrypoint" in ln)
    assert "FAIL" in line and "none-read" in line, line


# --- a failure that read as an answer -----------------------------------------

def pihole(tree, adlist, used):  # noqa: F811
    tree.stub("dig", "echo 192.0.2.7\n")
    tree.stub("sleep", "exit 0\n")
    tree.stub("sudo", f'''echo "$*" >>"{tree.root}/calls"
case "$*" in
*"FROM adlist WHERE"*) {adlist} ;;
*"SELECT domain"*) {used} ;;
*) echo 5 ;;
esac
''')
    rc, out = run(tree, "pihole-add-list.sh", "https://lists.example.invalid/a", "test")
    return rc, out, (tree.root / "calls").read_text()


@pytest.mark.parametrize(("adlist", "used"), [("exit 1", "echo a.example"), ("echo", "echo a.example"),
                                              ("echo 0", "exit 1"), ("echo 0", ":")])
def test_pihole_add_list_stops_when_it_cannot_read(tree, adlist, used):  # noqa: F811
    rc, out, calls = pihole(tree, adlist, used)
    assert rc == 1 and "FAIL: cannot read" in out, out
    assert "INSERT" not in calls


def test_pihole_add_list_knows_a_list_that_is_there(tree):  # noqa: F811
    rc, out, calls = pihole(tree, "echo 1", "echo a.example")
    assert rc == 0 and "already there" in out, out
    assert "INSERT" not in calls


def test_pihole_add_list_takes_no_quote(tree):  # noqa: F811
    tree.stub("sudo", f'echo "$*" >>"{tree.root}/calls"\n')
    rc, _ = run(tree, "pihole-add-list.sh", "https://x.example/a', 1, ''); --", "c")
    assert rc == 1 and not (tree.root / "calls").exists()


OPENSSL = {
    "the server's alert": ("error:0A000410:SSL routines::ssl/tls alert handshake failure", 0, "none (handshake refused)"),
    "no server": ("connect:errno=111 Connection refused", 1, "unknown"),
    "no such group here": ("Call to SSL_CONF_cmd(-groups, X25519MLKEM768:X25519) failed", 1, "unknown"),
}


@pytest.mark.parametrize("case", OPENSSL)
def test_probe_tls_groups_reads_only_an_alert_as_a_refusal(tree, case):  # noqa: F811
    text, want_rc, want = OPENSSL[case]
    tree.stub("openssl", f"echo '{text}' >&2\nexit 1\n")
    rc, out = run(tree, "probe-tls-groups.sh", "127.0.0.1:1")
    assert rc == want_rc and out.count(f"negotiated={want}") == 2, out


def test_sync_wiki_stops_on_an_empty_source_and_a_failed_copy(tree):  # noqa: F811
    mirror = tree.root / "mirror"
    (mirror / ".git").mkdir(parents=True)
    (mirror / "Home.md").write_text("page")
    (tree.root / "wiki").mkdir()
    env = {"WIKI_SRC": str(tree.root / "wiki"), "WIKI_DEST": str(mirror)}
    rc, out = run(tree, "sync-wiki.sh", "--prune", **env)
    assert rc == 1 and (mirror / "Home.md").exists(), out
    tree.write("wiki/Other.md", "x")
    tree.stub("rsync", "exit 23\n")
    rc, out = run(tree, "sync-wiki.sh", "--prune", **env)
    assert rc == 1 and (mirror / "Home.md").exists(), out


def test_dep_diff_tells_a_difference_from_a_failure(tree):  # noqa: F811
    for v in ("v1", "v2"):
        tree.write(f"mod/{v}/a.go", v)
    tree.stub("go", f'''v="${{@: -1}}"; printf '\\t"Dir": "{tree.root}/mod/%s",\\n\\t"Sum": "s"\\n' "${{v##*@}}"\n''')
    rc, out = run(tree, "dep-diff.sh", "go", "e.invalid/m", "v1", "v2")
    assert rc == 0 and "+v2" in out, out
    tree.stub("diff", "exit 2\n")
    rc, out = run(tree, "dep-diff.sh", "go", "e.invalid/m", "v1", "v2")
    assert rc != 0, out


def test_live_paths_says_when_it_could_not_look(tree):  # noqa: F811
    tree.write("docs/LIVE-PATHS.md", "x\n")
    tree.stub("go", "exit 1\n")
    rc, out = run(tree, "live-path-inventory.sh")
    assert rc == 1 and "go list failed" in out and "drifted" not in out, out


def test_coverage_trend_survives_many_functions(tree):  # noqa: F811
    tree.write("coverage.out", "mode: set\n")
    tree.stub("go", '''for i in $(seq 20000); do printf 'm/a.go:%d:\\t\\tF%d\\t\\t50.0%%\\n' "$i" "$i"; done
printf 'total:\\t\\t\\t(statements)\\t\\t50.0%%\\n'
''')
    rc, out = run(tree, "coverage-trend.sh")
    assert rc == 0 and "Trending Complete" in out, out[-300:]


def test_select_routing_does_not_switch_to_a_config_frr_refuses(tree):  # noqa: F811
    tree.write("r/ospf/frr-ospf.conf", "bad")
    tree.write("r/ospf/daemons-ospf", "ospf6d=yes")
    tree.write("etc/frr.conf", "old")
    tree.write("etc/daemons", "old daemons")
    env = {"ROUTING_BASE": f"{tree.root}/r", "FRR_CONF": f"{tree.root}/etc/frr.conf",
           "FRR_DAEMON_CONF": f"{tree.root}/etc/daemons"}
    tree.stub("id", "echo 0\n")
    tree.stub("vtysh", "exit 1\n")
    rc, out = run(tree, "routing/select-routing.sh", "ospf", **env)
    assert rc == 1 and (tree.root / "etc/frr.conf").read_text() == "old", out
    tree.stub("vtysh", "exit 0\n")
    rc, out = run(tree, "routing/select-routing.sh", "ospf", **env)
    assert rc == 0 and (tree.root / "etc/frr.conf").is_symlink(), out
    assert [p.read_text() for p in (tree.root / "etc").glob("daemons.bak.*")] == ["old daemons"]


def test_shield_monitor_says_what_is_missing(tree):  # noqa: F811
    tree.stub("bpftool", "exit 1\n")
    rc, out = run(tree, "shield-monitor.sh")
    assert rc == 1 and "no STATS map" in out, out
    tree.stub("bpftool", 'case "$*" in *dump*) exit 0 ;; esac\nexit 0\n')
    tree.stub("sleep", "exit 1\n")
    _, out = run(tree, "shield-monitor.sh")
    assert "ring buffer: MISSING" in out, out


HEALTH_CURL = '''url="${@: -1}"
case "$*" in *"--cacert $WANT_CA "*) tls=1 ;; esac
case "$url" in
http://localhost:8080/ping|http://localhost:8428/*|http://localhost:8123/*) printf 200 ;;
https://localhost:3001/*|https://localhost:18000/*|https://localhost:19000/*) [ -n "$tls" ] && printf 200 || printf 000 ;;
*) printf 400 ;;
esac
'''


def test_wait_for_healthy_asks_each_service_as_it_serves(tree):  # noqa: F811
    tree.stub("curl", HEALTH_CURL)
    tree.stub("sleep", "exit 0\n")
    env = {"UNHEADED_HEALTH_CA": "/ca.pem", "WANT_CA": "/ca.pem", "TRAEFIK_HTTP_PORT": "8080"}
    rc, out = run(tree, "wait-for-healthy.sh", "--timeout", "1", **env)
    assert rc == 0 and "6/6" in out, out
    rc, out = run(tree, "wait-for-healthy.sh", "--timeout", **env)
    assert rc == 2, out


def test_vor_fuzz_needs_vor_before_and_after(tree):  # noqa: F811
    tree.stub("curl", "printf 000; exit 7\n")
    rc, out = run(tree, "vor-fuzz.sh", OUT=f"{tree.root}/o.csv")
    assert rc == 1 and "nothing was probed" in out, out
    # A server that a 1,000,000 character query takes down.
    tree.stub("curl", f'''for a in "$@"; do [ "$p" = -K ] && f="$a"; p="$a"; done
[ -e "{tree.root}/down" ] && {{ printf 000; exit 7; }}
[ -z "$f" ] || [ "$(wc -c <"$f")" -lt 1000000 ] || {{ : >"{tree.root}/down"; printf 000; exit 52; }}
printf 200
''')
    rc, out = run(tree, "vor-fuzz.sh", OUT=f"{tree.root}/o.csv")
    assert rc == 1 and "took it down" in out, out
    assert "len=1000000,000" in (tree.root / "o.csv").read_text()


# --- the licence boundary -------------------------------------------------------

def boundary(tree, cargo_license):  # noqa: F811
    tree.write("a.go", "// SPDX-License-Identifier: GPL-3.0-or-later\npackage a\n")
    tree.write("crates/c/Cargo.toml", '[package]\nname = "c"\nlicense = "GPL-3.0-or-later"\n')
    tree.write("crates/c/Cargo.lock", "")
    tree.stub("cargo-license", "exit 0\n")
    tree.stub("cargo", cargo_license)
    tree.stub("go", "exit 0\n")
    rc, out = run(tree, "verify-gpl-boundary.sh")
    return rc, out + "".join(p.read_text(encoding="utf-8", errors="replace") for p in tree.root.rglob("*.txt"))


def test_gpl_boundary_reads_the_rust_graphs(tree):  # noqa: F811
    _, out = boundary(tree, "echo 'serde: 1.0.0, \"MIT\",'\n")
    assert "in 1 Cargo dependency graphs" in out, out


def test_gpl_boundary_fails_when_a_graph_cannot_be_read(tree):  # noqa: F811
    rc, out = boundary(tree, "echo 'error: no index' >&2\nexit 101\n")
    assert rc != 0 and "could not be read: error: no index" in out, out


# --- a second key, an empty certificate --------------------------------------------

def test_lxd_trust_sees_a_key_it_may_not_look_at(tree):  # noqa: F811
    d = tree.root / "cuirass"
    for f in ("client.crt", "client.key", "server.crt"):
        tree.write(f"cuirass/{f}", "x")
    # sudo sees into the directory; the caller does not.
    tree.stub("sudo", f'chmod 755 "{d}"; "$@"; rc=$?; chmod 600 "{d}"; exit $rc\n')
    tree.stub("lxc", 'case "$*" in "config get"*) echo :8443 ;; "config trust list"*) echo a,cuirass,b ;; esac\n')
    d.chmod(0o600)
    try:
        rc, out = run(tree, "cuirass-lxd-trust.sh", "--dir", str(d))
    finally:
        d.chmod(0o755)
    assert rc == 0 and "openssl req" not in out and "server.crt\n" not in out.split("-- 4.")[1].split("LXD")[0], out


def test_lxd_trust_writes_no_empty_server_certificate(tree):  # noqa: F811
    for f in ("client.crt", "client.key"):
        tree.write(f"cuirass/{f}", "x")
    tree.stub("sudo", '"$@"\n')
    tree.stub("lxc", 'case "$*" in "config get"*) echo :8443 ;; "config trust list"*) echo a,cuirass,b ;; query*) echo "{}" ;; esac\n')
    tree.stub("jq", "cat >/dev/null; echo null\n")
    rc, out = run(tree, "cuirass-lxd-trust.sh", "--apply", "--dir", f"{tree.root}/cuirass")
    assert rc == 1 and not (tree.root / "cuirass/server.crt").exists(), out


# --- arguments and time ----------------------------------------------------------------

@pytest.mark.parametrize(("script", "arg"), [("build-binaries.sh", "--out"), ("lich-cargo-fuzz.sh", "--time"),
                                             ("lich-cargo-fuzz.sh", "--out")])
def test_an_option_without_its_value_ends(tree, script, arg):  # noqa: F811
    rc, out = run(tree, script, arg, timeout=20)
    assert rc == 2 and arg in out, out


def test_build_puts_every_binary_in_the_directory_asked_for(tree):  # noqa: F811
    text = (REPO / "scripts/build.sh").read_text(encoding="utf-8")
    for d in set(re.findall(r'\$\{PROJECT_ROOT\}/([\w./-]+)', text)):
        (tree.root / d).mkdir(parents=True, exist_ok=True)
    tree.stub("go", 'while [ $# -gt 0 ]; do [ "$1" = -o ] && { mkdir -p "$(dirname "$2")"; echo x >"$2"; }; shift; done\n')
    run(tree, "build.sh", "out")
    made = [p.relative_to(tree.root) for p in tree.root.rglob("*") if p.is_file() and p.read_bytes() == b"x\n"]
    assert made and {p.parts[0] for p in made} == {"out"}, made


def man_tree(tree, binary, listed="", go_list="echo unheaded/cmd/one"):  # noqa: F811
    tree.write("docs/policy/man-missing-baseline.txt", listed)
    tree.write("man/one.1", ".TH old\nbody\n")
    tree.commit()
    tree.stub("go", f'''case "$1" in
build) while [ "$1" != -o ]; do shift; done; mkdir -p "$2"; printf '#!/bin/bash\\n{binary}\\n' >"$2/one"; chmod +x "$2/one" ;;
list) {go_list} ;;
esac
''')


def test_gen_man_cuts_a_binary_that_starts_instead(tree):  # noqa: F811
    man_tree(tree, "sleep 30")
    rc, out = run(tree, "gen-man.sh", timeout=25, MAN_TIMEOUT="1")
    assert rc == 1 and "one: does not answer --man" in out, out


def test_gen_man_removes_no_page_when_it_made_none(tree):  # noqa: F811
    man_tree(tree, "echo .TH new", go_list="exit 1")
    rc, out = run(tree, "gen-man.sh", "--write")
    assert rc == 1 and "no binary answered" in out and (tree.root / "man/one.1").exists(), out


# --- tests that ran nothing -----------------------------------------------------------------

def test_go_root_needs_a_test_that_ran(tree):  # noqa: F811
    tree.write("p/a_test.go", 'package p\n\nfunc TestA(t *testing.T) { t.Skip("needs EUID 0") }\n')
    tree.write("q/b_test.go", 'package q\n\nfunc TestB(t *testing.T) { t.Skip("needs root (CAP_BPF)") }\n')
    (tree.root / "crates/heimdall-bpf").mkdir(parents=True)
    tree.commit()
    tree.stub("id", "echo 0\n")
    tree.stub("cargo", "exit 0\n")
    tree.stub("go", """while [ "$1" != -o ]; do shift; done
printf '#!/bin/bash\\ncase "$*" in *TestA*) echo "--- PASS: TestA (0s)" ;; *) echo "--- SKIP: TestB (0s)"; echo "    another reason" ;; esac\\n' >"$2"
chmod +x "$2"
""")
    for obj in ("default/bpfel-unknown-none/release/hop-ebpf", "hop-enforce/bpfel-unknown-none/release/hop-ebpf"):
        tree.write(f"gate/{obj}", "object")
    (tree.root / "ebpf").mkdir()
    rc, out = run(tree, "test-go-root.sh", EBPF_LOAD_TARGET_DIR=f"{tree.root}/gate")
    assert rc == 1 and "[FAIL] q: no test ran" in out, out


def test_upc_build_test_needs_the_harness_to_finish(tree):  # noqa: F811
    # Right for every bad build, and cut off before it says anything of a good one.
    tree.write("scripts/upc-regression.sh", """sudo true
case "$UPC_STUB_CARGO" in
*-green) exit 124 ;;
cart-*) echo "FAIL  upc-cartridge (cart CLI) build" ;;
*) printf 'FAIL  %s build\n' ascend non-ascend cartridge-ebpf ;;
esac
echo "== REGRESSION DETECTED =="
""")
    rc, out = run(tree, "test-upc-regression-build.sh")
    assert rc == 1 and "passed: 7  failed: 2" in out, out


# --- tests that build repositories, run from a git hook ------------------------------------

@pytest.mark.parametrize("name", ["test-check-artifact-freshness.sh", "test-check-http-auth.sh",
                                  "test-check-gitleaks-history.sh", "test-check-gates-can-fail.sh",
                                  "test-check-nosec-ratchet.sh"])
def test_a_test_from_a_hook_leaves_the_callers_repository(tree, name):  # noqa: F811
    """git only writes down which repository it was pointed at; it does nothing."""
    tree.stub("git", f'echo "${{GIT_DIR:-}}${{GIT_WORK_TREE:-}}${{GIT_INDEX_FILE:-}}" >>"{tree.root}/pointed"\nexit 1\n')
    for tool in ("go", "cargo", "curl"):
        tree.stub(tool, "exit 1\n")
    run(tree, name, timeout=120, GIT_DIR="/decoy", GIT_WORK_TREE="/decoy", GIT_INDEX_FILE="/decoy")
    pointed = (tree.root / "pointed").read_text().split("\n")
    assert len(pointed) > 1 and "decoy" not in "".join(pointed)
