<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-LOOSE-ENDS BATTLE PLAN: 7 Phases, 124 Steps

**Date**: 2026-12-10
**Sprint**: S-LOOSE-ENDS: what is built and installed nowhere gets installed; what the documents say catches up with the code; plans 4 and 5 are made ready for their sitting. Plan 3 of `SPRINT-SERIES-2026-12-10.md`
**Prerequisite**: `develop` clean. Phase 4 needs S-HOMECOMING's Phase 4 merged; Phases 3 and 4 need the Kingdom stack up (this plan restores it if it is down)
**Target**: sessions in the Well are on for the three `pkg/bff` fronts on west and proven with a probe user; the executor's migrations are applied and its binaries installed, executor off; `serde_json` is bumped; every ADR status line named below matches the code; the two runbooks that name a deleted venv are fixed and the manifest resealed; plans 4 and 5 each carry a dated re-verification
**Estimated Duration**: 9 to 12 hours over 2 sessions, unattended
**Agent Strategy**: one coordinator. Phases 1, 2 and 5 touch only the repository and may run with the stack down. Phases 3 and 4 are live on west, one after the other
**Commit Cadence**: every 5 steps, at every exit gate, before every skip; signed or `--no-gpg-sign`; files by name; never pushed
**Stuck Protocol**: skip after 3x a step's estimate or 2 failed debug attempts. A live step that fails runs its own rollback first, then `[STUCK]`

## Answers this plan is built on

| Source | Ruled |
|---|---|
| Stevie, 2026-12-10 | finish what is half done; an agent may restore the stack when a live step needs it; plans 4 and 5 are re-verified now and run with him present |
| Decision pack 2026-11-18, row 44 | "Build server-side sessions: stored in the Well, extended while in use, capped at a maximum age, revocable from the CLI ... on a later deploy" |
| Answers 2026-11-24, third list, 6 | migrations 055 and 056: "leave until sessions move to the Well" |
| Decision pack row 7 | Claude seals `runbooks/MANIFEST.sha256` with the key made on west (`/etc/unheaded/keys/runbook-manifest.key`). The seal says the files are unchanged since sealing, not that a person read them |
| Pack, chief grants | secrets are used unprinted from `/etc/unheaded/compose.env`; Claude makes host keys and role passwords; a Well change runs behind a backup taken seconds before, with its rollback |
| Ask 39, 2026-12-07 | bump every advisory that has a fix, one commit per ecosystem, past the cooldown; `serde_json` 1.0.157 on or after 2026-12-14 |
| Standing | a dated record is never rewritten: a status that changed gets a new dated sentence; migration 063 is applied "by a person's call" and stays out of every batch here |

## Decisions this plan makes

| Step | Decision | Recommendation |
|---|---|---|
| 47 | Turn sessions in the Well on for dashboard-backend, kanban-app and wiki-server on west | Yes. It is what row 44 built; the undo is one variable per front and a restart. Tyrin stays in memory (migration 055 has no role for it) |
| 49 | Session limits | The defaults: idle 30 minutes, maximum age 12 hours |
| 76 | Install the executor-capable zhen-agentd and zhen-claude | Yes, with the executor off, so the installed binaries match the schema the migrations make |

## LEGEND

[B] Bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes west · [DECIDE] · [ESCALATE] · [STUCK] / [BLOCKED]

```
R=/home/govan/tmp/unheaded
S=/home/govan/.local/state/unheaded/loose-ends
CIV=/var/tmp/unheaded-sprint/civenv/bin
ENVF=/etc/unheaded/compose.env        # root's; values are never printed, grepped only by key name with -c
```
Repository work is done on `develop` in `$R` (small, reviewable commits; this plan has no branch) except Phase 2, which uses a worktree. COMMIT, V-SUITE, V-GATES and the stack procedures are in the appendices.

## DEPENDENCY MAP

```
P0 ─┬─► P1 truth pass (repo) ─────────────┐
    ├─► P2 serde_json (on or after 12-14) ─┤
    ├─► P3 sessions in the Well (live) ───┼─► P6 close
    ├─► P4 executor live (needs S-HOMECOMING P4) ─┤
    └─► P5 plans 4 and 5 re-verified ─────┘
```

---

## PHASE 0: PREFLIGHT (Steps 1-10)

**Goal**: know what is true before touching anything.
**Time**: 15 min (40 if the stack must be restored)

- [x] **Step 1** [B] ~30s: `cd /home/govan/tmp/unheaded && git branch --show-current && git status --short && git log -1 --format='%h %s' && mkdir -p /home/govan/.local/state/unheaded/loose-ends`
- [x] **Step 2** [V] ~10s: `develop`; only `?? demos/doom/` (and, before S-HOMECOMING's Phase 1, the two stray binaries).
- [x] **Step 3** [B] ~30s: `git branch --no-merged develop --format='%(refname:short)' | tee $S/unmerged.txt; git grep -c 'revert_action' -- cmd/zhen-agentd/executor.go | head -1`
- [x] **Step 4** [V] ~10s: Note in `$S/preflight.txt`: is `feat/zhen-executor` merged and `revert_action` on develop? No → Phase 4 is `[BLOCKED]`.
- [x] **Step 5** [B] ~30s: `date -u +%F; sudo docker ps -q | wc -l; systemctl --failed --no-legend | head -12`
- [x] **Step 6** [V] ~10s: Note the date (Phase 2 runs only on or after 2026-12-14) and whether the stack is up (17 or more containers).
- [x] **Step 7** [S][LIVE] ~15m: Stack down and Phase 3 or 4 is about to run → restore it: Appendix B1, then B2. Stack down and only Phases 1, 2, 5 are run this session → leave it.
- [x] **Step 8** [B] ~30s: `for k in BFF_DASHBOARD_BACKEND_PASSWORD BFF_KANBAN_APP_PASSWORD BFF_WIKI_SERVER_PASSWORD APP_ZHEN_EXEC_PASSWORD AUTH_SESSION_STORE WELL_MIGRATE_PASSWORD; do echo "$k $(sudo grep -c "^$k=." /etc/unheaded/compose.env)"; done` (counts only, never values).
- [x] **Step 9** [B] ~1m: With the stack up: `cd /home/govan/tmp/unheaded && sudo -E bash -c 'set -a; . /etc/unheaded/compose.env; set +a; go run ./cmd/well-migrate status' 2>&1 | tail -15` → which files are pending on the live Well. Write the list to `$S/pending.before` (expected: 055, 056, 063, and after S-HOMECOMING 062, 064, 067).
- [x] **Step 10** [V]: **PHASE 0 EXIT GATE**: `$S/preflight.txt` says which phases can run today.

## PHASE 1: THE DOCUMENTS CATCH UP (Steps 11-38)

**Goal**: every status line below says what is true today, each change backed by a command's output, none rewriting an earlier dated sentence.
**Prerequisite**: P0 · **Time**: 2.5 h

For each row: run the evidence command, then add one dated sentence to the ADR's status line (`2026-12-NN: ...`) and bring the `docs/adr/ADR-INDEX.md` row into line. Accepting a `Proposed` ADR is Stevie's: a built `Proposed` ADR stays `Proposed` and gains "built" with its commit.

| ADR | Index says | Evidence | What to write |
|---|---|---|---|
| 113 | Proposed; built 12-07 on `feat/tyrin` | `git log --oneline -1 1b3ac20e; systemctl is-enabled unheaded-tyrin` | merged `1b3ac20e`, live on west since 2026-12-07 with daily enrichment; acceptance waits for Stevie |
| 138 | built, installed nowhere | `systemctl is-enabled unheaded-zhen-ui-front; ls -la /usr/local/bin/zhen-ui-front` and the install's entry in `docs/battle-plans/progress/S-ZHEN-SWITCH-progress.md` | installed on west (date from the progress file) |
| 153 | not built | `ssh east 'systemctl is-active unheaded-honeypot unheaded-watch 2>/dev/null'; git log --oneline -1 f9bc4aa1` | built and live on east; alert mode since 2026-12-01 12:13Z; drill passed |
| 154 | Proposed; live on east | `ssh east 'systemctl list-units "unheaded-honeypot@*" --no-legend \| wc -l'` | three personas live since 2026-12-01; never connect to one to check |
| 039 | In Progress | `systemctl is-enabled unheaded-vor; curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:20110/health` (stack up) | Phase 2 is `vor` on 20110; Phase 1 (training data) left with the forge to `unheaded-forge` on 2026-11-04. Status: Phase 2 done, Phase 1 moved out |
| 029 | partly implemented | `git grep -n 'discover.subnets' -- configs wiki \| head -3` | Phase 4 (cross-host) is plan 6's (S-EAST-PAIR); nothing else open |
| 157 | Accepted, no plan | this series | its plan is S-KEY-GATE |
| 158 | Accepted | this series | its plan is S-FEDERATE |
| 150, 151 | Accepted, not built | series file | where their plans stand |

- [x] **Step 11** [B] ~5m: Run every evidence command of the table; save the outputs to `$S/evidence.txt` (east over ssh is read-only; with the stack down, mark the two curl rows "not checked, stack down" and do them in Phase 6).
- [x] **Step 12** [V] ~2m: Each row's evidence agrees with "What to write". A row whose evidence disagrees → write what the evidence shows, not what this table expected.
- [x] **Step 13** [W] ~40m: The dated sentences in the nine ADR files.
- [x] **Step 14** [W] ~20m: The matching rows of `docs/adr/ADR-INDEX.md`; the status counts at its top if a first word changed.
- [x] **Step 15** [B][V] ~2m: `PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --list | grep -i -E 'adr|doc|wiki'` and run each gate named → pass.
- [x] **Step 16** [C] ~2m: Commit (`docs(adr): status lines for 029, 039, 113, 138, 150, 151, 153, 154, 157, 158 match the code`).

### `wiki/PQC-Authentication.md`

- [x] **Step 17** [B] ~1m: `git grep -n 'MinVersion\|ApplyStrict' -- pkg/transport/mtls/mtls.go | head -5; grep -n 'cosign' .github/workflows/release.yml | head -3; ls ietf-submission/draft-bellis-unheaded-pqc-authentication-0*.xml`
- [x] **Step 18** [W] ~15m: In `wiki/PQC-Authentication.md`: "Service mTLS ... minimum TLS 1.2 ... sets no post-quantum policy" becomes what Step 17 shows (`pkg/transport/mtls` is Strict, TLS 1.3, hybrid only; link to `Post-Quantum-Key-Exchange`); "Release signing is a placeholder" becomes keyless cosign with what it signs; the draft line names `-01` and says the `.xml` is the authoritative copy. Nothing else on the page changes.
- [x] **Step 19** [R][W] ~15m: `wiki/Post-Quantum-Key-Exchange.md`, "Still classical": re-read each row against today (the Well is still PG 16; west's sshd still accepts classical; the PSK is from 2026-10-27; internal links: read `docs/battle-plans/progress/S-IRON-GATE-progress.md` and `S-E1-LIVE-progress.md` for the live proof before changing that row). Change only a row the evidence contradicts. Add one line under the table: "ADR-159 (Proposed) raises the target to the CNSA 2.0 sizes; S-CNSA-NOW builds what tools allow today."
- [x] **Step 20** [B][V] ~2m: The wiki gates of Step 15 again → pass.
- [x] **Step 21** [C] ~2m: Commit.

### The two runbooks that name a venv that no longer exists

- [x] **Step 22** [R] ~5m: `git grep -n 'venv/zhen' -- runbooks` and read both runbooks' steps around the hits (`deploy/full-stack-deploy.yaml` line 117; `security/git-history-secret-purge.yaml` lines 80-82).
- [x] **Step 23** [W] ~20m: `full-stack-deploy.yaml`: the step that sources `~/.venv/zhen/bin/activate` belonged to the Python app's old start; replace it with what starts Zhen today (`sudo systemctl start unheaded-zhen.target`, ADR-149), or delete the step if the runbook already starts the target elsewhere. `git-history-secret-purge.yaml`: `git-filter-repo` is an outside tool that was never approved for install: the step becomes a check that it is present (`command -v git-filter-repo`) with the note "install only with Stevie's yes (ADR-004)", and no `pip install`.
- [x] **Step 24** [B] ~1m: `cd /home/govan/tmp/unheaded && scripts/check-runbooks.sh 2>&1 | tail -4 && scripts/runbook-manifest.sh --write && git status --short runbooks | head`
- [x] **Step 25** [V] ~10s: the runbook gate passes; `runbooks/MANIFEST.sha256` changed for exactly the two files.
- [x] **Step 26** [S][B] ~1m: Reseal (row 7): `sudo scripts/runbook-manifest.sh --seal /etc/unheaded/keys/runbook-manifest.key 2>&1 | tail -2`
- [x] **Step 27** [V] ~1m: the seal verifies against `/etc/unheaded/keys/runbook-manifest.pub`: `go test ./pkg/champion/ -run 'Seal|Manifest' 2>&1 | tail -2` passes and `scripts/check-zhen-mcp.sh 2>&1 | tail -2` passes.
- [x] **Step 28** [D] ~10m: The key is unreadable even with sudo, or the seal step's usage differs → read `scripts/runbook-manifest.sh` and how 2026-11-22's reseal was done (`git log --oneline -3 -- runbooks/MANIFEST.sha256.seal runbooks/MANIFEST.sha256`). Not resolved → commit the two runbooks and the manifest without a new seal, and write in the hand-off that live runbook execution refuses until the seal is redone.
- [x] **Step 29** [C] ~2m: Commit the runbooks, the manifest and the seal.

### Small truths found on 2026-12-10

- [x] **Step 30** [R] ~5m: `git grep -n 'Go 1.21+' -- CLAUDE.md | head -3; grep -n '^go \|^toolchain ' go.mod` (CLAUDE.md's technology table).
- [x] **Step 31** [W] ~5m: CLAUDE.md's "Services | Go 1.21+" cell reads the `go` directive's version ("Go 1.26+, toolchain per `go.mod`"). The S-QUANTUM-ARMOR paragraph there gains one sentence: ADR-159 and ADR-160 (Proposed) and S-CNSA-NOW.
- [x] **Step 32** [W] ~10m: `wiki/Roadmap.md` and `references/timeline.md`, if the timeline freshness gate asks (it fails past 7 days): one dated line for this series. `scripts/check-timeline-freshness.sh 2>&1 | tail -2`.
- [x] **Step 33** [B][V] ~2m: The doc gates of Step 15 → pass.
- [x] **Step 34** [C] ~2m: Commit.
- [x] **Step 35** [W] ~10m: `compliance/findings/register.yaml`: FND-016's `plan:` gains "2026-12-10: the PSK files on both hosts are dated 2026-10-27; the weekly timer is still not enabled" (a fact, no status change).
- [x] **Step 36** [B][V] ~2m: `scripts/check-gates-can-fail.sh --list | grep -i finding` and run the findings gate → pass.
- [x] **Step 37** [C] ~2m: Commit.
- [x] **Step 38** [V]: **PHASE 1 EXIT GATE**: Steps 15, 20, 25 (and 27 or 28's note), 33 and 36 hold.

## PHASE 2: THE serde_json BUMP (Steps 39-46)

**Goal**: `cmd/ebpf-collector` pins `serde_json` 1.0.157 or the newest release past its cooldown.
**Prerequisite**: P0, and the date is 2026-12-14 or later. Earlier → the whole phase waits; it is not `[STUCK]` · **Time**: 40 min

- [x] **Step 39** [B] ~30s: `date -u +%F` → on or after `2026-12-14`. Not yet → skip to Phase 3 and say so in the hand-off.
- [x] **Step 40** [B] ~2m: `cd /home/govan/tmp/unheaded/cmd/ebpf-collector && grep -n -A1 'name = "serde_json"' Cargo.lock && cargo update -p serde_json --precise 1.0.157 2>&1 | tail -3 && git diff --stat Cargo.lock`
- [x] **Step 41** [V] ~1m: only `serde_json` (and at most its own direct dependencies) moved in `Cargo.lock`; no new package name. A new name → `git checkout -- Cargo.lock`, `[STUCK]` with the name (a new dependency is Stevie's).
- [x] **Step 42** [B] ~8m: `cargo build --release --locked 2>&1 | tail -2 && cargo test --locked 2>&1 | tail -3`
- [x] **Step 43** [B] ~5m: `cd /home/govan/tmp/unheaded && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/generate-sbom.sh 2>&1 | tail -2; for g in check-cargo-locked check-dependency-baseline check-sbom-trend check-tool-freshness; do scripts/$g.sh >/dev/null 2>&1 && echo "ok $g" || echo "RED $g"; done`
- [x] **Step 44** [V] ~1m: build and tests ok; four `ok`. `go run ./cmd/vulnmatch --help 2>&1 | head -3` then run it as its help says against `/var/lib/unheaded/threat-feeds/osv`: the `serde_json` advisory is gone.
- [x] **Step 45** [C] ~2m: Commit `Cargo.lock` and the regenerated `sbom/` files (`build(deps): serde_json 1.0.157 in ebpf-collector (ask 39)`).
- [x] **Step 46** [V]: **PHASE 2 EXIT GATE**: Step 44 holds. The collector on west and east keeps running the old build until its next planned install; say so in the hand-off.

## PHASE 3: SESSIONS IN THE WELL, LIVE (Steps 47-74)

**Goal**: a login at the dashboard, the board or the wiki is a row in `unheaded_app.bff_sessions`, survives a restart of the front, ends when idle or revoked, and is refused while the Well is down.
**Prerequisite**: P0, the stack up · **Time**: 3 h

- [x] **Step 47** [DECIDE] ~2m: Switch it on. RECOMMENDATION: yes, on the three fronts migration 055 has roles for. Rationale and undo: the table at the top. Override only if Step 9 showed 055 or 056 already applied with a different checksum (drift): then STOP this phase and report.
- [x] **Step 48** [R] ~15m: Read `wiki/Service-Auth.md`, "Sessions in the Well" whole; `db/migrations/055_bff_session_roles.sql` and `056_app_bff_sessions.sql`; how `docker-compose.yml` gives the two compose fronts their environment; `/etc/unheaded/wiki-server.env` key names (`sudo cut -d= -f1 /etc/unheaded/wiki-server.env`).
- [x] **Step 49** [DECIDE] ~1m: Limits. RECOMMENDATION: leave `AUTH_SESSION_IDLE`, `AUTH_SESSION_MAX_AGE` and the rest unset (30 minutes, 12 hours). Rationale: Stevie's complaint was a login every 15 minutes; the defaults answer it; every limit is a key he can set later. Override: none.

### Repository: the compose fronts can be told

- [x] **Step 50** [B] ~1m: `cd /home/govan/tmp/unheaded && grep -n 'AUTH_SESSION' docker-compose.yml | head` → nothing today.
- [x] **Step 51** [W] ~20m: In `docker-compose.yml`, services `dashboard-backend` and `kanban-app`: pass `AUTH_SESSION_STORE`, `AUTH_SESSION_WELL_PASSWORD` (from `BFF_DASHBOARD_BACKEND_PASSWORD` and `BFF_KANBAN_APP_PASSWORD`), `AUTH_SESSION_WELL_SSLMODE` and `WELL_SSLROOTCERT` only when set. The wiki says a limit set while the store is unset stops the front, so an empty value must not count as set: read `pkg/bff/bff.go` `ConfigFromEnv` to see whether empty is unset; if it is not, use the compose form that omits an unset variable (a per-front `env_file` entry that is optional, or the `${VAR:+...}` form the file already uses elsewhere).
- [x] **Step 52** [B][V] ~3m: With no session variable in the environment the rendered config is unchanged in behaviour: `sudo docker compose config 2>/dev/null | grep -c AUTH_SESSION_STORE` and `go test ./pkg/bff/... -run 'Config|Env' 2>&1 | tail -3` → the fronts still start in memory mode in the tests. `scripts/check-compose-secrets.sh` passes (no literal secret).
- [x] **Step 53** [W] ~5m: `db/.env.example`: beside the three `BFF_*_PASSWORD` lines, the line `# AUTH_SESSION_STORE=well` with one sentence.
- [x] **Step 54** [C] ~2m: Commit.

### Live: the table and the roles

- [x] **Step 55** [S][LIVE] ~1m: Silence and mark: `cd /home/govan/tmp/unheaded && scripts/monitoring/maintenance.sh 45m && scripts/monitoring/planned-stop.sh all 45m`
- [x] **Step 56** [B] ~2m: A scratch copy of the migrations whose manifest holds everything but 063 and, unless Phase 4 is running today, 062, 064 and 067:
  ```bash
  rm -rf $S/mig && cp -r /home/govan/tmp/unheaded/db/migrations $S/mig && grep -vE '^\S+\s+(063_|062_|064_|067_)' $S/mig/MANIFEST > $S/mig/MANIFEST.new && mv $S/mig/MANIFEST.new $S/mig/MANIFEST && diff <(grep -c . /home/govan/tmp/unheaded/db/migrations/MANIFEST) <(grep -c . $S/mig/MANIFEST)
  ```
- [x] **Step 57** [S][B] ~1m: Dry run: `cd /home/govan/tmp/unheaded && sudo -E bash -c 'set -a; . /etc/unheaded/compose.env; set +a; WELL_MIGRATIONS_DIR='$S'/mig scripts/well/batch-apply.sh --dry-run --from 055 --through 056' 2>&1 | tail -8`
- [x] **Step 58** [V] ~10s: it lists exactly `055_bff_session_roles.sql` (postgres) and `056_app_bff_sessions.sql` (unheaded_app). Anything else, or a drift message → STOP this phase.
- [x] **Step 59** [S][LIVE] ~3m: Apply (a backup set is taken first by the script): the same command without `--dry-run`, output to `$S/apply-055-056.log`; `tail -12 $S/apply-055-056.log`.
- [x] **Step 60** [V] ~1m: two ledger rows added, status clean, and the log names the pre-batch directory. Write that path to `$S/rollback-055-056.txt`. **Rollback:** `scripts/well/batch-rollback.sh <that directory>` as the log prints it.
- [x] **Step 61** [S][LIVE] ~3m: Three passwords, made and stored without being shown:
  ```bash
  for k in BFF_DASHBOARD_BACKEND_PASSWORD BFF_KANBAN_APP_PASSWORD BFF_WIKI_SERVER_PASSWORD; do sudo grep -q "^$k=." /etc/unheaded/compose.env || { sudo cp -n /etc/unheaded/compose.env /var/backups/loose-ends-compose.env.before; printf '%s=%s\n' "$k" "$(head -c 32 /dev/urandom | base64 | tr -d '/+=' | head -c 40)" | sudo tee -a /etc/unheaded/compose.env >/dev/null; }; done; for k in BFF_DASHBOARD_BACKEND_PASSWORD BFF_KANBAN_APP_PASSWORD BFF_WIKI_SERVER_PASSWORD; do echo "$k $(sudo grep -c "^$k=." /etc/unheaded/compose.env)"; done; sudo stat -c '%a %U' /etc/unheaded/compose.env
  ```
- [x] **Step 62** [V] ~10s: three `1`; the file is still `600 root`.
- [x] **Step 63** [S][LIVE] ~2m: Give the roles their passwords: `cd /home/govan/tmp/unheaded && sudo -E bash -c 'set -a; . /etc/unheaded/compose.env; set +a; scripts/well/set-role-passwords.sh' 2>&1 | tail -6` (it reads the environment and prints role names only).
- [x] **Step 64** [V] ~1m: the three `bff_*` roles are listed as set, no error.

### Live: one front at a time

- [x] **Step 65** [S][LIVE] ~5m: The wiki first (a host unit, the least used): append `AUTH_SESSION_STORE=well`, `AUTH_SESSION_WELL_PASSWORD` (copied inside one root shell from `BFF_WIKI_SERVER_PASSWORD`, never echoed), and `WELL_HOST`, `WELL_PORT`, `WELL_SSLROOTCERT=/etc/unheaded/well-tls/ca.crt` if absent, to `/etc/unheaded/wiki-server.env` (backup beside it first: `sudo cp -p /etc/unheaded/wiki-server.env /var/backups/loose-ends-wiki-server.env.before`); `sudo systemctl restart unheaded-wiki-server && sleep 3 && systemctl is-active unheaded-wiki-server && sudo journalctl -u unheaded-wiki-server --since -1min --no-pager | tail -5`
- [x] **Step 66** [V] ~10s: `active`; the log says the session store is the Well and shows no `clock skew` and no certificate error. **Rollback:** restore the backup file, restart.
- [x] **Step 67** [S][LIVE] ~6m: The probe: a temporary observer with a random password, a login through the wiki's front, the row, a restart, the row still good, a revoke, then the user is deleted. Appendix D holds the exact commands; run it with `FRONT=wiki`.
- [x] **Step 68** [V] ~1m: Appendix D prints `ROW 1`, `AFTER_RESTART 200`, `AFTER_REVOKE 401`, `PROBE_USER_GONE`. Any other line → Step 66's rollback, `[STUCK]` for the wiki, do not go on to the other fronts.
- [x] **Step 69** [S][LIVE] ~8m: The board, then the dashboard, one at a time: add `AUTH_SESSION_STORE=well` to `/etc/unheaded/compose.env` only once (it is read by both; the compose change of Step 51 maps each front's own password), tag rollback images (`sudo docker tag <image> <image>:pre-sessions-2026-12`), `sudo docker compose up -d --no-deps kanban-app`, Appendix D with `FRONT=kanban`; then the same for `dashboard-backend` with `FRONT=dashboard`.
- [x] **Step 70** [V] ~2m: both probes print the four lines; `sudo docker ps --format '{{.Names}} {{.Status}}' | grep -E 'kanban|dashboard'` both healthy. **Rollback:** remove the `AUTH_SESSION_STORE` line, `sudo docker compose up -d --no-deps kanban-app dashboard-backend`.
- [x] **Step 71** [B][V] ~2m: The CLI sees and ends sessions: `cd /home/govan/tmp/unheaded && sudo -E bash -c 'set -a; . /etc/unheaded/compose.env; set +a; go run ./cmd/unheaded-cli session list' 2>&1 | tail -5` (no live probe session is left; the ended ones are on record for 24 hours).
- [x] **Step 72** [B][V] ~3m: Refused while the Well is down, without taking the Well down: the store's own test says so: `go test ./pkg/bff/sessions/ -run 'Down|Unavailable|Refus' -v 2>&1 | tail -6` passes. (No live outage is made for this.)
- [x] **Step 73** [W][C] ~15m: `wiki/Service-Auth.md`: "No shipped unit or compose service sets it" becomes what is true; a short "On west since 2026-12-NN" note; `docs/adr/ADR-114-user-authentication-for-every-web-page.md`: a dated sentence (N5 live on west for three fronts; Tyrin in memory until it has a role); `ADR-INDEX.md` row 114. Commit.
- [x] **Step 74** [V]: **PHASE 3 EXIT GATE**: Steps 60, 64, 68 and 70 hold; no failed unit; the silence of Step 55 has ended or is removed.

## PHASE 4: THE EXECUTOR'S SCHEMA AND BINARIES, LIVE, EXECUTOR OFF (Steps 75-94)

**Goal**: migrations 062, 064 and 067 are on the live Well; west runs the zhen-agentd and zhen-claude built from develop; the executor is off.
**Prerequisite**: P0 Step 4 says S-HOMECOMING's Phase 4 is merged; the stack up. Otherwise every step is `[BLOCKED]` · **Time**: 2 h

- [x] **Step 75** [R] ~10m: Read `db/migrations/062_zhen_confirm_signed.sql`, `064_zhen_exec_role.sql`, `067_zhen_confirm_revert.sql` and their `MANIFEST` lines (which database, which need the superuser).
- [x] **Step 76** [DECIDE] ~1m: Install the binaries too. RECOMMENDATION: yes: after 062 the confirmation table has new columns and states; the installed zhen-claude and zhen-agentd (built 2026-11-22) predate them, and develop's are tested against the new schema (`scripts/well/test-zhen-confirm.sh`). The executor stays off: no unit sets its flags. Override only if Step 79's dry run shows 062 changes a column the old binaries write: then install binaries and schema in the same silence window, binaries first stopped.
- [x] **Step 77** [S][LIVE] ~1m: Silence and mark, 45 minutes (as Step 55).
- [x] **Step 78** [B] ~2m: Scratch manifest without 063 only (055 and 056 are applied by now, or stay out if Phase 3 did not run: then also drop them): as Step 56, adjusting the pattern.
- [x] **Step 79** [S][B] ~1m: Dry run `--from 062 --through 067` (as Step 57) → exactly 062, 064, 067.
- [x] **Step 80** [V] ~10s: exactly those three. Else STOP this phase.
- [x] **Step 81** [S][LIVE] ~1m: The exec role's password, made and stored unseen: Step 61's loop for the one key `APP_ZHEN_EXEC_PASSWORD`.
- [x] **Step 82** [S][LIVE] ~1m: Zhen stops for the change (as 2026-11-22 did for 8B): `sudo systemctl stop zhen-agentd unheaded-zhen.target && systemctl is-active zhen-agentd`
- [x] **Step 83** [S][LIVE] ~4m: Apply, log to `$S/apply-062-067.log`; then `scripts/well/set-role-passwords.sh` again (it now names `app_zhen_exec`).
- [x] **Step 84** [V] ~1m: three ledger rows, status clean, the pre-batch path written to `$S/rollback-062-067.txt`; the role is set. **Rollback:** `scripts/well/batch-rollback.sh <path>`, then start Zhen with the old binaries.
- [x] **Step 85** [B] ~3m: Build from develop: `cd /home/govan/tmp/unheaded && go build -trimpath -ldflags "-X unheaded/pkg/cmdline.Version=$(git describe --always --dirty)" -o $S/bin/zhen-agentd ./cmd/zhen-agentd && go build -trimpath -ldflags "-X unheaded/pkg/cmdline.Version=$(git describe --always --dirty)" -o $S/bin/zhen-claude ./cmd/zhen-claude && $S/bin/zhen-agentd --version && $S/bin/zhen-claude --version` (if the Makefile has an install target for them, `grep -n 'zhen-agentd' Makefile`, use its flags instead).
- [x] **Step 86** [S][LIVE] ~2m: Install with backups: `sudo install -d /var/backups/loose-ends-2026-12 && for b in zhen-agentd zhen-claude; do p=$(command -v $b || echo /usr/local/bin/$b); [ -e "$p" ] && sudo cp -p "$p" /var/backups/loose-ends-2026-12/$b.before; sudo install -m 0755 $S/bin/$b "$p"; done; ls -la /usr/local/bin/zhen-agentd`
- [x] **Step 87** [S][LIVE] ~2m: Start: `sudo systemctl start unheaded-zhen.target zhen-agentd && sleep 5 && systemctl is-active zhen-agentd unheaded-zhen-module unheaded-zhen-ui-front && sudo journalctl -u zhen-agentd --since -1min --no-pager | grep -ci 'executor: on'`
- [x] **Step 88** [V] ~10s: three `active`; `0` (the executor is off).
- [x] **Step 89** [D] ~10m: zhen-agentd does not start → `sudo journalctl -u zhen-agentd --since -2min --no-pager | tail -15`. A missing variable for the executor's login must not stop a daemon whose executor is off: if it does, that is a bug on develop: fix it there with a test, rebuild, reinstall. Two tries, then restore the `.before` binaries, Step 84's rollback, `[STUCK]`.
- [x] **Step 90** [B][V] ~2m: The queue still works for a person: `zhen-claude confirm list 2>&1 | tail -3` (as `govan`, with the DSN the shell already has; if the shell lacks `WELL_ZHEN_DSN`, run it under `sudo -E bash -c '. /etc/unheaded/compose.env; ...'` using the documented variable names only) → a list or "nothing pending", no SQL error.
- [x] **Step 91** [B][V] ~2m: Ten minutes later: `curl -s http://127.0.0.1:9090/api/v1/alerts | jq -r '.data.alerts[] | select(.state=="firing") | .labels.alertname' | sort | uniq -c` → only the standing three; `systemctl --failed --no-legend | wc -l` → `0`.
- [x] **Step 92** [W][C] ~10m: `wiki/Zhen-Agents.md` and `wiki/The-Well.md`: 062, 064 and 067 applied on west (date); what switching the executor on would still need (the deployment file, `start.yaml`, the approver key: Stevie's). Commit.
- [x] **Step 93** [B] ~1m: `go run ./cmd/well-migrate status` (as Step 9) → pending is `063` only.
- [x] **Step 94** [V]: **PHASE 4 EXIT GATE**: Steps 84, 88, 90, 91 and 93 hold.

## PHASE 5: PLANS 4 AND 5 ARE MADE READY (Steps 95-112)

**Goal**: S-WEST-GROUND and S-LOG-WEEK-2 were written on 2026-11-15 and 11-17, one OS upgrade and three weeks ago. Each gets a dated re-verification: what still holds, what was amended, and one page of what Stevie needs at the sitting. Nothing live changes.
**Prerequisite**: P0 · **Time**: 3 h

- [x] **Step 95** [R] ~25m: Read `docs/battle-plans/S-WEST-GROUND-battle-plan.md` whole, its progress file, `ADR147-LIVE-RUN-ORDER.md`, and the decision pack's rows 1, 3, 4, 5, 9, 10, 13.
- [x] **Step 96** [B] ~10m: Its Phase 0 preflight commands, the read-only ones only, on today's west; outputs to `$S/wg-preflight.txt`. Any step tagged `[S]` that writes is not run.
- [x] **Step 97** [W] ~40m: `docs/battle-plans/progress/S-WEST-GROUND-reverify-2026-12.md`: a table, one row per assumption the plan states (its PREFLIGHT HYPOTHESES and each phase's Prerequisite): the assumption, the command, today's result, `holds` or `changed`. Known changes to check by name: Ubuntu 26.04.1 and kernel 7.0.0-44 (sysctl names, `systemd` 259 dropped `CPUAccounting=`); PostgreSQL client version on the host; five services removed and Tyrin, osv-poller and wiki-server added since; Steps 215 to 233 done under S-HOMECOMING; huge pages (Z11) and `Postgres at 2G` handed over from plans 2 and 3; west's nftables table still not loaded (input policy ACCEPT); the RTC stepping six hours at boot (Phase 11's reboot proof is skipped, row 4).
- [x] **Step 98** [W] ~40m: For every `changed` row, amend the plan's step in place the way earlier amendments were written: the original text stays, followed by `(amended 2026-12-NN: ...)` with the new command or number. No step is deleted.
- [x] **Step 99** [B][V] ~3m: Every script the plan calls still exists and parses: `grep -oE 'scripts/[A-Za-z0-9_./-]+\.(sh|py)' docs/battle-plans/S-WEST-GROUND-battle-plan.md | sort -u | while read f; do [ -e "$f" ] && { case $f in *.sh) bash -n "$f" ;; *.py) python3 -m py_compile "$f" ;; esac && echo "ok $f"; } || echo "MISSING $f"; done | grep -v '^ok' | head`
- [x] **Step 100** [V] ~1m: nothing missing; a missing script is found under its new name (`git log --diff-filter=R --summary -- <old>`), and the step is amended.
- [x] **Step 101** [W] ~20m: At the top of the re-verification file, "For the sitting": the order of sittings A to D with their length, what each stops and for how long, what Stevie must have at hand (the west console for the firewall rehearsal; the decision on `AUTH_ANONYMOUS_FROM` from S-HOMECOMING Step 115; the reboot question of row 4), and which steps an agent may run before he sits down (the read-only befores).
- [x] **Step 102** [C] ~2m: Commit the plan's amendments and the file.
- [x] **Step 103** [R] ~15m: Read `docs/battle-plans/S-LOG-WEEK-2-battle-plan.md` whole, its progress file, and the pack's row 12.
- [x] **Step 104** [B] ~10m: Its read-only preflight on today's west (stack up or not: note which), to `$S/lw2-preflight.txt`: the instrument merged in `19d782ab` still passes its test (`go test` on the package the plan names); the user timer it installs in Phase 2 is still absent; ClickHouse, Vector and the logstore-writer versions against what the plan pins.
- [x] **Step 105** [W] ~30m: `docs/battle-plans/progress/S-LOG-WEEK-2-reverify-2026-12.md`: the same table. To check by name: its Step 40 wanted plan 4's reboot behind it (row 4 skips that reboot: say what the week loses without it); it reads plan 2's and plan 4's numbers at its Phase 2 (plan 4 has not run: the week cannot start before it, or starts with that stated); seven quiet days need the stack to stay up, and west was stopped three times in the week of 2026-12-04.
- [x] **Step 106** [W] ~20m: Amend the plan's stale steps in place, as Step 98.
- [x] **Step 107** [B][V] ~2m: Step 99's check for this plan → nothing missing.
- [x] **Step 108** [W] ~10m: "For the sitting" at the top: when the week can start, what must not happen during it (rule 16 of the 2026-11-15 series), and the one decision that is Stevie's at its end (row 12).
- [x] **Step 109** [C] ~2m: Commit.
- [x] **Step 110** [W] ~10m: `docs/battle-plans/SPRINT-SERIES-2026-12-10.md`: the two rows under "Already written": re-verified on the date, with the two files.
- [x] **Step 111** [B][V] ~2m: Doc gates (Step 15) → pass. Commit.
- [x] **Step 112** [V]: **PHASE 5 EXIT GATE**: two re-verification files, each with its table and its "For the sitting"; no live change was made (`$S/wg-preflight.txt` and `$S/lw2-preflight.txt` hold only reads).

**Amendment at execution (2026-12-14):** done, `a43f4800e`. Six lock files pinned `serde_json` 1.0.154, not one (the collector's, its `ebpf-programs`, `upc-bootctl`, `heimdall-bpf`, `zhend`, `ebpf`); `vulnmatch` names one path per finding, so bumping only the collector moved the finding to the next file and grew the SBOM's Rust count by one (two versions of one crate). All six pin 1.0.157: only `serde_json`'s lines moved, no new name, the count stays 317, and no `serde_json` finding is left. `THIRD_PARTY.md` follows. Step 43's `check-tool-freshness` was red before this phase and stays red: oxlint, buf, hadolint and trivy each have a release past the 7-day cooldown (a pin bump of its own). The collectors on west and east run the old build until their next planned install.

## PHASE 6: CLOSE (Steps 113-124)

- [x] **Step 113** [B] ~1m: Phase 1's two skipped evidence rows, if the stack was down then and is up now.
- [x] **Step 114** [B] ~45m: A clean detached worktree at develop (`git worktree add --detach /home/govan/tmp/wt/loose-ends-clean develop`); V-SUITE and V-GATES there; remove it.
- [x] **Step 115** [V] ~1m: nothing red that was not red on develop before this plan (compare with S-HOMECOMING's `baseline.txt` if it exists, else rerun the failing package at the commit before Step 16).
- [x] **Step 116** [B] ~1m: `systemctl --failed --no-legend | head; sudo docker ps --format '{{.Names}} {{.Status}}' | grep -vc healthy`
- [x] **Step 117** [V] ~10s: no failed unit of the Kingdom's; the two containers without a health check are the only ones not `healthy`.
- [x] **Step 118** [B] ~1m: `git -C /home/govan/tmp/unheaded log --format='%G?' origin/develop..develop | sort | uniq -c`
- [x] **Step 119** [W] ~15m: `/home/govan/tmp/next.md`, a new first section: which phases ran; sessions in the Well are on (how to turn them off: the rollback lines of Steps 66 and 70); the executor's schema and binaries are live and the executor is off; what is `[BLOCKED]` or waits for a date; the backups this plan left (`/var/backups/loose-ends-*`, the two pre-batch directories) and that they may be deleted after 14 days on Stevie's word; unsigned commits to re-sign.
- [x] **Step 120** [W] ~5m: The series file: plan 3's State.
- [x] **Step 121** [W] ~5m: A Stuck Report at the end of this file if needed.
- [x] **Step 122** [C] ~2m: Commit.
- [x] **Step 123** [V] ~10s: `git -C /home/govan/tmp/unheaded status --short` shows only `?? demos/doom/`.
- [x] **Step 124** [V]: **PLAN EXIT**.

### Post-execution Definition of Done
Every live change has its backup path written in `$S`; no secret was printed (search the session's own output for the six key names followed by `=` and a value: none); nothing pushed; the executor off.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A1. A batch fails after its backup.** Do not run it again. `scripts/well/batch-rollback.sh <pre-batch directory>` exactly as the log prints; read the failing file; `[STUCK]` with the error's first line.

**A2. A front does not start with `AUTH_SESSION_STORE=well`.** Its log names the reason (`clock skew`, a certificate, a password). Clock skew: `chronyc tracking | head -3`; west's clock has stepped six hours at three of its last four boots, so wait for `System clock synchronized: yes`. Otherwise the step's rollback.

**A3. Everyone is logged out and cannot log in.** The Well is down or unreachable from the fronts: sessions in the Well refuse by design. `sudo docker ps | grep postgres`; if the Well cannot come back quickly, Step 66's and Step 70's rollbacks return the fronts to memory mode.

**A4. A secret reached the terminal.** Say so at once in the hand-off, name the key (not the value), and rotate it with the step that made it (delete the line, rerun the loop, rerun `set-role-passwords.sh`, restart its front).

## APPENDIX B: THE STACK

**B1. Restore** (monitoring first):
```bash
cd /home/govan/tmp/unheaded/monitoring && sudo docker compose up -d --no-build 2>&1 | tail -3
until curl -sf http://127.0.0.1:9093/-/ready >/dev/null; do sleep 3; done; echo ALERTMANAGER_READY
cd /home/govan/tmp/unheaded && scripts/monitoring/maintenance.sh 15m && scripts/monitoring/planned-stop.sh all 15m
cd /home/govan/tmp/unheaded && sudo docker compose up -d --no-build 2>&1 | tail -4
sudo systemctl reset-failed; sudo systemctl start unheaded-tyrin zhen-agentd 2>&1 | tail -2
sleep 120; sudo docker ps --format '{{.Names}} {{.Status}}' | grep -vc healthy; systemctl --failed --no-legend | head
```
**B2. After a down time:** `sudo systemctl start unheaded-well-backup unheaded-zhen-backup unheaded-clickhouse-backup unheaded-victoria-backup unheaded-health-sweep`; `unheaded-ioc-audit` 70 minutes later.

**B3.** The hold stays on; this plan never reboots or powers off.

## APPENDIX C: VERIFICATION BLOCKS

**COMMIT**: `git commit -q -S -F $S/msg.txt 2>/dev/null || git commit -q --no-gpg-sign -F $S/msg.txt; git log -1 --format='%h %G? %s'` (message written with the file-writing tool).

**V-SUITE** (`D`, `TAG`): `cd $D && go build ./... && go vet ./... 2>&1 | tail -3; go test -race -count=1 ./... > $S/suite.$TAG.log 2>&1; echo "ok $(grep -c '^ok' $S/suite.$TAG.log) FAIL $(grep -c '^FAIL' $S/suite.$TAG.log)"; grep -E '^(FAIL|--- FAIL|panic:)' $S/suite.$TAG.log | head -20`

**V-GATES**: `cd $D && PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/ci-local.sh > $S/ci.$TAG.log 2>&1; tail -45 $S/ci.$TAG.log | grep -E 'PASS|FAIL|SKIP|passed|failed'; git checkout -q -- sbom/ 2>/dev/null; PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin scripts/check-gates-can-fail.sh --quick > $S/gates.$TAG.log 2>&1; tail -12 $S/gates.$TAG.log`

## APPENDIX D: THE SESSION PROBE (Steps 67 and 69)

Set `FRONT` to `wiki`, `kanban` or `dashboard`; `BASE` is that front's https address on loopback with its port (wiki 20002, kanban 20001, dashboard 20000) and `UNIT` how it restarts (`sudo systemctl restart unheaded-wiki-server`, or `sudo docker compose restart kanban-app` / `dashboard-backend`). Read the front's login route and cookie name from `pkg/bff/bff.go` (`Handler`, `CookieNameFor`) before the first run and fix the two paths below if they differ. The password exists only in a shell variable and a 0600 file under `$S` that is deleted at the end.

```bash
U=probe-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n'); umask 077; head -c 24 /dev/urandom | base64 | tr -d '/+=' > $S/probe.pw
sudo docker exec -i unheaded-auth unheaded-auth user add "$U" --roles observer --password-stdin < $S/probe.pw >/dev/null && echo PROBE_USER_MADE
J=$S/probe.jar; CA=/home/govan/tmp/unheaded/configs/certs/dev/ca.crt
curl -s --cacert $CA -c $J -H 'X-Requested-With: unheaded' -H 'Content-Type: application/json' --data "{\"username\":\"$U\",\"password\":\"$(cat $S/probe.pw)\"}" -o /dev/null -w 'LOGIN %{http_code}\n' $BASE/auth/login
sudo docker exec unheaded-postgres psql -U postgres -d unheaded_app -Atc "select count(*) from bff_sessions where subject = '$U' and revoked_at is null" | sed 's/^/ROW /'
$UNIT >/dev/null 2>&1; sleep 8
curl -s --cacert $CA -b $J -o /dev/null -w 'AFTER_RESTART %{http_code}\n' $BASE/auth/me
sudo -E bash -c 'set -a; . /etc/unheaded/compose.env; set +a; cd /home/govan/tmp/unheaded && go run ./cmd/unheaded-cli session revoke-all --subject '"$U"' >/dev/null 2>&1'
curl -s --cacert $CA -b $J -o /dev/null -w 'AFTER_REVOKE %{http_code}\n' $BASE/auth/me
sudo docker exec unheaded-auth unheaded-auth user del "$U" >/dev/null && echo PROBE_USER_GONE; rm -f $S/probe.pw $J
```
The column and flag names (`subject`, `revoked_at`, `revoke-all --subject`, `--password-stdin`, `--roles`) were read from migration 056, `cmd/unheaded-cli/cmd/session.go` and `cmd/unheaded-auth/usercmd.go` on 2026-12-10; check them once more before the first run and correct this appendix in the same commit as the phase's record if one changed. The issuer reloads its users file on `user add` and `user del` (if it needs a signal, its `--help` says which).

## Closed 2026-12-14

Phases 0, 1, 3, 4 and 5 ran 2026-12-11, Phase 2 and this close 2026-12-14. No step is `[STUCK]`.
- Step 113: `vor` enabled, `/health` 200 (the stack was up on 12-11 as well; no row had been skipped).
- Steps 114-115: develop `fbdacb0ce` in a clean detached worktree, the same run that followed the `fix/federate-authentik` merge: suite with `-race` 241 ok and one failure, `TestE2E_BPFDashboard_FlowCorrelation`, a timing race in the test (fixed `d95c8b622`; 40 of 40 under load after); `ci-local` red only for gosec (27, the baseline) and the root tests' `pkg/cartridge` (kernel 7.0 budget, the baseline); the meta-gate red only for sbom-trend and tool-freshness (the baseline). The eBPF instruction baseline was re-seeded for kernel 7.0.0-48 on the way (`b894589c5`).
- Steps 116-117: no failed unit, system or user; vector and coredns are the two containers without a health check.
- Step 118: nine commits ahead of origin, all unsigned (gpg locked on 2026-12-14): re-sign before the push.
- Left by this plan, deletable after 14 days on Stevie's word: `/var/backups/loose-ends-2026-12/`, `/srv/backups/unheaded-well/pre-batch-20261211T153249Z` and `pre-batch-20261211T153758Z`.

---

*S-LOOSE-ENDS Battle Plan, forged 2026-12-10*
*7 Phases. 124 Steps. What was built gets used, and what is written matches what runs.*
