#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# gen-dev-certs.sh: development TLS material for the compose stack
# (S-IRON-GATE Phase 8, ADR-105, ADR-159, FND-017). Two dev CAs and the
# certificates of every first-party compose service (SANs: the compose
# service name, its auth identity where different, localhost, 127.0.0.1,
# ::1) and of every program that only calls one (the scrapers, Vector, the
# host units, unheaded-cli: our listeners refuse a caller without a
# certificate, ADR-168 D8), laid out one directory per service so each
# container mounts only its own key:
#
#   configs/certs/dev/ca.pem              the trust bundle every service loads
#                                         (0644): the browser root (ECDSA
#                                         P-384) first, the mesh root
#                                         (ML-DSA-87), and the root from before
#                                         ADR-159 while it is still needed
#   configs/certs/dev/ca-key.pem          the browser CA's key (0600; never mounted)
#   configs/certs/dev/mesh-ca.pem, mesh-ca-key.pem   the mesh CA
#   configs/certs/dev/legacy-ca.pem       an old P-256 root, if this directory
#                                         had one (its key, legacy-ca-key.pem,
#                                         is no longer needed)
#   configs/certs/dev/<svc>/<svc>.pem     certificate (0644), browser kind
#   configs/certs/dev/<svc>/<svc>-key.pem private key (0600)
#   configs/certs/dev/<svc>/ca.pem        copy of the trust bundle
#   configs/certs/dev/wotan/wotan-mesh.pem, wotan-mesh-key.pem
#                                         Wotan's gRPC listener (both ends are
#                                         the Kingdom's): a mesh certificate
#
# The first run after ADR-159 on a directory that holds the old P-256 CA
# makes the two new CAs and re-issues every certificate under them. The old
# root stays in the bundle, so services that still present an old
# certificate keep verifying. A BROWSER that trusted the old ca.pem must be
# given the new one (its first certificate): do that run when you can.
#
# Everything here is generated at run time and gitignored (*.pem); never
# commit it. Development only: hosts get certificates from the Kingdom CA
# runbook (runbooks/pki/generate-kingdom-certs.yaml), not from this script.
# A re-run keeps the existing CA and re-issues every certificate.
#
# Containers run as their own uid (pkg/uids) and read their key through a
# bind mount that keeps the host file's owner and mode. Run it once as
# yourself (builds bin/cert-gen), then with sudo so each service directory
# and key belong to its compose uid (root never runs the Go toolchain):
#
#   scripts/gen-dev-certs.sh && sudo scripts/gen-dev-certs.sh
#
# Usage: scripts/gen-dev-certs.sh [svc1,svc2,...]
# Environment: CERT_DIR (default configs/certs/dev), CERT_VALIDITY (8760h).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "$PROJECT_DIR" || exit 2
CERT_DIR="${CERT_DIR:-configs/certs/dev}"
SERVICES="${1:-}"
CERT_VALIDITY="${CERT_VALIDITY:-8760h}"
CERTGEN="${CERTGEN:-bin/cert-gen}"

IS_ROOT=0
[[ "$(id -u)" -eq 0 ]] && IS_ROOT=1

if [[ $IS_ROOT -eq 1 ]]; then
	[[ -x "$CERTGEN" ]] || { echo "gen-dev-certs: $CERTGEN missing; run scripts/gen-dev-certs.sh as yourself first (root does not run the Go toolchain)" >&2; exit 2; }
else
	go build -o "$CERTGEN" ./cmd/cert-gen
fi

mkdir -p "$CERT_DIR"
chmod 0750 "$CERT_DIR"
# Each service directory below is owned by that service's uid, 0750, so a
# plain user cannot read it, and the Go tool refuses the whole ./... pattern
# at the first directory it cannot open. A module sentinel makes ./... stop
# here: a nested go.mod ends the walk, and it needs no permission to find.
[[ -f "$CERT_DIR/go.mod" ]] || printf 'module ignore\n\ngo 1.21\n' > "$CERT_DIR/go.mod"
ARGS=(-out "$CERT_DIR" -ttl "$CERT_VALIDITY" -layout per-service -reuse-ca)
[[ -n "$SERVICES" ]] && ARGS+=(-services "$SERVICES")
"$CERTGEN" "${ARGS[@]}"

# As root: each service directory and key to its compose uid; the CLI's and
# the CA's to whoever ran sudo. Compose names map to uids through the
# `user:` lines of the two compose files, built or pulled (Grafana is pulled).
if [[ $IS_ROOT -eq 1 ]]; then
	owner_sudo="${SUDO_UID:?run with sudo, not as root directly (SUDO_UID owns the CA and CLI material)}:${SUDO_GID:?}"
	chown "$owner_sudo" "$CERT_DIR" "$CERT_DIR/ca.pem" "$CERT_DIR/ca-key.pem" "$CERT_DIR/mesh-ca.pem" "$CERT_DIR/mesh-ca-key.pem"
	for f in "$CERT_DIR/legacy-ca.pem" "$CERT_DIR/legacy-ca-key.pem"; do
		[[ -e "$f" ]] && chown "$owner_sudo" "$f"
	done
	python3 - docker-compose.yml monitoring/docker-compose.yml >"$CERT_DIR/.uids" <<'PY'
import sys, yaml
for path in sys.argv[1:]:
    for name, svc in sorted(yaml.safe_load(open(path))["services"].items()):
        if svc.get("user"):
            print(name, str(svc["user"]).split(":")[0])
PY
	for dir in "$CERT_DIR"/*/; do
		svc="$(basename "$dir")"
		uid="$(awk -v s="$svc" '$1 == s {print $2}' "$CERT_DIR/.uids")"
		if [[ -n "$uid" ]]; then
			owner="$uid:$uid"
		else
			owner="$owner_sudo"
		fi
		chown -hR "$owner" "$dir"
		chmod 0750 "$dir"
		printf '  %-18s %s\n' "$svc" "$owner"
	done
	rm -f "$CERT_DIR/.uids"
fi

echo "Trust bundle: $CERT_DIR/ca.pem  (curl --cacert $CERT_DIR/ca.pem https://127.0.0.1:<port>/health)"
