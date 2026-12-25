<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-166: Events judged as they arrive: a level that shifts and stays is said once, with what changed

**Status:** Proposed (pitch, parked under ADR-112). In brainstorm between Stevie and Claude: round 1 answered 2026-12-25, a fresh-session brainstorm comes before any plan. Nothing is built, no plan exists. Once this ADR is final it gets a battle plan of its own.
**Date:** 2026-12-25
**Related:** ADR-116 (monitor the monitors: a signal that goes missing), ADR-100 (alert mail, one digest a day), ADR-117 (Prometheus stays until a native evaluator exists), ADR-123 (the log store), ADR-161 and ADR-162 (flows and latency from eBPF), ADR-155 (tracing by grant), ADR-147 (every service earns its place).

## The ask (Stevie, 2026-12-25)

While ADR-116's registry was being built, Stevie pointed at Riemann, the stream processor for monitoring events:

> "it provided incredibly beneficial alerting - more impressive than anything we currently have"

Asked how to take it up and which signals first:

> "Parked adr but needs to be ping pong brain stormed between you and I and rolled into a real detailed thorough battle plan once adr is finalized."

> "Literally everything eventually. HTTP response code rates, tcp/udp traffic are the highest value but cpu and memory are very telling indicators- runaway rapid volume fill is a strong indicator- use your imagination there is a lot of gain to that type of tight/microscopic observation of event streams"

Riemann itself is not an option: it is Clojure on the JVM, and no JVM runs here by ruling. This ADR is about what it does, built first-party.

## The terms

| Shape | What the series does | Usual cause | Wanted |
|---|---|---|---|
| Spike | up fast, down fast | a timer's job, a burst, a collection pause | seen, counted, not said |
| Level shift (step change) | up or down fast, then flat at a new level | a deploy, a leak that plateaus, a route change, a client that began to loop | said once, at the change |
| Ramp (drift) | slow and steady in one direction | growth, something never freed | said when its end is in sight (a disk that fills within N hours) |
| Variance change | the level holds, the spread does not: a flat line, or noise where there was none | a stuck exporter, a flapping link | said once |
| Share shift | the total holds, its parts do not: 5xx where there were 2xx | a bad release behind a balancer | said once |

The moment a series changes behaviour is a **change point**. What Riemann adds to finding it is how little reaches a person: one event at the transition, not one per evaluation.

## Riemann's parts, and what stands for each here today

| Riemann | What it does | Here today |
|---|---|---|
| events with `host`, `service`, `metric`, `state`, `ttl` | everything is an event in one stream | three separate roads: metrics scraped every 15 s into Prometheus and VictoriaMetrics, journal lines through Vector into ClickHouse and into counters, messages on Wotan. Nothing reads them as one stream |
| `where`, `by`, `smap` | pick events, split a stream by a field, reshape | PromQL selectors and `by`; Vector's remaps. Not composable across the three roads |
| `stable dt`, `runs n` | a state counts only after it held | `for:` on a rule. Present on every rule |
| `changed-state` | pass an event only at a transition | Alertmanager notifies at firing and at resolve; the mailer puts it in one digest a day (ADR-100) |
| `ewma`, `moving-time-window`, `ddt`, `rate` | a rolling baseline, a rate of change | PromQL `avg_over_time`, `rate`, `deriv`, `predict_linear`. Three of the rule files compare a series with its own past (outbound volume, log volume, disk fill time); the other rules, about 177 in all, hold a fixed number |
| the index, `expired` | the current state of every (host, service), and an event when one stops arriving | being built: ADR-116's registry and warden say what is missing |
| `rollup`, `throttle`, `coalesce` | many events become one message | Alertmanager's grouping; the digest |
| a config that is a program | a new check is a few lines | a rule file, a promtool test, a row in the policy file, a runbook link: four places for one check |

What is absent, in one line each:

1. **A series compared with its own normal.** A CPU that goes from 20 % to 60 % and stays there fires nothing: no threshold was crossed.
2. **Resolution below the scrape.** One sample every 15 s, judged every 15 s. A burst of 4,000 refused connections inside one interval is one number.
3. **Events that are not metrics.** A request, a flow, a login, a publish on the bus exists as a count by the time anything judges it; the single event, and the order of events, are gone.
4. **What changed.** Deploys are recorded in the Well (`deploy_history`), restarts in the journal, config changes on the bus. No alert names the one that came just before it.
5. **One place to write a check.**

## Proposal (a first sketch, to be torn apart)

Two layers. The first can be built on what exists; the second is the thing asked for.

### Layer 1: shift rows in the registry, as generated rules

A new form in `config/monitoring/expectations.yaml`: a series that should stay near its own normal.

```yaml
- signal: west/series/http-5xx-share-dashboard
  kind: series
  form: shift
  of: 'sum(rate(unheaded_http_requests_total{service="dashboard-backend",status=~"5.."}[5m])) / sum(rate(unheaded_http_requests_total{service="dashboard-backend"}[5m]))'
  baseline: {window: 7d, same_hour: true}   # the median of the same hour over a week
  shift: {factor: 3, floor: 0.01, both: false}
  hold: 10m
  absence: "one request in N to the dashboard now fails where almost none did: a release or a dependency broke"
```

The generator (ADR-116 Phase 2's) writes a recording rule for the baseline, a rule that fires when the short window leaves the band and holds, and a promtool test with a spike that must stay quiet and a step that must fire. The alert carries the old level and the new one. Limits: 15 s resolution, one more recording rule per row, a crude baseline.

### Layer 2: a stream engine of our own

One static Go binary (the name is for a Lore sitting), with nothing third-party in it:

| | |
|---|---|
| In | events, not samples: Wotan topics it subscribes to; flow and latency events from the eBPF collectors (ADR-161, ADR-162); Vector's stream of journal rows by a sink of its own; scraped samples as events for what has no finer source |
| Event | `{host, service, key, metric, time, tags}`, bounded in size and in tag count, validated at the door; a source is trusted for its own host and service only (by its Wotan identity) |
| State | one small fixed-size record per (stream, key): count, an exponentially weighted mean and variance, a change-point statistic, the current state and since when. Memory is bounded by a cap on keys per stream; over the cap the stream says so and judges the rest as one |
| Judging | per event, in order: is this a spike (back inside the band within `hold`), a shift (outside and stayed), a ramp (the slope's end in sight), a variance change, a share shift |
| Out | **transitions only**: `ok → shifted` with the level before and after, and `shifted → ok` or "this is the new normal" after a time; as a signed message on Wotan and as an alert to Alertmanager, so routing, the page cap and the digest stay where they are |
| What changed | at a transition it looks back a bounded time for a deploy, a restart, a config message or a grant on the same host or service and names the nearest |
| Its index | the current state of every key, with expiry: a key that stops arriving is an event too, which is ADR-116's absence seen from the stream's side |
| Checks | written once, as rows (the same registry) that name a stream, a method and how sensitive; no second place |
| Fails | it never blocks a producer; when it falls behind it drops, counts what it dropped, and says so as a signal of its own. It has no way to act on a host |

### Where to look first (Stevie's list, then more)

| Class | Streams |
|---|---|
| HTTP | the share of each status class per service and per route class; request rate per client class; latency level per operation; request size |
| TCP and UDP | new connections, resets, retransmits and refused connections per second by direction and peer class; bytes out per destination class (the exfiltration shape); a port that begins to listen or to be dialled; UDP volume per port; the conntrack table |
| DNS | queries per client, the NXDOMAIN share, the share answered by the block list, names never asked before per hour |
| Host | CPU and memory per host and per service (a service's memory one step higher after each deploy); memory pressure; context switches; open files; threads |
| Storage | **the rate of fill** per filesystem and per directory with a budget (a step in bytes written per second is the runaway, long before the level is high); inodes; the Well's WAL; ClickHouse parts |
| Identity | failed logins and issued tokens per source class; sessions open; MFA failures; a role that begins to be used |
| The Well | connections per role, commits, lock waits, statements slower than their own normal |
| The bus | publishes per topic, consumer lag, signature failures, a topic that appears |
| eBPF verdicts | drops and allows per rule; a rule that begins to match |
| The watchers themselves | the number of series (a label that exploded), scrape duration, rule evaluation time, alerts fired per hour, mails sent |
| Flat lines | any gauge that has not changed at all for longer than it ever did: a stuck exporter reads as health |
| Time | a step in clock offset |

## To settle (the brainstorm)

Round 1, served 2026-12-25. Answers go under "Stevie's answers" with their date; later rounds are added below.

| # | Question | Claude's opening position |
|---|---|---|
| B1 | What did Riemann give that is missed most: judging every event at once; streams composed in a few lines; the index with expiry; or how little it sent | all four matter; the order decides what is built first |
| B2 | Where the judging happens first: generated rules (layer 1), the engine (layer 2), or both in that order | both, layer 1 first: it teaches which shifts are worth saying before an engine is written for them |
| B3 | How a check is written: rows in the registry, a small stream language of our own, or rows that compile to such a language | rows. A language is a second product to secure and to document; an adopter who is not a programmer can copy a row |
| B4 | What a shift does when found: a line in the daily digest, a strip on the dashboard, a mail at once for some classes | digest and dashboard; at once only where it reads as intrusion (bytes out, a new listener), which the one-mail ruling already allows |
| B5 | The method: an EWMA band, CUSUM or Page-Hinkley for the change point, a seasonal baseline (same hour last week), or several per stream | to be argued with numbers from west's own history, not chosen by taste |
| B6 | When a shift becomes the new normal: after a fixed time, when a person says so, or never without a word | after a time, said once more as "now the normal"; a person can say it sooner |
| B7 | Cardinality: per route, per client, per flow would be millions of keys on a busy adopter | a cap per stream, a class instead of an address by default, and the finest grain only by a grant for a time (as tracing in ADR-155) |
| B8 | Privacy: an engine that sees every request and flow sees who talks to whom | it keeps levels and counts, never payload and never a raw address past the state record; say so in the threat model first |
| B9 | East: it has no Wotan by plan | a local engine with a local sink, or nothing on east until it has its uplink |
| B10 | Does this replace Prometheus's rules in time (ADR-117's native evaluator) | not decided here; if layer 2 works it is the obvious candidate, and that is a ruling of its own |
| B11 | What must be proven before it may tell a person anything: a replay of west's last months with the shifts that did happen | yes, and the three weeks of findings since 2026-12-04 are the first test set |
| B12 | Its name | Lore sitting |

## Not established

1. How many true level shifts west has had, and how many a first detector would have called: no replay has been run.
2. Whether Vector can feed a second sink at event rate without holding back the first; whether the eBPF collectors' events can be read by a second consumer.
3. What an engine costs in memory and CPU at west's event rate, and at an adopter's hundred times that.
4. Whether a seasonal baseline has enough history on a lab that is powered off most nights.
5. Whether "what changed" can be trusted: the nearest deploy is a suspect, not a cause.

## Stevie's answers, 2026-12-25 (round 1: B1 to B4)

| # | Answer | What it settles |
|---|---|---|
| B1 | All four, "and more": it "felt deeply wired into the architecture sort of like joints throughout the human skeletal system", and "how light weight it was for how efficient and powerful it was - it sets a high bar for how code in an environment should operate and perform bloat free 0 noise - config as code" | the bar: every event judged at once, checks in a few lines, one view of current state, little sent. Also two properties that are not features: it is part of the structure, not a tool beside it, and it is small for what it does. Both are requirements of this ADR |
| B2 | "Rules first, engine after" | layer 1 before layer 2 |
| B3 | Unsure. Puppet was liked "because you could break away from the puppet language and write ruby to fill in the gaps… maybe we do something similar". Riemann's configuration was hard to read and to edit: small edits were possible, a new check was mostly a copy of a similar one | not settled. Two findings: an escape hatch into real code is wanted, and the common case must be readable by someone who has not learned a language. Rows for the common case with a hatch beneath is the form that fits both; what the hatch is (Go compiled in, a small language, an MBC cartridge) is open |
| B4 | A section in the daily digest; mail at once if it looks like intrusion; a Kanban card per shift is "ok idea" | digest and the intrusion class; the card is a maybe |

And on the whole: "I feel like this is still a little too early to make any major design decisions- we may want to do a 0 context fresh session brainstorm at a later date before drafting the battle plan".

**So:** no further rounds for now. B5 to B12 stay open. Before a battle plan is drafted, one brainstorm in a fresh session that has read nothing but this ADR, so the sketch above is questioned by someone who did not write it.
