# OSV poller: advisory dumps

`osv-poller` keeps a copy of OSV's advisories for the ecosystems the Kingdom uses (Go, crates.io, PyPI) on the host. Tyrin and `vulnmatch` match against that copy. Nothing about the Kingdom's own dependencies leaves the host: OSV publishes each ecosystem whole as `https://osv-vulnerabilities.storage.googleapis.com/<ecosystem>/all.zip`, and the poller downloads those files, the same ones anyone downloads. It never asks OSV about a package by name. Stevie, 2026-12-07 (ask 31): "Osv.dev should be polled and cached at some interval".

## A run

For each ecosystem, one GET with the validators of the last pull. An unchanged dump answers 304 and costs nothing more. A new dump is checked, then swapped in whole:

1. Its size: at most 256 MiB compressed and 4 GiB unpacked. The 2026-12-07 sizes were Go 13 MB, crates.io 4 MB and PyPI 38 MB.
2. Its CRC32C, against the one the bucket states (`x-goog-hash`). This is a transfer check, not a signature: OSV signs nothing, and TLS to Google's bucket is the trust. (MD5 was used until 2026-12-07; it is no stronger for this, and gosec flags it.)
3. Each record, checked with `pkg/threatfeed/osv` (ID pattern, affected packages, ranges, at most 4 MiB). A member that is not a record (a path, another name, too large) and a second record with an ID already seen are rejected, never written. More than 1 in 100 rejected refuses the dump.
4. Its number of records, against the copy held: more than `OSV_MAX_SHRINK_PERCENT` (20) percent fewer refuses the dump, since OSV keeps withdrawn records and a real dump hardly shrinks. A first dump has nothing to be compared with and passes. The log names both numbers, `unheaded_osv_shrunk_refused` is 1 for that ecosystem, and `OSVFeedStale` follows if it stays so.
5. The records go to a new `records-<UTC stamp>-<n>/` directory, and `current` is repointed in one rename. The previous directory stays for one pull, so a reader in the middle of the swap finishes; older ones are removed.

A refused or failed pull leaves the copy in place. The run exits 1 if any ecosystem failed.

## Where things are

| | |
|---|---|
| Records | `/var/lib/unheaded/threat-feeds/osv/<ecosystem>/current/<ID>.json`: directories 0750 and files 0640, owner and group `unheaded-osv-poller`. A reader joins that group (`SupplementaryGroups=` in its unit; a person with `sudo usermod -aG`). The records are written through `os.Root`, so no name in a dump can land outside its directory. |
| State | `<ecosystem>/state.json`: ETag, Last-Modified, CRC32C, when fetched and checked, records and rejected |
| Metrics | `/var/lib/unheaded/textfile/osv_poller.prom`, which Huginn forwards: the three `unheaded_schedule_*{schedule="osv-poller"}` series every timed job leaves, plus `unheaded_osv_records`, `unheaded_osv_fetched_timestamp_seconds`, `unheaded_osv_pull_ok` and `unheaded_osv_shrunk_refused` per ecosystem |
| Alert | `OSVFeedStale` (`threat-feeds.yml`, digest): no successful run for over 3 days |
| Unit | `deploy/systemd/unheaded-osv-poller.{service,timer}`, daily at 06:20 plus up to 30 minutes, `Persistent=true`; account `unheaded-osv-poller` (uid 16794), no capability, `ProtectSystem=strict`, 512 MiB (a first pull writes about 200 MB of records; the page cache counts) |
| Settings | `/etc/unheaded/osv-poller.env`: `OSV_BASE_URL`, `OSV_ECOSYSTEMS` (comma-separated), `OSV_STATE_DIR`, `OSV_TEXTFILE_DIR`, `OSV_MAX_SHRINK_PERCENT` (1 to 100, default 20; 100 takes any dump) |

`osv-poller --help` lists the flags; `man osv-poller`.

## By hand

```sh
sudo systemctl start unheaded-osv-poller      # one run now
journalctl -u unheaded-osv-poller -n 20       # one line per ecosystem
cat /var/lib/unheaded/threat-feeds/osv/PyPI/state.json
vulnmatch -osv-dir /var/lib/unheaded/threat-feeds/osv/Go/current ...
```

When a smaller dump is right, take it with one run at `--max-shrink-percent 100` (as the service's account, with its state directory); the next runs compare with that one.

To stop it: `sudo systemctl disable --now unheaded-osv-poller.timer`. The copy stays until `/var/lib/unheaded/threat-feeds/osv` is removed.
