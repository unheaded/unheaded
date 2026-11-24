<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# The approver's key on a YubiKey: design

**Status:** for Stevie's ruling (answer 19b, 2026-11-24: "a hardware key, YubiKey"). Nothing is built. The executor stays off. No YubiKey was plugged in: everything about the device itself is from documents, and the tests below used a software key.

## The problem

Known limit 1 of the review brief: any process of the account `govan` on west can become root without a password, Claude Code sessions included. A key that account or root can read without a person can be used without one.

## What I told you, and why it is not enough

I proposed that the YubiKey unlocks the ML-DSA-65 key, with a touch per approval. The FIDO2 `hmac-secret` extension can do that: the device returns a secret on touch, the secret decrypts the seed.

Once it is decrypted, the seed is in the host's memory. Root can read it there during one honest approval and sign any number of rows afterwards, with no touch. **The touch would protect the first approval only.** A passphrase has the same limit.

## Proposal: two signatures per approval

| | ML-DSA-65 (built) | Security key (new) |
|---|---|---|
| Key | the seed file, as now | made on the YubiKey; the private part cannot be exported |
| Proves | nothing in transit or in the Well was changed, also against a quantum computer | someone touched the device (and gave its PIN) for **this** row |
| Root on west can | copy the seed | ask for a touch, not make one |

The daemon runs a call only when both verify over the same bytes (`Approval.message()`). Root on west then needs one touch per call.

How:

1. `ssh-keygen -t ed25519-sk -O verify-required -O application=ssh:zhen-approval` makes the key, once, with you there. OpenSSH 10.0 and `libfido2-1` are already installed on west. **No new package and no new Go module.**
2. `confirm approve -for-daemon` shows the call, takes the typed code, signs with ML-DSA as today, then runs `ssh-keygen -Y sign -n zhen-approval-v1`: PIN, touch.
3. Migration 062 (059 until the branch took develop; on the branch, not applied) gains a column for the second signature. Neither is optional once the executor is on.
4. The daemon verifies with `golang.org/x/crypto/ssh`, which is already in `go.mod`. It pins one public key, read from a root-owned file as the ML-DSA key is, and checks the application string, the namespace, the presence flag and the PIN flag.

Tested here against the pinned `x/crypto` (a software `sk` key, 2026-11-24): a signature without the presence flag is refused; a flag changed after signing is refused; a signature **with presence and without PIN is accepted**. So the PIN check must be ours, with its own test.

## What it does not fix

1. **The device has no screen.** Root on west can show you one call and have the device sign another. You then see one touch request and one wrong call. The typed code does not help: the same host draws it. Approving from a second host would; east has the same weakness unless its account differs.
2. One touch is one signature, so a stolen touch is one wrong write inside the daemon's own root.
3. Ed25519 on the device is not post-quantum. The ML-DSA half is, and both are required, so neither half alone is the weak point for a stranger; for root on west, who can copy the seed, the touch is all there is.
4. Lose the device and nothing can be approved until you enrol the other one. Enrol two.

## Alternatives

| | Verdict |
|---|---|
| `hmac-secret` unlocks the seed (what I proposed) | touch protects only the first use |
| Passphrase on the seed | the same, without the device |
| ML-DSA on the device itself | Not in a released YubiKey that I could find. Yubico announces it for a next-generation key, in beta with developers since 2026-11-03 ([Yubico](https://www.yubico.com/pqc-beta-program)); firmware 5.8 leaves PIV as it was ([manual](https://docs.yubico.com/hardware/yubikey/yk-tech-manual/yk5-firmware-5.8.html)). Read from search results, not from the pages in full. When it ships, it can replace both halves |
| PIV (`ykman`, `pcscd`, PKCS#11) | needs a new package and a daemon on west, for the same classical signature |

## Not checked

- Your model and firmware. `ed25519-sk` needs a YubiKey 5 of firmware 5.2.3 or later ([Yubico](https://support.yubico.com/hc/en-us/articles/360016649319-YubiKey-5-2-3-Enhancements-to-FIDO-2-Support)); an older key can use `ecdsa-sk`.
- That `govan` can open the device: the `hidraw` nodes of other devices are root's today. systemd's rules normally give a FIDO device to the person logged in at the console; over SSH that may not hold, and the approval then has to be typed on west itself. That would be a gain.
- `-O verify-required` with `ssh-keygen -Y sign` on a real device.

## Questions

1. Two signatures, as above? (Recommended.)
2. PIN and touch, or touch only? (Recommended: both.)
3. Which model is it, and do you have a second to enrol?
4. May the touch be asked for over SSH, or only at west's console? (Recommended: console.)

The independent review (19a) should come after this is built: it changes claim 1.
