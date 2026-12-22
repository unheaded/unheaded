<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# Sprint series, 2026-12-10: the backlog of approved and half-finished work

Stevie, 2026-12-10, after the Round Table (`~/tmp/round-table-2026-12-10.md`):

> let's turn our eyes towards backlog of approved or half finished task - we need real battle plans built out using /unheaded-warmonger to knock this stuff out ( deferred stuff stays deferred but work in progress needs to be completed - we looped overnight and touched nothing earlier this week due to lack of battle plans for an unattended agent to follow)

and, while the first plan was being written:

> any stray non-merged to develop branches should probably be priority #1

That word lifts ADR-112's freeze for exactly the plans in this table. A new idea found while executing becomes a parked `Proposed` ADR, never scope.

## Rulings for the whole series (Stevie, 2026-12-10)

| # | Ruling |
|---|---|
| 1 | Unmerged branches come first. |
| 2 | An unattended agent may restore the Kingdom stack on west when a plan's live step needs it (the procedure is S-HOMECOMING's Appendix B). |
| 3 | An agent merges a finished branch into `develop` after the whole Go suite with `-race` and every gate pass in a clean worktree; `feat/zhen-executor` too, after its real revert and a fresh review with nothing medium or higher. The executor stays off. Nothing is pushed. |
| 4 | Series 2026-11-15's plans 4 (S-WEST-GROUND) and 5 (S-LOG-WEEK-2) are re-verified against today's tree and run with Stevie present. |
| 5 | Post-quantum work is best effort: what a tool allows today is built now; the rest carries a note to bump when a better alternative is vetted for that tool (ADR-159 ruling 5). |
| 6 | Deferred stays deferred: ADR-009, 013, 014, 040, ADR-69420 Phase 1, ADR-038 (dormant), the Kubernetes halves of ADR-055 and ADR-088. |

## The plans

| # | Plan | What it finishes | Mode | State |
|---|---|---|---|---|
| 1 | S-HOMECOMING | Every branch not in develop: the Zhen executor with a real revert (still off), plan 4's compose lane (pid limits and the env slice), the hop enforce classes; leftover branches, worktrees and binaries | unattended; restores the stack in its Phase 5 | forged 2026-12-10 (8 phases, 166 steps): `S-HOMECOMING-battle-plan.md`. **Closed 2026-12-11**, nothing stuck: lane merge be3464cd, `feat/zhen-executor` 3810c18f (executor off), `fix/row41-hop-enforce` 85cb424f. Suite and gates after each merge match the baseline. Only `feat/key-gate` (plan 2) is left outside develop |
| 2 | S-KEY-GATE | ADR-157: a security key for an admin's login (our own WebAuthn verifier on the standard library), enrolment, the breakglass, and the API revert of an executor write behind a fresh key touch | unattended code; the enrolment drill with real keys is Stevie's | forged 2026-12-10 (12 phases, 196 steps): `S-KEY-GATE-battle-plan.md`. **Code closed 2026-12-11**: merged `7feab821` after two reviews (the second ready); the live part waits on Stevie's Steps 186 to 192 |
| 3 | S-LOOSE-ENDS | Built and installed nowhere: sessions in the Well (ADR-114 N5, migrations 055 and 056), the executor's migrations (062, 064, 067), the Zhen UI's TLS front (ADR-138); the serde_json bump; status lines that lag the code (ADR-113, 153, 154, 039); `wiki/PQC-Authentication.md`; plans 4 and 5 re-verified (ruling 4) | unattended, live on west | forged 2026-12-10 (7 phases, 124 steps): `S-LOOSE-ENDS-battle-plan.md`. **Phases 0, 1, 3, 4, 5 done 2026-12-11** (record `~/.local/state/unheaded/loose-ends/progress.txt`): sessions in the Well live for wiki, kanban and dashboard; 055/056 applied from a scratch order on Stevie's word; 062/064/067 and the executor's binaries installed, executor off. **Closed 2026-12-14**: Phase 2 (`serde_json` 1.0.157 in the six lock files that pinned 1.0.154, `d5543e9e5`) and Phase 6 (develop at the baseline in a clean worktree). The Zhen UI's TLS front turned out to be installed already (2026-11-22): the plan corrects ADR-138's status instead |
| 4 | S-FEDERATE | ADR-158: the issuer as an OIDC provider to the fronts, upstream login, the `identity` schema, accounts on first login, SCIM, public sign-in and the OAuth-only adapter, each against a fake provider that misbehaves on purpose | unattended code; Authentik is tried on west by the agent; Google, Entra and Facebook need Stevie's accounts | forged 2026-12-10 (13 phases, 214 steps): `S-FEDERATE-battle-plan.md`. **Code closed 2026-12-11**: Phases 0-10, merged `4dbdc153` after an independent review (4 mediums and 8 of 9 lows fixed; F6 open). **Phase 11 done 2026-12-14** against Authentik 2026.11.0 on west: every row of the table passed; one gap found (SCIM could not take over a person made at first login) and fixed, merged `c357475db`; the Kingdom put back, Authentik removed. Phase 12 is Stevie's providers |
| 5 | S-CNSA-NOW | ADR-159 and ADR-160, the part that can be built today: the 1024 key exchange profiles, AES-256 on Go TLS 1.3, a P-384 and ML-DSA-87 CA, ML-DSA-87 for signed state with a verify-both window, the policy file, and layer A of the monitoring with its alerts | unattended code and the deploy of binaries, collector and rules; reissuing certificates, rolling signing keys, sshd and PostgreSQL 18 are a sitting with Stevie | forged 2026-12-10 (13 phases, 198 steps): `S-CNSA-NOW-battle-plan.md`. **Closed 2026-12-15:** merged (`a1dd3282e`, third review `VERDICT: ready`) and live on west and east; what is left is the sitting with Stevie (the plan's Step 193) and Step 154's three compliance controls. The state before that, as written then: in progress since 2026-12-14 on `feat/cnsa-now` (not merged, nothing live): Phases 0 to 4 done (the policy file; ML-KEM-1024 key exchange with a Browser profile for HTTP listeners; AES-256 on TLS 1.3; the two CAs) and Phase 5 through Step 78 (`pkg/crypto/mlsig`), with golden ML-DSA-65 seals for Step 79. The branch at its Phase 4 tip is at develop's baseline (whole suite and gates, clean worktree). Next: Step 79, the signing sites |

Already written, from series 2026-11-15, and waiting on ruling 4:

| Plan | State |
|---|---|
| S-WEST-GROUND (plan 4) | Steps 215 to 233 run under S-HOMECOMING. The rest (databases off the spinning disk, swap, huge pages, the input filter, host unit slices) runs with Stevie present after S-LOOSE-ENDS re-verifies it. **Re-verified 2026-12-11**: `progress/S-WEST-GROUND-reverify-2026-12.md` (23 assumptions, 11 changed, ten steps amended; "For the sitting" at its top) |
| S-LOG-WEEK-2 (plan 5) | Phase 1 merged; the week itself is not started. **Re-verified 2026-12-11**: `progress/S-LOG-WEEK-2-reverify-2026-12.md` (18 assumptions, 4 changed, five steps amended); the week starts only after plan 4's sitting A |
| S-EAST-PAIR (plan 6, ADR-150) | Not forged: needs hardware Stevie adds, and plans 4 and 5 closed. S-EAST-AUTH did its narrow first part |
| ADR-151 (the log store is a setting) | Its plan follows plan 5's verdict |

**2026-12-22:** what this series still waits for (the S-CNSA-NOW sitting and its Step 154, the S-KEY-GATE drill, S-FEDERATE's Phase 12, and the three rows above) is put in one order, with the residue found since, in `S-ROLL-CALL-battle-plan.md`.

## Order

```
1 S-HOMECOMING ─► 3 S-LOOSE-ENDS ─► (Stevie present) plan 4 ─► plan 5 ─► ADR-151's plan, plan 6
        └───────► 2 S-KEY-GATE ───► 4 S-FEDERATE
                                    5 S-CNSA-NOW  (after 2: both change cmd/unheaded-auth and pkg/tls users)
```

Plan 1 goes first because plans 2 and 3 build on what it merges: the revert gate (plan 2's API path calls it) and migrations 062 to 067 (plan 3 applies them). Plans 2 and 3 do not touch the same files and may run in either order or side by side in their own worktrees.

## Rules every plan and every agent follows

Rules 0 to 14 of `SPRINT-SERIES-2026-11-04.md` and 15 to 22 of `SPRINT-SERIES-2026-11-15-ADR-147.md` apply, as amended by the decision pack of 2026-11-18. Added for this series:

23. **A plan never waits for a person where a ruling exists.** Before stopping to ask, look in the plan's "Answers" table, this file's rulings, and `DECISION-PACK-2026-11-18.md`. Ask only what none covers, and go on with the next independent phase meanwhile.
24. **One merge into develop at a time**, alone in its command, then the whole suite and every gate in a clean worktree before the next merge.
25. **A live step names its undo** in the same step, and runs behind a maintenance silence and a planned-stop mark.
26. **Each session ends by writing `~/tmp/next.md`**: the step reached, what is stuck, what is unsigned, what is running.
27. **West's hold stays on.** No plan reboots, powers off or changes `~/tmp/west-hold.conf`.
