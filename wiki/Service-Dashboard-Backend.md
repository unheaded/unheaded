# Dashboard Backend — Metrics + WebSocket

WebSocket push and the API behind the dashboard UI. Bridges eBPF trace data from Wotan and service metrics from VictoriaMetrics to the browser.

| | |
|---|---|
| Container | `unheaded-dashboard` (live on west), port 20000 |
| Pages | overview (req/s, 5xx %, p50/p95/p99 from `/api/v1/metrics/summary`), flow graph, latency, logs (live tail), `compliance.html`, `verdicts.html` (`/verdicts`: the third-party register as one table with search, filters, sort and a CSV export, read-only; `GET /api/v1/verdicts` asks [Tyrin](Service-Tyrin) each time, and when Tyrin does not answer the page says so and shows no rows; ADR-163) |
| Crypto tile | on the overview: certificates, keys, links and key exchange in four lines, from `GET /api/v1/crypto/summary` (below) |
| Live view | every viewer sees the same live events, one copy per message, no replay on connect |
| Reads | every metric from VictoriaMetrics (`--vm-url`, compose `http://victoria:8428` on `observe`; the PromQL is in `internal/server/vmqueries.go`); events from Wotan (the eBPF ingestor holds the one subscription to each `traces.*` topic and feeds both the flow graph and the trace view); host details from each host's huginn `/host-summary` when the page asks; service health from its own monitor, every 15 s, the one poller it runs |
| Keeps | no time series of its own (ADR-147 decision 9): the private scrape store, the metrics aggregator, the 2 s `/health` poller and the host gauges with their VictoriaMetrics push are gone (huginn pushes `host_*` itself) |
| VictoriaMetrics down | the metric endpoints (`/api/v1/metrics`, `/metrics/summary`, `/metrics/query`, `/aggregated`, `/latency` without eBPF) answer 503 `{"error":"victoriametrics unavailable"}`, never 200 with zeros; so does a stack started without `--vm-url` |
| Logged out | a 401 stops the page: it clears every refresh interval, closes its WebSocket without reconnecting and says "Logged out: log in and reload" (it used to poll on: 56% of a week's answers were 401) |
| Writes to The Well | `ops_writer`: Akira's health state (`service_health_current` / `_transitions`) |
| Infrastructure | `GET /api/v1/infrastructure` counts the configured services, the healthy ones and the tiers. It says nothing of the container runtime, the network or the host's resources: nothing here measures them |
| LLM energy | Overview card "LLM energy today (estimated)" (ADR-120): joules of the UTC day's requests that carry an estimate, how many, and joules per request; "no data" when there is none, never 0. `GET /api/v1/llm/energy` (any logged-in reader) answers `{estimated, unit: "J", view, day, today, rows}` from the Well's view `unheaded_ops.llm_energy_daily` (migration 074), read as `ops_reader` on the compliance reads' connection (`WELL_OPS_PASSWORD`); the route reads the view only, at most 200 rows. An answer is kept for `--llm-energy-cache` (default `1m`); the page polls once a minute. Without the Well or the view: 503 `{"error":"no data: ..."}`, the reason in the log only. Columns and units: [Zhen Audit](Zhen-Audit#the-reporting-view-and-the-figure) |
| Memory | `GOMEMLIMIT` set; ~210-235 MiB plateau after the 2026-09 OOM fixes |
| Login | `AUTH_ENABLED=true` with `AUTH_ISSUER_URL`: people log in on the page (`/auth/login`, [unheaded-auth](Service-Auth)) and hold an HttpOnly session cookie. Every `/api/` call and WebSocket then needs a login (viewer reads, operator writes) or a service token (`AUTH_ALLOW_CALLERS=unheaded-cli`); the pages themselves stay open |
| Ready | `GET /ready` (no login) is 200 when every dependency this host is configured for answers, else 503 with `failed` and `checks` (`ok` or `down` for `well`, `wotan`, `victoriametrics`; the answer is kept for `--ready-cache`, 5 s). A Wotan that is configured and does not answer is `down`; so is one whose client could not be built |
| Who reads `/metrics` | a client with a certificate of the deployment's CA from a network in `AUTH_ANONYMOUS_FROM`, or a login; through a proxy nobody declared, a login only ([Behind a proxy](Behind-A-Proxy.md), [Service auth](Service-Auth.md)) |
| A host without Wotan | says so: `DASHBOARD_WOTAN=absent` (below). An address that is empty or does not answer never means it |
| Compliance profile switch | `POST /api/v1/compliance/profile` `{host, profile, mode, reason}`: admin or operator login only, actor = the login; writes as `config_admin` (`WELL_CONFIG_ADMIN_PASSWORD`, not set in compose: 503 until it is) |

---

> **Source:** [cmd/dashboard-backend/](../cmd/dashboard-backend/)

## A host without Wotan

`DASHBOARD_WOTAN=absent` in the dashboard's environment says that this host runs no Wotan by plan (east). Unset is a host with one; any other value, or `absent` beside `--wotan`, `--wotan-grpc-addr`, `WOTAN_ADDR`, `WOTAN_HTTP_ADDR` or `WOTAN_GRPC_ADDR`, stops the start with the reason.

With it:

- no Wotan client is built and nothing subscribes or retries: no event stream, no eBPF ingestor, no health persistence, no log forwarding, no discovery announcement or names, no health report to Akira, no critical-alert state on `/metrics` (`unheaded_critical_alerts_state` is not exported: nobody could send this host one, so it claims neither `ok` nor `unknown`), and no service token is loaded for Wotan;
- the start logs it once, at info level: `Wotan absent by configuration: ...` with `setting=DASHBOARD_WOTAN=absent`;
- `/ready` has `"wotan": "absent"` in `checks` and does not fail for it; the other dependencies count as before;
- what only the bus feeds answers 503 `{"error":"wotan absent","detail":"...","wotan":"absent"}`: `/api/v1/events`, `/api/v1/events/summary`, `/api/v1/flows`, `/api/v1/ebpf/events`, `/api/v1/traces`. Never 200 with an empty list;
- `/api/v1/ebpf/stats` keeps its inactive shape (`"active": false`) with `"wotan": "absent"` and the reason in `message`; `/api/v1/stats` and `/api/v1/aggregated` carry `"events": {"wotan": "absent"}`; `/api/v1/topology` carries `"wotan": "absent"` and its discovery source is `absent`;
- the health monitor has no default `wotan` target (it would be unhealthy for ever); a services file that names a Wotan on another host is still followed;
- `/api/v1/latency` answers from VictoriaMetrics, as it does on any host without the eBPF ingestor; health, hosts, metrics, logs, compliance and verdicts do not use the bus.

Without it nothing changes: a Wotan that is down makes `/ready` 503 `wotan: down`, and the client keeps retrying.

On a host unit the line goes into the unit's drop-in (`deploy/systemd/unheaded-dashboard.service.d/east.conf` has it) or into `/etc/unheaded/dashboard.env`:

```
Environment=DASHBOARD_WOTAN=absent
```

## Map

`/map` shows how far the Kingdom is: a drawn map walked by date, every battle plan by phase, what was merged and what was not, the ADRs, every finding not resolved, the checks that do not pass, and where the documents disagree with each other. Every word and number on it comes from one JSON file, `GET /api/v1/map`, which takes an admin's or an operator's login because it lists open findings. The page itself is open and holds no data.

`cmd/chronicle` writes the file from the last commit of a branch (it runs nothing from the repository and opens no connection), `unheaded-map.timer` runs it every 15 minutes, and `--map-record` names it to the dashboard (compose: `/opt/unheaded/var/map/record.json`). No file, or one that is not JSON, is 503. The page says when its record is older than 3 hours, and shows "Not read" for a source that was not read, never 0.

Milestones, places and words are written by hand in `~/.config/unheaded/chronicle.json`, which is not in the repository: it says what its owner has left to do. A dated entry there names a commit or a phrase in a file (`src`), and the page lists those that no longer hold. `chronicle -content FILE -check` prints the same without writing.

## Topology

`GET /api/v1/topology` answers which hosts and services there are and which service is on which host (ADR-076 as re-scoped 2026-10-27). Read-only, GET only, no parameters. It needs a login as admin or operator: it is drawn from the log store, and whoever may not read that (ADR-164) does not learn from here which unit logs where. A service token gets 403.

Two sources, the ones the re-scope names, and no other:

| Source | What it gives | State in `sources` |
|---|---|---|
| `logs` | which unit has logged on which host in the last `DASHBOARD_TOPOLOGY_WINDOW`: one read of `unheaded_logs.logs` as the dashboard's read-only log user (`GROUP BY host, unit`; no line is read, and no view or other object is made in ClickHouse) | `ok`, `not configured` (no `DASHBOARD_LOGS_URL` and password), `unavailable` (the store did not answer; the reason is in the dashboard's log only) |
| `discovery` | `pkg/discovery`'s live registry, when the dashboard holds one (`DASHBOARD_NAMES_NETWORKS`, below): what services announce of themselves, under the rules of the flows page (an address inside the networks in use, a usable name) | `ok`, `off`, `absent` (a host with `DASHBOARD_WOTAN=absent`) |

The hosts of `DASHBOARD_HOSTS` are listed with their addresses whatever the sources say. A source that is off or down empties its part and never fails the other: the answer is always 200 with `hosts`, `services` and `links` as lists.

```json
{
  "generated_at": "2026-12-22T21:30:00Z",
  "window_seconds": 900,
  "hosts": [{"name": "west", "addrs": ["192.168.13.2"], "sources": ["configured", "logs"]}],
  "services": [{"name": "wotan", "sources": ["discovery", "logs"]}],
  "links": [
    {"service": "wotan", "host": "west", "source": "discovery", "address": "192.168.13.2", "port": 18000, "health": "healthy", "last_seen": "2026-12-22T21:29:50Z"},
    {"service": "wotan", "host": "west", "source": "logs", "unit": "unheaded-wotan", "lines": 120, "last_seen": "2026-12-22T21:29:58Z"}
  ],
  "sources": {"logs": {"state": "ok"}, "discovery": {"state": "ok"}},
  "truncated": false
}
```

- A link is "this service is on this host" and who says so. There is no service-to-service link: neither source knows one (the flows page shows connections).
- A service's name is its unit without `unheaded-` and `.service`, as the log viewer's filter reads it; the unit itself is in the link. Every unit that logged is listed, the host's own (`sshd`, `sudo`) too. Where a service announces itself under another name than its unit (`dashboard-backend`, `unheaded-dashboard`) it is two entries.
- A link from an announcement has a `host` only when the announced address is one of `DASHBOARD_HOSTS`; the address is the service's own claim.
- Names are cut at 128 bytes and carry no control characters. `truncated` is true when a source held more than `DASHBOARD_TOPOLOGY_MAX` rows; the first by name are kept.
- Nothing is stored. An answer is kept in memory for `DASHBOARD_TOPOLOGY_CACHE`, so the log store is asked at most once in it however many people ask.

| Key | Default | Meaning |
|---|---|---|
| `DASHBOARD_TOPOLOGY_WINDOW` | `15m` | how far back a unit's lines count as "it runs there"; `1m` to `24h` |
| `DASHBOARD_TOPOLOGY_MAX` | 500 | the most rows from each source; 1 to 999 (the log user's ClickHouse profile ends a result at 1000 rows) |
| `DASHBOARD_TOPOLOGY_CACHE` | `15s` | how long an answer is kept; `1s` to `10m` |

A value that cannot be used stops the start. The dashboard has no OpenAPI document (`api/openapi.yaml` is protocol-api's); this page is its API reference.

## Crypto summary

`GET /api/v1/crypto/summary` feeds the overview's **Crypto** tile (ADR-160; the Grafana board *Crypto* runs the same expressions, [Crypto-Policy](Crypto-Policy), "Views"). Read-only, GET only, any login that may read the dashboard. Each call reads VictoriaMetrics, as the other tiles' routes do; the page asks once a minute.

| Part | What it says | From |
|---|---|---|
| `certificates` | per host, the days until the first certificate on its disk ends, the soonest first, and its `state`: `ok`, `expiring` (inside `cert_expiring_warn`), `urgent` (inside `cert_expiring_urgent`), `expired` | `unheaded_crypto_cert_not_after_seconds` |
| `keys` | the oldest key per host, directory and kind against `key_max_age` of its kind: how many were `compared`, how many are `over_limit`, how many are of a kind `without_limit`, and the `worst` by share of their limit. A key whose kind cannot be told (`other`) is held to the signing key's limit, as the alert `KeyOverAge` does | `unheaded_crypto_key_oldest_seconds` |
| `links` | how many services were compared with the crypto inventory, which run a link it does not list (`drifting`), and the seconds since the comparison (`null`: none reported) | `unheaded_crypto_inventory_drift`, `_checked_seconds` |
| `classical` | the hosts whose sshd offers a key exchange without a post-quantum part, of how many that report; TLS handshakes of the last day without one, and all of them (`null`: none counted) | `unheaded_sshd_kex_classical_offered`, `unheaded_tls_handshakes_total` |
| `policy` | the limits it judged by: the crypto policy of the dashboard's own process, read at start | `pkg/cryptopolicy` |

- VictoriaMetrics down, not configured, or one of the seven answers failing: 503 `{"error":"victoriametrics unavailable"}`. The tile then shows `--` with the reason, not its last numbers.
- Nothing reported is empty lists and `null`, and the tile says so ("no host reports its certificates"); it is never "0 over".
- Each list holds at most 10 entries; the counts beside them are whole. Names are cut at 128 bytes and carry no control characters.
- No file name, path or key is in the answer: the series carry none.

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
