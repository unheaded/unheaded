#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
"""
run-runbook.py — Execute an Unheaded operational runbook (YAML format)

Reads a runbook YAML file and executes steps sequentially with:
- Precondition checks
- Environment variable injection
- Command execution with timeouts
- Verification gates after each step
- Rollback on failure
- Dry-run mode for validation
- Steps with `host:` run only on that host (exit 2 elsewhere)
- Exit 3 when the step that failed exited 2: it could not see, and found nothing
  either way. Any other failure is 1
- A runbook with nothing to run, or with an entry it would have to pass over
  (an unknown action, a check or command left empty), is refused before
  anything runs: exit 1
- --require-approved (or RUNBOOK_REQUIRE_APPROVED=1): a live run only of a
  runbook its author approved (off unless asked for)

Usage:
  python3 scripts/run-runbook.py runbooks/observe/service-health-sweep.yaml
  python3 scripts/run-runbook.py --dry-run runbooks/security/ssh-hardening.yaml
  python3 scripts/run-runbook.py --step 3 runbooks/doom/doom-ring-setup.yaml
"""

import argparse
import datetime
import ipaddress
import json
import os
import re
import signal
import socket
import ssl
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

import yaml

# A check exits 1 when it found something and 2 when it could not look. The
# second is worth another try and must not be taken for the first.
EXIT_BLIND = 3

# scripts/svc_token.py (Wotan service tokens); import it from this file's
# directory even when run as `python3 -P` or from elsewhere.
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svc_token

# Short hostname, compared against a step's `host:` (west, east).
LOCAL_HOST = socket.gethostname().split(".")[0].lower()


def load_runbook(path):
    with open(path) as f:
        return yaml.safe_load(f)


# --require-approved: the approval rule of ADR-024 "Authorship and approval",
# as the Champion applies it to a live run (pkg/champion/runbookapproval.go,
# RunbookApproval, the rule's home; this is its copy for a run by hand, and
# pkg/champion/testdata/runbook-approval-states.json holds both to the same
# rows). Approved means: UTF-8 with LF or CRLF line ends and no directive, one
# YAML document, one metadata mapping whose keys are plain strings, and in
# it, each written once and as a string,
#
#   status: approved
#   approved_by: <a name>
#   approved_at: "YYYY-MM-DD"   (not after today, UTC)
#
# The file is read as YAML nodes, so what counts is what is written: a value
# that arrives through an alias, a merge key, a second document, a duplicated
# key (yaml.safe_load keeps the last one) or another type is not an approval,
# nor is one in a file where any other mapping writes a key twice.
# A value is judged by its text before its type, so the answer does not
# depend on YAML 1.1 (here) or 1.2 (the Champion) resolving the scalar.
REQUIRE_APPROVED_ENV = "RUNBOOK_REQUIRE_APPROVED"
APPROVAL_NEEDS = "a live run needs metadata.status approved, approved_by and approved_at: ADR-024"
MAX_RUNBOOK_NESTING = 64  # champion.MaxRunbookNesting
MAX_APPROVER_BYTES = 64
_LETTERS = "A-Za-z\u00c0-\u1fff\u3040-\ud7ff"  # any script; no invisible, spacing or direction characters
_APPROVER = re.compile(f"[{_LETTERS}][{_LETTERS}0-9._@-]*( [{_LETTERS}0-9._@-]+)*")
_NOT_APPROVERS = {"y", "n", "yes", "no", "on", "off", "true", "false", "null"}
_ISO_DATE = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}")
_YAML_STR = "tag:yaml.org,2002:str"
_YAML_MAP = "tag:yaml.org,2002:map"


class _AliasNode(yaml.Node):
    """An alias, kept as itself instead of the node it names."""
    id = "alias"


class _ApprovalLoader(yaml.SafeLoader):
    """Composes nodes the way yaml.v3 hands them to the Champion: an alias
    stays an alias (one that names nothing fails in yaml.safe_load), a scalar under the
    non-specific tag `!` is a string when quoted, and nesting is capped."""

    _depth = 0

    def compose_node(self, parent, index):
        if self._depth > MAX_RUNBOOK_NESTING:
            raise yaml.YAMLError(f"nests deeper than {MAX_RUNBOOK_NESTING} levels")
        if self.check_event(yaml.AliasEvent):
            event = self.get_event()
            return _AliasNode("!alias", event.anchor, event.start_mark, event.end_mark)
        # Quoted only: a plain scalar under `!` keeps its resolved type.
        bang = self.check_event(yaml.ScalarEvent) and self.peek_event().tag == "!" and self.peek_event().style
        self._depth += 1
        try:
            node = super().compose_node(parent, index)
        finally:
            self._depth -= 1
        if bang:
            node.tag = _YAML_STR
        return node


def _bytes_state(raw):
    """Why raw is not text a person, a diff and a YAML parser read alike, or ""."""
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        return "the file is not UTF-8"
    if text.startswith("\ufeff"):
        return "the file starts with a byte-order mark"
    if any(c in text for c in "\x85\u2028\u2029") or re.search(r"\r(?!\n)", text):
        return "the file holds a line break other than LF or CRLF"
    if text.startswith("%") or "\n%" in text:
        return "the file holds a YAML directive"
    return ""


def _plain_mapping(node):
    return isinstance(node, yaml.MappingNode) and node.tag == _YAML_MAP


def _plain_keys(mapping):
    return all(isinstance(k, yaml.ScalarNode) and k.tag == _YAML_STR for k, _ in mapping.value)


def _mapping_value(mapping, key):
    """The value written under key, and how many times the key is written."""
    value, n = None, 0
    for k, v in mapping.value:
        if isinstance(k, yaml.ScalarNode) and k.value == key:
            if n == 0:
                value = v
            n += 1
    return value, n


def _meta_scalar(meta, key):
    """(text, is_string, problem) for one metadata key that must be a scalar."""
    v, n = _mapping_value(meta, key)
    if n == 0:
        return None, False, f"metadata.{key} is missing"
    if n > 1:
        return None, False, f"metadata.{key} is given twice"
    if not isinstance(v, yaml.ScalarNode):
        return None, False, f"metadata.{key} is not a string"
    return v.value, v.tag == _YAML_STR, ""


def _invalid_yaml(e):
    return "the file is not valid YAML (" + " ".join(f"{type(e).__name__}: {e}".split())[:160] + ")"


def _keys_state(node):
    """Why some mapping in node, at any depth, does not say one thing per key,
    or "": a key written twice (yaml.safe_load keeps the last) or an alias."""
    if isinstance(node, yaml.MappingNode):
        seen = set()
        for k, _ in node.value:
            if isinstance(k, _AliasNode):
                return "the file writes a key through an alias"
            if isinstance(k, yaml.ScalarNode):
                if k.value in seen:
                    return f"the key {json.dumps(k.value)} is given twice in one mapping"
                seen.add(k.value)
        children = [n for pair in node.value for n in pair]
    elif isinstance(node, yaml.SequenceNode):
        children = node.value
    else:
        return ""
    for child in children:
        state = _keys_state(child)
        if state:
            return state
    return ""


def approval_state(raw, today):
    """"" when raw (a runbook's bytes) is approved on the UTC day today, else what is wrong."""
    state = _bytes_state(raw)
    if state:
        return state
    try:
        loader = _ApprovalLoader(raw.decode("utf-8"))
        try:
            loader.get_event()  # stream start
            if loader.check_event(yaml.StreamEndEvent):
                return "the file is empty"
            doc = loader.compose_document()
            if not loader.check_event(yaml.StreamEndEvent):
                return "the file holds more than one YAML document"
        finally:
            loader.dispose()
    except yaml.YAMLError as e:
        if "nests deeper" in str(e):
            return f"the file nests deeper than {MAX_RUNBOOK_NESTING} levels"
        return _invalid_yaml(e)
    except (RecursionError, ValueError) as e:
        return _invalid_yaml(e)
    if not _plain_mapping(doc):
        return "the document is not a mapping"
    if not _plain_keys(doc):
        return "the document holds a key that is not a plain string"
    meta, n = _mapping_value(doc, "metadata")
    if n == 0:
        return "metadata is missing"
    if n > 1:
        return "metadata is given twice"
    if not _plain_mapping(meta):
        return "metadata is not a mapping"
    if not _plain_keys(meta):
        return "metadata holds a key that is not a plain string"
    status, is_string, problem = _meta_scalar(meta, "status")
    if problem:
        return problem
    if status != "approved":
        return "metadata.status is " + json.dumps(status)
    if not is_string:
        return "metadata.status is not a string"
    by, is_string, problem = _meta_scalar(meta, "approved_by")
    if problem:
        return "metadata.status is approved but " + problem
    if not by.strip(" \t\r\n"):
        return "metadata.status is approved but metadata.approved_by is empty"
    if len(by.encode("utf-8")) > MAX_APPROVER_BYTES or not _APPROVER.fullmatch(by) or by.lower() in _NOT_APPROVERS:
        return f"metadata.status is approved but metadata.approved_by {json.dumps(by)} is not a name"
    if not is_string:
        return "metadata.status is approved but metadata.approved_by is not a string"
    at, is_string, problem = _meta_scalar(meta, "approved_at")
    if problem:
        return "metadata.status is approved but " + problem.replace(
            "is not a string", "is not a quoted ISO date (YYYY-MM-DD)")
    try:
        if not _ISO_DATE.fullmatch(at):
            raise ValueError(at)
        day = datetime.date(int(at[0:4]), int(at[5:7]), int(at[8:10]))
    except ValueError:
        return f"metadata.status is approved but metadata.approved_at {json.dumps(at)} is not an ISO date (YYYY-MM-DD)"
    if not is_string:
        return "metadata.status is approved but metadata.approved_at is not a quoted ISO date (YYYY-MM-DD)"
    if day > today:
        return (f"metadata.status is approved but metadata.approved_at {at} is in the future "
                f"(today is {today.isoformat()}, UTC)")
    return _keys_state(doc)


def _shape_state(runbook):
    """Why a section is not what runbook/v1 says, or "": a list of mappings
    whose name and commands are scalars (rollback: also {steps: [...]}), as the
    Champion's strict reader asks (pkg/champion, scanRunbook); and env a
    mapping, parameters a list, which only this program reads."""
    rollback = runbook.get("rollback")
    if isinstance(rollback, dict):
        rollback = rollback.get("steps")
    for name, entries in (("preconditions", runbook.get("preconditions")), ("steps", runbook.get("steps")),
                          ("rollback", rollback), ("verification", runbook.get("verification"))):
        if entries is None:
            continue
        if not isinstance(entries, list) or not all(isinstance(e, dict) for e in entries):
            return f"it does not read as runbook/v1: {name} is not a list of mappings"
        for e in entries:
            for key in ("name", "action", "command", "verify", "check"):
                if isinstance(e.get(key), (list, dict)):
                    return f"it does not read as runbook/v1: {key} in {name} is not a string"
    if not isinstance(runbook.get("env", {}), dict):
        return "it does not read as runbook/v1: env is not a mapping"
    if not isinstance(runbook.get("parameters") or [], list):
        return "it does not read as runbook/v1: parameters is not a list"
    return ""


def approved_runbook(raw, today):
    """(runbook, "") when raw is approved, else (None, the state found). It
    takes the bytes and never a path: what is judged is what is parsed, and
    what is parsed is what runs. The parsed runbook must say approved too,
    so the runner never executes a reading of the file the rule did not see."""
    state = approval_state(raw, today)
    if state:
        return None, state
    try:
        runbook = yaml.safe_load(raw.decode("utf-8"))
    except (yaml.YAMLError, RecursionError, ValueError, TypeError) as e:
        return None, _invalid_yaml(e)
    meta = runbook.get("metadata") if isinstance(runbook, dict) else None
    if not isinstance(meta, dict) or meta.get("status") != "approved":
        return None, "the runner does not read metadata.status as approved"
    state = _shape_state(runbook)
    return (None, state) if state else (runbook, "")


def require_approved_from_env(env=None):
    """RUNBOOK_REQUIRE_APPROVED: 1/true/yes/on turns the rule on, unset, empty
    or 0/false/no/off leaves it off. Anything else is an error (None): a
    mistyped value must not read as off."""
    v = (os.environ if env is None else env).get(REQUIRE_APPROVED_ENV, "").strip().lower()
    if v in ("1", "true", "yes", "on"):
        return True
    if v in ("", "0", "false", "no", "off"):
        return False
    return None


def expand_env(s, env):
    """Expand ${VAR} and ~ in a string."""
    if not isinstance(s, str):
        return s
    result = os.path.expanduser(s)
    for k, v in env.items():
        result = result.replace(f"${{{k}}}", str(v))
    return result


def _descendants(pid):
    """Every living descendant of pid, from /proc (none where there is no /proc)."""
    children = {}
    for entry in os.listdir("/proc") if os.path.isdir("/proc") else []:
        if not entry.isdigit():
            continue
        try:
            with open(f"/proc/{entry}/stat", encoding="utf-8", errors="replace") as f:
                ppid = int(f.read().rpartition(")")[2].split()[1])
        except (OSError, ValueError, IndexError):
            continue  # gone meanwhile
        children.setdefault(ppid, []).append(int(entry))
    found, todo = [], [pid]
    while todo:
        kids = children.get(todo.pop(), [])
        found += kids
        todo += kids
    return found


def _kill_tree(proc):
    """Kill proc and everything it started; returns the pids it may not kill
    (a sudo child is root's). Killing bash alone left its command running, and
    the rollback then ran beside it. A process group would do it too, but takes
    the terminal from a step that asks for a password."""
    seen, refused = set(), []
    while True:  # stopped first, so none of them forks while we look
        new = [p for p in [proc.pid, *_descendants(proc.pid)] if p not in seen]
        if not new:
            break
        for p in new:
            seen.add(p)
            try:
                os.kill(p, signal.SIGSTOP)
            except ProcessLookupError:
                pass
            except PermissionError:
                refused.append(p)
    for p in seen:
        try:
            os.kill(p, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            pass
    return refused


def run_command(cmd, timeout=120, env=None, dry_run=False):
    """Run a shell command and return (exit_code, stdout, stderr)."""
    cmd = expand_env(cmd, env or {})
    if dry_run:
        print(f"    [DRY RUN] {cmd[:200]}")
        return 0, "(dry run)", ""

    try:
        # bandit B602 (shell=True) — accepted, by design.
        #
        # A runbook step IS a shell command line: runbooks/ use pipes,
        # redirects, && chains and globs throughout. Rewriting them as argv
        # lists would mean reimplementing a shell.
        #
        # There is no injection boundary to cross here. Both `cmd` and the
        # `env` values interpolated into it come from the SAME runbook YAML
        # file (main() reads them from runbook["env"]); nothing is taken from
        # argv, stdin, the network or the environment. Executing a runbook is
        # exactly as privileged as running the shell script it encodes — the
        # trust boundary is the file, and it is a repo-controlled artifact.
        #
        # This stops holding if a runbook ever takes untrusted parameters
        # (e.g. a --set KEY=VALUE flag, or values fetched from a service). At
        # that point the interpolation into a shell string becomes a real
        # injection path and this must move to an argv list.
        #
        # bash, not /bin/sh: shell=True alone runs dash on Debian/Ubuntu, and
        # the runbooks are bash (`source`, `[[ ]]`, brace expansion, process
        # substitution). Under dash those are syntax errors, and `cmd &> f`
        # parses as `cmd &` then `> f`: backgrounded, output file truncated.
        # errors="replace": a byte that is not UTF-8 in the output failed the
        # step, and rolled back, after its command had succeeded.
        proc = subprocess.Popen(  # nosec B602 - see comment above
            cmd, shell=True, executable="/bin/bash", stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            encoding="utf-8", errors="replace", env={**os.environ, **(env or {})}
        )
        try:
            out, err = proc.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            refused = _kill_tree(proc)
            proc.wait()
            left = f"; STILL RUNNING, not ours to kill: pid {', '.join(map(str, refused))}" if refused else ""
            return 1, "", f"TIMEOUT after {timeout}s{left}"
        except BaseException:  # Ctrl-C, or a timeout that is no number
            _kill_tree(proc)
            proc.wait()
            raise
        return proc.returncode, out.strip(), err.strip()
    except Exception as e:
        return 1, "", str(e)


def find_unset_params(runbook, env):
    """Return {VAR: [step names]} for ${VAR} references nothing will supply.

    Several runbooks are parameterised — service-deploy wants ${SERVICE},
    network-diagnostics wants ${TARGET} — but the schema has no way to declare a
    required parameter, so an unset one expands to the empty string and the step
    runs malformed: `lxc delete ${CONTAINER} --force` becomes `lxc delete --force`,
    `go test ./cmd/${SERVICE}/...` becomes `./cmd//...`.

    Only the braced ${VAR} form is considered. Bare $VAR is skipped because awk
    programs embedded in these commands use $NF and $3, and those are not shell
    variables. ${VAR:-default} and ${VAR:?msg} are skipped: both already handle
    being unset.
    """
    unset = {}
    for section in ("preconditions", "steps", "rollback", "verification", "decommission"):
        for step in runbook.get(section) or []:
            if not isinstance(step, dict):
                continue
            for field in ("command", "verify", "check"):
                body = step.get(field)
                if not isinstance(body, str):
                    continue
                # Assigned earlier in this same snippet: PORT=$(...), for X in, read X
                local = set(re.findall(r"^\s*([A-Za-z_]\w*)=", body, re.MULTILINE))
                local |= set(re.findall(r"\bfor\s+([A-Za-z_]\w*)\s+in\b", body))
                local |= set(re.findall(r"\bread\s+(?:-r\s+)?([A-Za-z_]\w*)", body))
                for var in re.findall(r"\$\{([A-Za-z_]\w*)\}", body):
                    if var in env or var in os.environ or var in local:
                        continue
                    unset.setdefault(var, []).append(step.get("name", "?"))
    return unset


def passed_over(runbook):
    """What this program would pass over in silence and still call done: a
    section that is no list, a step whose action it does not know, a check
    with nothing to run. Returned as lines; asked before anything runs."""
    out = []
    steps = runbook.get("steps")
    if not isinstance(steps, list) or not steps:
        out.append("steps: no list of steps")
    rollback = runbook.get("rollback")
    if isinstance(rollback, dict):
        rollback = rollback.get("steps")
    for section, entries, fields in (("preconditions", runbook.get("preconditions"), ("check",)),
                                     ("steps", steps, ("command", "verify")),
                                     ("rollback", rollback, ("command",)),
                                     ("verification", runbook.get("verification"), ("command", "check"))):
        if not entries:
            continue
        if not isinstance(entries, list):
            out.append(f"{section}: not a list")
            continue
        for i, e in enumerate(entries):
            if not isinstance(e, dict):
                out.append(f"{section}[{i}]: not a mapping")
                continue
            action = e.get("action", "shell")
            if section != "preconditions" and action not in ("shell", "manual"):
                out.append(f"{section}[{i}]: action {action!r} is neither shell nor manual")
            elif section != "preconditions" and action == "manual":
                continue
            elif not any(isinstance(e.get(f), str) and e[f].strip() for f in fields):
                out.append(f"{section}[{i}]: nothing to run (no {' or '.join(fields)})")
    return out


def check_preconditions(runbook, env, dry_run):
    """Check all preconditions. Returns True if all pass."""
    preconditions = runbook.get("preconditions", [])
    if not preconditions:
        return True

    print("\n=== Precondition Checks ===")
    all_pass = True
    for pc in preconditions:
        check = expand_env(pc.get("check", ""), env)
        desc = pc.get("description", check)
        optional = pc.get("optional", False)

        if dry_run:
            print(f"  [DRY RUN] {desc}")
            continue

        code, _out, err = run_command(check, timeout=10, env=env)
        if code == 0:
            print(f"  [PASS] {desc}")
        elif optional:
            print(f"  [SKIP] {desc} (optional)")
        else:
            print(f"  [FAIL] {desc}")
            if err:
                print(f"         {err[:200]}")
            all_pass = False

    return all_pass


# Per-step progress on Wotan (S-CHAMPION-HARDENING Step 224): the Kanban
# board shows `step k/n` for a running runbook. Opt-in: only when
# RUNBOOK_PROGRESS_WOTAN names Wotan's HTTP address (host:port or a URL).
# Every request carries an EdDSA service token for Wotan (ADR-103 §6,
# scripts/svc_token.py) over https, or plain http to loopback only (never in
# clear to another host: token_in_clear), whose subject Wotan's AUTH_ALLOW_CALLERS and
# topics.auto_approve must list (configs/wotan.yaml). The runner presents
# the key it is given (progress_identity): under the Champion that is
# zhen-agentd's own key (its unit sets AUTH_KEY_FILE), run by hand the
# operator's CLI key. No key: one line on stderr and no token (a Wotan with
# AUTH_ENABLED=true refuses the join, and progress turns off). The join's
# display_name stays PROGRESS_PUBLISHER, a label only once auth is on (and
# the name auto_approve matched before Phase 7). A join that is not
# approved, an HTTP error or a timeout turns progress off for the rest of
# the run with one line on stderr. Progress never changes a run's outcome.
# Events carry the runbook ref, step number, total, step name and state:
# names from the committed runbook, never command output.
PROGRESS_TOPIC = "runbooks.progress"
PROGRESS_PUBLISHER = "runbook-runner"
PROGRESS_TIMEOUT = 2
RUNBOOK_REF_RE = re.compile(r"^[a-z0-9-]{1,64}/[a-z0-9-]{1,128}$")
CLI_IDENTITY = "unheaded-cli"


def progress_identity(env=None):
    """(identity, key file) the runner presents to Wotan.

    1. AUTH_KEY_FILE: that key, as RUNBOOK_PROGRESS_IDENTITY if set, else as
       the name the file is filed under (<name>.key, or compose's secret
       svc_key_<name>). zhen-agentd.service sets AUTH_KEY_FILE to its own
       key, so a Champion run reports as zhen-agentd.
    2. else RUNBOOK_PROGRESS_IDENTITY with /etc/unheaded/keys/<name>.key.
    3. else the operator's CLI identity, unheaded-cli, from the CLI's key:
       ~/.config/unheaded/cli.key, then /etc/unheaded/keys/unheaded-cli.key.
    """
    env = os.environ if env is None else env
    explicit = env.get("RUNBOOK_PROGRESS_IDENTITY", "").strip()
    key_file = env.get("AUTH_KEY_FILE", "").strip()
    if key_file:
        if explicit:
            return explicit, key_file
        name = os.path.basename(key_file)
        name = name.removesuffix(".key")
        name = name.removeprefix("svc_key_")
        return name, key_file
    if explicit:
        return explicit, os.path.join(svc_token.DEFAULT_KEY_DIR, explicit + ".key")
    candidates = [os.path.join(os.path.expanduser("~"), ".config", "unheaded", "cli.key"),
                  os.path.join(svc_token.DEFAULT_KEY_DIR, CLI_IDENTITY + ".key")]
    for c in candidates:
        if os.path.exists(c):
            return CLI_IDENTITY, c
    return CLI_IDENTITY, candidates[-1]


def load_progress_minter():
    """The runner's minter, or None (after one line on stderr)."""
    name, key_file = progress_identity()
    try:
        return svc_token.load(name, key_file)
    except FileNotFoundError:
        print(f"[progress] no service key at {key_file}: progress carries no token as {name!r}"
              f" (a Wotan with AUTH_ENABLED=true refuses it; ADR-103)", file=sys.stderr)
    except (OSError, svc_token.KeyFileError) as e:
        print(f"[progress] service key unusable ({e}): progress carries no token as {name!r}", file=sys.stderr)
    return None


def runbook_ref(path, meta):
    """category/name: RUNBOOK_REF (the Champion sets it: a live run gets a
    private copy whose path says nothing), else the path under the nearest
    runbooks/ directory, else metadata.name."""
    ref = os.environ.get("RUNBOOK_REF", "").strip()
    if ref:
        return ref
    parts = os.path.normpath(os.path.abspath(path)).split(os.sep)
    if "runbooks" in parts:
        i = len(parts) - 1 - parts[::-1].index("runbooks")
        rel = "/".join(parts[i + 1:])
        if rel.endswith(".yaml"):
            return rel[:-len(".yaml")]
    return str(meta.get("name", ""))


def token_in_clear(url):
    """True when a token sent to url would cross the network in clear: plain
    http to anything but loopback. A service token travels only over TLS, or
    in clear to loopback (S-IRON-GATE Phase 8; pkg/wotan-client withholds it
    the same way, pkg/tls.IsLoopbackHost)."""
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme == "https":
        return False
    host = (parsed.hostname or "").strip("[]")
    if host == "localhost":
        return False
    try:
        return not ipaddress.ip_address(host).is_loopback
    except ValueError:
        return True


class Progress:
    """Best-effort publisher of runbooks.progress events."""

    def __init__(self, ref, total, dry_run):
        self.ref, self.total, self.dry_run = ref, total, dry_run
        self.base = None
        self.subscriber = None
        self.minter = None
        addr = os.environ.get("RUNBOOK_PROGRESS_WOTAN", "").strip()
        if not addr:
            return
        if not RUNBOOK_REF_RE.match(ref or ""):
            self.off(f"runbook ref {ref!r} is not category/name")
            return
        if not addr.startswith(("http://", "https://")):
            addr = "http://" + addr
        self.base = addr.rstrip("/") + "/api/v1/topics/" + PROGRESS_TOPIC
        if token_in_clear(addr):
            print(f"[progress] no token over plain http to {addr}: use https:// (ADR-103; a Wotan with"
                  f" AUTH_ENABLED=true refuses the join)", file=sys.stderr)
        else:
            self.minter = load_progress_minter()

    def off(self, why):
        print(f"[progress] off: {why}", file=sys.stderr)
        self.base = None

    def post(self, suffix, body):
        headers = {"Content-Type": "application/json"}
        if self.minter is not None:
            try:
                headers["Authorization"] = self.minter.authorization(svc_token.WOTAN_AUDIENCE)
            except svc_token.KeyFileError as e:
                raise ValueError(f"service token: {e}") from None
        req = urllib.request.Request(self.base + suffix, data=json.dumps(body).encode(), method="POST",
                                     headers=headers)
        # The operator's own RUNBOOK_PROGRESS_WOTAN; http(s) only (prefixed above).
        with urllib.request.urlopen(req, timeout=PROGRESS_TIMEOUT, context=self.tls_context()) as resp:  # nosec B310
            return resp.status, json.loads(resp.read().decode() or "{}")

    def tls_context(self):
        """For an https:// Wotan (S-IRON-GATE Phase 8): TLS 1.3 only, the
        server checked against UNHEADED_TLS_CA_CERT (pkg/tls's CA variable)
        when set, else the system roots. OpenSSL 3.5+ offers the hybrid
        X25519MLKEM768 group by default."""
        if not self.base.startswith("https://"):
            return None
        ctx = ssl.create_default_context(cafile=os.environ.get("UNHEADED_TLS_CA_CERT") or None)
        ctx.minimum_version = ssl.TLSVersion.TLSv1_3
        # Wotan refuses a caller without a certificate (ADR-168 D8). Two paths,
        # both or neither, under pkg/tls's names.
        cert, key = (os.environ.get(k, "").strip() for k in ("UNHEADED_TLS_CLIENT_CERT", "UNHEADED_TLS_CLIENT_KEY_FILE"))
        if bool(cert) != bool(key):
            raise ValueError("UNHEADED_TLS_CLIENT_CERT and UNHEADED_TLS_CLIENT_KEY_FILE go together: only one is set")
        if cert:
            ctx.load_cert_chain(cert, key)
        return ctx

    def join(self):
        status, body = self.post("/subscribe", {"display_name": PROGRESS_PUBLISHER})
        sub = body.get("subscriber") or {}
        if status != 201 or sub.get("status") != "approved" or not sub.get("subscriber_id"):
            who = self.minter.name if self.minter is not None else PROGRESS_PUBLISHER
            raise ValueError(f"join {PROGRESS_TOPIC} as {who}: status {sub.get('status', status)!r}"
                             f" (is {who} on Wotan's topics.auto_approve?)")
        self.subscriber = sub["subscriber_id"]

    def emit(self, step, state, name=""):
        if self.base is None:
            return
        event = {"runbook": self.ref, "step": step, "total": self.total, "name": str(name)[:128],
                 "state": state, "dry_run": self.dry_run, "ts": int(time.time() * 1000)}
        try:
            if self.subscriber is None:
                self.join()
            self.post("/publish", {"subscriber_id": self.subscriber, "payload": json.dumps(event)})
        except Exception as e:  # an answer that is no HTTP, or JSON of another shape, included
            self.off(f"{type(e).__name__}: {e}"[:200])


def execute_steps(runbook, env, dry_run=False, start_step=0, progress=None):
    """Execute runbook steps sequentially. Returns (the failed step's name or
    None, the exit code for it)."""
    steps = runbook["steps"]  # a list with something in it: passed_over
    print(f"\n=== Executing {len(steps)} Steps ===\n")
    failed_step, exit_code = None, 1
    emit = progress.emit if progress is not None else (lambda *_a, **_k: None)

    for i, step in enumerate(steps):
        if i < start_step:
            continue

        name = step.get("name", f"step-{i+1}")
        action = step.get("action", "shell")
        command = step.get("command", "")
        verify = step.get("verify", "")
        timeout = step.get("timeout", 120)
        on_fail = step.get("on_fail", "")
        desc = step.get("description", "")

        print(f"  [{i+1}/{len(steps)}] {name}")
        if desc:
            print(f"           {desc}")
        emit(i + 1, "running", name)

        # `host:` names the machine a step belongs to (wireguard-overlay
        # alternates west and east). Nothing here can run a step elsewhere, and
        # running it on this machine instead would configure the wrong host,
        # so stop and say where it goes.
        host = expand_env(step.get("host", ""), env)
        if host and action != "manual" and host.lower() != LOCAL_HOST:
            print(f"    [WRONG HOST] this step runs on {host}; this is {LOCAL_HOST}.")
            print(f"           Continue there: run-runbook.py --step {i} <runbook>")
            if dry_run:
                emit(i + 1, "skipped", name)
                continue
            # Not a failure: nothing ran, so there is nothing to roll back.
            print(f"\n[STOPPED] before step {i+1} ({name}); no rollback, nothing failed.")
            emit(i + 1, "stopped", name)
            sys.exit(2)

        if action == "manual":
            # A step the operator performs by hand — it needs a value the runbook
            # cannot know (a local path, a container IP), or the automation for it
            # has not been written yet. Print it and move on. Its `verify` is not
            # run either: verification of a step that did not execute is also the
            # operator's job, and running it would fail the whole runbook here.
            print("    [MANUAL] perform this step yourself:")
            for line in (command or "(see description)").split("\n"):
                print(f"             {line}")
            if verify:
                print("    [MANUAL] then confirm:")
                for line in verify.split("\n"):
                    print(f"             {line}")
            emit(i + 1, "manual", name)
            continue

        if action == "shell" and command:
            code, out, err = run_command(command, timeout=timeout, env=env, dry_run=dry_run)

            if out and not dry_run:
                for line in out.split('\n')[:10]:
                    print(f"           {line}")

            if code != 0 and not dry_run:
                print(f"    [FAIL] exit code {code}")
                if err:
                    print(f"           {err[:300]}")
                if on_fail:
                    print(f"    [HINT] {on_fail[:300]}")
                failed_step = name
                exit_code = EXIT_BLIND if code == 2 else 1
                emit(i + 1, "failed", name)
                break

        # Verification
        if verify and not dry_run:
            vcode, _, verr = run_command(verify, timeout=30, env=env)
            if vcode == 0:
                print("    [VERIFIED]")
            else:
                print(f"    [VERIFY FAIL] {verr[:200]}")
                if on_fail:
                    print(f"    [HINT] {on_fail[:300]}")
                failed_step = name
                emit(i + 1, "failed", name)
                break
        emit(i + 1, "ok", name)

    return failed_step, exit_code


def run_verification(runbook, env, dry_run=False):
    """Run the `verification:` section after every step succeeded.

    Each entry is {name, description, command (or check), action, timeout};
    `action: manual` entries are printed for the operator, not run. Every
    check runs (one failure does not hide the others) and the summary line
    is `verification: n/m passed`. Returns the names of the failed checks;
    no section means nothing to do and an empty list.
    """
    entries = runbook.get("verification") or []
    if not isinstance(entries, list) or not entries:
        return []
    checks = [v for v in entries if isinstance(v, dict) and v.get("action", "shell") != "manual"]
    print(f"\n=== Verification ({len(checks)} check{'' if len(checks) == 1 else 's'}) ===")
    failed, passed, manual = [], 0, 0
    for i, v in enumerate(entries):
        if not isinstance(v, dict):
            continue
        name = v.get("name", f"verification-{i+1}")
        desc = v.get("description", "")
        text = v.get("command") or v.get("check") or ""
        if v.get("action", "shell") == "manual":
            manual += 1
            print(f"  [MANUAL] {name}: confirm yourself:")
            for line in (text or desc or "(see description)").split("\n"):
                print(f"             {line}")
            continue
        if dry_run:
            print(f"  [DRY RUN] {name}" + (f": {desc}" if desc else ""))
            run_command(text, env=env, dry_run=True)
            continue
        code, out, err = run_command(text, timeout=v.get("timeout", 120), env=env)
        for line in (out.split("\n")[:10] if out else []):
            print(f"           {line}")
        if code == 0:
            passed += 1
            print(f"  [PASS] {name}" + (f": {desc}" if desc else ""))
        else:
            failed.append(name)
            print(f"  [FAIL] {name}" + (f": {desc}" if desc else "") + f" (exit {code})")
            if err:
                print(f"         {err[:300]}")
            if v.get("expect"):
                print(f"         expected: {v['expect']}")
    tail = f", {manual} manual" if manual else ""
    if dry_run:
        print(f"verification: {len(checks)}/{len(checks)} (dry run){tail}")
    else:
        print(f"verification: {passed}/{len(checks)} passed{tail}")
    return failed


def rollback_applies(when, failed_step, completed):
    """Whether a rollback's `when` holds: || or OR between alternatives, every
    clause within one must hold. Only one step fails, so `a.failed || b.failed`
    read as a single AND could never fire. Text with no step clause applies."""
    if not re.search(r"step\.[\w-]+\.(?:failed|completed)", when):
        return True
    for alternative in re.split(r"\|\||\bOR\b", when):
        clauses = re.findall(r"step\.([\w-]+)\.(failed|completed)", alternative)
        if clauses and all(
            (s == failed_step) if state == "failed" else (s in completed)
            for s, state in clauses
        ):
            return True
    return False


def execute_rollback(runbook, env, failed_step, dry_run=False):
    """Execute rollback steps if available."""
    rollbacks = runbook.get("rollback", [])
    if isinstance(rollbacks, dict):
        # active-active-cutover nests them: rollback: {description, steps: [...]}
        rollbacks = rollbacks.get("steps") or []
    if not rollbacks:
        return

    # Steps that completed before the failure (steps run in order).
    names = [s.get("name", f"step-{i+1}") for i, s in enumerate(runbook.get("steps") or [])]
    completed = set(names[:names.index(failed_step)]) if failed_step in names else set()

    print(f"\n=== Rollback (triggered by: {failed_step}) ===")
    for rb in rollbacks:
        name = rb.get("name", "rollback")
        command = rb.get("command", "")

        # `when: "step.<name>.failed"` (optionally "step.<a>.completed AND
        # ...") was never read: every rollback ran on every failure, e.g.
        # restoring sshd_config because an unrelated later step failed.
        # Free-text conditions ("any step fails") still always apply.
        when = str(rb.get("when", ""))
        if not rollback_applies(when, failed_step, completed):
            print(f"  [ROLLBACK SKIPPED] {name} (when: {when})")
            continue

        host = expand_env(rb.get("host", ""), env)
        if host and host.lower() != LOCAL_HOST:
            # east-nat-internet's east rollback would delete this host's route.
            print(f"  [ROLLBACK ON {host.upper()}] {name}: run it there:")
            for line in (command or "").split("\n"):
                print(f"             {line}")
            continue

        print(f"  [ROLLBACK] {name}")
        if rb.get("action") == "manual":
            # Placeholders such as <previous_version>: the operator's job.
            for line in (command or "(see description)").split("\n"):
                print(f"             {line}")
            continue
        if command:
            # The output was discarded, so echo-only rollback steps (the
            # restore instructions) printed nothing, and failures were silent.
            code, out, err = run_command(command, timeout=rb.get("timeout", 120), env=env, dry_run=dry_run)
            for line in (out.split("\n") if out and not dry_run else []):
                print(f"           {line}")
            if code != 0 and not dry_run:
                print(f"    [ROLLBACK FAIL] exit code {code} {err[:300]}")


def main():
    parser = argparse.ArgumentParser(description="Execute an Unheaded operational runbook")
    parser.add_argument("runbook", help="Path to runbook YAML file")
    parser.add_argument("--dry-run", action="store_true", help="Validate without executing")
    parser.add_argument("--step", type=int, default=0, help="Start from step N (0-indexed)")
    parser.add_argument("--require-approved", action="store_true",
                        help="Refuse a live run unless metadata.status is approved, with approved_by and a past "
                             f"approved_at (ADR-024); a dry run is not affected. Also: {REQUIRE_APPROVED_ENV}=1")
    args = parser.parse_args()

    from_env = require_approved_from_env()
    if from_env is None:
        print(f"ERROR: {REQUIRE_APPROVED_ENV}={os.environ.get(REQUIRE_APPROVED_ENV)!r}: want 1 or 0")
        sys.exit(2)
    require_approved = args.require_approved or from_env

    if not os.path.exists(args.runbook):
        print(f"ERROR: Runbook not found: {args.runbook}")
        sys.exit(1)

    if require_approved and not args.dry_run:
        # One read; from here on only the bytes are used.
        with open(args.runbook, "rb") as f:
            raw = f.read()
        runbook, state = approved_runbook(raw, datetime.datetime.now(datetime.UTC).date())
        if state:
            print(f"REFUSED: {args.runbook} is not approved: {state} (--require-approved: {APPROVAL_NEEDS})")
            sys.exit(1)
    else:
        runbook = load_runbook(args.runbook)
    if not isinstance(runbook, dict):
        print(f"ERROR: {args.runbook} is not a runbook (no YAML mapping)")
        sys.exit(1)
    skipped = passed_over(runbook)
    if skipped:
        print(f"REFUSED: {args.runbook}: nothing was run, since this would be passed over:")
        for line in skipped:
            print(f"  {line}")
        sys.exit(1)
    if not 0 <= args.step < len(runbook["steps"]):
        print(f"ERROR: --step {args.step}: this runbook has steps 0 to {len(runbook['steps']) - 1}")
        sys.exit(2)
    meta = runbook.get("metadata", {})
    env_vars = runbook.get("env", {})

    # Expand env vars
    env = {}
    for k, v in env_vars.items():
        env[k] = os.path.expanduser(str(v))

    # Declared parameter defaults. The schema allowed `default:` on a
    # parameter but nothing applied it, so load-test.yaml's REQUESTS=1000 was
    # never in effect; the operator's environment wins when it names the
    # variable. Seeding env here also keeps find_unset_params from demanding
    # a value the runbook says is optional.
    for param in runbook.get("parameters") or []:
        if not isinstance(param, dict) or "default" not in param:
            continue
        name = param.get("name")
        if name and name not in env and name not in os.environ:
            # ~ and $HOME-style references expand like env: values do; left
            # literal, "$HOME/x" reached bash as a value and stayed unexpanded.
            env[name] = os.path.expandvars(os.path.expanduser(str(param["default"])))

    print("=" * 60)
    print(f"RUNBOOK: {meta.get('name', args.runbook)}")
    print(f"  {meta.get('description', '')}")
    print(f"  Risk: {meta.get('risk', 'unknown')} | ETA: {meta.get('estimated_duration', '?')}")
    if args.dry_run:
        print("  MODE: DRY RUN (no commands will be executed)")
    status = str(meta.get("status", "")).strip().lower()
    if status == "draft":
        # S-TWO-BRAINS drafts (ADR-024): implemented and tested in dry-run
        # form, but not yet approved by their owner. Only --dry-run reads one.
        print("  STATUS: DRAFT — not yet approved (metadata.approved_by is empty).")
        if not args.dry_run:
            print("          Refused: a draft runs only with --dry-run, until its")
            print("          owner approves it (metadata.status, ADR-024).")
            print("=" * 60)
            sys.exit(1)
    elif status == "stub":
        # `status: stub` was already a convention in the runbooks; nothing read it.
        # A stub's steps are action: manual placeholders, so without this banner the
        # run ends in [SUCCESS] having done almost nothing — which on a risk: high
        # runbook reads as "the cutover ran".
        print("  STATUS: STUB — steps are not implemented.")
        print("          Executing this performs no changes; it is a checklist,")
        print("          not a script.")
    print("=" * 60)

    # Required parameters. Checked before preconditions, because a precondition
    # that interpolates an unset parameter is itself unreliable.
    unset = find_unset_params(runbook, env)
    if unset:
        print("\nUNSET PARAMETERS — this runbook expects values it was not given:\n")
        for var, steps in sorted(unset.items()):
            where = ", ".join(sorted(set(steps))[:4])
            print(f"  ${{{var}}}  used by: {where}")
        print("\nUnset, each expands to the empty string and its step runs")
        print("malformed rather than failing. Supply them in the environment:\n")
        print("  " + " ".join(f"{v}=..." for v in sorted(unset)) + f" {sys.argv[0]} {args.runbook}")
        if not args.dry_run:
            sys.exit(1)
        print("\n(continuing: --dry-run)")

    # Check preconditions
    if not check_preconditions(runbook, env, args.dry_run):
        print("\nPreconditions FAILED. Aborting.")
        sys.exit(1)

    # Execute steps
    total = len(runbook.get("steps") or [])
    progress = Progress(runbook_ref(args.runbook, meta), total, args.dry_run)
    failed, exit_code = execute_steps(runbook, env, dry_run=args.dry_run, start_step=args.step, progress=progress)

    if failed:
        print(f"\n[FAILED] Runbook stopped at: {failed}")
        execute_rollback(runbook, env, failed, dry_run=args.dry_run)
        sys.exit(exit_code)

    # The runbook's own end-to-end checks. A failure here does not roll
    # back: every step succeeded, and whether to undo them is the
    # operator's call (rollback entries are keyed to a failed step).
    unverified = run_verification(runbook, env, dry_run=args.dry_run)
    if unverified:
        print(f"\n[FAILED] verification: {', '.join(unverified)}")
        progress.emit(total, "failed", "verification")
        sys.exit(1)
    progress.emit(total, "done")
    print("\n[SUCCESS] Runbook completed.")
    sys.exit(0)


if __name__ == "__main__":
    main()
