#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
# wait-for-healthy.sh -- Poll /health on all Unheaded services
#
# Retries up to MAX_RETRIES times with RETRY_INTERVAL between attempts.
# Exits 0 if all services become healthy, exits 1 if any remain unhealthy.
#
# Usage: ./scripts/wait-for-healthy.sh [--timeout SECONDS]
#
# The https ones are checked against the deployment CA (UNHEADED_HEALTH_CA,
# default configs/certs/dev/ca.pem). TRAEFIK_HTTP_PORT as compose has it.

set -euo pipefail

# ============================================================================
# CONFIGURATION
# ============================================================================

MAX_RETRIES="${UNHEADED_HEALTH_RETRIES:-30}"
RETRY_INTERVAL="${UNHEADED_HEALTH_INTERVAL:-2}"
CURL_TIMEOUT=3
CA="${UNHEADED_HEALTH_CA:-$(cd "$(dirname "$0")/.." && pwd)/configs/certs/dev/ca.pem}"
# Our listeners refuse a caller without a certificate: the operator's own.
CERT="${UNHEADED_HEALTH_CERT:-$(cd "$(dirname "$0")/.." && pwd)/configs/certs/dev/unheaded-cli/unheaded-cli.pem}"
KEY="${UNHEADED_HEALTH_KEY:-$(cd "$(dirname "$0")/.." && pwd)/configs/certs/dev/unheaded-cli/unheaded-cli-key.pem}"

# Colors
RED='\033[0;31m'
GREEN='\033[0;32m'
BOLD='\033[1m'
NC='\033[0m'

# Parse optional --timeout flag (overrides MAX_RETRIES * RETRY_INTERVAL)
if [[ $# -gt 0 ]]; then
    [[ $# -eq 2 && "$1" == --timeout && "$2" =~ ^[1-9][0-9]*$ ]] || { echo "usage: $0 [--timeout SECONDS]" >&2; exit 2; }
    MAX_RETRIES=$(( ($2 + RETRY_INTERVAL - 1) / RETRY_INTERVAL ))
fi

# ============================================================================
# SERVICE DEFINITIONS
# ============================================================================
# Format: "name|scheme://host|port|path"
# host is localhost when accessed from the Docker host via published ports.
# Adjust if services do not publish ports to the host.

SERVICES=(
    # Infrastructure services
    "traefik|http://localhost|${TRAEFIK_HTTP_PORT:-80}|ping"       # requires --ping=true in compose
    "victoria|http://localhost|8428|-/healthy"
    "clickhouse|http://localhost|8123|ping"
    "grafana|https://localhost|3001|api/health"
    # Application services (Kingdom Core) -- Doom Range ports
    "wotan|https://localhost|18000|health"
    "timeguru|https://localhost|19000|health"
)

# ============================================================================
# HEALTH CHECK LOGIC
# ============================================================================

check_service() {
    local name="$1"
    local host="$2"
    local port="$3"
    local path="$4"

    local url="${host}:${port}/${path}"
    local status
    status=$(curl -s --cacert "$CA" --cert "$CERT" --key "$KEY" -o /dev/null -w "%{http_code}" --max-time "$CURL_TIMEOUT" "$url" 2>/dev/null || echo "000")

    if [[ "$status" == "200" || "$status" == "204" ]]; then
        return 0
    else
        return 1
    fi
}

# ============================================================================
# MAIN LOOP
# ============================================================================

echo ""
echo -e "${BOLD}Unheaded Health Check${NC}"
echo -e "Polling ${#SERVICES[@]} services (max ${MAX_RETRIES} retries, ${RETRY_INTERVAL}s interval)"
echo ""

attempt=0
while (( attempt < MAX_RETRIES )); do
    attempt=$((attempt + 1))   # not ((attempt++)): it returns 1 at 0 and set -e exits
    all_healthy=true
    healthy_count=0
    total_count=${#SERVICES[@]}

    for entry in "${SERVICES[@]}"; do
        IFS='|' read -r name host port path <<< "$entry"
        if check_service "$name" "$host" "$port" "$path"; then
            healthy_count=$((healthy_count + 1))
        else
            all_healthy=false
        fi
    done

    if $all_healthy; then
        break
    fi

    # Print progress on every 5th attempt or the first attempt
    if (( attempt == 1 || attempt % 5 == 0 )); then
        echo -e "  [${attempt}/${MAX_RETRIES}] ${healthy_count}/${total_count} services healthy..."
    fi

    sleep "$RETRY_INTERVAL"
done

# ============================================================================
# FINAL STATUS TABLE
# ============================================================================

echo ""
printf "${BOLD}%-20s %-10s %-30s${NC}\n" "SERVICE" "STATUS" "ENDPOINT"
printf "%-20s %-10s %-30s\n" "--------" "------" "--------"

final_healthy=0
final_total=${#SERVICES[@]}

for entry in "${SERVICES[@]}"; do
    IFS='|' read -r name host port path <<< "$entry"
    if check_service "$name" "$host" "$port" "$path"; then
        printf "%-20s ${GREEN}%-10s${NC} %-30s\n" "$name" "HEALTHY" "${host}:${port}/${path}"
        final_healthy=$((final_healthy + 1))
    else
        printf "%-20s ${RED}%-10s${NC} %-30s\n" "$name" "UNHEALTHY" "${host}:${port}/${path}"
    fi
done

echo ""
echo -e "${BOLD}Result: ${final_healthy}/${final_total} services healthy${NC}"

if (( final_healthy == final_total )); then
    echo -e "${GREEN}All services operational.${NC}"
    echo ""
    exit 0
else
    echo -e "${RED}Some services failed to become healthy after $((MAX_RETRIES * RETRY_INTERVAL))s.${NC}"
    echo ""
    echo "Troubleshooting:"
    echo "  docker compose ps                   # Check container status"
    echo "  docker compose logs <service>        # Check service logs"
    echo "  docker compose restart <service>     # Restart a service"
    echo ""
    exit 1
fi
