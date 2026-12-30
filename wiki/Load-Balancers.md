# Load Balancers — The Pauldrons

Three-layer load balancing protecting every shoulder of the Kingdom.

> **What runs (2026-10-15):** the main `docker-compose.yml` uses **Traefik** as its edge (80/443/50051, dashboard on `127.0.0.1:21000`). The HAProxy + Nginx stack below is a separate, optional compose file (`docker/docker-compose.loadbalancers.yml`) ; the Kubernetes `haproxy-ingress` controller and Ingress were removed 2026-11-03. Neither is running on west.

> **Validated (2026-10-27):** both `docker/haproxy/{edge,internal}/haproxy.cfg` pass `haproxy -c` under `haproxy:2.9.15-alpine` and haproxy 3.0 (`scripts/check-haproxy-cfg.sh`, CI). The trace id is captured per HTTP frontend into `txn.trace_id` and logged JSON-escaped; the edge keeps one well-formed client `X-Trace-Id` and mints a UUID otherwise. Backends resolve through Docker's DNS at runtime (`resolvers docker`). The edge's TLS certs live in `docker/haproxy/edge/certs/` (gitignored; dev cert from `scripts/gen-haproxy-dev-cert.sh`).

## Architecture

| Layer | Technology | Port | Role |
|-------|-----------|------|------|
| Edge | HAProxy 2.8+ | :21443/:21080/:21404 | TLS termination, rate limiting, trace injection |
| Internal | HAProxy 2.8+ | :21081/:21405 | Service routing, health checks, circuit breaking |
| Per-App | Nginx 1.25+ | :18080-:21090 | App-level LB, WebSocket upgrade, upstream failover |

## Deployment Targets

Deployment methods:

| Target | Method | Config Source |
|--------|--------|--------------|
| Docker Compose | `docker compose -f docker-compose.yml -f docker/docker-compose.loadbalancers.yml up -d haproxy-edge haproxy-internal` (an overlay: control/data networks come from the main file; the edge ports 21080/21443 are Traefik's while the main stack runs, so stop `unheaded-traefik` first) | `docker/` |
| Bare Metal | systemd units + apt packages | Manual install |
| LXD | System containers with proxy devices | `lxc launch` |
| containerd | OCI containers with `ctr run` | `ctr` CLI |
| NixOS | Not written: no HAProxy or Nginx module under `nix/modules/`; `nix/containers/gateway.nix` defines the nginx gateway only | — |

## Telemetry

| Signal | Pipeline | Dashboard |
|--------|----------|-----------|
| Metrics | HAProxy PROMEX + Nginx stub_status → Prometheus → VictoriaMetrics | `06_loadbalancers.json` |
| Logs | JSON format → Promtail → Loki | Grafana Explore |
| Alerts | None today: the 7 rules in `loadbalancers.yml` were deleted 2026-10-27 because nothing scraped `haproxy_*`/`nginx_*` (S-WELL-SPRING Step 163). They return, with promtool tests, when an exporter is scraped | Alertmanager |

## Interchangeable Alternatives

Follows the Kingdom's interchangeability pattern — any component swappable if it exports Prometheus metrics + JSON logs with `trace_id`.

| Role | Default | Alternatives |
|------|---------|-------------|
| Edge/Internal LB | HAProxy | Envoy, Traefik, Caddy, IPVS/LVS, Keepalived, Katran (XDP), Cilium |
| Per-App Sidecar | Nginx | Envoy, Caddy, Pingora (Rust), OpenResty, Sozu (Rust), linkerd2-proxy |

See [full comparison table](../docs/infrastructure/LOAD_BALANCERS.md#interchangeable-alternatives) for strengths, metrics endpoints, and trade-offs.

## Nginx Sidecars

| Sidecar | Port | Upstream Service | Upstream Port |
|---------|------|-----------------|---------------|
| nginx-wotan | 18080 | wotan | 18000 |
| nginx-dashboard | 20080 | dashboard | 20000 |
| nginx-kanban | 20081 | kanban | 20001 |
| nginx-gateway | 21090 | gateway | 21000 |

## The Go gateway's limiter

`services/gateway` (port 21000; nothing runs it) limits each client address by a token bucket. Settings of `rate_limit` in its JSON configuration:

| Key | Default | What |
|---|---|---|
| `enabled` | `true` | |
| `requests_per_sec`, `burst_size` | 100, 200 | One client's rate and burst |
| `max_clients` | 100000 | How many client addresses are kept. When the table is full, a new client takes the place of one whose bucket is full again. While there is none, all new clients share one bucket, counted in `gateway_rate_limit_untracked_total`; clients already in the table keep theirs, and one over its limit stays over it. 0 is the default |
| `cleanup_period` | 1 minute, in nanoseconds | How often idle clients are taken out |
| `trusted_proxies` | none | Addresses and networks of the peers whose `X-Forwarded-For` is believed. A network shorter than /8 (IPv6: /7) is refused |
| `client_ipv6_prefix` | 64 | The IPv6 network that counts as one client, 1 to 128 |
| `client_addr_header` | none | A header with the client's address alone, such as `X-Real-IP`, read from a trusted proxy in place of `X-Forwarded-For`. `X-Real-IP` is not read unless named here |

`HTTP_TRUSTED_PROXIES`, `HTTP_CLIENT_IPV6_PREFIX` and `HTTP_CLIENT_ADDR_HEADER` take the place of the last three where they are set.

## The Go gateway's TLS

With `UNHEADED_TLS_ENABLED=true`, or `tls.enabled` in its file, the listener is TLS 1.3 as at every service (`UNHEADED_TLS_CERT`, `_KEY_FILE`, `_CA_CERT`, `_PROFILE`), and a client must show a certificate unless `UNHEADED_TLS_MTLS_ENABLED` is `ask` or `false` ([[Service Auth|Service-Auth]], "Client certificates"). `GATEWAY_TLS_CERT` and `GATEWAY_TLS_KEY` name another certificate for its listener; then no client certificate is asked for unless `UNHEADED_TLS_MTLS_ENABLED=true`. A setting that is incomplete or cannot be read stops the start; before 2026-12-28 the `UNHEADED_TLS_*` settings were ignored and the listener was plain HTTP. The default routes still name their backends with `http://`: with TLS at the backends, write the routes in the file.

---

> **Source:** [docs/infrastructure/LOAD_BALANCERS.md](../docs/infrastructure/LOAD_BALANCERS.md) · [docker/haproxy/](../docker/haproxy/) · [docker/nginx/](../docker/nginx/)
