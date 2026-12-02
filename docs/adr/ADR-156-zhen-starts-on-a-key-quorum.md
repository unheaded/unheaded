<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-156: Zhen starts only on a quorum of hardware keys, for a while

**Status:** Proposed; S1, S2 and S3 ruled 2026-11-27 (below). No plan, no branch, no code.
**Date:** 2026-11-27
**Related:** ADR-155 (the same grant pattern, for tracing), ADR-147 (Zhen is a module), ADR-106 (Zhen and Claude share one gate), `docs/security/ZHEN-APPROVER-KEY-DESIGN-2026-11-24.md` on `feat/zhen-executor` (the per-action device signature, rulings 10a-10f), ADR-139 Addendum 4 (every control behind RBAC).

## The ask (Stevie, 2026-11-27)

> "Require n2+ keys plugged into a kingdom to start zhenai. Can we hash the two and post it to Wotan or something along those lines?"

## Why not a hash of the keys

A key's public half is not secret: anyone can hash two of them and post the result. And a key that is merely plugged in proves nothing: left in the port it keeps the gate open with nobody there, and root can fake a USB device appearing. What proves that the keys and a person are there is a **fresh signature from each key over a challenge**.

## Proposal

1. `zhen start` (a person at a host of the Kingdom, any host) draws a random challenge, stamps it with the time and the host, and asks each plugged-in enrolled key to sign it (`ssh-keygen -Y sign`, namespace `zhen-start-v1`): the YubiKey 5 with PIN and touch, the YubiKey 4 with touch.
2. It posts one message to a signed Wotan topic, `config.zhen.start`: the challenge, the signatures, `until`.
3. Zhen's services start only after checking it: at least `min_keys` signatures, from **different** enrolled keys, each over that challenge; a key's PIN flag where its entry asks for one; `until` in the future and within `max_start`; a challenge not used before.
4. At `until`, or when a revoke for any of the signing keys is posted, Zhen **stops cleanly** (S3): it takes no new work, keeps its data, and needs the keys again to start.
5. Every start, stop, refusal and revoke is an `audit.*` event.

| Setting (`/etc/unheaded/zhen/start.yaml`, documented in the wiki) | Default |
|---|---|
| `min_keys` | 2 |
| `keys[]`: the enrolled public keys, each with `pin: true/false` | none; enrolment with Stevie |
| `max_start` | 4 h (Stevie 2026-12-02; configurable) |
| `require: true/false` | true; false runs Zhen with no start grant, for a lab that has no keys |
| `per_action_device_signature` (the executor, rulings 10a-10f) | **false** in this lab (S1); true where an environment demands it |

**Revoking and re-enrolling** (Stevie: configurable, in case keys are lost and everything has to be revoked and re-signed): a key is removed from `keys[]` and a revoke posted; Zhen stops if a running grant leaned on it; new keys are enrolled with `ssh-keygen -t ecdsa-sk` or `ed25519-sk`; a new start is signed. The ML-DSA config key that signs `config.*` is separate and stays.

## Stevie's answers, 2026-11-27

| # | Ruled |
|---|---|
| S1 | The start quorum comes on top of the per-action device signature, "but configurable. We have no production or sensitive data it would hinder development to need a physical key but certain environments may demand that": per-action device signature off by default in this lab, on where required |
| S2 | "Require n2+ keys": `min_keys` 2, configurable |
| S3 | When a grant runs out or a key is revoked, Zhen stops cleanly |

## Known limits

1. Root on the host where the keys are plugged in can show one challenge and have the keys sign another (no screen on the device, as in the approver design). Signing on a second host closes that.
2. The YubiKey 4 has no PIN: a stolen YubiKey 4 plus the YubiKey 5 with its PIN starts Zhen.
3. Nothing here is a reason to skip the executor's independent review.

## Not established

1. That `ssh-keygen -Y sign` drives a U2F-only key (the YubiKey 4) for `ecdsa-sk`: OpenSSH documents U2F support, untried here.
2. `max_start`.

## Stevie's answer, 2026-12-02

`max_start`: "Configurable via file. Default to 4 hours." The setting is `max_start` in `/etc/unheaded/zhen/start.yaml`, default 4 h; a start that asks for longer is refused, not shortened. "Not established" 1 (the YubiKey 4 over U2F) is still to try, with Stevie present at enrolment.
