// SPDX-License-Identifier: GPL-3.0-or-later
//! rv32i-to-mbc: Translate an RV32I ELF binary to MBC bytecode.
//!
//! Usage:
//!   rv32i-to-mbc <input.elf> [-o output.mbc] [--stats] [--disasm]
//!
//! Reads an RV32I ELF file, extracts the .text section (or all executable
//! PROGBITS sections), translates to MBC bytecode, and writes the output
//! as a flat binary of little-endian u32 words.

use goblin::elf::Elf;
use monad_common::mbc_sidecar;
use monad_mbc::Translator;
use std::env;
use std::fs;
use std::io::{self, Write};
use std::process;

/// One ELF section, as the `.data` sidecar writer needs it.
struct DataSection {
    progbits: bool,
    nobits: bool,
    alloc: bool,
    exec: bool,
    addr: u32,
    offset: usize,
    size: usize,
}

/// The `.data` sidecar's records, `(address, bytes)` in section order: every
/// ALLOC PROGBITS section that is not executable (.rodata, .data and their
/// kin). With `with_bss`, every ALLOC NOBITS section too (.bss, .sbss), as
/// zeros: exec copies the staged blob over the caller's slice, which fork left
/// holding the parent's bytes, so without the zeros an exec'd image's .bss is
/// whatever was there (ADR-135 R-NC).
fn data_records(sections: &[DataSection], elf_data: &[u8], with_bss: bool) -> Vec<(u32, Vec<u8>)> {
    let mut records = Vec::new();
    for sh in sections {
        if !sh.alloc || sh.exec || sh.size == 0 {
            continue;
        }
        if sh.progbits {
            if sh.offset + sh.size > elf_data.len() {
                eprintln!(
                    "Warning: data section out of bounds (off=0x{:x} sz=0x{:x}); skipping",
                    sh.offset, sh.size
                );
                continue;
            }
            records.push((sh.addr, elf_data[sh.offset..sh.offset + sh.size].to_vec()));
        } else if sh.nobits && with_bss {
            records.push((sh.addr, vec![0u8; sh.size]));
        }
    }
    records
}

/// The `.data` sidecar's bytes: `[count u32 LE]`, then per record `[addr u32]
/// [len u32][bytes, padded to 4]`. With `with_bss` the count word also carries
/// `mbc_sidecar::WITH_BSS`, which upc-bootctl requires of a user image's
/// sidecar (ADR-135 SP-3).
fn data_blob(records: &[(u32, Vec<u8>)], with_bss: bool) -> Vec<u8> {
    let mut count = records.len() as u32 & mbc_sidecar::COUNT_MASK;
    if with_bss {
        count |= mbc_sidecar::WITH_BSS;
    }
    let mut blob = Vec::new();
    blob.extend_from_slice(&count.to_le_bytes());
    for (vma, bytes) in records {
        blob.extend_from_slice(&vma.to_le_bytes());
        blob.extend_from_slice(&(bytes.len() as u32).to_le_bytes());
        blob.extend_from_slice(bytes);
        // Pad to 4-byte alignment so subsequent record headers are naturally aligned.
        while !blob.len().is_multiple_of(4) {
            blob.push(0);
        }
    }
    blob
}

/// The output's sibling with extension `ext`: `x.mbc` gives `x.<ext>`, any
/// other name gets `.<ext>` appended.
fn sibling_path(path: &str, ext: &str) -> String {
    format!("{}.{ext}", path.strip_suffix(".mbc").unwrap_or(path))
}

fn is_elf32_le(e_ident: &[u8]) -> bool {
    use goblin::elf::header::{EI_CLASS, EI_DATA, ELFCLASS32, ELFDATA2LSB};
    e_ident[EI_CLASS] == ELFCLASS32 && e_ident[EI_DATA] == ELFDATA2LSB
}

fn main() {
    let args: Vec<String> = env::args().collect();

    if args.len() < 2 || args[1] == "-h" || args[1] == "--help" {
        eprintln!("Usage: rv32i-to-mbc <input.elf> [-o output.mbc] [--stats] [--disasm]");
        eprintln!();
        eprintln!("Translate an RV32I ELF binary to MBC (Monad Bytecode).");
        eprintln!();
        eprintln!("Options:");
        eprintln!("  -o <file>    Write output to file (default: stdout)");
        eprintln!("  --stats      Print translation statistics to stderr");
        eprintln!("  --disasm     Print MBC disassembly to stderr");
        eprintln!("  --sections   List ELF sections and exit");
        eprintln!("  --with-bss   Also write each ALLOC NOBITS section (.bss, .sbss) into the");
        eprintln!("               .data sidecar as zeros, so exec hands a program a zeroed .bss");
        eprintln!("               (and marks the sidecar so: upc-bootctl requires the mark of a");
        eprintln!("               user image's sidecar)");
        process::exit(if args.len() < 2 { 1 } else { 0 });
    }

    let input_path = &args[1];
    let mut output_path: Option<&str> = None;
    let mut show_stats = false;
    let mut show_disasm = false;
    let mut list_sections = false;
    let mut with_bss = false;

    let mut i = 2;
    while i < args.len() {
        match args[i].as_str() {
            "-o" => {
                if i + 1 >= args.len() {
                    eprintln!("Error: -o requires an argument");
                    process::exit(1);
                }
                output_path = Some(&args[i + 1]);
                i += 2;
            }
            "--stats" => {
                show_stats = true;
                i += 1;
            }
            "--disasm" => {
                show_disasm = true;
                i += 1;
            }
            "--sections" => {
                list_sections = true;
                i += 1;
            }
            "--with-bss" => {
                with_bss = true;
                i += 1;
            }
            other => {
                eprintln!("Error: unknown option '{other}'");
                process::exit(1);
            }
        }
    }

    // Read ELF file.
    let elf_data = match fs::read(input_path) {
        Ok(d) => d,
        Err(e) => {
            eprintln!("Error reading '{input_path}': {e}");
            process::exit(1);
        }
    };

    // Parse ELF.
    let elf = match Elf::parse(&elf_data) {
        Ok(e) => e,
        Err(e) => {
            eprintln!("Error parsing ELF: {e}");
            process::exit(1);
        }
    };

    // Validate: must be ELF32, little-endian, RISC-V.
    if elf.header.e_machine != goblin::elf::header::EM_RISCV {
        eprintln!(
            "Error: ELF machine type is {} (expected RISC-V/243)",
            elf.header.e_machine
        );
        process::exit(1);
    }
    if !is_elf32_le(&elf.header.e_ident) {
        eprintln!("Error: expected a 32-bit little-endian ELF");
        process::exit(1);
    }

    if list_sections {
        eprintln!("ELF sections:");
        for (i, sh) in elf.section_headers.iter().enumerate() {
            let name = elf.shdr_strtab.get_at(sh.sh_name).unwrap_or("?");
            eprintln!(
                "  [{:2}] {:<20} type={:2} flags=0x{:x} offset=0x{:x} size=0x{:x}",
                i, name, sh.sh_type, sh.sh_flags, sh.sh_offset, sh.sh_size
            );
        }
        process::exit(0);
    }

    // Find .text section (or first executable PROGBITS).
    let text_section = elf
        .section_headers
        .iter()
        .find(|sh| {
            let name = elf.shdr_strtab.get_at(sh.sh_name).unwrap_or("");
            name == ".text"
        })
        .or_else(|| {
            // Fallback: first PROGBITS section with EXECINSTR flag.
            elf.section_headers.iter().find(|sh| {
                sh.sh_type == goblin::elf::section_header::SHT_PROGBITS
                    && (sh.sh_flags & goblin::elf::section_header::SHF_EXECINSTR as u64) != 0
            })
        });

    let text_sh = match text_section {
        Some(sh) => sh,
        None => {
            eprintln!("Error: no .text section found in ELF. Use --sections to list.");
            process::exit(1);
        }
    };

    let text_name = elf.shdr_strtab.get_at(text_sh.sh_name).unwrap_or(".text");
    let text_offset = text_sh.sh_offset as usize;
    let text_size = text_sh.sh_size as usize;

    if text_offset + text_size > elf_data.len() {
        eprintln!("Error: .text section extends beyond file bounds");
        process::exit(1);
    }

    if !text_size.is_multiple_of(4) {
        eprintln!("Warning: .text size ({text_size}) not word-aligned, truncating");
    }

    let text_bytes = &elf_data[text_offset..text_offset + text_size];
    let num_words = text_size / 4;

    eprintln!(
        "Section '{text_name}': {num_words} RV32I instructions ({text_size} bytes) at offset 0x{text_offset:x}"
    );

    // Convert bytes to u32 words (little-endian).
    let rv32i_words: Vec<u32> = text_bytes
        .as_chunks::<4>()
        .0
        .iter()
        .map(|chunk| u32::from_le_bytes(*chunk))
        .collect();

    // Translate (with RV-to-MBC address map for indirect jumps).
    match Translator::translate_program_with_map(&rv32i_words) {
        Ok((mbc_words, rv2mbc_map)) => {
            eprintln!(
                "Translation successful: {} RV32I → {} MBC instructions (expansion ratio: {:.1}x)",
                rv32i_words.len(),
                mbc_words.len(),
                mbc_words.len() as f64 / rv32i_words.len().max(1) as f64,
            );

            if show_stats {
                eprintln!(
                    "  ROM usage: {} / 65536 words ({:.1}%)",
                    mbc_words.len(),
                    mbc_words.len() as f64 / 65536.0 * 100.0,
                );
                eprintln!("  ROM size: {} bytes", mbc_words.len() * 4);
                eprintln!(
                    "  RV2MBC map: {} entries ({} bytes)",
                    rv2mbc_map.len(),
                    rv2mbc_map.len() * 4,
                );
            }

            if show_disasm {
                eprintln!("\nMBC Disassembly:");
                let listing = monad_mbc::disasm_listing(&mbc_words);
                eprintln!("{listing}");
            }

            // Write output.
            let mbc_bytes: Vec<u8> = mbc_words.iter().flat_map(|w| w.to_le_bytes()).collect();

            if let Some(path) = output_path {
                if let Err(e) = fs::write(path, &mbc_bytes) {
                    eprintln!("Error writing output: {e}");
                    process::exit(1);
                }
                eprintln!("Wrote {} bytes to {path}", mbc_bytes.len());

                // Write RV2MBC address translation map alongside the MBC output.
                // e.g., "doom.mbc" → "doom.rv2mbc"
                let rv2mbc_path = sibling_path(path, "rv2mbc");
                let rv2mbc_bytes: Vec<u8> =
                    rv2mbc_map.iter().flat_map(|w| w.to_le_bytes()).collect();
                if let Err(e) = fs::write(&rv2mbc_path, &rv2mbc_bytes) {
                    eprintln!("Error writing rv2mbc map: {e}");
                    process::exit(1);
                }
                eprintln!(
                    "Wrote {} entries ({} bytes) to {rv2mbc_path}",
                    rv2mbc_map.len(),
                    rv2mbc_bytes.len(),
                );

                // Emit data-section image. xv6's compiled C code reads
                // .rodata strings + .data globals at their linker-byte VMA
                // addresses (e.g. `lui a3, 0x27` for byte 0x27000+). MBC
                // executes from ROM_MAP (instruction-indexed) so those
                // bytes need to also reach RAM_MAP at byte_addr/4 word
                // indices. We emit a TLV file: [count u32 LE, with
                // mbc_sidecar::WITH_BSS under --with-bss]
                // [(byte_addr u32, len u32, bytes (len bytes, padded to
                // 4-byte alignment))]+ — upc-bootctl loads this alongside
                // the .mbc file and bulk-writes to RAM_MAP (data_blob).
                //
                // Sections included: every ALLOC PROGBITS section that
                // is NOT executable (filters out .text + .text.* but keeps
                // .rodata, .srodata, .data, .sdata, etc).
                let data_path = sibling_path(path, "data");
                let sections: Vec<DataSection> = elf
                    .section_headers
                    .iter()
                    .map(|sh| DataSection {
                        nobits: sh.sh_type == goblin::elf::section_header::SHT_NOBITS,
                        progbits: sh.sh_type == goblin::elf::section_header::SHT_PROGBITS,
                        alloc: (sh.sh_flags & goblin::elf::section_header::SHF_ALLOC as u64) != 0,
                        exec: (sh.sh_flags & goblin::elf::section_header::SHF_EXECINSTR as u64)
                            != 0,
                        addr: sh.sh_addr as u32,
                        offset: sh.sh_offset as usize,
                        size: sh.sh_size as usize,
                    })
                    .collect();
                let data_records = data_records(&sections, &elf_data, with_bss);
                let data_blob = data_blob(&data_records, with_bss);
                if let Err(e) = fs::write(&data_path, &data_blob) {
                    eprintln!("Error writing data image: {e}");
                    process::exit(1);
                }
                eprintln!(
                    "Wrote {} data records ({} bytes) to {data_path}",
                    data_records.len(),
                    data_blob.len(),
                );
            } else {
                let stdout = io::stdout();
                let mut handle = stdout.lock();
                if let Err(e) = handle.write_all(&mbc_bytes) {
                    eprintln!("Error writing to stdout: {e}");
                    process::exit(1);
                }
                // When writing to stdout, rv2mbc map is not written (no file path).
                eprintln!("Note: rv2mbc map not written (use -o to specify output file)");
            }
        }
        Err(errors) => {
            eprintln!("Translation failed with {} error(s):", errors.len());
            for (i, e) in errors.iter().enumerate().take(50) {
                eprintln!("  [{i}] {e}");
            }
            if errors.len() > 50 {
                eprintln!("  ... and {} more", errors.len() - 50);
            }

            // Print summary of error types.
            let mut unsupported_regs = 0;
            let mut unsupported_insns = 0;
            let mut unsupported_features = 0;
            let mut other = 0;
            for e in &errors {
                match e {
                    monad_mbc::TranslateError::UnsupportedRegister { .. } => unsupported_regs += 1,
                    monad_mbc::TranslateError::UnsupportedInstruction { .. } => {
                        unsupported_insns += 1
                    }
                    monad_mbc::TranslateError::UnsupportedFeature { .. } => {
                        unsupported_features += 1
                    }
                    _ => other += 1,
                }
            }
            eprintln!("\nError summary:");
            if unsupported_regs > 0 {
                eprintln!("  Unsupported registers (x16+): {unsupported_regs}");
            }
            if unsupported_insns > 0 {
                eprintln!("  Unsupported instructions: {unsupported_insns}");
            }
            if unsupported_features > 0 {
                eprintln!("  Unsupported features: {unsupported_features}");
            }
            if other > 0 {
                eprintln!("  Other errors: {other}");
            }
            process::exit(1);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sibling_path_changes_the_last_extension_only() {
        assert_eq!(sibling_path("doom.mbc", "rv2mbc"), "doom.rv2mbc");
        assert_eq!(sibling_path("a.mbc.d/x.mbc", "data"), "a.mbc.d/x.data");
        assert_eq!(sibling_path("a.mbc.d/x.bin", "data"), "a.mbc.d/x.bin.data");
    }

    #[test]
    fn only_a_32_bit_little_endian_elf_is_taken() {
        // e_ident: magic, class (1 = 32-bit), data (1 = little-endian).
        assert!(is_elf32_le(b"\x7fELF\x01\x01"));
        assert!(!is_elf32_le(b"\x7fELF\x02\x01"));
        assert!(!is_elf32_le(b"\x7fELF\x01\x02"));
    }

    fn section(progbits: bool, exec: bool, addr: u32, offset: usize, size: usize) -> DataSection {
        DataSection {
            progbits,
            nobits: !progbits,
            alloc: true,
            exec,
            addr,
            offset,
            size,
        }
    }

    /// .text, .rodata, .data, then .bss: the layout user.ld gives a program.
    fn fixture() -> (Vec<DataSection>, Vec<u8>) {
        let elf: Vec<u8> = (0u8..64).collect();
        let sections = vec![
            section(true, true, 0x0000, 0, 16),    // .text
            section(true, false, 0x0010, 16, 8),   // .rodata
            section(true, false, 0x1000, 24, 4),   // .data
            section(false, false, 0x1004, 28, 12), // .bss (NOBITS: no file bytes)
        ];
        (sections, elf)
    }

    #[test]
    fn with_bss_the_last_record_covers_bss_with_zeros() {
        let (sections, elf) = fixture();
        let r = data_records(&sections, &elf, true);
        assert_eq!(r.len(), 3, "rodata, data, bss");
        assert_eq!(r[0], (0x0010, elf[16..24].to_vec()));
        assert_eq!(r[1], (0x1000, elf[24..28].to_vec()));
        assert_eq!(r[2], (0x1004, vec![0u8; 12]));
    }

    #[test]
    fn without_the_flag_there_is_no_bss_record() {
        let (sections, elf) = fixture();
        let r = data_records(&sections, &elf, false);
        assert_eq!(r.len(), 2);
        assert!(r.iter().all(|(a, _)| *a != 0x1004));
    }

    #[test]
    fn with_bss_skips_what_is_not_alloc_and_what_is_empty() {
        let (mut sections, elf) = fixture();
        sections[3].alloc = false; // a NOBITS section that is not loaded
        sections.push(section(false, false, 0x2000, 0, 0)); // an empty .sbss
        assert_eq!(data_records(&sections, &elf, true).len(), 2);
    }

    fn count_word(blob: &[u8]) -> u32 {
        u32::from_le_bytes([blob[0], blob[1], blob[2], blob[3]])
    }

    #[test]
    fn with_bss_the_count_word_carries_the_marker() {
        // ADR-135 SP-3 (M-186.12b): upc-bootctl refuses a user sidecar without it.
        let (sections, elf) = fixture();
        let blob = data_blob(&data_records(&sections, &elf, true), true);
        assert_eq!(count_word(&blob), 3 | mbc_sidecar::WITH_BSS);
        let empty = data_blob(&[], true);
        assert_eq!(empty, mbc_sidecar::WITH_BSS.to_le_bytes().to_vec());
    }

    #[test]
    fn without_the_flag_the_count_word_is_the_count() {
        let (sections, elf) = fixture();
        let blob = data_blob(&data_records(&sections, &elf, false), false);
        assert_eq!(count_word(&blob), 2);
    }

    #[test]
    fn the_blob_layout_is_unchanged_past_the_count_word() {
        // [addr][len][bytes padded to 4] per record, as before the marker.
        let blob = data_blob(&[(0x10, vec![1, 2, 3]), (0x20, vec![4; 4])], true);
        assert_eq!(blob.len(), 4 + (8 + 4) + (8 + 4));
        assert_eq!(&blob[4..12], &[0x10, 0, 0, 0, 3, 0, 0, 0]);
        assert_eq!(&blob[12..16], &[1, 2, 3, 0]);
        assert_eq!(&blob[16..24], &[0x20, 0, 0, 0, 4, 0, 0, 0]);
    }
}
