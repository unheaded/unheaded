# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The gates scripts/check-*.sh that have no test of their own: none passes
having looked at nothing, and each sees the shapes of its fault that it once
missed. Every case runs a copy of the gate in a small git tree; tools the gate
asks (cargo, go, ruff, pip-audit, systemd-analyze) are stubs on PATH.
check-gates-can-fail.sh proves the other half, one fault each in this tree."""
import os
import shutil
import subprocess
import time
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[2]
SHA = "a" * 40
TMP = "/" + "tmp"      # check-tmp-log-baseline.sh reads this file too


class Tree:
    def __init__(self, root):
        self.root = root
        self.bin = root.parent / "bin"
        self.bin.mkdir()
        self.env = {"PATH": f"{self.bin}:{os.environ['PATH']}", "HOME": str(root.parent), "LC_ALL": "C.UTF-8",
                    "GIT_CONFIG_NOSYSTEM": "1", "GIT_CEILING_DIRECTORIES": str(root.parent)}
        shutil.copytree(REPO / "scripts/lib", root / "scripts/lib", ignore=shutil.ignore_patterns("__pycache__"))
        self.git("init", "-q")

    def git(self, *args):
        return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false",
                               *args], cwd=self.root, env=self.env, check=True, capture_output=True, text=True).stdout

    def write(self, path, text):
        p = self.root / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")

    def stub(self, name, body):
        p = self.bin / name
        p.write_text("#!/bin/bash\n" + body, encoding="utf-8")
        p.chmod(0o755)

    def without(self, *names, dirs=("/usr/bin", "/bin")):
        """A PATH that has every tool of this host but these."""
        d = self.root.parent / "few"
        d.mkdir(exist_ok=True)
        for src in dirs:
            for p in Path(src).iterdir():
                link = d / p.name
                # is_symlink too: a host may hold a dangling link, seen once
                # in /usr/bin and again in /bin, and exists() is false for it.
                if p.name not in names and not link.is_symlink() and not link.exists():
                    link.symlink_to(p)
        self.env["PATH"] = f"{self.bin}:{d}"

    def commit(self):
        self.git("add", "-A")
        self.git("commit", "-qm", "x")

    def run(self, gate, *args, add=True):
        for name in (gate, *(["check-runbooks.py"] if gate == "check-runbooks.sh" else [])):
            shutil.copy(REPO / "scripts" / name, self.root / "scripts" / name)
        if add:
            self.git("add", "-A")
        p = subprocess.run([str(self.root / "scripts" / gate), *args], cwd=self.root, env=self.env, check=False,
                           capture_output=True, text=True, timeout=60)
        return p.returncode, p.stdout + p.stderr


@pytest.fixture
def tree(tmp_path):
    root = tmp_path / "tree"
    root.mkdir()
    return Tree(root)


def no_git(tree):
    shutil.rmtree(tree.root / ".git")


# --- check-actions-pinned.sh ------------------------------------------------

def workflow(step):
    return f"jobs:\n  a:\n    steps:\n      - uses: a/b@{SHA} # v1\n{step}\n"


def test_the_few_tools_take_a_dangling_link_seen_twice(tree, tmp_path):
    for d in ("a", "b"):
        (tmp_path / d).mkdir()
        (tmp_path / d / "gone").symlink_to(tmp_path / "nowhere")
        (tmp_path / d / "left-out").write_text("")
    tree.without("left-out", dirs=(tmp_path / "a", tmp_path / "b"))
    assert [p.name for p in (tree.root.parent / "few").iterdir()] == ["gone"]


def test_actions_pinned_passes_a_pin_a_local_action_and_a_comment(tree):
    tree.write(".github/workflows/a.yml", workflow("      - uses: ./x\n      # - uses: a/b@v1\n      - uses: docker://alpine"))
    rc, out = tree.run("check-actions-pinned.sh")
    assert rc == 0, out


@pytest.mark.parametrize("step", [
    "      - uses: a/b@v1",
    "      - { uses: a/b@v1 }",
    "      - {name: x, uses: a/b@v1}",
    '      - "uses": a/b@v1',
    "      - uses: a/b@v1 # uses: ./x",
    f"      - uses: a/b@v1 # uses: a/b@{SHA}",
    f"      - uses: a/b@{SHA}0",
])
def test_actions_pinned_sees_every_form_of_an_unpinned_action(tree, step):
    tree.write(".github/workflows/a.yml", workflow(step))
    rc, out = tree.run("check-actions-pinned.sh")
    assert rc == 1, out


# --- check-cargo-locked.sh --------------------------------------------------

@pytest.mark.parametrize("cmd", ["build", "check", "bench", "doc", "rustc", "+nightly build", "+nightly-2026-01-01 test"])
def test_cargo_locked_sees_every_command_that_resolves(tree, cmd):
    tree.write("Makefile", "a:\n\tcargo build --locked\n")
    tree.write(".github/workflows/a.yml", f"run: cargo {cmd} --locked\n")
    assert tree.run("check-cargo-locked.sh")[0] == 0
    tree.write(".github/workflows/a.yml", f"run: cargo {cmd} --release\n")
    rc, out = tree.run("check-cargo-locked.sh")
    assert rc == 1, out


# --- check-clippy.sh --------------------------------------------------------

def test_clippy_does_not_pass_on_no_workspace(tree):
    tree.stub("cargo", "exit 0\n")
    tree.write("docs/security/clippy-baseline.txt", "0\n")
    rc, out = tree.run("check-clippy.sh")
    assert rc == 2, out
    tree.write("crates/x/Cargo.lock", "version = 4\n")
    tree.write("crates/x/Cargo.toml", "")
    rc, out = tree.run("check-clippy.sh")
    assert rc == 0, out


def test_clippy_is_locked(tree):
    tree.stub("cargo", '[[ " $* " == *" --locked "* ]] || { echo "src/a.rs:1:1: warning: resolved anew"; }\n')
    tree.write("docs/security/clippy-baseline.txt", "0\n")
    tree.write("crates/x/Cargo.lock", "version = 4\n")
    rc, out = tree.run("check-clippy.sh")
    assert rc == 0, out


# --- compose gates ----------------------------------------------------------

def nested(outer, inner):
    return f"services:\n  a:\n    volumes:\n      - {outer}\n      - {inner}\n"


@pytest.mark.parametrize("path", ["docker-compose.yml", "docker/docker-compose.lb.yml", "docker/compose.extra.yml"])
@pytest.mark.parametrize("inner", ["./y:/d/y:ro", "${Y:-/srv/y}:/d/y:ro", "${Y:?set Y}:/d/y", "~/y:/d/y", "./y:${D:-/d}/y"])
def test_bind_nesting_reads_every_file_and_a_source_with_a_variable(tree, path, inner):
    tree.stub("docker", "exit 1\n")
    tree.write("docker-compose.yml", nested("./x:/d", "./y:/e"))
    assert tree.run("check-compose-bind-nesting.sh")[0] == 0
    tree.write(path, nested("./x:/d", inner))
    rc, out = tree.run("check-compose-bind-nesting.sh")
    assert rc == 1, out
    assert "/d/y is inside /d" in out


def test_bind_nesting_needs_a_file(tree):
    tree.stub("docker", "exit 1\n")
    assert tree.run("check-compose-bind-nesting.sh")[0] == 2
    no_git(tree)
    assert tree.run("check-compose-bind-nesting.sh", add=False)[0] == 2


def hardened(user="3001:3001", extra=""):
    return (f"services:\n  a:\n    read_only: true\n    cap_drop: [ALL]\n    security_opt: [no-new-privileges:true]\n"
            f"    user: \"{user}\"\n{extra}")


@pytest.fixture
def hard(tree):
    tree.write("docs/security/compose-hardening-baseline.txt", "")
    tree.write("docs/security/compose-hardening-baseline-alt.txt", "")
    tree.write("docker-compose.yml", hardened())
    return tree


@pytest.mark.parametrize("user, want", [
    ("3001:3001", 0), ("${UID_A:-3001}:3001", 0), ("1000", 1), ("${UID_A:-1000}:3001", 1), ("${UID_A:-root}", 1), ("${UID_A:-0}", 1),
])
def test_hardening_reads_the_default_of_a_user(hard, user, want):
    hard.write("docker-compose.yml", hardened(user))
    rc, out = hard.run("check-compose-hardening.sh")
    assert rc == want, out


@pytest.mark.parametrize("line, want", [
    ("environment: {A: b}", 0), ("user: \"3002\"", 0), ("privileged: true", 1), ("read_only: false", 1),
    ("user: root", 1), ("user: \"0:0\"", 1), ("user: \"${X:-1000}\"", 1),
])
def test_an_overlay_takes_no_hardening_away(hard, line, want):
    hard.write("monitoring/compose.host.yml", f"services:\n  a:\n    {line}\n")
    rc, out = hard.run("check-compose-hardening.sh")
    assert rc == want, out


@pytest.mark.parametrize("size, want", [("10m", 0), ("1G", 0), ("500000", 0), ("-1", 1), ("0", 1), ("0m", 1), ("", 1)])
def test_log_caps_want_a_size(tree, size, want):
    tree.stub("docker", "exit 1\n")
    tree.write("docker-compose.yml", f'services:\n  a:\n    logging:\n      driver: json-file\n      options: {{max-size: "{size}"}}\n')
    rc, out = tree.run("check-compose-log-caps.sh")
    assert rc == want, out


CAPPED = "services:\n  a:\n    logging: {driver: json-file, options: {max-size: 10m}}\n"


@pytest.mark.parametrize("path, text, want", [
    ("monitoring/docker-compose.yml", "services: {b: {image: x}}\n", 1),
    ("docker/docker-compose.lb.yml", "services: {b: {image: x}}\n", 1),
    ("tomb/x/compose.yaml", CAPPED, 0),
    ("tomb/x/compose.yaml", "services: {a: {image: x}}\n", 1),                      # a stack of its own, no overlay
    ("docker/compose.over.yml", "services: {a: {environment: {X: y}}}\n", 0),       # the base has the cap
    ("docker/compose.over.yml", "services: {b: {environment: {X: y}}}\n", 1),       # no base has b
    ("docker/compose.over.yml", "services: {a: {logging: {driver: none}}}\n", 1),   # the overlay takes it away
    ("docker/docker-compose.lb.yml", "services: {}\n", 2),
    ("docker/docker-compose.lb.yml", "services: [\n", 2),
    ("cmd/x/testdata/compose.yml", "services: {b: {image: x}}\n", 0),
    ("runbooks/infra/docker-compose-stack.yaml", "kind: Runbook\n", 0),
])
def test_log_caps_reads_every_compose_file(tree, path, text, want):
    tree.stub("docker", "exit 1\n")
    tree.write("docker-compose.yml", CAPPED)
    tree.write(path, text)
    rc, out = tree.run("check-compose-log-caps.sh")
    assert rc == want, out
    assert want == 0 or path in out


def test_log_caps_needs_a_file(tree):
    tree.stub("docker", "exit 1\n")
    assert tree.run("check-compose-log-caps.sh")[0] == 2
    tree.write("docker-compose.yml", CAPPED)
    no_git(tree)
    assert tree.run("check-compose-log-caps.sh", add=False)[0] == 2


@pytest.mark.parametrize("key", ["DB_PASS", "DB_PWD", "DB_PW", "PASS", "AWS_CREDENTIALS", "X_CREDENTIAL"])
def test_compose_secrets_knows_the_short_names(tree, key):
    tree.write("docker-compose.yml", f"services:\n  a:\n    environment:\n      {key}: ${{{key}:?set it}}\n")
    assert tree.run("check-compose-secrets.sh")[0] == 0
    tree.write("docker-compose.yml", f"services:\n  a:\n    environment:\n      {key}: hunter2\n")
    rc, out = tree.run("check-compose-secrets.sh")
    assert rc == 1, out
    assert "hunter2" not in out


def test_compose_secrets_does_not_take_a_word_for_a_password(tree):
    tree.write("docker-compose.yml", "services:\n  a:\n    environment:\n      A_TOKEN: ${A_TOKEN}\n      BYPASS: \"1\"\n")
    rc, out = tree.run("check-compose-secrets.sh")
    assert rc == 0, out


# --- check-dep-staleness.sh -------------------------------------------------

HEAD = "MODULE PINNED LATEST RELEASED MONTHS KIND STATUS\n"


@pytest.mark.parametrize("report, want", [
    (HEAD + "a.b/c v1 v1 2026-01-01 3 direct ok\n", 0),
    (HEAD + "a.b/c v1 v1 2022-01-01 50 direct STALE (>24 months)\n", 1),
    ("", 2),
    (HEAD, 2),
    ("module=a.b/c months=50 direct STALE\n", 2),
])
def test_dep_staleness_reads_a_table_or_gives_no_verdict(tree, report, want):
    tree.write("docs/policy/dependency-watch.md", "| module |\n")
    tree.write("report", report)
    tree.stub("go", '[[ "$1" == run ]] && { cat >/dev/null; cat report; }\nexit 0\n')
    rc, out = tree.run("check-dep-staleness.sh")
    assert rc == want, out


# --- check-evidence-pack.sh -------------------------------------------------

@pytest.mark.parametrize("missing", ["valid", "invalid"])
def test_evidence_pack_needs_fixtures_of_both_kinds(tree, missing):
    # `go build -o BIN` gives a validator that takes valid/*.yaml and refuses the rest.
    tree.stub("go", 'if [[ "$1" == build ]]; then printf "#!/bin/bash\\n[[ -f \\$2 && \\$2 == */valid/* ]]\\n" >"$3"; chmod +x "$3"\n'
                    'else echo "--- PASS: TestE2E_x"; fi\n')
    base = "cmd/yggdrasil-evidence/testdata/manifests"
    for kind in ("valid", "invalid"):
        tree.write(f"{base}/{kind}/a.yaml", "a: 1\n")
    rc, out = tree.run("check-evidence-pack.sh")
    assert rc == 0, out
    (tree.root / base / missing / "a.yaml").unlink()
    rc, out = tree.run("check-evidence-pack.sh")
    assert rc == 1, out
    assert f"no fixture in {base}/{missing}/" in out


# --- check-gosec-ratchet.sh -------------------------------------------------

@pytest.fixture
def gosec(tree):
    tree.write("docs/security/gosec-ratchet-baseline.txt", "G404\n")
    tree.write(".github/workflows/security.yml", "run: gosec -fmt sarif ./...\n")
    tree.write("a.go", "package a\n")
    return tree


@pytest.mark.parametrize("flags, want", [
    ("-exclude=G404", 0), ("-exclude=g404", 0), ("-exclude=G101", 1), ("-exclude G101", 1), ("--exclude=G101", 1), ('-exclude="G101"', 1),
    ("-exclude='G404,G101'", 1), ('-exclude="G404, G101"', 1), ("-exclude=g101", 1), ("-exclude=G404,G101", 1),
    ("\\\n    -exclude G101", 1),
])
def test_gosec_ratchet_reads_every_form_of_exclude(gosec, flags, want):
    gosec.write(".github/workflows/security.yml", f"run: |\n  gosec -fmt sarif {flags} ./...\n")
    rc, out = gosec.run("check-gosec-ratchet.sh")
    assert rc == want, out


def test_gosec_ratchet_needs_python_and_git(gosec):
    assert gosec.run("check-gosec-ratchet.sh")[0] == 0
    no_git(gosec)
    assert gosec.run("check-gosec-ratchet.sh", add=False)[0] == 2


def test_gosec_ratchet_does_not_pass_when_a_guard_dies(gosec):
    gosec.stub("python3", "exit 1\n")
    rc, out = gosec.run("check-gosec-ratchet.sh")
    assert rc == 2, out
    (gosec.bin / "python3").unlink()
    gosec.without("python3")
    rc, out = gosec.run("check-gosec-ratchet.sh")
    assert rc == 2, out


def test_gosec_ratchet_reads_the_source_in_a_path_with_a_space(gosec):
    gosec.write("a b/c.go", "package c\n\nvar x = f() // why // #nosec G101 -- reason\n")
    rc, out = gosec.run("check-gosec-ratchet.sh")
    assert rc == 1, out


# --- check-nosec-ratchet.sh -------------------------------------------------

@pytest.mark.parametrize("flag", ["-exclude-rules=a:G101", "-include=G101", "-severity high", "-confidence=high", "-no-fail", "-conf x"])
def test_nosec_ratchet_refuses_the_options_that_drop_findings(tree, flag):
    tree.write("docs/security/nosec-baseline.txt", "a.go 1\n")
    tree.write("a.go", "package a // #nosec G101 -- x\n")
    tree.write(".github/workflows/a.yml", "run: gosec -fmt sarif ./...\n")
    rc, out = tree.run("check-nosec-ratchet.sh")
    assert rc == 0, out
    tree.write(".github/workflows/a.yml", f"run: gosec {flag} ./...\n")
    rc, out = tree.run("check-nosec-ratchet.sh")
    assert rc == 1, out


# --- check-dependency-baseline.sh -------------------------------------------

@pytest.fixture
def deps(tree):
    tree.write("go.sum", "a.b/c v1.0.0 h1:x=\n")
    tree.write("ui/package.json", '{"dependencies": {"left": "1"}}')
    tree.write("docs/policy/dependency-baseline.txt", "go a.b/c\nnpm left\n")
    return tree


def test_dependency_baseline_update_does_not_lose_what_it_could_not_read(deps):
    assert deps.run("check-dependency-baseline.sh")[0] == 0
    deps.write("ui/package.json", '{"dependencies": {"left": "1"},}')
    rc, out = deps.run("check-dependency-baseline.sh", "--update")
    assert rc == 2, out
    assert "npm left" in (deps.root / "docs/policy/dependency-baseline.txt").read_text()


def test_dependency_baseline_a_reader_that_fails_gives_no_verdict(deps):
    deps.write("docs/policy/dependency-baseline.txt", "go a.b/c\n")
    assert deps.run("check-dependency-baseline.sh")[0] == 1    # npm left is not in it
    deps.write("ui/package.json", "{")
    rc, out = deps.run("check-dependency-baseline.sh")
    assert rc == 2, out
    assert deps.run("check-dependency-baseline.sh", "--updat")[0] == 2


# --- check-haproxy-cfg.sh ---------------------------------------------------

def test_haproxy_cfg_does_not_pass_with_nothing_checked(tree):
    for lb in ("internal", "edge"):
        tree.write(f"docker/haproxy/{lb}/haproxy.cfg", "global\n")
    tree.write("docker/docker-compose.loadbalancers.yml", "    image: haproxy:3.0.0-alpine\n")
    tree.stub("openssl", 'while (($#)); do [[ $1 == -keyout || $1 == -out ]] && echo x >"$2"; shift; done\n')
    tree.without("haproxy")
    tree.env["HAPROXY_CHECK_SKIP_IMAGE"] = "1"
    rc, out = tree.run("check-haproxy-cfg.sh")
    assert rc == 2, out
    tree.stub("haproxy", "exit 0\n")
    rc, out = tree.run("check-haproxy-cfg.sh")
    assert rc == 0, out
    tree.stub("haproxy", "echo '[ALERT] no'; exit 1\n")
    assert tree.run("check-haproxy-cfg.sh")[0] == 1


# --- check-http-timeouts.sh -------------------------------------------------

GOOD = "package a\n\nvar a = &http.Server{\n\tAddr: x,\n\tReadHeaderTimeout: 5 * time.Second,\n}\n"


@pytest.mark.parametrize("more, want", [
    ("", 0),
    ("var b = http.Server{Addr: x}\nvar c = http.Server{\n\tReadHeaderTimeout: t,\n}\n", 1),
    ("var b = http.Server{\n\tAddr: x, // ReadHeaderTimeout: set by the caller\n}\n", 1),
    ("var b = http.Server{ReadHeaderTimeout: 0}\n", 1),
    ("func f() { http.ListenAndServe(a, nil) }\n", 1),
    ("func f() { http.Serve(l, nil) }\n", 1),
    ("func f() { s := new(http.Server) }\n", 1),
    ("// http.ListenAndServe(a, nil) is refused\nvar s = \"http.Server{\"\n", 0),
    ("var b = http.Server{\n" + "\tAddr: x,\n" * 30 + "\tReadHeaderTimeout: t,\n}\n", 0),
])
def test_http_timeouts_reads_the_literal_itself(tree, more, want):
    tree.write("cmd/a/main.go", GOOD + more)
    rc, out = tree.run("check-http-timeouts.sh")
    assert rc == want, out


# --- images -----------------------------------------------------------------

@pytest.mark.parametrize("broken", ["docker-compose.yml", "monitoring/docker-compose.yml"])
def test_image_digests_needs_images_in_every_file(tree, broken):
    for f in ("docker-compose.yml", "monitoring/docker-compose.yml", "docker/docker-compose.loadbalancers.yml"):
        tree.write(f, f"services:\n  a:\n    image: x:1@sha256:{'a' * 64}\n")
    tree.write("docs/policy/image-digest-baseline.txt", "# none\n")
    rc, out = tree.run("check-image-digests.sh")
    assert rc == 0, out
    (tree.root / broken).unlink()
    rc, out = tree.run("check-image-digests.sh")
    assert rc == 2, out


def test_image_tags_does_not_pass_on_no_image(tree):
    tree.write("docs/policy/image-tag-baseline.txt", "# none\n")
    assert tree.run("check-image-tags.sh")[0] == 2
    tree.write("docker-compose.yml", "    image: nginx:1.25.5\n")
    assert tree.run("check-image-tags.sh")[0] == 0


# --- check-manifest-yaml.sh, check-python-syntax.sh, check-ruff.sh ----------

def test_manifest_yaml_does_not_pass_on_nothing(tree):
    assert tree.run("check-manifest-yaml.sh")[0] == 2
    tree.write("a b.yaml", "a: 1\n")
    assert tree.run("check-manifest-yaml.sh")[0] == 0
    tree.write("a b.yaml", 'a: "\n')
    assert tree.run("check-manifest-yaml.sh")[0] == 1
    no_git(tree)
    assert tree.run("check-manifest-yaml.sh", add=False)[0] == 2


def test_manifest_yaml_needs_its_parser(tree):
    tree.write("a.yaml", 'a: "\n')
    tree.write("none/yaml.py", "raise ImportError\n")
    tree.env["PYTHONPATH"] = str(tree.root / "none")
    rc, out = tree.run("check-manifest-yaml.sh")
    assert rc == 2, out
    tree.without("python3")
    assert tree.run("check-manifest-yaml.sh")[0] == 2


def notebook(line):
    return '{"cells": [{"cell_type": "code", "source": ["' + line + '"]}]}'


def test_python_syntax(tree):
    shutil.rmtree(tree.root / "scripts/lib")
    (tree.root / "scripts").mkdir(exist_ok=True)
    assert tree.run("check-python-syntax.sh")[0] == 2
    tree.write("a b.py", "x = 1\n")
    tree.write("a.ipynb", notebook("%matplotlib inline"))
    tree.write(".venv/__pycache__/kept.pyc", "")
    rc, out = tree.run("check-python-syntax.sh")
    assert rc == 0, out
    assert (tree.root / ".venv/__pycache__/kept.pyc").exists(), "it deleted a cache it did not make"
    assert not (tree.root / "__pycache__").exists()
    tree.write("a.ipynb", notebook("x = ("))
    rc, out = tree.run("check-python-syntax.sh")
    assert rc == 1 and "cell 0" in out, out
    tree.write("a.ipynb", notebook("x = 1"))
    tree.write("a b.py", "def (\n")
    rc, out = tree.run("check-python-syntax.sh")
    assert rc == 1 and "a b.py" in out, out


def test_ruff_does_not_pass_on_no_file(tree):
    tree.stub("ruff", '[[ $1 == check ]] && echo "All checks passed!"\nexit 0\n')
    assert tree.run("check-ruff.sh")[0] == 0
    tree.stub("ruff", '[[ $1 == check ]] && echo "warning: No Python files found under the given path(s)"\nexit 0\n')
    rc, out = tree.run("check-ruff.sh")
    assert rc == 2, out


# --- check-mod-integrity.sh, check-no-client-golang.sh ----------------------

def test_mod_integrity_sees_a_staged_lock_file(tree):
    tree.stub("go", "exit 0\n")
    tree.write("go.mod", "module a\n")
    tree.write("go.sum", "a\n")
    tree.commit()
    assert tree.run("check-mod-integrity.sh")[0] == 0
    tree.write("go.sum", "b\n")
    rc, out = tree.run("check-mod-integrity.sh")    # run() stages it
    assert rc == 1, out


def test_no_client_golang_does_not_pass_on_a_search_that_failed(tree):
    tree.write("go.mod", "module a\n")
    assert tree.run("check-no-client-golang.sh")[0] == 0
    tree.write("a.go", 'package a\nimport _ "github.com/prometheus/common/model"\n')
    assert tree.run("check-no-client-golang.sh")[0] == 1
    (tree.root / "a.go").unlink()
    no_git(tree)
    tree.stub("git", "exit 128\n")
    assert tree.run("check-no-client-golang.sh", add=False)[0] != 0
    (tree.bin / "git").unlink()
    tree.git("init", "-q")
    (tree.root / "go.mod").unlink()
    assert tree.run("check-no-client-golang.sh")[0] != 0


# --- check-python-audit.sh --------------------------------------------------

@pytest.mark.parametrize("report, want", [
    ('{"dependencies": [{"name": "a", "version": "1", "vulns": []}]}', 0),
    ('{"dependencies": [{"name": "a", "version": "1", "vulns": [{"id": "X-1"}]}]}', 1),
    ('{"dependencies": [{"name": "a", "skip_reason": "not on PyPI"}]}', 2),
    ('{"packages": []}', 2),
    ("not JSON", 2),
])
def test_python_audit_needs_a_report_it_can_read(tree, report, want):
    tree.write("requirements.txt", "a==1\n")
    tree.write("docs/policy/python-audit-accepted.txt", "# none\n")
    tree.stub("pip-audit", f"echo '{report}'\n")
    rc, out = tree.run("check-python-audit.sh")
    assert rc == want, out


# --- check-runbooks.sh ------------------------------------------------------

def test_runbooks_does_not_pass_on_an_empty_directory(tree):
    tree.write("scripts/runbook-manifest.sh", "#!/bin/bash\nexit 0\n")
    (tree.root / "scripts/runbook-manifest.sh").chmod(0o755)
    (tree.root / "runbooks").mkdir()
    rc, out = tree.run("check-runbooks.sh")
    assert rc == 2, out


# --- check-sbom-trend.sh ----------------------------------------------------

def test_sbom_trend_does_not_count_what_git_did_not_list(tree):
    tree.stub("go", 'printf "main\\na v1\\n"\n')
    tree.write("Cargo.lock", '[[package]]\nname = "a"\nversion = "1"\nsource = "registry"\n')
    tree.write("requirements.txt", "a==1\n")
    base = "go_components=1\nrust_components=1\npython_components=1\n"
    tree.write("docs/policy/sbom-count-baseline.txt", base)
    assert tree.run("check-sbom-trend.sh")[0] == 0
    (tree.root / "Cargo.lock").rename(tree.root / "kept")
    assert tree.run("check-sbom-trend.sh")[0] == 1, "no lock file read as no crate"
    (tree.root / "kept").rename(tree.root / "Cargo.lock")
    no_git(tree)
    rc, out = tree.run("check-sbom-trend.sh", "--update", add=False)
    assert rc != 0, out
    assert (tree.root / "docs/policy/sbom-count-baseline.txt").read_text() == base


# --- check-secrets-baseline.sh ----------------------------------------------

@pytest.mark.parametrize("line", ["a.go:rule:1", ".github/workflows/x.yml:rule:1", "_x/a.go:rule:1", "  a.go:rule:1"])
def test_secrets_baseline_sees_every_new_fingerprint(tree, line):
    tree.write(".gitleaksignore", "# known\nold.go:rule:1\n")
    tree.write("docs/security/gitleaks-baseline-fingerprints.txt", "old.go:rule:1\n")
    assert tree.run("check-secrets-baseline.sh")[0] == 0
    tree.write(".gitleaksignore", "  # known\n  old.go:rule:1 \n\n")
    assert tree.run("check-secrets-baseline.sh")[0] == 0
    tree.write(".gitleaksignore", f"# known\nold.go:rule:1\n{line}\n")
    rc, out = tree.run("check-secrets-baseline.sh")
    assert rc == 1, out


# --- a set that cannot be compared ------------------------------------------

@pytest.mark.parametrize("gate, files", [
    ("check-secrets-baseline.sh", {".gitleaksignore": "new.go:rule:1\n", "docs/security/gitleaks-baseline-fingerprints.txt": "old.go:rule:1\n"}),
    ("check-image-tags.sh", {"docker-compose.yml": "    image: nginx:latest\n", "docs/policy/image-tag-baseline.txt": "x y\n"}),
    ("check-tmp-log-baseline.sh", {"a.sh": f"x >{TMP}/a.log\n", "docs/policy/tmp-log-baseline.txt": f"{TMP}/b.log\n"}),
    ("check-dependency-baseline.sh", {"go.sum": "a.b/c v1.0.0 h1:x=\n", "docs/policy/dependency-baseline.txt": "go d\n"}),
])
def test_a_ratchet_does_not_pass_when_comm_fails(tree, gate, files):
    for path, text in files.items():
        tree.write(path, text)
    assert tree.run(gate)[0] == 1
    tree.stub("comm", "exit 1\n")
    rc, out = tree.run(gate)
    assert rc == 2, out


# --- check-spdx.sh ----------------------------------------------------------

def test_spdx(tree):
    for go in (tree.root / "scripts/lib").glob("*.go"):
        go.unlink()
    assert tree.run("check-spdx.sh")[0] == 2
    head = "// SPDX-License-Identifier: GPL-3.0-or-later\n"
    tree.write("a b.go", head)
    tree.write("deep.go", "\n" * 24 + head)
    rc, out = tree.run("check-spdx.sh")
    assert rc == 0 and "OK 2 file" in out, out
    tree.write("late.go", "\n" * 25 + head)
    tree.write("empty.rs", "")
    rc, out = tree.run("check-spdx.sh")
    assert rc == 1 and "late.go\n" in out and "empty.rs\n" in out and "2 of 4" in out, out


def test_spdx_forbid_still_names_the_file(tree):
    tree.write("a.go", "// SPDX-License-Identifier: MIT\n")
    tree.write("b.go", "// SPDX-License-Identifier: GPL-3.0-or-later\n")
    rc, out = tree.run("check-spdx.sh", "--forbid", "MIT")
    assert rc == 1 and "a.go\tdeclares MIT" in out and "b.go\t" not in out, out


# --- check-systemd-units.sh -------------------------------------------------

@pytest.fixture
def units(tree):
    if not shutil.which("systemd-analyze"):
        pytest.skip("no systemd-analyze here")
    tree.write("deploy/sysusers.d/unheaded.conf", "u svc - -\n")
    tree.write("deploy/systemd/a.service", "[Service]\nUser=svc\nExecStart=/nonexistent/a\n")
    tree.write("deploy/systemd/a.timer", "[Timer]\nOnCalendar=daily\n")
    return tree


def test_systemd_units_pass_with_a_binary_that_is_not_here(units):
    rc, out = units.run("check-systemd-units.sh")
    assert rc == 0, out


@pytest.mark.parametrize("name, body", [
    ("b.service", "[Service]\nExecStart=/nonexistent/b\nNoSuchKey=1\n"),
    ("b.service", "[Service]\nType=simple\n"),
    ("b.timer", "[Timer]\n"),
    ("b@.service", "[Service]\nType=simple\n"),
])
def test_systemd_units_sees_a_fault_named_by_path_or_by_unit(units, name, body):
    units.write(f"deploy/systemd/{name}", body)
    rc, out = units.run("check-systemd-units.sh")
    assert rc == 1, out
    assert "[FAIL]" in out and name.split(".")[0] in out


def test_systemd_units_does_not_pass_when_systemd_analyze_judges_nothing(units):
    units.stub("systemd-analyze", 'echo "Failed to initialize manager: Operation not permitted" >&2\nexit 1\n')
    rc, out = units.run("check-systemd-units.sh")
    assert rc == 2, out


# --- check-timeline-freshness.sh --------------------------------------------

def test_timeline_freshness_refuses_a_shallow_clone(tree):
    tree.write("references/timeline.md", "x\n")
    tree.env["GIT_COMMITTER_DATE"] = "2026-01-01T00:00:00Z"
    tree.commit()
    tree.env["GIT_COMMITTER_DATE"] = "2026-03-01T00:00:00Z"
    tree.write("a", "x\n")
    tree.commit()
    assert tree.run("check-timeline-freshness.sh")[0] == 1
    shallow = tree.root.parent / "shallow"
    subprocess.run(["git", "clone", "-q", "--depth", "1", f"file://{tree.root}", str(shallow)], check=True, env=tree.env)
    tree.root = shallow
    rc, out = tree.run("check-timeline-freshness.sh")
    assert rc == 2, out


# --- check-tmp-log-baseline.sh ----------------------------------------------

@pytest.mark.parametrize("path", ["a.log", "x/a.log", "$svc.log", "llama-${KEY}.log", "{name}.log"])
def test_tmp_log_baseline_sees_the_path(tree, path):
    path = f"{TMP}/{path}"
    tree.write("a.sh", "true\n")
    tree.write("docs/policy/tmp-log-baseline.txt", "# none\n")
    assert tree.run("check-tmp-log-baseline.sh")[0] == 0
    tree.write("a.sh", f"x > {path} 2>&1\n")
    rc, out = tree.run("check-tmp-log-baseline.sh")
    assert rc == 1 and path in out, out
    rc, out = tree.run("check-tmp-log-baseline.sh", "--update")
    assert rc == 1, out
    assert (tree.root / "docs/policy/tmp-log-baseline.txt").read_text() == "# none\n"


def test_tmp_log_baseline_does_not_pass_on_nothing(tree):
    tree.write("docs/policy/tmp-log-baseline.txt", "# none\n")
    no_git(tree)
    assert tree.run("check-tmp-log-baseline.sh", add=False)[0] == 2


# --- check-tool-freshness.sh ------------------------------------------------

def test_tool_freshness_every_pin_has_a_row(tree):
    pins = (REPO / "scripts/lib/tool-pins.sh").read_text(encoding="utf-8")
    tree.write("scripts/lib/tool-pins.sh", pins + 'NEWTOOL_VERSION="1.0.0"\n')
    tree.env["https_proxy"] = "http://127.0.0.1:9"      # no call leaves this test
    rc, out = tree.run("check-tool-freshness.sh")
    assert rc == 2 and "NEWTOOL_VERSION" in out, out


# --- units and binaries -----------------------------------------------------

def test_unit_start_limits_does_not_pass_on_no_unit(tree):
    assert tree.run("check-unit-start-limits.sh")[0] == 2
    tree.write("deploy/systemd/a.service", "[Unit]\nStartLimitIntervalSec=30min\nStartLimitBurst=180\n[Service]\nRestart=always\nRestartSec=5\n")
    rc, out = tree.run("check-unit-start-limits.sh")
    assert rc == 0, out


@pytest.mark.parametrize("gate", ["check-usage-errors.sh", "check-version-flag.sh"])
def test_a_go_list_that_fails_is_not_no_binaries(tree, gate):
    tree.write("scripts/build-binaries.sh", "#!/bin/bash\necho 'wotan ./services/wotan/cmd/wotan'\n")
    (tree.root / "scripts/build-binaries.sh").chmod(0o755)
    tree.write("out/wotan", '#!/bin/bash\n[[ $1 == --version ]] && { echo "wotan (unheaded) 1"; exit 0; }\n')
    (tree.root / "out/wotan").chmod(0o755)
    tree.stub("go", "echo 'no go.mod' >&2; exit 1\n")
    rc, out = tree.run(gate, "--bin-dir", "out")
    assert rc != 0, out


def test_version_flag_does_not_wait_for_a_binary_that_serves(tree):
    tree.write("a", "#!/bin/bash\nsleep 30\n")
    (tree.root / "a").chmod(0o755)
    start = time.monotonic()
    rc, out = tree.run("check-version-flag.sh", "./a")
    assert rc == 1, out
    assert time.monotonic() - start < 20


# --- check-well-lint.sh -----------------------------------------------------

def test_well_lint_does_not_pass_on_no_file(tree):
    tree.write("docs/policy/well-lint-baseline.tsv", "# none\n")
    shutil.copytree(REPO / "scripts/well", tree.root / "scripts/well", ignore=shutil.ignore_patterns("__pycache__"))
    no_git(tree)
    rc, out = tree.run("check-well-lint.sh", add=False)
    assert rc == 2, out
