<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# Zhen's signed-approval executor: brief for the independent review

**Status:** built 2026-11-24 (M-218.5, Stevie's answer 28), off by default, on nowhere. It is not switched on before someone other than its author has reviewed it.

**What it does:** `wiki/Zhen-Agents.md`, "Signed approvals" and "Reverting a write". Code: `pkg/zhenapproval` (`device.go` for the second signature), `cmd/zhen-agentd/executor.go`, `confirmApproveSigned` in `cmd/zhen-claude/confirm_cmd.go` and `confirm_device.go`, `cmd/zhen-claude/confirm_revert.go`, `RevertAction` in `pkg/champion/write.go` and `revertcall.go`, `pkg/claudebridge/confirm_sql.go`, migrations 062, 064 and 067.

## What it must hold

| # | Claim | Where it is tested |
|---|---|---|
| 1 | No write runs without the approver's two signatures over that row (ML-DSA-65, and a security key's with PIN and touch), whatever `app_zhen` writes | `TestExecutorRefuses`, `TestEveryFieldIsBound`, `TestVerifyDevice`, `TestApproverNeedsBoth`, the forged row in `executor_well_integration_test.go` |
| 2 | The process cannot replace the key it trusts | `TestLoadApproverKey` |
| 3 | A call runs at most once | `TestExecutorClaimFirst`, `TestExecutorTwoAtOnce`, migration 062's claim rules (`scripts/well/test-zhen-confirm.sh` section 9) |
| 4 | A signature is good for minutes and for one row | `TestFreshness`, "signature of another row" |
| 5 | Nothing outside the one root is written | "outside root", "dot dot", "a symlink out" (the Champion's gate) |
| 6 | Only `write_file`, `patch_file` and `revert_action` | `TestExecutorToolsAndRoots`, `TestRefuses`, `TestRevertQueueOnly` (no model, no pending token, the queue principal alone) |
| 7 | The person sees what they sign, and the call cannot redraw their terminal | `TestConfirmCmd_ForDaemonSigns` |
| 8 | Off unless asked for, and then whole or not at all | `TestExecutorConfig` |
| 9 | A revert restores only the write's own bytes, through the write's gates: the signed call names the snapshot row, the path, the hash of what goes back and what the file is now, and the row must be one the executor's login wrote and agree with all of it; refused when the file changed since; a snapshot of itself first, the path validator, beneath the root, the size cap, a created file removed | `pkg/champion/revert_test.go` (`TestRevert*`, `TestRevertRefusesASpecTheRowDoesNotMatch`, `TestRevertIgnoresOtherRowsOfTheAction`; eight mutants red), `TestRevertArgsStrict`, `pgstore` `TestSnapshots` and the wellint `TestWellSnapshots` (the writer stamp, against the trigger), `scripts/well/test-zhen-confirm.sh` section 11, `TestExecutorReverts`, `TestExecutorRevertStale`, `TestExecutorRefusesRevert`, `TestConfirmCmd_Revert`, `TestConfirmCmd_RevertRefuses`, `TestConfirmCmd_ApproveRefusesRevert` |

Mutations that turned a test red: no signature check, no hash check, no expiry, no claim, no recover, a root others can write; for the second signature: no PIN check, no namespace, any key, either signature ignored, application, options, number of keys, version, console, remote, seat, SSH environment, local check, handle. Two survive because another check covers them: the key-type check and the format comparison (an ordinary key's signature has no flags octet).

## Known limits, for the reviewer to weigh

0. **Third review (2026-12-10, S-HOMECOMING).** Its F1 (high: any `app_zhen` login could plant a snapshot row that a signed revert would then write), F2 (medium: the signing terminal did not show what a revert does; a queued revert row could be signed with `-for-daemon approve`), F3 (a pending token could carry a revert), F5 (a name near NAME_MAX could not be written) and two of F4's surviving mutants are fixed; the record is in `~/tmp/zhen-executor-review-2026-12-02.md` on west.

1. **The ML-DSA key is a file** that the approver's account, root, and so any process of `govan` on west (passwordless sudo) can copy. Claim 1 rests on the second signature, a security key's, with PIN and touch for each row (`ZHEN-APPROVER-KEY-DESIGN-2026-11-24.md`). The device has no screen: root on that host can show one call and have another signed, one for each touch. Nothing was tried with a real device.
2. A process that already runs as `zhen-agentd` can write its own root without any of this.
3. The person sees the call, not a diff: they cannot read the daemon's root. A `patch_file` is approved against contents they have not seen.
4. `AllowedPaths` of the executor's Champion has no test of its own: removing it survived, because the default allowlist also refuses the test's paths.
5. A database restored from a backup could bring back an approved, unclaimed row; it runs only while its signature is younger than `-confirm-max-age`.
6. Denial of service: an `app_zhen` login can fill the queue or make rows fail. It could before.
7. Two daemons on one Well and one root share the work safely; they would share the claim.

## Not checked

The unit's sandbox with the executor on; behaviour on a full disk; `patch_file` end to end through the executor (the tests use `write_file`).
