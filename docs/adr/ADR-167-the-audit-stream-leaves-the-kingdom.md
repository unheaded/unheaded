<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-167: The audit stream leaves the Kingdom, live, to places its agents cannot touch

**Status:** Proposed. The four questions that shape it were answered by Stevie on 2026-12-25 (below). 2026-12-26: both programs are built, tested and merged into develop (`c1eb68569`, S-AUDIT-STREAM, `wiki/Audit-Stream.md`) and installed nowhere: the two receivers are set up by Stevie's hand alone, so nothing leaves the house yet. Missing: both receivers, west's sender, the tap for what is typed to Zhen; the plan settles points 1 and 6 of "Not established" and carries two questions more (Q5, Q6).
**Date:** 2026-12-25
**Related:** ADR-166 (its METR note names the gap), ADR-123 (log columns, the log store), ADR-116 (absence is a signal), ADR-153 (east's tripwire), ADR-019 and ADR-106 (Zhen's gate), ADR-150 (east and west as a pair), S-MONITOR-MONITORS Phase 8 (the daily signed report, another road out).

## The ask (Stevie, 2026-12-25)

While the hash chain of `audit_events` was being mended:

> "Tamper-evident audit log - this needs to be Apache flume adjacent type export to an out of bounds log sink that zhenai/unheaded can't touch - that's the only way to truly preserve these is a live stream out of the kingdom to some dump"

## Why a chain here is not enough

On west any process of the operator's account becomes root without a password, and agents run under that account: Claude Code sessions, the overnight worker. Root can rewrite the table, the anchor and the program that verifies them together. A chain on the same host finds an accident or a clumsy change, not that.

What has already left cannot be changed from here. That is the whole of the claim. Three things it does not claim:

1. **What was never sent is not preserved.** Root can stop the stream. So its silence is an event, judged on the other side.
2. **What is sent may be false.** Root can feed invented lines from the moment it is root. What was sent before that moment stands, and it holds the step by which root was taken.
3. **The receiver sees what it is given.** A source that nobody records (today: which commands run) is not preserved by streaming.

## Decided (Stevie, 2026-12-25)

| # | Question | Answer |
|---|---|---|
| D1 | Where the dump lives | forked: "full to local cheapo pc we add to the lab and also send small subset to orion(zhenai access, inputs, etc)" |
| D2 | What is streamed | everything that shows who did what: Zhen's and Claude's tool actions and approvals, logins, `sudo`, service login decisions, and every command run as root or by the operator's account. Secrets are blanked first |
| D3 | Sealed or readable | readable at the dump |
| D4 | On silence | the dump mails at once when the stream stops without a goodbye, when the numbering has a gap, or when the chain breaks. Every normal shutdown sends a signed goodbye |

## The shape

Flume's idea without Flume (it is Java, and no JVM runs here): source, durable channel, sink.

```
audit_events, zhen_actions, auth trails ─┐
sudo, logins, auditd ────────────────────┼─ tap ─ redact ─ number + chain ─ disk buffer ─┬─ full ──── the box (LAN)
Claude Code tool actions ────────────────┘                                              └─ subset ── orion
```

| Part | What it must do |
|---|---|
| Tap | an event is sent only once it is recorded, and none is missed: the Well's rows by their sequence, the journal by its cursor |
| Number and chain | each stream has its own numbers with no gap, and each line carries the hash of the one before it. The subset has a chain of its own, so orion can judge it without the rest |
| Disk buffer | a cut of hours loses nothing: the lines wait on disk, bounded, and are sent in order. A full buffer drops the newest, counts what it dropped and says so in the stream |
| Wire | TLS 1.3 with a post-quantum key exchange, the receiver known by a pinned key, the sender by a key of its own. The receiver acknowledges what it has on disk, not what it has read |
| Receiver | one small static program with one verb: append. No read, list, change or delete over the network. Files by day, closed files made immutable. It runs the verifier over what it receives |
| Goodbye | a signed last line at a normal shutdown. The next start continues the numbers |
| Silence | judged by the receiver's own clock and mailed by its own road (D4), so that neither mailer of the Kingdom is needed |

### The two receivers

| | The box | Orion |
|---|---|---|
| Gets | everything of D2 | Zhen: who asked, what was asked, which tool, which approval, by whom; and the full stream's newest number and hash once a minute |
| Because | it is near, cheap and holds the detail | it is out of the house, and shows whether the box itself was changed: its chain must match what orion was told |
| Login from west or east | none, ever. No SSH from the Kingdom, no shared password, no key of an agent; keyboard and screen, or a login only from a machine no agent uses | the receiving account only |
| Lost when | the house is lost | orion is lost |

## What stands in the way today

| # | Found | Consequence |
|---|---|---|
| 1 | West's `auditd` runs with **no rules**: which commands run is recorded nowhere | rules for commands run as root and by the operator's account, with their volume measured first: a build starts thousands of processes |
| 2 | West logs in to orion for Stevie's reverse tunnel | until that login is limited to the tunnel, on orion, an agent on west may reach orion's shell. Its limits are orion's to set (`restrict` with only the one forwarding allowed). 2026-12-26: on the key alone that leaves `-L` and `-W` open; an account of its own under a `Match` block with `AllowTcpForwarding remote` closes them (`deploy/audit-receiver/README.md`, step 7) |
| 3 | The tunnel also brings a login to west from orion | whoever holds orion is offered west's SSH prompt. Known and Stevie's; named here because orion now holds a record about west |
| 4 | Claude Code sessions: tool actions other than `sudo` leave no event | a tap for them, and a session can still avoid its own tap: the commands auditd sees are the floor under it |
| 5 | `audit_events`' chain leaves out who acted, and nothing verifies it | being mended on `fix/audit-chain`; its verifier is the one the receivers run |

## The rule that makes it true

Nothing in the Kingdom, and no agent, ever holds a credential that can do more at a receiver than append. So an agent cannot set the receivers up: what it can install it can undo. Agents write the program, its tests and the steps on paper. Stevie builds the box, installs the receiver, makes its keys there and carries only the public halves across.

## Not established

1. The volume: about 2.4 log lines a second in all today; commands seen by auditd during builds are not measured.
2. What the box is, its disk, and whether its clock can be trusted when it has no way out.
3. How the box mails: it needs a road to a relay that does not run through the Kingdom, or it can only show and sound its alarm.
4. How long each receiver keeps what it has, and who deletes: nobody but Stevie, by hand, or a fixed age.
5. Zhen's inputs on orion are readable there (D3): what is typed to Zhen leaves the house in plain text at rest. Blanking covers secrets it recognises, not everything a person might type.
6. Vector already does taps, buffers and TLS sinks here, but it numbers nothing and chains nothing, and its acknowledgements are not of a receiver's disk. Whether to put the numbering in front of it or to send with a program of our own is the first thing a plan has to settle.

## To settle (Stevie)

| # | Question | Recommendation |
|---|---|---|
| Q1 | The box's road for mail | its own login at the mail relay, straight out through the house's router |
| Q2 | Retention | the box: until its disk is 80 % full, then the oldest month, by its own rule. Orion: 455 days, as the audit class here |
| Q3 | East's events | through the same exporter to the same two places, once east has its uplink; until then through west, and said so |
| Q4 | Orion's reverse tunnel | limit its login to the one forwarding before the subset stream starts |

## To talk about before this is final

**A public record on a protected branch.** Stevie, 2026-12-25, of S-MONITOR-MONITORS Phase 8's signed daily report in a public GitHub repository: "I like that last bit - transparency to a public GitHub repo on a protected branch. Don't need that now but want to discuss later before finalizing adr".

Not decided, and nothing is set up. What there is to weigh:

1. **What is public.** A day and a signature say that the house is alive and nothing else. A fingerprint of the audit chain beside them (the newest number and hash, no content) would let anyone see later that the history was not rewritten: a third witness beside the box and orion, and the only one that needs no trust in Stevie. Counts say on which days something was broken.
2. **What protection means there.** The key that pushes must be able to add and never to rewrite: a branch that refuses force pushes and deletion keeps every day's line; Phase 8 as planned replaces its one commit and keeps none. The two want different branches.
3. **What it gives away over a year:** the days and hours the lab is dark.
