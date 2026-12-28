# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/test-pihole-history.sh does not take the entrypoint's temporary
ClickHouse, which listens on 127.0.0.1 alone, for the real one. Its own db()
and readiness loop run here against a stand-in for docker."""
import pathlib
import re
import subprocess

SCRIPT = pathlib.Path(__file__).resolve().parents[2] / "scripts/test-pihole-history.sh"

# Calls 1 to 3 meet the temporary server, call 4 nobody, later ones the real one.
DOCKER = """#!/bin/bash
n=$(($(cat "$STATE" 2>/dev/null || echo 0) + 1)); echo "$n" >"$STATE"
host=localhost
while (($#)); do [[ "$1" == --host ]] && host=$2; shift; done
((n > 4)) && exit 0
((n < 4)) && [[ "$host" == localhost || "$host" == 127.0.0.1 ]]
"""


def test_the_loop_waits_for_the_real_server(tmp_path):
    text = SCRIPT.read_text()
    db = re.search(r"^db\(\) .*$", text, re.MULTILINE)
    loop = re.search(r"^up=0\n.*?^done$", text, re.MULTILINE | re.DOTALL)
    assert db and loop
    (tmp_path / "docker").write_text(DOCKER)
    (tmp_path / "sleep").write_text("#!/bin/bash\n")
    for f in ("docker", "sleep"):
        (tmp_path / f).chmod(0o755)
    p = subprocess.run(["bash", "-uc", f"server=s\n{db[0]}\n{loop[0]}\necho \"up=$up\""], capture_output=True, text=True, check=False, timeout=30,
                       env={"PATH": f"{tmp_path}:/usr/bin:/bin", "STATE": str(tmp_path / "n")})
    assert p.stdout == "up=1\n", p.stdout + p.stderr
    assert (tmp_path / "n").read_text() == "5\n", "it took the temporary server for the real one"
