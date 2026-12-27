# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
"""scripts/check-root-in-container-dirs.sh, on small trees of its own."""

import pathlib
import subprocess

import pytest

REPO = pathlib.Path(__file__).resolve().parents[2]
GATE = REPO / "scripts/check-root-in-container-dirs.sh"
LIST = "docs/policy/root-in-container-dirs-exceptions.tsv"
MOUNT = "/srv/x"


def tree(tmp, script, *, unit="ExecStart=/usr/local/lib/a.sh\n", volumes=(f"{MOUNT}:/x",), exceptions="", more=None):
    for name, text in {"docker-compose.yml": "services:\n  s:\n    volumes:\n" + "".join(f"      - {v}\n" for v in volumes),
                       "deploy/systemd/a.service": "[Service]\n" + unit, "scripts/a.sh": script, LIST: exceptions, **(more or {})}.items():
        p = tmp / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")


def gate(tmp):
    p = subprocess.run([str(GATE), "--root", str(tmp)], capture_output=True, text=True, check=False)
    return p.returncode, p.stdout + p.stderr


@pytest.mark.parametrize("line", [
    'cat "$D/LATEST"', 'NAME="$(cat "$D/LATEST" 2>/dev/null || true)"', 'echo "said: $(<"$D/f")"', 'printf x >"$D/f"', 'printf x >>"$D/f"', "echo x > /srv/x/f",
    'chown 1:1 "$D/f"', 'chown -hR 1:1 "$D"', 'rm -rf -- "${D:?}/old"', '[[ -f "$D/f" ]] || chown 1:1 "$D/f"', '(cd "$D" && cat LATEST)', 'cd "$D"; cat LATEST',
    'for f in "$D"/*; do cat "$f"; done', 'while read -r l; do :; done <"$D/f"', 'mapfile -t A < <(find "$D" -type d)', 'E="$D/sub"; cat "$E/f"', 'local E="${D%/}/sub"; cat "$E"',
    'helper "$D/f"', 'if cp "$D/a" /tmp/b; then :; fi', 'f() { cat "$D/f"; }', 'cat \\\n  "$D/f"', 'cat "${UNSET:-/srv/x/f}"', "x=1 cat $D/f", 'echo a; echo "b; c"; cat "$D/f"',
    'cat /var/lib/docker/volumes/v/_data/f', 'src() { docker inspect c --format "{{range .Mounts}}{{.Source}}{{end}}"; }\nV="$(src /data)"\ncp -r "$V/x" /tmp',
])
def test_a_use_is_found(tmp_path, line):
    tree(tmp_path, f'D="${{X_DIR:-{MOUNT}}}"\n{line}\n')
    rc, out = gate(tmp_path)
    assert rc == 1 and "scripts/a.sh: " in out, out


@pytest.mark.parametrize("line", [
    'store_set copy "$D" n /srv/y n', 'got="$(store_set names "$D" ch)"', '[[ -d "$D" && "$D" != / ]] || exit 1', 'echo "[t] $D is gone; look"', 'D="$(cd "$D" && pwd -P)"',
    'S="${D%/}.sets"; cat "$S/LATEST"', '# cat "$D/LATEST"', "cat /srv/xy/f", 'cat "/srv/y/f"', 'ls /srv', "x=$((1 + 2))",
])
def test_what_is_no_use(tmp_path, line):
    tree(tmp_path, f'D="${{X_DIR:-{MOUNT}}}"\n{line}\n')
    rc, out = gate(tmp_path)
    assert rc == 0, out


def test_the_units_environment_and_the_scripts_it_calls_count(tmp_path):
    use = {"scripts/b.sh": 'cat "$X_DIR/f"\n'}
    tree(tmp_path, '"$(dirname "$0")/b.sh"\n', unit=f"Environment=X_DIR={MOUNT}\nExecStart=/usr/local/lib/a.sh\n", more=use)
    rc, out = gate(tmp_path)
    assert rc == 1 and "scripts/b.sh: " in out, out


@pytest.mark.parametrize("volume,rc", [(f"{MOUNT}:/x:ro", 0), ("${V:-/srv/x}:/x", 1), ("${V-/srv/x}:/x:rw", 1), ("named:/x", 0), ("{type: bind, source: /srv/x, target: /x}", 1),
                                       ("{type: bind, source: /srv/x, target: /x, read_only: true}", 0)])
def test_which_binds_count(tmp_path, volume, rc):
    tree(tmp_path, 'cat /srv/x/f\n', volumes=(volume,))
    assert gate(tmp_path)[0] == rc


@pytest.mark.parametrize("unit,rc", [("User=svc\nExecStart=/a.sh\n", 0), ("User=root\nExecStart=/a.sh\n", 1), ("ExecStartPre=-/bin/bash /a.sh\n", 1), ("DynamicUser=yes\nExecStart=/a.sh\n", 0),
                                     ("User=svc\nExecStart=+/a.sh\n", 1), ("User=svc\nExecStart=/bin/true\nExecStopPost=-+/bin/bash /a.sh\n", 1), ("DynamicUser=yes\nExecStartPre=!/a.sh\n", 1),
                                     ("User=svc\nExecStart=-/a.sh +x\n", 0)])
def test_which_units_count(tmp_path, unit, rc):
    # b keeps the gate from having nothing to look at.
    more = {"deploy/systemd/b.service": "[Service]\nExecStart=/b.sh\n", "scripts/b.sh": "true\n"}
    tree(tmp_path, "cat /srv/x/f\n", unit=unit, more=more)
    assert gate(tmp_path)[0] == rc


def test_the_list_only_shrinks(tmp_path):
    tree(tmp_path, "cat /srv/x/f\n", exceptions="scripts/a.sh\tcat /srv/x/f\tit is fine\n")
    rc, out = gate(tmp_path)
    assert rc == 1 and "only shrinks" in out
    tree(tmp_path, "true\n", exceptions="scripts/a.sh\tcat /srv/x/f\n")
    assert gate(tmp_path)[0] == 1  # no reason
    (tmp_path / LIST).unlink()
    assert gate(tmp_path)[0] == 2


def test_nothing_to_look_at_is_no_pass(tmp_path):
    tree(tmp_path, "true\n", unit="User=svc\nExecStart=/a.sh\n")
    assert gate(tmp_path)[0] == 2
    tree(tmp_path, "true\n", unit="ExecStart=/gone.sh\nExecStop=/a.sh\n")
    rc, out = gate(tmp_path)
    assert rc == 1 and "gone.sh" in out
    (tmp_path / "docker-compose.yml").unlink()
    assert gate(tmp_path)[0] == 2
