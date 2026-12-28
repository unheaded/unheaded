# kev-poller: CISA Known Exploited Vulnerabilities feed

kev-poller keeps CISA's KEV catalog current on a host, tags the entries that name something the Kingdom runs, and announces changes on Wotan (ADR-055). It is what refreshes the [threat register](../docs/security/threat-register.md).

## Running

| | |
|---|---|
| Unit | `unheaded-kev-poller.service` as `unheaded-kev-poller` (no capabilities); enabled on west and east since 2026-10-20 ([[Systemd Units|Systemd-Units]]). Also a Dockerfile stage. |
| Port | 19120 (`pkg/ports.KEVPoller`); the binary defaults to loopback, the unit binds every interface (`KEV_LISTEN`) with `AUTH_ENABLED=true`. East's unit is older: its `/etc/unheaded/kev-poller.env` names loopback and the overlay address (2026-12-15) |
| State | `/var/lib/unheaded/threat-feeds/cisa-kev/`: `latest.json` (as published), `state.json`, `snapshots/` (one per change, 30 days) |
| Wotan topics | `threats.cisa-kev.updates` every good pull; `threats.cisa-kev.delta` when entries are added or removed (chunks of 50, stack entries carry `categories`) |
| Stack file | `--stack` / `KEV_STACK`; the unit reads `/etc/unheaded/kev-stack.yaml`, installed from `config/kev-poller/stack.yaml`: what we run, in KEV's own vendor/product names, exact match |

## Behaviour

- Every 4 hours by default (`KEV_PULL_INTERVAL` in `/etc/unheaded/kev-poller.env`, or `--interval`; 15m..24h; after a failed pull it retries after a minute, doubling to `KEV_RETRY_MAX` / `--retry-max`, 15m, so a host that reaches the internet through another one has a fresh feed a quarter of an hour after that one is back; a wall clock that is set by a minute or more is answered with a pull at once, since the last pull's time was stamped with the wrong one; it was hourly until 2026-11-26) a conditional GET: an unchanged catalog costs a 304. https only, no redirect off https, 32 MiB cap.
- A catalog replaces the stored one only after validation (count matches, cveIDs well formed and unique). A failed pull keeps the last good copy and retries from 1 minute, doubling up to the interval.
- A catalog released before the stored one (`dateReleased`, or `catalogVersion` when the dates do not decide) is a stale copy: it counts as a failed pull, the stored one stays, the log says both versions and `unheaded_kev_older_refused_total` rises. If CISA really went back, stop the poller, move `latest.json` and `state.json` away and start it: the next catalog is a first one. A stored catalog dated more than a day ahead of the host's clock is held against nothing.
- A newer catalog with more than `KEV_MAX_SHRINK_PERCENT` (`--max-shrink-percent`; 1 to 100, default 20) percent fewer entries than the stored one is refused in the same way, since CISA adds entries and seldom takes one back: the log names both numbers, `unheaded_kev_shrunk_refused_total` rises, and `KEVFeedStale` follows if it stays so. When the smaller one is right, set it to 100 in `/etc/unheaded/kev-poller.env`, restart the poller, and take the line out again after the pull.
- The first catalog a poller stores is a baseline: no delta.

## Endpoints and commands

| | |
|---|---|
| `GET /health`, `GET /ready` | ready once a valid catalog is stored |
| `GET /api/v1/kev` | stored catalog version, count, sha256, last error, next pull; needs a credential when auth is on |
| `GET /metrics` | `unheaded_kev_pull_{success,failure}_total`, `unheaded_kev_older_refused_total`, `unheaded_kev_shrunk_refused_total`, `unheaded_kev_last_success_timestamp_seconds`, `unheaded_kev_total_count`, `unheaded_kev_stack_count`, ... |
| `kev-poller --once` | one pull, print the delta, exit |
| `kev-poller report --since YYYY-MM-DD` | the threat register's refresh entry, from the stored catalog |

Alerts: `KEVFeedStale` (6 h), `KEVFeedExpired` (7 days, ADR-052), `KEVPollerDown` (`monitoring/prometheus/rules/threat-feeds.yml`).

---

> **Source:** [cmd/kev-poller/main.go](../cmd/kev-poller/main.go) · [pkg/threatfeed/kev](../pkg/threatfeed/kev) · [ADR-055](../docs/adr/ADR-055-kev-poller-always-on-service.md)
