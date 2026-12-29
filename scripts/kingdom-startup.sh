#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.
#
# Kingdom Startup — start everything Unheaded-related
# Usage: kingdom-startup.sh [--force] [--docker-only] [--native-only] [--east] [--dry-run]
#
# A service starts as its container or as its unit, or not at all, and only when
# the registry of expected signals has a `kind: ready` row for it that is
# expected on this host. Without a registry that can be read, only the
# containers start. After the health phase each failed unheaded-* unit is
# started once more: what needed the stack failed while it was down.
#
# Exit 1 when something it was to start did not start.
#
# Settings (/etc/unheaded/kingdom.env for the unit):
#   KINGDOM_ROOT       the checkout with docker-compose.yml, for a copy installed
#                      outside it (setup-host.sh writes it)
#   KINGDOM_HOST       this host's name in the registry (default: hostname -s)
#   KINGDOM_REGISTRY   the registry (default: config/monitoring/expectations.yaml
#                      of the checkout, then /etc/unheaded/expectations.yaml)
#   KINGDOM_UNIT_WAIT  seconds to wait for one unit, and for the failed units
#                      together (default 300); a job that takes longer goes on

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
            echo "  --docker-only    Only start Docker containers (no unit is started, failed ones are named; no LXD)"
            echo "  --native-only    Skip Docker: only start units and LXD containers"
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
# question is whether it lives, so its certificate is not looked at. It refuses a
# caller without one (ADR-168 D8), so the operator's own is shown: two paths,
# KINGDOM_CERT and KINGDOM_KEY, default unheaded-cli's of gen-dev-certs.sh.
up() {
    local own="${KINGDOM_ROOT:-$SCRIPT_DIR/..}/configs/certs/dev/unheaded-cli/unheaded-cli"
    curl -sf "http://localhost:$1/health" >/dev/null 2>&1 ||
        curl -sfk --cert "${KINGDOM_CERT:-$own.pem}" --key "${KINGDOM_KEY:-$own-key.pem}" "https://localhost:$1/health" >/dev/null 2>&1
}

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

UNIT_WAIT="${KINGDOM_UNIT_WAIT:-300}"
[[ "$UNIT_WAIT" =~ ^[1-9][0-9]{0,4}$ ]] || { log_error "KINGDOM_UNIT_WAIT '$UNIT_WAIT': want seconds, 1 to 99999"; exit 1; }

# Known services in dependency order (wotan first):
#   name in the registry | container | units, the first installed one is taken | port of /health
# kingdom-shutdown.sh stops the same names and units.
SERVICES=(
    "wotan|unheaded-wotan|unheaded-wotan|18000"
    "unheaded-daemon|unheaded-cuirass|unheaded-daemon unheaded-unheaded-daemon|17000"
    "trace-collector-go||unheaded-trace-collector|"
    "timeguru|unheaded-timeguru|unheaded-timeguru|19000"
    "dashboard-backend|unheaded-dashboard|unheaded-dashboard unheaded-dashboard-backend|20000"
    "kanban-app|unheaded-kanban|unheaded-kanban unheaded-kanban-app|20001"
    "protocol-api||unheaded-protocol-api|17100"
)

# ── What the registry expects ────────────────────────────────────────
HOST_NAME="${KINGDOM_HOST:-$(hostname -s)}"
REGISTRY="${KINGDOM_REGISTRY:-}"
if [[ -z "$REGISTRY" ]]; then
    REGISTRY="$PROJECT_ROOT/config/monitoring/expectations.yaml"
    [[ -e "$REGISTRY" ]] || REGISTRY=/etc/unheaded/expectations.yaml
fi

# read_registry <host>: a line "<kind> <name> yes|no" for each ready, unit,
# timer and container row of the host; the name of a ready row is its program.
# Exits 1 and says why when the registry, or the host in it, cannot be read.
read_registry() {
    python3 -I - "$REGISTRY" "$1" <<'PY'
import sys

path, host = sys.argv[1:]
try:
    import yaml

    with open(path, encoding="utf-8") as f:
        doc = yaml.safe_load(f)
    if doc["schema"] != "unheaded.monitoring.expectations/v1":
        raise ValueError(f"unknown schema {doc['schema']!r}")
    if host not in doc["hosts"]:
        raise ValueError(f"no host {host!r} in it (KINGDOM_HOST names this one)")
    seen = {}
    for row in doc["expectations"] or []:
        if row["host"] != host or row["kind"] not in ("ready", "unit", "timer", "container"):
            continue
        status = str(row.get("status", "expected"))
        if status != "expected" and not status.startswith(("planned:", "waived:")):
            raise ValueError(f"{row['kind']} {row['match']}: unknown status {status!r}")
        name = str(row["match"])
        if row["kind"] == "ready":
            name = name.rsplit("/", 1)[-1]
        if not name or name.split() != [name]:
            raise ValueError(f"{row['kind']} row with the name {name!r}")
        key = (row["kind"], name)
        seen[key] = seen.get(key, False) or status == "expected"
except ImportError:
    sys.exit("python3 has no yaml module (python3-yaml)")
except Exception as e:  # any shape it does not have is a registry that cannot be read
    sys.exit(f"{type(e).__name__}: {e}".replace("\n", " "))
for (kind, name), want in seen.items():
    print(kind, name, "yes" if want else "no")
PY
}

declare -A EXPECT=()
REGISTRY_READ=false
if registry_rows="$(read_registry "$HOST_NAME" 2>&1)"; then
    REGISTRY_READ=true
    while read -r kind name want; do
        [[ -z "$kind" ]] || EXPECT["$kind $name"]="$want"
    done <<<"$registry_rows"
else
    log_warn "The registry $REGISTRY cannot be read: $registry_rows"
    log_warn "Only the containers are started"
    [[ "$DOCKER_ONLY" == "true" ]] || PROBLEMS=$((PROBLEMS + 1))
fi

# expected <service>: does the registry expect it on this host?
expected() { [[ "${EXPECT["ready $1"]:-no}" == yes ]]; }

# unit_waived <unit>: does a row of its own, of its template or of its timer say
# that this host does not expect it? A unit with no row is not waived.
unit_waived() {
    local u="$1" base="${1%.*}" name
    for name in "unit $u" "unit ${base%%@*}@.${u##*.}" "timer $base.timer" "timer ${base%%@*}@.timer"; do
        case "${EXPECT["$name"]:-}" in
            yes) return 1 ;;
            no) return 0 ;;
        esac
    done
    return 1
}

# own_user <unit>: does it run as a user of its own, not as root?
own_user() {
    local have
    have="$(systemctl show -p User -p DynamicUser "$1" 2>/dev/null)" || return 1
    grep -qx 'DynamicUser=yes' <<<"$have" && return 0
    grep -q '^User=.' <<<"$have" && ! grep -qxE 'User=(root|0)' <<<"$have"
}

# is_container <container>: does this host run it as a container?
is_container() {
    [[ -n "$1" ]] || return 1
    [[ "${EXPECT["container $1"]:-}" == yes ]] || docker inspect --type container "$1" >/dev/null 2>&1
}

# have_lxd: LXD's client is there. Ubuntu's /usr/sbin/lxc is a script that
# installs the snap when it is called without one.
have_lxd() {
    local c
    c="$(command -v lxc)" || return 1
    [[ "$c" == /usr/sbin/lxc && -e /snap/bin/lxd.lxc ]] || ! grep -q 'lxd-installer' "$c"
}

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
            # A profile switched on in .env does not start what the registry
            # does not expect: then the others are named one by one.
            only=()
            if [[ "$REGISTRY_READ" == "true" && "$DRY_RUN" != "true" ]] && ! expected unheaded-daemon &&
                all="$(docker compose "${COMPOSE_ARGS[@]}" config --services 2>/dev/null)" && grep -qx cuirass <<<"$all"; then
                log_info "  cuirass is left out: the registry does not expect it on $HOST_NAME"
                mapfile -t only < <(grep -vx cuirass <<<"$all")
            fi
            if run docker compose "${COMPOSE_ARGS[@]}" up -d "${only[@]}" 2>&1 | show; then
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

# ── Phase 2: Start the services that are units ───────────────────────
if [[ "$DOCKER_ONLY" != "true" ]]; then
    log_info "Phase 2: Starting services..."
    started=0 unexpected=0

    for row in "${SERVICES[@]}"; do
        IFS='|' read -r svc container units port <<<"$row"
        if ! expected "$svc"; then
            unexpected=$((unexpected + 1))
            continue
        fi
        if pgrep -f "$(prog_re "$svc")" > /dev/null 2>&1; then
            log_info "  $svc already running"
            continue
        fi

        if is_container "$container"; then
            if [[ "$DRY_RUN" == "true" || "$NATIVE_ONLY" == "true" ]]; then
                log_info "  $svc: its container ($container) is started by compose"
            elif [[ "$(docker inspect --type container -f '{{.State.Running}}' "$container" 2>/dev/null)" != true ]]; then
                problem "$svc: its container ($container) is not running"
            fi
            continue
        fi

        unit=""
        for u in $units; do
            systemctl cat "$u.service" > /dev/null 2>&1 && { unit="$u"; break; }
        done
        if [[ -z "$unit" ]]; then
            problem "$svc: no container and no unit (${units// /, }) on this host"
            continue
        fi
        if ! own_user "$unit.service"; then
            problem "$svc: $unit.service has no user of its own; not started as root"
            continue
        fi
        log_info "  Starting $unit.service..."
        run timeout --foreground "$UNIT_WAIT" systemctl start "$unit" || { problem "$unit failed to start"; continue; }
        started=$((started + 1))

        # After wotan starts, wait for health before continuing
        if [[ "$svc" == "wotan" && "$DRY_RUN" != "true" ]]; then
            log_info "  Waiting for Wotan health..."
            for _ in $(seq 1 15); do
                if up "$port"; then
                    log_success "  Wotan healthy"
                    break
                fi
                sleep 1
            done
        fi
    done

    if [[ "$REGISTRY_READ" != "true" ]]; then
        log_warn "  No service started: the registry cannot be read"
    else
        log_info "  $started unit(s) started; $unexpected service(s) not expected on $HOST_NAME"
    fi
    log_info "Phase 2 done"
    echo ""

    # ── Phase 3: Start LXD containers ────────────────────────────────
    log_info "Phase 3: Starting LXD containers..."
    if have_lxd; then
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
[[ "$REGISTRY_READ" == "true" ]] || log_warn "  Nobody is asked: the registry cannot be read"
for entry in "${SERVICES[@]}"; do
    IFS='|' read -r svc _ _ port <<<"$entry"
    if [[ -z "$port" ]] || ! expected "$svc"; then continue; fi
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

# ── Phase 4b: Failed units, once more ─────────────────────────────────
# A timer's job that needed the stack while it was down has failed and waits
# for its next turn. Each is started once; one that fails again is said.
log_info "Phase 4b: Failed unheaded-* units..."
failed_units=()
if listed="$(systemctl list-units --state=failed --plain --no-legend --no-pager 'unheaded-*' 2>/dev/null)"; then
    while read -r u _; do
        [[ -z "$u" ]] || failed_units+=("$u")
    done <<<"$listed"
else
    problem "cannot list the failed units"
fi
again=()
for u in "${failed_units[@]}"; do
    if [[ "$DOCKER_ONLY" == "true" || "$REGISTRY_READ" != "true" ]]; then
        log_warn "  $u has failed (not started here: systemctl start $u)"
    elif unit_waived "$u"; then
        log_warn "  $u has failed and is not expected on $HOST_NAME: left alone"
    else
        again+=("$u")
    fi
done
deadline=$((SECONDS + UNIT_WAIT))
declare -A start_rc=()
for u in "${again[@]}"; do
    log_info "  Starting $u once more..."
    run systemctl reset-failed "$u" || true
    # One after the other while there is time; the rest is only queued.
    left=$((deadline - SECONDS))
    start_rc["$u"]=0
    if [[ "$DRY_RUN" == "true" ]]; then
        run systemctl start "$u"
    elif ((left > 0)); then
        timeout --foreground "$left" systemctl start "$u" || start_rc["$u"]=$?
    else
        systemctl start --no-block "$u" || start_rc["$u"]=$?
    fi
done
if [[ "$DRY_RUN" != "true" && ${#again[@]} -gt 0 ]]; then
    sleep 2 # a daemon that falls over at once is seen
    for u in "${again[@]}"; do
        state="$(systemctl show -p ActiveState -p SubState "$u" 2>/dev/null || true)"
        case "$state" in
            *ActiveState=failed* | *SubState=auto-restart*) problem "$u failed again: journalctl -u $u" ;;
            *ActiveState=activating*) log_warn "  $u still at work: systemctl status $u" ;;
            *) if [[ "${start_rc["$u"]}" == 0 ]]; then log_success "  $u"; else problem "$u did not start: systemctl status $u"; fi ;;
        esac
    done
fi
[[ ${#failed_units[@]} -gt 0 ]] || log_info "  None"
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
    # The units of the services that the registry expects on east, Wotan first.
    east_units=""
    if east_rows="$(read_registry east 2>&1)"; then
        for row in "${SERVICES[@]}"; do
            IFS='|' read -r svc _ units _ <<<"$row"
            if grep -qxF "ready $svc yes" <<<"$east_rows"; then east_units+=" $units"; fi
        done
    fi
    if [[ -z "$east_units" ]]; then
        problem "EAST: no service started, the registry expects none there or cannot be read"
    elif [[ "$DRY_RUN" == "true" ]]; then
        echo "  [dry-run] ssh govan@east: start those there are of$east_units"
    else
        # The names are the constants of SERVICES.
        # shellcheck disable=SC2016 # expanded on east, on purpose
        ssh govan@east "units='$east_units'; "'n=0 rc=0
            for u in $units; do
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
