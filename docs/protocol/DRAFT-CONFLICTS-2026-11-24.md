<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# Three draft conflicts: facts and a recommendation each

**Status:** for Stevie's ruling (asked 2026-11-24). Nothing is changed and nothing is uploaded: the wire format is frozen at 0x01 and the `-01` texts stand. Read on develop at `7ab14575`. Earlier rows: `SPEC-VS-CODE-AUDIT.md`, "Update 2026-11-21", rows 9 and 10; findings FND-047 and FND-048.

Only first-party code speaks the format today. No deployment outside this repository depends on either side.

## 1. hop_count: which way it counts (FND-047)

| | Draft `-01` (§5.3) | Code |
|---|---|---|
| At ingress | the hop limit, default 64 | 0 (`ebpf/monad-common/src/lib.rs:668`) |
| Each hop | minus 1 | plus 1, saturating at 255 (`lib.rs:793`) |
| At the limit | MUST drop by default, and MUST emit EVENT_ANOMALY | emits the anomaly and **passes** the packet (`ebpf/hop-ebpf/src/main.rs:342-347`); the limit is off unless `max_hops` is set |

The audit row names the direction. The last line is a second difference, whichever way it counts.

- **Counting down** stops a loop at every hop that follows the rule, with no configuration: zero is zero everywhere. The sender chooses the budget, and a hop cannot tell how far the packet came without knowing the starting value.
- **Counting up** says how far the packet came, which tracing, the per-service `max_hop_count` rules (`pkg/hoprules`) and the anomaly scorer (`hop_count > 20`) use. A loop stops only at a hop that has a limit set.

**Recommendation: the code's direction stands and the text changes in `-02`.** Counting up is what the readers use, and turning it round changes the meaning of an octet on a frozen format for every one of them. The text should then say the limit is checked as `hop_count >= limit` and state 255 as the saturation value. Rule separately on the last row: make drop the default at the limit in the code (a behaviour change in the data plane, off today because `max_hops` is off), or soften the text's MUST.

## 2. The checksum: 18 octets or 20 (FND-048)

| | Draft `-01` (§5.3, §5.5) | Code |
|---|---|---|
| Covered | 0x00-0x13 with 0x12-0x13 set to zero (20 octets) | 0x00-0x11 (18 octets): `MONAD_CRC_DATA_LEN`, and 18 in both Go implementations |
| 18 zero octets | F6B8 | 45AB |
| octets 00, 01, ... 11 | 1D37 | 9EB8 |

Same polynomial (0x1021), initial value (0xFFFF) and no reflection; the implementation used here gives the standard check value 29B1 for "123456789".

**Neither detects more errors than the other.** Two constant zero octets at the end map the 65,536 possible CRC values one to one onto 65,536 values (computed: all distinct), so any corruption of octets 0x00-0x11 that one misses, the other misses. 20 costs two more table steps per check, on every hop.

**Recommendation: the code's 18 stands and the text changes in `-02`,** with the two vectors above in an appendix, checked by a Rust test and a Go test. Moving the code changes every checksum on the wire on one day for no gain. The audit has asked for 18 since March, and the working copy `-06` already says it.

## 3. The PQC signed pseudo-header (pqc-01 §"Signed Pseudo-Header")

This is larger than the byte count. The text says 52 octets, its fields add up to 44, and the code (`pkg/monad/pseudo_header.go`) signs 52 octets that are **different fields**.

| Octets | Draft fields | Code fields |
|---|---|---|
| source and destination address | 16 + 16 | 16 + 16 |
| flow label and zero bits | 4 | not signed |
| source and destination port | 2 + 2 | not signed |
| SeqNum | 4 | only inside the PQC value |
| Monad 0x00-0x07 | excluded, and the text says why | 8 |
| PQC value | not signed | 12 |
| **Total** | **44** | **52** |

The code's Monad octets are version, services, **hop_count (0x03)**, QoS, flow action, circuit state and **flags (0x07)**. hop_count changes at every hop, so a signature made at ingress no longer verifies after the first hop. The draft excludes it for that reason. The code also leaves out the ports and the flow label, so it does not bind a signature to a flow, which the draft's replay text relies on.

Today `BuildPseudoHeader` has no caller outside its tests, and no command or eBPF program signs or verifies with it. Nothing breaks on the wire whichever way this goes.

**Recommendation: the draft's fields stand, at 44 octets; the number in the text is corrected in `-02`, and the code is rewritten to match** with a shared test vector before anything calls it. Worth settling at the same time: whether the signed data should also cover the PQC value (which names the algorithm), so a signature cannot be presented under another algorithm's identifier. The draft's 44 octets do not, and that is a security question for the PQC seat before `-02`, not an editorial one.

## Also open in the same text

Audit row 11: pqc-01 §13.1 and §18.6 ask for a CRC check on PQC packets, which carry no CRC (CUSTOM reuses those octets). The code and foundation-01 agree; it is text only.

## What was not checked

The PQC value's own layout and its SeqNum handling, the `-01` `.md` copies, and the other four drafts.

## Check against the `.xml`, 2026-11-24 (after the rulings)

The `-01` `.md` files are stale; the `.xml` files are authoritative. Read again there: hop_count (§ lines 314 and 365-372), the checksum (325, 437-440, 497-547) and the pseudo-header's fields and its "52 bytes" are as described above, so the three rulings stand. Section 3's line about the PQC value naming the algorithm is wrong in both; see `PQC-SIGNED-DATA-REVIEW-2026-11-24.md`.
