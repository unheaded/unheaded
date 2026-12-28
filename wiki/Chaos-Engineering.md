# Chaos Engineering: Yaldabaoth

Yaldabaoth (`services/yaldabaoth`) is the chaos engine; `chaos-controller` (`cmd/chaos-controller`, port 19012) is the one process that runs it. Every fault is an `Experiment` that passes a blast-radius allowlist, writes its revert recipe to a journal, is checked against the Kingdom SLOs, and is reverted when it ends, is aborted, times out, or the controller dies. ADR-107 (Proposed) is the envelope; S-REAL-STEEL Phases 10-14 built and proved it. Game day 1 (2026-10-26) ran every injector live: [[Game Days|Game-Days]].

Before 2026-10-23 none of this touched anything: the injectors logged and returned nil, probes always succeeded, and the controller announced "injected" for rules that reached nothing. Those paths are gone (`TestNoFakeInjectorSourcesLeft` scans for them).

## The envelope (ADR-107, D-16..D-20)

| | |
|---|---|
| One engine (D-16) | `chaos-controller` builds `yaldabaoth.Service`; the legacy `/api/v1/chaos/inject` rules and GameDay stages run as experiments through it. No experiment type has a built-in injector; a type without one is refused (501 `no_injector`), never reported as a success. **Dry run is the default**: only `CHAOS_DRY_RUN=false` injects anything |
| Allowlist (D-17) | `/etc/unheaded/chaos/allowlist.yaml` (seed `configs/chaos/allowlist.yaml`, strict YAML: unknown fields are errors) is the only source of what may be broken. Targets are resolved, never named: an LXD instance through Cuirass (managed, project `unheaded`, label `chaos=allowed`), a lab netns/interface by anchored pattern (`^steel[0-9]+$`, `^steel[0-9]+-h$`; may not match a host interface), a systemd unit from the list and only on the host `systemd.host` names (`east` in the seed). `pihole`, `*.target`, `ssh*`, `systemd-*`, `dbus*` are refused even if listed. Limits: `max_concurrent 1`, `max_duration 10m`, `max_loss_percent 50` (of `network_loss`; a `network_partition` is always full loss, bounded by its duration only), `max_delay 2s`. Checked before injection and again by the injector; every refusal is audited, counted (`chaos_refusals_total{reason}`) and published on `chaos.refused` (≤ 10/min). Widening it is a host edit plus a restart, never a request field |
| Abort, three paths (D-18) | `POST /api/v1/chaos/abort` (auth); Wotan `chaos.abort` (an unparsable message still aborts); the file `/run/unheaded/chaos/ABORT`, polled every second, which needs neither Wotan nor auth and refuses new experiments while it exists (the unit's `RuntimeDirectoryPreserve=yes` keeps it across restarts). A stat error on the file counts as present. `packet-chaos` refuses to start while it exists. An abort by any path also ends a game day, between its stages too |
| Audit | every start, refusal, finish, revert and abort is one log line `audit entry recorded` with `user_id` (filled since 2026-12-28): the subject the API's auth verified (for a game day the one who scheduled it), or for `chaos.abort` the sender Wotan verified. `(chaos-controller)`: the program itself, as every revert. `(unverified)`: auth was off where the request came in. `(abort file)`: whoever may write that directory. The list in memory (the last 10,000) ends with the process; the journal keeps the lines |
| Revert journal (D-19) | Before an injector acts, its revert recipe goes to the journal: The Well (`unheaded_ops.chaos_journal`, migration 039, as `ops_writer`) when `WELL_DB` is set, else `CHAOS_STATE_DIR/journal.json` (0600, atomic). In the Well a revert is a new `reverted` row in `chaos_journal_transitions`, never an edit; each host reads only its own rows (`KINGDOM_NODE`, else the hostname); `WELL_DB` set and the Well down means the controller does not start and `revert-all` exits 2, so only set it on a host whose Well outlives the unit. Open file entries are moved into the Well at the first start with `WELL_DB`. Reverted at the end, on abort, by TTL (duration + 30 s), at controller start (replay), and by `chaos-controller revert-all` from the unit's `ExecStopPost` (runs after a crash or SIGKILL). When the API's listener fails, the controller reverts what runs as on a stop and ends with exit 1, so its unit starts it again. An entry is removed only after the injector verifies the fault is gone; otherwise `chaos.revert_failed`, a High finding, and `revert-all` exits non-zero. A running controller tries a failed revert again after `CHAOS_REVERT_RETRY` (30s), doubling to `CHAOS_REVERT_RETRY_MAX` (15m), until the fault is gone; every failed try is logged, published, audited and counted (`chaos_revert_failures_total`), `chaos_reverts_failing` is the number of such faults and `/health` lists them under `stats.failing_reverts`. The experiment's own record keeps `reverted: false` and its finding when a later try succeeds. A damaged journal stops the controller; no state dir means nothing runs |
| Steady state (D-20) | Probes are real HTTP GETs to allowlisted instances at the address Cuirass reports, only when it lies inside the allowlist's `probe_subnets` (seed: west's lxdbr0 `10.10.20.0/24`; absent: `10.10.10.0/24`; an empty or broader-than-/16 list is refused) (loopback, link-local, unspecified, multicast refused; no redirects, no proxy; at most 10 per experiment); their success ratio must reach `min_success_ratio` before injection and they abort only below `abort_below`. The Kingdom SLO guard (`pkg/sloguard`, shared with Sword): every `page: true` SLO's `slo:error_ratio:5m` under 14.4 × (1 − objective). A burning or missing series, or Victoria down, refuses the start; during the run it aborts; after the revert it is part of the verdict. No `VM_URL`: nothing starts |

No experiment starts while a critical alert fires (`pkg/critalert`, refused as `critical_alert`, 409); state unknown allows, with a warning. A running experiment is not stopped. An abort that comes while an experiment is still being checked refuses it (`aborted`, 409). A fault whose revert failed counts towards `max_concurrent` until a later try or `revert-all` has cleared it.

## Experiment types

| Type | Injector | Target kind | Host |
|---|---|---|---|
| `network_delay`, `latency_spike` (alias), `network_loss`, `network_partition` | `tc qdisc replace dev <veth> root handle c4a0: netem ...` on the instance's **host-side veth**, resolved from Cuirass's actual state (`host_veth`), never taken from the request (D-21); or a lab `steel<N>-h`. Revert deletes the root qdisc only if its handle is `c4a0:`, verified with `tc -j qdisc show`; an interface with a root qdisc of its own (an LXD bandwidth limit), or one that cannot be read, is refused, because the revert could not put it back; an interface that is gone (instance deleted) counts as reverted | `lxd`, lab iface | west |
| `container_kill` (`stop` or `kill`) | `POST $CUIRASS/api/v1/containers/{id}/chaos`; refused unless Cuirass reports `enforce: true` and `chaos: true` (no enforce loop means no self-heal). Revert = wait until Cuirass reports `running` + `healthy` within the MTTR budget (default 90 s), else High finding + `chaos.revert_failed`; since `4fd3f877` a target the rolling update deleted meanwhile closes the entry as target gone | `lxd` | west |
| `service_stop` (stop), `process_kill` (`kill --signal=SIGKILL`) | fixed argv `systemctl --no-ask-password {stop|kill|start} <unit>` as `unheaded-chaos`; authorization is a polkit rule rendered from the allowlist (`chaos-controller render-polkit`, `deploy/polkit/60-unheaded-chaos.rules.tmpl`; a test fails if they diverge). Refused unless `os.Hostname()` is the allowlist's `systemd.host` and the unit is active (the revert starts it). Revert = `start`, verified with `is-active`; after a kill it leans on `Restart=` and starts only if still inactive after 30 s | `systemd` | east |
| `packet_chaos` | loads `yaldabaoth-ebpf` (`YALD_OBJ`, default `/usr/lib/unheaded/ebpf/yaldabaoth-ebpf`, which the `unheaded-chaos-controller` deb installs root-owned; the object and its directories must be root's, or a build tree takes `YALD_ALLOW_UNTRUSTED_OBJ=1`), attaches TCX egress on a lab interface matching `^steel[0-9]+-h$`, pins `CHAOS_TARGETS`/`CONFIG`/`STATS` under `/sys/fs/bpf/unheaded/chaos/<nonce>/`, builds the netem tree `c4a0:` prio / `fw` filter on skb mark `0xC4A05` / band 3 netem (D-24). Only packets whose flow label is enrolled get the Monad CHAOS flag (bit 7, octet 0x07, frozen v0x01) and the mark; nothing else is shaped. Never on a physical NIC. Lab path: `chaos-controller packet-chaos --iface steel0-h --flow-label 0x5EE1 --mode marker --loss 50 --duration 5m [--dry-run]` | lab iface | west |
| `http_error` | **refuses**: "not supported: deploy a faulty build instead" (steel-echo `STEEL_ERROR_RATE`, D-22) | | |
| `cpu_stress`, `memory_stress`, `disk_stress`, `dns_failure`, `time_skew`, `node_drain`, `resource_exhaustion`, `custom` | **refuse** "not implemented" (501). They had no injector; now they say so | | |

Writes need the admin, operator or service role (an `AUTH_API_KEYS` key is service); reads also take observer. Request shape (`POST /api/v1/chaos/experiments`, `X-API-Key`):

```json
{"name":"rs-netem-1","type":"network_delay",
 "target":{"kind":"lxd","id":"steel-echo-v2-0"},
 "parameters":{"delay_ms":200,"jitter_ms":20},
 "schedule":{"duration":"120s"},
 "rollback":{"automatic":true}}
```

Unknown parameters are refused. The record carries `status` (`running|completed|aborted|failed`), `resolved` (what the allowlist resolved the target to), and `results{success, hypothesis_valid, reverted, steady_state_probes, guard_before, guard_after, findings, abort_reason}`.

## Measured live (west and east, 2026-10-26)

| What | Number | Where recorded |
|---|---|---|
| netem 200 ms ± 20 on one replica's host veth | `/health` RTT 0.38-0.41 s on the target, 0.2 ms on the others; qdisc gone and journal empty after 120 s | plan Step 306 |
| crash revert: `kill -9 $MainPID` with a 10 min netem in place | qdisc gone **0.12 s** after the kill (`ExecStopPost revert-all`); unit back at +6 s | Step 308 |
| same drill with `systemctl kill -s SIGKILL` | kills the whole cgroup, ExecStopPost included; the qdisc went 5.15 s later when the restarted controller replayed the journal (D-19's start path). Use `kill -9 $MainPID` for the crash drill | Step 307 |
| container kill → Cuirass restart (MTTR) | 24.4 s (Phase 11, a sync boundary away); 1.7 s (game day B) | Steps 311, 368 |
| negatives: `pihole`, a managed instance without `chaos=allowed` | both 403, `chaos_refusals_total{reason="allowlist"}` 2, zero requests reached Cuirass | Step 311 |
| `service_stop` timeguru on east 60 s | inactive at +10 s, east dashboard `degraded`; active and `/health` 200 at +80 s; journal empty | Steps 325-326 |
| `process_kill` SIGKILL on east | `Restart=` brought it back at +8 s, `NRestarts` 0→1 | Step 328 |
| least privilege on east | as `unheaded-chaos`, `systemctl stop ssh.service` and `stop unheaded-kev-poller.service` both "Interactive authentication required"; empty `CapabilityBoundingSet` | Step 324 |
| abort of a 10 min netem, HTTP path / file path | reverted in **0.12 s** / **0.88 s**; `chaos_aborts_total{path="http"}`, `{path="file"}` | game day D |
| abort of a packet experiment by the file | TCX program gone 0.42 s after `touch`; `/sys/fs/bpf/unheaded/chaos` empty; re-sent 1000 frames, CHAOS bit clear | Step 349 |
| packet chaos, `marker` + loss 50 % on flow 0x5EE1, 1000 + 1000 frames | 0x5EE1: 474 received, all CHAOS-flagged, CRC ok; 0x5EE2: 1000/1000, flag clear; netem dropped 526; `STATS packets_total=2000 targets_hit=1000`. Non-enrolled Monad bytes identical before/during; enrolled differs only at the flags octet and the CRC | Steps 346, 351 |
| packet chaos, delay 100 ms (game day E) | +104 ms on 0x5EE1 only | Step 371 |
| Kingdom `slo:error_ratio:5m` wotan / dashboard / well | 0 before and after every scenario | game day |

## Querying the journal

With the journal in The Well (any role with SELECT, e.g. `ops_reader`):

```sql
SELECT entry_id, host, kind, fault_type, created_at, expires_at FROM chaos_journal_open;   -- faults that may be in place

SELECT j.entry_id, j.fault_type, j.target, t.occurred_at AS reverted_at, t.note
FROM chaos_journal j LEFT JOIN chaos_journal_transitions t USING (entry_id)
ORDER BY j.created_at DESC LIMIT 20;
```

`kind` is `experiment` (Yaldabaoth) or `packet` (`chaos-controller packet-chaos`).

## Running it

**Install.** `scripts/install-chaos-west.sh` and `scripts/install-chaos-east.sh`: dry run by default, `--apply` as root. They install the root-owned binary (`/usr/local/bin/chaos-controller`), the sysusers account `unheaded-chaos` (uid 16763, `pkg/uids.Yaldabaoth`), `deploy/systemd/unheaded-chaos-controller.service` (full sandbox block, `StateDirectory=unheaded-chaos` 0700, `RuntimeDirectory=unheaded/chaos`, `ExecStopPost=... revert-all`, `Restart=on-failure`), the allowlist and the SLO policy. West adds the drop-in `west-packet-lab.conf` (`CAP_NET_ADMIN` + `CAP_BPF`); east's `east.conf` grants no capability at all and the installer writes the rendered polkit rule to `/etc/polkit-1/rules.d/60-unheaded-chaos.rules`. East has no Go: build on west, rsync the bundle, `--apply --binary=...`. Neither script writes `/etc/unheaded/chaos/chaos.env` (0640 root:unheaded-chaos, by hand): `AUTH_API_KEYS`, `CUIRASS_API_KEY`, `VM_URL`, `WOTAN_ADDR`, `CHAOS_DRY_RUN=false`. Then `systemctl daemon-reload && systemctl enable --now unheaded-chaos-controller`.

**Network reach (2026-10-30):** port 19012 answers only loopback and the peer host (west ↔ east over the P2P link or `wg0`). The `inet unheaded_chaos_guard` table (`deploy/nftables/chaos-guard-{west,east}.nft`) drops everything else, and on west its forward chain also drops LAN and LXD container traffic bound for east's 19012. `unheaded-chaos-guard.service` loads it at boot, before the controller. Stopgap until the default-deny host rulesets land ([[Security]]).

Environment: `HTTP_ADDR` (default `:19012`), `CHAOS_ALLOWLIST`, `CHAOS_STATE_DIR`, `CHAOS_ABORT_FILE`, `CHAOS_SLO_POLICY`, `CUIRASS_URL`, `CUIRASS_API_KEY`, `VM_URL`, `WOTAN_ADDR`, `WOTAN_GRPC_ADDR`, `CHAOS_DRY_RUN`, `CHAOS_REVERT_RETRY`, `CHAOS_REVERT_RETRY_MAX`, `CHAOS_METRICS_ADDR` ([A revert that fails](#a-revert-that-fails)), `YALD_OBJ`, `YALD_ALLOW_UNTRUSTED_OBJ`. Routes: `POST/GET /api/v1/chaos/experiments[/{id}]`, `POST /api/v1/chaos/abort`, legacy `POST /api/v1/chaos/inject` and `/api/v1/chaos/gameday[/status]`, `/health` (lists the registered injector types), `/ready` (503 while no experiment could be started or taken back: auth off, no `VM_URL`, or a revert journal that cannot be used), `/metrics` (`chaos_experiments_total{type,result}`, `chaos_active_injections`, `chaos_reverts_failing`, `chaos_revert_failures_total`, `chaos_aborts_total{path}`, `chaos_refusals_total{reason}`). Mutating routes are 403 unless `AUTH_ENABLED=true`.

**A window** (west): Cuirass with `CUIRASS_ENFORCE=true CUIRASS_PRUNE=true CUIRASS_CHAOS=true` (see [[Containers]]), the monitoring compose stack up so `slo:error_ratio:5m` exists, then experiments. `max_concurrent: 1` means a `container_kill` holds the slot for its revert window (up to 120 s) and the next injection is refused meanwhile (game day A2).

**Stopping it, any of:**

```bash
sudo touch /run/unheaded/chaos/ABORT          # reverts everything; refuses new experiments until removed
curl -X POST -H "X-API-Key: $CHAOS_API_KEY" http://127.0.0.1:19012/api/v1/chaos/abort
sudo systemctl stop unheaded-chaos-controller # ExecStopPost runs revert-all
# dry run again: CHAOS_DRY_RUN=true in chaos.env, restart
# Cuirass side: restart without CUIRASS_CHAOS (the chaos endpoint answers 403 outside a window)
```

Residue check: `tc qdisc show | grep -c c4a0` (0), `bpftool net show | grep -i yald` (nothing), `ls /sys/fs/bpf/unheaded/chaos/` (empty), `GET /api/v1/chaos/experiments` journal `entries: null`; on east `systemctl list-units "unheaded-*"` equals the baseline. By hand if anything remains: `tc qdisc del dev <if> root handle c4a0:`, `bpftool net detach tcx_egress dev <if>` then `rm -rf /sys/fs/bpf/unheaded/chaos/<id>`, `systemctl start <unit>` on east.

## A revert that fails

`ChaosRevertFailing` (`monitoring/prometheus/rules/chaos.yml`, urgency `none`; west only): a fault could not be reverted, or the revert could not be verified. The controller tries again by itself after `CHAOS_REVERT_RETRY` (30 s), doubling to `CHAOS_REVERT_RETRY_MAX` (15 min), without end, and starts no other experiment meanwhile when the limit is one. The alert stays while the fault is in place and goes 15 minutes after the last failed try.

1. What and why: `journalctl -u unheaded-chaos-controller | grep "revert not verified"` names the experiment and the cause; `/health` has `failing_reverts`; the open entries are in the journal ([Querying the journal](#querying-the-journal)).
2. Mend the cause (Cuirass or systemd not answering, an interface gone) and wait for the next try, or restart the controller: it reverts what is left at its start.
3. If it still fails, take the fault out by hand with the residue commands under [Running it](#running-it), then restart the controller so that it finds the fault gone.

The figures come from a listener that has `/metrics` and no API: `CHAOS_METRICS_ADDR`, a comma-separated list, off by default. On west the drop-in `west-metrics.conf` sets `[fd00:dead:beef::1]:19021`, which VictoriaMetrics scrapes from its container; 19012 stays closed to containers. An address that is not up yet is tried every 5 s; a taken port stops the start. The log's `metrics listening` line says it serves. East has no such listener, so a failed revert there shows in its log, on Wotan and in `/health` only.

## Known gaps

- **FND-023** (closed 2026-10-27): `steel-echo load --discover` used to follow Cuirass's actual state alone, which follows its 30 s sync, so a killed replica kept its share of traffic until the next sync (0.9343 in Phase 11, 0.9829 in game day B). The meter now ejects a target on its first connection error and re-admits it only when Cuirass lists it and a probe answers 2xx. Re-run on west: `container_kill` on one of three replicas at 20 rps, availability **0.9961** over 180 s; the 14 errors are the requests already in flight to the dead replica (each waits out the 2 s timeout); Cuirass restarted it in 11.2 s.
- **FND-024** (closed 2026-10-27): the monitoring compose stack that records `slo:error_ratio:5m` was started by nobody, and with it down the guard refuses everything (fail closed). `scripts/kingdom-startup.sh` now starts it first (Phase 0a, before the warm-up silence) and waits for the series (Phase 1b); from a cold monitoring stack all 7 SLO series, the 3 paging ones included, were present 48 s after the start. By hand: `sudo docker compose -f monitoring/docker-compose.yml up -d`.
- East's Wotan does not auto-approve `chaos-controller`, so `chaos.refused` events are not published from east (follow-on in the handoff).
- An allowlisted instance chooses its own address, so a compromised one could point probes at another routable host; only a status bit comes back. Closed 2026-10-27 (S-CLEAN-SLATE M-039): probes reach only `probe_subnets` (`pkg/probenet`); Cuirass's health probe likewise only `CUIRASS_PROBE_SUBNETS` (`docker/compose.cuirass-lxd.yml` sets west's `10.10.20.0/24`).
- `shield-ebpf` no longer reuses the CHAOS flag for blocked-source events, and the Anamnesis event codes moved to the spec's values (E4: `EVENT_CHAOS 0x04`, `EVENT_ANOMALY 0x08`, `6ae71c3f`). The BORN/COMPUTED/DIED codes still differ from the draft; separate escalation.

---

> **Source:** [services/yaldabaoth](../services/yaldabaoth) · [cmd/chaos-controller](../cmd/chaos-controller) · [configs/chaos/allowlist.yaml](../configs/chaos/allowlist.yaml) · [deploy/systemd/unheaded-chaos-controller.service](../deploy/systemd/unheaded-chaos-controller.service) · [deploy/polkit](../deploy/polkit) · [ebpf/yaldabaoth-ebpf](../ebpf/yaldabaoth-ebpf) · [ADR-107](../docs/adr/ADR-107-chaos-safety-envelope.md) · [S-REAL-STEEL battle plan](../docs/battle-plans/S-REAL-STEEL-battle-plan.md) (Phases 10-14, Appendix A)
