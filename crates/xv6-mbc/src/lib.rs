// SPDX-License-Identifier: GPL-3.0-or-later
//! xv6-mbc — adapter shim for the xv6-riscv kernel ported to MBC ISA.
//!
//! ASCEND-LINUX Phase 1 (`references/battle-plan-ascend-linux-2026-05-08.md`).
//!
//! The product is the xv6 kernel image, built by `make -f
//! ../adapters/Makefile.mbc kernel` in `upstream/`, not by cargo. This shim
//! names the image's path and pins the boot magic; nothing links it today.
//!
//! See `crates/xv6-mbc/README.md` for the full Phase 1 build flow.

#![deny(missing_docs)]

use std::path::PathBuf;

/// The kernel image, relative to this crate.
const IMAGE: &str = "upstream/target/xv6-mbc.mbc";

/// The absolute path of the built xv6-mbc kernel image; `None` before `make`
/// has built it.
pub fn image_path() -> Option<PathBuf> {
    let img = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join(IMAGE);
    img.exists().then_some(img)
}

/// The UPC Boot Protocol v2 magic for callers that need to verify
/// the built image is well-formed before booting.
///
/// **Canonical form:** `0x554E4844` — the u32 hex constant, brand-spelled
/// `'UNHD'` when read MSB-first (the form used in spec text, equality
/// comparisons, and human conversation).
///
/// **Wire/memory form:** stored as a single little-endian u32, so the four
/// bytes at increasing memory addresses are `D, H, N, U` (`0x44, 0x48, 0x4E,
/// 0x55`). A debugger or hex-dump of the BootParams region shows `DHNU`;
/// kernel code reading the field as a u32 (RV32 LW) sees `0x554E4844` and
/// matches against the canonical hex.
///
/// Both representations describe the same 32-bit constant. This is the same
/// pattern as ELF's `\x7fELF` magic, which is `0x464C457F` as a host-endian
/// u32 on LE systems.
///
/// Resolved 2026-05-10 per ADR-072 ("BOOT_MAGIC byte-ordering convention");
/// see `docs/upc/UPC_BOOT_PROTOCOL.md` §"Magic Value" and
/// `docs/upc/UPC_BOOT_PROTOCOL_V2.md` line 113 for the spec-side framing.
pub const BOOT_MAGIC: u32 = 0x554E4844;

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn boot_magic_pinned_to_spec_value() {
        // Per docs/upc/UPC_BOOT_PROTOCOL.md line 73 and
        // docs/upc/UPC_BOOT_PROTOCOL_V2.md line 113.
        // If this assertion fails, ensure the spec was updated in lockstep.
        assert_eq!(BOOT_MAGIC, 0x554E4844);
    }

    #[test]
    fn boot_magic_le_bytes_visual_is_dhnu() {
        // Intentional pin per ADR-072: the canonical hex 0x554E4844, when
        // serialized as little-endian bytes for the BootParams.magic field,
        // produces D,H,N,U at increasing memory addresses. Any future change
        // to the BOOT_MAGIC constant must be an intentional, reviewed edit
        // (ADR amendment + spec doc update).
        let bytes = BOOT_MAGIC.to_le_bytes();
        assert_eq!(&bytes, b"DHNU");
    }

    // The Makefile runs in upstream/ and writes `target/xv6-mbc.mbc`.
    #[test]
    fn image_path_is_where_the_makefile_writes() {
        let mk = include_str!("../adapters/Makefile.mbc");
        let out = IMAGE.strip_prefix("upstream/").unwrap();
        assert!(
            mk.lines().any(|l| l.starts_with(&format!("{out}:"))),
            "Makefile.mbc has no rule for {out}"
        );
    }
}
