# Security Overview

## Principles

### NIST 800-207 Zero Trust Architecture

The foundational security principle of the Unheaded Kingdom: **NIST 800-207 Zero Trust Architecture** is enforced architecturally, not by policy. User applications ("the head") are isolated by design -- they communicate only through the gateway and never have access to infrastructure internals.

**Isolation enforcement:**
- User containers cannot subscribe to Wotan infrastructure topics
- User network traffic is firewalled from the internal service mesh (10.10.10.0/24)
- eBPF traces are read-only from user perspective (observability data flows outward, never inward)
- No shared storage between user and infrastructure containers
- User apps talk to the gateway; the gateway talks to services; services talk to Wotan

### Default Deny

Every container starts with all ports closed and all capabilities dropped. Access is explicitly granted:

```nix
networking.firewall = {
  enable = true;
  allowedTCPPorts = [ ]; # Explicit allow only
  extraCommands = ''
    iptables -A INPUT -s 10.10.10.0/24 -j ACCEPT
    iptables -A INPUT -j DROP
  '';
};
```

**Hosts today (2026-10-30): not default deny.** On west and east the input policy is ACCEPT in every layer. Finding `firewall-inbound-deny` (high, both hosts, `compliance/findings/register.yaml`) is open. The rulesets are `deploy/nftables/{west,east}.nft`, applied with `scripts/host/nft-apply-confirm.sh` (rollback armed first), attended only. Their forward-path gap (LXD containers reach east as west) is fixed before apply. Only the chaos-controller is guarded so far ([[Chaos Engineering|Chaos-Engineering]]). The read-only IOC sweep of Pi-hole, west and east found no indicators of compromise and recorded 12 exposure items: [ioc-sweep-2026-10-30](../docs/security/ioc-sweep-2026-10-30.md).

**Routes open only to named networks (`AUTH_ANONYMOUS_FROM`, ADR-147 decision 16, S-WEST-GROUND Phase 3).** A port filter cannot close one path of a port the house LAN uses, so the services do it. With `AUTH_ANONYMOUS_FROM` set (comma-separated CIDRs), a service's source-gated routes (`pkg/auth` `ServiceRoutes.SourceGated`) answer without a login only to a direct caller in those networks that also shows a certificate of the deployment CA (ADR-168 D5, [[Service Auth|Service-Auth]], "Client certificates"); anyone else needs a token or a login, `/metrics` included. Kanban gates `/api` and `/metrics` (the page itself still loads, so a person can log in); the dashboard gates `/metrics`. The compose default is loopback, the Docker bridges (`172.16.0.0/12`, `fd00:d0c0::/32`), east's link (`192.168.13.0/30`) and the overlay (`fd00:dead:beef::/48`). The address is the peer's, or the client's as a proxy in `UNHEADED_TRUSTED_PROXIES` names it; a request through any other proxy is never inside (ADR-168), and a value that does not parse makes the service refuse to start. Unset, no certificate opens those routes; the host units ship loopback. The compose line reaches develop with S-WEST-GROUND Phase 7.

### Service Isolation

One service, one account (2026-10-18): every service runs as its own system
account with no shell, no home and no group shared with another service.
Never root, never `nobody`/`www-data`, never uid 1000 (a human account on the
hosts).

- **systemd units** (`deploy/systemd`): accounts from `deploy/sysusers.d/unheaded.conf`,
  writable state only in the unit's own `StateDirectory`, `UMask=0077`, no
  capabilities unless the unit names the ones it needs (trace-collector, nft,
  baseline), `ProtectSystem=strict`, `@system-service` minus `@privileged
  @resources`. Details: [[Systemd Units|Systemd-Units]].
- **Containers** (`docker-compose.yml`): one numeric uid each from `pkg/uids`
  (Unheaded services 16720-16759, telemetry 16700-16719, infrastructure 16780-16799,
  postgres the image's 70), `read_only`, `cap_drop: ALL`, `no-new-privileges`.
  No container holds the Docker socket (traefik reads its routes from a file).
- **Enforced**: `pkg/uids` tests hold compose, the Dockerfile and the k8s
  manifests to the registry; `scripts/check-compose-hardening.sh` and
  `scripts/check-systemd-units.sh` run in CI.
- **Not yet** (FND-010): the Doom units and the Well's backup jobs still
  start as root (the baseline agent runs as `unheaded-baseline` since
  2026-10-22); the undeployed alternate compose files
  (FND-009) are baselined, shrink-only.

### Secrets Management

- **Credentials are never stored in the repo**: not in code, manifests, scripts, docs or test fixtures.
- They come from environment variables with fail-loud guards (`${VAR:?...}` in compose, a startup error in Go), never a shipped default. On west they live outside the checkout since 2026-11-12, all root 0600 under `/etc/unheaded/`: `compose.env` (the main stack; the repo-root `.env` is a symlink to it, which compose follows under `sudo`), `monitoring.env` (`monitoring/.env` is a symlink) and `huginn.env` (`/etc/huginn.env` is a symlink), so a secrets file cannot ride along in a push, an archive or an image build context; other per-service env files sit beside them.
- Enforced by CI: `gitleaks` on every push, `scripts/check-secrets-baseline.sh` (`.gitleaksignore` may only shrink), `trivy --scanners secret`.
- Compose files are checked by key name as well, since a short lab password has no shape for gitleaks to match: `scripts/check-compose-secrets.sh` refuses a literal value, a literal default (`${X:-admin}`) or a URL with a password in it for any key ending in `PASSWORD`, `PASSWD`, `PASSPHRASE`, `SECRET`, `TOKEN` or `KEY`, in every tracked compose file (`tomb/` included, no exception list). A variable (`${X:?...}`) or a file under `/run`, `/etc`, `/var`, `/opt` or `/srv` passes.
- The Well's passwords were all rotated on 2026-10-15; backup sets carry no password hashes.

---

## Lich Fuzzing Campaign (LICH-007)

Sprint S30 launched the LICH-007 fuzzing campaign against the MBC bytecode interpreter. Three fuzz targets ran for 72 hours on February 21, 2026:

1. **Decode fuzzer:** Random byte sequences fed to the MBC instruction decoder. Tests that all 256 opcode values are handled without panic.
2. **Execute fuzzer:** Random MBC instructions executed against a CPU state. Tests that no instruction combination crashes the interpreter or causes unbounded execution.
3. **Roundtrip fuzzer:** Encode-decode-execute pipeline. Tests that encoding an instruction and decoding it produces the same result, and that execution is deterministic.

Fuzz targets are located in `crates/monad-mbc/fuzz/`. Campaign PIDs and logs were written to `/tmp/lich007-*.log`.

---

## Lich Campaign D1-D6 (S33 plan, 2026-03)

Six targeted security campaigns are planned against the live Doom PoC to measure the attack surface and validate mitigations. These campaigns run as WS2 (Agent D, BlackMage role) during March 1-5, 2026.

### D1: ROM Injection via ROM_MAP

**Attack:** An adversary with BPF map write access modifies ROM_MAP (the bytecode) after the program is loaded but before execution. Malicious MBC instructions are injected at runtime.

**Severity:** HIGH. If ROM_MAP is writable after load, arbitrary code execution is possible inside the eBPF compute environment.

**Mitigation:** ROM_MAP should be set read-only after initial load using `BPF_F_RDONLY` flag. The loader must verify the flag is set before starting execution.

### D2: Framebuffer Exfiltration via RAM_MAP

**Attack:** An unprivileged process (running as `nobody`) attempts to read RAM_MAP via the `bpf()` syscall. If successful, the attacker can read the Doom framebuffer, CPU state, and all virtual memory contents.

**Severity:** MEDIUM. Framebuffer data is observability-only (no secrets), but unauthorized BPF map access indicates a privilege boundary failure.

**Mitigation:** BPF maps should require `CAP_SYS_ADMIN` or `CAP_BPF` for access. Process-level isolation (`BPF_F_RDONLY_PROG`) restricts reads to the owning program.

### D3: Keyboard Injection via SYSCALL Topic

**Attack:** An untrusted service publishes a fake keyboard event to the Wotan SYSCALL topic (`{syscall: 30, char: 'q'}`). If Doom processes the event, the attacker can control game input remotely.

**Severity:** MEDIUM. In the Doom context, this is a nuisance. In a production context, SYSCALL topic injection could manipulate control plane behavior.

**Mitigation:** Sign SYSCALL messages with service identity. The BPF program (or doom-bridge intermediary) verifies the publisher's identity before processing the message. Reject messages from unauthorized sources.

### D4: Flow Label Collision (Birthday Attack)

**Attack:** The IPv6 flow label is 20 bits, providing ~1 million unique values. With 500 simultaneous flows, the birthday paradox predicts a ~12% collision probability. At 1,000 flows, collision probability exceeds 50%.

**Severity:** HIGH. Flow label collisions cause trace ID ambiguity -- two different packet flows are attributed to the same trace, corrupting observability data.

**Mitigation:** Production must use 128-bit UUIDv7 for trace IDs (stored in Monad register file or Wotan metadata), not the 20-bit flow label. Flow labels remain useful for fast-path routing but must not be the sole trace identifier.

### D5: SYSCALL Fuzzing

**Attack:** Send 10,000+ random SYSCALL messages (syscall numbers 0-255) to the BPF program. Measure crash rate, halt rate, and any unexpected behavior.

**Severity:** HIGH. If invalid syscall numbers cause the BPF program to crash, hang, or behave unpredictably, an attacker can deny service to the entire compute ring.

**Mitigation:** Bounds-check the syscall number before dispatching. Unrecognized syscall numbers return an error code and increment a counter. The default case must be safe.

### D6: ROM TOCTOU (Time-Of-Check-Time-Of-Use)

**Attack:** Parallelize ROM loading and XDP program execution. While the CPU executes instructions from ROM_MAP, a concurrent thread modifies ROM_MAP entries. This creates a race condition where the CPU reads different bytecode than what was verified at load time.

**Severity:** HIGH. A successful TOCTOU attack allows arbitrary code injection after verification, bypassing any load-time integrity checks.

**Mitigation:** Snapshot ROM into an immutable memory segment after loading. Unmap the original writable map after the CPU starts. Alternatively, use BPF map freeze (`BPF_MAP_FREEZE`) to make the map immutable after population.

---

## Compliance

Evidence, not intent (ADR-097): common controls are mapped many-to-many onto each framework's full requirement list. Every control is backed by evidence that can fail: CI job results, gate scripts, signed commits, and live host posture on west and east.

| Framework | State |
|-----------|-------|
| NIST 800-53 Rev 5.2.0, FedRAMP Low/Moderate/High | Crosswalked, evidenced on the lab hosts |
| SOC 2, ISO 27001 Annex A, NIST CSF 2.0, 800-171 r3, SSDF | Crosswalked, evidenced on the lab hosts |
| CIS Ubuntu 24.04 L1 Server | Probed per host (`cmd/unheaded-baseline`, audit-only) |
| HIPAA Security Rule (45 CFR 164 Subpart C) | Crosswalked: 9 of 63 requirements mapped, mappings awaiting Stevie's reading ([[Compliance-Paperwork]]) |
| PCI-DSS, ITAR, GDPR | Not crosswalked |

- **Findings register** (ADR-098): `compliance/findings/register.yaml` triages; evidence decides what is open. Every host runs `unheaded-baseline` in audit mode. Its enforcing code path (applies the fix that closes a deviation, only after a 7-day soak, behind a flapping breaker and a package `preinst` gate) waits on Stevie's flip: `docs/compliance/enforcing-soak.md`.
- **The register and The Well.** The dashboard's compliance page and its `unheaded_compliance_*` counts read triage from The Well (`unheaded_ops.compliance_findings`), not from the YAML. `compliance-evidence well sync` mirrors definitions (fixes, controls, frameworks) and seeds a finding The Well does not have; it never overwrites one, and says `diverged` instead. After the YAML's triage is changed on purpose (an acceptance renewed, a plan rewritten), `compliance-evidence well findings -dry-run -reason "<why>"` lists the rows that differ and the fields, and without `-dry-run` writes them one at a time (`-key` limits it); the table's trigger keeps who and why. Both need the Well's writer logins in the environment (`WELL_CONFIG_*` for the sync, `WELL_OPS_USER=ops_writer` and `WELL_OPS_PASSWORD` for both). Run the sync after any merge that changes `compliance/catalog/` or adds a register entry: on 2026-12-22 The Well was 51 findings and 6 controls behind the repository.
- **Remediation as code** (ADR-099): one fix model (`compliance/remediation/fixes.yaml`, 19 fixes) applied by `cmd/unheaded-remediate` (check, plan, apply, undo, `-record-existing`; backups and a hash-chained journal) and rendered to Ansible (`deploy/ansible/compliance/`, syntax-checked in CI). `scripts/host/remediate.sh` was retired on parity 2026-10-27; its output for the first 13 fixes is the executor's test fixture. Profiles (`compliance/profiles/profiles.yaml`): `none` / `lab` / `lab-audited` / `lab-hardened` / `cis-l1-server` / `all`. File integrity: AIDE through `cmd/unheaded-aide` (one idle check a week from its own timer, a change reported once, the database built and updated only by hand after a review; runbooks `aide-change-review`, `aide-check-stale`); not installed on either host until its attended window.
- State lives in The Well (`unheaded_ops.compliance_*`, `unheaded_config.compliance_*`). The dashboard's compliance page (`:20000/compliance.html`) shows each framework against its full denominator.

West and east are a dev/lab environment: lab-only gaps (for example, no disk encryption) are recorded and accepted, not remediated.

The NIST 800-207 Zero Trust Architecture principle provides a strong foundation: if the infrastructure cannot access user data, most data protection requirements are satisfied by architecture.

---

**Hosts after S-HOST-TIDY (2026-11-04).** West's journal is capped at 4G/500M (`61-unheaded-west.conf` over `60-unheaded.conf`), east's at 1G/200M. East answers password and key on port 22 (the move to 7375 is attended, S-E1-LIVE); `PermitRootLogin no` on both (`05-unheaded-permitroot.conf`). fail2ban on east watches `sshd-session` on 22 and 7375 and ignores every address west can use, because a ban on one would close east's only door; west's own jail bans port 22 only until S-E1-LIVE Evening 8. East resolves through Pi-hole 10.10.20.252, then 1.1.1.1 and 8.8.8.8, via the `127.0.0.53` stub (`/etc/netplan/01-enp2s0.yaml`; never `netplan apply` on east, enp2s0 is its only link). `usb-storage` cannot load on either host. `su` needs root on both (empty `sugroup`). East's umask is 027; west's stays 0002 because its compose stacks read repo files through bind mounts. `unheaded-remediate` lives in `/usr/local/sbin` with its model at `/usr/share/unheaded/remediation/fixes.yaml`, root-owned as it requires. Never run `apt autoremove` on east without reading the list: removing `lxd-installer` also removed the `ubuntu-server` metapackage.

**West's user slice is capped (2026-11-09).** After the 2026-11-04 fork storm (17,320 tasks froze west), `user-1000.slice` has `TasksMax=2048`, `MemoryHigh=10G`, `MemoryMax=12G` and `MemorySwapMax=3G` (2026-11-24, Stevie; `MemoryMax` since 2026-11-09) (`/etc/systemd/system/user-1000.slice.d/50-unheaded-caps.conf`, copy in `deploy/systemd/user-1000.slice.d/`). A runaway in the login session is killed instead of freezing the host; system services are not under it. Not yet: `kernel.panic` auto-reboot and the hardware watchdog.

**A login over ssh has memory of its own (2026-12-15, Stevie).** West swapped for ten minutes and sshd timed out before it asked for a password. `MemoryMin` now keeps 64 MB for `ssh.service`, 16 MB each for logind and D-Bus and 32 MB a login session, with the same on every slice above them: `/etc/systemd/system/<unit>.d/60-ssh-reserve.conf`, sources, reasons and undo in `deploy/systemd/ssh-reserve/`. Not tried under a real shortage of memory.

## Security Testing Infrastructure

| Tool | Purpose | Where |
|------|---------|-------|
| gosec | Go static analysis, ratcheted per rule | `scripts/check-gosec-ratchet.sh`, CI |
| govulncheck, cargo-audit, pip-audit, grype, trivy | Dependency and image vulnerabilities; pip-audit's accepted findings may only shrink | `.github/workflows/`, `scripts/check-python-audit.sh` |
| vulnmatch | Native matcher, stage 1a of replacing trivy: lock data against local OSV records and the KEV catalog; no network code | `cmd/vulnmatch`, `scripts/vulnmatch-fixture.sh` |
| Dependency baseline | No third-party package (go.sum, Cargo.lock, requirements, package.json) enters unrecorded (ADR-096) | `scripts/check-dependency-baseline.sh` |
| Image tags | No new floating image tag; the existing ones may only shrink (ADR-102) | `scripts/check-image-tags.sh` |
| Unit binaries / accounts | Every systemd unit runs a binary the repo builds, as its own sysusers account | `scripts/check-unit-binaries.sh`, `scripts/check-systemd-units.sh` |
| gitleaks (pinned binary, sha256) + shrink-only baseline | Secrets in the tracked tree; default rules plus `.gitleaks.toml` rule `unheaded-api-key` for leaked `uhk_` API keys (ADR-103 §5) | `scripts/check-gitleaks.sh`, `scripts/check-secrets-baseline.sh` |
| Compose secrets | No compose file holds a credential: a secret-named key takes its value from a variable or a file (found in `tomb/dark-mirror` 2026-11-21, decision pack row 41) | `scripts/check-compose-secrets.sh`, `scripts/test-check-compose-secrets.sh` |
| Secrets in arguments | No script under `scripts/` (its `test-*.sh` aside, whose passwords are throwaways) puts a secret's value in an argument, in a container's shell either: name the exported variable only (`docker exec -e PW`), or use stdin or a file. The exception list only shrinks; three OPNsense lines are on it | `scripts/check-argv-secrets.sh` |
| Root in a container's directory | No script a unit runs as root is given a path in a directory a container writes, except through `scripts/backup/store-set.py` (a planted link was followed, 2026-12-26); the exception list only shrinks and is empty | `scripts/check-root-in-container-dirs.sh` |
| ruff, shellcheck, clippy | Python, shell and Rust lint (gating) | CI |
| oxlint (pinned binary, sha256) | JavaScript lint (gating); replaced eslint, the only npm use (ADR-006) | `scripts/check-js-lint.sh` |
| release freshness | Pinned tools (oxlint, gitleaks, syft, grype, cosign, buf, hadolint, trivy; all in `scripts/lib/tool-pins.sh`) fail once a newer release is 7 days old; so do the CI Python tools' pins (`.github/ci-python/requirements.in`); each is sha256-checked on every use (`scripts/lib/fetch-tool.sh`) | `scripts/check-tool-freshness.sh` |
| Helm chart lockdown | Every rendered container: read-only root, no privilege escalation, drop ALL, not privileged; no host namespaces (default/dev/prod values) | `scripts/check-helm-security.sh`, in `unheaded-k8s` with the charts since 2026-11-04 (DP-17) |
| haproxy configs | Both haproxy configs pass `haproxy -c` under the compose-pinned image and the host binary, with a throwaway cert for the edge's TLS bind | `scripts/check-haproxy-cfg.sh` |
| hadolint | Dockerfile lint: a Dockerfile it cannot parse fails; (rule, file) counts may only shrink | `scripts/check-hadolint.sh` |
| bandit | Python security lint (reporting only) | CI |
| syft | SBOM | CI |
| Meta-gate | Plants a violation in every gate and requires it to fail because it found it: a gate that exits 2 (could not run), or 124 and over, is a red row, BROKE. It names the gates that have no exit code for that. It refuses a dirty tree, untracked files included, so run it in a clean worktree. On west ruff and pip-audit are not on the default PATH (their gates then report INCONCLUSIVE): they are in the CI venv, added last: `PATH=$PATH:/var/tmp/unheaded-sprint/civenv/bin` | `scripts/check-gates-can-fail.sh` |
| Signed releases | Every release file signed with keyless cosign (identity: `release.yml` at the tag), SBOM attested, GitHub build provenance; verify with the script ([[Releases]]) | `.github/workflows/release.yml`, `scripts/verify-release.sh`, CI `release-verify` |
| OpenSSF Scorecard | Supply-chain posture score, published, uploaded as code scanning | `.github/workflows/scorecard.yml` |
| CodeQL | Go, JavaScript and Python analysis on push/PR to develop, staging, main | `.github/workflows/codeql.yml` |
| eBPF size pin | ADR-089 promotion gate: `monad-cpu-ebpf --features ascend-linux` keeps its pinned byte size (per toolchain); run on the build host | `scripts/check-ebpf-size-pin.sh`, `docs/policy/ebpf-size-pins.txt` |
| Dependabot | Grouped weekly PRs for actions, base images, Go modules and Rust crates; base images wait 7 days, the rest 14; nothing auto-merges | `.github/dependabot.yml` |
| Go fuzz targets | Every package with Fuzz functions, 10 s each, on every security run | `.github/workflows/security.yml` (lich-fuzz) |
| LICH campaigns | Fuzz / red team (ADR-062); LICH-005 fuzzes `.bpf.o` through the real loader into `bpf(2)` | `tomb/lich/`, `crates/*/fuzz/` |
| Fuzz targets | MBC interpreter fuzzing | `crates/monad-mbc/fuzz/` |
| Seccomp profiles | Syscall filtering | `nix/modules/hardening.nix` |
| Network policies | Firewall rules | `nix/containers/*.nix` |

---

## Key Security Files

| File | Purpose |
|------|---------|
| `SECURITY.md` | Vulnerability reporting policy |
| `compliance/findings/register.yaml` | Open findings, triage (ADR-098) |
| `docs/security/SECURITY_AUDIT.md` | 2026-02 audit findings (historical) |
| `docs/security/application-threat-model.md` | Application threat model |
| `docs/security/LICH_FUZZING_SETUP.md` | Fuzz campaign setup guide |
| `nix/modules/` | NixOS hardening modules |

---

*See also: [[Architecture]] | [[Protocol Specifications|Protocol-Specs]] | [[Roadmap]] | [[Security TODOs|Security-TODOs]]*
