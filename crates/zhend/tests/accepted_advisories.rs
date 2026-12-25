// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//! What .cargo/audit.toml accepts, it accepts because this crate does not use
//! the affected code. This holds that.

use std::{fs, path::Path};

fn sources(dir: &Path, out: &mut Vec<(String, String)>) {
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            sources(&path, out);
        } else if path.extension().is_some_and(|e| e == "rs") {
            out.push((
                path.display().to_string(),
                fs::read_to_string(&path).unwrap(),
            ));
        }
    }
}

/// RUSTSEC-2026-0657: pqcrypto-mldsa's sign_ctx (and the C name mldsa65_sign_ctx)
/// returns uninitialised memory for a context over 255 bytes. No fixed version.
#[test]
fn nothing_signs_with_a_context() {
    let mut files = Vec::new();
    sources(
        &Path::new(env!("CARGO_MANIFEST_DIR")).join("src"),
        &mut files,
    );
    assert!(
        files.iter().any(|(_, text)| text.contains("pqcrypto_mldsa")),
        "no source names pqcrypto_mldsa: if the crate is gone, so are the two rows in .cargo/audit.toml and this test"
    );
    for (path, text) in &files {
        assert!(
            !text.contains("sign_ctx"),
            "{path} uses sign_ctx: RUSTSEC-2026-0657 is accepted in .cargo/audit.toml only while nothing does"
        );
    }
}
