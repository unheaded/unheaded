# Crypto policy: what the Kingdom's links and signatures may use

*Draft, S-CNSA-NOW (ADR-159, ADR-160; both Proposed). Read by the TLS profiles ([[Post-Quantum Key Exchange|Post-Quantum-Key-Exchange]]), the signatures, the alert rules, the inventory and three compliance probes.*

One file states what each class of link may negotiate, which signature algorithms sign and verify, and the thresholds the monitoring reads. The profile is CNSA 2.0 (NSA's Commercial National Security Algorithm Suite 2.0): ML-KEM-1024, ML-DSA-87, AES-256, SHA-384. It is the only profile.

**On west and east since 2026-12-15.** Links between the Kingdom's own services run ML-KEM-1024 with AES-256. Two dated exceptions are in both hosts' policy files: ECDSA P-256 certificates until 2027-03-15 (reissued at a sitting) and AES-128 on strict links until 2026-12-22 (the rollout; it ends by itself). On west the containers get the file from `docker-compose.override.yml`; logstore-writer's is `/etc/unheaded/crypto-policy.logstore-writer.yaml`, the repository's one for Vector with the same two added. A changed file counts from a service's next start. Prometheus reads the rules from west's checkout: a merge there is a rollout of rules.

## Where it is read

| | |
|---|---|
| Shipped defaults | `config/crypto-policy.yaml`, built into every binary (`pkg/cryptopolicy`) |
| A host's own file | `/etc/unheaded/crypto-policy.yaml`. Absent: the shipped defaults |
| Another path | `UNHEADED_CRYPTO_POLICY=/path/to/file`. A file named this way that is missing is an error |
| A file that does not load | the binary does not start, and says which key and why. A policy that silently did not apply would be worse |
| At start | nothing for the shipped policy; for a host's file, one log line: the profile, the path, running and expired exceptions, and every threshold looser than shipped |

Strict YAML: an unknown key is refused. A key left out keeps its shipped value, so a host's file holds only what it changes.

## The floor is in code

A host's file may **remove** an allowed value and **change** a threshold. It can never add a key-exchange group, a cipher suite, a TLS version or an algorithm: the lists below are the most any policy can allow, and they are compiled in. Lowering the floor takes a change to the code, reviewed like any other, never an edit on a host. An attempt is refused by name:

```
links.strict.groups: "X25519" is outside the floor (SecP384r1MLKEM1024, MLKEM1024); a policy file removes values, it never adds one
```

## Every key

```yaml
version: 1
profile: cnsa2
links:
  strict:  {tls: ["1.3"], groups: [SecP384r1MLKEM1024, MLKEM1024], suites: [TLS_AES_256_GCM_SHA384], cert: [ML-DSA-87, ECDSA-P384]}
  browser: {tls: ["1.3"], groups: [SecP384r1MLKEM1024, MLKEM1024, X25519MLKEM768], suites: [TLS_AES_256_GCM_SHA384], cert: [ECDSA-P384]}
  outbound: {tls: ["1.3", "1.2"]}
signatures: {sign: [ML-DSA-87], verify: [ML-DSA-87, ML-DSA-65], accept_mldsa65_until: 2027-06-30}
thresholds:
  cert_expiring_warn: 30d
  cert_expiring_urgent: 7d
  key_max_age: {wireguard_psk: 8d, service_token_key: 365d, signing_key: 730d}
exceptions: []
```

| Key | Shipped | Meaning | A host's file may |
|---|---|---|---|
| `version` | `1` | the file format | not change it |
| `profile` | `cnsa2` | the only profile | not change it |
| `links.strict` | above | a link whose two ends are the Kingdom's own Go binaries | remove values |
| `links.browser` | above | a listener a browser or a third-party tool reaches. `X25519MLKEM768` is there because browsers offer no 1024 group yet | remove values |
| `links.outbound.tls` | `1.3`, `1.2` | a client of somebody else's server. Their server chooses; what it chose is counted, never refused. Only versions are stated | remove `1.2` |
| `signatures.sign` | `ML-DSA-87` | what new keys are (`unheaded-keygen -algo mldsa87`). It stops no signer: an installed ML-DSA-65 key goes on signing, warns once in the log, and `SigningKeyEnding` alerts for the last 90 days before verifiers refuse it, for services Prometheus scrapes. Keys used by commands (the runbook manifest, snapshots, approvers) and by a Heimdall nobody scrapes end on that day with no alert | nothing to change |
| `signatures.verify` | `ML-DSA-87`, `ML-DSA-65` | what is still accepted | remove `ML-DSA-65` |
| `signatures.accept_mldsa65_until` | `2027-06-30` | the last day an ML-DSA-65 key or signature is accepted | make it earlier; never later than 2027-12-31 |
| `thresholds.cert_expiring_warn` | `30d` | a certificate this close to its end is reported | any value from `cert_expiring_urgent` to `365d` |
| `thresholds.cert_expiring_urgent` | `7d` | and this close, urgently | `1d` up to the warning |
| `thresholds.key_max_age.wireguard_psk` | `8d` | a key older than this is reported | `1d` to `3650d` |
| `thresholds.key_max_age.service_token_key` | `365d` | | `1d` to `3650d` |
| `thresholds.key_max_age.signing_key` | `730d` | | `1d` to `3650d` |
| `exceptions` | none | dated allowances, below | add entries |

Names are the ones Go prints (`tls.CurveID.String()`, `tls.CipherSuiteName`). Day counts are whole days written `30d`.

Thresholds are the adopter's to set: they decide what the monitoring reports, and refuse nothing. A threshold looser than shipped (a shorter warning, a longer key age) loads, and is named in the start-up log line so that it is a choice somebody can see.

## Exceptions

An exception for a certificate names its algorithm (`ECDSA-P256`), one for a suite the suite, one for a group the group.

An exception is a dated allowance for one named value on one class of link, for a client or a tool that cannot do better yet:

```yaml
exceptions:
  - {what: X25519, link: browser, until: 2027-03-01, reason: "Vector 0.43.1 links OpenSSL 3.0, which offers no hybrid group"}
```

| | |
|---|---|
| All four fields | required. `reason` is one line |
| `until` | the last day it runs, at most 180 days ahead of the day the file is read. Renewing means editing the file again, on purpose |
| After its date | ignored, and counted in the start-up log line as expired, so a stale entry is seen and removed |
| What it changes | nothing in what the policy allows. A reader that meets the excepted value reports it as *excepted* instead of *below policy* until the date |
| A key-exchange group on `browser` links | the listeners of the process that reads this file admit that group, only from a client that offers nothing better, and only until the date, checked at each handshake: a process started before the date refuses the client the day after it |
| On `strict` links | never honoured for key exchange: both ends are the Kingdom's own binaries, so there is nobody to wait for. A cipher suite is honoured there, for a rollout (see AES-256 on Go) |
| Scope | a process reads one policy file. An exception for one service goes in that service's own file (in compose: a file mounted at `/etc/unheaded/crypto-policy.yaml`), as `config/logstore-writer/crypto-policy.yaml` does for Vector |

## AES-256 on Go

CNSA 2.0 asks for AES-256. Go's TLS 1.3 gives no setting for the suite: the order is fixed inside `crypto/tls`, AES-128 first, and `Config.CipherSuites` does not apply to TLS 1.3. So:

| | |
|---|---|
| The reorder | `pkg/tls/aes256`, linked into every binary that can speak TLS, puts Go's two internal TLS 1.3 lists in the order AES-256, ChaCha20-Poly1305, AES-128 when the process starts. Nothing is removed: a client of somebody else's server still agrees on what that server has |
| How it reaches the lists | `go:linkname`. `crypto/tls` keeps both names reachable on purpose, but they are internals, and a Go release may change them |
| What does not depend on it | a strict link (both ends the Kingdom's binaries) refuses any suite the policy does not allow, in `VerifyConnection`, which is public API. If a Go release undoes the reorder, strict links fail their handshakes and say which suite they got; they never settle quietly on AES-128 |
| The self-check | `aes256.Active()` makes one in-memory handshake and reports whether AES-256 was negotiated. It is the gauge `unheaded_tls_suite_reorder_active` (there once the process has spoken TLS) and the alert `CryptoSuiteReorderLost` |
| Browser listeners | the server's preference decides, so a browser gets AES-256 (every current browser offers it). They refuse no suite: what was negotiated is counted |
| Rolling out | the server chooses the suite. A new client that reaches a server built before the reorder is offered AES-128 and refuses it: upgrade servers before clients, or give the clients' policy a short exception, `{what: TLS_AES_128_GCM_SHA256, link: strict, until: <a few days>, reason: rollout}` |
| When it goes | the day Go lets TLS 1.3 suites be ordered: delete the package and keep the check |

## Signed state

Config seals, evidence seals, Wotan's signed topics, dictionary deltas, casks, cartridges, the runbook manifest, compliance snapshots and Zhen's approvals are signed and checked by one package, `pkg/crypto/mlsig`, on Go's own `crypto/mldsa`.

| | ML-DSA-87 | ML-DSA-65 |
|---|---|---|
| Made by | `unheaded-keygen -algo mldsa87` | `unheaded-keygen -algo mldsa65`, for a verifier that is not updated yet |
| Private key file | PKCS #8 PEM, which names its parameter set | the bare 32-byte seed |
| Public key, signature | 2592 and 4627 bytes | 1952 and 3309 bytes |
| A JSON seal carries | `payload_sha384`, `sig` (`PayloadSha384`, `Sig` in a config seal) | `payload_sha256`, `mldsa65_sig` |
| Accepted | always | through `accept_mldsa65_until` |

- The key decides. A message or seal that names another algorithm than its key's is refused, and so is a seal that fills the fields of both. ML-DSA-44 has no way in.
- After `accept_mldsa65_until` nothing signed with a 65 key verifies, and the error names the date instead of calling the signature bad. Evidence seals are no exception: the time in a seal is the signer's own claim, so it cannot show that a signature is older than the date. Evidence still needed then is sealed again with an 87 key before it.

### Rolling a signing key to ML-DSA-87

1. Update every binary that **verifies** what the key signs, and Wotan for a topic key. A verifier built before this refuses ML-DSA-87. For Zhen's approver key, apply migration 071 too: before it the Well takes 3309-byte signatures only.
2. Make the key under a new name: `sudo unheaded-keygen -algo mldsa87 -owner <account> <name>-87`.
3. Enrol its public half. Where a list is trusted (Wotan's `signing_keys` and `signed_prefixes`, `cask-verify --pubkey`), put it beside the old one. Where one key is pinned (the manifest, snapshot, cartridge, runbook and approver keys), it replaces the old one in the same step as 4.
4. Point the signer at the new private key and restart it. Seal again what is stored: the runbook manifest, the baseline manifest, cartridges, the current snapshot.
5. When the last 65 artefact no longer matters, take the old public half out and delete the old private key.

`unheaded-keygen -print-kid <name>` prints a key's kind, id and public half, whichever `-algo` is given.

## Stored secrets and API keys

What is written now uses AES-256 and SHA-384; what was written before is still read, and nothing is rewritten in place.

| | Now | Before, still read |
|---|---|---|
| A value sealed by `pkg/secrets/encryption` | `unhd-enc`, version 2: AES-256-GCM under a key of its own (HKDF-SHA-384 over the master key and a random salt stored beside it) | version 1: XChaCha20-Poly1305 |
| An envelope (data key under a key-encryption key) | `"version": 2`, `kek_salt`; the key-encryption key's name is authenticated | `"version": 1` |
| A row of the audit trail ([[Zhen-Audit]]) | `hash_version` 2: SHA-384 over every column | version 1: SHA-256 over some of them |
| An API key's record | `sha384:` and the hex SHA-384 | the hex SHA-256, until the key expires (366 days at most) |

A version the code does not know is refused, never guessed at.

`unheaded-cli apikey list` has a HASH column: a key marked `sha256` was made before. Make a new one in its place when it suits you. **Order when updating:** every service that reads the key store first, then migration 072 (where the store is the Well), then new keys. A service built before this does not know the new form: it refuses such a key, and with the file store it refuses the whole file.

**The file store's owner** (`AUTH_APIKEY_STORE=file:<path>`): root, or the user the service runs as. A service refuses a file of anyone else, at start and at every read after, and names the file, its owner and the user it wants; repair it with `chown`. `unheaded-cli apikey`, which keeps the file for the services, takes any owner.

## What is measured

Every service's `/metrics` carries these (ADR-160 layer A). `pkg/tls` and `pkg/crypto/mlsig` count them, so no service switches anything on. A service with TLS off has no TLS series.

| Series | Labels | What it says |
|---|---|---|
| `unheaded_tls_handshakes_total` | `role`, `profile`, `version`, `group`, `suite`, `cert_alg`, `verdict` | connections whose parameters were settled |
| `unheaded_tls_refused_total` | `profile`, `reason` | handshakes this end refused because of the policy |
| `unheaded_tls_refused_log_dropped_total` | | refusals counted but not logged |
| `unheaded_tls_cert_not_after_seconds` | `role`, `kind`, `cert_alg` | when a loaded certificate ends (Unix time); the earliest one per label set |
| `unheaded_tls_suite_reorder_active` | | 1 when a default TLS 1.3 handshake in the process settles on AES-256 |
| `unheaded_tls_observer_errors_total` | | failures of the counting itself; the handshakes went on |
| `unheaded_crypto_policy_info` | `profile`, `version`, `source` | always 1: which policy the process runs under |
| `unheaded_sig_operations_total` | `purpose`, `alg`, `op`, `result` | signatures made and checked |
| `unheaded_key_created_seconds` | `purpose`, `alg` | when the file of a signing key in use was written (Unix time) |

| Label | Values |
|---|---|
| `role` | `server`, `client` |
| `profile` | `strict`, `browser`, `outbound` |
| `version` | `1.3`, `1.2`, `other` |
| `group`, `suite` | the names the policy uses, `none`, `other` |
| `cert_alg` | the server's certificate, as it was served (with mutual TLS `verdict` covers the client's too): `ML-DSA-87`, `ECDSA-P384`, `ECDSA-P256`, `RSA`, ..., `unknown`, `other` |
| `verdict` | `ok`; `excepted` (below the policy, under a running exception); `below_policy` |
| `reason` | `no_allowed_group`, `version` (the client's offer), `suite` (a strict link that settled on another) |
| `source` | `embedded`, `file` |
| `purpose` | `seal`, `evidence`, `topic`, `delta`, `cask`, `cartridge`, `runbook`, `approval`, `snapshot`, `other` |
| `result` | `ok`; `bad_signature`; `policy` (a parameter set no longer accepted); `refused` (wrong key, algorithm, digest, or expired); `error` (signing failed) |

The host's own crypto, from `unheaded-crypto-facts` (a root timer, every 15 minutes) and from huginn's PostgreSQL collector; huginn adds `host`:

| Series | Labels | What it says |
|---|---|---|
| `unheaded_crypto_cert_not_after_seconds`, `unheaded_crypto_certs` | `path_class`, `cert_alg`, `kind` (`leaf`, `ca`) | the first certificate to end, and how many there are |
| `unheaded_crypto_key_oldest_seconds`, `unheaded_crypto_keys` | `path_class`, `kind` | when the oldest private key file was written, and how many there are. `kind`: `service_token_key`, `signing_key`, `tls_key`, `wireguard_psk`, `wireguard_key`, `other` |
| `unheaded_crypto_key_files_exposed` | `path_class` | key files others could read or change |
| `unheaded_crypto_dir_readable`, `unheaded_crypto_files_skipped`, `unheaded_crypto_files_over_limit` | `path_class` | whether the directory was read, what was left out (symlinks, files without a certificate), and files past the limit, which alert |
| `unheaded_sshd_kex_info`, `_cipher_info`, `_mac_info`, `_hostkey_info` | `algorithm`, `position` | what sshd offers, in its order |
| `unheaded_sshd_kex_classical_offered` | | 1 if a key exchange without a post-quantum part is offered |
| `unheaded_wireguard_peers`, `unheaded_wireguard_latest_handshake_seconds` | `interface` | peers, and the latest handshake of the most silent one |
| `unheaded_wireguard_psk_written_seconds` | `interface` | when the pre-shared key file was written |
| `unheaded_crypto_facts_last_run_seconds`, `unheaded_crypto_facts_collect_error` | `source` | when it ran, and what it could not read |
| `huginn_pg_ssl_connections` | `db`, `version`, `cipher` | client connections of the database by what they negotiated |
| `huginn_pg_setting_info` | `db`, `name`, `value` | the server's TLS settings |

`path_class` is the name a directory has in the program's `--dirs`: `tls`, `well-tls`, `keys`, `alert-mailer`, `cuirass`, `wireguard` unless changed (`systemctl edit unheaded-crypto-facts`). A directory that is not on a host reads 0 in `unheaded_crypto_dir_readable`. A file named as a private key is never opened; a `.pem` with a key beside its certificate is read for the certificate and counted as a key too. No file name, path or key is ever in a series; `sudo unheaded-crypto-facts --list` shows them to a person.

- Every value is from a fixed list, so a peer cannot make series. Its address is in the log line of a refusal, never in a label: one warning with the address, the profile, the reason and what was offered, at most five a second from one address.
- A certificate from before ADR-159 (ECDSA P-256) reads `below_policy` until it is reissued. It still works.
- Not counted: clients on Go's default transport that reach nothing but loopback, the PostgreSQL driver, SSH, and anything that is not one of our Go binaries. Layer B of ADR-160 is for those.

## Views

Two views of the same expressions, so a number on one is the number on the other (a test holds them together, `cmd/dashboard-backend/internal/server/crypto_board_test.go`):

| | |
|---|---|
| Grafana board **Crypto: Certificates, Keys and Links** | `config/grafana/provisioning/dashboards/kingdom/10_crypto.json`, uid `unheaded-crypto`: the first certificate to end per host (and each certificate on disk, and those a service has loaded), each key's age as a share of its limit, the services whose live links the inventory does not list and when that was last compared, where sshd offers a key exchange without a post-quantum part, TLS handshakes without one, handshakes by group and by the policy's verdict, and the age of each host's crypto facts |
| The dashboard's front page, tile **Crypto** | four lines in words and numbers from `GET /api/v1/crypto/summary` ([Service-Dashboard-Backend](Service-Dashboard-Backend)): certificates, keys, links, key exchange |
| Limits | the tile judges by the crypto policy of the dashboard's own process (this page, "Where it is read"), read at start. The board is a file: its colours and its key limits are the shipped policy's `cert_expiring_urgent`, `cert_expiring_warn` and `key_max_age`, and the test fails when `config/crypto-policy.yaml` changes and the board does not. A host whose own file has other thresholds sees them on the tile and not on the board, as with the generated alert rules |
| Not in either | the signers' own reports of their keys (`unheaded_key_created_seconds`; the alert `KeyOverAge` reads them), PostgreSQL's TLS (`huginn_pg_ssl_connections`), and anything layer B of ADR-160 would see |

## Alerts

`monitoring/prometheus/rules/crypto.yml` is generated from this policy: `go run ./cmd/crypto-inventory rules` after a change to a threshold or to the `https` jobs of `config/victoria/scrape.yml` (`scripts/check-crypto-inventory.sh` fails until then). A host whose own policy file has other thresholds than the repository's needs its rules generated from that file. None is mailed at once; they reach the daily digest, except the two marked information.

`CryptoBelowPolicy` and `CryptoDowngradeRefused` fire on a count that rose in 15 minutes, or on a series born with its first event (a restarted service's first one included). A target whose scrapes failed (one failure is enough: it leaves a stale marker) comes back with its old counts, which are not new: a count equal to the last one seen in the 7 days before, from a process with the same `process_start_time_seconds` as then, stays quiet (the decoy rules took such counts for new on 2026-12-15, and use the same guard). A restart in the gap, or a count that rose in it, fires; so does one that rose while Prometheus itself was down. Nothing the rules caught before is missed now. Still taken for new: an old count from a service that reports no `process_start_time_seconds`, and from a target gone more than 7 days. Every first-party service reports it: a unit with `ProcSubset=pid` (tyrin, wiki-server) hides `/proc/stat` and with it the boot time, so `pkg/metrics` then takes the boot time from the clocks (before 2026-12-19 those two reported none). A Prometheus without its history stays quiet for 15 minutes.

| Alert | It means | What to do |
|---|---|---|
| `CryptoBelowPolicy` | a TLS link was made with something the policy does not allow and no exception covers | the labels say what. `cert_alg="ECDSA-P256"`: the certificate is from before ADR-159, reissue it. Otherwise an old binary or a wrong setting. While a change is under way, add a dated exception |
| `CryptoDowngradeRefused` | a strict link refused a peer | find the address in the service's log ("TLS handshake refused by the crypto policy"). Ours: an old binary. Not ours: somebody tried |
| `MTLSNotRequired` | a service runs with `UNHEADED_TLS_MTLS_ENABLED` at `ask` or `false` | expected during a roll-out ([[Service Auth\|Service-Auth]], "Client certificates"); else give the callers certificates and unset it |
| `CryptoSuiteReorderLost` | a Go release undid the AES-256 order | build with the previous toolchain; see "AES-256 on Go" |
| `CertExpiring`, `CertExpiringUrgent`, `CertExpired` | a certificate, loaded by a process or on disk, is inside `cert_expiring_warn` or `cert_expiring_urgent`, or past its end | `sudo unheaded-crypto-facts --list` names the file; reissue with `cert-gen` or `scripts/gen-dev-certs.sh` |
| `KeyOverAge` | a key or pre-shared key is older than `key_max_age` | a signing key: "Rolling a signing key" above. A service key: `unheaded-keygen -rotate`. WireGuard's: `scripts/wireguard/rotate-psk.sh` |
| `KeyFileExposed` | a private key file is readable or writable by others | treat it as read: replace the key |
| `CryptoTelemetryAbsent` | a service scraped over TLS reports no crypto series for 30 minutes | it is down, built before ADR-160, or its observer is gone |
| `CryptoFactsStale` | a host's crypto facts are missing or over 45 minutes old, a source failed, or a directory holds more files than are looked at | `journalctl -u unheaded-crypto-facts` |
| `CryptoInventoryDrift` | the links that run are not the ones the inventory describes | `crypto-inventory reconcile` lists them: an old build is running, or the inventory misses a link |
| `CryptoInventoryStale` | the daily comparison has not succeeded for three days, never ran, or huginn is not reporting it | `journalctl -u unheaded-crypto-reconcile` |
| `SigningKeyEnding` | a scraped service holds an ML-DSA-65 key to sign with (or, where it reports no key age, signed with one in the last day) within 90 days of `accept_mldsa65_until` | "Rolling a signing key" above, now |
| `SSHClassicalOffered` (information) | sshd offers a key exchange without a post-quantum part | drop it when every client can do better |
| `CryptoOutboundClassical` (information) | part of a service's links to other people's servers had no hybrid | nothing: their server chose |

## Controls

Three controls in `compliance/catalog/controls.yaml` read the files the two timers write, through host probes (`pkg/compliance/crosswalk/collect/cryptoprobes.go`). `compliance-evidence` runs them, on its own host and over SSH; the host agent does not (they are not in the baseline). Each fails, never passes, when its file is missing or as old as its `Stale` alert calls old.

| Control | Probe | Hosts | Reads | Fails when |
|---|---|---|---|---|
| `UH-PKI-01` | `crypto-cert-not-urgent` | west, east | `unheaded_crypto_cert_not_after_seconds` in `crypto_facts.prom` | a certificate on disk ends within `cert_expiring_urgent`, or has ended |
| `UH-PKI-02` | `crypto-key-age` | west, east | `unheaded_crypto_key_oldest_seconds` in `crypto_facts.prom` | a key file is older than `key_max_age` for its kind; `other` is held to `signing_key`, as in `KeyOverAge`; `tls_key` and `wireguard_key` have no limit |
| `UH-PQC-04` | `crypto-links-reconciled` | west | `unheaded_crypto_inventory_drift` in `crypto_inventory.prom` | the daily comparison counts a live TLS link the inventory does not have |

- The thresholds are the probed host's: the probe carries `/etc/unheaded/crypto-policy.yaml` back and `pkg/cryptopolicy` loads it. No file: the shipped ones. A file that cannot be read or does not load fails the probe. A threshold looser than shipped passes what it allows, and the evidence detail says which. The alert rules come from the repository's policy, so a host whose file changes a threshold has a probe and an alert that judge by different numbers until its rules are generated from that file (Alerts, above).
- Also a failure: crypto facts over 45 minutes old, a comparison over 3 days old, a directory with more files than are looked at, no certificate (or no key of a limited kind) named at all.
- Not read by these: certificates and signing keys a process loaded from somewhere else (the alerts read those from each service's `/metrics`), and, for `UH-PQC-04`, anything but the TLS version and key-exchange group of the links VictoriaMetrics counted. It compares with the inventory, not with the policy file; a check of the handshake series against the policy needs an evidence kind that reads a metric series, and there is none yet.

## Where the profile cannot be met yet

ADR-159 ruling 5: build what a tool allows now; elsewhere use the best the tool has, with a note saying what to move to. The list of those places, each with its best setting today, the reason and what it waits for, is `compliance/crypto/exceptions.yaml`. `go run ./cmd/crypto-inventory exceptions` (in `scripts/check-crypto-inventory.sh`) fails when a row of the inventory is below the profile and no entry covers it, when an entry covers nothing any more, and when nobody has looked at an entry for 180 days.

---

> **Source:** [pkg/cryptopolicy/](../pkg/cryptopolicy/) · [config/crypto-policy.yaml](../config/crypto-policy.yaml) · [ADR-159](../docs/adr/ADR-159-cnsa2-as-the-built-in-crypto-profile.md) · [ADR-160](../docs/adr/ADR-160-crypto-observability.md) · [S-CNSA-NOW](../docs/battle-plans/S-CNSA-NOW-battle-plan.md) · [[Post-Quantum Key Exchange|Post-Quantum-Key-Exchange]]
