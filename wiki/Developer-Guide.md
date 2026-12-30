# Developer Guide

The working rules for changing Unheaded code. The full guide is `CLAUDE.md` at the repo root; this page is the short form. Session workflow: [[Agent Operating Procedure|Agent-Operating-Procedure]]. Layout: [[Project Structure|Project-Structure]].

## Branches and commits

- Work on **`develop`**; batches are promoted to `staging`, then `main` (ADR-089). `main` is old: check `develop` before calling something "not done".
- Conventional Commits: `type(scope): subject`, a body that says what and why, and a `Co-Authored-By:` trailer when Claude helped. No slogans, sign-off mantras or marketing words in commit messages.
- Commits are GPG-signed. Claude commits; Stevie pushes.
- `make install-hooks` installs the pre-commit hook (gofmt + go vet on staged files) and the commit-msg hook, which adds a `Task: <guid>` trailer when you state a Kanban card ([[Service-Kanban-App]], "What the GUID is for").

## Build and test

```bash
make build            # Go binaries          make ebpf          # eBPF workspace (Rust/Aya)
make test             # everything           make test-go / test-rust / test-e2e
make lint fmt         # linters, formatters  make ci-local      # the CI pipeline, locally
make ci-security      # gosec + govulncheck + GPL boundary
make dev              # compose dev stack    make deploy        # build, test, compose up, health check
make test-e2e-live    # Wotan, the issuer, timeguru and the board, built and run together (docker)
make ebpf-monad-cpu-ascend   # UPC CPU with the ASCEND-LINUX opcodes (needed for the xv6 kernel)
```

`make test-e2e-live` (`tests/e2e/live`, build tag `live_e2e`) starts the four programs on free loopback ports beside a PostgreSQL container of its own, and stops and restarts each of them. It takes about a minute, and ends itself after 8. It refuses any address, file or container that is not its own, so it is safe beside a running deployment. Two variables change where it works: `LIVE_E2E_DIR`, the directory its files go under (default: the system's temporary directory; about 200 MB), and `LIVE_E2E_POSTGRES_IMAGE` (default: the Well's image). A test killed with SIGKILL leaves its directory `live-e2e-*` and a container that stops by itself within 10 minutes; `docker container prune --filter label=live-e2e` removes the container.

Toolchain pins follow `go.mod` and latest releases everywhere (Docker and CI in sync).

## Every service

- `GET /health`, `GET /ready`, `GET /metrics`, `/api/v1/*`; register with discovery on start; shut down cleanly on context cancel.
- Prometheus metrics with the `unheaded_` prefix (`unheaded_http_requests_total`, `unheaded_http_request_duration_seconds`, …); structured JSON logs with zerolog, `trace_id` on every line.
- Readiness is also a gauge (ADR-116). `httputil.NewServiceMetrics(name).Instrument(mux, h)` asks the mux's own `GET /ready` in process and exports `unheaded_service_ready{service}` (1 on a 200, 0 on anything else, on no answer within the timeout and on a panic) and `unheaded_service_ready_checked_timestamp_seconds{service}`. A scrape reads the last verdict and never waits. Both series are absent while nothing is known: no `/ready` route on the mux, no check yet, a verdict older than two rounds. The check starts with the first request the service answers, and its request is in no counter and no access log. So `/ready` must only read, answer inside the timeout, and need no token, and the mux handed to `Instrument` must hold the real `/ready` handler: a mux kept only for path labels, with `/ready` under some other handler, makes the gauge say what that handler answers (cmd/zhen-app had one). A program that does not call `Instrument` starts the same check with `httputil.WatchReady(ctx, name, registry, probe)`; `httputil.MuxReady(mux)` is the probe for one that has a `/ready` route. [[Expectations]], "ready", lists what each program's gauge says.

| Setting | Default | |
|---|---|---|
| `READY_CHECK_INTERVAL` | `15s` | how often a program asks its own `/ready`, from `1s` to `2m`; the first check comes one interval after the first request served |
| `READY_CHECK_TIMEOUT` | `5s` | how long one answer may take before the program counts as not ready, from `1s` to `1m` |
| `READY_ASK_TIMEOUT` | `1s` | how long a `/ready` waits for the one thing it asks outside the program, from `100ms` to `10s`; keep it under `READY_CHECK_TIMEOUT` |
| `READY_ASK_KEEP` | `5s` | how long that answer is kept for every caller, up to `1m`; `0s` keeps none |

Either of the first two set to something that is no duration, or outside its bounds, stops the program before it listens: one line on stderr with the service, the variable and its value (`wotan: READY_CHECK_INTERVAL="6h": want a duration from 1s to 2m, such as 15s; refusing to start`) and status 1. It is never replaced by the default. The bounds keep a healthy verdict under three minutes old, inside the five that `ready_max_silence` allows. A program that opens a store or a bus before it builds its handler calls `httputil.RequireReadySettings(name)` first (kanban-app does).

**What a `/ready` asks.** Whether the program can do its own work now, and nothing that it can work without: a 503 for a dependency's sake takes away what still serves. A yes must not latch. What is already known inside the program is read from a value, with no lock the work holds. What has to be asked outside it (the Well, a journal on disk) goes through `httputil.NewReadyAsk(service, what, ask)`: it ends in time whatever is asked, one question serves every caller of the next few seconds, and a hang holds one goroutine. The error's text goes to the log and never into the answer, which is open to anyone. An unusable `READY_ASK_*` stops the program. `/health` stays "the process answers": it is what a container is judged by.

The check of a service behind `Instrument` ends when the server that answered is shut down (`http.Server.Shutdown`): its goroutine returns and both series go. A server that is closed without `Shutdown`, and a handler called with no server (a test's recorder), end it with the process. The checked-at time is the verdict's, not the scrape's, so a reader outside the program can see a gauge that is no longer checked: the registry row `west/series/readiness-checked` owes it to be under five minutes old.
- Talk to other services through Wotan (gRPC first, HTTP fallback, `pkg/transport`); subscribe to `alerts.critical` ([[Fae Chamber Contracts|Fae-Chamber-Contracts]]).
- Ports come from `pkg/ports` ([[Port Registry|Port-Registry]]).

## Security

- All input is hostile: validate, bound sizes, handle every error, honour context cancellation.
- No code path may read user data; nothing may weaken isolation or skip hardening. Any of these blocks a PR.
- **No credentials in the repo**, ever: read from the environment with a fail-loud guard, never a default. gitleaks + a shrink-only baseline enforce it.
- Containers and units: least capabilities, `NoNewPrivileges`, read-only filesystem, seccomp, a dedicated nologin user.
- TLS 1.3 for external traffic; The Well accepts TLS only.

## CI gates

Workflows in `.github/workflows/` (ci, security, static-analysis, ebpf, gpl-boundary, sbom, timeline-drift-guard, …), every action pinned to a SHA. Gate scripts in `scripts/check-*.sh`, including: gosec rule-ID ratchet, secrets baseline, eBPF programs load through the verifier, compose hardening, systemd units, Prometheus rules, Well migrations and schema lint, actions pinned, and a check that each gate can actually fail.

Gates not described on another page (security-tool gates: [[Security]]; eBPF gates: [[eBPF Programs|eBPF-Programs]]; crypto gates: [[Post-Quantum-Key-Exchange]]). A ratchet's baseline lives in `docs/policy/` and is written only by the gate's own `--update`:

| Script | Fails when |
|---|---|
| `check-actions-pinned.sh` | a GitHub Action is not pinned to a full commit SHA (ADR-095) |
| `check-cargo-locked.sh` | a cargo command that resolves dependencies (build, test, check, clippy, run, bench, doc, rustc) in a Makefile or workflow lacks `--locked` |
| `check-ci-verdicts.sh` | a workflow verdict reports more than its step checked; shell verdicts run against fixture results |
| `check-clippy.sh` | clippy finds something in any Rust workspace (roots found by `Cargo.lock`; bare-metal workspaces without `--all-targets`) |
| `check-compose-bind-nesting.sh` | a bind mount in any compose file sits inside another's mountpoint (ADR-091) |
| `check-dep-staleness.sh` | a direct Go module's latest release is over 24 months old with no row in `docs/policy/dependency-watch.md`, or over 36 months with no findings-register entry; runs `cmd/depaudit`, needs the module proxy |
| `check-evidence-pack.sh` | `yggdrasil-evidence` accepts a tampered fixture pack or refuses a valid one (ADR-105) |
| `check-forwarded-headers.sh` | a non-test Go file other than `pkg/httputil/clientaddr.go` names a forwarding header and has no row in `docs/policy/forwarded-headers-baseline.txt`, or a row is stale; shrink-only by the count in the script |
| `check-go-env.sh` | `GOFLAGS=-mod=readonly`, `GOSUMDB` or `GOTOOLCHAIN` differ from go.mod in the Makefile or `ci.yml` |
| `check-http-auth.sh` | an HTTP listener's package does not use `pkg/auth` and the file is not in `docs/policy/http-auth-baseline.txt` |
| `check-http-timeouts.sh` | an `http.Server` literal lacks `ReadHeaderTimeout`, or a server is made without one (`http.ListenAndServe`, `http.Serve`, `new(http.Server)`) |
| `check-image-digests.sh` | a third-party compose image has no `@sha256:` digest and is not in `docs/policy/image-digest-baseline.txt` (shrink-only) |
| `check-image-drift.sh` | a host check: a running compose container's image differs from its pin, or a container has no service in the files any more (ADR-117) |
| `check-json-responses.sh` | a handler encodes JSON straight to its ResponseWriter instead of `httputil.WriteJSON` |
| `check-log-levels.sh` | a program under `cmd/` or `services/` that logs does not take `LOG_LEVEL` (`logger.MustStart`), a file sets a level of its own, a row of `docs/policy/log-level-exempt.txt` is stale, or the count of plain `log.Print` calls differs from the one in the script |
| `check-log-sources.sh` | a unit, compose service or host has no entry in `config/logging/sources.yaml`, or the file does not validate (the tests in `pkg/logsources`) |
| `check-expectations.sh` | a unit, timer, container, scrape job, scheduled workflow, page, listener, backup or generated document has no row in `config/monitoring/expectations.yaml`, a row names nothing in the tree, or the file does not validate ([[Expectations]]) |
| `check-manifest-yaml.sh` | a tracked YAML manifest does not parse |
| `check-mod-integrity.sh` | `go mod verify` fails, or a build rewrote `go.mod`, `go.sum` or a `Cargo.lock` |
| `check-module-binds.sh` | a module's unit listens where the public side of a host can reach it (ADR-149; rule in `scripts/lib/module_binds.py`, shared with the live guard) |
| `check-netip.sh` | the count of `net.IP` / `net.ParseIP` in non-test Go differs from `docs/policy/netip-baseline.txt` (`--update` only lowers it) |
| `check-no-client-golang.sh` | anything imports `prometheus/client_golang` again (ADR-094) |
| `check-nosec-ratchet.sh` | a file has more `#nosec` / `//gosec:disable` than `docs/security/nosec-baseline.txt` allows |
| `check-python-syntax.sh` | a tracked `.py` file does not parse |
| `check-ruff.sh` | ruff finds something outside the exclusions it lists by rule ID (ADR-073) |
| `check-sbom-trend.sh` | the Go, Rust or Python component count, counted live from lock data, is above `docs/policy/sbom-count-baseline.txt` |
| `check-test-scripts-run.sh` | a `test-*.sh` is run by no workflow (calls followed through scripts, Makefile targets and the meta-gate's registry) and has no `by hand, because ...` row in `docs/policy/test-scripts-by-hand.tsv`, or a row there is stale |
| `check-tmp-log-baseline.sh` | a log path under `/tmp` is added (ADR-092; `docs/policy/tmp-log-baseline.txt`, shrink-only) |
| `check-trivy-misconfig.sh` | trivy's IaC findings per (rule, file) differ from `docs/policy/trivy-misconfig-baseline.tsv` |
| `check-unit-flags.sh` | a unit's `ExecStart=` passes a flag its binary does not declare, or a binary with a relative default path has no `WorkingDirectory=` its `StateDirectory=` owns |
| `check-usage-errors.sh` | a Go binary answers an unknown option other than the ADR-111 way (one line, the `--help` hint, exit 2) |
| `check-version-flag.sh` | a Go binary does not answer `--version` as `NAME (unheaded) VERSION` with a real version |
| `check-well-lint.sh` | `scripts/well/well_lint.py` finds more per (rule, file) than `docs/policy/well-lint-baseline.tsv` |
| `check-well-migrations.sh` | a numbered file in `db/migrations` is neither applied nor skipped by `MANIFEST`, a named file is missing, or one uses a psql meta-command (ADR-101) |

## Developer scripts

| Script | What |
|---|---|
| `scripts/build.sh [DIR]` | Builds the Go binaries with version metadata |
| `scripts/pre-commit.sh` | An older stand-alone pre-commit hook (go vet, go build). `make install-hooks` links `scripts/git-hooks/pre-commit` (gofmt + go vet on staged files) and `post-commit` instead |
| `scripts/clean-artifacts.sh` | Dry run by default; `--nuke` removes ignored and generated files: `target/`, `bin/`, caches, fuzz corpora. Never a key, certificate, `.env`, database, model or this host's settings, ignored or not (`KEEP` in the script) |
| `scripts/coverage-trend.sh [coverage.out]` | Appends total Go coverage to a CSV |
| `scripts/dep-diff.sh go\|rust NAME OLD NEW` | Prints what changed between two versions of a dependency, for the reviewer of a bump (`docs/policy/dependency-watch.md`); not a gate |
| `scripts/ci-python-lock.sh [DIR]` | Resolves `requirements.in` into a hash-pinned `requirements.txt` with uv inside a throwaway container (default `.github/ci-python`) |
| `scripts/gen-man.sh [--write]` | Checks, or with `--write` regenerates, `man/` from each Go binary's `--man` (`make man`); one that has not answered after `MAN_TIMEOUT` (20) seconds counts as not answering |
| `scripts/live-path-inventory.sh --report` | Writes `docs/LIVE-PATHS.md`: every binary by the strongest evidence that something runs it (ADR-093) |
| `scripts/sweep/unreached-evidence.sh LIST` | One TSV row of evidence per Go package no binary imports (ADR-090 input); read-only |
| `scripts/sweep-ledger-step1.py [--apply]` | ADR-090 sweep step 1: marks generated and vendored files `SKIPPED` in the file ledger; dry run by default |
| `scripts/sweep-ledger-sync.py [--apply]` | Brings the ADR-090 file ledger level with the tree: a removed file is marked `DELETED` with its commit, a new source file is added `PENDING`, a judged row is never changed. Run it at the start of a sweep session, before `sweep-ledger-step1.py`; dry run by default |
| `scripts/relicense-mit-to-gpl.sh [--apply]` | Rewrites MIT licence headers to GPL-3.0-or-later (decision 12, 2026-10-27); dry run by default, refuses pending tracked changes |
| `scripts/kingdom-health.sh` | `make health`: the ADR-073 lint ratchet, vulnerability scans, tests, branch hygiene and doc drift in one read-only run with a PASS/FAIL summary |
| `scripts/qa-smoke.sh` | Measures the running dev stack against the demo baseline (the staging ladder's bar); exit 1 on a regression |
| `scripts/wait-for-healthy.sh [--timeout S]` | Polls every service until all answer or time runs out. `UNHEADED_HEALTH_CA` (`configs/certs/dev/ca.pem`): the CA of the https ones; `TRAEFIK_HTTP_PORT` (80) as compose has it; `UNHEADED_HEALTH_RETRIES` (30), `UNHEADED_HEALTH_INTERVAL` (2 s) |
| `scripts/demo-kanban.sh` | Starts `bin/kanban-app` on `KANBAN_PORT` (20001) for a demo |
| `scripts/verdicts-record.sh` | Records hypothesis verdicts after QA testing to `/var/lib/unheaded/verdicts/<date>.json` and `VERDICTS.md` |
| `scripts/drift-detect.sh` | Runs `terragrunt plan -detailed-exitcode` on each deployed OpenTofu layer (`deploy/tofu`): exit 0 clean, 2 drift, 1 error ([[IaC-Backends]]) |
| `scripts/vault-to-runway.py` | Model tiering between an HDD archive and an NVMe cache: purges the least recently used models when the NVMe passes a threshold |

## Testing

`pkg/testport` gives a test an address where nobody listens (`Unheard`), or where a server comes up later (`Hold`, `Server`), and holds the port until the test ends; a port that is only freed is soon some other test's server.

`scripts/well/lib/throwaway.sh` starts, awaits and removes the throwaway PostgreSQL of most `scripts/well/test-*.sh`; its header says how to use it.

Tests first. 80%+ coverage, 100% on core packages; `go test -race`; fuzz parsers (LICH harnesses, [[LICH-Campaigns]]). Claims of training "descent" need a held-out eval set.

## Docs

A change isn't done until the docs agree with it: CLAUDE.md, `docs/`, `references/timeline.md`, this wiki, README, `LICENSES/THIRD_PARTY.md`. Plans and lab notebooks live in the repo.

---

> **Source:** [CLAUDE.md](../CLAUDE.md) · `Makefile` · `.github/workflows/`
