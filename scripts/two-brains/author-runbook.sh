#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# author-runbook.sh <category>/<name>: the S-TWO-BRAINS runbook authoring
# pipeline (Step 277). The brief docs/runbook-briefs/<name>.md is the local
# model's only source of facts.
#
#   1. a fresh agent worktree $AGENT_WT_ROOT/runbook-<name>-<stamp> on branch
#      zhen/runbook-<name>, holding the brief, docs/runbook-briefs/SCHEMA.md,
#      one exemplar runbook and the runbook's test (a stub if not written yet)
#   2. local draft: zhen-claude -route local -family runbook-draft, judged by
#      run_check runbook-check in the sandbox, up to 2 revisions
#   3. the harness, not a model, decides: the repo's own checker on the draft
#   4. Claude review (read-only, no tools, -privacy strict, effort low):
#      findings as JSON [{severity, step, finding, fix}]; the local model
#      applies them. Claude then patches the file in the worktree
#      (branch-sandbox mode, family runbook-patch) when the harness still
#      fails or any high or medium finding was raised: it checks which are
#      still open and applies those
#   5. authorship written by this script, not by a model: authored_by
#      zhen-local (claude if Claude changed the file), reviewed_by
#      claude-opus-5-5 ("" if no review came back), approved_by "", status
#      draft, dry_run_test
#
# Prints one JSON summary line on stdout:
#   {name, local_revisions, reviewed, claude_findings, findings_applied, claude_patched, harness, cost}
# and installs the runbook at runbooks/<category>/<name>.yaml when the harness
# passes, unless --no-install. Nothing is committed and nothing is pushed.
#
# Options:
#   --brief FILE         brief (default docs/runbook-briefs/<name>.md)
#   --test PATH          the runbook's dry-run test, repo-relative
#                        (default tests/runbooks/test_<name with _>.py)
#   --claude live|fake|off   review leg (default live; fake reads --fake-findings)
#   --fake-findings FILE JSON findings for --claude fake
#   --local-url URL      llama-server (default $ZHEN_LOCAL_LLM_URL or :8081)
#   --ledger FILE --cap-usd USD   Claude spend ledger and its daily cap
#   --capture DIR        zhen-capture/v1 output (default $XDG_STATE_HOME/unheaded/zhen-capture)
#   --resume-patch WT    an earlier run's worktree: skip 1-4, take its
#                        findings.json as unapplied, go to the Claude patch
#   --no-install         leave the result in the worktree only
# ZHEN_CLAUDE overrides the zhen-claude binary (default: go run ./cmd/zhen-claude).
set -euo pipefail

R="$(cd "$(dirname "$0")/../.." && pwd)"
usage() { echo "usage: $0 <category>/<name> [options]" >&2; exit 2; }
(($#)) || usage
SPEC=$1; shift
[[ "$SPEC" =~ ^([a-z]+)/([a-z0-9][a-z0-9-]{0,62})$ ]] || usage
CAT=${BASH_REMATCH[1]} NAME=${BASH_REMATCH[2]}
BRIEF="$R/docs/runbook-briefs/$NAME.md"
TEST="tests/runbooks/test_${NAME//-/_}.py"
CLAUDE=live FAKE_FINDINGS="" INSTALL=1 LEDGER="" CAP=5 RESUME=""
LOCAL_URL="${ZHEN_LOCAL_LLM_URL:-http://127.0.0.1:8081}"
CAPTURE="${ZHEN_CAPTURE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/unheaded/zhen-capture}"
while (($#)); do
	case "$1" in
	--brief) BRIEF=$2; shift 2 ;;
	--test) TEST=$2; shift 2 ;;
	--claude) CLAUDE=$2; shift 2 ;;
	--fake-findings) FAKE_FINDINGS=$2; shift 2 ;;
	--local-url) LOCAL_URL=$2; shift 2 ;;
	--ledger) LEDGER=$2; shift 2 ;;
	--cap-usd) CAP=$2; shift 2 ;;
	--capture) CAPTURE=$2; shift 2 ;;
	--resume-patch) RESUME=$2; shift 2 ;;
	--no-install) INSTALL=0; shift ;;
	*) echo "unknown option $1" >&2; exit 2 ;;
	esac
done
case "$CLAUDE" in live | fake | off) ;; *) usage ;; esac
[[ "$TEST" =~ ^tests/runbooks/test_[a-z0-9_]+\.py$ ]] || { echo "--test must be tests/runbooks/test_<x>.py" >&2; exit 2; }
[[ -f "$BRIEF" ]] || { echo "no brief $BRIEF (write it first; it is the local model's only source of facts)" >&2; exit 2; }
[[ "$CLAUDE" != fake || -f "$FAKE_FINDINGS" ]] || { echo "--claude fake needs --fake-findings FILE" >&2; exit 2; }

AGENT_WT_ROOT="${AGENT_WT_ROOT:-${ZHEN_AGENT_WT_ROOT:-$HOME/.cache/unheaded/zhen-worktrees}}"
mkdir -p "$AGENT_WT_ROOT" && chmod 700 "$AGENT_WT_ROOT"
AGENT_WT_ROOT="$(realpath "$AGENT_WT_ROOT")"
export ZHEN_AGENT_WT_ROOT="$AGENT_WT_ROOT"
mkdir -p "$CAPTURE" && chmod 700 "$CAPTURE"
REL="runbooks/$CAT/$NAME.yaml"
if [[ -n "$RESUME" ]]; then
	WT="$(realpath "$RESUME")" WORK="$WT.d"
	[[ -f "$WT/$REL" && -f "$WORK/findings.json" && -d "$WORK/git" ]] || { echo "--resume-patch: no $REL, findings.json or git directory for $RESUME" >&2; exit 2; }
else
	stamp="$(date -u +%Y%m%dT%H%M%SZ)"
	WT="$AGENT_WT_ROOT/runbook-$NAME-$stamp"
	WORK="$AGENT_WT_ROOT/runbook-$NAME-$stamp.d" # logs, routing file, review: outside the worktree
	mkdir -p "$WT" "$WORK"
fi
REVIEWER=claude-opus-5-5 # the model the review asks, and the name it is recorded under
log() { printf '[author-runbook %s] %s\n' "$NAME" "$*" >&2; }

if [[ -n "${ZHEN_CLAUDE:-}" ]]; then ZC=("$ZHEN_CLAUDE"); else ZC=(go run "$R/cmd/zhen-claude"); fi
ledger_args=()
[[ -n "$LEDGER" ]] && ledger_args=(-ledger "$LEDGER")
# A check runs with the whole worktree writable, .git included, so the git
# directory is beside it and named here: what a check leaves in $WT/.git is
# never read by this script's git, whose config could run a program.
gitq() { git --git-dir="$WORK/git" --work-tree="$WT" -C "$WT" -c core.hooksPath=/dev/null -c user.name=zhen -c user.email=zhen@localhost -c commit.gpgsign=false "$@"; }
# A check could also put a link where the draft was; everything below reads and
# writes the draft on the host.
draft_in_place() {
	[[ ! -e "$WT/$REL" && ! -L "$WT/$REL" ]] && return 0
	[[ -f "$WT/$REL" && "$(realpath "$WT/$REL")" == "$WT/$REL" ]] && return 0
	log "refused: $REL in $WT is a link or no regular file"
	exit 1
}
snap() { # commit the draft in the agent worktree (its history is the review record)
	gitq add "$REL" 2>/dev/null || return 0
	gitq commit -q --no-gpg-sign -m "$1" >/dev/null 2>&1 || true
}

if [[ -z "$RESUME" ]]; then
	# 1. The worktree. Tracked files are what the local model is shown; the
	# checker is copied in untracked, so the sandboxed check can run it but
	# the model's prompt does not carry it.
	mkdir -p "$WT/docs/runbook-briefs" "$WT/runbooks/data" "$WT/runbooks/deploy" "$WT/runbooks/$CAT" "$WT/tests/runbooks" "$WT/scripts"
	cp "$BRIEF" "$WT/docs/runbook-briefs/$NAME.md"
	cp "$R/docs/runbook-briefs/SCHEMA.md" "$WT/docs/runbook-briefs/SCHEMA.md"
	cp "$R/runbooks/data/postgresql-backup-restore.yaml" "$WT/runbooks/data/"
	# One exemplar since R5: with both, a long brief left qwen-coder-14b
	# (8k context) ~1.5k tokens to answer in, and three 10-minute timeouts.
	if [[ -f "$R/$TEST" ]]; then cp "$R/$TEST" "$WT/$TEST"; else
		printf '# dry-run test stub for %s (the executing session writes the real one)\n' "$REL" >"$WT/$TEST"
	fi
	git init -q -b "zhen/runbook-$NAME" --separate-git-dir="$WORK/git" "$WT"
	gitq add .
	gitq commit -q --no-gpg-sign -m "base: brief, schema, exemplars for $REL"
	cp "$R/scripts/check-runbooks.py" "$WT/scripts/check-runbooks.py"
	cat >"$WORK/routing.yaml" <<'EOF'
version: 1
families:
  runbook-draft:
    route: local_only
    local_model: qwen-coder-14b
    local_attempts: 3
    escalate_on: []
    max_claude_usd: 0.25
  runbook-patch:
    route: claude_direct
    local_model: qwen-coder-14b
    local_attempts: 1
    escalate_on: []
    max_claude_usd: 0.60
default: {route: claude_direct, max_claude_usd: 0.25}
EOF
fi

ledger_total() { # USD spent today in the ledger, or 0
	local f=${LEDGER:-${XDG_STATE_HOME:-$HOME/.local/state}/unheaded/zhen-claude/spend.json}
	python3 - "$f" <<'PY'
import json, sys
try:
    d = json.load(open(sys.argv[1]))
except (OSError, ValueError):
    print("0"); sys.exit()
print(f"{int(d.get('spent_nano_usd', 0)) / 1e9:.6f}")  # pkg/claudebridge/spend.go
PY
}
cost0="$(ledger_total)"

meta_block="  status: draft
  authored_by: zhen-local
  reviewed_by: \"\"
  approved_by: \"\"
  dry_run_test: $TEST"
TASK="Write the runbook file $REL (runbook/v1) for the scenario in docs/runbook-briefs/$NAME.md.
Follow docs/runbook-briefs/SCHEMA.md exactly. The brief is your only source of facts: use only the commands, paths, ports, units and hosts it names, and put its open questions into notes, not into commands.
metadata.name is $NAME. End the metadata block with exactly these lines:
$meta_block
Reply with one fenced block whose opening line is \`\`\`file:$REL and nothing else."

local_run() { # $1 = prompt, $2 = log name
	set +e
	(cd "$R" && "${ZC[@]}" -route local -family runbook-draft -worktree "$WT" -run-check runbook-check -check-path "$REL" \
		-routing "$WORK/routing.yaml" -checks "$R/configs/zhen-checks.yaml" -local-url "$LOCAL_URL" \
		-local-max-tokens 3000 -local-timeout 20m -capture "$CAPTURE" -p "$1") >"$WORK/$2.json" 2>"$WORK/$2.log"
	set -e
	python3 -c 'import json,sys
try: print(json.loads(open(sys.argv[1]).read().strip().splitlines()[-1]).get("local_attempts", 0))
except Exception: print(0)' "$WORK/$2.json"
}

harness() { # the repo's checker, never the worktree's copy
	python3 -B "$R/scripts/check-runbooks.py" --root "$WT" --no-baseline "$WT/$REL" >"$WORK/harness.txt" 2>&1
}

# authorship and status come from this script (step 5)
set_meta() { # $1 authored_by, $2 reviewed_by
	python3 - "$WT/$REL" "$1" "$2" "$TEST" <<'PY'
import re, sys
path, author, reviewer, test = sys.argv[1:5]
want = {"status": "draft", "authored_by": author, "reviewed_by": f'"{reviewer}"' if reviewer == "" else reviewer,
        "approved_by": '""', "dry_run_test": test}
lines = open(path).read().splitlines()
try:
    start = lines.index("metadata:")
except ValueError:
    sys.exit(0)  # unparseable draft: the harness reports it
end = start + 1
while end < len(lines) and (lines[end].startswith("  ") or not lines[end].strip()):
    end += 1
block = [ln for ln in lines[start + 1:end] if not re.match(r"  (%s):" % "|".join(want), ln)]
while block and not block[-1].strip():
    block.pop()
block += [f"  {k}: {v}" for k, v in want.items()]
open(path, "w").write("\n".join(lines[:start + 1] + block + lines[end:]) + "\n")
PY
}

findings="[]" nfind=0 patched=false author=zhen-local reviewer="" applied=none revisions=0 harness_local=fail
if [[ -n "$RESUME" ]]; then
	findings="$(cat "$WORK/findings.json")"
	nfind="$(python3 -c 'import json,sys; print(len(json.loads(sys.argv[1])))' "$findings")"
	reviewer=$REVIEWER applied=no harness_local=resumed
	log "resume: $nfind finding(s) taken as unapplied"
else
	log "worktree $WT; local draft"
	a1="$(local_run "$TASK" local-draft)"
	draft_in_place
	revisions=$((a1 > 0 ? a1 - 1 : 0))
	[[ -f "$WT/$REL" ]] || log "no draft written (see $WORK/local-draft.log)"
	set_meta zhen-local "" 2>/dev/null || true
	harness && harness_local=pass
	log "local draft: attempts=$a1 harness=$harness_local"

	if [[ -f "$WT/$REL" && "$CLAUDE" != off ]]; then
		snap "local draft of $REL"
		reviewed=1
		if [[ "$CLAUDE" == fake ]]; then
			cp "$FAKE_FINDINGS" "$WORK/review.txt"
		else
			review_prompt="Review this draft runbook (runbook/v1 YAML, ADR-024) against its brief. Find factual errors against the brief, unsafe or irreversible steps not marked manual, steps that would not work, missing verification, secrets that could be printed, and schema problems. Do not restate style preferences.
Reply with ONLY a JSON array, no prose: [{\"severity\":\"high|medium|low\",\"step\":\"<step name or metadata>\",\"finding\":\"...\",\"fix\":\"...\"}]. At most 12 findings. [] if none.

--- brief docs/runbook-briefs/$NAME.md
$(cat "$WT/docs/runbook-briefs/$NAME.md")

--- schema rules docs/runbook-briefs/SCHEMA.md (excerpt)
$(sed -n '/^Rules:/,$p' "$WT/docs/runbook-briefs/SCHEMA.md")

--- draft $REL
$(cat "$WT/$REL")"
			set +e
			(cd "$R" && "${ZC[@]}" -model "$REVIEWER" -tools none -privacy strict -effort low -max-tokens 6000 -daily-cap-usd "$CAP" "${ledger_args[@]}" \
				-capture "$CAPTURE" -p "$review_prompt") >"$WORK/review.txt" 2>"$WORK/review.log" || reviewed=0
			set -e
		fi
		# Exit 1: no JSON array in the answer, which is no review, not "no findings".
		findings="$(python3 - "$WORK/review.txt" <<'PY'
import json, re, sys
t = open(sys.argv[1]).read()
m = re.search(r"\[.*\]", t, re.S)
try:
    f = json.loads(m.group(0)) if m else None
except ValueError:
    f = None
print(json.dumps([x for x in f or [] if isinstance(x, dict) and x.get("finding")]))
sys.exit(f is None)
PY
)" || reviewed=0
		nfind="$(python3 -c 'import json,sys; print(len(json.loads(sys.argv[1])))' "$findings")"
		if ((reviewed)); then
			printf '%s\n' "$findings" >"$WORK/findings.json" # what --resume-patch takes
			reviewer=$REVIEWER
		else
			log "NOT REVIEWED: no usable answer (see $WORK/review.txt, review.log); reviewed_by stays empty"
		fi
		log "review: $nfind finding(s)"
		if ((nfind > 0)); then
			cp "$WT/$REL" "$WORK/reviewed.yaml"
			# Findings first: with the task first, qwen-coder-14b (seed 42)
			# answered R1's review with the reviewed file unchanged.
			apply_prompt="Revise $REL (it is in the worktree) to fix these review findings of it. Apply every fix that agrees with the brief docs/runbook-briefs/$NAME.md and docs/runbook-briefs/SCHEMA.md. Do not reply with the file unchanged.
Findings (JSON):
$findings

The original task, for reference:
$TASK"
			a2="$(local_run "$apply_prompt" local-apply)"
			draft_in_place
			revisions=$((revisions + (a2 > 0 ? a2 : 0)))
			set_meta zhen-local "$reviewer" 2>/dev/null || true
			if cmp -s <(grep -v '^  reviewed_by:' "$WORK/reviewed.yaml") <(grep -v '^  reviewed_by:' "$WT/$REL"); then
				applied=no
			else
				applied=yes
			fi
			log "local revision after review: findings applied=$applied"
		fi
	fi
fi

# 4b. Claude patches when the harness fails, or when any high or medium
# finding was raised: the harness only proves the schema, and on R1 and R2
# the local revision left most serious findings open (unchanged on R1,
# partly applied on R2), so a changed file is no evidence they were fixed.
# Claude applies what is still open.
serious="$(python3 -c 'import json,sys; print(sum(1 for f in json.loads(sys.argv[1]) if str(f.get("severity","")).lower() in ("high","medium")))' "$findings")"
need_patch=0
if [[ -f "$WT/$REL" ]]; then
	harness || need_patch=1
	((serious > 0)) && need_patch=1
fi
if ((need_patch)) && [[ "$CLAUDE" == live ]]; then
	log "Claude patches in the worktree (harness, or $serious high/medium finding(s) to check and apply)"
	snap "local revision after review of $REL"
	patch_prompt="Fix the runbook $REL in this worktree. Keep to the brief docs/runbook-briefs/$NAME.md and docs/runbook-briefs/SCHEMA.md (read both first); keep the metadata block as it is.
A privacy filter may have replaced words in what you read with placeholders such as [REDACTED:host#1]; never write a placeholder into the file (the check refuses it): keep the file's existing wording there or say 'this host' / 'the other host'.
These review findings were raised on the draft; the local model then revised it. Apply every one that is still open and agrees with the brief:
$findings

Then run run_check; it must pass. Current check output:
$(harness >/dev/null 2>&1; cat "$WORK/harness.txt")"
	cp "$WT/$REL" "$WORK/before-patch.yaml"
	set +e
	(cd "$R" && "${ZC[@]}" -route auto -family runbook-patch -worktree "$WT" -run-check runbook-check -check-path "$REL" \
		-routing "$WORK/routing.yaml" -checks "$R/configs/zhen-checks.yaml" -effort low -max-tokens 4096 \
		-daily-cap-usd "$CAP" "${ledger_args[@]}" -capture "$CAPTURE" -p "$patch_prompt") >"$WORK/claude-patch.json" 2>"$WORK/claude-patch.log"
	set -e
	draft_in_place
	if cmp -s "$WORK/before-patch.yaml" "$WT/$REL"; then
		log "Claude changed nothing (see $WORK/claude-patch.log)"
	else
		patched=true author=claude
	fi
fi
[[ -f "$WT/$REL" ]] && set_meta "$author" "$reviewer"
snap "final $REL (authored_by $author)"
result=fail
harness && result=pass
cost1="$(ledger_total)"
cost="$(python3 -c 'import sys; print(f"{max(0.0, float(sys.argv[2]) - float(sys.argv[1])):.6f}")' "$cost0" "$cost1")"
if ((INSTALL)) && [[ "$result" == pass ]]; then
	mkdir -p "$R/runbooks/$CAT"
	cp "$WT/$REL" "$R/$REL"
elif ((INSTALL)); then
	log "not installed: the harness fails (see $WORK/harness.txt); the draft stays in $WT"
fi
python3 -c 'import json,sys
n,lr,cf,cp,h,c,wt,hl,ap,rv=sys.argv[1:11]
print(json.dumps({"name":n,"local_revisions":int(lr),"reviewed":rv!="","claude_findings":int(cf),"findings_applied":ap,"claude_patched":cp=="true","harness":h,"harness_local_draft":hl,"cost":float(c),"worktree":wt}, sort_keys=True))' \
	"$NAME" "$revisions" "$nfind" "$patched" "$result" "$cost" "$WT" "$harness_local" "$applied" "$reviewer"
[[ "$result" == pass ]]
