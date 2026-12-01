# Tripwire

Two small programs that answer two questions about a host (ADR-153, NIST SP 800-53 SC-26 and SI-4):

- **honeypot**: did something go looking? It listens on ports nothing legitimate uses. One touch is the signal.
- **unheaded-watch**: did this host talk to anyone it should not have, or the other way round? It sorts the first packet of every flow into a class and counts it. It never drops one.

On east since 2026-11-24, in learn mode until 2026-11-26 08:22Z. The alerts below are written and not loaded.

## Honeypot

`/etc/unheaded/honeypot.yaml` (`deploy/honeypot/honeypot.yaml` holds the defaults; every key is optional). `honeypot check` says what a file means and exits 2 when it is wrong.

| Key | Default | Meaning |
|---|---|---|
| `listen` | east's two addresses | Addresses the decoys listen on; `[]` is every address. They need not exist yet |
| `metrics_listen` | `[fd00:dead:beef::2]:19150` | `/metrics` and nothing else; `""` turns it off |
| `internal_port_base` | 42000 | Decoy port p below 1024 is served on base + p; its nft table redirects |
| `limits.max_conns`, `limits.max_conns_per_source` | 64, 4 | Open at once, in all and from one address |
| `limits.new_conns_per_second` | 20 | Per address, held by the nft table |
| `limits.read_timeout` | 10s | The whole life of a connection |
| `limits.read_bytes`, `limits.log_bytes` | 4096, 256 | Read at most, log at most (escaped) |
| `state_dir` | `/var/lib/unheaded/honeypot` | The SSH host key and the password HMAC key, made at first start |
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
3. `install -d -m 775 -g unheaded-watch /var/lib/unheaded/textfile`, and `textfile_dir` in `/etc/huginn.yaml`.
4. Render both tables, then `systemctl enable --now unheaded-nft-table@honeypot unheaded-nft-table@watch unheaded-honeypot unheaded-watch-sample`.

Privileges: the honeypot has no capability and may execute nothing but itself; the sampler has `CAP_NET_ADMIN` and no network; the loader is `unheaded-nft` with `CAP_NET_ADMIN`. Proof in a real kernel: `sudo scripts/test-tripwire-nft.sh`.

## Alerts (written, not loaded)

| Alert | Means | Reach |
|---|---|---|
| HoneypotTouched | A decoy was connected to | page, mailed at once |
| HoneypotCredentialTried | A login was tried at the SSH decoy | page, mailed at once |
| EastTrafficUnexpected | A probe, or a flow no peer, profile or window covers (`mode: alert` only) | page, mailed at once |
| TrafficWatchBlind | The watch's table is gone | page, mailed at once |
| HoneypotDown, TrafficWatchStale | A sensor is quiet | ticket, digest |

What each asks of you: read the journal on the host it names. A touch from a known address is a person or a job to find; from an unknown one, treat the sender as compromised. A legitimate new flow becomes a profile or a window. The mail carries no attacker text.

## Switch it off

```bash
sudo systemctl disable --now unheaded-honeypot unheaded-watch-sample unheaded-nft-table@honeypot unheaded-nft-table@watch
sudo rm /etc/apt/apt.conf.d/99unheaded-watch
```

Stopping the loader units deletes both tables.
