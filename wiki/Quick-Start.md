# Quick Start Guide

Get Unheaded running locally in ~10 minutes.

## Prerequisites

| Tool | Version | Check |
|------|---------|-------|
| Go | 1.26+ (toolchain go1.27.4 per go.mod) | `go version` |
| Docker + Compose | 20.10+ | `docker compose version` |
| curl | any | `curl --version` |
| Git | any | `git --version` |

On a fresh Ubuntu host (24.04 or later) `sudo ./scripts/install-prerequisites.sh` installs these, with `rustup` for `make build`; `--dry-run` prints the steps first. It starts no part of the stack and replaces nothing already on the host. Its optional parts and the host files it places are in [[Host Settings|Host-Settings]] and [QUICKSTART.md](../QUICKSTART.md).

## Build

```bash
go build ./...   # or: make build
```

## Test

```bash
go test ./... -count=1           # Full suite
go test ./... -race -count=1     # With race detector
```

## Run

```bash
cp db/.env.example .env && chmod 600 .env   # then set every *_PASSWORD
docker compose up -d             # Start the full stack (refuses to start without the passwords)
```

> If a host port is already taken (e.g. macOS Bonjour on 5353, or a host LB on 80/443),
> override it in a local `.env` — see Troubleshooting in [QUICKSTART.md](../QUICKSTART.md).

## Service ports (local defaults)

Open these in a browser:

| App | URL | Notes |
|-----|-----|-------|
| **Kanban board** | http://localhost:20001 | self-hosting cockpit |
| **Dashboard** | http://localhost:20000 | metrics + live packet-flow |
| **Grafana** | https://localhost:3001 (the deployment CA, like the fronts) | admin / `GRAFANA_ADMIN_PASSWORD` from `.env` |
| **Traefik dashboard** | http://localhost:21000 | edge proxy |

Kingdom service APIs (each exposes `/health`):

| Service | Port | Service | Port |
|---------|------|---------|------|
| Wotan | 18000 (HTTP) / 18001 (gRPC) | Cuirass | 19006 |
| Timeguru | 19000 | Dashboard | 20000 |
| Akira | 19100 | Kanban | 20001 |

Infra: VictoriaMetrics `8428` · ClickHouse `8123`/`9000` · Postgres `5432` (127.0.0.1 only, TLS; see [[The Well|The-Well]]) · CoreDNS `5353` · Traefik edge `80`/`443`. All but the edge bind `127.0.0.1`; see [[Port Registry|Port-Registry]].

## Verify

```bash
# All Kingdom services should return 200 OK on /health
for p in 18000 19000 19006 19100 20000 20001; do
  printf "localhost:%-5s -> " "$p"; curl -sf "http://localhost:$p/health" && echo || echo DOWN
done
```

---

> **Source:** [QUICKSTART.md](../QUICKSTART.md)
