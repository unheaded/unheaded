#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-check-test-scripts-run.sh: check-test-scripts-run.sh on small trees of
# its own. Each case is a tree with one test script, scripts/test-a.sh, and one
# way of calling it, or of only seeming to; then the by-hand list, and what the
# gate cannot judge.
# shellcheck disable=SC2016  # the $ in single quotes are the fixtures' own
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GATE="${REPO_ROOT}/scripts/check-test-scripts-run.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
T="${WORK}/tree"
LIST="${T}/docs/policy/test-scripts-by-hand.tsv"
PASSED=0
FAILED=0
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

# A tree whose one workflow runs the step body $1 (more job or step keys: $2,
# at step level; $3, at job level; $4, the triggers).
tree() {
	rm -rf "${T}"
	mkdir -p "${T}/.github/workflows" "${T}/scripts/sub" "${T}/docs/policy"
	git init -q "${T}"
	printf '#!/bin/sh\nexit 0\n' >"${T}/scripts/test-a.sh"
	{
		printf 'on:\n%s\njobs:\n  j:\n    runs-on: x\n' "${4:-  push:}"
		[ -z "${3:-}" ] || printf '    %s\n' "$3"
		printf '    steps:\n      - name: s\n'
		[ -z "${2:-}" ] || printf '        %s\n' "$2"
		printf '        run: |\n'
		printf '%s\n' "$1" | sed 's/^/          /'
	} >"${T}/.github/workflows/w.yml"
}
file() { printf '%s\n' "$2" >"${T}/$1"; }

# $1 label, $2 exit wanted, $3 a string the output must hold.
judge() {
	local out rc=0
	out="$(TEST_SCRIPTS_ROOT="${T}" "${GATE}" 2>&1)" || rc=$?
	if [ "${rc}" -eq "$2" ] && grep -qF -- "$3" <<<"${out}"; then
		printf '  PASS  %s\n' "$1"
		PASSED=$((PASSED + 1))
	else
		printf '  FAIL  %s (exit %s, wanted %s and: %s)\n' "$1" "${rc}" "$2" "$3"
		printf '%s\n' "${out}" | sed 's/^/        /'
		FAILED=$((FAILED + 1))
	fi
}
runs() { judge "$1" 0 '1 run by CI, 0 by hand'; }
idle() { judge "$1" 1 'scripts/test-a.sh: no workflow runs it'; }

echo "--- a workflow calls it ---"
tree './scripts/test-a.sh'; runs "by its path"
tree 'bash scripts/test-a.sh --go'; runs "through bash, with an argument"
tree 'bash -eu -o pipefail scripts/test-a.sh'; runs "through bash with options"
tree 'cd . && FOO="a b" sudo -n env -u X BAR=1 timeout -k 5 60 ./scripts/test-a.sh'; runs "behind an assignment, sudo, env and timeout"
tree 'if ! ./scripts/test-a.sh >out 2>&1; then exit 1; fi'; runs "as a condition"
tree 'true | ( ./scripts/test-a.sh )'; runs "in a subshell, in a pipe"
tree 'x="$(./scripts/test-a.sh)"'; runs "in a command substitution inside quotes"
tree 'bash -c "echo; ./scripts/test-a.sh"'; runs "in the string of bash -c"
tree $'cat <<EOF\ntext\nEOF\n./scripts/test-a.sh'; runs "after a here-document"
tree 'echo "# no comment"; ./scripts/test-a.sh'; runs "after a # inside quotes"
tree $'# it\'s a comment\n./scripts/test-a.sh'; runs "after a comment with an apostrophe"
tree $'./scripts/x.sh \\\n  --opt; ./scripts/test-a.sh'; runs "after a line that goes on"
tree $'case "$1" in\n a) ./scripts/test-a.sh ;;\nesac'; runs "in a branch of a case"
tree './test-a.sh' 'working-directory: scripts'; runs "from the step's working directory"
tree './scripts/test-a.sh' '' '' '  workflow_dispatch:
  schedule:
    - cron: "0 0 * * 0"'; runs "in a workflow a schedule starts"
tree './scripts/test-a.sh' 'if: always()'; runs "in a step with a condition"

echo "--- it only looks like a call ---"
tree 'true'; idle "nothing names it"
tree 'true # ./scripts/test-a.sh'; idle "in a comment after a command"
tree $'true\n# ./scripts/test-a.sh'; idle "in a comment line"
tree 'true # not now; ./scripts/test-a.sh && true'; idle "in a comment, after a ;"
tree 'echo ./scripts/test-a.sh'; idle "as an argument of echo"
tree 'echo "run: ; ./scripts/test-a.sh"'; idle "in a string"
tree 'chmod +x scripts/test-a.sh && shellcheck scripts/test-a.sh'; idle "as an argument of chmod and shellcheck"
tree 'bash -n scripts/test-a.sh'; idle "read by bash -n, not run"
tree 'command -v scripts/test-a.sh'; idle "looked up by command -v"
tree $'cat <<EOF\n./scripts/test-a.sh\nEOF'; idle "in a here-document"
tree $'case "$1" in\n scripts/test-a.sh) true ;;\nesac'; idle "as the pattern of a case"
tree './scripts/test-a.sh.bak; ./scripts/my-test-a.sh'; idle "as part of another name"
tree 'true'; file .github/workflows/w.txt 'run: ./scripts/test-a.sh'; idle "in a file that is no workflow"

echo "--- it runs, and nobody sees it fail ---"
tree './scripts/test-a.sh' 'continue-on-error: true'; idle "in a step with continue-on-error"
tree './scripts/test-a.sh' '' 'continue-on-error: true'; idle "in a job with continue-on-error"
tree './scripts/test-a.sh' 'if: false'; idle "in a step that is off"
tree './scripts/test-a.sh' '' 'if: ${{ false }}'; idle "in a job that is off"
tree './scripts/test-a.sh || true'; idle "followed by || true"
tree './scripts/test-a.sh ||:'; idle "followed by ||:"
tree './scripts/test-a.sh || exit 3'; runs "followed by || exit 3, which is seen"
tree 'true'
printf 'on: workflow_dispatch\njobs:\n  j:\n    steps:\n      - run: ./scripts/test-a.sh\n' >"${T}/.github/workflows/hand.yml"
idle "in a workflow only a person starts"

echo "--- through a script ---"
tree './scripts/b.sh'
file scripts/b.sh 'if ! "${REPO_ROOT}/scripts/test-a.sh"; then exit 1; fi'; runs "by the tree's top in a variable"
file scripts/b.sh '"$(dirname "$0")/test-a.sh"'; runs "by the caller's own directory"
file scripts/b.sh '# scripts/test-a.sh runs this file'; idle "a comment in that script"
file scripts/b.sh 'for t in a; do scripts/test-$t.sh; done'; idle "a name put together at run time"
file scripts/b.sh './scripts/c.sh'
file scripts/c.sh './scripts/b.sh; exec ./scripts/test-a.sh'; runs "two scripts deep, and they call each other"
file scripts/c.sh 'true'; file scripts/d.sh './scripts/test-a.sh'; idle "a script no workflow runs calls it"
tree 'true'; file scripts/ci-local.sh './scripts/test-a.sh'; idle "only ci-local.sh calls it"

echo "--- through make ---"
tree 'make check'
file Makefile $'other:\n\t@bash scripts/test-a.sh\ncheck: other ## words\n\t@true'; runs "a prerequisite of the target called"
file Makefile $'check:\n\t@echo x; \\\n\t  scripts/test-a.sh'; runs "a recipe line that goes on"
file Makefile $'check:\n\t@$(MAKE) other\nother:\n\t+$(BASH_IT) scripts/x; ./scripts/test-a.sh'; runs "a target that calls make"
file Makefile $'check:\n\t@true\nother:\n\t@bash scripts/test-a.sh'; idle "another target than the one called"
file Makefile $'check:\n\t-scripts/test-a.sh'; idle "a line whose failure make ignores"
file Makefile $'check:\n\t@true # scripts/test-a.sh'; idle "a comment in the recipe"
tree 'make'; file Makefile $'X := 1\n.PHONY: all\nall:\n\tscripts/test-a.sh'; runs "the first target, when none is named"
tree 'make -n check'; file Makefile $'check:\n\tscripts/test-a.sh'; idle "make -n"
tree 'make -C scripts/sub check'; file scripts/sub/Makefile $'check:\n\t../test-a.sh'; runs "a Makefile in another directory"

echo "--- through the meta-gate's registry ---"
rows='REGISTRY="
test-a|provoke_a|slow|words
"
NOT_A_GATE="
"'
tree './scripts/check-gates-can-fail.sh --shard 1/8'; file scripts/check-gates-can-fail.sh "${rows}"; runs "a row of a full run"
tree './scripts/check-gates-can-fail.sh --quick'; file scripts/check-gates-can-fail.sh "${rows}"; idle "a slow row of a --quick run"
file scripts/check-gates-can-fail.sh "${rows/slow/fast}"; runs "a fast row of a --quick run"
tree './scripts/check-gates-can-fail.sh --only b'; file scripts/check-gates-can-fail.sh "${rows}"; idle "a run of one other row"
tree './scripts/check-gates-can-fail.sh'
file scripts/check-gates-can-fail.sh $'REGISTRY="\nb|p|fast|scripts/test-a.sh\n"\nNOT_A_GATE="\ntest-a|x\n"'; idle "a row that says it is no gate, and a description"

echo "--- the list ---"
tree 'true'
printf '# words\n\nscripts/test-a.sh\tby hand, because it needs root\n' >"${LIST}"
judge "a script with a reason" 0 '0 run by CI, 1 by hand'
printf 'scripts/test-a.sh\n' >"${LIST}"; judge "a row with no reason" 1 'want `path<TAB>by hand, because <reason>`'
printf 'scripts/test-a.sh\tby hand, because \n' >"${LIST}"; judge "a row with an empty reason" 1 'want `path<TAB>by hand, because <reason>`'
printf 'scripts/test-a.sh\tit needs root\n' >"${LIST}"; judge "a reason in another shape" 1 'want `path<TAB>by hand, because <reason>`'
printf 'scripts/test-a.sh\tby hand, because it needs root\nscripts/test-b.sh\tby hand, because it needs root\n' >"${LIST}"
judge "a script that is gone" 1 'scripts/test-b.sh is no test-*.sh in the tree'
printf 'scripts/test-a.sh\tby hand, because it needs root\nscripts/test-a.sh\tby hand, because it needs sudo\n' >"${LIST}"
judge "a script listed twice" 1 'scripts/test-a.sh is listed twice'
tree './scripts/test-a.sh'
printf 'scripts/test-a.sh\tby hand, because it needs root\n' >"${LIST}"
judge "a script that is run after all" 1 'scripts/test-a.sh is run by .github/workflows/w.yml j'
tree './scripts/test-a.sh'; file scripts/sub/test-b.sh 'true'
judge "a script in a directory below, not yet tracked" 1 'scripts/sub/test-b.sh: no workflow runs it'

echo "--- what it cannot judge ---"
tree 'true'; rm "${T}/scripts/test-a.sh"; judge "no test script" 2 'no test-*.sh in the tree'
tree 'true'; rm "${T}/.github/workflows/w.yml"; judge "no workflow" 2 'no workflow that starts by itself'
tree 'true'; file .github/workflows/w.yml 'a: "b'; judge "a workflow that does not parse" 2 'does not parse'
tree './scripts/check-gates-can-fail.sh'; file scripts/check-gates-can-fail.sh 'true'; judge "a meta-gate with no registry" 2 'has no REGISTRY'
tree 'true'; rm -rf "${T}/.git"; GIT_CEILING_DIRECTORIES="${WORK}" judge "no git tree" 2 'not a git tree'
rc=0; "${GATE}" --no-such-flag >/dev/null 2>&1 || rc=$?
if [ "${rc}" -eq 2 ]; then echo "  PASS  an unknown option"; PASSED=$((PASSED + 1)); else echo "  FAIL  an unknown option (exit ${rc})"; FAILED=$((FAILED + 1)); fi

echo ""
echo "test-check-test-scripts-run: ${PASSED} passed, ${FAILED} failed"
[ "${FAILED}" -eq 0 ]
