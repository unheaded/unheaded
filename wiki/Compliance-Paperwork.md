# Compliance Paperwork

The written half of the compliance program (ADR-097/098): policies, plans, the generated system security plan, the privacy pack, and the three attestations only Stevie signs. The machine half (catalog, collectors, findings register) is in `compliance/catalog/` and ADR-098.

## Where things are

| What | File |
|---|---|
| Information security policy | `compliance/policies/information-security-policy.md` |
| Single-operator posture (accepted gaps, compensating controls) | `compliance/policies/single-operator-posture.md` |
| Contingency plan (assets, key custody, RPO/RTO, recovery order) | `compliance/policies/contingency-plan.md` |
| Risk management strategy (appetite, categorization, criticality) | `compliance/policies/risk-management-strategy.md` |
| Incident response plan v2 | `runbooks/security/ir-plan-v2-2026-10-27.md` (v1 kept, superseded) |
| First tabletop (Wotan OOM replayed) | `docs/incidents/tabletop-2026-10-27.md` |
| Host rebuild exercise (draft, not yet run) | `runbooks/infra/host-rebuild-exercise.yaml` |
| System security plan, generated on the host | `var/compliance/SSP.md` (not committed: collected data stays on the host) |
| Crosswalk spot-check | `docs/compliance/crosswalk-review-2026-10-27.md` |
| Privacy pack | `docs/compliance/privacy/` (PII inventory, notice, processing record, DPIA, processor template, suppliers) |
| Open decisions with defaults | `docs/compliance/privacy/decisions-for-stevie.md` |
| Attestation drafts + access-review walk | `docs/compliance/drafts/attestations/` |

The May 2026 matrices under `docs/compliance/control-matrix/` are historical snapshots; the live crosswalk is `compliance/catalog/controls.yaml`.

Generated files, never edited by hand:

| File | Written by | From |
|---|---|---|
| `compliance/catalog/frameworks/*.yaml` except `30-` and `40-`, and `compliance/catalog/references/*.yaml` | `scripts/compliance/import-frameworks.py [--out DIR] [--only hipaa]` (standard library only; it downloads) | The publishers' machine-readable releases: NIST OSCAL catalogs, FedRAMP's Rev 5 baseline workbook, ComplianceAsCode's CIS Ubuntu 24.04 structure (IDs and levels only), eCFR's XML of the HIPAA Security Rule. Each file's header records the source URL, retrieval time, sha256 and upstream version. The numeric prefix is the display order |
| `compliance/catalog/frameworks/30-soc2-tsc-security.yaml`, `40-iso27001-2022-annex-a.yaml` | by hand (`AUTHORED (not generated)` in the header) | the published ID structure only; the criteria text is AICPA's and ISO's and is left out |
| `compliance/baseline/baseline.yaml` | `go run ./cmd/compliance-evidence baseline` | the host-scoped evidence sources of `compliance/catalog/controls.yaml` and the frameworks (ADR-098); each host's `unheaded-baseline` evaluates its own entries |
| `deploy/ansible/compliance/**` | `go run ./cmd/compliance-evidence ansible` | `compliance/remediation/fixes.yaml` (ADR-099) |

Two evidence scripts read the compose file as written, not what runs, and are evidence sources, not CI gates (ADR-097): `scripts/compliance/check-edge-tls.sh [compose-file]` (UH-TLS-01: the edge redirects HTTP to HTTPS, sets a TLS 1.3 minimum and does not serve its API insecurely; written while it failed, which the dashboard shows) and `scripts/compliance/check-service-auth.sh [compose-file]` (UH-AUTHN-01: every first-party service sets `AUTH_ENABLED=true`, or carries the token variable it checks itself).

## HIPAA Security Rule

`compliance/catalog/frameworks/90-hipaa-security.yaml` (`hipaa-security`) holds 45 CFR Part 164 Subpart C as eCFR shows it in force on 2026-12-22 (last amended there 2020-11-24): 22 standards and 41 implementation specifications, 19 required and 22 addressable. It is a map of controls, not a certification, and no compliance is claimed. Unheaded holds no electronic protected health information; a mapping says a control's evidence supports part of the same safeguard.

- **Marks.** A title keeps the rule's own (Required) or (Addressable). Addressable is not optional: 164.306(d)(3) asks for the specification, or a documented reason and an equivalent measure where reasonable. A standard shows (Required) where Appendix A marks it (R), six of them; the rest carry no mark, and 164.306(c) binds all.
- **Count.** `compliance/catalog/references/hipaa-appendix-a.yaml` is Appendix A to Subpart C as printed: 18 standards, 36 specifications. The import and `TestHIPAAMatchesAppendixA` hold the framework to it. The framework adds 164.314 and 164.316 (4 standards, 5 specifications), which the table leaves out. The table prints no mark on Workforce Clearance Procedure; the text of 164.308(a)(3)(ii)(B) says addressable.
- **Mappings.** 9 requirements are mapped, 54 are not and show as UNMAPPED. Every mapping is an agent's judgement awaiting Stevie's reading, and the control's `rationale` says so; after reading one, change its marker to `HIPAA (read by Stevie YYYY-MM-DD):`. `TestHIPAAMappingsSayWhoJudged` accepts nothing else.
- **A newer text.** Move `HIPAA_DATE` in the script, run it with `--only hipaa`, read the diff. The import stops if the text and Appendix A disagree in a new way.
- **Pending change.** HHS proposed a rewrite of the rule on 2025-01-06 ([90 FR 898](https://www.federalregister.gov/documents/2025/01/06/2024-30983/hipaa-security-rule-to-strengthen-the-cybersecurity-of-electronic-protected-health-information), RIN 0945-AA22); on 2026-12-26 the Federal Register listed no final rule under that RIN.

## Regenerate the SSP

```bash
go run ./cmd/compliance-evidence                                   # collect evidence first (var/compliance/evidence.json)
go run ./cmd/compliance-evidence ssp -out var/compliance/SSP.md
```

The SSP is built from collected evidence, so it stays on the host: the tool refuses an output path inside the repository except under the gitignored `var/` (2026-11-09).

One section per control (status with the date that decided it, statement, rationale, evidence sources, mappings) and `## SoA`, the framework coverage table. It prints no record details or commits, so a regeneration diff shows only what changed. `-at YYYY-MM-DD` evaluates at the end of that UTC day.

## Sign an attestation (Stevie only)

```bash
scripts/compliance/sign-attestation.sh --dry-run access-review   # show the file
scripts/compliance/sign-attestation.sh access-review             # write, sign, commit
```

Refuses unless `git config user.email` is the owner's and signing works. Writes `compliance/attestations/<name>.yaml` dated today (UTC), expiring after the control's freshness window (365 days; access review 90), and commits that file alone. The three controls (UH-POL-01, UH-IR-01, UH-AC-01) read NOT_ASSESSED until then, and FAIL once an attestation expires.

## Enforcing mode (not on)

`unheaded-baseline` has an enforcing code path behind a flapping breaker and a package preinst gate, but every host's
mode file says `audit`. Turning it on needs a 7-day audit soak (`docs/compliance/enforcing-soak.md`:
`unheaded_baseline_would_enforce_total` stays 0), Stevie's answers to E-E in
`docs/compliance/privacy/decisions-for-stevie.md`, and a root drop-in measured on east first. The LICH-017 campaign
(`go test ./tomb/lich/LICH-017-baseline-agent/...`) covers forged, replayed and soak-forged reports.

## Wire compliance plane

`compliance-evidence wire` is off: without `--serve` it says so and exits. `--serve` runs the plane on `127.0.0.1:19015` (ADR-127); any other address needs `AUTH_ENABLED=true`. `--audit-ring PATH` consumes a pinned `compliance-ebpf` `AUDIT_LOG`. With no packets evaluated the API answers `no_data: true` and a score of 0, never 100. `/ready` answers 503 until the plane has started; a policy whose `action` is not `ALLOW` or `BLOCK` is refused with a 400. On a host nothing runs it; in the lab namespace two units do (next section). The plane adds nothing to the evidence file.

### Wire compliance in the lab

Stevie's word of 2026-12-22: on, in the lab network namespace on west only. Two units, one account (`unheaded-wire-compliance`, uid 16798), both inside `lab127` (`unheaded-lab-netns@127.service`: the veth pair `steel127-n`, `steel127-h` and no link to the root namespace; [[eBPF Programs|eBPF-Programs]], "Lab namespaces"):

| Unit | Runs | Holds |
|---|---|---|
| `unheaded-wire-compliance-xdp.service` | `ebpf-loader --only compliance-ebpf` on `WIRE_IFACE`, maps pinned in the account's own `/sys/fs/bpf/unheaded/compliance-ebpf` (`deploy/tmpfiles.d/unheaded-wire-compliance.conf`), removed on stop | CAP_BPF, CAP_NET_ADMIN, CAP_PERFMON |
| `unheaded-wire-compliance.service` | `compliance-evidence wire --serve --listen ${WIRE_LISTEN} --audit-ring <the AUDIT_LOG pin>`; bound to the unit above, so stopping that one stops both | no capability; of bpffs it sees the one pin |

| Setting (`/etc/unheaded/wire-compliance.env`, from `deploy/systemd/wire-compliance.env.example`) | Default | What |
|---|---|---|
| `WIRE_IFACE` | none: required | The interface `compliance_xdp` attaches to. `steel127-n`. |
| `WIRE_XDP_FLAG` | `--xdp-skb-mode` | Generic XDP. Empty asks for native. |
| `WIRE_LISTEN` | `127.0.0.1:19015` | The plane's address, on the namespace's own loopback: the host cannot reach it. Anything but loopback needs `AUTH_ENABLED=true`. |

**What the program does to a packet.** It judges an IPv6 frame whose Hop-by-Hop header carries a Monad (option 0x3E, 20 bytes) and passes everything else unseen. Each judged packet is one 64-byte `AUDIT_LOG` record, allow or block, and a block is a drop. It blocks a service pair marked 2 in `SERVICE_POLICIES` and, with every map empty, a Monad whose classification (`scratch[0] & 3`) is sensitive or sovereign PII (2 or 3) without the ENCRYPT flag. That second rule is why it is not attached where other Monad traffic runs: the UPC's trigger frames keep a trace id in that byte. Nothing in the tree writes `SERVICE_POLICIES`; the plane's own policy API keeps its policies in memory and does not reach the kernel map (ADR-127, "Not done here"). In the lab a block is written by hand with `bpftool`, as root.

**Seeing a verdict.** `steel-echo monad-send --iface steel127-h` writes frames the program judges (service ids 1 and 2 unless `--src-svc`, `--dst-svc` say otherwise). Then, from the host:

```
sudo ip netns exec lab127 curl -s http://127.0.0.1:19015/metrics
sudo ip netns exec lab127 curl -s http://127.0.0.1:19015/api/v1/compliance/score
sudo ip netns exec lab127 curl -s http://127.0.0.1:19015/api/v1/compliance/audit
```

`compliance_audit_ring_up 1` says the ring is being read (0: the pin could not be opened at start; restart the plane after the kernel half). `compliance_total_packets` is every judged packet, `compliance_violations_total` the blocked ones since the plane started (it holds the newest 10,000 of them), `compliance_audit_entries_total` the audit entries written since then, `compliance_score_pct` the share allowed, and `compliance_no_data 1` means no packet yet, whatever the score says. The program's own counters are in the pinned `STATS` map (keys 0 to 6: packets seen, allowed, blocked, policy, PII or zone, encryption, audit records): `sudo bpftool map dump pinned /sys/fs/bpf/unheaded/compliance-ebpf/STATS`.

**Stopping.** `sudo systemctl stop unheaded-wire-compliance-xdp` stops the plane, detaches the program and removes the pins; `sudo systemctl stop unheaded-lab-netns@127` removes the namespace. Neither unit is enabled at boot.

A real interface needs Stevie's word, a writer for `SERVICE_POLICIES`, and an answer to the classification rule above.
