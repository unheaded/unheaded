#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-check-compose-pids.sh: the pid-limit gate (S-WEST-GROUND, ADR-147;
# BlackMage F19, Architect A10) passes a file where every service has a pid
# ceiling and the env slice, and refuses each way one can be missing. Each case
# is one compose file handed to the gate.
#
# The limits and the slice are ${VAR:-default} in the compose files, and the
# gate's own ceilings are COMPOSE_PIDS_* variables: the cases below also hold
# that a default resolves, that the environment wins over it, that a variable
# with no default is refused, and that a ceiling which is not a positive
# integer is exit 2.
set -uo pipefail

# The cases state their own environment; what the caller exported must not
# decide them.
unset UNHEADED_PIDS_LIMIT UNHEADED_CH_PIDS_LIMIT UNHEADED_CGROUP_PARENT NODEFAULT
unset COMPOSE_PIDS_THREADS_MAX COMPOSE_PIDS_SHARE_PERCENT COMPOSE_PIDS_PER_SERVICE_MAX
unset COMPOSE_PIDS_PER_FILE_MAX COMPOSE_PIDS_SLICE

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GATE="${REPO_ROOT}/scripts/check-compose-pids.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
PASSED=0
FAILED=0

if [ ! -x "${GATE}" ]; then
	echo "FAIL: ${GATE} missing or not executable"
	exit 1
fi

# Environment for the next case only: with VAR=value ...; pids_case ...
WITH=()
with() { WITH=("$@"); }

# $1 label, $2 exit wanted, $3 a string the output must hold ('' for none),
# then the compose files (already written).
pids_case() {
	local label="$1" want="$2" holds="$3" rc=0 out
	shift 3
	out="$(env ${WITH[@]+"${WITH[@]}"} "${GATE}" "$@" 2>&1)" || rc=$?
	WITH=()
	if [ "${rc}" -ne "${want}" ]; then
		printf '  FAIL  %s (exit %s, wanted %s)\n' "${label}" "${rc}" "${want}"
		printf '%s\n' "${out}" | sed 's/^/        /'
		FAILED=$((FAILED + 1))
	elif [ -n "${holds}" ] && ! printf '%s\n' "${out}" | grep -qF -- "${holds}"; then
		printf '  FAIL  %s (no line holding %s)\n' "${label}" "${holds}"
		printf '%s\n' "${out}" | sed 's/^/        /'
		FAILED=$((FAILED + 1))
	else
		printf '  PASS  %s\n' "${label}"
		PASSED=$((PASSED + 1))
	fi
}

# A file with the ground anchor and two services, the second overriding.
good() {
	printf '%s\n' \
		'x-ground: &ground' \
		'  pids_limit: 512' \
		'  cgroup_parent: unheaded-env.slice' \
		'services:' \
		'  web:' \
		'    <<: *ground' \
		'    image: example' \
		'  db:' \
		'    <<: *ground' \
		'    pids_limit: 2048' \
		'    image: example' >"$1"
}

# The same file as the repository writes it: every value a variable with a
# default. $2 replaces the anchor's pids_limit, $3 its cgroup_parent.
vars() {
	local limit="${2:-}" parent="${3:-}"
	[ -n "${limit}" ] || limit='${UNHEADED_PIDS_LIMIT:-512}'
	[ -n "${parent}" ] || parent='${UNHEADED_CGROUP_PARENT:-unheaded-env.slice}'
	printf '%s\n' \
		'x-ground: &ground' \
		"  pids_limit: ${limit}" \
		"  cgroup_parent: ${parent}" \
		'services:' \
		'  web:' \
		'    <<: *ground' \
		'    image: example' \
		'  db:' \
		'    <<: *ground' \
		'    pids_limit: ${UNHEADED_CH_PIDS_LIMIT:-2048}' \
		'    image: example' >"$1"
}

echo "--- passes ---"
good "${WORK}/good.yml"
pids_case "every service has a limit and the slice, through the merge key" 0 '' "${WORK}/good.yml"

echo "--- refuses ---"
good "${WORK}/nolimit.yml"
printf '%s\n' '  bare:' '    cgroup_parent: unheaded-env.slice' '    image: example' >>"${WORK}/nolimit.yml"
pids_case "a service with no pids_limit" 1 'bare' "${WORK}/nolimit.yml"

good "${WORK}/minus.yml"
printf '%s\n' '  unlimited:' '    <<: *ground' '    pids_limit: -1' >>"${WORK}/minus.yml"
pids_case "pids_limit: -1" 1 'unlimited' "${WORK}/minus.yml"

good "${WORK}/zero.yml"
printf '%s\n' '  zero:' '    <<: *ground' '    pids_limit: 0' >>"${WORK}/zero.yml"
pids_case "pids_limit: 0" 1 'zero' "${WORK}/zero.yml"

good "${WORK}/big.yml"
printf '%s\n' '  big:' '    <<: *ground' '    pids_limit: 5000' >>"${WORK}/big.yml"
pids_case "pids_limit above 4096" 1 'big' "${WORK}/big.yml"

good "${WORK}/text.yml"
printf '%s\n' '  text:' '    <<: *ground' '    pids_limit: lots' >>"${WORK}/text.yml"
pids_case "pids_limit that is not a number" 1 'text' "${WORK}/text.yml"

good "${WORK}/noparent.yml"
printf '%s\n' '  loose:' '    pids_limit: 512' '    image: example' >>"${WORK}/noparent.yml"
pids_case "a service with no cgroup_parent" 1 'loose' "${WORK}/noparent.yml"

good "${WORK}/limitsnopids.yml"
printf '%s\n' '  capped:' '    <<: *ground' '    deploy:' '      resources:' '        limits:' '          memory: 96M' >>"${WORK}/limitsnopids.yml"
pids_case "deploy.resources.limits with no pids beside pids_limit (Compose v5 refuses it)" 1 'capped' "${WORK}/limitsnopids.yml"

good "${WORK}/limitsother.yml"
printf '%s\n' '  apart:' '    <<: *ground' '    deploy:' '      resources:' '        limits:' '          memory: 96M' '          pids: 256' >>"${WORK}/limitsother.yml"
pids_case "deploy.resources.limits.pids that differs from pids_limit" 1 'apart' "${WORK}/limitsother.yml"

good "${WORK}/limitssame.yml"
printf '%s\n' '  same:' '    <<: *ground' '    deploy:' '      resources:' '        limits:' '          memory: 96M' '          pids: 512' >>"${WORK}/limitssame.yml"
pids_case "deploy.resources.limits.pids equal to pids_limit" 0 '' "${WORK}/limitssame.yml"

good "${WORK}/otherparent.yml"
printf '%s\n' '  elsewhere:' '    pids_limit: 512' '    cgroup_parent: system.slice' >>"${WORK}/otherparent.yml"
pids_case "a cgroup_parent other than unheaded-env.slice" 1 'elsewhere' "${WORK}/otherparent.yml"

{
	printf '%s\n' 'services:'
	for i in 1 2 3 4 5; do
		printf '  s%s:\n    pids_limit: 4096\n    cgroup_parent: unheaded-env.slice\n' "${i}"
	done
} >"${WORK}/sum.yml"
pids_case "a file whose limits sum past 20,000" 1 '20480' "${WORK}/sum.yml"

{
	printf '%s\n' 'services:'
	for i in 1 2 3; do
		printf '  a%s:\n    pids_limit: 3000\n    cgroup_parent: unheaded-env.slice\n' "${i}"
	done
} >"${WORK}/half1.yml"
cp "${WORK}/half1.yml" "${WORK}/half2.yml"
pids_case "one file under its cap" 0 '' "${WORK}/half1.yml"
pids_case "two files whose limits sum past 15% of west's threads-max" 1 '18000' "${WORK}/half1.yml" "${WORK}/half2.yml"

printf '%s\n' 'x-ground: &ground' '  pids_limit: 512' 'services: {}' >"${WORK}/empty.yml"
pids_case "a file with no services is exit 2, never a pass" 2 '' "${WORK}/empty.yml"
printf '%s\n' 'volumes: {}' >"${WORK}/none.yml"
pids_case "a file with no services key is exit 2" 2 '' "${WORK}/none.yml"
pids_case "a file that does not exist is exit 2" 2 '' "${WORK}/missing.yml"

echo "--- variables in the compose file ---"
vars "${WORK}/vars.yml"
pids_case "\${VAR:-default} resolves to its default" 0 'pids_limit sum 2560' "${WORK}/vars.yml"
with UNHEADED_PIDS_LIMIT=100
pids_case "the environment's value wins over the default" 0 'pids_limit sum 2148' "${WORK}/vars.yml"
with UNHEADED_CH_PIDS_LIMIT=3000
pids_case "the ClickHouse variable is read on its own" 0 'pids_limit sum 3512' "${WORK}/vars.yml"
with UNHEADED_PIDS_LIMIT=
pids_case "an empty value falls to the default, as compose does for :-" 0 'pids_limit sum 2560' "${WORK}/vars.yml"
with UNHEADED_PIDS_LIMIT=5000
pids_case "an environment value above the per-service ceiling" 1 'web' "${WORK}/vars.yml"
with UNHEADED_PIDS_LIMIT=lots
pids_case "an environment value that is not a number names its variable" 1 'UNHEADED_PIDS_LIMIT' "${WORK}/vars.yml"
with UNHEADED_PIDS_LIMIT=-1
pids_case "an environment value of -1 (no limit)" 1 'web' "${WORK}/vars.yml"
with UNHEADED_CGROUP_PARENT=system.slice
pids_case "an environment slice the gate was not told about" 1 'system.slice' "${WORK}/vars.yml"
with UNHEADED_CGROUP_PARENT=system.slice COMPOSE_PIDS_SLICE=system.slice
pids_case "the same slice once COMPOSE_PIDS_SLICE names it" 0 '' "${WORK}/vars.yml"

vars "${WORK}/plain.yml" '${UNHEADED_PIDS_LIMIT-512}'
pids_case "\${VAR-default} resolves to its default" 0 'pids_limit sum 2560' "${WORK}/plain.yml"
with UNHEADED_PIDS_LIMIT=
pids_case "\${VAR-default} keeps an empty value, which is no limit" 1 'web' "${WORK}/plain.yml"

vars "${WORK}/nodefault.yml" '${NODEFAULT}'
pids_case "pids_limit from a variable with no default" 1 'no default' "${WORK}/nodefault.yml"
with NODEFAULT=512
pids_case "the same, even while the environment sets it" 1 'no default' "${WORK}/nodefault.yml"
vars "${WORK}/bare.yml" '$NODEFAULT'
pids_case "pids_limit from \$VAR" 1 'no default' "${WORK}/bare.yml"
vars "${WORK}/required.yml" '${NODEFAULT:?set it}'
pids_case "pids_limit from \${VAR:?message}" 1 'no default' "${WORK}/required.yml"
vars "${WORK}/parentnodefault.yml" '' '${UNHEADED_CGROUP_PARENT}'
pids_case "cgroup_parent from a variable with no default" 1 'no default' "${WORK}/parentnodefault.yml"
vars "${WORK}/textdefault.yml" '${UNHEADED_PIDS_LIMIT:-lots}'
pids_case "a default that is not a number" 1 'web' "${WORK}/textdefault.yml"
vars "${WORK}/zerodefault.yml" '${UNHEADED_PIDS_LIMIT:-0}'
pids_case "a default of 0 (no limit)" 1 'web' "${WORK}/zerodefault.yml"
vars "${WORK}/emptydefault.yml" '${UNHEADED_PIDS_LIMIT:-}'
pids_case "an empty default" 1 'web' "${WORK}/emptydefault.yml"

echo "--- the gate's own ceilings ---"
with COMPOSE_PIDS_PER_SERVICE_MAX=8192
pids_case "COMPOSE_PIDS_PER_SERVICE_MAX raises the per-service ceiling" 0 '' "${WORK}/big.yml"
with COMPOSE_PIDS_PER_SERVICE_MAX=1024
pids_case "COMPOSE_PIDS_PER_SERVICE_MAX lowers it" 1 'outside 1..1024' "${WORK}/good.yml"
with COMPOSE_PIDS_PER_FILE_MAX=1000
pids_case "COMPOSE_PIDS_PER_FILE_MAX lowers the per-file ceiling" 1 'over 1000' "${WORK}/good.yml"
with COMPOSE_PIDS_THREADS_MAX=10000
pids_case "COMPOSE_PIDS_THREADS_MAX: 15% of 10,000 is 1,500" 1 'over 1500' "${WORK}/good.yml"
with COMPOSE_PIDS_THREADS_MAX=200000
pids_case "COMPOSE_PIDS_THREADS_MAX: a host with more threads passes the two files" 0 '' "${WORK}/half1.yml" "${WORK}/half2.yml"
with COMPOSE_PIDS_SHARE_PERCENT=1
pids_case "COMPOSE_PIDS_SHARE_PERCENT: 1% of 115,473 is 1,154" 1 'over 1154' "${WORK}/good.yml"
with COMPOSE_PIDS_SLICE=system.slice
pids_case "COMPOSE_PIDS_SLICE changes the slice wanted" 1 'want system.slice' "${WORK}/good.yml"
with COMPOSE_PIDS_THREADS_MAX= COMPOSE_PIDS_SLICE=
pids_case "an empty override is the default" 0 'threads-max 115473' "${WORK}/good.yml"

for bad in lots 0 -5 4096.5 '1 2' 012; do
	with "COMPOSE_PIDS_THREADS_MAX=${bad}"
	pids_case "COMPOSE_PIDS_THREADS_MAX='${bad}' is exit 2" 2 'COMPOSE_PIDS_THREADS_MAX' "${WORK}/good.yml"
done
with COMPOSE_PIDS_PER_SERVICE_MAX=many
pids_case "COMPOSE_PIDS_PER_SERVICE_MAX that is not a number is exit 2" 2 'COMPOSE_PIDS_PER_SERVICE_MAX' "${WORK}/good.yml"
with COMPOSE_PIDS_PER_FILE_MAX=0
pids_case "COMPOSE_PIDS_PER_FILE_MAX=0 is exit 2" 2 'COMPOSE_PIDS_PER_FILE_MAX' "${WORK}/good.yml"
with COMPOSE_PIDS_SHARE_PERCENT=150
pids_case "COMPOSE_PIDS_SHARE_PERCENT above 100 is exit 2" 2 'COMPOSE_PIDS_SHARE_PERCENT' "${WORK}/good.yml"
with COMPOSE_PIDS_SHARE_PERCENT=x
pids_case "COMPOSE_PIDS_SHARE_PERCENT that is not a number is exit 2" 2 'COMPOSE_PIDS_SHARE_PERCENT' "${WORK}/good.yml"

echo ""
echo "test-check-compose-pids: ${PASSED} passed, ${FAILED} failed"
[ "${FAILED}" -eq 0 ]
