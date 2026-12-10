<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-HOMECOMING BATTLE PLAN: 8 Phases, 166 Steps

**Date**: 2026-12-10
**Sprint**: S-HOMECOMING: every branch that is not in `develop` gets finished and merged, or is closed with a written reason. Plan 1 of `SPRINT-SERIES-2026-12-10.md`
**Prerequisite**: `develop` clean apart from `?? demos/doom/`, `?? tyrin`, `?? unheaded-auth`; docker and sudo usable on west; the answers below
**Target**: `git branch --no-merged develop` prints nothing; the Zhen executor (with a real revert, still OFF), the pid-limit compose lane and the hop enforce classes are on `develop`; the whole Go suite and every gate pass at the final commit
**Estimated Duration**: 13 to 16 hours over 2 or 3 sessions, unattended
**Agent Strategy**: one coordinator. Phases 1, 2 to 4, 5 and 6 are independent of each other; merges into `develop` are one at a time, each followed by Appendix C's V-SUITE and V-GATES before the next
**Commit Cadence**: every 5 steps, at every exit gate, before every skip; signed, `--no-gpg-sign` when gpg does not answer (re-signed later with `scripts/resign-unpushed.py . origin/develop --only-needed`); stage named files only, never `git add -A`; never push
**Stuck Protocol**: skip after 3x a step's estimate or 2 failed debug attempts; write `[STUCK]` with what was tried, commit, go on with the next independent phase. A branch whose phase is stuck stays unmerged and is named in the hand-off

## Answers this plan is built on (none are open)

| Source | Ruled |
|---|---|
| Stevie, 2026-12-10 | "any stray non-merged to develop branches should probably be priority #1" |
| Stevie, 2026-12-10 (stack) | an unattended agent may restore the Kingdom stack when a plan's live step needs it |
| Stevie, 2026-12-10 (merges) | an agent merges a finished branch after the whole suite and every gate pass. `feat/zhen-executor` too, once the real revert is built and a fresh review finds nothing medium or higher. The executor stays OFF; switching it on is Stevie's. Nothing is pushed |
| Stevie, 2026-12-10 (plans 4 and 5) | plan 4 and plan 5 run with Stevie present. This plan takes only plan 4's Steps 215 to 233 (the compose lane), see Step 102 |
| Ask 22, 2026-12-07 | a fresh subagent is an accepted independent reviewer for the executor |
| Ask 36 and ADR-157 section 3 | a revert goes through zhen-claude (ML-DSA signature and a device signature) or an API behind a security key. The API half is S-KEY-GATE's, not this plan's |
| Review 2026-12-07, F1 | what a real revert must do: refuse a changed file, same gates as a write, snapshot first, delete a file the write created |
| ADR-125, Scope ruling 2026-11-21 | under enforce: bad CRC, CHAOS and hop limit dropped and counted; a deploy ring with no validator dropped. Enforce stays refused outside the lab build |
| Decision pack 2026-11-18, row 41 | small technical calls on a seat's written recommendation, logged under "Decided by Claude, reviewable"; never anything that weakens security, deletes data or adds third-party software |
| Standing | credentials never in the repository or in output; no new third-party module; a migration number is never reused |

## LEGEND

[B] Bash · [V] verification, must pass · [D] debug, only if the step before failed · [W] write a file · [R] read · [S] sudo · [C] commit · [CODE] implementation, test first · [DECIDE] a decision with its recommendation: proceed on it · [ESCALATE] stop this phase and ask · [STUCK] skipped by the Skip Protocol · [BLOCKED] waits on a [STUCK] step

Paths:

```
R=/home/govan/tmp/unheaded                      # main checkout, stays on develop
X=/home/govan/tmp/wt/zhen-executor              # feat/zhen-executor
G=/home/govan/tmp/wt/S-WEST-GROUND-compose      # sprint/s-west-ground-compose
H=/home/govan/tmp/wt/row41-hop                  # fix/row41-hop-enforce
C=/home/govan/tmp/wt/homecoming-clean           # detached, for clean verification
S=/home/govan/.local/state/unheaded/homecoming  # this plan's records; not in the repository
CIV=/var/tmp/unheaded-sprint/civenv/bin         # ruff, pip-audit and friends for the gates
```

A commit message is written to `$S/msg.txt` with the file-writing tool (never a heredoc), then committed with Appendix C's COMMIT. Subjects start `[PLAN S-HOMECOMING] Steps A-B:`.

## SITUATION

| Branch | Ahead / behind develop | State | Phase |
|---|---|---|---|
| `feat/zhen-executor` | 20 / 70 | two reviews, 17 findings fixed; revert refuses honestly but restores nothing (F1); conflicts with develop in `db/migrations/MANIFEST` and `observability/alerting/policy.yaml` | 2, 3, 4 |
| `sprint/s-west-ground-compose` | 3 / 289 | a pid limit and `unheaded-env.slice` for every container; held for plan 4's sitting B | 5 |
| `fix/row41-hop-enforce` | 1 / 274 | one WIP commit, never built or tested: enforce over the four packet classes | 6 |
| 11 merged leftovers, 4 stale worktrees, 3 stray binaries | | listed in Phase 1 | 1 |

`sprint/s-log-week-2` and `sprint/s-west-ground` are merged and their worktrees are kept: plans 5 and 4 name those paths.

## KNOWN FAILURES BASELINE

Recorded by Step 12 into `$S/baseline.txt`. On 2026-12-08 `develop` had 235 packages ok, 0 failed, and all 78 quick gates green. `scripts/ci-local.sh` rewrites five tracked `sbom/` files on west; that dirt is restored, never committed.

## DEPENDENCY MAP

```
P0 preflight ─┬─► P1 leftovers ───────────────────────────────┐
              ├─► P2 executor: develop in ─► P3 revert ─► P4 review, merge ─┤
              ├─► P5 compose lane (restores the stack) ───────┼─► P7 close
              └─► P6 hop enforce classes ─────────────────────┘
```
Critical path: P0 → P2 → P3 → P4 → P7. If time is short, run P1 and P5 first: they are the quickest branches home.

---

## PHASE 0: PREFLIGHT (Steps 1-14)

**Goal**: the facts this plan assumes are true today, tips are saved, and a baseline exists.
**Prerequisite**: none · **Time**: 50 min · **Agent**: Coordinator

- [ ] **Step 1** [B] ~30s: The main checkout
  ```bash
  cd /home/govan/tmp/unheaded && git branch --show-current && git status --short && git log -1 --format='%h %s'
  ```
- [ ] **Step 2** [V] ~10s: branch `develop`; nothing modified; untracked only `demos/doom/`, `tyrin`, `unheaded-auth`. Anything else → STOP: never stash or move Stevie's work.
- [ ] **Step 3** [B] ~30s: State directory and saved tips
  ```bash
  S=/home/govan/.local/state/unheaded/homecoming; mkdir -p $S && cd /home/govan/tmp/unheaded && git for-each-ref --format='%(refname:short) %(objectname)' refs/heads > $S/tips.before && wc -l < $S/tips.before
  ```
- [ ] **Step 4** [B] ~30s: What is not merged
  ```bash
  cd /home/govan/tmp/unheaded && git branch --no-merged develop --format='%(refname:short)' | sort | tee $S/unmerged.before
  ```
- [ ] **Step 5** [V] ~10s: exactly `feat/zhen-executor`, `fix/row41-hop-enforce`, `sprint/s-west-ground-compose`. A fourth name → add it to the hand-off as "not planned" and leave it alone. One missing → it was merged since: skip its phase.
- [ ] **Step 6** [B] ~30s: Backup refs for the three
  ```bash
  cd /home/govan/tmp/unheaded && for b in feat/zhen-executor fix/row41-hop-enforce sprint/s-west-ground-compose; do git update-ref refs/backup/homecoming/$b $b; done; git for-each-ref refs/backup/homecoming --format='%(refname) %(objectname:short)'
  ```
- [ ] **Step 7** [B] ~30s: Tools
  ```bash
  for t in go cargo docker python3 jq curl; do command -v $t >/dev/null && echo "$t ok" || echo "$t MISSING"; done; sudo -n true && echo "sudo ok"; ls /var/tmp/unheaded-sprint/civenv/bin/ruff >/dev/null && echo "civenv ok"; go version; uname -r
  ```
- [ ] **Step 8** [V] ~10s: all ok. A missing tool → STOP: nothing new is installed without Stevie.
- [ ] **Step 9** [B] ~1m: A clean worktree for verification
  ```bash
  cd /home/govan/tmp/unheaded && { [ -d /home/govan/tmp/wt/homecoming-clean ] || git worktree add --detach /home/govan/tmp/wt/homecoming-clean develop; } && git -C /home/govan/tmp/wt/homecoming-clean checkout -q --detach develop && git -C /home/govan/tmp/wt/homecoming-clean log -1 --format='%h'
  ```
- [ ] **Step 10** [B] ~25m: Baseline suite on develop: Appendix C, V-SUITE with `D=$C TAG=baseline`.
- [ ] **Step 11** [B] ~20m: Baseline gates on develop: Appendix C, V-GATES with `D=$C TAG=baseline`.
- [ ] **Step 12** [W] ~2m: Write `$S/baseline.txt`: develop's commit, the count of `ok` packages, every `FAIL` line, every gate that did not pass. These are the known failures; a failure not on this list later is this plan's.
- [ ] **Step 13** [V] ~1m: `FAIL` count is 0 and no gate is red, or each red item is written in `$S/baseline.txt` with its first line of output.
- [ ] **Step 14** [V]: **PHASE 0 EXIT GATE**: tips saved, three backup refs exist, `$C` is at develop, a baseline is written.

### Phase 0 Definition of Done
Every step run; no file in the repository changed; `$S/tips.before`, `$S/unmerged.before` and `$S/baseline.txt` exist.

## PHASE 1: LEFTOVERS (Steps 15-30)

**Goal**: merged branches, dead worktrees and stray binaries are gone, with every tip written down first.
**Prerequisite**: P0 · **Time**: 20 min · **Agent**: Coordinator

- [ ] **Step 15** [B] ~30s: Merged branches, with tips, into the record
  ```bash
  cd /home/govan/tmp/unheaded && git branch --merged develop --format='%(refname:short) %(objectname)' | grep -vE '^(develop|main|staging|sprint/s-log-week-2|sprint/s-west-ground) ' | tee $S/merged-to-delete.txt
  ```
- [ ] **Step 16** [V] ~30s: Each one really is an ancestor of develop
  ```bash
  cd /home/govan/tmp/unheaded && while read b sha; do git merge-base --is-ancestor $sha develop && echo "ok $b" || echo "NOT_MERGED $b"; done < $S/merged-to-delete.txt
  ```
  A `NOT_MERGED` line → remove that branch from the file and leave it.
- [ ] **Step 17** [B] ~1m: Worktrees that sit on those branches, and the two detached ones
  ```bash
  cd /home/govan/tmp/unheaded && git worktree list --porcelain | awk '/^worktree /{w=$2} /^branch /{print w, $2} /^detached/{print w, "detached"}' | tee $S/worktrees.before
  ```
- [ ] **Step 18** [B] ~1m: The dirt in `no-jenkins` and `adr147-afterweek` is only the five `sbom/` files a CI run rewrote
  ```bash
  for w in /home/govan/tmp/wt/no-jenkins /home/govan/tmp/wt/adr147-afterweek; do echo "$w: $(git -C $w status --short | grep -vc ' sbom/')"; done
  ```
- [ ] **Step 19** [V] ~10s: both print `0`. Anything else → leave that worktree, name it in the hand-off.
- [ ] **Step 20** [B] ~1m: Remove the four stale worktrees (the `sbom/` dirt is discarded; `--force` is for that only)
  ```bash
  cd /home/govan/tmp/unheaded && for w in /home/govan/tmp/wt/no-jenkins /home/govan/tmp/wt/adr147-afterweek /home/govan/tmp/wt/tyrin /var/tmp/unheaded-sprint/verify-answered/wt; do [ -d "$w" ] && { git -C "$w" checkout -q -- sbom/ 2>/dev/null; git worktree remove "$w" && echo "removed $w"; }; done; git worktree prune; git worktree list | wc -l
  ```
- [ ] **Step 21** [D] ~3m: `git worktree remove` refused → `git -C <w> status --short` shows what is left. Untracked build output only → `git worktree remove --force <w>`. A tracked change → leave it, name it.
- [ ] **Step 22** [B] ~30s: Delete the merged branches (`-d` refuses an unmerged one by itself)
  ```bash
  cd /home/govan/tmp/unheaded && while read b sha; do git branch -d "$b" && echo "deleted $b $sha"; done < $S/merged-to-delete.txt | tee $S/deleted.txt
  ```
- [ ] **Step 23** [V] ~10s: `git branch --merged develop --format='%(refname:short)' | sort | tr '\n' ' '` prints `develop main sprint/s-log-week-2 sprint/s-west-ground staging`.
- [ ] **Step 24** [B] ~30s: The stray binaries are build output
  ```bash
  cd /home/govan/tmp/unheaded && file tyrin unheaded-auth /home/govan/tmp/wt/zhen-executor/zhen-agentd | cut -c1-70; git check-ignore -v tyrin unheaded-auth; git ls-files --error-unmatch tyrin unheaded-auth 2>&1 | tail -2
  ```
- [ ] **Step 25** [V] ~10s: three ELF executables, none tracked.
- [ ] **Step 26** [B] ~30s: Move them out of the trees (moved, not deleted)
  ```bash
  mkdir -p $S/stray-binaries && mv /home/govan/tmp/unheaded/tyrin /home/govan/tmp/unheaded/unheaded-auth $S/stray-binaries/ && mv /home/govan/tmp/wt/zhen-executor/zhen-agentd $S/stray-binaries/zhen-agentd.executor && ls $S/stray-binaries
  ```
- [ ] **Step 27** [R] ~3m: Why they were untracked and not ignored: read the root `.gitignore` for `/tyrin`, `/unheaded-auth`, `/zhen-agentd`. `go build ./cmd/<name>` run in the root writes a binary of that name.
- [ ] **Step 28** [W][C] ~5m: Add the missing root-anchored lines (`/tyrin`, `/unheaded-auth`, `/zhen-agentd`) beside the existing root-binary lines in `.gitignore`, only those that are missing. Commit `.gitignore` on develop.
- [ ] **Step 29** [V] ~10s: `cd /home/govan/tmp/unheaded && git status --short` prints only `?? demos/doom/`.
- [ ] **Step 30** [V]: **PHASE 1 EXIT GATE**: Steps 23 and 29 hold; `$S/deleted.txt` lists every deleted branch with its tip.

### Phase 1 Definition of Done
No unmerged work was touched. Undo for any branch: `git branch <name> <sha>` from `$S/deleted.txt`.

## PHASE 2: THE EXECUTOR BRANCH TAKES DEVELOP (Steps 31-44)

**Goal**: `feat/zhen-executor` holds today's develop, its two conflicts resolved by the rules below, and is green.
**Prerequisite**: P0 · **Time**: 60 min · **Agent**: Coordinator

- [ ] **Step 31** [B] ~30s: `cd /home/govan/tmp/wt/zhen-executor && git status --short && git log -1 --format='%h %s'`
- [ ] **Step 32** [V] ~10s: clean (after Step 26), tip `ab0920b6` or later.
- [ ] **Step 33** [B] ~1m: Merge develop in
  ```bash
  cd /home/govan/tmp/wt/zhen-executor && git merge --no-ff --no-commit develop; git status --short | grep -E '^(UU|AA|DU|UD)'
  ```
- [ ] **Step 34** [V] ~10s: conflicts in `db/migrations/MANIFEST` and `observability/alerting/policy.yaml` only. A third file → Step 37.
- [ ] **Step 35** [W] ~5m: `db/migrations/MANIFEST`: keep both sides, in number order. The executor's block (the comment "The executor's own login" and `unheaded_zhen    064_zhen_exec_role.sql  superuser`) goes before Tyrin's block (065, 066). In Tyrin's comment delete the words "; 064 is on the executor branch" so the parenthesis reads `(ADR-113)`. No conflict marker left.
- [ ] **Step 36** [W] ~5m: `observability/alerting/policy.yaml`: keep develop's side whole (the `immediate:` list and the `immediate_key_labels` and `immediate_key_window` keys with their comment) and add `ZhenApprovalRefused` at the end of the `immediate:` list. No conflict marker left.
- [ ] **Step 37** [D] ~15m: A third conflicted file: generated files (`compliance/crypto/cbom.cdx.json`, anything under `sbom/`, `man/`) are regenerated, not hand-merged: take develop's copy with `git checkout develop -- <file>` and regenerate in Step 40. A source file → resolve keeping both changes; if the two changes cannot both hold, `git merge --abort`, write `[STUCK]` and go to Phase 5.
- [ ] **Step 38** [B] ~1m: `cd /home/govan/tmp/wt/zhen-executor && grep -rn '^<<<<<<<\|^>>>>>>>' db/migrations/MANIFEST observability/alerting/policy.yaml | wc -l && go build ./... && echo BUILD_OK`
- [ ] **Step 39** [V] ~10s: `0` and `BUILD_OK`.
- [ ] **Step 40** [B] ~3m: Regenerate what is generated, then see what moved
  ```bash
  cd /home/govan/tmp/wt/zhen-executor && go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json && go run ./cmd/alert-policy --help 2>&1 | head -3; git status --short | head
  ```
  If `alert-policy` has a check or generate mode (its `--help` says), run it so the generated Alertmanager file matches `policy.yaml`.
- [ ] **Step 41** [C] ~2m: Commit the merge: `git add` the resolved and regenerated files by name, then Appendix C's COMMIT with subject `Merge develop into feat/zhen-executor`.
- [ ] **Step 42** [B] ~30m: V-SUITE with `D=$X TAG=exec-merge`, then the Well test on a throwaway server: `cd /home/govan/tmp/wt/zhen-executor && scripts/well/test-zhen-confirm.sh 2>&1 | tail -5 && scripts/well/test-zhen-database.sh 2>&1 | tail -3`
- [ ] **Step 43** [V] ~1m: no `FAIL` that is not in `$S/baseline.txt`; both Well tests end in their pass line.
- [ ] **Step 44** [V]: **PHASE 2 EXIT GATE**: `git -C $X merge-base --is-ancestor develop HEAD && echo CURRENT` prints `CURRENT`; Step 43 holds.

### Phase 2 Definition of Done
The branch is zero commits behind develop; no new failure; one signed or to-be-re-signed merge commit.

## PHASE 3: THE REAL REVERT, TEST FIRST (Steps 45-80)

**Goal**: `RevertAction` restores a snapshot through the same gates as a write, and a revert can be asked for and signed through zhen-claude like any other approval. No HTTP route: that half is S-KEY-GATE's (ADR-157 section 3).
**Prerequisite**: P2 · **Time**: 4 to 5 h · **Agent**: Coordinator

Shape, from review finding F1 and ADR-157 section 3:

| Piece | What it does |
|---|---|
| Snapshot metadata | `saveSnapshot` records `{"existed": true|false}`: whether the file was there before the write. `WriteFile` knows (it already tells an absent file from an unreadable one, F2); `PatchFile` is always `true` |
| Snapshot read | the store returns the whole record: resource type, resource id (the path), before, after, and `existed` with a flag saying whether the row carries it. A row from before this change carries none |
| `RevertAction(ctx, actionID, expectSHA)` | in this order: audit row first; load the record; type must be `file`; the path passes the validator `WriteFile` uses; `len(before) <= MaxWriteBytes`; read the file beneath its root; its SHA-256 must equal the SHA-256 of `after` (and `expectSHA` when given); snapshot the revert itself (before = what is there, after = what goes back); then replace beneath the root when `existed`, or unlink beneath the root when not; complete the audit row |
| Refusals | file changed since the write (`ErrRevertStale`); a row with no `existed` and an empty `before` (`ErrRevertAmbiguous`: an absent file and an empty one cannot be told apart); no snapshot; a path outside the root; a snapshot store that fails (nothing is written) |
| Tool | `revert_action` with `{"action_id": N, "expect_sha256": "..."}`, a third executor tool beside `write_file` and `patch_file` |
| Migration | `067_zhen_confirm_revert.sql` in `unheaded_zhen`: the `tool` CHECK gains `revert_action` |
| zhen-claude | `zhen-claude confirm revert <action-id>` queues the row and signs it with both signatures, as `approve` does for a write |

### Snapshot record

- [ ] **Step 45** [R] ~10m: Read `pkg/champion/write.go` whole, `pkg/champion/champion.go` (the snapshot store interface and the in-memory store the tests use), `pkg/champion/pgstore/pgstore.go` lines 170-210, and the `zhen_action_snapshots` definition in `db/migrations/052_zhen_schema.sql`. Note the name of the path validator `WriteFile` calls and whether the table has a `metadata` column.
- [ ] **Step 46** [V] ~1m: `SaveSnapshot` already takes a `metadata` argument (today `nil`) and the table stores it. If the table has no metadata column → Step 47; else Step 48.
- [ ] **Step 47** [D][DECIDE] ~20m: No metadata column. RECOMMENDATION: add `existed boolean` (nullable) to `zhen_action_snapshots` inside migration 067 instead of JSON. Rationale: one typed column, null means "row from before". Override only if `scripts/well/` lint refuses the column: then store `existed` as a prefix-free second row is NOT acceptable; write `[STUCK]`.
- [ ] **Step 48** [CODE][TEST] ~20m: New test file `pkg/champion/revert_test.go`, red first: `TestSnapshotRecordsExisted` (a write to a new path saves `existed=false`; a write over a file and a patch save `existed=true`).
- [ ] **Step 49** [B] ~1m: `cd /home/govan/tmp/wt/zhen-executor && go test ./pkg/champion/ -run TestSnapshotRecordsExisted 2>&1 | tail -5` → fails (red).
- [ ] **Step 50** [CODE] ~30m: `saveSnapshot` gains `existed bool` and passes it as metadata; `WriteFile` and `patchFile` pass the right value; the store interface gains `GetSnapshotRecord(ctx, actionID)` returning the whole record; implement it in the in-memory store and in `pgstore` (parameterized query, no string building).
- [ ] **Step 51** [B][V] ~1m: Step 49's command → `ok`. `go test -race ./pkg/champion/... 2>&1 | tail -4` → all ok.
- [ ] **Step 52** [C] ~2m: Commit (files by name).

### The revert

- [ ] **Step 53** [CODE][TEST] ~40m: In `revert_test.go`, red first, one test each:
  - `TestRevertRestores`: write over a file, revert, the file holds the old bytes and its mode is unchanged.
  - `TestRevertDeletesNewFile`: write a new file, revert, the file is gone and its directory stays.
  - `TestRevertRefusesChangedFile`: write, change the file by hand, revert → `ErrRevertStale`, file untouched.
  - `TestRevertRefusesWrongExpect`: `expectSHA` that is not the file's hash → `ErrRevertStale`.
  - `TestRevertRefusesAmbiguous`: a record with no `existed` and `before=""` → `ErrRevertAmbiguous`.
  - `TestRevertSnapshotFirst`: the store's save fails → an error, file untouched.
  - `TestRevertStaysInRoot`: a record whose path is outside the root, has `..`, or is a symlink out → refused, nothing outside changes.
  - `TestRevertTwice`: the second revert of the same action → `ErrRevertStale`.
  - `TestRevertOfRevert`: reverting the revert's own action id puts the write's bytes back.
  - `TestRevertAudited`: one audit row `completed` on success and one `failed` with the reason on each refusal.
- [ ] **Step 54** [B] ~1m: `go test ./pkg/champion/ -run 'TestRevert' 2>&1 | tail -15` → red (the old `TestRevertRefusesUntilBuilt` is deleted in Step 55).
- [ ] **Step 55** [CODE] ~60m: Implement `RevertAction(ctx, actionID int64, expectSHA string) error` in `pkg/champion/write.go` in the order of the table above. Add `removeBeneath(absPath)` beside `writeBeneath` (open the root, `unlinkBeneath`). Delete `ErrRevertNotBuilt` and `TestRevertRefusesUntilBuilt`. Update every caller of `RevertAction` (`git grep -n 'RevertAction(' -- '*.go'`).
- [ ] **Step 56** [B][V] ~2m: `go test -race ./pkg/champion/... 2>&1 | tail -5` → ok; `go vet ./pkg/champion/...` clean.
- [ ] **Step 57** [B][V] ~10m: Each refusal bites. For each of these one-line mutants, apply it, run `go test ./pkg/champion/ -run TestRevert`, see red, undo with `git checkout -- pkg/champion/write.go`: (a) skip the hash comparison; (b) skip the snapshot of the revert; (c) always replace, never unlink; (d) skip the path validator. Write the four results to `$S/revert-mutants.txt`.
- [ ] **Step 58** [V] ~10s: four `red` lines. A mutant that stays green → add the missing assertion, repeat Step 57 for it.
- [ ] **Step 59** [B] ~3m: The path gate's fuzz targets still pass with the revert in: `cd /home/govan/tmp/wt/zhen-executor && git grep -n 'func Fuzz' pkg/champion | head` then, for each target named, `go test ./pkg/champion/ -run '^$' -fuzz '^<name>$' -fuzztime 30s 2>&1 | tail -2`. None exists → write "no fuzz target in pkg/champion" in `$S/revert-mutants.txt` and go on.
- [ ] **Step 60** [C] ~2m: Commit.

### The tool, the table and the signer

- [ ] **Step 61** [R] ~10m: Read `db/migrations/062_zhen_confirm_signed.sql` (how it alters `zhen_pending_confirmations`), `scripts/well/zhen-schema-changes.txt`, and section 9 of `scripts/well/test-zhen-confirm.sh`.
- [ ] **Step 62** [W] ~20m: `db/migrations/067_zhen_confirm_revert.sql` in the style of 062: replace the `tool` CHECK so it also admits `revert_action`; nothing else. Add `unheaded_zhen    067_zhen_confirm_revert.sql` (with `superuser` only if 062's line has it) to `db/migrations/MANIFEST` after 066, with a one-line comment; add its line to `scripts/well/zhen-schema-changes.txt`.
- [ ] **Step 63** [W] ~20m: `scripts/well/test-zhen-confirm.sh`: a new section: `app_zhen` inserts a pending `revert_action` row; `runbook_execute` is still refused; the count of checks in the script's last line goes up to match.
- [ ] **Step 64** [B][V] ~5m: `scripts/well/test-zhen-confirm.sh 2>&1 | tail -4 && scripts/well/test-zhen-database.sh 2>&1 | tail -3` → both pass; `scripts/check-well-lint.sh 2>&1 | tail -3` (or the gate `scripts/check-gates-can-fail.sh --list | grep -i well` names) passes.
- [ ] **Step 65** [C] ~2m: Commit.
- [ ] **Step 66** [CODE][TEST] ~40m: `cmd/zhen-agentd/executor_test.go`, red first: `TestExecutorReverts` (a signed, approved `revert_action` row restores the file and the row ends `executed`); extend `TestExecutorToolsAndRoots` (three tools, a fourth is refused); extend `TestExecutorRefuses` with an unsigned and a wrongly signed `revert_action` row; `TestExecutorRevertStale` (the file changed → the row ends `failed`, the file untouched).
- [ ] **Step 67** [CODE] ~40m: `cmd/zhen-agentd/executor.go`: admit `revert_action`; parse `action_id` (a positive integer) and `expect_sha256` (64 lowercase hex or absent) strictly, refuse unknown fields; call `RevertAction`. The comment at the top of the file names three tools.
- [ ] **Step 68** [B][V] ~3m: `go test -race ./cmd/zhen-agentd/... 2>&1 | tail -5` → ok.
- [ ] **Step 69** [DECIDE] ~5m: What the signed call binds. RECOMMENDATION: `action_id` and `expect_sha256`, where zhen-claude reads the snapshot's `after` hash through its own Well login, so the person's two signatures cover the exact bytes that will be replaced. Rationale: ADR-157 section 3 binds the API's challenge to "the hash the file must have"; the two paths should bind the same thing. Override only if zhen-claude's login cannot read `zhen_action_snapshots` and granting it would need more than SELECT on that one table: then bind `action_id` alone and write that down in the wiki step (the executor still refuses a changed file).
- [ ] **Step 70** [CODE][TEST] ~30m: `cmd/zhen-claude/confirm_cmd_test.go`, red first: `TestConfirmCmd_Revert` (queues a `revert_action` row for the action id, shows the path and both hashes before signing, signs with both signatures; an unknown action id is refused with exit 1 and nothing queued).
- [ ] **Step 71** [CODE] ~50m: `cmd/zhen-claude/confirm_cmd.go`: subcommand `revert <action-id>`; the usage line gains it; it reuses the signing path `approve -for-daemon` uses (`confirm_device.go`), nothing new for the device.
- [ ] **Step 72** [B][V] ~3m: `go test -race ./cmd/zhen-claude/... ./pkg/zhenapproval/... ./pkg/claudebridge/... 2>&1 | tail -6` → ok.
- [ ] **Step 73** [C] ~2m: Commit.

### Words that match the code

- [ ] **Step 74** [W] ~15m: `wiki/Zhen-Agents.md`: a "Reverting a write" part: what a revert does and refuses, `zhen-claude confirm revert <id>`, that the API path is not built (ADR-157). `docs/security/zhen-executor-review-brief.md`: claim 6 reads "Only `write_file`, `patch_file` and `revert_action`"; a new claim 9 "A revert restores only the write's own bytes, through the write's gates" with its tests.
- [ ] **Step 75** [B] ~2m: Man page and inventories: `cd /home/govan/tmp/wt/zhen-executor && scripts/gen-man.sh 2>&1 | tail -2; go run ./cmd/crypto-inventory scan --out compliance/crypto/cbom.cdx.json; git status --short`
- [ ] **Step 76** [C] ~2m: Commit the docs and regenerated files by name.
- [ ] **Step 77** [B] ~30m: V-SUITE with `D=$X TAG=exec-revert`.
- [ ] **Step 78** [V] ~1m: no new `FAIL`.
- [ ] **Step 79** [B][V] ~2m: `cd /home/govan/tmp/wt/zhen-executor && git grep -n 'ErrRevertNotBuilt\|restore the file by hand' | wc -l` → `0`.
- [ ] **Step 80** [V]: **PHASE 3 EXIT GATE**: Steps 58, 64, 72, 78 and 79 hold.

### Phase 3 Definition of Done
Ten revert tests, four mutants red, one migration with its manifest and fingerprint lines, three executor tools, no HTTP route added, the wiki and the brief say what the code does.

## PHASE 4: THE EXECUTOR IS REVIEWED AND MERGED, OFF (Steps 81-100)

**Goal**: a reviewer who did not write the code finds nothing medium or higher; the branch is on develop; the executor is still off everywhere.
**Prerequisite**: P3 · **Time**: 2.5 to 3.5 h · **Agent**: Coordinator, plus one fresh reviewer

- [ ] **Step 81** [B] ~25m: V-GATES with `D=$X TAG=exec-pre-review`.
- [ ] **Step 82** [V] ~2m: every gate passes, or a red gate is in `$S/baseline.txt`. A new red gate is fixed in the code, never by a baseline line; `docs/security/nosec-baseline.txt` grows only by a line the ratchet's header allows, with its reason in the commit.
- [ ] **Step 83** [W] ~5m: Write `$S/review-prompt.txt` from Appendix D, filling in the branch tip.
- [ ] **Step 84** [B] ~45m: Start one fresh reviewer (a subagent with no part of this session's context, read-only tools plus `go test`), give it `$S/review-prompt.txt`, wait for `$S/executor-review-3.md`.
- [ ] **Step 85** [D][ESCALATE] ~1m: No way to start a fresh reviewer in this session → the merge waits. Write `[STUCK]` on Steps 84 to 96 ("needs an independent review"), leave the branch green and current, go to Phase 5. Do not review your own code and call it independent.
- [ ] **Step 86** [V] ~2m: The record ends with `VERDICT: ready` or `VERDICT: not ready`, and a table of findings with severities.
- [ ] **Step 87** [CODE] ~60m: Fix every finding of medium or higher, each with a test that fails without the fix; fix low findings that take under 15 minutes each; list the rest in `$S/executor-open-lows.txt`. Commit per finding.
- [ ] **Step 88** [B] ~30m: After fixes: one more fresh reviewer on the fixes only (Step 84 again with the new tip). At most two rounds.
- [ ] **Step 89** [V] ~1m: the last record says `VERDICT: ready` and holds no open finding of medium or higher. Not so after two rounds → `[STUCK]`: the branch stays unmerged, its findings go in the hand-off.
- [ ] **Step 90** [B] ~2m: Append both records to `/home/govan/tmp/zhen-executor-review-2026-12-02.md` under a heading "Third review, 2026-12-NN (S-HOMECOMING)".
- [ ] **Step 91** [B] ~30m: V-SUITE and V-GATES with `D=$X TAG=exec-final`.
- [ ] **Step 92** [V] ~1m: nothing new red.
- [ ] **Step 93** [B] ~1m: The executor is off as shipped
  ```bash
  cd /home/govan/tmp/wt/zhen-executor && go test ./cmd/zhen-agentd/ -run TestExecutorConfig -v 2>&1 | tail -3; grep -rn -- '-executor\|EXECUTOR' deploy/systemd/zhen-agentd*.service modules/zhen 2>/dev/null | head -5; systemctl cat zhen-agentd 2>/dev/null | grep -ci 'executor'
  ```
- [ ] **Step 94** [V] ~10s: the test passes; no unit file in the tree turns it on; the installed unit prints `0`.
- [ ] **Step 95** [C] ~2m: **MERGE** into develop, alone in its command
  ```bash
  cd /home/govan/tmp/unheaded && test -z "$(git status --short --untracked-files=no)" && { git merge --no-ff -S -q feat/zhen-executor -m 'Merge feat/zhen-executor: signed approvals, the executor and its revert, off' || { git merge --abort 2>/dev/null; git merge --no-ff --no-gpg-sign -q feat/zhen-executor -m 'Merge feat/zhen-executor: signed approvals, the executor and its revert, off'; }; }; git log -1 --format='%h %G? %s'
  ```
- [ ] **Step 96** [B] ~45m: In a separate command: `git -C $C checkout -q --detach develop`, then V-SUITE and V-GATES with `D=$C TAG=after-exec-merge`.
- [ ] **Step 97** [V] ~1m: nothing new red. Red → fix on develop in the code, one commit per cause; if not fixed in two tries, `git revert -m 1 <merge>` and `[STUCK]`.
- [ ] **Step 98** [B] ~1m: `cd /home/govan/tmp/unheaded && git worktree remove /home/govan/tmp/wt/zhen-executor && git branch -d feat/zhen-executor && echo GONE`
- [ ] **Step 99** [W] ~5m: `docs/adr/ADR-157-admin-login-with-security-keys.md`: a dated line under "Where things stand": the shared revert gate and the zhen-claude path are on develop (commit); the API path waits for S-KEY-GATE. Commit.
- [ ] **Step 100** [V]: **PHASE 4 EXIT GATE**: `git branch --no-merged develop | grep -c zhen-executor` prints `0`; Step 97 holds; the executor is off.

### Phase 4 Definition of Done
One merge commit; the review record appended; migrations 062, 064 and 067 are in the manifest and applied to no live database (S-LOOSE-ENDS applies them); nothing installed on a host.

## PHASE 5: THE COMPOSE LANE COMES HOME, WITH THE STACK (Steps 101-128)

**Goal**: `sprint/s-west-ground-compose` is on develop, and because the next `compose up` applies it, the stack is restored in the same phase and every container is proven to have its pid limit and its slice. These are plan 4's Steps 215 to 233; the rest of plan 4 stays with Stevie present.
**Prerequisite**: P0 · **Time**: 1.5 to 2 h · **Agent**: Coordinator

- [ ] **Step 101** [R] ~10m: Read `docs/battle-plans/S-WEST-GROUND-battle-plan.md`, Phase 7, Steps 215 to 233, with their 2026-11-18 amendments. They are this phase's authority; where this plan is shorter, that text wins.
- [ ] **Step 102** [DECIDE] ~2m: Run these steps here, without Stevie. RECOMMENDATION: yes. Rationale: the lane cannot merge safely any other way (after the merge, whoever next starts the stack applies it unverified); it moves no database and loads no firewall, which were the two reasons plan 4 is attended; the stack is down, so nothing running is recreated; the undo is one revert and one `compose up`. Override only if Step 106 finds a reader of the old cgroup path that develop does not fix: then drop the `cgroup_parent` line from the lane's anchor (pid limits only) as plan 4's Step 219 says.
- [ ] **Step 103** [B] ~5m: Develop into the lane, then its gates (plan 4 Step 215)
  ```bash
  cd /home/govan/tmp/wt/S-WEST-GROUND-compose && { git merge --no-ff -S -q develop -m 'Merge develop into sprint/s-west-ground-compose' || { git merge --abort 2>/dev/null; git merge --no-ff --no-gpg-sign -q develop -m 'Merge develop into sprint/s-west-ground-compose' || { git merge --abort; echo MERGE_CONFLICT; }; }; }; bash scripts/test-check-compose-pids.sh >/dev/null && scripts/check-compose-pids.sh && echo PIDS_OK
  ```
- [ ] **Step 104** [V] ~1m: `PIDS_OK`, no `MERGE_CONFLICT`.
- [ ] **Step 105** [D] ~40m: `MERGE_CONFLICT` (develop added Tyrin-era services or removed one the lane edited): plan 4's Step 217: a fresh lane from develop taking the lane's two scripts, then the `x-ground` anchor on every service develop now has. `scripts/check-compose-pids.sh` must pass. Two tries, then `[STUCK]`.
- [ ] **Step 106** [B] ~2m: Who reads a container's cgroup by its old path (plan 4 Step 218)
  ```bash
  cd /home/govan/tmp/unheaded && git grep -n -F 'system.slice/docker-' develop -- ':!docs' ':!wiki' | cut -c1-160; sudo grep -rln -F 'system.slice/docker-' /usr/local/bin /usr/local/lib/unheaded /etc/systemd/system 2>/dev/null | head
  ```
- [ ] **Step 107** [V] ~1m: no hit, or only huginn's test fixtures (`cmd/huginn/cgroups.go` walks any slice). Another hit → Step 102's override.
- [ ] **Step 108** [S][B] ~2m: The four slices on the host (plan 4 Step 220)
  ```bash
  cd /home/govan/tmp/unheaded/deploy/systemd && sudo install -m 0644 unheaded.slice unheaded-host.slice unheaded-env.slice tenant.slice /etc/systemd/system/ && sudo systemctl daemon-reload && sudo systemctl start unheaded.slice unheaded-host.slice unheaded-env.slice tenant.slice && for s in unheaded unheaded-host unheaded-env tenant; do echo "$s $(systemctl is-active $s.slice) $(systemctl show $s.slice -p ControlGroup --value)"; done
  ```
  **Rollback** (only with no member left): `sudo systemctl stop tenant.slice unheaded-env.slice unheaded-host.slice unheaded.slice && sudo rm /etc/systemd/system/{unheaded,unheaded-host,unheaded-env,tenant}.slice && sudo systemctl daemon-reload`
- [ ] **Step 109** [V] ~10s: four `active`; groups `/unheaded.slice`, `/unheaded.slice/unheaded-host.slice`, `/unheaded.slice/unheaded-env.slice`, `/tenant.slice`.
- [ ] **Step 110** [B] ~1m: Before: `sudo docker ps -q | wc -l` (expect `0`, the stack is down; if not 0, the stack is up: note it, the recreate in Step 115 then restarts every container once, behind Appendix B's silence) and `cd /home/govan/tmp/unheaded && sudo docker compose config --services | sort > $S/services.before; wc -l < $S/services.before`
- [ ] **Step 111** [B] ~10m: The lane's own checks before it merges: `cd /home/govan/tmp/wt/S-WEST-GROUND-compose && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin python3 -m pytest -q tests/scripts/test_compose_host_values.py 2>&1 | tail -3; scripts/check-compose-secrets.sh && scripts/check-unit-ceilings.sh && echo LANE_GATES_OK`
- [ ] **Step 112** [V] ~10s: tests pass, `LANE_GATES_OK`.
- [ ] **Step 113** [C] ~2m: **MERGE** into develop, alone in its command (plan 4 Step 223)
  ```bash
  cd /home/govan/tmp/unheaded && test -z "$(git status --short --untracked-files=no)" && { git merge --no-ff -S -q sprint/s-west-ground-compose -m '[PLAN S-WEST-GROUND] Phase 7: a pid limit and the env slice for every container' || { git merge --abort 2>/dev/null; git merge --no-ff --no-gpg-sign -q sprint/s-west-ground-compose -m '[PLAN S-WEST-GROUND] Phase 7: a pid limit and the env slice for every container'; }; }; git log -1 --format='%h %G? %s'
  ```
- [ ] **Step 114** [S][B][V] ~2m: It renders (plan 4 Step 224)
  ```bash
  cd /home/govan/tmp/unheaded && sudo docker compose config -q && echo CONFIG_OK; c=$(sudo docker compose config 2>/dev/null); echo "services $(wc -l < $S/services.before) pids $(grep -c 'pids_limit:' <<<"$c") parent $(grep -c 'cgroup_parent: unheaded-env.slice' <<<"$c") anon $(grep -c 'AUTH_ANONYMOUS_FROM' <<<"$c")"; unset c
  ```
  Expect `CONFIG_OK`, `pids` and `parent` equal to `services`. Not equal → a service lacks the anchor: add `<<: *ground` to it on develop, commit, repeat.
- [ ] **Step 115** [DECIDE] ~2m: Plan 4's Step 225 asks Stevie to add west's `AUTH_ANONYMOUS_FROM` line (the link to east and the overlay) to west's compose secrets file. RECOMMENDATION: do not add it. Rationale: without it the default trusts loopback and Docker's ranges only, which is the tighter setting; widening who may read without a credential is Stevie's. Override: none. Consequence to check in Step 120: a scrape that reaches the board or the dashboard from the link or the overlay would now get 401.
- [ ] **Step 116** [S][B] ~10m: Restore the stack: Appendix B1, all of it.
- [ ] **Step 117** [B][V] ~3m: Every container has its limit and its slice (plan 4 Step 229)
  ```bash
  for c in $(sudo docker ps --filter name=unheaded --format '{{.Names}}' | sort); do id=$(sudo docker inspect -f '{{.Id}}' $c); p=/sys/fs/cgroup/unheaded.slice/unheaded-env.slice/docker-$id.scope; echo "$c $(sudo docker inspect -f '{{.HostConfig.PidsLimit}}' $c) $( [ -d $p ] && cat $p/pids.max || echo NOT_IN_SLICE)"; done | tee $S/after.containers; ls -d /sys/fs/cgroup/system.slice/docker-*.scope 2>/dev/null | wc -l
  ```
  Expect `512 512` on every line, `2048 2048` for ClickHouse, no `NOT_IN_SLICE`, and `0`.
- [ ] **Step 118** [D] ~10m: `NOT_IN_SLICE` → `sudo docker inspect -f '{{.HostConfig.CgroupParent}}' <c>`; empty → `sudo docker compose up -d --no-build --no-deps --force-recreate <service>`. Docker refused the parent → `sudo journalctl -u docker --since -10min --no-pager | tail -5`. Two tries, then Step 127's rollback and `[STUCK]`.
- [ ] **Step 119** [B] ~1m: `sudo docker ps --format '{{.Names}} {{.Status}}' | grep -vc healthy; sudo docker ps -q | wc -l` and compare the names with `$S/services.before`.
- [ ] **Step 120** [B][V] ~5m: Ten minutes after Step 116: targets and alerts
  ```bash
  curl -s 'http://127.0.0.1:9090/api/v1/query' --data-urlencode 'query=up == 0' | jq -r '.data.result[] | .metric.job + " " + .metric.instance'; curl -s http://127.0.0.1:9090/api/v1/alerts | jq -r '.data.alerts[] | select(.state=="firing") | .labels.alertname' | sort | uniq -c
  ```
  Expect no target down but east's trace-collector (disabled there, FND-044), and only the three standing alerts. [D] The port answers nothing → `sudo docker port unheaded-prometheus`. A target down with 401 → that scrape came from outside the default networks: write it into the hand-off with Step 115's line as the fix for Stevie; do not add the line.
- [ ] **Step 121** [B][V] ~1m: `awk '{s+=$2} END{print s, s/115473}' $S/after.containers` → a sum of 15,360 or less and a share under 0.15; `cd /home/govan/tmp/unheaded && scripts/check-compose-pids.sh` passes.
- [ ] **Step 122** [B] ~45m: `git -C $C checkout -q --detach develop`, then V-SUITE and V-GATES with `D=$C TAG=after-lane-merge`.
- [ ] **Step 123** [V] ~1m: nothing new red.
- [ ] **Step 124** [W][C] ~10m: `docs/battle-plans/progress/S-WEST-GROUND-progress.md`: a dated entry: Steps 215 to 233 run under S-HOMECOMING on Stevie's 2026-12-10 word about unmerged branches, with the merge commit, Step 117's result and Step 115's decision; Steps 234 to 244 (the host units' slices) and every other phase stay plan 4's. Add the two calls (Steps 102 and 115) to the "Decided by Claude, reviewable" table of `docs/battle-plans/DECISION-PACK-2026-11-18.md`. Commit both.
- [ ] **Step 125** [B] ~1m: `cd /home/govan/tmp/unheaded && git worktree remove /home/govan/tmp/wt/S-WEST-GROUND-compose && git branch -d sprint/s-west-ground-compose && echo GONE`
- [ ] **Step 126** [B] ~2m: Reruns after the down time: Appendix B2 (backups, health sweep; ioc-audit an hour later).
- [ ] **Step 127** [D] ~10m: **Rollback of this phase**: `cd /home/govan/tmp/unheaded && git revert -m 1 <Step 113's merge>` (signed or not, as COMMIT does), then `sudo docker compose up -d --no-build` and the same in `monitoring/`: the containers come back without limits in `system.slice`. The slices stay, empty.
- [ ] **Step 128** [V]: **PHASE 5 EXIT GATE**: Steps 117, 120, 121 and 123 hold; `git branch --no-merged develop | grep -c west-ground` prints `0`; the stack is up.

### Phase 5 Definition of Done
One merge; the stack running under it; plan 4's progress file and the decision pack say what was done and by whose word.

## PHASE 6: THE HOP ENFORCE CLASSES ARE BUILT, TESTED AND MERGED (Steps 129-154)

**Goal**: the WIP on `fix/row41-hop-enforce` becomes built and tested code: under the `hop-enforce` feature the four classes of ADR-125's Scope ruling are dropped, with one lab case each. The default object does not change. Enforce stays refused.
**Prerequisite**: P0 · **Time**: 3 to 4 h · **Agent**: Coordinator · needs nightly Rust, bpf-linker and sudo (all on west)

- [ ] **Step 129** [R] ~15m: Read ADR-125 "Scope ruling 2026-11-21" and "Hop limit 2026-11-24"; `git -C $H show --stat HEAD`; the diff of the WIP's four files. The commit says: not built, not tested.
- [ ] **Step 130** [B] ~2m: Bring it onto today's develop: `cd /home/govan/tmp/wt/row41-hop && git rebase develop; git status --short | head`
- [ ] **Step 131** [V] ~10s: the rebase finished, or stopped on a conflict in `ebpf/hop-ebpf/src/main.rs` (develop's hop-limit drop of 2026-11-24 touched the same exits).
- [ ] **Step 132** [D] ~40m: Conflict: keep develop's hop-limit drop in the default object exactly as it is, and re-apply the WIP's intent around it: under `#[cfg(feature = "hop-enforce")]` only, `run_checks` runs ahead of the three early exits. `git add` the file, `git rebase --continue`. Not resolved in 40 minutes → `git rebase --abort`, `git reset --hard develop` on this branch (its old tip is in `refs/backup/homecoming/fix/row41-hop-enforce`) and write the change anew from ADR-125's "What the code change will have to carry", using the WIP diff as notes.
- [ ] **Step 133** [B] ~10m: Build both objects and load them: `cd /home/govan/tmp/wt/row41-hop && scripts/check-ebpf-loads.sh 2>&1 | tail -12`
- [ ] **Step 134** [V] ~1m: every program loads; both `ebpf/target/load-gate/default/.../hop-ebpf` and `.../hop-enforce/.../hop-ebpf` exist.
- [ ] **Step 135** [D] ~30m: A compile error → fix it (the WIP never compiled). The verifier rejects the hop-enforce object on kernel 7.0 → read the last 30 lines of the verifier log the gate prints; the usual cause is a bound the verifier no longer proves after the checks moved: mask the offset again after `run_checks`. Two tries, then `[STUCK]` with the log saved to `$S/hop-verifier.log`.
- [ ] **Step 136** [B] ~3m: Unit tests of the shared step: `cd /home/govan/tmp/wt/row41-hop/ebpf && cargo test -p monad-common hop 2>&1 | tail -6`
- [ ] **Step 137** [V] ~10s: ok.
- [ ] **Step 138** [CODE][TEST] ~40m: `tests/hopchecks/hop_checks_linux_test.go`: one enforce case per class, each asserting the verdict and the counter: (1) bad CRC → dropped, counted; (2) CHAOS flag → dropped, counted; (3) at the CONFIG key 3 limit → dropped (the default object's case already exists: assert it for the enforce object too); (4) a deploy ring with no validator → dropped. And for each, the same packet under observe and off behaves as before. The WIP holds drafts of these: keep what is right.
- [ ] **Step 139** [B] ~10m: As root, in the lab: `cd /home/govan/tmp/wt/row41-hop && scripts/test-go-root.sh 2>&1 | tail -15`
- [ ] **Step 140** [V] ~1m: `tests/hopchecks` passes on both objects with the new cases counted; no skip.
- [ ] **Step 141** [D] ~30m: A case fails → decide from ADR-125's table whether the code or the test is wrong; the table wins. Two tries per case, then `[STUCK]` for this phase.
- [ ] **Step 142** [B][V] ~5m: The cases bite: build the hop-enforce object once with the `run_checks` move reverted (a scratch edit, undone with `git checkout -- ebpf/hop-ebpf/src/main.rs`), run Step 139's hopchecks part, see the four new cases red. Write the result to `$S/hop-mutant.txt`.
- [ ] **Step 143** [B] ~3m: Instruction ratchet: `cd /home/govan/tmp/wt/row41-hop && scripts/check-ebpf-insns.sh 2>&1 | tail -8`
- [ ] **Step 144** [V] ~1m: passes with the default `hop_xdp` count unchanged from develop's baseline row. If the baseline also holds a hop-enforce row and it grew: `scripts/check-ebpf-insns.sh --update`, and the commit message gives the old count, the new count and "run_checks ahead of the early exits (ADR-125)". Growth past the gate's limit → `[STUCK]`.
- [ ] **Step 145** [B][V] ~2m: Enforce is still refused where it must be: `cd /home/govan/tmp/wt/row41-hop && go test ./pkg/hoprules/ ./cmd/unheaded-cli/... 2>&1 | tail -4 && git grep -n 'FND-033' pkg/hoprules | head -3` → tests ok, `EnforceBlockers` still names FND-031, FND-033 and FND-035.
- [ ] **Step 146** [W] ~15m: `docs/adr/ADR-125-hop-checks.md`: a new dated section "Built 2026-12-NN": the commit, the four cases, both verified instruction counts on kernel 7.0, and that enforce is still refused. `compliance/findings/register.yaml`, FND-033: one sentence added to `plan:` with the same facts; status unchanged (its verify text says "Stevie rules"). The wiki page that describes hop modes (`git grep -ln 'hop-enforce' wiki/`): the four classes under enforce.
- [ ] **Step 147** [C] ~3m: Commit the new work on top of the rebased WIP commit, files by name, with a real subject (`fix(hop): under hop-enforce the four classes are dropped (ADR-125)`). The WIP commit's own message stays as history.
- [ ] **Step 148** [B] ~45m: V-SUITE and V-GATES with `D=$H TAG=hop`.
- [ ] **Step 149** [V] ~1m: nothing new red.
- [ ] **Step 150** [C] ~2m: **MERGE** into develop, alone in its command (the same guarded form as Step 95, branch `fix/row41-hop-enforce`, message `Merge fix/row41-hop-enforce: enforce covers the four classes, lab build only (ADR-125)`).
- [ ] **Step 151** [B] ~45m: `git -C $C checkout -q --detach develop`, then V-SUITE and V-GATES with `D=$C TAG=after-hop-merge`, and `cd $C && scripts/test-go-root.sh 2>&1 | tail -6`.
- [ ] **Step 152** [V] ~1m: nothing new red; root tests pass.
- [ ] **Step 153** [B] ~1m: `cd /home/govan/tmp/unheaded && git worktree remove /home/govan/tmp/wt/row41-hop && git branch -d fix/row41-hop-enforce && echo GONE`
- [ ] **Step 154** [V]: **PHASE 6 EXIT GATE**: `git branch --no-merged develop | grep -c hop` prints `0`; Steps 140, 142, 144, 145 and 152 hold.

### Phase 6 Definition of Done
Four lab cases, one mutant red, the default object's count unchanged, enforce still refused, FND-033 open with its evidence and one question for Stevie in the hand-off: "is the row 41 ruling enough for FND-033's 'Stevie rules'?"

## PHASE 7: CLOSE (Steps 155-166)

**Goal**: the target is proven and the next session can read what happened.
**Prerequisite**: every earlier phase done or `[STUCK]` · **Time**: 40 min · **Agent**: Coordinator

- [ ] **Step 155** [B] ~30s: `cd /home/govan/tmp/unheaded && git branch --no-merged develop --format='%(refname:short)' | tee $S/unmerged.after; git worktree list`
- [ ] **Step 156** [V] ~10s: `$S/unmerged.after` is empty, or holds exactly the branches whose phase is `[STUCK]`.
- [ ] **Step 157** [B] ~1m: `git -C /home/govan/tmp/unheaded log --format='%h %G? %s' origin/develop..develop | tee $S/ahead.txt | awk '{print $2}' | sort | uniq -c` (how many commits are ahead, how many unsigned: `N`).
- [ ] **Step 158** [B] ~45m: If any merge happened after the last V-SUITE: `git -C $C checkout -q --detach develop`, then V-SUITE and V-GATES with `D=$C TAG=final`.
- [ ] **Step 159** [V] ~1m: nothing red that is not in `$S/baseline.txt`.
- [ ] **Step 160** [B] ~1m: `git -C /home/govan/tmp/unheaded worktree remove /home/govan/tmp/wt/homecoming-clean; git -C /home/govan/tmp/unheaded update-ref -d refs/backup/homecoming/feat/zhen-executor 2>/dev/null; true` Keep the backup ref of any branch that is `[STUCK]`; delete the refs of merged ones.
- [ ] **Step 161** [W] ~10m: `docs/battle-plans/SPRINT-SERIES-2026-12-10.md`: plan 1's State cell: closed with date, the three merge commits, or which phase is stuck and why.
- [ ] **Step 162** [W] ~10m: `/home/govan/tmp/next.md`: a new first section: what merged, what is stuck, the stack's state, how many commits are ahead and unsigned, the question on FND-033, Step 120's finding if any, and "migrations 062, 064 and 067 are unapplied live; the installed zhen-agentd and zhen-claude are the old builds (S-LOOSE-ENDS)".
- [ ] **Step 163** [W] ~5m: If any step is `[STUCK]`: the Stuck Report (step, symptom, tried, time, what it blocks, suggested fix) at the end of this file.
- [ ] **Step 164** [C] ~2m: Commit the series file and this plan's checked boxes.
- [ ] **Step 165** [V] ~1m: `git -C /home/govan/tmp/unheaded status --short` prints only `?? demos/doom/`.
- [ ] **Step 166** [V]: **PHASE 7 EXIT GATE and PLAN EXIT**: Steps 156, 159 and 165 hold.

### Post-execution Definition of Done
Every step is checked or `[STUCK]` with its record; zero new failures against the baseline; no dependency added; nothing pushed; the executor off; enforce refused.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A1. A merge into develop turned the suite red and two fixes did not hold.** `cd /home/govan/tmp/unheaded && git revert -m 1 <merge commit>`; rerun V-SUITE in `$C`; the branch still exists only if its delete step had not run: otherwise `git branch <name> <sha>` from `$S/tips.before` or `refs/backup/homecoming/<name>`. Mark the phase `[STUCK]`.

**A2. gpg does not answer.** Every commit command here falls back to `--no-gpg-sign`. Count the unsigned ones in Step 157 and say so in the hand-off. Do not wait for the key.

**A3. `scripts/ci-local.sh` left tracked files changed.** `git -C <dir> status --short`; if only `sbom/` files: `git -C <dir> checkout -- sbom/`. Anything else is a real finding: read it.

**A4. The stack does not come up in Step 116.** `sudo docker compose ps -a | grep -v healthy`; `sudo docker logs --tail 30 <name>`. A container that names `cgroup_parent` or `pids` → Step 127's rollback. PostgreSQL not ready → wait two minutes once; then Step 127's rollback. Never `docker compose down` (it would remove the containers' anonymous state).

**A5. A false intrusion page after Prometheus restarts.** Fixed on 2026-12-04 (`319dcb1e`: counters count only after five minutes of scraping). If one arrives anyway: nothing touched a decoy unless a decoy counter rose after the restore; say so in the hand-off. Do not connect to a decoy to check.

**A6. Context or usage runs out mid-phase.** Commit what is verified, write the step number reached at the top of `$S/progress.txt` and in `next.md`. The next session starts at Step 1 (it is read-only and quick), skips Step 6 if the refs exist, and resumes at the first unchecked step.

## APPENDIX B: THE STACK

**B1. Restore** (the procedure of 2026-12-08; monitoring first):
```bash
cd /home/govan/tmp/unheaded/monitoring && sudo docker compose up -d --no-build 2>&1 | tail -3
until curl -sf http://127.0.0.1:9093/-/ready >/dev/null; do sleep 3; done; echo ALERTMANAGER_READY
cd /home/govan/tmp/unheaded && scripts/monitoring/maintenance.sh 15m && scripts/monitoring/planned-stop.sh all 15m
cd /home/govan/tmp/unheaded && sudo docker compose up -d --no-build 2>&1 | tail -4
sudo systemctl reset-failed; sudo systemctl start unheaded-tyrin zhen-agentd 2>&1 | tail -2
sleep 120; sudo docker ps --format '{{.Names}} {{.Status}}' | grep -vc healthy; systemctl --failed --no-legend | head
```
Expect every container healthy but `unheaded-coredns` and `unheaded-vector` (no health check, on purpose). The compose `.env` files link into `/etc/unheaded` and need root: always `sudo docker compose`. Never print a value from them.

**B2. After a down time:**
```bash
sudo systemctl start unheaded-well-backup unheaded-zhen-backup unheaded-clickhouse-backup unheaded-victoria-backup unheaded-health-sweep; systemctl --failed --no-legend | head
```
`unheaded-ioc-audit` fails with "journal shipped in no hour" until an hour of shipping: start it 70 minutes after B1, not before. Haproxy on the host (`haproxy.service`, Pi-hole's front) is not the Kingdom's: if it is failed, `sudo systemctl restart haproxy` once and note the result.

**B3. The hold.** `~/tmp/west-hold.conf` stays `hold=true`. This plan never reboots, never powers off, never changes it.

## APPENDIX C: VERIFICATION BLOCKS

**COMMIT** (message already in `$S/msg.txt`, files already added by name):
```bash
git commit -q -S -F $S/msg.txt 2>/dev/null || git commit -q --no-gpg-sign -F $S/msg.txt; git log -1 --format='%h %G? %s'
```

**V-SUITE** (`D` = a checkout, `TAG` = a label):
```bash
cd $D && go build ./... && go vet ./... 2>&1 | tail -3; go test -race -count=1 ./... > $S/suite.$TAG.log 2>&1; echo "ok $(grep -c '^ok' $S/suite.$TAG.log) FAIL $(grep -c '^FAIL' $S/suite.$TAG.log)"; grep -E '^(FAIL|---  ?FAIL|panic:)' $S/suite.$TAG.log | head -20
```
A `FAIL` that passes alone three times with `-count=3` is a flake: name the test in the hand-off and go on. A `FAIL` that repeats is real.

**V-GATES** (the tree must be clean; `ci-local.sh` first, then the meta-gate, which runs every gate clean and provoked):
```bash
cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/ci-local.sh > $S/ci.$TAG.log 2>&1; tail -45 $S/ci.$TAG.log | grep -E 'PASS|FAIL|SKIP|passed|failed'; git checkout -q -- sbom/ 2>/dev/null; git status --short | head -3
cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --quick > $S/gates.$TAG.log 2>&1; tail -12 $S/gates.$TAG.log
```

## APPENDIX D: THE REVIEWER'S BRIEF (Step 83)

> You are reviewing code you did not write and know nothing about. Repository: `/home/govan/tmp/wt/zhen-executor`, branch `feat/zhen-executor` at `<tip>`. Read `docs/security/zhen-executor-review-brief.md` first: it lists nine claims and where each is tested. Then read `git diff develop...HEAD`. Change nothing in the tree.
>
> For each claim, find the code that makes it true and try to break it: remove or weaken the check in a copy made with `go test -overlay` from a scratch directory and see whether a test goes red. Give most of your time to the revert (`RevertAction` in `pkg/champion/write.go`, the `revert_action` tool in `cmd/zhen-agentd/executor.go`, `confirm revert` in `cmd/zhen-claude`): can it write outside the root, restore bytes that are not the write's own, run unsigned, run twice, delete a file it did not create, or leave a half-written file?
>
> Write `/home/govan/.local/state/unheaded/homecoming/executor-review-3.md`: method in five lines; a table `id | severity (critical, high, medium, low) | where | what an attacker or an accident does | fix`; which claims hold; and a last line that is exactly `VERDICT: ready` or `VERDICT: not ready`. A finding needs a file and line and, where you can, a probe test that shows it. No praise, no summary of what the code does.

## APPENDIX E: QUICK REFERENCE

| Thing | Where |
|---|---|
| Second review of the executor, with every fix | `/home/govan/tmp/zhen-executor-review-2026-12-02.md` |
| Plan 4, Phase 7 | `docs/battle-plans/S-WEST-GROUND-battle-plan.md`, Steps 215-244 |
| ADR-125's ruling on the four classes | `docs/adr/ADR-125-hop-checks.md`, "Scope ruling 2026-11-21" |
| Root tests | `scripts/test-go-root.sh` (finds packages by their "needs root" skip) |
| eBPF gates | `scripts/check-ebpf-loads.sh`, `scripts/check-ebpf-insns.sh [--update]` |
| The Well's throwaway tests | `scripts/well/test-zhen-confirm.sh`, `scripts/well/test-zhen-database.sh` |
| Re-sign before a push | `scripts/resign-unpushed.py . origin/develop --only-needed` (Stevie's key; the push is his) |

---

*S-HOMECOMING Battle Plan, forged 2026-12-10*
*8 Phases. 166 Steps. Three branches finished and brought into develop; nothing left outside it.*
