// SPDX-License-Identifier: GPL-3.0-or-later
//! The `cart` program: what it must refuse.

use monad_common::cart::{CartState, FlowKey, FIELD_COUNT, STAGE_XDP};
use std::path::PathBuf;
use std::process::{Command, Output};
use upc_cartridge::replay::{head, record, Trace};
use upc_cartridge::Image;

struct Dir(PathBuf);

impl Dir {
    fn new(tag: &str) -> Dir {
        let d = std::env::temp_dir().join(format!("cart-cli-{tag}-{}", std::process::id()));
        std::fs::create_dir_all(&d).unwrap();
        Dir(d)
    }
    fn write(&self, name: &str, b: &[u8]) -> String {
        let p = self.0.join(name);
        std::fs::write(&p, b).unwrap();
        p.to_str().unwrap().into()
    }
}

impl Drop for Dir {
    fn drop(&mut self) {
        std::fs::remove_dir_all(&self.0).ok();
    }
}

fn cart(args: &[&str]) -> (Option<i32>, String) {
    let o: Output = Command::new(env!("CARGO_BIN_EXE_cart"))
        .args(args)
        .output()
        .unwrap();
    (
        o.status.code(),
        format!(
            "{}{}",
            String::from_utf8_lossy(&o.stdout),
            String::from_utf8_lossy(&o.stderr)
        ),
    )
}

#[test]
fn build_refuses_an_entry_outside_the_rom() {
    let d = Dir::new("entry");
    let asm = d.write("x.s", b"NOP\nHALT\n");
    let out = d.0.join("x.cart");
    let args = ["build", "--stage", "xdp", "--asm", &asm, "--entry"];
    for (entry, code) in [("1", 0), ("2", 1)] {
        let (got, text) = cart(&[&args[..], &[entry, "-o", out.to_str().unwrap()]].concat());
        assert_eq!(got, Some(code), "{text}");
        assert_eq!(out.exists(), code == 0);
        let _ = std::fs::remove_file(&out);
    }
}

#[test]
fn run_refuses_a_field_over_32_bits() {
    let d = Dir::new("run");
    let img = upc_cartridge::build_image(STAGE_XDP, "HALT\n", vec![], None, 0).unwrap();
    let c = d.write("x.cart", &img.encode());
    for (f0, code) in [("4294967295", 0), ("4294967296", 1)] {
        let log = d.write("log", format!("a 1 {f0}{}\n", " 0".repeat(12)).as_bytes());
        let (got, text) = cart(&["run", &c, "--inputs", &log]);
        assert_eq!(got, Some(code), "{text}");
    }
}

/// A trace of one run, with its end record or without.
fn trace(img: &Image, complete: bool) -> Vec<u8> {
    let mut st = CartState::zeroed();
    monad_common::cart::begin_run(&mut st, img.entry);
    let fields = [0; FIELD_COUNT as usize];
    let h = head(STAGE_XDP, 0, 1, 1, 0, FlowKey::default(), fields, st);
    let mut run = record(img, &h);
    if !complete {
        run.end = None;
    }
    let mut t = Trace::default();
    t.runs.push(run);
    t.encode()
}

#[test]
fn replay_that_compared_nothing_is_an_error() {
    let d = Dir::new("replay");
    let img = upc_cartridge::build_image(STAGE_XDP, "NOP\nHALT\n", vec![], None, 0).unwrap();
    let c = d.write("x.cart", &img.encode());
    let whole = d.write("whole", &trace(&img, true));
    let cut = d.write("cut", &trace(&img, false));
    let empty = d.write("empty", &Trace::default().encode());
    let run = |t: &str, more: &[&str]| cart(&[&["replay", &c, t], more].concat());
    assert_eq!(run(&whole, &["--slot", "0"]).0, Some(0));
    for (t, more) in [
        (&cut, &["--slot", "0"][..]),
        (&empty, &["--slot", "0"]),
        (&whole, &["--slot", "1"]),
        (&whole, &["--slot", "0", "--run", "9"]),
        // Not slot 0.
        (&whole, &["--slot", "256"]),
    ] {
        let (code, text) = run(t, more);
        assert_eq!(code, Some(1), "{more:?}: {text}");
    }
}

#[test]
fn diff_of_no_cartridges_is_an_error() {
    assert_eq!(cart(&["diff", "--count", "0"]).0, Some(1));
    assert_eq!(cart(&["diff", "--count", "5"]).0, Some(0));
}
