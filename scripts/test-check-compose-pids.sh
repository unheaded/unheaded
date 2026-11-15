#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-check-compose-pids.sh: the pid-limit gate (S-WEST-GROUND, ADR-147;
# BlackMage F19, Architect A10) passes a file where every service has a pid
# ceiling and the env slice, and refuses each way one can be missing. Each case
# is one compose file handed to the gate.
set -uo pipefail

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

# $1 label, $2 exit wanted, $3 a string the output must hold ('' for none),
# then the compose files (already written).
pids_case() {
	local label="$1" want="$2" holds="$3" rc=0 out
	shift 3
	out="$("${GATE}" "$@" 2>&1)" || rc=$?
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

echo ""
echo "test-check-compose-pids: ${PASSED} passed, ${FAILED} failed"
[ "${FAILED}" -eq 0 ]
