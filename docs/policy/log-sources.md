<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# Log sources: the inventory and its gate

`config/logging/sources.yaml` lists every log source the Kingdom expects to
ship and how to prove it does. It is the S-LOG-HARVEST sprint's source of
truth (ADR-092 says what must be kept; this file says where each stream is
and whether it arrives).

## One entry per source

```yaml
  - id: west/nginx-access          # host/name, unique
    host: west                     # west | east | pihole | device:<name>
    kind: file                     # journal-unit | journal-container | file | lxd-file | lxd-journal | syslog-device
    match: /var/log/nginx/access.log   # unit file name, container name, path, or sender IP
    retention: operational         # audit | operational (retention-policy-v1)
    max_silence: 6h                # how long quiet is normal; n/a for oneshots and exclusions
    canary: http-get               # logger | http-get | dns-query | "none: <reason>"
    owner: architect
    status: gap                    # shipped | gap | blocked:<D#|FND-#> | excluded:<reason>
    since: "2026-11-03"            # gap and blocked: the day it was first known not to arrive
    cause: files that nothing reads yet   # gap and blocked: why it does not arrive, 8 to 80 characters
    note: "free text"              # optional
    rate: 50                       # optional, syslog-device only: lowers the relay's per-sender limit
    burst: 100                     # optional, as rate; then SIGHUP the relay
```

- `journal-unit` matches a systemd unit file name (`foo.service`, templates as `foo@.service`); the host journal carries it.
- `journal-container` matches a compose service by its `container_name` (`unheaded-<service>`); journald driver.
- `file` is a path outside the journal; `lxd-file` / `lxd-journal` live inside an LXD container; `syslog-device` is a sender the syslog relay accepts (ADR-124): `match` is `<ip>`, or `<ip> <tag>` when one address carries several sources; a bare `<ip>` row takes that address's lines no tag row names. An `excluded:` row is not a sender; the relay drops it like a stranger. The relay stamps the row's `id`, `host` and `retention` on each line (`UNHEADED_SOURCE`, `UNHEADED_SOURCE_HOST`, `UNHEADED_RETENTION`), and Vector files the line under those, never under the facility or hostname the sender claims (2026-11-09).
- `excluded:` needs a reason. Platform units (dbus, polkit, …) ride the journal source with no expectation of their own; rsyslog's `/var/log` copies of the journal are not sources.

## The gate

`./scripts/check-log-sources.sh` runs `pkg/logsources`'s tests:

| Test | Red when |
|---|---|
| `TestEveryUnitHasASource` | a `deploy/systemd/*.service` has no `journal-unit` entry |
| `TestEveryComposeServiceHasASource` | a `docker-compose.yml` service has no `journal-container` entry |
| `TestEveryHostHasASource` | a `compliance/hosts/*.yaml` host has no entry at all |
| `TestNoDuplicateIDs`, `TestRetentionClassKnown`, `TestExcludedNeedsReason` | the file itself is wrong |

CI runs it in `security.yml` next to the compose log-caps gate, and
`scripts/check-gates-can-fail.sh` provokes it (a unit file with no entry) so
a silently passing gate is caught.

## Adding a source

Add a new unit, service or host and CI names it. Add the entry with the
honest status: `gap` until a shipping path exists (with the `cause:` the other
rows of that cause carry, word for word: the daily digest says one sentence a
cause), `blocked:<D#>` when a
decision in the sprint plan holds it, `excluded:<why>` only with a reason.
Every row that is not excluded is also an expected signal (ADR-116): the
registry takes this file in by inclusion, a `gap` or `blocked:` row without
`since:` fails `scripts/check-expectations.sh`, and `max_silence` is the window
of its alert (`wiki/Expectations.md`, "log-source"). A `shipped` row with
`max_silence: n/a` ships and is judged by nothing; it needs `since:` too, the day
that was last decided, and is named again after 90 days.

A status is a reading, not a plan: on 2026-12-25 the rows were held against
`increase(unheaded_log_lines_total[7d])` in VictoriaMetrics, and each row says
in its note what was seen. Thirteen windows shorter than the longest quiet of 29
days were raised above it, counted in the hours the host was shipping. A window
counts the hours the host is up; west shipped in every ten minutes it was up
from 12-07 to 12-25, so the two agree (`wiki/Expectations.md`, "Which hours count"). `well-drill`
and `store-drill` were left at 8d. The reading gives them 336 h, which is an
artefact: an hourly `increase()` misses the first lines of a new series, and the
raw series shows lines on 11-29, 12-07, 12-14 and 12-22.

## Privacy

The Pi-hole query log names every LAN client and every domain it looks up;
nginx access logs carry client IPs. Both are personal data under
`docs/policy/retention-policy-v1-2026-05-06.md`. They ship to ClickHouse on
west (loopback only, one database user) and nowhere else.
