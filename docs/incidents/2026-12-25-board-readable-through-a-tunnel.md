<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->

# 2026-12-25: the kanban board readable from the internet through a tunnel, for three and a half days

**Status:** draft (written 2026-12-29 from the logs, checked the same day; not yet reviewed)
**Services:** kanban, dashboard and wiki on west

## Summary

A tunnel client on west published the dashboard, the kanban board and the wiki
on the internet. The whole board could be read without a sign-in for about
three and a half days, because requests from a tunnel on the same host look
local to the services. The operator opened the tunnel on purpose, and no record
was made at the time. No check noticed it: it was found when the operator asked
for a review of the logs.

## Impact

- **Who/what:** the whole board: the task list (`GET /api/v1/tasks`), the event
  stream and `/ws`. The dashboard and the wiki asked for a sign-in for their
  data. By the same rule that opened the board, `/metrics` on kanban and on the
  dashboard was open to a caller through the tunnel; whether anyone asked for
  it there was not checked separately.
- **How long:** the board from 2026-12-25 06:41 to 2026-12-28 20:16, about
  3.5 days. Found afterwards, in the review of the logs.
- **Data:** nothing known to be lost or changed. The board was exposed to
  reading. That nobody but the operator read it is likely, not proven (below).

## Timeline (UTC)

| Time (UTC) | Event |
|---|---|
| 2026-12-25 06:25:24 | tunnel client installed by apt |
| 2026-12-25 06:31:59 | the dashboard logs TLS handshake errors from it |
| 2026-12-25 06:33:57 | twelve API requests without a sign-in denied on the dashboard |
| 2026-12-25 06:36:13 | the tunnel client's unit started |
| 2026-12-25 06:36 | dashboard published |
| 2026-12-25 06:41 | kanban published: first minute the board is readable |
| 2026-12-25 06:48 | wiki published |
| 2026-12-25 06:45, 07:03, 11:57 | three browsing episodes on the board; the last holds a stream open until 2026-12-26 04:12 |
| 2026-12-26 04:11:18 | one `GET /` without a sign-in on the wiki, not attributed |
| 2026-12-26 | the operator rules that something like this is to be treated as a security event in the long term |
| 2026-12-28 20:16:09 | tunnel deleted at the provider; the client logs "Invalid tunnel secret". Exposure ends |
| 2026-12-28 20:20:17 | the unit stopped |
| 2026-12-29 | the facts here checked against the logs; ADR-168 written |

## Detection

Nothing detected it. A review of the logs, asked for by the operator, did.

What should have, and none of it exists yet:

- **The host.** Monitoring named neither the unit, the listener, the package
  nor the program.
- **The services.** A request that came through a proxy was not told apart
  from a local one, so there was nothing to count or to alert on.

### What the logs show

- 3314 requests to kanban, with 34 distinct combinations of method, path and
  status. No path a scanner would try.
- Three browsing episodes, consistent with the operator.
- Only the operator's account signed in. Every other login was a probe user of
  a rollout, made at the host.

### What the logs cannot show

- **Who the clients were.** No service logs a forwarded address: each line
  names the tunnel client's local address.
- **What the dashboard and the wiki served.** Neither logged a served request.
- **Who sent the one `GET /` on the wiki** at 2026-12-26 04:11:18.

So "nobody else read the board" rests on the shape of the requests, not on a
record of who made them.

## Root cause

1. **The gate judged the wrong address.** The tunnel client ran on the same
   host, so its requests came from 127.0.0.1 or the Docker gateway. Both are
   inside `AUTH_ANONYMOUS_FROM` (`127.0.0.0/8`, `::1/128`, `172.16.0.0/12`,
   `fd00:d0c0::/32`), the networks the board opens for without a sign-in. The
   gate looks at the TCP peer and at nothing else, and a network was the only
   proof it asked for.
2. **`/ws` was under no gate at all.** `SourceGated` in
   `cmd/kanban-app/auth_bff.go` names `/api` and `/metrics` only.
3. **Decision 16 of ADR-147 was met on paper and bypassed by construction.**
   "Close them" let the task list answer loopback, the link to east and
   WireGuard only. The rule held for every packet from outside. It did not
   consider a program on the host that carries the outside in through loopback.
4. **The limit was known and written down, not enforced.**
   `wiki/Service-Kanban-App.md` warns that a proxy inside those networks opens
   `/api` and `/metrics` to everyone it serves. Nothing in the code or on the
   host checked for one.
5. **Nothing watched for it.** The host has no list of the units and listeners
   that belong, package changes are not shipped, and no service says when a
   request carries a forwarding header.

Beside the cause: the tunnel's token was passed as a command argument, so it
stands in the journal's record of `sudo`. The tunnel is deleted and the token is
dead.

## What went well

- The dashboard and the wiki asked for a sign-in for their data.
- The journal kept enough to rebuild the times and the shape of the traffic.
- The tunnel was deleted at the provider, so its token opens nothing.

## Action items

As of 2026-12-30 those marked live are merged into `develop` and run on west; east
has none of them. They are the work of
[S-POSTERN-GATE](../battle-plans/S-POSTERN-GATE-battle-plan.md), under
[ADR-168](../adr/ADR-168-a-page-behind-a-proxy.md) (Proposed).

| Action | Tracked as | State |
|---|---|---|
| 1. One function that says who the client is; proxies are declared | S-POSTERN-GATE Phase 3 (ADR-168 D1, D2) | live |
| 2. A forwarding header from an undeclared proxy is outside: no data, no sign-in; `/ws` and the wiki's `/metrics` behind the gate | S-POSTERN-GATE Phase 4 (D4, D5) | live |
| 3. Limits and login budgets count the real client | S-POSTERN-GATE Phase 5 (D3) | live |
| 4. An access line in every service that names peer, client and road, refusals too | S-POSTERN-GATE Phase 5 (D6) | live |
| 5. The same log levels in every service from one setting | S-POSTERN-GATE Phase 5 (D6) | live |
| 6. A cert on every link between our services; a network alone opens nothing | S-POSTERN-GATE Phases 6 and 10 (D5, D8 to D11) | live, asked for and not yet required; west requires certs after Phase 10 |
| 7. The host names unexpected units, listeners and tunnel programs | S-POSTERN-GATE Phase 7 (D7) | live |
| 8. Package changes are shipped and noted in the daily audit | S-POSTERN-GATE Phase 7 (D7) | live |
| 9. An undeclared proxy and a tunnel mail at once | S-POSTERN-GATE Phase 7 (D7) | live |
| Remove what the tunnel client left on west: package, units, an enabled update timer, a root-only token file. Only after the new check has seen them, as its proof | S-POSTERN-GATE Steps 187 and 188 | done 2026-12-30, after the check had named all three units; the token file is in a root-only backup until it is deleted |
| Write down that a token goes in a file and never on a command line | S-POSTERN-GATE Step 207 | written in vor, not merged there |

## What changed

Tried on west, 2026-12-30 17:08Z, with `CF-Connecting-IP` and `X-Forwarded-For` as
a tunnel sends them:

| Request | By the old rule | Now |
|---|---|---|
| The board's cards, `/ws` and the stream, through an undeclared proxy | open | 401 |
| The dashboard's `/metrics`, the same way | open | 401 |
| A sign-in, the same way (board, dashboard, wiki, Tyrin) | not refused for it | 403 |
| The board's cards, direct from the host | open | open |

Each refusal is a line in the log with `via=unknown`. Not tried yet: that an
undeclared proxy and a tunnel by name each bring a mail.

## Threshold check

Meets it: a silent failure longer than a day. The gate on the board did not do
what ADR-147 decided for about 3.5 days, and nothing said so. It was not an
outage, and no data is known to be lost.
