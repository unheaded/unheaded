<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# The Proposed ADRs, read against the code (2026-12-28)

38 ADRs are Proposed. Each was compared with develop at `2824f1e7b`; line numbers are of that commit. This page decides nothing and changes no status.

- **Not looked at:** the hosts. "Live" is taken from the records, not checked again.
- **Only named, not judged:** ADR-166 and the public daily report. The author parked both.
- **Sizes** are hours of building and testing, without review or sittings. They are guesses, not promises.

| Recommendation | Count | ADRs |
|---|---|---|
| Accept | 12 | 126, 128, 129, 130, 131, 132, 134, 145, 152, 155, 156, 165 |
| Amend, then accept | 7 | 056, 057, 095, 096, 133, 144, 148 |
| Split | 5 | 114, 116, 123, 136, 159 |
| Reject | 1 | 122 |
| Park | 13 | 115, 118, 119, 121, 137, 139, 140, 141, 142, 143, 146, 166, 167 |

"Accept" means the decision is right. It does not lift ADR-112's plan freeze: a parked ADR still needs the author's word before anyone builds.

## Questions for the author

Each can be answered yes or no.

| # | Question | Recommendation |
|---|---|---|
| 1 | Do pieces 2 to 5 of "Ready to build" leave the plan freeze? (Piece 1 is under ADR-116, where it is lifted already) | **Yes.** All are small, and two of them repair writes that can lose data in a power cut |
| 2 | Accept ADR-056 and ADR-057 with the amendments of 2026-12-28 at their ends? | **Yes.** They then describe what runs |
| 3 | Accept ADR-126, 145, 152, 155 and 156 as written? | **Yes.** No question is open that stops them. 155 and 156 still need their build and sittings |
| 4 | ADR-165: answer H2, H3, H4 and H5 all with option A, and accept it? | **Yes.** H5 (one IPv6 /64 counts as one client) comes before anyone runs a login over IPv6 |
| 5 | Folds, ADR-128 to 132: is the Go writer that `unheaded hop rules apply` uses also the node writer for these planes? | **Yes.** It exists, and `deploy/systemd/unheaded-hop.service` calls it. It answers the question the five share |
| 6 | Folds: may they start after ADR-116's soak week, load balancer first? | **Yes.** It is the cleanest. ADR-134 can wait for ADR-119 |
| 7 | ADR-133: its home, the `monad` service, was archived on 2026-11-15. Wait with this fold until a second wire version is drafted? | **Yes.** Until then it has nothing to translate |
| 8 | Reject ADR-122 (the Go embedding path)? | **Yes.** Nothing asks for embeddings any more. The text stays as a record |
| 9 | ADR-114: security keys are built. Drop the time-based codes (TOTP) from it? | **Yes.** They are the weaker factor, and a second one to maintain |
| 10 | ADR-123: take only the log level out of its hold, so that alerts use the program's own level? | **Yes.** The dashboard already reads it that way; the alerts do not |
| 11 | ADR-136: serve the lab zones from the CoreDNS we already run, instead of adding BIND? | **Yes.** It adds no third party |
| 12 | ADR-159: accept the part that is built and live, and leave its ten questions to an ADR of their own? | **Yes.** |

## Ready to build

Five pieces. None needs a technical decision, new third-party code, rights on another host, or the author's hands. I found no sixth that meets all of these. In this order:

### 1. The alert path test covers the canary and the beat (ADR-116, 2 to 3 h)

This is step 141 of `docs/battle-plans/S-MONITOR-MONITORS-battle-plan.md`.

- **Missing:** `scripts/monitoring/test-alert-path.sh` holds eight promises. None is about the canary or the beat.
- **Do:** add promise 9: a canary goes down the ticket route, appears in no mail, and leaves a receipt after the digest. Add promise 10: a beat that names two missing signals puts its line in that digest.
- **Watch:** the plan calls them 8 and 9, but 8 has since been taken by the webhook token.
- **Test:** the script itself, on its own throwaway containers. It needs docker, so it wants a quiet host. Break each promise once and see it fail.

### 2. One way to replace a file (ADR-165, layer 4; 6 to 8 h)

`pkg/statefile.WriteFile` (`pkg/statefile/statefile.go:74`) is the function the ADR asks for. Eleven writers rename a new file into place without flushing it first. After a power cut the file can be empty under its right name.

- **Move these nine:** `pkg/compliance/executor/executor.go:202`, `pkg/codeindex/codeindex.go:262`, `cmd/osv-poller/main.go:247`, `cmd/zhen-agentd/scheduler.go:1032`, `cmd/well-retention/metrics.go:94`, `cmd/tyrin/internal/advisory/advisory.go:137`, `pkg/lichtools/confirm.go:370`, `pkg/threatfeed/osvfeed/osvfeed.go:465`, `services/timeguru/internal/sync/sync.go:125`.
- **Leave these two where they are, and add the flush there:** `cmd/crypto-inventory/reconcile.go:231` and `cmd/honeypot/persona_main.go:335`. They write through an `os.Root` on purpose, so that a planted link is not followed.
- **Watch:** the executor also sets the owner before the rename. `WriteFile` cannot, so it needs an option for that first. The executor changes hosts: give it its own commit and review.
- **Then the gate:** a shrink-only list of files that call `Rename` themselves, and a case for it in `scripts/check-gates-can-fail.sh`. Some calls are moves, not writes (`cmd/cert-gen/main.go:235`, `pkg/sandbox/hostgit.go:121`, `pkg/threatfeed/osvfeed/osvfeed.go:422`, `pkg/lichtools/confirm.go:268`); they start on the list.
- **Test:** for each writer, a failed write leaves the old file whole, and the mode is as before.
- **Later, no hurry:** about a dozen more writers have their own copy with the flush. The list lets them go one by one.

### 3. A user program cannot grow into its heap (ADR-145; 3 to 5 h)

- **At link time:** `crates/xv6-mbc/adapters/Makefile.mbc-userland`. After each link, read `_end` with `riscv64-unknown-elf-nm` and fail at 0x10000 or above, naming the program and the value. Best placed in the rule `$T/%.mbc`, which every program passes.
- **At load time:** `check_resident_regions` (`cmd/upc-bootctl/src/opscan.rs:233`) accepts a record up to the end of the slice (line 180). Lower that to the heap's start.
- **One number:** `UPC_HEAP_BASE` is in `ebpf/monad-cpu-ebpf/src/phase12.rs:121` and `crates/xv6-mbc/adapters/upc_slots.h:52`. Tie the new constant to it in `cmd/upc-bootctl/tests/parity_slot_tables.rs`, which reads it already (line 69).
- **Test:** a record that ends at 0x10000 passes, one byte more is refused; a program with a large array fails to link.
- **Changed since the ADR:** it says the load check cannot see `.bss`. Since 2026-11-15 the sidecar carries `.bss`, so it can.

### 4. One set of security headers (ADR-165, layer 1; 3 to 4 h)

Every service already passes through `httputil.SecurityHeaders` (`pkg/httputil/security_headers.go:44`). Three then set some of the same headers again from an older copy, and the older values win.

- **Kanban:** remove `securityHeadersMiddleware` (`cmd/kanban-app/middleware.go:250`) and pass its content policy with `WithCSP` at `cmd/kanban-app/main.go:347`.
- **Dashboard:** remove `withSecurityHeaders` (`cmd/dashboard-backend/internal/server/server.go:386`, used at 572). Its policy is already passed at 576.
- **Wotan:** remove `SecurityHeaders` (`services/wotan/internal/middleware/middleware.go:188`) and its use at `services/wotan/cmd/wotan/main.go:649`.
- **Watch:** the shared function sends `Referrer-Policy: no-referrer`. With it a browser sends `Origin: null` on a plain form post. That should hurt nothing: only kanban's preflight answer (`cmd/kanban-app/middleware.go:48-60`) and the WebSocket check (`pkg/httputil/origin.go:27`) read `Origin`, and neither sees a form. Try one login on each page all the same.
- **Test:** for each of the three, one request, and the policy must hold `frame-ancestors`, `base-uri` and `form-action`. The shared default has no `form-action`; Wotan needs it passed.

### 5. The stale service list at the root goes (ADR-165, layer 4; 1 h)

- **Remove** `services.yaml` at the root. No program reads it, and its ports are wrong. `configs/services.yaml` is another file and stays.
- **With it:** the line in `pkg/auth/retired_identities_test.go:37`; the example in `cmd/dashboard-backend/main.go:137`, which also shows the wrong file format, and the man page made from it (`man/dashboard-backend.1:70`); the mention in `wiki/Project-Structure.md:66`.
- **Test:** `go test ./pkg/auth ./cmd/dashboard-backend`, the man page check, `tests/scripts/test_doc_links.py`.

## All 38

| ADR | What it wants | What exists today | Overtaken by | Still sensible? | Rest | Only the author can decide | Recommendation |
|---|---|---|---|---|---|---|---|
| [056](ADR-056-pgvector-auxiliary-corpus-sharding.md) | Zhen searches several sources at once and knows how far to trust each | `pkg/retrieval/federated.go:42`, three backends (`cmd/zhen-agentd/main.go:1361`) | ADR-122 parked the embeddings | Yes for the idea; the vector tables are stale | 0 h | Question 2 | **Amend, accept** |
| [057](ADR-057-unheaded-source-code-indexing.md) | Zhen can search our own source code | `pkg/codeindex/codeindex.go:200`, by word instead of by meaning | As 056 | Yes, as built | 0 h; more languages 4 to 8 h | Question 2 | **Amend, accept** |
| [095](ADR-095-slow-roll-structural-review.md) | Flag every badly shaped piece of code, then mend one at a time | Not that. The source ledger `docs/sweeps/TOTAL-SOURCE-SWEEP.tsv` (ADR-090) reads every file once | ADR-096, ADR-102 and ADR-090 took most of its supply-chain half | Half. Its numbers are old and some named code is deleted (ADR-121) | 6 to 10 h to flag; mending is open-ended | Whether the structure half ever starts | **Amend:** close the supply-chain half, measure again |
| [096](ADR-096-dependency-gate-cost-to-fake.md) | No new dependency without a recorded review | `scripts/check-dependency-baseline.sh`, `check-python-audit.sh`, `check-dep-staleness.sh` with `cmd/depaudit`; `docs/policy/dependency-watch.md` | None | Yes. The status line does not name the staleness check, and the watch file quotes old versions | 6 to 10 h: Rust and Python rows, a check for archived projects | The limits in its §6; what replaces the archived YAML library | **Amend:** accept what is built, list the rest |
| [114](ADR-114-user-authentication-for-every-web-page.md) | One login for every web page | Sessions, security keys (`pkg/webauthn`), sign-on for other programs (`cmd/unheaded-auth/authorize.go`) | ADR-157 and ADR-158 built two of its parts | Yes. TOTP looks stale now | 20 to 40 h, mostly the gate in front of foreign pages | Question 9; whether everyone needs a second factor | **Split:** accept what is built; the gate gets its own ADR |
| [115](ADR-115-smallest-install-for-a-shop-owner.md) | A very small install for a shop owner | Only parts others use: `cmd/heimdall-daemon`, `cmd/unheaded-baseline`, `deploy/nftables` | None | Yes, but early | 80 h and more | When it starts | **Park** |
| [116](ADR-116-monitor-the-monitors.md) | A signal that goes missing raises an alert | Built and recorded as live on west: `cmd/warden`, `config/monitoring/expectations.yaml` | None | Yes | 2 to 3 h without a host (piece 1); the rest is east, the soak week and a game day | The end of the soak week; `UH-MON-01`; the public report is parked by him | **Split:** accept without the public report, which stays parked |
| [118](ADR-118-pi-hole-twice-behind-one-front.md) | Two Pi-holes behind one DNS front | Nothing; only settings of the one Pi-hole (`deploy/pihole`) | None | An idea only, by his own word | 10 to 15 h | Everything: it is his network | **Park** |
| [119](ADR-119-shield-xdp-pqc-fast-path-design.md) | Check post-quantum signatures early in the kernel | The user-space verifier `services/shield/pqc_verify.go`; `ebpf/pqc-common` has no user | ADR-159 moved to ML-DSA-87; the design says 65 | Not before a second Shield exists. Its size figures are old | 40 to 60 h | Whether a second Shield is wanted | **Park** |
| [121](ADR-121-a-future-waf.md) | Perhaps a web firewall one day | Nothing here; the old one is in its own archive | None | As an idea, yes | Unknown | Everything | **Park** |
| [122](ADR-122-go-embed-service.md) | A Go service that makes embeddings | Nothing. The Python embedder is gone since 2026-12-22 (`c6e1ff243`) | Full-text search in Postgres; ADR-056 as built | Stale: no caller is left in Zhen | 0 h | Question 8 | **Reject**, keep as record |
| [123](ADR-123-uniform-logs-and-columns-at-the-sink.md) | Every program logs alike, with the same columns | Columns in `config/clickhouse/schema/001-logs.sql`. The stored level is still the journal's (`config/vector/vector.yaml:44`); the dashboard works out the real one (`cmd/dashboard-backend/internal/logsource/clickhouse.go:90`) | ADR-116 took the watching, ADR-117 the log path, ADR-165 H4 the one logger | Partly | 3 to 5 h for the level; 15 to 25 h for the rest | Question 10; its hold | **Split:** the level now, the rest stays on hold |
| [126](ADR-126-private-hbh-option-registry.md) | A list of our own packet option numbers | Monad's 0x3E (`ebpf/monad-common/src/lib.rs:57`, `pkg/monadpkt/monadpkt.go:38`) | ADR-152 archived the file it wanted to change | Yes, as a list. No code is left to change | 0 h | Whether to accept it | **Accept** |
| [128](ADR-128-fold-firewall.md) | Firewall plane becomes part of Cuirass, rules only | `services/firewall`, run by nothing | None. Its node writer exists now: `pkg/hoprules`, `deploy/systemd/unheaded-hop.service` | Yes | 6 to 10 h | He decided to fold. Open: the time, and question 5 | **Accept** |
| [129](ADR-129-fold-qos.md) | Traffic priority plane becomes part of Cuirass | `services/qos`, run by nothing | None | Yes, without its ten-a-second loop | 5 to 8 h | As 128 | **Accept** |
| [130](ADR-130-fold-nfv.md) | Function chains become part of Cuirass | `services/nfv`, run by nothing; still takes a raw file descriptor number (`nfv.go:448`) | None | Least clear of the seven | 5 to 8 h for its option A | As 128; option A, B or C. I would take A, definitions only | **Accept**, option A |
| [131](ADR-131-fold-failover.md) | Failover becomes part of Cuirass | `services/selfheal`, run by nothing | None. ADR-029 leaves the judging to Akira | Yes | 8 to 12 h | As 128 | **Accept** |
| [132](ADR-132-fold-loadbalancer.md) | Load balancer becomes part of Cuirass | `services/loadbalancer`, run by nothing; the only one that writes a map (`bpfsync.go:21`) | None | Yes, the cleanest | 6 to 10 h | As 128 | **Accept** |
| [133](ADR-133-fold-version.md) | Version translation becomes part of the `monad` service | `services/version`, run by nothing | S-WASTE-OUT archived `cmd/monad` (`7154b7918`): the target is gone | The target is stale, the fold is not needed yet | 4 to 6 h, later | He decided to fold. Open: a new home, question 7 | **Amend:** name a new home, wait for a second wire version |
| [134](ADR-134-fold-keymgmt.md) | Key records become part of the issuer | `services/keymgmt`, run by nothing; `GenerateKey` makes no key (`keymgmt.go:194`) | None | Yes | 8 to 12 h | He decided to fold. Open: the time; it can wait for 119 | **Accept** |
| [136](ADR-136-bind-zones-and-locked-down-ca.md) | Our own names for the lab and a locked-down certificate authority | CoreDNS (`docker-compose.yml:738`); two authorities (`cmd/cert-gen`, `pkg/tls/ca.go`); `runbooks/pki` | ADR-159 for the authority | The names yes; the authority half is mostly done, and a hardware key cannot hold ML-DSA | 6 to 10 h for the names | Question 11; which domains | **Split** |
| [137](ADR-137-doom-range-check-and-dashboard-links-to-uhl.md) | The port range check moves to another repository | Still here, and it can only warn (`.github/workflows/security.yml:573`) | None. The dashboard holds no Doom links any more | Yes, small | 2 h here | It waits for his other repository | **Park** |
| [139](ADR-139-shared-admin-page.md) | One admin page for users, roles and mail | Host commands (`cmd/unheaded-auth/usercmd.go:83`). A plan of 296 steps, not to be run (`docs/battle-plans/S-ADMIN-PAGE-battle-plan.md`) | ADR-158 covers part of its directory wish | Yes. "Nothing is planned" in its status is out of date | 80 to 120 h | When; the plan's twenty questions | **Park** |
| [140](ADR-140-notifications-and-messages.md) | Notices and messages on every page | Nothing | None; it needs 139 | Yes, later | 40 h and more | When | **Park** |
| [141](ADR-141-chaos-controller-always-on.md) | Chaos tests that run all the time | A schedule for game days (`services/yaldabaoth/gameday.go:135`) | None | Yes, after 1.0.0 as he said | 15 to 25 h | Its seven points | **Park** |
| [142](ADR-142-wotan-as-a-redis-class-store.md) | Wotan as fast and small as Redis | Benchmarks: `cmd/perf-benchmark`, and publish to 1, 10 and 100 readers (`services/wotan/internal/wotan/wotan_test.go:933`), which the ADR misses | None | As a pitch. Measuring comes first | 6 to 8 h to measure; the rest unknown | The goal | **Park** |
| [143](ADR-143-terraform-multi-cloud-template.md) | Templates to start Unheaded in any cloud | An empty skeleton outside this repository. Also `deploy/tofu` here, with modules for the lab, which the ADR does not mention | None | Yes, after 1.0.0. It should say what becomes of `deploy/tofu` | 40 h and more | Terraform or OpenTofu; which clouds | **Park** |
| [144](ADR-144-footprint-shrink-the-hungriest.md) | Make the hungriest programs smaller | Item 1 is built. The ring reader it calls "not built" exists for latency (`cmd/trace-collector-go/latency_events.go:346`) | ADR-162 for the reader; ADR-147 plans 8 and 9 for the rest | Its open items belong to ADR-147 now | 0 h here | The target for a small host | **Amend:** record item 1, hand the rest to ADR-147 |
| [145](ADR-145-upc-user-image-ceiling-check.md) | A program too big for its space is refused | A looser bound (`cmd/upc-bootctl/src/opscan.rs:180`) | None | Yes | 3 to 5 h (piece 3) | Questions 1 and 3 | **Accept** |
| [146](ADR-146-upc-scrub-slice-at-reap.md) | Memory is wiped when a process ends | The slot is freed, not wiped (`ebpf/monad-cpu-ebpf/src/main.rs:2888`) | None | Yes, but its cost in the kernel must be measured first | 8 to 16 h | Whether the cost is worth it | **Park** |
| [148](ADR-148-yggdrasil-as-packages.md) | Hardening shipped as packages, not as an image | `cmd/unheaded-baseline` (it checks, it does not set), `deploy/host-settings/west.tsv`, `scripts/check-host-settings.sh`, Ansible roles | Partly by those | Yes, but its package name is taken by the program that checks | 15 to 25 h | Its five questions | **Amend:** new name, start from what exists; stays parked |
| [152](ADR-152-zhend-archived-subsystems.md) | Record that four unused parts of zhend left | Done; he ruled it on 2026-11-18 | None | Yes, as a record | 0 h | Whether to accept it. A part's return stays parked | **Accept** |
| [155](ADR-155-tracing-off-until-a-signed-grant.md) | Tracing runs only on a signed, timed permission | No code. A plan of 286 steps (`docs/battle-plans/S-TRACE-GRANT-battle-plan.md`) | None | Yes; every question is answered | 40 to 50 h and sittings | Its start | **Accept** |
| [156](ADR-156-zhen-starts-on-a-key-quorum.md) | Zhen starts only when two security keys agree | The parts: `pkg/webauthn`, `pkg/zhenapproval/device.go` | None | Yes; every ruling is given | 20 to 30 h and a sitting to enrol keys | Its start | **Accept** |
| [159](ADR-159-cnsa2-as-the-built-in-crypto-profile.md) | The strongest standard cryptography everywhere | What the tools allow is built and recorded as live since 2026-12-15 | None | Yes | Unknown until its questions are answered | Question 12; the ten questions | **Split:** accept the built part |
| [165](ADR-165-one-home-for-each-security-decision.md) | Each security rule lives in one place | H1 and H6 are done. The file writer exists (`pkg/statefile/statefile.go:74`) | None | Yes | Pieces 2, 4 and 5: 10 to 13 h; the packet layer and the rest 40 to 60 h | Question 4 | **Accept** |
| [166](ADR-166-events-judged-as-they-arrive.md) | An alerting engine of our own | Not judged | None | Parked by the author | Not judged | Not judged | **Park** (his word) |
| [167](ADR-167-the-audit-stream-leaves-the-kingdom.md) | Audit logs leave for machines that Unheaded cannot touch | Both programs: `cmd/audit-sender`, `cmd/audit-receiver`, `pkg/auditstream`; installed nowhere | None | Yes | 0 h of code known | He sets the receivers up by hand, and wants to talk before it is final | **Park** until then |

## What ADRs say that is no longer true

The ADRs were not edited, apart from the two amendments.

- **ADR-139** says nothing is planned. A plan exists since 2026-12-24, marked not to be run.
- **ADR-142** lists fewer Wotan benchmarks than there are.
- **ADR-143** does not mention `deploy/tofu`.
- **ADR-144** says the ring reader is not built, and places Wotan's one-second list at line 507. It is at `services/wotan/internal/grpc/topic_service.go:384`.
- **ADR-145** says the load check cannot see `.bss`. It can.
- **ADR-128 to 133** quote verified instruction counts of 2026-11-04. `docs/policy/ebpf-insns-baseline.tsv` holds today's, and they are far lower.

Four index rows said less than their files (139, 144, 155, 156). They are mended in both index pages; no status word changed.

## Not settled

- Whether the word index is good enough for Zhen. Nobody measured it.
- The sizes of ADR-115, 119, 140, 142, 143 and 159 are the weakest guesses here.
