# Dashboard Backend — Metrics + WebSocket

WebSocket push and the API behind the dashboard UI. Bridges eBPF trace data from Wotan and service metrics from VictoriaMetrics to the browser.

| | |
|---|---|
| Container | `unheaded-dashboard` (live on west), port 20000 |
| Pages | overview (req/s, 5xx %, p50/p95/p99 from `/api/v1/metrics/summary`), flow graph, latency, logs (live tail), `compliance.html`, `verdicts.html` (`/verdicts`: the third-party register as one table with search, filters, sort and a CSV export, read-only; `GET /api/v1/verdicts` asks [Tyrin](Service-Tyrin) each time, and when Tyrin does not answer the page says so and shows no rows; ADR-163) |
| Live view | every viewer sees the same live events, one copy per message, no replay on connect |
| Reads | every metric from VictoriaMetrics (`--vm-url`, compose `http://victoria:8428` on `observe`; the PromQL is in `internal/server/vmqueries.go`); events from Wotan (the eBPF ingestor holds the one subscription to each `traces.*` topic and feeds both the flow graph and the trace view); host details from each host's huginn `/host-summary` when the page asks; service health from its own monitor, every 15 s, the one poller it runs |
| Keeps | no time series of its own (ADR-147 decision 9): the private scrape store, the metrics aggregator, the 2 s `/health` poller and the host gauges with their VictoriaMetrics push are gone (huginn pushes `host_*` itself) |
| VictoriaMetrics down | the metric endpoints (`/api/v1/metrics`, `/metrics/summary`, `/metrics/query`, `/aggregated`, `/latency` without eBPF) answer 503 `{"error":"victoriametrics unavailable"}`, never 200 with zeros; so does a stack started without `--vm-url` |
| Logged out | a 401 stops the page: it clears every refresh interval, closes its WebSocket without reconnecting and says "Logged out: log in and reload" (it used to poll on: 56% of a week's answers were 401) |
| Writes to The Well | `ops_writer`: Akira's health state (`service_health_current` / `_transitions`) |
| LLM energy | Overview card "LLM energy today (estimated)" (ADR-120): joules of the UTC day's requests that carry an estimate, how many, and joules per request; "no data" when there is none, never 0. `GET /api/v1/llm/energy` (any logged-in reader) answers `{estimated, unit: "J", view, day, today, rows}` from the Well's view `unheaded_ops.llm_energy_daily` (migration 074), read as `ops_reader` on the compliance reads' connection (`WELL_OPS_PASSWORD`); the route reads the view only, at most 200 rows. An answer is kept for `--llm-energy-cache` (default `1m`); the page polls once a minute. Without the Well or the view: 503 `{"error":"no data: ..."}`, the reason in the log only. Columns and units: [Zhen Audit](Zhen-Audit#the-reporting-view-and-the-figure) |
| Memory | `GOMEMLIMIT` set; ~210-235 MiB plateau after the 2026-09 OOM fixes |
| Login | `AUTH_ENABLED=true` with `AUTH_ISSUER_URL`: people log in on the page (`/auth/login`, [unheaded-auth](Service-Auth)) and hold an HttpOnly session cookie. Every `/api/` call and WebSocket then needs a login (viewer reads, operator writes) or a service token (`AUTH_ALLOW_CALLERS=unheaded-cli`); the pages themselves stay open |
| Compliance profile switch | `POST /api/v1/compliance/profile` `{host, profile, mode, reason}`: admin or operator login only, actor = the login; writes as `config_admin` (`WELL_CONFIG_ADMIN_PASSWORD`, not set in compose: 503 until it is) |

---

> **Source:** [cmd/dashboard-backend/](../cmd/dashboard-backend/)

## Names on the flows page

`GET /api/v1/flows` names each endpoint (`names`: address to name, kind and source) and each well-known port (`port_names`, from `pkg/ports`). The first source that knows an address names it (ADR-161):

1. the hosts of `DASHBOARD_HOSTS`, and loopback;
2. Docker's resolver, for containers on the dashboard's own networks;
3. the services that announce themselves on `system.discovery`, **only when `DASHBOARD_NAMES_NETWORKS` is set** and if one service alone announces that address. It comes after Docker because a service announces its own address and nothing checks that it is its own: on a network Docker should know, it counts only once Docker has said that no container has the address. Docker and the hosts' list name everything in the compose stack, so this is off by default. To use it, for services on networks the dashboard is not on: name those networks in `DASHBOARD_NAMES_NETWORKS` (the dashboard's own stay in use beside them), set `DISCOVERY_ADDR` to an IP address at each service (an announcement with a hostname is passed over), and add `"system.discovery"` to `topics.permissions.dashboard-backend.subscribe` in Wotan's configuration.

Any other address is `unknown`, never a guess. A container on a network the dashboard is not on has no name without 3. Run as a host unit without `AF_NETLINK` (`deploy/systemd/unheaded-dashboard.service`), the dashboard names the hosts and no container. A service or container that calls itself like a host, or like an address, is not named.

**What leaves the machine.** The dashboard asks Docker's resolver (127.0.0.11) and no other. Docker answers for addresses that are a container's and passes any other question on to the host's DNS servers. So the dashboard asks only about its own private networks, never about a network's first address (Docker's default for the gateway; with another gateway, name it in `DASHBOARD_HOSTS`, which is never looked up), and takes an answer only under the name of the Docker network itself. A hostname in an announcement is not looked up. A Docker network with a dot in its name is not supported. What can still be passed on is an address of those networks that no container has (any more), at most once in `DASHBOARD_NAMES_NEGATIVE_TTL`.

| Key | Default | Meaning |
|---|---|---|
| `DASHBOARD_HOSTS` | empty: this machine alone on the hosts page, and no host named | `west=192.168.13.2,west=172.28.1.1,east=192.168.13.1`: a name once for each address, first the one its huginn answers on (port 9110). Name the gateways of the Docker networks too: traffic between the host and a container shows under them |
| `DASHBOARD_NAMES_MAX` | 4096 | lookup answers kept |
| `DASHBOARD_NAMES_TTL` | `10m` | how long a name is kept; after containers are recreated a name can be wrong for this long |
| `DASHBOARD_NAMES_NEGATIVE_TTL` | `1m` | how long "no name" is kept |
| `DASHBOARD_NAMES_LOOKUPS_PER_SEC` | 20 | past it an address is `unknown` for now |
| `DASHBOARD_NAMES_NETWORKS` | empty: the process's own private networks alone, and no announcements | comma-separated; further networks, whose announcements are taken. Setting it switches the announcements on |

A value that cannot be used stops the start. The log line `flow names` shows the settings in use. The table shows each name's kind and source as a tooltip. The graph draws the 30 connections with the most bytes, and of the addresses without a name the 24 with the most. The table shows 50 connections in the order you choose.

**Using the flows page.** Point at a node: its connections and the nodes at their other ends stay lit, the rest dims, and a box beside it gives its name, address, kind, source and traffic. Click it: it stays lit, and the table lists only its connections ("Show all", Escape, or a click on it or on empty space ends that). A refresh (every 3 s) glides to the new picture in 0.3 s, or comes at once when the browser asks for reduced motion. A node whose connections ended stays, faint with a dotted ring, for 30 s, so that one short connection does not move the rest. While a mouse pointer rests on the table its rows stay where they are, at most 50: a row whose connection ended is greyed, a new one goes below, or into the place of an ended one when 50 are shown; a header click still sorts. A tap on a touch screen does not hold it. Pause keeps the graph and the table as they are, through an outage of the flow source too; the counters above them stay live. After an outage nothing lingers: the graph says at once why it is empty. The canvas is drawn at the screen's own pixel density.
