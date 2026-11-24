<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# Should the signed data cover the PQC value? Attack, layout, recommendation

**Status:** for Stevie's ruling (asked 2026-11-24, "review first"). Nothing here is applied. Read on develop with the 44-octet pseudo-header; texts: `ietf-submission/draft-bellis-unheaded-pqc-authentication-01.md`.

## Correction

`DRAFT-CONFLICTS-2026-11-24.md` says the PQC value names the algorithm. It does not, in the draft or in the code. The value carries references; the algorithm is the `algo_id` field of the signature and key map entries those references point to (§6.1, §6.2).

## A fourth difference: the 12 octets themselves

| Field | Draft §5 | Code (`pkg/monad/pqc_value.go`) |
|---|---|---|
| SigRef | 24 bits | 32 bits |
| KeyRef | 24 bits | 16 bits |
| HashPfx | 16 bits | 32 bits |
| SeqNum | 32 bits | 16 bits |

Both add up to 12 octets. The pseudo-header's SeqNum is the draft's 32 bits, so a caller would widen the code's 16.

## Can the whole value be signed?

No. HashPfx is the start of SHA-256 of the signature, so it is not known until the signature exists. The previous code avoided this by signing a zeroed HashPfx; the draft does not say to.

What can be signed: SigRef, KeyRef, SeqNum (the last is already in the 44 octets) and `algo_id`.

## The attack it would prevent

An attacker who can write the maps can make a signature and key be checked under another algorithm's identifier. The control plane is the only writer (§18.1 (c)), and an attacker with that access can substitute whole entries anyway, so binding `algo_id` is defence in depth, not a barrier. It costs nothing on the wire: `algo_id` is known to signer and verifier.

A real gap is nearby: §6.2 marks the key entry's `algo_id` "Must match sig entry algo_id". `services/shield/pqc_verify.go` checks that the signature's algorithm is allowed, then verifies with the key, and never compares the two. No running program calls it.

## A larger gap in the same section

The draft's signature is verified once per flow (§8.1), and later packets use the cached result. SeqNum of those packets is therefore not covered by any signature, although §5 says a replayed packet "will fail verification". Replay protection is the `last_seen_seq` check alone, and an attacker on the path can set any higher number. The -02 text must say so or bind each packet another way.

## Recommendation

1. Leave the 44 octets alone and bind `algo_id` (and a version label) through the context string that ML-DSA (FIPS 204) and SLH-DSA (FIPS 205) already take. Two algorithms then never sign the same input. Whether FN-DSA's final standard takes one was not checked.
2. Do not sign SigRef, KeyRef or HashPfx: the first two are local map indices, the third cannot be.
3. Fix the missing key and signature `algo_id` comparison when the verifier gets a caller, or now.
4. Settle the value's layout. The draft's 24/24/16/32 is recommended, because its 32-bit SeqNum is the one the pseudo-header signs.
5. Correct the replay sentence in `-02`.

## Not checked

The other draft's use of the maps, the Wotan state keys, KEM sections, and any third-party implementation. The FIPS 206 text was not read.

## Correction, 2026-11-24 (after the ruling)

The text above was read from `draft-bellis-unheaded-pqc-authentication-01.md`. That file says at its top that it is stale and that the `.xml` beside it is authoritative. I missed it, and Stevie ruled "as the review says" (third list, 5) on two points that the `.xml` does not bear out:

| Point | What I wrote | The `.xml` |
|---|---|---|
| Layout of the value | the draft has 24/24/16/32 bits in 12 octets | one field on the wire: a 32-bit SigRef in Monad 0x0E-0x11. KeyRef (32 bits), HashPfx (16) and SeqNum (32) are fields of the Sophia signature entry, in no packet. The Monad has four scratch octets, so twelve do not fit |
| Replay sentence | `-02` must correct it | already corrected on 2026-11-18: the signature authenticates a flow, SeqNum numbers signatures, and there is no per-packet replay protection |

What holds against the `.xml`: the 44 octets (its text says 52, its fields add up to 44), `algo_id` through the context string, and the comparison of the two `algo_id`s. Those are built: `pkg/crypto/pqc/packet.go`, `services/shield/pqc_verify.go`.

Not built, for a new ruling: the code's `PQCValue` (Go `pkg/monad/pqc_value.go`, Rust `ebpf/pqc-common`) has no counterpart in the draft, and the verifier's sliding replay window treats SeqNum as a packet number, where the draft passes any value that is not below the flow's last.

Found while building: the verifier passed step 5 when no verify function was set. It now verifies for real in that case.
