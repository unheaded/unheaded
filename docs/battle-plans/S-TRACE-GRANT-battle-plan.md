<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-TRACE-GRANT BATTLE PLAN: 12 Phases, 286 Steps

**Date**: 2026-12-24
**Status**: Not to be executed. ADR-112's plan freeze holds and ADR-155 stays Proposed. Stevie asked on 2026-12-24 for this plan to be written so the work is ready the day the freeze lifts for it. Phase 0 re-reads the state before anything is built.
**Sprint**: S-TRACE-GRANT. ADR-155: the trace collector starts idle (no BPF program loaded, no kprobe, no capability); a signed Wotan message on `config.trace.grant` for one host, a scope and a time loads only what it names; expiry or a revoke unloads it; every grant is on record and visible while it runs.
**Prerequisite**: Stevie's word that lifts ADR-112's freeze for this plan; ADR-155 Accepted; develop clean but for `?? demos/doom/`; west's hold on; the baseline of "Known failures" below.
**Target**:
- On west and on east the collector's listener runs with no capability and no BPF object, and the tap unit is inactive, until a grant is live.
- A grant signed by the dashboard's own key, for this host, with a known scope, inside its time and not replayed, starts the tap with only the programs it names. At `until`, on a revoke, on a lost bus or a lost signer key, the tap is gone within seconds and the kernel holds nothing of it.
- A bad signature, another host's grant, an unknown scope, a stale or future grant, a flood, or an unreachable bus loads nothing, and each is counted by reason.
- Who asked, for what, until when and how it ended is a row in the Well; the same is a line on the dashboard and a metric while tracing is on.
- No alert pages for a host whose tracing is off. An alert does fire for a tap that runs with no live grant.
- FND-044 is closed on east by east's steps (Phase 10), which wait for Stevie.
**Estimated duration**: 5 nights of build and review (seven build agents, at most two beside each other), one evening on west with a day of soak, then one sitting with Stevie for east and its 7 hour check. Appendix C has the table.
**Agent strategy**: one coordinator, who alone runs anything as root, loads eBPF, merges, or touches a host. One build agent per phase 1 to 7, each in its own worktree, each followed by one fresh reviewer. Never a heavy run beside a reviewer (west ran out of memory on 2026-12-15).
**Commit cadence**: at every exit gate and every 5 steps; signed, or `--no-gpg-sign` when gpg is locked (said in the hand-off, re-signed before the push); files by name; never pushed.
**Stuck protocol**: skip after three times a step's estimate or two failed debug attempts; mark `[STUCK]` with what was tried, commit, go on with the next step that does not need it.

## Sources read

| Source | What it gave |
|---|---|
| `docs/adr/ADR-155-tracing-off-until-a-signed-grant.md` | the proposal, T1 to T5, the answers of 2026-11-27 and 2026-12-02, the two things "not established" |
| `docs/adr/ADR-112`, `ADR-139` Addendum 4, `ADR-INDEX.md` row 218 | the freeze; the admin section and the collector's settings page (Proposed, parked, nothing built); the index row still says "T1, T2, T4 ruled" and lacks 2026-12-02 |
| `docs/adr/ADR-144`, `docs/battle-plans/S-WATCH-TRUE-battle-plan.md`, FND-044 in `compliance/findings/register.yaml:2103` | item 1 (the collector's CPU) is fixed on west; "probe and collector ship together"; FND-044 waits on east and its verify line needs 6 hours of tracing |
| `docs/adr/ADR-147`, `wiki/Wotan-Topic-Signing.md`, `services/wotan/internal/signing/`, `pkg/wotansig`, `pkg/crypto/mlsig`, `pkg/wotan-client` | what is signed, how a key is enrolled per prefix, what a subscriber gets, what Wotan remembers |
| `docs/adr/ADR-103`, `configs/wotan.yaml`, `services/wotan/internal/api/repo_config_test.go` | identities, `topics.permissions` with `unlisted: deny`, the tests that hold the file |
| `docs/adr/ADR-165` | one implementation for a security decision, in `pkg/` |
| `cmd/trace-collector-go` (all non-test files), `deploy/systemd/unheaded-trace-collector.service`, `pkg/ebpf/loader.go`, `cmd/ebpf-loader`, `deploy/systemd/unheaded-hop.service` | what loads at start, how it attaches and detaches, the account and capabilities, `/health` and `/ready` |
| `cmd/dashboard-backend` (ingestor, routes, RBAC, `static/dashboard.js`, `jstest/`), `cmd/unheaded-cli/cmd/` | what reads trace data, what each panel shows with none, how a write route asks for a role, how a two-level CLI command is built |
| `monitoring/prometheus/rules/collector.yml`, `rules/logs.yml`, `observability/alerting/policy.yaml`, `config/monitoring/expectations.yaml`, `configs/health-sweep-west.targets`, both scrape configs | every rule and probe that looks at the collector |
| `db/migrations/` (022, 075, MANIFEST), `scripts/well/test-tyrin-audit.sh` | where an audit row lives and the fail-closed pattern |
| West, read only, 2026-12-24 06:45Z | the table below |

## State found (2026-12-24 06:45Z, develop `14a48116f`)

| # | Reading | Value |
|---|---|---|
| F1 | West's collector | active since 2026-12-23 14:03:01Z; `/health` 200 with `packet_marker`, `flow_tracker`, `latency_probe` loaded; `/ready` 200 |
| F2 | Its capabilities | `CapEff`, `CapPrm`, `CapAmb` all `000000c000001000`: CAP_NET_ADMIN, CAP_PERFMON, CAP_BPF, held for the life of the process |
| F3 | Its cost while tracing | 820 s of CPU in 16 h 42 m, 0.014 of a core; RSS 22 MB; cgroup `MemoryCurrent` 68 MB, peak 83 MB (the BPF maps are charged to the cgroup) |
| F4 | In the kernel | `ip -d link show br-unhe-data`: `xdpgeneric`, `prog/xdp id 147`; `tc qdisc show`: `noqueue` only, so flow-tracker is on a TCX link, not a clsact filter; `LATENCY_MAP` 64,705 entries, `FLOWS` 15,360 |
| F5 | What it attaches | one XDP program, one TC program, and eight kprobe functions on `tcp_sendmsg`, `tcp_recvmsg`, `tcp_v4_connect`, `inet_csk_accept` (`latency_kprobe.go:62`). The ADR says six |
| F6 | `/health` and `/ready` today | `/health` is 503 when an enabled program is not loaded (`health.go`); `/ready` is 503 until one event was processed. Idle would read as broken to the health sweep (`configs/health-sweep-west.targets:8`) and to Akira's ballot |
| F7 | Detach | `pkg/ebpf` detaches by closing link descriptors only (`loader.go:2738`). The netlink fallbacks of `attachXDP` and `attachTC` leave an attachment that outlives the process and that `Unload` does not remove |
| F8 | A mock in the live path | `runUnifiedMode` falls back to `NewMockBPFLoader()` when the native loader cannot be made (`main.go:642`); with packet-marker off the mock reports its programs loaded |
| F9 | Wotan's signing policy | `ValidatePrefix` refuses any signed prefix under `config.` (`policy.go:66`); a key in `topics.signing_keys` signs all of `config.*`. A key "for `config.trace.*` only" (ruling of 2026-12-02) cannot be enrolled today |
| F10 | What is signed | SHA-256 of `"wotan/topic-sig/v2"` ‖0‖ topic ‖0‖ sender ‖0‖ `signed_at` (int64 big-endian, ms) ‖ payload (`wotansig.go:71`); the public key travels with the event; no nonce, no key id |
| F11 | Replay | Wotan refuses a signature older or newer than 5 minutes and one it has seen (`signing.go:36`, `:141`), and forgets both at a restart. A subscriber's `VerifyEvent` keeps no state and judges no age. No non-test code calls `Message.VerifySignature` today |
| F12 | Delivery | `Message.Signed` and `VerifiedSender` are filled over gRPC and are nil over the HTTP polling fallback (`client.go:79`). A client not built `WithLiveStreams()` gets the topic's held history again on every connect (`stream_loop.go:38`); the collector's is such a client. Each topic has its own ring (`room.go:200`) |
| F13 | Permissions | `trace-collector` may subscribe to `alerts.critical` only; `dashboard-backend` publishes discovery, health reports and its logs only; neither has a `config.*` line (`configs/wotan.yaml:150-190`). `unheaded-cli` and `ebpf-collector` may publish `traces.*` |
| F14 | The dashboard | holds no signing key and publishes nothing but discovery, health and logs; the default for `/api/` writes admits the role `service` (`auth_bff.go:41`); nothing counts who is looking at trace panels (flows and latency are polled over HTTP); no page says "tracing is off" |
| F15 | The Well | highest migration 075 (076 is taken by a branch in flight); `audit_events` is in `unheaded_ops`, append-only, its hash chain safe for one writer process; the dashboard already logs in there as `ops_writer` |
| F16 | Alerts | `TraceCollectorDown` (`up == 0`, ticket by `policy.yaml:282`), `TraceCollectorHighLatency` (silent with no flushes), `LogSilence` (generic). `config/monitoring/expectations.yaml` has no line about the collector. Prometheus drops any series no rule or runbook reads (`gen-prom-keep-list.py`) |
| F17 | East | collector installed, an older build, stopped and disabled 2026-11-27 17:05Z (T4); east runs no Wotan (`DASHBOARD_WOTAN=absent`); Prometheus's target is gone (`711b8613`) but `config/victoria/scrape.yml:193` still lists it |
| F18 | Hop | `unheaded-hop` is active on west in the lab namespace, observe mode, its own account and loader. Not part of this plan |
| F19 | West's hold | `hold=true` |

## Rulings that already cover this plan

| From | Ruling | Used by |
|---|---|---|
| ADR-155 T1, 2026-11-27 | both hosts, the same rule | Phases 9 and 10 |
| ADR-155 T2, 2026-11-27 | no key of its own for a person; the dashboard asks while someone is viewing, a lease renewed while viewers are there, one stream for all of them, signed by the dashboard for a person whose role allows it | Phases 5 and 6 |
| ADR-155 T4, 2026-11-27 | east's collector stopped and disabled until this is built | F17; Phase 10 replaces "disabled" with "idle" |
| ADR-155, 2026-12-02 | longest grant 24 h, renewable | `TRACE_GRANT_MAX`, Phases 1 and 5 |
| ADR-155, 2026-12-02 | the dashboard's own key, held by `dashboard-backend`, enrolled in Wotan for `config.trace.*` only, made on the host, no private key in Git | Phase 2 (Wotan learns the sub-prefix), Steps 232 to 236 |
| ADR-139 Addendum 4, 2026-12-02 | the settings page, permissions from code, trace data to ClickHouse | not this plan; see "Out of scope" |
| ADR-112 | no plan runs under the freeze | Step 1 |
| ADR-103, FND-043 | one identity per service; `topics.permissions`, `unlisted: deny` | Phase 2 |
| ADR-147 | one Wotan client per process; signed prefixes with their own keys | Phases 2 to 5 |
| ADR-165 rule 1 | a security decision has one implementation, in `pkg/` | `pkg/tracegrant`, Step 49 |
| S-WATCH-TRUE, FND-044 | the collector and its objects ship from one commit | Steps 230, 238, 265, 267 |
| `wiki/Crypto-Policy.md` | new keys are ML-DSA-87; ML-DSA-65 is verified until 2027-06-30 | D14 |
| Series 12-10, ruling 3 | an agent merges after the whole suite with `-race` and every gate in a clean worktree; nothing is pushed | Phase 8 |
| Stevie, rollout of approved builds | roll on west with a backup and a rollback; east and anything that can lock him out wait for him | Phases 9 and 10 |
| Standing | one digest mail a day, only IDS/IPS intrusion mails at once; no Well, no write; no new outside package or tool; west's hold never changed; Claude commits, Stevie pushes | every phase |

## The ADR's questions, and where each is carried out

| # | Question | State in the ADR | Carried out by |
|---|---|---|---|
| T1 | west as well | ruled 2026-11-27: both | Phase 9 (west), Phase 10 (east) |
| T2 | who signs | ruled 2026-11-27: the dashboard, for a person whose role allows; lease while viewed | Phase 5 Steps 133 to 150 (keeper, routes, role); Phase 6 Steps 163 to 170 (the panels' heartbeat) |
| T3 | longest grant | answered 2026-11-27 as the wider admin idea (ADR-139 Addendum 4); 24 h renewable ruled 2026-12-02. How a timed grant is asked for before that page exists is the ADR writer's reading, not his word | **[DECIDE] D1**, Step 27 (`max_grant`), Steps 140 and 171 to 176 (API and CLI); Q1 |
| T4 | east until built | ruled and done 2026-11-27 | F17; Phase 10 (east goes from disabled to idle) |
| T5 | east points at west's Wotan | "follows: east's own identity comes with the build"; no word on the link itself | **[DECIDE] D2**, Steps 58 to 60 (the identity in Wotan's config), Step 80 (`TRACE_IDENTITY`), Steps 259 to 270; Q2 |
| NE1 | does the dashboard cope with traces that come and go | not established; read here: it shows waiting texts, frozen totals and old trend lines, and never says "off" (F14) | Phase 6 Steps 159 to 170 |
| NE2 | does a subscriber get the signature | read here: yes over gRPC, nil over HTTP polling (F12) | Steps 30 (refuse unsigned), 81, 207 |
| 12-02 | the dashboard's key, `config.trace.*` only | ruled; not possible in Wotan today (F9) | Phase 2 Steps 52 to 57; Q8 |

## The shape of it

Two units from one binary, one account (`unheaded-trace-collector`).

- **The listener** (`unheaded-trace-collector.service`, `trace-collector-go --mode listen`, the default mode): always up. No capability (`CapabilityBoundingSet=` empty), `bpf` and `perf_event_open` not in its system call filter. It holds the Wotan subscription to `config.trace.grant`, judges every message with `pkg/tracegrant`, keeps the state machine, serves `/health`, `/ready`, `/metrics` on 16671 as today, announces and reports health as today. When at least one grant is live it writes the signed messages of the live grants to `/run/unheaded-trace/lease.json` (its `RuntimeDirectory`, removed by systemd when it stops).
- **The tap** (`unheaded-trace-tap.service`, `--mode tap`): started by `unheaded-trace-tap.path` (`PathExists=/run/unheaded-trace/lease.json`), with CAP_BPF, CAP_PERFMON, CAP_NET_ADMIN. It reads the lease, judges each message again with the same package and the same public key, loads only the programs the live scopes name, publishes `traces.*`, and looks at the lease every second. No valid grant in it, the file gone, or a different set of scopes: it exits. Its exit is the unload: every attachment is a link held by that process (D4), so the kernel drops them with it. `RuntimeMaxSec=25h` is systemd's own bound.

**Why two units.** Asked honestly, "capabilities only while a grant is live":

| Way | What it gives | What it costs | Verdict |
|---|---|---|---|
| A. one process, effective set dropped when idle | a bug in idle code cannot call `bpf()` | the permitted set stays, so code run inside the process raises it again; `capset` must go back into the filter; per-thread in Go. Dropping the permitted set is one way: no grant could load again without a new exec | protects against accidents, not against a taken process |
| B. a small privileged loader that hands descriptors to an unprivileged collector | the long-lived process never has the capability | a second program holding the capability for good; descriptor passing through `pkg/ebpf`, which was not built for it; whether map reads work without CAP_BPF under `kernel.unprivileged_bpf_disabled=2` (west's value) is not measured | moves the standing privilege, does not end it |
| C. a separate unit started by the grant | the capability exists only in a process that exists only while a grant is live; systemd and the kernel enforce it, not the collector's own code; the part that parses messages from the network never has it | two units, a path unit, a lease file, the tap must judge the grant itself | **recommended (D3)** |

A taken listener can start the tap only with a message the dashboard really signed for this host and that is still inside its time, and can keep it past a revoke only until that grant's `until`. It cannot widen a scope or forge a time.

**The wire** is in Appendix D (fields, signed bytes, rules in order, the state machine). In short: a grant runs to its `until`; the dashboard publishes every live grant and every recent revoke again each 30 s, so a restarted collector or a restarted Wotan is right again within that; a grant older than 5 minutes on arrival is refused; turning off never needs freshness.

## Decisions taken unless Stevie says otherwise

My calls, not his rulings. Each is a `[DECIDE]` step and can be flipped by editing it before a run.

| # | Taken | Why | Override only if |
|---|---|---|---|
| D1 (T3) | `TRACE_GRANT_MAX` 24 h. A timed grant is asked through the dashboard's API and `unheaded-cli trace grant`; the settings page waits for ADR-139 | the ruling's number; the page is another parked ADR | he wants the page built here, or another bound |
| D2 (T5) | east's collector joins west's Wotan over the overlay as `trace-collector-east` with its own key | the ADR's recommendation; one bus, one dashboard line for both hosts | he wants east without a bus: then east is installed idle and stays idle (Step 257 names the steps skipped) |
| D3 | two units, the tap started by a path unit | table above | he prefers one process: Appendix D, "One process instead" |
| D4 | the tap attaches by link or not at all; the netlink fallbacks are refused in tap mode | F7: a netlink attachment survives the process, so "idle" would be a claim, not a fact | a kernel in use cannot make the links (Step 11) |
| D5 | a grant on arrival is at most `TRACE_GRANT_MAX_AGE` old (5 m); the issuer re-publishes live grants and recent revokes every `TRACE_GRANT_REASSERT` (30 s) | bounds a replay to minutes and to the grant's own life; makes restarts and a lost ring heal by themselves | never without a replacement for replay |
| D6 | after a restart the listener takes what the bus still holds or the next re-publication, if still valid; else idle. Nothing is kept on the collector's disk | a crash should not end an approved 8 hour capture without a word; the same checks apply. This departs from the ADR's line "a restart forgets the grant on purpose" | he wants the ADR's line: the listener subscribes live-only and refuses a grant whose `granted_at` is before its own start (one rule, one test, Step 36) |
| D7 | Wotan unreachable for `TRACE_BUS_LOSS_GRACE` (60 s) while tracing: unload | a tap nobody can revoke, whose output goes nowhere, should not run | never |
| D8 | the record: the collector writes each grant, refusal, revoke and expiry to the journal and counts it; the dashboard writes the Well (`trace_grants` and its append-only events, migration `NNN`). The ADR's `audit.*` topic is not built | `audit.` has no producer, no reader and no store today; a collector with a database login would be new ambient authority | he wants the bus topic as well |
| D9 | admin and operator may grant, as a logged-in person or with their own API key; the role `service` never; an observer's viewing starts nothing | "a person whose role allows it" | he names other roles |
| D10 | viewing grants `flow` and `latency`, for `TRACE_LEASE_TTL` (90 s) past the last heartbeat; `packet` needs a timed grant | per-packet events are the heaviest and the most detailed part | he wants packets by viewing too |
| D11 | both units run as the one existing account; identity and host name are settings (`TRACE_IDENTITY`, `TRACE_HOST`) | the tap trusts the signature, not the listener; the kernel refuses a trace of a process with more capabilities | a second account is wanted for the lease file |
| D12 | `TRACE_ALWAYS_ON=true` in the root-owned env file keeps the old behaviour for a lab; logged at start, a metric, an alert | the ADR's default row | never on west or east |
| D13 | the binary's default mode is `listen`; the Anamnesis ring reader needs `--mode anamnesis` and stays outside the grant | it loads nothing; it reads a ring another unit pinned | something starts it without a mode today (Step 74) |
| D14 | the grant key is ML-DSA-87 | new keys since S-CNSA-NOW; the ADR's "ML-DSA-65" predates it | never |
| D15 | a scope that fails to load does not stop the others; it shows as failed for the life of that tap | today's behaviour, made visible | he wants all or nothing |
| D16 | new alerts are `urgency: none`; `TraceTapWithoutGrant` is promoted to a ticket | one digest a day | Q9 |
| D17 | a revoke is published even when the Well is down; its row is written when the Well is back | turning off must always work | never |
| D18 | idle bars: listener under 0.005 of a core over 30 m, RSS under 30 MB, no BPF descriptor, `CapEff` 0; tap unit inactive | F3 is the tracing cost; idle must be clearly under it | Step 9 measures a different floor |

## Asks for Stevie

Four at a time, each with a recommendation. None blocks the build but Q8 (Phase 2 rests on it) and none is asked before the freeze lifts.

| Round | # | Question | Recommendation |
|---|---|---|---|
| 1 | Q1 | T3: timed grants by API and CLI now, the settings page with ADR-139 (D1)? | yes |
| 1 | Q2 | T5: east's collector on west's Wotan as `trace-collector-east` (D2)? It needs east to reach west's 18001 over the overlay | yes |
| 1 | Q3 | two units, so the capability exists only while a grant is live (D3), or one process that only stops loading? | two units |
| 1 | Q4 | after a restart: resume a still-valid grant (D6), or forget it as the ADR says? | resume |
| 2 | Q5 | who may turn tracing on: admin and operator; an observer sees "off" (D9)? | yes |
| 2 | Q6 | viewing gives `flow` and `latency`; `packet` only by a timed grant (D10)? | yes |
| 2 | Q7 | the ADR's `audit.*` topic: leave unbuilt, the journal and the Well carry the record (D8)? | leave |
| 2 | Q8 | Wotan: `config.trace.` becomes a signed prefix of its own, with its own keys, and the general `config.*` keys no longer sign it. Without this the ruling of 2026-12-02 cannot be true. It needs one Wotan restart on west | yes |
| 3 | Q9 | a tap running with no live grant: a ticket in the digest (D16), or a mail at once as an intrusion sign? | a ticket now; at once after a clean month |
| 3 | Q10 | `TRACE_ALWAYS_ON` stays for labs and is never set on west or east (D12)? | yes |
| 3 | Q11 | FND-044's verify line needs 6 hours of tracing: a 7 hour timed grant on east (Step 273), or a reworded line? | the grant |
| 3 | Q12 | `unheaded-cli`, `ebpf-collector` and the demo injector may publish `traces.*` as themselves, so a grant on the collector does not cover them. Tighten the permissions? | yes, as a finding of its own, after this plan |

## Preflight hypotheses

Phase 0 proves or disproves each before a line is written. A false one names the phase that leans on it.

| # | Hypothesis | Proved by | If false |
|---|---|---|---|
| H1 | develop holds no grant code: `git grep -l tracegrant` is empty, `config.trace` is in documents only | Step 2 | read what landed; this plan is amended first |
| H2 | the collector is as F1, F5, F6 say | Step 8 | Phase 3's steps are re-read against the code |
| H3 | the unit is as F2 says, three capabilities, one account | Step 8 | Phase 4 |
| H4 | on west every attachment is a link (XDP link, TCX, kprobe links) | Steps 10, 11 | D4 cannot hold on this kernel: Step 11's branch |
| H5 | Wotan refuses a signed prefix under `config.` (F9) | Step 12 | Phase 2 shrinks to configuration |
| H6 | a gRPC subscriber gets `Signed` and `VerifiedSender`; a polling one gets nil (F12) | Step 13 | Steps 30 and 81 |
| H7 | a client without `WithLiveStreams()` gets held history at connect; rings are per topic | Steps 13, 14 | D6 rests on re-publication alone, which is enough |
| H8 | Wotan's own replay check is 5 minutes and a seen set, forgotten at restart (F11) | Step 12 | Appendix D's rule 9 is re-read |
| H9 | the permissions are as F13 says, `mode: enforce`, `unlisted: deny` | Step 12 | Phase 2 |
| H10 | the dashboard is as F14 says | Step 15 | Phases 5 and 6 |
| H11 | the Well is as F15 says, and the coordinator has a free migration number | Step 17 | Step 129 waits for the number |
| H12 | the alerts and probes are as F6 and F16 say | Step 18 | Phase 7 |
| H13 | on west's systemd a path unit with `PathExists=` starts its service again while the file exists and leaves it stopped once the file is gone | Step 19 | Phase 4 uses a polkit rule for one unit and two verbs, as `deploy/polkit/61-unheaded-vor-refresh.rules` does |
| H14 | east is as F17 says | Step 258 (with Stevie) | Phase 10 |
| H15 | the collector logs under one line a minute, so `LogSilence` has no baseline for it today | Step 18 | Step 187 |

## Known failures baseline

On develop today, and allowed: `gosec` 27 findings; `pkg/cartridge` `TestLoad_VerifierBudget` as root; the meta-gate's `check-sbom-trend`. Everything else is green. Step 5 records it again as `TAG=baseline`; any other red found then is written into `$S/baseline.txt` before work starts, and a red not on that list later is this plan's.

Known noise: `HostOOMKill` at every suite run (`pkg/sandbox`'s two deliberate kills; ruled "leave it"). A `FAIL` that passes alone three times with `-count=3` is a flake: name it and go on.

## Out of scope

- The settings page and the admin section (ADR-139 Addendum 4), and trace data to disk (ClickHouse, 1 day). The API of Phase 5 is what that page will call.
- `unheaded-hop`, `unheaded-wire-compliance-xdp`, `cmd/ebpf-loader`, the UPC loaders: their own units and accounts, nothing folded in.
- Tightening who else may publish `traces.*` (Q12); the demo injector.
- The dashboard's flow and latency views per host beyond a `host` field and the selector's filter (Steps 115, 169, 271).
- ADR-144's parked items (the 50 ms flush tickers, bounding `INFLIGHT` and `SOCK_TRACE`).
- A new idea found while building becomes a parked `Proposed` ADR, never scope.

## Rules every build agent of this plan obeys

The coordinator's brief repeats them; they are the round's standing rules.

- Work only in the worktree named in the brief. No change to any live host: no `sudo`, no `ssh`, no `docker` start, stop, restart or exec that writes, nothing under `/etc`, `/usr`, `/srv`, `/var`. Read-only looks are fine. Never `docker exec` into a running `unheaded-*` container: `docker` works without sudo here and reaches the live Well. Read a script before running it.
- Never print or copy a value from `/etc/unheaded`. No credential, no real MAC address, nothing about the author's job, in any file.
- No new third-party dependency of any kind. If the work seems to need one, stop that part and say so.
- Tests first: every behaviour has a test that fails without it, proved by a mutant (break the code, see red, restore). Count the mutants in the report.
- No value another adopter may want to change is hard-coded: a key with a default, and a line in the wiki page that owns the service.
- Only the packages touched, never `./...`, `scripts/ci-local.sh` or the meta-gate, always inside `t` (below) and with `-p 2 -race`. Light gates when their subject is touched. A gate that needs root or the network is skipped and named.
- No shell text by heredoc. New files carry their neighbours' SPDX header. Dated records are never edited.
- Commit on the worktree's branch only, files by name, conventional subjects, the two trailer lines the brief gives. Never push, merge or rebase.
- Root tests, anything that loads eBPF, and every merge are the coordinator's (Appendix G).

## LEGEND

[B] bash · [V] verification · [D] debug · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes a host, names its undo · [TEST] written first, seen red · [DECIDE] my call with its reason · [STEVIE] his hands or his word · [DOC-UPDATE] records · [P] may run beside another [P] phase

```
R=${R:-$HOME/tmp/unheaded}                                     # the main checkout, develop
S=${XDG_STATE_HOME:-$HOME/.local/state}/unheaded/trace-grant   # records; never in the repo
T=${XDG_STATE_HOME:-$HOME/.local/state}/unheaded/tools         # q.sh
W=$HOME/tmp/wt/trace-grant                                     # integration worktree, branch feat/trace-grant
C=$HOME/tmp/wt/trace-grant-verify                              # clean detached worktree for the heavy run
A=$HOME/tmp/wt/tg                                              # build agents: $A-1 … $A-7, branches feat/tg-1 … feat/tg-7
TC=cmd/trace-collector-go
DB=cmd/dashboard-backend
BK=/var/backups/trace-grant                                    # west and east, root only
t() { systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M "$@"; }
heavy() { systemd-run --user --scope --quiet -p MemoryHigh=6G -p MemoryMax=7G -p MemorySwapMax=1G -p CPUWeight=20 -p IOWeight=20 env V_DIR=$S "$T/../run-verify.sh" "$C" "$1"; tail -30 "$S/$1.out"; }
```

A build agent's phase opens with the coordinator's `git worktree add` and closes with one fresh reviewer (Appendix B) and the coordinator's merge of that branch into `feat/trace-grant`, alone in its command. Nothing reaches develop before Phase 8.

---

## PHASE 0: PREFLIGHT (Steps 1-24)

**Goal**: the freeze is lifted for this plan, and "State found" and the fifteen hypotheses still hold. **Prerequisite**: none. **Time**: 90 minutes, 45 of them the baseline run. **Agent**: coordinator.

- [ ] **Step 1** [V]: the gate of the whole plan. `grep -n '^\*\*Status' $R/docs/adr/ADR-155-*.md; grep -n -i 'ADR-155\|S-TRACE-GRANT' $R/docs/adr/ADR-112-*.md ~/tmp/next.md | head`. ADR-155 reads Accepted and Stevie's word lifting the freeze for this plan is quoted in one of the two files. Not so → STOP. Nothing below runs, and nothing is asked of him on this plan's account.
- [ ] **Step 2** [B] ~1m: `mkdir -p $S && cd $R && git status --short && git log -1 --format='%h %G? %s' && git rev-list --count origin/develop..develop && git grep -l 'tracegrant' -- '*.go' | head -3; git grep -l 'config\.trace' -- ':!docs' ':!wiki' | head`. H1: the two greps are empty.
- [ ] **Step 3** [B]: gpg: `cd $R && git commit-tree -S 'HEAD^{tree}' -m probe </dev/null >/dev/null 2>&1 && echo GPG_OK || echo GPG_LOCKED`. Locked: commit with `--no-gpg-sign` and say so; do not stall.
- [ ] **Step 4** [B]: `~/tmp/west-hold/west-hold --status`. Expect `hold=true`. Never changed here.
- [ ] **Step 5** [B] ~45m: `git -C $R worktree add --detach $C develop && heavy baseline`
- [ ] **Step 6** [V]: `$S/baseline.out`: suite 0 FAIL; the reds are the three of "Known failures". Another red → its name into `$S/baseline.txt`; it is not this plan's, and it is first in the hand-off.
- [ ] **Step 7** [R] ~10m: ADR-155 whole, ADR-139 Addendum 4, and `git log --since=2026-12-24 --format='%h %s' -- docs/adr/ADR-155-* docs/adr/ADR-139-*`. Any ruling later than 2026-12-02 goes to `$S/rulings.txt`; one that contradicts a D or answers a Q is edited into this file's tables before Step 25.
- [ ] **Step 8** [B] ~2m: H2, H3. `systemctl show unheaded-trace-collector -p ActiveState -p MainPID -p ActiveEnterTimestamp -p MemoryCurrent -p CPUUsageNSec | tee $S/before.txt; curl -s -m 4 127.0.0.1:16671/health | tee -a $S/before.txt; curl -s -m 4 -o /dev/null -w ' ready=%{http_code}\n' 127.0.0.1:16671/ready | tee -a $S/before.txt; grep -E '^Cap(Eff|Prm|Amb)|^VmRSS' /proc/$(systemctl show -p MainPID --value unheaded-trace-collector)/status | tee -a $S/before.txt; ip -d link show br-unhe-data | grep -E 'xdp|prog' | tee -a $S/before.txt; tc qdisc show dev br-unhe-data | tee -a $S/before.txt; grep -c '^	{"tcp_' $R/$TC/latency_kprobe.go`
- [ ] **Step 9** [B] ~2m: the cost while tracing, for Appendix F's "before". `. $T/q.sh; q 'rate(process_cpu_seconds_total{job="trace-collector"}[30m])'; q 'avg_over_time(rate(process_cpu_seconds_total{job="trace-collector"}[30m])[7d:1h])'; q 'process_resident_memory_bytes{job="trace-collector"}'` to `$S/before.txt`.
- [ ] **Step 10** [S][B] ~2m: H4, how each program is attached. `sudo bpftool link show 2>/dev/null | grep -E -A1 'xdp|tcx|kprobe|perf_event' | tee $S/before-root.txt; sudo bpftool net show dev br-unhe-data | tee -a $S/before-root.txt; sudo grep -c -E 'tcp_sendmsg|tcp_recvmsg|tcp_v4_connect|inet_csk_accept' /sys/kernel/debug/kprobes/list | tee -a $S/before-root.txt`. `bpftool` is a cross-check here and in Phase 9, never something the code or a test needs.
- [ ] **Step 11** [V]: an XDP link and a TCX link on `br-unhe-data`, eight kprobe links. A netlink attachment found (`bpftool net` lists it and `link show` does not) → [D] read why the link failed (`journalctl -u unheaded-trace-collector -b 0 | grep -i -E 'attach|link'`); D4 then needs that fixed in Step 104 first, and this is written at the top of Phase 4's brief.
- [ ] **Step 12** [R] ~10m: H5, H8, H9. `sed -n 50,70p $R/services/wotan/internal/signing/policy.go; grep -n 'MaxSkew\|seen' $R/services/wotan/internal/signing/signing.go | head; sed -n 130,140p $R/configs/wotan.yaml; grep -n -A3 'dashboard-backend:\|trace-collector:' $R/configs/wotan.yaml | cut -c1-200`
- [ ] **Step 13** [R] ~5m: H6, H7. `sed -n 76,88p $R/pkg/wotan-client/client.go; sed -n 36,42p $R/pkg/wotan-client/stream_loop.go; grep -n 'WithLiveStreams\|NewWotanClient' $R/$TC/main.go $R/$DB/main.go; grep -rn 'VerifySignature(' $R/cmd $R/pkg $R/services --include=*.go | grep -v _test`
- [ ] **Step 14** [R] ~5m: how much history a topic's ring holds: `grep -n 'bufferSize' $R/services/wotan/internal/room/*.go | head; grep -n -i 'buffer' $R/configs/wotan.yaml | head`. Write the number and what 24 hours of re-publication every 30 s makes (2,880 messages a live grant) to `$S/ring.txt`. D6 does not lean on the ring holding a day: the newest copy is at most 30 s old.
- [ ] **Step 15** [R] ~15m: H10. `$DB/internal/ebpf/ingestor.go:209`, `$DB/internal/server/server.go:682-701`, `auth_bff.go:39-71`, `compliance_profile_switch.go:71-118`, `executor_proxy.go:80`, `vmqueries.go:223`, and in `static/dashboard.js` the lines Appendix H names; `$DB/jstest/latency.cjs`, `ebpf_inactive.cjs`.
- [ ] **Step 16** [R] ~5m: `$R/cmd/unheaded-cli/cmd/root.go:113-126`, `session.go:102-200`, `session_test.go:24`, `api.go:113-138`.
- [ ] **Step 17** [B] ~2m: H11. `ls $R/db/migrations | tail -4; tail -4 $R/db/migrations/MANIFEST; git -C $R branch -a --format='%(refname:short)' | head -40`. The coordinator fixes the number and writes it to `$S/migration-number.txt`. This file says `NNN` throughout.
- [ ] **Step 18** [R] ~10m: H12, H15. `$R/monitoring/prometheus/rules/collector.yml`, `rules/tests/collector_test.yml`, `rules/logs.yml:205-232`, `observability/alerting/policy.yaml:275-290`, `configs/health-sweep-west.targets`, `config/logging/sources.yaml:172,837`, `config/monitoring/expectations.yaml`; `journalctl -u unheaded-trace-collector --since -6h --no-pager | wc -l`.
- [ ] **Step 19** [S][B][LIVE] ~3m: H13, with transient units that leave nothing behind. `sudo mkdir -p /run/tg-lab && sudo systemd-run --unit=tg-lab --path-property=PathExists=/run/tg-lab/lease /bin/sleep 2 && sudo touch /run/tg-lab/lease && sleep 9 && journalctl -u tg-lab.service --since -15s --no-pager | grep -c Started; sudo rm /run/tg-lab/lease; sleep 4; systemctl is-active tg-lab.service; sudo systemctl stop tg-lab.path tg-lab.service 2>/dev/null; sudo rmdir /run/tg-lab; systemctl list-units 'tg-lab*' --no-legend | wc -l`. Undo: the last three commands.
- [ ] **Step 20** [V]: started at least three times while the file was there, `inactive` after it went, 0 units left. Not so → H13 is false: Phase 4's brief says "polkit, one unit, verbs start and stop" (the pattern of `deploy/polkit/61-unheaded-vor-refresh.rules`), and Steps 118, 120 and 121 are read that way.
- [ ] **Step 21** [B] ~1m: `git -C $R worktree add -b feat/trace-grant $W develop`
- [ ] **Step 22** [W] ~10m: `$S/preflight.md`: H1 to H15 (H14 "at Step 258"), each true or false with the line that shows it; F1 to F19 re-read, each "holds" or the new value.
- [ ] **Step 23** [DECIDE]: a false hypothesis takes the branch its row names. Two or more false among H5, H6, H9, H10 → the ground has moved: stop, re-read, amend this plan before any build agent starts. Override only on Stevie's word.
- [ ] **Step 24** [V]: **PHASE 0 EXIT GATE**: Step 1 holds; `$S/baseline.out`, `before.txt`, `before-root.txt`, `ring.txt`, `migration-number.txt`, `preflight.md` exist; `feat/trace-grant` exists at develop.

**Definition of done**: every step run or `[STUCK]` with its log; nothing on any host changed but Step 19's transient units, gone again.

## PHASE 1: THE GRANT'S ONE HOME, `pkg/tracegrant` (Steps 25-51)

**Goal**: one package decides whether a message turns tracing on for this host now, and keeps the table of live grants. No I/O but one file read and write; no Wotan, no eBPF, no clock of its own (the clock is passed in). **Prerequisite**: Phase 0. **Time**: one night. **Agent**: build agent 1, [P] with Phase 2. Appendix D is its specification, Appendix E its abuse list.

- [ ] **Step 25** [B]: coordinator: `git -C $R worktree add -b feat/tg-1 $A-1 feat/trace-grant`
- [ ] **Step 26** [R] ~15m: `pkg/wotansig/wotansig.go` whole; `pkg/crypto/mlsig/mlsig.go:200-230`; `pkg/wotan-client/client.go:60-90`; how `cmd/unheaded-auth/backchannel.go:42-72` bounds a seen set; a neighbour's SPDX header.
- [ ] **Step 27** [TEST] ~40m: `pkg/tracegrant/message_test.go`. `Parse(payload []byte) (Message, error)`: a grant and a revoke as Appendix D writes them round-trip; an unknown field, a missing field, `v` other than 1, a second JSON value after the first, a payload over 4 KiB, invalid UTF-8, an `id` that is not 32 lower-case hex, a `host` outside `^[a-z0-9][a-z0-9-]{0,62}$`, an empty or repeated or unsorted `scope`, a `reason` over 200 bytes or with a control character, `until` not after `granted_at`, `until - granted_at` over `Limits.MaxGrant` (24 h): each refused with its own reason constant. Seen red.
- [ ] **Step 28** [W] ~40m: `message.go`: the types, the reason constants (one list, used for the metric label), `Parse` with `json.Decoder` and `DisallowUnknownFields`. `t go test -race -count=1 -p 2 ./pkg/tracegrant/` green.
- [ ] **Step 29** [C]: commit.
- [ ] **Step 30** [TEST] ~40m: `verify_test.go`, keys made in the test with `mlsig`. `Verify(env Envelope, trust Trust, host string, now time.Time, lim Limits) (Message, Reason)` where `Envelope` is topic, sender, payload and `*wotansig.Signed`: a nil `Signed` → `unsigned` (H6: what a polling client delivers); a topic other than the package's constant → `topic`; a sender not in `trust.Signers` → `sender`; a key not in `trust.Keys` → `key`; a signature over other bytes (payload, topic, sender or `signed_at` changed by one bit) → `signature`; an ML-DSA-65 key after the policy's date → `signature` (through `mlsig`, not a second check here); `host` not ours → `other_host`; a scope this binary does not know → `unknown_scope`, the whole grant, never a part of it; a scope not in `lim.AllowedScopes` → `scope_not_allowed`. The cheap checks run before the signature: a test counts verifier calls. Seen red.
- [ ] **Step 31** [W] ~40m: `verify.go`, through `wotansig.VerifyEvent`. Green.
- [ ] **Step 32** [TEST] ~30m: time, with a fake clock: `signed_at` more than `MaxSkew` (30 s) ahead → `future`; `granted_at` after `signed_at + MaxSkew` → `future`; a grant older than `MaxAge` (5 m) → `stale`; `until` not after now → `expired`; `until` after `signed_at + MaxGrant` → `too_long`; a revoke of any age passes (turning off needs no freshness); each bound one millisecond either side. Seen red.
- [ ] **Step 33** [W] ~20m: green.
- [ ] **Step 34** [C]: commit.
- [ ] **Step 35** [TEST] ~40m: `table_test.go`. `Table.Apply(Message, env, now) Change`: a first grant → `Started` with its scopes; the same `id` and `until` again → `Duplicate`, no change; the same `id` with a later `until` → `Renewed`, never past `granted_at + MaxGrant`; an earlier `until` → `Shorter`, ignored; the same `id` with another scope or host or `granted_at` → `conflict`, refused; two live grants → `Scopes()` is their union and `Until()` the later; `Expire(now)` drops what is over and says which scopes go; expiry also by a monotonic bound, so a wall clock stepped back six hours (west's RTC, S-ROLL-CALL F4) does not lengthen a grant. Seen red.
- [ ] **Step 36** [TEST] ~40m: revokes: a revoke of a live `id` → `Ended{revoked}` and its scopes recomputed; the `id` is remembered until its `until` (an unknown `id`: for `MaxGrant`) and a later grant with it → `revoked`; a revoke before its grant arrives → the grant is refused when it comes; a revoke racing the expiry of the same `id`, in both orders → exactly one `Ended`, the second a counted no-op; a revoke for another host → `other_host`. And D6's override, off by default: with `Limits.NotBefore` set, a grant whose `granted_at` is earlier is `before_start`. Seen red.
- [ ] **Step 37** [W] ~60m: `table.go`, one mutex, no goroutine. Green with `-race`.
- [ ] **Step 38** [C]: commit.
- [ ] **Step 39** [TEST] ~30m: limits: more than `Limits.Rate` messages a second (20, burst 40) → `rate`, dropped before any signature check; more than `MaxActive` (16) live grants → `too_many`; the revoked memory holds at most 4,096 ids and forgets by `until`; when full, a revoke of a live `id` still ends it and an unknown one is `revoke_table_full`; 10,000 valid grants with new ids in a loop leave memory bounded (the test reads `len`). Seen red.
- [ ] **Step 40** [W] ~30m: green.
- [ ] **Step 41** [TEST] ~30m: `lease_test.go`. `WriteLease(path, []Envelope)` writes a temporary file in the same directory, mode 0600, and renames; `ReadLease(path, trust, host, now, lim)` verifies every envelope again and returns only what passes, with the reasons of the rest; a file with one bit changed, a truncated file, a file over 256 KiB, a symlink, a file not owned by the caller or readable by others: nothing returned, one reason; an empty list removes the file. Seen red.
- [ ] **Step 42** [W] ~30m: `lease.go`. Green.
- [ ] **Step 43** [B][V] ~5m: `cd $A-1 && gofmt -l pkg/tracegrant; go vet ./pkg/tracegrant/ && t go test -race -count=1 -p 2 ./pkg/tracegrant/ && scripts/check-spdx.sh && scripts/check-nosec-ratchet.sh`
- [ ] **Step 44** [C]: commit.
- [ ] **Step 45** [B] ~5m: `FuzzParse`, `FuzzVerify` (seeded with a valid envelope) and `FuzzReadLease`, 60 s each: `t go test ./pkg/tracegrant -run '^$' -fuzz '^FuzzParse$' -fuzztime 60s` and the two others. No crash; a found input becomes a table row.
- [ ] **Step 46** [B][V] ~30m: mutants, each in a copy (`go test -overlay` from the scratch directory), each seen red, restored: the sender check removed; the key check removed; the host compared case-blind; `MaxAge` not applied; `until` compared with `<=` turned `<`; the revoked memory skipped; the rate limit after the signature; `Renewed` allowed past `MaxGrant`; `ReadLease` trusting the file without verifying; unknown scope dropped instead of refusing. At least these ten, listed with their test in `$S/p1-mutants.txt`.
- [ ] **Step 47** [W] ~20m: `wiki/Trace-Grants.md`, new, the page that owns every setting of this plan: what a grant is, the fields, the rules in order, every limit with its key and default (Appendix D's table), in the wiki's terse style; a link from `wiki/_Sidebar.md` and `wiki/eBPF-Programs.md`.
- [ ] **Step 48** [C]: commit.
- [ ] **Step 49** [TEST][W] ~20m: ADR-165 rule 1, held by a test in the package: the literal `config.trace.grant` appears in Go code only as `tracegrant.Topic`, and no file outside `pkg/tracegrant` both names that constant and calls `wotansig.VerifyEvent` or `Message.VerifySignature`. Seen red on a planted second copy, then green; commit.
- [ ] **Step 50** [B] ~40m: one fresh reviewer, Appendix B, range `feat/trace-grant..feat/tg-1`, output `$S/review-1.md`. Medium and above fixed with a test seen red; a second reviewer only after a high.
- [ ] **Step 51** [V]: **PHASE 1 EXIT GATE**: Step 43's line green on the final commit; `$S/p1-mutants.txt` has ten or more rows, all red; the last review ends `VERDICT: ready`.

**Definition of done**: every row of Appendix E marked "P1" has a named test; no new module in `go.mod` (`git diff feat/trace-grant -- go.mod go.sum` empty); the report lists files, tests, mutants, gates.

## PHASE 2: WOTAN LEARNS `config.trace.` (Steps 52-72)

**Goal**: `config.trace.` is a signed prefix of its own. Its keys sign nothing else, the general `config.*` keys no longer sign it, and only the right identities may publish or read it. **Prerequisite**: Phase 0; Q8 answered yes, or taken on its recommendation by Stevie's standing word for this plan. **Time**: half a night. **Agent**: build agent 2, [P] with Phase 1.

- [ ] **Step 52** [B][R] ~15m: coordinator: `git -C $R worktree add -b feat/tg-2 $A-2 feat/trace-grant`. Then read `services/wotan/internal/signing/policy.go` and `policy_test.go:25-40`, `internal/api/topic_config.go:130-180,350-370`, `pkg/wotansig/keys.go`, `internal/api/repo_config_test.go`, `services/wotan/cmd/wotan/allowlist_test.go:60-175`, `scripts/wotan-host-config.py:40-112`.
- [ ] **Step 53** [TEST] ~30m: `policy_test.go`: `config.trace.` is a built-in prefix, present with no keys when no entry names it (so every publish there is refused until a key is enrolled); an entry `config.trace.` with key A: A verifies `config.trace.grant`, A does not verify `config.other`, a `signing_keys` key B does not verify `config.trace.grant` and still verifies `config.other`; `PrefixFor("config.trace.grant")` is `config.trace.`; an entry for bare `config.` is still refused, with the old message; the test that pinned `"config.sub."` as refused is rewritten with the reason in a comment. Seen red.
- [ ] **Step 54** [W] ~30m: `ValidatePrefix` admits a prefix under `config.` that is longer than `config.`; `config.trace.` joins `BuiltinPrefixes`. Green.
- [ ] **Step 55** [TEST] ~20m: `pkg/wotansig`: `TraceGrantKeyEnv = "TRACE_GRANT_SIGNING_KEY_FILE"` beside the other families (`keys.go:21-27`); `SignerFromEnv` on it; `RefuseUnsigned("config.trace.grant")` still refuses. Seen red.
- [ ] **Step 56** [W] ~20m: the constant. In `configs/wotan.yaml`, under `signed_prefixes`, `- prefix: "config.trace."` with `keys: []` and one comment line (the dashboard's grant key, ADR-155; `TRACE_GRANT_SIGNING_KEY_FILE`), so `wotan-host-config.py` fills it from a line `config.trace. <key>`. Run the script against a scratch keys file and a scratch out file: the line lands, `--check` exits 0.
- [ ] **Step 57** [C]: commit.
- [ ] **Step 58** [TEST] ~30m: `repo_config_test.go`: `dashboard-backend` may publish and subscribe `config.trace.grant` and nothing else under `config.`; `trace-collector` and `trace-collector-east` may subscribe it and publish nothing under `config.`; no other identity in the file may publish or subscribe anything under `config.trace.` (the test walks every entry, wildcards included); `trace-collector-east` is in `auto_approve` and has `trace-collector`'s lines with its own `logs.trace-collector-east.*`. Seen red.
- [ ] **Step 59** [W] ~20m: `configs/wotan.yaml`; `trace-collector-east` in `AUTH_ALLOW_CALLERS` at `docker-compose.yml:831` and `deploy/systemd/unheaded-wotan.service:52`; `allowlist_test.go` gains a short fixed list of identities that reach the code through a setting, not a literal (`trace-collector-east`), and checks them like the others.
- [ ] **Step 60** [B][V]: `cd $A-2 && t go test -race -count=1 -p 2 ./services/wotan/... ./pkg/wotansig/...` green.
- [ ] **Step 61** [TEST] ~40m: against an in-process Wotan built from the repository's file with a test key enrolled (the pattern of the package's existing server tests): `dashboard-backend` publishes a signed message on `config.trace.grant` → delivered to `trace-collector` over gRPC with `Signed` and `VerifiedSender == "dashboard-backend"`; signed by a `signing_keys` key → refused; unsigned → refused; the same signature twice → refused the second time; `trace-collector` publishing it → refused by permission; `timeguru` subscribing → refused. Seen red where it differs today.
- [ ] **Step 62** [W] ~20m: whatever Step 61 needs. Green.
- [ ] **Step 63** [TEST][B] ~15m: SIGHUP: a permissions change is applied; a change of the `config.trace.` keys is refused with the existing message (`topic_config.go:176`). Pinned, green.
- [ ] **Step 64** [B][V]: Step 60's line again; `gofmt -l`; `go vet`; `scripts/check-spdx.sh`; `scripts/check-compose-secrets.sh`; `scripts/check-systemd-units.sh`.
- [ ] **Step 65** [C]: commit.
- [ ] **Step 66** [B][V] ~20m: mutants: `config.trace.` out of the built-ins (a `signing_keys` key must then be refused by a test); longest-prefix order reversed; the permissions line for `dashboard-backend` widened to `config.*`; `trace-collector-east` out of `auto_approve`. Each red; `$S/p2-mutants.txt`.
- [ ] **Step 67** [W] ~20m: `wiki/Wotan-Topic-Signing.md`: the prefix in the table of signed prefixes, the enrolment line, a rotation with two lines for one prefix, and that a Wotan restart is needed. The checked-in file keeps `keys: []`.
- [ ] **Step 68** [C]: commit.
- [ ] **Step 69** [B] ~30m: one fresh reviewer, Appendix B, range `feat/trace-grant..feat/tg-2`, `$S/review-2.md`.
- [ ] **Step 70** [D]: medium and above fixed with tests; Step 64 again.
- [ ] **Step 71** [B]: a second reviewer only after a high.
- [ ] **Step 72** [V]: **PHASE 2 EXIT GATE**: Step 64 green on the final commit; four mutants red; `VERDICT: ready`; `git diff feat/trace-grant -- configs/wotan.yaml | grep -c '^+.*keys: \[[^]]'` is 0 (no key in the checked-in file).

**Definition of done**: a key for trace grants can be enrolled and signs nothing else; nothing on west changed; the host copy on west is now behind the repository's file until Step 234, which `wotan-host-config.py --check` will say (exit 4) and which is expected.

## PHASE 3: THE LISTENER (Steps 73-100)

**Goal**: `trace-collector-go` in its default mode loads nothing and holds no BPF object. It hears grants, judges them with `pkg/tracegrant`, keeps the state machine, writes the lease, and tells the truth on `/health`, `/ready`, `/metrics` and in the journal. **Prerequisite**: Phases 1 and 2 merged into `feat/trace-grant`. **Time**: one night. **Agent**: build agent 3.

- [ ] **Step 73** [B][C]: coordinator, each merge alone in its command: `cd $W && git merge --no-ff --no-edit feat/tg-1`, then `git merge --no-ff --no-edit feat/tg-2`, then `t go test -race -count=1 -p 2 ./pkg/tracegrant/ ./pkg/wotansig/... ./services/wotan/...`, then `git -C $R worktree add -b feat/tg-3 $A-3 feat/trace-grant`.
- [ ] **Step 74** [R][DECIDE] ~20m: `$TC/main.go` whole, `health.go`, `wotan_helper_test.go`, `listen_test.go`. D13: `grep -rn 'trace-collector-go' deploy scripts docker Makefile nixos | grep -v -- '--unified'`: nothing starts the binary without a mode today. Something does → it gets `--mode anamnesis` in this phase and is named in the report. Override only if that caller is a live unit on a host: then stop and ask.
- [ ] **Step 75** [TEST] ~30m: modes: no flag → `listen`; `--mode listen|tap|anamnesis`; any other value → one line on stderr, exit 2; `--unified` → exit 2 with "use --mode tap; tracing is off until a grant (ADR-155)", so a new binary under an old unit fails loudly and never traces by default. Seen red.
- [ ] **Step 76** [W] ~30m: the mode switch in `main()`; `cmdline.Spec` examples. Green.
- [ ] **Step 77** [TEST] ~40m: the listener holds nothing: with recording fakes for the loader constructors, a whole listener life (start, a grant, its end, stop) calls neither `NewNativeBPFLoader` nor `LoadLatencyKprobes`; `bpfDescriptors(dir)` counts entries of a `/proc/self/fdinfo`-shaped directory that carry `prog_type:`, `map_type:`, `link_type:` or `btf_id:` (fixtures: none, one of each, an unreadable entry) and the real directory gives 0 in the test process; the gauge `unheaded_trace_bpf_descriptors` shows it. Seen red.
- [ ] **Step 78** [W] ~30m: green.
- [ ] **Step 79** [C]: commit.
- [ ] **Step 80** [TEST] ~40m: against an in-process Wotan with a test key: a valid grant for this host → state `loading`, `lease.json` written, and `tracegrant.ReadLease` on it returns that grant; identity and host come from `TRACE_IDENTITY` (default `trace-collector`) and `TRACE_HOST` (default `healthreport.HostName()`); the trusted keys from `TRACE_GRANT_PUBKEY_FILES`, the allowed signers from `TRACE_GRANT_SIGNERS` (default `dashboard-backend`), the allowed scopes from `TRACE_SCOPES_ALLOWED` (default all three). Seen red.
- [ ] **Step 81** [TEST] ~40m: every refusal of Appendix D counted once in `unheaded_trace_grant_refused_total{reason}` and nothing written: unsigned (the message arrives through the HTTP polling path, `Signed == nil`), sender, key, signature, other host (counted, no warning line: normal on a bus two hosts share), unknown scope, scope not allowed here, stale, future, expired, too long, malformed, oversized, rate. Seen red.
- [ ] **Step 82** [W] ~90m: `listen.go`: one subscription through the process's one Wotan client, the loop, the lease writer. Green with `-race`.
- [ ] **Step 83** [C]: commit.
- [ ] **Step 84** [TEST] ~60m: the state machine of Appendix D with a fake tap (a goroutine that writes and removes `status.json`): idle → loading → tracing when the status names every scope; no status inside `TRACE_LOAD_TIMEOUT` (20 s) → lease withdrawn, idle, `load_failed`, no new try for `TRACE_LOAD_BACKOFF` (60 s); one scope `failed` → tracing with that scope shown failed (D15); the last grant ends → lease removed → `unloading` → idle only once the status file is gone; a second grant with another scope → the lease is rewritten; more than `TRACE_TAP_MAX_RESTARTS` (5) tap starts in 10 minutes → lease withdrawn, `tap_failed`; a revoke racing the expiry → one "ended" line. Seen red.
- [ ] **Step 85** [W] ~90m: `state.go`. Green.
- [ ] **Step 86** [TEST] ~40m: the bus and restarts, fake clock: the stream down for `TRACE_BUS_LOSS_GRACE` (60 s) while tracing → lease removed, reason `bus_lost` (D7); the stream back and a re-publication → tracing again; a new listener whose topic history holds a grant signed 20 s ago → tracing (D6); history holding the grant and then its revoke → idle; history holding only a grant signed 6 minutes ago → `stale`, idle; with `TRACE_GRANT_FORGET_ON_RESTART=true` (D6's override) the 20 s old grant is `before_start`. Seen red.
- [ ] **Step 87** [W] ~40m: green.
- [ ] **Step 88** [C]: commit.
- [ ] **Step 89** [TEST] ~40m: keys: the trusted files are read again every `TRACE_GRANT_KEY_RELOAD` (30 s); a key removed while its grant is live → that grant dropped with `key_untrusted`, lease rewritten or removed; two keys trusted and the re-publication signed by the new one → no gap; no readable key at start → the listener runs, refuses everything with `no_trusted_key`, and `/ready` says so; a key file that is group-writable or not a public key → not trusted, one line. Seen red.
- [ ] **Step 90** [W] ~30m: green.
- [ ] **Step 91** [TEST] ~30m: `/health` is 200 in idle, loading and tracing, with `"trace":{"state","scopes","until","grants":[{"id","kind","until"}]}` and `wotan_connected` (F6: idle is healthy, and the health sweep and Akira's ballot read this); `/ready` is 200 once the grant topic is subscribed and one key is trusted, else 503 with the reason; `TRACE_ALWAYS_ON=true` shows as state `always_on` and is one warning line at start. Seen red.
- [ ] **Step 92** [W] ~30m: `health.go`. The old rule "503 unless every enabled program is loaded" moves to the tap's own status. Green.
- [ ] **Step 93** [TEST] ~30m: metrics: `unheaded_trace_state{state}`, `unheaded_trace_active{scope}`, `unheaded_trace_grant_until_timestamp_seconds`, `unheaded_trace_grant_info{grant,kind}` (the first 8 hex of the id, never a person), `unheaded_trace_grants_total{result}`, `unheaded_trace_always_on`, `unheaded_trace_tap_starts_total`; `/metrics/tap` answers 200 with an empty body when no tap runs and the tap's exposition when one does (fetched from `TRACE_TAP_METRICS_ADDR`, 2 s, at most 4 MiB, never an error to the scraper). Seen red.
- [ ] **Step 94** [W] ~40m: green.
- [ ] **Step 95** [TEST] ~30m: the journal, one JSON line an event: `event` (`trace_grant_started|renewed|refused|revoked|expired|unloaded`), `grant`, `by`, `scope`, `until`, `reason`, `cause`; renewals log the first and a count at the end; refusals at most one line a reason a minute; no byte of a refused payload in a line; `by` and `reason` are escaped by zerolog and cut at their limits. Seen red.
- [ ] **Step 96** [W][C] ~30m: green; commit.
- [ ] **Step 97** [B][V] ~40m: `cd $A-3 && gofmt -l $TC; go vet ./$TC/ && t go test -race -count=1 -p 2 ./$TC/ ./pkg/tracegrant/`. Mutants, each red: a refused grant still writes the lease; `other_host` accepted; the bus-loss timer never fires; `/health` 503 in idle; the key reload skipped; `/metrics/tap` unbounded; the lease left behind on stop. `$S/p3-mutants.txt`.
- [ ] **Step 98** [W][C] ~20m: `wiki/Trace-Grants.md` (the listener's keys and defaults, the states, the metrics); `scripts/gen-man.sh --write`; `scripts/check-version-flag.sh`; `scripts/check-spdx.sh`; commit.
- [ ] **Step 99** [B] ~40m: one fresh reviewer, Appendix B, range `feat/trace-grant..feat/tg-3`, `$S/review-3.md`; medium and above fixed with tests; a second reviewer only after a high.
- [ ] **Step 100** [V]: **PHASE 3 EXIT GATE**: Step 97 green on the final commit; seven mutants red; `VERDICT: ready`; `go list -deps ./$TC/ | grep -c cilium` is what it was on develop (the listener shares the binary; that it never calls the loader is Step 77's test).

**Definition of done**: every row of Appendix E marked "P3" has a named test; no listener code path reaches `pkg/ebpf`'s loader; the unit file is untouched (Phase 4's).

## PHASE 4: THE TAP AND THE UNITS (Steps 101-128)

**Goal**: the tap loads only what a verified lease names, by link only, and is gone when the lease is. Three unit files give the listener nothing and the tap its three capabilities. **Prerequisite**: Phase 3 merged. **Time**: one night, plus 30 minutes of the coordinator as root. **Agent**: build agent 4; the coordinator for Step 126.

- [ ] **Step 101** [B][C]: coordinator: `cd $W && git merge --no-ff --no-edit feat/tg-3`, then `git -C $R worktree add -b feat/tg-4 $A-4 feat/trace-grant`.
- [ ] **Step 102** [R] ~30m: `pkg/ebpf/loader.go:2645-2800` (attach, detach), `:2803-2900` and `:3043-3120` (the link paths and their netlink fallbacks), `:3311-3440` (kprobes); `$TC/main.go:598-890`, `latency_kprobe.go`, `loader_native.go`; the unit and `deploy/systemd/unheaded-hop.service` for the `RuntimeDirectory` pattern; `scripts/check-unit-*.sh`; `nixos/modules/services/trace-collector.nix`; Step 11's and Step 20's results.
- [ ] **Step 103** [TEST] ~40m: `pkg/ebpf`: with `LoaderConfig.LinkOnly`, `attachXDP` and `attachTC` return `ErrLinkRequired` when the link cannot be made and never reach the netlink functions (a seam the test can count); without it, behaviour is unchanged (the other loaders' tests stay green); a comment table in the test says for each attach path whether the kernel drops it when the descriptor closes. Seen red.
- [ ] **Step 104** [W] ~40m: the option. Green: `t go test -race -count=1 -p 2 ./pkg/ebpf/`.
- [ ] **Step 105** [TEST] ~20m: F8: in tap mode a native loader that cannot be made is an error and exit 1 with one line; `NewMockBPFLoader` is referenced from no non-test file (a test greps the package). Seen red.
- [ ] **Step 106** [W] ~30m: the mock moves to a `_test.go` file; the fallback goes. Green.
- [ ] **Step 107** [C]: commit.
- [ ] **Step 108** [TEST] ~40m: start, with a recording loader: a lease with one valid grant → its scopes; a lease whose every envelope fails `ReadLease` → exit 0, nothing loaded, one line with the reasons; no lease file → exit 0, nothing loaded; `TRACE_ALWAYS_ON=true` (the tap reads it from its own root-owned env file, never from the listener) → the scopes of `TRACE_ALWAYS_ON_SCOPE`, one warning line; `TRACE_ALWAYS_ON` unset and a file named `always-on` beside the lease → nothing. Seen red.
- [ ] **Step 109** [W] ~40m: `tap.go`. Green.
- [ ] **Step 110** [TEST] ~40m: only what is named: scope `latency` → `LoadLatencyKprobes` once and no `Load` of packet-marker or flow-tracker, no interface touched; `flow` → flow-tracker only; `packet` → packet-marker only; all three → today's set; the three `--enable-*` flags are gone and `TRACE_SCOPES_ALLOWED` is the host's cap; with `packet` not loaded the ring-buffer refusal of today does not apply. Seen red.
- [ ] **Step 111** [W] ~90m: `runUnifiedMode` becomes three scope runners called from the tap, each with its own readers; nothing else in the pipeline changes. Green.
- [ ] **Step 112** [C]: commit.
- [ ] **Step 113** [TEST] ~40m: the watch, every `TRACE_LEASE_POLL` (1 s), fake clock: the file gone → the context is cancelled inside two polls; every grant over, by the wall clock or by the monotonic bound → exit; the union of scopes differs from what is loaded → exit 0 with "scope changed" (the path unit starts the tap again while the lease exists); one bit of the file changed → exit; the trusted key gone → exit. Seen red.
- [ ] **Step 114** [W] ~40m: green.
- [ ] **Step 115** [TEST] ~30m: `status.json` in the tap's own runtime directory, written by rename: pid, start time, the grant ids, each scope `attached` or `failed: <why>`; removed on every exit path; stopping order: readers stop, links close, the publisher flushes for at most 2 s, exit. Every `traces.*` payload carries `host` (`TRACE_HOST`). Seen red.
- [ ] **Step 116** [W][C] ~40m: green; commit.
- [ ] **Step 117** [TEST][W] ~30m: the tap's `/metrics` and `/health` listen on `TRACE_TAP_METRICS_ADDR` (default `127.0.0.1:16670`); an address off loopback is refused at start; `/health` there keeps today's rule (503 when a wanted scope is not attached). Seen red, then green.
- [ ] **Step 118** [W] ~60m: `deploy/systemd/`: `unheaded-trace-collector.service` rewritten for the listener (`--mode listen`; `CapabilityBoundingSet=` and `AmbientCapabilities=` empty; the two `SystemCallFilter=bpf perf_event_open` words gone; `RuntimeDirectory=unheaded-trace`, mode 0750; `ReadOnlyPaths=` for the public key; ceilings kept); `unheaded-trace-tap.service` (`--mode tap`; the three capabilities; `bpf perf_event_open` let back; `RuntimeDirectory=unheaded-trace-tap`; `Restart=no`; `RuntimeMaxSec=25h`; `StartLimitIntervalSec=600`, `StartLimitBurst=20`; `MemoryMax=512M`, `GOMEMLIMIT`; the same hardening lines); `unheaded-trace-tap.path` (`PathExists=/run/unheaded-trace/lease.json`, `WantedBy=paths.target`). Each header says what it is, the install lines, and that binary and objects come from one commit. `deploy/systemd/README.md` rows; the nix module.
- [ ] **Step 119** [B][V] ~5m: `cd $A-4 && scripts/check-systemd-units.sh && scripts/check-unit-ceilings.sh && scripts/check-unit-flags.sh && scripts/check-unit-start-limits.sh && scripts/check-unit-binaries.sh; for u in unheaded-trace-collector.service unheaded-trace-tap.service unheaded-trace-tap.path; do systemd-analyze verify --user=false deploy/systemd/$u 2>&1 | tail -2; done`. A gate that needs root is skipped and named.
- [ ] **Step 120** [D]: H13 false (Step 20) → no path unit: a polkit rule `deploy/polkit/62-unheaded-trace-tap.rules` (the account `unheaded-trace-collector`, the unit `unheaded-trace-tap.service`, the verbs `start` and `stop`, nothing else), and the listener runs `systemctl start|stop` for it; the tests of Step 84 use a fake of that call.
- [ ] **Step 121** [TEST][W] ~30m: a Go test reads the three unit files: the listener's has no `CAP_` word and no `bpf` in a filter line; the tap's has exactly the three capabilities; the path unit's path is the code's default lease path and the tap's `--lease` default (one fact, held to it by the test). Seen red on a planted capability, green.
- [ ] **Step 122** [C]: commit.
- [ ] **Step 123** [W] ~60m: the root tests of Appendix G (R1 to R6) in `$TC/tap_root_test.go`: each skips with "needs root (CAP_BPF)" unless root, so `scripts/test-go-root.sh` finds the package; each fails, never skips, when root and an object is missing.
- [ ] **Step 124** [B][V] ~10m: `cd $A-4 && gofmt -l $TC pkg/ebpf; go vet ./$TC/ ./pkg/ebpf/ && t go test -race -count=1 -p 2 ./$TC/ ./pkg/ebpf/ ./pkg/tracegrant/`; the root tests show as skipped.
- [ ] **Step 125** [B][V][W][C] ~40m: mutants, each red: `LinkOnly` ignored; the lease not verified by the tap; a scope loaded that no grant names; the watch never cancels; the status file left behind; a non-loopback tap address accepted; the mock reachable again. `$S/p4-mutants.txt`. Then `wiki/eBPF-Programs.md` and `wiki/Systemd-Units.md` rows for the two units, `scripts/gen-man.sh --write`, `scripts/check-spdx.sh`; commit.
- [ ] **Step 126** [S][B] ~30m: coordinator, nothing heavy beside it: Appendix G's R1 to R6 on `feat/tg-4`, output `$S/root-4.txt`.
- [ ] **Step 127** [B] ~40m: one fresh reviewer, Appendix B, range `feat/trace-grant..feat/tg-4`, `$S/review-4.md`; medium and above fixed with tests, Step 126 again if the tap changed; a second reviewer only after a high.
- [ ] **Step 128** [V]: **PHASE 4 EXIT GATE**: Step 124 green on the final commit; R1 to R6 pass in `$S/root-4.txt`; seven mutants red; `VERDICT: ready`.

**Definition of done**: every row of Appendix E marked "P4" has a named test; the eBPF objects are byte-for-byte what develop builds (`git diff feat/trace-grant -- ebpf/` empty), so the instruction baseline does not move.

## PHASE 5: THE ISSUER, IN THE DASHBOARD, AND ITS RECORD IN THE WELL (Steps 129-158)

**Goal**: `dashboard-backend` grants on a person's behalf: it checks the role, writes the row, signs with its own key, publishes, re-publishes, ends. **Prerequisite**: Step 73 done (Phases 1 and 2 in `feat/trace-grant`); `$S/migration-number.txt`. **Time**: one night. **Agent**: build agent 5, [P] with Phases 3 and 4 (no file in common).

- [ ] **Step 129** [B]: coordinator: `test -s $S/migration-number.txt && git -C $R worktree add -b feat/tg-5 $A-5 feat/trace-grant`. No number yet → this phase waits; nothing else does.
- [ ] **Step 130** [R] ~30m: `$DB/internal/server/compliance_profile_switch.go` and `executor_proxy.go:60-100` (a write route that names its actor), `auth_bff.go`, `$DB/main.go:410-440` (the one Wotan client, built `WithLiveStreams`), `cmd/alert-mailer/critical.go:270-420` (a producer that signs), `db/migrations/075_config_tyrin_verdict_audit.sql`, `022_ops_audit_events_one_taxonomy.sql`, `scripts/well/test-tyrin-audit.sh` (read it before running it: it must start its own throwaway container and never reach `unheaded-postgres`), `docker-compose.yml:1054-1110`. The `unheaded-erda` skill reads the table design of Step 132 before it is written.
- [ ] **Step 131** [TEST] ~40m: `scripts/well/test-trace-grants.sh`, on the model: in a throwaway Postgres, after the migration, `unheaded_ops.trace_grants` (id, host, scope, kind `lease|timed`, reason, granted_by, granted_role, auth_method, granted_at, until, ended_at, end_cause, ended_by, origin `issued|observed`) and `trace_grant_events` exist; `ops_writer` may insert and update a grant and may not delete one; an insert, and an update that sets `ended_at`, each write one event row in the same transaction by trigger; an update or delete of an event row is refused; an `until` more than 24 h after `granted_at` is refused by a check; the reader role may select and nothing else. Seen red (no migration).
- [ ] **Step 132** [W] ~40m: `db/migrations/NNN_ops_trace_grants.sql` and its `MANIFEST` line (`unheaded_ops NNN_ops_trace_grants.sql`). Green: the proof script, `scripts/check-well-migrations.sh`, `scripts/check-well-lint.sh`. D8: `audit_events` gets no row from here (its chain is safe for one writer process, F15).
- [ ] **Step 133** [TEST] ~60m: `$DB/internal/tracegrants/keeper_test.go`, fake clock, fake store, fake publisher: `Issue` writes the row and then publishes, and when the store fails publishes nothing and returns the error (no Well, no grant); every `TRACE_GRANT_REASSERT` (30 s) each live grant is published again with a new `signed_at`; at `until` the row ends `expired` and nothing more is published for it; one viewer lease a host however many viewers (the second viewer makes no grant); a lease's `until` moves to now + `TRACE_LEASE_TTL` (90 s) at each tick while a heartbeat is younger than `TRACE_VIEWER_IDLE` (45 s), never past `granted_at` + 24 h, where it ends and a new lease starts with a new id; a lease's scope is the union of what its viewers asked, without `packet` (D10). Seen red.
- [ ] **Step 134** [W] ~90m: `keeper.go`, `store.go` (through the dashboard's existing `ops_writer` login). Green with `-race`.
- [ ] **Step 135** [C]: commit.
- [ ] **Step 136** [TEST] ~30m: `Revoke(id, by, reason)`: a revoke is published at once and again at every tick until the grant's `until`; the row ends `revoked` with who; with the store down the revoke is still published, one journal line is the record, and the row is written when the store answers again (D17), while `Issue` in the same state refuses; a revoke of an unknown or ended id is a 404 and publishes nothing. Seen red.
- [ ] **Step 137** [W] ~40m: green.
- [ ] **Step 138** [TEST] ~40m: the key: loaded once with `wotansig.LoadSignerFile` from `TRACE_GRANT_SIGNING_KEY_FILE`; unset or unreadable → the routes answer 503 "this dashboard holds no grant key" and a viewer starts nothing; a group- or world-readable file is refused (the loader's own rule); before each publish the keeper runs `tracegrant.Verify` on what it is about to send, for that host, and a failure publishes nothing and is counted; the sender the client signs for equals the identity Wotan will stamp (F10). Seen red.
- [ ] **Step 139** [W][C] ~40m: green; commit.
- [ ] **Step 140** [TEST] ~60m: routes, with `httptest`: `POST /api/v1/trace/grants` `{host, scope, for | until, reason}` → 201 `{id, until}`; `DELETE /api/v1/trace/grants/{id}` with `{reason}`; `GET /api/v1/trace/grants` (live, then the last 50 ended); `GET /api/v1/trace/status?host=`; `POST /api/v1/trace/view` `{host, scopes}` → 204. Refused with 400 and one line: a host not in `TRACE_GRANT_HOSTS`, an unknown scope, an empty reason or one over 200 bytes, both or neither of `for` and `until`, more than `TRACE_GRANT_MAX` (24 h), a body over 4 KiB. Seen red.
- [ ] **Step 141** [TEST] ~40m: who (D9): an admin's or operator's session → granted, `granted_by` the subject, `auth_method` session; an operator's API key → granted, `granted_by` the key's owner; an observer → 403; **a service token → 403** (the default for `/api/` writes admits `service`, so the route needs its own policy line before it); no login → 401; the view heartbeat needs a browser session, and an observer's is answered 204 and starts nothing. Seen red.
- [ ] **Step 142** [W] ~60m: the handlers; the policy line in `dashboardRBAC()`. Green.
- [ ] **Step 143** [B][V]: `cd $A-5 && t go test -race -count=1 -p 2 ./$DB/...`
- [ ] **Step 144** [C]: commit.
- [ ] **Step 145** [TEST] ~30m: a restart of the dashboard: the keeper reads the live timed grants back from the rows and publishes them inside one tick; leases are not rebuilt (nobody is known to be looking) and their rows end `keeper_stop`; a row whose `until` has passed ends `expired`. Seen red.
- [ ] **Step 146** [W] ~30m: green.
- [ ] **Step 147** [TEST] ~30m: the watcher: the keeper also subscribes to `config.trace.grant`; a message that passes `tracegrant.Verify` for one of its hosts and whose id it did not issue → a row with `origin = observed` and `dashboard_trace_foreign_grants_total`; one that fails → a counter by reason only. Seen red.
- [ ] **Step 148** [W] ~30m: green.
- [ ] **Step 149** [TEST] ~30m: traces nobody granted: events arriving on `traces.*` for a host with no live grant, not `always_on`, for more than `TRACE_LEASE_TTL` + 30 s → `dashboard_trace_ungranted_events_total{host}` rises (an event without `host` counts for the dashboard's own host; Step 115 adds the field). Seen red.
- [ ] **Step 150** [W][C] ~30m: green; commit.
- [ ] **Step 151** [TEST] ~40m: status: the collector's `unheaded_trace_state`, `unheaded_trace_active`, `unheaded_trace_grant_until_timestamp_seconds` and `unheaded_trace_grant_info` from VictoriaMetrics, joined with the keeper's rows by id: `{state, scopes, until, by, reason, kind, id}`; an id this dashboard does not know → `by: "not issued by this dashboard"`; `always_on` → said so; VictoriaMetrics not answering → state `unknown`, never `off`. Seen red.
- [ ] **Step 152** [W] ~40m: green.
- [ ] **Step 153** [W] ~30m: compose: the secret `sig_key_trace_grant` as a file whose path is a variable with no literal default, `TRACE_GRANT_SIGNING_KEY_FILE`, `TRACE_GRANT_HOSTS` (empty by default: the routes then say "no host is configured for grants"), the other keys with their defaults; `scripts/gen-dev-keys.sh` makes a dev grant key into the gitignored `configs/keys/dev/`. `scripts/check-compose-secrets.sh`; `docker compose config` renders.
- [ ] **Step 154** [B][V] ~10m: `cd $A-5 && gofmt -l $DB; go vet ./$DB/... && t go test -race -count=1 -p 2 ./$DB/... ./pkg/tracegrant/ && scripts/well/test-trace-grants.sh && scripts/check-spdx.sh`
- [ ] **Step 155** [B][V] ~30m: mutants, each red: publish before the row; the service role let in; the observer's heartbeat starting a lease; `packet` kept in a lease; a second lease for a second viewer; the self-check skipped; re-publication of a revoked grant; status saying `off` when VictoriaMetrics is down. `$S/p5-mutants.txt`.
- [ ] **Step 156** [W][C] ~30m: `wiki/Service-Dashboard-Backend.md` (routes, roles, keys), `wiki/Trace-Grants.md` (who may grant, the lease, the record), `wiki/The-Well.md` (the two tables); commit.
- [ ] **Step 157** [B] ~40m: one fresh reviewer, Appendix B, range `feat/trace-grant..feat/tg-5`, `$S/review-5.md`; medium and above fixed with tests; a second reviewer only after a high.
- [ ] **Step 158** [V]: **PHASE 5 EXIT GATE**: Step 154 green on the final commit; eight mutants red; `VERDICT: ready`; no private key and no key path with a literal default in the diff (`git diff feat/trace-grant | grep -c 'BEGIN .*PRIVATE'` is 0).

**Definition of done**: every row of Appendix E marked "P5" has a named test; the live Well was never reached (the proof script's container only).

## PHASE 6: THE PANELS AND THE CLI (Steps 159-180)

**Goal**: every panel that shows trace data says whether tracing is on, by whose grant and until when, and never shows old data as live. `unheaded-cli trace` asks, ends and lists grants. **Prerequisite**: Phases 4 and 5 merged. **Time**: one night. **Agent**: build agent 6, [P] with Phase 7.

- [ ] **Step 159** [B][C]: coordinator, each merge alone: `cd $W && git merge --no-ff --no-edit feat/tg-4`, then `git merge --no-ff --no-edit feat/tg-5`, then `t go test -race -count=1 -p 2 ./$TC/ ./$DB/... ./pkg/tracegrant/ ./pkg/ebpf/`, then `git -C $R worktree add -b feat/tg-6 $A-6 feat/trace-grant` and `git -C $R worktree add -b feat/tg-7 $A-7 feat/trace-grant`.
- [ ] **Step 160** [R] ~20m: in `$DB/static/dashboard.js` the empty states of Appendix H; `static/index.html:149` (the host selector); `$DB/jstest/latency.cjs`, `ebpf_inactive.cjs` and how a jstest is run (`go test ./$DB/jstest/`); the page's CSP.
- [ ] **Step 161** [TEST] ~40m: `jstest/trace_status.cjs`: from `/api/v1/trace/status` each trace panel (flow graph, active connections, latency hero, latency per operation, P99 trend, events, the Overview's eBPF tiles) renders one of: "Tracing is off on <host>.", "Tracing is starting on <host>…", "Tracing is on until <time> UTC, asked by <who>: <reason>", "Tracing is on, always (set in the host's file).", "Tracing could not start: <why>", "Tracing state unknown: <why>"; through `textContent` only (a reason holding `<img>` shows as text). Seen red.
- [ ] **Step 162** [W] ~60m: one status fetch a poll, one render function, handlers bound once, no inline handler or style. Green.
- [ ] **Step 163** [TEST] ~30m: the heartbeat: while a trace panel is on screen and the tab is visible, `POST /api/v1/trace/view` every 20 s with the selected host and the scopes that panel needs (`flow` or `latency`); `document.hidden` stops it; leaving the page stops it; an observer's page sends none and shows "ask an operator to turn tracing on". Seen red.
- [ ] **Step 164** [W] ~40m: green.
- [ ] **Step 165** [TEST] ~40m: nothing old shown as live: when the state leaves `on`, the flow graph and the connections table clear to the off text within one poll; the Overview's tiles show `--`, not the last totals; the P99 trend puts a gap where tracing was off and does not join the lines across it; the existing texts "Waiting for eBPF flow data..." and "No latency data yet" appear only in state `on`. The pinned strings of `latency.cjs:39,81` and `ebpf_inactive.cjs` are updated with the reason. Seen red.
- [ ] **Step 166** [W] ~60m: green.
- [ ] **Step 167** [TEST] ~30m: controls, for admin and operator: "Stop" on a running timed grant asks for a reason and sends the `DELETE`; "Start for 1 hour" on a panel that needs `packet` asks for a reason and sends the `POST`; 403, 503 "no grant key", 503 "the Well is not answering" and 400 each render as their text. Seen red.
- [ ] **Step 168** [W] ~40m: green.
- [ ] **Step 169** [TEST][W] ~40m: the server tells the same truth: `/api/v1/ebpf/stats` has `active` true only in state `on`; `/api/v1/traces` and `/api/v1/flows` answer an empty list with `"tracing":"off"` when off, not the buffer of up to 1,000 old events; flows, latency and traces filter on the selector's host by the events' `host` field. Seen red, then green.
- [ ] **Step 170** [B][V][C]: `cd $A-6 && t go test -race -count=1 -p 2 ./$DB/... && scripts/check-js-lint.sh`; commit.
- [ ] **Step 171** [R] ~10m: `cmd/unheaded-cli/cmd/session.go` and `session_test.go` as the model; `api.go:113-138` (`UNHEADED_TOKEN`).
- [ ] **Step 172** [TEST] ~40m: `cmd/unheaded-cli/cmd/trace_test.go`, the dashboard faked: `trace grant --host west --scope flow,latency --for 8h --reason "..."` sends the `POST` with `UNHEADED_TOKEN` and prints id and `until`; with no `UNHEADED_TOKEN` it exits 2 with "a person's API key is needed (UNHEADED_TOKEN): the CLI's own service key may not grant" and sends nothing; `--for` and `--until` together, a missing reason, an unknown scope: exit 2 before any call; `trace revoke ID --reason "..."`; `trace status [--host H]`; `trace list`; `-o json`; a 4xx or 5xx is one line on stderr, exit 1; the command and its four subcommands are registered with completions. Seen red.
- [ ] **Step 173** [W] ~60m: `cmd/unheaded-cli/cmd/trace.go` (`NewTraceCommand`), registered in `root.go`; the dashboard's address from `--dashboard` or `UNHEADED_DASHBOARD_URL`, no default that names a host.
- [ ] **Step 174** [B][V]: `cd $A-6 && t go test -race -count=1 -p 2 ./cmd/unheaded-cli/...` green.
- [ ] **Step 175** [B][V]: `scripts/gen-man.sh --write && scripts/gen-man.sh && scripts/check-version-flag.sh`
- [ ] **Step 176** [C]: commit.
- [ ] **Step 177** [B][V] ~30m: mutants, each red: a panel rendering `innerHTML`; the heartbeat sent while hidden; old flows kept when off; the Stop control shown to an observer; the CLI falling back to its service key; `ebpf/stats` always active. `$S/p6-mutants.txt`.
- [ ] **Step 178** [W][C] ~20m: `wiki/Trace-Grants.md` ("Turning tracing on": by looking, by the CLI, how to stop it, what each panel says), `wiki/Service-Dashboard-Backend.md`; commit.
- [ ] **Step 179** [B] ~40m: one fresh reviewer, Appendix B, range `feat/trace-grant..feat/tg-6`, `$S/review-6.md`; medium and above fixed with tests; a second reviewer only after a high.
- [ ] **Step 180** [V]: **PHASE 6 EXIT GATE**: Steps 170, 174 and 175 green on the final commit; six mutants red; `VERDICT: ready`.

**Definition of done**: no panel can show a number from before tracing stopped as if it were now; no new JavaScript library; the page's CSP unchanged.

## PHASE 7: ALERTS, RUNBOOKS, DOCUMENTS (Steps 181-202)

**Goal**: a host with tracing off raises nothing; a tap with no grant does; every document that calls the collector always-on is corrected. **Prerequisite**: Step 159 (the names of the metrics are final). **Time**: one night. **Agent**: build agent 7, [P] with Phase 6.

- [ ] **Step 181** [R] ~30m: in `$A-7`: `monitoring/prometheus/rules/collector.yml`, `rules/tests/collector_test.yml`, `rules/logs.yml:205-232`, `observability/alerting/policy.yaml:275-290`, `cmd/alert-policy/main.go:630-650`, `scripts/check-prometheus-rules.sh`, `scripts/gen-prom-keep-list.py`, `tests/runbooks/test_alert_runbooks.py`, `runbooks/observe/trace-collector-down.yaml`, `high-latency.yaml`; a neighbour alert with its test and runbook.
- [ ] **Step 182** [TEST] ~30m: `rules/tests/collector_test.yml`, the old rules under the new shape: a host idle for 24 h (listener up, `unheaded_trace_state{state="idle"} 1`, no tap series at all) → no alert of any name; `TraceCollectorDown` only when the listener's `up` is 0 for 5 m (unchanged: a dead listener means no grant can be honoured); `TraceCollectorHighLatency` fires as before on the flush series, now under job `trace-tap`, and is silent with none. Seen red where the job label differs.
- [ ] **Step 183** [TEST] ~40m: the new rules, each with a firing and a quiet case: `TraceTapWithoutGrant` (a tap with programs attached while the listener of that host shows no scope active and `unheaded_trace_always_on` is 0, for 2 m); `TraceGrantRefused` (any rise in 10 m of `unheaded_trace_grant_refused_total` for the reasons `unsigned`, `sender`, `key`, `signature`, `stale`, `future`: through Wotan none of these can happen, so one means a bypass or a key out of step); `TraceAlwaysOn` (`unheaded_trace_always_on == 1` for 10 m); `TraceOnOverADay` (a scope active for 24 h without a break); a quiet case with every series absent. Seen red.
- [ ] **Step 184** [W] ~40m: the four rules in `collector.yml`, `severity: warning`, `urgency: none`, each with `runbook_url`. `TraceCollectorDown`'s description loses "no eBPF events reach Wotan".
- [ ] **Step 185** [B][V] ~10m: `cd $A-7 && scripts/check-prometheus-rules.sh` (about 8 minutes, two Prometheus versions). Green.
- [ ] **Step 186** [W][DECIDE] ~15m: D16. `observability/alerting/policy.yaml`: `TraceTapWithoutGrant` promoted to a ticket with its reason; the other three stay in the digest; the reason of `TraceCollectorDown`'s entry reworded. `go run ./cmd/alert-policy -runbooks` green. Override only on Q9's answer.
- [ ] **Step 187** [TEST][W] ~40m: `LogSilence` and a unit that is meant to stop: a rule test where `unheaded-trace-tap.service` logged a line a minute for seven days and then its grant ended → quiet. The fix follows the rule's own shape (H15: today the collector logs almost nothing, so there is no baseline; with viewers coming and going there will be one). Seen red, then green; the tap's start lines become one summary line at info and the rest at debug, a small commit here on `$TC` with its test (`feat/tg-4` is merged by now).
- [ ] **Step 188** [W] ~60m: runbooks: `runbooks/observe/trace-grant.yaml`, new, `metadata.status: draft`: what each of the four alerts means, how to read `unheaded-cli trace status`, how to revoke, how to stop the tap unit by hand and what then shows; `trace-collector-down.yaml`: the step `bpf-programs-attached` says 0 is the idle state and names the status call; `high-latency.yaml:22,42,66` off `trace_collector_batch_latency_seconds`, which nothing observes, onto `trace_publisher_flush_duration_seconds`; the map in `tests/runbooks/test_alert_runbooks.py`; `scripts/runbook-manifest.sh --write` (the seal is a person's, Step 284); `scripts/check-runbooks.sh`.
- [ ] **Step 189** [B][V] ~5m: `python3 -I scripts/gen-prom-keep-list.py` as its header says, then `--check`: every new series is read by a rule or a runbook and is on the list.
- [ ] **Step 190** [C]: commit.
- [ ] **Step 191** [W] ~20m: scrape: a job `trace-tap` with `metrics_path: /metrics/tap` on the same targets as `trace-collector`, in `monitoring/prometheus/prometheus.yml` and `config/victoria/scrape.yml`: the listener answers for it, so the target is up whether or not a tap runs. East's target leaves VictoriaMetrics' file too (F17) and comes back in both at Step 270.
- [ ] **Step 192** [W] ~20m: `config/monitoring/expectations.yaml`: one signal in the file's own shape, `trace-idle` (expected: `unheaded_trace_active` 0 on every host unless a row in `trace_grants` is live; a tap without one is `TraceTapWithoutGrant`). `config/logging/sources.yaml`: a row a host for `unheaded-trace-tap.service` with no `max_silence` (it is meant to stop); the listener's rows keep theirs. `configs/health-sweep-west.targets` is unchanged: idle answers 200 (Step 91).
- [ ] **Step 193** [B][V]: `scripts/check-prometheus-rules.sh` again if a rule file moved since Step 185; the gates that read the two config files (`grep -ln 'expectations.yaml\|sources.yaml' scripts/*.sh`), each run.
- [ ] **Step 194** [C]: commit.
- [ ] **Step 195** [DOC-UPDATE] ~40m: the wiki, each place Appendix H lists: `eBPF-Programs.md`, `Systemd-Units.md:21,39,62` (line 39 is wrong today about east), `Microservices.md:37`, `Service-Dashboard-Backend.md`, `Alerting.md`, `System-Diagram.md`, `Architecture.md:28`, `Service-Discovery.md`, `Security.md:44`, `Port-Registry.md:13` (16670 is the tap, loopback only), `Demo-Script.md` (the demo needs a grant first); `wiki/Trace-Grants.md` read once whole against the code's defaults.
- [ ] **Step 196** [DOC-UPDATE] ~30m: `CLAUDE.md` lines 85, 131, 200-201, 253 and the "Wotan Topic Signing" paragraph: the collector is idle until a signed grant, `config.trace.` is a signed prefix of its own; `docs/LIVE-PATHS.md:70` (the listener SUPERVISED, the tap "on a grant"); `deploy/systemd/README.md:38,156,368`; `docs/ARCHITECTURE.md` (its trace lines are stale already: corrected to what runs); `docs/compliance/privacy/dpia-ebpf-and-zhen-capture.md:13-14`; `docs/protocol/openapi.yaml` (the dashboard's five routes). Dated files (`docs/policy/retention-policy-v1-2026-05-06.md`, session records) are not edited.
- [ ] **Step 197** [DOC-UPDATE] ~20m: ADR-155: a note at its end, dated, never a rewrite of what is above it: built on `feat/trace-grant` by this plan, and what differs from the proposal (two units; eight kprobes, not six; ML-DSA-87; re-publication every 30 s; a restart resumes; `audit.*` not built; `config.trace.` a prefix of its own). Its status line and the word Accepted are Stevie's. `ADR-INDEX.md` row 218 with the rulings of 2026-12-02 and the counts table if a status moved; one line in ADR-139 Addendum 4 (the API its page will call exists) and in ADR-144 (the collector's standing cost is now the listener's).
- [ ] **Step 198** [B][V]: `scripts/check-spdx.sh; scripts/gen-man.sh`; the wiki's link gate (`grep -ln 'wiki' scripts/check-*.sh | head`), run.
- [ ] **Step 199** [C]: commit.
- [ ] **Step 200** [B] ~40m: one fresh reviewer, Appendix B, range `feat/trace-grant..feat/tg-7`, `$S/review-7.md`: besides the brief, each rule read against its test, and ten document claims picked at random and checked against the code.
- [ ] **Step 201** [D]: medium and above fixed; Steps 185 and 189 again.
- [ ] **Step 202** [V]: **PHASE 7 EXIT GATE**: Steps 185, 189, 193 and 198 green on the final commit; `VERDICT: ready`.

**Definition of done**: every alert of this plan has a rule test, a runbook, a policy entry and a line in the runbook map; no rule can fire for a host that is idle.

## PHASE 8: TOGETHER, REVIEWED, MERGED (Steps 203-224)

**Goal**: the seven parts work as one, a hostile reader has had the whole diff, the whole suite and every gate are green in a clean worktree, and develop holds one merge. **Prerequisite**: Phases 1 to 7. **Time**: one night. **Agent**: coordinator; Steps 204 to 208 may go to one build agent with this text as its brief.

- [ ] **Step 203** [B][C]: each alone: `cd $W && git merge --no-ff --no-edit feat/tg-6`, `git merge --no-ff --no-edit feat/tg-7`, `git merge --no-edit develop`.
- [ ] **Step 204** [TEST] ~60m: `tests/e2e/trace_grant_test.go`: an in-process Wotan from the repository's file with a test key enrolled, the real keeper behind the real routes, the real listener loop, a fake tap: a grant by `POST` → the listener is `tracing` inside 2 s; the `DELETE` → idle inside 2 s; the row and its two events are in the store.
- [ ] **Step 205** [TEST] ~60m: the abuse cases of Appendix E at the level of the whole (A1 to A12), each asserting the listener's state, the refusal counter and that no lease file was written.
- [ ] **Step 206** [TEST] ~40m: restarts: the listener alone; Wotan alone (its ring lost) → tracing again inside one re-publication; the dashboard alone during a timed grant → no gap longer than the tick; all three at once → idle, then tracing; a revoke issued while the listener is down → it comes back idle.
- [ ] **Step 207** [TEST] ~30m: the ADR's second "not established": with the listener's stream forced onto HTTP polling, a grant is refused as `unsigned` and tracing does not start; when gRPC is back the next re-publication starts it.
- [ ] **Step 208** [W] ~60m: whatever Steps 204 to 207 show, each fix with its own package test. `cd $W && t go test -race -count=1 -p 2 ./tests/e2e/ -run TraceGrant` green.
- [ ] **Step 209** [C]: commit.
- [ ] **Step 210** [S][B] ~40m: the root set on the integrated branch, nothing heavy beside it: Appendix G's R1 to R8, then `cd $W && scripts/test-go-root.sh 2>&1 | tail -15` and `scripts/check-ebpf-loads.sh` (the objects did not change: the instruction counts are the baseline's).
- [ ] **Step 211** [V]: `$S/root-8.txt`: R1 to R8 pass; the only root red is `pkg/cartridge` `TestLoad_VerifierBudget` (baseline).
- [ ] **Step 212** [B] ~45m: `git -C $C checkout -q --detach feat/trace-grant && heavy pre-review`
- [ ] **Step 213** [V]: nothing red that `$S/baseline.out` does not have. A new red → fixed on the branch with a test, Step 212 again.
- [ ] **Step 214** [B] ~60m: one fresh reviewer who has seen none of it, Appendix B in full, over `git diff develop...feat/trace-grant`, output `$S/review-whole.md`. Nothing heavy runs beside it.
- [ ] **Step 215** [D]: medium and above fixed, each with a test seen red; lows fixed under 15 minutes or listed in the hand-off with the reason.
- [ ] **Step 216** [B]: a second reviewer if anything was high or the fix touched `pkg/tracegrant`, the tap's watch or the role check; the last record ends `VERDICT: ready`.
- [ ] **Step 217** [B] ~45m: `git -C $C checkout -q --detach feat/trace-grant && heavy final`
- [ ] **Step 218** [V]: `$S/final.out`: suite 0 FAIL; only the baseline's reds.
- [ ] **Step 219** [DECIDE] ~5m: a merge into develop is a rules rollout on west, since west's Prometheus reads its rules from the main checkout every 30 s. It is safe before Phase 9: the four new rules need series that do not exist until the new collector runs, and Step 183's quiet case covers absent series; `TraceCollectorHighLatency` loses nothing (no selector on job). West's Wotan copy falls behind the repository's file until Step 234, which only `--check` notices. Override only if Step 183's absent-series case is missing: then the rules file is held back to a second merge after Step 238.
- [ ] **Step 220** [C]: the merge, alone in its command: `cd $R && test -z "$(git status --short --untracked-files=no)" && { git merge --no-ff --no-edit -S feat/trace-grant 2>/dev/null || git merge --no-ff --no-edit --no-gpg-sign feat/trace-grant; }`
- [ ] **Step 221** [B] ~45m: `git -C $C checkout -q --detach develop && heavy after-merge`
- [ ] **Step 222** [V]: nothing new red; `. $T/q.sh; q 'ALERTS{alertname=~"Trace.*",alertstate="firing"}'` is empty ten minutes after the merge. Red twice → `git revert -m 1 <merge>` alone in its command, `[STUCK]`.
- [ ] **Step 223** [B]: `for n in 1 2 3 4 5 6 7; do git -C $R worktree remove $A-$n && git -C $R branch -d feat/tg-$n; done; git -C $R worktree remove $W; git -C $R branch -d feat/trace-grant`. `$C` stays until Step 283.
- [ ] **Step 224** [V]: **PHASE 8 EXIT GATE**: develop holds the merge; `$S/after-merge.out` is the baseline; `git -C $R status --short` shows only `?? demos/doom/`. Nothing is pushed.

**Definition of done**: the merge's tree is the one verified; every review record is in `$S`; the hand-off lists any unsigned commit.

## PHASE 9: WEST (Steps 225-256)

**Goal**: west runs the listener idle, the dashboard can grant, and the numbers of Appendix F are measured. **Prerequisite**: Phase 8; the rollout authority for approved builds (ADR-155 Accepted). **Time**: one evening, about 3 hours, then a day of soak. **Agent**: coordinator, as root where marked. Every `[LIVE]` step names its undo; Appendix A has the whole rollback.

- [ ] **Step 225** [B] ~2m: `~/tmp/west-hold/west-hold --status; git -C $R log -1 --format='%h %s'; systemctl list-timers 'unheaded-*' --no-legend | head -5; systemctl --failed --no-legend; systemctl --user --failed --no-legend`. The hold is on; no backup timer inside the next hour; nothing failed.
- [ ] **Step 226** [B][LIVE] ~1m: `cd $R && scripts/monitoring/maintenance.sh 90m "S-TRACE-GRANT west"`. Undo: it ends by itself.
- [ ] **Step 227** [B] ~2m: Steps 8 and 9 again, to `$S/west-before.txt` (the "before" column of Appendix F).
- [ ] **Step 228** [S][B] ~2m: the backup. `sudo install -d -m 0700 $BK && sudo cp -p /usr/local/bin/trace-collector-go /etc/systemd/system/unheaded-trace-collector.service /etc/unheaded/wotan/wotan.yaml /etc/unheaded/wotan/signing-keys.conf /etc/unheaded/compose.env $BK/ && sudo cp -p /usr/local/lib/unheaded/ebpf/packet-marker /usr/local/lib/unheaded/ebpf/flow-tracker /usr/local/lib/unheaded/ebpf/latency-probe $BK/ && { sudo test -f /etc/unheaded/trace-collector.env && sudo cp -p /etc/unheaded/trace-collector.env $BK/; true; }`
- [ ] **Step 229** [V]: `sudo ls -l $BK | wc -l` shows at least eight files. No file's content is printed.
- [ ] **Step 230** [B] ~6m: one commit, binary and objects: `cd $R && mkdir -p $S/build && CGO_ENABLED=0 go build -trimpath -ldflags "-X unheaded/pkg/cmdline.Version=$(git describe --tags --always)" -o $S/build/trace-collector-go ./$TC && (cd ebpf && CARGO_TARGET_DIR=target/load-gate/default cargo build --release --locked -p packet-marker -p flow-tracker -p latency-probe 2>&1 | tail -2)`
- [ ] **Step 231** [V]: `$S/build/trace-collector-go --version; cd $R && LATENCY_PROBE_OBJ=$PWD/ebpf/target/load-gate/default/bpfel-unknown-none/release/latency-probe go test ./$TC -run TestBuiltLatencyProbeSpec -count=1 | tail -1`. A real version; `ok`.
- [ ] **Step 232** [S][B][LIVE] ~2m: the dashboard's grant key, made on the host, never in Git. Read `unheaded-keygen --help` first (`-algo`, `-owner`, `-dir`); 16728 is the dashboard's uid in compose (`pkg/uids`). `sudo unheaded-keygen -algo mldsa87 -owner 16728 dashboard-trace-grant | tail -1 > $S/grant.pub.b64`. Undo: `sudo rm /etc/unheaded/keys/dashboard-trace-grant.key /etc/unheaded/keys/dashboard-trace-grant.pub`.
- [ ] **Step 233** [V]: `sudo stat -c '%a %u %n' /etc/unheaded/keys/dashboard-trace-grant.key /etc/unheaded/keys/dashboard-trace-grant.pub; wc -c < $S/grant.pub.b64`. `400 16728` and `444`; the public key is a few thousand characters of base64. The private file is never read by this session. `git -C $R status --short` unchanged.
- [ ] **Step 234** [S][B][LIVE] ~2m: enrol the public half for `config.trace.` only: `printf 'config.trace. %s   # dashboard-backend trace grants, %s\n' "$(cat $S/grant.pub.b64)" "$(date -u +%F)" | sudo tee -a /etc/unheaded/wotan/signing-keys.conf >/dev/null && cd $R && sudo scripts/wotan-host-config.py --keys /etc/unheaded/wotan/signing-keys.conf --out /etc/unheaded/wotan/wotan.yaml`. Undo: both files back from `$BK`.
- [ ] **Step 235** [V]: `cd $R && scripts/wotan-host-config.py --keys /etc/unheaded/wotan/signing-keys.conf --out /etc/unheaded/wotan/wotan.yaml --check; echo rc=$?; sudo env WOTAN_HOST_CONFIG=/etc/unheaded/wotan/wotan.yaml "$(command -v go)" test ./services/wotan/internal/api -run TestHostWotanConfig -count=1 | tail -1`. `rc=0`, `ok`. Not so → Step 234's undo, stop.
- [ ] **Step 236** [S][B][LIVE] ~6m: Wotan, new image and a restart (a change of signing keys is not applied on SIGHUP; every client reconnects and the rings start empty): `img=$(sudo docker inspect -f '{{.Config.Image}}' unheaded-wotan); sudo docker tag "$img" "${img%%:*}:pre-trace-grant"; cd $R && sudo docker compose build wotan && sudo docker compose up -d --no-deps wotan`. Undo: `sudo docker tag "${img%%:*}:pre-trace-grant" "$img" && sudo docker compose up -d --no-deps --no-build wotan`, with Step 234's undo first.
- [ ] **Step 237** [V] ~3m: `sleep 60; sudo docker inspect -f '{{.State.Health.Status}}' unheaded-wotan; curl -s 127.0.0.1:16671/health | grep -o '"wotan_connected":[a-z]*'; curl -s http://127.0.0.1:9090/api/v1/targets | jq -r '.data.activeTargets | "\(map(select(.health=="up"))|length)/\(length)"'`. `healthy`, `true` (the old collector, still tracing), every target up. Not so → Appendix A3.
- [ ] **Step 238** [S][B][LIVE] ~4m: the collector, binary and its three objects from the one commit of Step 230, and the three units: `sudo systemctl stop unheaded-trace-collector && sudo install -m 0755 $S/build/trace-collector-go /usr/local/bin/ && sudo install -m 0644 -o root -g root $R/ebpf/target/load-gate/default/bpfel-unknown-none/release/packet-marker $R/ebpf/target/load-gate/default/bpfel-unknown-none/release/flow-tracker $R/ebpf/target/load-gate/default/bpfel-unknown-none/release/latency-probe /usr/local/lib/unheaded/ebpf/ && sudo install -m 0644 $R/deploy/systemd/unheaded-trace-collector.service $R/deploy/systemd/unheaded-trace-tap.service $R/deploy/systemd/unheaded-trace-tap.path /etc/systemd/system/ && printf 'TRACE_HOST=west\nTRACE_GRANT_PUBKEY_FILES=/etc/unheaded/keys/dashboard-trace-grant.pub\n' | sudo tee -a /etc/unheaded/trace-collector.env >/dev/null && sudo systemctl daemon-reload && sudo systemctl enable --now unheaded-trace-tap.path && sudo systemctl start unheaded-trace-collector`. Undo: Appendix A1.
- [ ] **Step 239** [V] ~2m: idle, by Appendix F's readings that need no root: `systemctl is-active unheaded-trace-collector unheaded-trace-tap.path unheaded-trace-tap.service` → `active active inactive`; `curl -s 127.0.0.1:16671/health` → 200, state `idle`; `/ready` 200; `grep CapEff /proc/$(systemctl show -p MainPID --value unheaded-trace-collector)/status` → all zeros; `ip -d link show br-unhe-data | grep -c 'prog/xdp'` → 0; `curl -s 127.0.0.1:16671/metrics | grep -E '^unheaded_trace_(bpf_descriptors|active|always_on)'` → all 0; `curl -s -o /dev/null -w '%{http_code} %{size_download}\n' 127.0.0.1:16671/metrics/tap` → `200 0`.
- [ ] **Step 240** [S][V] ~2m: the same from the kernel's side: `sudo bpftool prog show | grep -c -E 'packet_marker|flow_tracker|tcp_(sendmsg|recvmsg|connect|accept)_'` → 0; `sudo bpftool net show dev br-unhe-data` → nothing attached; `sudo grep -c -E 'tcp_sendmsg|tcp_recvmsg|tcp_v4_connect|inet_csk_accept' /sys/kernel/debug/kprobes/list` → 0. `unheaded-hop`'s program in its lab namespace is not counted and not touched.
- [ ] **Step 241** [D]: something of the collector's still attached → Appendix A2. `/ready` 503 → its body names the reason (no key trusted: the env line of Step 238; not subscribed: Wotan's copy, Step 235). Twice without progress → Appendix A1, `[STUCK]`.
- [ ] **Step 242** [S][B][LIVE] ~8m: the Well: a backup first, then the migration as `wiki/The-Well.md` runs one: `sudo systemctl start unheaded-well-backup; systemctl is-failed unheaded-well-backup` (expect `inactive`, not `failed`), then `well-migrate` for `unheaded_ops` exactly as that page writes it, dry run first if it has one. Undo: the migration adds two tables and touches no other; dropping them is a statement for Stevie, not an agent.
- [ ] **Step 243** [V]: `well-migrate`'s status shows `NNN` applied and nothing else pending that was not pending before; `host-probe:west:db-backup-recent` is current.
- [ ] **Step 244** [S][B][LIVE] ~8m: the dashboard: the key reaches the container as the compose secret of Step 153. Two lines are appended unseen to `/etc/unheaded/compose.env` with `printf ... | sudo tee -a /etc/unheaded/compose.env >/dev/null`: that secret's host-path variable (the name Step 153 gave it) set to `/etc/unheaded/keys/dashboard-trace-grant.key`, and `TRACE_GRANT_HOSTS=west`. Then `img=$(sudo docker inspect -f '{{.Config.Image}}' unheaded-dashboard); sudo docker tag "$img" "${img%%:*}:pre-trace-grant"; cd $R && sudo docker compose build dashboard-backend && sudo docker compose up -d --no-deps dashboard-backend`. Undo: the tag back and `up -d --no-deps --no-build dashboard-backend`; `compose.env` from `$BK`.
- [ ] **Step 245** [V] ~2m: `sudo docker inspect -f '{{.State.Health.Status}}' unheaded-dashboard`; `sudo docker logs --since 2m unheaded-dashboard 2>&1 | grep -i -E 'trace grant|grant key' | tail -3` says the key is loaded and names no byte of it; a logged-in `GET /api/v1/trace/status?host=west` (the probe user of S-LOOSE-ENDS Appendix D) answers state `off`.
- [ ] **Step 246** [S][B][LIVE] ~2m: an operator's API key for the drills, for one day: read `unheaded-cli apikey create --help`, then create it with the role operator, the name `trace-grant-drill` and a one-day end, its value straight into a root-only file: `... | sudo tee $BK/drill.key >/dev/null; sudo chmod 0400 $BK/drill.key`. Never printed. Undo: Step 255.
- [ ] **Step 247** [B][LIVE] ~6m: drill 1, expiry. `tg() { sudo sh -c 'UNHEADED_TOKEN=$(cat '$BK'/drill.key) UNHEADED_DASHBOARD_URL='"$DASH_URL"' /usr/local/bin/unheaded-cli trace "$@"' _ "$@"; }; tg grant --host west --scope latency --for 3m --reason "S-TRACE-GRANT drill 1"` (`DASH_URL` is the dashboard's address as west serves it; the CLI is built from develop into `$S/build` and installed like the collector, its old binary kept in `$BK`). Inside 5 s: `systemctl is-active unheaded-trace-tap` → `active`; `ip -d link show br-unhe-data | grep -c prog/xdp` → 0 (latency only: no XDP); `tg status --host west` → on, until, by `trace-grant-drill`. After 3 m 10 s: the tap `inactive`, Step 239's readings again.
- [ ] **Step 248** [B][LIVE] ~4m: drill 2, revoke. `tg grant --host west --scope flow,packet --for 10m --reason "S-TRACE-GRANT drill 2"`; `ip -d link show br-unhe-data | grep -c prog/xdp` → 1; after a minute `tg revoke <id> --reason "drill"`; inside 5 s the tap is `inactive` and the count is 0; `tg list` shows the row ended `revoked` by the drill key's owner.
- [ ] **Step 249** [S][B][LIVE] ~4m: drill 3, the listener restarts under a live grant. `tg grant --host west --scope latency --for 10m --reason "S-TRACE-GRANT drill 3"`; `sudo systemctl restart unheaded-trace-collector`; the tap is `inactive` inside 3 s and `active` again inside 40 s with no new grant (D6); `tg revoke <id> --reason "drill"`.
- [ ] **Step 250** [S][B][LIVE] ~5m: drill 4, the bus goes. A 10 minute grant as before; `cd $R && sudo docker compose stop -t 20 wotan; sleep 80; systemctl is-active unheaded-trace-tap` → `inactive` (D7), the listener's journal says `bus_lost`; `sudo docker compose start wotan`; inside 60 s the tap is `active` again; revoke. Undo: `sudo docker compose start wotan`.
- [ ] **Step 251** [S][B][LIVE] ~5m: drill 5, a key out of step. A throwaway key pair into `$S/tmpkey` (`unheaded-keygen -algo mldsa87 -dir $S/tmpkey drill`, no root); `sudo sed -i.drill 's|^TRACE_GRANT_PUBKEY_FILES=.*|TRACE_GRANT_PUBKEY_FILES='$S'/tmpkey/drill.pub|' /etc/unheaded/trace-collector.env && sudo systemctl restart unheaded-trace-collector`; a grant → the tap stays `inactive`, `unheaded_trace_grant_refused_total{reason="key"}` rises, `TraceGrantRefused` goes pending; then `sudo mv /etc/unheaded/trace-collector.env.drill /etc/unheaded/trace-collector.env && sudo systemctl restart unheaded-trace-collector`, the same grant's next re-publication starts the tap; revoke; `rm -r $S/tmpkey`. Undo: the `mv` and restart.
- [ ] **Step 252** [B][LIVE] ~70m: the measurement. Thirty minutes idle, then `tg grant --host west --scope flow,latency,packet --for 35m --reason "S-TRACE-GRANT measure"` and thirty minutes tracing: `. $T/q.sh; q 'rate(process_cpu_seconds_total{job="trace-collector"}[30m])'; q 'rate(process_cpu_seconds_total{job="trace-tap"}[30m])'; q 'process_resident_memory_bytes{job=~"trace-collector|trace-tap"}'; systemctl show unheaded-trace-collector unheaded-trace-tap -p MemoryCurrent -p MemoryPeak` at the end of each half, to `$S/west-after.txt`.
- [ ] **Step 253** [V]: D18 holds: idle under 0.005 of a core and under 30 MB, no BPF descriptor, `CapEff` 0, the tap inactive; tracing with all three scopes within a fifth of F3. Appendix F's "after" column is filled from the file. A bar missed → the number is written, the cause looked for once (`--pprof` as `wiki/Profiling.md` says), and it is a finding, not a rollback.
- [ ] **Step 254** [B] ~5m: nothing pages and nothing lies: `. $T/q.sh; q 'ALERTS{alertname=~"Trace.*|LogSilence",alertstate="firing"}'` → empty; `q 'up{job=~"trace-collector|trace-tap"}'` → 1 and 1 while idle; `sudo systemctl start unheaded-health-sweep; systemctl is-failed unheaded-health-sweep` → `inactive`/not failed; Akira's ballot counts `trace-collector@west` healthy (`curl -s http://127.0.0.1:19100/health | head -c 400`).
- [ ] **Step 255** [S][B][LIVE] ~2m: the drill key is revoked (`unheaded-cli apikey revoke`, by its id from `apikey list`) and `sudo rm $BK/drill.key`; `tg list` shows every drill grant ended; `$S/west.txt` holds Steps 239 to 254 with their times.
- [ ] **Step 256** [V]: **PHASE 9 EXIT GATE**: `$S/west.txt` shows Steps 239, 240, 247 to 251, 253 and 254 each as written; west is idle by Step 239's readings; `scripts/monitoring/maintenance.sh` lists no silence of this plan. One box stays open for Stevie and blocks nothing: [STEVIE] he opens the dashboard as himself: flows and latency appear a few seconds after he looks and stop about 90 s after he leaves; the line says his name and the time; "Stop" works on a timed grant; a login with the observer role sees "off" and no control.

**Definition of done**: every `[LIVE]` step verified or undone; west idle at the end unless he is looking; no value from `/etc/unheaded` printed; the silence ended.

## PHASE 10: EAST (Steps 257-276)

**Goal**: east runs the same listener, idle by default, reaches west's Wotan as itself, and FND-044's verify line is read under a 7 hour grant. **Prerequisite**: Phase 9 and a day of soak (Step 278); Stevie's word and his presence: east is in alert mode with its decoys live, and nothing is rolled there with nobody awake. **Time**: one sitting of about 90 minutes, then 7 hours unattended, then 15 minutes. **Agent**: coordinator with Stevie.

- [ ] **Step 257** [STEVIE]: his go for east, Q2 and Q11 answered. Q2 "no bus for east" → Steps 259, 260, 262 to 264 and 270 to 275 are skipped, east is installed idle and stays idle, and FND-044 waits on a reworded line.
- [ ] **Step 258** [B] ~2m: H14, read only: `timeout 12 ssh -o BatchMode=yes govan@east 'systemctl is-enabled unheaded-trace-collector; systemctl is-active unheaded-trace-collector; ls -l --time-style=long-iso /usr/local/bin/trace-collector-go /usr/local/lib/unheaded/ebpf/; uname -r; systemctl --version | head -1; systemctl --failed --no-legend'` to `$S/east-before.txt`.
- [ ] **Step 259** [B] ~1m: can east reach west's Wotan over the overlay: `ssh govan@east 'timeout 3 bash -c "</dev/tcp/fd00:dead:beef::1/18001" && echo REACH || echo NO_REACH'`
- [ ] **Step 260** [D]: `NO_REACH` → the rule that would open it is written out for Stevie (it is east's filter and his to change); with his change made, Step 259 again. Without it east is installed idle as in Step 257's "no".
- [ ] **Step 261** [S][B] ~2m: east's backup: `ssh govan@east 'sudo install -d -m 0700 /var/backups/trace-grant && sudo cp -p /usr/local/bin/trace-collector-go /etc/systemd/system/unheaded-trace-collector.service /var/backups/trace-grant/ && sudo cp -p /usr/local/lib/unheaded/ebpf/packet-marker /usr/local/lib/unheaded/ebpf/flow-tracker /usr/local/lib/unheaded/ebpf/latency-probe /var/backups/trace-grant/; sudo ls /var/backups/trace-grant | wc -l'`
- [ ] **Step 262** [S][B][LIVE] ~3m: east's own identity (T5): on east `sudo unheaded-keygen -owner unheaded-trace-collector trace-collector-east`; its public half copied to west's `/etc/unheaded/trust.d/trace-collector-east.pub` (root, 0644). Wotan reads `trust.d` again within 30 s; no restart. Undo: remove the three files.
- [ ] **Step 263** [V]: on west: `cd $R && scripts/wotan-host-config.py --keys /etc/unheaded/wotan/signing-keys.conf --out /etc/unheaded/wotan/wotan.yaml --check; echo rc=$?; sudo grep -c 'trace-collector-east' /etc/unheaded/wotan/wotan.yaml; sudo docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' unheaded-wotan | grep -c 'AUTH_ALLOW_CALLERS=.*trace-collector-east'`. `rc=0`, at least 2, and 1 (a count, not the line).
- [ ] **Step 264** [S][B][LIVE] ~3m: on east: the dashboard's public grant key copied to `/etc/unheaded/keys/dashboard-trace-grant.pub` (0444; a public key), and appended unseen to `/etc/unheaded/trace-collector.env`: `TRACE_IDENTITY=trace-collector-east`, `TRACE_HOST=east`, `TRACE_IFACE=lo`, `TRACE_GRANT_PUBKEY_FILES=/etc/unheaded/keys/dashboard-trace-grant.pub`, `AUTH_KEY_FILE=/etc/unheaded/keys/trace-collector-east.key`, Wotan's overlay address and `WOTAN_TLS_SERVER_NAME` as alert-mailer's unit has them, and the overlay metrics address. Undo: the env file from the backup, the key file removed.
- [ ] **Step 265** [B] ~6m: Step 230 again on west for east, static (`CGO_ENABLED=0`: on 2026-12-22 a cgo build died at exec on east), from the same develop commit; binary, three objects and three units copied to `east:/var/tmp/trace-grant/`.
- [ ] **Step 266** [S][B] ~2m: the binary under the listener unit's restrictions before the unit is touched (S-ROLL-CALL A5): on east `sudo systemd-run --wait --collect -p User=unheaded-trace-collector -p ProtectSystem=strict -p ProtectProc=invisible -p ProcSubset=pid -p RestrictAddressFamilies='AF_UNIX AF_INET AF_INET6 AF_NETLINK' -p MemoryDenyWriteExecute=yes /var/tmp/trace-grant/trace-collector-go --version`. A real version, exit 0. Not so → stop; nothing on east has changed but the files under `/var/tmp`.
- [ ] **Step 267** [S][B][LIVE] ~4m: on east, the install of Step 238 from `/var/tmp/trace-grant/` (binary, the three objects of the same commit, the three units; `daemon-reload`; `enable --now unheaded-trace-tap.path`; `enable --now unheaded-trace-collector`). Undo: Appendix A4.
- [ ] **Step 268** [V] ~3m: on east, Steps 239 and 240's readings with `lo` as the interface: the listener active, the tap inactive, `CapEff` zeros, nothing attached, `/ready` 200 (subscribed to west's Wotan, one key trusted). On west: `trace-collector-east@east` is on Akira's ballot; east's decoys still answer (`curl -s --max-time 5 'http://[fd00:dead:beef::2]:19150/metrics' | grep -c honeypot`) and their counts are what east's journal explains.
- [ ] **Step 269** [D]: `/ready` 503 → by its reason: the token (is the public half in west's `trust.d` under exactly that name), the allow list (Step 263), the certificate name, the route (Step 259). A decoy count with no journal line → STOP, this is a real page: Stevie, at once. Twice without progress → Appendix A4.
- [ ] **Step 270** [W][C][LIVE] ~10m: east's two scrape targets (`trace-collector` and `trace-tap`, `[fd00:dead:beef::2]:16671`) back in `monitoring/prometheus/prometheus.yml` and `config/victoria/scrape.yml`, and `east` added to `TRACE_GRANT_HOSTS` in west's `compose.env` with the dashboard recreated (`--no-build`); a commit on develop after `scripts/check-prometheus-rules.sh`. `q 'up{host="east",job=~"trace-.*"}'` → 1 and 1. Undo: `git revert` of that commit, alone in its command.
- [ ] **Step 271** [B][LIVE] ~6m: the first grant on east, with Stevie's own key or his hand on the page: `latency` for 3 minutes; east's tap `active` inside 5 s and `inactive` after; on west's dashboard east's latency shows with the selector on east and not with it on west (the `host` field, Steps 115 and 169).
- [ ] **Step 272** [V]: east idle again by Step 268's readings; `unheaded-cli trace list` shows the row.
- [ ] **Step 273** [B][LIVE] ~1m: the 7 hour grant (Q11): `--host east --scope flow,latency,packet --for 7h --reason "FND-044 verify"`, asked by Stevie.
- [ ] **Step 274** [V] ~10m, six hours later: FND-044's line on east: `. $T/q.sh; q 'sum(rate(process_cpu_seconds_total{host="east",job=~"trace-collector|trace-tap"}[1h]))'` under 0.05; `q 'trace_collector_latency_map_entries{host="east"}'` present; `q 'trace_collector_latency_decode_errors_total{host="east"}'` 0; the installed object passes (`LATENCY_PROBE_OBJ` pointed at a copy of east's file, `TestBuiltLatencyProbeSpec`). To `$S/fnd-044.txt`. At 7 hours the tap is gone by itself.
- [ ] **Step 275** [STEVIE][W]: with his word: FND-044 closed in `compliance/findings/register.yaml` with `$S/fnd-044.txt` as the evidence, on a branch, the whole suite run (Go tests outside `compliance/` read the register), merged under ruling 3. `compliance-evidence well sync` is a live write to the Well and is his to say.
- [ ] **Step 276** [V]: **PHASE 10 EXIT GATE**: east idle; its decoys untouched; `$S/east.txt` holds Steps 258 to 274; FND-044 closed, or one line saying what it waits for.

**Definition of done**: nothing on east changed without Stevie present; the same binary and objects on both hosts, from one commit.

## PHASE 11: THE DAY AFTER, AND THE CLOSE (Steps 277-286)

**Goal**: a day of real use is read, and every record says what is true. **Time**: 1 hour. **Agent**: coordinator.

- [ ] **Step 277** [B] ~5m: a day after Step 255, on west: `. $T/q.sh; q 'sum by (reason) (increase(unheaded_trace_grant_refused_total[24h]))'; q 'increase(unheaded_trace_tap_starts_total[24h])'; q 'avg_over_time(rate(process_cpu_seconds_total{job="trace-collector"}[30m])[24h:30m])'; q 'count_over_time(ALERTS{alertname=~"Trace.*",alertstate="firing"}[24h])'`; the day's rows by `unheaded-cli trace list` with his key, or read by him.
- [ ] **Step 278** [V]: no refusal but `other_host` (once east is on the bus) and the drills'; no `TraceTapWithoutGrant`; the listener's day under D18's bars; every row has an end. Otherwise the cause is found before Phase 10 starts.
- [ ] **Step 279** [DOC-UPDATE] ~20m: ADR-155's note (Step 197) gains the measured numbers and the dates each host went idle; `ADR-INDEX.md`; `wiki/Trace-Grants.md`'s numbers; this file's boxes and a section "What was done" at its end.
- [ ] **Step 280** [DOC-UPDATE] ~15m: FND-044's `plan` field if Phase 10 has not run ("east waits on S-TRACE-GRANT Phase 10"), on a branch with the whole suite; one timeline entry with its JSON and YAML mirrors as the last entry was made; `~/tmp/next.md`.
- [ ] **Step 281** [C]: commit, files by name.
- [ ] **Step 282** [B]: `cd $R && git log --format='%h %G? %s' origin/develop..develop | grep -v ' G ' | head -40`: every commit not signed is listed in the hand-off for a re-sign before the push.
- [ ] **Step 283** [B]: `git -C $R worktree remove $C; git -C $R worktree list; git -C $R status --short`
- [ ] **Step 284** [STEVIE]: the runbook manifest's seal (`scripts/runbook-manifest.sh --seal <key>`) and the new runbook's approval; ADR-155's status; the push; whether `$BK` on both hosts goes after 14 days.
- [ ] **Step 285** [W]: `$S/handoff.md`: what runs where, the measured table, every `[STUCK]`, every ask still open, what was found outside the plan.
- [ ] **Step 286** [V]: **PLAN EXIT**: `git -C $R status --short` shows only `?? demos/doom/`; west and east idle unless someone is looking; nothing pushed.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A0. Tracing must stop now, on any host.** `sudo systemctl stop unheaded-trace-tap.path unheaded-trace-tap.service`. The tap's exit drops every link. The listener keeps running and says `load_failed`; the dashboard shows it. To allow tracing again: `sudo systemctl start unheaded-trace-tap.path`.

**A1. West's new collector misbehaves (Steps 238 to 241).** `sudo systemctl disable --now unheaded-trace-tap.path; sudo systemctl stop unheaded-trace-tap unheaded-trace-collector; sudo cp -p $BK/trace-collector-go /usr/local/bin/; sudo cp -p $BK/packet-marker $BK/flow-tracker $BK/latency-probe /usr/local/lib/unheaded/ebpf/; sudo cp -p $BK/unheaded-trace-collector.service /etc/systemd/system/; sudo rm -f /etc/systemd/system/unheaded-trace-tap.service /etc/systemd/system/unheaded-trace-tap.path; sudo test -f $BK/trace-collector.env && sudo cp -p $BK/trace-collector.env /etc/unheaded/; sudo systemctl daemon-reload; sudo systemctl start unheaded-trace-collector`. The old collector traces at once, as before. The old binary's `--unified` works with the old unit only; never the old unit with the new binary (Step 75 makes that fail loudly).

**A2. Something of the collector's is still attached while idle.** It should be impossible (D4). Read first: `sudo bpftool link show; sudo bpftool net show dev br-unhe-data; pgrep -a trace-collector`. A tap process still alive → `sudo systemctl kill unheaded-trace-tap`. An attachment with no process → it was made by netlink: `sudo ip link set dev br-unhe-data xdpgeneric off` and, for a clsact filter, `sudo tc filter del dev br-unhe-data ingress; sudo tc filter del dev br-unhe-data egress`; then this is a defect in Step 104, a finding, and west goes back by A1 until it is fixed.

**A3. Wotan does not come back on the new copy (Step 236).** `sudo docker logs --tail 40 unheaded-wotan` names the line (a bad key is fatal at start). `sudo cp -p $BK/wotan.yaml $BK/signing-keys.conf /etc/unheaded/wotan/`, the image tag back, `up -d --no-deps --no-build wotan`. Every service reconnects by itself; the old collector never stopped tracing.

**A4. East's install misbehaves (Steps 267 to 269).** On east: `sudo systemctl disable --now unheaded-trace-tap.path unheaded-trace-collector; sudo rm -f /etc/systemd/system/unheaded-trace-tap.service /etc/systemd/system/unheaded-trace-tap.path; sudo cp -p /var/backups/trace-grant/unheaded-trace-collector.service /etc/systemd/system/; sudo cp -p /var/backups/trace-grant/trace-collector-go /usr/local/bin/; sudo systemctl daemon-reload`. East is then as T4 left it: installed, stopped, disabled. Its decoys are checked before leaving (Step 268's last line).

**A5. The tap starts over and over.** The path unit starts it while the lease exists; the listener withdraws the lease after five starts in ten minutes (Step 84) and systemd stops at twenty (Step 118). `journalctl -u unheaded-trace-tap -n 40`; `systemctl status unheaded-trace-tap.path` (a path unit that hit its trigger limit is `failed`: `sudo systemctl reset-failed unheaded-trace-tap.path && sudo systemctl start unheaded-trace-tap.path` once the cause is fixed). Until then tracing is off, which is the safe side.

**A6. The dashboard does not start with the new settings (Step 244).** Remove the two lines from `compose.env` (or the file from `$BK`), the image tag back, recreate. Without a grant key the routes answer 503 and the panels say tracing cannot be turned on from here; the collector stays idle.

**A7. West runs out of memory.** One heavy run at a time, under `heavy`'s limits; never beside a reviewer. ssh has memory of its own and listens on 7375.

**A8. gpg is locked.** `--no-gpg-sign`, the hashes in the hand-off, re-signed once he has cached the key, before the push.

**A9. The merge turned a rule red on west (Step 222).** `git revert -m 1 <merge>` alone in its command is the rollback: Prometheus reads the rules from the main checkout every 30 s.

## APPENDIX B: THE REVIEWER'S BRIEF

A fresh agent with no part in the code. It gets the range, never a conclusion.

> You are reviewing code you did not write: `<range>` in `<worktree>`. Read `docs/adr/ADR-155-tracing-off-until-a-signed-grant.md` and Appendix D of `docs/battle-plans/S-TRACE-GRANT-battle-plan.md`, then the diff. Change nothing in the tree. As a hostile reader, try:
> - to turn tracing on without a message the dashboard signed for this host: a replayed grant, another host's grant, a grant signed by a `config.*` key, an unsigned one through the polling path, a lease file you write yourself;
> - to keep tracing on past its end: a revoke that is lost, a clock stepped back, a renewal past 24 hours, a tap that outlives its lease, an attachment that outlives the tap;
> - to widen it: a scope the grant did not name, a scope the binary does not know, a second grant that changes the first;
> - to turn it on as the wrong person: an observer, a service token, an API key with no owner, a heartbeat from a hidden tab;
> - to make the collector work hard or grow: a flood of grants, of revokes, of bad signatures, a huge payload, a huge lease file;
> - to make a page or a metric say "off" while a program is attached, or "on" while none is;
> - to find a capability, a credential, a private key or a real MAC address where none should be.
>
> For each check you believe in, weaken it in a copy (`go test -overlay` from a scratch directory) and see whether a test goes red. Run only package-level tests, inside `systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M`, with `-p 2 -race`; never `./...`; no sudo, no docker, no ssh. Write `<file>`: the method in five lines; a table `id | severity (critical, high, medium, low) | file:line | what an attacker does | how to see it fail | fix`; the last line exactly `VERDICT: ready` or `VERDICT: not ready`.

## APPENDIX C: WHO DOES WHAT, AND HOW LONG

| Phase | Who | Beside | Needs | Time |
|---|---|---|---|---|
| 0 preflight | coordinator, root for Steps 10 and 19 | none | Step 1 | 1.5 h |
| 1 `pkg/tracegrant` | build agent 1 + reviewer | Phase 2 | 0 | one night |
| 2 Wotan | build agent 2 + reviewer | Phase 1 | 0, Q8 | half a night |
| 3 listener | build agent 3 + reviewer | Phase 5 | 1, 2 | one night |
| 4 tap and units | build agent 4 + reviewer; coordinator as root for Step 126 | Phase 5 | 3 | one night |
| 5 issuer and the Well | build agent 5 + reviewer | Phases 3, 4 | 1, 2, the migration number | one night |
| 6 panels and CLI | build agent 6 + reviewer | Phase 7 | 4, 5 | one night |
| 7 alerts, runbooks, documents | build agent 7 + reviewer | Phase 6 | 4, 5 | one night |
| 8 together, reviewed, merged | coordinator (+ one agent for Steps 204 to 208), one whole reviewer, three heavy runs | none | 1 to 7 | one night |
| 9 west | coordinator, root | none | 8 | 3 h, then a day |
| 10 east | coordinator with Stevie | none | 9, his word | 1.5 h, 7 h unattended, 15 m |
| 11 close | coordinator | none | 9 (10 may follow) | 1 h |

**Critical path**: 0 → 1 → 3 → 4 → 6 → 8 → 9 → 11. Phases 2, 5 and 7 ride beside it.

**Estimate**: night 1: Phase 0, then 1 beside 2. Night 2: 3 beside 5. Night 3: 4, with 5's review. Night 4: 6 beside 7. Night 5: 8. Then one evening for west and a day of soak, and one sitting for east. Five nights of build, six with the usual one that goes to a review's findings. Stevie's own time: the asks (three rounds), Step 256 (ten minutes), the east sitting (about two hours across a day), Step 284.

**Skip protocol**: a `[STUCK]` step in Phases 1 to 7 stops only its own phase and what needs it; Phase 8 does not start with a phase stuck. In Phases 9 and 10 a `[STUCK]` step is followed by its undo, never by the next step.

## APPENDIX D: THE WIRE, THE RULES, THE STATES

**Topic**: `config.trace.grant` (`tracegrant.Topic`), under the signed prefix `config.trace.`. Published over gRPC only.

**A grant** (the payload, UTF-8 JSON, at most 4 KiB, no field beyond these):

```json
{"v":1,"type":"grant","id":"6f1c…32 hex","host":"west","scope":["flow","latency"],
 "kind":"lease","granted_at":1798100000000,"until":1798100090000,
 "by":"stevie","reason":"dashboard viewers"}
```

| Field | Rule |
|---|---|
| `v` | 1 |
| `type` | `grant` or `revoke` |
| `id` | 32 lower-case hex, random, made by the issuer; one per approval; a renewal keeps it |
| `host` | the collector's `TRACE_HOST`; exact match; one grant, one host |
| `scope` | sorted, unique, non-empty, from `flow` (flow-tracker, TC), `latency` (latency-probe, eight kprobes), `packet` (packet-marker, XDP) |
| `kind` | `lease` (viewers) or `timed`; for the record only, the rules are the same |
| `granted_at`, `until` | Unix ms; `until - granted_at` ≤ `TRACE_GRANT_MAX`; a renewal moves `until` only |
| `by`, `reason` | who asked and why, at most 128 and 200 bytes, no control characters; shown and logged, never trusted |

**A revoke**: `{"v":1,"type":"revoke","id":"…","host":"west","by":"…","reason":"…"}`, same topic, same signature.

**What is signed**: Wotan's topic signature, version 2 (`wotansig.Canonicalize`): SHA-256 of `"wotan/topic-sig/v2"` ‖0‖ topic ‖0‖ sender ‖0‖ `signed_at` (int64 big-endian, ms) ‖ payload, signed with ML-DSA-87. The signature, the public key, the algorithm and `signed_at` travel beside the payload in the event; `signed_at` is the grant's issue time for the freshness rule. Nothing is signed twice and the payload carries no signature of its own.

**Who signs**: `dashboard-backend`, with the key `dashboard-trace-grant`, made on the host by `unheaded-keygen -algo mldsa87` (private half `/etc/unheaded/keys/dashboard-trace-grant.key`, 0400, the dashboard's uid, reaching the container as a compose secret; never in Git). It signs only after its own check of a person's role (D9).

**Where the public half lives**: in Wotan's host copy, under `config.trace.` (one line in `/etc/unheaded/wotan/signing-keys.conf`), so Wotan refuses anything else at publish; and on every collector's host as `/etc/unheaded/keys/dashboard-trace-grant.pub` (0444), named in `TRACE_GRANT_PUBKEY_FILES`, so the listener and the tap each check it themselves. A rotation is a second line and a second file for the overlap; the issuer's next re-publication is signed with the new key.

**The rules, in order** (`tracegrant.Verify`, then `Table.Apply`). The first that fails refuses the message with that reason.

| # | Rule | Reason |
|---|---|---|
| 1 | under the rate limit (before any other work) | `rate` |
| 2 | payload at most 4 KiB; the event carries a signature | `oversized`, `unsigned` |
| 3 | the topic is `config.trace.grant` | `topic` |
| 4 | the sender Wotan verified is in `TRACE_GRANT_SIGNERS` | `sender` |
| 5 | the public key is one of the trusted files (none readable: `no_trusted_key`) | `key` |
| 6 | the signature verifies (`wotansig.VerifyEvent`; the ML-DSA-65 date is `mlsig`'s) | `signature` |
| 7 | the payload parses, strictly | `malformed`, `version` |
| 8 | `host` is this host | `other_host` |
| 9 | a grant only: `signed_at` not more than 30 s ahead and not more than `TRACE_GRANT_MAX_AGE` behind; `until` in the future and within `TRACE_GRANT_MAX` of `granted_at` and of `signed_at` | `future`, `stale`, `expired`, `too_long` |
| 10 | every scope is known to this binary and allowed on this host; one unknown refuses the whole grant | `unknown_scope`, `scope_not_allowed` |
| 11 | the id is not revoked; not a different grant under a known id; room in the table | `revoked`, `conflict`, `too_many` |
| 12 | then: new → start; same `until` → nothing; later `until` → renew; earlier → nothing | `duplicate`, `shorter` (counted, not refusals) |

A revoke passes rules 1 to 8 and is then applied whatever its age: it ends the grant if live, and the id is remembered until the grant's `until` (24 h if unknown).

**Replay, in one place**: Wotan refuses a signature it has seen or one more than 5 minutes off its clock. The listener refuses a grant older than 5 minutes, one whose `until` has passed, and one whose id was revoked. The issuer publishes each revoke again every 30 s until the grant's `until`, so a collector that forgot (a restart) learns it again inside 30 s. A replay can therefore never start tracing after a grant's `until`, and after a revoke it can last at most one re-publication.

**The states** (the listener's; the tap is a process that exists in `loading`, `tracing` and `unloading`):

| From | Event | To | What happens |
|---|---|---|---|
| idle | a valid grant | loading | the lease is written; systemd starts the tap |
| idle | anything refused | idle | counted by reason; nothing written |
| loading | the tap's status names every scope `attached` | tracing | one journal line; metrics |
| loading | a scope `failed`, another attached | tracing | the failed scope shows as failed (D15) |
| loading | every scope failed, or no status in `TRACE_LOAD_TIMEOUT` | unloading | lease withdrawn; `load_failed`; no new try for `TRACE_LOAD_BACKOFF` |
| tracing | a renewal | tracing | `until` moves; the lease is rewritten |
| tracing | a grant or revoke that changes the union of scopes | loading | the lease is rewritten; the tap exits and is started again with the new set |
| tracing | the last grant's `until` | unloading | lease removed; cause `expired` |
| tracing | a revoke of the last grant | unloading | lease removed; cause `revoked` |
| tracing | a revoke and an expiry of the same id together | unloading | one end, the first cause; the other is a counted no-op |
| tracing | the bus gone for `TRACE_BUS_LOSS_GRACE` | unloading | lease removed; cause `bus_lost` |
| tracing | the trusted key gone at a reload | unloading | cause `key_untrusted` |
| tracing | the tap died | loading | systemd starts it again while the lease exists; five starts in ten minutes → unloading, `tap_failed` |
| tracing | the tap reached `RuntimeMaxSec` | loading | as above; a grant renewed past 25 h of one run sees a gap of about a second |
| unloading | the tap's status file is gone | idle | one journal line with the cause |
| unloading | the status still there after 10 s | unloading | `unload_slow` counted, a warning each minute; `TraceTapWithoutGrant` fires after 2 m |
| any | the listener stops or dies | (none) | systemd removes its runtime directory; the tap sees no lease inside 2 s and exits |
| (start) | the listener starts | idle | then the topic's held history and the next re-publication are judged like any message (D6) |
| any | `TRACE_ALWAYS_ON=true` in the host's file | always_on | the tap runs from boot with `TRACE_ALWAYS_ON_SCOPE`; grants are still judged and recorded and change nothing; `TraceAlwaysOn` |

**The settings** (each in `wiki/Trace-Grants.md` with its default; none hard-coded):

| Key | Default | Read by |
|---|---|---|
| `TRACE_HOST` | `KINGDOM_NODE`, else the hostname | listener, tap |
| `TRACE_IDENTITY` | `trace-collector` | listener, tap |
| `TRACE_GRANT_PUBKEY_FILES` | `/etc/unheaded/keys/dashboard-trace-grant.pub` | listener, tap |
| `TRACE_GRANT_SIGNERS` | `dashboard-backend` | listener, tap |
| `TRACE_SCOPES_ALLOWED` | `flow,latency,packet` | listener, tap |
| `TRACE_GRANT_MAX` | `24h` | listener, tap, dashboard |
| `TRACE_GRANT_MAX_AGE` | `5m` | listener |
| `TRACE_GRANT_KEY_RELOAD` | `30s` | listener |
| `TRACE_BUS_LOSS_GRACE` | `60s` | listener |
| `TRACE_LOAD_TIMEOUT`, `TRACE_LOAD_BACKOFF` | `20s`, `60s` | listener |
| `TRACE_TAP_MAX_RESTARTS` | `5` in 10 m | listener |
| `TRACE_GRANT_FORGET_ON_RESTART` | `false` (D6) | listener |
| `TRACE_LEASE_POLL` | `1s` | tap |
| `TRACE_TAP_METRICS_ADDR` | `127.0.0.1:16670` | tap, listener |
| `TRACE_ALWAYS_ON`, `TRACE_ALWAYS_ON_SCOPE` | `false`, all three | tap, listener |
| `TRACE_IFACE` | `br-unhe-data` (as today) | tap |
| `TRACE_GRANT_SIGNING_KEY_FILE` | none: no key, no grants | dashboard |
| `TRACE_GRANT_HOSTS` | empty: no host can be granted | dashboard |
| `TRACE_GRANT_REASSERT` | `30s` | dashboard |
| `TRACE_LEASE_TTL`, `TRACE_VIEWER_IDLE` | `90s`, `45s` | dashboard |
| `RuntimeMaxSec` of the tap unit | `25h`, by a drop-in | systemd |

**One process instead (D3's override).** Phases 1, 2, 5, 6 and 7 do not change. Phase 3's state machine drives an in-process loader in place of the lease file; Phase 4 loses the tap mode and the two new units and gains per-scope unload inside one process (`NativeLoader.Unload`, `LatencyKprobeLoader.Close`) with a root test that nothing stays attached after each; the unit keeps its three capabilities for good, and Target line 1 reads "no BPF object" without "no capability". About a night less to build; the capability is then a standing one.

## APPENDIX E: ABUSE CASES AS TESTS

Each is a test at the package level (the phase named) and again at the level of the whole in Step 205.

| # | Abuse | What must happen | Where |
|---|---|---|---|
| A1 | a captured grant published again inside its life | `duplicate`: nothing changes | P1 Step 35, P3 Step 81 |
| A2 | a captured grant published again after its revoke | `revoked`; after a listener restart, refused again inside one re-publication of the revoke | P1 Step 36, P3 Step 86, P5 Step 136 |
| A3 | a captured grant published again after its `until`, or more than 5 minutes after it was signed | `expired`, `stale` | P1 Step 32 |
| A4 | a grant for another host | `other_host`, counted, nothing loaded; no warning noise | P1 Step 30, P3 Step 81 |
| A5 | a scope this binary does not know, alone or beside known ones | `unknown_scope`: the whole grant refused, nothing loaded | P1 Step 30, P4 Step 110 |
| A6 | clock skew: the signer ahead, the signer behind, the collector's clock stepped back six hours during a grant, a collector booted with a wrong clock | `future`, `stale`; the grant still ends on time by the monotonic bound; nothing accepted until the clock is right | P1 Steps 32, 35; P4 Step 113 |
| A7 | a flood of grants: valid with new ids, invalid, oversized | `rate` before any signature work; `too_many` at 16 live; memory bounded; the listener's CPU under one core for a second and back | P1 Step 39, P3 Step 81 |
| A8 | a revoke racing the expiry of the same grant, both orders | one end, one record; the tap unloads once | P1 Step 36, P3 Step 84 |
| A9 | the signing key rotated while a grant is live: with an overlap, and with the old key removed first | with overlap no gap; without, tracing stops inside one key reload and resumes at the next re-publication under the new key | P3 Step 89, P4 Step 113 |
| A10 | a grant signed by a general `config.*` key, or by the right key from the wrong identity | refused by Wotan at publish; refused by the listener (`key`, `sender`) if it arrives anyway | P2 Steps 53, 61; P1 Step 30 |
| A11 | an unsigned grant by the polling path; a lease file written by hand; a lease with one bit changed | `unsigned`; the tap loads nothing and exits | P1 Step 41, P3 Step 81, P4 Step 108, Step 207 |
| A12 | the wrong person: an observer, a service token, no login, a heartbeat from an observer's page | 403, 403, 401, 204 with nothing started | P5 Step 141 |
| A13 | the bus unreachable at start, and lost while tracing | idle; unloaded after the grace | P3 Step 86 |
| A14 | the tap killed without warning while tracing | the kernel holds nothing of it afterwards | Appendix G R4 |
| A15 | a renewal that would carry a grant past 24 hours | the lease ends there; a new id and a new row begin | P1 Step 35, P5 Step 133 |

## APPENDIX F: WHAT "IDLE" MEANS, MEASURED

Idle is not "the collector is quiet". It is every row of this table at once.

| Reading | How it is read | Root | Before (west, 2026-12-24, tracing) | Bar when idle | After (Step 252) |
|---|---|---|---|---|---|
| the tap unit | `systemctl is-active unheaded-trace-tap.service` | no | no such unit | `inactive` | |
| the listener's capabilities | `grep CapEff /proc/<pid>/status` | no | `000000c000001000` | `0000000000000000` | |
| BPF descriptors in the listener | `unheaded_trace_bpf_descriptors` (its own `/proc/self/fdinfo`) | no | not exported; 3 programs, their maps and 10 links held | 0 | |
| XDP on the interface | `ip -d link show <iface> \| grep -c prog/xdp` | no | 1 (`xdpgeneric`, id 147) | 0 | |
| the collector's programs in the kernel | `bpftool prog show`, `bpftool net show dev <iface>` | yes | packet_marker, flow_tracker, 8 kprobe programs | none | |
| kprobes on the four TCP functions | `/sys/kernel/debug/kprobes/list` | yes | 8 | 0 | |
| what the collector says | `/health` `trace.state`; `unheaded_trace_active{scope}` | no | (no such field) | `idle`; 0, 0, 0 | |
| CPU | `rate(process_cpu_seconds_total{job="trace-collector"}[30m])` | no | 0.014 of a core | under 0.005 | |
| memory | RSS; the cgroup's `MemoryCurrent` | no | 22 MB; 68 MB | under 30 MB; under 40 MB | |
| the same, tracing with all three scopes | listener + tap | no | 0.014; 22 MB; 68 MB | within a fifth of "before" | |

A test proves the first four without root and without `bpftool`: Step 77 (the listener never calls a loader and counts its own descriptors), Step 110 (only the named programs are asked for), Step 121 (the unit files). Appendix G proves the kernel's side as root. `bpftool` is used by the coordinator as a second opinion, never by the code.

## APPENDIX G: ROOT TESTS, FOR THE COORDINATOR ONLY

Written by build agent 4 (Step 123) and, for R7 and R8, in Phase 8; run only by the coordinator, one at a time, nothing heavy beside them: `cd <worktree> && (cd ebpf && CARGO_TARGET_DIR=target/load-gate/default cargo build --release --locked -p packet-marker -p flow-tracker -p latency-probe) && go test -c -o $S/tc.test ./$TC && sudo env TRACE_OBJ_DIR=$PWD/ebpf/target/load-gate/default/bpfel-unknown-none/release LATENCY_PROBE_OBJ=$PWD/ebpf/target/load-gate/default/bpfel-unknown-none/release/latency-probe $S/tc.test -test.run 'Root' -test.v 2>&1 | tee $S/root-N.txt | tail -30`. XDP and TC attach to a veth pair in a network namespace the test makes and removes; kprobes are host-wide for the seconds a test holds them, as the live collector's are. West's live collector keeps running beside them.

| # | Test | Passes when |
|---|---|---|
| R1 | `TestRootIdleHoldsNothing` | a listener run for 10 s with no grant: no BPF descriptor in its `fdinfo`, the veth has no program, the count of kprobes on the four functions is what it was before |
| R2 | `TestRootLatencyOnly` | a lease with `latency`: exactly eight kprobe links, no XDP, no TC; the lease removed: gone inside 2 s |
| R3 | `TestRootFlowAndPacket` | a lease with `flow` and `packet`: an XDP link and a TCX link on the veth, no kprobe; a scope dropped from the lease: the tap exits and comes back without it |
| R4 | `TestRootKilledTapLeavesNothing` | `SIGKILL` to the tap while all three scopes are attached: one second later the kernel holds none of it (A14, the proof of D4) |
| R5 | `TestRootLinkOnlyRefusesNetlink` | on a veth that already carries a netlink-attached XDP program the link cannot be made: `ErrLinkRequired`, the scope `failed`, and the veth's program is still the first one |
| R6 | by hand, two commands | the tap binary under `sudo systemd-run --wait --collect -p User=unheaded-trace-collector -p AmbientCapabilities='CAP_BPF CAP_PERFMON CAP_NET_ADMIN' -p CapabilityBoundingSet='CAP_BPF CAP_PERFMON CAP_NET_ADMIN'` with a test lease loads all three in the namespace; the same binary with both properties empty is refused by the kernel (`EPERM`) and exits non-zero having attached nothing |
| R7 | `TestRootWholeCycle` (Phase 8) | the real listener and the real tap, a supervisor in the test standing in for the path unit, an in-process Wotan: grant, attach, revoke, detach, for each scope and for all three |
| R8 | `TestRootHundredCycles` (Phase 8) | 100 grants and revokes: no BPF object left, the listener's descriptor count unchanged, the test's cgroup memory back within a tenth of its start |

Known and not this plan's: `pkg/cartridge` `TestLoad_VerifierBudget` fails as root today.

## APPENDIX H: WHAT READS TRACE DATA TODAY, AND THE DOCUMENTS THAT SAY "ALWAYS ON"

**The dashboard's panels with no data** (`cmd/dashboard-backend/static/dashboard.js`): flow graph "Waiting for eBPF flow data..." (:1398, :1600); active connections, an empty table (:1796); latency hero "No latency data yet. Waiting for eBPF events…" (:1924); per operation "no <op> measured in the last 60 s" or "<op> is not measured on this host" (:2051); P99 trend "Accumulating p99 trend…" (:2100), old lines kept; the Overview's eBPF tiles keep their last totals; `/api/v1/traces` serves its buffer of old events; `/api/v1/ebpf/stats` says `active: true` whenever the ingestor is configured. Tests that pin these: `jstest/latency.cjs:39,81`, `jstest/ebpf_inactive.cjs`. Server side: the ingestor subscribes `traces.packet`, `traces.flow`, `traces.latency` (`internal/ebpf/ingestor.go:209`), the streamer `traces.correlated` (`main.go:539`); collector metrics come through VictoriaMetrics (`internal/server/vmqueries.go:223`). No other service subscribes to `traces.*`.

**Rules and probes**: `monitoring/prometheus/rules/collector.yml` (two rules), `rules/logs.yml:218` (`LogSilence`), `observability/alerting/policy.yaml:282`, `configs/health-sweep-west.targets:8`, `config/logging/sources.yaml:172,837`, `scripts/qa-smoke.sh:180`, both scrape configs, Grafana's generic `up` panels.

**Documents** (Steps 195 to 197): `wiki/eBPF-Programs.md`, `Systemd-Units.md`, `Microservices.md`, `Service-Dashboard-Backend.md`, `Alerting.md`, `System-Diagram.md`, `Architecture.md`, `Service-Discovery.md`, `Security.md`, `Port-Registry.md`, `Demo-Script.md`, `Wotan-Topic-Signing.md`, `The-Well.md`, the new `Trace-Grants.md`; `CLAUDE.md` lines 85, 131, 200-201, 253 and the signing paragraph; `docs/LIVE-PATHS.md:70`; `deploy/systemd/README.md:38,156,368`; `docs/ARCHITECTURE.md`; `docs/compliance/privacy/dpia-ebpf-and-zhen-capture.md`; `docs/protocol/openapi.yaml`; `man/trace-collector-go.1` and `man/unheaded-cli.1` (generated); `nixos/modules/services/trace-collector.nix`; runbooks `observe/trace-collector-down.yaml`, `observe/high-latency.yaml`, the new `observe/trace-grant.yaml`, and `runbooks/MANIFEST.sha256`; ADR-155 (a note), `ADR-INDEX.md`, ADR-139, ADR-144; FND-044 in the register (Stevie's word).

---

*S-TRACE-GRANT, forged 2026-12-24. 12 phases, 286 steps. Paper until Stevie lifts the freeze for it.*

