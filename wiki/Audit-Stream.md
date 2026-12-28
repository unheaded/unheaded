# Audit Stream

What shows who did what leaves the house live, to machines no agent can log in to (ADR-167). A chain on this host finds an accident; whoever is root here can write it anew. What has left cannot be changed from here.

**State:** built, tested and reviewed once, installed nowhere. The receivers are set up by Stevie's hand: `deploy/audit-receiver/README.md`.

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

## What the sender may do

Its own account, no capability, no port. It reads the journal and, through the group `adm`, all of `/var/log`; one table of the Well. Its spool holds up to 4 GiB of command lines, readable by itself and root.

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

A word of a command line is hidden unless it is of a kind known to be harmless. That holds for every source: auditd's command lines, the command in what `sudo`, `pkexec` and `cron` log, and each command of a script behind `sh -c`, `ssh` or `su -c`.

| Shown | Hidden |
|---|---|
| a path; a file with a known ending; a number of up to four digits, a date, a time; an IP address; a unit of systemd | everything else, a single word too; a longer number, a dotted name and a path that begins nowhere and mixes capitals with small letters or digits (`k3/Lw9+x`), unless the table trusts the place |
| the bare name of an option: `--name`, `-x`, `-la` where the table knows the letters | several letters behind one `-` that the table does not know |
| a word the table has for the program: `git commit`, `docker exec`, `systemctl restart` | the text of `echo`, a pattern of `grep`, a program for `sed`, `awk` or `python3 -c`, SQL, here-documents, comments |
| the value of an option, if the table calls it harmless and nothing in it looks like a secret | the value of every other option, a path too |
| the name in `NAME=value` | the value, unless the table has the name and it is a path or a number |
| of an address of the web, the host | the rest of it, and all of one with a login |

**Where a password belongs nothing is shown,** whatever it looks like and whatever the table says: the value of an option with `pass`, `token`, `secret`, `key` and the like in its name, the word behind such a word (`nmcli ... password X`), all that follows `login` or `passwd`, what `echo` and `printf` say, and every word of a program with such a name that the built-in table does not know. A `programs_file` cannot change that: there only the built-in table says which words and options are harmless.

What is hidden stands as its length and a hash: `git commit -m [31 bytes: 3f9c...]`. The hash has a key that stays on west (`blank.key` in the sender's state directory), so that nobody who has a receiver can try a dictionary on it. The same word has the same hash, so it is seen when it comes again. Whoever has a receiver learns the exact length and where the same word was used again; whoever also has an account on west can run a command with a guess and compare the hashes.

**The table** is `pkg/auditstream/tap/programs.json`, built into the program. A file of the same form, named by `programs_file` in `sender.json`, adds to it (`deploy/audit-sender/programs.json.example`); no new build, only a restart. It can show more, but nothing in a place of a password; with `secret` it hides more. `"*"` is for every program. A file that is missing, is no regular file, is no such table or can be written by others is left out: the built-in table stands alone, the sender runs, its log has a warning, and both receivers mail "programs". `table` in the sender's `start` line is the SHA-384 over the tables in force, `table_error` why the file is not one of them: `cat pkg/auditstream/tap/programs.json FILE | sha384sum`.

| Key of a program | |
|---|---|
| `words` | shown wherever they stand |
| `letters`, `switches` | options without a value |
| `values`, `shown` | options whose value is shown if it is a path, a number and so on; whatever it is, but for what looks like a secret |
| `secret` | options and words with a secret behind them: never shown |
| `numbers`, `hosts` | its words may be long numbers; names of hosts |
| `files` | its words are files and patterns: in the built-in table, a word such as `token` then has no secret behind it |
| `text` | what it says: no word is shown |
| `hex` | words of 7 to 64 hex digits are shown |
| `runs`, `carries`, `shell`, `script`, `remote` | another command stands behind it |

Try it before it leaves the house: `echo 'mytool start bob' | audit-sender show --programs FILE`.

Every other text (what sshd or logind say of themselves, auditd's other records) is shown, but for the value behind a name that has `pass`, `token`, `secret`, `key` and the like in it, a login in an URL, tokens known by their first letters, a long word of capitals, small letters and digits, e-mail addresses, and all that auditd recorded of a terminal's keys.

**What still gets through:** a password that is a plain word (`swordfish`) leaves the house readable in about 5 of 100 places of a command line, because it stands where a file name, an option's harmless value or a program's name is shown; so never type a password on a command line: let the program ask for it, or give it a file (`--password-file`, `PGPASSFILE`) or a credential of systemd, and if one was typed, change it.

Measured on 2026-12-26 with a secret put in the place of a random word of 20,000 real commands of west: the plain word 913 times, 523 of them as the name of a program or a setting; one with capitals, small letters and digits never. In the 106 lines a reviewer wrote before reading the table, a plain word, a number, a dotted name or a short random one gets through in 8 or 9, all of them the name of a file, a directory, a user or a program. A PIN of up to four digits is shown wherever nothing says that it is one: in 25 of the 106. Of what `openssl rand -base64` prints, nothing is shown in a place of a password; elsewhere 0.2 % of the shortest (6 bytes).

What it costs depends on what runs: in nine of auditd's files of that afternoon 34 of 100 commands stay readable whole, 49 in part, and 17 show the program's name and options only; in nine of that morning, by the rule before, 47, 48 and 5.

A row of `audit_events` with a secret in it goes as its place and hashes (`withheld`), and so does one that is too long.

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
| `programs_file` | none | above; read at the start |
| `textfile` | none | metrics for node_exporter |

`/etc/audit-receiver/receiver.json` (`deploy/audit-receiver/receiver.json.example`), under `limits`: `silent` 5m, `restart` 10m, `max_away` 24h, `idle` 150s, `handshake` 10s, `skew` 5m, `again_after` 6h, `remind_after` 24h, `all_well` "Mon 09:00" (this machine's time; "never"), `mails_a_day` 20, `max_connections` 32, `max_file_bytes` 1 GiB, `max_day_bytes` 8 GiB a stream in 24 hours, `min_free_bytes` 1 GiB, `warn_used_percent` 80.

Size, measured on west's own log on 2026-12-26: about 750 bytes a line, 0.58 of auditd's own size. A day beside some builds is about half a gigabyte; while several agents build, 50 to 85 commands a second, 3 to 5 GB a day at that rate, and more than 300 a second for minutes.

## No room

The sources wait: the Well, the journal and auditd's files keep what the tap has not read. Commands wait first, at `max_bytes` less `reserve_bytes`. The reserve is for all of the rest, the journal among it: any account can write there as `authpriv` (`logger`), and one that writes gigabytes uses the reserve up. What a source has thrown away by the time there is room is a `lost` line with its count where the source has numbers. A tap that begins to wait is told at once: a `waiting` line on both roads, and each receiver mails it. `zhen` drops its newest lines instead and says so (`dropped`), so that orion's absence never holds up the box.

## Metrics

`audit_stream_*` in the textfile: `backlog_lines`, `spool_bytes`, `spool_max_bytes`, `connected`, `last_ack_timestamp_seconds`, `connection_failures_total`, `refusals_total{why}`, `new_lives_total`, `receiver_gaps_total` by `stream`; `records_total`, `tap_waiting`, `tap_failing`, `lost_total` by `tap`; `dropped_total`. No rule reads them yet: none may read a series nobody makes.

## The receiver's mails

A mail holds numbers and hashes, never a line.

- **A silence, a gap and a break** are mailed at once, whatever was mailed before, and again every 24 hours while they last: a silence until lines come, the others until somebody has looked and runs `audit-receiver looked` there. Several of one kind are one mail.
- **A silence outlives a restart of the receiver.** Once a minute it writes down how long nothing has come (`<stream>.seen.json` in its state directory), so one that is restarted often still reports a stream that went away. The time it was off itself counts too, but only after it has listened for `silent` (5m), so that a sender can come back first. That time is by the wall clock, the rest is not: a clock that went back takes nothing away.
- **The rest** shares `mails_a_day`; the first of a kind at once, the next ones together after six hours. What was kept back is told once there is room.
- **A mail the relay refuses** is tried again every hour, or within ten minutes if the relay says that it may take it later (4xx), and holds up no other; the weekly word says how many wait. One address the relay refuses for good, of several in `mail.to`, keeps the mail from no other, and the mail names it.
- **Once a week "all is well"**, with the newest number and hash of each stream, or what is not well. When it does not come, the receiver is dead or its way to the relay is cut, which nothing else tells.

`alarms/` in the data directory has the first alarm of a kind in each minute and how many came after it, and once a minute which line had come.

| Subject | Meaning | Do |
|---|---|---|
| silent | nothing for 5 minutes without a goodbye; for 10 after the program alone was stopped; for 24 hours after the host went down | is the host up, the network, the unit? If all are: who stopped it? |
| back | lines come again | the first ones say what was lost |
| stayed up | the goodbye said the host was going down, and it did not | treat as an intrusion until explained |
| waiting | the sender's spool is full and a source has begun to wait | is the other receiver taking lines? What the source throws away before there is room is lost |
| programs | the sender could not use its `programs_file` and shows less | the `start` line and the sender's log say why; mend the file, restart the sender |
| gap | numbers are missing | the receiver was put back from an old copy, or somebody has the sender's key |
| new life | above | the same day's work on the sender's disk, or somebody has its key |
| fork, rewritten, bad line | a line that cannot be the next one; it is not kept | somebody has the key, or the sender's disk is damaged |
| second sender | two connections with one key, both alive | somebody has the key: the README, step 11 |
| audit_events | the Well's own chain breaks inside the stream | [[Zhen-Audit]], "AuditChainBroken" |
| clock | the two clocks are more than 5 minutes apart | set the one that is wrong |
| disk, flood | nothing is taken until there is room, or until the 24 hours are over | the README, step 10 |
| cut, receiver | the receiver's own files are not what it knew | somebody was at the box, or it was put back from a copy |

A receiver that is dead mails nothing, not even the weekly word. On the sender `audit_stream_connected` is 0 and `last_ack_timestamp_seconds` stands still.

## Commands

`audit-receiver verify --data DIR` reads every line again: 0 whole, 1 a break, 2 it could not look. A place the disk cannot read is a 2, named with its file and line. `audit-receiver heads` on orion and `verify --heads FILE` on the box hold the two copies against each other; `heads` exits 1 when orion's own copy is not whole. `audit-receiver looked` ends the daily mails about gaps and breaks.

---

> **Source:** [ADR-167](../docs/adr/ADR-167-the-audit-stream-leaves-the-kingdom.md) · [S-AUDIT-STREAM plan](../docs/battle-plans/S-AUDIT-STREAM-battle-plan.md) · `pkg/auditstream` · `cmd/audit-sender` · `cmd/audit-receiver`
