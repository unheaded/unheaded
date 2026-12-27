// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.
//! Host checks on `ebpf/monad-cpu-ebpf`, whose own `cargo test` cannot run
//! (its workspace builds `core` for the BPF target): `phase12.rs` with its
//! unit tests, and the source order the INT 0x80 arms must keep.

#![allow(dead_code, unexpected_cfgs)]
#![allow(clippy::manual_abs_diff, clippy::assertions_on_constants)] // phase12.rs

#[path = "../../../ebpf/monad-cpu-ebpf/src/phase12.rs"]
mod phase12;

const MAIN: &str = include_str!("../../../ebpf/monad-cpu-ebpf/src/main.rs");

/// The body of the INT 0x80 arm for `nr`, up to the next arm.
fn int80_arm(nr: &str) -> &'static str {
    let head = format!("}} else if syscall_nr == lsys::{nr} {{");
    let body = MAIN
        .split(&head)
        .nth(1)
        .unwrap_or_else(|| panic!("no arm {nr}"));
    body.split("} else if syscall_nr ==").next().unwrap()
}

fn assert_before(arm: &str, first: &str) {
    let body = int80_arm(arm);
    let set = body
        .find(first)
        .unwrap_or_else(|| panic!("{arm}: no {first}"));
    let switch = body
        .find("scheduler_context_switch(")
        .unwrap_or_else(|| panic!("{arm}: no context switch"));
    assert!(
        set < switch,
        "{arm}: {first} after the switch lands on the next process"
    );
}

#[test]
fn int80_arms_finish_the_caller_before_the_switch() {
    assert_before("SYS_SCHED_YIELD", "cpu.regs[0] = 0;");
    assert_before("SYS_WAITPID", "cpu.pc = cpu.pc.wrapping_sub(1);");
}

/// `large-image` grows ROM_MAP; a literal bound would halt it at 262 144.
#[test]
fn pc_bound_follows_the_rom_map() {
    assert!(MAIN.contains("if cpu.pc >= ROM_MAP_ENTRIES {"));
}
