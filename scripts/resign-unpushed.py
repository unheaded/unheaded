#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Re-sign the commits after BASE on the current branch.

Each commit is recreated with the same tree, author, committer and dates,
on the rewritten parent, signed (or not, with --no-sign). References in
messages (8 hex digits or more) to commits already rewritten are replaced
with the new hash, cut to the same length. The branch is moved only if it still points
at the old head (compare-and-swap); a backup ref keeps the old head. A second
run keeps the first one's backup and map under that head's short hash, and a
run that rewrites nothing leaves both alone.

usage: resign-unpushed.py REPO BASE [--no-sign] [--merges] [--only-needed] [--seed-map FILE] [--committer-name NAME] [--author-name NAME]

--only-needed keeps a commit as it is when its signature is good and no
parent of it was rewritten in this run, so hashes cited elsewhere change
only where they must: an unsigned commit and everything after it.

--seed-map FILE starts from an earlier run's map (.git/resign-map.txt): for
a branch that forked from a commit that run rewrote. Give the OLD fork
point as BASE; the branch's commits land on the fork point's new hash, and
their references to the earlier run's commits follow it.

Use when commits were made unsigned (gpg-agent timed out) and the key is
now cached, or to put the right name on them (--author-name and
--committer-name). BASE is the last pushed commit (e.g. origin/develop). Check
afterwards: git log --format=%G? BASE..HEAD shows G for every commit, and
HEAD^{tree} equals the backup ref's tree.
"""
import argparse
import os
import re
import subprocess
import sys

# argparse, so that an option this does not know (--dry-run, a typo) stops
# here instead of rewriting the branch.
ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                             allow_abbrev=False)
ap.add_argument("repo")
ap.add_argument("base")
ap.add_argument("--no-sign", action="store_true")
ap.add_argument("--merges", action="store_true")
ap.add_argument("--only-needed", action="store_true")
ap.add_argument("--seed-map")
ap.add_argument("--committer-name")
ap.add_argument("--author-name")
opts = ap.parse_args()
repo, base, sign, only_needed = opts.repo, opts.base, not opts.no_sign, opts.only_needed
committer_override, author_override = opts.committer_name, opts.author_name


def git(*args, env=None, input=None):
    return subprocess.run(["git", "-C", repo, *args], check=True, capture_output=True,
                          text=True, env=env, input=input).stdout


branch = git("symbolic-ref", "--short", "HEAD").strip()
old_head = git("rev-parse", "HEAD").strip()
olds = git("rev-list", "--reverse", "--topo-order", f"{base}..HEAD").split()
if not olds:
    sys.exit(f"no commit in {base}..HEAD: nothing to sign")
# Merges are recreated with their rewritten parents (the loop below takes
# every parent); it still needs an explicit --merges so a range with merges
# nobody expected is not rewritten by accident.
if git("rev-list", "--merges", f"{base}..HEAD").strip() and not opts.merges:
    sys.exit("merges in range; pass --merges to recreate them signed")

mapping = {}  # old full sha -> new full sha
if opts.seed_map:
    with open(opts.seed_map) as f:
        mapping = dict(line.split() for line in f if line.strip())
seeded = len(mapping)
hexref = re.compile(r"\b[0-9a-f]{8,40}\b")

for old in olds:
    fields = git("show", "-s", "--format=%T%n%P%n%an%n%ae%n%ad%n%cn%n%ce%n%cd", "--date=raw", old).split("\n")
    tree, parents, an, ae, ad, cn, ce, cd = fields[:8]
    if only_needed and not any(p in mapping for p in parents.split()) \
            and git("show", "-s", "--format=%G?", old).strip() == "G":
        continue  # good signature, parents untouched: the commit stays
    msg = git("show", "-s", "--format=%B", old)
    msg = msg[:-1] if msg.endswith("\n\n") else msg  # %B adds one trailing newline

    def repl(m):
        for o, n in mapping.items():
            if o.startswith(m.group(0)):
                return n[:len(m.group(0))]
        return m.group(0)

    msg = hexref.sub(repl, msg)
    new_parents = [mapping.get(p, p) for p in parents.split()]
    env = dict(os.environ, GIT_AUTHOR_NAME=author_override or an, GIT_AUTHOR_EMAIL=ae, GIT_AUTHOR_DATE=ad,
               GIT_COMMITTER_NAME=committer_override or cn, GIT_COMMITTER_EMAIL=ce,
               GIT_COMMITTER_DATE=cd)
    args = ["commit-tree", tree]
    for p in new_parents:
        args += ["-p", p]
    args.append("-S" if sign else "--no-gpg-sign")
    new = git(*args, env=env, input=msg).strip()
    mapping[old] = new
    print(f"{old[:8]} -> {new[:8]}  {msg.splitlines()[0][:70]}", flush=True)

new_head = mapping.get(olds[-1], olds[-1])
if new_head == old_head:
    print(f"{branch}: nothing to rewrite in {len(olds)} commits; branch, backup and map left as they are")
    sys.exit(0)
backup = f"refs/backup/{branch}-before-resign"
earlier = git("for-each-ref", "--format=%(objectname)", backup).strip()
if earlier and earlier != old_head:
    git("update-ref", f"{backup}-{earlier[:8]}", earlier)
git("update-ref", backup, old_head)
git("update-ref", f"refs/heads/{branch}", new_head, old_head)  # CAS
# In a linked worktree .git is a file, so ask git where its files go.
map_path = os.path.join(repo, git("rev-parse", "--git-path", "resign-map.txt").strip())
if earlier and os.path.exists(map_path):
    os.replace(map_path, map_path.removesuffix(".txt") + f"-{earlier[:8]}.txt")
with open(map_path, "w") as f:
    f.writelines(f"{o} {mapping[o]}\n" for o in olds if o in mapping)
print(f"{branch}: {old_head[:8]} -> {new_head[:8]} ({len(mapping) - seeded} of {len(olds)} commits rewritten); backup refs/backup/{branch}-before-resign; map {map_path}")
