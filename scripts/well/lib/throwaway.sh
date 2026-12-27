# shellcheck shell=bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# Sourced by scripts/well/test-*.sh: a throwaway PostgreSQL server bootstrapped by
# db/init.sh, never the real Well, and how a check reports. A script calls
#
#   well_server NAME [CAP]    before anything else; CAP: seconds for one docker call
#   well_tree                 when WELL_MIGRATIONS_DIR may stand in for db/migrations
#   well_start [ARG...]       docker run's own arguments besides the usual ones
#   well_wait [COMMAND...]    ready when it succeeds; default: the server answers
#
# and has DOCKER, N (the container), TMP (removed at the end), PW (the
# superuser's, for this run only), PORT (on 127.0.0.1; empty when none was
# published) and pass, fail, ok, refused. IMAGE and R (the repository) are the
# script's own, set before. WELL_TEST_READY_SECS (default 300) is how long the
# bootstrap may take. A script that starts something else too has its own
# cleanup, which ends with well_cleanup.
# shellcheck disable=SC2034  # read by the script that sources this

well_cleanup() {
	"${DOCKER[@]}" stop "$N" >/dev/null 2>&1 || true
	rm -rf -- "$TMP"
}

well_server() { # NAME [CAP]
	local cap=()
	if [[ -n "${2:-}" ]]; then cap=(timeout "$2"); fi
	DOCKER=("${cap[@]}" docker)
	timeout 20 docker info >/dev/null 2>&1 || DOCKER=("${cap[@]}" sudo -n docker)
	N="$1-$$"
	TMP="$(mktemp -d)"
	PW="throwaway-$RANDOM$RANDOM"
	PORT=""
	MIGRATIONS="$R/db/migrations"
	INIT="$R/db/init.sh"
	NET=(-p 127.0.0.1::5432)
	trap well_cleanup EXIT
}

# well_tree copies the migrations and init.sh, for the server to mount the copy.
well_tree() {
	mkdir -p "$TMP/db"
	cp -a "${WELL_MIGRATIONS_DIR:-$R/db/migrations}" "$TMP/db/migrations"
	cp "$R/db/init.sh" "$TMP/db/init.sh"
	MIGRATIONS="$TMP/db/migrations"
	INIT="$TMP/db/init.sh"
}

# well_start runs the server on NET: a port on loopback, unless the script has
# set NET=(--network none) after well_server.
well_start() { # [docker run ARG...]
	(umask 077; printf 'POSTGRES_PASSWORD=%s\n' "$PW" >"$TMP/env") # not in an argument, and sudo drops the environment
	"${DOCKER[@]}" run -d --rm --name "$N" "${NET[@]}" \
		--env-file "$TMP/env" -e POSTGRES_USER=unheaded -e POSTGRES_DB=postgres \
		-v "$MIGRATIONS:/migrations:ro" -v "$INIT:/docker-entrypoint-initdb.d/00-init.sh:ro" \
		"$@" "$IMAGE" -c fsync=off >/dev/null
}

well_answers() { "${DOCKER[@]}" exec "$N" pg_isready -h 127.0.0.1 -U unheaded -q 2>/dev/null; }

well_wait() { # [COMMAND...]
	local ready=0
	(($#)) || set -- well_answers
	for _ in $(seq 1 "${WELL_TEST_READY_SECS:-300}"); do
		if "$@"; then ready=1; break; fi
		sleep 1
	done
	((ready)) || { "${DOCKER[@]}" logs "$N" 2>&1 | tail -20; echo "postgres did not become ready"; exit 1; }
	[[ "${NET[*]}" != *5432* ]] || PORT="$("${DOCKER[@]}" port "$N" 5432/tcp | head -1 | sed 's/.*://')"
}

fails=0
pass() { echo "[PASS] $*"; }
fail() { echo "[FAIL] $*"; fails=$((fails + 1)); }
ok() { # label cmd...: must succeed
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then pass "$label"; else fail "$label"; sed 's/^/    /' "$TMP/out" | tail -4; fi
}
# What a refusal by the server reads like. A dead container, a login that
# failed or a statement that is wrong in itself also fail, and prove nothing.
REFUSAL='(^|: )(ERROR:  (?!.*(syntax error|does not exist|canceling))|FATAL:  (permission denied|role "[^"]+" is not permitted))'
refused() { # label cmd...: must fail
	local label=$1; shift
	if "$@" >"$TMP/out" 2>&1; then fail "$label: was allowed"
	elif grep -q -P "$REFUSAL" "$TMP/out"; then pass "$label refused"
	else fail "$label: failed, but the server did not refuse it"; sed 's/^/    /' "$TMP/out" | tail -2; fi
}
