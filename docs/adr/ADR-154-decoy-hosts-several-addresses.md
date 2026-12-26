<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-154: Decoy hosts: several addresses, each one a believable machine

**Status:** Accepted 2026-12-26, as ruled in D1 to D9 and live. The cable to the home network stays for later. (Accepted 2026-12-26: Stevie, asked whether records that are built and in use may be marked so after a check, said yes; the check is `triage-2026-12-26.md` of the operator's state directory.) Before: Proposed. D1 and D2 ruled 2026-11-26, D3-D9 and the addresses 2026-11-28 (below). Built 2026-12-01 ("Built, off" at the end), merged on Stevie's word the same day, and live on east (router, bastion, web; D3 done): "Live" at the end. 2026-12-11: three personas (router, bastion, web) live on east since 2026-12-01 (`unheaded-honeypot@*`); check them with ping or `ss` inside their namespace, never a connection.
**Date:** 2026-11-25
**Related:** ADR-153 (the honeypot on one address, live on east in learn mode), ADR-114 (API keys in the Well), ADR-112 (plan freeze).

## The ask (Stevie, 2026-11-25)

> "Honeypot/canary should span multiple ips to expose ports as if they are real - one might appear to be a router with default credentials- and another may be a very limited mock "ssh" using something like root root as username as password... another might be a mock nginx or Apache host allowing directory travelersal to a home directory with a fake api key"

> "Have all ports on a single ip gives away the honey pot to a real attackrr"

## What is wrong with ADR-153's one address

| What a person sees on east today | Why it is wrong |
|---|---|
| telnet, HTTP twice, SMB, RDP, Postgres, Redis and a second SSH on one address | No one machine is a Windows desktop, a Linux server and a database |
| SSH on 2222 and the telnet banner claim Ubuntu 24.04 | The real SSH on 22 of the same address announces a newer one |
| Every login is refused, every page is the same 401, three ports say nothing | Nothing to stay for |
| No port leads to another | A real network has names, notes and keys that point somewhere |

It still works as a tripwire for a blind sweep: a touch is counted before its sender can tell. It tells us nothing about what they wanted, and a careful person reads the port list and leaves by a route that has no decoy.

## Proposal

A **persona** is one address, one hardware address, one small set of ports that belong together, and one story. Three to start:

| Persona | Ports | Bait | What we learn |
|---|---|---|---|
| `router` | 80, 23 | a login page that takes default credentials, then a status page: uptime, a DHCP table naming the other two personas | someone tried a default password, and where they went next |
| `bastion` | 22 | SSH that takes `root`/`root`, then a very small fake shell | the commands typed |
| `web` | 80 | a web server with a path traversal into a home directory holding a history file, an SSH config naming `bastion`, and an API key | which files were read, and **if the key is ever used** |

**The key is the best signal of the three.** It is a canary: made on the host, known to the auth layer, valid for nothing. Reading it needs a deliberate attack; using it needs intent. Any service that sees it raises a page naming the service and the source. It is in our own `uhk_` form, never shaped like another company's key: that would send the attacker, and our alarm, to someone else's servers.

## How it stays a decoy (BlackMage)

| # | Risk | Answer |
|---|---|---|
| P1 | The fake shell becomes a real one | It is a table of answers in the program: no exec, no shell, no file opened. Unknown command: "command not found". Port forwarding, agent, X11, SFTP and `scp` are refused, so it is no stepping stone. Session, byte and time caps |
| P2 | The traversal becomes a real one | There is no file system behind it. The "files" are a fixed map in memory, the path is a key into it, and the package may not import `os.Open` or `http.FileServer` (a test fails it) |
| P3 | Someone inside the process reaches out | One process and one account per persona, in its own network namespace with no route but its own network; new outbound connections are dropped in the kernel there. No capability: `ip_unprivileged_port_start` is set per namespace, so the redirects of ADR-153 go away |
| P4 | The bait is mistaken for a hole in Unheaded | Nothing is accepted by default. The repository ships the personas off and with no credentials; what a persona accepts is in the host's own file |
| P5 | Real secrets typed into it | As H3: a password that is not the bait is kept as an HMAC and a length. Typed commands are kept, bounded and escaped: they can hold a secret, so they need a retention class |
| P6 | The canary key is accepted somewhere | It is stored as revoked, so the ordinary check refuses it; the alarm is a second lookup. A test holds both |
| P7 | Mail flooding | ADR-153's caps; per persona, one page per source and hour |

**What it will not fool.** The SSH and TLS stacks are Go's and can be told from OpenSSH and nginx by their negotiation; the kernel underneath is one kernel. So the personas are Linux-like machines only: no fake Windows, no fake database protocol. A scanner, a worm and a person in a hurry will believe them. A careful person may not, after the touch has already been counted.

**What it never does:** no answer back at the source, no scan, no download of what they ask for, nothing reachable from the internet.

## Where the addresses go: the real question

East's one cable is a /30 with west. There is no second address on it, and only west can see it. Decoys there catch something already on west.

| | Reach | Needs | Against |
|---|---|---|---|
| A. A small routed network on east, behind west | west, its containers, whatever west forwards | an address block and a route on west; nothing physical | not on the same wire as anything: no ARP, one hop further than a neighbour |
| B. West's container network | the containers on it | namespaces on west, each with its own hardware address | the sensor sits on the host it watches |
| C. The home network, from one of east's two unused network ports | every device at home | **a cable**, and free addresses that the DHCP server will not hand out; east then has a second network, held in the namespaces only | household devices may touch them: learn first. It is the only place where an intruder who is not yet on west would meet a decoy |

West's link to the home network is Wi-Fi, where several hardware addresses on one station do not work as a rule; that is why C is east's.

## To settle (Stevie)

| # | Question | Recommendation |
|---|---|---|
| D1 | Does this wait for the freeze, or go ahead as ADR-153 did (asked for by name)? | Stevie's call; if it goes, after the tripwire review |
| D2 | Where: A, B, C | **A first** (nothing physical), C when there is a cable |
| D3 | The decoys on east's own address | keep them until the personas are live, then switch them all off there |
| D4 | What the shell keeps | commands, escaped, 256 octets each, 200 per session, 90 days as their own retention class |
| D5 | `root`/`root` taken at once, or on the third try | third try: at once looks planted |
| D6 | The router's look | no real maker's name, page or artwork in the repository; a host's file may name what it likes |
| D7 | The web server | Apache, announcing 2.4.49, the version whose traversal is public (CVE-2021-41773) |
| D8 | Who is paged | a touch, a taken bait and a read: one page per source and hour. The key used: at once, always |
| D9 | One program or a module | the same `cmd/honeypot`, `personas:` beside `decoys:`; every key optional, all off as shipped |

Size, as a guess: three sessions, plus a learn period, plus an announced drill.

## Not established

1. That a persona's network namespace can be set up under systemd without a capability in the decoy itself (a helper unit would hold it). Not tried.
2. How close Go's SSH server can come to OpenSSH's algorithm list. Not tried.
3. Whether `uhk_` keys can carry a canary mark without a migration.
4. Which addresses are free, for C.
5. The facts about Wi-Fi and Apache 2.4.49 are from memory.

## Stevie's answers, 2026-11-26

| # | Ruled |
|---|---|
| D1 | Goes ahead after the tripwire review (asked for by name, as ADR-153 was) |
| D2 | A first: a small routed network behind west; a cable to the home network later |

D3 to D9 are open. Still no plan, branch or code.

## Stevie's answers, 2026-11-28 (asked ahead of an unattended run)

| # | Ruled |
|---|---|
| D3 | The eight decoys on east's own address stay until the personas are live, then go |
| D4 | The fake shell keeps typed commands escaped, 256 octets each, 200 a session, 90 days |
| D5 | `root`/`root` is taken on the third try |
| D6 | No real maker's name, page or artwork in the repository; a host's own file may name what it likes |
| D7 | The web persona announces Apache 2.4.49 |
| D8 | A touch, a taken bait or a read: one page per source and hour; the canary key used: at once |
| D9 | The same `cmd/honeypot`, a `personas:` list beside `decoys:`, every key optional, all off as shipped |
| Addresses | Default `10.99.13.0/29` and `fd00:dead:beef:13::/64`, "but allow it to also be configurable sort of like a dhcp range where you could allocate it on the same subnet as the host if desired" |
| Build | "Plan, then build, off": on a branch; nothing installed on east, no network made, until Stevie looks |

## Built, off (2026-12-01)

Plan `docs/battle-plans/S-DECOY-HOSTS-battle-plan.md`; branch `feat/decoy-hosts`, unmerged. Nothing is installed on east or west, and no network was made outside throwaway namespaces.

| Part | Where |
|---|---|
| `personas:` and `persona_net:` (D9), the address pool as a prefix or a range in `routed` or `host_subnet` mode | `cmd/honeypot/persona_config.go` |
| router, bastion and its fake shell (D4, D5), web (D7) | `persona_router.go`, `persona_bastion.go`, `fakeshell.go`, `persona_web.go` |
| the canary: made on the host, refused and reported by every service | `cmd/honeypot/canary.go`, `pkg/auth/canary.go` (`AUTH_CANARY_FILE`) |
| namespaces, links, routes, the egress table (P3) | `persona_net.go`, `honeypot persona-net` |
| accounts and units | `deploy/sysusers.d/unheaded.conf`, `unheaded-honeypot@.service`, `unheaded-honeypot-net@.service` |
| the personas' counters through the honeypot's `/metrics`, read as untrusted | `persona_relay.go` |
| alerts (D8) | `monitoring/prometheus/rules/decoys.yml`; a persona's touches and tries are the tripwire's own alerts |
| proof in a real kernel, 31 checks | `scripts/test-honeypot-personas.sh`, in the meta-gate and ci-local |

Found while building, not in the questions above:

1. A persona has no listener anyone should see, so its counters reach Prometheus through a file the honeypot re-exports; the file is untrusted input, like orb's feeds.
2. D8's "one page per source and hour" has nothing to group on: labels never carry an address. One mail per burst per alert, as for the tripwire.
3. The web persona answers on a small raw responder rather than `net/http`: Go's server refuses the -42013 encoding before any handler, and its error pages would give the decoy away. The router still uses `net/http` for its form and cookie; its error pages are the next thing a careful scanner would notice.
4. The bastion's `root`/`root` count is per source and stays taken after the third try: the password does not change between logins.

Later the same day: the router moved onto a raw responder too (`persona_router.go` may not import `net/http`, tested), so point 3 is closed and the router needs no row in the http-auth baseline.

Next, Stevie's: whether to merge; which persona first, on which host, in which address mode; and D3, removing east's own-address decoys once a persona is live.

## Live (2026-12-01, evening)

Stevie: "merge any working completed code into develop and proceed... I don't care which machine we start with". All three personas run on east, routed behind west (D2 A), IPv4 only: router 10.99.13.1, bastion 10.99.13.2, web 10.99.13.3, each as its own account (uids 952-954), no capability, no new privileges, its namespace's egress dropped. West routes the block through east's cable (runtime and netplan); east forwards IPv4 on that cable and on each persona's veth only, `ip_forward` stays 0 (a deliberate deviation from CIS 3.3.1, which reads only `ip_forward`). The web persona's canary hash is in `/etc/unheaded/auth/canary.sha256` on east and west. D3 done: east's eight own-address decoys are off, behind a self-reverting rehearsal (armed, checked, disarmed). Checked without a connection (ping and listening sockets), so nothing paged.

Found bringing them up, fixed: the network unit's mount sandboxing kept `ip netns add`'s bind mount inside the unit; the persona unit's umask hid its metrics file from the honeypot; `honeypot serve` refused, and would have exited at, zero decoys; `unheaded-watch` read `decoys: []` as a missing key.

Not yet: the canary is caught only by services built since this change and able to read the hash file. Containers on west see neither until they are rebuilt with the file mounted (`AUTH_CANARY_FILE`).

