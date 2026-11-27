<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# The approver's key on a YubiKey: design

**Status:** ruled and built 2026-11-24 (third list, 10a to 10f), off, on this branch only, migration 062 applied nowhere. The executor stays off until the independent review. No security key was plugged in: everything about the device itself is from documents; the tests use a software key and OpenSSH's own verifier.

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
4. The daemon verifies with `golang.org/x/crypto/ssh`, which is already in `go.mod`. It pins the public keys, read from a root-owned file as the ML-DSA key is, and checks the application string, the namespace, the presence flag and the PIN flag.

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

## Rulings

| | Stevie, 2026-11-24 |
|---|---|
| 10a | two signatures |
| 10b | PIN and touch |
| 10c | west's console only |
| 10d | "Older, or Security Key": the model and firmware are still unknown. 2026-11-25: build for FIDO2, as built; each key is checked on the device at enrolment, last in the queue |
| 10e | two keys, either one enough |
| 10f | build, then review |

## As built

- `pkg/zhenapproval/device.go`: the SSHSIG blob, one of the pinned keys, namespace `zhen-approval-v1`, touch (x/crypto) and PIN (ours). `Approver.Verify` needs both signatures; the executor has no other way.
- `ed25519-sk` and `ecdsa-sk` both work, one to four keys in `/etc/unheaded/zhen/approver-devices.pub` (root's). A key made for another application is refused, so a login key cannot approve.
- `cmd/zhen-claude/confirm_device.go`: runs `/usr/bin/ssh-keygen` without an agent or askpass, checks the result as the daemon will, and refuses before anything is signed unless logind says this session is local and on a seat.
- **What "console only" is worth.** The check in the command keeps a person from approving over SSH by habit; other code run as the same account can skip it. The device's node is opened by udev (`70-uaccess.rules` on west) to the account active at the seat. With nobody logged in there, no session but root's can open it. While you are, any process of your account can ask for a touch, and root always can.
- **PIN and an older key.** A key that speaks U2F only (YubiKey 4, NEO, the first Security Key) has no FIDO2 PIN. It cannot make a signature this accepts. If yours is one, the choice is another key or ruling 10b again.

## Enrolling, with Stevie (nothing here is done)

1. Plug in each key. `ssh-keygen -t ecdsa-sk -O verify-required -O application=ssh:zhen-approval -f ~/.ssh/zhen-approver-1` (`-t ed25519-sk` where the key can), again for the second.
2. As root: both `.pub` lines into `/etc/unheaded/zhen/approver-devices.pub`, 0644 root, beside `approver.pub`.
3. `ZHEN_APPROVER_DEVICE_KEY` names the handle of the key that is plugged in.
4. One approval of a throwaway row in a test Well, before the live one.

## Amendment, 2026-11-27

Stevie, after the keys were read (YubiKey 5, firmware 5.2.7: FIDO2, PIN supported; YubiKey 4, 4.3.5: U2F only, no PIN): the per-action device signature of 10a is a setting, "on top but configurable. We have no production or sensitive data it would hinder development to need a physical key but certain environments may demand that". It is off by default in this lab and on where an environment requires it; the key list, the number required and each key's PIN rule are settings, documented, so lost keys can be revoked and new ones enrolled. Starting Zhen needs two or more keys instead (ADR-156 on develop). The code on this branch still requires the device signature; the setting is to build.
