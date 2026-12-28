# Akira — Kingdom Health Daemon

Akira checks every Kingdom service, publishes its reports to Wotan, tallies every reporter's votes, and publishes the health band. It implements the percentage-consensus doctrine (ADR-029). It's named after the film.

## Running

| | |
|---|---|
| Container | `unheaded-akira` (compose service `akira`, live on west) |
| Port | 19100 (`pkg/ports.Akira`) |
| Wotan topics | publishes `system.health.reports` (each reporter's checks), `system.health.consensus` (band changes) and `system.health.remediate` (suggestions) |
| Wotan absent | Akira checks without it; it keeps joining its topics in the background, so it may start first. Reports wait in a queue of 1024, so a Wotan that hangs does not hold a sweep. A band change or suggestion Wotan did not take is sent again every 30 s until it does (since 2026-12-28): only the newest per service, and no suggestion for a service that has left CRITICAL. A late one carries the `time` of the change. How many wait: `akira_unsent_changes`; at most 1024, and a restart of Akira forgets them |
| Its listener | without its HTTP listener Akira ends with exit 1 and its unit or compose starts it again (since 2026-12-28; before, it went on unseen) |
| Other voters | every service that calls `discovery.Start` reports its own `/health` every 30 s as reporter `<service>@<host>` (`pkg/healthreport`; host from `$KINGDOM_NODE`). The reporter comes from the token: Wotan stamps each message with the subject it verified (`verified_sender`), a service votes only on its own ballot name, and Akira votes on any service as its node. With `AUTH_ENABLED=true` a report with no verified sender is refused, and `akira_reports_refused_total{reason}` counts every refusal (a full ballot too: at most 1024 services and 64 reporters per service from peers, and this node's own votes are outside those limits), so upgrade Wotan before Akira or Akira tallies only its own checks. The dashboard's Well writer applies the same check, counts refusals in `dashboard_health_reports_refused_total{reason}`, and per run writes rows for at most 1024 services and 64 reporters on each |
| Remediation | entering CRITICAL or PANIC publishes one `{service, host, band, pct, suggested, at}` suggestion to `system.health.remediate` and counts it in `akira_remediate_suggested_total{service}` (`service` is a name from this node's targets, or `other`); restarting stays off by default: `--remediate` restarts `unheaded-<name>` for a service in this node's own targets when two-thirds of reporters see it failing, at most 3 times per outage, then escalates |

## Exec checks

A target with `type: exec` runs a local command instead of an HTTP GET (S-IRON-GATE Phase 10). Exit 0 votes healthy; a non-zero exit, a timeout or a program that cannot start votes failing, and the report's error carries the exit and the output's tail.

```yaml
- name: cert-expiry
  type: exec
  argv: ["/usr/bin/python3", "-B", "/opt/unheaded/scripts/run-runbook.py", "/opt/unheaded/runbooks/pki/akira-cert-expiry-check.yaml"]
  interval: 1h      # between runs each sweep re-votes the last result; empty = every sweep
  timeout: 30s      # default and ceiling; kills the whole process group
  env: {UNHEADED_TLS_DIR: /etc/unheaded/tls}   # optional
```

- argv only: `argv[0]` must be an absolute path, nothing goes through a shell or a PATH lookup.
- Runs as Akira's own uid (`unheaded-akira`, 16731 in compose), stdin `/dev/null`, cwd `/`, environment `PATH`, `LANG` and the target's `env` only (Akira's key and auth settings are not passed on).
- Keeps the last 4 KiB of stdout+stderr.
- `--remediate` never restarts an exec target: it has no unit. At the threshold Akira logs that a human is needed.
- `--remediate` restarts only a service in this node's own targets. Reports on `system.health.reports` are unsigned, so a verdict on any other name is logged, not acted on: each name at most once an hour, 64 names at a time.

`cert-expiry` (`runbooks/pki/akira-cert-expiry-check.yaml`) is the first: it reads every certificate under `/etc/unheaded/tls/<identity>/` (fallback `/var/lib/unheaded/pki`) and fails at 50 % of lifetime left (WARN), 25 % (ERROR), 10 % or expired (exit 2); at 66 % it reports rotation due and passes. It is read-only: rotation is `runbooks/pki/rotate-service-cert.yaml` (dev: `scripts/gen-dev-certs.sh`). A directory Akira cannot list counts as failing, so certificate directories on hosts must be listable by `unheaded-akira` (certs 0644; keys stay 0640/0600). Hosts run it hourly (`configs/akira-{west,east}.yaml`; the runner ships in `unheaded-configs` at `/opt/unheaded/scripts/`); the compose stack runs it hourly too (ADR-147: every sweep cost 2,880 interpreter starts a day in a 0.10-core container) against each listener's certificate mounted read-only under `/etc/unheaded/tls-watch/`. The compose `akira` service runs with `init: true`, which reaps the exec checks' orphans. Compose probes every first-party container with `healthprobe` every 30 s, 3 retries: unhealthy after 90 s (was 10 s × 5).

## Discovered services

With `discover.subnets` in its config (or `--discover-subnets`), Akira reads
`system.discovery` and checks every admitted announcement it has no target
for: sender = the verified identity, address inside the subnets, at most
256 (`[[Service Discovery|Service-Discovery]]`). A configured target wins
over a discovered one of the same ballot name. No subnets: off.

## Bands

`failing_reporters / reporters x 100`, where each reporter's latest report from the last three sweeps counts as one vote:

| % | Band |
|---|---|
| 0 – 12.49 | OK |
| 12.50 – 37.49 | WARN |
| 37.50 – 62.49 | ERROR |
| 62.50 – 87.49 | CRITICAL (auto-remediate from 66.67%) |
| 87.50 – 100 | PANIC |

Health state lands in The Well (`unheaded_ops.service_health_current` / `_transitions`) via dashboard-backend.

## Endpoints and flags

| | |
|---|---|
| `GET /health`, `GET /ready` | liveness; ready while a sweep of every target ended within 90 s (three intervals, as long as its votes count) |
| `GET /metrics` | Prometheus metrics, among them `unheaded_service_ready{service="akira"}`: what `/ready` answers, asked in process every `READY_CHECK_INTERVAL` ([[Expectations]], "ready") |
| `GET /api/v1/status` | current band per service |
| `akira --once` | one sweep, print, exit |
| `--config`, `--node`, `--port`, `--wotan` | config file (refused when it names no target and no `discover.subnets`), node id (default hostname), API port, Wotan HTTP address |

---

> **Source:** [cmd/akira/main.go](../cmd/akira/main.go) · [ADR-029](../docs/adr/ADR-029-wotan-consensus-health-remediation.md) · [pkg/health/consensus.go](../pkg/health/consensus.go)
