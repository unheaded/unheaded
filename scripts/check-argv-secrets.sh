#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-argv-secrets.sh: no script passes a secret as an argument.
#
# Every local user can read a command's arguments while it runs, and a host
# that records commands keeps them. `docker exec -e PW="$PW"` and
# `sh -c 'client --password "$PW"'` inside a container both put the value
# there. Export it and name it only (`-e PW`), let the program read its own
# environment, or give it on stdin or in a file (`curl --config -`).
#
# Looks at scripts/**/*.sh, except test-*.sh: those make a password of their
# own for a container of their own. A finding is an argument that carries the
# value of a variable, in one of these forms:
#
#   -e NAME=..., --env, --setenv, -v NAME=...   NAME a secret's name
#   env NAME=... cmd, sudo NAME=... cmd         the same
#   --password X, --token X, --secret X, --api-key X, sshpass -p X, pass:X
#   curl -u user:$SECRET                        the variable a secret's name
#   -H "Authorization: ... $X"                  and Cookie, *-Token, *-Key
#   psql or curl with ://user:$X@ in a URL
#
# A value made of $RANDOM alone is a throwaway. `NAME="$X" cmd` with no sudo
# or env is the environment, not an argument, and passes.
#
# What it cannot see: a secret in a variable whose name does not say so, a
# secret as a bare word (`helper "$x"`), and programs in other languages.
#
# Exceptions: docs/policy/argv-secrets-exceptions.tsv, one a line:
#   script <TAB> the line as the gate prints it <TAB> reason
# The list only shrinks: a row must be in FROZEN below and have a reason. A
# row that matches nothing any more is named, and may go.
#
#   scripts/check-argv-secrets.sh [--root DIR]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [[ "${1:-}" == --root ]]; then ROOT="$2"; fi

python3 -I - "$ROOT" <<'PY'
import hashlib
import pathlib
import re
import sys

# sha256 of "script<TAB>line", 12 digits. Nothing is ever added here.
FROZEN = {"4be956cd7e5c", "2fbc97f454ef", "9f8c6ebfeca0"}

root = pathlib.Path(sys.argv[1])
EXCEPTIONS = root / "docs/policy/argv-secrets-exceptions.tsv"

# A name that says secret, and does not go on to say where one is kept.
SECRET = r"[A-Za-z0-9_]*(?i:passw(?:or)?d|pass|pw|token|secret|api_?key|authkey|credential|dsn)[0-9]*(?![A-Za-z0-9_])"
WORD = r"(?:\"(?:[^\"\\]|\\.)*\"|'[^']*'|\\.|[^\s\"'\\;|&])+"
NOT_IN_WORD = r"(?<![A-Za-z0-9_-])"
ENV_WORDS = r"(?:(?:-\S+(?:\s+[A-Za-z0-9_$\"{}]+)?|[A-Za-z_][A-Za-z0-9_]*=" + r"(?:" + WORD + r")?)\s+)*?"
FORMS = [re.compile(p) for p in (
    NOT_IN_WORD + r"(?:-e|-E|-v|--env|--setenv|--set|--variable)(?:\s+|=)?[\"']?" + SECRET + r"=(?P<v>" + WORD + r")",
    NOT_IN_WORD + r"(?:env|sudo)\s+" + ENV_WORDS + r"[\"']?" + SECRET + r"=(?P<v>" + WORD + r")",
    NOT_IN_WORD + r"--(?:password|passwd|pass|token|secret|api-key|authkey)(?:\s+|=)(?P<v>" + WORD + r")",
    NOT_IN_WORD + r"sshpass\s+-p\s*(?P<v>" + WORD + r")",
    NOT_IN_WORD + r"[\"']?pass:(?P<v>" + WORD + r")",
    NOT_IN_WORD + r"(?:-u|--user)(?:\s+|=)[\"']?[^\s\"':]*:(?P<v>\$\{?" + SECRET + r")",
    NOT_IN_WORD + r"(?:-H|--header)(?:\s+|=)[\"']?(?i:authorization|proxy-authorization|cookie|[a-z-]*(?:token|key|secret))\s*:(?P<v>[^\"]*)",
    NOT_IN_WORD + r"(?:psql|pg_dump|pg_restore|curl)\s[^|;]*://[^\s/:@\"']*:(?P<v>\$[^@\s]*)@",
)]


def carries(value):
    """An expansion other than $RANDOM."""
    return bool(re.search(r"(?<!\\)[$`]", re.sub(r"\$(?:RANDOM\b|\{RANDOM\})", "", value)))


def logical_lines(text):
    buf = ""
    for line in text.split("\n"):
        if not buf and re.match(r"\s*(#|$)", line):
            continue
        if line.endswith("\\"):
            buf += line[:-1] + " "
            continue
        yield " ".join((buf + line).split())
        buf = ""
    if buf:
        yield " ".join(buf.split())


scripts = [p for p in sorted((root / "scripts").rglob("*.sh")) if p.is_file() and not p.name.startswith("test-")]
if not scripts:
    print("check-argv-secrets: no script under scripts/; refusing to pass vacuously", file=sys.stderr)
    sys.exit(2)
found = []
for p in scripts:
    for line in logical_lines(p.read_text(encoding="utf-8")):
        if any(carries(m["v"]) for f in FORMS for m in f.finditer(line)):
            found.append((str(p.relative_to(root)), line))

problems, allowed = [], set()
if not EXCEPTIONS.is_file():
    print(f"check-argv-secrets: {EXCEPTIONS.relative_to(root)} is missing: it is the list, so its absence is a failure", file=sys.stderr)
    sys.exit(2)
for i, row in enumerate(EXCEPTIONS.read_text(encoding="utf-8").split("\n"), 1):
    if not row.strip() or row.startswith("#"):
        continue
    f = row.split("\t")
    if len(f) != 3 or not f[2].strip():
        problems.append(f"{EXCEPTIONS.name}:{i}: want script<TAB>line<TAB>reason")
        continue
    key = (f[0], f[1])
    if hashlib.sha256("\t".join(key).encode()).hexdigest()[:12] not in FROZEN:
        problems.append(f"{EXCEPTIONS.name}:{i}: a new exception; the list only shrinks. Export the secret and name it only")
        continue
    if key not in found:
        print(f"check-argv-secrets: {EXCEPTIONS.name}:{i} matches nothing any more; take the row out")
    allowed.add(key)
for script, line in found:
    if (script, line) not in allowed:
        problems.append(f"{script}: {line}\n        a secret's value in an argument: export it and name it only, or use stdin or a file")

if problems:
    print("check-argv-secrets: FAIL")
    for p in problems:
        print(f"  {p}")
    sys.exit(1)
print(f"check-argv-secrets: OK, {len(scripts)} scripts, {len(allowed)} exceptions")
PY
