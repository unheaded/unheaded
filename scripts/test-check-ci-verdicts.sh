#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-check-ci-verdicts.sh — every rule of check-ci-verdicts.sh bites.
#
# check-gates-can-fail.sh plants one violation per gate. This gate has a rule
# per CI verdict, so each gets its own: a copy of the CI files is broken one
# way at a time, and the gate must exit 1 and name the rule that caught it.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GATE="${REPO_ROOT}/scripts/check-ci-verdicts.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
PASSED=0
FAILED=0

ci_verdict_fresh_copy() {
	rm -rf "${WORK}/tree"
	mkdir -p "${WORK}/tree/.github"
	cp -r "${REPO_ROOT}/.github/workflows" "${WORK}/tree/.github/workflows"
	mkdir -p "${WORK}/tree/docker"
	cp -r "${REPO_ROOT}/docker/services" "${WORK}/tree/docker/services"
	cp "${REPO_ROOT}/docker/Makefile" "${WORK}/tree/docker/"
	cp "${REPO_ROOT}/Makefile" "${WORK}/tree/"
	cp "${REPO_ROOT}/.github/BRANCH_PROTECTION.md" "${WORK}/tree/.github/"
	mkdir -p "${WORK}/tree/compliance/catalog" "${WORK}/tree/compliance/findings"
	cp "${REPO_ROOT}/compliance/catalog/controls.yaml" "${WORK}/tree/compliance/catalog/"
	cp "${REPO_ROOT}/compliance/findings/register.yaml" "${WORK}/tree/compliance/findings/"
}

# $1 label, $2 the rule name the gate must print, $3 file, $4 sed expression.
ci_verdict_expect_bite() {
	local label="$1" rule="$2" file="$3" expr="$4" out rc=0
	ci_verdict_fresh_copy
	sed -i -E "${expr}" "${WORK}/tree/${file}"
	if cmp -s "${REPO_ROOT}/${file}" "${WORK}/tree/${file}"; then
		printf '  FAIL  %s (the edit changed nothing; fix this test)\n' "${label}"
		FAILED=$((FAILED + 1))
		return
	fi
	out="$(CI_VERDICTS_ROOT="${WORK}/tree" CI_VERDICTS_TREE="${REPO_ROOT}" "${GATE}" 2>&1)" || rc=$?
	if [ "${rc}" -eq 1 ] && grep -q "^\[FAIL\] ${rule}:" <<<"${out}"; then
		printf '  PASS  %s\n' "${label}"
		PASSED=$((PASSED + 1))
	else
		printf '  FAIL  %s (exit %s, wanted rule %s)\n' "${label}" "${rc}" "${rule}"
		printf '%s\n' "${out}" | sed 's/^/        /'
		FAILED=$((FAILED + 1))
	fi
}

echo "--- the tree as committed ---"
ci_verdict_fresh_copy
if CI_VERDICTS_ROOT="${WORK}/tree" CI_VERDICTS_TREE="${REPO_ROOT}" "${GATE}" >/dev/null 2>&1; then
	echo "  PASS  an unbroken copy passes"
	PASSED=$((PASSED + 1))
else
	echo "  FAIL  an unbroken copy fails"
	FAILED=$((FAILED + 1))
fi

echo "--- Security Gate (M4) ---"
SEC=".github/workflows/security.yml"
ci_verdict_expect_bite "a need dropped from the list" security-gate "${SEC}" \
	's/needs: \[govulncheck, gosec, gitleaks, cargo-audit, trivy-fs\]/needs: [govulncheck, gosec, cargo-audit, trivy-fs]/'
ci_verdict_expect_bite "if: always() removed" security-gate "${SEC}" '/^    if: always\(\)$/d'
ci_verdict_expect_bite "results read but never judged" security-gate "${SEC}" \
	's/if \[ "\$result" != "success" \]; then/if [ "$result" = "never" ]; then/'
ci_verdict_expect_bite "a failed need recorded, then forgotten" security-gate "${SEC}" \
	's/^( +)fail=1$/\1fail=0/'
ci_verdict_expect_bite "needs context replaced by a hand list" security-gate "${SEC}" \
	's/NEEDS_JSON: \$\{\{ toJSON\(needs\) \}\}/NEEDS_JSON: ${{ toJSON(needs.gosec) }}/'
ci_verdict_expect_bite "a needed job that cannot fail" security-gate "${SEC}" \
	's/^(    name: Trivy Filesystem Scan)$/\1\n    continue-on-error: true/'

echo "--- what a merge waits for ---"
BP=".github/BRANCH_PROTECTION.md"
ci_verdict_expect_bite "Security Gate dropped from the command" branch-protection "${BP}" \
	'/^      "Security Gate",$/d'
ci_verdict_expect_bite "Security Gate dropped from the prose" branch-protection "${BP}" \
	'/^- \[x\] `Security Gate`/d'
ci_verdict_expect_bite "a job id where the check is its name" branch-protection "${BP}" \
	's/^      "CI Gate",$/      "CI Gate",\n      "go-build",/'
ci_verdict_expect_bite "the summary job renamed in the workflow" branch-protection "${SEC}" \
	's/^    name: Security Gate$/    name: Security Summary/'
ci_verdict_expect_bite "a review count back in the command" branch-protection "${BP}" \
	's/^  "required_pull_request_reviews": null,$/  "required_pull_request_reviews": {"required_approving_review_count": 1},/'

echo "--- history secret scan (M5) ---"
ci_verdict_expect_bite "the step softened" history-scan "${SEC}" \
	's/^( +)run: \.\/scripts\/check-gitleaks\.sh --history$/\1continue-on-error: true\n&/'
ci_verdict_expect_bite "the step removed" history-scan "${SEC}" \
	's/check-gitleaks\.sh --history$/check-gitleaks.sh/'
ci_verdict_expect_bite "a binary path nothing creates" history-scan "${SEC}" \
	's/^( +)run: \.\/scripts\/check-secrets-baseline\.sh$/\1run: \/tmp\/gitleaks git ./'
ci_verdict_expect_bite "the step made conditional" history-scan "${SEC}" \
	's/^( +)run: \.\/scripts\/check-gitleaks\.sh --history$/\1if: false\n&/'
ci_verdict_expect_bite "the scan's own test removed" history-scan "${SEC}" \
	'/test-check-gitleaks-history\.sh$/d;/The history scan.s verdicts hold/d'
ci_verdict_expect_bite "history not fetched" history-scan "${SEC}" \
	's/fetch-depth: 0   # full history — see note below/fetch-depth: 1/'

echo "--- bpf-linker (M22) ---"
ci_verdict_expect_bite "release.yml unpinned" bpf-linker ".github/workflows/release.yml" \
	's/cargo install bpf-linker@[0-9.]+ --locked/cargo install bpf-linker --no-default-features/'
ci_verdict_expect_bite "ebpf.yml without --locked" bpf-linker ".github/workflows/ebpf.yml" \
	's/(cargo install bpf-linker@[0-9.]+) --locked/\1/'
ci_verdict_expect_bite "the workflows disagree" bpf-linker ".github/workflows/ebpf.yml" \
	's/cargo install bpf-linker@[0-9.]+ --locked/cargo install bpf-linker@0.11.0 --locked/'

echo "--- steps that could not fail (L21) ---"
ci_verdict_expect_bite "the vuln gate reports only" trivy "${SEC}" \
	"s/^( +)exit-code: '1'\$/\1exit-code: '0'/"
ci_verdict_expect_bite "a scanner step with no exit-code" trivy "${SEC}" \
	"/^          exit-code: '0'\$/d"
ci_verdict_expect_bite "the vuln gate moved to sarif" trivy "${SEC}" \
	's/^( +)format: table$/\1format: sarif/'
ci_verdict_expect_bite "the vuln gate reads HIGH no more" trivy "${SEC}" \
	's/severity: CRITICAL,HIGH$/severity: CRITICAL/'
ci_verdict_expect_bite "the vuln gate skipping what has no fix" trivy "${SEC}" \
	's/^( +)severity: CRITICAL,HIGH$/&\n\1ignore-unfixed: true/'
ci_verdict_expect_bite "the vuln gate softened" trivy "${SEC}" \
	's/^( +)- name: Trivy vulnerability gate \(GATING\)$/&\n\1  continue-on-error: true/'
ci_verdict_expect_bite "the vuln gate switched off" trivy "${SEC}" \
	'/Trivy vulnerability gate \(GATING\)$/{n;s/if: always\(\)/if: false/}'
ci_verdict_expect_bite "the listener check switched off" auth-listeners "${SEC}" \
	's/^( +)run: \.\/scripts\/check-http-auth\.sh$/\1if: false\n&/'
ci_verdict_expect_bite "the listener check replaced by a note" auth-listeners "${SEC}" \
	's/run: \.\/scripts\/check-http-auth\.sh/run: echo manual review the servers/'

echo "--- tool fetches (L22) ---"
SBOM_WF=".github/workflows/sbom-audit.yml"
ci_verdict_expect_bite "@latest in a workflow" tool-fetch "${SEC}" \
	's/(govulncheck)@v[0-9.]+/\1@latest/'
ci_verdict_expect_bite "@latest behind a flag" tool-fetch "${SEC}" \
	's/go install (golang\.org\/x\/vuln\/cmd\/govulncheck)@v[0-9.]+/go install -v \1@latest/'
ci_verdict_expect_bite "@latest in the Makefile" tool-fetch "Makefile" \
	's/(go-licenses)@v[0-9.]+/\1@latest/'
ci_verdict_expect_bite "a bare cargo install" tool-fetch "${SEC}" \
	's/cargo install cargo-audit@[0-9.]+ --locked/cargo install cargo-audit/'
ci_verdict_expect_bite "cargo install without --locked" tool-fetch "${SEC}" \
	's/(cargo install cargo-audit@[0-9.]+) --locked/\1/'
ci_verdict_expect_bite "an install whose failure is swallowed" tool-fetch ".github/workflows/gpl-boundary.yml" \
	's/(cargo install cargo-license@[0-9.]+ --locked)/\1 || true/'
ci_verdict_expect_bite "two versions of one tool" tool-fetch "${SEC}" \
	's/(govulncheck)@v[0-9.]+/\1@v1.8.0/'
ci_verdict_expect_bite "an install script piped to a shell" tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/install.sh | sh -s -- -b /usr/local/bin#'
ci_verdict_expect_bite "a pip version that floats" tool-fetch ".github/workflows/raft-python.yml" \
	's/pytest==[0-9.]+/pytest==8.*/'
ci_verdict_expect_bite "pip upgraded to whatever is newest" tool-fetch ".github/workflows/raft-python.yml" \
	's/pip install pip==[0-9.]+/pip install --upgrade pip/'

echo "--- what stops a job before it scans anything ---"
ci_verdict_expect_bite "a target rustup cannot install" rust-target ".github/workflows/release.yml" \
	's/^( +)components: rust-src$/&\n\1targets: bpfel-unknown-none/'

echo "--- the meta-gate's shards ---"
SA=".github/workflows/static-analysis.yml"
ci_verdict_expect_bite "a shard dropped from the matrix" meta-gate "${SA}" \
	's/shard: \[1, 2, 3, 4, 5, 6, 7, 8\]/shard: [1, 2, 3, 4, 5, 6, 7]/'
ci_verdict_expect_bite "a denominator past the matrix" meta-gate "${SA}" \
	's#--shard \$\{\{ matrix\.shard \}\}/8#--shard ${{ matrix.shard }}/9#'
ci_verdict_expect_bite "a run that is not a share" meta-gate "${SA}" \
	's# --shard \$\{\{ matrix\.shard \}\}/8##'
ci_verdict_expect_bite "one shard cancelling the rest" meta-gate "${SA}" \
	'/^  meta-gate:$/,$s/fail-fast: false/fail-fast: true/'
ci_verdict_expect_bite "a push that skips the slow gates" meta-gate "${SA}" \
	's#^( +)\./scripts/check-gates-can-fail\.sh --shard#\1./scripts/check-gates-can-fail.sh --quick --shard#'
ci_verdict_expect_bite "a push that runs a share of nothing" meta-gate "${SA}" \
	's#\[ "\$\{\{ github\.event_name \}\}" = "push" \]#[ "${{ github.event_name }}" = "schedule" ]#'
ci_verdict_expect_bite "a step that may not run" meta-gate "${SA}" \
	"s/^( +)- name: Prove every gate bites\$/&\n\1  if: github.ref == 'refs\/heads\/main'/"
ci_verdict_expect_bite "a step whose failure is ignored" meta-gate "${SA}" \
	's/^( +)- name: Prove every gate bites$/&\n\1  continue-on-error: true/'
ci_verdict_expect_bite "a call whose failure is swallowed" meta-gate "${SA}" \
	's#(\./scripts/check-gates-can-fail\.sh .*)$#\1 || true#'
ci_verdict_expect_bite "a job that may not run" meta-gate "${SA}" \
	"s/^  meta-gate:\$/&\n    if: github.ref == 'refs\/heads\/main'/"
ci_verdict_expect_bite "a verdict job skipped by a failed shard" meta-gate "${SA}" \
	'/^  meta-gate-verdict:$/,$s/^    if: always\(\)$/    if: success()/'
ci_verdict_expect_bite "a verdict that ignores the shards" meta-gate "${SA}" \
	'/^  meta-gate-verdict:$/,$s/^( +)fail=1$/\1fail=0/'
ci_verdict_expect_bite "a verdict waiting on something else" meta-gate "${SA}" \
	'/^  meta-gate-verdict:$/,$s/^    needs: \[meta-gate\]$/    needs: [sealed-cask-verify]/'

echo "--- the jobs compliance evidence reads ---"
ci_verdict_expect_bite "the meta-gate verdict renamed" evidence-jobs "${SA}" \
	's/^    name: Gates can actually fail$/    name: Gates can actually fail (all shards)/'
ci_verdict_expect_bite "a catalog ref to a job that left" evidence-jobs "compliance/catalog/controls.yaml" \
	's#Static Analysis/Rust \(clippy\)#Static Analysis/Rust (gone)#'
ci_verdict_expect_bite "a register source for a job that left" evidence-jobs "compliance/findings/register.yaml" \
	's#github-job:Static Analysis/Gates can actually fail#github-job:Static Analysis/Gates gone#'

echo "--- paths a step names ---"
DOCKER_WF=".github/workflows/docker.yml"
ci_verdict_expect_bite "a script nothing tracks" workflow-paths "${SEC}" \
	's#^( +)run: \./scripts/check-well-lint\.sh$#\1run: ./scripts/check-well-lint-gone.sh#'
ci_verdict_expect_bite "a script reached through bash" workflow-paths ".github/workflows/static-analysis.yml" \
	's#bash tests/sealed-cask/round_trip_test\.sh#bash tests/sealed-cask/round_trip_gone.sh#'
ci_verdict_expect_bite "a script run directly without its mode" workflow-paths "${SEC}" \
	's#^( +)source scripts/lib/tool-pins\.sh$#\1scripts/lib/tool-pins.sh#'
for gone in "python3 raft/gone.py" "bash deploy/gone.sh" "./cmd/gone/run.sh" "../scripts/gone.sh" "./gone.sh"; do
	ci_verdict_expect_bite "a step running ${gone}" workflow-paths "${SA}" \
		"s#bash tests/sealed-cask/round_trip_test\\.sh#${gone}#"
done
ci_verdict_expect_bite "a Dockerfile docker build names" workflow-paths "${SA}" \
	's#bash tests/sealed-cask/round_trip_test\.sh#docker build -f docker/gone/Dockerfile .#'
ci_verdict_expect_bite "a second lockfile the cache key hashes" workflow-paths ".github/workflows/ebpf.yml" \
	"s#hashFiles\('ebpf/Cargo.lock'\)#hashFiles('ebpf/Cargo.lock', 'ebpf-gone/Cargo.lock')#"
ci_verdict_expect_bite "a working directory that left" workflow-paths ".github/workflows/ebpf.yml" \
	's#working-directory: crates/svc-token#working-directory: crates/svc-token-gone#'
ci_verdict_expect_bite "a lockfile the cache key hashes that left" workflow-paths ".github/workflows/ebpf.yml" \
	"s#hashFiles\('ebpf/Cargo.lock'\)#hashFiles('ebpf-gone/Cargo.lock')#"
ci_verdict_expect_bite "a Dockerfile that left" workflow-paths "${DOCKER_WF}" \
	's#file: \./Dockerfile#file: ./wotan/Dockerfile#'
ci_verdict_expect_bite "a build context that left" workflow-paths "${DOCKER_WF}" \
	's#context: \.$#context: ./unheaded#'
ci_verdict_expect_bite "a stage the Dockerfile lacks" workflow-paths "${DOCKER_WF}" \
	's#target: wotan#target: wotan-gone#'

echo "--- what docker.yml builds ---"
ci_verdict_expect_bite "the image gate reporting only" docker-gate "${DOCKER_WF}" \
	"0,/^          exit-code: '1'\$/s//          exit-code: '0'/"
ci_verdict_expect_bite "the image gate ignoring unfixed findings" docker-gate "${DOCKER_WF}" \
	"0,/^          exit-code: '1'\$/s//          exit-code: '1'\n          ignore-unfixed: true/"
ci_verdict_expect_bite "the image gate on CRITICAL alone" docker-gate "${DOCKER_WF}" \
	'/^          format: table$/{n;s/severity: CRITICAL,HIGH/severity: CRITICAL/}'
ci_verdict_expect_bite "the image gate allowed to fail" docker-gate "${DOCKER_WF}" \
	's/^(      - name: Trivy image gate)$/\1\n        continue-on-error: true/'
ci_verdict_expect_bite "arm64 back in a build" docker-images "${DOCKER_WF}" \
	's#platforms: linux/amd64$#platforms: linux/amd64,linux/arm64#'
ci_verdict_expect_bite "a build with no platform named" docker-images "${DOCKER_WF}" \
	'/platforms: linux\/amd64$/d'
ci_verdict_expect_bite "the scan reading a tag nothing built" docker-images "${DOCKER_WF}" \
	's#image-ref: (.*)/wotan:\$\{\{ github\.sha \}\}#image-ref: \1/wotan:sha-gone#'
ci_verdict_expect_bite "the scan's image never loaded" docker-images "${DOCKER_WF}" \
	'/^          load: true$/d'
ci_verdict_expect_bite "a pull request able to push" docker-images "${DOCKER_WF}" \
	'/- name: Push/{n;/if:/d}'
ci_verdict_expect_bite "trivy left to float" docker-images "${DOCKER_WF}" \
	'/^          version: \$\{\{ env\.TRIVY_PIN \}\}$/d'
ci_verdict_expect_bite "a job that pushes before it scans" docker-images "${DOCKER_WF}" \
	's/^( +)load: true$/\1push: true/'
ci_verdict_expect_bite "a service Dockerfile building a command that left" docker-services \
	"docker/services/shield/Dockerfile" 's#\./cmd/shield$#./cmd/shield-gone#'
ci_verdict_expect_bite "the Makefile naming a service with no Dockerfile" docker-services \
	"docker/Makefile" 's/^SERVICES := shield /SERVICES := shield gone /'
ci_verdict_expect_bite "a service Dockerfile the Makefile does not build" docker-services \
	"docker/Makefile" 's/^SERVICES := shield unheaded-daemon /SERVICES := shield /'

echo "--- downloads unpacked or run as they arrive ---"
ci_verdict_expect_bite "an archive unpacked as it downloads" tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/grype.tar.gz | tar xz#'
ci_verdict_expect_bite "wget unpacked as it downloads" tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1wget -qO- https://example.invalid/grype.tar.gz | tar xz#'
ci_verdict_expect_bite "the download and tar on two lines, by backslash" tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/grype.tar.gz \\\n\1  | tar xz#'
ci_verdict_expect_bite "the download and tar on two lines, by a trailing pipe" tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/grype.tar.gz |\n\1  tar xz#'
ci_verdict_expect_bite "wget piped to a shell" tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1wget -qO- https://example.invalid/install.sh | sh#'
ci_verdict_expect_bite 'curl piped to sudo -E bash' tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/i.sh | sudo -E bash -#'
ci_verdict_expect_bite 'curl piped to /bin/bash' tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/i.sh | /bin/bash#'
ci_verdict_expect_bite 'curl piped to env X=1 zsh' tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/i.sh | env X=1 zsh#'
ci_verdict_expect_bite 'curl piped to python3' tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/i.py | python3 -#'
ci_verdict_expect_bite 'sh -c "$(curl ...)"' tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1sh -c "$(curl -sSfL https://example.invalid/i.sh)"#'
ci_verdict_expect_bite 'bash <(curl ...)' tool-fetch "${SBOM_WF}" \
	's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1bash <(curl -sSfL https://example.invalid/i.sh)#'

echo "--- what passes: a download that a filter reads ---"
ci_verdict_fresh_copy
sed -i -E 's#^( +)\./scripts/ci-install-tools\.sh .* grype$#\1curl -sSfL https://example.invalid/a.json | python3 -c "import json"#' "${WORK}/tree/${SBOM_WF}"
if out="$(CI_VERDICTS_ROOT="${WORK}/tree" CI_VERDICTS_TREE="${REPO_ROOT}" "${GATE}" 2>&1)" || ! grep -q '^\[FAIL\] tool-fetch: .*piped to a shell' <<<"${out}"; then
	printf '  PASS  curl piped to python3 -c is a filter\n'
	PASSED=$((PASSED + 1))
else
	printf '  FAIL  curl piped to python3 -c is a filter\n%s\n' "${out}"
	FAILED=$((FAILED + 1))
fi

echo "--- a workflow no rule reads ---"
ci_verdict_fresh_copy
cp "${WORK}/tree/${SBOM_WF}" "${WORK}/tree/.github/workflows/unread.yaml"
rc=0
out="$(CI_VERDICTS_ROOT="${WORK}/tree" CI_VERDICTS_TREE="${REPO_ROOT}" "${GATE}" 2>&1)" || rc=$?
if [ "${rc}" -eq 1 ] && grep -q '^\[FAIL\] workflow-names: .*unread\.yaml' <<<"${out}"; then
	printf '  PASS  a .yaml workflow\n'
	PASSED=$((PASSED + 1))
else
	printf '  FAIL  a .yaml workflow (exit %s)\n%s\n' "${rc}" "${out}"
	FAILED=$((FAILED + 1))
fi

echo "--- no unattended apply (plan.yml and apply.yml deleted 2026-11-09) ---"
ci_verdict_expect_bite "an apply with -auto-approve in a workflow" no-auto-apply "${SEC}" \
	's#^( +run: )\./scripts/check-http-auth\.sh$#\1./scripts/check-http-auth.sh \&\& tofu apply -auto-approve#'

echo
echo "passed: ${PASSED}  failed: ${FAILED}"
[ "${FAILED}" -eq 0 ] || exit 1
echo "RESULT: PASS"
