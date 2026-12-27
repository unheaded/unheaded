# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/check-argv-secrets.sh, on small trees of its own."""

import pathlib
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
GATE = REPO / "scripts/check-argv-secrets.sh"
LIST = "docs/policy/argv-secrets-exceptions.tsv"


def gate(tmp, script, *, name="scripts/a.sh", exceptions=""):
    for path, text in {name: script, "scripts/b.sh": "true\n", LIST: exceptions}.items():
        p = tmp / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")
    p = subprocess.run([str(GATE), "--root", str(tmp)], capture_output=True, text=True, check=False)
    return p.returncode, p.stdout + p.stderr


@pytest.mark.parametrize("line", [
    'docker exec -e PGPASSWORD="$PW" c psql', "docker exec -i -e PGPASSWORD=$2 c psql", 'docker run --env WEBHOOK_TOKEN="${T}" i', 'docker run --env=API_KEY="$K" i',
    'docker run -d \\\n  -e A=b \\\n  -e POSTGRES_PASSWORD="$(cat /etc/x)" i', 'docker run -e POSTGRES_PASSWORD="x$RANDOM$PW" i', 'systemd-run --setenv=DB_PASSWORD="$P" cmd',
    'env WELL_PASSWORD="$X" cmd', 'env -u A B=c WELL_PASSWORD="$X" cmd', 'sudo WELL_PASSWORD="$X" cmd', 'sudo -n -u svc env WELL_DSN="$X" cmd', 'out="$(sudo env PGPASSWORD="$X" psql)"',
    'client --password "$X"', 'client --password="$X"', "docker exec c sh -c 'client --password \"$CLICKHOUSE_PASSWORD\"'", 'client --password "${P:-}"', 'cli --api-key $K', 'cli --token "$(cat t)"',
    'sshpass -p "$X" ssh h', 'openssl rsa -passin "pass:$X"', 'curl -u "$USER:$API_SECRET" u', 'curl --user "admin:${ADMIN_PASSWORD}" u', 'CURL="curl -sk -u ${U}:${OPNSENSE_PASS}"',
    'curl -H "Authorization: Bearer $T" u', 'curl --header "X-Heartbeat-Token: $t" u', 'curl -H "Cookie: s=$c" u', 'psql "postgres://app:$PW@h/db" -c x', 'psql -v pw="$X" -c y',
])
def test_a_value_in_an_argument_is_found(tmp_path, line):
    rc, out = gate(tmp_path, line + "\n")
    assert rc == 1 and "scripts/a.sh: " in out, out


@pytest.mark.parametrize("line", [
    'export PW; docker exec -e PW c psql', 'PW="$X" docker exec -i -e PW c psql', 'PGPASSWORD="$X" psql -h h', 'PW="$X" sudo -n --preserve-env=PW docker exec -e PW c x',
    'docker run -e POSTGRES_PASSWORD="throwaway-$RANDOM$RANDOM" i', "docker run -e POSTGRES_PASSWORD=placeholder i", 'docker run -e PASSWORD_FILE="$F" -e TOKEN_FILE=$T i', 'docker run -e WELL_USER="$U" i',
    'docker run --user "$UID:$GID" i', 'docker run -v "$TOKEN_DIR:/w" -v "$K:/key:ro" i', 'unheaded-auth user add x --password-stdin <"$F"', 'printf \'header = "X-Token: %s"\\n\' "$t" | curl --config - u',
    '# docker exec -e PGPASSWORD="$PW" c psql', 'curl -H "Content-Type: $t" u', 'curl "http://$h:$port/x"', 'echo "${GREEN}Passed: $PASS${NC}"', 'awk -v n="$n" x', 'TOKEN="$(cat "$F")"',
    'env UNHEADED_TLS_KEY_FILE="$key" cmd', 'cask sign --key "$KEYFILE" x', "client --password '\\$literal'",
])
def test_what_is_no_leak_passes(tmp_path, line):
    rc, out = gate(tmp_path, line + "\n")
    assert rc == 0, out


def test_a_tests_own_throwaway_passes(tmp_path):
    assert gate(tmp_path, 'docker exec -e PGPASSWORD="$PW" c psql\n', name="scripts/well/test-x.sh")[0] == 0
    assert gate(tmp_path, 'docker exec -e PGPASSWORD="$PW" c psql\n', name="scripts/well/x.sh")[0] == 1


def test_the_list_only_shrinks(tmp_path):
    line = 'client --password "$X"'
    rc, out = gate(tmp_path, line + "\n", exceptions=f"scripts/a.sh\t{line}\tit is fine\n")
    assert rc == 1 and "only shrinks" in out
    (tmp_path / LIST).unlink()
    p = subprocess.run([str(GATE), "--root", str(tmp_path)], capture_output=True, text=True, check=False)
    assert p.returncode == 2 and "is missing" in p.stderr


# A row the gate still knows (its FROZEN), taken out of the list when it was mended.
ROW = ("scripts/firewall/setup-opnsense.sh", 'CURL="curl -sk -u ${OPNSENSE_USER}:${OPNSENSE_PASS}"')


def test_a_row_it_knows_is_allowed_until_it_is_mended(tmp_path):
    script, line = ROW
    row = f"{script}\t{line}\tby hand\n"
    rc, out = gate(tmp_path, line + "\n", name=script, exceptions=row)
    assert rc == 0 and "1 exceptions" in out and "take the row out" not in out, out
    rc, out = gate(tmp_path, "true\n", name=script, exceptions=row)
    assert rc == 0 and "take the row out" in out, out


def test_a_row_without_a_reason_is_refused(tmp_path):
    script, line = ROW
    rc, out = gate(tmp_path, line + "\n", name=script, exceptions=f"{script}\t{line}\t \n")
    assert rc == 1 and "want script<TAB>line<TAB>reason" in out


def test_an_argument_split_over_lines_is_one(tmp_path):
    rc, out = gate(tmp_path, 'docker exec -e \\\n  DB_PASSWORD="$X" c psql\n')
    assert rc == 1 and 'docker exec -e DB_PASSWORD="$X" c psql' in out


def test_nothing_to_look_at_is_a_failure(tmp_path):
    (tmp_path / "scripts").mkdir()
    (tmp_path / LIST).parent.mkdir(parents=True)
    (tmp_path / LIST).write_text("", encoding="utf-8")
    p = subprocess.run([str(GATE), "--root", str(tmp_path)], capture_output=True, text=True, check=False)
    assert p.returncode == 2 and "vacuously" in p.stderr
