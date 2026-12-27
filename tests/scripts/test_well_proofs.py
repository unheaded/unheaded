# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""The parts of the Well proofs (scripts/well/test-*.sh) that decide: a refusal
counts only when the server gave it, a Go step only when a test ran, and a
clean-up takes only what its own run made. The parts are taken out of the
scripts and run against stubs; nothing here starts a container."""
import os
import pathlib
import re
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
WELL = pathlib.Path(os.environ.get("WELL_PROOFS_UNDER_TEST", REPO / "scripts/well"))
PROOFS = sorted(WELL.glob("test-*.sh"))
LIB = WELL / "lib/throwaway.sh"
SOURCES = 'source "$R/scripts/well/lib/throwaway.sh"\n'
SHARED = [p for p in PROOFS if SOURCES in p.read_text()]


def whole(script):
    """The script's text, with the library in place of the line that reads it."""
    return script.read_text().replace(SOURCES, LIB.read_text())

HEAD = """set -euo pipefail
fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
"""


def bash(tmp_path, text, env=None):
    script = tmp_path / "part.sh"
    script.write_text(text)
    full = {"PATH": f"{tmp_path}/bin:/usr/bin:/bin", "HOME": str(tmp_path), "TMP": str(tmp_path), "R": str(tmp_path)}
    full.update(env or {})
    return subprocess.run(["bash", str(script)], env=full, cwd=tmp_path, capture_output=True, text=True, timeout=60, check=False)


def stub(tmp_path, name, text):
    (tmp_path / "bin").mkdir(exist_ok=True)
    path = tmp_path / "bin" / name
    path.write_text("#!/bin/bash\n" + text)
    path.chmod(0o755)


def function(script, name):
    """The definition of a function, one line or many: the script's own, else
    the library's."""
    form = re.compile(rf"^{name}\(\) (?:\{{[^\n]*\}}$|\{{.*?^\}}$)", re.MULTILINE | re.DOTALL)
    found = form.search(script.read_text()) or form.search(whole(script))
    assert found, f"{script.name} has no {name}()"
    return found.group(0) + "\n"


# --- a refusal ---------------------------------------------------------------

# How each proof with a helper for refusals calls it on `client`, a command
# that fails with the text in $SAYS.
CALLS = {
    "test-health-partitions.sh": ("refused", 'as() { client; }\nrefused "x" role sql\n'),
    "test-migrate.sh": ("refused", 'sq() { client; }\nrefused "x" db sql\n'),
    "test-compliance-schema.sh": ("check", 'psql_as() { cat >/dev/null; client; }\ncheck refused role db "x" sql\n'),
}
OWN_REASON = {"test-audit-chain.sh", "test-config.sh"}  # their helper takes or holds the reason
REFUSERS = [p for p in PROOFS if p.name in CALLS or (
        re.search(r"^refused\(\)", whole(p), re.MULTILINE) and re.search(r"^\s*refused ", p.read_text(), re.MULTILINE) and p.name not in OWN_REASON)]

REFUSALS = [
    "ERROR:  permission denied for table api_keys",
    'ERROR:  new row for relation "api_keys" violates check constraint "api_keys_role_check"',
    "psql:<stdin>:3: ERROR:  audit_events is append-only",
    'psql: error: connection to server at "127.0.0.1", port 5432 failed: FATAL:  permission denied for database "unheaded_ops"',
    'psql: error: connection to server at "127.0.0.1", port 5432 failed: FATAL:  role "well_ops_owner" is not permitted to log in',
]
OTHER_FAILURES = [
    "",
    "Error response from daemon: container 0123 is not running",
    'psql: error: connection to server at "127.0.0.1", port 5432 failed: FATAL:  password authentication failed for user "app_auth"',
    'psql: error: connection to server at "127.0.0.1", port 5432 failed: FATAL:  the database system is shutting down',
    'ERROR:  syntax error at or near "SELEC"',
    'ERROR:  relation "api_keys" does not exist',
    "ERROR:  canceling statement due to statement timeout",
]


def refusal(tmp_path, script, says, rc):
    name, call = CALLS.get(script.name, ("refused", 'refused "x" client\n'))
    constant = "".join(re.findall(r"^REFUSAL=.*\n", whole(script), re.MULTILINE))
    text = HEAD + 'client() { printf "%s\\n" "$SAYS" >&2; return "$RC"; }\n' + constant + function(script, name) + call
    p = bash(tmp_path, text, {"SAYS": says, "RC": str(rc)})
    assert p.returncode == 0, p.stderr
    return p.stdout


def test_every_proof_with_the_helper_is_looked_at():
    assert len(REFUSERS) == 17


@pytest.mark.parametrize("script", REFUSERS, ids=lambda p: p.name)
def test_the_servers_refusal_passes(script, tmp_path):
    for says in REFUSALS:
        out = refusal(tmp_path, script, says, 1)
        assert "[PASS]" in out and "[FAIL]" not in out, (says, out)


@pytest.mark.parametrize("script", REFUSERS, ids=lambda p: p.name)
def test_a_failure_that_is_no_refusal_fails(script, tmp_path):
    for says in OTHER_FAILURES:
        out = refusal(tmp_path, script, says, 1)
        assert "[FAIL]" in out and "[PASS]" not in out, (says, out)


@pytest.mark.parametrize("script", REFUSERS, ids=lambda p: p.name)
def test_what_the_server_allowed_fails(script, tmp_path):
    out = refusal(tmp_path, script, "", 0)
    assert "[FAIL]" in out and "[PASS]" not in out


# --- a Go step ---------------------------------------------------------------


def go_steps(script):
    """Each `if` whose condition runs go test, to its own `fi`."""
    lines = script.read_text().splitlines(keepends=True)
    for i, line in enumerate(lines):
        start = re.match(r"(\t*)if \(cd ", line)
        if not start:
            continue
        end = next(j for j in range(i, len(lines)) if lines[j].rstrip("\n") == start.group(1) + "fi")
        block = "".join(lines[i : end + 1])
        if "go test" in block.split("then\n")[0]:
            yield block


STEPS = [
    pytest.param(block, id=f"{p.name}-{n}")
    for p in PROOFS
    for n, block in enumerate(go_steps(p))
    if "-fuzz" not in block  # -run '^$' on purpose; its events are counted
]
SAID = {
    "none ran": "testing: warning: no tests to run\nPASS\nok  \tunheaded/x\t0.1s [no tests to run]",
    "one of two skipped": "--- PASS: TestWell_X (0.1s)\n--- SKIP: TestY (0.00s)\nPASS\nok  \tunheaded/x\t0.1s",
    "skipped": "=== RUN   TestX\n--- SKIP: TestX (0.00s)\nPASS\nok  \tunheaded/x\t0.1s",
}


def test_every_go_step_is_looked_at():
    assert len(STEPS) >= 25


@pytest.mark.parametrize("said", SAID)
@pytest.mark.parametrize("block", STEPS)
def test_a_go_step_that_ran_nothing_fails(block, said, tmp_path):
    stub(tmp_path, "go", 'printf "%s\\n" "$GO_SAYS"\n')
    # A step inside a function takes the package and the pattern as arguments.
    text = HEAD + "set +u\nsq() { echo 0; }\nset -- label ./pkg TestX\npkg=./pkg name=TestWanted\n" + block
    p = bash(tmp_path, text, {"GO_SAYS": SAID[said]})
    assert "[FAIL]" in p.stdout and "[PASS]" not in p.stdout, p.stdout + p.stderr


@pytest.mark.parametrize("said", SAID)
def test_the_compliance_go_step_that_ran_nothing_fails(said, tmp_path):
    stub(tmp_path, "go", 'printf "%s\\n" "$GO_SAYS"\n')
    source = (WELL / "test-compliance-schema.sh").read_text()
    body = re.search(r"^\tgotest\(\) \{.*?^\t\}$", source, re.MULTILINE | re.DOTALL)
    assert body and "go test ./" not in source and source.count("gotest ./pkg") == 3
    p = bash(tmp_path, HEAD + body.group(0) + "\n(gotest ./pkg/x)\necho reached\n", {"GO_SAYS": SAID[said]})
    assert p.returncode != 0 and "[FAIL]" in p.stdout and "reached" not in p.stdout
    p = bash(tmp_path, HEAD + body.group(0) + "\n(gotest ./pkg/x)\necho reached\n", {"GO_SAYS": "--- PASS: TestX (0.1s)\nPASS"})
    assert p.returncode == 0 and "reached" in p.stdout, p.stdout


@pytest.mark.parametrize("said", SAID)
def test_the_audit_stream_step_that_ran_nothing_fails(said, tmp_path):
    stub(tmp_path, "go", 'printf "%s\\n" "$GO_SAYS"\n')
    text = (WELL / "test-audit-stream.sh").read_text()
    step = HEAD + text[text.index('cd "$R"\n') :]
    p = bash(tmp_path, step, {"GO_SAYS": SAID[said]})
    assert p.returncode == 1 and "[PASS]" not in p.stdout, p.stdout
    p = bash(tmp_path, step, {"GO_SAYS": "--- PASS: TestWell_Order (0.1s)\nPASS"})
    assert p.returncode == 0 and "[PASS]" in p.stdout, p.stdout


def test_a_fuzz_step_that_wrote_no_event_fails(tmp_path):
    text = (WELL / "test-audit-chain.sh").read_text()
    step = re.search(r'^before="\$\(su .*?^fi$', text, re.MULTILINE | re.DOTALL)
    assert step
    stub(tmp_path, "go", "exit 0\n")
    p = bash(tmp_path, HEAD + "su() { echo 7; }\n" + step.group(0) + "\n")
    assert "[FAIL]" in p.stdout and "[PASS]" not in p.stdout, p.stdout
    more = 'su() { n=$(($(cat "$TMP/n" 2>/dev/null || echo 0) + 5)); echo $n >"$TMP/n"; echo $n; }\n'
    p = bash(tmp_path, HEAD + more + step.group(0) + "\n")
    assert "[PASS]" in p.stdout and "(5 events)" in p.stdout, p.stdout


# --- the library -------------------------------------------------------------

DOCKER = """echo "$*" >>"$HOME/calls"
case "$1" in
run) for a; do if [[ "$a" == */env ]]; then { cat "$a"; stat -c %a "$a"; } >"$HOME/env.seen"; fi; done ;;
exec) [[ -e "$HOME/up" ]] ;;
port) [[ -z "${NO_PORT:-}" ]] && echo "127.0.0.1:43210" ;;
logs) echo "the server's own words" ;;
esac
"""


def shared(tmp_path, body, env=None, up=True):
    """Runs body in a script that uses the library, on a stub docker."""
    stub(tmp_path, "docker", DOCKER)
    stub(tmp_path, "sleep", "exit 0\n")
    for d in ("db/migrations", "other"):
        (tmp_path / d).mkdir(parents=True, exist_ok=True)
        (tmp_path / d / "001_x.sql").write_text(d)
    (tmp_path / "db/init.sh").write_text("init")
    if up:
        (tmp_path / "up").touch()
    text = f"set -euo pipefail\nIMAGE=an-image\n{LIB.read_text()}\nwell_server qa-x\necho \"$TMP\" >\"$HOME/tmpdir\"\n{body}\n"
    p = bash(tmp_path, text, env)
    calls = (tmp_path / "calls").read_text().splitlines()
    made = pathlib.Path((tmp_path / "tmpdir").read_text().strip())
    return p, calls, made


def test_the_library_is_used():
    assert len(SHARED) >= 18
    for p in SHARED:
        assert re.search(r"^well_server qa-[a-z-]+( \d+)?$", p.read_text(), re.MULTILINE), p.name


def test_a_throwaway_server_is_on_loopback_and_gone_at_the_end(tmp_path):
    p, calls, made = shared(tmp_path, 'well_start -e A=b\nwell_wait\necho "port $PORT"\n[[ -d "$TMP" ]]')
    assert p.returncode == 0 and "port 43210" in p.stdout, p.stdout + p.stderr
    start = next(c for c in calls if c.startswith("run "))
    name = re.search(r"--name (qa-x-\d+) -p 127\.0\.0\.1::5432 ", start)
    assert name and f"-v {tmp_path}/db/migrations:/migrations:ro " in start and start.endswith("-e A=b an-image -c fsync=off"), start
    assert calls[-1] == f"stop {name.group(1)}" and not made.exists(), calls
    # The password goes in a file of the caller's alone, never in an argument.
    word, mode = (tmp_path / "env.seen").read_text().split()
    assert re.fullmatch(r"POSTGRES_PASSWORD=throwaway-\d+", word) and mode == "600", word
    assert not any(word.split("=")[1] in c for c in calls), calls


def test_a_server_that_never_answers_ends_the_proof(tmp_path):
    p, calls, made = shared(tmp_path, "well_start\nwell_wait\necho reached", {"WELL_TEST_READY_SECS": "3"}, up=False)
    assert p.returncode == 1 and "the server's own words" in p.stdout and "did not become ready" in p.stdout and "reached" not in p.stdout, p.stdout
    assert sum(c.startswith("exec ") for c in calls) == 3 and calls[-1].startswith("stop qa-x-") and not made.exists(), calls


def test_the_proofs_own_question_decides_when_it_is_ready(tmp_path):
    body = 'n=0\nmine() { n=$((n + 1)); ((n == 4)); }\nwell_start\nwell_wait mine\necho "asked $n"'
    p, _calls, _made = shared(tmp_path, body, up=False)
    assert p.returncode == 0 and "asked 4" in p.stdout, p.stdout + p.stderr


def test_a_port_is_read_when_one_was_published(tmp_path):
    p, _calls, _made = shared(tmp_path, "well_start\nwell_wait\necho reached", {"NO_PORT": "1"})
    assert p.returncode != 0 and "reached" not in p.stdout, p.stdout
    p, calls, _made = shared(tmp_path, 'NET=(--network none)\nwell_start\nwell_wait\necho "port [$PORT]"', {"NO_PORT": "1"})
    assert p.returncode == 0 and "port []" in p.stdout, p.stdout
    assert not any("5432" in c for c in calls[calls.index(next(c for c in calls if "--network none" in c)):] if c.startswith("run "))


def test_the_bootstrap_can_be_pointed_at_other_migrations(tmp_path):
    body = 'well_tree\nwell_start\ncat "$TMP/db/migrations/001_x.sql"; echo'
    p, calls, made = shared(tmp_path, body)
    assert p.stdout.splitlines()[0] == "db/migrations", p.stdout + p.stderr
    assert any(f"-v {made}/db/migrations:/migrations:ro -v {made}/db/init.sh:" in c for c in calls), calls
    p, _calls, _made = shared(tmp_path, body, {"WELL_MIGRATIONS_DIR": str(tmp_path / "other")})
    assert p.stdout.splitlines()[0] == "other", p.stdout + p.stderr


# --- the rest ----------------------------------------------------------------


def test_the_second_retention_run_must_have_said_what_it_deleted(tmp_path):
    text = (WELL / "test-retention.sh").read_text()
    step = re.search(r"^# 7\. Idempotent\.\n.*?(?=^# 8\.)", text, re.MULTILINE | re.DOTALL)
    assert step
    for said, want in (
        ("nothing at all", "FAIL"),
        ("class=a action=purge eligible=0 deleted=0 held=0", "PASS"),
        ("class=a action=purge eligible=0 deleted=0 held=0\nclass=b action=purge eligible=2 deleted=2 held=0", "FAIL"),
    ):
        p = bash(tmp_path, HEAD + 'job() { echo "$SAID"; }\n' + step.group(0), {"SAID": said})
        assert "second live run exits 0" in p.stdout
        assert f"[{want}]" in p.stdout.split("exits 0\n")[1], (said, p.stdout, p.stderr)


def test_a_server_log_that_cannot_be_read_is_not_a_clean_one(tmp_path):
    part = HEAD + 'DOCKER=(docker); N=x\n' + function(WELL / "test-backup-restore.sh", "in_log")
    part += "if in_log \"pw'-12345\"; then echo found; else echo absent; fi\necho \"fails=$fails\"\n"
    ready = "echo 'LOG:  database system is ready to accept connections'\n"
    long = "for i in $(seq 1 20000); do echo \"line $i of a long log\"; done\n"
    stub(tmp_path, "docker", "echo 'Error response from daemon: No such container' >&2; exit 1\n")
    assert "fails=1" in bash(tmp_path, part).stdout
    stub(tmp_path, "docker", ready + "echo \"ALTER ROLE x PASSWORD 'pw''-12345'\"\n" + long)
    p = bash(tmp_path, part)
    assert "found" in p.stdout and "fails=0" in p.stdout, p.stdout
    stub(tmp_path, "docker", ready + long)
    p = bash(tmp_path, part)
    assert "absent" in p.stdout and "fails=0" in p.stdout, p.stdout


def test_the_pq_proof_removes_only_its_own_containers(tmp_path):
    # docker's name filter is an unanchored regular expression.
    stub(
        tmp_path,
        "docker",
        """case "$1" in
ps) for a; do [[ "$a" == name=* ]] && pattern="${a#name=}"; done; printf '%s\\n' $HERE | grep -E -- "$pattern"; exit 0 ;;
rm) shift 3; printf '%s\\n' "$@" >>"$TMP/removed" ;;
esac
""",
    )
    part = HEAD + 'DOCKER=(docker) SUDO=(env) ID=123 NET=n VOLX=v\n'
    part += function(WELL / "test-pq-groups.sh", "cleanup")
    here = "qa-pg18-s16-123 qa-pg18-cli-app-123 qa-pg18-s16-1234 qa-pg18-s16-4123 my-qa-pg18-s16-123"
    stub(tmp_path, "env", 'exit 0\n')  # the "sudo" of the last step: keeps $TMP
    p = bash(tmp_path, part + "cleanup\n", {"HERE": here})
    assert p.returncode == 0, p.stderr
    assert (tmp_path / "removed").read_text().split() == ["qa-pg18-s16-123", "qa-pg18-cli-app-123"]


@pytest.mark.parametrize("name", ["test-pq-groups.sh", "test-config.sh"])
def test_a_subnet_in_use_is_drawn_again(name, tmp_path):
    text = (WELL / name).read_text()
    lines = text.splitlines(keepends=True)
    at = next(i for i, line in enumerate(lines) if "network create" in line and not line.startswith("#"))
    draw = next((i for i, line in enumerate(lines) if line.startswith('SUBNET_PREFIX="172')), None)
    if draw is None:
        first = max(i for i in range(at) if lines[i].startswith("SUBNET_PREFIX="))
        last = next(i for i in range(at, len(lines)) if lines[i].startswith("[[ -n"))
        part = "".join(lines[first : last + 1])
    else:
        part = lines[draw] + lines[at]
    part = HEAD + "DOCKER=(docker) NET=n\n" + part + 'echo "got $SUBNET_PREFIX"\n'
    taken = 'n=$(($(cat "$TMP/n" 2>/dev/null || echo 0) + 1)); echo $n >"$TMP/n"; ((n > %s)) || { echo "Pool overlaps with other one" >&2; exit 1; }\n'
    stub(tmp_path, "docker", taken % 2)
    p = bash(tmp_path, part)
    assert p.returncode == 0 and re.search(r"got 172\.31\.\d+$", p.stdout.strip()), p.stdout + p.stderr
    (tmp_path / "n").unlink()
    stub(tmp_path, "docker", taken % 99)
    p = bash(tmp_path, part)
    assert p.returncode == 1 and "got" not in p.stdout
