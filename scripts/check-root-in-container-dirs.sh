#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-root-in-container-dirs.sh: no script that a unit runs as root touches
# by name what is in a directory a container can write.
#
# In such a directory every name is the container's to choose. A link there
# made root give away, overwrite or print any file of the host
# (gen-dev-keys.sh, clickhouse-backup.sh and clickhouse-drill.sh, found
# 2026-12-26). Root goes through scripts/backup/store-set.py, which follows
# no name.
#
# Directories: every read-write bind with an absolute source in a compose file
# of the tree (${VAR:-default} read as its default), everything under
# /var/lib/docker/volumes, and whatever a script asks `docker inspect` for
# (.Mounts). Scripts: those in Exec*= of a unit under deploy/systemd or
# systemd with no User= (or root), and in any unit those whose line begins
# with + or !, which systemd runs as root whatever User= says. They are found
# by name under scripts/, and the scripts of the same directory they name. The unit's Environment= counts.
#
# A shell variable that holds such a path is followed through assignments. A
# command that is given one, or a redirection to one, is a finding, unless it
# is store_set, a [[ ]] test, a message, or `cd X && pwd -P`. So the gate errs
# to red: it asks what is given the path, not what the command does with it.
#
# What it cannot see: a script run by hand (gen-dev-keys.sh has its own test),
# a program that is no script, a path put together in a way no assignment
# shows (eval, a file read at run time), a container started outside the
# compose files, and a bind whose source has no default.
#
# Exceptions: docs/policy/root-in-container-dirs-exceptions.tsv, one a line:
#   script <TAB> the command as the gate prints it <TAB> reason
# The list only shrinks: a row must be in FROZEN below, have a reason, and
# still match a finding.
#
#   scripts/check-root-in-container-dirs.sh [--root DIR]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [[ "${1:-}" == --root ]]; then ROOT="$2"; fi

python3 - "$ROOT" <<'PY'
import hashlib
import pathlib
import re
import sys

import yaml

# sha256 of "script<TAB>command", 12 digits. Nothing is ever added here.
FROZEN = set()

root = pathlib.Path(sys.argv[1])
EXCEPTIONS = root / "docs/policy/root-in-container-dirs-exceptions.tsv"
VOLUMES = "/var/lib/docker/volumes"
HARMLESS = {"store_set", "[[", "echo", "printf", "refuse_mounted", "refuse_shared_disk", "mount_src"}
NAME = r"[A-Za-z_][A-Za-z0-9_]*"
problems = []


def die(msg):
    print(f"check-root-in-container-dirs: {msg}", file=sys.stderr)
    sys.exit(2)


def default_of(s):
    for _ in range(5):
        s = re.sub(r"\$\{" + NAME + r":?-([^${}]*)\}", r"\1", s)
    return s


def compose_files():
    skip = {".git", "node_modules", "target", "upstream"}
    for p in sorted(root.rglob("*.y*ml")):
        if "compose" in p.name and not skip & set(p.relative_to(root).parts):
            yield p


def binds():
    out, files = {VOLUMES: "docker"}, 0
    for p in compose_files():
        try:
            doc = yaml.safe_load(p.read_text(encoding="utf-8"))
        except yaml.YAMLError:
            die(f"{p.relative_to(root)} does not parse")
        if not isinstance(doc, dict) or not isinstance(doc.get("services"), dict):
            continue
        files += 1
        for name, svc in doc["services"].items():
            for v in (svc or {}).get("volumes") or []:
                if isinstance(v, dict):
                    src, ro = str(v.get("source", "")), bool(v.get("read_only"))
                else:
                    parts = default_of(str(v)).split(":")
                    src, ro = parts[0], len(parts) > 2 and "ro" in parts[2].split(",")
                src = default_of(src)
                if src.startswith("/") and "$" not in src and not ro and not src.startswith(("/sys", "/proc", "/dev")) and not src.endswith(".sock"):
                    out[src.rstrip("/") or "/"] = f"{p.relative_to(root)}: {name}"
    if not files:
        die("no compose file; refusing to pass vacuously")
    return out


MOUNTS = binds()


def inside(path):
    return any(path == m or path.startswith(m + "/") for m in MOUNTS)


def literal_hit(text):
    return any(inside(p.rstrip("/")) for p in re.findall(r"/[A-Za-z0-9._/-]+", text))


def split(text):
    """The simple commands of a line of shell, those in $( ), <( ) and
    backquotes too, each with its nested commands cut out."""
    out, cur, stack, quote, i = [], [], [], None, 0

    def end():
        s = "".join(cur).strip()
        if s:
            out.append(s)
        cur.clear()

    while i < len(text):
        c, two = text[i], text[i:i + 2]
        if quote == "'":
            cur.append(c)
            quote = None if c == "'" else quote
        elif c == "\\":
            cur.append(two)
            i += 1
        elif two in ("$(", "<(", ">(") and text[i:i + 3] != "$((":
            stack.append((cur, quote))
            cur, quote = [], None
            i += 1
        elif c == ")" and stack and quote is None:
            end()
            cur, quote = stack.pop()
            cur.append("$()")
        elif c == '"':
            cur.append(c)
            quote = None if quote == '"' else '"'
        elif quote:
            cur.append(c)
        elif c == "'":
            cur.append(c)
            quote = "'"
        elif two in ("&&", "||"):
            i += 1
            if re.search(r"(?:^|\s)\[\[\s", "".join(cur)) and "]]" not in "".join(cur):
                cur.append(two)  # inside a test
            else:
                end()
        elif c == "&" and (text[i - 1:i] in (">", "<") or text[i + 1:i + 2] == ">"):
            cur.append(c)
        elif c in ";|&\n":
            end()
        else:
            cur.append(c)
        i += 1
    end()
    return out


KEYWORDS = {"if", "then", "else", "elif", "while", "until", "do", "{", "}", "!", "time", "local", "export", "readonly", "declare", "(", "fi", "done"}


def words_of(cmd):
    w = cmd.split()
    while w and (w[0] in KEYWORDS or w[0].startswith("(")):
        w = w[1:] if w[0] in KEYWORDS else ([w[0].lstrip("(")] + w[1:] if w[0].lstrip("(") else w[1:])
    # f() { cmd: what the function does.
    if w and re.fullmatch(NAME + r"\(\)", w[0]):
        return words_of(" ".join(w[1:]))
    return w


def logical_lines(text):
    """Lines without comments, continuations joined, and an open quote or
    $( carried to where it closes."""
    buf = ""
    for line in text.split("\n"):
        if not buf and re.match(r"\s*(#|$)", line):
            continue
        buf += line
        if buf.endswith("\\"):
            buf = buf[:-1]
            continue
        if buf.count("$(") > buf.count(")") and len(buf) < 4000:
            buf += " "
            continue
        yield buf
        buf = ""
    if buf:
        yield buf


def findings(script, env):
    text = script.read_text(encoding="utf-8")
    if script.suffix != ".sh":
        return [ln.strip() for ln in text.split("\n") if not re.match(r"\s*#", ln) and literal_hit(ln)]
    lines = list(logical_lines(text))
    held = {k for k, v in env.items() if literal_hit(v)}
    asks = {m[1] for ln in lines if (m := re.match(r"\s*(" + NAME + r")\(\)", ln)) and ".Mounts" in ln}

    def names_held(s):
        for m in re.finditer(r"\$(?:\{(" + NAME + r")((?:[^{}]|\{[^{}]*\})*)\}|(" + NAME + r"))", s):
            var = m[1] or m[3]
            # "${X}.sets" is another path than X.
            if (var in held or (m[2] and (literal_hit(m[2]) or names_held(m[2])))) and not re.match(r"[A-Za-z0-9._-]", s[m.end():m.end() + 1]):
                return True
        return False

    def holds(s):
        return literal_hit(re.sub(r"\$\{[^{}]*\}", "", s)) or names_held(s)

    assign = re.compile(r"(?:(?:local|export|readonly|declare(?: -\w+)*)\s+)?(" + NAME + r")\+?=(.*)", re.S)
    for _ in range(10):
        before = len(held)
        for ln in lines:
            for m in re.finditer(r"(?:^|[;&|{(\s])(" + NAME + r")\+?=(\"(?:[^\"\\]|\\.)*\"|\S+)", ln):
                value = m[2]
                direct = re.sub(r"\$\(.*\)", "", value)
                asked = re.search(r"\$\((" + NAME + r")", value)
                if holds(direct) or ".Mounts" in value or (asked and asked[1] in asks) or (re.search(r"\$\(cd .*pwd", value) and holds(value)):
                    held.add(m[1])
        if len(held) == before:
            break

    out = []
    for ln in lines:
        cmds = split(ln)
        for n, cmd in enumerate(cmds):
            if not holds(cmd):
                continue
            into = [t for t in re.findall(r"(?<![<&])[<>]{1,2}\|?\s*(\"[^\"]*\"|[^\s<>&]+)", re.sub(r"<<<", "", cmd)) if holds(t)]
            w = words_of(cmd)
            if not into:
                if not w or (assign.match(" ".join(w)) and not holds(re.sub(r"^(?:" + NAME + r"\+?=(?:\"[^\"]*\"|\S*)\s*)+", "", " ".join(w)))):
                    continue
                if w[0] in HARMLESS:
                    continue
                if w[0] == "cd" and n + 1 < len(cmds) and cmds[n + 1].split() == ["pwd", "-P"]:
                    continue
            out.append(" ".join(cmd.split()))
    return out


def unit_scripts():
    by_name = {}
    for p in sorted((root / "scripts").rglob("*")):
        if p.suffix in (".sh", ".py") and p.is_file():
            by_name.setdefault(p.name, []).append(p)
    seen = 0
    for d in ("deploy/systemd", "systemd"):
        for unit in sorted((root / d).rglob("*.service")):
            text = unit.read_text(encoding="utf-8")
            user = re.findall(r"(?m)^User=(.*)$", text)
            if "user" in unit.relative_to(root / d).parts[:-1]:
                continue
            execs = re.findall(r"(?m)^Exec\w+=(.*)$", text)
            if (user and user[-1].strip() not in ("", "root", "0")) or re.search(r"(?mi)^DynamicUser=(yes|true|1|on)", text):
                # systemd runs a line with + or ! before the path as root all the same.
                execs = [ln for ln in execs if re.match(r"\s*[@:-]*[+!]", ln)]
            env = dict(re.findall(r"(?m)^Environment=\"?(" + NAME + r")=([^\"\n]*)", text))
            for name in sorted({m.rsplit("/", 1)[-1] for ln in execs for m in re.findall(r"[^\s\"'=]+\.(?:sh|py)\b", ln)}):
                if name not in by_name:
                    problems.append(f"{unit.relative_to(root)} runs {name} as root, and no script under scripts/ has that name")
                    continue
                seen += 1
                todo, done = list(by_name[name]), set()
                while todo:
                    s = todo.pop()
                    if s in done:
                        continue
                    done.add(s)
                    yield unit, s, env
                    for other in re.findall(r"/([A-Za-z0-9_.-]+\.sh)\b", s.read_text(encoding="utf-8")):
                        if (s.parent / other).is_file():
                            todo.append(s.parent / other)
    if not seen:
        die("no unit runs a script as root; refusing to pass vacuously")


found, checked = {}, set()
for unit, script, env in unit_scripts():
    checked.add(script)
    for cmd in findings(script, env):
        found.setdefault((str(script.relative_to(root)), cmd), str(unit.relative_to(root)))

allowed = {}
if not EXCEPTIONS.is_file():
    die(f"{EXCEPTIONS.relative_to(root)} is missing: it is the list, so its absence is a failure")
for i, line in enumerate(EXCEPTIONS.read_text(encoding="utf-8").split("\n"), 1):
    if not line.strip() or line.startswith("#"):
        continue
    f = line.split("\t")
    if len(f) != 3 or not f[2].strip():
        problems.append(f"{EXCEPTIONS.name}:{i}: want script<TAB>command<TAB>reason")
        continue
    key = (f[0], f[1])
    if hashlib.sha256("\t".join(key).encode()).hexdigest()[:12] not in FROZEN:
        problems.append(f"{EXCEPTIONS.name}:{i}: a new exception; the list only shrinks. Go through store-set.py")
    elif key not in found:
        problems.append(f"{EXCEPTIONS.name}:{i}: matches nothing any more; take the row out")
    allowed[key] = f[2]

for (script, cmd), unit in sorted(found.items()):
    if (script, cmd) not in allowed:
        problems.append(f"{script}: {cmd}\n        run as root by {unit}, in a directory a container can write: use store-set.py")

if problems:
    print("check-root-in-container-dirs: FAIL")
    for p in problems:
        print(f"  {p}")
    sys.exit(1)
print(f"check-root-in-container-dirs: OK, {len(checked)} scripts run as root by units, {len(MOUNTS) - 1} writable binds, {len(allowed)} exceptions")
PY
