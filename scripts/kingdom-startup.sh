#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.
#
# Kingdom Startup — start everything Unheaded-related
# Usage: kingdom-startup.sh [--force] [--docker-only] [--native-only] [--east] [--dry-run]
#
# Exit 1 when something it was to start did not start.
#
# KINGDOM_ROOT: the checkout with docker-compose.yml, for a copy installed
# outside it (setup-host.sh writes it to /etc/unheaded/kingdom.env).

set -euo pipefail

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Logging functions
log_info() {
    echo -e "${BLUE}[INFO]${NC} $*"
}

log_success() {
    echo -e "${GREEN}[SUCCESS]${NC} $*"
}

log_warn() {
    echo -e "${YELLOW}[WARN]${NC} $*"
}

log_error() {
    echo -e "${RED}[ERROR]${NC} $*"
}

# Flags
FORCE=false
DOCKER_ONLY=false
NATIVE_ONLY=false
START_EAST=false
DRY_RUN=false

while [[ $# -gt 0 ]]; do
    case "$1" in
        --force) FORCE=true; shift ;;
        --docker-only) DOCKER_ONLY=true; shift ;;
        --native-only) NATIVE_ONLY=true; shift ;;
        --east) START_EAST=true; shift ;;
        --dry-run) DRY_RUN=true; shift ;;
        -h|--help)
            echo "Usage: kingdom-startup.sh [OPTIONS]"
            echo ""
            echo "Options:"
            echo "  --force          Skip confirmation prompt"
            echo "  --docker-only    Only start Docker containers (skip native services and LXD)"
            echo "  --native-only    Only start native Go services (skip Docker and LXD)"
            echo "  --east           Also start EAST server services"
            echo "  --dry-run        Show what would be done without doing it"
            echo "  -h, --help       Show this help"
            exit 0
            ;;
        *) log_error "Unknown option: $1"; exit 1 ;;
    esac
done

# prog_re <name>: a program of that name, for pgrep -f. Its name, not any command
# line that holds the word: an editor on wotan.yaml or akira --wotan is not wotan.
prog_re() { printf '^([^ ]*/)?%s( |$)' "$1"; }

# up <port>: does /health answer there? A service with TLS on refuses http; the
# question is whether it lives, so its certificate is not looked at.
up() { curl -sf "http://localhost:$1/health" >/dev/null 2>&1 || curl -sfk "https://localhost:$1/health" >/dev/null 2>&1; }

# What did not start; the end says so and exits 1.
PROBLEMS=0
problem() { log_warn "  $*"; PROBLEMS=$((PROBLEMS + 1)); }
# show: the lines of docker compose worth showing.
show() { { grep -iE "started|running|created|dry-run|error|fail|denied|cannot" || true; } | while read -r line; do log_info "  $line"; done; }

# Dry-run wrapper — runs command or prints it
run() {
    if [[ "$DRY_RUN" == "true" ]]; then
        echo "  [dry-run] $*"
    else
        "$@"
    fi
}

# Confirmation prompt (unless --force or --dry-run)
if [[ "$FORCE" != "true" && "$DRY_RUN" != "true" ]]; then
    echo -e "${BLUE}This will start all Unheaded services, containers, and infrastructure.${NC}"
    read -r -p "Continue? [y/N] " confirm
    if [[ "$confirm" != "y" && "$confirm" != "Y" ]]; then
        log_info "Aborted."
        exit 0
    fi
fi

echo ""
log_info "=== Kingdom Startup ==="
echo ""

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="${KINGDOM_ROOT:-$(cd "$SCRIPT_DIR/.." && pwd)}"
COMPOSE_FILE="$PROJECT_ROOT/docker-compose.yml"
# An explicit -f does not load the override; west's restart policy lives there
# (ADR-147 decision 1). Name it too when the host has one.
OVERRIDE_FILE="$PROJECT_ROOT/docker-compose.override.yml"
COMPOSE_ARGS=(-f "$COMPOSE_FILE")
if [[ -f "$OVERRIDE_FILE" ]]; then
    COMPOSE_ARGS=(--project-directory "$PROJECT_ROOT" -f "$COMPOSE_FILE" -f "$OVERRIDE_FILE")
fi
BIN_DIR="/opt/unheaded/bin"

# Known services in dependency order (wotan first)
NATIVE_SERVICES=(
    wotan
    unheaded-daemon
    trace-collector-go
    timeguru
    dashboard-backend
    kanban-app
    protocol-api
)

# Health check endpoints (service:port)
HEALTH_ENDPOINTS=(
    "wotan:18000"
    "unheaded-daemon:17000"
    "timeguru:19000"
    "dashboard-backend:20000"
    "kanban-app:20001"
    "protocol-api:17100"
)

# ── Phase 0a: Monitoring stack first (FND-024) ───────────────────────
# Nothing else starts it: a stack stopped by hand stays down across reboots
# (restart: unless-stopped), and without it the Kingdom SLO guard refuses
# every canary and chaos experiment (fail closed). It starts before
# everything else so Phase 0 can silence warm-up alerts in its Alertmanager;
# started after the main stack, the warm-up would page (alert mail sends).
MON_COMPOSE="$PROJECT_ROOT/monitoring/docker-compose.yml"
# From its own directory and with no -f: Compose then takes the files the host
# names in monitoring/.env (COMPOSE_FILE: the overlay of a host whose mailer is
# a unit, compose.mailer-host.yml) or, without that, the base and its override.
mon_up() { (cd "$(dirname "$MON_COMPOSE")" && env -u COMPOSE_FILE docker compose up -d); }
if [[ "$NATIVE_ONLY" != "true" && -f "$MON_COMPOSE" ]] && command -v docker &>/dev/null; then
    log_info "Phase 0a: Starting the monitoring stack..."
    run mon_up 2>&1 | show || problem "the monitoring stack did not start"
    if [[ "$DRY_RUN" != "true" ]]; then
        am_ready=false
        for _ in $(seq 1 30); do
            curl -fsS --max-time 2 http://127.0.0.1:9093/-/ready >/dev/null 2>&1 && { am_ready=true; break; }
            sleep 2
        done
        [[ "$am_ready" == "true" ]] && log_success "Phase 0a complete (Alertmanager ready)" ||
            log_warn "Phase 0a: Alertmanager not ready after 60 s; continuing"
    fi
    echo ""
fi

# ── Phase 0: Silence alert mail during warm-up (ADR-100) ─────────────
# Services that are still starting look down to the SLOs. Best effort.
run "$SCRIPT_DIR/monitoring/maintenance.sh" 15m "kingdom-startup warm-up" >/dev/null 2>&1 ||
    log_warn "Alertmanager not reachable; warm-up not silenced"
# ADR-147 decision 4: the warm-up is the planned tail; this replaces the
# shutdown's mark (2h, or its --planned length) with 15m.
run "$SCRIPT_DIR/monitoring/planned-stop.sh" all 15m >/dev/null 2>&1 ||
    log_warn "planned-stop mark not written: the warm-up will spend SLO budget"

# ── Phase 1: Start Docker containers ─────────────────────────────────
if [[ "$NATIVE_ONLY" != "true" ]]; then
    log_info "Phase 1: Starting Docker containers..."

    if [[ -f "$COMPOSE_FILE" ]]; then
        if command -v docker &> /dev/null; then
            log_info "  docker compose up -d..."
            if run docker compose "${COMPOSE_ARGS[@]}" up -d 2>&1 | show; then
                log_success "Phase 1 complete"
            else
                problem "docker compose up failed"
            fi
        else
            problem "docker is not installed"
        fi
    else
        problem "no $COMPOSE_FILE (KINGDOM_ROOT names the checkout)"
    fi
    echo ""
else
    log_info "Phase 1: Skipped (--native-only)"
    echo ""
fi

# ── Phase 1b: Wait for the SLO series the guard reads (FND-024) ──────
# Recording rules evaluate after the first scrapes; the guard is only
# useful once slo:error_ratio:5m exists. Up to 180 s, then warn and go on.
if [[ "$NATIVE_ONLY" != "true" && -f "$MON_COMPOSE" && "$DRY_RUN" != "true" ]] && command -v docker &>/dev/null; then
    log_info "Phase 1b: Waiting for slo:error_ratio:5m..."
    n=0
    for _ in $(seq 1 36); do
        n=$(curl -fsS --max-time 3 'http://127.0.0.1:9090/api/v1/query?query=slo:error_ratio:5m' 2>/dev/null |
            jq -r '.data.result | length' 2>/dev/null || echo 0)
        [[ "${n:-0}" =~ ^[0-9]+$ && "${n:-0}" -gt 0 ]] && break
        sleep 5
    done
    if [[ "${n:-0}" =~ ^[0-9]+$ && "${n:-0}" -gt 0 ]]; then
        log_success "Phase 1b complete (slo:error_ratio:5m has $n series)"
    else
        log_warn "Phase 1b: slo:error_ratio:5m still empty after 180 s; the SLO guard will refuse canaries and chaos until it fills"
    fi
    echo ""
fi

# ── Phase 2: Start native Go services ────────────────────────────────
if [[ "$DOCKER_ONLY" != "true" ]]; then
    log_info "Phase 2: Starting native Go services..."
    started=0

    for svc in "${NATIVE_SERVICES[@]}"; do
        if pgrep -f "$(prog_re "$svc")" > /dev/null 2>&1; then
            log_info "  $svc already running"
            continue
        fi

        # Installed as a unit: start it there, as its own nologin user with
        # only the BPF capabilities, logging to the journal.
        if [[ "$svc" == "trace-collector-go" ]] && systemctl cat unheaded-trace-collector.service > /dev/null 2>&1; then
            log_info "  Starting unheaded-trace-collector.service..."
            run systemctl start unheaded-trace-collector || problem "unheaded-trace-collector failed to start"
            ((started++)) || true
            continue
        fi

        # Find binary: /opt/unheaded/bin first, then project cmd/ dir
        svc_bin=""
        if [[ -x "$BIN_DIR/$svc" ]]; then
            svc_bin="$BIN_DIR/$svc"
        elif [[ -d "$PROJECT_ROOT/cmd/$svc" ]]; then
            svc_bin="go-run:$PROJECT_ROOT/cmd/$svc"
        fi

        if [[ -z "$svc_bin" ]]; then
            log_warn "  $svc binary not found (skip)"
            continue
        fi

        log_info "  Starting $svc..."
        if [[ "$DRY_RUN" != "true" ]]; then
            if [[ "$svc_bin" == go-run:* ]]; then
                (cd "$PROJECT_ROOT" && go run "./${svc_bin#go-run:$PROJECT_ROOT/}" &) 2>/dev/null
            else
                "$svc_bin" &
            fi
            disown 2>/dev/null || true
        else
            echo "  [dry-run] start $svc_bin"
        fi
        ((started++)) || true

        # After wotan starts, wait for health before continuing
        if [[ "$svc" == "wotan" && "$DRY_RUN" != "true" ]]; then
            log_info "  Waiting for Wotan health..."
            for _ in $(seq 1 15); do
                if up 18000; then
                    log_success "  Wotan healthy"
                    break
                fi
                sleep 1
            done
        fi
    done

    if [[ $started -eq 0 ]]; then
        log_info "  No services needed starting"
    else
        log_info "  Started $started service(s)"
    fi
    log_success "Phase 2 complete"
    echo ""

    # ── Phase 3: Start LXD containers ────────────────────────────────
    log_info "Phase 3: Starting LXD containers..."
    if command -v lxc &> /dev/null; then
        stopped_containers=$(lxc list -cn,s --format csv 2>/dev/null | grep "^unheaded-" | grep ",STOPPED$" | cut -d, -f1 || true)
        if [[ -n "$stopped_containers" ]]; then
            while IFS= read -r ctr; do
                log_info "  Starting LXD container: $ctr"
                run lxc start "$ctr" || problem "$ctr did not start"
            done <<< "$stopped_containers"
        else
            log_info "  No stopped unheaded LXD containers found"
        fi
    else
        log_info "  lxc not installed (skip)"
    fi
    log_success "Phase 3 complete"
    echo ""
else
    log_info "Phase 2: Skipped (--docker-only)"
    log_info "Phase 3: Skipped (--docker-only)"
    echo ""
fi

# ── Phase 4: Health verification ──────────────────────────────────────
log_info "Phase 4: Health verification..."
if [[ "$DRY_RUN" != "true" ]]; then
    # Give services a moment to finish starting
    sleep 2
fi

healthy=0
unhealthy=0
for entry in "${HEALTH_ENDPOINTS[@]}"; do
    svc="${entry%%:*}"
    port="${entry##*:}"
    if [[ "$DRY_RUN" == "true" ]]; then
        echo "  [dry-run] curl -sf http://localhost:$port/health"
        continue
    fi
    if up "$port"; then
        log_success "  [OK] $svc (:$port)"
        ((healthy++)) || true
    else
        log_warn "  [--] $svc (:$port) — not responding"
        ((unhealthy++)) || true
    fi
done
if [[ "$DRY_RUN" != "true" ]]; then
    log_info "  $healthy healthy, $unhealthy not responding"
fi
log_success "Phase 4 complete"
echo ""

# ── Phase 5: Port summary ────────────────────────────────────────────
log_info "Phase 5: Doom Range (16666-26666) active listeners..."
listeners=$(ss -tlnp 2>/dev/null | awk '{print $4}' | grep -oP ':\K[0-9]+$' | sort -un | while read -r port; do
    if [[ "$port" -ge 16666 && "$port" -le 26666 ]]; then
        echo "$port"
    fi
done || true)

if [[ -n "$listeners" ]]; then
    count=$(echo "$listeners" | wc -l)
    log_success "  $count active listener(s) in Doom Range:"
    echo "$listeners" | while read -r port; do
        proc=$(ss -tlnp "sport = :$port" 2>/dev/null | grep -oP 'users:\(\("\K[^"]+' || echo "unknown")
        echo -e "    :$port  ${BLUE}$proc${NC}"
    done
else
    log_warn "  No listeners in Doom Range"
fi
log_success "Phase 5 complete"
echo ""

# ── EAST server startup ──────────────────────────────────────────────
if [[ "$START_EAST" == "true" ]]; then
    log_info "Starting EAST server services..."
    if [[ "$DRY_RUN" == "true" ]]; then
        echo "  [dry-run] ssh govan@east: start kingdom-startup, unheaded-wotan and unheaded-daemon"
    else
        # Unit names of the .deb packages: unheaded-daemon was
        # unheaded-unheaded-daemon before 0.2.0. Wotan first.
        # shellcheck disable=SC2016 # expanded on east, on purpose
        ssh govan@east 'n=0 rc=0
            for u in kingdom-startup unheaded-wotan unheaded-daemon unheaded-unheaded-daemon; do
                systemctl cat "$u" >/dev/null 2>&1 || continue
                n=$((n + 1)); sudo systemctl start "$u" || rc=1
            done
            [ "$n" -gt 0 ] || { echo "no Unheaded unit on this host"; rc=1; }
            exit $rc' \
            && log_success "  EAST services started" \
            || problem "EAST not reachable, or a service did not start"
    fi
    echo ""
fi

if [[ $PROBLEMS -gt 0 ]]; then
    log_error "=== Kingdom Startup: $PROBLEMS thing(s) did not start (above) ==="
    exit 1
fi
log_success "=== Kingdom Startup Complete ==="
