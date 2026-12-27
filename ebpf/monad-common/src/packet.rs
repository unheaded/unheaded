// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//! What the kernel programs decide about packet bytes without the packet: the
//! step over a Hop-by-Hop option and a zone's place in a zone mask. Here, and
//! not in the bin crates, because those have no host tests (same reason as
//! [`crate::token_bucket`]). Also the add every shared counter needs.

/// Pad1, the only option without a length byte (RFC 8200 §4.2).
pub const OPT_PAD1: u8 = 0;

/// Bytes from this Hop-by-Hop option's type byte to the next option's.
/// `data_len` is the byte after the type; Pad1 has none, so there it is the
/// next option's and is not looked at. Never 0, so a scan always moves on.
///
/// Without a branch: with one, the verifier walks both ways at every option of
/// a scan, and a program that scans 16 took up to six times its instructions.
#[inline(always)]
pub fn option_size(opt_type: u8, data_len: u8) -> usize {
    let t = opt_type as u64;
    // All ones when the type is not Pad1, else 0. Opaque, or LLVM puts the
    // branch back.
    let has_len = core::hint::black_box(0u64.wrapping_sub((t + 0xFF) >> 8));
    1 + ((1 + data_len as u64) & has_len) as usize
}

/// Whether `zone` is in a 64-bit zone mask. A zone the mask has no bit for is
/// not in it: taken modulo 64, zone 65 would have had zone 1's permission.
#[inline(always)]
pub const fn zone_in_mask(mask: u64, zone: u8) -> bool {
    zone < 64 && mask & (1u64 << (zone & 0x3F)) != 0
}

/// Adds `n` to a u64 that every CPU adds to: a counter in a map that is not per
/// CPU. A plain read, add and write loses the count of a CPU that ran between.
///
/// The BPF target has no `AtomicU64::fetch_add` (rustc sets no atomic CAS for
/// it), so there it is the kernel's own locked add. `unheaded-common` has the
/// same function for the programs that do not use this crate.
///
/// # Safety
/// `p` is a valid, 8-byte aligned pointer: a map value the verifier has seen
/// checked for NULL, or a u64 of the caller's.
#[inline(always)]
pub unsafe fn atomic_add(p: *mut u64, n: u64) {
    #[cfg(target_arch = "bpf")]
    core::arch::asm!("lock *(u64 *)({p} + 0) += {n}", p = in(reg) p, n = in(reg) n);
    #[cfg(not(target_arch = "bpf"))]
    core::sync::atomic::AtomicU64::from_ptr(p).fetch_add(n, core::sync::atomic::Ordering::Relaxed);
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{MONAD_OPT_DATA_LEN, MONAD_OPT_TYPE};

    /// The programs' scan over an option area, bounds and all.
    fn find(area: &[u8]) -> Option<usize> {
        let mut at = 0;
        for _ in 0..16 {
            let opt_type = *area.get(at)?;
            let data_len = area.get(at + 1).copied().unwrap_or(0);
            let size = option_size(opt_type, data_len);
            if at + size > area.len() {
                return None;
            }
            if opt_type == MONAD_OPT_TYPE && data_len == MONAD_OPT_DATA_LEN {
                return Some(at);
            }
            at += size;
        }
        None
    }

    fn area(before: &[u8]) -> Vec<u8> {
        let mut a = before.to_vec();
        a.extend([MONAD_OPT_TYPE, MONAD_OPT_DATA_LEN]);
        a.extend([0xAA; 20]);
        a
    }

    #[test]
    fn a_monad_behind_padding_is_found() {
        assert_eq!(find(&area(&[])), Some(0));
        // Pad1 twice.
        assert_eq!(find(&area(&[0, 0])), Some(2));
        // PadN with no data, and with two bytes of it.
        assert_eq!(find(&area(&[1, 0])), Some(2));
        assert_eq!(find(&area(&[1, 2, 0, 0])), Some(4));
        // An option this hop does not know.
        assert_eq!(find(&area(&[0x05, 2, 0, 0])), Some(4));
    }

    #[test]
    fn padding_is_not_read_as_options() {
        // PadN whose data spells a Monad option's first bytes.
        let mut a = vec![1, 22, MONAD_OPT_TYPE, MONAD_OPT_DATA_LEN];
        a.extend([0; 20]);
        assert_eq!(find(&a), None);
    }

    #[test]
    fn an_option_past_the_area_is_no_monad() {
        let a = area(&[]);
        assert_eq!(find(&a[..21]), None);
    }

    #[test]
    fn a_zone_without_a_bit_is_not_in_the_mask() {
        assert!(zone_in_mask(1 << 1, 1));
        assert!(!zone_in_mask(1 << 1, 2));
        assert!(zone_in_mask(1 << 63, 63));
        for zone in 64..=255 {
            assert!(!zone_in_mask(u64::MAX, zone), "zone {zone}");
        }
    }

    /// What the counters need of it: no add of another CPU is lost.
    #[test]
    fn atomic_add_loses_no_count() {
        struct Shared(core::cell::UnsafeCell<u64>);
        // SAFETY: the threads touch the value only through atomic_add.
        unsafe impl Sync for Shared {}
        let c = &Shared(core::cell::UnsafeCell::new(0));
        std::thread::scope(|s| {
            for _ in 0..4 {
                s.spawn(move || {
                    for _ in 0..200_000 {
                        // SAFETY: a live, aligned u64.
                        unsafe { atomic_add(c.0.get(), 1) };
                    }
                });
            }
        });
        // SAFETY: the threads are joined.
        assert_eq!(unsafe { *c.0.get() }, 800_000);
    }
}
