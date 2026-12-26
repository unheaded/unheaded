#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
# ci-local.sh - Run the full CI pipeline locally
# Part of Unheaded S77 Phase 3: SBOM + CI/CD Fortress
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${REPO_ROOT}"

PASS=0
FAIL=0
SKIP=0
RESULTS=()

run_step() {
    local name="$1"
    shift
    echo ""
    echo "================================================================"
    echo "  STEP: ${name}"
    echo "================================================================"
    if "$@"; then
        PASS=$((PASS + 1))
        RESULTS+=("PASS  ${name}")
        echo "--- ${name}: PASS ---"
    else
        FAIL=$((FAIL + 1))
        RESULTS+=("FAIL  ${name}")
        echo "--- ${name}: FAIL ---"
    fi
}

skip_step() {
    local name="$1"
    local reason="$2"
    SKIP=$((SKIP + 1))
    RESULTS+=("SKIP  ${name} (${reason})")
    echo "--- ${name}: SKIP (${reason}) ---"
}

echo "========================================"
echo "  Unheaded Local CI Pipeline"
echo "  Started: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "========================================"

# 1. Go Build
run_step "Go Build" go build ./...

# 2. Go Test (with race detector)
run_step "Go Test (-race)" go test ./... -race -count=1 -timeout 300s

# 2a. All twelve SLH-DSA parameter sets, without -race (as in ci.yml).
run_step "SLH-DSA, all twelve parameter sets" bash -c '
    out=$(PQC_SLOW=1 go test -count=1 -timeout 120s ./pkg/crypto/pqc/ -run "^TestSLHDSAAllParameterSets\$" -v) || { echo "$out"; exit 1; }
    ! grep -q -- "--- SKIP" <<<"$out" && [ "$(grep -c -- "--- PASS: TestSLHDSAAllParameterSets/" <<<"$out")" -eq 12 ]
'

# 2a'. The mailer's simulation, its whole sample, without -race (as in ci.yml).
run_step "Alert mailer simulation" bash -c '
    out=$(go test -count=1 -timeout 120s ./cmd/alert-mailer/ -run "^(TestTheSimulationOverAllStates|TestOneDigestADayBetweenTwoMailers|TestEveryTouchIsToldByAnAlertmanagerThatKeepsItsLog)\$" -v) || { tail -40 <<<"$out"; exit 1; }
    ! grep -q -- "--- SKIP" <<<"$out" && [ "$(grep -cE -- "^--- PASS: Test(TheSimulationOverAllStates|OneDigestADayBetweenTwoMailers|EveryTouchIsToldByAnAlertmanagerThatKeepsItsLog) " <<<"$out")" -eq 3 ]
'

# 2b. Tests behind the usersystemd tag drive the real run_check sandbox through
# systemd-run --user. GitHub's runners have no user session, so west is the
# only place they run. Packages are found by tag, so a new file is picked up.
mapfile -t USERSYSTEMD_PKGS < <(git grep -l '^//go:build usersystemd' -- '*.go' | xargs -r -n1 dirname | sort -u | sed 's|^|./|')
if [ "${#USERSYSTEMD_PKGS[@]}" -eq 0 ]; then
    skip_step "Go Test (usersystemd)" "no file carries the tag"
elif ! systemd-run --user --wait --quiet true 2>/dev/null; then
    skip_step "Go Test (usersystemd)" "no user systemd session"
else
    run_step "Go Test (usersystemd)" go test -tags usersystemd -race -count=1 -timeout 300s "${USERSYSTEMD_PKGS[@]}"
fi
# zhen-eval's sandbox runner on a real fixture, gated by env var not tag.
if systemd-run --user --wait --quiet true 2>/dev/null; then
    run_step "zhen-eval sandbox runner (user systemd)" env ZHEN_EVAL_SANDBOX_TEST=1 \
        go test -race -count=1 -timeout 300s ./cmd/zhen-eval/ -run '^TestSandboxRunner_RealFixtureSolution$'
else
    skip_step "zhen-eval sandbox runner (user systemd)" "no user systemd session"
fi
# author-runbook.sh end to end (fake llama-server and Claude review, real
# run_check sandbox). The sandbox hides /tmp and /var/tmp, so python3 must
# resolve outside them; a pytest from a venv there is fine.
if ! systemd-run --user --wait --quiet true 2>/dev/null; then
    skip_step "two-brains runbook authoring (user systemd)" "no user systemd session"
elif ! command -v pytest >/dev/null; then
    skip_step "two-brains runbook authoring (user systemd)" "pytest not on PATH"
else
    run_step "two-brains runbook authoring (user systemd)" \
        pytest scripts/two-brains/test_author_runbook.py -q -rfE -p no:cacheprovider
fi
# Lich's confinement (unshare -r -n -m --pid): no egress, rlimits, read-only
# root, teardown. Gated by LICH_BAREMETAL; Ubuntu runners may refuse an
# unprivileged user namespace, so this runs where the probe answers.
if unshare -r -n true 2>/dev/null; then
    run_step "Lich sandbox confinement (user namespaces)" env LICH_BAREMETAL=1 \
        go test -race -count=1 -timeout 300s ./pkg/lichtools/ ./cmd/lich-mcp/ -run 'Netns|Sandbox'
else
    skip_step "Lich sandbox confinement (user namespaces)" "unprivileged user namespaces refused"
fi

# 3. Go Vet
run_step "Go Vet" go vet ./...

# 4. SPDX Header Check
run_step "SPDX Headers" bash -c '
    missing=$(find . -name "*.go" -not -path "./.git/*" -not -path "./vendor/*" \
        -exec grep -L "SPDX-License-Identifier" {} + 2>/dev/null | head -20)
    if [ -n "$missing" ]; then
        echo "Files missing SPDX-License-Identifier:"
        echo "$missing"
        exit 1
    fi
'

# 5. Rust Check + Build across all kingdom workspaces.
#    Pre-2026-05-08: only crates/monad-mbc was wired (cmd/waf had AI-slop
#    parse blockers). After commits 2b055608 + ac73e8e7 closed the cmd/waf
#    raw-string + hyper API drift, the workspace is buildable; extend CI
#    coverage so future regressions are caught before they accumulate.
RUST_WORKSPACES=(
    crates/monad-mbc
    crates/zhend
    cmd/ebpf-loader
)
if command -v cargo &>/dev/null; then
    for ws in "${RUST_WORKSPACES[@]}"; do
        if [ -f "${ws}/Cargo.toml" ]; then
            run_step "Rust Check (${ws})" cargo check --manifest-path "${ws}/Cargo.toml"
        else
            skip_step "Rust Check (${ws})" "Cargo.toml not present"
        fi
    done
    # Run tests on a curated subset (faster CI; the full sweep runs in GitHub Actions).
    for ws in crates/monad-mbc crates/zhend; do
        if [ -f "${ws}/Cargo.toml" ]; then
            run_step "Rust Test (${ws})" cargo test --manifest-path "${ws}/Cargo.toml" --release
        fi
    done
    # Each loader's refusal of an object a non-root user could write.
    for ws in cmd/ebpf-collector cmd/ebpf-load-check cmd/ebpf-loader cmd/upc-bootctl; do
        run_step "Rust Test (${ws})" cargo test --locked --manifest-path "${ws}/Cargo.toml"
    done
else
    skip_step "Rust Check" "cargo not installed"
fi

# 6. gosec: the pinned build CI uses (tools/gosec; see tools/gosec/README.md)
GOSEC_BIN="$(mktemp -d)/gosec"
if go -C tools/gosec build -o "$GOSEC_BIN" github.com/securego/gosec/v2/cmd/gosec 2>/dev/null; then
    run_step "gosec" "$GOSEC_BIN" -quiet ./...
else
    skip_step "gosec" "could not build tools/gosec"
fi

# 7. govulncheck (optional)
if command -v govulncheck &>/dev/null; then
    run_step "govulncheck" govulncheck ./...
else
    skip_step "govulncheck" "not installed; run: go install golang.org/x/vuln/cmd/govulncheck@v1.9.0"
fi

# 8. SBOM generation (optional, requires make)
if command -v make &>/dev/null && grep -q '^sbom:' Makefile 2>/dev/null; then
    run_step "SBOM Generation" make sbom
else
    skip_step "SBOM Generation" "make or sbom target not available"
fi

# 9. GPL Boundary Verification
if [ -x scripts/verify-gpl-boundary.sh ]; then
    run_step "GPL Boundary Check" scripts/verify-gpl-boundary.sh
else
    skip_step "GPL Boundary Check" "scripts/verify-gpl-boundary.sh not found or not executable"
fi

# 10. haproxy configs parse (S-CLEAN-SLATE M-035)
if command -v docker &>/dev/null && docker info &>/dev/null; then
    run_step "haproxy configs" scripts/check-haproxy-cfg.sh
elif command -v haproxy &>/dev/null; then
    run_step "haproxy configs (host binary only)" env HAPROXY_CHECK_SKIP_IMAGE=1 scripts/check-haproxy-cfg.sh
else
    skip_step "haproxy configs" "neither docker nor haproxy installed"
fi

# 11. SLOs as data (S-WELL-SPRING Phase 3): the Well suite on a throwaway
#     server, then the drift leg against the live Well when WELL_DB is set
#     (WELL_DB=unheaded_ops WELL_PASSWORD=<ops_writer's, from .env>; read
#     only: -check never writes).
if command -v docker &>/dev/null && docker info &>/dev/null; then
    run_step "SLO definitions (throwaway Well)" scripts/well/test-slo-definitions.sh
else
    skip_step "SLO definitions (throwaway Well)" "docker not available"
fi
if [ -n "${WELL_DB:-}" ]; then
    run_step "alert policy vs the live Well" go run ./cmd/alert-policy -check
else
    skip_step "alert policy vs the live Well" "set WELL_DB and WELL_PASSWORD (ops_writer) on west"
fi

# 11b. Retention (S-WELL-SPRING Phase 4): migrations 042/043 and
#      cmd/well-retention on a throwaway server; never the live Well.
if command -v docker &>/dev/null && docker info &>/dev/null; then
    run_step "retention job (throwaway Well)" scripts/well/test-retention.sh
    run_step "audit chain (throwaway Well)" scripts/well/test-audit-chain.sh
    run_step "audit stream (throwaway Well)" scripts/well/test-audit-stream.sh
    run_step "health transitions by month (throwaway Well)" scripts/well/test-health-partitions.sh
    run_step "health bridge (throwaway Well)" scripts/well/test-health-bridge.sh
    run_step "llm-requests (throwaway Well)" scripts/well/test-llm-requests.sh
    run_step "deploy-journal (throwaway Well)" scripts/well/test-deploy-journal.sh
    run_step "zhen-agent-runs (throwaway Well)" scripts/well/test-zhen-agent-runs.sh
    run_step "zhen-captures (throwaway Well)" scripts/well/test-zhen-captures.sh
    run_step "zhen-confirm (throwaway Well)" scripts/well/test-zhen-confirm.sh
    run_step "zhen-conversations (throwaway Well)" scripts/well/test-zhen-conversations.sh
    run_step "zhen-app (throwaway Well)" scripts/well/test-zhen-app.sh
    run_step "board-writers (throwaway Well)" scripts/well/test-board-writers.sh
    run_step "zhen-database (throwaway Well)" scripts/well/test-zhen-database.sh
    run_step "identity (throwaway Well)" scripts/well/test-identity.sh
    run_step "pq-groups (throwaway Well)" scripts/well/test-pq-groups.sh
    run_step "tyrin-audit (throwaway Well)" scripts/well/test-tyrin-audit.sh
    run_step "programs together (throwaway Well)" make --no-print-directory test-e2e-live
else
    skip_step "retention job (throwaway Well)" "docker not available"
    skip_step "audit chain (throwaway Well)" "docker not available"
    skip_step "audit stream (throwaway Well)" "docker not available"
    skip_step "health transitions by month (throwaway Well)" "docker not available"
    skip_step "health bridge (throwaway Well)" "docker not available"
    skip_step "llm-requests (throwaway Well)" "docker not available"
    skip_step "deploy-journal (throwaway Well)" "docker not available"
    skip_step "zhen-agent-runs (throwaway Well)" "docker not available"
    skip_step "zhen-captures (throwaway Well)" "docker not available"
    skip_step "zhen-confirm (throwaway Well)" "docker not available"
    skip_step "zhen-conversations (throwaway Well)" "docker not available"
    skip_step "zhen-app (throwaway Well)" "docker not available"
    skip_step "board-writers (throwaway Well)" "docker not available"
    skip_step "zhen-database (throwaway Well)" "docker not available"
    skip_step "identity (throwaway Well)" "docker not available"
    skip_step "pq-groups (throwaway Well)" "docker not available"
    skip_step "tyrin-audit (throwaway Well)" "docker not available"
    skip_step "programs together (throwaway Well)" "docker not available"
fi

# 11b-2. Log store table (S-E1-LIVE Step 279): migration 048 on a throwaway
#      server; never the live Well.
if command -v docker &>/dev/null && docker info &>/dev/null; then
    run_step "log store table (throwaway Well)" scripts/well/test-log-events.sh --go
else
    skip_step "log store table (throwaway Well)" "docker not available"
fi

# 11b-3. The log store reading's time budget (S-LOG-WEEK-2 Phase 1) against a
#      real psql and server: a run past the budget is cut and not counted.
if command -v docker &>/dev/null && docker info &>/dev/null; then
    run_step "log store reading budget (throwaway Well)" scripts/well/test-logstore-budget.sh
else
    skip_step "log store reading budget (throwaway Well)" "docker not available"
fi

# 11c. eBPF verifier-instruction ratchet (ADR-012; S-TRUE-WIRE Phase 7):
#      loads every program (root) and compares the kernel's verified counts
#      with docs/policy/ebpf-insns-baseline.tsv. Its baseline is west's
#      kernel; elsewhere it exits 2 (not comparable), which fails this step.
if [ "$(id -u)" -eq 0 ] || sudo -n true 2>/dev/null; then
    run_step "eBPF verified-instruction ratchet" scripts/check-ebpf-insns.sh
    # The ratchet just built the objects; the Go tests that skip unless root
    # (tests/hopchecks, heimdall-daemon, protocol-api, ...) load them.
    run_step "Go tests that need root" scripts/test-go-root.sh
    run_step "Decoy machines in a real kernel (ADR-154)" scripts/test-honeypot-personas.sh
else
    skip_step "eBPF verified-instruction ratchet" "needs root or passwordless sudo to load programs"
    skip_step "Go tests that need root" "needs root or passwordless sudo"
    skip_step "Decoy machines in a real kernel (ADR-154)" "needs root or passwordless sudo"
fi

# 12. Perf regression (west only, needs the running stack; M-089).
#     Opt-in: it publishes to Wotan (bench.perf.packet only) and holds
#     1000 req/s against -health for 60 s, so a casual run never loads the
#     stack. container-start is not run here (it creates LXD instances).
run_step "perf regression gate (fixtures)" scripts/test-check-perf-regression.sh
if [ "${CI_LOCAL_PERF:-0}" != "1" ]; then
    skip_step "perf regression (live)" "set CI_LOCAL_PERF=1 on west with the stack up"
elif [ ! -r docs/policy/perf-baseline.json ]; then
    skip_step "perf regression (live)" "no docs/policy/perf-baseline.json yet (S-WELL-SPRING Step 225)"
else
    PERF_REPORT="$(mktemp --suffix=.json)"
    run_step "perf regression (live)" bash -c '
        go run ./cmd/perf-benchmark -scenario e2e-trace,http-load,http3 -iterations 200 -duration 60s -output "$1" &&
        scripts/check-perf-regression.sh "$1"
    ' _ "${PERF_REPORT}"
    rm -f "${PERF_REPORT}"
fi

# 13. The log store reading (S-LOG-WEEK-2, ADR-147 decision 5) against stub
#     sudo, docker and curl: no container, no store.
run_step "log store reading (stubs)" scripts/test-logstore-measure.sh

# 14. The monitoring scripts against fakes of docker, systemctl, curl and ssh
#     (ADR-116): no root, no container, no host. test-alert-path.sh is not
#     among them: it starts containers, and security.yml runs it.
for t in boot-event host-state-textfile planned-stop user-units-textfile ci-status-textfile daily-report expect-report; do
    run_step "monitoring script ${t} (fakes)" "scripts/monitoring/test-${t}.sh"
done

# 15. No test script that nobody runs, and the script tests of
#     static-analysis.yml's test-scripts job (fixtures and stubs).
run_step "test scripts are run" scripts/check-test-scripts-run.sh
for t in test-check-test-scripts-run test-check-compose-pids test-check-host-settings test-check-unit-flags \
    test-fetch-tool test-generate-sbom test-gpl-boundary-classifier wireguard/test-rotate-psk test-lab-netns; do
    run_step "script test ${t}" "scripts/${t}.sh"
done
run_step "git hooks (throwaway repositories)" make test-hooks

# Summary
echo ""
echo "========================================"
echo "  Local CI Summary"
echo "  Finished: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "========================================"
echo ""
for r in "${RESULTS[@]}"; do
    echo "  ${r}"
done
echo ""
echo "  Passed: ${PASS}  Failed: ${FAIL}  Skipped: ${SKIP}"
echo "========================================"

if [ "${FAIL}" -gt 0 ]; then
    echo ""
    echo "CI FAILED - ${FAIL} step(s) did not pass."
    exit 1
fi

echo ""
echo "CI PASSED - all executed steps succeeded."
exit 0
