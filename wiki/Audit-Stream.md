# Audit Stream

What shows who did what leaves the house live, to machines no agent can log in to (ADR-167). A chain on this host finds an accident; whoever is root here can write it anew. What has left cannot be changed from here.

**State:** built and tested, installed nowhere. The receivers are set up by Stevie's hand: `deploy/audit-receiver/README.md`.

| Part | Where | What |
|---|---|---|
| `audit-sender` | west, `unheaded-audit-sender.service` (uid 16768) | reads the sources, blanks, numbers, chains, keeps on disk, sends |
| `audit-receiver` on the box | the lab, a plain Debian machine | keeps `west/full`: everything |
| `audit-receiver` on orion | Stevie's own server | keeps `west/zhen`: what concerns Zhen, and the newest number and hash of `west/full` once a minute |

## What is in it

| Source (`src`) | From | Where the tap goes on from |
|---|---|---|
| `exec` | auditd's log: each command run as root or in a login of the operator's account (`deploy/audit/`), and what else auditd writes: logins, changes of accounts and of its own rules | auditd's event id |
| `journal` | the facilities auth and authpriv (`sudo`, `su`, sshd, logind); the services' login decisions; what a hook writes as `claude-code` | the journal's cursor |
| `audit_events` | the Well's table, by its place in the chain ([[Zhen-Audit]]) | `chain_seq` and hash |
| `stream` | the sender itself: `start`, `beat`, `lost`, `dropped`, `goodbye` | |

`zhen` gets `audit_events`, the login decisions of Zhen's units, and `asked` once that exists.

**Not in it:** what a person typed to Zhen (`audit_events` has its hash only; a design is in the plan). The tool actions of Claude Code sessions, until a hook writes them; the commands they run are in `exec`. A service's allowed logins, where `AUTH_AUDIT_LOG` names a file: only refusals reach the journal then; `/dev/stderr` puts every decision there. Rows of `audit_events` from before migration 078. East, until it has a sender of its own.

## What it proves and what it does not

What arrived before someone became root here is as it was, and it holds the step by which they did. After that moment root can stop the stream, say a false goodbye and add false lines; it cannot take a line back. Neither chain says that a line is true.

## A line

One JSON object a line, in files by day. `h` is the SHA-384 of every byte before `,"h":`, and `p` is the `h` of the line before. By hand:

```bash
line=$(sed -n 2p 2026-12-26.0001.jsonl); printf %s "${line%,\"h\":*}" | sha384sum
```

| Key | |
|---|---|
| `s` `e` `n` | the stream, its life, the number from 1 |
| `t` | when it was numbered (the sender's clock) |
| `src` `at` `c` `d` | the source, its own time, its place there, what happened |
| `p` `h` | the hash before, and its own |

A new **life** begins when the sender's spool was lost, damaged or put back from a copy: numbers begin at 1, the first line names the old life's end, and the lines that were not acknowledged are numbered again. It is mailed each time.

In `exec`, `auid` is the account that logged in, whatever `sudo` did after. In `journal`, `exe`, `uid` and `auid` are the kernel's word; `id` and `msg` are the program's own, and any account can write a line that calls itself `sudo`.

## Secrets

Blanked before a line is numbered: the patterns of `pkg/zhencapture`, the word after an option that names a secret, assignments to names that do, HTTP headers, some programs' short options (`pkg/auditstream/tap/blank.go`), and all that auditd recorded of a terminal's keys. E-mail addresses are blanked too. A secret of no known shape stays: `echo word | sudo -S x` is in the stream as it is, readable on the receiver. A row of `audit_events` with a secret in it goes as its place and hashes (`withheld`).

## Settings

`/etc/unheaded/audit-stream/sender.json` (`deploy/audit-sender/sender.json.example`); a key it does not know is an error.

| Key | Default | |
|---|---|---|
| `full`, `zhen`: `address`, `cert_file` | none | the receiver and its certificate. Left out: the lines wait on this disk |
| `max_bytes` | 4 GiB; `zhen` 256 MiB | the spool |
| `reserve_bytes` | 800 MiB; `zhen` 0 | of it, what commands may not use |
| `keep_bytes` | 256 MiB; `zhen` 32 MiB | lines the receiver has, kept for one that is put back from a copy |
| `zhen_filter` | above | `sources`, and `units` whose login decisions go |
| `exec`: `max_args_bytes`; `journal`: `max_message_bytes` | 4096 | longer ones are cut, and say so |
| `journal`: `match`, `units` | auth, authpriv, `claude-code`; none | journalctl's matches; units whose login decisions are read |
| `beat`, `farewell` | 1m, 10s | |
| `textfile` | none | metrics for node_exporter |

`/etc/audit-receiver/receiver.json` (`deploy/audit-receiver/receiver.json.example`), under `limits`: `silent` 5m, `restart` 10m, `max_away` 24h, `idle` 150s, `handshake` 10s, `skew` 5m, `again_after` 6h, `mails_a_day` 20, `max_connections` 32, `max_file_bytes` 1 GiB, `max_day_bytes` 8 GiB a stream, `min_free_bytes` 1 GiB, `warn_used_percent` 80.

Size, measured on west's own log on 2026-12-26: about 750 bytes a line, 0.58 of auditd's own size. A day beside some builds is about half a gigabyte; while several agents build, 50 to 85 commands a second, 3 to 5 GB a day at that rate, and more than 300 a second for minutes.

## No room

The sources wait: the Well, the journal and auditd's files keep what the tap has not read. Commands wait first, at `max_bytes` less `reserve_bytes`. What a source has thrown away by the time there is room is a `lost` line with its count where the source has numbers. `zhen` drops its newest lines instead and says so (`dropped`), so that orion's absence never holds up the box.

## Metrics

`audit_stream_*` in the textfile: `backlog_lines`, `spool_bytes`, `spool_max_bytes`, `connected`, `last_ack_timestamp_seconds`, `connection_failures_total`, `refusals_total{why}`, `new_lives_total`, `receiver_gaps_total` by `stream`; `records_total`, `tap_waiting`, `tap_failing`, `lost_total` by `tap`; `dropped_total`. No rule reads them yet: none may read a series nobody makes.

## The receiver's mails

A mail holds numbers and hashes, never a line. The first of a kind and stream at once, the next ones together after six hours. `alarms/` in the data directory has every one, and once a minute which line had come.

| Subject | Meaning | Do |
|---|---|---|
| silent | nothing for 5 minutes without a goodbye; for 10 after the program alone was stopped; for 24 hours after the host went down | is the host up, the network, the unit? If all are: who stopped it? |
| back | lines come again | the first ones say what was lost |
| stayed up | the goodbye said the host was going down, and it did not | treat as an intrusion until explained |
| gap | numbers are missing | the receiver was put back from an old copy, or somebody has the sender's key |
| new life | above | the same day's work on the sender's disk, or somebody has its key |
| fork, rewritten, bad line | a line that cannot be the next one; it is not kept | somebody has the key, or the sender's disk is damaged |
| second sender | two connections with one key, both alive | somebody has the key: make a new one |
| audit_events | the Well's own chain breaks inside the stream | [[Zhen-Audit]], "AuditChainBroken" |
| clock | the two clocks are more than 5 minutes apart | set the one that is wrong |
| disk, flood | nothing is taken until there is room, or until tomorrow | the README, step 8 |
| cut, receiver | the receiver's own files are not what it knew | somebody was at the box, or it was put back from a copy |

A receiver that is dead mails nothing. On the sender `audit_stream_connected` is 0 and `last_ack_timestamp_seconds` stands still.

## Commands

`audit-receiver verify --data DIR` reads every line again: 0 whole, 1 a break, 2 it could not look. `audit-receiver heads` on orion and `verify --heads FILE` on the box hold the two copies against each other.

---

> **Source:** [ADR-167](../docs/adr/ADR-167-the-audit-stream-leaves-the-kingdom.md) · [S-AUDIT-STREAM plan](../docs/battle-plans/S-AUDIT-STREAM-battle-plan.md) · `pkg/auditstream` · `cmd/audit-sender` · `cmd/audit-receiver`
