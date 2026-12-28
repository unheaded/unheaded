# Tripwire

Two small programs that answer two questions about a host (ADR-153, NIST SP 800-53 SC-26 and SI-4):

- **honeypot**: did something go looking? It listens on ports nothing legitimate uses. One touch is the signal.
- **unheaded-watch**: did this host talk to anyone it should not have, or the other way round? It sorts the first packet of every flow into a class and counts it. It never drops one.

On east since 2026-11-24, in learn mode until 2026-11-26 08:22Z. The alerts below are written and not loaded.

## Honeypot

`/etc/unheaded/honeypot.yaml` (`deploy/honeypot/honeypot.yaml` holds the defaults; every key is optional). On east since 2026-12-01 the decoys below are off (`decoys: []`, ADR-154 D3) and the decoy machines take their place; with no decoy on, the honeypot serves `/metrics` alone, and `unheaded-watch` reads an empty list as no decoy ports (the key left out still means the eight defaults). `honeypot check` says what a file means and exits 2 when it is wrong.

| Key | Default | Meaning |
|---|---|---|
| `listen` | east's two addresses | Addresses the decoys listen on; `[]` is every address of this host (what it forwards is left alone). They need not exist yet |
| `metrics_listen` | `[fd00:dead:beef::2]:19150` | `/metrics` and nothing else; `""` turns it off. It carries `unheaded_service_ready{service="honeypot"}` ([[Expectations]], "ready"): 1 while every decoy that is switched on listens and every persona that is on wrote its counters within a minute (four of its 15 s periods), checked every `READY_CHECK_INTERVAL` (15s). A decoy whose port was held at start is left out with one log line, and a persona that is gone is re-exported as zeros: the gauge is what says so |
| `internal_port_base` | 42000 | Decoy port p below 1024 is served on base + p; its nft table redirects |
| `limits.max_conns`, `limits.max_conns_per_source` | 64, 4 | Open at once, in all and from one address |
| `limits.new_conns_per_second` | 20 | Per address, held by the nft table |
| `limits.read_timeout` | 10s | The whole life of a connection |
| `limits.read_bytes`, `limits.log_bytes` | 4096, 256 | Read at most, log at most (escaped) |
| `state_dir` | `/var/lib/unheaded/honeypot` | The SSH host key and the password HMAC key, made at first start: regular files, 0600, the honeypot's own; a link, a FIFO or a file of the wrong size is refused with the directory and the name. A key takes its name only when it is whole: it is written as `<name>.tmp.<pid>.<random>` and hard-linked to its name, so of two first starts at once both go on with the one key that is kept. What a killed start left under a temporary name is removed by the next start that reads the key. On a filesystem without hard links the key is made under its own name; a kill at that moment can leave it cut short. A key refused as cut short: remove it and a new one is made |
| `decoys[]` | eight | `name`, `kind`, `port`, `banner`, `enabled` |

- **Kinds:** `ssh` (a real handshake; every login is refused), `banner`, `http` (one 401), `silent`.
- **Add or move a decoy:** edit the list, then render and restart (below). `enabled: false` switches one off.
- **A port something real holds** is reported in the journal and never taken.
- **Passwords** typed at the SSH decoy are never stored: an HMAC under a key of that host, and a length.
- **Journal:** `journalctl -u unheaded-honeypot`, one JSON line per connection. Attacker text is escaped. Metrics carry no address and no attacker text.

## Traffic watch

`/etc/unheaded/watch.yaml` (`deploy/watch/watch.yaml`). `unheaded-watch check` says what it means.

| Key | Default | Meaning |
|---|---|---|
| `mode` | learn | `alert` lets `EastTrafficUnexpected` fire |
| `every`, `log_rate`, `textfile` | 10s, 10/minute, `/var/lib/unheaded/textfile/watch.prom` | Sampling, log lines per logged class (each rule), the metrics file |
| `log_allowed` | true | Log each new flow a profile or window allows, with its destination, port and account (`UID=` in the line), as indicators to look back on. Peers and established flows are counted only |
| `interfaces` | `[]` | All but loopback |
| `peers[]` | west, link-local | `address`; `in`: the flows a peer may start. Outbound to a peer is always fine |
| `profiles[]` | dns, ntp, neighbors, kev, canonical | Standing outbound flows: `out: [{proto, ports, to, accounts}]`; no `to` means anywhere. `accounts`: only flows a socket of one of those accounts starts (nft `meta skuid`), so a program is allowed by who it is, not by opening a port for everyone. `kev` is the KEV poller's account on 443; `canonical` is Canonical's own networks on 80 and 443 |
| `windows[]` | apt (10m, account `_apt` only), fwupd | Outbound flows allowed for a while: `default`, `max`, `open_on`, `accounts`, `out`. Another account's flow during an open window stays unexpected |

Classes, first match wins. Inbound: `established`, `invalid`, `decoy`, `peer`, `probe_in` (a peer, a port not in its list), `unexpected_in`. Outbound: `established`, `invalid`, `peer`, `profile:NAME`, `window:NAME`, `unexpected_out`.

```bash
sudo unheaded-watch open apt 30m   # apt does this itself (/etc/apt/apt.conf.d/99unheaded-watch)
sudo unheaded-watch close apt
sudo unheaded-watch status
sudo journalctl -k -g 'unheaded-watch: '   # the unexpected flows
sudo nft list counters table inet unheaded_watch
```

The kernel closes a window when its time is up. Opening one again never shortens it.

nft refuses a whole table that names an account the host does not have. A rule whose accounts are all missing is therefore left out of the rendered table, with a comment, and `unheaded-watch check` warns: that program's flows stay unexpected (it fails closed) and the rest of the watch still loads.

## After an edit

```bash
sudo sh -c 'honeypot render-nft > /etc/unheaded/nftables/honeypot.nft'
sudo sh -c 'unheaded-watch render -honeypot /etc/unheaded/honeypot.yaml > /etc/unheaded/nftables/watch.nft'
sudo chmod 600 /etc/unheaded/nftables/honeypot.nft /etc/unheaded/nftables/watch.nft
sudo systemctl restart unheaded-nft-table@honeypot unheaded-nft-table@watch unheaded-honeypot unheaded-watch-sample
```

Loading a table resets its counters. On a remote host, arm a revert first: `sudo systemd-run --on-active=240 --unit=tripwire-revert sh -c 'nft delete table inet unheaded_watch; nft delete table inet unheaded_honeypot'`, and stop `tripwire-revert.timer` from a fresh login.

## Install

1. Accounts: the `unheaded-honeypot` and `unheaded-watch` lines of `deploy/sysusers.d/unheaded.conf` (and `unheaded-nft`), then `systemd-sysusers`.
2. `honeypot` and `unheaded-watch` to `/usr/local/sbin`; the two YAML files to `/etc/unheaded`; the three units to `/etc/systemd/system`; `deploy/apt/99unheaded-watch` to `/etc/apt/apt.conf.d`; the drop-ins `deploy/systemd/apt-daily.service.d/` and `apt-daily-upgrade.service.d/` (directories 0755), which keep the apt window open while apt's daily jobs run and close it after: their download can outlast the 10-minute window that `apt update` opens (2026-11-30, 14 minutes).
3. `install -d -m 1775 -g unheaded-watch /var/lib/unheaded/textfile` (sticky: [[Huginn|Service-Huginn]], "The textfile directory"), and `deploy/tmpfiles.d/unheaded-textfile.conf` to `/etc/tmpfiles.d`, which keeps that mode and leaves the group, and `textfile_dir` in `/etc/huginn.yaml`.
4. Render both tables, then `systemctl enable --now unheaded-nft-table@honeypot unheaded-nft-table@watch unheaded-honeypot unheaded-watch-sample`.

Build both with `CGO_ENABLED=0` (`scripts/build-binaries.sh` does): the honeypot units set `NoExecPaths=/` and allow only their own file, so a binary that needs the dynamic loader dies at exec with "Permission denied" although `honeypot check` passes from a shell (the first try of the 2026-12-22 rollout; the roll script put the old binaries back).

Privileges: the honeypot has no capability and may execute nothing but itself; the sampler has `CAP_NET_ADMIN` and no network; the loader is `unheaded-nft` with `CAP_NET_ADMIN`. Proof in a real kernel: `sudo scripts/test-tripwire-nft.sh`.

## Alerts

Loaded on west since 2026-12-01 (`monitoring/prometheus/rules/tripwire.yml`, `decoys.yml`); east's watch is in `mode: alert`.

| Alert | Means | Reach |
|---|---|---|
| HoneypotTouched | A decoy was connected to | page, mailed at once |
| HoneypotCredentialTried | A login was tried at the SSH decoy, or at a decoy machine | page, mailed at once |
| EastTrafficUnexpected | A probe, or a flow no peer, profile or window covers (`mode: alert` only) | page, mailed at once |
| TrafficWatchBlind | The watch's table is gone | page, mailed at once |
| DecoyBaitTaken | A decoy machine let its bait in (the router's default pair, the bastion's root/root) | page, mailed at once |
| DecoyBaitRead | A decoy machine's planted file was read (the web host's `.env` hands over the canary) | page, mailed at once |
| CanaryKeyUsed | The canary key was presented to a service ([[Service-Auth]]) | page, mailed at once |
| HoneypotDown, TrafficWatchStale | A sensor is quiet | ticket, digest |

**How long a page stands.** The six rules of an intrusion (HoneypotTouched, HoneypotCredentialTried, EastTrafficUnexpected, DecoyBaitTaken, DecoyBaitRead, CanaryKeyUsed) are true for two minutes after an event and are kept firing for 15 more (`keep_firing_for`), so a mailer or an Alertmanager that was restarting still hears of it. Another decoy, class or service in that time is an alert of its own. The same one again goes into the alert that stands, with its old start; after it, it is a new alert with a new start. The mailer mails one key at most once an hour (`immediate_key_window`), and a decoy touched again every quarter of an hour is one alert that never ends: one mail, and a reminder after 12 hours (`repeat_interval`) while the touches go on. All six are `severity: critical`, and Sword's deployments, chaos experiments and Zhen's worker are held while a critical alert fires: 17 minutes for each, at a start of west too, and for deployments and the worker at most an hour from the first, however often a stranger knocks ([[Alerting]], `CRITICAL_ALERT_OUTSIDER_HOLD`).

**After a monitoring gap.** A touch made while Prometheus scraped nothing pages when the scrapes are back, unless its count was lost (below): each counter is compared with its last reading, up to 7 days old. An old count does not page when it provably is one: the same value, from a process that started when it did before (`unheaded_honeypot_counting_since_seconds`, `unheaded_watch_counting_since_seconds`, a service's `process_start_time_seconds`). Without that proof it pages, so a page can still be false after a gap when a target's labels in `prometheus.yml` changed, when the sampler of the watch restarted in the gap, when the host was unreachable for over 7 days, or when it comes back more than 5 minutes after Prometheus lost its history. Compare the counters on the host with the decoys' journal before you act on it.

**A restart of Prometheus.** The counters outlive it: a touch made while it was down fires within half a minute of its first scrape, after 40 seconds and after 5 minutes down (tried on 2026-12-26 with the deployed image). The kept time does not: an alert that stood on `keep_firing_for` alone is gone after the restart, and only an event of the last two minutes is seen again. If the mailer heard of it before, nothing is lost.

Not paged, all rare:

- a touch that was scraped once, just before Prometheus died or stalled for minutes, and so never evaluated or mailed; the same for one that was firing on `keep_firing_for` alone when Prometheus stopped, if no one had been told yet;
- a touch made in a gap whose count was lost because the process restarted before the next scrape;
- a restart and the same count again, between two scrapes less than 5 minutes apart;
- a canary's second use in a gap, at a service restarted since the first use, while that service runs a build from before 2026-12-16 (its counter did not exist until used).

The decoys' journal on the host has each touch; a canary's use is in the service's audit line `auth.canary_used`. Until 2026-12-15 a gap, or one failed scrape, paged every decoy that had ever been touched.

**Packets that come only while west is off.** `EastTrafficUnexpected` has fired at every start of west since it can see a gap (2026-12-15), and it is right: in 30 days `unheaded_watch_packets_total{class="unexpected_in"}` on east stood still for every minute west was up, and rose in every stretch it was off, by about 70 an hour (88 packets between two starts on 2026-12-08, 11,976 on 2026-12-16; `probe_in` by 6 once). They come from an address that is not west's, over the cable to west or from east's own segment. West's hardware clock is wound to local time in the same stretches, which another system started on the same machine does. Which flow it is stands in east's kernel log alone, and nothing is allowed here until it is named:

```bash
# on east; the fields that name a flow, never the MAC field
sudo journalctl -k -g 'unheaded-watch: (unexpected_in|probe_in)' --since -7d -o cat \
  | awk '{o=""; for (i=1; i<=NF; i++) if ($i ~ /^(IN|SRC|DST|PROTO|TYPE|DPT)=/) o=o " " $i; print o}' \
  | sort | uniq -c | sort -rn | head -20
```

Then either stop it at its source, or name it in `watch.yaml` as a peer of its own (`address` and the exact `in` ports). Until then every start of west pages once for it, which is how a page stops being read.

**Restarting the sensors:** the personas first, then `unheaded-honeypot`. The other way round, the missed scrape of the honeypot can page the personas' old counts once.

What each asks of you: read the journal on the host it names. A touch from a known address is a person or a job to find; from an unknown one, treat the sender as compromised. A legitimate new flow becomes a profile or a window. The mail carries no attacker text.

## Decoy machines (ADR-154)

Several addresses, each a believable machine, because every port on one address gives a honeypot away. Off as shipped (`personas: []`). **Live on east since 2026-12-01:** router 10.99.13.1, bastion 10.99.13.2, web 10.99.13.3, routed behind west (west: `10.99.13.0/29 via 192.168.13.1` in `/etc/netplan/01-enp16s0.yaml`; east: forwarding on `enp2s0` only, `/etc/sysctl.d/61-unheaded-personas.conf`), IPv4 only; the web persona's canary hash is in `/etc/unheaded/auth/canary.sha256` on both hosts. East's eight decoys on its own address are off (D3, `decoys: []`): the honeypot there serves `/metrics` and the relay only.

| Persona | Ports | Bait | What it gives |
|---|---|---|---|
| `router` | 80, 23 | the web login takes `admin`/`admin` and `admin`/`password`; telnet takes nothing | a status page whose DHCP table names the other personas |
| `bastion` | 22 | `root`/`root`, on the third try from a source (D5), then at once | a shell that is a table of answers (`fakeshell.go`): it runs, opens and dials nothing; `.ssh/config` and `.bash_history` name the others |
| `web` | 80 | announces `Apache/2.4.49` (D7); the traversal of CVE-2021-41773/42013 under `/icons/` or `/cgi-bin/` | `/home/deploy/.env`, holding the canary key; `.bash_history`, `.ssh/config`, `/etc/passwd`, all from a map in memory |

### Configuration (`/etc/unheaded/honeypot.yaml`)

```yaml
persona_state_dir: /var/lib/unheaded/honeypot-persona   # <name>/: keys, canary.key and canary.sha256, both 0600
persona_net:
  mode: routed              # or host_subnet
  v4: 10.99.13.0/29         # a prefix, or a range first-last, like a DHCP pool
  v6: fd00:dead:beef:13::/64   # "" for none
  parent: ""                # host_subnet only: the LAN interface
personas:
  - {name: router, kind: router}
  - {name: bastion, kind: bastion}
  - {name: web, kind: web, address: 10.99.13.6}   # address: pins one; else the next free, in list order
```

`routed` gives the personas a network of their own behind this host: the host forwards, and its peer needs a route to the block via this host. IPv4 forwarding is per receiving interface: `persona-net up` turns it on for each persona's own veth, and the host turns it on for the uplink the strangers come in by (`net.ipv4.conf.<uplink>.forwarding=1`, in `/etc/sysctl.d/61-unheaded-personas.conf`), leaving `net.ipv4.ip_forward` and every other interface at 0. CIS 3.3.1 reads only `ip_forward`, so it still passes: the forwarding on those interfaces is a deliberate deviation, recorded here and in ADR-154. IPv6 forwarding in Linux is all or nothing (and turns off router advertisements), so a host that should not route IPv6 runs its personas with `v6: ""`. `host_subnet` puts them on the host's own LAN (a range such as `10.10.20.200-10.10.20.207` on `parent`): a macvlan on a wired interface, an ipvlan on Wi-Fi (one MAC per station); the prefix and gateway are read from `parent`. `honeypot check` lists each persona's addresses and account and refuses a routed pool on one of the host's networks, or a subnet pool holding the host's own address; `persona-net up` refuses the same. A persona switched off keeps its address.

### What keeps each a decoy

| | |
|---|---|
| Account | `unheaded-hp-<name>` (sysusers, nologin); a persona of another name needs its own line |
| Network | namespace `hp-<name>`; inside it an nft table whose output policy is drop, except replies, loopback and neighbour discovery: no persona can start a flow out (P3) |
| Privilege | no capability: the namespace's `ip_unprivileged_port_start=0` lets it hold 22, 23 and 80; `NoNewPrivileges`; it may execute nothing but itself |
| What it reads and writes | its state directory, and `/run/unheaded-hp/<name>/metrics.prom` |
| Its counters | written to that file every 15 s; the honeypot's own `/metrics` re-exports them after checking every line: only that persona's own series and name, finite and not negative; the rest is dropped and counted (`unheaded_honeypot_persona_relay_rejected_total`) |
| Logs | passwords as an HMAC and a length; typed commands escaped, 256 octets each, 200 a session, then the session ends (D4); the 90 days are journald's to keep (`MaxRetentionSec=` on the host) |

### Turning one on (when Stevie says)

1. `systemd-sysusers` with the `unheaded-hp-*` lines; `honeypot` to `/usr/local/sbin`; `unheaded-honeypot@.service` and `unheaded-honeypot-net@.service` to `/etc/systemd/system`.
2. The persona in `personas:`; `honeypot check -config /etc/unheaded/honeypot.yaml`; `sudo honeypot persona-net render -config ... web` shows every step.
3. `sudo systemctl enable --now unheaded-honeypot-net@web unheaded-honeypot@web`.
4. For the web persona: append `/var/lib/unheaded/honeypot-persona/web/canary.sha256` to `/etc/unheaded/auth/canary.sha256` on every host ([[Service-Auth]]).
5. Restart the honeypot so its `/metrics` carries the persona's series.

Off: `sudo systemctl disable --now unheaded-honeypot@web unheaded-honeypot-net@web` (the namespace, its link, routes and table go with it). Proof in a real kernel, nothing left on the host: `scripts/test-honeypot-personas.sh` (raises itself with sudo; 31 checks).

## Switch it off

```bash
sudo systemctl disable --now unheaded-honeypot unheaded-watch-sample unheaded-nft-table@honeypot unheaded-nft-table@watch
sudo rm /etc/apt/apt.conf.d/99unheaded-watch
```

Stopping the loader units deletes both tables.
