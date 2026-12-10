# S-EAST-AUTH: east's dashboard and board under the repo's units, with auth and TLS

**Ruled:** Stevie, 2026-12-07 (asks 17 and 21): the narrow first part of plan 6 (KA-06 only), written then carried out live on east unattended, one service at a time behind its health check, with backups and a rollback; stop at the first failure that cannot be rolled back cleanly. The rest of plan 6 (east's Wotan, offsite stores, uplink) is its own plan later. This plan lifts the ADR-112 freeze for itself only.

**Finding:** KA-06 (Kingdom audit 2026-12-02, high): east's dashboard-backend, kanban-app and Cuirass run the 1.0.0 debs (April binaries in `/opt/unheaded/bin`, one shared `unheaded` account) with `AUTH_ENABLED` unset and plain HTTP: every read is open, the board's writes too.

**It is a subset of S-E1-LIVE Evening 10B** (Steps 206-214), narrowed to two identities and without the debs.

## What the ground says (checked 2026-12-07)

| Fact | Consequence |
|---|---|
| East's nft and traffic watch admit 20000, 20001, 17000 from west only (192.168.13.2, fd00:dead:beef::1); the only live clients are west's scrapes | No browser uses east's pages; the switch can only break west's scrapes |
| West's issuer (unheaded-auth, 19020) listens on loopback only | East runs with `AUTH_ISSUER_URL` empty: auth on with service tokens and API keys, no browser login (pkg/bff: empty issuer = no BFF) |
| East runs no Wotan; its 1.0.0 services cannot reach west's TLS Wotan today | The dashboard and board units no longer Require Wotan (a drop-in cannot reset a dependency, and `Wants=` would start east's broken 1.0.0 Wotan with them); Wotan stays on its localhost default (no off-host flow, loopback is never watched); wiring east to Wotan is plan 6's rest |
| East has no LXD; its Cuirass answers DEGRADED and manages nothing; the current Cuirass refuses to start without `LXD_BACKEND` | **Cuirass is not switched**: it stays on 1.0.0 (it refuses writes); whether east needs a Cuirass at all is asked (ask 30) |
| `/metrics` and the board's reads are `SourceGated`; with `AUTH_ANONYMOUS_FROM` empty they stay open to anyone | East sets `AUTH_ANONYMOUS_FROM` to west's two addresses: anonymous reads from west only, every write needs a credential |
| Accounts `unheaded-dashboard` and `unheaded-kanban` exist on east (sysusers, 2026-11-03) | The repo units run as them; `StateDirectory=` re-owns their state dirs |
| West's Prometheus and VictoriaMetrics scrape east's dashboard over `http` (`__scheme__: http`) | Both switch to https with the deployment CA, `server_name: localhost` (the certificate names it) |

## Files

- `deploy/systemd/unheaded-dashboard.service.d/east.conf`, `deploy/systemd/unheaded-kanban.service.d/east.conf`: no issuer, anonymous from west only, no Wotan requirement (dashboard).
- `monitoring/prometheus/prometheus.yml`, `config/victoria/scrape.yml`: east's dashboard target on https.

## Steps

Rollback for every live step: `ssh east 'sudo systemctl disable --now <new unit>; sudo systemctl enable --now <old unit>'` (old units `unheaded-dashboard-backend`, `unheaded-kanban-app`; the 1.0.0 binaries in `/opt/unheaded/bin` and their state are never touched), and the scrape target back to `__scheme__: http`.

### Phase 1: bench (west, nothing live): done 2026-12-07

Preflight result (the binaries of `e2d45ae5`, east's settings, scratch ports): TLS only (plain http 400); from outside `AUTH_ANONYMOUS_FROM` every route but `/health` answers 401, `/metrics` included; from inside it `/metrics` 200 and the board's reads pass auth (503: no Well behind it, which east's board has never had through TLS); every write 401 either way; the dashboard's API needs a credential from anywhere (it has no open reads).

1. Drop-ins written and committed; units checked by `systemd-analyze verify` with the drop-ins.
2. Build `dashboard-backend`, `kanban-app` and `unheaded-keygen` from develop with the version stamped (`-X unheaded/pkg/cmdline.Version`), `-trimpath`, `CGO_ENABLED=0`.
3. **Preflight** on west, scratch ports, as govan: each binary with east's environment (auth on, no issuer, TLS on with a scratch certificate, a scratch key and empty trust dir, `AUTH_ANONYMOUS_FROM` not covering 127.0.0.1). Expect: starts; `/health` 200 over TLS; plain http refused; an anonymous `GET /api/...` from 127.0.0.1 refused (401); a write refused. Else: stop, nothing live has changed.

### Phase 2: east's material (east, nothing restarted)

4. Backup: `/var/backups/east-auth-2026-12-07/` on east: the two old unit files, `/var/lib/unheaded/{dashboard,kanban}` (tar), `/etc/unheaded` (tar).
5. Certificates for `dashboard-backend` and `kanban-app`, signed by the deployment CA (`configs/certs/dev/ca.pem`), EC P-256, 365 days, SANs `east`, the identity, `localhost`, `127.0.0.1`, `::1`, `192.168.13.1`, `fd00:dead:beef::2`; made under a 0700 scratch directory on west, shredded after. Installed per the units: `/etc/unheaded/tls/<identity>/{ca.pem,<identity>.pem,<identity>-key.pem}`, cert 0644, key 0640 `root:<account>`. Expect: `openssl verify` passes against the CA on east.
6. `unheaded-keygen` to `/usr/local/bin` on east; a key per identity made **on east** (`-owner <account>`), `/etc/unheaded/keys/<identity>.key` 0400. `/etc/unheaded/trust.d` exists, empty (no caller is allowed yet: least privilege).
7. Binaries to `/usr/local/bin/{dashboard-backend,kanban-app}` (root 0755), sha256 equal to west's build. Units and drop-ins to `/etc/systemd/system/`, `daemon-reload`.

### Phase 3: switch, one service at a time

8. `scripts/monitoring/maintenance.sh 45m "S-EAST-AUTH"` on west.
9. **Board first** (no SLO, no scrape): stop and disable `unheaded-kanban-app`, enable and start `unheaded-kanban`. Expect within 30 s: active, 0 restarts; from west: `https://[fd00:dead:beef::2]:20001/health` 200 with the CA; plain http refused; anonymous `GET /api/v1/...` from west 200; a POST without a credential 401; from east's loopback an anonymous read 401. Else: rollback, stop the plan.
10. **Dashboard**: the same for `unheaded-dashboard-backend` → `unheaded-dashboard`. Expect the same checks on 20000, and `/metrics` over https from west.
11. Scrapes: east's dashboard target to https in both scrape files; reload Prometheus (HUP) and VictoriaMetrics. Expect: target up in both; `unheaded_auth_enabled{service=~"dashboard-backend|kanban-app",host="east"}` 1 where scraped; `ServiceAuthDisabled` no longer lists them. Else: target back to http, rollback 10.
12. End the silence. Commit, wiki (`Service-Auth.md`, `Systemd-Units.md`: east's drop-ins), register KA-06 as partly fixed (Cuirass open, ask 30).

### Stop rules

- Any step whose check fails and whose rollback does not restore the old unit to active with its old answer: stop everything, write it in `~/tmp/next.md`, leave the silence to expire.
- Nothing on west changes but the two scrape targets. East's firewall, watch, decoys and honeypot are not touched.

## Done 2026-12-07 (unattended)

- Phase 2: backup `/var/backups/east-auth-2026-12-07/` on east (old units, state, `/etc/unheaded`); certificates verified on east; keys made on east (`dashboard-backend` kid 838a03ac9f697bda, `kanban-app` kid 1a97baf1b98dc8fe); binaries of `e2d45ae5` (sha256 equal). Found before any start: a drop-in cannot reset `Requires=`, and `Wants=` would start east's broken Wotan: both units now name Wotan only in `After=` (`93e5a66f`).
- Phase 3: board 04:51Z, dashboard 04:53Z, each active with 0 restarts. From west: `/health` 200 over TLS, plain http 400, anonymous `/metrics` 200, board reads 503 (no Well), writes 401; from east's loopback, anonymous reads and `/metrics` 401. The dashboard's API needs a credential from anywhere. East's watch: `unexpected_out` 0 throughout. Scrapes on https in both Prometheus and VictoriaMetrics, up; `unheaded_auth_enabled` 1 for east's dashboard (`d5bf2189`). Silence ended; staged keys shredded.
- Not done: Cuirass (ask 30). KA-06 is fixed for the dashboard and the board, open for Cuirass.

## Added 2026-12-07 17:41Z

- Cuirass (ask 30, Stevie: disable on east): `unheaded-unheaded-daemon` stopped and disabled on east, unit text saved to `/var/backups/east-auth-2026-12-07/`, binary and unit file kept; its scrape jobs were removed from Prometheus and VictoriaMetrics first (18 targets) and its log source marked excluded. KA-06 is closed: nothing on east serves without auth.
