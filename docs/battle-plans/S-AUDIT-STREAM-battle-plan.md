<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-AUDIT-STREAM BATTLE PLAN: 8 Phases, 47 Steps

**Date**: 2026-12-26
**Status**: Phases 0 to 6 built, reviewed three times (the last: ready) and merged into develop 2026-12-26 (`c1eb68569`). Installed nowhere; Phase 7 is open. Stevie lifted the plan freeze for ADR-167 alone on 2026-12-26: plan, build and test. Nothing is installed by an agent; Phase 7 is his, by hand.
**Sprint**: S-AUDIT-STREAM. ADR-167: what shows who did what leaves the Kingdom live, to two places its agents cannot touch.
**Prerequisite**: `fix/audit-chain` (migration 078, `pkg/audit/chain`) reviewed and merged; west's `auditd` rules loaded (`deploy/audit/`, since 2026-12-26).
**Target**:
- `audit-sender` on west: taps, blanks, numbers and chains, keeps on disk, sends, says goodbye.
- `audit-receiver` on a plain Debian box: one static binary, one verb on the network (append), the chain judged as it arrives, mail by its own login.
- Both run together in tests through a cut, a power loss, a full disk, a night off and a restore.
**Agent strategy**: one builder in one worktree; then a fresh reviewer (Appendix A).
**Commit cadence**: at every exit gate; signed; files by name; never pushed.

## Settled first

| # | Question | Settled | Why |
|---|---|---|---|
| S1 | Vector in front, or a program of our own | **our own, all the way** | Vector cannot ask the Well by place, numbers nothing, chains nothing, and its acknowledgement is not a receiver's disk. A numbering program in front of it would still need its own spool (the number has to be on disk before the line goes), and a receiver behind it its own protocol for "what do you have". What is left for Vector is a TCP connection. Vector keeps its work for the log store; the two roads share nothing, so neither can stop the other |
| S2 | One line format | **yes**, below | `audit_events`' rows travel inside it, as they are, with their own chain. One checker for every line, and the row checker of `pkg/audit/chain` for the rows inside |
| S3 | Two receivers, two subsets, two unbroken chains | **two streams, each with a chain of its own; the second is made from the first** | taps write `full` only. `zhen` is `full` read back and filtered, numbered anew. So there is one place where a source's position is kept, and no line is in the subset that the box does not have |
| S4 | How orion's copy checks the box's | every line of `zhen` names the line of `full` it was made from: its life, number and hash. Once a minute, asked or not, it carries the newest one | Stevie runs `audit-receiver heads` on orion and carries the small file to the box, where `audit-receiver verify --heads FILE` finds each number with that hash, or names the first that differs. Nobody needs a login between the two |
| S5 | A full buffer | the taps **wait** rather than drop: the Well, the journal and auditd's log are buffers already. What a source has thrown away meanwhile is a `lost` line, counted by the source's own numbers where it has them. `zhen`, whose source is our own `full`, drops the newest, counts and says so | a narrower reading of the ADR's "drops the newest": fewer lines are lost, and the same is said of them. A flood cannot push out what follows it |
| S6 | A flood of commands | at 80 % of the spool the exec records wait; logins, `sudo`, the Well's rows and the stream's own lines have the rest | a build must not cost the login that follows it |
| S7 | Secrets | a word of a command line is hidden, as its length and a keyed hash, unless it is of a kind known to be harmless or a table has it for the program, and always where a password belongs (since the review of 2026-12-26); one set of rules for every source, before the number. `argv` is decoded first (auditd writes hex). A row of `audit_events` goes as it is, or, if it holds a secret, as its place and hashes with `withheld` | a blanked row would no longer give its own hash |
| S8 | Pins | each end makes its own ML-DSA-87 key and a self-signed certificate with no end date; the other holds that certificate and accepts no other. TLS 1.3, `SecP384r1MLKEM1024` or `MLKEM1024`, AES-256 | no CA of the Kingdom is in the chain of trust, and a box whose clock says 1970 still accepts its sender |
| S9 | The SMTP code | a small copy in the receiver | moving `cmd/alert-mailer`'s means editing it, and another builder has it |

## The line

One JSON object a line, keys in this order, no other key. Readable (D3), and checkable without this project.

```
{"v":1,"s":"west/full","e":"<life>","n":42,"t":"2026-12-26T11:33:11.844990Z","src":"journal","at":"...","c":"<place>","d":{...},"p":"<96 hex>","h":"<96 hex>"}
```

| Key | Meaning |
|---|---|
| `s`, `e`, `n` | the stream; its life (32 hex, new when the spool was lost or the histories differ); the number, from 1, no gap |
| `t` | when it was numbered, the sender's clock |
| `src`, `at`, `c` | the source; when it says it happened; its place there (`chain_seq` and hash, journal cursor, auditd's event id). In `zhen`: the life, number and hash of the line of `full` |
| `d` | what happened, blanked, compact JSON |
| `p`, `h` | the hash of the line before (96 zeros at 1); SHA-384 of every byte of this line before `,"h":` |

`src` `stream` is the program's own: `start` (which life went before, was the end clean, when did the host boot), `beat` (once a minute while connected: backlog, waiting, lost, the places read to, the newest line of the other stream), `lost`, `dropped`, `goodbye` (signed with the sender's key over stream, life, number and `p`; says whether the host is going down or only the program).

By hand, with nothing of ours: `printf %s "${line%,\"h\":*}" | sha384sum`.

## The conversation

The sender dials. `hello` names a stream and a life; the answer is the newest number and hash the receiver has on disk for it. Then lines one way and `ack` the other, one per `fsync`. A refusal is one word (`busy`, `full`, `fork`, `limit`, `bad`) and the end of the connection. There is nothing to ask for but that number, and no way to ask for a line.

| The receiver has | What happens |
|---|---|
| our line n, same hash | go on at n+1 |
| less than we have dropped already | go on at the oldest we have; the receiver calls the gap (it was restored from an old copy). Lines that were acknowledged are kept for a while (`keep_bytes`), so a young copy is filled up again |
| more than we have, or another hash | our spool went back or was changed: a new life, which names the old one's end, and every line not acknowledged is numbered again into it. The receiver mails |

## Threats

| Who or what | Can | Cannot | What shows it |
|---|---|---|---|
| Root on the sender | stop the stream, add false lines, say goodbye, take the key | change or remove what has arrived; read it there | silence after 5 minutes. A goodbye of the program alone is good for 10 minutes; one of the host for `max_away` (24 h), and the next `start` says when the host booted: up during a night off is seen |
| A thief of the sending key | append to that sender's streams, take the stream's one connection | read, list, change; touch another sender's streams | a second sender at the same time (`second sender`); lines that are not the true sender's next one: the true one is refused, begins a new life, mail |
| A thief of the box | read it all (D3) and write its copy again; with its key, take lines and acknowledge them | make orion's numbers match; stop orion | `verify --heads`. Lines acknowledged to a false receiver are only in `zhen` and in `keep_bytes` on west |
| A thief of orion | the same for the subset | see commands or logins of `full` | the box has every line of it |
| The network | cut, delay, replay | read, change, add: TLS with pinned keys both ways | silence; a line sent twice is dropped if it is the same and mailed if it is not |
| Someone who records it today | keep it | open it later with a quantum computer | |
| Full disk, sender | hold the taps up | lose a line that is numbered | backlog and waiting as metrics and in every beat |
| Full disk, receiver | stop the acknowledgements | acknowledge what is not on disk; delete to make room | mail at `warn_used` (80 %) and at refusal; the sender keeps the lines |
| Wrong clock, sender | wrong `t` | order: that is `n` | a beat more than 5 minutes off the receiver's clock is mailed |
| Wrong clock, receiver | wrong day in a file's name | open a closed file again; count silence wrong (it uses the clock that only runs forward) | the same mail |
| A night off | nothing: a goodbye, silence without mail, `start` | | |
| Power loss | tear the last line, which was never sent or acknowledged | leave a gap | the tail is cut at the last whole line; the tap reads it again |

Not covered, and said in the wiki: what no source records; the last second before a power loss; that a line is true.

## What was asked of Zhen (D1), designed and not built

There is no place to tap today. `audit_events` holds the hash of an input, by design. The text is in `unheaded_zhen.zhen_conversations` for the web page's questions only (`role = 'user'`), which `app_zhen` alone may read: migration 052 took it from every other reader on purpose. `zhen-claude`, `zhen-cli` and `zhen-mcp` keep it nowhere.

The design, for a review and a migration number of its own:

1. A column `placed xid8 NOT NULL DEFAULT pg_current_xact_id()` on `zhen_conversations`, no writer changed. A row is given out once `placed < pg_snapshot_xmin(pg_current_snapshot())`: every transaction before it has ended, so no row can still appear before one that was given. No lock, and no number that a rollback leaves a hole in.
2. A function of the table's owner, `zhen_asked_after(placed, id, most)`, fixed `search_path`: only rows of role `user`, only id, place, session, time, model and the text. No answer, no source, no memory.
3. A login `audit_asked`: EXECUTE on it and nothing else, one connection. `app_zhen` cannot take a row back (052: no UPDATE, no DELETE), so what was asked is there for 90 days for the tap to fetch.
4. The other three programs write what is typed to them through the same table, or are named as not covered. They run in the operator's session: their command lines are in `exec`, their prompts are not.

For Stevie before it is built: `wiki/Zhen-Audit.md` promises no prompt text in the audit records, and this makes a copy of what a person typed outside the house, in plain text. Blanking takes secrets of known shapes only.

## LEGEND

[W] write · [TEST] written first, seen red · [V] verification · [C] commit · [HAND] Stevie, nobody else

## PHASE 0: GROUND (Steps 1-5)

- [x] **Step 1** [V]: the ADR, the chain's report, `pkg/audit/chain`, migrations 052, 075, 078; `zhen_conversations`' readers.
- [x] **Step 2** [V]: the live sources, read only: the form of auditd's records, `sudo` in the journal, which journal fields nobody can forge (`_EXE`, `_UID`, `_AUDIT_LOGINUID`).
- [x] **Step 3** [V]: the TLS shape: self-signed ML-DSA-87 with a pinned certificate on Go 1.27.
- [x] **Step 4** [W]: S1 to S9, the line, the threats.
- [x] **Step 5** [C]: **PHASE 0 EXIT GATE**: this file, committed alone.

## PHASE 1: THE LINE (Steps 6-11), `pkg/auditstream`

- [x] **Step 6** [TEST]: a line written and read is the same bytes; any changed byte is found; a second spelling of the same line is refused; the hash by `sha384sum`.
- [x] **Step 7** [W]: the line, the checker (gap, break, rewritten, new life), the goodbye's signature.
- [x] **Step 8** [TEST][W]: keys and pins: a wrong certificate on either side, TLS 1.2, a classical group, AES-128, a certificate checked in 1970.
- [x] **Step 9** [W]: a fuzz target over the parser.
- [x] **Step 10** [V]: only the standard library and `pkg/tls/aes256` below it.
- [x] **Step 11** [C]: **PHASE 1 EXIT GATE**: green with `-race`; mutants red.

## PHASE 2: THE SPOOL (Steps 12-17)

- [x] **Step 12** [TEST]: a file system in memory that loses power: unsynced bytes gone, half there or garbage; unsynced names gone or there; a disk that fills.
- [x] **Step 13** [TEST]: power lost after every single step of append, roll, trim and new life: what was reported safe is there, the chain is whole, the next append follows.
- [x] **Step 14** [W]: segments, `fsync` before a line may be sent, bounds, the reserve, the kept lines, a new life with the unacknowledged lines carried over.
- [x] **Step 15** [TEST][W]: `zhen` made from `full`: filter, own numbers, resume after a loss, a full `zhen` drops and says so without holding `full` up.
- [x] **Step 16** [V]: a damaged segment in the middle becomes a new life, never a silent gap.
- [x] **Step 17** [C]: **PHASE 2 EXIT GATE**.

## PHASE 3: THE TAPS (Steps 18-24)

- [x] **Step 18** [TEST][W]: blanking: patterns, `argv`, structured data.
- [x] **Step 19** [TEST][W]: `exec`: auditd's records to one event a command; rotation while it runs and while it does not; a place that is gone.
- [x] **Step 20** [TEST][W]: `journal`: `journalctl` from a cursor; logins, `sudo`, account changes, the services' login decisions; a cursor that is gone.
- [x] **Step 21** [TEST][W]: `audit_events`: by `chain_seq` as `audit_verifier`; a Well that was restored; a row with a secret.
- [x] **Step 22** [W]: `asked` is designed and not built (above); Claude Code's tool actions need a hook that writes to the journal under `claude-code`, which the tap takes already.
- [x] **Step 23** [V]: volume and rate measured over west's own `audit.log`, read only.
- [x] **Step 24** [C]: **PHASE 3 EXIT GATE**.

## PHASE 4: THE RECEIVER (Steps 25-32), `cmd/audit-receiver`

- [x] **Step 25** [TEST][W]: files by day, closed ones 0400, never opened again; `ack` after `fsync`; the torn tail; its own state against its files (`cut`).
- [x] **Step 26** [TEST][W]: limits: connections, handshake time, line, day, disk.
- [x] **Step 27** [TEST][W]: the chain as it arrives, and the rows of `audit_events` inside it.
- [x] **Step 28** [TEST][W]: silence, by state: live, program stopped, host off.
- [x] **Step 29** [TEST][W]: alarms: written first, mailed with retries, one a kind and stream per `again_after`, a cap a day, never a line's content.
- [x] **Step 30** [W]: local commands: `keygen`, `verify`, `heads`, `test-mail`. None opens a port.
- [x] **Step 31** [V]: `CGO_ENABLED=0`, its dependency list held by a test.
- [x] **Step 32** [C]: **PHASE 4 EXIT GATE**.

## PHASE 5: BOTH TOGETHER (Steps 33-37)

- [x] **Step 33** [TEST]: over loopback: a cut in the middle, a replay, a forged line, a second sender, a full disk on each side, a night off, a receiver restored from an old copy, a sender restored from an old copy.
- [x] **Step 34** [TEST]: the two real binaries: keys made, run, killed with SIGKILL, run again, goodbye, `verify` and `heads`.
- [x] **Step 35** [V]: rate over loopback, size of a line.
- [x] **Step 36** [V]: mutants over all of it; every survivor explained or given a test.
- [x] **Step 37** [C]: **PHASE 5 EXIT GATE**.

## PHASE 6: THE PLACE IN THE TREE (Steps 38-42)

- [x] **Step 38** [W]: `deploy/systemd/unheaded-audit-sender.service`, its account, its example; `deploy/audit-receiver/` for the box: unit, sealing timer, example, `README.md` with the steps.
- [x] **Step 39** [W]: `wiki/Audit-Stream.md`; the lists the gates hold (binaries, man pages, log sources, crypto inventory, live paths, uids).
- [x] **Step 40** [V]: gosec, golangci-lint, govulncheck, the light gates.
- [x] **Step 41** [W]: rules that read the sender's series wait for Phase 7: no rule may read a series nobody makes.
- [x] **Step 42** [C]: **PHASE 6 EXIT GATE**: the report; a fresh reviewer (Appendix A).

## PHASE 7: STEVIE, BY HAND (Steps 43-47)

No agent does or prepares any of these on a machine, and no agent gets a login on either receiver. `deploy/audit-receiver/README.md` has each command.

- [ ] **Step 43** [HAND]: **The box.** A small PC, Debian from an image you checked, its own user and password, no SSH server. Cable to the lab. `audit-receiver` is built on a clean machine, not on west, and carried by stick (README, step 1). Run `audit-receiver keygen`: the key stays there, the certificate comes back on the stick.
- [ ] **Step 44** [HAND]: **West.** Install `audit-sender`, run its `keygen`, take its certificate to the box. Put the box's certificate and address in its config. Start the receiver first, then the sender.
- [ ] **Step 45** [HAND]: **Try it.** `test-mail`. Pull the cable for six minutes: a mail. Put it back: a mail that it is back, and no gap. Shut west down: no mail. Start it.
- [ ] **Step 46** [HAND]: **Orion.** First an account that allows the one reverse tunnel and nothing else, with the check that `-L` is refused (README, step 7). Then the same as the box, for the stream `zhen`, under an account of its own.
- [ ] **Step 47** [HAND]: **After a week.** `audit-receiver heads` on orion, the file to the box, `verify --heads` there: **PHASE 7 EXIT GATE**. Then the alert rules on west for a receiver that no longer answers.

## For Stevie

| # | Question | Taken until he says otherwise |
|---|---|---|
| Q1 to Q4 | the ADR's | its recommendations. Q2: the receiver deletes nothing by itself; it mails at 80 % and refuses at the end |
| Q5 | S5: wait at the source rather than drop the newest | wait |
| Q6 | `asked`: what a person typed to Zhen, in plain text on orion | not built |
| Q7 | Zhen's login decisions: `zhen-agentd` writes them to a file of its own today. `AUTH_AUDIT_LOG=/dev/stderr` puts every one in the journal, where the tap reads them, and ends the file | not changed; until then refusals only |
| Q8 | how long a host may be off before the box mails | 24 hours |

## APPENDIX A: THE REVIEWER'S BRIEF

> You are reviewing code you did not write: branch `feat/audit-stream`. Read ADR-167 and this plan, then `git diff develop...HEAD -- pkg/auditstream cmd/audit-sender cmd/audit-receiver deploy`. Change nothing in the tree. Try:
> - with the sender's key: to read a line, to make the receiver delete, reopen or overwrite one, to write outside its stream's directory, to keep the true sender out without a mail;
> - without a key: to use up the receiver's connections or memory;
> - to have a line acknowledged that a power loss then takes;
> - to get a secret past the blanking through `argv`, hex, a split argument or a structured field;
> - to make a break, a gap or a silence that is not mailed, and to get a line's content into a mail;
> - to find a state of the spool after which the numbers go on over a hole.

---

*S-AUDIT-STREAM Battle Plan, 2026-12-26*
