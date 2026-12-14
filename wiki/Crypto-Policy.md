# Crypto policy: what the Kingdom's links and signatures may use

*Draft, S-CNSA-NOW (ADR-159, ADR-160; both Proposed). This page grows with the sprint: the policy file and the TLS key-exchange profiles ([[Post-Quantum Key Exchange|Post-Quantum-Key-Exchange]]) read it today; the suite, the certificates, the signatures and the monitoring follow.*

One file states what each class of link may negotiate, which signature algorithms sign and verify, and the thresholds the monitoring reads. The profile is CNSA 2.0 (NSA's Commercial National Security Algorithm Suite 2.0): ML-KEM-1024, ML-DSA-87, AES-256, SHA-384. It is the only profile.

## Where it is read

| | |
|---|---|
| Shipped defaults | `config/crypto-policy.yaml`, built into every binary (`pkg/cryptopolicy`) |
| A host's own file | `/etc/unheaded/crypto-policy.yaml`. Absent: the shipped defaults |
| Another path | `UNHEADED_CRYPTO_POLICY=/path/to/file`. A file named this way that is missing is an error |
| A file that does not load | the binary does not start, and says which key and why. A policy that silently did not apply would be worse |
| At start | one log line: the profile, the source (`embedded` or the path), running and expired exceptions, and every threshold looser than shipped |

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
| `signatures.sign` | `ML-DSA-87` | what new signatures are made with | nothing: it is one value |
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
| On `strict` links | never honoured for key exchange: both ends are the Kingdom's own binaries, so there is nobody to wait for |
| Scope | a process reads one policy file. An exception for one service goes in that service's own file (in compose: a file mounted at `/etc/unheaded/crypto-policy.yaml`), as `config/logstore-writer/crypto-policy.yaml` does for Vector |

## Where the profile cannot be met yet

ADR-159 ruling 5: build what a tool allows now; elsewhere use the best the tool has, with a note saying what to move to. The list of those places, each with its reason and its note, is the sprint's exception list (to come with S-CNSA-NOW Phase 10).

---

> **Source:** [pkg/cryptopolicy/](../pkg/cryptopolicy/) · [config/crypto-policy.yaml](../config/crypto-policy.yaml) · [ADR-159](../docs/adr/ADR-159-cnsa2-as-the-built-in-crypto-profile.md) · [ADR-160](../docs/adr/ADR-160-crypto-observability.md) · [S-CNSA-NOW](../docs/battle-plans/S-CNSA-NOW-battle-plan.md) · [[Post-Quantum Key Exchange|Post-Quantum-Key-Exchange]]
