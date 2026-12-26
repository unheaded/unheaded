#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# gen-dev-keys.sh: per-service Ed25519 keys and the dev issuer user for the
# compose stacks (ADR-103, S-IRON-GATE Phases 2 and 4). One key pair per
# first-party compose service (the services with a `build:`) of
# docker-compose.yml and monitoring/docker-compose.yml, plus unheaded-cli
# and unheaded-auth, created with unheaded-keygen:
#
#   configs/keys/dev/<identity>.key    private, 0400   (gitignored; never commit)
#   configs/keys/dev/<identity>/<identity>.key         the monitoring stack's services
#   configs/trust.d/dev/<identity>.pub public, 0444    (gitignored; per deployment)
#   configs/auth/dev-users.json        0600, one operator user "dev" (gitignored)
#
# <identity> is the name the binary passes to auth.LoadServiceAuthConfig:
# the compose service name, except cuirass (unheaded-daemon) and auth
# (unheaded-auth). An existing key is never overwritten (rotate with
# unheaded-keygen -rotate). The dev user's password is random, printed once
# ("dev password: ...") and written nowhere else; --reset-users gives dev
# a new one and changes nothing else in the users file, where every user's
# security keys are. Prints the kid table.
#
# A service of the monitoring stack (alert-mailer) reads its keys from a
# secrets directory of its own, one mount, not from a compose secret: its
# key is made in configs/keys/dev/<identity>/ so that directory can be
# mounted alone, for alert-mailer with
# ALERT_MAILER_SECRETS_DIR=../configs/keys/dev/alert-mailer in
# monitoring/.env. Its public half is in the trust directory like the rest.
# The script ends by saying what alerts.critical still needs (an ML-DSA
# signing key, enrolled per deployment): it makes no signing key itself.
#
# Containers run as their own uid (pkg/uids) and read their key (and the
# issuer its users file) through bind mounts that keep the host file's
# owner and mode. Run once with sudo so each file belongs to its service's
# uid; as root the script never runs the Go toolchain, so build first:
#
#   make binaries && sudo scripts/gen-dev-keys.sh
#
# As yourself the files stay yours, which is enough until auth is turned on
# (S-IRON-GATE Phases 5-7).
#
# Usage: scripts/gen-dev-keys.sh [--reset-users] [--keys-dir D] [--trust-dir T] [--users-file F]
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT" || exit 2
KEYS_DIR="configs/keys/dev"
TRUST_DIR="configs/trust.d/dev"
USERS_FILE="configs/auth/dev-users.json"
RESET_USERS=0
while [[ $# -gt 0 ]]; do
	case "$1" in
	--keys-dir) KEYS_DIR="$2"; shift 2 ;;
	--trust-dir) TRUST_DIR="$2"; shift 2 ;;
	--users-file) USERS_FILE="$2"; shift 2 ;;
	--reset-users) RESET_USERS=1; shift ;;
	-h|--help) sed -n '2,43p' "$0"; exit 0 ;;
	*) echo "gen-dev-keys: unknown argument $1" >&2; exit 2 ;;
	esac
done

AUTH_UID=16735 # pkg/uids Auth
IS_ROOT=0
[[ "$(id -u)" -eq 0 ]] && IS_ROOT=1

# The tools: $KEYGEN / $AUTHBIN, else built from this tree into a private
# temp dir (as yourself) or taken from bin/release (as root: make binaries).
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
if [[ $IS_ROOT -eq 1 ]]; then
	KEYGEN="${KEYGEN:-bin/release/unheaded-keygen}"
	AUTHBIN="${AUTHBIN:-bin/release/unheaded-auth}"
	for b in "$KEYGEN" "$AUTHBIN"; do
		[[ -x "$b" ]] || { echo "gen-dev-keys: $b missing; run 'make binaries' as yourself first (root does not run the Go toolchain)" >&2; exit 2; }
	done
else
	if [[ -z "${KEYGEN:-}" ]]; then
		KEYGEN="$WORK/unheaded-keygen"
		go build -o "$KEYGEN" ./cmd/unheaded-keygen
	fi
	if [[ -z "${AUTHBIN:-}" ]]; then
		AUTHBIN="$WORK/unheaded-auth"
		go build -o "$AUTHBIN" ./cmd/unheaded-auth
	fi
fi

# "identity uid where", one per line: the main stack's first-party compose
# services and the two identities that are not (or not only) compose
# services, where "." (the key is $KEYS_DIR/<identity>.key, a compose
# secret); then the monitoring stack's, where "own" (the key is
# $KEYS_DIR/<identity>/<identity>.key, a directory mounted alone).
python3 - docker-compose.yml monitoring/docker-compose.yml >"$WORK/ids" <<'PY'
import sys, yaml
identity = {"cuirass": "unheaded-daemon", "auth": "unheaded-auth"}
seen = set()
def first_party(path):
    for name, svc in sorted(yaml.safe_load(open(path))["services"].items()):
        if "build" in svc:
            yield identity.get(name, name), str(svc.get("user", "")).split(":")[0] or "-"
for ident, uid in first_party(sys.argv[1]):
    seen.add(ident)
    print(ident, uid, ".")
for extra in ("unheaded-cli", "unheaded-auth"):
    if extra not in seen:
        seen.add(extra)
        print(extra, "16735" if extra == "unheaded-auth" else "-", ".")
for ident, uid in first_party(sys.argv[2]):
    if ident not in seen:
        print(ident, uid, "own")
PY

printf '%-20s %-16s %s\n' IDENTITY KID OWNER
MAILER_UID=""
while read -r ident uid where; do
	dir="$KEYS_DIR"
	if [[ "$where" == "own" ]]; then
		dir="$KEYS_DIR/$ident"
		[[ "$ident" == "alert-mailer" ]] && MAILER_UID="$uid"
	fi
	if [[ ! -e "$dir/$ident.key" ]]; then
		"$KEYGEN" -dir "$dir" -trust-dir "$TRUST_DIR" "$ident" >/dev/null
	fi
	kid="$("$KEYGEN" -dir "$dir" -trust-dir "$TRUST_DIR" -print-kid "$ident")"
	owner="$(id -un)"
	if [[ $IS_ROOT -eq 1 ]]; then
		# The CLI key belongs to whoever ran sudo; service keys to the
		# service's compose uid.
		if [[ "$uid" == "-" ]]; then
			owner="${SUDO_UID:?run with sudo, not as root directly (SUDO_UID names the CLI key owner)}:${SUDO_GID:?}"
		else
			owner="$uid:$uid"
		fi
		chown -h "$owner" "$dir/$ident.key"
	fi
	printf '%-20s %-16s %s\n' "$ident" "$kid" "$owner"
done <"$WORK/ids"

# configs/keys is root's and unlistable, so the Go tool refuses the whole
# ./... pattern at it (see scripts/gen-dev-certs.sh). A module sentinel ends
# the walk there; it needs only search permission to be found.
sentinel="$(dirname "$KEYS_DIR")/go.mod"
if [[ ! -f "$sentinel" ]]; then
	printf 'module ignore\n\ngo 1.21\n' >"$sentinel"
	chmod 0644 "$sentinel"
fi

# The dev issuer user: one operator, random password, shown once.
dev_act=""
if [[ ! -e "$USERS_FILE" ]]; then
	dev_act=add
elif [[ $RESET_USERS -eq 1 ]]; then
	# A file the tool refuses stops the script here: it holds every user's
	# security keys, so it is repaired or moved away by a person, not here.
	dev_act=add
	names="$("$AUTHBIN" user list -users-file "$USERS_FILE" | cut -f1)"
	while IFS= read -r n; do
		[[ "$n" != dev ]] || dev_act=passwd
	done <<<"$names"
fi
if [[ -n "$dev_act" ]]; then
	mkdir -p "$(dirname "$USERS_FILE")"
	chmod 0700 "$(dirname "$USERS_FILE")"
	# First the directory: run as root, unheaded-auth gives what it writes to
	# its owner, and refuses a directory that is root's.
	[[ $IS_ROOT -eq 0 ]] || chown -h "$AUTH_UID:$AUTH_UID" "$(dirname "$USERS_FILE")"
	pw="$(head -c 96 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 20)"
	[[ ${#pw} -eq 20 ]] || { echo "gen-dev-keys: could not draw a password" >&2; exit 1; }
	if [[ $dev_act == passwd ]]; then
		printf '%s\n' "$pw" | "$AUTHBIN" user passwd dev --password-stdin -users-file "$USERS_FILE"
	else
		printf '%s\n' "$pw" | "$AUTHBIN" user add dev --roles operator --password-stdin -users-file "$USERS_FILE" >/dev/null
	fi
	echo "dev password: $pw"
	echo "  (shown once, stored nowhere; scripts/gen-dev-keys.sh --reset-users makes a new one)"
fi
if [[ $IS_ROOT -eq 1 ]]; then
	# The directory too: enrolling a security key in the browser rewrites
	# the users file beside itself and renames it in (ADR-157).
	# What is in it is the issuer's: its container writes there, and any name
	# may be a link it made. unheaded-auth gives the users file and its lock
	# to the directory's owner through descriptors; nothing here touches them.
	chown -h "$AUTH_UID:$AUTH_UID" "$(dirname "$USERS_FILE")"
	chmod 0700 "$(dirname "$USERS_FILE")"
	"$AUTHBIN" user fix-owner -users-file "$USERS_FILE" >/dev/null
fi
echo "users: $USERS_FILE ($("$AUTHBIN" user list -users-file "$USERS_FILE" 2>/dev/null | wc -l) user(s); restart or HUP the auth service after a reset)"

# alerts.critical (ADR-147 Phase 8): alert-mailer has its service key now.
# The signing key is per deployment and its public half is enrolled in a
# host's copy of Wotan's topic config, never in configs/wotan.yaml, so this
# only says what is left.
if [[ -n "$MAILER_UID" ]]; then
	owner_flag=""
	[[ "$MAILER_UID" != "-" ]] && owner_flag=" -owner $MAILER_UID"
	echo "alerts.critical (alert-mailer; off until enrolled, steps in wiki/Wotan-Topic-Signing.md):"
	echo "  signing key:     sudo bin/release/unheaded-keygen -algo mldsa87 -dir $KEYS_DIR/alert-mailer$owner_flag alerts-critical"
	echo "                   (prints the public key to enrol under alerts.critical. in the topic config Wotan reads)"
	echo "  monitoring/.env: ALERT_MAILER_SECRETS_DIR=$(cd "$KEYS_DIR/alert-mailer" && pwd)"
	echo "                   ALERT_MAILER_WOTAN_ADDR=https://<host address Wotan's 18000 is published on>:18000"
fi
