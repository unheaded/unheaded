#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.
#
# Kingdom Shutdown — kill/stop everything Unheaded-related
# Usage: kingdom-shutdown.sh [--force] [--keep-containers] [--keep-bpf] [--east] [--dry-run]
#
# LXD containers are stopped, not deleted: kingdom-startup.sh starts them
# again, and their data is in them (deploy-alpha.sh --teardown deletes them).
# Exit 1 when something it was to stop did not stop.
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
KEEP_CONTAINERS=false
KEEP_BPF=false
RESET_EAST=false
DRY_RUN=false
# How long the planned-stop mark lasts (ADR-147 decision 4). This script runs
# on every reboot (kingdom-shutdown.service) and kingdom-startup.sh, which
# replaces the mark, may not, so the default covers a reboot and a manual
# start, not a month: a stale "all" mark mutes ContainerStopped and reads
# every SLO good (review 2026-11-15, REV-2). A longer planned stop names its
# length with --planned. KINGDOM_PLANNED_FOR (kingdom.env) is a host's own
# default: one whose containers come back by themselves needs only the reboot.
PLANNED_FOR="${KINGDOM_PLANNED_FOR:-2h}"

while [[ $# -gt 0 ]]; do
    case "$1" in
        --force) FORCE=true; shift ;;
        --planned)
            # Asked before anything stops: planned-stop.sh knows the longest mark.
            "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/monitoring/planned-stop.sh" --check "${2:-}" ||
                { log_error "--planned '${2:-}': no such mark can be written"; exit 1; }
            PLANNED_FOR="$2"; shift 2 ;;
        --keep-containers) KEEP_CONTAINERS=true; shift ;;
        --keep-bpf) KEEP_BPF=true; shift ;;
        --east) RESET_EAST=true; shift ;;
        --dry-run) DRY_RUN=true; shift ;;
        -h|--help)
            echo "Usage: kingdom-shutdown.sh [OPTIONS]"
            echo ""
            echo "Options:"
            echo "  --force            Skip confirmation prompt"
            echo "  --keep-containers  Skip Docker and LXD container teardown"
            echo "  --keep-bpf         Skip eBPF state cleanup"
            echo "  --east             Also shut down EAST server services"
            echo "  --dry-run          Show what would be done without doing it"
            echo "  --planned DUR      Mark the stop as planned for DUR (<n>m, <n>h, <n>d; default ${PLANNED_FOR}; the longest: monitoring/planned-stop.sh --max)"
            echo "  -h, --help         Show this help"
            exit 0
            ;;
        *) log_error "Unknown option: $1"; exit 1 ;;
    esac
done

# prog_re <name>: a program of that name, for pgrep and pkill -f. Its name, not any command
# line that holds the word: an editor on wotan.yaml or akira --wotan is not wotan.
prog_re() { printf '^([^ ]*/)?%s( |$)' "$1"; }

# What did not stop; the end says so and exits 1.
PROBLEMS=0
problem() { log_warn "  $*"; PROBLEMS=$((PROBLEMS + 1)); }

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
    echo -e "${RED}WARNING: This will stop ALL Unheaded processes, containers, and clean state.${NC}"
    read -r -p "Continue? [y/N] " confirm
    if [[ "$confirm" != "y" && "$confirm" != "Y" ]]; then
        log_info "Aborted."
        exit 0
    fi
fi

echo ""
log_info "=== Kingdom Shutdown ==="
echo ""

# Known Unheaded binaries (reverse dependency order — wotan last)
BINARIES=(
    trace-collector-go
    ebpf-collector
    ebpf-loader
    kanban-app
    wiki-server
    dashboard-backend
    protocol-api
    chaos-controller
    lich-security
    routing-health
    timeguru
    cuirass
    cert-gen
    wotan-ctl
    unheaded-daemon
    unheaded-cli
    wotan
)

# ── Phase 0: Silence alert mail (ADR-100) ────────────────────────────
# A planned stop burns error budget like an outage; without this the SLOs
# page about it. 30m covers a reboot; kingdom-startup silences its own
# warm-up. Best effort: if Alertmanager is not running there is nothing to page.
log_info "Phase 0: Silencing pages and tickets for 30m..."
run "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/monitoring/maintenance.sh" 30m "kingdom-shutdown" >/dev/null 2>&1 ||
    log_warn "  Alertmanager not reachable; nothing silenced"
# ADR-147 decision 4: a planned stop spends no error budget. The mark runs
# PLANNED_FOR (default 2h, --planned); kingdom-startup.sh replaces it with its
# 15m warm-up.
log_info "  Planned-stop mark: all, ${PLANNED_FOR}"
run "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/monitoring/planned-stop.sh" all "${PLANNED_FOR}" >/dev/null 2>&1 ||
    log_warn "  planned-stop mark not written: the SLO budgets will burn while the stack is down"

# ── Phase 1: Graceful SIGTERM to Go services ──────────────────────────
log_info "Phase 1: Sending SIGTERM to Unheaded services..."
killed=0
# Under its unit, stop it through systemd (deploy/systemd/unheaded-trace-collector.service).
if systemctl is-active --quiet unheaded-trace-collector 2>/dev/null; then
    log_info "  Stopping unheaded-trace-collector.service..."
    run systemctl stop unheaded-trace-collector || true
    ((killed++)) || true
fi
for bin in "${BINARIES[@]}"; do
    if pgrep -f "$(prog_re "$bin")" > /dev/null 2>&1; then
        log_info "  Stopping $bin..."
        run pkill -f "$(prog_re "$bin")" 2>/dev/null || true
        ((killed++)) || true
    fi
done

if [[ $killed -eq 0 ]]; then
    log_info "  No running services found"
else
    log_info "  Sent SIGTERM to $killed service(s), waiting up to 10s..."
    if [[ "$DRY_RUN" != "true" ]]; then
        elapsed=0
        while [[ $elapsed -lt 10 ]]; do
            still_running=false
            for bin in "${BINARIES[@]}"; do
                if pgrep -f "$(prog_re "$bin")" > /dev/null 2>&1; then
                    still_running=true
                    break
                fi
            done
            if [[ "$still_running" != "true" ]]; then
                break
            fi
            sleep 1
            ((elapsed++)) || true
        done

        # SIGKILL survivors
        for bin in "${BINARIES[@]}"; do
            if pgrep -f "$(prog_re "$bin")" > /dev/null 2>&1; then
                log_warn "  Force-killing $bin..."
                pkill -9 -f "$(prog_re "$bin")" 2>/dev/null || true
            fi
        done
    fi
fi
log_success "Phase 1 complete"
echo ""

# ── Phase 2: Stop Docker containers ──────────────────────────────────
if [[ "$KEEP_CONTAINERS" != "true" ]]; then
    log_info "Phase 2: Stopping Docker containers..."

    SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
    PROJECT_ROOT="${KINGDOM_ROOT:-$(cd "$SCRIPT_DIR/.." && pwd)}"
    COMPOSE_FILE="$PROJECT_ROOT/docker-compose.yml"
    # An explicit -f does not load the override; west's restart policy lives
    # there (ADR-147 decision 1). Name it too when the host has one.
    OVERRIDE_FILE="$PROJECT_ROOT/docker-compose.override.yml"
    COMPOSE_ARGS=(-f "$COMPOSE_FILE")
    if [[ -f "$OVERRIDE_FILE" ]]; then
        COMPOSE_ARGS=(--project-directory "$PROJECT_ROOT" -f "$COMPOSE_FILE" -f "$OVERRIDE_FILE")
    fi

    if [[ -f "$COMPOSE_FILE" ]]; then
        log_info "  docker compose down..."
        run docker compose "${COMPOSE_ARGS[@]}" down || problem "docker compose down failed"
    fi

    # Stop any straggler unheaded containers. The monitoring stack is left
    # alone: it stays up across a shutdown (restart: unless-stopped) so it can
    # watch the next boot, and a docker stop here would keep it down after.
    if command -v docker &> /dev/null; then
        stragglers=$(docker ps --filter name=unheaded \
            --format '{{.ID}} {{.Label "com.docker.compose.project"}}' |
            awk '$2 != "monitoring" { print $1 }') || { problem "cannot list the containers"; stragglers=""; }
        if [[ -n "$stragglers" ]]; then
            log_info "  Stopping straggler containers..."
            # shellcheck disable=SC2086  # a whitespace-separated list of container IDs
            run docker stop $stragglers || problem "docker stop failed"
        fi
    fi

    log_success "Phase 2 complete"
    echo ""

    # ── Phase 3: Stop LXD containers ───────────────────────────
    log_info "Phase 3: Stopping LXD containers..."
    if command -v lxc &> /dev/null; then
        lxd_containers=$(lxc list -cn,s --format csv 2>/dev/null | awk -F, '/^unheaded-/ && $2 != "STOPPED" { print $1 }') ||
            { problem "cannot list the LXD containers"; lxd_containers=""; }
        if [[ -n "$lxd_containers" ]]; then
            while IFS= read -r ctr; do
                log_info "  Stopping LXD container: $ctr"
                run lxc stop --timeout 30 "$ctr" || run lxc stop --force "$ctr" || problem "$ctr did not stop"
            done <<< "$lxd_containers"
        else
            log_info "  No running unheaded LXD containers found"
        fi
    else
        log_info "  lxc not installed (skip)"
    fi
    log_success "Phase 3 complete"
    echo ""
else
    log_info "Phase 2: Skipped (--keep-containers)"
    log_info "Phase 3: Skipped (--keep-containers)"
    echo ""
fi

# ── Phase 4: Clean eBPF state ─────────────────────────────────────────
if [[ "$KEEP_BPF" != "true" ]]; then
    log_info "Phase 4: Cleaning eBPF state..."
    if [[ -d /sys/fs/bpf/unheaded ]]; then
        run sudo rm -rf /sys/fs/bpf/unheaded
        log_success "  Pinned BPF maps removed"
    else
        log_info "  No pinned BPF maps found (skip)"
    fi
    log_success "Phase 4 complete"
    echo ""
else
    log_info "Phase 4: Skipped (--keep-bpf)"
    echo ""
fi

# ── Phase 5: Port verification ────────────────────────────────────────
log_info "Phase 5: Scanning Doom Range (16666-26666) for remaining listeners..."
orphans=$(ss -tlnp 2>/dev/null | awk '{print $4}' | grep -oP ':\K[0-9]+$' | sort -un | while read -r port; do
    if [[ "$port" -ge 16666 && "$port" -le 26666 ]]; then
        echo "$port"
    fi
done || true)

if [[ -n "$orphans" ]]; then
    log_warn "  Orphan listeners detected on ports:"
    echo "$orphans" | while read -r port; do
        proc=$(ss -tlnp "sport = :$port" 2>/dev/null | tail -1 || true)
        log_warn "    :$port  $proc"
    done
else
    log_success "  Doom Range clear — no orphan listeners"
fi
log_success "Phase 5 complete"
echo ""

# ── EAST server shutdown ──────────────────────────────────────────────
if [[ "$RESET_EAST" == "true" ]]; then
    log_info "Shutting down EAST server services..."
    if [[ "$DRY_RUN" == "true" ]]; then
        echo "  [dry-run] ssh govan@east: stop unheaded-daemon, unheaded-wotan and kingdom-shutdown"
    else
        # Unit names of the .deb packages: unheaded-daemon was
        # unheaded-unheaded-daemon before 0.2.0. Wotan last.
        # shellcheck disable=SC2016 # expanded on east, on purpose
        ssh govan@east 'n=0 rc=0
            for u in unheaded-daemon unheaded-unheaded-daemon unheaded-wotan kingdom-shutdown; do
                systemctl cat "$u" >/dev/null 2>&1 || continue
                n=$((n + 1)); sudo systemctl stop "$u" || rc=1
            done
            [ "$n" -gt 0 ] || { echo "no Unheaded unit on this host"; rc=1; }
            exit $rc' \
            && log_success "  EAST services stopped" \
            || problem "EAST not reachable, or a service did not stop"
    fi
    echo ""
fi

if [[ $PROBLEMS -gt 0 ]]; then
    log_error "=== Kingdom Shutdown: $PROBLEMS thing(s) did not stop (above) ==="
    exit 1
fi
log_success "=== Kingdom Shutdown Complete ==="
