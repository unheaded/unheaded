// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.
#![no_main]
//! Fuzz target: MBC instructions built from valid opcodes survive an encode and
//! `decode_checked` round trip.

use libfuzzer_sys::fuzz_target;
use monad_common::MbcInsn;
use monad_mbc::instruction::{decode_checked, is_valid_opcode};

fuzz_target!(|data: &[u8]| {
    // 5 bytes: opcode, dst, src, imm16.
    if data.len() < 5 || !is_valid_opcode(data[0]) {
        return;
    }
    let opcode = data[0];
    let dst = data[1] & 0x0F;
    let src = data[2] & 0x0F;
    let imm = u16::from_le_bytes([data[3], data[4]]);

    // Encode
    let insn = MbcInsn::encode(opcode, dst, src, imm);

    // Decode -- must succeed for valid opcodes
    let decoded = decode_checked(insn.0).expect("decode_checked must succeed for a valid opcode");

    // Round-trip assertions
    assert_eq!(decoded.opcode(), opcode, "opcode mismatch");
    assert_eq!(decoded.dst(), dst, "dst mismatch");
    assert_eq!(decoded.src(), src, "src mismatch");
    assert_eq!(decoded.imm16(), imm, "imm16 mismatch");
});
