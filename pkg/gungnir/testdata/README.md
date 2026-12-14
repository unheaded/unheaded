# Golden ML-DSA-65 artefacts

Made on 2026-12-14 by develop `78c8948a3`, when `pkg/gungnir` still signed
with cloudflare/circl, for S-CNSA-NOW Step 79 (ADR-159): what was signed
before the move to Go's `crypto/mldsa` must keep verifying.

| File | What |
|---|---|
| `payload.txt` | the signed payload |
| `mldsa65-seal.json` | a `GungnirSeal` over it (context `unheaded/gungnir/seal/v2`), expiring 2126 |
| `mldsa65-evidence-seal.json` | an `EvidenceSeal` over it, purpose `golden` |
| `mldsa65-evidence-detached.sig` | the detached evidence signature, purpose `golden` |
| `mldsa65-public.pub` | the public key, 1952 bytes |

The key's seed is the byte 0x42 thirty-two times: a test fixture, never a
key anything trusts. Do not regenerate these with newer code: their point is
that older code made them.
