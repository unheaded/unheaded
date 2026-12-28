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
    ] {
        let (code, text) = run(t, more);
        assert_eq!(code, Some(1), "{more:?}: {text}");
    }
    // Not slot 0.
    assert_eq!(run(&whole, &["--slot", "256"]).0, Some(2));
}

#[test]
fn diff_of_no_cartridges_is_an_error() {
    assert_eq!(cart(&["diff", "--count", "0"]).0, Some(2));
    assert_eq!(cart(&["diff", "--count", "5"]).0, Some(0));
}

/// Exit status, stdout and stderr of a program of this crate.
fn run(bin: &str, args: &[&str]) -> (Option<i32>, String, String) {
    let o = Command::new(bin).args(args).output().unwrap();
    let text = |b: &[u8]| String::from_utf8_lossy(b).into_owned();
    (o.status.code(), text(&o.stdout), text(&o.stderr))
}

const CART: &str = env!("CARGO_BIN_EXE_cart");
const TRAINQUANT: &str = env!("CARGO_BIN_EXE_trainquant");

/// ADR-111: help and version on stdout, exit 0, wherever they stand.
#[test]
fn help_and_version_answer_as_the_go_tools_do() {
    for (bin, name, commands) in [
        (
            CART,
            "cart",
            &["build", "validate", "info", "run", "tick", "replay", "diff"][..],
        ),
        (TRAINQUANT, "trainquant", &["gen", "fit", "control"]),
    ] {
        for args in [&["--help"][..], &["-h"], &[commands[0], "--help"]] {
            let (code, out, err) = run(bin, args);
            assert_eq!((code, err.as_str()), (Some(0), ""), "{name} {args:?}");
            assert!(out.starts_with(&format!("Usage: {name} COMMAND")), "{out}");
            for c in commands {
                assert!(out.contains(&format!("\n  {c}")), "{name}: no {c} in {out}");
            }
        }
        for flag in ["--version", "-V"] {
            let want = format!("{name} (unheaded) {}\n", env!("CARGO_PKG_VERSION"));
            assert_eq!(run(bin, &[flag]), (Some(0), want, String::new()));
        }
    }
}

/// ADR-111: a mistake is one line and the `Try` line on stderr, exit 2.
#[test]
fn a_mistake_is_one_line_and_exit_2() {
    let build = ["build", "--stage", "xdp", "--asm", "a", "-o", "b"];
    let with = |more: &[&'static str]| [&build[..], more].concat();
    let fit = ["fit", "--train", "a", "--eval", "b", "--scorer-asm", "c"];
    for (bin, name, args, want) in [
        (CART, "cart", vec![], "missing command"),
        (CART, "cart", vec!["bild"], "unknown command 'bild'"),
        (CART, "cart", vec!["--bild"], "unrecognized option '--bild'"),
        (CART, "cart", vec!["build"], "option '--stage' is required"),
        (
            CART,
            "cart",
            with(&["--bogus"]),
            "unrecognized option '--bogus'",
        ),
        (
            CART,
            "cart",
            with(&["--entry"]),
            "option '--entry' requires an argument",
        ),
        (
            CART,
            "cart",
            with(&["--entry", "x"]),
            "invalid argument 'x' for '--entry'",
        ),
        (
            CART,
            "cart",
            with(&["--entry=65536"]),
            "invalid argument '65536' for '--entry'",
        ),
        (
            CART,
            "cart",
            with(&["--fail-closed=1"]),
            "option '--fail-closed' doesn't allow an argument",
        ),
        (CART, "cart", with(&["c"]), "extra operand 'c'"),
        (
            CART,
            "cart",
            with(&["--stage", "tc"]),
            "invalid argument 'tc' for '--stage'",
        ),
        (CART, "cart", vec!["validate"], "missing operand FILE"),
        (
            CART,
            "cart",
            vec!["validate", "a", "b"],
            "extra operand 'b'",
        ),
        (
            CART,
            "cart",
            vec!["run", "a"],
            "option '--inputs' is required",
        ),
        (
            CART,
            "cart",
            vec!["tick", "a"],
            "option '--jobs' is required",
        ),
        (CART, "cart", vec!["replay", "a"], "missing operand TRACE"),
        (
            CART,
            "cart",
            vec!["replay", "a", "b", "--watch", "r16"],
            "invalid argument 'r16' for '--watch'",
        ),
        (
            CART,
            "cart",
            vec!["replay", "a", "b", "--watch", "mem[0x2]"],
            "invalid argument 'mem[0x2]' for '--watch'",
        ),
        (
            CART,
            "cart",
            vec!["diff", "--count", "100001"],
            "invalid argument '100001' for '--count'",
        ),
        (
            CART,
            "cart",
            vec!["diff", "--now-base", "0xffffffffffffffff"],
            "invalid argument '0xffffffffffffffff' for '--now-base'",
        ),
        (
            TRAINQUANT,
            "trainquant",
            vec!["gen", "--sampler-asm"],
            "option '--sampler-asm' requires an argument",
        ),
        (
            TRAINQUANT,
            "trainquant",
            vec!["gen", "--seed", "1"],
            "option '--out' is required",
        ),
        (
            TRAINQUANT,
            "trainquant",
            fit.to_vec(),
            "option '--data-out' is required",
        ),
        (
            TRAINQUANT,
            "trainquant",
            vec!["control", "--epochs", "1"],
            "unrecognized option '--epochs'",
        ),
    ] {
        let err = format!("{name}: {want}\nTry '{name} --help' for more information.\n");
        assert_eq!(run(bin, &args), (Some(2), String::new(), err), "{args:?}");
    }
}

/// What is not a mistake of the command line stays exit 1, on one line.
#[test]
fn a_failure_is_exit_1() {
    let d = Dir::new("fail");
    let gone = d.0.join("gone");
    let gone = gone.to_str().unwrap();
    for (bin, args) in [
        (CART, vec!["validate", gone]),
        (CART, vec!["info", "--", gone]),
        (TRAINQUANT, vec!["control", "--train", gone, "--eval", gone]),
    ] {
        let (code, out, err) = run(bin, &args);
        assert_eq!((code, out.as_str()), (Some(1), ""), "{args:?}");
        assert!(err.lines().count() == 1 && err.contains(gone), "{err}");
    }
}

/// "-" is stdin (what upc-cartridgectl validates through), "--" ends the
/// options, and a number may be 0x.
#[test]
fn stdin_and_the_end_of_the_options() {
    let img = upc_cartridge::build_image(STAGE_XDP, "HALT\n", vec![], None, 0).unwrap();
    let mut child = Command::new(CART)
        .args(["validate", "-"])
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::null())
        .spawn()
        .unwrap();
    std::io::Write::write_all(&mut child.stdin.take().unwrap(), &img.encode()).unwrap();
    assert_eq!(child.wait().unwrap().code(), Some(0));
    for file in ["--help", "-x"] {
        let (code, out, err) = run(CART, &["validate", "--", file]);
        assert_eq!((code, out.as_str()), (Some(1), ""), "{err}");
        assert!(err.starts_with(&format!("cart: {file}: ")), "{err}");
    }
    let (code, text) = cart(&["diff", "--count", "0xa"]);
    assert!(
        code == Some(0) && text.starts_with("diff: 10 cartridges"),
        "{text}"
    );
}
