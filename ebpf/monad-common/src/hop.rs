// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//! Hop check policy that `hop-ebpf` runs and the host can test: which mode
//! drops, and what an enforcing hop does with the packet classes that never
//! reach a validator (ADR-125's scope ruling of 2026-11-21, FND-033). Pure:
//! no map, no helper, no packet. The bin crate's own `cargo test` is poisoned
//! by `ebpf/.cargo/config.toml`'s `build-std` (same reason as
//! [`crate::token_bucket`]), so what can be decided without the kernel is
//! decided here.

/// CONFIG key 4: checks run, count and emit ANOMALY; nothing drops.
pub const CHECK_MODE_OBSERVE: u64 = 1;

/// CONFIG key 4: as observe, and what fails is dropped, in an object built to.
pub const CHECK_MODE_ENFORCE: u64 = 2;

/// Whether this hop drops what it refuses: key 4 says enforce and the object
/// was built with `hop-enforce`. Every packaged object is built without it,
/// so for them this is `false` whatever key 4 holds.
#[inline(always)]
pub const fn enforcing(mode: u64, enforce_built: bool) -> bool {
    enforce_built && mode == CHECK_MODE_ENFORCE
}

/// The packet classes that never reach a validator (ADR-125, "Scope"). Since
/// the ruling of 2026-11-21 an enforcing hop drops and counts each of them;
/// off and observe leave them as they were.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Unchecked {
    /// The Monad's CRC does not match (and the packet is not CUSTOM).
    BadCrc,
    /// The CHAOS flag is set: Yaldabaoth owns the packet.
    Chaos,
    /// `hop_count` is at or over CONFIG key 3. Since Stevie's ruling of
    /// 2026-11-24 `hop-ebpf` drops it in every build and mode without asking
    /// this function (ADR-125, "Hop limit 2026-11-24"); the row stays so the
    /// ruling's four classes are all spelled out here.
    HopLimit,
    /// No HOP_VALIDATORS entry for this hop and the packet's deploy ring.
    NoValidator,
}

/// What a hop does with a packet of an [`Unchecked`] class.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum ScopeVerdict {
    /// As before the ruling: the class's own handling (pass, or go on).
    AsBefore,
    /// Drop, count it in `checks_enforced` and emit ANOMALY.
    Drop,
}

/// The ruling as a function: every class drops on an enforcing hop, none
/// anywhere else.
#[inline(always)]
pub const fn scope_verdict(class: Unchecked, mode: u64, enforce_built: bool) -> ScopeVerdict {
    if !enforcing(mode, enforce_built) {
        return ScopeVerdict::AsBefore;
    }
    // Spelled out so that a class added later has to be ruled on here.
    match class {
        Unchecked::BadCrc | Unchecked::Chaos | Unchecked::HopLimit | Unchecked::NoValidator => {
            ScopeVerdict::Drop
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const CLASSES: [Unchecked; 4] = [
        Unchecked::BadCrc,
        Unchecked::Chaos,
        Unchecked::HopLimit,
        Unchecked::NoValidator,
    ];

    #[test]
    fn only_an_enforce_build_in_enforce_mode_drops() {
        for mode in 0..=5u64 {
            assert!(!enforcing(mode, false), "default object, mode {mode}");
            assert_eq!(
                enforcing(mode, true),
                mode == CHECK_MODE_ENFORCE,
                "hop-enforce object, mode {mode}"
            );
        }
        assert!(!enforcing(u64::MAX, true));
    }

    /// FND-033, one row per class: an enforcing hop drops every one of the
    /// four, and nothing else changes for any of them.
    #[test]
    fn an_enforcing_hop_drops_every_unchecked_class() {
        for class in CLASSES {
            assert_eq!(
                scope_verdict(class, CHECK_MODE_ENFORCE, true),
                ScopeVerdict::Drop,
                "{class:?} under enforce"
            );
        }
    }

    #[test]
    fn off_and_observe_leave_every_class_as_before() {
        for class in CLASSES {
            for mode in [0, CHECK_MODE_OBSERVE, 3, u64::MAX] {
                for built in [false, true] {
                    assert_eq!(
                        scope_verdict(class, mode, built),
                        ScopeVerdict::AsBefore,
                        "{class:?}, mode {mode}, hop-enforce {built}"
                    );
                }
            }
        }
    }

    /// The packaged object refuses enforce for these classes as it does for a
    /// failed check: key 4 = 2 drops nothing.
    #[test]
    fn the_default_object_drops_no_class_in_enforce_mode() {
        for class in CLASSES {
            assert_eq!(
                scope_verdict(class, CHECK_MODE_ENFORCE, false),
                ScopeVerdict::AsBefore,
                "{class:?}"
            );
        }
    }
}
