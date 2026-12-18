<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-161: The flow graph and the connections table name each endpoint, from data the Kingdom already holds

**Status:** Accepted. Stevie asked for it on 2026-12-11 and asked for an ADR and a battle plan (`docs/battle-plans/S-FLOW-NAMES-battle-plan.md`); accepted 2026-12-15 on the recommendations. Built, with the differences under "Built".
**Date:** 2026-12-11
**Grounded on:** `develop` at `c538c4d7`; the dashboard and Docker's DNS on west, read only, 2026-12-11.
**Related:** ADR-147 (one Wotan client a service, topic permissions), ADR-029 (Akira reads `system.discovery`), ADR-114 (the dashboard needs a login for every read).

## The ask (Stevie, 2026-12-11, verbatim)

> "the network flow graph only fills approximately the center 1/3rd of the pane/block/section - which should use the left and right portions of that unused area to display the service/hostname/container/application of the IP addresses/ports - west and east show occasionally on the live graph but otherwise it's just numbers. Utilize existing data/packages/wotan if possible... also add name column to active connections table as well as ability to sort by each colum header"

## Context: what is true today

- **The graph** is `renderFlowGraph()` in `cmd/dashboard-backend/static/dashboard.js`. It draws one node per IP. With more than two nodes, they sit on a circle of radius `0.32 x min(W, H)` around the centre, so on a wide pane the circle fills the middle third. A node's label is `HOST_LABELS[ip]`, which knows only `192.168.13.1` (east), `192.168.13.2` (west) and loopback; any other node shows its IP. An edge shows `PORT_LABELS[port]`, a table of seven ports.
- **The table** (`renderFlowTable()`, `index.html` "Active Connections") has the columns Source, Destination, Protocol, Packets, Bytes, State and Age. It has no name column and no sorting.
- **The data** is `GET /api/v1/flows` (`handleFlows`, `internal/server/server.go`): `active_flows`, each with `key` (addresses, ports, protocol), packets, bytes, state, first and last seen. It carries no names.
- **Names the Kingdom already holds** (checked 2026-12-11):
  1. **Docker's embedded DNS answers reverse lookups** for containers on the dashboard's own networks. From inside `unheaded-dashboard`, `172.28.1.5` resolves to `unheaded-wotan.unheaded-dev_data`. The dashboard is on `data` and `observe` only, so a container on neither network has no name this way.
  2. **`system.discovery`** carries each service's `ServiceEntry` (`name`, `address`, `port`) every 15 s (`pkg/discovery`). Akira reads it (`discovery.Watch`). The dashboard publishes there but may not subscribe: `configs/wotan.yaml` `topics.permissions.dashboard-backend.subscribe` does not list it. An entry's `address` is `$DISCOVERY_ADDR` or the hostname.
  3. **The hosts the dashboard knows** (`/api/v1/hosts`): `id` and `addr` for west, east and their links.
  4. **`pkg/ports`**: one constant per well-known port (`Timeguru = 19000`, ...), but no table from a port to its name.
- Nothing here needs a new privilege to read: no Docker socket, no root, no new network.

## Proposed shape

1. **Names are resolved on the backend, once per address, and sent with the flows.**
   - `/api/v1/flows` gains `names`: a map from address to `{name, kind, source}`. `kind` is one of `host`, `container`, `service` or `unknown`; `source` is the layer that named it.
   - A resolver in `cmd/dashboard-backend/internal/names` tries, in order:
     - the hosts the dashboard knows;
     - `system.discovery` entries (exact address match only);
     - a reverse lookup through the resolver the container already uses, with a short timeout, cached, and a negative answer cached too.
   - Anything else is `unknown`. A name is never guessed from a range or a port.
   - The cache is bounded (count and age, both configuration keys with defaults), so a flood of new addresses cannot grow it, and the lookups are rate-limited.
2. **Ports get names from one table in `pkg/ports`**, generated from the constants or written beside them, with a test that every constant has a name. The browser's `PORT_LABELS` goes; the API sends the port's name with each flow.
3. **The graph uses the whole width.**
   - Hosts (`kind: host`) sit in a column on the left.
   - Containers and services sit in a column on the right, sorted by name.
   - An `unknown` endpoint sits in the middle column.
   - Each node shows its name, with the address beneath when they differ.
   - The layout is a function of the pane's size and is redrawn on resize (it already reads `clientWidth`).
4. **The table** gains Source name and Destination name columns. Every header sorts the rows on click, toggling between ascending and descending, and is reachable by keyboard: a `<button>` inside the `<th>`, with `aria-sort` on the header. The sort holds across the 2 s refresh. DOM calls and `textContent` only, as the rest of the page.
5. **Wotan:** `dashboard-backend` may subscribe to `system.discovery` (one line in `configs/wotan.yaml`, checked by `repo_config_test.go`). It reads on the client it already has (ADR-147: one client per binary).

## Decisions for Stevie

| # | Question | Options | Recommendation |
|---|---|---|---|
| N1 | Reverse lookups through Docker's DNS | (A) yes, from the dashboard's own resolver, cached and rate-limited; (B) no, discovery and hosts only | **A.** It names every container on `data` and `observe` with no new privilege. Discovery alone names only announcing services, by hostname |
| N2 | Containers on networks the dashboard is not on | (A) `unknown`; (B) join the dashboard to more networks | **A.** Joining networks to read names widens the dashboard's reach for a label. ADR-147's network split stays |
| N3 | The cache's bounds | defaults 4096 names, 10 minutes, a negative answer 1 minute | as listed, each a configuration key (`DASHBOARD_NAMES_MAX`, `DASHBOARD_NAMES_TTL`, `DASHBOARD_NAMES_NEGATIVE_TTL`) |
| N4 | Where the port table lives | (A) `pkg/ports`, beside the constants; (B) the dashboard only | **A.** One source; every service may use it |

## Security

- **No new privilege, no new network, no new third party.**
- A reverse lookup sends only an address the eBPF ingestor already saw, to the container's own resolver.
- Names are output with `textContent` only. A name the resolver returns is length-capped (253) and checked as a DNS name before it is kept, so a hostile PTR answer cannot carry markup or a control character.
- The flows API keeps its login (ADR-114).

## Depends on, unblocks

Depends on nothing open. It unblocks nothing; it is the first of the four queued fixes of 2026-12-11.

## Built (S-FLOW-NAMES, 2026-12-15 and 16)

As proposed, with these differences from three reviews (25 findings, none high):

- **Docker comes before `system.discovery`.** A service announces its own address, and nothing checks that it is its own.
- **`system.discovery` is off unless `DASHBOARD_NAMES_NETWORKS` is set.** Services announce hostnames, Docker names every container on the dashboard's networks, and the hosts have their own list: in the compose stack an announcement names nothing. So the dashboard does not ask for the topic, and the permission of point 5 is not in `configs/wotan.yaml`.
- **The Security section was wrong in one point.** Docker passes a reverse question it cannot answer on to the host's DNS servers. The dashboard asks Docker's resolver itself, never about a gateway, takes an answer only under the Docker network's own name, and looks up no hostname from an announcement. What is left is in `wiki/Service-Dashboard-Backend.md`, "What leaves the machine".
- **The hosts come from `DASHBOARD_HOSTS`.** The two addresses of this lab are out of the code. Without the key the hosts page shows the machine it runs on.
- **The graph is columns of equal width**, more of them when a side has many nodes. An edge runs only where no node can be, on a track of its own as far as there is room (measured: always up to 12 connections at once, nearly always with 30): no line crosses a third node. The same connections are drawn the same at every refresh; one that comes or goes moves few others.
- **On a host unit no container is named.** The dashboard looks up its own networks to know which to ask Docker about. East's unit has no `AF_NETLINK` and may not; the dashboard did not start there at first (rolled back by itself, fixed in `553055860`). It now names the hosts and goes on.
- **A scan does not push the names out:** of the addresses without a name the graph draws the 24 with the most bytes, and says how many it left out.

Merged as `4fb3e22c3` and `bbdfb5a69`; live on west and east since 2026-12-16 23:48Z. On west, the first answer named 7 of 9 addresses: five containers and west's two. The two others are an outside resolver and a container on a network the dashboard is not on.

**2026-12-17 and 18: how the page feels.** Stevie found the page clunky and chose four changes: a refresh glides to the new picture (0.3 s, at once with reduced motion) and a node whose connections ended stays, faint, for 30 s; the canvas is drawn at the screen's pixel density; pointing at a node lights its connections and a click lists only them in the table; the table changes its rows in place, holds them under a resting mouse, and Pause keeps the graph and the table as they are. Merged on his word before its review (`8426a6a1d`); two reviews followed (1 high, 3 medium, then 3 low, all fixed: `88db29023`, `4892c5323`), then one full verification. Live on west and east 2026-12-18 ~01:15Z.
