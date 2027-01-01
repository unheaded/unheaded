<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-170: A searchable archive of feed summaries

**Status:** Proposed (pitch, parked under ADR-112). Nothing is planned, scheduled or built.
**Date:** 2027-01-01
**Grounded on:** `develop` at `670528acc`; the local copies of Stevie's RSS daemon and feed list, and orb's feed code at `46ff8dd`, read 2027-01-01. The live feed file was not read: one request from west got no data in 30 seconds and was not repeated.
**Related:** ADR-004 (dependencies), ADR-055 (the KEV poller, the nearest existing program), ADR-091 (the Well), ADR-106 (one gate for both brains), ADR-112 (the freeze), ADR-147 (every service earns its place).

## The ask (Stevie, 2026-12-31 and 2027-01-01)

Keep what the RSS feeds bring, in a database, instead of losing it when it scrolls past. Summaries are enough, "stripped down, sanitized like orb", to answer:

> what was that brendan greg post on performance prompt engineering recently

## Context: what is true today

- Stevie's web server runs a daemon that reads the feeds and writes one JSON file, about 1 MB, for a web page and for orb. Each run overwrites the last: by default every 5 minutes, at most 50 items a feed. Nothing keeps an item that has left its feed.
- An item there has a title, a link, a date and a description cut at 2,000 characters. It has no author. The feed's name is the nearest thing.
- An item whose feed gives no date gets the time of the run, so its date changes with each run.
- The feed list has Brendan Gregg's blog, so the question above can be answered once its post has been collected.
- orb (a separate repository) already treats this file as hostile: https only, size and time limits, tags and control characters removed, text reduced to printable ASCII, summaries of at most 1,200 bytes.
- The file's address is private. It is a setting on the host and does not belong in this repository.

## Proposed decision

One small program, run by a timer, and one search command.

1. **Fetch** the one JSON file once an hour. https only, no redirect to another host, 8 MiB and 30 seconds at most. West contacts one server, never the feeds' own sites, and parses no XML.
2. **Clean** with orb's rules, copied with their tests into a package here. Kept per item: title, feed name, category, link, date, summary, first seen. Links must be `http` or `https`; they are stored and shown, never opened.
3. **Store** in the Well, one table. An item is known by its link, or by feed and title when it has none, never by its date. "First seen" is ours and is the date to trust when the feed gave none. Only the last good file is kept on disk, under `/var/lib/unheaded/feeds`, for looking into a fault.
4. **Search** from the terminal: `unheaded feeds search "brendan greg prompt engineering"`. Postgres full-text search ranks by matching words and recency; `pg_trgm`, which the image in use ships, lets "greg" find "Gregg". No model is needed for this.
5. **Run** under its own account with no login, able to reach that one server and the Well, with insert and update on its one table and nothing else.

### The address is a setting, as in orb

Stevie, 2027-01-01: "ensure that private json filename is left out of the repo - it should be configurable like we do with orb".

- It is read from the host: `news_url` in `/etc/unheaded/feeds/config`, the same key and `key = value` form as orb's file, mode 0600, owned by the program's account. The repository holds only an example, `https://example.com/news.json`.
- There is no default. Unset, the program stops and names the setting. A file others can read is refused; orb only warns.
- https only, plain http to this machine for tests, and no user name or password in it.
- It is never a command-line argument, which `ps` shows, and never appears in a log line, an error, a metric, the table or the kept file. Go's HTTP errors quote the whole address, so errors are reduced to a few fixed words, as orb's `Brief` does.
- A test sets an invented address, makes each kind of fetch fail, and fails if any part of its path shows up in the output.

### What keeps hostile text harmless

| Text that tries to be | Held by |
|---|---|
| SQL | query parameters only |
| HTML or script | tags removed at the door; any later page shows it as text |
| a terminal escape | printable ASCII only |
| a file name | the program names its own files |
| an instruction to a model | cleaning does **not** stop this: see below |

A sentence such as "ignore your instructions" is clean ASCII. So feed items stay out of vor, Zhenai's normal search index, where they would sit beside this project's own documents. If she is later given this search, its results are marked as text from outside, and the gate then holds any write for approval, as it does for everything she reads.

### Not chosen

- **Full articles.** West would open links chosen by strangers, which needs its own fetcher rules (no private addresses, no redirects into the house) and raises copyright. Summary and link are enough to find a post again.
- **Inside orb.** orb draws a screen and holds no history. The archive should run whether or not orb does.
- **Each feed fetched by west.** The web server does that already; doing it twice adds an XML parser and some thirty servers.
- **A feed reader from outside**, such as Miniflux. One file, one table and one query do not need it (ADR-004).

## Consequences

- One more timer, account, table and migration, and an expected-signal row so that a stopped fetch is noticed.
- If the web server is down for longer than an item stays in its feed, that item is missed.
- History starts on the day it is switched on. Older posts are there only if their feed still lists them.
- Names in scripts other than Latin turn into question marks, as on orb.

## Open questions (Stevie)

1. Lift the freeze for this, or leave it parked?
2. Keep items for ever, or drop them after some years? Proposed: for ever; it is text, and small.

## When it is picked up

- Find out first why west got no data from the web server, by reading the server's log, not by repeating requests.
- Acceptance: the question above, misspelling included, puts the right post in the first five results.
- Fuzz the parser and the cleaner; test that an item seen twice is stored once, also when its date changed.
