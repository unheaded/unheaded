<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-155: Tracing is off until a signed Wotan grant turns it on, for a while

**Status:** Proposed. A plan exists (`docs/battle-plans/S-TRACE-GRANT-battle-plan.md`), parked; no code. The one change on a host is T4: east's collector is stopped and disabled since 2026-11-27.
**Date:** 2026-11-27
**Related:** ADR-043 and `wiki/Wotan-Topic-Signing.md` (ML-DSA-65 signed topics), ADR-103 (service identities), ADR-147 (every service earns its place), ADR-150 (east and west as a pair), ADR-153 (east's tripwire).

## The ask (Stevie, 2026-11-27)

Asked what east's trace collector does, then to point it at west's Wotan, and then:

> "it's sort of something that should be off by default and only activated when some wotan packe/token is published enabling it"

## Today

`unheaded-trace-collector` runs all the time on both hosts, as its own account with `CAP_BPF`, `CAP_PERFMON` and `CAP_NET_ADMIN`. It holds an XDP and a TC program on one interface and six kprobes on `tcp_connect`, `tcp_sendmsg` and `tcp_recvmsg`, which time every TCP connection of every process: addresses and timing, never payload. On east it publishes to a Wotan that is not there, so all of it is thrown away; west's copy feeds the dashboard. A standing tap on every TCP socket is a standing privilege, used or not.

## Proposal

The collector starts **idle**: no BPF program loaded, no kprobe, only its Wotan subscription and its metrics. A **grant**, a message on a signed topic, turns tracing on for one host, for a bounded time; when the time is up, or on a revoke, it unloads everything and is idle again.

| | |
|---|---|
| Topic | `config.trace.grant` (under `config.`, so Wotan refuses it unless signed by a key in `topics.signing_keys`, ML-DSA-65) |
| Grant | `{host, scope, until, reason, id}`: `scope` is any of `latency`, `flow`, `packet` (the three programs); `until` at most `max_grant` ahead (24 h as shipped); `reason` free text, kept for the audit; `id` unique |
| Revoke | the same topic, `{host, revoke: id}` |
| The collector | checks the signature itself too (Wotan delivers it with the event), its own host, `until` in the future and within `max_grant`, an `id` not seen before (no replay); loads only the programs `scope` names; unloads at `until` with no message needed |
| Fails closed | Wotan down, a bad signature, an expired grant, a restart: idle. A restart forgets the grant on purpose; a new one is needed |
| Seen | every grant, revoke and expiry goes to the journal and to `audit.*`; a metric `trace_active{scope}` says what runs now, so an active tap is never silent |
| Default | idle on every host and for every adopter; a host's file can say `always_on: true` for a lab that wants the old behaviour, logged at start |

This is the least-privilege pattern of temporary access: the tap exists only while someone with the signing key asked for it, for a reason, and for a time.

## To settle (Stevie)

| # | Question | Recommendation |
|---|---|---|
| T1 | West as well, or east only | both: the same rule everywhere; the dashboard's live traces then appear only while granted |
| T2 | Who signs a grant | a new key of its own (`trace-grant`), not the config key, so the right to tap is separate from the right to change config |
| T3 | Longest grant | 24 h, renewable |
| T4 | East's collector until this is built | stop and disable it now: it taps every TCP socket and nothing receives the result |
| T5 | The earlier choice "point east at west's Wotan" | becomes part of this: east's collector gets its own identity (`trace-collector-east`, its own key, not west's) when it is built |

## Not established

1. Whether the dashboard copes with traces that come and go; it was built for a stream that is always there.
2. Whether the Wotan client delivers the signature to a subscriber of `config.*` today in the shape the collector needs (the wiki says it does since 2026-10-23).

## Stevie's answers, 2026-11-27

| # | Ruled |
|---|---|
| T1 | both hosts, the same rule |
| T2 | not a key of its own: "tied to loading the dashboard - if all those traces are going to wotan even if there were 50 people viewing the dashboard they would be seeing the same data". Reading: the grant is asked for by the dashboard while someone is viewing it (a lease renewed while viewers are there, one stream shared by every viewer), signed by the dashboard on behalf of a person whose role allows it |
| T3 | answered as a wider idea: an admin section with every control behind RBAC, and a settings page for the collector (on, off, an end time such as 8 hours, data to disk for retention or analysis). Written up as ADR-139's Addendum 4. Reading: a grant from that page lasts until the time the person sets; the dashboard's own lease is short and ends with the last viewer |
| T4 | stop and disable east's collector: done 2026-11-27 17:05Z; its scrape target removed (`711b8613`) |
| T5 | follows: east's own identity comes with the build |

Open until 2026-12-02 (answered below): the longest grant the settings page may set, and the key the dashboard signs grants with.

## Stevie's answers, 2026-12-02

| # | Ruled |
|---|---|
| Longest grant | 24 h, renewable: the settings page may set an end time at most 24 h ahead; keeping it longer is a renewal |
| The dashboard's key | its own key, held by `dashboard-backend` and enrolled in Wotan for `config.trace.*` only, "but also make sure no private keys are in Git repo": the key is made on the host (`unheaded-keygen`), never committed; checked 2026-12-02, no private key is tracked or in the history of any branch (`scripts/check-gitleaks.sh --history`: 41 known findings, none a key, none new) |

Nothing is open now. Still no plan, no branch, no code.
