# Runbooks

Operational procedures. `runbooks/` holds YAML runbooks that Zhen's Champion can execute and author ([[Zhen AI|Zhen-AI]], ADR-024); `docs/runbooks/` holds prose incident runbooks.

## runbooks/ (YAML, Champion-executable)

| Area | Runbooks |
|------|----------|
| `data/` (7) | conversation-memory-maintenance, faiss-index-status, postgresql-backup-restore, postgresql-migration, store-backup-late, well-pg18-upgrade, well-restore-from-east-offsite |
| `deploy/` (8) | apt-repo-publish, branch-promotion-develop-staging-main, canary-deploy, emergency-rollback, full-stack-deploy, resign-unpushed-commits, rolling-upgrade, start-east-services |
| `infra/` (20) | akira-health-daemon, apt-repo-server, docker-compose-stack, east-nat-internet, heimdall-drift-publish-failing, heimdall-hook-events-lost, host-bootstrap, host-rebuild-exercise, host-settings-drift, kanban-git-link, kernel-upgrade, lxd-container-lifecycle, netbox-setup, ntp-time-sync, package-management, service-deploy, storage-health, systemd-service-debug, user-audit, west-startup-order |
| `network/` (9) | air-gap-egress-validation, bgp-bfd-session-down, bpf-flow-graph, dns-pihole-lxd, firewall-rules, network-diagnostics, vpn-status, west-east-network, wireguard-overlay |
| `observe/` (26) | alert-pipeline-silent, chaos-game-day, ci-red, compliance-well-fallback, container-stopped, dashboard-restart, gpu-monitoring, heartbeat-missing, high-latency, host-pressure, host-temperature, load-test, log-pipeline, log-rotation, memory-kill, monitoring-path, prometheus-scrape-check, service-health-sweep, slo-error-budget-burn, swap-monitoring, syslog-relay, trace-collector-down, unit-restart, wotan-topic-refused, zhen-overnight-abort, zhen-scheduler-stalled |
| `pki/` (4) | akira-cert-expiry-check, ca-compromise-root-rotation, generate-kingdom-certs, rotate-service-cert |
| `security/` (23) | aide-change-review, aide-check-stale, api-key-audit, build-key-ceremony, claude-api-key-rotation-spend-breach, compliance-evidence, compliance-profile-switch, container-security-scan, firewall-audit, git-history-secret-purge, heimdall-enrol-drift-key, incident-response, ioc-audit, kev-feed-stale, lich-mcp-operate, mcp-write-exec-enablement, module-listener-public, outbound-volume-deviation, secrets-rotation, security-audit, ssh-hardening, ssh-login-new-source, tls-cert-rotation |
| `wotan/` (5) | active-active-cutover, cluster-failover, cluster-setup, oom-state-recovery, pending-subscription-approval |

102 runbooks in 8 areas (the Doom runbooks moved to `unheaded-doom` on 2026-11-04). Lifecycle (`metadata.status` draft → approved, only Stevie approves, with an ISO `approved_at`), the checker `scripts/check-runbooks.sh` and its shrink-only baseline `runbooks/.check-baseline`: ADR-024 §6. Who authors and who approves: ADR-024 "Authorship and approval" (Claude authors, Zhen executes and may only draft, a local model authors for approval once the newest eval clears the bar); the drafts awaiting approval are listed in `docs/battle-plans/progress/S-CHAMPION-HARDENING-approvals.md` (E1). A live `runbook_execute` through the Champion needs the runbook's sha256 in `runbooks/MANIFEST.sha256`: run `scripts/runbook-manifest.sh --write` after any runbook edit (CI checks it). Each draft has a dry-run test in `tests/runbooks/`.

**Who may run what** (since 2026-12-24 the approval is enforced, not only recorded):

| Route | Runs |
|---|---|
| Zhen's Champion, live (`runbook_execute`), and `zhen-agentd -scheduler` (a job in the file, a `schedule_update`, every run) | Only an approved runbook: one YAML document whose `metadata` holds, each written once and as a string, `status: approved`, `approved_by` a name (letters of any script, digits, `.` `_` `@` `-`, single spaces; it starts with a letter, at most 64 bytes, and is not a word YAML reads as a boolean or null) and `approved_at` a date `"YYYY-MM-DD"` that YAML reads as a string (quote it) and that is not after today. Today is the UTC day on every host: an approval dated by a clock ahead of UTC waits until UTC reaches that day. No `status`, `draft`, `stub`, any other value or spelling (`Approved`, `"approved "`), a duplicated key, a second document, a value behind an alias or merge key, a `status` outside `metadata`, a key written twice in any mapping of the file, a file that is not UTF-8 or has a byte-order mark, a line break other than LF or CRLF, a YAML directive, nesting over 64 levels: refused with one sentence naming the file and what was found, recorded as a denied `runbook.execute` action. The scheduler holds the job instead of running it ([[Zhen-AI]] "Scheduler"). An approved runbook that does not read as `runbook/v1` (a section that is not a list of mappings, a command that is not a string) is refused for a live run too. One function decides: `champion.RunbookApproval` (`pkg/champion/runbookapproval.go`, ADR-165). Today that is one runbook, `security/ioc-audit`; `pkg/champion`'s `TestRunbookApproval_CommittedTree` lists them, so an approval is an edit to that list as well, and one dated in the future fails the test until its day |
| The Champion, dry run | Any runbook: nothing is executed |
| `scripts/run-runbook.py` by hand, the platform timers, Akira's exec check | Everything but a `draft` (a draft only with `--dry-run`). No manifest or seal check on this route, and no approval check unless asked for |
| The same, with `--require-approved` or `RUNBOOK_REQUIRE_APPROVED=1` in the environment | Only an approved runbook, by a Python copy of the Champion's rule. Both are tested on one table of states, `pkg/champion/testdata/runbook-approval-states.json`. The copy may refuse what the Champion takes (known: a tab after a key's colon, which PyYAML cannot read; an `env` or `parameters` section of the wrong shape), never the reverse as far as the table goes; a dry run is not affected. Off by default and set nowhere in the repo. The variable: `1`, `true`, `yes`, `on` turn it on; unset, empty, `0`, `false`, `no`, `off` leave it off; any other value exits 2 before anything runs. A refusal exits 1 with `REFUSED: <path> is not approved: <state>` |

An approval is three lines in the runbook, then `scripts/runbook-manifest.sh --write` and `--seal KEY`: the Champion checks the approval on the same bytes whose sha256 the sealed manifest lists, so an approval that was not sealed does not run either.

`runbooks/MANIFEST.sha256` is generated: `scripts/runbook-manifest.sh --write` lists the sha256 of every runbook after an edit, `--check` fails CI while it is stale, and `--seal KEY` seals it with an ML-DSA key (a person's act, after reading the change). The Champion refuses a live run of a runbook whose bytes are not in a sealed manifest. Never edit the manifest by hand.

`scripts/run-runbook.py` runs a runbook's `verification:` section after its steps succeed: each entry's `command` (or `check`) runs, `action: manual` entries are printed for the operator, and the run ends with `verification: n/m passed`; any failed check exits 1 (no rollback: every step succeeded). `--dry-run` lists the checks without running them. The checker `bash -n`s verification commands too.

The runner refuses a runbook before anything runs (`REFUSED: <path>: ...`, exit 1, dry run included) when there is no step or when it would have to pass over an entry: an unknown action, a precondition without `check`, a shell step with neither `command` nor `verify`, a section that is not a list. The checker reports the same as `nothing-to-run`. `--step N` outside the runbook exits 2. A step that reaches its `timeout` is stopped with everything it started; a child that runs as root cannot be, and is named with its pid (`STILL RUNNING`).

`zhen-eval -family runbook-draft` scores the five runbook-draft tasks of `eval/two-brains` with the same harness: the drafted YAML must dry-run, pass `scripts/check-runbooks.py --one` (strict draft rules, no baseline) and match the task's `requirements.json` (judge contract: `eval/two-brains/PREREG.md`, amendment 2026-10-27).

Plans in prose (not `runbook/v1`, not in the manifest): `runbooks/security/ir-plan-v1-2026-05-06.md` and `runbooks/security/ir-plan-v2-2026-10-27.md` (incident response), `runbooks/security/vuln-management-2026-05-06.md` (vulnerability management).

The Well's runbooks (backup-restore, migration, secrets-rotation) follow the migration ledger (ADR-101): no `DROP DATABASE`, no passwords in SQL. Backup locations are in [[Well Backups|Well-Backups]].

`deploy/rolling-upgrade` keeps what it may have to put back in `dist/debs/rollback-<commit>` on west: each host's versions and the debs for them. East takes the signed repo, west the debs in `dist/debs/rolling-<commit>`. Before anything moves it also records what a health sweep finds up on each host; after a host moves, anything in that record that stays down fails the run. Its rollback restores the packages and checks that record again; the repo keeps serving the failed build until a fixed commit is published. The keeping is `scripts/rolling-previous.sh`: `record KEEP APT_BASE PKG...` before anything moves (each host's versions and their debs), `health west|east KEEP` after a host moves, `restore west|east KEEP` for the rollback.

## docs/runbooks/ (incident prose)

> Reference design for a Kubernetes/Vault deployment that is not running (decision 43 pending); the live runbooks are the YAML ones above.

| Runbook | Trigger |
|---------|---------|
| `dns-failure.md` | DNS resolution failure (Greaves) |
| `ebpf-collector-failure.md` | eBPF collector down |
| `high-latency.md` | P99 > 2 s |
| `pleg-stall.md` | Node NotReady / PLEG stall (k8s) |
| `vault-seal.md` | Vault sealed |

---

> **Source:** [runbooks/](../runbooks/) · [docs/runbooks/](../docs/runbooks/)
