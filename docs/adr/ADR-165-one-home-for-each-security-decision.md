<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-165: One home for each security decision and each shared fact, and a gate that keeps it there

**Status:** Proposed (pitch, parked under ADR-112). H1 and H6 are ruled (see Rulings), built and live; nothing else is built, and no plan is written.
**Date:** 2026-12-16
**Grounded on:** `develop` at `db6e3f3f2`; plain reads of the live pages and the attached eBPF programs on west and east, 2026-12-16. The three audits were taken at `a3ab99ea`.
**Related:**
- ADR-128 to ADR-134 (the fold of each unreached service plane, all parked)
- ADR-103, ADR-114 (service auth and logins), ADR-125 (hop checks)
- ADR-076 (one source for the topology map), ADR-090 and ADR-095 (source sweep and review)
- ADR-147 (every service earns its place), ADR-012 (verifier budget)

## The pitch (Stevie, 2026-12-16)

> draft ADR utilizing the following audtis and ideas

Three read-only audits of the same day came with it: the web layer, duplicated code across the whole repository, and the attack surface that duplication makes. They overlap, and they say one thing: **when a decision is copied, an attacker gets the weakest copy, and a reader gets whichever copy they open first.**

## Context

### The repository is not full of copies

Verbatim duplication is low: 0.6% of 8-line windows in Go, 1.1% in Rust, 1.8% in shell (the audit's count, not repeated here). So this is no sweep. It is a short list of facts and decisions that have more than one home, plus one skeleton that was never written.

### What was checked again for this ADR

| Finding | Today | Exposure |
|---|---|---|
| Six of the ten programs that copy the Monad parser act on the header without verifying its checksum: anomaly, canary, compliance, failover, nfv, version. Firewall, hop, maglev and qos verify | Confirmed. The ten parser copies are the same once comments are removed | **None now.** The only XDP program attached on west is the trace collector's; east has none. It breaks our own draft: "Each hop MUST verify the checksum before processing" (`draft-bellis-unheaded-protocol-foundation-01`) |
| Security headers: `pkg/httputil` has them, and three services have a local copy that overrides it | Confirmed live. Kanban's CSP lacks `frame-ancestors` and `form-action`; kanban sends HSTS with `includeSubDomains`; the dashboard's referrer policy is weaker than the shared one | Low. `X-Frame-Options: DENY` still stops framing, and `script-src 'self'` stops injected script |
| Two dashboard handlers read a request body with no size limit (`handleServicesPost` and the PUT beside it, `server.go:1179`, `:1262`) | Confirmed | Low. The route needs a write role |
| Login throttles count a full IPv6 address; the same binary has `sourceUnit`, which counts a /64, and uses it in one place | Confirmed | **Latent.** West's login pages listen on IPv4 only. An adopter on IPv6 has it for real |
| `/viz/` and `/dashboard/` serve a second, older UI tree | Confirmed live, without a login: 200, with directory listings, `CODE_PREVIEW.md` among them. `upc-console.html` there needs inline script and a CDN, and the CSP forbids both | Low. The danger is the tempting repair: loosening the CSP for the whole origin |
| Eleven functions write a file by rename. Five do not `fsync` first: baseline, compliance evidence (two), the compliance executor, the code index | Confirmed (the audit named four) | Low to medium. After a power cut, an integrity baseline or an evidence file can be empty |
| Root `services.yaml` (666 lines) gives other ports than `pkg/ports` | Confirmed: timeguru 18006 there, 19000 in the code. Only a retired-identities test reads the file | Misleads a person, at the worst moment |
| 36 of 68 commands handle signals themselves; `pkg/lifecycle` was written for that and nothing imports it. `envOr` has 11 definitions | Confirmed | None; drift |
| The instruction table of the MBC ISA stands in twelve Go files beside the Rust one | Confirmed | None; drift |

### Where the audits were wrong or have aged

Recorded so that nobody acts on them:

- **"Archive the seven unreached services."** Nothing builds them, that is right. But ADR-128 to ADR-134 already propose what becomes of each, and each waits to be read. This ADR does not decide it a second time.
- **`config/crypto-policy.yaml` is kept twice on purpose**, and a test in `pkg/cryptopolicy` fails when the two differ. That is the pattern to copy, not a finding.
- **The log viewer's missing page limit and its old buffer are gone** (ADR-164, live the same day). The verdicts page has a bound and a formula-safe CSV (ADR-163).
- **The negative page offset in `services/compliance`** is real, but no running unit serves that handler today.

## Proposed decision

### The rule

1. **A security decision has one implementation.** Who the client is, how much is read, what a header says, whether a packet was verified, how a secret is compared, how a file is replaced: one function each, in `pkg/` or the shared eBPF crate. A caller may choose between named policies. It may not write its own.
2. **A fact has one home.** A second copy is generated from the first, or a test holds the two together. A copy with neither is a bug.
3. **Small helpers stay where they are until two copies differ.** A repeated four-line function is cheaper than a dependency. Copies that differ are the bug.
4. **Every consolidation lands with its gate**: shrink-only, with a baseline, in the shape of `check-http-auth.sh`, and with its case in `check-gates-can-fail.sh`. Without it the copies come back.

### Layer 1: the request chain

One constructor in `pkg/httputil` returns the server with a fixed chain: recover a panic, request id, access log, metrics, headers, body limit, authentication. A service passes options and cannot leave a step out without saying so.

- **Headers:** the three local copies go. Each UI passes its CSP to the shared function; a test asks each UI for `frame-ancestors`, `base-uri` and `form-action`.
- **Bodies:** one decoder replaces `DecodeJSONBody` and `ReadJSON`: a limit, a parsed media type (today `application/json; charset=utf-8` is refused), no unknown fields, nothing behind the value, then the type's own `Validate`.
- **Errors:** one JSON shape. The client gets a code and the request id; the log gets the cause. Today 339 calls answer in plain text.
- **Client address:** one function, with a list of trusted proxies, that answers with the unit a limit counts in: an IPv4 address or an IPv6 /64. Every throttle and lockout uses it, and one limiter type has a hard bound on its entries.
- **Files:** no directory listings.
- **Constant-time compare:** `crypto/subtle`, in place of two hand-written ones in Wotan.

### Layer 2: the packet

The shared crate hands out a Monad only together with what was verified. A program states its policy (checksum, HMAC, or an explicit "unverified"), and one that changes a header cannot sign again what it never checked. The verifier ratchet (`check-ebpf-insns.sh`) shows the cost. One table of packets and expected verdicts covers all ten programs, and one fuzz target covers the parser.

**This comes before any of the six is attached.** That, not urgency, sets its place in the order.

### Layer 3: the service skeleton

One `Run` that does what each `main` repeats: command line, typed configuration checked before the first listener, logger, signals, metrics, shutdown in order. `pkg/lifecycle` becomes that or goes. Services move to it when they are next touched, not in one sweep.

### Layer 4: shared facts

- **MBC ISA:** one Go package, held to the Rust table by a test, as the error codes are.
- **`services.yaml` at the root:** deleted. If discovery ever needs a static list, it is derived from `pkg/ports`.
- **One atomic file write:** random name in the same directory, mode, `fsync`, rename, `fsync` of the directory. A reader of a baseline or of evidence treats an empty file as tampering, not as "nothing found".
- **A service's port, account and probes** stand in many files (compose, units, containers, scrape jobs). First a test that they agree with `pkg/ports` and `pkg/uids`; a generator only if the test proves tiresome.

### Left out

No large rename or modernisation pass, no front-end framework, no new third-party code. Accessibility, request cost on the page and a route list per binary are good ideas of their own and are not part of this.

## Open questions

| # | Question | Options | Recommendation |
|---|---|---|---|
| H1 | `/viz/` and `/dashboard/` on the dashboard | (A) stop serving them; (B) bring the tree to the main UI's rules | **A.** The CSP already breaks its scripts. The `dashboard/` directory stays: `upc-tty-bridge` serves the console from it |
| H2 | A packet with the CUSTOM flag, whose checksum field may carry other data, so every verifier skips the check | (A) refuse it unless the program requires the HMAC; (B) as today | **A.** Otherwise one flag, set by the sender, turns verification off. The draft needs a sentence either way |
| H3 | The seven unreached services | (A) leave them to ADR-128 to ADR-134, and let the new gate refuse to wire one in outside the chain; (B) archive now | **A.** But those seven ADRs need your reading; until then the code ages |
| H4 | One logging API. `zerolog` is in 85 files, our own `pkg/logger` in 54, the standard library's in 20 (all Zhen) | (A) `zerolog`; (B) the standard library; (C) leave it | **A.** It is the house rule and carries the hook to Wotan. `pkg/logger` retires file by file |
| H5 | An IPv6 /64 as one client in lockouts | (A) yes; (B) keep the full address | **A.** One host usually holds a /64. The price: people behind one /64 share a budget |
| H6 | Four small fixes ahead of any plan: the two body limits, kanban's CSP, directory listings, `fsync` in the baseline and evidence writers | (A) now, each a commit with its test; (B) with the rest | **A,** if you call it an exception under ADR-112 point 4. None of them is urgent |

## Rulings (Stevie, 2026-12-16)

- **H1: A.** The dashboard stops serving `/viz/` and `/dashboard/`. The `dashboard/` directory stays in the repository.
- **H6: A.** The four small fixes go ahead as commits of their own, each with its test: an exception under ADR-112 point 4.

Both are merged (`f1a083174`) and live on west and east since 2026-12-16 23:48Z: `/viz/` and `/dashboard/` answer 404, a service config over 256 KB answers 413, no directory is listed, kanban's policy has `frame-ancestors` and `form-action`, and `unheaded-baseline` syncs its report (the same checks and results before and after on west).

H2 to H5 are open.

## Order, if it is accepted (a sketch, not a plan)

1. H6's fixes, and H1.
2. Layer 1, with the dashboard and kanban as the first two services.
3. Layer 2.
4. Layer 4's small items: the atomic write, the ISA table, the stale registry.
5. Layer 3, service by service.

## Security

- **Gain:** the weakest copy disappears, and a gate says so when a new one is written.
- **Risk:** one function for everyone is one mistake for everyone. So each shared function needs negative tests and a fuzz target where it reads foreign bytes, and each service moves alone, with its own verification.
- **Risk:** a stricter decoder refuses what is accepted today. Unknown fields are counted and logged for a while before they are refused.
- No new privilege, port, account or dependency.

## Consequences

- Fewer places to read, and a review that asks "which policy?" instead of "is this copy right?".
- Every service's start-up and request path changes once. The work is wide and dull, and it needs the whole suite at each step.
- If it is rejected, the four fixes of H6 still stand on their own.

## Depends on, unblocks

Depends on nothing open. It should come before any of the six unverified eBPF programs is attached, and before any of ADR-128 to ADR-134 is built: each fold would otherwise bring its own copy along.
