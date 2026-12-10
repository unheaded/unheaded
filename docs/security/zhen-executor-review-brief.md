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
| 9 | A revert restores only the write's own bytes, through the write's gates: refused when the file changed since or lacks the signed hash, a snapshot of itself first, the path validator, beneath the root, a created file removed | `pkg/champion/revert_test.go` (ten `TestRevert*`, four mutants red: S-HOMECOMING Step 57), `TestRevertArgsStrict`, `TestExecutorReverts`, `TestExecutorRevertStale`, `TestExecutorRefusesRevert`, `TestConfirmCmd_Revert`, `TestConfirmCmd_RevertRefuses` |

Mutations that turned a test red: no signature check, no hash check, no expiry, no claim, no recover, a root others can write; for the second signature: no PIN check, no namespace, any key, either signature ignored, application, options, number of keys, version, console, remote, seat, SSH environment, local check, handle. Two survive because another check covers them: the key-type check and the format comparison (an ordinary key's signature has no flags octet).

## Known limits, for the reviewer to weigh

1. **The ML-DSA key is a file** that the approver's account, root, and so any process of `govan` on west (passwordless sudo) can copy. Claim 1 rests on the second signature, a security key's, with PIN and touch for each row (`ZHEN-APPROVER-KEY-DESIGN-2026-11-24.md`). The device has no screen: root on that host can show one call and have another signed, one for each touch. Nothing was tried with a real device.
2. A process that already runs as `zhen-agentd` can write its own root without any of this.
3. The person sees the call, not a diff: they cannot read the daemon's root. A `patch_file` is approved against contents they have not seen.
4. `AllowedPaths` of the executor's Champion has no test of its own: removing it survived, because the default allowlist also refuses the test's paths.
5. A database restored from a backup could bring back an approved, unclaimed row; it runs only while its signature is younger than `-confirm-max-age`.
6. Denial of service: an `app_zhen` login can fill the queue or make rows fail. It could before.
7. Two daemons on one Well and one root share the work safely; they would share the claim.

## Not checked

The unit's sandbox with the executor on; behaviour on a full disk; `patch_file` end to end through the executor (the tests use `write_file`).
