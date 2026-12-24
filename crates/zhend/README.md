# 真 zhend

**Layer 0 — Anti-fragile knowledge substrate for the Unheaded Protocol.**

Status (2026-12-22, ADR-021): built and tested in CI; not run as a service. Nothing in the Kingdom starts `zhend`; `cmd/zhen-agentd` is the Zhen daemon that runs.

The Library that cannot burn.

---

## What is Zhen?

Zhen (真, "truth/genuine") is a gossip-propagated, index-free, associative
knowledge system that sits beneath the Unheaded Protocol stack. It stores
content-addressed fragments that:

- **Propagate via gossip** — over UDP between peers
- **Surface through relevance** — not query, not index, but contextual attraction
- **Never die** — fragments migrate to deeper strata but are never deleted
- **Cannot be seized** — no root, no index, no single point of exfiltration

## Architecture

```
┌──────────────────────────────────────────────┐
│                 zhend daemon                 │
├─────────┬─────────┬─────────┬────────┬───────┤
│   pu    │   qi    │   de    │  jing  │  api  │
│  frag   │ gossip  │   rel   │  deep  │ grpc  │
│  store  │  (UDP)  │   emb   │  arch  │       │
├─────────┴─────────┴─────────┴────────┴───────┤
│            crypto (PQ signatures)            │
│             ML-DSA-65 | zeroize              │
└──────────────────────────────────────────────┘
```

Four subsystems were written and never spawned by the daemon: the QUIC server
(`api/quic.rs`), the Monad bridge (`monad/`), the topology observer
(`li/topology.rs`) and the strata snapshot history (`li/strata.rs`). They left
this crate on 2026-11-21 and are archived with their history in the sibling
repository `unheaded-zhend-subsystems`. `docs/adr/ADR-152-zhend-archived-subsystems.md`
at the repo root says how to bring one back.

### Module Breakdown

```
zhend/src/
├── pu/          # Pu (朴) — Fragment format (the Uncarved Block)
│   ├── fragment.rs  — Core Fragment type, BLAKE3 content addressing
│   ├── codec.rs     — Binary encode/decode with integrity verification
│   └── store.rs     — L1/L2/L3 tiered storage with sedimentation
├── qi/          # Qi (氣) — Gossip propagation (Vital Breath)
│   ├── gossip.rs    — SWIM-variant gossip engine, PQ admission control
│   ├── message.rs   — Wire protocol messages (DigestBatch, WantBatch, etc.)
│   ├── transport.rs — UDP transport layer with size limits
│   └── peer.rs      — Peer list management, liveness tracking
├── de/          # De (德) — Relevance engine (Virtue/Gravity)
│   ├── embedder.rs  — Embedding generation (ONNX-ready, stub for now)
│   ├── similarity.rs — Cosine similarity ranking
│   └── context.rs   — Context window management
├── jing/        # Jing (經) — Deep archive (the Classics)
│   ├── archive.rs   — Append-only L3 cold storage
│   └── pilgrimage.rs — Deep retrieval with progress streaming
├── crypto/      # Post-Quantum signatures
│   └── sign.rs      — ML-DSA-65 signatures, PeerIdentity
├── api/         # External interfaces
│   └── grpc.rs      — tonic gRPC service (Ingest, Surface, Status, Pilgrimage)
├── lib.rs       — Crate root, ZhenConfig, ZhenError
├── main.rs      — Daemon binary, CLI, subsystem orchestration
└── proto/       — Protobuf service definitions (zhen.v1)
```

### Data Flow

```
                Ingest
                  │
                  v
  ┌─────────────────────────────┐
  │     Fragment::new()         │  BLAKE3 hash = identity
  │     Embedder::embed()       │  Vector projection for De
  └──────────────┬──────────────┘
                 │
                 v
  ┌─────────────────────────────┐
  │     L1 (Hot) — mmap'd      │  Sub-ms access
  │         │                   │  Gossip source (Qi)
  │     sedimentation           │  Access-time driven
  │         │                   │
  │     L2 (Warm) — sled        │  Single-digit ms
  │         │                   │
  │     L3 (Cold) — archive     │  Append-only, deep retrieval
  └─────────────────────────────┘

  ┌─────────────────────────────┐
  │    Qi Gossip Engine         │
  │  1. Select random L1 frags  │
  │  2. Send BLAKE3 digests     │  Pull-on-demand (not push)
  │  3. Peers reply with "want" │
  │  4. Send full fragments     │
  │  5. PQ auth: admission ctrl │
  └─────────────────────────────┘
```

## Post-Quantum Cryptography

**Sacred Law: "That which remembers forever must be armored against forever."**

Zhen fragments are immortal. Classical asymmetric cryptography has a finite
lifetime against quantum adversaries (est. 5-15 years). This mismatch is
existential for a system designed to never forget.

What zhend uses:

| Operation | Algorithm | Standard |
|---|---|---|
| Digital signatures (peer identity) | ML-DSA-65 (Dilithium) | FIPS 204 |
| Content addressing | BLAKE3 (256-bit, quantum-safe) | -- |

zhend has no transport encryption: gRPC is plaintext on loopback and gossip is
UDP. The QUIC server and its TLS 1.3 on rustls left with the archive of
2026-11-21 (ADR-152).

Classical-only asymmetric crypto is **forbidden** for any operation protecting
data with lifetime > 1 year. The `pq` feature is enabled by default.

Fragment payloads are not encrypted. The hybrid ML-KEM-768 + X25519 key
encapsulation (`crypto/kem.rs`) and the AES-256-GCM sealed fragment envelope
(`crypto/envelope.rs`) had no callers and were deleted on 2026-11-18.

### Security

- `#![deny(unsafe_code)]` enforced at crate root
- Zero `unsafe` blocks in the codebase
- All network inputs treated as hostile with size validation
- Secret keys zeroized on drop
- See `SECURITY.md` for full security policy and threat model

## Mythological Foundation: Pillar 4 -- The Dao

| Concept | Chinese | Role |
|---------|---------|------|
| Zhen    | 真      | Layer 0 -- original truth before naming |
| Pu      | 朴      | Fragment format -- uncarved blocks |
| Qi      | 氣      | Gossip propagation -- vital breath |
| Wu Wei  | 無為    | No-index design -- non-action |
| De      | 德      | Relevance gravity -- context attracts |
| Jing    | 經      | Deep strata -- ancient knowledge |

## Quick Start

```bash
# Build (PQ enabled by default)
cargo build --release

# Build without PQ (graceful degradation, testing only)
cargo build --release --no-default-features

# Run with defaults
./target/release/zhend

# Run with custom config
./target/release/zhend \
  --data-dir /tmp/zhend \
  --grpc-addr [::1]:7300 \
  --gossip-addr [::]:7302 \
  --seed-peer [::1]:7302 \
  --gossip-fanout 3 \
  --gossip-interval-ms 1000 \
  --embedding-dims 384 \
  --log-format json

# Run tests
cargo test --all-features

# Run clippy
cargo clippy --all-targets --all-features

# Run benchmarks
cargo bench

# Security audit
cargo audit

# NixOS (flake)
nix build .#default
nix develop  # dev shell with all tools
```

### Usage Examples

**Ingest a fragment via gRPC (using grpcurl):**

```bash
# Ingest raw text
grpcurl -plaintext -d '{
  "payload": "'$(echo -n "the dao that can be named" | base64)'",
  "content_type": "text/plain"
}' [::1]:7300 zhen.v1.Zhen/Ingest

# Surface relevant fragments given a context embedding
grpcurl -plaintext -d '{
  "context_embedding": "'$(echo -n "knowledge" | base64)'",
  "top_k": 5,
  "min_de": 0.3
}' [::1]:7300 zhen.v1.Zhen/Surface

# Check node status
grpcurl -plaintext [::1]:7300 zhen.v1.Zhen/Status
```

**Multi-node gossip cluster:**

```bash
# Node A
zhend --data-dir /tmp/zhend-a --gossip-addr [::]:7302 --grpc-addr [::1]:7300

# Node B (seeds to A)
zhend --data-dir /tmp/zhend-b --gossip-addr [::]:7312 --grpc-addr [::1]:7310 \
  --seed-peer [::1]:7302

# Node C (seeds to A and B)
zhend --data-dir /tmp/zhend-c --gossip-addr [::]:7322 --grpc-addr [::1]:7320 \
  --seed-peer [::1]:7302 --seed-peer [::1]:7312

# Ingest on A, gossip propagates to B and C automatically
```

### NixOS Deployment

```nix
# In configuration.nix
imports = [ ./path/to/zhend/nix/module.nix ];

services.zhend = {
  enable = true;
  dataDir = "/var/lib/zhend";
  grpcAddr = "[::1]:7300";
  gossipAddr = "[::]:7302";
  seedPeers = [ "[fd00::2]:7302" "[fd00::3]:7302" ];
  embeddingModel = null;      # path to ONNX model, or null
  embeddingDims = 384;        # must match model
  gossipFanout = 3;
  gossipIntervalMs = 1000;
  l1ToL2Secs = 3600;          # 1 hour
  l2ToL3Secs = 604800;        # 1 week
  logFormat = "json";
};
```

Systemd hardening is applied automatically: `NoNewPrivileges`, `ProtectSystem=strict`,
`PrivateTmp`, `PrivateDevices`, `MemoryDenyWriteExecute`, `RestrictNamespaces`,
`RestrictAddressFamilies=AF_INET6 AF_UNIX`, `SystemCallFilter`, and more.

## Configuration

All configuration is available via CLI flags or the NixOS module. See `config.example.toml`
for a TOML configuration template.

| Field | CLI Flag | Default | Description |
|---|---|---|---|
| data_dir | `--data-dir` | `/var/lib/zhend` | Storage directory for all tiers |
| grpc_addr | `--grpc-addr` | `[::1]:7300` | gRPC listen address; off loopback needs `--grpc-allow-non-loopback` (no auth or TLS) |
| grpc_allow_non_loopback | `--grpc-allow-non-loopback` | `false` | Serve gRPC off loopback |
| gossip_addr | `--gossip-addr` | `[::]:7302` | UDP gossip listen address |
| seed_peers | `--seed-peer` | `[]` | Seed peers for mesh join (repeatable) |
| l1_to_l2_secs | `--l1-to-l2-secs` | `3600` | L1 to L2 sedimentation threshold |
| l2_to_l3_secs | `--l2-to-l3-secs` | `604800` | L2 to L3 sedimentation threshold |
| embedding_model | `--embedding-model` | `null` | ONNX model path (optional) |
| embedding_dims | `--embedding-dims` | `384` | Embedding vector dimensions |
| gossip_fanout | `--gossip-fanout` | `3` | Peers per gossip cycle |
| gossip_interval_ms | `--gossip-interval-ms` | `1000` | Gossip cycle interval (ms) |

## Status

Single-node gRPC store with UDP gossip. `cargo test --locked` runs 106 tests
(2026-11-21). Phases of the original plan, as they stand:

- Phase 0: Scaffold and build system
- Phase 1: Core storage (Pu) -- L1/L2/L3 tiered store, BLAKE3 content addressing
- Phase 2: Codec and fuzz testing -- bincode serialization, integrity verification
- Phase 3: Gossip engine (Qi) -- SWIM-variant gossip, peer management, message protocol
- Phase 4: Relevance engine (De) -- embedding, cosine similarity ranking
- Phase 5: Deep archive (Jing) -- L3 cold storage, pilgrimage retrieval
- Phase 6: Structure observation (Li) -- written, never spawned; archived 2026-11-21 (ADR-152)
- Phase 8: API layer -- gRPC (tonic). The QUIC (quinn) server was written, never spawned; archived 2026-11-21 (ADR-152)
- Phase 9: Post-quantum crypto -- ML-DSA-65 peer signatures (the hybrid KEM and sealed envelopes were deleted 2026-11-18: no callers)
- Phase 10: PQ gossip integration -- authenticated peer admission control
- Phase 11: Security review -- `deny(unsafe_code)`, input validation audit, SECURITY.md
- Phase 12: NixOS module verification -- hardening flags, config field coverage
- Phase 13: Documentation -- architecture docs, usage examples

Not done: Phase 7 (Monad bridge integration; the bridge code that existed had no
packet source and is in the same archive), Phase 14 (performance benchmarking).

## Dependencies

See `THIRD_PARTY.md` for the complete dependency inventory with licenses.
`sbom/SBOM.md` at the repo root gives the license of every crate in `Cargo.lock`
and names what is left for a person to rule on.

## License

GPL-3.0-or-later -- The Library cannot be enclosed.

Part of the [Unheaded Protocol](https://github.com/unheaded/unheaded).
