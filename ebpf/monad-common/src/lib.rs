// SPDX-License-Identifier: GPL-3.0-or-later
//! # monad-common
//!
//! Shared types for the **Unheaded Protocol Foundation**
//! (draft-bellis-unheaded-protocol-foundation-01).
//!
//! ## Wire Format
//!
//! The Monad is a 20-octet register file carried as an IPv6 Hop-by-Hop option.
//! Every Kingdom packet carries one.  eBPF programs at each hop read, compute
//! on, and write back the Monad at wire speed.
//!
//! ```text
//! IPv6 Fixed Header (40 octets)
//!   Next Header = 0 (Hop-by-Hop)
//!   Flow Label  = trace correlation (bpf_get_prandom_u32, set by Shield)
//!
//! Hop-by-Hop Options Header (24 octets)
//!   Next Header  = original transport protocol
//!   Hdr Ext Len  = 2 (2 × 8 bytes beyond the first 8 = 24 total)
//!   Opt Type     = MONAD_OPT_TYPE (action 00, change-en-route 1)
//!   Opt Data Len = 20
//!   [Monad: 20 bytes]
//!
//! Payload (TCP/UDP/etc)
//! ```
//!
//! ## Crate Compatibility
//!
//! This crate compiles for:
//! - `bpfel-unknown-none` — kernel-space eBPF programs (no_std, no alloc)
//! - any host target       — userspace tests, trace-collector, wotan bridge
//!
//! The `#![cfg_attr(not(test), no_std)]` gate keeps std out of BPF builds
//! while allowing normal `cargo test` on the host.

#![cfg_attr(not(test), no_std)]
#![cfg_attr(target_arch = "bpf", feature(asm_experimental_arch))]
#![deny(missing_docs)]

// ── Protocol version ─────────────────────────────────────────────────────────

/// Protocol version carried in `Monad.version` (offset 0x00).
/// Value 0x01 corresponds to draft-bellis-unheaded-protocol-foundation-01.
pub const MONAD_VERSION: u8 = 0x01;

// ── Hop-by-Hop option type ───────────────────────────────────────────────────

/// IPv6 Hop-by-Hop Option Type for the Monad.
///
/// Encoding per RFC 8200 §4.2 and RFC 9673 §6:
///   bits 7-6 (action):          00 — skip if unrecognized
///   bit  5   (change-en-route): 1  — option data MAY change at each hop
///   bits 4-0 (number):          0x1E (30) — locally assigned in limited domain
///
/// Binary: 0b0011_1110 = 0x3E
pub const MONAD_OPT_TYPE: u8 = 0x3E;

/// Fixed length of the Monad Option Data (octets 0x00–0x13 of the option body).
pub const MONAD_OPT_DATA_LEN: u8 = 20;

/// Hdr Ext Len value for the Hop-by-Hop Options header carrying the Monad.
/// Value 2 → 2 additional 8-octet units beyond the first 8 → total 24 octets.
pub const HBH_HDR_EXT_LEN: u8 = 2;

/// Total size of the Hop-by-Hop Options header including the Monad (octets).
pub const HBH_TOTAL_LEN: usize = 24;

/// Size of the Monad register file (octets).
pub const MONAD_SIZE: usize = 20;

/// IPv6 Next Header value for Hop-by-Hop Options (RFC 8200 §4.3).
pub const IPV6_NEXTHDR_HBH: u8 = 0;

/// IPv6 fixed header size (octets).
pub const IPV6_FIXED_HDR_LEN: usize = 40;

// ── Monad field offsets ───────────────────────────────────────────────────────
//
// These constants give BPF programs fast, fixed-offset access to each Monad
// register without decoding the struct.  They mirror the [Monad] field layout
// byte-for-byte and are verified by the test suite.

/// Offset of the Version field (raw, not exponent-encoded).
pub const OFF_VERSION: usize = 0x00;
/// Offset of the Src Service ID field (exponent-encoded).
pub const OFF_SRC_SERVICE_ID: usize = 0x01;
/// Offset of the Dst Service ID field (exponent-encoded).
pub const OFF_DST_SERVICE_ID: usize = 0x02;
/// Offset of the Hop Count field (raw u8, incremented by each hop).
pub const OFF_HOP_COUNT: usize = 0x03;
/// Offset of the QoS Class field (exponent-encoded).
pub const OFF_QOS_CLASS: usize = 0x04;
/// Offset of the Flow Action field (exponent-encoded).
pub const OFF_FLOW_ACTION: usize = 0x05;
/// Offset of the Circuit State field (exponent-encoded).
pub const OFF_CIRCUIT_STATE: usize = 0x06;
/// Offset of the Flags bitfield.
pub const OFF_FLAGS: usize = 0x07;
/// Offset of the Latency Hint field (u16, network byte order, raw).
pub const OFF_LATENCY_HINT: usize = 0x08;
/// Offset of the Deployment Ring field (exponent-encoded).
pub const OFF_DEPLOY_RING: usize = 0x0A;
/// Offset of the Mesh Flags field (exponent-encoded).
pub const OFF_MESH_FLAGS: usize = 0x0B;
/// Offset of the Src Prefix Lo field (low octet of Kingdom ULA source subnet).
pub const OFF_SRC_PREFIX_LO: usize = 0x0C;
/// Offset of the Dst Prefix Lo field (low octet of Kingdom ULA destination subnet).
pub const OFF_DST_PREFIX_LO: usize = 0x0D;
/// Offset of Scratch[0] (general-purpose exponent register 0).
pub const OFF_SCRATCH_0: usize = 0x0E;
/// Offset of Scratch[1] (general-purpose exponent register 1).
pub const OFF_SCRATCH_1: usize = 0x0F;
/// Offset of Scratch[2] (general-purpose exponent register 2).
pub const OFF_SCRATCH_2: usize = 0x10;
/// Offset of Scratch[3] (general-purpose exponent register 3).
pub const OFF_SCRATCH_3: usize = 0x11;
/// Offset of the Checksum field (CRC-16/CCITT over octets 0x00–0x11).
pub const OFF_CHECKSUM: usize = 0x12;

/// Number of bytes protected by the Monad checksum (octets 0x00 through 0x11).
pub const MONAD_CRC_DATA_LEN: usize = 18;

// ── Phase 1.7 Gate D — xv6 fs.img read-only walker ──────────────────────────

/// Pure xv6 `fs.img` inode/dirent address arithmetic for Gate D's
/// `open`/`read`/`fstat` (unit-tested off-target; see module docs).
pub mod fs_walk;

/// Pure per-process file-descriptor table: descriptor-kind constants, slot
/// math, free-slot policy, and the off-target inode-state model (Gate D).
pub mod fdtable;

// ── qos-ebpf token bucket ────────────────────────────────────────────────────

/// Pure token-bucket refill step used by `qos-ebpf` (unit-tested off-target).
pub mod token_bucket;

// ── hop-ebpf check policy (ADR-125) ─────────────────────────────────────────

/// Which mode drops, the scope ruling for the four unchecked classes, and the
/// ANOMALY rate limit, as `hop-ebpf` runs them (unit-tested off-target).
pub mod hop;

/// Option steps, zone masks and the shared-counter add, host-testable.
pub mod packet;

// ── S5 — MBC cartridges (ADR-108) ───────────────────────────────────────────

/// Cartridge interpreter step, shared by `cartridge-ebpf` and the host
/// reference so a run replays bit-for-bit (ADR-108).
pub mod cart;

// ── Monad Flags bitfield ──────────────────────────────────────────────────────

/// Flags bitfield constants for [`Monad::flags`] (offset [`OFF_FLAGS`]).
pub mod flags {
    /// CHAOS (bit 7): set by Yaldabaoth chaos injection.  This packet was
    /// deliberately modified.  All downstream hops observe this flag.
    pub const CHAOS: u8 = 0x80;

    /// CANARY (bit 6): packet belongs to a canary deployment path.
    pub const CANARY: u8 = 0x40;

    /// TRACED (bit 5): every hop MUST emit a full Anamnesis event for this packet.
    pub const TRACED: u8 = 0x20;

    /// ENCRYPT (bit 4): intra-Kingdom TLS payload.
    pub const ENCRYPT: u8 = 0x10;

    /// SAMPLED (bit 3): packet selected for statistical sampling.
    pub const SAMPLED: u8 = 0x08;

    /// MIRROR (bit 2): this is a mirror copy; the original does not carry this flag.
    pub const MIRROR: u8 = 0x04;

    /// CUSTOM (bit 1): Scratch and Checksum fields carry exponent-encoded values
    /// rather than their default semantics (§BPF-Edge-Codec).
    pub const CUSTOM: u8 = 0x02;

    /// RSVD (bit 0): reserved, MUST be zero.
    pub const RSVD: u8 = 0x01;

    /// Mask of all defined flag bits.
    pub const ALL_DEFINED: u8 = CHAOS | CANARY | TRACED | ENCRYPT | SAMPLED | MIRROR | CUSTOM;
}

// ── Anamnesis event types ─────────────────────────────────────────────────────

/// Event type values emitted to per-CPU Anamnesis ring buffers: the
/// foundation-06 "Anamnesis Event Types" registry.
///
/// Objects built before S-TRUE-WIRE (Step 91, 2026-10-27) emitted
/// `Birth = 0x01, Hop = 0x02, Death = 0x03` on the spec's COMPUTED, WOTAN_RD
/// and WOTAN_WR codes; E4 (2026-10-26) had already moved CHAOS and ANOMALY.
/// The spec wins: Shield ingress emits `Born`, hop programs `Computed` (a hop
/// executes its Shim step), Shield egress `Died`. [`EventType::from_legacy_u8`]
/// decodes the old numbering for one release.
#[repr(u8)]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum EventType {
    /// `EVENT_BORN`: Shield ingress inserted the Monad (packet birth).
    Born = 0x00,
    /// `EVENT_COMPUTED`: a hop program executed its Shim step, Monad updated.
    #[default]
    Computed = 0x01,
    /// `EVENT_WOTAN_RD`: Wotan memory read. No producer yet.
    WotanRd = 0x02,
    /// `EVENT_WOTAN_WR`: Wotan memory write. No producer yet.
    WotanWr = 0x03,
    /// `EVENT_CHAOS`: the chaos subsystem (Yaldabaoth) modified the packet.
    Chaos = 0x04,
    /// `EVENT_ROLLBACK`: Monad rolled back. No producer yet.
    Rollback = 0x05,
    /// `EVENT_DIED`: Shield egress stripped the Monad (packet death).
    Died = 0x06,
    /// `EVENT_KEY_OP`: PQC key lifecycle event. No producer yet.
    KeyOp = 0x07,
    /// `EVENT_ANOMALY`: checksum failure, unknown Sophia key, decode error.
    Anomaly = 0x08,
}

impl EventType {
    /// Parse a foundation-06 event type.  Returns `None` for unregistered values.
    #[inline]
    pub const fn from_u8(v: u8) -> Option<Self> {
        match v {
            0x00 => Some(Self::Born),
            0x01 => Some(Self::Computed),
            0x02 => Some(Self::WotanRd),
            0x03 => Some(Self::WotanWr),
            0x04 => Some(Self::Chaos),
            0x05 => Some(Self::Rollback),
            0x06 => Some(Self::Died),
            0x07 => Some(Self::KeyOp),
            0x08 => Some(Self::Anomaly),
            _ => None,
        }
    }

    /// Parse an event type written by a pre-S-TRUE-WIRE object (Birth 0x01,
    /// Hop 0x02, Death 0x03, Chaos 0x04, Anomaly 0x08). The two numberings
    /// overlap, so the caller must know the producer is legacy. Removed one
    /// release after S-TRUE-WIRE.
    #[inline]
    pub const fn from_legacy_u8(v: u8) -> Option<Self> {
        match v {
            0x01 => Some(Self::Born),
            0x02 => Some(Self::Computed),
            0x03 => Some(Self::Died),
            0x04 => Some(Self::Chaos),
            0x08 => Some(Self::Anomaly),
            _ => None,
        }
    }
}

// ── Protocol error codes ──────────────────────────────────────────────────────

/// Unheaded Protocol Error Codes (foundation-06 §Error Code Registry,
/// `docs/protocol/error-registry.md`). The 13 normative codes; 0x0D is
/// reserved, 0x0E-0x1E unallocated, 0x1F/0xFF greasing, 0x20-0xFE private use,
/// and none of those parse. The Go twin is `pkg/protocol/errors`; both are
/// tested against the registry text.
#[repr(u8)]
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ErrorCode {
    /// NO_ERROR: no error.
    NoError = 0x00,
    /// CRC_VALIDATION_FAILED: Monad CRC-16/CCITT mismatch (Flow).
    CrcValidationFailed = 0x01,
    /// VERSION_NOT_SUPPORTED: Monad version is not 0x01 (Domain).
    VersionNotSupported = 0x02,
    /// FLOW_LABEL_INVALID: flow label out of range or unallocated (Flow).
    FlowLabelInvalid = 0x03,
    /// ARITHMETIC_OVERFLOW: exponent decoding or bytecode arithmetic overflow (Flow).
    ArithmeticOverflow = 0x04,
    /// WOTAN_BOUNDS_CHECK_FAILED: Wotan helper offset out of bounds (Flow).
    WotanBoundsCheckFailed = 0x05,
    /// MULTIPLE_HBH_HEADERS: more than one HbH header (Domain).
    MultipleHbhHeaders = 0x06,
    /// UNKNOWN_CRITICAL_TLV: unknown TLV with the critical bit set (Domain).
    UnknownCriticalTlv = 0x07,
    /// WAL_SEQNO_DISCONTINUITY: WAL sequence gap (Domain).
    WalSeqnoDiscontinuity = 0x08,
    /// INSUFFICIENT_BUFFER_SPACE: no room for the Monad or a table entry (System).
    InsufficientBufferSpace = 0x09,
    /// FLOW_STATE_CORRUPTION: Wotan flow state invalid (Flow).
    FlowStateCorruption = 0x0A,
    /// TLS_HANDSHAKE_FAILURE: TLS/QUIC handshake error (Domain).
    TlsHandshakeFailure = 0x0B,
    /// QUIC_VERSION_MISMATCH: QUIC version negotiation failed (Domain).
    QuicVersionMismatch = 0x0C,
}

impl ErrorCode {
    /// Parse from raw u8. `None` for reserved, unallocated, greasing and
    /// private-use values.
    #[inline]
    pub const fn from_u8(v: u8) -> Option<Self> {
        match v {
            0x00 => Some(Self::NoError),
            0x01 => Some(Self::CrcValidationFailed),
            0x02 => Some(Self::VersionNotSupported),
            0x03 => Some(Self::FlowLabelInvalid),
            0x04 => Some(Self::ArithmeticOverflow),
            0x05 => Some(Self::WotanBoundsCheckFailed),
            0x06 => Some(Self::MultipleHbhHeaders),
            0x07 => Some(Self::UnknownCriticalTlv),
            0x08 => Some(Self::WalSeqnoDiscontinuity),
            0x09 => Some(Self::InsufficientBufferSpace),
            0x0A => Some(Self::FlowStateCorruption),
            0x0B => Some(Self::TlsHandshakeFailure),
            0x0C => Some(Self::QuicVersionMismatch),
            _ => None,
        }
    }

    /// The registry name (`CRC_VALIDATION_FAILED`, ...).
    pub const fn name(self) -> &'static str {
        match self {
            Self::NoError => "NO_ERROR",
            Self::CrcValidationFailed => "CRC_VALIDATION_FAILED",
            Self::VersionNotSupported => "VERSION_NOT_SUPPORTED",
            Self::FlowLabelInvalid => "FLOW_LABEL_INVALID",
            Self::ArithmeticOverflow => "ARITHMETIC_OVERFLOW",
            Self::WotanBoundsCheckFailed => "WOTAN_BOUNDS_CHECK_FAILED",
            Self::MultipleHbhHeaders => "MULTIPLE_HBH_HEADERS",
            Self::UnknownCriticalTlv => "UNKNOWN_CRITICAL_TLV",
            Self::WalSeqnoDiscontinuity => "WAL_SEQNO_DISCONTINUITY",
            Self::InsufficientBufferSpace => "INSUFFICIENT_BUFFER_SPACE",
            Self::FlowStateCorruption => "FLOW_STATE_CORRUPTION",
            Self::TlsHandshakeFailure => "TLS_HANDSHAKE_FAILURE",
            Self::QuicVersionMismatch => "QUIC_VERSION_MISMATCH",
        }
    }
}

#[cfg(test)]
mod error_code_registry_tests {
    use super::ErrorCode;

    /// docs/protocol/error-registry.md, read at compile time of the host test
    /// only (the BPF build never sees it).
    const REGISTRY_MD: &str = include_str!("../../../docs/protocol/error-registry.md");

    /// Parse the single-code rows `| 0xNN | Level | NAME | ...` of Section 1.
    fn registry_rows() -> std::vec::Vec<(u8, std::string::String)> {
        let mut rows = std::vec::Vec::new();
        let mut in_table = false;
        for line in REGISTRY_MD.lines() {
            if line.starts_with("### Error Code Table") {
                in_table = true;
                continue;
            }
            if in_table && line.starts_with("### ") {
                break;
            }
            if !in_table {
                continue;
            }
            let cols: std::vec::Vec<&str> = line.split('|').map(|c| c.trim()).collect();
            if cols.len() < 5 {
                continue;
            }
            let code = cols[1];
            if code.len() != 4 || !code.starts_with("0x") {
                continue; // header, separator or a range row
            }
            if let Ok(v) = u8::from_str_radix(&code[2..], 16) {
                rows.push((v, cols[3].into()));
            }
        }
        rows
    }

    #[test]
    fn error_codes_match_registry() {
        let rows = registry_rows();
        assert_eq!(rows.len(), 16, "0x00-0x0D plus two greasing rows");
        let mut standard = 0;
        for (code, name) in &rows {
            match ErrorCode::from_u8(*code) {
                Some(ec) => {
                    assert_eq!(ec as u8, *code);
                    assert_eq!(ec.name(), name.as_str(), "code 0x{code:02x}");
                    standard += 1;
                }
                None => assert!(
                    *code > 0x0C,
                    "registry code 0x{code:02x} ({name}) has no ErrorCode variant"
                ),
            }
        }
        assert_eq!(standard, 13, "the 13 normative codes 0x00-0x0C");
    }

    #[test]
    fn non_standard_codes_do_not_parse() {
        for v in 0x0Du8..=0xFF {
            assert!(ErrorCode::from_u8(v).is_none(), "0x{v:02x}");
        }
    }
}

// ── Yaldabaoth chaos modes ────────────────────────────────────────────────────

/// Chaos injection modes for the Yaldabaoth subsystem (TC egress hook).
#[repr(u8)]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum ChaosMode {
    /// XOR a random byte in Monad offsets 0x01–0x11 with a random mask.
    /// Checksum is NOT recomputed — the corruption is intentional.
    #[default]
    BitFlip = 0x01,
    /// Use TC scheduling to add a configurable microsecond delay.
    Delay = 0x02,
    /// Clone the packet via bpf_clone_redirect to the same interface.
    Duplicate = 0x03,
    /// Zero out Monad octets 0x08 through 0x13 (Latency Hint through Checksum).
    Truncate = 0x04,
    /// Set the CHAOS flag without any other modification.
    ChaosMarker = 0x05,
}

// ── Well-known Sophia key values ──────────────────────────────────────────────

/// Common values for the exponent-encoded Circuit State field.
pub mod circuit_state {
    /// Circuit is closed — normal traffic flow.
    pub const CLOSED: u8 = 0x01;
    /// Circuit is open — traffic is blocked (too many failures).
    pub const OPEN: u8 = 0x02;
    /// Circuit is half-open — probe traffic allowed for recovery testing.
    pub const HALF_OPEN: u8 = 0x03;
}

/// Values of the exponent-encoded Flow Action field: the foundation-06
/// "Monad Flow Actions" registry.
///
/// Before S-TRUE-WIRE (Step 84, 2026-10-27) these were FORWARD 0x01, TRACE
/// 0x02, SAMPLE 0x03, MIRROR 0x04, DROP 0x05; the spec wins (the E4 rule), so a
/// zeroed Monad now reads as FORWARD. [`flow_action::from_legacy`] decodes the
/// old numbering for one release.
pub mod flow_action {
    /// FORWARD: forward the packet normally (the default).
    pub const FORWARD: u8 = 0x00;
    /// TRACE: full event logging to Anamnesis.
    pub const TRACE: u8 = 0x01;
    /// SAMPLE: probabilistic event logging.
    pub const SAMPLE: u8 = 0x02;
    /// DROP: discard the packet.
    pub const DROP: u8 = 0x03;
    /// MIRROR: clone to a monitoring interface.
    pub const MIRROR: u8 = 0x04;
    /// RATE_LIMIT: apply the rate limiting policy.
    pub const RATE_LIMIT: u8 = 0x05;
    /// REDIRECT: redirect to an alternate destination.
    pub const REDIRECT: u8 = 0x06;
    /// INJECT: inject a synthetic packet.
    pub const INJECT: u8 = 0x07;
    /// KEY_ROTATE: PQC key rotation event.
    pub const KEY_ROTATE: u8 = 0x10;
    /// KEY_REVOKE: PQC key revocation event.
    pub const KEY_REVOKE: u8 = 0x11;
    /// KEY_DISTRIBUTE: PQC key distribution event.
    pub const KEY_DISTRIBUTE: u8 = 0x12;
    /// KEY_VERIFY: PQC key verification event.
    pub const KEY_VERIFY: u8 = 0x13;
    /// KEY_CHALLENGE: PQC challenge-response.
    pub const KEY_CHALLENGE: u8 = 0x14;

    /// True when `v` is a registered flow action (0x00-0x07, 0x10-0x14).
    #[inline(always)]
    pub const fn is_registered(v: u8) -> bool {
        v <= INJECT || (v >= KEY_ROTATE && v <= KEY_CHALLENGE)
    }

    /// Map a flow-action byte written by a pre-S-TRUE-WIRE producer to its
    /// foundation-06 value. The numberings overlap (legacy SAMPLE 0x03 is
    /// spec DROP), so the caller must know the producer is legacy.
    #[inline]
    pub const fn from_legacy(v: u8) -> Option<u8> {
        match v {
            0x01 => Some(FORWARD),
            0x02 => Some(TRACE),
            0x03 => Some(SAMPLE),
            0x04 => Some(MIRROR),
            0x05 => Some(DROP),
            _ => None,
        }
    }
}

/// Common values for the exponent-encoded Deployment Ring field.
pub mod deploy_ring {
    /// Production traffic — full stability guarantees.
    pub const PRODUCTION: u8 = 0x01;
    /// Canary ring — small percentage of production traffic.
    pub const CANARY: u8 = 0x02;
    /// Staging ring — pre-production validation.
    pub const STAGING: u8 = 0x03;
    /// Development ring — unrestricted experimentation.
    pub const DEVELOPMENT: u8 = 0x04;
}

// ── CRC-16/CCITT ─────────────────────────────────────────────────────────────

/// CRC-16/CCITT (polynomial 0x1021, initial value 0xFFFF).
///
/// Covers Monad octets 0x00 through 0x11 (18 bytes, the first 18 of the 20-byte
/// register file).  No final XOR, no input/output reflection — standard
/// CRC-16/CCITT (also known as CRC-16/IBM-3740, CRC-CCITT-FALSE).
///
/// Computation cost: ~50 ns for 18 bytes on modern x86 hardware.
pub struct CrcCcitt;

impl CrcCcitt {
    const POLY: u16 = 0x1021;
    const INIT: u16 = 0xFFFF;

    /// Compute CRC-16/CCITT over `data`.
    ///
    /// # Examples
    ///
    /// ```
    /// # use monad_common::CrcCcitt;
    /// let crc = CrcCcitt::compute(b"123456789");
    /// assert_eq!(crc, 0x29B1); // Standard CCITT check value
    /// ```
    #[inline]
    pub fn compute(data: &[u8]) -> u16 {
        let mut crc = Self::INIT;
        let mut i = 0;
        // Manual loop for no_std — cannot use Iterator in BPF context
        while i < data.len() {
            crc ^= (data[i] as u16) << 8;
            let mut j = 0;
            while j < 8 {
                if crc & 0x8000 != 0 {
                    crc = (crc << 1) ^ Self::POLY;
                } else {
                    crc <<= 1;
                }
                j += 1;
            }
            i += 1;
        }
        crc
    }

    /// Compute CRC-16/CCITT over a fixed-size 18-byte slice (the protected
    /// portion of the Monad register file).
    #[inline]
    pub fn compute_monad(data: &[u8; MONAD_CRC_DATA_LEN]) -> u16 {
        Self::compute(data)
    }
}

// ── Monad: 20-byte register file ──────────────────────────────────────────────

/// The Monad — the 20-octet register file carried in every Kingdom packet.
///
/// Layout (from draft-bellis-unheaded-protocol-foundation-01 §3.3):
///
/// ```text
///  0                   1                   2                   3
///  0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1
/// +-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
/// |    Version    | Src Service ID| Dst Service ID|   Hop Count   |
/// +-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
/// |   QoS Class   |  Flow Action  | Circuit State |     Flags     |
/// +-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
/// |        Latency Hint           |  Deploy Ring  |  Mesh Flags   |
/// +-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
/// | Src Prefix Lo | Dst Prefix Lo |  Scratch [0]  |  Scratch [1]  |
/// +-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
/// |  Scratch [2]  |  Scratch [3]  |           Checksum            |
/// +-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
/// ```
///
/// All fields are stored in network byte order (big-endian).
/// `latency_hint` and `checksum` are big-endian u16.
///
/// Use [`Monad::new`] to construct with default values and correct version.
/// Use [`Monad::compute_checksum`] / [`Monad::verify_checksum`] for integrity.
/// Use [`Monad::increment_hop`] for per-hop processing.
#[repr(C)]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Monad {
    /// Version (raw, not exponent-encoded).  MUST be [`MONAD_VERSION`] (0x01).
    pub version: u8,

    /// Src Service ID (exponent-encoded, Sophia `service_identity` dict).
    pub src_service_id: u8,

    /// Dst Service ID (exponent-encoded, Sophia `service_identity` dict).
    pub dst_service_id: u8,

    /// Hop Count (raw u8).  Zero at Shield ingress, incremented each hop.
    pub hop_count: u8,

    /// QoS Class (exponent-encoded).
    pub qos_class: u8,

    /// Flow Action (exponent-encoded, see [`flow_action`] mod).
    pub flow_action: u8,

    /// Circuit State (exponent-encoded, see [`circuit_state`] mod).
    pub circuit_state: u8,

    /// Flags bitfield (raw).  See [`flags`] mod for bit definitions.
    pub flags: u8,

    /// Latency Hint (raw u16, network byte order).  Upstream latency in µs.
    pub latency_hint: [u8; 2],

    /// Deployment Ring (exponent-encoded, see [`deploy_ring`] mod).
    pub deploy_ring: u8,

    /// Mesh Flags (exponent-encoded).
    pub mesh_flags: u8,

    /// Src Prefix Lo — low octet of the Kingdom ULA source subnet identifier.
    pub src_prefix_lo: u8,

    /// Dst Prefix Lo — low octet of the Kingdom ULA destination subnet identifier.
    pub dst_prefix_lo: u8,

    /// Scratch registers [0..3] — general-purpose exponent-encoded GP-regs.
    /// These are the hot registers for the Doom-over-IPv6 computational PoC:
    /// `scratch[0:1]` = accumulator pair, `scratch[2:3]` = address register pair.
    pub scratch: [u8; 4],

    /// Checksum (CRC-16/CCITT over `Monad` octets 0x00–0x11, network byte order).
    /// When [`flags::CUSTOM`] is set, these two bytes carry exponent-encoded keys.
    pub checksum: [u8; 2],
}

// Compile-time layout assertions — no runtime cost.
// These will fail to compile if the struct layout is wrong.
const _: () = {
    let m = Monad {
        version: 0,
        src_service_id: 0,
        dst_service_id: 0,
        hop_count: 0,
        qos_class: 0,
        flow_action: 0,
        circuit_state: 0,
        flags: 0,
        latency_hint: [0; 2],
        deploy_ring: 0,
        mesh_flags: 0,
        src_prefix_lo: 0,
        dst_prefix_lo: 0,
        scratch: [0; 4],
        checksum: [0; 2],
    };
    // Size check — must be exactly 20 bytes
    let _ = [(); MONAD_SIZE - core::mem::size_of::<Monad>()];
    let _ = [(); core::mem::size_of::<Monad>() - MONAD_SIZE];
    let _ = m;
};

impl Monad {
    /// Construct a Monad initialized for Shield ingress.
    ///
    /// Fields not provided by the caller are zeroed.  Checksum is NOT computed
    /// by this constructor — call [`Monad::recompute_checksum`] after filling in
    /// the service IDs and other fields.
    #[inline]
    pub const fn new() -> Self {
        Self {
            version: MONAD_VERSION,
            src_service_id: 0,
            dst_service_id: 0,
            hop_count: 0,
            qos_class: 0,
            flow_action: flow_action::FORWARD,
            circuit_state: circuit_state::CLOSED,
            flags: 0,
            latency_hint: [0; 2],
            deploy_ring: deploy_ring::PRODUCTION,
            mesh_flags: 0,
            src_prefix_lo: 0,
            dst_prefix_lo: 0,
            scratch: [0; 4],
            checksum: [0; 2],
        }
    }

    /// Serialize the Monad to a 20-byte array.
    #[inline]
    pub const fn to_bytes(&self) -> [u8; MONAD_SIZE] {
        [
            self.version,
            self.src_service_id,
            self.dst_service_id,
            self.hop_count,
            self.qos_class,
            self.flow_action,
            self.circuit_state,
            self.flags,
            self.latency_hint[0],
            self.latency_hint[1],
            self.deploy_ring,
            self.mesh_flags,
            self.src_prefix_lo,
            self.dst_prefix_lo,
            self.scratch[0],
            self.scratch[1],
            self.scratch[2],
            self.scratch[3],
            self.checksum[0],
            self.checksum[1],
        ]
    }

    /// Deserialize a Monad from a 20-byte array.
    #[inline]
    pub const fn from_bytes(b: [u8; MONAD_SIZE]) -> Self {
        Self {
            version: b[0],
            src_service_id: b[1],
            dst_service_id: b[2],
            hop_count: b[3],
            qos_class: b[4],
            flow_action: b[5],
            circuit_state: b[6],
            flags: b[7],
            latency_hint: [b[8], b[9]],
            deploy_ring: b[10],
            mesh_flags: b[11],
            src_prefix_lo: b[12],
            dst_prefix_lo: b[13],
            scratch: [b[14], b[15], b[16], b[17]],
            checksum: [b[18], b[19]],
        }
    }

    /// Read the Latency Hint as a native u16 (converts from network byte order).
    #[inline]
    pub const fn latency_hint_u16(&self) -> u16 {
        u16::from_be_bytes(self.latency_hint)
    }

    /// Set the Latency Hint from a native u16 (converts to network byte order).
    #[inline]
    pub fn set_latency_hint(&mut self, us: u16) {
        self.latency_hint = us.to_be_bytes();
    }

    /// Read the Checksum as a native u16 (converts from network byte order).
    #[inline]
    pub const fn checksum_u16(&self) -> u16 {
        u16::from_be_bytes(self.checksum)
    }

    /// Return the 18-byte slice protected by the CRC (offsets 0x00–0x11).
    #[inline]
    pub fn crc_region(&self) -> [u8; MONAD_CRC_DATA_LEN] {
        let b = self.to_bytes();
        let mut out = [0u8; MONAD_CRC_DATA_LEN];
        let mut i = 0;
        while i < MONAD_CRC_DATA_LEN {
            out[i] = b[i];
            i += 1;
        }
        out
    }

    /// Compute and store the CRC-16/CCITT checksum in `self.checksum`.
    ///
    /// Called after any Monad field modification.  In eBPF, called at the end
    /// of per-hop processing before returning XDP_PASS.
    #[inline]
    pub fn recompute_checksum(&mut self) {
        let region = self.crc_region();
        let crc = CrcCcitt::compute_monad(&region);
        self.checksum = crc.to_be_bytes();
    }

    /// Closes a changed Monad: recomputes the checksum, unless CUSTOM is set.
    /// Then the checksum octets carry exponent keys, and a CRC written over
    /// them would destroy what they say.
    #[inline]
    pub fn reseal(&mut self) {
        if !self.has_flag(flags::CUSTOM) {
            self.recompute_checksum();
        }
    }

    /// Verify the CRC-16/CCITT checksum.  Returns `true` if valid.
    ///
    /// In eBPF, called at the start of per-hop processing before reading any
    /// Monad field.  A `false` return triggers an [`EventType::Anomaly`] event.
    ///
    /// Note: if [`flags::CUSTOM`] is set, the checksum field carries exponent
    /// keys instead; the caller is responsible for skipping this check.
    #[inline]
    pub fn verify_checksum(&self) -> bool {
        let region = self.crc_region();
        let expected = CrcCcitt::compute_monad(&region);
        expected == self.checksum_u16()
    }

    /// Increment the Hop Count, saturating at 255.
    ///
    /// Called at each Kingdom hop after checksum verification and before
    /// component-specific logic.  Recompute the checksum after.
    #[inline]
    pub fn increment_hop(&mut self) {
        self.hop_count = self.hop_count.saturating_add(1);
    }

    /// Test whether a flag bit is set.  Use constants from the [`flags`] module.
    #[inline]
    pub const fn has_flag(&self, bit: u8) -> bool {
        self.flags & bit != 0
    }

    /// Set a flag bit.
    #[inline]
    pub fn set_flag(&mut self, bit: u8) {
        self.flags |= bit;
    }

    /// Clear a flag bit.
    #[inline]
    pub fn clear_flag(&mut self, bit: u8) {
        self.flags &= !bit;
    }

    /// Read Scratch[0:1] as a big-endian u16 accumulator pair.
    /// Used by the Doom-over-IPv6 PoC CPU program.
    #[inline]
    pub const fn scratch_r0(&self) -> u16 {
        u16::from_be_bytes([self.scratch[0], self.scratch[1]])
    }

    /// Write Scratch[0:1] as a big-endian u16.
    #[inline]
    pub fn set_scratch_r0(&mut self, v: u16) {
        let b = v.to_be_bytes();
        self.scratch[0] = b[0];
        self.scratch[1] = b[1];
    }

    /// Read Scratch[2:3] as a big-endian u16 address register pair.
    #[inline]
    pub const fn scratch_r1(&self) -> u16 {
        u16::from_be_bytes([self.scratch[2], self.scratch[3]])
    }

    /// Write Scratch[2:3] as a big-endian u16.
    #[inline]
    pub fn set_scratch_r1(&mut self, v: u16) {
        let b = v.to_be_bytes();
        self.scratch[2] = b[0];
        self.scratch[3] = b[1];
    }

    /// Returns `true` if this Monad has a valid version and default flags.
    #[inline]
    pub const fn is_valid(&self) -> bool {
        self.version == MONAD_VERSION && (self.flags & flags::RSVD) == 0
    }
}

// ── Hop-by-Hop Options Header carrying the Monad ────────────────────────────

/// IPv6 Hop-by-Hop Options Header containing the Monad option (24 octets total).
///
/// Structure:
/// ```text
/// Octet 0:   Next Header (original transport protocol, e.g., 6=TCP, 17=UDP)
/// Octet 1:   Hdr Ext Len = 2  (2 additional 8-octet units beyond first 8)
/// Octet 2:   Opt Type = MONAD_OPT_TYPE (0x3E)
/// Octet 3:   Opt Data Len = 20
/// Octets 4–23: Monad register file (20 bytes)
/// ```
///
/// This header is inserted by Shield XDP ingress and stripped by Shield TC egress.
#[repr(C)]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct HopByHopHeader {
    /// Next Header — the original transport protocol number (saved from IPv6 fixed header).
    pub next_header: u8,
    /// Hdr Ext Len — MUST be [`HBH_HDR_EXT_LEN`] (2).
    pub hdr_ext_len: u8,
    /// Option Type — MUST be [`MONAD_OPT_TYPE`] (0x3E).
    pub opt_type: u8,
    /// Option Data Length — MUST be [`MONAD_OPT_DATA_LEN`] (20).
    pub opt_data_len: u8,
    /// The Monad register file (20 bytes of option data).
    pub monad: Monad,
}

const _: () = {
    let _ = [(); HBH_TOTAL_LEN - core::mem::size_of::<HopByHopHeader>()];
    let _ = [(); core::mem::size_of::<HopByHopHeader>() - HBH_TOTAL_LEN];
};

impl HopByHopHeader {
    /// Construct a default HBH header for Shield ingress insertion.
    #[inline]
    pub const fn new(next_header: u8) -> Self {
        Self {
            next_header,
            hdr_ext_len: HBH_HDR_EXT_LEN,
            opt_type: MONAD_OPT_TYPE,
            opt_data_len: MONAD_OPT_DATA_LEN,
            monad: Monad::new(),
        }
    }

    /// Serialize to 24 bytes.
    #[inline]
    pub fn to_bytes(&self) -> [u8; HBH_TOTAL_LEN] {
        let mut out = [0u8; HBH_TOTAL_LEN];
        out[0] = self.next_header;
        out[1] = self.hdr_ext_len;
        out[2] = self.opt_type;
        out[3] = self.opt_data_len;
        let m = self.monad.to_bytes();
        let mut i = 0;
        while i < MONAD_SIZE {
            out[4 + i] = m[i];
            i += 1;
        }
        out
    }
}

// ── Anamnesis Event ──────────────────────────────────────────────────────────

/// Anamnesis event emitted to per-CPU ring buffers by every eBPF interaction.
///
/// Exactly 32 bytes — fits within a single x86 cache line.
///
/// Structure (from draft-bellis §6.1):
/// ```text
/// [0..8]:   timestamp_ns  — bpf_ktime_get_ns()
/// [8]:      event_type    — EventType enum value
/// [9]:      hop_id        — which hop emitted this event (Sophia-assigned)
/// [10..12]: flow_label_lo — low 16 bits of IPv6 Flow Label (trace correlation)
/// [12..32]: monad         — full 20-byte Monad snapshot
/// ```
///
/// The Flow Label from the IPv6 fixed header is the primary correlation key:
/// all Anamnesis events sharing a Flow Label belong to the same traced flow.
/// Head-based sampling uses `flow_label % divisor`.
#[repr(C)]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct AnamnesisEvent {
    /// Kernel timestamp at time of event (bpf_ktime_get_ns, nanoseconds).
    pub timestamp_ns: u64,

    /// Event type (Birth, Hop, Death, Anomaly, Chaos).
    pub event_type: u8,

    /// Hop ID — the Sophia-assigned identifier of the hop that emitted this event.
    pub hop_id: u8,

    /// Low 16 bits of the IPv6 Flow Label (trace correlation key).
    /// Full 20-bit flow label: `(flow_label_hi_nibble << 16) | u16::from_be_bytes(flow_label_lo)`.
    pub flow_label_lo: [u8; 2],

    /// Complete 20-byte Monad snapshot at the time of the event.
    pub monad: Monad,
}

const _: () = {
    let _ = [(); 32 - core::mem::size_of::<AnamnesisEvent>()];
    let _ = [(); core::mem::size_of::<AnamnesisEvent>() - 32];
};

impl AnamnesisEvent {
    /// Construct an Anamnesis event.
    #[inline]
    pub const fn new(
        timestamp_ns: u64,
        event_type: EventType,
        hop_id: u8,
        flow_label: u32,
        monad: Monad,
    ) -> Self {
        let flow_lo = (flow_label & 0xFFFF) as u16;
        Self {
            timestamp_ns,
            event_type: event_type as u8,
            hop_id,
            flow_label_lo: flow_lo.to_be_bytes(),
            monad,
        }
    }

    /// Read the flow label low 16 bits as a native u16.
    #[inline]
    pub const fn flow_label_u16(&self) -> u16 {
        u16::from_be_bytes(self.flow_label_lo)
    }

    /// Head-based sampling decision.  Returns `true` if this flow should be
    /// sampled, given a `divisor` (e.g., 1 = 100%, 10 = ~10%).
    #[inline]
    pub const fn should_sample(&self, divisor: u16) -> bool {
        if divisor == 0 {
            return false;
        }
        self.flow_label_u16().is_multiple_of(divisor)
    }
}

// ── Sophia BPF map entry ─────────────────────────────────────────────────────

/// Value type for Sophia lookup dictionaries (BPF_MAP_TYPE_HASH, key u8).
///
/// Each exponent-encoded field in the Monad is a u8 key into a Sophia map.
/// The map returns a [`SophiaEntry`] describing the key's semantics.
///
/// BPF map definition (kernel side):
/// ```c
/// struct {
///     __uint(type, BPF_MAP_TYPE_HASH);
///     __uint(max_entries, 256);
///     __type(key, u8);
///     __type(value, struct sophia_entry);
/// } sophia_service_identity SEC(".maps");
/// ```
#[repr(C)]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct SophiaEntry {
    /// Sub-dictionary identifier for compositional lookup chains (0 = leaf).
    pub dict_id: u8,
    /// Reserved for alignment and future use.
    pub _pad: [u8; 1],
    /// Numeric metadata (e.g., port number, weight, priority).
    pub meta: u16,
    /// Opaque extended value (endpoint address, policy ID, etc.).
    pub value: u32,
    /// Human-readable name for dashboard display (null-terminated, ASCII).
    pub name: [u8; 24],
}

const _: () = {
    let _ = [(); 32 - core::mem::size_of::<SophiaEntry>()];
    let _ = [(); core::mem::size_of::<SophiaEntry>() - 32];
};

// ── CPU State & Compute Events (Doom-over-IPv6 PoC) ───────────────────────

/// CPU state for a single MBC compute flow, keyed by IPv6 flow label.
/// Stored in BPF cpu_map (BPF_MAP_TYPE_HASH, max=256 flows).
/// Persists across packet hops — this IS the CPU register file.
#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct CpuState {
    /// General purpose registers r0–r15 (32-bit each).  r15 = SP.
    pub regs: [u32; 16],
    /// Program counter (index into rom_map).
    pub pc: u32,
    /// Status flags: bit 0=Z, bit 1=N, bit 2=C.
    pub flags: u8,
    /// 1 if waiting for cache miss to be serviced.
    pub stalled: u8,
    /// 1 if HALT syscall executed.
    pub halted: u8,
    /// Padding byte for alignment.
    pub _pad: u8,
    /// bpf_ktime_get_ns() value, sleep if < now.
    pub sleep_until: u64,
    /// Total instructions executed (for IPS stats).
    pub insn_count: u64,
    /// L1 cache hits.
    pub cache_hits: u64,
    /// L1 cache misses.
    pub cache_misses: u64,
    /// Non-zero when an interrupt is waiting to be serviced.
    pub interrupt_pending: u8,
    /// Vector number of the pending interrupt (e.g. 0x20 = timer).
    pub interrupt_vector: u8,
    /// Non-zero when the CPU will accept interrupts (interrupt-enable flag).
    pub interrupts_enabled: u8,
    /// Padding for alignment.
    pub _pad2: u8,
    /// Tick counter for timer interrupt generation.
    pub tick_counter: u32,
}

/// Keyboard state written by Wotan, read by BPF SYSCALL 0x02.
/// Stored in kbd_map (BPF_MAP_TYPE_ARRAY, index 0).
#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct KeyboardState {
    /// Keycode.
    pub key: u32,
    /// 1=pressed, 0=released.
    pub pressed: u32,
    /// Monotonically increasing, BPF checks if changed.
    pub sequence: u64,
}

/// CPU state flag bit positions.
pub mod cpu_flags {
    /// Zero flag (Z): set when the result of the last ALU op was zero.
    pub const ZERO: u8 = 0b001;
    /// Negative flag (N): set when the MSB of the last result is 1.
    pub const NEGATIVE: u8 = 0b010;
    /// Carry flag (C): set on unsigned overflow/borrow.
    pub const CARRY: u8 = 0b100;
}

/// Register aliases for CpuState.
pub const REG_SP: usize = 15;
/// Default program counter value (start of ROM).
pub const REG_PC_DEFAULT: u32 = 0;
/// Default stack pointer value (top of RAM).
pub const REG_SP_DEFAULT: u32 = 0xFFFF_0000;

// ── Compute engine Anamnesis event types ────────────────────────────────────

/// Compute engine event type: one MBC instruction executed.
pub const EVENT_COMPUTE_HOP: u8 = 0x10;
/// Compute engine event type: L1 cache miss, addr emitted to Wotan.
pub const EVENT_CACHE_MISS: u8 = 0x11;
/// Compute engine event type: dirty page written, Wotan flushes to L2.
pub const EVENT_MEM_WRITE: u8 = 0x12;
/// Compute engine event type: Wotan staged a page into L1.
pub const EVENT_MEM_STAGED: u8 = 0x13;
/// Compute engine event type: SYSCALL DG_DrawFrame emitted.
pub const EVENT_SCREEN_WRITE: u8 = 0x14;
/// Compute engine event type: SYSCALL DG_GetKey executed.
pub const EVENT_KEY_READ: u8 = 0x15;
/// Compute engine event type: HALT syscall.
pub const EVENT_COMPUTE_HALT: u8 = 0x16;
/// Compute engine event type: stall (cache miss, sleep).
pub const EVENT_COMPUTE_STALL: u8 = 0x17;
/// Compute engine event type: TTY write (console output via SYS_WRITE to fd 1/2).
pub const EVENT_TTY_WRITE: u8 = 0x18;
/// Compute engine event type: scheduler context switch (Level 4c).
pub const EVENT_CONTEXT_SWITCH: u8 = 0x19;

/// Emitted by monad-cpu-ebpf via BPF ring buffer on every instruction executed.
/// Also used for CACHE_MISS events (with instruction=0).
/// Total size: 8+1+1+2+4+4+4+(16*4)+1+1+4 = 96 bytes
#[repr(C)]
#[derive(Clone, Copy, Default)]
pub struct ComputeHopEvent {
    /// Kernel timestamp at time of event (bpf_ktime_get_ns, nanoseconds).
    pub timestamp_ns: u64,
    /// Event type (EVENT_COMPUTE_HOP, EVENT_CACHE_MISS, etc.).
    pub event_type: u8,
    /// Which namespace/hop (0-5 for 6-hop ring).
    pub hop_id: u8,
    /// Padding for alignment.
    pub _pad: [u8; 2],
    /// IPv6 flow label.
    pub flow_label: u32,
    /// Program counter.
    pub pc: u32,
    /// Raw MBC instruction word (0 for CACHE_MISS).
    pub instruction: u32,
    /// Full register snapshot at time of event.
    pub regs: [u32; 16],
    /// CPU flags.
    pub flags: u8,
    /// 1=L1 hit, 0=miss (for stats).
    pub cache_hit: u8,
    /// For CACHE_MISS events: the address that missed.
    pub miss_addr: u32,
}

/// Emitted by monad-cpu-ebpf for MEM_WRITE events (dirty writeback to Wotan L2).
#[repr(C)]
#[derive(Clone, Copy)]
pub struct MemWriteEvent {
    /// Kernel timestamp at time of event (bpf_ktime_get_ns, nanoseconds).
    pub timestamp_ns: u64,
    /// Event type (EVENT_MEM_WRITE).
    pub event_type: u8,
    /// Padding for alignment.
    pub _pad: [u8; 3],
    /// IPv6 flow label.
    pub flow_label: u32,
    /// Memory address being written.
    pub addr: u32,
    /// 1=byte, 2=halfword, 4=word.
    pub size: u8,
    /// Padding for alignment.
    pub _pad2: [u8; 3],
    /// Value being written.
    pub value: u32,
}

// ── MBC CPU state (Doom-over-IPv6 PoC) ───────────────────────────────────────

/// General-purpose registers for the MBC ISA VM.
///
/// 16 registers, 32-bit.  r15 is the stack pointer (SP alias).
/// Carried in a Sophia BPF hash map keyed by IPv6 Flow Label,
/// providing per-flow isolated execution contexts.
pub const MBC_REG_COUNT: usize = 16;

/// CPU state for the Monad Bytecode (MBC) virtual machine.
///
/// Stored in `cpu_map: BPF_MAP_TYPE_HASH<u32 (flow_label), MbcCpuState>`.
/// Each Kingdom hop reads this state, executes one instruction, and writes it back.
///
/// Includes L1 cache statistics for memory hierarchy visibility.
/// See doom-over-ipv6-plan.md Phase D3/D4 for the full execution model.
#[repr(C)]
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct MbcCpuState {
    /// General purpose registers r0–r15 (32-bit each).  r15 = SP.
    pub regs: [u32; MBC_REG_COUNT],
    /// Program counter — index into `rom_map`.
    pub pc: u32,
    /// Status flags: bit 0=Zero (Z), bit 1=Negative (N), bit 2=Carry (C).
    pub flags: u8,
    /// `1` when the CPU has executed a HALT instruction.
    pub halted: u8,
    /// `1` when waiting for cache miss to be serviced by Wotan (D-003).
    pub stalled: u8,
    /// Padding byte for alignment.
    pub _pad: u8,
    /// "Sleep until" timestamp (bpf_ktime_get_ns, nanoseconds).
    /// When non-zero, the CPU skips execution until this time is reached.
    pub sleep_until_ns: u64,
    /// Total instructions executed (for IPS stats).
    pub insn_count: u64,
    /// L1 cache hits.
    pub cache_hits: u64,
    /// L1 cache misses.
    pub cache_misses: u64,
    /// Non-zero when an interrupt is waiting to be serviced.
    pub interrupt_pending: u8,
    /// Vector number of the pending interrupt (e.g. 0x20 = timer).
    pub interrupt_vector: u8,
    /// Non-zero when the CPU will accept interrupts (interrupt-enable flag).
    pub interrupts_enabled: u8,
    /// Padding for alignment.
    pub _pad2: u8,
    /// Tick counter for timer interrupt generation.
    pub tick_counter: u32,
    /// Program break address (heap end) for SYS_BRK.
    /// Default: 0x0040_0000 (4 MiB — above .text/.data/.bss, start of heap).
    pub program_break: u32,
    /// Exit code from SYS_EXIT (stored when halted via exit syscall).
    pub exit_code: u32,
    /// Current process ID (0-3, max 4 processes). Level 4c scheduler.
    pub current_pid: u8,
    /// Number of active processes (1 = no scheduling). Level 4c scheduler.
    pub num_processes: u8,
    /// MMU enabled flag (0 = flat addressing / Doom mode, 1 = paging active). Level 4d.
    pub mmu_enabled: u8,
    /// Padding for alignment before page_dir_base.
    pub _pad3: u8,
    /// Physical address of page directory (base of two-level page table). Level 4d.
    pub page_dir_base: u32,
    // ── ASCEND-LINUX additions (ADR-067) ─────────────────────────────────
    /// Current privilege level (RV32 standard): 0=M, 1=S, 3=U. Multi-ring
    /// kingdom per ADR-067 Decision 1. Single-ring kingdoms set this to S.
    pub priv_level: u8,
    /// Padding for alignment before reservation_address (1 of 3).
    pub _pad4: u8,
    /// Padding for alignment before reservation_address (2 of 3).
    pub _pad5: u8,
    /// Padding for alignment before reservation_address (3 of 3).
    pub _pad6: u8,
    /// LR.W reservation address (per-CPU). 0xFFFF_FFFF = no active
    /// reservation. Cleared by IRQ entry, context switch, or any write
    /// to the reserved address by any CPU. ADR-067 Decision 4.
    pub reservation_address: u32,
    // ── Phase 1.7 Gate B (ADR-077): per-process RV2MBC base, ASCEND-only ──
    /// Per-process offset into the shared RV2MBC_MAP. Every indirect-branch
    /// lookup becomes `RV2MBC_MAP[rv2mbc_base + (rv_addr >> 2)]`, giving each
    /// resident program (init, sh, ...) a disjoint region so their colliding
    /// RV-word-0 entry ranges coexist. Restored on ctx switch from PROC_TABLE.
    #[cfg(feature = "ascend-linux")]
    pub rv2mbc_base: u32,
    /// Padding to keep `size_of % 8 == 0` (136 → 144, since 140 is not 8-aligned).
    #[cfg(feature = "ascend-linux")]
    pub _pad7: [u8; 4],
}

// ABI tripwire: the two layouts diverge only by the trailing 8 bytes.
// If either drifts, the build fails here (ADR-077 §5).
#[cfg(not(feature = "ascend-linux"))]
const _: () = assert!(core::mem::size_of::<MbcCpuState>() == 136);
#[cfg(feature = "ascend-linux")]
const _: () = assert!(core::mem::size_of::<MbcCpuState>() == 144);

/// Default initial program break address (4 MiB).
pub const DEFAULT_PROGRAM_BREAK: u32 = 0x0040_0000;

impl Default for MbcCpuState {
    fn default() -> Self {
        Self {
            regs: [0; MBC_REG_COUNT],
            pc: 0,
            flags: 0,
            halted: 0,
            stalled: 0,
            _pad: 0,
            sleep_until_ns: 0,
            insn_count: 0,
            cache_hits: 0,
            cache_misses: 0,
            interrupt_pending: 0,
            interrupt_vector: 0,
            interrupts_enabled: 0,
            _pad2: 0,
            tick_counter: 0,
            program_break: DEFAULT_PROGRAM_BREAK,
            exit_code: 0,
            current_pid: 0,
            num_processes: 1,
            mmu_enabled: 0,
            _pad3: 0,
            page_dir_base: 0,
            // ASCEND-LINUX defaults (ADR-067)
            priv_level: 0, // M-mode at boot per UPC Boot Protocol v2
            _pad4: 0,
            _pad5: 0,
            _pad6: 0,
            reservation_address: 0xFFFF_FFFF, // no active reservation
            // ASCEND-LINUX Phase 1.7 default (ADR-077): pid 0 (init) sits at
            // base 0, so its RV2MBC lookups are identity — unchanged from today.
            #[cfg(feature = "ascend-linux")]
            rv2mbc_base: 0,
            #[cfg(feature = "ascend-linux")]
            _pad7: [0; 4],
        }
    }
}

/// MBC CPU flags — stored in `MbcCpuState.flags`.
pub mod mbc_flags {
    /// Zero flag (Z): set when the result of the last ALU op was zero.
    pub const Z: u8 = 0x01;
    /// Negative flag (N): set when the MSB of the last result is 1.
    pub const N: u8 = 0x02;
    /// Carry flag (C): set on unsigned overflow/borrow.
    pub const C: u8 = 0x04;
    /// Interrupt enable flag (IF): set when interrupts are enabled.
    pub const IF: u8 = 0x08;
}

/// MBC instruction word (32-bit fixed-width encoding).
///
/// Encoding format:
/// ```text
/// [31..24]: opcode (u8)
/// [23..20]: dst register (4 bits)
/// [19..16]: src register (4 bits)
/// [15..0]:  immediate / address / branch offset (u16)
/// ```
///
/// For branch instructions, the immediate is a signed 16-bit PC-relative offset.
/// For load/store, it is a 16-bit base address.
#[repr(transparent)]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct MbcInsn(pub u32);

impl MbcInsn {
    /// Decode the opcode field (bits 31–24).
    #[inline]
    pub const fn opcode(&self) -> u8 {
        ((self.0 >> 24) & 0xFF) as u8
    }

    /// Decode the destination register (bits 23–20).
    #[inline]
    pub const fn dst(&self) -> u8 {
        ((self.0 >> 20) & 0x0F) as u8
    }

    /// Decode the source register (bits 19–16).
    #[inline]
    pub const fn src(&self) -> u8 {
        ((self.0 >> 16) & 0x0F) as u8
    }

    /// Decode the immediate / address / offset (bits 15–0).
    #[inline]
    pub const fn imm16(&self) -> u16 {
        (self.0 & 0xFFFF) as u16
    }

    /// Decode the immediate as a signed 16-bit branch offset.
    #[inline]
    pub const fn imm16_signed(&self) -> i16 {
        self.imm16() as i16
    }

    /// Encode a new instruction word.
    #[inline]
    pub const fn encode(opcode: u8, dst: u8, src: u8, imm: u16) -> Self {
        Self(
            ((opcode as u32) << 24)
                | (((dst & 0x0F) as u32) << 20)
                | (((src & 0x0F) as u32) << 16)
                | (imm as u32),
        )
    }
}

/// MBC opcode values.
pub mod mbc_opcodes {
    // ── No-op ─────────────────────────────────────────────────
    /// No operation.  CPU advances PC, no other side effects.
    pub const NOP: u8 = 0x00;

    // ── Arithmetic ────────────────────────────────────────────
    /// `dst = dst + src`
    pub const ADD: u8 = 0x01;
    /// `dst = dst - src`
    pub const SUB: u8 = 0x02;
    /// `dst = dst * src`
    pub const MUL: u8 = 0x03;
    /// `dst = dst / src`  (unsigned)
    pub const DIV: u8 = 0x04;
    /// `dst = dst % src`  (unsigned)
    pub const MOD: u8 = 0x05;
    /// `dst = -dst`
    pub const NEG: u8 = 0x06;

    // ── Logical / bitwise ─────────────────────────────────────
    /// `dst = dst & src`
    pub const AND: u8 = 0x07;
    /// `dst = dst | src`
    pub const OR: u8 = 0x08;
    /// `dst = dst ^ src`
    pub const XOR: u8 = 0x09;
    /// `dst = ~dst`
    pub const NOT: u8 = 0x0A;
    /// `dst = dst << imm16`
    pub const SHL: u8 = 0x0B;
    /// `dst = dst >> imm16`  (logical)
    pub const SHR: u8 = 0x0C;
    /// `dst = dst >> imm16`  (arithmetic, sign-extending)
    pub const SAR: u8 = 0x0D;

    // ── Stack operations ───────────────────────────────────────
    /// `SP -= 1; ram[SP] = regs[dst]` (push register to stack)
    pub const PUSH: u8 = 0x1A;
    /// `regs[dst] = ram[SP]; SP += 1` (pop stack to register)
    pub const POP: u8 = 0x1B;

    // ── Extended immediate ────────────────────────────────────
    /// `regs[dst][31:16] = imm16` (load upper 16 bits, preserving lower 16)
    pub const LOAD_IMM32: u8 = 0x1C;
    /// `dst = dst + sign_extend(imm16)` (add immediate)
    pub const ADDI: u8 = 0x1D;

    // ── Register-based shifts ──────────────────────────────────
    /// `dst = dst << (src & 31)` (shift left by register)
    pub const SHLR: u8 = 0x36;
    /// `dst = dst >> (src & 31)` (logical shift right by register)
    pub const SHRR: u8 = 0x37;
    /// `dst = dst >> (src & 31)` (arithmetic shift right by register, sign-extending)
    pub const SARR: u8 = 0x38;
    /// `dst = (int64(dst) * int64(src)) >> 32` (upper 32 bits of signed multiply)
    pub const MULH: u8 = 0x39;
    /// `dst = (uint64(dst) * uint64(src)) >> 32` (upper 32 bits of unsigned multiply)
    pub const MULHU: u8 = 0x3A;

    // ── Register operations ────────────────────────────────────
    /// `dst = src`
    pub const MOV: u8 = 0x0E;
    /// `dst = zero_extend(imm16)`
    pub const MOVI: u8 = 0x0F;

    // ── Comparison ─────────────────────────────────────────────
    /// `flags = cmp(dst, src)` (sets Z, N, C without storing result)
    pub const CMP: u8 = 0x10;

    // ── Branch ─────────────────────────────────────────────────
    /// `pc += imm16_signed` (unconditional)
    pub const JMP: u8 = 0x20;
    /// `if Z: pc += imm16_signed`
    pub const JZ: u8 = 0x21;
    /// `if !Z: pc += imm16_signed`
    pub const JNZ: u8 = 0x22;
    /// `if N: pc += imm16_signed`
    pub const JN: u8 = 0x23;
    /// `if !N: pc += imm16_signed`
    pub const JP: u8 = 0x24;
    /// `if C: pc += imm16_signed`
    pub const JC: u8 = 0x25;
    /// `if !C: pc += imm16_signed`
    pub const JNC: u8 = 0x26;
    /// Push PC+1 to stack, then `pc = imm16`
    pub const CALL: u8 = 0x27;
    /// Pop PC from stack
    pub const RET: u8 = 0x28;
    /// `pc = regs[dst]` (indirect jump — jump to register)
    pub const JMPR: u8 = 0x29;
    /// `push(PC+1); pc = regs[dst]` (indirect call — call register)
    pub const CALLR: u8 = 0x2A;

    // ── Memory ─────────────────────────────────────────────────
    /// `dst = ram_map[src + imm16]`  (32-bit load)
    pub const LD: u8 = 0x30;
    /// `ram_map[dst + imm16] = src`  (32-bit store)
    pub const ST: u8 = 0x31;
    /// `dst = zero_extend(ram_map[src + imm16])`  (byte load)
    pub const LDB: u8 = 0x32;
    /// `ram_map[dst + imm16] = src & 0xFF`  (byte store)
    pub const STB: u8 = 0x33;
    /// `dst = zero_extend(ram_map[src + imm16])` (16-bit load)
    pub const LDH: u8 = 0x34;
    /// `ram_map[dst + imm16] = src & 0xFFFF`  (16-bit store)
    pub const STH: u8 = 0x35;

    // ── Interrupts ──────────────────────────────────────────────
    /// `INT imm8` — software interrupt. Push flags+PC, jump to IVT[imm].
    pub const INT: u8 = 0x17;
    /// `IRET` — return from interrupt. Pop PC+flags, re-enable interrupts.
    pub const IRET: u8 = 0x18;

    // ── Atomic operations (Level 6 — single-core safe via CLI/STI) ──
    /// `CLI` — Clear interrupt flag (disable interrupts).
    /// Used as the "lock" half of atomic operations on a single-core UPC.
    pub const CLI: u8 = 0x3B;
    /// `STI` — Set interrupt flag (enable interrupts).
    /// Used as the "unlock" half of atomic operations on a single-core UPC.
    pub const STI: u8 = 0x3C;
    /// `XCHG dst, [src+imm]` — Atomic exchange.
    /// `tmp = dst; dst = RAM[src+imm]; RAM[src+imm] = tmp`
    pub const XCHG: u8 = 0x3D;
    /// `CAS` — Compare-and-swap.
    /// `old = RAM[r1]; if old == r0 then RAM[r1] = r2, set Z; r0 = old`
    pub const CAS: u8 = 0x3E;

    // ── Memory ordering (ASCEND-LINUX, ADR-067 Decision 5) ─────
    /// `FENCE` — Full memory barrier. Ensures all preceding loads/stores
    /// complete before any subsequent loads/stores. RV32 `FENCE.I` aliases
    /// to this opcode; MBC has no separate I-cache.
    pub const FENCE: u8 = 0x3F;

    // ── System ─────────────────────────────────────────────────
    /// Invoke I/O callback.  `imm16` = syscall number (see `mbc_syscalls`).
    pub const SYSCALL: u8 = 0x40;

    // ── Privilege transitions (ASCEND-LINUX, ADR-067 Decision 1) ──
    /// `MRET` — Machine-mode return. Pops MEPC into PC, restores prior
    /// privilege from MSTATUS.MPP. Used by Linux when M-mode trap handler
    /// returns to S-mode kernel.
    pub const MRET: u8 = 0x47;
    /// `SRET` — Supervisor-mode return. Pops SEPC into PC, restores prior
    /// privilege from SSTATUS.SPP. Used on every syscall return + IRQ
    /// return when the prior context was U-mode userspace.
    pub const SRET: u8 = 0x48;

    // ── Atomic LR/SC (ASCEND-LINUX, ADR-067 Decision 4) ────────
    /// `LR.W rd, rs1` — Load-Reserved Word. `rd = RAM[rs1]`; mark `rs1`
    /// as reserved on this CPU. Reservation cleared on context switch,
    /// IRQ, or any CPU's write to `rs1`.
    pub const LR_W: u8 = 0x49;
    /// `SC.W rd, rs1, rs2` — Store-Conditional Word. If reservation on
    /// `rs1` still valid: `RAM[rs1] = rs2; rd = 0` (success). Else
    /// `rd = 1` (failure). RV32-A standard atomic primitive.
    pub const SC_W: u8 = 0x4A;

    /// Halt execution.  Sets `MbcCpuState.halted = 1`.
    pub const HALT: u8 = 0xFF;
}

/// MBC syscall numbers (value in `r0` at time of SYSCALL instruction).
pub mod mbc_syscalls {
    /// `DG_DrawFrame()` — copy pixel buffer from ram_map to screen_map.
    /// `r1` = pointer to pixel buffer in ram_map address space.
    pub const SYS_DRAW_FRAME: u32 = 0x01;
    /// `DG_GetKey()` — read from kbd_map.
    /// Returns: `r0` = key scancode, `r1` = 1 if pressed / 0 if released.
    pub const SYS_GET_KEY: u32 = 0x02;
    /// `DG_GetTicksMs()` — `r0 = bpf_ktime_get_ns() / 1_000_000`.
    pub const SYS_GET_TICKS: u32 = 0x03;
    /// `DG_SleepMs(ms)` — set `sleep_until = now + r0 * 1_000_000`.
    pub const SYS_SLEEP: u32 = 0x04;
}

/// Linux-compatible syscall numbers for INT 0x80 dispatch (Level 4b).
///
/// These follow the i386 ABI syscall numbering so that MBC programs compiled
/// from C with a Linux-compatible libc can issue standard syscalls via INT 0x80
/// with the syscall number in r0 and arguments in r1-r3.
pub mod mbc_linux_syscalls {
    /// `exit(status)` — halt CPU with exit code.
    pub const SYS_EXIT: u32 = 1;
    /// `read(fd, buf, count)` — read from file descriptor.
    pub const SYS_READ: u32 = 3;
    /// `write(fd, buf, count)` — write to file descriptor.
    pub const SYS_WRITE: u32 = 4;
    /// `open(path, flags, mode)` — open a file.
    pub const SYS_OPEN: u32 = 5;
    /// `close(fd)` — close a file descriptor.
    pub const SYS_CLOSE: u32 = 6;
    /// `waitpid(pid, status, options)` — wait for child process.
    pub const SYS_WAITPID: u32 = 7;
    /// `execve(path, argv, envp)` — execute a program.
    pub const SYS_EXECVE: u32 = 11;
    /// `getpid()` — get process (instance) ID.
    pub const SYS_GETPID: u32 = 20;
    /// `brk(addr)` — set/query program break (heap end).
    pub const SYS_BRK: u32 = 45;
    /// `ioctl(fd, request, arg)` — device control.
    pub const SYS_IOCTL: u32 = 54;
    /// `mmap(addr, len, prot, flags, fd, offset)` — map memory.
    pub const SYS_MMAP: u32 = 90;
    /// `munmap(addr, len)` — unmap memory.
    pub const SYS_MUNMAP: u32 = 91;
    /// `fork()` — create child process (simplified clone for Level 4c scheduler).
    pub const SYS_FORK: u32 = 2;
    /// `clone(flags, stack, ptid, tls, ctid)` — create child process/thread.
    pub const SYS_CLONE: u32 = 120;
    /// `uname(buf)` — get system information.
    pub const SYS_UNAME: u32 = 122;
    /// `writev(fd, iov, iovcnt)` — write scatter/gather.
    pub const SYS_WRITEV: u32 = 146;
    /// `sched_yield()` — yield the processor.
    pub const SYS_SCHED_YIELD: u32 = 158;
    /// `nanosleep(req, rem)` — high-resolution sleep.
    pub const SYS_NANOSLEEP: u32 = 162;
    /// `clock_gettime(clk_id, tp)` — get clock time.
    pub const SYS_CLOCK_GETTIME: u32 = 265;

    /// `vfork()` — create child process, suspend parent until child exits/execve.
    /// Like fork but parent is suspended until child calls SYS_EXIT or SYS_EXECVE.
    /// Simpler than full vfork (no shared address space) — sufficient for uClinux boot.
    pub const SYS_VFORK: u32 = 190;

    /// Custom: read a 512-byte block from the ramdisk.
    /// r1=block_num, r2=buf_addr (destination in RAM).
    pub const SYS_READ_BLOCK: u32 = 200;
    /// Custom: write a 512-byte block to the ramdisk.
    /// r1=block_num, r2=buf_addr (source in RAM).
    pub const SYS_WRITE_BLOCK: u32 = 201;

    /// ENOSYS errno value — returned for unimplemented syscalls.
    pub const ENOSYS: u32 = 38;
    /// EIO errno value — returned for I/O errors (e.g., invalid block number).
    pub const EIO: u32 = 5;

    // ── Trivial FUZIX syscall stubs (Level 5c) ────────────────────────────
    /// `lseek(fd, offset, whence)` — reposition file offset.
    pub const SYS_LSEEK: u32 = 19;
    /// `setuid(uid)` — set user ID (no-op, always root).
    pub const SYS_SETUID: u32 = 23;
    /// `getuid()` — get user ID (always 0 = root).
    pub const SYS_GETUID: u32 = 24;
    /// `sync()` — flush filesystem buffers (no-op).
    pub const SYS_SYNC: u32 = 36;
    /// `kill(pid, sig)` — send signal (no-op).
    pub const SYS_KILL: u32 = 37;
    /// `dup(oldfd)` — duplicate file descriptor.
    pub const SYS_DUP: u32 = 41;
    /// `pipe(pipefd)` — create pipe (not yet implemented).
    pub const SYS_PIPE: u32 = 42;
    /// `times(buf)` — get process times (stub).
    pub const SYS_TIMES: u32 = 43;
    /// `setgid(gid)` — set group ID (no-op, always root).
    pub const SYS_SETGID: u32 = 46;
    /// `getgid()` — get group ID (always 0 = root).
    pub const SYS_GETGID: u32 = 47;
    /// `signal(signum, handler)` — set signal handler (ignored).
    pub const SYS_SIGNAL: u32 = 48;
    /// `geteuid()` — get effective user ID (always 0 = root).
    pub const SYS_GETEUID: u32 = 49;
    /// `getegid()` — get effective group ID (always 0 = root).
    pub const SYS_GETEGID: u32 = 50;
    /// `fcntl(fd, cmd, ...)` — file descriptor control (no-op).
    pub const SYS_FCNTL: u32 = 55;
    /// `umask(mask)` — set file creation mask (returns default 022).
    pub const SYS_UMASK: u32 = 60;
    /// `dup2(oldfd, newfd)` — duplicate file descriptor to newfd.
    pub const SYS_DUP2: u32 = 63;
    /// `getppid()` — get parent process ID (always 0 = init).
    pub const SYS_GETPPID: u32 = 64;
    /// `stat(path, buf)` — get file status (not yet implemented).
    pub const SYS_STAT: u32 = 106;
    /// `fstat(fd, buf)` — get file status by fd (not yet implemented).
    pub const SYS_FSTAT: u32 = 108;

    // ── Moderate FUZIX syscall stubs (Level 5d) ─────────────────────────────
    /// `chdir(path)` — change working directory (stub, always succeeds).
    pub const SYS_CHDIR: u32 = 12;
    /// `time(tloc)` — get time in seconds since boot.
    pub const SYS_TIME: u32 = 13;
    /// `access(path, mode)` — check file permissions (stub, always succeeds).
    pub const SYS_ACCESS: u32 = 33;

    /// Signal handler table base address in RAM (byte address).
    /// 64 slots × 4 bytes = 256 bytes at 0xF0000–0xF00FF.
    pub const SIGNAL_TABLE_BASE: u32 = 0xF0000;
    /// Maximum number of signal slots.
    pub const SIGNAL_MAX_SLOTS: u32 = 64;

    /// Custom: set page directory base address for MMU (Level 4d).
    /// r1 = physical address of page directory.
    pub const SYS_SET_PAGE_DIR: u32 = 250;
    /// Custom: enable MMU paging (cpu.mmu_enabled = 1) (Level 4d).
    pub const SYS_ENABLE_MMU: u32 = 251;
    /// Custom: flush all TLB entries (invalidate software TLB) (Level 4d).
    pub const SYS_FLUSH_TLB: u32 = 252;

    /// DP-503: the FUZIX calls that fabricate a result instead of doing the
    /// work. They answer only under `fuzix-permissive`; other builds return
    /// `-ENOSYS`. SYS_SIGNAL (a real table), SYS_TIME, SYS_BRK and the block
    /// calls do real work and are not in the set.
    pub const fn is_permissive(n: u32) -> bool {
        matches!(
            n,
            SYS_OPEN
                | SYS_CLOSE
                | SYS_GETUID
                | SYS_GETGID
                | SYS_GETEUID
                | SYS_GETEGID
                | SYS_SETUID
                | SYS_SETGID
                | SYS_DUP
                | SYS_DUP2
                | SYS_KILL
                | SYS_STAT
                | SYS_FSTAT
                | SYS_LSEEK
                | SYS_GETPPID
                | SYS_UMASK
                | SYS_SYNC
                | SYS_TIMES
                | SYS_IOCTL
                | SYS_PIPE
                | SYS_FCNTL
                | SYS_ACCESS
                | SYS_CHDIR
        )
    }
}

/// Block device emulation constants (Level 4e — ramdisk).
///
/// Provides a simple block device using Wotan extended memory (RAM_MAP) as a
/// ramdisk. 4MB region with 512-byte blocks, accessed via SYS_READ_BLOCK /
/// SYS_WRITE_BLOCK syscalls.
pub mod mbc_block {
    /// Ramdisk base address in RAM_MAP (word-addressed).
    /// 0x200000 words = 8MB offset in word space = 32MB byte offset.
    pub const RAMDISK_BASE_WORD: u32 = 0x200000;
    /// Ramdisk size in bytes.
    pub const RAMDISK_SIZE: u32 = 4 * 1024 * 1024; // 4MB
    /// Block size in bytes.
    pub const BLOCK_SIZE: u32 = 512;
    /// Total number of blocks in the ramdisk.
    pub const TOTAL_BLOCKS: u32 = RAMDISK_SIZE / BLOCK_SIZE; // 8192 blocks
    /// Words per block (512 bytes / 4 bytes per word).
    pub const WORDS_PER_BLOCK: u32 = BLOCK_SIZE / 4; // 128 words
}

/// Canonical BPF-map capacities for the UPC interpreter (`monad-cpu-ebpf`).
///
/// Single source of truth for map sizes that are otherwise duplicated across the
/// eBPF crate's `with_max_entries` calls and the host loaders (`cmd/upc-bootctl`,
/// `crates/doom-runner`). Those copies drift — e.g. the `large-image` feature
/// (ADR-081 code-store option) grew ROM_MAP but upc-bootctl's guard kept the old
/// value and would have wrongly rejected large images. Consumers should migrate
/// to these constants so a size change lands in exactly one place.
///
/// The interpreter selects the ROM / RV2MBC capacity by the `large-image`
/// feature; the host loaders can't know that feature at compile time, so they
/// guard against the `*_LARGE` maximum and rely on `aya::Array::set` for the
/// actual per-build bound.
pub mod mbc_maps {
    /// ROM_MAP capacity (MBC words), default (small-image) build. 1 MiB of code.
    pub const ROM_MAP_WORDS_DEFAULT: u32 = 262_144;
    /// ROM_MAP capacity with `large-image`. 4 MiB — holds a uClinux/Linux-class
    /// kernel image (ADR-081).
    pub const ROM_MAP_WORDS_LARGE: u32 = 1_048_576;
    /// RV2MBC_MAP capacity (entries, one per RV `.text` word), default build.
    pub const RV2MBC_ENTRIES_DEFAULT: u32 = 65_536;
    /// RV2MBC_MAP capacity with `large-image`. 8× — covers ~2 MiB of RV `.text`.
    pub const RV2MBC_ENTRIES_LARGE: u32 = 524_288;
    /// RAM_MAP capacity (words) — 64 MiB physical space. Feature-independent.
    pub const RAM_MAP_WORDS: u32 = 16_777_216;
    /// SCREEN_MAP capacity (bytes) — the 320×200 framebuffer.
    pub const SCREEN_MAP_BYTES: u32 = 320 * 200;
    /// CPU_MAP instance capacity (one MbcCpuState row per instance id).
    pub const CPU_MAP_ENTRIES: u32 = 256;
}

#[cfg(test)]
mod mbc_maps_tests {
    use super::mbc_maps::*;

    #[test]
    fn large_image_capacities_exceed_default() {
        assert!(ROM_MAP_WORDS_LARGE > ROM_MAP_WORDS_DEFAULT);
        assert!(RV2MBC_ENTRIES_LARGE > RV2MBC_ENTRIES_DEFAULT);
        // The audit called ROM 2× / RV2MBC 8× too small; the large sizes deliver.
        assert_eq!(ROM_MAP_WORDS_LARGE, ROM_MAP_WORDS_DEFAULT * 4);
        assert_eq!(RV2MBC_ENTRIES_LARGE, RV2MBC_ENTRIES_DEFAULT * 8);
    }

    #[test]
    fn ram_map_is_64_mib_of_words() {
        assert_eq!(RAM_MAP_WORDS, 64 * 1024 * 1024 / 4);
    }

    #[test]
    fn screen_map_is_320x200() {
        assert_eq!(SCREEN_MAP_BYTES, 64_000);
    }
}

/// Interrupt vector numbers for the MBC CPU.
pub mod mbc_interrupts {
    /// Timer interrupt vector (~100 Hz for scheduler). IVT offset = 0x20 * 4 = 0x80.
    pub const VECTOR_TIMER: u8 = 0x20;
    /// Keyboard interrupt vector. IVT offset = 0x21 * 4 = 0x84.
    pub const VECTOR_KEYBOARD: u8 = 0x21;
    /// Software syscall interrupt (INT 0x80). IVT offset = 0x80 * 4 = 0x200.
    pub const VECTOR_SYSCALL: u8 = 0x80;
    /// Number of ticks between timer interrupts (at 35 Hz XDP, every 3rd tick ~ 12 Hz).
    pub const TIMER_TICK_DIVISOR: u32 = 3;
    /// Maximum number of processes supported by the Level 4c scheduler.
    /// Widened 4 → 8 in Phase 1.3 IMPL per ADR-075 D-1; must stay in lockstep
    /// with `ebpf/monad-cpu-ebpf/src/phase12.rs::MAX_PROCESSES` and the
    /// `PROC_TABLE` map's `with_max_entries`.
    pub const MAX_PROCESSES: u8 = 8;
}

/// Screen / I/O memory map constants for the Doom-over-IPv6 PoC.
///
/// Memory layout (must match linker_doom.ld + doomgeneric_monad_patched.c):
///   0x00000000 – 0x00019080  .rodata  (102 528 bytes)
///   0x00019080 – 0x00027B24  .data    ( 60 068 bytes)
///   0x00027B24 – 0x00063330  .bss     (243 724 bytes)
///   0x00068000               KBD I/O  (1 word)
///   0x00070000 – 0x00073E80  Screen   ( 16 000 bytes, 160×100)
///   0x000F0000 – 0x0010FFFC  Debug    (128 KiB)
///   0x00110000 – 0x00510000  WAD      (~4 MB, doom1.wad)
///   0x00520000 – 0x01520000  Heap     ( 16 MB, bump allocator)
///   0x03F00000               Stack    (growing down)
pub mod mbc_mmap {
    /// Base address of general RAM in `ram_map`.
    pub const RAM_BASE: u32 = 0x0000_0000;
    /// Size of general RAM below the screen I/O hole.
    pub const RAM_SIZE: u32 = 0x0007_0000;
    /// Base address of the screen I/O region in `ram_map`.
    /// Maps to `screen_map[0..64000]` (320x200 pixels, 8-bit palette indices).
    /// Must match SCREEN_BASE in doomgeneric_monad_patched.c.
    pub const SCREEN_BASE: u32 = 0x0007_0000;
    /// Size of screen I/O region (320×200 = 64000 bytes).
    pub const SCREEN_SIZE: u32 = 64_000;
    /// Address of the keyboard I/O word (1 u32: `scancode << 1 | pressed`).
    /// Placed in the gap between .bss end (0x63330) and screen (0x70000).
    pub const KBD_ADDR: u32 = 0x0006_8000;
    /// Base address of the WAD data in `ram_map` (loaded by doom-loader).
    pub const WAD_BASE: u32 = 0x0011_0000;
    /// Maximum WAD size (4 MB — sufficient for doom1.wad).
    pub const WAD_MAX_SIZE: u32 = 4 * 1024 * 1024;
}

/// MMU / Paging emulation constants (Level 4d — virtual memory).
///
/// Two-level 32-bit page table with software TLB:
/// ```text
/// Virtual address (32-bit):
///   [31:22] = Page Directory Index (10 bits, 1024 entries)
///   [21:12] = Page Table Index    (10 bits, 1024 entries)
///   [11:0]  = Page Offset         (12 bits, 4KB pages)
/// ```
pub mod mbc_mmu {
    /// Number of TLB entries (direct-mapped by VPN & 63).
    pub const TLB_SIZE: u32 = 64;
    /// Page size in bytes (4 KiB).
    pub const PAGE_SIZE: u32 = 4096;
    /// Shift to extract page number from virtual address.
    pub const PAGE_SHIFT: u32 = 12;
    /// Shift to extract page directory index from virtual address.
    pub const PDE_SHIFT: u32 = 22;
    /// Mask for page table index (bits [21:12] after >> 12).
    pub const PTE_MASK: u32 = 0x3FF;
    /// Mask for page offset (bits [11:0]).
    pub const OFFSET_MASK: u32 = 0xFFF;

    /// Page table entry flag: page is present in memory.
    pub const PTE_PRESENT: u32 = 1 << 11;
    /// Page table entry flag: page is writable.
    pub const PTE_WRITE: u32 = 1 << 10;
    /// Page table entry flag: page is accessible from user mode.
    pub const PTE_USER: u32 = 1 << 9;
    /// Page table entry flag: page has been accessed (read).
    pub const PTE_ACCESSED: u32 = 1 << 8;
    /// Page table entry flag: page has been written (dirty).
    pub const PTE_DIRTY: u32 = 1 << 7;
    /// Page-directory entry flag: this PDE is a 4 MiB superpage leaf, not a
    /// pointer to a second-level table (ADR-074 large-page support, 2026-05-30).
    /// When set, the physical 4 MiB-page base is `pde & SUPERPAGE_MASK` and the
    /// low 22 bits of the virtual address are the in-page offset.
    pub const PTE_LEAF: u32 = 1 << 6;
    /// Mask for the 4 MiB-aligned physical base of a superpage leaf PDE.
    pub const SUPERPAGE_MASK: u32 = 0xFFC0_0000;
    /// In-page offset mask for a 4 MiB superpage (low 22 bits).
    pub const SUPERPAGE_OFFSET_MASK: u32 = 0x003F_FFFF;

    /// Mask to extract the page frame number from a page table entry (bits [31:12]).
    pub const PTE_PFN_MASK: u32 = 0xFFFFF000;
}

/// The `.data` sidecar `rv32i-to-mbc` writes beside a `.mbc`: a TLV, `[count
/// u32 LE]` then `count` records of `[byte_addr u32][len u32][len bytes, padded
/// to 4]`. A build artefact of this repository, read by `upc-bootctl`; not a
/// wire format.
pub mod mbc_sidecar {
    /// Set in the count word by `rv32i-to-mbc --with-bss`: the records include
    /// every ALLOC NOBITS section (.bss, .sbss) as zeros. `upc-bootctl` refuses
    /// a user image's sidecar without it (ADR-135 SP-3): such a sidecar was
    /// written before `--with-bss`, and exec would hand the program another
    /// program's bytes where its `.bss` is. Kernel and bootstub sidecars are
    /// written without it and read either way.
    pub const WITH_BSS: u32 = 1 << 31;
    /// The record count, below the flags.
    pub const COUNT_MASK: u32 = !WITH_BSS;
}

// ── Ring buffer sizing helpers ────────────────────────────────────────────────

/// Required Anamnesis ring buffer size (bytes) for given traffic parameters.
///
/// Formula from draft-bellis §6.3:
/// `M_ring = R × S × E × T_hot`
///
/// where:
/// - `packets_per_sec` = packet rate (pps)
/// - `sampling_num / sampling_den` = sampling fraction (e.g., 1/1 = 100%)
/// - `hot_retention_sec` = hot retention time in ring buffer (seconds)
///
/// Returns the size in bytes, rounded up to the nearest power of two
/// (required by the BPF ring buffer allocator).
pub const fn anamnesis_ring_size(
    packets_per_sec: u64,
    sampling_num: u64,
    sampling_den: u64,
    hot_retention_sec: u64,
) -> u64 {
    if sampling_den == 0 {
        return 0;
    }
    let raw = packets_per_sec
        .saturating_mul(sampling_num)
        .saturating_div(sampling_den)
        .saturating_mul(core::mem::size_of::<AnamnesisEvent>() as u64)
        .saturating_mul(hot_retention_sec);
    // Round up to next power of two
    let mut p = 1u64;
    while p < raw {
        p = match p.checked_mul(2) {
            Some(v) => v,
            None => return u64::MAX,
        };
    }
    p
}

// ═══════════════════════════════════════════════════════════════════════════
// Tests — compiled for host targets only (`cargo test -p monad-common`)
// ═══════════════════════════════════════════════════════════════════════════

#[cfg(test)]
mod tests {
    use super::*;

    // ── Size and layout assertions ───────────────────────────────────────────

    #[test]
    fn monad_is_exactly_20_bytes() {
        assert_eq!(core::mem::size_of::<Monad>(), MONAD_SIZE);
    }

    #[test]
    fn hop_by_hop_header_is_exactly_24_bytes() {
        assert_eq!(core::mem::size_of::<HopByHopHeader>(), HBH_TOTAL_LEN);
    }

    #[test]
    fn anamnesis_event_is_exactly_32_bytes() {
        assert_eq!(core::mem::size_of::<AnamnesisEvent>(), 32);
    }

    #[test]
    fn sophia_entry_is_exactly_32_bytes() {
        assert_eq!(core::mem::size_of::<SophiaEntry>(), 32);
    }

    #[test]
    fn mbc_cpu_state_is_aligned() {
        // Not a fixed-size contract, but should be 8-byte aligned
        assert_eq!(core::mem::size_of::<MbcCpuState>() % 8, 0);
    }

    // ── Monad field offsets ──────────────────────────────────────────────────

    #[test]
    fn monad_field_offsets_match_spec() {
        let m = Monad::new();
        let base = &m as *const Monad as usize;

        macro_rules! off {
            ($field:ident) => {
                ((&m.$field as *const _ as usize) - base)
            };
        }

        assert_eq!(off!(version), OFF_VERSION, "version");
        assert_eq!(off!(src_service_id), OFF_SRC_SERVICE_ID, "src_service_id");
        assert_eq!(off!(dst_service_id), OFF_DST_SERVICE_ID, "dst_service_id");
        assert_eq!(off!(hop_count), OFF_HOP_COUNT, "hop_count");
        assert_eq!(off!(qos_class), OFF_QOS_CLASS, "qos_class");
        assert_eq!(off!(flow_action), OFF_FLOW_ACTION, "flow_action");
        assert_eq!(off!(circuit_state), OFF_CIRCUIT_STATE, "circuit_state");
        assert_eq!(off!(flags), OFF_FLAGS, "flags");
        assert_eq!(off!(latency_hint), OFF_LATENCY_HINT, "latency_hint");
        assert_eq!(off!(deploy_ring), OFF_DEPLOY_RING, "deploy_ring");
        assert_eq!(off!(mesh_flags), OFF_MESH_FLAGS, "mesh_flags");
        assert_eq!(off!(src_prefix_lo), OFF_SRC_PREFIX_LO, "src_prefix_lo");
        assert_eq!(off!(dst_prefix_lo), OFF_DST_PREFIX_LO, "dst_prefix_lo");
        assert_eq!(off!(scratch), OFF_SCRATCH_0, "scratch[0]");
        assert_eq!(off!(checksum), OFF_CHECKSUM, "checksum");
    }

    #[test]
    fn monad_bytes_roundtrip() {
        let m = Monad {
            version: 0x01,
            src_service_id: 0x02,
            dst_service_id: 0x03,
            hop_count: 0x05,
            qos_class: 0x06,
            flow_action: flow_action::TRACE,
            circuit_state: circuit_state::CLOSED,
            flags: flags::TRACED | flags::SAMPLED,
            latency_hint: 250u16.to_be_bytes(),
            deploy_ring: deploy_ring::CANARY,
            mesh_flags: 0x00,
            src_prefix_lo: 0x0A,
            dst_prefix_lo: 0x0B,
            scratch: [0xDE, 0xAD, 0xBE, 0xEF],
            checksum: [0; 2],
        };
        let bytes = m.to_bytes();
        let restored = Monad::from_bytes(bytes);
        assert_eq!(m, restored);
    }

    #[test]
    fn monad_bytes_layout_exact() {
        let m = Monad {
            version: 0x01,
            src_service_id: 0x0A,
            dst_service_id: 0x0B,
            hop_count: 0x03,
            qos_class: 0x01,
            flow_action: 0x01,
            circuit_state: 0x01,
            flags: 0x20,
            latency_hint: [0x00, 0x64], // 100 µs
            deploy_ring: 0x01,
            mesh_flags: 0x00,
            src_prefix_lo: 0x10,
            dst_prefix_lo: 0x20,
            scratch: [0x11, 0x22, 0x33, 0x44],
            checksum: [0xAB, 0xCD],
        };
        let b = m.to_bytes();
        assert_eq!(b[OFF_VERSION], 0x01, "version");
        assert_eq!(b[OFF_SRC_SERVICE_ID], 0x0A, "src_service_id");
        assert_eq!(b[OFF_DST_SERVICE_ID], 0x0B, "dst_service_id");
        assert_eq!(b[OFF_HOP_COUNT], 0x03, "hop_count");
        assert_eq!(b[OFF_QOS_CLASS], 0x01, "qos_class");
        assert_eq!(b[OFF_FLOW_ACTION], 0x01, "flow_action");
        assert_eq!(b[OFF_CIRCUIT_STATE], 0x01, "circuit_state");
        assert_eq!(b[OFF_FLAGS], 0x20, "flags");
        assert_eq!(b[OFF_LATENCY_HINT], 0x00, "latency_hint[0]");
        assert_eq!(b[OFF_LATENCY_HINT + 1], 0x64, "latency_hint[1]");
        assert_eq!(b[OFF_DEPLOY_RING], 0x01, "deploy_ring");
        assert_eq!(b[OFF_MESH_FLAGS], 0x00, "mesh_flags");
        assert_eq!(b[OFF_SRC_PREFIX_LO], 0x10, "src_prefix_lo");
        assert_eq!(b[OFF_DST_PREFIX_LO], 0x20, "dst_prefix_lo");
        assert_eq!(b[OFF_SCRATCH_0], 0x11, "scratch[0]");
        assert_eq!(b[OFF_SCRATCH_0 + 1], 0x22, "scratch[1]");
        assert_eq!(b[OFF_SCRATCH_0 + 2], 0x33, "scratch[2]");
        assert_eq!(b[OFF_SCRATCH_0 + 3], 0x44, "scratch[3]");
        assert_eq!(b[OFF_CHECKSUM], 0xAB, "checksum[0]");
        assert_eq!(b[OFF_CHECKSUM + 1], 0xCD, "checksum[1]");
    }

    // ── CRC-16/CCITT ─────────────────────────────────────────────────────────

    #[test]
    fn crc_ccitt_standard_check_value() {
        // The CRC-CCITT check value for "123456789" is 0x29B1.
        // This is the canonical test vector for CRC-16/IBM-3740.
        let crc = CrcCcitt::compute(b"123456789");
        assert_eq!(crc, 0x29B1, "CRC-CCITT check value mismatch");
    }

    #[test]
    fn crc_ccitt_empty_input_is_init_value() {
        // CRC of empty input is the initial value (0xFFFF).
        let crc = CrcCcitt::compute(b"");
        assert_eq!(crc, 0xFFFF);
    }

    #[test]
    fn crc_ccitt_single_zero_byte() {
        let crc = CrcCcitt::compute(&[0x00]);
        assert_eq!(crc, 0xE1F0);
    }

    #[test]
    fn crc_ccitt_all_zeros_18_bytes() {
        let data = [0u8; 18];
        // The -02 appendix's first vector (18 octets covered); the Go tests
        // pin the same value (pkg/protocol/encoding).
        assert_eq!(CrcCcitt::compute(&data), 0x45AB);
        assert_eq!(CrcCcitt::compute_monad(&data), 0x45AB);
    }

    #[test]
    fn crc_ccitt_ascending_18_bytes() {
        // The -02 appendix's second vector: octets 00, 01, ... 11.
        let mut data = [0u8; 18];
        for (i, b) in data.iter_mut().enumerate() {
            *b = i as u8;
        }
        assert_eq!(CrcCcitt::compute_monad(&data), 0x9EB8);
    }

    #[test]
    fn crc_ccitt_single_bit_flip_detected() {
        let data = [
            0x01u8, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E,
            0x0F, 0x10, 0x11, 0x12,
        ];
        let original = CrcCcitt::compute(&data);
        // Flip a single bit in byte 7
        let mut corrupted = data;
        corrupted[7] ^= 0x01;
        let flipped = CrcCcitt::compute(&corrupted);
        assert_ne!(original, flipped, "Single-bit flip must be detected");
    }

    #[test]
    fn crc_ccitt_any_double_bit_flip_detected() {
        let data: [u8; 18] = [
            0xAB, 0xCD, 0xEF, 0x01, 0x23, 0x45, 0x67, 0x89, 0x00, 0xFF, 0x10, 0x20, 0x30, 0x40,
            0x50, 0x60, 0x70, 0x80,
        ];
        let original = CrcCcitt::compute(&data);
        // Flip two bits in the same byte
        let mut corrupted = data;
        corrupted[5] ^= 0x03; // 2 bits
        let flipped = CrcCcitt::compute(&corrupted);
        assert_ne!(original, flipped, "Double-bit flip must be detected");
    }

    // ── Monad checksum integration ─────────────────────────────────────────

    #[test]
    fn monad_recompute_and_verify_checksum() {
        let mut m = Monad::new();
        m.src_service_id = 0x42;
        m.dst_service_id = 0x07;
        m.hop_count = 3;
        m.qos_class = 0x01;
        m.set_latency_hint(512);
        m.scratch[0] = 0xDE;
        m.scratch[1] = 0xAD;

        m.recompute_checksum();
        assert!(m.verify_checksum(), "Freshly computed checksum must verify");
        assert_ne!(m.checksum, [0; 2], "Checksum must not be all-zeros");
    }

    #[test]
    fn monad_verify_detects_field_corruption() {
        let mut m = Monad::new();
        m.src_service_id = 0x10;
        m.recompute_checksum();
        assert!(m.verify_checksum());

        // Corrupt one field
        m.dst_service_id ^= 0x01;
        assert!(
            !m.verify_checksum(),
            "Checksum must fail after field corruption"
        );
    }

    #[test]
    fn monad_increment_hop_saturates_at_255() {
        let mut m = Monad::new();
        m.hop_count = 254;
        m.increment_hop();
        assert_eq!(m.hop_count, 255);
        m.increment_hop();
        assert_eq!(m.hop_count, 255, "Must saturate at 255");
    }

    #[test]
    fn monad_increment_hop_does_not_alter_checksum_field() {
        let mut m = Monad::new();
        m.recompute_checksum();
        let ck_before = m.checksum;
        m.increment_hop();
        // Checksum field is NOT auto-updated by increment_hop — caller must
        // call recompute_checksum() explicitly.
        assert_eq!(m.checksum, ck_before);
    }

    #[test]
    fn monad_flags_set_clear() {
        let mut m = Monad::new();
        assert!(!m.has_flag(flags::TRACED));

        m.set_flag(flags::TRACED);
        assert!(m.has_flag(flags::TRACED));
        assert!(!m.has_flag(flags::CHAOS));

        m.set_flag(flags::CHAOS);
        assert!(m.has_flag(flags::CHAOS));
        assert!(m.has_flag(flags::TRACED)); // TRACED still set

        m.clear_flag(flags::TRACED);
        assert!(!m.has_flag(flags::TRACED));
        assert!(m.has_flag(flags::CHAOS));
    }

    #[test]
    fn monad_flags_all_defined_bits_do_not_overlap() {
        // Each flag is an independent bit
        let bits = [
            flags::CHAOS,
            flags::CANARY,
            flags::TRACED,
            flags::ENCRYPT,
            flags::SAMPLED,
            flags::MIRROR,
            flags::CUSTOM,
        ];
        let mut seen: u8 = 0;
        for &b in &bits {
            assert_eq!(b.count_ones(), 1, "Each flag must be a single bit");
            assert_eq!(seen & b, 0, "Flag bits must not overlap: {:#04x}", b);
            seen |= b;
        }
    }

    #[test]
    fn monad_is_valid_default() {
        let m = Monad::new();
        assert!(m.is_valid());
    }

    #[test]
    fn monad_is_invalid_with_rsvd_set() {
        let mut m = Monad::new();
        m.flags |= flags::RSVD;
        assert!(!m.is_valid());
    }

    #[test]
    fn monad_latency_hint_roundtrip() {
        let mut m = Monad::new();
        m.set_latency_hint(1337);
        assert_eq!(m.latency_hint_u16(), 1337);
    }

    #[test]
    fn monad_latency_hint_max_value() {
        let mut m = Monad::new();
        m.set_latency_hint(u16::MAX);
        assert_eq!(m.latency_hint_u16(), u16::MAX);
    }

    #[test]
    fn monad_scratch_r0_r1_roundtrip() {
        let mut m = Monad::new();
        m.set_scratch_r0(0xBEEF);
        m.set_scratch_r1(0xDEAD);
        assert_eq!(m.scratch_r0(), 0xBEEF);
        assert_eq!(m.scratch_r1(), 0xDEAD);
    }

    #[test]
    fn monad_scratch_registers_are_independent() {
        let mut m = Monad::new();
        m.set_scratch_r0(0xAAAA);
        m.set_scratch_r1(0x5555);
        assert_eq!(m.scratch_r0(), 0xAAAA);
        assert_eq!(m.scratch_r1(), 0x5555);
    }

    // ── HopByHopHeader ────────────────────────────────────────────────────

    #[test]
    fn hbh_header_new_sets_correct_constants() {
        let hbh = HopByHopHeader::new(6); // TCP
        assert_eq!(hbh.next_header, 6);
        assert_eq!(hbh.hdr_ext_len, HBH_HDR_EXT_LEN);
        assert_eq!(hbh.opt_type, MONAD_OPT_TYPE);
        assert_eq!(hbh.opt_data_len, MONAD_OPT_DATA_LEN);
        assert_eq!(hbh.monad.version, MONAD_VERSION);
    }

    #[test]
    fn hbh_header_serializes_to_24_bytes() {
        let hbh = HopByHopHeader::new(17); // UDP
        let b = hbh.to_bytes();
        assert_eq!(b.len(), HBH_TOTAL_LEN);
        assert_eq!(b[0], 17); // next_header
        assert_eq!(b[1], HBH_HDR_EXT_LEN);
        assert_eq!(b[2], MONAD_OPT_TYPE);
        assert_eq!(b[3], MONAD_OPT_DATA_LEN);
        assert_eq!(b[4], MONAD_VERSION); // monad.version at byte 4
    }

    #[test]
    fn opt_type_encoding_matches_rfc() {
        // Bits 7-6 = action 00 (skip if unrecognized)
        assert_eq!((MONAD_OPT_TYPE >> 6) & 0x03, 0b00, "action bits must be 00");
        // Bit 5 = change-en-route 1
        assert_eq!(
            (MONAD_OPT_TYPE >> 5) & 0x01,
            0b1,
            "change-en-route bit must be 1"
        );
    }

    // ── AnamnesisEvent ────────────────────────────────────────────────────

    #[test]
    fn anamnesis_event_new_fields() {
        let m = Monad::new();
        let ev = AnamnesisEvent::new(
            1_000_000_000, // 1 second
            EventType::Born,
            42,
            0x0A3F7E, // flow label (20 bits)
            m,
        );
        assert_eq!(ev.timestamp_ns, 1_000_000_000);
        assert_eq!(ev.event_type, EventType::Born as u8);
        assert_eq!(ev.hop_id, 42);
        // flow_label_lo should be low 16 bits of 0x0A3F7E = 0x3F7E
        assert_eq!(ev.flow_label_u16(), 0x3F7E);
    }

    #[test]
    fn anamnesis_head_based_sampling() {
        let m = Monad::new();
        // flow_label_lo = 100 → 100 % 10 == 0 → sampled
        let ev = AnamnesisEvent {
            timestamp_ns: 0,
            event_type: EventType::Computed as u8,
            hop_id: 0,
            flow_label_lo: 100u16.to_be_bytes(),
            monad: m,
        };
        assert!(ev.should_sample(10));
        assert!(!ev.should_sample(7)); // 100 % 7 = 2 ≠ 0
    }

    #[test]
    fn anamnesis_sampling_zero_divisor_never_samples() {
        let m = Monad::new();
        let ev = AnamnesisEvent {
            timestamp_ns: 0,
            event_type: 0,
            hop_id: 0,
            flow_label_lo: 0u16.to_be_bytes(),
            monad: m,
        };
        assert!(!ev.should_sample(0));
    }

    #[test]
    fn anamnesis_event_contains_full_monad_snapshot() {
        let mut m = Monad::new();
        m.src_service_id = 0x42;
        m.hop_count = 7;
        m.recompute_checksum();

        let ev = AnamnesisEvent::new(999, EventType::Computed, 0, 0x1234, m);
        assert_eq!(ev.monad.src_service_id, 0x42);
        assert_eq!(ev.monad.hop_count, 7);
        assert!(ev.monad.verify_checksum());
    }

    // ── EventType ─────────────────────────────────────────────────────────

    #[test]
    fn event_type_values_match_spec() {
        // foundation-06 Anamnesis Event Type registry (E4 2026-10-26 for
        // CHAOS/ANOMALY, S-TRUE-WIRE Step 91 for the rest). The Go side
        // checks the same values against the draft text
        // (pkg/protocol/bpfschema/event_type_spec_test.go).
        assert_eq!(EventType::Born as u8, 0x00);
        assert_eq!(EventType::Computed as u8, 0x01);
        assert_eq!(EventType::WotanRd as u8, 0x02);
        assert_eq!(EventType::WotanWr as u8, 0x03);
        assert_eq!(EventType::Chaos as u8, 0x04);
        assert_eq!(EventType::Rollback as u8, 0x05);
        assert_eq!(EventType::Died as u8, 0x06);
        assert_eq!(EventType::KeyOp as u8, 0x07);
        assert_eq!(EventType::Anomaly as u8, 0x08);
        for v in [0x09u8, 0x10, 0x7F, 0xFF] {
            assert_eq!(EventType::from_u8(v), None, "0x{v:02x} is unregistered");
        }
    }

    #[test]
    fn event_type_from_u8_roundtrip() {
        for v in 0x00u8..=0x08 {
            let t = EventType::from_u8(v).expect("0x00-0x08 are all registered");
            assert_eq!(t as u8, v, "{t:?} must round-trip");
        }
    }

    #[test]
    fn event_type_legacy_decode() {
        assert_eq!(EventType::from_legacy_u8(0x01), Some(EventType::Born));
        assert_eq!(EventType::from_legacy_u8(0x02), Some(EventType::Computed));
        assert_eq!(EventType::from_legacy_u8(0x03), Some(EventType::Died));
        assert_eq!(EventType::from_legacy_u8(0x04), Some(EventType::Chaos));
        assert_eq!(EventType::from_legacy_u8(0x08), Some(EventType::Anomaly));
        for v in [0x00u8, 0x05, 0x06, 0x07, 0xFF] {
            assert_eq!(
                EventType::from_legacy_u8(v),
                None,
                "legacy 0x{v:02x} never existed"
            );
        }
    }

    // ── ChaosMode ─────────────────────────────────────────────────────────

    #[test]
    fn chaos_mode_values_match_spec() {
        assert_eq!(ChaosMode::BitFlip as u8, 0x01);
        assert_eq!(ChaosMode::Delay as u8, 0x02);
        assert_eq!(ChaosMode::Duplicate as u8, 0x03);
        assert_eq!(ChaosMode::Truncate as u8, 0x04);
        assert_eq!(ChaosMode::ChaosMarker as u8, 0x05);
    }

    // ── Circuit state & flow action ────────────────────────────────────────

    #[test]
    fn circuit_state_constants_are_distinct() {
        let states = [
            circuit_state::CLOSED,
            circuit_state::OPEN,
            circuit_state::HALF_OPEN,
        ];
        for i in 0..states.len() {
            for j in (i + 1)..states.len() {
                assert_ne!(states[i], states[j], "Circuit states must be distinct");
            }
        }
    }

    #[test]
    fn flow_action_values_match_spec() {
        // foundation-06 Monad Flow Action registry (S-TRUE-WIRE Step 84); the
        // Go side parses the draft text (flow_action_spec_test.go).
        assert_eq!(flow_action::FORWARD, 0x00);
        assert_eq!(flow_action::TRACE, 0x01);
        assert_eq!(flow_action::SAMPLE, 0x02);
        assert_eq!(flow_action::DROP, 0x03);
        assert_eq!(flow_action::MIRROR, 0x04);
        assert_eq!(Monad::new().flow_action, flow_action::FORWARD);
    }

    #[test]
    fn flow_action_registered_and_legacy() {
        for v in 0x00u8..=0x07 {
            assert!(flow_action::is_registered(v), "0x{v:02x}");
        }
        for v in 0x10u8..=0x14 {
            assert!(flow_action::is_registered(v), "0x{v:02x}");
        }
        for v in [0x08u8, 0x0F, 0x15, 0xF0, 0xFF] {
            assert!(!flow_action::is_registered(v), "0x{v:02x}");
        }
        assert_eq!(flow_action::from_legacy(0x01), Some(flow_action::FORWARD));
        assert_eq!(flow_action::from_legacy(0x02), Some(flow_action::TRACE));
        assert_eq!(flow_action::from_legacy(0x03), Some(flow_action::SAMPLE));
        assert_eq!(flow_action::from_legacy(0x04), Some(flow_action::MIRROR));
        assert_eq!(flow_action::from_legacy(0x05), Some(flow_action::DROP));
        assert_eq!(flow_action::from_legacy(0x00), None);
        assert_eq!(flow_action::from_legacy(0x06), None);
    }

    // ── MBC ISA ────────────────────────────────────────────────────────────

    #[test]
    fn mbc_insn_encode_decode_roundtrip() {
        let insn = MbcInsn::encode(mbc_opcodes::ADD, 3, 7, 0xABCD);
        assert_eq!(insn.opcode(), mbc_opcodes::ADD);
        assert_eq!(insn.dst(), 3);
        assert_eq!(insn.src(), 7);
        assert_eq!(insn.imm16(), 0xABCD);
    }

    #[test]
    fn mbc_insn_register_fields_are_4_bits() {
        // dst and src are 4-bit fields — encoding high bits must be masked off
        let insn = MbcInsn::encode(0x01, 0xFF, 0xFF, 0x0000);
        assert_eq!(insn.dst(), 0x0F, "dst must be masked to 4 bits");
        assert_eq!(insn.src(), 0x0F, "src must be masked to 4 bits");
    }

    #[test]
    fn mbc_insn_signed_branch_offset() {
        let insn = MbcInsn::encode(mbc_opcodes::JMP, 0, 0, 0xFFFE); // -2
        assert_eq!(insn.imm16_signed(), -2i16);
    }

    #[test]
    fn mbc_opcodes_halt_is_0xff() {
        assert_eq!(mbc_opcodes::HALT, 0xFF);
    }

    #[test]
    fn mbc_mmap_screen_fits_doom_160x100() {
        assert_eq!(mbc_mmap::SCREEN_SIZE, 320 * 200);
    }

    #[test]
    fn mbc_mmap_screen_and_kbd_do_not_overlap() {
        // KBD_ADDR is a single-byte MMIO register and must not fall inside the
        // SCREEN region. Pre-2026-03-03 (commit c7831cad) SCREEN_BASE was
        // 0x0000_C000 (below KBD_ADDR 0x0006_8000), so the original assertion
        // `screen_end <= KBD_ADDR` held. Post-reshuffle SCREEN_BASE is
        // 0x0007_0000 (above KBD_ADDR), so the relationship flipped. The
        // invariant we actually care about is no-overlap, not direction.
        let screen_start = mbc_mmap::SCREEN_BASE;
        let screen_end = mbc_mmap::SCREEN_BASE + mbc_mmap::SCREEN_SIZE;
        let kbd = mbc_mmap::KBD_ADDR;
        assert!(
            kbd < screen_start || kbd >= screen_end,
            "KBD_ADDR=0x{:X} overlaps SCREEN region [0x{:X}, 0x{:X})",
            kbd,
            screen_start,
            screen_end
        );
    }

    // ── Ring buffer sizing ─────────────────────────────────────────────────

    #[test]
    fn anamnesis_ring_size_example_from_spec() {
        // From draft-bellis §6.3:
        // 10 Gbps, 1500-byte avg → R = 833,333 pps, S = 1.0, T = 2s
        // Expected raw = 833,333 × 1 × 32 × 2 = 53,333,312 bytes
        // Next power of 2 = 67,108,864 (64 MiB)
        let size = anamnesis_ring_size(833_333, 1, 1, 2);
        assert_eq!(size, 67_108_864, "Should round up to 64 MiB");
    }

    #[test]
    fn anamnesis_ring_size_zero_divisor_returns_zero() {
        let size = anamnesis_ring_size(100_000, 1, 0, 5);
        assert_eq!(size, 0);
    }

    #[test]
    fn anamnesis_ring_size_is_always_power_of_two() {
        let rates = [1000u64, 100_000, 500_000, 1_000_000];
        for r in rates {
            let sz = anamnesis_ring_size(r, 1, 1, 2);
            assert!(
                sz.is_power_of_two(),
                "size {sz} must be power of 2 for rate {r}"
            );
        }
    }

    // ── MONAD_VERSION constant ─────────────────────────────────────────────

    #[test]
    fn protocol_version_is_one() {
        assert_eq!(MONAD_VERSION, 0x01);
    }

    #[test]
    fn monad_new_version_matches_protocol_version() {
        assert_eq!(Monad::new().version, MONAD_VERSION);
    }

    // ── CPU State and Compute Events ───────────────────────────────────────

    #[test]
    fn cpu_state_size() {
        // CpuState: 16*4(regs) + 4(pc) + 4(flags+stalled+halted+_pad)
        //   + 8(sleep_until) + 8(insn_count) + 8(cache_hits) + 8(cache_misses)
        //   + 4(interrupt_pending+vector+enabled+_pad2) + 4(tick_counter) = 112 bytes
        assert_eq!(core::mem::size_of::<CpuState>(), 112);
    }

    #[test]
    fn cpu_state_default() {
        let cpu = CpuState::default();
        assert_eq!(cpu.pc, 0);
        assert_eq!(cpu.flags, 0);
        assert_eq!(cpu.halted, 0);
        assert_eq!(cpu.stalled, 0);
    }

    #[test]
    fn keyboard_state_size() {
        // KeyboardState is 4 + 4 + 8 = 16 bytes
        assert_eq!(core::mem::size_of::<KeyboardState>(), 16);
    }

    #[test]
    fn compute_hop_event_size() {
        // 8+1+1+2+4+4+4+64+1+1+4 = 94... recalc: 8+1+1+2+4+4+4+64+1+1+4 = 94
        // With repr(C): 8+1+1+[2 pad]+4+4+4+[64]+1+1+[2 pad]+4 = 96
        assert_eq!(core::mem::size_of::<ComputeHopEvent>(), 96);
    }

    #[test]
    fn compute_hop_event_default() {
        let ev = ComputeHopEvent::default();
        assert_eq!(ev.timestamp_ns, 0);
        assert_eq!(ev.event_type, 0);
        assert_eq!(ev.instruction, 0);
    }

    #[test]
    fn mem_write_event_size() {
        // Field layout (#[repr(C)]):
        //   timestamp_ns u64    @ 0..8
        //   event_type   u8     @ 8
        //   _pad         [u8;3] @ 9..12
        //   flow_label   u32    @ 12..16
        //   addr         u32    @ 16..20
        //   size         u8     @ 20
        //   _pad2        [u8;3] @ 21..24
        //   value        u32    @ 24..28
        //
        // Sum-of-fields = 28 bytes, but #[repr(C)] aligns the struct to its
        // largest member's alignment — u64 is 8-byte-aligned, so the trailing
        // 4 bytes after `value` are padding to round 28 up to 32. The wire
        // protocol carries the full 32-byte record over Anamnesis events.
        assert_eq!(core::mem::size_of::<MemWriteEvent>(), 32);
        // align matches the u64 field's alignment.
        assert_eq!(core::mem::align_of::<MemWriteEvent>(), 8);
    }

    #[test]
    fn event_type_constants_are_distinct() {
        let events = [
            EVENT_COMPUTE_HOP,
            EVENT_CACHE_MISS,
            EVENT_MEM_WRITE,
            EVENT_MEM_STAGED,
            EVENT_SCREEN_WRITE,
            EVENT_KEY_READ,
            EVENT_COMPUTE_HALT,
            EVENT_COMPUTE_STALL,
            EVENT_TTY_WRITE,
            EVENT_CONTEXT_SWITCH,
        ];
        for i in 0..events.len() {
            for j in (i + 1)..events.len() {
                assert_ne!(events[i], events[j], "Event types must be distinct");
            }
        }
    }

    #[test]
    fn cpu_flag_bits_do_not_overlap() {
        assert_eq!(cpu_flags::ZERO, 0b001);
        assert_eq!(cpu_flags::NEGATIVE, 0b010);
        assert_eq!(cpu_flags::CARRY, 0b100);
        // Verify no overlap
        assert_eq!(cpu_flags::ZERO & cpu_flags::NEGATIVE, 0);
        assert_eq!(cpu_flags::ZERO & cpu_flags::CARRY, 0);
        assert_eq!(cpu_flags::NEGATIVE & cpu_flags::CARRY, 0);
    }

    #[test]
    fn reseal_leaves_the_exponent_keys_of_a_custom_monad() {
        let mut m = Monad::new();
        m.set_flag(flags::CHAOS);
        m.reseal();
        assert!(m.verify_checksum());

        m.set_flag(flags::CUSTOM);
        m.checksum = [0x12, 0x34];
        m.set_flag(flags::CHAOS);
        m.reseal();
        assert_eq!(m.checksum, [0x12, 0x34]);
    }

    #[test]
    fn reg_sp_alias_is_15() {
        assert_eq!(REG_SP, 15);
    }

    #[test]
    fn flag_pqc_active_combines_sampled_and_custom() {
        assert_eq!(FLAG_PQC_ACTIVE, flags::SAMPLED | flags::CUSTOM);
        assert_eq!(FLAG_PQC_ACTIVE, 0x0A);
    }

    #[test]
    fn is_pqc_active_checks() {
        assert!(!is_pqc_active(0x00));
        assert!(!is_pqc_active(flags::SAMPLED));
        assert!(!is_pqc_active(flags::CUSTOM));
        assert!(is_pqc_active(flags::SAMPLED | flags::CUSTOM));
        assert!(is_pqc_active(0xFF));
    }
}

// ── PQC Authentication (draft-bellis-unheaded-pqc-authentication-00) ────────

/// PQC active flag combination: SAMPLED | CUSTOM
/// When both S (0x08) and CUSTOM (0x02) flags are set, the Monad scratch
/// bytes carry the 12-byte PQC value (SigRef + KeyRef + HashPfx + SeqNum).
pub const FLAG_PQC_ACTIVE: u8 = flags::SAMPLED | flags::CUSTOM;

/// Check if PQC authentication is active for a Monad packet.
/// Returns true when both SAMPLED and CUSTOM flags are set in the flags byte.
#[inline]
pub fn is_pqc_active(flags: u8) -> bool {
    flags & FLAG_PQC_ACTIVE == FLAG_PQC_ACTIVE
}
