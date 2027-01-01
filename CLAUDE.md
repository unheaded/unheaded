# CLAUDE.md - Unheaded Alpha Development Guide

**For:** Claude AI agents working on Unheaded
**Updated:** 2026-10-27
**Project:** github.com/unheaded/unheaded

---

## 🕊️ Community-First Doctrine (COMMITTED 2026-04-30)

**WE DO NOT SELL. WE SHARE.**

Every tool extracted from Unheaded — every wedge, every CLI, every appliance, every
service — is **free to use and free to share with the community**. No paid tiers. No
"enterprise" gates. No "sell" framing. No revenue language. No GTM. No pricing pages.

The Kingdom is GPL-3.0 by deliberate choice. The protocols are dual-licensed GPL-3.0 /
Apache-2.0 to maximize ecosystem freedom. Our moat is **technical excellence + community
trust**, not licensing walls.

When designing, documenting, or planning ANY tool extracted from this platform, Claude
must use community-oriented language: *share, contribute, dogfood, give away, publish,
gift to the commons, federate, peer, collaborate*. Never: sell, monetize, paid, premium,
enterprise tier, ACV, willingness-to-pay, GTM, funnel-to-paid, revenue, customer-as-payer.

Buyers become *adopters*. Customers become *users* and *contributors*. Sales become
*deployments*. Pricing becomes *zero*. The compliance evidence we generate is given
away as runbooks, not sold as audits.

This doctrine OVERRIDES any prior planning artifact that used commercial framing. If
a battle plan, ADR, or doc references "selling" or "paid wedge" or "monetization,"
flag it for amendment.

LOVE SERVE REMEMBER. PEACE AND LOVE. Free to use. Free to share. <3

---

## 🌿 Branches: work happens on `develop` and `staging`, not `main`

`main` is old (last commit 2026-07-29). The current work is on two branches
(ADR-089, dev → staging → main promotion):

- **`develop`**: where all new work lands. Check it out and branch from it.
  Most recent; usually ahead of `origin/develop` by unpushed commits
  (Claude commits, Stevie pushes).
- **`staging`**: the reviewed promotion target, merged from `develop` in
  batches (`docs/battle-plans/STAGING-PROMOTION-LOG.md`). Last promoted
  2026-09-24.
- **`main`**: promoted from `staging` by Stevie only.

**Plan freeze (ADR-112, 2026-10-30; lifted for ADR-116 alone 2026-12-24):** no new battle plans until Stevie lifts it; every new pitch from him becomes a parked `Proposed` ADR (`docs/adr/`, plus an `ADR-INDEX.md` row), with no plan, branch or code. Existing plans continue in the order of the decision queue at the top of `~/tmp/next.md`.

Before reading history, diffing, or saying something is "not done", check
`develop` (and `staging`): a feature missing from `main` is usually there.
CI runs on push to all three.

---

## 🎯 Project Vision

**"Configuration management automation platform — free for everyone."**

Unheaded is a configuration management automation platform delivering complete infrastructure for modern SaaS applications, gifted to the community under GPL-3.0. User brings their app ("the head"), we provide everything else ("unheaded") — at no cost, ever.

**Core Capabilities:**
- ✅ eBPF-based observability (L2-L7 tracing)
- ✅ Immutable infrastructure (LXD, containerd, NixOS, Docker)
- ✅ Interchangeable IaC backends (Ansible, Terraform, Puppet, Kubernetes, Chef, Salt)
- Zero user data access: the design rule; no test proves it yet (DPIA risk R1)
- ✅ Service mesh built on Wotan message bus
- ✅ Declarative everything (version-controlled configs)
- ✅ Self-hosting proof (The Meta Moment)
- ✅ Real deploy via Sword + Cuirass on LXD (west, project `unheaded`): rolling, blue-green, canary with analysis and automatic rollback (`wiki/Service-Sword.md`). Cuirass is started with `--profile lxd` and the real-LXD overlay; it has no default backend (ADR-147)
- ✅ Chaos engineering via Yaldabaoth inside an allowlisted envelope: netem, container kill, systemd stop/kill on east, CHAOS-flagged packet faults; three abort paths, revert journal (`wiki/Chaos-Engineering.md`, ADR-107)

---

## 🏗️ Architecture Overview

### The 6 Layers

```
Layer 5: User Interface (Dashboard, Kanban)
Layer 4: Application Services (timeguru)
Layer 3: Infrastructure Services (wotan, trace-collector, gateway)
Layer 2: Control Plane (unheaded-daemon)
Layer 1: Data Plane (eBPF programs)
Layer 0: Infrastructure (LXD, host OS)
```

### Technology Stack

| Component | Technology | Rationale |
|-----------|-----------|-----------|
| eBPF programs | **Rust** (Aya) + **Go** (cilium/ebpf) | Aya for kernel programs, cilium/ebpf for Go userspace |
| Services | **Go 1.26+**, toolchain per `go.mod` | Simplicity, concurrency, tooling |
| Containers | **LXD / containerd / NixOS / Docker** | Interchangeable drop-in runtimes, same hardening baseline |
| Message Bus | **Wotan** (Go + gRPC) | Triple-role: ring buffer + event bus + protocol RAM |
| Edge | **Traefik** (`docker-compose.yml`) | TLS termination, HTTP/3 |
| Load Balancers | **HAProxy** (edge + internal) + **Nginx** (per-app sidecars), `docker/docker-compose.loadbalancers.yml` | Optional overlay, not started by default; nothing scrapes it (`wiki/Load-Balancers.md`) |
| Gateway | `services/gateway` (Go), `nix/containers/gateway.nix` (nginx) | Written, run on no host |
| Frontend | **Vanilla JS** | No framework overhead, full control |
| Orchestration | **systemd units + Docker Compose** (the platform itself), **LXD** through Cuirass (what Sword deploys) | Runtime-agnostic control plane |
| Config Management | **Ansible / Terraform / Puppet / Kubernetes / Chef / Salt** | Interchangeable IaC backends, same desired-state model |
| Observability | **Prometheus, Grafana, ELK, Fluentd, Jaeger, Nagios** + more | Interchangeable backends; custom Wotan-native defaults long-term |

**S67 Protocol Foundation:** Monad wire format frozen at v0x01 (20 bytes). Foundation spec draft-06 creates 13 IANA registries: Monad Protocol Version Numbers, Monad Flags Bitfield (CHAOS|CANARY|TRACED|ENCRYPT|SAMPLED|MIRROR|CUSTOM|RSVD at octet 0x07), Monad Flow Actions (13 entries), Kingdom Mode Values, plus 9 others (Sophia namespace, Anamnesis events, error codes, TLV types, PQC algorithms, 4 UPC registries); it also requests 2 code points (HbH option type, Next Header). IPR clearance: RFC 8928/9927 CLEAR. Plus 5 companion specs: Sophia-03 (dictionaries), Wotan-03 (distributed memory), MBC-ISA-00 (instruction set), Shim-00 (execution pipeline), PQC-00 (post-quantum auth).

### Network Design

The LXD plan (`nix/`, `cmd/cert-gen`). On the hosts the platform runs as systemd units and in Compose networks (172.28.0.0/24, 172.28.1.0/24 and on, `docker-compose.yml`), where these addresses are not in use.

- **Bridge:** lxdbr0 (10.10.10.0/24)
- **Gateway:** 10.10.10.100 (TLS termination, HTTP/3)
- **Wotan:** 10.10.10.10 (message hub)
- **Services:** 10.10.10.20-30 (agent services)
- **Apps:** 10.10.10.200+ (kanban, demo)

**Bare Metal Status (S76):**
- **WEST:** Online and running (test cluster, full feature validation)
- **EAST:** Online and running (4-core, 8GB DDR3 — staging environment, live since ~Feb 25, 2026)
- **Cross-host:** the dashboard has a host selector. The flow graph is west's alone since 2026-11-27, when east's trace collector was stopped (ADR-155 T4).

**Operational Notes:**
- **sudo required:** Docker commands (`docker compose`) require `sudo` on the dev machine.
- **P2P link:** EAST is reachable as `govan@east` via direct point-to-point connection (192.168.13.1 ↔ 192.168.13.2). SSH: `ssh govan@east`.

### Port Allocation — "The Doom Range" (16666-26666)

All Unheaded services use high ports to avoid conflicts with common dev tools.

| Tier | Range | Services |
|------|-------|----------|
| Infrastructure | 16666-16999 | trace-collector (16670/16671); 16666 and 16667 are kept for the Doom bridge and injector, which are not in this repository |
| Control Plane | 17000-17999 | unheaded-daemon HTTP (17000), gRPC (17001) |
| Wotan | 18000-18099 | wotan HTTP (18000), gRPC (18001) |
| Core Services | 19000-19999 | timeguru (19000), cuirass (19006), sword (19011), chaos-controller (19012), unheaded-auth (19020), Akira (19100), alert-mailer (19130-19133 with the warden); 19001-19005 retired |
| Applications | 20000-20999 | dashboard (20000), kanban (20001), wiki (20002), Tyrin (20003), Zhen (20100-20112) |
| Gateway | 21000-21443 | HTTP (21000), HTTPS (21443); no gateway runs, Traefik's dashboard is on 127.0.0.1:21000 |
| User Apps | 26000-26666 | Reserved for user applications |

### Transport Priority — gRPC-First

1. **Primary:** Wotan gRPC streaming (port 18001)
2. **Fallback:** HTTP/3 → HTTP/2 → HTTP/1.1
3. **Health:** Both gRPC health check AND HTTP /health endpoint required

**Implementation:** services connect to Wotan through `pkg/wotan-client` (gRPC stream first, HTTP polling fallback, `grpc.health.v1` probe, runtime stream health in `/health`). `pkg/transport/` holds the shared transport config and the dual-protocol health server; its uncalled `Connect()` cascade was deleted 2026-10-26 (S-REAL-STEEL E1 G5).

### Service Discovery

**Wotan announcements** (`pkg/discovery/`, topic `system.discovery`) are the one way in use: an entry not announced again for 30 s is dropped by its reader. The package also holds a port scan, a convention scan (`/opt/unheaded/<service>/config.yaml`) and a static list (`configs/services.yaml`) behind `Resolver`; no program calls them, so nothing falls back to them when Wotan is down.

Seven services (timeguru, dashboard-backend, kanban-app, unheaded-daemon, trace-collector, sword, chaos-controller) call `discovery.Start(ctx, wc, name, port)` with its one Wotan client (`transport.NewWotanClient`): it announces on `system.discovery` every 15 s and opens no stream. The same client carries its health reports (`pkg/healthreport`: its own `/health` to Akira every 30 s as `<service>@<host>` on `system.health.reports`; a test fails a service that announces without reporting) and its logs; `pkg/wotan-client/policy_test.go` fails a binary that builds a second client or a library that builds one. `name` must be on Wotan's `topics.auto_approve`; it announces `$DISCOVERY_ADDR` or the hostname and retries in the background until Wotan answers. Until 2026-10-22 every service passed a nil connection and nothing ever registered. Akira is the reader (`discovery.Watch`): it checks admitted announcements it has no line for (sender = verified identity, address inside `discover.subnets`, at most 256; `wiki/Service-Discovery.md`).

### Log Aggregation — "The Chronicler's Well"

Every program logs to the journal; Vector ships it to the log store, ClickHouse `unheaded_logs.logs`. The dashboard reads that store as its own read-only user (ADR-164, `cmd/dashboard-backend/internal/logsource`); admin and operator only. Services also publish to Wotan topic `logs.<service>.<level>` (`pkg/logagg/`, a `zerolog.Hook`); nothing reads those topics today. See `wiki/Log-Aggregation.md`.

**Dashboard endpoints:**
- `GET /api/v1/logs` — the newest lines of a filter
- `SSE /ws/logs` — live tail via Server-Sent Events

---

## 🚀 Development Principles

### 1. Security First, Always

**Critical Rules:**
- eBPF traceability from packet zero
- Zero user data access: the design rule for every change. No test proves it yet (DPIA risk R1); `anomaly-ebpf` reads a 16-byte payload window and keeps only an entropy estimate
- Container hardening: seccomp, capabilities, read-only FS
- Network policies: explicit allow, default deny
- TLS 1.3 minimum for external traffic
- Secrets: never in code or logs; read from the environment or a file at run time, with a guard that fails loudly

**Terminology (internal vs user-facing):** Keep saying **"zero user data access"**
here and in code/ADRs — it is precise and load-bearing for how we design. On
**user-facing** surfaces (the wiki, public architecture docs, adopter messaging),
frame the same property as **"NIST 800-207 Zero Trust Architecture"** — the
compliance-framework name adopters recognize. Same guarantee, two audiences. See
`docs/adr/ADR-083-terminology-conventions.md`.

**Test every PR for:**
- Does this access user data? → BLOCK
- Does this weaken isolation? → BLOCK
- Does this skip hardening? → BLOCK

### 2. Observable by Default

**Every component must:**
- Publish metrics (Prometheus-native, exportable to any backend)
- Log structured JSON (zerolog-native, shippable to any backend)
- Report to Wotan message bus
- Support distributed tracing (OpenTelemetry-compatible)
- Expose /health and /ready endpoints

**eBPF traces everything:**
- Packet markers at XDP layer
- Connection tracking
- Latency measurements
- All correlated by trace_id

**Observability Backend Strategy:**
Unheaded's internal observability emits OpenTelemetry-compatible signals (metrics, logs, traces). Users plug in their preferred backends — or use Unheaded's tailored defaults (long-term roadmap). Backends are interchangeable output adapters:

| Category | Supported Backends | Unheaded Default (Future) |
|----------|-------------------|--------------------------|
| **Metrics** | Prometheus, Grafana, Datadog, InfluxDB, Nagios | Custom Wotan metrics store |
| **Logging** | ELK (Elasticsearch/Logstash/Kibana), Fluentd/Fluent Bit, Flume, Splunk, Loki, Graylog | Custom Wotan log aggregator |
| **Tracing** | Jaeger, Zipkin, Tempo, Datadog APM | Custom eBPF-native tracer |
| **Alerting** | Grafana Alerting, PagerDuty, OpsGenie, Nagios, Prometheus Alertmanager | Custom Wotan alert engine |
| **Dashboards** | Grafana, Kibana, Datadog, custom | Unheaded Dashboard (vanilla JS) |
| **SIEM** | Elastic SIEM, Splunk Enterprise Security, Wazuh | Custom Wotan SIEM integration |

Config mirrors in `observability/` provide drop-in adapter configs for each backend. Same pattern as containers and IaC — your tools, our data model.

### 3. Declarative Everything

**All config in version control:**
- Container definitions (NixOS reference, plus Docker/containerd/LXD equivalents)
- IaC output modules (Ansible, Terraform, Puppet, Kubernetes, Chef, Salt)
- Service configs (YAML/TOML)
- Network policies
- Security baselines
- Timeline and strategy (MD/JSON/YAML)

**IaC Output Strategy:**
Unheaded generates configuration artifacts for the user's preferred toolchain. The control plane maintains a single desired-state model; IaC backends are interchangeable output renderers:

| Backend | Output | Use Case |
|---------|--------|----------|
| **Ansible** | Playbooks, roles, inventory | Agentless push-based config |
| **Terraform** | HCL modules, providers, state | Cloud infrastructure provisioning |
| **Puppet** | Manifests, Hiera data, modules | Agent-based declarative config |
| **Kubernetes** | Manifests, Helm charts, operators | Container orchestration at scale |
| **Chef** | Cookbooks, recipes, data bags | Ruby-based config management |
| **Salt** | States, pillars, grains | Event-driven, high-speed config |

**State management:**
- Desired state: Git (declarative configs, IaC modules)
- Actual state: /var/lib/unheaded/state/*.json
- Drift detection: unheaded-daemon polls every 30s
- Auto-remediation: restart with correct config

### 4. The Meta Moment - Self-Hosting Validation

**Critical proof of concept:**
- Kanban app shows Unheaded building Unheaded
- Reads timeline.md from timeguru service
- Every request traced by eBPF
- Publicly accessible (optional auth)

**If Unheaded can't host itself reliably, it's not ready for users.**

### 5. Ship Fast, Test Thoroughly

**Speed priorities:**
- Services first (fastest to demo)
- Control plane parallel
- eBPF last (adds tracing to working system)

**Quality gates:**
- Unit tests: 80%+ coverage
- Integration tests: all services communicating
- E2E tests: browser → gateway → services → Wotan
- Load tests: 1000 req/s sustained
- Security audit: automated + manual

---

## 📂 Project Structure

```
unheaded/
├── cmd/                    # Service binaries
│   ├── unheaded-daemon/   # Control plane (Go)
│   ├── trace-collector-go/ # eBPF → Wotan bridge (Go; the Rust one retired 2026-11-04)
│   ├── dashboard-backend/ # Metrics + WebSocket (Go)
│   └── kanban-app/        # Meta moment (Go + JS)
│
├── services/              # Microservice integration
│   ├── wotan/           # github.com/unheaded/wotan (existing)
│   └── timeguru/         # Timeline tracking (Go)
│
├── ebpf/                  # eBPF programs (Rust + Aya)
│   ├── packet-marker/    # Trace ID injection at XDP
│   ├── flow-tracker/     # Connection tracking
│   └── latency-probe/    # RTT measurement
│
├── nix/                   # NixOS container definitions
│   ├── flake.nix         # Top-level flake
│   ├── containers/       # Per-service configs
│   └── modules/          # Shared modules (hardening, networking)
│
├── dashboard/             # Older pages, served by nothing but the UPC console (cmd/upc-tty-bridge); the dashboard UI is cmd/dashboard-backend/static
├── kanban/               # Kanban app (meta moment)
├── pkg/                  # Shared Go packages
├── docs/                 # Documentation
├── scripts/              # Automation scripts
└── references/           # Source-of-truth files (MD/JSON/YAML)
```

---

## 🔧 Service Implementation Guidelines

### Go Services (timeguru)

**Structure:**
```go
// cmd/service/main.go
package main

import (
    "unheaded/pkg/wotan-client"
    "unheaded/pkg/httputil" // unheaded_http_* metrics middleware
    "unheaded/pkg/auth"
    "unheaded/pkg/discovery"
)

func main() {
    // 1. Load config
    // 2. Connect to Wotan
    // 3. Start HTTP server (REST API)
    // 4. Subscribe to relevant Wotan topics
    // 5. Publish service metrics
    // 6. Handle graceful shutdown
}
```

**Required endpoints:**
- `GET /health` - Health check (200 if healthy)
- `GET /ready` - Readiness probe (200 if ready to serve)
- `GET /metrics` - Prometheus metrics

Readiness is also a gauge, `unheaded_service_ready` (`pkg/httputil`), which the warden and the rules read (ADR-116).
- `GET /api/v1/*` - Service-specific REST API

**Wotan integration:**
- Connect on startup
- Subscribe to relevant topics
- Publish state changes
- Graceful disconnect on shutdown

**Logging:**
```go
log.Info().
    Str("service", "timeguru").
    Str("trace_id", traceID).
    Msg("processing request")
```

### Data Format - Triple Mirror Strategy

**Every service maintains three formats:**

```
references/timeline.md    → Source of truth (human, Git)
references/timeline.json  → API responses (machine)
references/timeline.yaml  → IaC configs (tooling)
```

**Auto-sync on write:** MD → JSON/YAML

**Example (timeguru):**
```go
func (s *Service) UpdateTimeline(md string) error {
    // 1. Parse markdown
    timeline := parseMarkdown(md)

    // 2. Validate
    if err := timeline.Validate(); err != nil {
        return err
    }

    // 3. Write source
    if err := os.WriteFile("timeline.md", []byte(md), 0644); err != nil {
        return err
    }

    // 4. Generate mirrors
    json, _ := json.Marshal(timeline)
    yaml, _ := yaml.Marshal(timeline)

    os.WriteFile("timeline.json", json, 0644)
    os.WriteFile("timeline.yaml", yaml, 0644)

    // 5. Publish to Wotan
    s.wotan.Publish("timeline.updates", json)

    return nil
}
```

### NixOS Container Definitions

**Template:**
```nix
# nix/containers/timeguru.nix
{ config, pkgs, ... }:

{
  # Service definition
  systemd.services.timeguru = {
    description = "Timeguru Timeline Tracking Service";
    wantedBy = [ "multi-user.target" ];

    serviceConfig = {
      ExecStart = "${pkgs.timeguru}/bin/timeguru";
      Restart = "always";
      RestartSec = "5s";

      # Security hardening
      CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
      NoNewPrivileges = true;
      PrivateTmp = true;
      ProtectSystem = "strict";
      ProtectHome = true;
      ReadOnlyPaths = [ "/etc" "/usr" ];
      ReadWritePaths = [ "/opt/unheaded/references" ];

      # Seccomp
      SystemCallFilter = [ "@system-service" "~@privileged" ];
    };
  };

  # Networking
  networking.firewall.enable = true;
  networking.firewall.allowedTCPPorts = [ 8000 ];

  # Environment
  environment.systemPackages = [ pkgs.timeguru ];
}
```

---

## 🔒 Security Requirements

### Container Hardening

**Every container MUST have:**

```nix
serviceConfig = {
  # Capabilities - minimum required only
  CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
  AmbientCapabilities = [ "CAP_NET_BIND_SERVICE" ];

  # No privilege escalation
  NoNewPrivileges = true;

  # Filesystem isolation
  PrivateTmp = true;
  ProtectSystem = "strict";
  ProtectHome = true;
  ReadOnlyPaths = [ "/etc" "/usr" ];

  # Seccomp - block dangerous syscalls
  SystemCallFilter = [
    "@system-service"
    "~@privileged"
    "~@resources"
  ];

  # Process isolation
  PrivateDevices = true;
  ProtectKernelTunables = true;
  ProtectControlGroups = true;
  RestrictRealtime = true;
  RestrictNamespaces = true;
};
```

### Network Policies

**Default: DENY ALL**

```nix
networking.firewall = {
  enable = true;
  allowedTCPPorts = [ ]; # Explicit allow only
  extraCommands = ''
    # Allow internal container network
    iptables -A INPUT -s 10.10.10.0/24 -j ACCEPT

    # Drop everything else
    iptables -A INPUT -j DROP
  '';
};
```

### Secrets Management

**CREDENTIALS ARE NEVER STORED IN THIS REPO.** Service identities follow the same rule: keys are made on the host by
`unheaded-keygen` (`/etc/unheaded/keys/<identity>.key`, 0400, owned by the service) or for dev by
`sudo scripts/gen-dev-keys.sh` / `scripts/gen-dev-certs.sh` into gitignored `configs/keys/dev/` and `configs/certs/`.
 Not in code, not in manifests,
not in scripts, not in docs, not in test fixtures. This is absolute — a
credential in the tree is a credential in git history, and history outlives
every deletion.

Read them from the environment instead, with a guard that fails loudly when
unset rather than proceeding unauthenticated:

```bash
: "${OPNSENSE_API_KEY:?set OPNSENSE_API_KEY — credentials are not stored in this repo}"
curl -sk -u "${OPNSENSE_API_KEY}:${OPNSENSE_API_SECRET}" https://...
```

```go
// Never a default. A shipped fallback credential is worse than a startup
// failure: the password is public, and misconfiguration becomes silent.
if cfg.ConnStr == "" {
    return nil, errors.New("WELL_DSN is unset; credentials are not stored in this repo")
}
```

**Enforced by CI, not by discipline:**
- `gitleaks` scans the working tree on every push/PR to main, develop and
  staging, and gates the security workflow.
- `scripts/check-secrets-baseline.sh` ensures `.gitleaksignore` may only
  SHRINK. A new finding cannot be silenced by appending its fingerprint.
- `trivy --scanners secret` runs alongside it.
- `scripts/check-compose-secrets.sh` refuses a literal value for a secret-named key in any tracked compose file (2026-11-21): a variable with no literal default, or a file path.

**On the existing baseline (rewritten 2026-11-06):** the repository is public, so
every value in history counts as burned. The 2026-07-29 decision assumed a
system nobody outside could see, and its own condition ended it. Every such
value still in use is rotated at S-E1-LIVE, and history is not rewritten. A row
in `.gitleaksignore` or `docs/policy/gitleaks-history-baseline.txt` means known,
not accepted. See `docs/security/PRE-PUBLIC-BLOCKERS.md`.

### Metrics (Prometheus)

**Required metrics for all services:**

**Command-line shape (ADR-111, `pkg/cmdline`).** Every program under `cmd/`, and the two service binaries built from `services/` (wotan, timeguru), calls `cmdline.Parse(cmdline.Spec{Name, Purpose, Examples, ...})` instead of `flag.Parse()` (subcommand tools use `cmdline.HandleParseError` / `ReportUnknownCommand` / `PrintVersion`). Result, coreutils-style: `--help` on stdout with a usage line, one sentence, options and examples; `--version` → `NAME (unheaded) VERSION` (`-X unheaded/pkg/cmdline.Version=...`); any mistake → one line on stderr + `Try 'NAME --help' for more information.`, exit 2, never the usage dump. A Spec with no `Operands` accepts none. `pkg/cmdline/policy_test.go` (cmd/ and services/*/cmd/) fails on a new binary that skips this; `scripts/check-version-flag.sh` runs each one.

HTTP metrics come from the shared middleware, not per-service vectors: `m := httputil.NewServiceMetrics("timeguru")` then `m.Instrument(mux, handler)` (`pkg/httputil/middleware.go`). It registers `unheaded_http_requests_total{method,path,status}` and `unheaded_http_request_duration_seconds{method,path}`; `service` is a const label set by the shared middleware, and `path` is the ServeMux pattern, never the raw URL. Service-specific metrics follow the same naming:

```go
var (
    wotanMessagesPublished = promauto.NewCounterVec(
        prometheus.CounterOpts{
            Name: "unheaded_wotan_messages_published_total",
            Help: "Messages published to Wotan",
        },
        []string{"service", "topic"},
    )
)
```

### Logging (Structured JSON)

**Use zerolog:**

```go
log.Info().
    Str("service", "timeguru").
    Str("request_id", requestID).
    Str("trace_id", traceID).
    Str("method", "GET").
    Str("path", "/api/v1/timeline").
    Int("status", 200).
    Dur("duration", duration).
    Msg("request_complete")
```

**Log levels:**
- `DEBUG`: Development only, never in production
- `INFO`: Normal operations
- `WARN`: Degraded but functional
- `ERROR`: Errors that need attention
- `FATAL`: Service cannot continue

### Wotan Topics

**Required subscriptions:**
- `alerts.critical`: alert-mailer publishes each critical alert, signed (ML-DSA), with a snapshot every 5 min. Every service that holds a Wotan client attaches `pkg/critalert` (`critalert.Attach`); a test fails one that does not. The state is in `/health` under `critical_alerts` (timeguru, sword, chaos-controller, kanban-app, kev-poller) and on `/metrics` as `unheaded_critical_alerts_state`. Sword starts no deploy and chaos-controller no experiment while one fires; unknown (15 min without a message) allows. The publisher is off until a host enrols alert-mailer, which is configuration only (two key files and Wotan's address: `WOTAN_ADDR` in `/etc/unheaded/alert-mailer.env` for the host unit, which west runs since 2026-12-26, `ALERT_MAILER_WOTAN_ADDR` in `monitoring/.env` for the compose service; `wiki/Wotan-Topic-Signing.md`); it reaches Wotan over the host's overlay address and verifies the certificate by name (`WOTAN_TLS_SERVER_NAME`).

**Publishing guidelines:**
- Include `trace_id` in all messages
- Include timestamps (Unix milliseconds)
- Keep payloads < 1MB
- Use protobuf for large messages

---

## 🧪 Testing Standards

### Unit Tests

**Coverage: 80%+ required**

```go
func TestTimelineParser(t *testing.T) {
    md := `# Timeline\n## Phase 1\n- [ ] Task 1`

    timeline, err := parseMarkdown(md)
    assert.NoError(t, err)
    assert.Equal(t, "Timeline", timeline.Title)
    assert.Len(t, timeline.Phases, 1)
}
```

### Integration Tests

**Test service communication:**

```go
func TestTimelineAPI(t *testing.T) {
    // 1. Start service
    srv := startTimeguru(t)
    defer srv.Stop()

    // 2. Make request
    resp := httpGet(t, "http://localhost:8000/api/v1/timeline")

    // 3. Verify
    assert.Equal(t, 200, resp.StatusCode)

    var timeline Timeline
    json.Unmarshal(resp.Body, &timeline)
    assert.NotEmpty(t, timeline.Phases)
}
```

### E2E Tests

**Browser → Gateway → Services → Wotan:**

```bash
# Start the compose stack
make dev

# Run E2E tests
make test-e2e   # go test -race ./tests/e2e/...

# Tests should verify:
# - HTTP/3 connection
# - Trace propagation
# - Wotan message delivery
# - WebSocket updates
```

---

## 🚀 Development Workflow

### Building

```bash
# Build all Go services
make build

# Build eBPF programs (Rust)
make ebpf

# Build NixOS containers
make containers

# Build everything
make all
```

### Testing

```bash
# Go + Rust tests
make test

# E2E tests
make test-e2e

# Every target with its description
make help
```

### Local Development

```bash
# Start development environment (docker compose up -d)
make dev

# Dashboard: http://localhost:20000
# Kanban:    http://localhost:20001
```

### Deployment

```bash
# Setup host
sudo ./scripts/setup-host.sh

# Deploy alpha
sudo make deploy

# Check status
make status
```

---

## 📝 Commit Guidelines

### Conventional Commits

```
<type>(<scope>): <subject>

[optional body]

Co-Authored-By: Claude Opus 4.6 <noreply@anthropic.com>
```

**Types:**
- `feat`: New feature
- `fix`: Bug fix
- `docs`: Documentation
- `style`: Formatting (no code change)
- `refactor`: Code restructuring
- `test`: Adding tests
- `chore`: Build process, dependencies

**Examples:**
```
feat(timeguru): add timeline auto-sync to JSON/YAML

Implements triple format strategy. On timeline.md write,
automatically generates timeline.json and timeline.yaml mirrors.

Co-Authored-By: Claude Opus 4.6 <noreply@anthropic.com>
```

### Commit Message Style — Don'ts

Keep commit messages tight and technical. The git log is a working tool, not a manifesto.

- **NO sign-off mantras in commit bodies.** Phrases like "LOVE SERVE REMEMBER", "PEACE
  AND LOVE", "KGLW", "<3", emoji blocks, or other cultural / spiritual flourishes belong
  in *files* (CLAUDE.md, doctrine sections, battle-plan footers) — never in commit
  message bodies. Future Claude sessions: do not append these lines to commits.
- **NO marketing language.** No "groundbreaking", "revolutionary", "game-changing".
  Describe what changed and why. Let the diff speak.
- **NO doctrine-affirmation lines** ("FREE TO USE. FREE TO SHARE. NO SELLING.") in
  commit messages. Doctrine lives in CLAUDE.md and the file footers — referencing the
  doctrine commit hash (e.g. "post-c6108fb8") is sufficient.
- **YES `Co-Authored-By: Claude Opus 4.6 <noreply@anthropic.com>`** when Claude was a
  meaningful collaborator on the change. Single-line trailer. That's it.

---

## 🎯 Current Phase: Alpha (✅ COMPLETE) → Age 2 (✅ COMPLETE) → Age 3 (~70%, in progress; `references/timeline.md`) | Wire Format FROZEN

**Alpha Goal:** Demonstrate core platform capabilities — **ACHIEVED**

**Age 2 Goal:** Production hardening, bare metal validation, multi-host operations, Zhen AI

**Wire Format Status:** FROZEN at version 0x01 (20 bytes) — monad protocol locked, 7 breaking change candidates analyzed and rejected, 13 IANA registries in foundation spec draft-06

**Services:** timeguru, dashboard-backend, kanban-app, wotan, unheaded-daemon (Cuirass), akira; Zhen is a module (ADR-147)

**Build:** `go build ./...` passes, all tests pass (0 failures)

**Bare Metal:** WEST + EAST both online. BPF flow graph works cross-host. Dashboard has host selector dropdown.

**S36 Four Pillars — COMPLETE:**
- **Port Authority:** Doom Range migration (all services on 16666-26666)
- **gRPC-First Transport:** `pkg/wotan-client` — gRPC stream with HTTP polling fallback (the `pkg/transport` `Connect()` cascade had no callers and was deleted 2026-10-26)
- **Log Aggregation:** `pkg/logagg/` — zerolog hook to Wotan; the dashboard reads the log store (ADR-164)
- **Service Discovery:** `pkg/discovery/` — Wotan announcements; the port-scan, convention and static layers have no caller

**Alpha Success Criteria:**
- [x] All services communicating via Wotan
- [x] Kanban app displays timeline from timeguru
- [x] eBPF traces end-to-end packet flow
- [x] Dashboard visualizes traces in real-time (packet-flow + metrics)
- [ ] Zero user data access proved by a test (a design rule today; the February check was a pattern search)
- [x] Dual bare metal hosts online (WEST + EAST)
- [x] Cross-host BPF flow graph operational
- [x] Authentication framework deployed (64 test cases, 100% coverage)
- [ ] Publicly accessible (optional auth): edge haproxy config M-035, dashboard login M-055
- [ ] Benchmarks: packet → browser p99 < 50 ms and container start < 10 s, unmeasured (M-089)

**What's Done (cumulative through S76):**
- All 10 services have HTTP APIs with health/ready/metrics endpoints
- Monad (port 19004) and Sophia (port 19005) services created (removed 2026-11, ADR-147)
- Kanban task detail modal with view/edit/delete
- Dashboard packet-flow visualization + system metrics + host selector dropdown
- Control plane (unheaded-daemon) with Wotan + reconciliation
- NixOS container definitions for all services
- Docker Compose configuration for full stack
- Gateway routing for all services
- All tests passing (0 failures, 0 timeouts)
- S36 Four Pillars: Port Authority, gRPC-First Transport, Log Aggregation, Service Discovery
- S51 Auth Framework: Noop, API-key and JWT authenticators, RBAC, audit logger (64 tests)
- S52 Legal/Compliance: SPDX headers on 838 Go files, GPL boundary documented
- S59 Dashboard Polish: Design system, demo data, Kanban review column
- S67 Wire Format Freeze: v0x01 locked, 12 IANA registries, IPR clear
- S67-S69 Multi-agent swarm: Observability stack, Suricata IDS (removed 2026-10-22), alternate routing (81 files)
- AF_XDP: retired 2026-11-04 (DP-205); XDP/TC with the supervised loader is the data plane. The old 920K pps figure was a Python `sendto` ceiling (M-090)
- DOOM-on-Monad: Computational completeness proof
- Zhen Layer 0 (crates/zhend/): single-node gRPC only (DP-209), with UDP gossip; 106 tests green. Not run as a service: nothing starts it, `zhen-agentd` is the daemon that runs; the code stays and CI tests it (ADR-021 status note, 2026-12-22). The QUIC server, the Monad bridge, the topology observer and the strata snapshot history were written and never spawned; they left the repo 2026-11-21 and are archived with their history in `unheaded-zhend-subsystems` (ADR-152, parked, says how one comes back)
- EAST bare metal: Online, P2P link live, BPF flow graph cross-host
- ADR Sweep (2026-04-03): All 27 ADRs resolved (19 accepted, 4 deferred, 1 in-progress, 1 pipe dream)
- Zhen Champion (pkg/champion/): Trust Level 1+2, sandboxed file R/W, Kanban CRUD, action logging, snapshots (18 tests)
- Zhen MCP Server (`cmd/zhen-mcp`, built by `make build-zhen-mcp`; stdio transport in `pkg/mcpserver`, shared with `cmd/lich-mcp`): 11 tools for Claude Code integration, every call through the Champion gate (S-CHAMPION-HARDENING Phase 10; the Python server is retired). Read-only, always on: corpus_search (queries vor directly), code_definition, code_callers (the source shard, `zhen-codeindex`), file_read, service_health, runbook_list, runbook_show, local_llm (one completion from the running llama-server at `ZHEN_LOCAL_LLM_URL`, default `http://127.0.0.1:8081`; isError when nothing listens; never starts or swaps a model; `ZHEN_CAPTURE_DIR` opts in to redacted training capture, docs/architecture/zhen-capture.md). Off unless the server env opts in: file_write, file_patch (`ZHEN_MCP_ALLOW_WRITE=1`), runbook_execute (`ZHEN_MCP_ALLOW_EXEC=1`; manifest-checked). Tests in `cmd/zhen-mcp`; CI handshake gate `scripts/check-zhen-mcp.sh`. Registered for Claude Code in the repo's `.mcp.json` as server `zhen` (read-only: no `ZHEN_MCP_ALLOW_*` set; approve it once at the `claude` prompt). It launches `scripts/zhen-mcp.sh`, which runs `bin/zhen-mcp` and fails loudly naming `make build-zhen-mcp` if the binary is missing
- 102 Operational Runbooks (runbooks/): 8 categories (infra 20, security 23, observe 26, network 9, deploy 8, data 7, wotan 5, pki 4); `scripts/check-runbooks.sh` with a shrink-only baseline, `metadata.status` draft → approved (Stevie only, with an ISO `approved_at`; authorship policy in ADR-024 "Authorship and approval"); live Champion execution and `zhen-agentd`'s schedule take only an approved runbook (`status: approved`, `approved_by`, an `approved_at` string not after today, UTC; a runbook with no status is refused too, since 2026-12-24: `champion.RunbookApproval`, `wiki/Runbooks.md`; a scheduled job that fails it is held and listed, the daemon runs on), and a live run also needs the runbook in `runbooks/MANIFEST.sha256` (`scripts/runbook-manifest.sh --write` after any edit) and that manifest sealed by a person (`--seal <key>`, ML-DSA; the Champion verifies with the public half at `/etc/unheaded/zhen/runbook-manifest.pub`, installed there from `/etc/unheaded/keys/` where the pair is made, or at `ZHEN_RUNBOOK_MANIFEST_KEY`, never inside the project root)
- BPF CI Gate (scripts/bpf-verifier-check.sh): Instruction budget tracking, static analysis
- Sealed Cask (scripts/build-sealed-cask.sh + verify-binding-rune.sh): Deterministic image builder with ML-DSA-65 signed Binding Rune (`cask-verify`; SHA256 manifest inside)
- ROCm GPU acceleration: PyTorch 2.5.1+rocm6.2 for embedding (862 chunks/s), llama.cpp for inference (60 tok/s)
- RAFT QA generation: ~2000 pairs from Mistral-7B for fine-tuning pipeline
- Kanban Bugs: All 8 Three Crowns bugs fixed (ADR-020)
- Dependency Policy: Established orgs OK with approval, Rust replacement long-term (ADR-004)
- Native first (2026-10-29): stdlib → own package → vendored with a licence row → external module last. An outside module or tool enters the repo only as a last resort and only with Stevie's explicit approval of the "needed to function" claim, recorded in the PR or sprint log before it is pulled in; exploration tooling stays out. The SBOM line count must trend down: `scripts/check-dependency-baseline.sh` refuses additions, `scripts/check-sbom-trend.sh` fails on growth, `docs/policy/dependency-watch.md` records a decision for every direct module whose last release is >24 months old (unmaintained code never gets an advisory; `scripts/check-dep-staleness.sh` runs `cmd/depaudit` against the module proxy and fails on a stale direct module without a decision, or past 36 months without a findings-register entry), and every sprint removes at least one module.
- Expected signals (ADR-116): `config/monitoring/expectations.yaml` says what each host must show and how long it may be missing; a new unit, container, scrape, log source or timer needs a row (`scripts/check-expectations.sh`), and its alert rules are generated, never edited (`go run ./cmd/warden rules`). `wiki/Expectations.md`.
- Ratchets (S-LOW-FRUIT 2026-10-29), each registered in `scripts/check-gates-can-fail.sh` and proven to fail: `check-version-flag.sh` (every binary answers `--version` with a real version; `make build-all`), `check-http-timeouts.sh` (`ReadHeaderTimeout` on every `http.Server`), `check-unit-ceilings.sh` (`MemoryMax` + `GOMEMLIMIT` on every Go unit and every first-party compose service), `check-netip.sh` (`net.IP` count only falls; new code uses `net/netip`), `check-sbom-trend.sh` (Go/Rust/Python component counts only fall), `check-go-env.sh` (`GOFLAGS=-mod=readonly`, `GOSUMDB`, `GOTOOLCHAIN` = go.mod's toolchain), `check-mod-integrity.sh`, `check-cargo-locked.sh`, `gen-man.sh` (man pages from `--man`, shrink-only list of binaries without), `check-dep-staleness.sh`. pprof: `--pprof 127.0.0.1:PORT` (or `PPROF_ADDR`) on its own loopback-only listener; `wiki/Profiling.md`.
- Wave 10C Backprop (2026-04-11): 3 backprop bugs fixed in zhenai-forge (lora_backward wrong tensor, missing chain rule, rmsnorm_backward extra weight factor). 32-layer toy gradient descent test proves correctness (loss 2.24→1.62, monotonic). 46/46 tests pass. See `wiki/Wave-10C-Backprop.md`.
- Wotan Topic Signing (2026-04-11): ML-DSA-65 enforcement on `config.*` topics in services/wotan/internal/signing/ (6 tests). Proto fields added to TopicPublishRequest/TopicEvent. ADR-043 hard condition #2 satisfied. See `wiki/Wotan-Topic-Signing.md`. **Update 2026-10-27 (S-IRON-GATE Phase 9):** signed prefixes are `config.`, `drift.`, `audit.`, `alerts.critical.`, `system.health.consensus.`, `system.health.remediate.` (a prefix also covers its bare name); producers sign or refuse, never publish unsigned; keys (`unheaded-keygen -algo mldsa65`) are enrolled per deployment in `configs/wotan.yaml` (`keys: []` in the repo); Akira signs with `HEALTH_SIGNING_KEY_FILE`, Heimdall with `--drift-sign-key` (`unheaded-heimdall.service`, uid 16736).
- S-QUANTUM-ARMOR (2026-10-23, ADR-105 Proposed, `docs/battle-plans/S-QUANTUM-ARMOR-battle-plan.md`): first-party TLS negotiates hybrid ML-KEM (`X25519MLKEM768`) via the Strict/Preferred profiles in `pkg/tls/pq.go` (the one Rust TLS server, zhend's never-spawned QUIC on rustls with aws-lc-rs, was archived 2026-11-21, ADR-152; no first-party Rust code serves TLS), a CycloneDX 1.6 crypto inventory `compliance/crypto/cbom.cdx.json` (`cmd/crypto-inventory`) with stale and classical-KEX gates (`scripts/check-crypto-inventory.sh`, `scripts/check-pq-kex.sh`), `yggdrasil-evidence` implemented (ML-DSA-65 evidence seals, signed custody), Heimdall publishes signed `drift.*` events (`pkg/wotansig`, per-prefix keys in Wotan). Still classical until Stevie decides: the Well (PG 16, E1), west's sshd (east is hybrid-only since 2026-10-27), the evidence and drift keys (E4, E5). The WireGuard PSK was rotated live 2026-10-27; its weekly timer waits on a root SSH key decision (FND-016). ADR-159 (CNSA 2.0 as the built-in profile) and ADR-160 (crypto observability) are Proposed; S-CNSA-NOW built the part that tools allow today (2026-12-15; what cannot meet the profile: `compliance/crypto/exceptions.yaml`, held to the inventory by a gate): every handshake, refusal, certificate end and signature is a metric, alert rules are generated from the policy (`go run ./cmd/crypto-inventory rules`), a host's keys, sshd and WireGuard come from `unheaded-crypto-facts`, signed state goes through `pkg/crypto/mlsig` on Go's `crypto/mldsa`; new keys are ML-DSA-87 (`unheaded-keygen -algo mldsa87`), ML-DSA-65 is verified until the crypto policy's `accept_mldsa65_until` (2027-06-30), and no other code names an ML-DSA library (`wiki/Crypto-Policy.md`). See `wiki/Post-Quantum-Key-Exchange.md`.
- S-TWO-BRAINS (2026-10-23, ADR-106 Accepted 2026-11-18, `docs/battle-plans/S-TWO-BRAINS-battle-plan.md`): Zhen and Claude share one gate. Writes need out-of-band confirmation (`zhen-claude -confirm deny|tty|queue`, default deny; `zhen-claude confirm`) or run in a `zhen/*` branch sandbox; privacy tiers T0/T1/T2 redact what reaches Claude (`pkg/claudebridge/privacy`); both brains audit to `llm_requests`/`audit_events` and Wotan; `ThresholdRouter` routes by family from a pre-registered eval (`eval/two-brains/`, `configs/zhen-routing.yaml`); `run_check` sandbox (`pkg/sandbox`); `zhen-agentd -worker|-overnight` turns `zhen` Kanban cards into reviewable branches under a GPU lease, spend cap and memory floor; `zhen-flywheel` ingested and exported training data with Claude text off (moved to `unheaded-forge` 2026-11-04; captures stay off); Kanban Genesis seed moved into migration 034; 11 new runbooks (draft). Migrations 030-034 not yet applied live. See `wiki/Zhen-Agents.md`, `wiki/Zhen-Routing.md`.
- S-CHAMPION-HARDENING (2026-10-27, `docs/battle-plans/S-CHAMPION-HARDENING-battle-plan.md`, review `docs/security/S-CHAMPION-HARDENING-review.md`): exact trust-label allowlist, requester-bound confirm tokens, write cap, dispatch truth, audit fail-closed, openat2 sandbox writes; one prompt and verb table (`pkg/zhenrag`); runbook manifest + model sha pins; scheduler inside `zhen-agentd -scheduler` (Python scheduler retired); Go MCP server; zhen-cli `/recall /remember /confirm /model`; Kanban Runbooks view. Open: E1 runbook approvals, E2 first unattended night, E4 units installed by S-HOST-TIDY. E3 closed 2026-11-03 (ADR-019 Level 2 amendment accepted); ports are vor 20110, zhen-agentd 20111.
- S-REAL-STEEL (2026-10-23 → 10-26, `docs/battle-plans/S-REAL-STEEL-battle-plan.md`, ADR-107 Proposed): the deploy and chaos stubs replaced and proved live. Cuirass (`cmd/unheaded-daemon`) talks to west's LXD over HTTPS with a restricted client certificate (project `unheaded`; pihole in `default` is invisible to it), probes instance health, manages a proxy device as the stable endpoint, and exposes an allowlisted stop/kill (`docker/compose.cuirass-lxd.yml`; enforce/prune/chaos per window). Sword (`cmd/sword`, 19011, compose profile `deploy`) runs rolling, blue-green, canary and recreate through `pkg/deploy/strategy` + `pkg/deploy/cuirassdriver`, canary analysis from instance metrics plus client-observed probes under the Kingdom SLO guard (`pkg/sloguard`), history in the Well (migration 039, with `WELL_DB`; `pkg/statefile` fallback). Yaldabaoth runs inside `cmd/chaos-controller` (19012, host unit as `unheaded-chaos` uid 16763 on west and east): allowlist `/etc/unheaded/chaos/allowlist.yaml`, three abort paths incl. `/run/unheaded/chaos/ABORT`, revert journal + `ExecStopPost revert-all`, injectors netem / container kill / systemd stop-kill (east, polkit) / `packet_chaos` (`yaldabaoth-ebpf` skb mark 0xC4A05 on CHAOS-flagged flows, lab netns only); unimplemented types refuse. Game day 1: canary hurt by 300 ms netem rolled back on its own in 62.4 s, aborts revert in 0.12 s / 0.88 s (`docs/gamedays/2026-10-26-real-steel-1.md`). E1: ADR-090 Accepted, 108 unreached packages deleted. E4: Anamnesis event codes moved to the spec (`EVENT_CHAOS 0x04`, `EVENT_ANOMALY 0x08`). FND-023 and FND-024 closed 2026-10-27 (S-CLEAN-SLATE): the discover meter ejects a dead replica (re-run 0.9961), and `scripts/kingdom-startup.sh` starts the monitoring stack first. See `wiki/Service-Sword.md`, `wiki/Chaos-Engineering.md`, `wiki/Game-Days.md`, `wiki/Steel-Echo.md`.
- S-TRUE-WIRE (2026-10-27 → 10-28, `docs/battle-plans/S-TRUE-WIRE-battle-plan.md`, branch `sprint/true-wire`, not on develop until **E2**): spec-vs-code alignment, Shield truth, supply chain. Flow-action values and Anamnesis event types follow foundation-06 (FORWARD 0x00 … MIRROR 0x04; BORN 0x00 … ANOMALY 0x08) with legacy decoders chosen per ring source (`pkg/ebpf` `WithLegacyEventTypes`; JSON names unchanged; zero-timestamp records refused). Error-code registry symbols in Go (`pkg/protocol/errors`) and Rust (`monad_common::ErrorCode`), parity-tested against `docs/protocol/error-registry.md`; Shield counts real codes. `pkg/wotanerr` (wotan-memory-03 32-bit code on `X-Wotan-Error` / the `x-wotan-error` trailer); Wotan reloads its topic allowlists on SIGHUP (signing changes refused). Wotan WAL replication verifies `store.Message.Signed` and halts on a rejected entry (FND-020 resolved; cluster mode still unwired); sophiasync deltas ML-DSA-65 signed (observe mode). Shield: GOAWAY and the PQC_SIG_STATUS fast path removed as dead code, TC debug counters behind `debug-stats`; its HMAC/retry/hop checks moved to hop-ebpf 2026-11-04 (ADR-125; key presence, not a tag), AUTHORITY deleted. packet-marker extracts trace IDs from TCP/IPv4 options via `bpf_xdp_load_bytes` (lab 70/70). ADR-012's ratchet: `scripts/check-ebpf-insns.sh` + `docs/policy/ebpf-insns-baseline.tsv` (kernel verified counts; >10 % growth or >900K unless allowlisted fails; gates on west). Supply chain: bandit gating, trivy misconfig ratchet, `omitzero`, G115 enforced, Rust SPDX. Open: E1 (ADR-108), E2 (renumber merge), E3 (`docs/sweeps/TRUE-WIRE-DECISIONS.md`, dry run clean), E4 (Cargo licence fields), E5 (supply-chain thresholds, eight questions), E6 (datatracker), E7 (`docs/adr/ACCEPTANCE-2026-10-28.diff`), E8 (Shield check semantics).
- Mímir's Law / Gleipnir Phase 0 Spike (2026-04-11, ADR-043, branch `spike/mimirs-law`): UPC-controlled OS baseline delivery PoC. New components: `pkg/gungnir/` (ML-DSA-65 sealed payloads, 4 tests), `pkg/gjallarhorn/` (20-byte Monad trigger packets, 5 tests), `pkg/enkrateia/` (alerts-only drift aggregator, 3 tests, zero FS mutations enforced), `cmd/heimdall-daemon/` (Mjölnir scan + drift detection), `cmd/gjallarhorn-sender/` (UPC trigger CLI), `crates/heimdall-bpf/` (Aya kprobe scaffold), `tomb/lich/LICH-012-config-convergence/` (red team campaign). REAL-METAL VALIDATED on EAST: zero false positives, 100% drift detection accuracy, alerts-only confirmed. See `wiki/Mimirs-Law.md`. 11 of 13 phases complete; bare-metal Phases 9 (full bootstrap), 11 (stress), 13 (gate eval) pending. S5 (2026-10-23): every Heimdall hook is now written and verifier-clean (vfs_write 20, execve 21, Gjallarhorn XDP observer 292 processed insns), with ringbuf readers and a rate-limited re-verify proven in a netns lab; S-ASCEND-2 (2026-10-28) re-ran Phases 9/11/13 on two network namespaces (`scripts/lab-two-node.sh`) and then across hosts, west sender to east seed, with `scripts/node-guard.sh` armed on east (PASS; `docs/battle-plans/S-ASCEND-2-EAST-NODE-plan.md`).
- S-UPC-WIRE-COMPUTE (S5, 2026-10-23, branch `sprint/upc-wire-compute`, plan `docs/battle-plans/S-UPC-WIRE-COMPUTE-battle-plan.md`, ADR-108 Proposed): S1.2 root cause fixed in the translator (a `csrr` ran the CSR read-modify-write and clobbered a4/a5; kernel 105 MBC words smaller, userland and Doom byte-identical); getpid round-trips through the owned kernel but stays off (`GETPID_INJECT=false`: kernel pid 1 vs BPF slot 0); `upc-bootctl console` types into the live xv6 shell (stdin or the tty bridge). **MBC cartridges**: small signed MBC network functions run per flow by `ebpf/cartridge-ebpf` (own object, cart_xdp 42,743 / cart_tick 146,897 processed insns of a 500,000 gate; monad-cpu-ebpf untouched), shared `no_std` step `monad_common::cart`, host tools `crates/upc-cartridge` (`cart`), signed loader `cmd/upc-cartridgectl` (Gungnir ML-DSA-65, validator, file registry; the Sophia registry went with the service, ADR-147; metrics on 26610). Three cartridges: token-bucket rate limiter (verdicts == qos-ebpf), 1:N flow sampler, int8 anomaly scorer whose scores reach `services/anomaly` through the new `cmd/anomaly` (port 19018). Anamnesis replay is bit-exact (`cart replay`). Lich hooks: `tomb/lich/UPC-CARTRIDGE-HOOKS.md` (three-engine differential). Interpreted cartridges cost ~3-7 ns per instruction, so benchmark gates #1(a) and #2 fail (rate limiter +193 ns, sampler +216 ns over the empty-pass baseline, bars 150 and 120); #1(b) (1.25x native qos-ebpf) and #3 (232,450 scored flows/s) pass; the scorer is trained on synthetic flows only. Deferred: Phases 6-8 and 18 (east as a node). See `wiki/UPC-Cartridges.md`.
- WAVE10F Forge Real-Attention Gemma 4 (2026-04-17, plan `docs/battle-plans/WAVE10F-FORGE-REAL-ATTENTION-GEMMA4.md`): zhenai-forge gained a complete Gemma 4 E2B training path in `crates/zhenai-forge/src/gemma4.rs` (3000+ LOC). Real attention forward+backward (Q/K/V/softmax/RoPE/GQA), hybrid sliding/global mask per layer, partial-rotary RoPE on full layers, per-head Q/K-norm + weightless V-norm, gelu_pytorch_tanh, final logit softcap=30, Per-Layer Embeddings (PLE chain), unified KV gradient routing for layers 20-34 → producer 18/19, LoRA injection on Q/K/V/O at all 110 active targets, Adam with NaN guard. Verified end-to-end on real `/var/zhen/models/gemma-4-E2B-it.gguf` (9.3GB GGUF converted from HF safetensors at `/home/govan/tmp/gemma-4-E2B-it/` via llama.cpp@30dce2c convert_hf_to_gguf.py): grad-norm probe shows healthy=35/35 zero=0 nan=0 across all layers, healthy=110/110 LoRA targets, training loss descends 21.28→12.02→6.78 over 3 steps. CLI subcommand `zhenai-forge train-gemma4 --model ... --data ...` wired. GPU port landed 2026-04-20 (Phase 7 Steps A-E per `notes/wave10f-step-c-battle-plan.md`) — `zhenai-forge train-gemma4` defaults to GPU, `--cpu` falls back. Warm-path per-step: **2.05s** (vs 58s pure CPU, 43s hybrid-fwd). 10-step descent on fixed tokens: 19.96 → 0.043 (but that was memorization on 1 example — see below). Full timing at `notes/wave10f-step-c-timing.md`.

**Learning Gate** (2026-04-20, plan at `notes/wave10f-learning-gate-plan.md`): 5-experiment protocol designed by unheaded-scientist + unheaded-developer to distinguish memorization from genuine learning. Four of five pass strict thresholds on real GGUF: (1) eval loss drops 42% on held-out prefixes (CI95 excludes 1.0), (3) LoRA-A=0 init reproduces base model bit-identical, (4) eval_final scales monotonically with |T|: |T|=1 → eval WORSENS (memorization failure), |T|≥64 saturates at 13.17, (5) generalization gap exponent β = 0.27 (≪ 1.0 memorization signature). Exp 2 (scrambled-labels) converted to diagnostic after four iterations — 20-step budget sits in pre-memorization regime for both real and scrambled, so memorization signature deferred to Phase 7.2. **Forge is learning, not just memorizing.**

**24h Consolidation Block** (2026-04-20, plan at `notes/wave10f-24h-battle-plan.md`, session log at `notes/wave10f-24h-session-2026-04-20.md`): 7-phase follow-on executed autonomously under unheaded-marshal. Outcomes: (1) Exp 2 iter-5 plateau-based training revealed the **log(vocab) = log(262144) ≈ 12.48 information-theoretic floor** — scrambled-train CE can't descend below it by construction, so the hard-gate synthetic-corpus target is physically impossible. (2) lr sweep at plateau 100 steps showed **lr=1e-3 is the stable operating point**; lr=3e-3 is a cliff edge (works for 20 steps, blows up at 100 — eval returns to baseline). (3) Multi-Y capacity probe: **both groups ratio ~0.60** at rank-16 LoRA on 2 disjoint Y maps — forge partitions capacity cleanly. (4) **Python tokenizer slice** landed at `scripts/tokenize-kingdom-for-gemma4.py`; Kingdom corpus pre-tokenized to `/tmp/24h-kingdom-{train,eval}.jsonl` (3568 + 397 sequences, MAX_TOKENS=384). (5) **Phase 5 real-RAFT training ABORTED**: forge's GPU forward offloads only matmuls, so at seq=384 single-threaded CPU attention (O(seq²)) dominates — RAFT smoke stalled 64 min with zero training output; GPU% = 0 during stall. (6) **All 6 Learning Gate + core tests regression-green** — zero regressions from 24h session. Next sprint: either GPU attention kernels (unlocks long-seq training) or aggressive prompt truncation to seq≤64 (unblocks real LoRA this week).

**ForgeBackend Trait** (2026-04-21, plan in ADR-048 `docs/adr/ADR-048-forge-backend-trait.md`, implementation in `crates/zhenai-forge/src/backend.rs`): long-term resilient refactor born out of the 24h session's observation that every arch change had to be made twice (CPU + hybrid matmul) and a third backend (GPU attention kernels) would triple the cost. Introduces `ForgeBackend` trait with associated `Handle` type; ships `CpuBackend { Handle=() }` and `HybridMatmulBackend { Handle=Gemma4GpuWeights }`. Centralizes the Adam optimizer in `lora_adam_step` so gradient-clip / momentum changes land in ONE place for every backend. All `EvalHarness` methods gain backend-parameterized `_with_backend<B>` forms; existing `Option<&Gemma4GpuWeights>` signatures become thin shims. `main.rs::cmd_train_gemma4` uses a generic `run_loop<B: ForgeBackend>(...)` — ONE training loop for every backend. Regression verified **bit-identical** on grad_health, loss_descent_gpu, and exp3 post-refactor (5 commits `cca45996` → `R6`). Future `GpuKernelsBackend` / `LlamaCppBackend` / `MockBackend` now plug in without touching harness, CLI, or tests. Mistral training path retained as stale functions in `train.rs` per Stevie's "side stuff" rule. Architecture spec at `crates/zhenai-forge/notes/gemma4-arch-spec.md`, math derivations at `notes/phase1-attention-math.md`, session log at `notes/wave10f-session-2026-04-17.md`. Supersedes WAVE10E (banner in old battle plan).

**WAVE12 Kingdom RAFT LoRA shipped** (2026-04-23, ADR-050 `docs/adr/ADR-050-wave12-gpu-resident-activations.md`, plan `crates/zhenai-forge/notes/wave12-gpu-resident-battle-plan.md`, results `crates/zhenai-forge/notes/wave12-kingdom-raft-results.md`): 500-step Kingdom RAFT LoRA on Gemma-4 E2B at seq=384 (rank=16, alpha=32, 110 active targets). **Held-out eval Δ −14.32** vs base (base 21.0963 → with LoRA 6.7768 over 397 sequences). Held-out is 0.71 nats *better* than training avg (7.4877) — clean no-overfit signature. 85.5 min training + 41 min eval, 6 checkpoints saved at `raft/kingdom-w12/`. Wall-time gate (5.5s/step) was retired as wishful — Phase 3 profiling falsified the implicit "matmul compute dominates" hypothesis (pure sgemm = 0.2% of step) and showed the remaining ~84% is non-matmul kernel round-trip overhead, primarily locked behind backward CPU cache consumption. Phase 5's `ForwardScratch` + `matmul_xwt_gpu_in_out` + new HIP kernels (`f32_to_bf16`, `add_f32`) made the forward chain GPU-resident but layer-cache downloads for backward consumption negated the savings 1:1. Forward-resident infrastructure is the WAVE13 launchpad for `BackwardScratch` (expected 3-5 s/step savings). New `eval-gemma4` CLI replaces stub. Training reproduction recipe in results doc; profiling toggle `WAVE12_PROFILE=1`. Total session: 16 commits across 9 phases, ~12 wall-hours.

### Doom

Doom lives in `unheaded-doom` since 2026-11-04 (DP-305): runner, demos, docs, runbooks, units, `doom-ctl`, the doomgeneric port. This repo keeps `doom/doom.mbc`, `doom/doom.rv2mbc` and its sha256 as the UPC regression fixture (`scripts/upc-regression.sh`, `crates/monad-mbc`). Lessons: `docs/upc/DOOM-LESSONS.md`. UPC specs: `docs/upc/`. Doom code is out of the retrieval index (DP-314).

- Kingdom startup/shutdown services, host metrics storage
- S-ZHEN: Zhen AI Champion (RAG pipeline, Flask web UI, Zhen-Claude bridge API, 1.52M vector corpus)
- S-PQC: SLH-DSA (FIPS 205) implemented via cloudflare/circl v1.6.3, 60 PQC tests passing
- UPC Dream Ladder: All Level 4 OS primitives + Level 5 boot + Level 6 arch/mbc (37 files)
- The Well: PostgreSQL 16 on west (3 databases: unheaded_app/ops/config; least-privilege login roles + a NOLOGIN owner per DB; TLS 1.3 only; migrations via cmd/well-migrate; nightly backups on the other disk + east while the Well runs; `host-probe:west:db-backup-recent` says whether they are current). Where everything lives: `wiki/The-Well.md`, `wiki/Well-Backups.md`
- SBOM: generated inventory in `sbom/` (`scripts/generate-sbom.sh`), verdict in `sbom/SBOM.md` (today REVIEW, with licenses still to read); SPDX checks integrated
- CI/CD: GitHub Actions hardened (Jenkins removed 2026-11-15: no JVM, no Java), SPDX checks; run `make install-hooks` to install the local pre-commit hook (gofmt + go vet on staged changes)
- S-WEST: Bootstrap complete (kernel 6.17.0-19, 0 failed services)
- All 4 P1 bugs fixed (#20 Nix TLS, #36 log forwarding, #29 Kanban logging, E2E smoke)

**Age 2 Remaining Epics:**
- README polish
- Public accessibility (optional auth): M-035, M-055
- Performance benchmarking (sub-50 ms target): M-089

Shipped and dropped from this list 2026-10-27: WireGuard IPv6 overlay, Foundation-06, Sophia-03, Wotan-03. Superseded: RAFT/Mistral-7B QLoRA and the custom Zhen Engine (Gemma-4 forge, ADR-049; model selector, ADR-060).

**S35 Strategic Decisions (Feb 24, 2026):**
- **License**: GPL-3.0. Protocol specs dual-licensed GPL-3.0/Apache 2.0 for ecosystem adoption.
- **Doom**: moved to `unheaded-doom` 2026-11-04 (DP-305); lowest-priority track.
- **Kubernetes**: a lab component in `unheaded-k8s` (DP-17); not a product target. `pkg/iac` still renders manifests for users.
- **Forge**: `zhenai-forge` and all training work moved to `unheaded-forge` 2026-11-04 (round 4): unworkable on west, back burner until a machine with enough GPU. The WAVE and Learning Gate paragraphs in this file are history; serving is llama-server.
- **WAF**: `pkg/waf` and the Rust `cmd/waf` were deleted 2026-11-04 (DP-401.1) and are archived with their history in `unheaded-waf` since 2026-11-10; never ran. A future WAF is ADR-121 (parked, lowest priority). The Go `cmd/shield` stays and is not a WAF.
- **Role services**: architect, captain, micromanager and the monad and sophia HTTP services were removed 2026-11 (ADR-147 decision 7) and are archived with their history in `unheaded-role-services`. The Monad wire format, the Sophia dictionaries and the eBPF maps are not touched.
- **zhend subsystems**: the QUIC server, the Monad bridge, the topology observer and the strata snapshot history of `crates/zhend` were never spawned; they were removed 2026-11-21 (decision pack 2026-11-18, row 36) and are archived with their history in `unheaded-zhend-subsystems`. Bringing one back is ADR-152 (parked). zhend keeps single-node gRPC and gossip.
- **SBOM**: Run ScanCode + FOSSology + ORT against codebase. Must complete before going public.
- **Backends**: All observability + IaC adapters DEFERRED not killed. Anti-lock-in is core principle. Ship Prometheus + zerolog first.
- **Inverse Mask**: Deep exploration session required (BlackMage + Developer + Architect + Scientist).
- **VC**: Explore Austin venture capital while repo is private. Protocol IS the moat.
- **LOC Audit (S78, March 17, 2026)**: 415K production, 753K with tests, 1,137K total. Breakdown: Go 267K prod + 337K test = 604K, Rust 53K (30K eBPF + 23K other), Python 15K, JS 21K, Shell 27K, Nix 11K, HTML/CSS 20K, Config 40K, Docs 345K, Proto+SQL 1K. 34 active services (zero stubs). 23 eBPF programs.
- **Timeline Audit**: Fix milestone statuses — no "completed" at 55% progress. Honesty > hype.

---

## 🧠 Working with Claude Agents

### When to Spawn Agents

**USE AGENTS FOR:**
- Independent services (timeguru, etc)
- Parallel implementation (services + daemon)
- Large refactors
- Documentation updates
- Test coverage improvements

**DON'T USE AGENTS FOR:**
- Quick fixes (< 10 lines)
- Single file edits
- Simple bug fixes

### Agent Instructions Template

```
Build the [SERVICE] service for Unheaded.

Context:
- Read CLAUDE.md for standards
- Read docs/ARCHITECTURE.md for architecture
- Read references/timeline.md for current status

Requirements:
- Go 1.21+
- REST API with /health, /ready, /metrics
- Wotan integration
- Triple format (MD/JSON/YAML)
- Unit tests (80%+ coverage)
- NixOS container definition with hardening

Deliverables:
1. services/[SERVICE]/main.go
2. services/[SERVICE]/*_test.go
3. nix/containers/[SERVICE].nix
4. docs/services/[SERVICE].md
```

### Agent Coordination

**For parallel agents:**
1. Spawn all at once (not sequential)
2. Agents work independently
3. Review all output together
4. Integration test after merge

**Communication:**
- All agents use Wotan (no direct service-to-service)
- Shared types in `pkg/`
- Conflicts resolved by final integration test

---

## 🔗 Key References

**Essential reading:**
- [ARCHITECTURE.md](docs/ARCHITECTURE.md) - Complete architecture
- [THE_META_MOMENT.md](docs/THE_META_MOMENT.md) - Self-hosting philosophy
- [SYSTEM_DIAGRAM.md](docs/architecture/SYSTEM_DIAGRAM.md) - Visual overview
- [timeline.md](references/timeline.md) - Living roadmap

**External:**
- [Wotan](https://github.com/unheaded/wotan) - Message bus (Phase 1)
- [Aya](https://aya-rs.dev/) - eBPF framework for Rust
- [NixOS Manual](https://nixos.org/manual/) - Container definitions

---

## 💡 Design Philosophy

### 1. Self-Hosting Validation

Self-hosting is proof, not marketing. If Unheaded can't reliably host its own development, it's not ready for users.

### 2. Security is Not Optional

Every decision evaluated through security lens:
- Does this access user data? → NO
- Does this weaken isolation? → NO
- Does this skip hardening? → NO

### 3. Observable by Default

If you can't see it, you can't trust it. eBPF traces everything from packet zero.

### 4. Ship Fast, Validate Thoroughly

Move quickly, but every commit must pass:
- Unit tests
- Integration tests
- Security audit (automated)
- Manual review

### 5. Radical Transparency

Timeline is public. Progress is public. Kanban board is public (optional auth).

We're building in the open because we have nothing to hide.

---

## 🎓 Learning Resources

**Go:**
- Effective Go: https://go.dev/doc/effective_go
- Go Concurrency Patterns: https://go.dev/blog/pipelines

**Rust + eBPF:**
- Aya Book: https://aya-rs.dev/book/
- eBPF Guide: https://ebpf.io/what-is-ebpf/

**NixOS:**
- NixOS Manual: https://nixos.org/manual/
- Nix Pills: https://nixos.org/guides/nix-pills/

**Observability:**
- Prometheus Best Practices: https://prometheus.io/docs/practices/
- Kibana Guide: https://www.elastic.co/guide/en/kibana/index.html
- Nagios Documentation: https://library.nagios.com/docs
- Structured Logging: https://flume.apache.org/releases/content/1.11.0/FlumeDeveloperGuide.html
- Structured Logging: https://www.fluentd.org/architecture
- Structured Logging: https://www.elastic.co/docs/get-started
---

## 🚨 Common Pitfalls

### 1. Breaking Architectural Isolation

**WRONG:**
```go
// demo-app reading from Wotan topics
wotan.Subscribe("network.traces")  // NO! User can see infrastructure
```

**RIGHT:**
```go
// demo-app is isolated, only talks to gateway
http.Get("http://gateway/api/mydata")
```

### 2. Hardcoding Configuration

**WRONG:**
```go
const wotanAddr = "10.10.10.10:9090"
```

**RIGHT:**
```go
wotanAddr := os.Getenv("WOTAN_ADDR")
if wotanAddr == "" {
    wotanAddr = config.Get("wotan.address")
}
```

### 3. Skipping Error Handling

**WRONG:**
```go
data, _ := ioutil.ReadFile("timeline.md")
```

**RIGHT:**
```go
data, err := ioutil.ReadFile("timeline.md")
if err != nil {
    return fmt.Errorf("read timeline: %w", err)
}
```

### 4. Ignoring Context Cancellation

**WRONG:**
```go
for {
    processMessage()
}
```

**RIGHT:**
```go
for {
    select {
    case <-ctx.Done():
        return ctx.Err()
    default:
        processMessage()
    }
}
```

---

## 📞 Questions?

**For Stevie:**
- Email: stevie@bellis.tech

**For Agents:**
- Read this doc first
- Check existing code for patterns
- Ask in context of specific implementation

---

## 📜 Kingdom Doctrines

### Cross-Service Health Monitoring

**Location:** `docs/architecture/SERVICE_BREAKOUT_STRATEGY.md`

Every microservice MUST health check all services it depends on. Reports go to Wotan topic `system.health.reports`; consensus severity changes to `system.health.consensus` (ADR-029). Severity by **percentage-based consensus**:

| % Reporting | Severity | UI Color | Hex | Actions |
|-------------|----------|----------|-----|---------|
| 0% - 12.49% | **OK** | Green | `#008000` | Healthy |
| 12.50% - 37.49% | **WARN** | Yellow-Brown | `#fdda61` | Log, email |
| 37.50% - 62.49% | **ERROR** | Bright Yellow | `#ffff00` | Log, 2nd email |
| 62.50% - 87.49% | **CRITICAL** | Neon Orange | `#ff5c00` | Auto-remediate from 66.67% (two-thirds, ADR-029) |
| 87.50% - 100% | **PANIC** | Bright Red | `#ff0000` | All hands, PagerDuty |

**Formula:** `failing_reporters / reporters × 100`, where each reporter's latest report from the last three sweeps is one vote (one reporter's repeated checks are one vote).

**Implementation:** Akira (`cmd/akira`, `pkg/health/consensus.go`, compose service `akira`, port 19100) checks every service, publishes its reports, tallies all reporters' votes (each service's own report is a vote; it expires after 90 s) and publishes band changes; on CRITICAL or PANIC it publishes one advisory `system.health.remediate` message (`akira_remediate_suggested_total`). Remediation (`systemctl restart`, at most 3 per outage, then escalate) is off unless Akira runs with `--remediate`; the compose stack runs it for detection only.

Scales automatically from 8 to 800+ services.

### Post-Alpha Service Breakout

After stable alpha, monorepo splits into individual service repos. Each service becomes a Go module imported by `github.com/unheaded/unheaded`.

**Status:** not started (2026-10-16): still one Go module. The Feb plan targeted Mar 15; extraction order is now framed by ADR-047.

See `docs/architecture/SERVICE_BREAKOUT_STRATEGY.md` for full plan.

---

**Last Updated:** February 24, 2026
**Version:** Alpha (~99% Complete) | S36 Four Pillars Complete
**Status:** All 10 services operational, all tests passing. S36 Four Pillars complete: Port Authority (Doom Range), gRPC-First Transport (pkg/transport/), Log Aggregation (pkg/logagg/), Service Discovery (pkg/discovery/).

## Recent Sprints (S51-S60: Security, Legal, Dashboard Polish, Docs)

### Wave 1 Complete: Security Framework (S51)
- **pkg/auth/**: Full authentication framework
  - Authenticator interface (pluggable auth backends)
  - NoopAuthenticator (development/testing)
  - APIKeyAuthenticator (production)
  - JWTAuthenticator (federated identity)
  - RBACAuthorizer (role-based access control)
  - AuditLogger (security event tracking)
- **Code**: 3,093 LOC across auth packages
- **Tests**: 64 test cases (100% coverage of auth layer)
- **Integration**: All 10 services now use auth.Middleware(authenticator) on startup
- **Hardening**: MaxHeaderBytes 1<<20 on protocol-api, doom-bridge, trace-collector-go. Rate limiter with TrustedProxies guard on X-Forwarded-For
- **Result**: Production-ready auth framework, zero security debt, ready for commercial licensing

### Wave 2 Complete: Legal & Compliance (S52)
- **SPDX Headers**: All Go files tagged with SPDX-License-Identifier: GPL-3.0-or-later
  - GPL-3.0 License
  - 100% coverage, automated CI checks
- **docs/legal/**:
  - LICENSE-MIT.md: GPL-3.0 License documentation
  - IP-INVENTORY.md: Complete IP ownership matrix (original code, forks, integrations)
  - IANA-REGISTRATION.md: Plan for registering UNHEADED_METRIC_V1 (Type 0x2A)
- **CONTRIBUTOR-GUIDE.md**:
  - CLA policy (copyright assignment for commercial licensing)
  - Branch strategy: develop → staging → main (ADR-089; see §Branches)
  - Testing requirements (80%+ coverage, no skipped tests)
  - Commit message format (Conventional Commits)
- **THIRD_PARTY.md**: Complete dependency inventory
  - GPL boundary documentation (zero GPL dependencies in core)
  - SBOM generation (ScanCode + FOSSology)
  - License audit trail (all transitive dependencies verified)
- **Result**: Ready for public release, legal audit passing, IANA registration path clear

### Wave 3 Complete: Dashboard Polish (S59)
- **dashboard/css/design-system.css**: 76 CSS tokens
  - Color palette (frosted glass theme)
  - Typography (JetBrains Mono for code, system fonts for UI)
  - Spacing, shadows, borders (consistent Kingdom branding)
- **dashboard/js/demo-data.js**: 9 data generators
  - Packet flow graph (mock traces, latency buckets)
  - Metrics (CPU, memory, network, disk)
  - Service health (percentage-based consensus)
  - Timeline events
  - Auto demo-mode detection (no services running → enable mock)
- **Kanban improvements**:
  - Review column with action buttons (Approve, Reject, Request Changes)
  - Task detail modal with view/edit/delete
  - Phase progress visualization
  - Drag-and-drop between columns
- **Result**: Professional UI, ready for conference demo, self-hosting proof visible

### IPv6 Metric Research Complete (D10)
- **Location**: docs/research/IPV6_METRIC_CAPACITY.md
- **Scientist lab notebook** exploring Monad register design space
- **Key findings**:
  - Proposed UNHEADED_METRIC_V1 (Type 0x2A): 52 bytes in HbH extension header
  - Practical sweet spot: 103 bytes total (HbH + Flow Label + flags)
  - Flow Label fast-path: [SVC:4][STATUS:4][LATENCY_BUCKET:8][FLAGS:4]
  - RFC 8200 (IPv6), RFC 6437 (Flow Label), RFC 3168 (ECN) compliant
  - Inverse Mask formula: reclaimed = 2 × (128 - host_bits)
  - Kingdom Mode feasibility: /8, /12, /16 modes for different scale
- **Result**: Protocol is RFC-compliant, IANA registration path clear, deployment ready

---

## Port Registry (The Doom Range: 16666-26666)

**Single Source of Truth**: `pkg/ports/ports.go`

All Unheaded services use high ports to avoid conflicts with standard dev tools (SSH, HTTP, DNS, etc).

| Component | Port | Protocol | Layer |
|-----------|------|----------|-------|
| doom-bridge | 16666 | HTTP | DOOM Pipeline |
| doom-go-injector | 16667 | HTTP | DOOM Pipeline |
| trace-collector | 16670/16671 | gRPC/HTTP | eBPF Bridge |
| unheaded-daemon | 17000/17001 | HTTP/gRPC | Control Plane |
| protocol-api | 17100/17101 | HTTP/gRPC | Protocol Handlers |
| wotan | 18000/18001 | HTTP/gRPC | Message Bus |
| timeguru | 19000 | HTTP | Timeline Service |
| retired | 19001-19005, 19080, 19081 | | removed 2026-11 (ADR-147 decision 7), archived in unheaded-role-services; not reused |
| cuirass | 19006 | HTTP | Control Plane Service |
| unheaded-auth | 19020 | HTTP(S) | Built-in OIDC issuer (ADR-103): login, JWKS, discovery; uid 16735 |
| sword | 19011 | HTTP | Deploy service through Cuirass (was Canary's port; Canary folded into Sword), uid 16746 |
| chaos-controller | 19012 | HTTP | Yaldabaoth chaos engine (ADR-107), host unit as `unheaded-chaos` uid 16763, west and east; reachable only from loopback and the peer host (`unheaded-chaos-guard.service`, `deploy/nftables/chaos-guard-*.nft`); on west `/metrics` alone also on 19021 of the overlay address (`CHAOS_METRICS_ADDR`), for the scrape |
| apt repo | 18888 | HTTP | Apt repo (reprepro, nginx), signed once FND-026's move is done: `deploy/nginx/unheaded-apt.conf` listens on 127.0.0.1, 192.168.13.2 and the LAN address (Stevie 2026-11-03); on west the move to it is FND-026 |
| heimdall-daemon /metrics | 19101 | HTTP | Drift detection metrics (loopback default, `-metrics-addr`) |
| kev-poller | 19120 | HTTP | CISA KEV feed poller (ADR-055) |
| alert-mailer | 19130 | HTTP | Alertmanager webhook to mail |
| alert-mailer heartbeat | 19131 | HTTP | `/heartbeat/{host}` dead-man switch only (loopback until `HEARTBEAT_LISTEN`) |
| warden | 19132 | HTTP | `/health` and `/ready` of the host's watcher of expected signals (ADR-116), loopback only; uid 16766 |
| alert-mailer beats | 19133 | HTTPS | `POST /v1/beat/{host}` only: the wardens' beats (ADR-116), TLS strict and the sender's service token; off until `BEAT_HOSTS` |
| dashboard-backend | 20000 | HTTP/WS | Observability |
| kanban-app | 20001 | HTTP/WS | User Interface |
| haproxy-edge | 21080/21443/21404 | HTTP/HTTPS/Stats | Edge LB: TLS term, rate limiting |
| haproxy-internal | 21081/21405 | HTTP/Stats | Internal LB: service routing |
| nginx-wotan | 18080 | HTTP | Sidecar LB for wotan |
| nginx-dashboard | 20080 | HTTP | Sidecar LB for dashboard |
| nginx-kanban | 20081 | HTTP | Sidecar LB for kanban |
| nginx-gateway | 21090 | HTTP | Sidecar LB for gateway |
| gateway | 21000/21443 | HTTP/HTTPS | TLS Termination |
| zhen-inference | 20100 | HTTP | Zhen inference (llama.cpp/Mistral-7B) |
| zhen-web-ui | 20103 | HTTP | Zhen web UI (Flask RAG) |
| vor | 20110 | HTTP | Zhen retrieval corpus (`cs serve 20110`, DP-712), uid 16738 |
| zhen-agentd | 20111 | HTTP | Zhen agent daemon (DP-712; 20105 is sophia-eye) |
| AI Services | 20101-20106 | HTTP | Reserved AI services |
| User Apps | 26000-26666 | HTTP/HTTPS | Reserved |
| upc-tty-bridge | 26100 | HTTP/WS | ASCEND-LINUX Mode A (browser xterm for UPC console) |
| upc-cartridgectl | 26610 | HTTP | MBC cartridge metrics, /health, /ready (ADR-108, loopback) |

---

## Authentication Framework

**Location**: `pkg/auth/`

ADR-103 (S-IRON-GATE, 2026-10-27). Services authenticate each other with **EdDSA service tokens**: each binary
has its own Ed25519 key (`unheaded-keygen`, `/etc/unheaded/keys/<identity>.key`, compose secret
`svc_key_<identity>`), mints 5-minute tokens per target (`auth.LoadServiceTokenMinter(...).AuthorizationHeader(aud)`),
and a service accepts a token only if the caller's `.pub` is in `trust.d` (the file name binds `sub`) and the caller
is in `AUTH_ALLOW_CALLERS` (else 403). Humans: `uhk_` API keys (hashed; memory, file or Well store,
`unheaded-cli apikey`) and OIDC user tokens verified by JWKS (`AUTH_OIDC_ISSUER_URL`, capped at
`AUTH_OIDC_MAX_LIFETIME`, default 1h); the built-in issuer is `cmd/unheaded-auth` (port 19020). HS256 is test-only. Transport (S-IRON-GATE Phase 8): with `UNHEADED_TLS_ENABLED=true` every listener and link is TLS 1.3 with a post-quantum key exchange and the deployment CA (`scripts/gen-dev-certs.sh` for dev): links between the Kingdom's own binaries are Strict (ML-KEM-1024: `SecP384r1MLKEM1024` or `MLKEM1024`), HTTP listeners are Browser (those and `X25519MLKEM768`, since browsers and tools reach them; `UNHEADED_TLS_PROFILE=strict` tightens one), and no profile admits a classical-only client (ADR-159, `wiki/Crypto-Policy.md`), no plaintext fallback, and tokens are never sent over plaintext except to loopback.

**Usage Pattern** (every service in S-IRON-GATE Phase 6):
```go
cfg := auth.LoadServiceAuthConfig("<identity>")           // AUTH_ENABLED, AUTH_TRUST_DIR, AUTH_KEY_FILE, AUTH_ALLOW_CALLERS, ...
h, err := auth.NewServiceHandler(mux, cfg, auth.ServiceRoutes{ // or auth.NewServiceChain(cfg, routes) for a middleware
	OpenReads: []string{"/api/v1/info"},                    // GET/HEAD without a token; OpenPaths for every method
	RBAC:      nil,                                         // nil: DefaultServicePolicies(cfg.ServiceName)
})
if err != nil { log.Fatal(err) }                            // a bad auth config refuses to start
```
RBAC sits behind authentication: a write needs admin, operator or service (a service token carries service);
an observer key can read but not write. `/health`, `/ready`, `/metrics` stay open. With `AUTH_ANONYMOUS_FROM` (CIDRs) set, a service's `SourceGated` routes, `/metrics` among them, are open only to those networks (ADR-147 decision 16). Identities are the key names,
not compose service names (Cuirass is `unheaded-daemon`). Compliance evidence: `scripts/compliance/check-service-auth.sh`
(remaining without auth 2026-11-17: none; all 9 pass). Wotan clients call `wotanClient.InitServiceIdentity("<id>")` once in `main()`; Wotan verifies the token, `topics.auto_approve` lists verified identities, not display names, and `topics.permissions` (FND-043) bounds what each may read and publish, `unlisted: deny`; a new binary gets an entry there or its calls are refused (`services/wotan/internal/api/repo_config_test.go` checks the file). Browsers: dashboard-backend and kanban-app are BFFs (`pkg/bff`): they log the user in at the issuer (`AUTH_ISSUER_URL`, https with the deployment CA; `AUTH_BFF_DEV_PLAINTEXT` only for a stack without TLS), keep the token server-side and give the browser an HttpOnly, Secure, SameSite=Strict session cookie; the dashboard needs a login for every read. A session ends with that token (15 minutes) unless the front runs with `AUTH_SESSION_STORE=well` (ADR-114 N5): every `pkg/bff` front can (dashboard-backend, kanban-app, wiki-server, Tyrin, and the Zhen web UI's front, `cmd/zhen-ui-front`, once its env file names an issuer), nothing shipped sets it, and whether it is on is a host's setting (`/etc/unheaded/*.env`). Then it is a row in the Well (migrations 055/056; 076 for Tyrin and the Zhen front) under the cookie's SHA-256, ends when idle for `AUTH_SESSION_IDLE` (30m) or at `AUTH_SESSION_MAX_AGE` (12h), is revoked with `unheaded session revoke`, and is refused while the Well is down (`wiki/Service-Auth.md`). A service token that names a person (`act`) is taken at zhen-agentd as that person's only from a front in `ZHEN_UI_FRONTS` (in `ZHEN_REVERT_FRONTS` for the API revert) and is refused from any other caller.

**Best Practice**: Swap authenticators via environment variable or config file. Don't hardcode auth backend selection.

---

**Last Updated**: March 19, 2026 (Age 3 Launch Sprint — RFC blockers fixed, 2 new Internet-Drafts, ADR-69420 Kingdom BGP/OS)
**Version**: Alpha (✅ COMPLETE) → Age 2 (✅ COMPLETE) → Age 3 IN PROGRESS — Wire Format FROZEN, Dual Bare Metal Online, Zhen AI Online, Public Launch Ready
**Status**: WEST + EAST bare metal online. Zhen AI operational (1.52M vectors, Mistral-7B inference). UPC Level 6 built. The Well (PostgreSQL multi-DB). SBOM audited. All P1 bugs fixed. 96 commits March 15-19. RFC blockers cleared across Foundation-06, Sophia-03, Wotan-03. Sleipnir (BGP) + Yggdrasil (Hardened OS) vision documented in ADR-69420.
**LOC**: ~385K production, ~941K total. 34 services, 23 eBPF programs.

---

## ASCEND-LINUX (Linux on UPC) — Phase 0 ✓ … Phase 1.6 (`init: starting sh`) ✓ Phase 1.7 Gate A (console stdio) ✓ Gate B (exec → `$`) ✓ Gate C (interactive sh) ✓ Gate D (FS reader: `ls`/`cat`/argv) ✓ (2026-05-08 → 2026-07-02)

**S-STAGE-2B (2026-11-04, `sprint/s-stage-2b`).** Rungs on: UPC_RUNG0 UPC_RUNG2 UPC_RUNG_SBRK UPC_RUNG_KILL UPC_RUNG_MKDIR UPC_RUNG_UNLINK UPC_RUNG_LINK UPC_RUNG_SLEEP UPC_RUNG_FD UPC_RUNG_CHDIR UPC_RUNG_PIPE . Ascend 889941 verified, Doom 758,199. Plan `docs/battle-plans/S-STAGE-2B-battle-plan.md`, ledger `references/s-stage-2b-log.md`. D6: on since S-STAGE-2C (next paragraph). `SYS_yield` is 23 (ADR-078 §5). Kernel builds answer -ENOSYS; the FUZIX fakes sit behind `fuzix-permissive`. The RV text base travels in BootParams `reserved[1]`. sbrk serves a 192 KiB window, VA 0x10000-0x40000, not in init. kill goes through the reply channel. mkdir, unlink and link run in the owned kernel; BPF reads the result.

**S-STAGE-2C (2026-11-15, `sprint/s-stage-2c`; rungs 5 and 6 switched on 2026-11-21, `sprint/upc-rung56`).** Hardening, then EVOLUTION-1 Stage 2 rungs 3 and 4, then 5 and 6. On: `UPC_D6_MISS_FAULT` (ADR-109 D6: a U-mode page-walk miss goes nowhere), `UPC_FORK_MARK`, `UPC_RUNG3` (console write in the owned kernel), `UPC_RUNG4` (console read in the owned kernel: a cooked line, no echo), `UPC_RUNG56` (open, fstat, dup, close and file read/write in the owned kernel, whose fd table is the only one: a fd is the lowest free number, not 16 and up; the kernel gives the first image fds 0-2 on the console; BPF's `fs_walk`, `FD_TABLE` and `FD_INODE_MAP` are out of the ascend object; ruled 2026-11-18, decision pack row 25, switched on 2026-11-21). Two things go with `UPC_RUNG56` and are dead without it: the Phase 1.4 PC tracer prints and counts U-mode PCs only, so the twelve goldens (`~/tmp/golden`, not recaptured) hold the user-mode trace and a change on the kernel side of a trap no longer shows in them; and the kernel's `copyinstr` reads a path string from slot 0's first page past BootParams (`upc_slot0_str_ok`), so init's own `open("console")` is answered, while `copyin` and `copyout` still refuse that page. Rollback: the const in `main.rs` and `#define UPC_RUNG56` in `upc_slots.h`, both off. Rung 7 is not started. Ascend 537,466 verified since 2026-11-22 (the branch diagnostics out of the ascend object, M-186.12d; 549,509 before; 532,152 at the flip, 553,534 with the atomics translation, 549,509 with the fork reservation; 883,522 before the flip; 889,941 before the sprint), Doom 758,199. MRET and SRET at priv 3 are NOPs. open and exec refuse a path outside the caller's slice. Block syscalls 200/201 refuse a U-mode caller. `upc-bootctl` refuses, before the object opens: a user image holding an atomic, PUSH, POP, INT, IRET, MRET or SRET (`UPC_ALLOW_USER_PRIVRET=1` admits the two returns for one probe); a kernel or bootstub holding any of the first eight; a missing or malformed user `.data` sidecar; a sidecar record outside its image's window. exec'd images start with `.bss` zeroed (the sidecar carries it). ush has `cd`. exec is still a BPF lookup of loader-resident programs. Since 2026-11-21 XCHG, CAS, LR_W and SC_W go through `translate_address` in the ascend object (`UPC_ATOMIC_TRANSLATE`, ADR-135 D17 part 2, +21,382; the load-time scan stays the first control). Also since 2026-11-21 fork's slot scan skips a row another parent has marked and a slot that exits or is killed clears its own marks (`UPC_FORK_RESERVE`, ADR-135 D18's second half). Neither path runs without a timer switch, which the ascend object still refuses at build time (I9), and the reservation is not enough for one by itself: the scheduler would run a reserved row that was never built (shown on a mutant, ledger 2026-11-21). Plan `docs/battle-plans/S-STAGE-2C-battle-plan.md`, ledger `references/s-stage-2c-log.md`, record `docs/battle-plans/progress/S-STAGE-2C-progress.md`; ADR-135 D16-D21 (Accepted 2026-11-18 for what is built and on; D17's atomics translation landed 2026-11-21; D21's `UPC_RUNG56` flip was ruled on 2026-11-18 and switched on 2026-11-21), ADR-145 and ADR-146 (parked).

**S-ASCEND-2 update (2026-10-28, `sprint/ascend-2`, local).** Boot path changed: `sudo scripts/upc-netns.sh up`, then `sudo ip netns exec upc0 env UPC_DEMO_MODE=1 upc-bootctl boot …` (netns `upc0` holds both veth ends, no link to the host; bootctl sends its own AF_PACKET triggers; `--create-netns` is the old root-namespace path). A live boot needs `UPC_DEMO_MODE=1` (pass it inside sudo); every `.rv2mbc` must match its `.rv2mbc.sha256` sidecar (the Makefiles write them), BootParams v3 carries the kernel's; the loader refuses a wrong-surface object (`SurfaceObjectMismatch`) or slice geometry (`SliceOverlap`); ROM_MAP/RV2MBC_MAP are frozen after load; `INSTANCE_OWNER` binds ticks to a per-boot 12-bit nonce (a tripwire). Non-root boots proven with CAP_BPF, CAP_PERFMON, CAP_NET_ADMIN, CAP_NET_RAW (`unheaded-upc-bootctl@.service`, uid 16791, not installed: E6). Scheduler fix: with nothing runnable it used to resume a reaped zombie, so init's exit never halted; that was gate_nway's "failure" (KF1) and the "looped fork" bug. Harness gates added: gate_nway, forkloop, devprobe. GETPID_INJECT stays false (E1: with it on, a forked child's getpid is -1, the kernel has no process for BPF-forked children). **Since 2026-10-28 (EVOLUTION-1 Stage 2 rungs 0-1, ADR-109) `GETPID_INJECT` and `UPC_RUNG0` are on: the kernel keeps a row per BPF slot and answers getpid for every process; D6 (U-mode page-walk miss closed) stays off pending Stevie.** Budgets: ascend 923,826, Doom 758,199. Log: `references/s-ascend-2-log.md`.

**S5 update (2026-10-23, `sprint/upc-wire-compute`).** EVOLUTION-1 S1.2 closed: the RV32I→MBC translator used a4/a5 as CSR scratch, so `csrr a2,satp` wrote satp into a5 before `csrw sscratch,a5` (the `0x7ff`); `csrr` no longer writes the CSR back and no live register is clobbered (`acf62722`). `userret` reads the trapframe from sscratch. The injected getpid round-trips through the owned kernel, but `GETPID_INJECT` stays `false`: the kernel returns xv6's `p->pid` (init = 1), BPF its slot (0), and which numbering wins is Stevie's call. Live keyboard: `upc-bootctl console --stdin` or through `upc-tty-bridge` (`/api/v1/kbd/drain`, loopback only). Budgets: ascend 926,542, Doom 761,580 (unchanged through the sprint); 12/12 goldens byte-identical.

**Phase 1.7 Gate D SHIPPED 2026-07-02 (commits `f621c662`→`e47bf2c5`, ADR-078).** The UPC reads its own disk: `ls` lists the real root dir (`. .. init sh ls cat echo wc README` with types+inums+sizes), `cat README` streams the 283-byte fixture (proof token `0xGA7ED-D15C-READER`), `echo hello` prints `hello` — all via in-BPF inode walks over `fs.img` (`monad_common::fs_walk`, off-target tested) + per-fd `{inum, offset}` state (`FD_INODE_MAP`). Phase 5 root cause: xv6 `uint64` = `unsigned long` = **4 bytes under ilp32e**, so `struct stat` is 16 B with size at offset 12 — fstat's RV64 24-byte write smashed the caller's `buf[0..3]` on every stat() (blank names + size 0 + missing dot, one bug). Phase 6: exec(7) grew a re-entrant argv-harvest phase (frame at VA 0x600000 — NOT below the stack top where init's stack-local `argv[]` lives; `a0=argc a1=0x600080`); write(16) honors n (1 byte/tick re-entrant, 0xD0C0-tagged cursor in a3 — xv6 echo/cat can't survive short writes); KBD ring 8→64. **Gate D.1 RESOLVED same day (`a769d5ee`):** the `wc README` runaway was the RET handler's MBC-vs-RV disambiguation floor (0x10000) — wc's ROM base is 0x12000, so wc's own return addresses misparsed as RV pointers. Floor now 0x20000 + loader guard; `wc README` → `5 49 283 README`. **Full SHELL+5CMDS corpus (init/sh/ls/cat/echo/wc) works.** Doom hypothesis: the old floor misparsed Doom MBC return PCs in [0x10000, 0x151BF] — plausibly part of Doom's PC-corruption blocker; verify under Marshal before claiming. Session log: `references/phase17-gateD-shipped-2026-07-02.md`.

**Phase 1.7 Gate C SHIPPED 2026-06-26 (commits `86feadc7`→`fbc32697`).** Interactive sh: a scripted command line is read, sh forks + exec's it, the child exits, sh reaps ITS OWN child, and a fresh `$` prompt returns (`--input $'echo\n'` → `init: starting sh·$$`, forks=2 waitpid=1 tty_r=5). Two root causes behind the post-`$` halt+reboot: (1) MRET added sh's USER rv2mbc base to a KERNEL return target → fix `rv2mbc_branch_base()` (per-process base only when priv==3); (2) the user link omits `-e main` so sh's ELF entry defaulted to `getcmd` not `main` → fix `crt0_mbc.S` `_start` forced to RV byte 0. Then 4 stages: read(5)-block, KBD-ring drain + `--input`, parent-filtered `wait()` (fixes grandchild-reap), register echo/ls/cat/wc. gate2 ISOLATION-PASS; gate_nway NWAY-FAIL is pre-existing. **Deferred to a follow-on FS-reader gate:** fstat(8) + inode-backed open/read (ls/cat output) + argv-on-stack. Session log: `references/phase17-gateC-shipped-2026-06-26.md`.

**Phase 1.6 milestone shipped 2026-05-14 (commit `724d5b06`).** xv6 init prints `init: starting sh\n` from user mode through the BPF `SYS_write` handler to the host TTY. Full pipeline: kernel boots → scheduler → forkret → kexec wires trapframe → userret (with `UPC_FLAT_TRAMPOLINE` patch that loads sp from p->trapframe's low PA rather than the unmapped 0x7FFFE000 high VA) → SRET → priv=3 → user main → open / dup × 2 / printf → vprintf body → write syscall stub → ecall → SYS_write byte emit to TTY MMIO 0xC001. Headline reference: `wiki/Linux-on-UPC.md` (full Phase 0→1.6 narrative). Session logs: `references/phase14-session-2026-05-14-marshal-shift.md` + `references/phase15-session-2026-05-14-userland-spike.md`.

**Remaining for a full L5 (shell prompt visible):** SYS_fork / SYS_exec / SYS_wait / SYS_open / SYS_close handlers. init.c's outer loop is `printf("init: starting sh\n"); fork(); ...; exec("sh", argv); wait(...);`. Each is one BPF handler.

**Build gotcha:** always `cargo build --release -p monad-cpu-ebpf --features ascend-linux`. Without the feature, MRET/SRET/LR.W/SC.W/FENCE silently NOP and the kernel fails to escape `start_mbc.c` with `BOOT FAIL: MRET fall-through`. Since S-ASCEND-2 (ADR-080 §6) `upc-bootctl` refuses that object before loading it, with `SurfaceObjectMismatch`.

**Boot recipe:**
```bash
cd ~/tmp/unheaded/ebpf && cargo build --release -p monad-cpu-ebpf --features ascend-linux
cd ../crates/xv6-mbc/upstream && make -f ../adapters/Makefile.mbc clean kernel && rm -f target/fs.img && make -f ../adapters/Makefile.mbc-userland ramdisk
sudo ~/tmp/unheaded/scripts/upc-netns.sh up   # netns upc0, both veth ends inside (S-ASCEND-2)
cd ../../../ebpf && sudo ip netns exec upc0 env UPC_DEMO_MODE=1 /home/govan/tmp/unheaded/cmd/upc-bootctl/target/release/upc-bootctl boot \
  --kernel /home/govan/tmp/unheaded/crates/xv6-mbc/upstream/target/xv6-mbc.mbc \
  --ramdisk /home/govan/tmp/unheaded/crates/xv6-mbc/upstream/target/fs.img \
  --userland /home/govan/tmp/unheaded/crates/xv6-mbc/upstream/target/init.mbc \
  --triggers 800000 --instance 222 --allow-untrusted-ebpf-obj-dir   # lab object from a build tree
```

**Phase 1.6 work in progress:** `SYS_write`'s byte-path. `mem_read_byte(r9)` reads NUL during init's first printf — suspect the translator's spill-shadow on x17 (a7 → r1 aliased onto gp at fixed RAM byte 0x64004). Diagnosis in `references/phase15-session-2026-05-14-userland-spike.md`.

---

**Historical (Phase 1.4 substrate, 2026-05-13):**

**Phase 1.2 IMPL** closed 2026-05-13 (`b9572c26`): Option A per-pid pgd substrate across BPF + host emulator + vendored xv6 (`uvmcreate(int pid)` returns `0x00F00000 + pid*0x1000`). ADR-074 ACCEPTED. See `references/phase12-impl-complete-2026-05-13.md`.

**Phase 1.3 IMPL** Sub-phases A-D closed 2026-05-13 (`9f3c0e3e`). PROC_TABLE 4→8, SYS_EXIT ZOMBIE refactor, LR.W/SC.W reservation-clear (real RISC-V atomicity bug caught + fixed), RV2MBC SHA-256 integrity gate via `UPC_RV2MBC_SHA` env var, userland Makefile scaffold. **AP-2 fix** (`73834054`) unblocked the headline win: xv6 advances past MRET into `main()` with M→S privilege transition; TTY emits `"xv6 booting...\nxv6 kernel is booting\n\n"`. ADR-075 ACCEPTED. 12 new falsification tests; verifier budget 8.52% of 900K (vs 12% hard gate). See `references/phase13-impl-complete-2026-05-13.md` + `references/security-upc-linux-spitball-2026-05-13.md` (Sentinel + BlackMage joint brief).

**Phase 1.4 kickoff + Phase 1.5 binary substrate** landed 2026-05-13:
- `crates/xv6-mbc/upstream/mkfs/mkfs` — native x86-64 host tool (`gcc -I. -o mkfs/mkfs mkfs/mkfs.c`).
- `crates/xv6-mbc/adapters/Makefile.mbc-userland` — pattern-rule build for the full xv6 userland. Builds init / sh / ls / cat / echo / wc (the Phase 1.5 SHELL+5CMDS gate) plus ln/mkdir/kill/rm/grep. `make ramdisk` → `target/fs.img` (2 MB xv6-format, all programs embedded).
- `upc-bootctl --ramdisk <path>` flag loads fs.img into RAM_MAP at byte `0x00800000`.
- `upc-bootctl --triggers <count>` flag (default 500; bump for Phase 1.4 work that needs the kernel to advance further).
- **PHYSTOP cap** (`-DPHYSTOP=0x00800000UL`) + **kfree/kalloc memset skip** (`-DUPC_SKIP_K{FREE,ALLOC}_MEMSET`) — saves millions of BPF insns on xv6's early init. See `references/phase14-xv6-init-loop-root-cause-2026-05-13.md`.

**What remains for Phase 1.4 runtime**: xv6 still loops somewhere in early init (PC=0x615 region after kinit advances). Next attended shift instruments `main()` with `mmio_puts` between each init call to isolate the loop site (likely candidates: `kmem.lock` spinlock LR.W/SC.W semantics, `kvminit` Sv32 walker, or `procinit` PROC_TABLE shape). After that, syscall stubs (`open/dup/mknod`) backed by a real FS reader against fs.img.

---

## ASCEND-LINUX (Linux on UPC) — Phase 0 ✓ Phase 1.1 SHIP ✓ (2026-05-08 → 2026-05-11) — historical

The Dream Ladder summit per `references/battle-plan-ascend-linux-2026-05-08.md`.

**Phase 0 (DONE):** ABI v1 + ISA v2 frozen per `docs/adr/ADR-067-mbc-isa-v2-and-upc-abi-v1.md`. 5 new MBC opcodes (FENCE 0x3F, MRET 0x47, SRET 0x48, LR.W 0x49, SC.W 0x4A) implemented in monad-mbc + monad-cpu-ebpf. MbcCpuState 128 → 136 bytes (priv_level + reservation_address). UPC Boot Protocol v2 spec (`docs/upc/UPC_BOOT_PROTOCOL_V2.md`) — two-stage boot, 256B BootParams, memory-mapped CSR region 0x000_F000+. BPF verifier still well under budget.

**Phase 1.1 SHIP gate ACHIEVED 2026-05-10 (commit `3ac1f684`):**
- xv6-riscv vendored at `crates/xv6-mbc/upstream/` (commit `5474d4bf`, MIT).
- Adapters in `crates/xv6-mbc/adapters/`: start_mbc.c, console-mmio.c, blk-ramdisk.c, syscall_shims.S, swtch_mbc.S (s2-s11 stripped), trampoline_mbc.S (s2-s11 stripped), kernelvec_mbc.S, libgcc_stubs.c, kernel-mbc.ld, Makefile.mbc.
- Translator extensions in `crates/monad-mbc/src/translator.rs`: CSR opcodes via memory-mapped LD/ST; MRET/SRET/WFI/SFENCE.VMA; opcode=0 NOP; x18-x31 register aliasing.
- `crates/monad-mbc/src/bin/rv32i_to_mbc.rs` now also emits a `.data` sibling (TLV format) carrying every ALLOC PROGBITS section that lacks SHF_EXECINSTR (.rodata, .srodata, .data, .sdata).
- **Live boot result on kernel 6.17.0-23 with `--features ascend-linux`:** `sudo cargo run -p upc-bootctl -- boot --kernel xv6-mbc.mbc --instance 222` advances the CPU 4000 instructions, transitions M-mode → S-mode (priv 0→1), and emits `xv6 booting...\n` (15 bytes, clean ASCII) to TTY_MAP. The bootctl producer POSTs captured bytes to upc-tty-bridge `/api/v1/tty/ingest` on port 26100.
- Boot tools shipped:
  - `cmd/upc-bootctl/` — `validate`, `boot` (live BPF + XDP attach + trigger packet + TTY drain + bridge POST), `console` skeleton.
  - `cmd/upc-tty-bridge/` — Go WebSocket bridge for Mode A demo (port 26100).
  - `dashboard/upc-console.html` — Browser xterm.js client.
- Architectural decisions landed:
  - `docs/adr/ADR-067` — MBC ISA v2 + UPC ABI v1.
  - `docs/adr/ADR-072` — BOOT_MAGIC byte-ordering convention (canonical hex 0x554E4844 'UNHD' MSB-first; wire bytes 'D','H','N','U' per LE; same pattern as ELF magic).

**Phase 2 scaffolding landed (`crates/upc-bootstub/`):** stage-1 stub crate authored 2026-05-11 for uClinux + full Linux. Verifies BootParams magic+version, zeroes BSS, sets MEPC + MSTATUS.MPP=S, MRET to kernel. C source compiled at Phase 2 day-1 via the rv32i_to_mbc pipeline (Makefile.bootstub TBD).

**Yggdrasil scaffolding landed (`nix/yggdrasil/`):** ADR-69420 §"Feature B" four-pillar discipline doc at `docs/OS-FORK-DISCIPLINE.md`; anchor.nix pinning Debian 12 bookworm; packer/template.pkr.hcl skeleton; 3 sample CIS hardening overlay patches. Phase 1 pipeline (task #65) lights up at Q4 2026.

**Demo surfaces (per battle plan):** A=browser xterm (xterm.js + tty-bridge wired), B=direct host pty (skeleton), C=SSH over IPv6 (Phase 4). Mode A unlocks at Phase 1.1 SHIP gate (NOW); Mode C at end of Phase 4.

**Next horizon (out-of-session scope):** Phase 1.2 page tables, 1.3 process model, 1.4 filesystem, 1.5 shell+5 commands. Weeks of work, not a single shift.

**Key shift logs:** `references/marshal-shift-2026-05-08-ascend-linux-kickoff.md`, `references/marshal-shift-2026-05-09-ascend-linux-supersprint.md`, `references/marshal-shift-2026-05-10-phase11-banner-shipped.md`.
