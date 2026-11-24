<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# Zhen's signed-approval executor: brief for the independent review

**Status:** built 2026-11-24 (M-218.5, Stevie's answer 28), off by default, on nowhere. It is not switched on before someone other than its author has reviewed it.

**What it does:** `wiki/Zhen-Agents.md`, "Signed approvals". Code: `pkg/zhenapproval`, `cmd/zhen-agentd/executor.go`, `confirmApproveSigned` in `cmd/zhen-claude/confirm_cmd.go`, `pkg/claudebridge/confirm_sql.go`, migration 059.

## What it must hold

| # | Claim | Where it is tested |
|---|---|---|
| 1 | No write runs without the approver's signature over that row, whatever `app_zhen` writes | `TestExecutorRefuses`, `TestEveryFieldIsBound`, the forged row in `executor_well_integration_test.go` |
| 2 | The process cannot replace the key it trusts | `TestLoadApproverKey` |
| 3 | A call runs at most once | `TestExecutorClaimFirst`, `TestExecutorTwoAtOnce`, migration 059's claim rules (`scripts/well/test-zhen-confirm.sh` section 9) |
| 4 | A signature is good for minutes and for one row | `TestFreshness`, "signature of another row" |
| 5 | Nothing outside the one root is written | "outside root", "dot dot", "a symlink out" (the Champion's gate) |
| 6 | Only `write_file` and `patch_file` | `TestExecutorToolsAndRoots`, `TestRefuses` |
| 7 | The person sees what they sign, and the call cannot redraw their terminal | `TestConfirmCmd_ForDaemonSigns` |
| 8 | Off unless asked for, and then whole or not at all | `TestExecutorConfig` |

Mutations that turned a test red: no signature check, no hash check, no expiry, no claim, no recover, a root others can write.

## Known limits, for the reviewer to weigh

1. **Where the approver's key lives decides everything.** On west any process of the account `govan` can use passwordless sudo, Claude Code sessions included. A key that account or root can read without a person can be used by them, and the typed code does not help: they can call the library. A passphrase or hardware-held key is not built. Until that is settled, claim 1 reads "without the key file".
2. A process that already runs as `zhen-agentd` can write its own root without any of this.
3. The person sees the call, not a diff: they cannot read the daemon's root. A `patch_file` is approved against contents they have not seen.
4. `AllowedPaths` of the executor's Champion has no test of its own: removing it survived, because the default allowlist also refuses the test's paths.
5. A database restored from a backup could bring back an approved, unclaimed row; it runs only while its signature is younger than `-confirm-max-age`.
6. Denial of service: an `app_zhen` login can fill the queue or make rows fail. It could before.
7. Two daemons on one Well and one root share the work safely; they would share the claim.

## Not checked

The unit's sandbox with the executor on; behaviour on a full disk; `patch_file` end to end through the executor (the tests use `write_file`).
