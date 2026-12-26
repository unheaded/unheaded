#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# check-test-scripts-run.sh: no test script that nobody runs (GATING).
#
# Every test-*.sh in the tree is reached from a workflow in .github/workflows/
# that starts by itself, or stands in docs/policy/test-scripts-by-hand.tsv
# with the reason it runs by hand. On 2026-12-26 thirteen did neither.
#
#   scripts/check-test-scripts-run.sh           # the verdict
#   scripts/check-test-scripts-run.sh --list    # each script and what runs it
#
# Reached means called, followed from the workflows' run steps:
#   - a script in command position, also behind bash, sh, source, env, sudo,
#     exec, command, time, timeout, nice and nohup, inside $( ), and in the
#     string of bash -c. A name in a comment, a string, a here-document or an
#     argument of another command (echo, chmod, shellcheck, bash -n) is no call;
#   - then the same inside every script so called, and inside the recipe and
#     the prerequisites of every Makefile target that make is called for;
#   - and each REGISTRY row of scripts/check-gates-can-fail.sh, which runs the
#     row's script; with --quick its fast rows, with --only or --list none.
# A run whose failure nobody sees is no run: a step or job with
# continue-on-error or if: false, a command followed by || true, a workflow
# that only starts by hand.
#
# Not followed: a script whose name is put together at run time (a loop over
# test-${t}.sh), one started by a function that is handed a command, by xargs
# or find, or from Python or Go. Such a script reads as not run, which is red:
# call it by its name. Read as a call although it may never happen: one inside
# a function or a branch that is not taken.
#
# The list is red too when a script in it is gone, is run after all, or has no
# "by hand, because ..." reason. scripts/ci-local.sh is not a workflow: what
# only it runs belongs in the list.
#
# TEST_SCRIPTS_ROOT points it at another tree (scripts/test-check-test-scripts-run.sh).
# Exit 0 pass, 1 a script or a list row is wrong (each named), 2 it cannot
# judge (no git tree, no test script, no workflow, no PyYAML): never a pass.
set -euo pipefail

case "${1:-}" in
'' | --list) ;;
*) echo "usage: $0 [--list]" >&2; exit 2 ;;
esac

ROOT="${TEST_SCRIPTS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
cd "$ROOT"

python3 -I - "${1:-}" <<'PY'
import glob, os, re, subprocess, sys

def cannot(msg):
    print(f"[FAIL] {msg}; this gate does not pass by skipping", file=sys.stderr)
    sys.exit(2)

try:
    import yaml
except ImportError:
    cannot("PyYAML not found")

BY_HAND = "docs/policy/test-scripts-by-hand.tsv"
META_GATE = "scripts/check-gates-can-fail.sh"

# --------------------------------------------------------------------------
# Shell: the simple commands of a text, each a list of words and whether its
# failure is thrown away. Quotes are taken off; an expansion stays in the word
# as VAR, so that "$ROOT/scripts/x.sh" is VAR/scripts/x.sh.
# --------------------------------------------------------------------------
VAR = "\0"

class Shell:
    def __init__(self, text):
        self.s, self.i, self.commands = text, 0, []
        self.heredocs = []
        self.parse(None)

    def parse(self, end):
        """Read commands until `end` (')' or '`') or the end of the text."""
        s, words, word, depth = self.s, [], None, 0

        def finish(sep=""):
            nonlocal words, word
            if word is not None:
                words.append(word)
            if words:
                lost = sep == "||" and re.match(r"\s*(true|:)(?![\w./-])", s[self.i:]) is not None
                self.commands.append((words, lost))
            words, word = [], None

        while self.i < len(s):
            c = s[self.i]
            if c == end and depth == 0:
                self.i += 1
                finish()
                return
            if c == "\\":
                if s[self.i + 1:self.i + 2] != "\n":
                    word = (word or "") + s[self.i + 1:self.i + 2]
                self.i += 2
            elif c == "'":
                stop = s.find("'", self.i + 1)
                stop = len(s) if stop < 0 else stop
                word = (word or "") + s[self.i + 1:stop]
                self.i = stop + 1
            elif c == '"':
                self.i += 1
                word = (word or "") + self.double_quoted()
            elif c in "$`":
                word = (word or "") + self.expansion()
            elif c == "#" and word is None:
                stop = s.find("\n", self.i)
                self.i = len(s) if stop < 0 else stop
            elif s.startswith("<<<", self.i):
                word = self.word_ends(words, word)
                self.i += 3
            elif s.startswith("<<", self.i):
                word = self.word_ends(words, word)
                self.heredoc()
            elif s.startswith(("<(", ">("), self.i):
                self.i += 2
                self.parse(")")
                word = (word or "") + VAR
            elif s.startswith(("&>", ">&", "<&", ">|"), self.i):
                word = self.word_ends(words, word)
                self.i += 2
            elif c in "<>":
                word = self.word_ends(words, word)
                self.i += 1
            elif c in ";&|\n":
                sep = s[self.i:self.i + 2] if s[self.i:self.i + 2] in ("||", "&&", ";;") else c
                self.i += len(sep)
                finish(sep)
                if c == "\n":
                    self.skip_heredocs()
            elif c == "(":
                finish()
                depth += 1
                self.i += 1
            elif c == ")":
                self.i += 1
                if depth:
                    depth -= 1
                    finish()
                else:               # the pattern of a case branch, not a command
                    words, word = [], None
            elif c.isspace():
                word = self.word_ends(words, word)
                self.i += 1
            else:
                word = (word or "") + c
                self.i += 1
        finish()

    @staticmethod
    def word_ends(words, word):
        if word is not None:
            words.append(word)

    def double_quoted(self):
        s, out = self.s, ""
        while self.i < len(s) and s[self.i] != '"':
            if s[self.i] == "\\":
                out += "" if s[self.i + 1:self.i + 2] == "\n" else s[self.i + 1:self.i + 2]
                self.i += 2
            elif s[self.i] in "$`":
                out += self.expansion()
            else:
                out += s[self.i]
                self.i += 1
        self.i += 1
        return out

    def expansion(self):
        s = self.s
        if s[self.i] == "`":
            self.i += 1
            self.parse("`")
            return VAR
        if s.startswith("$((", self.i):
            stop = s.find("))", self.i)
            self.i = len(s) if stop < 0 else stop + 2
            return VAR
        if s.startswith("$(", self.i):
            self.i += 2
            self.parse(")")
            return VAR
        if s.startswith("${", self.i):
            depth, self.i = 1, self.i + 2
            while self.i < len(s) and depth:
                if s[self.i] == "\\":
                    self.i += 1
                elif s[self.i] == "{":
                    depth += 1
                elif s[self.i] == "}":
                    depth -= 1
                self.i += 1
            return VAR
        if s.startswith("$'", self.i):
            self.i += 1
            return ""
        m = re.compile(r"\$(\w+|[@*#?$!-])").match(s, self.i)
        self.i = m.end() if m else self.i + 1
        return VAR if m else "$"

    def heredoc(self):
        m = re.compile(r"<<(-?)[ \t]*(?:'([^'\n]*)'|\"([^\"\n]*)\"|\\?([\w.-]+))").match(self.s, self.i)
        if not m:
            self.i += 2
            return
        self.heredocs.append((bool(m[1]), next(g for g in m.groups()[1:] if g is not None)))
        self.i = m.end()

    def skip_heredocs(self):
        for dash, stop in self.heredocs:
            while self.i < len(self.s):
                eol = self.s.find("\n", self.i)
                eol = len(self.s) if eol < 0 else eol
                line = self.s[self.i:eol]
                self.i = eol + 1
                if (line.lstrip("\t") if dash else line) == stop:
                    break
        self.heredocs = []

RESERVED = {"if", "then", "elif", "else", "while", "until", "do", "!", "{", "time"}
ASSIGNMENT = re.compile(r"[A-Za-z_]\w*(\[[^]]*\])?\+?=")
SHELLS = {"bash", "sh", "dash"}
# Commands that run the command after them, and their options that take a value.
WRAPPERS = {
    "env": {"-u", "--unset", "-C", "--chdir"}, "sudo": {"-u", "-g", "--user", "--group"},
    "exec": {"-a"}, "command": set(), "nice": {"-n"}, "nohup": set(),
    "timeout": {"-k", "-s", "--kill-after", "--signal"},
}

def calls(text):
    """(program, arguments) of every command in a shell text whose failure
    counts; a wrapped command under its own name."""
    for words, lost in Shell(text).commands:
        if not lost:
            yield from called(list(words))

def called(w):
    while w:
        if w[0] in RESERVED or ASSIGNMENT.match(w[0]):
            w = w[1:]
        elif os.path.basename(w[0]) in WRAPPERS:
            name = os.path.basename(w[0])
            takes_value, w = WRAPPERS[name], w[1:]
            if name == "command" and w and w[0] in ("-v", "-V"):
                return
            while w and w[0].startswith("-"):
                w = w[2:] if w[0] in takes_value else w[1:]
            if name == "timeout":
                w = w[1:]
        elif os.path.basename(w[0]) in SHELLS:
            w = w[1:]
            while w and w[0].startswith("-"):
                if w[0].startswith("--"):
                    w = w[1:]
                elif "n" in w[0]:           # bash -n reads the script, no more
                    return
                elif "c" in w[0]:
                    if len(w) > 1:
                        yield from calls(w[1])
                    return
                else:
                    w = w[2:] if w[0].endswith("o") else w[1:]
        elif w[0] in ("source", "."):
            w = w[1:]
        else:
            yield w[0], w[1:]
            return

# --------------------------------------------------------------------------
# The tree.
# --------------------------------------------------------------------------
try:
    listed = subprocess.run(["git", "ls-files", "-z", "-co", "--exclude-standard"],
                            check=True, capture_output=True, text=True).stdout.split("\0")
except (OSError, subprocess.CalledProcessError):
    cannot("not a git tree")
FILES = {f for f in listed if f and os.path.isfile(f)}
TESTS = sorted(f for f in FILES if re.fullmatch(r"test-.*\.sh", os.path.basename(f)))
if not TESTS:
    cannot("no test-*.sh in the tree")

def read(path):
    with open(path, encoding="utf-8", errors="replace") as f:
        return f.read()

def script(word, *dirs):
    """The .sh file of the tree a command word names, or None. A leading
    expansion ($ROOT/, $(dirname "$0")/) stands for the tree's top or for the
    directory of the caller."""
    head, var, tail = word.rpartition(VAR)
    if var:
        if not tail.startswith("/") or head.strip(VAR + "/."):
            return None
        word = tail[1:]
    if not word.endswith(".sh") or word.startswith("/"):
        return None
    for d in dirs:
        p = os.path.normpath(os.path.join(d, word))
        if p in FILES:
            return p
    return None

# --------------------------------------------------------------------------
# From the workflows down.
# --------------------------------------------------------------------------
REACHED = {}        # script -> what runs it
SEEN = set()

def run(text, by, *dirs):
    for prog, args in calls(text):
        if os.path.basename(prog) in ("make", "gmake"):
            run_make(args, by, dirs[0])
            continue
        path = script(prog, *dirs)
        if path == META_GATE:
            run_registry(args, path)
        if path is None:
            continue
        REACHED.setdefault(path, by)
        if path not in SEEN:
            SEEN.add(path)
            run(read(path), path, "", os.path.dirname(path))

def run_registry(args, by):
    if "--only" in args or "--list" in args:
        return
    m = re.search(r'^REGISTRY="\n(.*?)^"$', read(META_GATE), re.S | re.M)
    if not m:
        cannot(f"{META_GATE} has no REGISTRY to read")
    for row in m[1].splitlines():
        f = row.split("|")
        if len(f) < 4 or f[1] == "SELF" or ("--quick" in args and f[2] == "slow"):
            continue
        for path in (f"scripts/{f[0]}.sh", f"{f[0]}.sh"):
            if path in FILES:
                run(path, f"{by}, its registry", "")
                break

def makefile(d):
    """target -> (prerequisites, recipe) of the Makefile in directory d."""
    path = next((p for n in ("GNUmakefile", "makefile", "Makefile")
                 if (p := os.path.normpath(os.path.join(d, n))) in FILES), None)
    if path is None:
        return None, {}
    targets, current = {}, []
    for line in re.sub(r"\\\n(?!\t)", " ", read(path)).split("\n"):
        if line.startswith("\t"):
            for t in current:
                targets[t][1].append(line[1:])
            continue
        m = re.match(r"([^\s#:=][^#:=]*?)\s*::?(?!=)([^#]*)", line)
        if m:
            current = m[1].split()
            for t in current:
                targets.setdefault(t, ([], []))[0].extend(m[2].partition(";")[0].split())
        elif line.strip() and not line.startswith("#"):
            current = []
    return path, targets

def recipe_text(lines):
    """A recipe as shell: @ and + off, $$ and $(VAR) as the shell would see
    them, and a line whose failure make ignores (-) left out."""
    out, going_on, ignored = [], False, False
    for line in lines:
        if not going_on:
            flags = re.match(r"[\s@+-]*", line)[0]
            ignored, line = "-" in flags, line[len(flags):]
        going_on = line.endswith("\\")
        if not ignored:
            line = re.sub(r"\$[({]MAKE[)}]", "make", line)
            line = re.sub(r"\$\((\w+)\)", r"${\1}", line).replace("$$", "$")
            out.append(line)
    return "\n".join(out)

def run_make(args, by, d):
    goals, i = [], 0
    while i < len(args):
        a = args[i]
        if a in ("-n", "--dry-run", "--just-print", "-i", "--ignore-errors"):
            return
        if a in ("-C", "--directory", "-f", "--file", "-I"):
            if a in ("-f", "--file") or i + 1 == len(args):
                return              # another makefile: not followed
            if a != "-I":
                d = os.path.join(d, args[i + 1])
            i += 1
        elif not a.startswith("-") and "=" not in a and VAR not in a:
            goals.append(a)
        i += 1
    path, targets = makefile(d)
    if path is None:
        return
    goals = goals or [t for t in targets if not t.startswith(".")][:1]
    while goals:
        t = goals.pop()
        if t not in targets or (path, t) in SEEN:
            continue
        SEEN.add((path, t))
        goals.extend(targets[t][0])
        run(recipe_text(targets[t][1]), f"{path} {t}", d)

def off(node):
    """A job or step that does not run, or whose failure is not one."""
    cond = str(node.get("if", "true")).replace("${{", "").replace("}}", "").strip().lower()
    return cond == "false" or node.get("continue-on-error", False) is not False

started = 0
for path in sorted(glob.glob(".github/workflows/*.yml") + glob.glob(".github/workflows/*.yaml")):
    try:
        w = yaml.safe_load(read(path)) or {}
    except yaml.YAMLError as e:
        cannot(f"{path} does not parse: {e}")
    on = w.get("on", w.get(True)) or {}
    on = {on} if isinstance(on, str) else set(on)
    if not on - {"workflow_dispatch", "workflow_call"}:
        continue
    started += 1
    for name, job in (w.get("jobs") or {}).items():
        if off(job):
            continue
        default = ((job.get("defaults") or w.get("defaults") or {}).get("run") or {}).get("working-directory", "")
        for step in job.get("steps") or []:
            if "run" in step and not off(step):
                text = re.sub(r"\$\{\{.*?\}\}", "$GITHUB_EXPRESSION", str(step["run"]))
                run(text, f"{path} {name}", str(step.get("working-directory") or default))
if not started:
    cannot("no workflow that starts by itself in .github/workflows/")

# --------------------------------------------------------------------------
# The verdict.
# --------------------------------------------------------------------------
problems, by_hand = [], {}
if os.path.isfile(BY_HAND):
    for n, line in enumerate(read(BY_HAND).splitlines(), 1):
        if not line.strip() or line.startswith("#"):
            continue
        path, tab, why = line.partition("\t")
        if not tab or not re.match(r"by hand, because \S+ \S+", why):
            problems.append(f"{BY_HAND}:{n}: want `path<TAB>by hand, because <reason>`: {line}")
        if path in by_hand:
            problems.append(f"{BY_HAND}:{n}: {path} is listed twice")
        by_hand[path] = why
        if path not in TESTS:
            problems.append(f"{BY_HAND}:{n}: {path} is no test-*.sh in the tree; take the row out")
        elif path in REACHED:
            problems.append(f"{BY_HAND}:{n}: {path} is run by {REACHED[path]}; take the row out")
for path in TESTS:
    if path not in REACHED and path not in by_hand:
        problems.append(f"{path}: no workflow runs it; call it from one, or give it a row in {BY_HAND}")

if sys.argv[1] == "--list":
    for path in TESTS:
        print(f"{path}\t{REACHED.get(path) or by_hand.get(path) or 'NOT RUN'}")
for p in problems:
    print(f"[FAIL] {p}")
if problems:
    sys.exit(1)
print(f"[PASS] {len(TESTS)} test scripts: {len(TESTS) - len(by_hand)} run by CI, {len(by_hand)} by hand with a reason")
PY
